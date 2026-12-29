package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"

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
	reply, err := goingrun.Replies(ctx, pool, id)
	if err == nil && (reply != "" || plan != nil) {
		var hidden bool
		if hidden, err = s.hidesRunWords(ctx, caller, id); hidden {
			if reply != "" {
				reply = goingWordsHidden
			}
			plan = planWithoutWords(plan)
		}
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return goingRunWithPlan{}, false
	}
	return goingRunWithPlan{Run: run, Reply: reply, Plan: plan, Undoable: undoable}, true
}

// planWithoutWords takes the words out of a plan whose run was made from a source the reader may
// no longer see. Each row keeps what it did and to what, so the person can still see which
// changes were made and undo them, and loses the words the run wrote from that source.
func planWithoutWords(plan *goingplan.Plan) *goingplan.Plan {
	if plan == nil {
		return nil
	}
	without := *plan
	without.Titles = nil
	without.Rows = slices.Clone(plan.Rows)
	for at, row := range without.Rows {
		without.Rows[at].Arguments = argumentsWithoutWords(row.Arguments)
		if row.Reason != "" {
			without.Rows[at].Reason = goingWordsHidden
		}
	}
	return &without
}

// argumentsWithoutWords keeps the arguments that name a record or a field and takes out every
// value a model wrote from what it read.
func argumentsWithoutWords(arguments json.RawMessage) json.RawMessage {
	var held map[string]any
	if len(arguments) == 0 || json.Unmarshal(arguments, &held) != nil {
		return arguments
	}
	for name, value := range held {
		if _, isText := value.(string); !isText {
			continue
		}
		switch name {
		case "issue", "project", "parent", "artifact", "ask", "comment", "message", "status", "assignee", "label", "kind", "state", "slug", "id", "target":
		default:
			held[name] = goingWordsHidden
		}
	}
	written, err := json.Marshal(held)
	if err != nil {
		return arguments
	}
	return written
}
