package api

import (
	"context"

	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type goingRunWithPlan struct {
	goingrun.Run
	Reply     string               `json:"reply,omitempty"`
	Plan      *goingplan.Plan      `json:"plan,omitempty"`
	Undoable  bool                 `json:"undoable"`
	Reversals []goingplan.UndoLine `json:"reversals,omitempty"`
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
		core.WriteError(w, r, apicode.GoingPlanNotFound, "this run has proposed no plan")
		return
	}
	core.WriteJSON(w, http.StatusOK, answer.Plan)
}

func (s *server) readGoingRunWithPlan(w http.ResponseWriter, r *http.Request, id string, caller model.Actor) (goingRunWithPlan, bool) {
	ctx, pool := r.Context(), s.Deps.Store.Pool
	login := model.CanonicalLogin(caller.ID)
	run, err := goingrun.Read(ctx, pool, id, login)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		writeGoingRunNotFound(w, r)
		return goingRunWithPlan{}, false
	case err != nil:
		s.WriteHandlerError(w, r, err)
		return goingRunWithPlan{}, false
	}
	answer, err := s.goingRunFor(ctx, run, caller)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return goingRunWithPlan{}, false
	}
	return answer, true
}

func (s *server) goingRunFor(ctx context.Context, run goingrun.Run, caller model.Actor) (goingRunWithPlan, error) {
	pool := s.Deps.Store.Pool
	plan, err := goingplan.PlanOf(ctx, pool, run.ID, model.CanonicalLogin(caller.ID))
	if err != nil {
		return goingRunWithPlan{}, err
	}
	if plan != nil {
		if plan, err = s.releasedGoingPlan(ctx, caller, plan); err != nil {
			return goingRunWithPlan{}, err
		}
	}
	landings, err := goingplan.Landings(ctx, pool, run.ID)
	if err != nil {
		return goingRunWithPlan{}, err
	}
	var reversals []goingplan.UndoLine
	undoable := false
	if len(landings) != 0 {
		reader, err := s.GoingPlanReader(ctx, pool, caller)
		if err == nil {
			reversals, undoable, err = goingRunReversals(ctx, reader, landings, goingrun.Ended(run.State))
		}
		if err != nil {
			return goingRunWithPlan{}, err
		}
	}
	if run.StopReason != nil && !goingReasonDispatchWrote(*run.StopReason) {
		unknown := core.GoingEndUnknown
		run.StopReason = &unknown
	}
	reply, plan, err := s.readableGoingWords(ctx, caller, &run, plan)
	return goingRunWithPlan{Run: run, Reply: reply, Plan: plan, Undoable: undoable, Reversals: reversals}, err
}

func (s *server) releasedGoingPlan(ctx context.Context, caller model.Actor, plan *goingplan.Plan) (*goingplan.Plan, error) {
	reader, err := s.GoingPlanReader(ctx, s.Deps.Store.Pool, caller)
	if err == nil {
		err = reader.Release(ctx, plan)
	}
	if err == nil {
		err = reader.TellForAPI(ctx, plan)
	}
	var refused goingplan.Refusal
	switch {
	case errors.As(err, &refused):
		return nil, nil
	case err != nil:
		return nil, err
	}
	return plan, nil
}

func (s *server) refusedGoingPlans(ctx context.Context, caller model.Actor, runs []string) (map[string]bool, error) {
	refused := make(map[string]bool, len(runs))
	for _, run := range runs {
		plan, err := goingplan.PlanOf(ctx, s.Deps.Store.Pool, run, model.CanonicalLogin(caller.ID))
		if err == nil && plan != nil {
			plan, err = s.releasedGoingPlan(ctx, caller, plan)
		}
		if err != nil {
			return nil, err
		}
		refused[run] = plan == nil
	}
	return refused, nil
}

func (s *server) readableGoingWords(ctx context.Context, caller model.Actor, run *goingrun.Run, plan *goingplan.Plan) (string, *goingplan.Plan, error) {
	pool := s.Deps.Store.Pool
	replies, err := goingrun.Replies(ctx, pool, run.ID)
	if err != nil || len(replies) == 0 && plan == nil && run.StopReason == nil {
		return "", plan, err
	}
	sights, err := s.GoingRunSights(ctx, caller, []string{run.ID})
	if err != nil {
		return "", nil, err
	}
	sight, said := sights[run.ID], slices.Clone(replies)
	if run.StopReason != nil {
		said = append(said, *run.StopReason)
	}
	reader, err := s.GoingPlanReader(ctx, pool, caller)
	if err != nil {
		return "", nil, err
	}
	reader.Run = run.ID
	hides, err := reader.NamesHidden(ctx, run.Words, said)
	if err != nil {
		return "", nil, err
	}
	if run.StopReason != nil && hides[len(replies)] {
		run.StopReason = nil
	}
	if sight.Hidden {
		plan = s.planWithoutWords(plan)
	}
	if sight.Listed && sight.Hidden && len(replies) > 0 {
		return core.GoingWordsHidden, plan, nil
	}
	unread := false
	if len(replies) > 0 {
		if unread, err = reader.InputsHidden(ctx, run.ID); err != nil {
			return "", nil, err
		}
	}
	var told []string
	for at, reply := range replies {
		if !unread && !hides[at] {
			told = append(told, reply)
		}
	}
	return strings.Join(told, "\n\n"), plan, nil
}

func (s *server) planWithoutWords(plan *goingplan.Plan) *goingplan.Plan {
	if plan == nil {
		return nil
	}
	return core.PlanWithoutWords(s.GoingAPI, plan)
}
