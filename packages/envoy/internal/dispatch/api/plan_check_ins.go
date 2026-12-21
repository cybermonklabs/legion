package api

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type planCheckIn struct {
	Seq   int         `json:"seq"`
	At    time.Time   `json:"at"`
	Actor model.Actor `json:"actor"`
	planUpdatePayload
}

type planCheckInQuery struct {
	Before int `query:"before" min:"1"`
	Limit  int `query:"limit"`
}

type planCheckInPage struct {
	Items      []planCheckIn `json:"items"`
	NextBefore *int          `json:"next_before"`
}

func (s *server) listPlanUpdates(w http.ResponseWriter, r *http.Request) {
	ctx, issue := r.Context(), r.PathValue("key")
	if !s.readsProjectOf(w, r, s.projectOfIssue, errorf(apicode.IssueNotFound, "no issue %s", issue)) {
		return
	}
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	q := v2Query[planCheckInQuery](r)
	limit := q.Limit
	rows, err := readPlanCheckIns(ctx, pool, issue, q.Before, limit+1)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	result := planCheckInPage{Items: rows}
	if len(rows) > limit {
		result.Items = rows[:limit]
		result.NextBefore = &rows[limit-1].Seq
	}
	WriteJSON(w, http.StatusOK, result)
}

func readPlanCheckIns(ctx context.Context, q store.Queryer, issue string, before, limit int) ([]planCheckIn, error) {
	query := `select seq, created_at, actor, payload from events
		where issue_key = $1 and type = 'plan.updated'`
	args := []any{issue, limit}
	if before != 0 {
		query += ` and seq < $3`
		args = append(args, before)
	}
	rows, err := q.Query(ctx, query+` order by seq desc limit $2`, args...)
	if err != nil {
		return nil, fmt.Errorf("read check-ins for %s: %w", issue, err)
	}
	defer rows.Close()
	result := []planCheckIn{}
	for rows.Next() {
		var item planCheckIn
		if err := rows.Scan(&item.Seq, &item.At, &item.Actor, &item.planUpdatePayload); err != nil {
			return nil, fmt.Errorf("read a check-in for %s: %w", issue, err)
		}
		result = append(result, item)
	}
	return result, rows.Err()
}
