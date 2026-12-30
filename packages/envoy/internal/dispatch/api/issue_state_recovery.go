package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *server) replayIssueState(w http.ResponseWriter, r *http.Request, point core.IssueStateRecovery, _ []byte) {
	for _, sweep := range point.Sweeps {
		withdrawn := make([]model.Ask, 0, len(sweep.Withdrawn))
		for _, id := range sweep.Withdrawn {
			withdrawn = append(withdrawn, model.Ask{ID: id})
		}
		s.SweepClosedIssueAsks(core.OutlivingTheClient(r), sweep.Issue, withdrawn, sweep.Actor)
	}
	(&apiissues.Server{Server: s.Server}).WriteStatusChangeAnswer(w, r, point.Answer)
}
