// handler.go

package token

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/canary-token-generator/backend/internal/event"
	"github.com/canary-token-generator/backend/internal/middleware"
)

const (
	urlParamTokenID  = "id"
	urlParamManageID = "manage_id"
	urlParamEventID  = "event_id"

	headerContentType = "Content-Type"
	headerLocation    = "Location"
	contentTypeJSON   = "application/json"

	errorCodeValidation     = "VALIDATION_ERROR"
	errorCodeBadJSON        = "BAD_JSON"
	errorCodeInternalError  = "INTERNAL_ERROR"
	errorCodeUnknownType    = "UNKNOWN_TYPE"
	errorCodeGenerateFailed = "GENERATE_FAILED"
	errorCodeNotFound       = "NOT_FOUND"
	errorCodeBadCursor      = "BAD_CURSOR"
	errorCodeSecretChannel  = "SECRET_NOT_APPLICABLE"

	respMessageValidation     = "request validation failed"
	respMessageBadJSON        = "invalid JSON body"
	respMessageInternalError  = "internal server error"
	respMessageGenerateFailed = "artifact generation failed"
	respMessageUnknownType    = "unknown token type"
	respMessageNotFound       = "not found"
	respMessageBadCursor      = "invalid cursor"
	respMessageSecretChannel  = "rotate-secret only applies to the webhook alert channel"

	kubeconfigPathPrefix = "/k/"

	createTokenBodyMaxBytes = 64 * 1024
	fingerprintBodyMaxBytes = 64 * 1024
	bulkCreateBodyMaxBytes  = 1 << 20
	maxBulkTokens           = 50

	contentTypeZip     = "application/zip"
	bulkZipFilename     = "canary-tokens.zip"
	headerContentDisp   = "Content-Disposition"
	headerBulkCreated   = "X-Bulk-Created"
	headerBulkFailed    = "X-Bulk-Failed"

	manageDefaultPageSize = 20
	manageMaxPageSize     = 100

	queryParamCursor   = "cursor"
	queryParamLimit    = "limit"
	queryParamSourceIP = "source_ip"
	queryParamCountry  = "country"
	queryParamStatus   = "status"
	queryParamWindow   = "window"
	queryParamSince    = "since"
	queryParamUntil    = "until"

	countryCodeLen = 2
)

type EventRecorder interface {
	Record(ctx context.Context, t *Token, evt *event.Event) error
}

type FingerprintRecorder interface {
	AttachFingerprint(
		ctx context.Context,
		tokenID, sourceIP string,
		fingerprint json.RawMessage,
	) error
}

type EventQuery interface {
	ListByToken(
		ctx context.Context,
		tokenID string,
		opts event.ListOptions,
	) (event.ListResult, error)
	CountByToken(ctx context.Context, tokenID string) (int64, error)
	CountByTokenFiltered(
		ctx context.Context,
		tokenID string,
		filter event.Filter,
	) (int64, error)
	ResetEventRetry(
		ctx context.Context,
		tokenID string,
		eventID int64,
	) error
}

type DedupCounter interface {
	CountActiveDedup(ctx context.Context, tokenID string) (int64, error)
}

type Handler struct {
	svc                 *Service
	events              EventRecorder
	fingerprintRecorder FingerprintRecorder
	eventQuery          EventQuery
	dedupCounter        DedupCounter
	logger              *slog.Logger
	mysqlEnabled        bool
}

func NewHandler(
	svc *Service,
	events EventRecorder,
	fingerprint FingerprintRecorder,
	eventQuery EventQuery,
	dedupCounter DedupCounter,
	logger *slog.Logger,
	mysqlEnabled bool,
) *Handler {
	if logger == nil {
		logger = slog.Default()
	}
	return &Handler{
		svc:                 svc,
		events:              events,
		fingerprintRecorder: fingerprint,
		eventQuery:          eventQuery,
		dedupCounter:        dedupCounter,
		logger:              logger,
		mysqlEnabled:        mysqlEnabled,
	}
}

func (h *Handler) RegisterAPIRoutes(r chi.Router) {
	r.Get("/tokens/types", h.GetTypes)
	r.Post("/tokens", h.CreateToken)
}

func (h *Handler) RegisterManageRoutes(r chi.Router) {
	r.Get("/m/{"+urlParamManageID+"}", h.GetManage)
	r.Delete("/m/{"+urlParamManageID+"}", h.DeleteManage)
	r.Post("/m/{"+urlParamManageID+"}/rotate-secret", h.RotateSecret)
	r.Post(
		"/m/{"+urlParamManageID+"}/events/{"+urlParamEventID+"}/retry",
		h.RetryEvent,
	)
}

func (h *Handler) RegisterTriggerRoutes(r chi.Router) {
	r.Get("/c/{"+urlParamTokenID+"}", h.HandleTrigger)
	r.Post("/c/{"+urlParamTokenID+"}/fingerprint", h.HandleFingerprint)
	r.HandleFunc("/k/{"+urlParamTokenID+"}", h.HandleTrigger)
	r.HandleFunc("/k/{"+urlParamTokenID+"}/*", h.HandleTrigger)
}

func (h *Handler) GetTypes(w http.ResponseWriter, _ *http.Request) {
	h.writeJSON(w, http.StatusOK, envelopeData(TypeDescriptors(h.mysqlEnabled)))
}

func (h *Handler) CreateToken(w http.ResponseWriter, r *http.Request) {
	limited := http.MaxBytesReader(w, r.Body, createTokenBodyMaxBytes)
	var req CreateRequest
	if err := json.NewDecoder(limited).Decode(&req); err != nil {
		h.writeJSON(w, http.StatusBadRequest, envelopeError(
			errorCodeBadJSON, respMessageBadJSON,
		))
		return
	}

	fp := middleware.ExtractFingerprint(r)
	ip := middleware.RealIP(r)

	tok, art, err := h.svc.Create(r.Context(), req, fp, ip)
	if err != nil {
		h.writeCreateError(w, r, err)
		return
	}

	resp := tok.ToResponse(
		h.svc.TriggerURL(tok.ID),
		h.svc.ManageURL(tok.ManageID),
	)
	if tok.WebhookSecret != nil {
		resp.WebhookSecret = *tok.WebhookSecret
	}
	h.writeJSON(w, http.StatusCreated, envelopeData(map[string]any{
		"token":    resp,
		"artifact": artifactToJSON(art),
	}))
}

type bulkManifestItem struct {
	Index         int    `json:"index"`
	Status        string `json:"status"`
	Error         string `json:"error,omitempty"`
	TokenID       string `json:"token_id,omitempty"`
	Type          string `json:"type,omitempty"`
	Memo          string `json:"memo,omitempty"`
	ManageURL     string `json:"manage_url,omitempty"`
	TriggerURL    string `json:"trigger_url,omitempty"`
	ArtifactURL   string `json:"artifact_url,omitempty"`
	ArtifactFile  string `json:"artifact_file,omitempty"`
	WebhookSecret string `json:"webhook_secret,omitempty"`
}

func (h *Handler) BulkCreate(w http.ResponseWriter, r *http.Request) {
	limited := http.MaxBytesReader(w, r.Body, bulkCreateBodyMaxBytes)
	var req BulkCreateRequest
	if err := json.NewDecoder(limited).Decode(&req); err != nil {
		h.writeJSON(w, http.StatusBadRequest, envelopeError(
			errorCodeBadJSON, respMessageBadJSON,
		))
		return
	}
	if len(req.Tokens) == 0 {
		h.writeJSON(w, http.StatusBadRequest, envelopeError(
			errorCodeValidation, "at least one token is required",
		))
		return
	}
	if len(req.Tokens) > maxBulkTokens {
		h.writeJSON(w, http.StatusBadRequest, envelopeError(
			errorCodeValidation,
			fmt.Sprintf("at most %d tokens per bulk request", maxBulkTokens),
		))
		return
	}

	fp := middleware.ExtractFingerprint(r)
	ip := middleware.RealIP(r)
	results := h.svc.BulkCreate(r.Context(), req.Tokens, fp, ip)

	archive, err := h.buildBulkZip(results)
	if err != nil {
		h.logger.ErrorContext(r.Context(), "bulk: build zip", "error", err)
		h.writeJSON(w, http.StatusInternalServerError, envelopeError(
			errorCodeInternalError, respMessageInternalError,
		))
		return
	}

	created, failed := countBulk(results)
	w.Header().Set(headerContentType, contentTypeZip)
	w.Header().Set(headerContentDisp,
		`attachment; filename="`+bulkZipFilename+`"`)
	w.Header().Set(headerBulkCreated, strconv.Itoa(created))
	w.Header().Set(headerBulkFailed, strconv.Itoa(failed))
	w.WriteHeader(http.StatusOK)
	if _, wErr := w.Write(archive); wErr != nil {
		h.logger.WarnContext(r.Context(), "bulk: write zip", "error", wErr)
	}
}

func (h *Handler) buildBulkZip(results []BulkResult) ([]byte, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)

	manifest := make([]bulkManifestItem, 0, len(results))
	for i := range results {
		res := results[i]
		item := bulkManifestItem{Index: res.Index}
		if res.Err != nil {
			item.Status = "error"
			item.Error = res.Err.Error()
			manifest = append(manifest, item)
			continue
		}

		tok := res.Token
		item.Status = "created"
		item.TokenID = tok.ID
		item.Type = string(tok.Type)
		item.Memo = tok.Memo
		item.ManageURL = h.svc.ManageURL(tok.ManageID)
		item.TriggerURL = h.svc.TriggerURL(tok.ID)
		if tok.WebhookSecret != nil {
			item.WebhookSecret = *tok.WebhookSecret
		}

		art := res.Artifact
		switch art.Kind {
		case KindURL:
			item.ArtifactURL = art.URL
		case KindConnectionString:
			item.ArtifactURL = art.ConnectionString
		case KindFile, KindText:
			name := artifactZipName(res.Index, art.Filename, tok)
			item.ArtifactFile = name
			fw, cErr := zw.Create("artifacts/" + name)
			if cErr != nil {
				return nil, fmt.Errorf("zip create entry: %w", cErr)
			}
			if _, wErr := fw.Write(art.Content); wErr != nil {
				return nil, fmt.Errorf("zip write entry: %w", wErr)
			}
		}
		manifest = append(manifest, item)
	}

	mw, err := zw.Create("manifest.json")
	if err != nil {
		return nil, fmt.Errorf("zip create manifest: %w", err)
	}
	enc := json.NewEncoder(mw)
	enc.SetIndent("", "  ")
	if err := enc.Encode(manifest); err != nil {
		return nil, fmt.Errorf("encode manifest: %w", err)
	}

	if err := zw.Close(); err != nil {
		return nil, fmt.Errorf("zip close: %w", err)
	}
	return buf.Bytes(), nil
}

func countBulk(results []BulkResult) (created, failed int) {
	for i := range results {
		if results[i].Err != nil {
			failed++
			continue
		}
		created++
	}
	return created, failed
}

func artifactZipName(index int, filename string, tok *Token) string {
	base := filename
	if base == "" {
		if tok.Filename != nil && *tok.Filename != "" {
			base = *tok.Filename
		} else {
			base = tok.ID
		}
	}
	return fmt.Sprintf("%02d_%s", index+1, sanitizeZipName(base))
}

func sanitizeZipName(name string) string {
	replacer := strings.NewReplacer("/", "_", "\\", "_", "..", "_")
	out := strings.TrimSpace(replacer.Replace(name))
	if out == "" {
		return "artifact"
	}
	return out
}

func (h *Handler) HandleTrigger(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimRight(chi.URLParam(r, urlParamTokenID), "_")
	if id == "" {
		http.NotFound(w, r)
		return
	}

	tok, err := h.svc.GetByID(r.Context(), id)
	if err != nil {
		h.logger.WarnContext(r.Context(), "trigger lookup failed",
			"token_id", id, "error", err)
	}
	if tok != nil && !tok.Enabled {
		tok = nil
	}

	gen, ok := h.resolveGenerator(tok, r)
	if !ok {
		http.NotFound(w, r)
		return
	}

	evt, resp, gErr := gen.Trigger(r.Context(), tok, r)
	if gErr != nil {
		h.logger.WarnContext(r.Context(), "trigger generator failed",
			"error", gErr, "token_id", id)
		http.Error(w, respMessageInternalError, http.StatusInternalServerError)
		return
	}
	if resp == nil {
		http.NotFound(w, r)
		return
	}

	if tok != nil && evt != nil && h.events != nil {
		if recErr := h.events.Record(r.Context(), tok, evt); recErr != nil {
			h.logger.WarnContext(r.Context(), "record event failed",
				"error", recErr, "token_id", id)
		}
	}

	h.writeTriggerResponse(w, r, resp)
}

func (h *Handler) GetManage(w http.ResponseWriter, r *http.Request) {
	manageID := chi.URLParam(r, urlParamManageID)
	if manageID == "" {
		h.writeJSON(w, http.StatusNotFound, envelopeError(
			errorCodeNotFound, respMessageNotFound,
		))
		return
	}

	cursor, err := parseCursor(r.URL.Query().Get(queryParamCursor))
	if err != nil {
		h.writeJSON(w, http.StatusBadRequest, envelopeError(
			errorCodeBadCursor, respMessageBadCursor,
		))
		return
	}
	limit := parseLimit(r.URL.Query().Get(queryParamLimit))

	tok, err := h.svc.GetByManageID(r.Context(), manageID)
	if err != nil {
		h.logger.ErrorContext(r.Context(), "manage: get by manage id",
			"error", err, "manage_id", manageID)
		h.writeJSON(w, http.StatusInternalServerError, envelopeError(
			errorCodeInternalError, respMessageInternalError,
		))
		return
	}
	if tok == nil {
		h.writeJSON(w, http.StatusNotFound, envelopeError(
			errorCodeNotFound, respMessageNotFound,
		))
		return
	}

	opts := event.ListOptions{
		Cursor: cursor,
		Limit:  limit,
		Filter: parseFilter(r),
	}
	events, page, total, silenced := h.gatherManageData(r, tok.ID, opts)

	resp := ManageResponse{
		Token:                tok.ToManageView(h.svc.TriggerURL(tok.ID)),
		Events:               events,
		EventsTotal:          total,
		EventsSilencedActive: silenced,
		Page:                 page,
	}
	h.writeJSON(w, http.StatusOK, envelopeData(resp))
}

func (h *Handler) DeleteManage(w http.ResponseWriter, r *http.Request) {
	manageID := chi.URLParam(r, urlParamManageID)
	if manageID == "" {
		h.writeJSON(w, http.StatusNotFound, envelopeError(
			errorCodeNotFound, respMessageNotFound,
		))
		return
	}

	if err := h.svc.DeleteByManageID(r.Context(), manageID); err != nil {
		if errors.Is(err, ErrNotFound) {
			h.writeJSON(w, http.StatusNotFound, envelopeError(
				errorCodeNotFound, respMessageNotFound,
			))
			return
		}
		h.logger.ErrorContext(r.Context(), "manage: delete",
			"error", err, "manage_id", manageID)
		h.writeJSON(w, http.StatusInternalServerError, envelopeError(
			errorCodeInternalError, respMessageInternalError,
		))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) RotateSecret(w http.ResponseWriter, r *http.Request) {
	manageID := chi.URLParam(r, urlParamManageID)
	if manageID == "" {
		h.writeJSON(w, http.StatusNotFound, envelopeError(
			errorCodeNotFound, respMessageNotFound,
		))
		return
	}

	secret, tok, err := h.svc.RotateWebhookSecret(r.Context(), manageID)
	if err != nil {
		if errors.Is(err, ErrSecretNotApplicable) {
			h.writeJSON(w, http.StatusBadRequest, envelopeError(
				errorCodeSecretChannel, respMessageSecretChannel,
			))
			return
		}
		h.logger.ErrorContext(r.Context(), "manage: rotate secret",
			"error", err, "manage_id", manageID)
		h.writeJSON(w, http.StatusInternalServerError, envelopeError(
			errorCodeInternalError, respMessageInternalError,
		))
		return
	}
	if tok == nil {
		h.writeJSON(w, http.StatusNotFound, envelopeError(
			errorCodeNotFound, respMessageNotFound,
		))
		return
	}

	h.writeJSON(w, http.StatusOK, envelopeData(map[string]any{
		"webhook_secret": secret,
	}))
}

func (h *Handler) RetryEvent(w http.ResponseWriter, r *http.Request) {
	manageID := chi.URLParam(r, urlParamManageID)
	if manageID == "" {
		h.writeJSON(w, http.StatusNotFound, envelopeError(
			errorCodeNotFound, respMessageNotFound,
		))
		return
	}
	eventID, err := strconv.ParseInt(
		chi.URLParam(r, urlParamEventID), 10, 64,
	)
	if err != nil || eventID <= 0 {
		h.writeJSON(w, http.StatusBadRequest, envelopeError(
			errorCodeValidation, "invalid event id",
		))
		return
	}
	if h.eventQuery == nil {
		h.writeJSON(w, http.StatusInternalServerError, envelopeError(
			errorCodeInternalError, respMessageInternalError,
		))
		return
	}

	tok, err := h.svc.GetByManageID(r.Context(), manageID)
	if err != nil {
		h.logger.ErrorContext(r.Context(), "manage: retry get by manage id",
			"error", err, "manage_id", manageID)
		h.writeJSON(w, http.StatusInternalServerError, envelopeError(
			errorCodeInternalError, respMessageInternalError,
		))
		return
	}
	if tok == nil {
		h.writeJSON(w, http.StatusNotFound, envelopeError(
			errorCodeNotFound, respMessageNotFound,
		))
		return
	}

	if rErr := h.eventQuery.ResetEventRetry(
		r.Context(), tok.ID, eventID,
	); rErr != nil {
		if errors.Is(rErr, event.ErrNotFound) {
			h.writeJSON(w, http.StatusNotFound, envelopeError(
				errorCodeNotFound, "no retryable failed event with that id",
			))
			return
		}
		h.logger.ErrorContext(r.Context(), "manage: retry event",
			"error", rErr, "manage_id", manageID, "event_id", eventID)
		h.writeJSON(w, http.StatusInternalServerError, envelopeError(
			errorCodeInternalError, respMessageInternalError,
		))
		return
	}

	h.writeJSON(w, http.StatusAccepted, envelopeData(map[string]any{
		"status": "queued",
	}))
}

func (h *Handler) gatherManageData(
	r *http.Request,
	tokenID string,
	opts event.ListOptions,
) (events []event.Response, page ManagePage, total, silenced int64) {
	if h.eventQuery == nil {
		return nil, ManagePage{}, 0, 0
	}
	list, err := h.eventQuery.ListByToken(r.Context(), tokenID, opts)
	if err != nil {
		h.logger.ErrorContext(r.Context(), "manage: list events",
			"error", err, "token_id", tokenID)
	}
	for i := range list.Events {
		events = append(events, list.Events[i].ToResponse())
	}
	if list.HasMore {
		page = ManagePage{
			NextCursor: strconv.FormatInt(list.NextCursor, 10),
			HasMore:    true,
		}
	}

	// When a filter is active the total reflects the filtered set so the UI
	// can show "N matching"; otherwise it is the token's lifetime event count.
	if opts.Filter.Active() {
		total, err = h.eventQuery.CountByTokenFiltered(
			r.Context(), tokenID, opts.Filter,
		)
	} else {
		total, err = h.eventQuery.CountByToken(r.Context(), tokenID)
	}
	if err != nil {
		h.logger.ErrorContext(r.Context(), "manage: count events",
			"error", err, "token_id", tokenID)
		total = 0
	}

	if h.dedupCounter != nil {
		var dErr error
		if silenced, dErr = h.dedupCounter.CountActiveDedup(
			r.Context(), tokenID,
		); dErr != nil {
			h.logger.WarnContext(r.Context(), "manage: count active dedup",
				"error", dErr, "token_id", tokenID)
			silenced = 0
		}
	}
	return events, page, total, silenced
}

func parseCursor(raw string) (int64, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, nil
	}
	v, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || v < 0 {
		return 0, fmt.Errorf("invalid cursor: %q", raw)
	}
	return v, nil
}

func parseLimit(raw string) int {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return manageDefaultPageSize
	}
	v, err := strconv.Atoi(raw)
	if err != nil || v <= 0 {
		return manageDefaultPageSize
	}
	if v > manageMaxPageSize {
		return manageMaxPageSize
	}
	return v
}

// parseFilter reads optional event-filter query parameters. Invalid values are
// ignored rather than rejected so a partially-filled filter form still works.
func parseFilter(r *http.Request) event.Filter {
	q := r.URL.Query()
	var f event.Filter

	if ip := strings.TrimSpace(q.Get(queryParamSourceIP)); ip != "" {
		if net.ParseIP(ip) != nil {
			f.SourceIP = ip
		}
	}
	if c := strings.ToUpper(strings.TrimSpace(q.Get(queryParamCountry))); len(c) == countryCodeLen {
		f.Country = c
	}
	if s := event.NotifyStatus(
		strings.TrimSpace(q.Get(queryParamStatus)),
	); s.Valid() {
		f.NotifyStatus = s
	}
	if w := strings.TrimSpace(q.Get(queryParamWindow)); w != "" {
		if d, err := time.ParseDuration(w); err == nil && d > 0 {
			since := time.Now().UTC().Add(-d)
			f.Since = &since
		}
	}
	if s := strings.TrimSpace(q.Get(queryParamSince)); s != "" {
		if ts, err := time.Parse(time.RFC3339, s); err == nil {
			f.Since = &ts
		}
	}
	if u := strings.TrimSpace(q.Get(queryParamUntil)); u != "" {
		if ts, err := time.Parse(time.RFC3339, u); err == nil {
			f.Until = &ts
		}
	}
	return f
}

func (h *Handler) HandleFingerprint(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, urlParamTokenID)
	if id == "" || h.fingerprintRecorder == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	limited := http.MaxBytesReader(w, r.Body, fingerprintBodyMaxBytes)
	var raw json.RawMessage
	if err := json.NewDecoder(limited).Decode(&raw); err != nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	if recErr := h.fingerprintRecorder.AttachFingerprint(
		r.Context(),
		id,
		middleware.RealIP(r),
		raw,
	); recErr != nil {
		h.logger.WarnContext(r.Context(), "attach fingerprint failed",
			"token_id", id, "error", recErr)
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) resolveGenerator(
	tok *Token,
	r *http.Request,
) (Generator, bool) {
	if tok != nil {
		return h.svc.Generator(tok.Type)
	}
	if strings.HasPrefix(r.URL.Path, kubeconfigPathPrefix) {
		return h.svc.Generator(TypeKubeconfig)
	}
	return h.svc.Generator(TypeWebbug)
}

func (h *Handler) writeCreateError(
	w http.ResponseWriter,
	r *http.Request,
	err error,
) {
	switch {
	case errors.Is(err, ErrUnknownGeneratorType):
		h.writeJSON(w, http.StatusBadRequest, envelopeError(
			errorCodeUnknownType, respMessageUnknownType,
		))
	case errors.Is(err, ErrInvalidDestinationURL),
		errors.Is(err, ErrInvalidIncludeKeys):
		h.writeJSON(w, http.StatusBadRequest, envelopeError(
			errorCodeValidation, err.Error(),
		))
	case errors.Is(err, ErrGenerateFailed):
		h.logger.ErrorContext(r.Context(), "create token: generator",
			"error", err)
		h.writeJSON(w, http.StatusInternalServerError, envelopeError(
			errorCodeGenerateFailed, respMessageGenerateFailed,
		))
	case errors.Is(err, ErrValidation):
		h.writeJSON(w, http.StatusBadRequest, envelopeError(
			errorCodeValidation, respMessageValidation,
		))
	default:
		h.logger.ErrorContext(r.Context(), "create token", "error", err)
		h.writeJSON(w, http.StatusInternalServerError, envelopeError(
			errorCodeInternalError, respMessageInternalError,
		))
	}
}

func (h *Handler) writeJSON(
	w http.ResponseWriter,
	status int,
	body any,
) {
	w.Header().Set(headerContentType, contentTypeJSON)
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(body); err != nil {
		h.logger.Warn("write json response", "error", err)
	}
}

func (h *Handler) writeTriggerResponse(
	w http.ResponseWriter,
	r *http.Request,
	resp *TriggerResponse,
) {
	for k, v := range resp.ExtraHeaders {
		w.Header().Set(k, v)
	}
	if resp.ContentType != "" {
		w.Header().Set(headerContentType, resp.ContentType)
	}
	if resp.RedirectURL != "" {
		w.Header().Set(headerLocation, resp.RedirectURL)
		w.WriteHeader(resp.StatusCode)
		return
	}
	w.WriteHeader(resp.StatusCode)
	if len(resp.Body) > 0 {
		if _, err := w.Write(resp.Body); err != nil {
			h.logger.WarnContext(r.Context(), "write trigger body",
				"error", err)
		}
	}
}

func envelopeData(data any) map[string]any {
	return map[string]any{"success": true, "data": data}
}

func envelopeError(code, message string) map[string]any {
	return map[string]any{
		"success": false,
		"error": map[string]any{
			"code":    code,
			"message": message,
		},
	}
}

type ArtifactJSON struct {
	Kind             string `json:"kind"`
	URL              string `json:"url,omitempty"`
	DestinationURL   string `json:"destination_url,omitempty"`
	Filename         string `json:"filename,omitempty"`
	ContentType      string `json:"content_type,omitempty"`
	ContentB64       string `json:"content_b64,omitempty"`
	Content          string `json:"content,omitempty"`
	ConnectionString string `json:"connection_string,omitempty"`
}

func artifactToJSON(a Artifact) ArtifactJSON {
	out := ArtifactJSON{Kind: string(a.Kind)}
	switch a.Kind {
	case KindURL:
		out.URL = a.URL
		out.DestinationURL = a.DestinationURL
	case KindFile:
		out.Filename = a.Filename
		out.ContentType = a.ContentType
		out.ContentB64 = base64.StdEncoding.EncodeToString(a.Content)
	case KindText:
		out.Filename = a.Filename
		out.ContentType = a.ContentType
		out.Content = string(a.Content)
	case KindConnectionString:
		out.ConnectionString = a.ConnectionString
	}
	return out
}
