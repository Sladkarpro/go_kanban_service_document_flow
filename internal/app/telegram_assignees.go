package app

import (
	"net/http"

	"go_kanban_service/internal/helper"
	"go_kanban_service/internal/middleware"

	"github.com/jackc/pgx/v5/pgxpool"
)

func telegramAssignees(db *pgxpool.Pool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		boardID, boardOK := telegramOptionalNumber(query.Get("board"))
		offset, offsetOK := telegramOptionalNumber(query.Get("offset"))
		target, targetOK := telegramOptionalNumber(query.Get("user"))
		if !boardOK || boardID == 0 || !offsetOK || offset > 100000 || !targetOK {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		user, _ := middleware.GetUser(r.Context())
		rows, err := db.Query(r.Context(), `
			WITH permitted AS (SELECT p.id, p.owner_id `+telegramBoardAccess+` AND b.id = $2),
			members AS (
				SELECT owner_id AS id FROM permitted
				UNION
				SELECT m.user_id FROM permitted p JOIN kanban_project_user m ON m.kanban_project_id = p.id
			)
			SELECT u.id, coalesce(nullif(btrim(concat_ws(' ', u.lastname, u.firstname, u.patronymic)), ''), u.login)
			FROM members JOIN users u USING (id)
			WHERE u.deleted_at IS NULL AND (($3::bigint = 0 AND u.id <> $1) OR u.id = $3)
			ORDER BY u.lastname, u.firstname, u.patronymic, u.id LIMIT $4 OFFSET $5`,
			user.ID, boardID, target, telegramPageSize+1, offset)
		if err != nil {
			helper.WriteError(w, err)
			return
		}
		defer rows.Close()
		type assignee struct {
			ID    int64  `json:"id"`
			Title string `json:"title"`
		}
		items := make([]assignee, 0, telegramPageSize+1)
		for rows.Next() {
			var item assignee
			if err := rows.Scan(&item.ID, &item.Title); err != nil {
				helper.WriteError(w, err)
				return
			}
			items = append(items, item)
		}
		if err := rows.Err(); err != nil {
			helper.WriteError(w, err)
			return
		}
		more := len(items) > telegramPageSize
		if more {
			items = items[:telegramPageSize]
		}
		helper.WriteJSON(w, http.StatusOK, map[string]any{"items": items, "more": more})
	}
}
