-- 0007_add_artifact_seed.sql

-- +goose Up
-- +goose StatementBegin
ALTER TABLE tokens
    ADD COLUMN artifact_seed BIGINT;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE tokens DROP COLUMN IF EXISTS artifact_seed;
-- +goose StatementEnd
