// repository.go

package event

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jmoiron/sqlx"
)

var ErrNotFound = errors.New("event not found")

const defaultListLimit = 20

type Repository struct {
	db *sqlx.DB
}

func NewRepository(db *sqlx.DB) *Repository {
	return &Repository{db: db}
}

const insertSQL = `
INSERT INTO events (
    token_id, source_ip, user_agent, referer,
    geo_country, geo_region, geo_city, geo_asn, geo_asn_org,
    extra, notify_status
) VALUES (
    :token_id, :source_ip, :user_agent, :referer,
    :geo_country, :geo_region, :geo_city, :geo_asn, :geo_asn_org,
    :extra, :notify_status
)
RETURNING id, triggered_at`

func (r *Repository) Insert(ctx context.Context, e *Event) error {
	if e.NotifyStatus == "" {
		e.NotifyStatus = NotifyPending
	}
	if len(e.Extra) == 0 {
		e.Extra = json.RawMessage(`{}`)
	}

	stmt, err := r.db.PrepareNamedContext(ctx, insertSQL)
	if err != nil {
		return fmt.Errorf("prepare insert event: %w", err)
	}
	defer func() {
		if cerr := stmt.Close(); cerr != nil {
			slog.WarnContext(ctx, "close prepared stmt",
				"op", "insert_event", "error", cerr)
		}
	}()

	if err := stmt.GetContext(ctx, e, e); err != nil {
		return fmt.Errorf("insert event: %w", err)
	}
	return nil
}

const selectColumns = `
    id, token_id, triggered_at,
    source_ip, user_agent, referer,
    geo_country, geo_region, geo_city, geo_asn, geo_asn_org,
    extra, notify_status, notified_at, retry_count, last_retry_at`

// Filter narrows an event listing. Zero-valued fields are ignored, so an
// empty Filter matches every event for the token.
type Filter struct {
	SourceIP     string
	Country      string
	NotifyStatus NotifyStatus
	Since        *time.Time
	Until        *time.Time
}

func (f Filter) Active() bool {
	return f.SourceIP != "" || f.Country != "" || f.NotifyStatus != "" ||
		f.Since != nil || f.Until != nil
}

// conditions returns SQL predicates (with `?` placeholders) and their args for
// the non-zero filter fields. The caller is responsible for Rebind-ing.
func (f Filter) conditions() ([]string, []any) {
	var conds []string
	var args []any
	if f.SourceIP != "" {
		conds = append(conds, "source_ip = ?::inet")
		args = append(args, f.SourceIP)
	}
	if f.Country != "" {
		conds = append(conds, "geo_country = ?")
		args = append(args, f.Country)
	}
	if f.NotifyStatus != "" {
		conds = append(conds, "notify_status = ?")
		args = append(args, string(f.NotifyStatus))
	}
	if f.Since != nil {
		conds = append(conds, "triggered_at >= ?")
		args = append(args, *f.Since)
	}
	if f.Until != nil {
		conds = append(conds, "triggered_at <= ?")
		args = append(args, *f.Until)
	}
	return conds, args
}

type ListOptions struct {
	Cursor int64
	Limit  int
	Filter Filter
}

type ListResult struct {
	Events     []Event
	NextCursor int64
	HasMore    bool
}

func (r *Repository) ListByToken(
	ctx context.Context, tokenID string, opts ListOptions,
) (ListResult, error) {
	if opts.Limit <= 0 {
		opts.Limit = defaultListLimit
	}

	conds := []string{"token_id = ?"}
	args := []any{tokenID}
	if opts.Cursor > 0 {
		conds = append(conds, "id < ?")
		args = append(args, opts.Cursor)
	}
	filterConds, filterArgs := opts.Filter.conditions()
	conds = append(conds, filterConds...)
	args = append(args, filterArgs...)
	args = append(args, opts.Limit+1)

	q := r.db.Rebind(`SELECT ` + selectColumns + `
            FROM events
           WHERE ` + strings.Join(conds, " AND ") + `
           ORDER BY id DESC
           LIMIT ?`)

	var events []Event
	if err := r.db.SelectContext(ctx, &events, q, args...); err != nil {
		return ListResult{}, fmt.Errorf("list events: %w", err)
	}

	hasMore := len(events) > opts.Limit
	if hasMore {
		events = events[:opts.Limit]
	}

	var next int64
	if hasMore && len(events) > 0 {
		next = events[len(events)-1].ID
	}

	return ListResult{
		Events:     events,
		NextCursor: next,
		HasMore:    hasMore,
	}, nil
}

// CountByTokenFiltered counts events for a token that match the filter.
func (r *Repository) CountByTokenFiltered(
	ctx context.Context, tokenID string, filter Filter,
) (int64, error) {
	conds := []string{"token_id = ?"}
	args := []any{tokenID}
	filterConds, filterArgs := filter.conditions()
	conds = append(conds, filterConds...)
	args = append(args, filterArgs...)

	q := r.db.Rebind(
		`SELECT COUNT(*) FROM events WHERE ` + strings.Join(conds, " AND "),
	)
	var n int64
	if err := r.db.GetContext(ctx, &n, q, args...); err != nil {
		return 0, fmt.Errorf("count filtered events: %w", err)
	}
	return n, nil
}

func (r *Repository) CountByToken(
	ctx context.Context,
	tokenID string,
) (int64, error) {
	var n int64
	err := r.db.GetContext(ctx, &n,
		`SELECT COUNT(*) FROM events WHERE token_id = $1`, tokenID)
	if err != nil {
		return 0, fmt.Errorf("count events: %w", err)
	}
	return n, nil
}

func (r *Repository) CountAll(ctx context.Context) (int64, error) {
	var n int64
	if err := r.db.GetContext(
		ctx,
		&n,
		`SELECT COUNT(*) FROM events`,
	); err != nil {
		return 0, fmt.Errorf("count events: %w", err)
	}
	return n, nil
}

func (r *Repository) AttachFingerprint(
	ctx context.Context,
	tokenID, sourceIP string,
	fingerprint json.RawMessage,
	window time.Duration,
) error {
	q := `
UPDATE events
   SET extra = extra || $3::jsonb
 WHERE id = (
     SELECT id FROM events
      WHERE token_id = $1
        AND source_ip = $2::inet
        AND triggered_at >= NOW() - $4::interval
      ORDER BY id DESC
      LIMIT 1
 )`
	res, err := r.db.ExecContext(
		ctx,
		q,
		tokenID,
		sourceIP,
		[]byte(fingerprint),
		fmt.Sprintf("%d milliseconds", window.Milliseconds()),
	)
	if err != nil {
		return fmt.Errorf("attach fingerprint: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("rows affected: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (r *Repository) UpdateNotifyStatus(
	ctx context.Context, eventID int64, status NotifyStatus, sentAt *time.Time,
) error {
	q := `
UPDATE events
   SET notify_status = $2, notified_at = $3
 WHERE id = $1`
	res, err := r.db.ExecContext(ctx, q, eventID, status, sentAt)
	if err != nil {
		return fmt.Errorf("update notify status: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("rows affected: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// PruneByPolicy deletes events that exceed each token's retention policy. A
// token keeps at most retention_event_count rows (falling back to
// defaultPerTokenLimit when NULL) and, when retention_max_age_seconds is set,
// drops anything older than that age. defaultPerTokenLimit must be positive.
// ListRetryable returns failed events that are due for another delivery
// attempt. Backoff grows with retry_count (1m, 5m, then 30m) and events that
// have reached maxRetries are excluded.
func (r *Repository) ListRetryable(
	ctx context.Context, maxRetries, limit int,
) ([]Event, error) {
	if limit <= 0 {
		limit = defaultListLimit
	}
	q := `SELECT ` + selectColumns + `
            FROM events
           WHERE notify_status = 'failed'
             AND notified_at IS NULL
             AND retry_count < $1
             AND COALESCE(last_retry_at, triggered_at) < NOW() - (
                 CASE
                     WHEN retry_count = 0 THEN interval '1 minute'
                     WHEN retry_count = 1 THEN interval '5 minutes'
                     ELSE interval '30 minutes'
                 END)
           ORDER BY id
           LIMIT $2`
	var events []Event
	if err := r.db.SelectContext(
		ctx, &events, q, maxRetries, limit,
	); err != nil {
		return nil, fmt.Errorf("list retryable events: %w", err)
	}
	return events, nil
}

// MarkRetryScheduled bumps the retry counter and flips the event to pending so
// the retry loop does not pick it up again while the delivery is in flight.
func (r *Repository) MarkRetryScheduled(
	ctx context.Context, eventID int64,
) error {
	res, err := r.db.ExecContext(ctx, `
        UPDATE events
           SET retry_count = retry_count + 1,
               last_retry_at = NOW(),
               notify_status = 'pending'
         WHERE id = $1`, eventID)
	if err != nil {
		return fmt.Errorf("mark retry scheduled: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("rows affected: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// ResetEventRetry clears the backoff counters for a failed event so the retry
// loop re-attempts it on its next pass. Scoped by token_id for ownership.
func (r *Repository) ResetEventRetry(
	ctx context.Context, tokenID string, eventID int64,
) error {
	res, err := r.db.ExecContext(ctx, `
        UPDATE events
           SET retry_count = 0,
               last_retry_at = NULL
         WHERE id = $1
           AND token_id = $2
           AND notify_status = 'failed'`, eventID, tokenID)
	if err != nil {
		return fmt.Errorf("reset event retry: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("rows affected: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (r *Repository) PruneByPolicy(
	ctx context.Context,
	defaultPerTokenLimit int,
) (int64, error) {
	if defaultPerTokenLimit <= 0 {
		return 0, errors.New("defaultPerTokenLimit must be positive")
	}
	q := `
WITH policy AS (
    SELECT id AS token_id,
           COALESCE(retention_event_count, $1) AS max_count,
           retention_max_age_seconds          AS max_age_seconds
      FROM tokens
),
ranked AS (
    SELECT e.id,
           e.token_id,
           e.triggered_at,
           row_number() OVER (
               PARTITION BY e.token_id ORDER BY e.triggered_at DESC
           ) AS rn
      FROM events e
)
DELETE FROM events
 WHERE id IN (
     SELECT r.id
       FROM ranked r
       JOIN policy p ON p.token_id = r.token_id
      WHERE (p.max_count > 0 AND r.rn > p.max_count)
         OR (p.max_age_seconds IS NOT NULL
             AND r.triggered_at
                 < NOW() - make_interval(secs => p.max_age_seconds))
 )`
	res, err := r.db.ExecContext(ctx, q, defaultPerTokenLimit)
	if err != nil {
		return 0, fmt.Errorf("prune events: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("rows affected: %w", err)
	}
	return n, nil
}

func (r *Repository) GetByID(ctx context.Context, id int64) (*Event, error) {
	var e Event
	q := `SELECT ` + selectColumns + ` FROM events WHERE id = $1`
	err := r.db.GetContext(ctx, &e, q, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get event by id: %w", err)
	}
	return &e, nil
}
