// sender.go

package slack

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/cenkalti/backoff/v5"

	"github.com/canary-token-generator/backend/internal/event"
)

const (
	Channel = "slack"

	defaultMaxTries        = 3
	defaultMaxElapsed      = 30 * time.Second
	defaultInitialInterval = 500 * time.Millisecond
	defaultOverallTimeout  = 10 * time.Second
	defaultDialTimeout     = 5 * time.Second

	contentTypeJSON = "application/json"

	colorAlert      = "#d7263d"
	uaTruncateRunes = 120

	slackHost       = "hooks.slack.com"
	slackHostSuffix = ".slack.com"
)

var (
	ErrChannelNotConfigured = errors.New(
		"slack: incoming webhook URL not configured",
	)
	ErrInvalidWebhookURL = errors.New("slack: invalid incoming webhook url")
	ErrSlackAPI          = errors.New("slack: api error")
)

type Config struct {
	ManageURL         string
	DefaultWebhookURL string
	HTTPClient        *http.Client
	MaxTries          uint
	MaxElapsed        time.Duration
	InitialInterval   time.Duration
	// AllowInsecure relaxes the https + *.slack.com host requirement.
	// Intended for tests against httptest servers only.
	AllowInsecure bool
}

type Option func(*Config)

func WithMaxTries(n uint) Option { return func(c *Config) { c.MaxTries = n } }

func WithMaxElapsed(d time.Duration) Option {
	return func(c *Config) { c.MaxElapsed = d }
}

func WithInitialInterval(d time.Duration) Option {
	return func(c *Config) { c.InitialInterval = d }
}

func WithHTTPClient(client *http.Client) Option {
	return func(c *Config) { c.HTTPClient = client }
}

type Sender struct {
	manageURL         string
	defaultWebhookURL string
	httpClient        *http.Client
	maxTries          uint
	maxElapsed        time.Duration
	initialInterval   time.Duration
	allowInsecure     bool
}

func NewSender(cfg Config, opts ...Option) *Sender {
	for _, o := range opts {
		o(&cfg)
	}
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = defaultHTTPClient()
	}
	if cfg.MaxTries == 0 {
		cfg.MaxTries = defaultMaxTries
	}
	if cfg.MaxElapsed == 0 {
		cfg.MaxElapsed = defaultMaxElapsed
	}
	if cfg.InitialInterval == 0 {
		cfg.InitialInterval = defaultInitialInterval
	}
	return &Sender{
		manageURL:         strings.TrimRight(cfg.ManageURL, "/"),
		defaultWebhookURL: strings.TrimSpace(cfg.DefaultWebhookURL),
		httpClient:        cfg.HTTPClient,
		maxTries:          cfg.MaxTries,
		maxElapsed:        cfg.MaxElapsed,
		initialInterval:   cfg.InitialInterval,
		allowInsecure:     cfg.AllowInsecure,
	}
}

func defaultHTTPClient() *http.Client {
	dialer := &net.Dialer{Timeout: defaultDialTimeout}
	return &http.Client{
		Timeout: defaultOverallTimeout,
		Transport: &http.Transport{
			DialContext:           dialer.DialContext,
			TLSHandshakeTimeout:   defaultDialTimeout,
			ResponseHeaderTimeout: defaultOverallTimeout,
			ExpectContinueTimeout: time.Second,
			IdleConnTimeout:       30 * time.Second,
		},
	}
}

func (s *Sender) Channel() string { return Channel }

func (s *Sender) Validate(raw string) error {
	return validateWebhookURL(raw, s.allowInsecure)
}

func (s *Sender) Send(
	ctx context.Context,
	info event.NotifyInfo,
	evt *event.Event,
) error {
	endpoint := strings.TrimSpace(info.SlackWebhookURL)
	if endpoint == "" {
		endpoint = s.defaultWebhookURL
	}
	if endpoint == "" {
		return ErrChannelNotConfigured
	}
	if err := validateWebhookURL(endpoint, s.allowInsecure); err != nil {
		return err
	}

	body, err := json.Marshal(buildMessage(info, evt, s.manageURL))
	if err != nil {
		return fmt.Errorf("slack: marshal message: %w", err)
	}

	expBackoff := backoff.NewExponentialBackOff()
	expBackoff.InitialInterval = s.initialInterval
	expBackoff.MaxInterval = 5 * time.Second

	_, err = backoff.Retry(
		ctx,
		func() (struct{}, error) {
			return struct{}{}, s.doRequest(ctx, endpoint, body)
		},
		backoff.WithBackOff(expBackoff),
		backoff.WithMaxTries(s.maxTries),
		backoff.WithMaxElapsedTime(s.maxElapsed),
	)
	return err
}

func (s *Sender) doRequest(
	ctx context.Context,
	endpoint string,
	body []byte,
) error {
	req, err := http.NewRequestWithContext(
		ctx,
		http.MethodPost,
		endpoint,
		bytes.NewReader(body),
	)
	if err != nil {
		return backoff.Permanent(
			fmt.Errorf("slack: build request: %w", err),
		)
	}
	req.Header.Set("Content-Type", contentTypeJSON)

	resp, err := s.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("slack: do request: %w", err)
	}
	defer func() {
		if cErr := resp.Body.Close(); cErr != nil {
			slog.WarnContext(ctx, "slack: close body", "error", cErr)
		}
	}()

	respBody, rErr := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if rErr != nil {
		slog.WarnContext(ctx, "slack: read body", "error", rErr)
	}

	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return nil
	case resp.StatusCode >= 400 && resp.StatusCode < 500:
		return backoff.Permanent(fmt.Errorf(
			"%w: status=%d body=%s",
			ErrSlackAPI, resp.StatusCode, string(respBody),
		))
	default:
		return fmt.Errorf(
			"%w: status=%d body=%s",
			ErrSlackAPI, resp.StatusCode, string(respBody),
		)
	}
}

func validateWebhookURL(raw string, allowInsecure bool) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return fmt.Errorf("%w: parse: %w", ErrInvalidWebhookURL, err)
	}
	scheme := strings.ToLower(u.Scheme)
	if u.Host == "" {
		return fmt.Errorf("%w: missing host", ErrInvalidWebhookURL)
	}
	if u.User != nil {
		return fmt.Errorf("%w: userinfo not allowed", ErrInvalidWebhookURL)
	}
	if allowInsecure {
		if scheme != "http" && scheme != "https" {
			return fmt.Errorf(
				"%w: scheme must be http or https", ErrInvalidWebhookURL,
			)
		}
		return nil
	}
	if scheme != "https" {
		return fmt.Errorf("%w: scheme must be https", ErrInvalidWebhookURL)
	}
	host := strings.ToLower(u.Hostname())
	if host != slackHost && !strings.HasSuffix(host, slackHostSuffix) {
		return fmt.Errorf(
			"%w: host must be a slack.com incoming webhook, got %q",
			ErrInvalidWebhookURL, u.Hostname(),
		)
	}
	return nil
}

type message struct {
	Attachments []attachment `json:"attachments"`
}

type attachment struct {
	Color    string   `json:"color"`
	Fallback string   `json:"fallback"`
	Title    string   `json:"title"`
	Fields   []field  `json:"fields"`
	Footer   string   `json:"footer"`
	TS       int64    `json:"ts"`
	Actions  []action `json:"actions,omitempty"`
}

type field struct {
	Title string `json:"title"`
	Value string `json:"value"`
	Short bool   `json:"short"`
}

type action struct {
	Type string `json:"type"`
	Text string `json:"text"`
	URL  string `json:"url"`
}

func buildMessage(
	info event.NotifyInfo,
	evt *event.Event,
	manageURL string,
) message {
	fields := []field{
		{Title: "Type", Value: orDash(info.Type), Short: true},
		{Title: "Source IP", Value: orDash(evt.SourceIP), Short: true},
		{
			Title: "Time",
			Value: evt.TriggeredAt.UTC().Format(time.RFC3339),
			Short: true,
		},
	}
	if loc := formatGeo(evt); loc != "" {
		fields = append(fields, field{
			Title: "Location", Value: loc, Short: true,
		})
	}
	if org := derefStr(evt.GeoASNOrg); org != "" {
		fields = append(fields, field{
			Title: "Network", Value: org, Short: true,
		})
	}
	if ua := derefStr(evt.UserAgent); ua != "" {
		fields = append(fields, field{
			Title: "User-Agent",
			Value: truncateRunes(ua, uaTruncateRunes),
			Short: false,
		})
	}

	memo := info.Memo
	if memo == "" {
		memo = "(no memo)"
	}
	att := attachment{
		Color:    colorAlert,
		Fallback: "Canary triggered: " + memo,
		Title:    "🚨 Canary triggered: " + memo,
		Fields:   fields,
		Footer:   "Canary Token Generator",
		TS:       evt.TriggeredAt.UTC().Unix(),
	}
	if link := manageLink(manageURL, info.ManageID); link != "" {
		att.Actions = []action{{
			Type: "button",
			Text: "View event timeline",
			URL:  link,
		}}
	}
	return message{Attachments: []attachment{att}}
}

func formatGeo(evt *event.Event) string {
	city := derefStr(evt.GeoCity)
	country := derefStr(evt.GeoCountry)
	switch {
	case city != "" && country != "":
		return city + ", " + country
	case country != "":
		return country
	case city != "":
		return city
	}
	return ""
}

func manageLink(base, id string) string {
	if base == "" || id == "" {
		return ""
	}
	return base + "/m/" + id
}

func orDash(s string) string {
	if s == "" {
		return "—"
	}
	return s
}

func derefStr(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes])
}
