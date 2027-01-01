package issues

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks"
)

func (s *Server) replayIssueState(w http.ResponseWriter, r *http.Request, point core.IssueStateRecovery, _ []byte) {
	for _, sweep := range point.Sweeps {
		withdrawn := make([]asks.Ask, 0, len(sweep.Withdrawn))
		for _, id := range sweep.Withdrawn {
			withdrawn = append(withdrawn, asks.Ask{ID: id})
		}
		issuekit.Of(s.Server).SweepClosedIssueAsks(core.OutlivingTheClient(r), sweep.Issue, withdrawn, sweep.Actor)
	}
	(&Server{Server: s.Server}).WriteStatusChangeAnswer(w, r, point.Answer)
}
