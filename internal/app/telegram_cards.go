package app

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"go_kanban_service/internal/helper"
	"go_kanban_service/internal/middleware"
	"go_kanban_service/internal/repository"
	"go_kanban_service/internal/service"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var telegramRequestKey = regexp.MustCompile(`^[1-9][0-9]{0,18}:[1-9][0-9]{0,18}$`)

func registerTelegramCards(r chi.Router, db *pgxpool.Pool, permissions *service.PermissionService, cards *service.CardService, comments *service.CommentService, secret string) {
	expected := sha256.Sum256([]byte(secret))
	r.Route("/_internal/telegram", func(r chi.Router) {
		r.Use(func(next http.Handler) http.Handler { return telegramAuth(db, expected, next) })
		r.Get("/cards/{id}", telegramCardHandler(permissions, cards, comments, ""))
		r.Post("/cards/{id}/complete", telegramCardHandler(permissions, cards, comments, "complete"))
		r.Post("/cards/{id}/comments", telegramCardHandler(permissions, cards, comments, "comments"))
		r.Get("/destinations", telegramDestinations(db))
		r.Get("/assignees", telegramAssignees(db))
		r.Post("/cards", telegramCreateCard(db, permissions, cards))
	})
}

func telegramAuth(db *pgxpool.Pool, expected [32]byte, next http.Handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		actual := sha256.Sum256([]byte(r.Header.Get("X-Pulse-Telegram-Secret")))
		if subtle.ConstantTimeCompare(actual[:], expected[:]) != 1 {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		userID, err := strconv.ParseInt(r.Header.Get("X-Pulse-User"), 10, 64)
		if err != nil || userID <= 0 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		ctx := context.WithValue(r.Context(), middleware.UserContextKey, middleware.UserClaims{ID: userID})
		var active bool
		if err := db.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM users WHERE id = $1 AND deleted_at IS NULL)", userID).Scan(&active); err != nil {
			helper.WriteError(w, err)
			return
		}
		if !active {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r.WithContext(ctx))
	}
}

func telegramCardHandler(permissions *service.PermissionService, cards *service.CardService, comments *service.CommentService, action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		cardID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
		if err != nil || cardID <= 0 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		ctx := r.Context()
		role := service.RoleViewer
		if action == "complete" {
			role = service.RoleEditor
		}
		acc, err := permissions.RequireRootCardRole(ctx, cardID, role)
		if err != nil {
			helper.WriteError(w, err)
			return
		}
		if acc.IsArchived && action != "" {
			w.WriteHeader(http.StatusConflict)
			return
		}
		switch action {
		case "complete":
			if err := cards.CompleteTelegramCard(ctx, cardID); err != nil {
				helper.WriteError(w, err)
				return
			}
			acc, err = permissions.RequireRootCardRole(ctx, cardID, role)
			if err != nil {
				helper.WriteError(w, err)
				return
			}
		case "comments":
			var req struct {
				Body string `json:"body"`
				Key  string `json:"key"`
			}
			dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10))
			dec.DisallowUnknownFields()
			if dec.Decode(&req) != nil || dec.Decode(new(any)) != io.EOF ||
				strings.TrimSpace(req.Body) == "" || !telegramRequestKey.MatchString(req.Key) {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_, err := comments.CreateTelegramComment(ctx, cardID, req.Body, req.Key)
			if err != nil && !errors.Is(err, repository.ErrTelegramCommentExists) {
				helper.WriteError(w, err)
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		helper.WriteJSON(w, http.StatusOK, map[string]any{
			"title": acc.CardTitle, "column": acc.ColumnTitle,
			"projectId": acc.ProjectID, "boardId": acc.BoardID, "boardTitle": acc.BoardTitle,
			"done": acc.CompletedAt != nil, "archived": acc.IsArchived,
			"canComplete": !acc.IsArchived && (acc.Role == service.RoleEditor || acc.Role == service.RoleAdmin),
		})
	}
}
