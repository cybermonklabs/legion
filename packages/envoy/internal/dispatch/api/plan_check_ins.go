package api

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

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
	pageQuery
	After  *string `query:"after"`
	Before *string `query:"before"`
}

type planCheckInPage struct {
	page[planCheckIn]
	NextBefore *int `json:"next_before"`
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
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	q := v2Query[planCheckInQuery](r)
	result, err := readPlanCheckInPage(r, tx, issue, q)
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, result)
}

func readPlanCheckInPage(r *http.Request, tx pgx.Tx, issue string, q planCheckInQuery) (planCheckInPage, error) {
	ctx := r.Context()
	var last int64
	if err := tx.QueryRow(ctx, `select last_seq from issues where key = $1`, issue).Scan(&last); err != nil {
		return planCheckInPage{}, err
	}
	log, err := ownerEventsReadOf(r, ownerEventsV2Query{pageQuery: q.pageQuery, After: q.After, Before: q.Before}, last)
	if err != nil {
		return planCheckInPage{}, err
	}
	window, args := planCheckInWindow(issue, log.logPositions)
	var total int
	if err := tx.QueryRow(ctx, `select count(*) `+window, args...).Scan(&total); err != nil {
		return planCheckInPage{}, err
	}
	rows, err := readPlanCheckIns(ctx, tx, window, args, q.pageQuery)
	if err != nil {
		return planCheckInPage{}, err
	}
	result := planCheckInPage{page: newPage(rows, total, q.pageQuery)}
	if len(rows) != 0 && q.Offset+len(rows) < total {
		result.NextBefore = &rows[len(rows)-1].Seq
	}
	return result, nil
}

func planCheckInWindow(issue string, positions logPositions) (string, []any) {
	query := `from events where issue_key = $1 and type = 'plan.updated'`
	args := []any{issue}
	if positions.after != nil {
		args = append(args, *positions.after)
		query += fmt.Sprintf(" and seq > $%d", len(args))
	}
	if positions.before != nil {
		args = append(args, *positions.before)
		query += fmt.Sprintf(" and seq < $%d", len(args))
	}
	return query, args
}

func readPlanCheckIns(ctx context.Context, q store.Queryer, window string, args []any, page pageQuery) ([]planCheckIn, error) {
	query := `select seq, created_at, actor, payload ` + window +
		fmt.Sprintf(" order by seq desc limit $%d offset $%d", len(args)+1, len(args)+2)
	rows, err := q.Query(ctx, query, append(args, page.Limit, page.Offset)...)
	if err != nil {
		return nil, fmt.Errorf("read check-ins: %w", err)
	}
	defer rows.Close()
	result := []planCheckIn{}
	for rows.Next() {
		var item planCheckIn
		if err := rows.Scan(&item.Seq, &item.At, &item.Actor, &item.planUpdatePayload); err != nil {
			return nil, fmt.Errorf("decode check-in: %w", err)
		}
		result = append(result, item)
	}
	return result, rows.Err()
}
