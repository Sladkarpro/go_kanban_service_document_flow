package app

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"go_kanban_service/internal/dto"
	"go_kanban_service/internal/helper"
	"go_kanban_service/internal/middleware"
	"go_kanban_service/internal/repository"
	"go_kanban_service/internal/service"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const telegramPageSize = 8

const telegramBoardAccess = `
	FROM kanban_board b JOIN kanban_project p ON p.id = b.kanban_project_id
	WHERE p.deleted_at IS NULL AND b.deleted_at IS NULL AND b.archived_at IS NULL
	  AND (p.owner_id = $1 OR EXISTS (
		SELECT 1 FROM kanban_project_user m WHERE m.kanban_project_id = p.id
		  AND m.user_id = $1 AND m.role IN ('KANBAN_EDITOR', 'KANBAN_ADMIN')
	  ))`

func telegramDestinations(db *pgxpool.Pool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		boardID, boardOK := telegramOptionalNumber(q.Get("board"))
		columnID, columnOK := telegramOptionalNumber(q.Get("column"))
		offset, offsetOK := telegramOptionalNumber(q.Get("offset"))
		if !boardOK || !columnOK || !offsetOK || offset > 100000 || (columnID > 0 && boardID == 0) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		user, _ := middleware.GetUser(r.Context())
		var rows pgx.Rows
		var err error
		if boardID == 0 {
			rows, err = db.Query(r.Context(), `SELECT b.id, b.title, p.name `+telegramBoardAccess+`
				AND EXISTS (SELECT 1 FROM kanban_column c WHERE c.board_id = b.id AND c.deleted_at IS NULL)
				ORDER BY p.name, p.id, b.position, b.id LIMIT $2 OFFSET $3`, user.ID, telegramPageSize+1, offset)
		} else {
			rows, err = db.Query(r.Context(), `SELECT c.id, c.title, permitted.title
				FROM kanban_column c JOIN (SELECT b.id,b.title `+telegramBoardAccess+` AND b.id = $2) permitted
				ON permitted.id = c.board_id
				WHERE c.deleted_at IS NULL AND ($3::bigint = 0 OR c.id = $3)
				ORDER BY c.position, c.id LIMIT $4 OFFSET $5`, user.ID, boardID, columnID, telegramPageSize+1, offset)
		}
		if err != nil {
			helper.WriteError(w, err)
			return
		}
		defer rows.Close()
		type destination struct {
			ID    int64  `json:"id"`
			Title string `json:"title"`
			Group string `json:"group"`
		}
		entries := make([]destination, 0, telegramPageSize+1)
		for rows.Next() {
			var entry destination
			if err := rows.Scan(&entry.ID, &entry.Title, &entry.Group); err != nil {
				helper.WriteError(w, err)
				return
			}
			entries = append(entries, entry)
		}
		if err := rows.Err(); err != nil {
			helper.WriteError(w, err)
			return
		}
		more := len(entries) > telegramPageSize
		if more {
			entries = entries[:telegramPageSize]
		}
		helper.WriteJSON(w, http.StatusOK, map[string]any{"items": entries, "more": more})
	}
}

func telegramOptionalNumber(value string) (int64, bool) {
	if value == "" {
		return 0, true
	}
	number, err := strconv.ParseInt(value, 10, 64)
	return number, err == nil && number >= 0
}

func telegramCreateCard(db *pgxpool.Pool, permissions *service.PermissionService, cards *service.CardService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Title       string     `json:"title"`
			BoardID     int64      `json:"boardId"`
			ColumnID    int64      `json:"columnId"`
			AssigneeID  int64      `json:"assigneeId"`
			Key         string     `json:"key"`
			Description *string    `json:"description"`
			DueDate     *time.Time `json:"dueDate"`
			Priority    *string    `json:"priority"`
		}
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10))
		dec.DisallowUnknownFields()
		if dec.Decode(&req) != nil || dec.Decode(new(any)) != io.EOF || req.BoardID <= 0 ||
			req.ColumnID <= 0 || req.AssigneeID < 0 || !telegramRequestKey.MatchString(req.Key) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		req.Title = strings.TrimSpace(req.Title)
		if req.Title == "" || utf8.RuneCountInString(req.Title) > 500 || strings.ContainsRune(req.Title, 0) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if req.Description != nil && (utf8.RuneCountInString(*req.Description) > 4000 || strings.ContainsRune(*req.Description, 0)) ||
			req.Priority != nil && *req.Priority != "low" && *req.Priority != "medium" && *req.Priority != "high" ||
			req.DueDate != nil && req.DueDate.Year() < 1 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		ctx := r.Context()
		acc, err := permissions.RequireColumnRole(ctx, req.ColumnID, service.RoleEditor)
		if err != nil {
			helper.WriteError(w, err)
			return
		}
		if acc.BoardID != req.BoardID {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		user, _ := middleware.GetUser(ctx)
		var cardID int64
		find := func() error {
			return db.QueryRow(ctx, `SELECT id FROM kanban_card WHERE telegram_request_key = $1 AND created_by_id = $2 AND deleted_at IS NULL`,
				req.Key, user.ID).Scan(&cardID)
		}
		err = find()
		if errors.Is(err, pgx.ErrNoRows) {
			created, createErr := cards.CreateTelegramCard(ctx, dto.CreateCardRequest{
				Title: req.Title, ColumnID: &req.ColumnID, Description: req.Description,
				DueDate: req.DueDate, Priority: req.Priority,
			}, req.AssigneeID, req.Key)
			switch {
			case createErr == nil:
				cardID, err = created.ID, nil
			case errors.Is(createErr, repository.ErrTelegramCardNotInserted):
				err = find()
			default:
				err = createErr
			}
		}
		if errors.Is(err, pgx.ErrNoRows) {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if err != nil {
			helper.WriteError(w, err)
			return
		}
		helper.WriteJSON(w, http.StatusOK, map[string]int64{"id": cardID, "projectId": acc.ProjectID, "boardId": acc.BoardID})
	}
}
