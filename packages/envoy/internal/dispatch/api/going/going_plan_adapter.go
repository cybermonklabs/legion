package going

import (
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"

	"context"
	"encoding/json"
	"github.com/cybermonklabs/legion/packages/envoy/going/agentwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apirefusal"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/goingplan"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/goingrun"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type goingRunWithPlan struct {
	goingrun.Run
	WordsTree displaymodel.DisplayTree `json:"words_tree,omitempty"`
	Plan      *goingplan.Plan          `json:"plan,omitempty"`
	Undoable  bool                     `json:"undoable"`
}

func (s *Server) getGoingPlan(w http.ResponseWriter, r *http.Request) {
	id, caller, ok := s.callGoingRun(w, r)
	if !ok {
		return
	}
	answer, ok := s.readGoingRunWithPlan(w, r, id, caller)
	if !ok {
		return
	}
	if answer.Plan == nil {
		core.WriteError(w, r, apicode.GoingPlanNotFound, "this run has proposed no plan")
		return
	}
	routing.WriteJSON(w, http.StatusOK, answer.Plan)
}

func (s *Server) readGoingRunWithPlan(w http.ResponseWriter, r *http.Request, id string, caller model.Actor) (goingRunWithPlan, bool) {
	ctx, pool := r.Context(), s.Deps.Store.Pool
	run, err := goingrun.Read(ctx, pool, id, caller)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		writeGoingRunNotFound(w, r)
		return goingRunWithPlan{}, false
	case err != nil:
		s.WriteHandlerError(w, r, err)
		return goingRunWithPlan{}, false
	}
	plan, err := goingplan.PlanOf(ctx, pool, id, model.CanonicalLogin(caller.ID))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return goingRunWithPlan{}, false
	}
	if plan != nil {
		reader, err := s.GoingPlanReader(ctx, pool, caller)
		if err == nil {
			err = reader.ReleaseForAPI(ctx, plan)
		}
		if err == nil {
			err = reader.TellForAPI(ctx, plan)
		}
		var refused goingplan.Refusal
		switch {
		case errors.As(err, &refused):
			plan = nil
		case err != nil:
			s.WriteHandlerError(w, r, err)
			return goingRunWithPlan{}, false
		}
	}
	undoable := false
	if plan != nil && goingrun.Ended(run.State) {
		undoable, err = goingplan.UndoOf(ctx, pool, id)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return goingRunWithPlan{}, false
		}
	}
	return goingRunWithPlan{Run: run, Plan: plan, Undoable: undoable}, true
}

var ErrPlanClaimContended = goingplan.Refusal{Reason: "the issue's claim changed while the plan was checked"}

func (a *AgentListener) planCall(ctx context.Context, request agentwire.CallRequest) (agentwire.CallAnswer, *apirefusal.AgentRefusal) {
	if request.Proposal == nil || request.Step < 1 || request.Row != nil {
		return agentwire.CallAnswer{}, GoingAgentRefusal(apicode.AgentBadRequest, "a plan call needs a proposal and a positive step, not an approved row")
	}
	defer store.ReportDeadline(ctx, a.S.Log(), GoingCallTime, "the plan of a command run")
	body, err := WithClaimHolders(ctx, a.S, func(ctx context.Context, holders map[string]PlanHolder) ([]byte, error) {
		return a.storePlan(ctx, request, holders)
	}, ErrPlanClaimContended)
	if err != nil {
		return agentwire.CallAnswer{}, a.planCallRefusal(request.Run, err)
	}
	return agentwire.CallAnswer{Status: http.StatusOK, Body: body, ContentType: "application/json"}, nil
}

func (a *AgentListener) planCallRefusal(run string, err error) *apirefusal.AgentRefusal {
	if refused, ok := errors.AsType[*apirefusal.AgentRefusal](err); ok {
		return refused
	}
	words, failed := a.planWords(run, err)
	if failed != nil {
		return failed
	}
	return GoingAgentRefusal(apicode.AgentCallRefused, "%s", words)
}

// planWords is err's text where a plan wrote the whole of it, else the worker error in its place.
func (a *AgentListener) planWords(run string, err error) (string, *apirefusal.AgentRefusal) {
	if words, own := goingplan.RefusalText(err); own {
		return words, nil
	}
	return "", Of(a.S).GoingWorkerError(agentwire.CallCall, run, err)
}

func (a *AgentListener) storePlan(ctx context.Context, request agentwire.CallRequest, holders map[string]PlanHolder) ([]byte, error) {
	var (
		body []byte
		plan *goingplan.Plan
	)
	err := goingrun.WithLeasedPlan(ctx, a.S.Deps.Store.Pool, request.Run, request.LeaseToken, func(tx pgx.Tx) (int, error) {
		if err := store.AllowIdle(ctx, tx, GoingCallTime); err != nil {
			return 0, err
		}
		caller, refused := a.authorizeCallOn(ctx, tx, request, true)
		if refused != nil {
			return 0, refused
		}
		login := model.CanonicalLogin(caller.Actor.ID)
		run, err := goingrun.ReadLeased(ctx, tx, request.Run, login)
		if err != nil {
			return 0, err
		}
		backend, err := Of(a.S).GoingPlanBackend(ctx, tx, caller.Actor)
		if err != nil {
			return 0, err
		}
		backend.Holders = holders
		var inserted bool
		plan, inserted, err = goingplan.KeepPlan(ctx, tx, run.ID, login, request.Step, *request.Proposal, func() (goingplan.Plan, error) {
			return backend.build(ctx, run, *request.Proposal)
		})
		if err != nil {
			return 0, err
		}
		if inserted {
			return plan.Number, nil
		}
		return 0, nil
	}, func(tx pgx.Tx) error {
		caller, refused := a.authorizeCallOn(ctx, tx, request, true)
		if refused != nil {
			return refused
		}
		reader, err := Of(a.S).GoingPlanReader(ctx, tx, caller.Actor)
		if err != nil {
			return err
		}
		if err := reader.ReleaseForAPI(ctx, plan); err != nil {
			return err
		}
		if body, err = json.Marshal(goingPlanCallAnswer(plan)); err != nil {
			return err
		}
		rows, err := json.Marshal(plan.Rows)
		if err != nil {
			return err
		}
		return goingrun.NoteSources(ctx, tx, request.Run, request.LeaseToken, caller.Actor, reader.viewer, sourcesShownIn(rows))
	})
	return body, err
}

func goingPlanCallAnswer(plan *goingplan.Plan) agentwire.PlanAnswer {
	answer := agentwire.PlanAnswer{Plan: plan.Number, Rows: make([]agentwire.PlanRowRead, 0, len(plan.Rows))}
	for _, row := range plan.Rows {
		answer.Rows = append(answer.Rows, agentwire.PlanRowRead{
			Row: row.Number, Tool: row.Tool, Arguments: row.Arguments, Item: row.Item, Fields: row.Fields, Now: row.Before,
		})
	}
	return answer
}
