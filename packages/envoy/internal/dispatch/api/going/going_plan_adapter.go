package going

import (
	"context"

	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type goingRunWithPlan struct {
	goingrun.Run
	WordsTree displaymodel.DisplayTree `json:"words_tree,omitempty"`
	Reply     string                   `json:"reply,omitempty"`
	Plan      *goingplan.Plan          `json:"plan,omitempty"`
	Undoable  bool                     `json:"undoable"`
	Reversals []goingplan.UndoLine     `json:"reversals,omitempty"`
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
	core.WriteJSON(w, http.StatusOK, answer.Plan)
}

func (s *Server) readGoingRunWithPlan(w http.ResponseWriter, r *http.Request, id string, caller model.Actor) (goingRunWithPlan, bool) {
	ctx := r.Context()
	run, replies, err := goingrun.ReadReplied(ctx, s.Deps.Store.Pool, id, caller)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		writeGoingRunNotFound(w, r)
		return goingRunWithPlan{}, false
	case err != nil:
		s.WriteHandlerError(w, r, err)
		return goingRunWithPlan{}, false
	}
	answer, err := s.goingRunFor(ctx, run, replies, caller)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return goingRunWithPlan{}, false
	}
	return answer, true
}

func (s *Server) goingRunFor(ctx context.Context, run goingrun.Run, replies []string, caller model.Actor) (goingRunWithPlan, error) {
	pool := s.Deps.Store.Pool
	reader, err := s.GoingPlanReader(ctx, pool, caller)
	if err != nil {
		return goingRunWithPlan{}, err
	}
	plan, err := goingplan.PlanOf(ctx, pool, run.ID, model.CanonicalLogin(caller.ID))
	if err != nil {
		return goingRunWithPlan{}, err
	}
	if plan != nil {
		if plan, err = reader.Released(ctx, plan); err != nil {
			return goingRunWithPlan{}, err
		}
	}
	landings, err := reader.Landings(ctx, run.ID)
	if err != nil {
		return goingRunWithPlan{}, err
	}
	var reversals []goingplan.UndoLine
	undoable := false
	if len(landings) != 0 {
		if reversals, undoable, err = goingRunReversals(ctx, reader, landings, goingrun.Ended(run.State)); err != nil {
			return goingRunWithPlan{}, err
		}
	}
	if run.StopReason != nil && !goingReasonDispatchWrote(*run.StopReason) {
		unknown := core.GoingEndUnknown
		run.StopReason = &unknown
	}
	reply, plan, err := s.readableGoingWords(ctx, caller, reader, &run, replies, plan)
	return goingRunWithPlan{Run: run, Reply: reply, Plan: plan, Undoable: undoable, Reversals: reversals}, err
}

func (s *Server) readableGoingWords(ctx context.Context, caller model.Actor, reader *core.PlanBackend, run *goingrun.Run, replies []string,
	plan *goingplan.Plan) (string, *goingplan.Plan, error) {
	if len(replies) == 0 && plan == nil && run.StopReason == nil {
		return "", nil, nil
	}
	sightsOf := s.GoingRunSights
	if reader.HidesNoWords() {
		sightsOf = s.ListedRunSights
	}
	sights, err := sightsOf(ctx, caller, []string{run.ID})
	if err != nil {
		return "", nil, err
	}
	sight, said := sights[run.ID], slices.Clone(replies)
	if reader.HidesNoWords() && !sight.Hidden {
		return strings.Join(replies, "\n\n"), plan, nil
	}
	if run.StopReason != nil {
		said = append(said, *run.StopReason)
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

func (s *Server) planWithoutWords(plan *goingplan.Plan) *goingplan.Plan {
	if plan == nil {
		return nil
	}
	return core.PlanWithoutWords(s.GoingAPI, plan)
}
