package api

import (
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
)

type mergeWindowLabelsV2 struct {
	Writes []mergeWindowLabelWriteV2 `json:"writes" nullable:"false"`
}

type mergeWindowLabelWriteV2 struct {
	Number    int        `json:"number"`
	Head      string     `json:"head"`
	Action    string     `json:"action" enum:"add,remove"`
	WrittenAt time.Time  `json:"written_at"`
	Outcome   string     `json:"outcome" enum:"written,absent,failed,unknown"`
	DecidedAt *time.Time `json:"decided_at,omitempty"`
	SentAt    *time.Time `json:"sent_at,omitempty"`
	PassID    *int64     `json:"pass_id,omitempty"`
}

func (s *server) getMergeWindowLabels(w http.ResponseWriter, r *http.Request) {
	repo, day, ok := parseMergeBotDay(w, r)
	if !ok {
		return
	}
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	rows, err := pool.Query(r.Context(), `select number, head, action, written_at, outcome, decided_at, sent_at, pass_id from merge_window_label_writes
		where repo = $1 and written_at >= $2 and written_at < $3 order by written_at, id`, repo, day, day.AddDate(0, 0, 1))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	writes, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (mergeWindowLabelWriteV2, error) {
		var write mergeWindowLabelWriteV2
		err := row.Scan(&write.Number, &write.Head, &write.Action, &write.WrittenAt, &write.Outcome, &write.DecidedAt, &write.SentAt, &write.PassID)
		write.WrittenAt = write.WrittenAt.UTC()
		return write, err
	})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, mergeWindowLabelsV2{Writes: writes})
}
