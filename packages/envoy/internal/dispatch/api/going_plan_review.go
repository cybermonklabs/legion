package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type goingReviewInput struct {
	Decision string           `json:"decision" required:"true" enum:"approve,reject"`
	Plan     int              `json:"plan" required:"true"`
	Version  string           `json:"version" required:"true"`
	Rows     []goingplan.Tick `json:"rows,omitempty"`
}

func (s *server) signedGoingPerson(w http.ResponseWriter, r *http.Request) (string, model.Actor, goingGrant, bool) {
	caller, ok := r.Context().Value(resolvedCallerKey{}).(resolvedCaller)
	if !ok {
		s.writeAuthenticationError(w, r, identity.ErrNoIdentity)
		return "", model.Actor{}, goingGrant{}, false
	}
	person, ok := s.actingResolvedPerson(w, r, caller.actor, caller.err)
	if !ok {
		return "", model.Actor{}, goingGrant{}, false
	}
	id, ok := parseGoingRunID(w, r)
	if !ok {
		return "", model.Actor{}, goingGrant{}, false
	}
	grant, err := s.goingGrantFor(r, caller.actor, caller.human)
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

func (s *server) goingReplayReader(w http.ResponseWriter, r *http.Request) (string, *planBackend, bool) {
	id, person, signIn, ok := s.signedGoingPerson(w, r)
	if !ok {
		return "", nil, false
	}
	ctx, pool := r.Context(), s.deps.Store.Pool
	if _, err := goingrun.Read(ctx, pool, id, model.CanonicalLogin(person.ID)); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeGoingRunNotFound(w, r)
		} else {
			s.writeHandlerError(w, r, err)
		}
		return "", nil, false
	}
	if signIn.kind == goingGrantSignIn {
		if err := s.goingSignInStands(ctx, pool, signIn, true, currentGoingMembership); err != nil {
			var ended goingGrantEnded
			if errors.As(err, &ended) {
				writeError(w, r, apicode.OAuthScopeRequired, "sign in yourself to review or undo a command run")
			} else {
				s.writeAuthenticationError(w, r, err)
			}
			return "", nil, false
		}
	}
	reader, err := s.goingPlanReader(ctx, pool, person)
	if err != nil {
		s.writeHandlerError(w, r, err)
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
		s.writeHandlerError(w, r, err)
		return false
	}
	if plan.Run != id || plan.Number < 1 || len(plan.Rows) == 0 {
		writeError(w, r, apicode.GoingPlanNotFound, "this run has proposed no plan")
		return false
	}
	for i := range plan.Rows {
		row := &plan.Rows[i]
		before, after := row.Before, row.After
		err := reader.releaseRow(r.Context(), row)
		var hidden goingplan.Refusal
		switch {
		case errors.As(err, &hidden):
			writeError(w, r, apicode.GoingPlanNotFound, "this run has proposed no plan")
			return false
		case err != nil:
			s.writeHandlerError(w, r, err)
			return false
		case !bytes.Equal(before, row.Before) || !bytes.Equal(after, row.After):
			writeError(w, r, apicode.GoingPlanNotFound, "this run has proposed no plan")
			return false
		}
	}
	return true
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
	var (
		plan   *goingplan.Plan
		caller model.Actor
	)
	prepare := func(ctx context.Context, previews goingDocumentPreviews) error {
		pool := s.deps.Store.Pool
		current, err := goingplan.PlanOf(ctx, pool, id, model.CanonicalLogin(person.ID))
		if err != nil {
			return err
		}
		if current == nil || current.Number != input.Plan || current.Version != input.Version || current.State != "waiting" {
			return errorf(apicode.GoingPlanChanged, "read the current plan before reviewing it")
		}
		reader, err := s.goingPlanBackend(ctx, pool, caller)
		if err != nil {
			return err
		}
		reader.previews = previews
		_, _, err = goingplan.Review(ctx, *current, input.Rows, reader)
		return err
	}
	err := withGoingDocumentPreviews(ctx, prepare, func(ctx context.Context, previews goingDocumentPreviews) error {
		var err error
		plan, err = s.keepGoingReviewInTry(ctx, id, person, signIn, input, previews, &caller)
		return err
	}, errorf(apicode.GoingPlanChanged, "the document changed while reviewing the plan; read the current plan"))
	return plan, err
}

func (s *server) keepGoingReviewInTry(ctx context.Context, id string, person model.Actor, signIn goingGrant, input goingReviewInput, previews goingDocumentPreviews, preparing *model.Actor) (*goingplan.Plan, error) {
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
	*preparing = caller.actor
	reader, err := s.goingPlanBackend(ctx, tx, caller.actor)
	if err != nil {
		return nil, err
	}
	if err := reader.release(ctx, plan); err != nil {
		return nil, err
	}
	next, refreshed := *plan, false
	reader.previews, reader.previewOnly = previews, true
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

func (s *server) confirmGoingSignInOn(ctx context.Context, q queryer, grant goingGrant) error {
	if grant.kind == goingGrantSignIn {
		if err := s.goingSignInStands(ctx, q, grant, true, currentGoingMembership); err != nil {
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
