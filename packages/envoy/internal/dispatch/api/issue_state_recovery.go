package api

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	apiissues "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks"
)

func (s *server) replayIssueState(w http.ResponseWriter, r *http.Request, point core.IssueStateRecovery, _ []byte) {
	for _, sweep := range point.Sweeps {
		withdrawn := make([]asks.Ask, 0, len(sweep.Withdrawn))
		for _, id := range sweep.Withdrawn {
			withdrawn = append(withdrawn, asks.Ask{ID: id})
		}
		s.SweepClosedIssueAsks(core.OutlivingTheClient(r), sweep.Issue, withdrawn, sweep.Actor)
	}
	(&apiissues.Server{Server: s.Server}).WriteStatusChangeAnswer(w, r, point.Answer)
}
