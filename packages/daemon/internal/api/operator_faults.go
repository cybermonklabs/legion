package api

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

type OperatorFaultView struct {
	Kind      string          `json:"kind"`
	Issue     string          `json:"issue"`
	Dedupe    string          `json:"dedupe"`
	NoticeRow *int64          `json:"noticeRow,omitempty"`
	Evidence  json.RawMessage `json:"evidence"`
	OpenedAt  time.Time       `json:"openedAt"`
}

func OperatorFaultViews(faults []record.OperatorFault) ([]OperatorFaultView, error) {
	views := make([]OperatorFaultView, len(faults))
	for i, f := range faults {
		evidence, err := json.Marshal(f.Evidence)
		if err != nil {
			return nil, err
		}
		views[i] = OperatorFaultView{Kind: f.Kind, Issue: f.Issue, Dedupe: f.Dedupe, NoticeRow: f.NoticeRow, Evidence: evidence, OpenedAt: f.OpenedAt}
	}
	return views, nil
}

func (s *server) operatorFaults(w http.ResponseWriter, r *http.Request) {
	var since time.Time
	if r.URL.Query().Has("since") {
		d, err := time.ParseDuration(r.URL.Query().Get("since"))
		if err != nil || d <= 0 {
			s.writeFailure(w, r, http.StatusBadRequest, "INVALID_SINCE", "Set since to a positive duration, such as 24h.")
			return
		}
		since = s.now().Add(-d)
	}
	if s.pool == nil {
		s.writeFailure(w, r, http.StatusServiceUnavailable, "OPERATOR_FAULTS_UNAVAILABLE", "This daemon has no store for operator faults.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), s.stateBound)
	defer cancel()
	faults, err := store.ReadOnly(ctx, s.pool, "read operator faults", func(ctx context.Context, tx pgx.Tx) ([]OperatorFaultView, error) {
		faults, err := s.records.OperatorFaultsSince(ctx, tx, s.dispatchProject, since)
		if err != nil {
			return nil, err
		}
		return OperatorFaultViews(faults)
	})
	if err != nil {
		s.logRequestFailure(r, err, "api: read operator faults")
		s.writeFailure(w, r, http.StatusInternalServerError, "OPERATOR_FAULTS_FAILED", "The daemon could not read operator faults. Read its log for the error.")
		return
	}
	s.writeUnparsedAnswer(w, r, http.StatusOK, faults)
}
