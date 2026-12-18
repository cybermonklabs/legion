package api

import (
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
)

// mergeWindowLabelsV2 is GET /api/v2/merge-window/labels's answer: the merge window's writes of
// the merge-window:held label in the repository on the day, oldest first.
type mergeWindowLabelsV2 struct {
	Writes []mergeWindowLabelWriteV2 `json:"writes" nullable:"false"`
}

// mergeWindowLabelWriteV2 is one row of merge_window_label_writes.
type mergeWindowLabelWriteV2 struct {
	Number    int       `json:"number"`
	Head      string    `json:"head"`
	Action    string    `json:"action" enum:"add,remove"`
	WrittenAt time.Time `json:"written_at"`
	Outcome   string    `json:"outcome" enum:"written,absent,failed"`
}

// getMergeWindowLabels answers GET /api/v2/merge-window/labels: the rows of
// merge_window_label_writes of repo written in the UTC day, by written_at and then id. It writes
// nothing.
func (s *server) getMergeWindowLabels(w http.ResponseWriter, r *http.Request) {
	if _, _, err := s.optionalActor(r); err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	repo, day, ok := parseMergeBotDay(w, r)
	if !ok {
		return
	}
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	rows, err := pool.Query(r.Context(), `select number, head, action, written_at, outcome from merge_window_label_writes
		where repo = $1 and written_at >= $2 and written_at < $3 order by written_at, id`, repo, day, day.AddDate(0, 0, 1))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	writes, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (mergeWindowLabelWriteV2, error) {
		var write mergeWindowLabelWriteV2
		err := row.Scan(&write.Number, &write.Head, &write.Action, &write.WrittenAt, &write.Outcome)
		write.WrittenAt = write.WrittenAt.UTC()
		return write, err
	})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if writes == nil {
		writes = []mergeWindowLabelWriteV2{}
	}
	WriteJSON(w, http.StatusOK, mergeWindowLabelsV2{Writes: writes})
}
