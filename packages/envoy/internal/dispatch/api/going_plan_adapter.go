package api

import (
	"errors"
	"net/http"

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
	plan, err := goingplan.PlanOf(ctx, pool, id, login)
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
	landings, err := goingplan.Landings(ctx, pool, id)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return goingRunWithPlan{}, false
	}
	var reversals []goingplan.UndoLine
	undoable := false
	if len(landings) != 0 {
		reader, err := s.GoingPlanReader(ctx, pool, caller)
		if err == nil {
			reversals, undoable, err = goingRunReversals(ctx, reader, landings, goingrun.Ended(run.State))
		}
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return goingRunWithPlan{}, false
		}
	}
	if run.StopReason != nil && !goingReasonDispatchWrote(*run.StopReason) {
		unknown := core.GoingEndUnknown
		run.StopReason = &unknown
	}
	reply, err := goingrun.LastReply(ctx, pool, id)
	if err == nil && (reply != "" || run.StopReason != nil) {
		said := []string{reply}
		if run.StopReason != nil {
			said = append(said, *run.StopReason)
		}
		var reader *core.PlanBackend
		var hides []bool
		hidden := false
		if reader, err = s.GoingPlanReader(ctx, pool, caller); err == nil {
			reader.Run = id
			hides, err = reader.NamesHidden(ctx, run.Words, said)
		}
		if err == nil && reply != "" {
			hidden, err = reader.InputsHidden(ctx, id)
		}
		if err == nil && (hides[0] || hidden) {
			reply = ""
		}
		if err == nil && len(hides) == 2 && hides[1] {
			run.StopReason = nil
		}
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return goingRunWithPlan{}, false
	}
	return goingRunWithPlan{Run: run, Reply: reply, Plan: plan, Undoable: undoable, Reversals: reversals}, true
}
