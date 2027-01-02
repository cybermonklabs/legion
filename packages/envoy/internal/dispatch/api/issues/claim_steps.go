package issues

import (
	"errors"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type claimStepInput struct {
	Actor  *model.Actor `json:"actor,omitempty"`
	Action string       `json:"action" enum:"start,done,drop"`
	Step   string       `json:"step,omitempty"`
}

func (s *Server) putClaimStep(w http.ResponseWriter, r *http.Request) {
	ctx, key := r.Context(), r.PathValue("key")
	if !s.RequireIssueV2(w, r, key) {
		return
	}
	input := core.V2Body[claimStepInput](r)
	tx, actor, ok := s.beginClaimPlanWrite(w, r, input.Actor)
	if !ok {
		return
	}
	defer tx.Rollback(ctx)
	if unknown := core.UndeclaredMembers(&input, core.V2BodyBytes(r)); len(unknown) != 0 {
		core.WriteError(w, r, apicode.PlanInput, "unknown claim step fields: "+strings.Join(unknown, ", "))
		return
	}
	at, err := issuekit.TransactionNow(ctx, tx)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	change, changed, err := workflowstore.ChangeClaimStep(ctx, tx, key, r.PathValue("task"), input.Step, input.Action, actor, at)
	if errors.Is(err, workflowstore.ErrPlanInput) {
		core.WriteError(w, r, apicode.PlanInput, err.Error())
		return
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if changed {
		event, err := s.AppendEvent(ctx, tx, model.IssueClaimStepChanged.New(model.Event{IssueKey: &key}, actor, change))
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if err := tx.Commit(ctx); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		s.Publish(ctx, event)
	}
	routing.WriteJSON(w, http.StatusOK, change)
}
