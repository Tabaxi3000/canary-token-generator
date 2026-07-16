// contract.go

package event

import (
	"context"
	"time"
)

type NotifyInfo struct {
	TokenID         string
	ManageID        string
	Type            string
	Memo            string
	AlertChannel    string
	TelegramBot     string
	TelegramChat    string
	WebhookURL      string
	WebhookSecret   string
	SlackWebhookURL string
}

type Notifier interface {
	Notify(info NotifyInfo, evt *Event)
}

type TokenIncrementer interface {
	IncrementTriggerCount(ctx context.Context, id string) error
}

// NotifyInfoLookup reconstructs the NotifyInfo for a token so the retry loop
// can re-queue a stored event. Implemented in the composition root (which can
// import the token package) to avoid an event->token import cycle.
type NotifyInfoLookup interface {
	NotifyInfoByTokenID(
		ctx context.Context,
		tokenID string,
	) (NotifyInfo, bool, error)
}

type Store interface {
	Insert(ctx context.Context, e *Event) error
	UpdateNotifyStatus(
		ctx context.Context,
		eventID int64,
		status NotifyStatus,
		sentAt *time.Time,
	) error
	PruneByPolicy(ctx context.Context, defaultPerTokenLimit int) (int64, error)
	ListRetryable(
		ctx context.Context,
		maxRetries, limit int,
	) ([]Event, error)
	MarkRetryScheduled(ctx context.Context, eventID int64) error
}
