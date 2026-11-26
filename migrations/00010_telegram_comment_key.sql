-- +goose Up
ALTER TABLE kanban_card_comment ADD COLUMN telegram_request_key TEXT UNIQUE;

-- +goose Down
ALTER TABLE kanban_card_comment DROP COLUMN telegram_request_key;
