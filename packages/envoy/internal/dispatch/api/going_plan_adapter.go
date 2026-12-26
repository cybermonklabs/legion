package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var errPlanClaimContended = goingplan.Refusal{Reason: "the issue's claim changed while the plan was checked"}

func (a *AgentListener) planCall(ctx context.Context, request agentwire.CallRequest, caller resolvedCaller) (agentwire.CallAnswer, *agentwire.Error) {
	if request.Proposal == nil || request.Step < 1 || request.Row != nil {
		return agentwire.CallAnswer{}, goingAgentRefusal(agentwire.CodeBadRequest, "a plan call needs a proposal and a positive step, not an approved row")
	}
	var unjudged map[string]model.IssueClaim
	holders := make(map[string]planHolder)
	body, err := resolveThenLock(ctx, func(ctx context.Context) (struct{}, error) {
		if unjudged == nil {
			return struct{}{}, a.s.readPlanClaimHolders(ctx, caller.actor, *request.Proposal, holders)
		}
		for key, claim := range unjudged {
			live, err := a.s.fetchHolderLiveness(ctx, claim)
			holders[key] = planHolder{judged: judgement{holder: &claim, live: live}, err: err}
		}
		return struct{}{}, nil
	}, func(ctx context.Context, _ struct{}) ([]byte, error) {
		body, err := a.storePlan(ctx, request, holders)
		var pending planClaimsUnjudged
		if errors.As(err, &pending) {
			unjudged = pending.claims
			return nil, errStaleResolution
		}
		return body, err
	}, errPlanClaimContended)
	if err != nil {
		var refused *agentwire.Error
		var invalid goingplan.Refusal
		switch {
		case errors.As(err, &refused):
			return agentwire.CallAnswer{}, refused
		case errors.As(err, &invalid):
			return agentwire.CallAnswer{}, goingAgentRefusal(agentwire.CodeCallRefused, "%v", err)
		default:
			return agentwire.CallAnswer{}, goingWorkerError(agentwire.CallCall, request.Run, err)
		}
	}
	return agentwire.CallAnswer{Status: http.StatusOK, Body: body, ContentType: "application/json"}, nil
}

func (a *AgentListener) storePlan(ctx context.Context, request agentwire.CallRequest, holders map[string]planHolder) ([]byte, error) {
	var (
		body []byte
		plan *goingplan.Plan
	)
	err := goingrun.WithLeasedPlan(ctx, a.s.deps.Store.Pool, request.Run, request.LeaseToken, func(tx pgx.Tx) (int, error) {
		caller, refused := a.authorizeCallOn(ctx, goingGrantCheck{q: tx, held: true}, a.s.goingMembershipRecorded, request)
		if refused != nil {
			return 0, refused
		}
		login := model.CanonicalLogin(caller.actor.ID)
		run, err := goingrun.Read(ctx, tx, request.Run, login)
		if err != nil {
			return 0, err
		}
		backend, err := a.s.goingPlanBackend(ctx, tx, caller.actor, holders)
		if err != nil {
			return 0, err
		}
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
		caller, refused := a.authorizeCallOn(ctx, goingGrantCheck{q: tx, held: true}, a.s.goingMembershipRecorded, request)
		if refused != nil {
			return refused
		}
		reader, err := a.s.goingPlanReader(ctx, tx, caller.actor)
		if err != nil {
			return err
		}
		if err := reader.release(ctx, plan); err != nil {
			return err
		}
		body, err = json.Marshal(goingPlanCallAnswer(plan))
		return err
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

type goingRunWithPlan struct {
	goingrun.Run
	Plan     *goingplan.Plan `json:"plan,omitempty"`
	Undoable bool            `json:"undoable"`
}

func (s *server) getGoingPlan(w http.ResponseWriter, r *http.Request) {
	id, caller, ok := s.callGoingRun(w, r)
	if !ok {
		return
	}
	answer, ok := s.readGoingRunWithPlan(w, r, id, caller)
	if !ok {
		return
	}
	if answer.Plan == nil {
		writeError(w, r, apicode.GoingPlanNotFound, "this run has proposed no plan")
		return
	}
	WriteJSON(w, http.StatusOK, answer.Plan)
}

func (s *server) readGoingRunWithPlan(w http.ResponseWriter, r *http.Request, id string, caller model.Actor) (goingRunWithPlan, bool) {
	ctx, pool := r.Context(), s.deps.Store.Pool
	login := model.CanonicalLogin(caller.ID)
	run, err := goingrun.Read(ctx, pool, id, login)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		writeGoingRunNotFound(w, r)
		return goingRunWithPlan{}, false
	case err != nil:
		s.writeHandlerError(w, r, err)
		return goingRunWithPlan{}, false
	}
	plan, err := goingplan.PlanOf(ctx, pool, id, login)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return goingRunWithPlan{}, false
	}
	if plan != nil {
		reader, err := s.goingPlanReader(ctx, pool, caller)
		if err == nil {
			err = reader.release(ctx, plan)
		}
		var refused goingplan.Refusal
		switch {
		case errors.As(err, &refused):
			plan = nil
		case err != nil:
			s.writeHandlerError(w, r, err)
			return goingRunWithPlan{}, false
		}
	}
	undoable := false
	if plan != nil && goingrun.Ended(run.State) {
		undoable, err = goingplan.UndoOf(ctx, pool, id)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return goingRunWithPlan{}, false
		}
	}
	return goingRunWithPlan{Run: run, Plan: plan, Undoable: undoable}, true
}
