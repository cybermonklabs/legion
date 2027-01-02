package legion

import (
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
)

func (s *Server) OutageEnd(w http.ResponseWriter, r *http.Request, project string, input core.LegionOutageInput, writer core.IssueWriter, recovery core.RecoveryHandle[core.OutageRecovery]) {
	ctx := r.Context()
	issue, _, found, err := core.ReadOutageItem(ctx, s.Deps.Store.Pool, project, input.Item)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !found || issue == "" {
		s.WriteHandlerError(w, r, core.Errorf(apicode.OutageNotReady, "outage item %d of %s has not opened yet; this end lands once its join has", input.Item, project))
		return
	}
	status := "done"
	record := core.LegionOutageRecord{Project: project, Item: input.Item, Issue: issue, Ended: true}
	_, err = issuekit.Of(s.Server).WriteIssue(ctx, core.IssueWriteCall{
		Writer: writer, Key: issue, Fields: core.UpdateIssueInput{Status: &status},
		Outliving: core.OutlivingTheClient(r), AdviceRoute: core.RouteName(ctx),
		OutageEnd: &core.OutageEndWrite{Project: project, Issue: issue, Input: input, Recovery: recovery},
		Last: func(tx pgx.Tx, answer core.WriteAnswer) error {
			answer.Body = record
			return core.HandOver(w, r, tx, answer)
		},
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, record)
}
