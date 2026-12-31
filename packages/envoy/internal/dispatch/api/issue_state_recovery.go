package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
)

func (s *server) replayIssueState(w http.ResponseWriter, r *http.Request, point core.IssueStateRecovery, _ []byte) {
	s.recoverIssueState(r, point)
	(&apiissues.Server{Server: s.Server}).WriteStatusChangeAnswer(w, r, point.Answer)
}

func (s *server) replayIssueClosure(w http.ResponseWriter, r *http.Request, point core.IssueStateRecovery, _ []byte) {
	s.recoverIssueState(r, point)
	(&apiissues.Server{Server: s.Server}).WriteIssueStateAnswer(w, r, core.IssueStateAnswer{
		StatusChangeAnswer: point.Answer, ReasonMessageID: point.ReasonMessageID, Advice: point.Advice,
	})
}

func (s *server) recoverIssueState(r *http.Request, point core.IssueStateRecovery) {
	for _, sweep := range point.Sweeps {
		withdrawn := make([]asks.Ask, 0, len(sweep.Withdrawn))
		for _, id := range sweep.Withdrawn {
			withdrawn = append(withdrawn, asks.Ask{ID: id})
		}
		s.SweepClosedIssueAsks(core.OutlivingTheClient(r), sweep.Issue, withdrawn, sweep.Actor)
	}
	core.RecordRecoveredWriteEvents(r.Context(), point.EventIDs)
}
