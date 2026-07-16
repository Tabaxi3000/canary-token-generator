-- 0004_add_slack_channel.sql

-- +goose Up
-- +goose StatementBegin
ALTER TABLE tokens
    ADD COLUMN slack_webhook_url TEXT;

ALTER TABLE tokens DROP CONSTRAINT chk_channel;
ALTER TABLE tokens ADD CONSTRAINT chk_channel
    CHECK (alert_channel IN ('telegram', 'webhook', 'slack'));

ALTER TABLE tokens ADD CONSTRAINT chk_slack_complete CHECK (
    alert_channel <> 'slack' OR slack_webhook_url IS NOT NULL
);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE tokens DROP CONSTRAINT IF EXISTS chk_slack_complete;
ALTER TABLE tokens DROP CONSTRAINT chk_channel;
ALTER TABLE tokens ADD CONSTRAINT chk_channel
    CHECK (alert_channel IN ('telegram', 'webhook'));
ALTER TABLE tokens DROP COLUMN IF EXISTS slack_webhook_url;
-- +goose StatementEnd
