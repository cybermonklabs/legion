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

func (a *AgentListener) planCall(ctx context.Context, request agentwire.CallRequest, admitted resolvedCaller, woken <-chan struct{}) (agentwire.CallAnswer, *agentwire.Error) {
	if request.Proposal == nil || request.Step < 1 || request.Row != nil {
		return agentwire.CallAnswer{}, goingAgentRefusal(agentwire.CodeBadRequest, "a plan call needs a proposal and a positive step, not an approved row")
	}
	var park *goingrun.Used
	if used := request.ParkPlan; used != nil {
		if a.private == nil || used.Calls < 0 || used.WorkingMS < 0 || used.Tokens < 0 ||
			used.ModelMS < 0 || used.PaceMS < 0 || used.ToolMS < 0 {
			return agentwire.CallAnswer{}, goingAgentRefusal(agentwire.CodeBadRequest, "parking a plan requires a private worker and valid usage")
		}
		park = &goingrun.Used{Calls: used.Calls, WorkingMS: used.WorkingMS, Tokens: used.Tokens,
			ModelMS: used.ModelMS, PaceMS: used.PaceMS, ToolMS: used.ToolMS}
	}
	review, denied := a.reviewCommand(ctx, request, admitted, woken)
	if denied != nil {
		return agentwire.CallAnswer{}, denied
	}
	var (
		body []byte
		plan *goingplan.Plan
	)
	err := goingrun.WithLeasedPlan(a.publicationContext(ctx, request.Run), a.s.deps.Store.Pool, request.Run, request.LeaseToken, park, func(tx pgx.Tx) (int, error) {
		caller, refused := a.authorizeCallOn(ctx, tx, request, true)
		if refused != nil {
			return 0, a.markDeniedPublication(refused)
		}
		login := model.CanonicalLogin(caller.actor.ID)
		run, err := goingrun.Read(ctx, tx, request.Run, login)
		if err != nil {
			return 0, err
		}
		if park != nil {
			if !caller.hasGoingSignIn() || run.Line == nil || *run.Line != agentwire.LineDo {
				return 0, a.markDeniedPublication(goingAgentRefusal(agentwire.CodeCallRefused, "only a signed-in Do run can park its draft"))
			}
			var exists bool
			if err := tx.QueryRow(ctx, `select exists (select 1 from going_plans where run_id = $1::uuid)`, run.ID).Scan(&exists); err != nil {
				return 0, err
			}
			if exists {
				return 0, goingAgentRefusal(agentwire.CodeCallRefused, "this run already has a plan")
			}
		}
		backend, err := a.s.goingPlanBackend(ctx, tx, caller.actor)
		if err != nil {
			return 0, err
		}
		var inserted bool
		plan, inserted, err = goingplan.KeepPlan(ctx, tx, run.ID, login, request.Step, *request.Proposal, func() (goingplan.Plan, error) {
			return goingplan.Build(ctx, run, *request.Proposal, backend)
		})
		if err != nil {
			return 0, err
		}
		if inserted {
			if err := a.s.keepCommandReview(ctx, tx, caller.actor, plan, review); err != nil {
				return 0, err
			}
			return plan.Number, nil
		}
		return 0, nil
	}, func(tx pgx.Tx) error {
		caller, refused := a.authorizeCallOn(ctx, tx, request, true)
		if refused != nil {
			return a.markDeniedPublication(refused)
		}
		reader, err := a.s.goingPlanReader(ctx, tx, caller.actor)
		if err != nil {
			return err
		}
		if err := reader.release(ctx, plan); err != nil {
			var denied goingplan.Refusal
			if errors.As(err, &denied) {
				return a.markDeniedPublication(goingAgentRefusal(agentwire.CodeCallRefused, "%v", err))
			}
			return err
		}
		if a.private != nil {
			paths, err := goingPlanSources(plan)
			if err != nil {
				return err
			}
			if err := recordGoingSources(ctx, tx, request.Run, agentwire.KindPlan, paths, nil); err != nil {
				return err
			}
			if err := confirmReleasedWorkerSources(ctx, tx, caller, request.Run); err != nil {
				return a.markDeniedPublication(err)
			}
		}
		if park != nil {
			if _, refused := holdPlannerSignIn(ctx, tx, request.Run, caller); refused != nil {
				return a.markDeniedPublication(refused)
			}
		}
		body, err = json.Marshal(goingPlanCallAnswer(plan))
		return err
	})
	if err != nil {
		var refused *agentwire.Error
		var invalid goingplan.Refusal
		switch {
		case errors.As(err, &refused):
			return agentwire.CallAnswer{}, goingWorkerError(agentwire.CallCall, request.Run, err)
		case errors.As(err, &invalid):
			return agentwire.CallAnswer{}, goingAgentRefusal(agentwire.CodeCallRefused, "%v", err)
		default:
			return agentwire.CallAnswer{}, goingWorkerError(agentwire.CallCall, request.Run, err)
		}
	}
	return agentwire.CallAnswer{Status: http.StatusOK, Body: body, ContentType: "application/json"}, nil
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
	if err := s.checkGoingReplay(ctx, caller, id); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeGoingRunNotFound(w, r)
		} else {
			s.writeHandlerError(w, r, err)
		}
		return goingRunWithPlan{}, false
	}
	return goingRunWithPlan{Run: run, Plan: plan, Undoable: undoable}, true
}
