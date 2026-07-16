-- 0008_add_event_retry.sql

-- +goose Up
-- +goose StatementBegin
ALTER TABLE events
    ADD COLUMN retry_count   INT         NOT NULL DEFAULT 0,
    ADD COLUMN last_retry_at TIMESTAMPTZ;

CREATE INDEX idx_events_notify_failed
    ON events(notify_status) WHERE notify_status = 'failed';
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP INDEX IF EXISTS idx_events_notify_failed;
ALTER TABLE events DROP COLUMN IF EXISTS last_retry_at;
ALTER TABLE events DROP COLUMN IF EXISTS retry_count;
-- +goose StatementEnd
