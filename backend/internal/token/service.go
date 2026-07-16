// service.go

package token

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strings"

	"github.com/go-playground/validator/v10"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
)

const (
	tokenIDAlphabet = "abcdefghijklmnopqrstuvwxyz0123456789"
	tokenIDLength   = 12

	metadataDestinationURL = "destination_url"
	metadataIncludeKeys    = "include_keys"

	pgUniqueViolationCode = "23505"
	maxTokenIDAttempts    = 5
)

var (
	ErrInvalidDestinationURL = errors.New(
		"token: slowredirect requires metadata.destination_url",
	)
	ErrInvalidIncludeKeys = errors.New(
		"token: envfile metadata.include_keys must be a subset of {aws,stripe,github,db}",
	)
	ErrUnknownGeneratorType = errors.New(
		"token: no generator registered for this type",
	)
	ErrGenerateFailed = errors.New("token: artifact generation failed")
	ErrValidation     = errors.New("token: request validation failed")
	ErrSecretNotApplicable = errors.New(
		"token: webhook secret only applies to the webhook alert channel",
	)
)

const webhookSecretBytes = 32

var allowedIncludeKeys = map[string]struct{}{
	"aws": {}, "stripe": {}, "github": {}, "db": {},
}

type ServiceRepository interface {
	Insert(ctx context.Context, t *Token) error
	GetByID(ctx context.Context, id string) (*Token, error)
	GetByManageID(ctx context.Context, manageID string) (*Token, error)
	DeleteByManageID(ctx context.Context, manageID string) error
	IncrementTriggerCount(ctx context.Context, id string) error
	RotateWebhookSecret(ctx context.Context, manageID, secret string) error
}

type Registry interface {
	Get(t Type) (Generator, bool)
}

type MapRegistry map[Type]Generator

func (m MapRegistry) Get(t Type) (Generator, bool) {
	g, ok := m[t]
	return g, ok
}

type ServiceConfig struct {
	BaseURL         string
	ManageURL       string
	HardenArtifacts bool
}

type Service struct {
	repo            ServiceRepository
	registry        Registry
	validate        *validator.Validate
	baseURL         string
	manageURL       string
	hardenArtifacts bool
}

func NewService(
	repo ServiceRepository,
	reg Registry,
	cfg ServiceConfig,
) *Service {
	return &Service{
		repo:            repo,
		registry:        reg,
		validate:        validator.New(),
		baseURL:         strings.TrimRight(cfg.BaseURL, "/"),
		manageURL:       strings.TrimRight(cfg.ManageURL, "/"),
		hardenArtifacts: cfg.HardenArtifacts,
	}
}

func (s *Service) shouldHarden(override *bool) bool {
	if override != nil {
		return *override
	}
	return s.hardenArtifacts
}

func (s *Service) Create(
	ctx context.Context,
	req CreateRequest,
	createdFP, createdIP string,
) (*Token, Artifact, error) {
	if err := s.validate.Struct(req); err != nil {
		return nil, Artifact{}, fmt.Errorf(
			"%w: %w", ErrValidation, err,
		)
	}
	if err := validateTypeMetadata(req.Type, req.Metadata); err != nil {
		return nil, Artifact{}, err
	}

	gen, ok := s.registry.Get(req.Type)
	if !ok {
		return nil, Artifact{}, fmt.Errorf(
			"%w: %s", ErrUnknownGeneratorType, req.Type,
		)
	}

	manageID := uuid.NewString()
	tok := &Token{
		ManageID:     manageID,
		Type:         req.Type,
		Memo:         req.Memo,
		Filename:     filenamePointer(req.Filename),
		AlertChannel: req.AlertChannel,
		TelegramBot:     optionalString(req.TelegramBot),
		TelegramChat:    optionalString(req.TelegramChat),
		WebhookURL:      optionalString(req.WebhookURL),
		SlackWebhookURL: optionalString(req.SlackWebhookURL),
		CreatedIP:    createdIP,
		CreatedFP:    createdFP,
		Enabled:      true,
		Metadata:     normalizeMetadata(req.Metadata),
		RetentionEventCount:    req.RetentionEventCount,
		RetentionMaxAgeSeconds: req.RetentionMaxAgeSeconds,
	}

	if tok.AlertChannel == ChannelWebhook {
		secret, err := generateWebhookSecret()
		if err != nil {
			return nil, Artifact{}, fmt.Errorf(
				"generate webhook secret: %w", err,
			)
		}
		tok.WebhookSecret = &secret
	}

	if s.shouldHarden(req.Harden) {
		seed, err := generateSeed()
		if err != nil {
			return nil, Artifact{}, fmt.Errorf(
				"generate artifact seed: %w", err,
			)
		}
		tok.ArtifactSeed = &seed
	}

	var (
		art       Artifact
		insertErr error
	)
	for attempt := range maxTokenIDAttempts {
		id, err := generateTokenID()
		if err != nil {
			return nil, Artifact{}, fmt.Errorf(
				"generate id (attempt %d): %w", attempt, err,
			)
		}
		tok.ID = id

		art, err = gen.Generate(ctx, tok, s.baseURL)
		if err != nil {
			return nil, Artifact{}, fmt.Errorf(
				"%w: %w", ErrGenerateFailed, err,
			)
		}

		insertErr = s.repo.Insert(ctx, tok)
		if insertErr == nil {
			return tok, art, nil
		}
		if !isUniqueViolation(insertErr) {
			return nil, Artifact{}, fmt.Errorf(
				"persist token: %w", insertErr,
			)
		}
	}
	return nil, Artifact{}, fmt.Errorf(
		"persist token after %d id-collision retries: %w",
		maxTokenIDAttempts, insertErr,
	)
}

// BulkResult is the per-row outcome of a BulkCreate call. Err is nil on
// success; Token/Artifact are only meaningful when Err is nil.
type BulkResult struct {
	Index    int
	Token    *Token
	Artifact Artifact
	Err      error
}

// BulkCreate creates each request independently and returns a per-row result.
// It never aborts the batch on a single failure (best-effort semantics).
func (s *Service) BulkCreate(
	ctx context.Context,
	reqs []CreateRequest,
	createdFP, createdIP string,
) []BulkResult {
	results := make([]BulkResult, len(reqs))
	for i := range reqs {
		tok, art, err := s.Create(ctx, reqs[i], createdFP, createdIP)
		results[i] = BulkResult{Index: i, Token: tok, Artifact: art, Err: err}
	}
	return results
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == pgUniqueViolationCode
}

func (s *Service) GetByID(
	ctx context.Context,
	id string,
) (*Token, error) {
	tok, err := s.repo.GetByID(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return tok, nil
}

func (s *Service) GetByManageID(
	ctx context.Context,
	manageID string,
) (*Token, error) {
	tok, err := s.repo.GetByManageID(ctx, manageID)
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return tok, nil
}

func (s *Service) IncrementTriggerCount(
	ctx context.Context,
	id string,
) error {
	return s.repo.IncrementTriggerCount(ctx, id)
}

func (s *Service) DeleteByManageID(
	ctx context.Context,
	manageID string,
) error {
	return s.repo.DeleteByManageID(ctx, manageID)
}

// RotateWebhookSecret issues a fresh HMAC secret for a webhook-channel token
// and returns the new plaintext secret exactly once. A nil token means the
// manage ID was not found; ErrSecretNotApplicable means the token does not use
// the webhook channel.
func (s *Service) RotateWebhookSecret(
	ctx context.Context,
	manageID string,
) (string, *Token, error) {
	tok, err := s.GetByManageID(ctx, manageID)
	if err != nil {
		return "", nil, err
	}
	if tok == nil {
		return "", nil, nil
	}
	if tok.AlertChannel != ChannelWebhook {
		return "", tok, ErrSecretNotApplicable
	}
	secret, err := generateWebhookSecret()
	if err != nil {
		return "", nil, fmt.Errorf("generate webhook secret: %w", err)
	}
	if err := s.repo.RotateWebhookSecret(ctx, manageID, secret); err != nil {
		return "", nil, fmt.Errorf("rotate webhook secret: %w", err)
	}
	stored := secret
	tok.WebhookSecret = &stored
	return secret, tok, nil
}

func (s *Service) TriggerURL(id string) string {
	return s.baseURL + "/c/" + id
}

func (s *Service) ManageURL(manageID string) string {
	return s.manageURL + "/m/" + manageID
}

func (s *Service) Generator(t Type) (Generator, bool) {
	return s.registry.Get(t)
}

func validateTypeMetadata(t Type, metadata json.RawMessage) error {
	switch t {
	case TypeSlowRedirect:
		return validateSlowredirectMetadata(metadata)
	case TypeEnvfile:
		return validateEnvfileMetadata(metadata)
	case TypeWebbug, TypeDocx, TypePDF, TypeKubeconfig, TypeMySQL:
		return nil
	}
	return nil
}

func validateSlowredirectMetadata(metadata json.RawMessage) error {
	if len(metadata) == 0 {
		return ErrInvalidDestinationURL
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(metadata, &m); err != nil {
		return fmt.Errorf(
			"parse metadata: %w (slowredirect: %w)",
			err, ErrInvalidDestinationURL,
		)
	}
	raw, ok := m[metadataDestinationURL]
	if !ok {
		return ErrInvalidDestinationURL
	}
	var dest string
	if err := json.Unmarshal(raw, &dest); err != nil {
		return ErrInvalidDestinationURL
	}
	dest = strings.TrimSpace(dest)
	if dest == "" {
		return ErrInvalidDestinationURL
	}
	low := strings.ToLower(dest)
	if !strings.HasPrefix(low, "http://") &&
		!strings.HasPrefix(low, "https://") {
		return ErrInvalidDestinationURL
	}
	return nil
}

func validateEnvfileMetadata(metadata json.RawMessage) error {
	if len(metadata) == 0 {
		return nil
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(metadata, &m); err != nil {
		return fmt.Errorf("envfile metadata: %w", err)
	}
	raw, ok := m[metadataIncludeKeys]
	if !ok {
		return nil
	}
	var keys []string
	if err := json.Unmarshal(raw, &keys); err != nil {
		return ErrInvalidIncludeKeys
	}
	for _, k := range keys {
		if _, ok := allowedIncludeKeys[k]; !ok {
			return fmt.Errorf("%w: %q", ErrInvalidIncludeKeys, k)
		}
	}
	return nil
}

func generateTokenID() (string, error) {
	out := make([]byte, tokenIDLength)
	bigLen := big.NewInt(int64(len(tokenIDAlphabet)))
	for i := range out {
		idx, err := rand.Int(rand.Reader, bigLen)
		if err != nil {
			return "", fmt.Errorf("rand: %w", err)
		}
		out[i] = tokenIDAlphabet[idx.Int64()]
	}
	return string(out), nil
}

func generateSeed() (int64, error) {
	buf := make([]byte, 8)
	if _, err := rand.Read(buf); err != nil {
		return 0, fmt.Errorf("rand: %w", err)
	}
	seed := int64(binary.BigEndian.Uint64(buf) >> 1) // force non-negative
	if seed == 0 {
		seed = 1
	}
	return seed, nil
}

func generateWebhookSecret() (string, error) {
	buf := make([]byte, webhookSecretBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("rand: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func filenamePointer(s string) *string {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	return &s
}

func optionalString(s string) *string {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	return &s
}

func normalizeMetadata(metadata json.RawMessage) json.RawMessage {
	if len(metadata) == 0 {
		return json.RawMessage(`{}`)
	}
	return metadata
}
