-- 0005_add_webhook_secret.sql

-- +goose Up
-- +goose StatementBegin
ALTER TABLE tokens
    ADD COLUMN webhook_secret TEXT;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE tokens DROP COLUMN IF EXISTS webhook_secret;
-- +goose StatementEnd
