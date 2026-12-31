package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type goingReviewInput struct {
	Decision string           `json:"decision" required:"true" enum:"approve,reject"`
	Plan     int              `json:"plan" required:"true"`
	Version  string           `json:"version" required:"true"`
	Rows     []goingplan.Tick `json:"rows,omitempty"`
}

func (s *server) signedGoingPerson(w http.ResponseWriter, r *http.Request) (string, model.Actor, core.GoingGrant, bool) {
	person, ok := s.ActingPersonWithCredential(w, r)
	if !ok {
		return "", model.Actor{}, core.GoingGrant{}, false
	}
	id, ok := parseGoingRunID(w, r)
	if !ok {
		return "", model.Actor{}, core.GoingGrant{}, false
	}
	grant, err := grantedRun(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return "", model.Actor{}, core.GoingGrant{}, false
	}
	return id, person, grant, true
}

func (s *server) authorizeGoingPlanKey(w http.ResponseWriter, r *http.Request) bool {
	_, _, _, ok := s.signedGoingPerson(w, r)
	return ok
}

func (s *server) goingReplayReader(w http.ResponseWriter, r *http.Request) (string, *core.PlanBackend, bool) {
	id, person, signIn, ok := s.signedGoingPerson(w, r)
	if !ok {
		return "", nil, false
	}
	ctx, pool := r.Context(), s.Deps.Store.Pool
	if _, err := goingrun.Read(ctx, pool, id, model.CanonicalLogin(person.ID)); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeGoingRunNotFound(w, r)
		} else {
			s.WriteHandlerError(w, r, err)
		}
		return "", nil, false
	}
	if signIn.Kind == core.GoingGrantSignIn {
		if err := s.GoingSignInStands(ctx, pool, signIn, true, core.CurrentGoingMembership); err != nil {
			var ended core.GoingGrantEnded
			if errors.As(err, &ended) {
				core.WriteError(w, r, apicode.OAuthScopeRequired, "sign in yourself to review or undo a command run")
			} else {
				s.WriteAuthenticationError(w, r, err)
			}
			return "", nil, false
		}
	}
	reader, err := s.GoingPlanReader(ctx, pool, person)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return "", nil, false
	}
	return id, reader, true
}

func (s *server) authorizeStoredGoingPlan(w http.ResponseWriter, r *http.Request, body []byte) bool {
	id, reader, ok := s.goingReplayReader(w, r)
	if !ok {
		return false
	}
	var plan goingplan.Plan
	if err := json.Unmarshal(body, &plan); err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	if plan.Run != id || plan.Number < 1 || len(plan.Rows) == 0 {
		core.WriteError(w, r, apicode.GoingPlanNotFound, "this run has proposed no plan")
		return false
	}
	for i := range plan.Rows {
		row := &plan.Rows[i]
		before, after := row.Before, row.After
		err := reader.ReleaseRow(r.Context(), row)
		var hidden goingplan.Refusal
		switch {
		case errors.As(err, &hidden):
			core.WriteError(w, r, apicode.GoingPlanNotFound, "this run has proposed no plan")
			return false
		case err != nil:
			s.WriteHandlerError(w, r, err)
			return false
		case !bytes.Equal(before, row.Before) || !bytes.Equal(after, row.After):
			core.WriteError(w, r, apicode.GoingPlanNotFound, "this run has proposed no plan")
			return false
		}
	}
	hid, err := reader.HideHolders(r.Context(), plan.Rows)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	if hid {
		core.WriteError(w, r, apicode.GoingPlanNotFound, "this run has proposed no plan")
		return false
	}
	return true
}

func (s *server) reviewGoingPlan(w http.ResponseWriter, r *http.Request) {
	id, person, signIn, ok := s.signedGoingPerson(w, r)
	if !ok {
		return
	}
	var input goingReviewInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if input.Plan < 1 || input.Version == "" || (input.Decision != "approve" && input.Decision != "reject") ||
		(input.Decision == "reject" && len(input.Rows) != 0) || len(input.Rows) > 50 {
		core.WriteError(w, r, apicode.GoingPlanReviewInput, "send the displayed plan and version with an approve or reject decision")
		return
	}
	var plan *goingplan.Plan
	err := s.withinReviewLimit(r.Context(), core.GoingCallTime, func(ctx context.Context) (err error) {
		plan, err = s.keepGoingReview(ctx, core.GoingCallTime, id, person, signIn, input)
		return err
	})
	var refused goingplan.Refusal
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		writeGoingRunNotFound(w, r)
	case errors.As(err, &refused):
		core.WriteError(w, r, apicode.GoingPlanReviewInput, refused.Error())
	case err != nil:
		s.WriteHandlerError(w, r, err)
	default:
		s.GoingRunEvents.NotifyRunChanged(id)
		core.WriteJSON(w, http.StatusOK, plan)
	}
}

func (s *server) withinReviewLimit(ctx context.Context, limit time.Duration, review func(context.Context) error) error {
	err := store.Within(ctx, s.Log(), limit, "the review of a command run's plan", review)
	var commit *core.CommitUnknownError
	unknown := errors.As(err, &commit)
	if !errors.Is(err, store.ErrLimitReached) {
		if unknown {
			return commit.Err
		}
		return err
	}
	if unknown {
		return core.Errorf(apicode.TransactionOutcomeUnknown,
			"the review ran past its limit of %s while its commit ran, so it may have been applied: read the plan to see", limit)
	}
	return core.Errorf(apicode.TransactionTimeout,
		"the review ran past its limit of %s and was stopped before its commit, so nothing was written, and sending it again is safe", limit)
}

func (s *server) keepGoingReview(ctx context.Context, limit time.Duration, id string, person model.Actor, signIn core.GoingGrant, input goingReviewInput) (*goingplan.Plan, error) {
	tx, err := s.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	if err := store.AllowIdle(ctx, tx, limit); err != nil {
		return nil, err
	}
	login := model.CanonicalLogin(person.ID)
	state, until, err := goingrun.LockOwned(ctx, tx, id, login)
	if err != nil {
		return nil, err
	}
	plan, err := core.OwnPlan(ctx, tx, id, person)
	if err != nil {
		return nil, err
	}
	if plan == nil {
		return nil, core.Errorf(apicode.GoingPlanNotFound, "this run has proposed no plan")
	}
	if plan.Number != input.Plan || plan.Version != input.Version || plan.State != "waiting" || (state != "waiting" && state != "working") {
		return nil, core.Errorf(apicode.GoingPlanChanged, "read the current plan before reviewing it")
	}
	caller, err := s.GoingGrantCallerOn(ctx, tx, id, until, true)
	if err != nil {
		return nil, core.EndedSignInRefusal(err, "the run's original credential no longer permits approval")
	}
	if !caller.Actor.SameAs(person) {
		return nil, core.Errorf(apicode.GoingPlanChanged, "the run's original credential no longer permits approval")
	}
	reader, err := s.GoingPlanBackend(ctx, tx, caller.Actor)
	if err != nil {
		return nil, err
	}
	if err := reader.Admit(ctx, plan); err != nil {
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
	if err := store.AsOwner(ctx, tx, store.OwnerKeepsOwnRun, func(tx pgx.Tx) error {
		return storeGoingReview(ctx, tx, next, signIn, input.Decision, refreshed)
	}); err != nil {
		return nil, err
	}
	if _, err := s.GoingGrantCallerOn(ctx, tx, id, until, true); err != nil {
		return nil, core.EndedSignInRefusal(err, "the run's original sign-in ended during review")
	}
	if err := s.ConfirmGoingSignInOn(ctx, tx, signIn); err != nil {
		return nil, err
	}
	reader, err = s.GoingPlanReader(ctx, tx, caller.Actor)
	if err != nil {
		return nil, err
	}
	if err := reader.ReleaseForAPI(ctx, &next); err != nil {
		return nil, err
	}
	if err := core.CommitMarkingUnknown(ctx, tx); err != nil {
		return nil, err
	}
	return &next, nil
}

func storeGoingReview(ctx context.Context, tx pgx.Tx, plan goingplan.Plan, signIn core.GoingGrant, decision string, refreshed bool) error {
	if err := goingplan.UpdateReview(ctx, tx, plan); err != nil {
		return err
	}
	if plan.State == "approved" {
		if _, err := tx.Exec(ctx, `update going_plans set approver_kind = $3,
			approver_generation = $4, approver_expires_at = $5
			where run_id = $1::uuid and plan = $2`, plan.Run, plan.Number, signIn.Kind, signIn.Generation, signIn.Expires); err != nil {
			return err
		}
	}
	if !refreshed {
		if err := goingrun.RecordPlanReview(ctx, tx, plan.Run, plan.Number, decision); err != nil {
			return err
		}
	}
	if err := goingrun.PlanFrame(ctx, tx, plan.Run, plan.Number, plan.State); err != nil {
		return err
	}
	switch {
	case decision == "reject":
		return goingrun.FinishPlanReview(ctx, tx, plan.Run, true)
	case refreshed:
		return goingrun.ResumePlan(ctx, tx, plan.Run, "waiting")
	case plan.State == "done":
		return goingrun.FinishPlanReview(ctx, tx, plan.Run, false)
	default:
		return goingrun.ResumePlan(ctx, tx, plan.Run, "queued")
	}
}
