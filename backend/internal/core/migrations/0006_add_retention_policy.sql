-- 0006_add_retention_policy.sql

-- +goose Up
-- +goose StatementBegin
ALTER TABLE tokens
    ADD COLUMN retention_event_count     INT,
    ADD COLUMN retention_max_age_seconds INT;

ALTER TABLE tokens ADD CONSTRAINT chk_retention_event_count
    CHECK (retention_event_count IS NULL OR retention_event_count > 0);
ALTER TABLE tokens ADD CONSTRAINT chk_retention_max_age_seconds
    CHECK (retention_max_age_seconds IS NULL OR retention_max_age_seconds > 0);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE tokens DROP CONSTRAINT IF EXISTS chk_retention_max_age_seconds;
ALTER TABLE tokens DROP CONSTRAINT IF EXISTS chk_retention_event_count;
ALTER TABLE tokens DROP COLUMN IF EXISTS retention_max_age_seconds;
ALTER TABLE tokens DROP COLUMN IF EXISTS retention_event_count;
-- +goose StatementEnd
