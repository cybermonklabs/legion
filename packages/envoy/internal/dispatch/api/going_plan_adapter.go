package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (a *AgentListener) planCall(ctx context.Context, request agentwire.CallRequest) (agentwire.CallAnswer, *agentwire.Error) {
	if request.Proposal == nil || request.Step < 1 || request.Row != nil {
		return agentwire.CallAnswer{}, goingAgentRefusal(agentwire.CodeBadRequest, "a plan call needs a proposal and a positive step, not an approved row")
	}
	var (
		body []byte
		plan *goingplan.Plan
	)
	defer store.ReportDeadline(ctx, a.s.log(), goingCallTime, "the plan of a command run")
	err := goingrun.WithLeasedPlan(ctx, a.s.deps.Store.Pool, request.Run, request.LeaseToken, func(tx pgx.Tx) (int, error) {
		if err := store.AllowIdle(ctx, tx, goingCallTime); err != nil {
			return 0, err
		}
		caller, refused := a.authorizeCallOn(ctx, tx, request, true)
		if refused != nil {
			return 0, refused
		}
		login := model.CanonicalLogin(caller.actor.ID)
		run, err := goingrun.Read(ctx, tx, request.Run, login)
		if err != nil {
			return 0, err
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
			return plan.Number, nil
		}
		return 0, nil
	}, func(tx pgx.Tx) error {
		caller, refused := a.authorizeCallOn(ctx, tx, request, true)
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
	reviewed, err := a.autoReview(ctx, request, plan)
	if err != nil {
		var refused *agentwire.Error
		if errors.As(err, &refused) {
			return agentwire.CallAnswer{}, refused
		}
		return agentwire.CallAnswer{}, goingWorkerError(agentwire.CallCall, request.Run, err)
	}
	if reviewed != nil {
		if body, err = json.Marshal(goingPlanCallAnswer(reviewed)); err != nil {
			return agentwire.CallAnswer{}, goingWorkerError(agentwire.CallCall, request.Run, err)
		}
	}
	return agentwire.CallAnswer{Status: http.StatusOK, Body: body, ContentType: "application/json"}, nil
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
	return answer
}

type goingRunWithPlan struct {
	goingrun.Run
	Reply    string          `json:"reply,omitempty"`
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
		if err == nil {
			err = reader.tell(ctx, plan)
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
	reply, plan, err := s.readableGoingWords(ctx, caller, &run, plan)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return goingRunWithPlan{}, false
	}
	return goingRunWithPlan{Run: run, Reply: reply, Plan: plan, Undoable: undoable}, true
}

func (s *server) readableGoingWords(ctx context.Context, caller model.Actor, run *goingrun.Run, plan *goingplan.Plan) (string, *goingplan.Plan, error) {
	pool := s.deps.Store.Pool
	replies, err := goingrun.Replies(ctx, pool, run.ID)
	if err != nil || len(replies) == 0 && plan == nil && run.StopReason == nil {
		return "", plan, err
	}
	sights, err := s.goingRunSights(ctx, caller, []string{run.ID})
	if err != nil {
		return "", nil, err
	}
	sight, said := sights[run.ID], slices.Clone(replies)
	if run.StopReason != nil {
		said = append(said, *run.StopReason)
	}
	reader, err := s.goingPlanReader(ctx, pool, caller)
	if err != nil {
		return "", nil, err
	}
	hides, err := reader.namesHidden(ctx, run.Words, said)
	if err != nil {
		return "", nil, err
	}
	if run.StopReason != nil && hides[len(replies)] {
		run.StopReason = nil
	}
	if sight.hidden {
		plan = planWithoutWords(plan)
	}
	if sight.listed && sight.hidden && len(replies) > 0 {
		return goingWordsHidden, plan, nil
	}
	var told []string
	for at, reply := range replies {
		if sight.listed || !hides[at] {
			told = append(told, reply)
		}
	}
	return strings.Join(told, "\n\n"), plan, nil
}

func planWithoutWords(plan *goingplan.Plan) *goingplan.Plan {
	if plan == nil {
		return nil
	}
	without := *plan
	without.Summary, without.Titles = goingPlanSummaryWords, nil
	without.Rows = slices.Clone(plan.Rows)
	for at := range without.Rows {
		row := &without.Rows[at]
		row.Arguments, row.Before, row.After = withoutWords(row.Arguments), withoutWords(row.Before), withoutWords(row.After)
		if row.Reason != "" {
			row.Reason = goingWordsHidden
		}
	}
	return &without
}

var goingPlanNames = []string{
	"issue", "project", "parent", "blocked_by", "advances", "ask", "artifact", "comment", "message", "id",
	"status", "assignee", "kind", "route", "rank", "priority_from",
}

func withoutWords(written json.RawMessage) json.RawMessage {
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
			return goingWordsHidden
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
