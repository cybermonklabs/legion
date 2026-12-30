package api

import (
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type mergeWindowLabelsV2 struct {
	Writes []mergeWindowLabelWriteV2 `json:"writes" nullable:"false"`
}

type mergeWindowLabelWriteV2 struct {
	Number    int       `json:"number"`
	Head      string    `json:"head"`
	Action    string    `json:"action" enum:"add,remove"`
	WrittenAt time.Time `json:"written_at"`
	Outcome   string    `json:"outcome" enum:"written,absent,failed,unknown"`
}

func (s *server) getMergeWindowLabels(w http.ResponseWriter, r *http.Request) {
	repo, day, ok := parseMergeBotDay(w, r)
	if !ok {
		return
	}
	ctx, pool, viewer, err := s.BeginItemRead(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer pool.Rollback(ctx)
	open, err := s.readMergeBotRepositoryVisible(ctx, pool, viewer, repo)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !open {
		core.WriteJSON(w, http.StatusOK, mergeWindowLabelsV2{Writes: []mergeWindowLabelWriteV2{}})
		return
	}
	rows, err := pool.Query(ctx, `select number, head, action, written_at, outcome from merge_window_label_writes
		where repo = $1 and written_at >= $2 and written_at < $3 order by written_at, id`, repo, day, day.AddDate(0, 0, 1))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	writes, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (mergeWindowLabelWriteV2, error) {
		var write mergeWindowLabelWriteV2
		err := row.Scan(&write.Number, &write.Head, &write.Action, &write.WrittenAt, &write.Outcome)
		write.WrittenAt = write.WrittenAt.UTC()
		return write, err
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	numbers := make([]int, 0, len(writes))
	for _, write := range writes {
		numbers = append(numbers, write.Number)
	}
	visible, err := s.readMergeBotVisibility(ctx, pool, viewer, repo, numbers)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	writes = slices.DeleteFunc(writes, func(write mergeWindowLabelWriteV2) bool { return !visible.sees(write.Number) })
	core.WriteJSON(w, http.StatusOK, mergeWindowLabelsV2{Writes: writes})
}
