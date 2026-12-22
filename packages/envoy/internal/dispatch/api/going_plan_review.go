package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type goingReviewInput struct {
	Decision string           `json:"decision" required:"true" enum:"approve,reject"`
	Plan     int              `json:"plan" required:"true"`
	Version  string           `json:"version" required:"true"`
	Rows     []goingplan.Tick `json:"rows,omitempty"`
}

func (s *server) signedGoingPerson(w http.ResponseWriter, r *http.Request) (string, model.Actor, goingGrant, bool) {
	id, person, ok := s.callGoingRun(w, r)
	if !ok {
		return "", model.Actor{}, goingGrant{}, false
	}
	grant, err := s.goingGrantOf(r)
	if err != nil || grant.kind == goingGrantToken {
		writeError(w, r, apicode.OAuthScopeRequired, "sign in yourself to review or undo a command run")
		return "", model.Actor{}, goingGrant{}, false
	}
	return id, person, grant, true
}

func (s *server) authorizeGoingPlanKey(w http.ResponseWriter, r *http.Request) bool {
	_, _, _, ok := s.signedGoingPerson(w, r)
	return ok
}

func (s *server) reviewGoingPlan(w http.ResponseWriter, r *http.Request) {
	id, person, signIn, ok := s.signedGoingPerson(w, r)
	if !ok {
		return
	}
	var input goingReviewInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if input.Plan < 1 || input.Version == "" || (input.Decision != "approve" && input.Decision != "reject") ||
		(input.Decision == "reject" && len(input.Rows) != 0) || len(input.Rows) > 50 {
		writeError(w, r, apicode.GoingPlanReviewInput, "send the displayed plan and version with an approve or reject decision")
		return
	}
	plan, err := s.keepGoingReview(r.Context(), id, person, signIn, input)
	var refused goingplan.Refusal
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		writeGoingRunNotFound(w, r)
	case errors.As(err, &refused):
		writeError(w, r, apicode.GoingPlanReviewInput, refused.Error())
	case err != nil:
		s.writeHandlerError(w, r, err)
	default:
		s.goingRunEvents.NotifyRunChanged(id)
		WriteJSON(w, http.StatusOK, plan)
	}
}

func (s *server) keepGoingReview(ctx context.Context, id string, person model.Actor, signIn goingGrant, input goingReviewInput) (*goingplan.Plan, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	login := model.CanonicalLogin(person.ID)
	state, until, err := goingrun.LockOwned(ctx, tx, id, login)
	if err != nil {
		return nil, err
	}
	plan, err := goingplan.PlanOf(ctx, tx, id, login)
	if err != nil {
		return nil, err
	}
	if plan == nil {
		return nil, errorf(apicode.GoingPlanNotFound, "this run has proposed no plan")
	}
	if plan.Number != input.Plan || plan.Version != input.Version || plan.State != "waiting" || (state != "waiting" && state != "working") {
		return nil, errorf(apicode.GoingPlanChanged, "read the current plan before reviewing it")
	}
	caller, err := s.goingGrantCallerOn(ctx, tx, id, until, true)
	if err != nil || !caller.actor.SameAs(person) {
		return nil, errorf(apicode.GoingPlanChanged, "the run's original credential no longer permits approval")
	}
	reader, err := s.goingPlanBackend(ctx, tx, caller.actor)
	if err != nil {
		return nil, err
	}
	if err := reader.release(ctx, plan); err != nil {
		return nil, err
	}
	next, refreshed := *plan, false
	if input.Decision == "reject" {
		next.State = "rejected"
		for i := range next.Rows {
			if next.Rows[i].State == "waiting" || next.Rows[i].State == "approved" {
				next.Rows[i].State = "skipped"
			}
		}
		next.Version, err = goingplan.Version(next)
	} else {
		next, refreshed, err = goingplan.Review(ctx, *plan, input.Rows, reader)
	}
	if err != nil {
		return nil, err
	}
	if err := goingplan.UpdateReview(ctx, tx, next); err != nil {
		return nil, err
	}
	if next.State == "approved" {
		if _, err := tx.Exec(ctx, `update going_plans set approver_kind = $3,
			approver_generation = $4, approver_expires_at = $5
			where run_id = $1::uuid and plan = $2`, id, next.Number, signIn.kind, signIn.generation, signIn.expires); err != nil {
			return nil, err
		}
	}
	if !refreshed {
		if err := goingrun.RecordPlanReview(ctx, tx, id, next.Number, input.Decision); err != nil {
			return nil, err
		}
	}
	if err := goingrun.PlanFrame(ctx, tx, id, next.Number, next.State); err != nil {
		return nil, err
	}
	switch {
	case input.Decision == "reject":
		err = goingrun.FinishPlanReview(ctx, tx, id, true)
	case refreshed:
		err = goingrun.ResumePlan(ctx, tx, id, "waiting")
	case next.State == "done":
		err = goingrun.FinishPlanReview(ctx, tx, id, false)
	default:
		err = goingrun.ResumePlan(ctx, tx, id, "queued")
	}
	if err != nil {
		return nil, err
	}
	if _, err := s.goingGrantCallerOn(ctx, tx, id, until, true); err != nil {
		return nil, errorf(apicode.GoingPlanChanged, "the run's original sign-in ended during review")
	}
	if err := s.confirmGoingSignInOn(ctx, tx, signIn); err != nil {
		return nil, err
	}
	// Check access once more after any blocking frame append or sign-in check.
	reader, err = s.goingPlanReader(ctx, tx, caller.actor)
	if err != nil {
		return nil, err
	}
	if err := reader.release(ctx, &next); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &next, nil
}

func (s *server) confirmGoingSignIn(ctx context.Context, grant goingGrant) error {
	return s.confirmGoingSignInOn(ctx, nil, grant)
}

func (s *server) confirmGoingSignInOn(ctx context.Context, q queryer, grant goingGrant) error {
	if grant.kind == goingGrantSignIn {
		if err := s.goingSignInStands(ctx, q, grant, true); err != nil {
			return errorf(apicode.GoingPlanChanged, "your sign-in ended")
		}
	}
	return nil
}

func goingRowRefusal(code, message string) json.RawMessage {
	body, _ := json.Marshal(struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}{code, message})
	return body
}
