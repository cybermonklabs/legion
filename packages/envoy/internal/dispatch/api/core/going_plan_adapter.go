package core

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/going/agentwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apirefusal"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/goingplan"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/goingrun"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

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
		var refused *apirefusal.AgentRefusal
		var invalid goingplan.Refusal
		switch {
		case errors.As(err, &refused):
			return agentwire.CallAnswer{}, refused
		case errors.As(err, &invalid):
			return agentwire.CallAnswer{}, GoingAgentRefusal(apicode.AgentCallRefused, "%v", err)
		default:
			return agentwire.CallAnswer{}, a.S.GoingWorkerError(agentwire.CallCall, request.Run, err)
		}
	}
	return agentwire.CallAnswer{Status: http.StatusOK, Body: body, ContentType: "application/json"}, nil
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
		backend, err := a.S.GoingPlanBackend(ctx, tx, caller.Actor)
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
		reader, err := a.S.GoingPlanReader(ctx, tx, caller.Actor)
		if err != nil {
			return err
		}
		if err := reader.ReleaseForAPI(ctx, plan); err != nil {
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
