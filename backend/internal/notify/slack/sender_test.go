// sender_test.go

package slack_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/canary-token-generator/backend/internal/event"
	"github.com/canary-token-generator/backend/internal/notify/slack"
)

const (
	testTokenID  = "toksl01abcde"
	testManageID = "abcd1111-2222-3333-4444-555555555555"
)

func sampleEvent() *event.Event {
	ua := "curl/8.4.0"
	city := "Toronto"
	country := "CA"
	asnOrg := "Test, Inc."
	return &event.Event{
		ID:          9,
		TokenID:     testTokenID,
		TriggeredAt: time.Date(2026, 5, 14, 12, 30, 0, 0, time.UTC),
		SourceIP:    "203.0.113.45",
		UserAgent:   &ua,
		GeoCity:     &city,
		GeoCountry:  &country,
		GeoASNOrg:   &asnOrg,
		Extra:       json.RawMessage(`{}`),
	}
}

func sampleInfo(webhookURL string) event.NotifyInfo {
	return event.NotifyInfo{
		TokenID:         testTokenID,
		ManageID:        testManageID,
		Type:            "envfile",
		Memo:            "prod-creds",
		AlertChannel:    "slack",
		SlackWebhookURL: webhookURL,
	}
}

type capture struct {
	calls    atomic.Int32
	lastBody atomic.Value
	lastCT   atomic.Value
}

func newCaptureServer(
	t *testing.T,
	handler http.HandlerFunc,
) (*httptest.Server, *capture) {
	t.Helper()
	c := &capture{}
	srv := httptest.NewServer(
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c.calls.Add(1)
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Logf("read body: %v", err)
				return
			}
			c.lastBody.Store(body)
			c.lastCT.Store(r.Header.Get("Content-Type"))
			handler(w, r)
		}),
	)
	t.Cleanup(srv.Close)
	return srv, c
}

func loadBody(t *testing.T, c *capture) []byte {
	t.Helper()
	raw, ok := c.lastBody.Load().([]byte)
	require.True(t, ok, "no body captured")
	return raw
}

func newSender(t *testing.T, opts ...slack.Option) *slack.Sender {
	t.Helper()
	return slack.NewSender(slack.Config{
		ManageURL:     "https://canary.example.com",
		AllowInsecure: true,
	}, opts...)
}

func TestSender_Channel(t *testing.T) {
	t.Parallel()
	require.Equal(t, "slack", newSender(t).Channel())
}

func TestSender_Send_PostsToProvidedURL(t *testing.T) {
	t.Parallel()
	srv, cap := newCaptureServer(
		t,
		func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, "ok")
		},
	)
	s := newSender(t)
	require.NoError(
		t,
		s.Send(context.Background(), sampleInfo(srv.URL), sampleEvent()),
	)
	require.Equal(t, int32(1), cap.calls.Load())
	require.Equal(t, "application/json", cap.lastCT.Load())
}

func TestSender_Send_AttachmentShape(t *testing.T) {
	t.Parallel()
	srv, cap := newCaptureServer(
		t,
		func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, "ok")
		},
	)
	s := newSender(t)
	require.NoError(
		t,
		s.Send(context.Background(), sampleInfo(srv.URL), sampleEvent()),
	)

	var payload struct {
		Attachments []struct {
			Color    string `json:"color"`
			Fallback string `json:"fallback"`
			Title    string `json:"title"`
			Footer   string `json:"footer"`
			TS       int64  `json:"ts"`
			Fields   []struct {
				Title string `json:"title"`
				Value string `json:"value"`
				Short bool   `json:"short"`
			} `json:"fields"`
			Actions []struct {
				Type string `json:"type"`
				Text string `json:"text"`
				URL  string `json:"url"`
			} `json:"actions"`
		} `json:"attachments"`
	}
	require.NoError(t, json.Unmarshal(loadBody(t, cap), &payload))
	require.Len(t, payload.Attachments, 1)

	att := payload.Attachments[0]
	require.NotEmpty(t, att.Color)
	require.Contains(t, att.Fallback, "prod-creds")
	require.Contains(t, att.Title, "prod-creds")
	require.Equal(t, "Canary Token Generator", att.Footer)
	require.NotZero(t, att.TS)

	byTitle := map[string]string{}
	for _, f := range att.Fields {
		byTitle[f.Title] = f.Value
	}
	require.Equal(t, "envfile", byTitle["Type"])
	require.Equal(t, "203.0.113.45", byTitle["Source IP"])
	require.Equal(t, "Toronto, CA", byTitle["Location"])

	require.Len(t, att.Actions, 1)
	require.Equal(
		t,
		"https://canary.example.com/m/"+testManageID,
		att.Actions[0].URL,
	)
}

func TestSender_Send_EmptyURLUsesDefault(t *testing.T) {
	t.Parallel()
	srv, cap := newCaptureServer(
		t,
		func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, "ok")
		},
	)
	s := slack.NewSender(slack.Config{
		ManageURL:         "https://canary.example.com",
		DefaultWebhookURL: srv.URL,
		AllowInsecure:     true,
	})
	require.NoError(
		t,
		s.Send(context.Background(), sampleInfo(""), sampleEvent()),
	)
	require.Equal(t, int32(1), cap.calls.Load())
}

func TestSender_Send_NoURLNoDefaultReturnsConfigErr(t *testing.T) {
	t.Parallel()
	s := newSender(t)
	err := s.Send(context.Background(), sampleInfo(""), sampleEvent())
	require.ErrorIs(t, err, slack.ErrChannelNotConfigured)
}

func TestSender_Validate_RequiresHTTPSAndSlackHost(t *testing.T) {
	t.Parallel()
	s := slack.NewSender(slack.Config{ManageURL: "https://canary.example.com"})
	bad := []string{
		"http://hooks.slack.com/services/x",   // not https
		"https://evil.example.com/services/x", // not slack host
		"https://user:pass@hooks.slack.com/x", // userinfo
		"not-a-url",
	}
	for _, raw := range bad {
		require.ErrorIs(
			t, s.Validate(raw), slack.ErrInvalidWebhookURL, "url=%s", raw,
		)
	}
	require.NoError(
		t,
		s.Validate("https://hooks.slack.com/services/T000/B000/xxxxxxxx"),
	)
}

func TestSender_Send_PermanentOn4xx(t *testing.T) {
	t.Parallel()
	var attempts atomic.Int32
	srv := httptest.NewServer(
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			attempts.Add(1)
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, "invalid_payload")
		}),
	)
	t.Cleanup(srv.Close)
	s := newSender(t,
		slack.WithMaxTries(5),
		slack.WithInitialInterval(5*time.Millisecond),
	)
	err := s.Send(context.Background(), sampleInfo(srv.URL), sampleEvent())
	require.Error(t, err)
	require.Equal(t, int32(1), attempts.Load())
}

func TestSender_Send_RetriesOn5xxThenSucceeds(t *testing.T) {
	t.Parallel()
	var attempts atomic.Int32
	srv := httptest.NewServer(
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if attempts.Add(1) == 1 {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			_, _ = io.WriteString(w, "ok")
		}),
	)
	t.Cleanup(srv.Close)
	s := newSender(t,
		slack.WithMaxTries(3),
		slack.WithMaxElapsed(2*time.Second),
		slack.WithInitialInterval(5*time.Millisecond),
	)
	require.NoError(
		t,
		s.Send(context.Background(), sampleInfo(srv.URL), sampleEvent()),
	)
	require.Equal(t, int32(2), attempts.Load())
}
