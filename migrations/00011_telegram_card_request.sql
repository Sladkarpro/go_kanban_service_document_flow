-- +goose Up
ALTER TABLE kanban_card ADD COLUMN telegram_request_key TEXT UNIQUE;

-- +goose Down
ALTER TABLE kanban_card DROP COLUMN telegram_request_key;
