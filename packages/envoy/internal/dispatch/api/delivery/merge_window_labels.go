package delivery

import (
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type mergeWindowLabelsV2 struct {
	Writes []mergeWindowLabelWriteV2 `json:"writes" nullable:"false"`
}

func (s *Server) getMergeWindowLabels(w http.ResponseWriter, r *http.Request) {
	repo, day, ok := parseMergeBotDay(w, r)
	if !ok {
		return
	}
	pool, err := s.ReadyPool()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	rows, err := pool.Query(r.Context(), mergeWindowLabelsSelect+` `+mergeWindowLabelsDay+` order by written_at, id`, windowDayArguments(repo, day)...)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	writes, err := pgx.CollectRows(rows, scanMergeWindowLabelWrite)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, mergeWindowLabelsV2{Writes: windowRows(writes)})
}

const (
	mergeWindowLabelsSelect = `select id, number, head, action, written_at, outcome`
	mergeWindowLabelsDay    = `from merge_window_label_writes where repo = $1 and written_at >= $2 and written_at < $3`
)

func scanMergeWindowLabelWrite(row pgx.CollectableRow) (windowRow[mergeWindowLabelWriteV2], error) {
	var stored windowRow[mergeWindowLabelWriteV2]
	write := &stored.row
	err := row.Scan(&stored.id, &write.Number, &write.Head, &write.Action, &write.WrittenAt, &write.Outcome)
	write.WrittenAt = write.WrittenAt.UTC()
	return stored, err
}
