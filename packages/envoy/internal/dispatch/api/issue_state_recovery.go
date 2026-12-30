package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *server) replayIssueState(w http.ResponseWriter, r *http.Request, point core.IssueStateRecovery, _ []byte) {
	outlived, endOutliving := core.OutlivingTheClient(r)
	defer endOutliving()
	for _, sweep := range point.Sweeps {
		withdrawn := make([]model.Ask, 0, len(sweep.Withdrawn))
		for _, id := range sweep.Withdrawn {
			withdrawn = append(withdrawn, model.Ask{ID: id})
		}
		s.SweepClosedIssueAsks(outlived, sweep.Issue, withdrawn, sweep.Actor)
	}
	s.writeStatusChangeAnswer(w, r, point.Answer)
}
