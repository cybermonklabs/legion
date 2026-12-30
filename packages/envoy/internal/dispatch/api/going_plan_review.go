package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type goingReviewInput struct {
	Decision string           `json:"decision" required:"true" enum:"approve,reject"`
	Plan     int              `json:"plan" required:"true"`
	Version  string           `json:"version" required:"true"`
	Rows     []goingplan.Tick `json:"rows,omitempty"`
}

func (s *server) signedGoingPerson(w http.ResponseWriter, r *http.Request) (string, model.Actor, goingGrant, bool) {
	person, ok := s.actingPersonWithCredential(w, r)
	if !ok {
		return "", model.Actor{}, goingGrant{}, false
	}
	id, ok := parseGoingRunID(w, r)
	if !ok {
		return "", model.Actor{}, goingGrant{}, false
	}
	grant, err := grantedRun(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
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
	said := []string{plan.Summary}
	for i := range plan.Rows {
		row := &plan.Rows[i]
		said = append(said, row.Reason)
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
	hides, err := reader.namesHidden(r.Context(), "", said)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return false
	}
	lost, err := s.hidesRunWords(r.Context(), reader.writer.actor, id)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return false
	}
	if slices.Contains(hides, true) || lost && !slices.EqualFunc(plan.Rows, planWithoutWords(&plan).Rows, sameRowWords) {
		writeError(w, r, apicode.GoingPlanNotFound, "this run has proposed no plan")
		return false
	}
	return true
}

func sameRowWords(a, b goingplan.Row) bool {
	return a.Reason == b.Reason && goingplan.SameValue(a.Arguments, b.Arguments) &&
		goingplan.SameValue(a.Before, b.Before) && goingplan.SameValue(a.After, b.After)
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
	hidden, err := s.hidesRunWords(r.Context(), person, id)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var plan *goingplan.Plan
	err = s.withinReviewLimit(r.Context(), goingCallTime, func(ctx context.Context) (err error) {
		plan, err = s.keepGoingReview(ctx, goingCallTime, id, person, signIn, input, hidden)
		return err
	})
	var refused goingplan.Refusal
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		writeGoingRunNotFound(w, r)
	case errors.As(err, &refused):
		writeError(w, r, apicode.GoingPlanReviewInput, refused.Error())
	case errors.Is(err, goingplan.ErrUnseen):
		writeError(w, r, apicode.GoingPlanChanged, "read the current plan before reviewing it")
	case err != nil:
		s.writeHandlerError(w, r, err)
	default:
		s.goingRunEvents.NotifyRunChanged(id)
		if hidden {
			plan = planWithoutWords(plan)
		}
		WriteJSON(w, http.StatusOK, plan)
	}
}

func (s *server) withinReviewLimit(ctx context.Context, limit time.Duration, review func(context.Context) error) error {
	err := store.Within(ctx, s.log(), limit, "the review of a command run's plan", review)
	var commit *commitUnknownError
	unknown := errors.As(err, &commit)
	if !errors.Is(err, store.ErrLimitReached) {
		if unknown {
			return commit.err
		}
		return err
	}
	if unknown {
		return errorf(apicode.TransactionOutcomeUnknown,
			"the review ran past its limit of %s while its commit ran, so it may have been applied: read the plan to see", limit)
	}
	return errorf(apicode.TransactionTimeout,
		"the review ran past its limit of %s and was stopped before its commit, so nothing was written, and sending it again is safe", limit)
}

func (s *server) keepGoingReview(ctx context.Context, limit time.Duration, id string, person model.Actor, signIn goingGrant, input goingReviewInput, lost bool) (*goingplan.Plan, error) {
	login := model.CanonicalLogin(person.ID)
	caller := goingBarCaller(model.Actor{Kind: "user", ID: login, Credential: personCredential, Proven: true}, true, id)
	sights, err := s.goingReviewSights(ctx, id, caller.actor, input)
	if err != nil {
		return nil, err
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	if err := store.AllowIdle(ctx, tx, limit); err != nil {
		return nil, err
	}
	state, _, err := goingrun.LockOwned(ctx, tx, id, login)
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
	if lost && input.Decision != "reject" {
		return nil, errorf(apicode.GoingPlanSourceLost,
			"you can no longer see something this plan was made from, so you cannot approve it; reject it, or ask again")
	}
	if input.Decision != "reject" && !s.worksRuns() {
		return nil, errorf(apicode.GoingChangesOff, "this deployment carries out no command-bar changes now: it sets no decision "+
			"model (DISPATCH_DECISION_MODEL) or no command-bar model, so the plan still waits for you; reject it, or approve it "+
			"once both are set")
	}
	_, err = readGoingGrant(ctx, tx, id, true)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, errorf(apicode.GoingPlanChanged, "this run no longer holds the credential it acts with; ask again")
	case err != nil:
		return nil, err
	}
	reader, err := s.goingPlanBackend(ctx, tx, caller.actor)
	if err != nil {
		return nil, err
	}
	reader.lookups.Sights = sights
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
	moved := next.State == "approved"
	if moved {
		if _, err := tx.Exec(ctx, `update going_plans set approver_kind = $3,
			approver_generation = $4, approver_expires_at = $5
			where run_id = $1::uuid and plan = $2`, id, next.Number, signIn.kind, signIn.generation, signIn.expires); err != nil {
			return nil, err
		}
		if err := goingrun.MoveGrant(ctx, tx, id, goingrun.Grant{Kind: signIn.kind, Login: signIn.login,
			Generation: signIn.generation, Expires: signIn.expires, Token: signIn.token}); err != nil {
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
	if moved {
		if _, err := readGoingGrant(ctx, tx, id, true); err != nil {
			return nil, err
		}
	}
	if err := s.confirmGoingSignInOn(ctx, tx, signIn); err != nil {
		return nil, err
	}
	reader, err = s.goingPlanReader(ctx, tx, caller.actor)
	if err != nil {
		return nil, err
	}
	reader.lookups.Sights = sights
	if err := reader.release(ctx, &next); err != nil {
		return nil, err
	}
	if err := reader.tell(ctx, &next); err != nil {
		return nil, err
	}
	if err := commitMarkingUnknown(ctx, tx); err != nil {
		return nil, err
	}
	return &next, nil
}

func (s *server) confirmGoingSignInOn(ctx context.Context, q queryer, grant goingGrant) error {
	if grant.kind == goingGrantSignIn {
		if err := s.goingSignInStands(ctx, q, grant, true, currentGoingMembership); err != nil {
			return endedSignInRefusal(err, "your sign-in ended")
		}
	}
	return nil
}

// endedSignInRefusal refuses the plan with message where err, from a check of a credential, says that the
// credential no longer stands or that its sign-in has to be confirmed first. Any other err is a check that
// failed, which says nothing about the credential, so a retry has to run it again.
func endedSignInRefusal(err error, message string) error {
	if goingApprovalDenied(err) || errors.Is(err, identity.ErrSignInUnavailable) {
		return errorf(apicode.GoingPlanChanged, "%s", message)
	}
	return err
}

func goingRowRefusal(code, message string) json.RawMessage {
	body, _ := json.Marshal(struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}{code, message})
	return body
}

func (s *server) goingReviewSights(ctx context.Context, id string, person model.Actor, input goingReviewInput) (goingplan.Sights, error) {
	sights := goingplan.Sights{}
	plan, err := goingplan.PlanOf(ctx, s.deps.Store.Pool, id, model.CanonicalLogin(person.ID))
	if err != nil || plan == nil || plan.Number != input.Plan || plan.Version != input.Version {
		return sights, err
	}
	if !slices.ContainsFunc(plan.Rows, func(row goingplan.Row) bool { return goingplan.IsCall(row.Tool) && !row.Kept() }) {
		return sights, nil
	}
	reader, err := s.goingPlanBackend(ctx, s.deps.Store.Pool, person)
	if err != nil {
		return sights, err
	}
	sights.SeeReview(ctx, reader.lookups, *plan, input.Rows)
	return sights, nil
}
