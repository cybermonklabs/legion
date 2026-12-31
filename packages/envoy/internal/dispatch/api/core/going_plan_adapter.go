package core

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
		run, err := goingrun.Read(ctx, tx, request.Run, login)
		if err != nil {
			return 0, err
		}
		backend, err := a.S.GoingPlanBackend(ctx, tx, caller.Actor)
		if err != nil {
			return 0, err
		}
		backend.Holders = holders
		filed, err := goingFiledPlan(ctx, tx, run.ID)
		if err != nil {
			return 0, err
		}
		proposal := *request.Proposal
		if filed {
			if err := goingFilingProposal(ctx, tx, run.ID, request.Step, proposal); err != nil {
				return 0, err
			}
			set, err := a.S.ConfiguredNewIssue(ctx)
			if err != nil {
				return 0, err
			}
			if proposal, err = goingNewIssueLabel(proposal, set.Label); err != nil {
				return 0, err
			}
		}
		var inserted bool
		plan, inserted, err = goingplan.KeepPlan(ctx, tx, run.ID, login, request.Step, proposal, func() (goingplan.Plan, error) {
			return backend.build(ctx, run, proposal)
		})
		if err != nil {
			return 0, err
		}
		if inserted && filed {
			if plan, err = a.approveFiledPlan(ctx, tx, run.ID, *plan, backend); err != nil {
				return 0, err
			}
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
		if err := reader.Release(ctx, plan); err != nil {
			return err
		}
		body, err = json.Marshal(goingPlanCallAnswer(plan))
		return err
	})
	if err != nil {
		return nil, err
	}
	reviewed, err := a.autoReview(ctx, request, plan)
	if err != nil {
		return nil, err
	}
	if reviewed != nil {
		return json.Marshal(goingPlanCallAnswer(reviewed))
	}
	return body, nil
}

func goingPlanCallAnswer(plan *goingplan.Plan) agentwire.PlanAnswer {
	answer := agentwire.PlanAnswer{Plan: plan.Number, Rows: make([]agentwire.PlanRowRead, 0, len(plan.Rows))}
	for _, row := range plan.Rows {
		read := agentwire.PlanRowRead{
			Row: row.Number, Tool: row.Tool, Arguments: row.Arguments, Item: row.Item, Fields: row.Fields, Now: row.Before,
		}
		if row.Review != nil && row.Review.Outcome == goingplan.ReviewWaits {
			read.Waits = []string{row.Review.Reason}
		}
		answer.Rows = append(answer.Rows, read)
		if row.State == "approved" {
			answer.Run = append(answer.Run, agentwire.PlanRun{PlanRow: agentwire.PlanRow{Plan: plan.Number, Row: row.Number},
				Tool: row.Tool, Arguments: row.Arguments})
		}
	}
	answer.RowsWait = goingRowsWait(plan)
	return answer
}

// goingRowsWait says that a row of the plan waits for the person, so that the plan waits for them
// once its approved rows are written, as goingplan.KeepLanding decides.
func goingRowsWait(plan *goingplan.Plan) bool {
	for _, row := range plan.Rows {
		if row.State == agentwire.StateWaiting {
			return true
		}
	}
	return false
}

var goingPlanNames = []string{
	"issue", "project", "parent", "blocked_by", "advances", "ask", "artifact", "comment", "message", "id",
	"status", "assignee", "kind", "route", "rank", "priority_from", "method", "path", "query", "body",
}

func WithoutWords(written json.RawMessage) json.RawMessage {
	var held any
	if len(written) == 0 || json.Unmarshal(written, &held) != nil {
		return nil
	}
	kept, err := json.Marshal(valueWithoutWords("", held))
	if err != nil {
		return nil
	}
	return kept
}

func valueWithoutWords(name string, value any) any {
	switch value := value.(type) {
	case string:
		if !slices.Contains(goingPlanNames, name) {
			return GoingWordsHidden
		}
	case []any:
		for at, each := range value {
			value[at] = valueWithoutWords(name, each)
		}
	case map[string]any:
		for field, each := range value {
			value[field] = valueWithoutWords(field, each)
		}
	}
	return value
}
