package going

import (
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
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
