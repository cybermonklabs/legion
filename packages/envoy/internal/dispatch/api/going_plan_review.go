package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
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
	if _, own := s.requireOwnGoingRun(w, r, id, model.CanonicalLogin(person.ID)); !own {
		return "", nil, false
	}
	if signIn.Kind == core.GoingGrantSignIn {
		if err := s.OwnGoingSignInStands(ctx, pool, signIn); err != nil {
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
	if hidden, err := reader.InputsHidden(r.Context(), id); err != nil || hidden {
		if err != nil {
			s.WriteHandlerError(w, r, err)
		} else {
			core.WriteError(w, r, apicode.GoingPlanNotFound, "this run has proposed no plan")
		}
		return false
	}
	reader.Run = id
	said := []core.GoingSaid{{Words: plan.Summary}}
	for i := range plan.Rows {
		row := &plan.Rows[i]
		said = append(said, core.GoingDispatchSaid(row.Reason))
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
	keys := slices.Collect(maps.Keys(plan.Titles))
	for _, row := range plan.Rows {
		if row.Created != "" {
			keys = append(keys, row.Created)
		}
	}
	titles, err := reader.VisibleTitles(r.Context(), keys)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	for _, key := range keys {
		if _, visible := titles[key]; !visible {
			core.WriteError(w, r, apicode.GoingPlanNotFound, "this run has proposed no plan")
			return false
		}
	}
	written, err := core.GoingRowWords(plan.Rows)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	hides, err := reader.PlanSaidHidden(r.Context(), append(said, written...))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	lost, err := s.HidesRunWords(r.Context(), reader.Writer.Actor, id)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	without := planWithoutWords(&plan)
	if slices.Contains(hides, true) || lost && (plan.Summary != without.Summary || !slices.EqualFunc(plan.Rows, without.Rows, sameRowWords)) {
		core.WriteError(w, r, apicode.GoingPlanNotFound, "this run has proposed no plan")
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
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if input.Plan < 1 || input.Version == "" || (input.Decision != "approve" && input.Decision != "reject") ||
		(input.Decision == "reject" && len(input.Rows) != 0) || len(input.Rows) > 50 {
		core.WriteError(w, r, apicode.GoingPlanReviewInput, "send the displayed plan and version with an approve or reject decision")
		return
	}
	hidden, err := s.HidesRunWords(r.Context(), person, id)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var plan *goingplan.Plan
	err = s.withinReviewLimit(r.Context(), core.GoingCallTime, func(ctx context.Context) (err error) {
		plan, err = s.keepGoingReview(ctx, core.GoingCallTime, id, person, signIn, input, hidden)
		return err
	})
	var refused goingplan.Refusal
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		writeGoingRunNotFound(w, r)
	case errors.As(err, &refused):
		core.WriteError(w, r, apicode.GoingPlanReviewInput, refused.Error())
	case errors.Is(err, goingplan.ErrUnseen):
		core.WriteError(w, r, apicode.GoingPlanChanged, "read the current plan before reviewing it")
	case err != nil:
		s.WriteHandlerError(w, r, err)
	default:
		s.GoingRunEvents.NotifyRunChanged(id)
		if hidden {
			plan = planWithoutWords(plan)
		}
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

func (s *server) keepGoingReview(ctx context.Context, limit time.Duration, id string, person model.Actor, signIn core.GoingGrant, input goingReviewInput, lost bool) (*goingplan.Plan, error) {
	login := model.CanonicalLogin(person.ID)
	caller := core.GoingBarCaller(model.Actor{Kind: "user", ID: login, Credential: core.PersonCredential, Proven: true}, true, id)
	sights, err := s.goingReviewSights(ctx, id, caller.Actor, input)
	if err != nil {
		return nil, err
	}
	return core.WithClaimHolders(ctx, s.Server, func(ctx context.Context, holders map[string]core.PlanHolder) (*goingplan.Plan, error) {
		return s.keepGoingReviewOn(ctx, limit, id, person, signIn, input, lost, holders, sights)
	}, core.ErrPlanClaimContended)
}

func (s *server) keepGoingReviewOn(ctx context.Context, limit time.Duration, id string, person model.Actor, signIn core.GoingGrant, input goingReviewInput, lost bool, holders map[string]core.PlanHolder, sights goingplan.Sights) (*goingplan.Plan, error) {
	login := model.CanonicalLogin(person.ID)
	caller := core.GoingBarCaller(model.Actor{Kind: "user", ID: login, Credential: core.PersonCredential, Proven: true}, true, id)
	tx, err := s.Begin(ctx)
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
		return nil, core.Errorf(apicode.GoingPlanNotFound, "this run has proposed no plan")
	}
	if plan.Number != input.Plan || plan.Version != input.Version || plan.State != "waiting" || (state != "waiting" && state != "working") {
		return nil, core.Errorf(apicode.GoingPlanChanged, "read the current plan before reviewing it")
	}
	if lost && input.Decision != "reject" {
		return nil, core.Errorf(apicode.GoingPlanSourceLost,
			"you can no longer see something this plan was made from, so you cannot approve it; reject it, or ask again")
	}
	_, err = core.ReadGoingGrant(ctx, tx, id, true)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, core.Errorf(apicode.GoingPlanChanged, "this run no longer holds the credential it acts with; ask again")
	case err != nil:
		return nil, err
	}
	reader, err := s.GoingPlanBackend(ctx, tx, caller.Actor)
	if err != nil {
		return nil, err
	}
	reader.Holders = holders
	reader.Lookups.Sights = sights
	if err := reader.Release(ctx, plan); err != nil {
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
	if len(reader.Unjudged) != 0 {
		return nil, core.PlanClaimsUnjudged{Claims: reader.Unjudged}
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
			where run_id = $1::uuid and plan = $2`, id, next.Number, signIn.Kind, signIn.Generation, signIn.Expires); err != nil {
			return nil, err
		}
		if err := goingrun.MoveGrant(ctx, tx, id, goingrun.Grant{Kind: signIn.Kind, Login: signIn.Login,
			Generation: signIn.Generation, Expires: signIn.Expires, Token: signIn.Token}); err != nil {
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
		if _, err := core.ReadGoingGrant(ctx, tx, id, true); err != nil {
			return nil, err
		}
	}
	if err := s.ConfirmGoingSignInOn(ctx, tx, signIn); err != nil {
		return nil, err
	}
	reader, err = s.GoingPlanReader(ctx, tx, caller.Actor)
	if err != nil {
		return nil, err
	}
	reader.Lookups.Sights = sights
	if err := reader.Release(ctx, &next); err != nil {
		return nil, err
	}
	if err := reader.TellForAPI(ctx, &next); err != nil {
		return nil, err
	}
	if err := core.CommitMarkingUnknown(ctx, tx); err != nil {
		return nil, err
	}
	return &next, nil
}

func (s *server) confirmGoingSignInOn(ctx context.Context, q core.Queryer, grant core.GoingGrant) error {
	if grant.Kind == core.GoingGrantSignIn {
		if err := s.GoingSignInStands(ctx, q, grant, true, core.CurrentGoingMembership); err != nil {
			return endedSignInRefusal(err, "your sign-in ended")
		}
	}
	return nil
}

// endedSignInRefusal refuses the plan with message where err, from a check of a credential, says that the
// credential no longer stands or that its sign-in has to be confirmed first. Any other err is a check that
// failed, which says nothing about the credential, so a retry has to run it again.
func endedSignInRefusal(err error, message string) error {
	if core.GoingApprovalDenied(err) || errors.Is(err, identity.ErrSignInUnavailable) {
		return core.Errorf(apicode.GoingPlanChanged, "%s", message)
	}
	return err
}

func (s *server) goingReviewSights(ctx context.Context, id string, person model.Actor, input goingReviewInput) (goingplan.Sights, error) {
	sights := goingplan.Sights{}
	plan, err := goingplan.PlanOf(ctx, s.Deps.Store.Pool, id, model.CanonicalLogin(person.ID))
	if err != nil || plan == nil || plan.Number != input.Plan || plan.Version != input.Version {
		return sights, err
	}
	if !slices.ContainsFunc(plan.Rows, func(row goingplan.Row) bool { return goingplan.IsCall(row.Tool) && !row.Kept() }) {
		return sights, nil
	}
	reader, err := s.GoingPlanBackend(ctx, s.Deps.Store.Pool, person)
	if err != nil {
		return sights, err
	}
	sights.SeeReview(ctx, reader.Lookups, *plan, input.Rows)
	return sights, nil
}
