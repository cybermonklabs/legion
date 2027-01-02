package going

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type GoingReviewInput struct {
	Decision string           `json:"decision" required:"true" enum:"approve,reject"`
	Plan     int              `json:"plan" required:"true"`
	Version  string           `json:"version" required:"true"`
	Rows     []goingplan.Tick `json:"rows,omitempty"`
}

func (s *Server) signedGoingPerson(w http.ResponseWriter, r *http.Request) (string, model.Actor, core.GoingGrant, bool) {
	id, person, grant, err := s.goingPersonOf(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
	}
	return id, person, grant, err == nil
}

func (s *Server) goingPersonOf(r *http.Request) (string, model.Actor, core.GoingGrant, error) {
	person, err := s.PersonOf(r)
	if err != nil {
		return "", model.Actor{}, core.GoingGrant{}, err
	}
	id, err := pathRunID(r)
	if err != nil {
		return "", model.Actor{}, core.GoingGrant{}, err
	}
	grant, err := grantedRun(r)
	if err != nil {
		return "", model.Actor{}, core.GoingGrant{}, err
	}
	return id, person, grant, nil
}

func (s *Server) authorizeGoingPlanKey(w http.ResponseWriter, r *http.Request) bool {
	id, person, _, ok := s.signedGoingPerson(w, r)
	if !ok {
		return false
	}
	if _, err := s.ownGoingRun(r.Context(), id, person); err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	return true
}

func (s *Server) goingReplayReader(r *http.Request) (string, *PlanBackend, error) {
	id, person, signIn, err := s.goingPersonOf(r)
	if err != nil {
		return "", nil, err
	}
	if err := s.reviewedRunStands(r.Context(), id, person, signIn); err != nil {
		return "", nil, err
	}
	reader, err := s.GoingPlanReader(r.Context(), s.Deps.Store.Pool, person)
	return id, reader, err
}

func (s *Server) reviewedRunStands(ctx context.Context, id string, person model.Actor, signIn core.GoingGrant) error {
	if _, err := s.ownGoingRun(ctx, id, person); err != nil {
		return err
	}
	if signIn.Kind != core.GoingGrantSignIn {
		return nil
	}
	err := s.OwnGoingSignInStands(ctx, s.Deps.Store.Pool, signIn)
	if _, ended := errors.AsType[GoingGrantEnded](err); ended {
		return core.Errorf(apicode.OAuthScopeRequired, "sign in yourself to review or undo a command run")
	}
	return err
}

func (s *Server) authorizeStoredGoingPlan(w http.ResponseWriter, r *http.Request, body []byte) ([]byte, bool) {
	id, reader, err := s.goingReplayReader(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return nil, false
	}
	var plan goingplan.Plan
	if err := json.Unmarshal(body, &plan); err != nil {
		s.WriteHandlerError(w, r, err)
		return nil, false
	}
	if plan.Run != id || plan.Number < 1 || len(plan.Rows) == 0 {
		core.WriteError(w, r, apicode.GoingPlanNotFound, "this run has proposed no plan")
		return nil, false
	}
	ctx := r.Context()
	if hidden, err := reader.InputsHidden(ctx, id); err != nil || hidden {
		if err != nil {
			s.WriteHandlerError(w, r, err)
		} else {
			core.WriteError(w, r, apicode.GoingPlanNotFound, "this run has proposed no plan")
		}
		return nil, false
	}
	reader.Run = id
	for _, row := range plan.Rows {
		var err error
		if EarlierPlanRow(row) {
			err = reader.releaseEarlierRow(ctx, &row)
		} else {
			err = reader.CheckRowTarget(ctx, row)
		}
		var hidden goingplan.Refusal
		switch {
		case errors.As(err, &hidden):
			core.WriteError(w, r, apicode.GoingPlanNotFound, "this run has proposed no plan")
			return nil, false
		case err != nil:
			s.WriteHandlerError(w, r, err)
			return nil, false
		}
	}
	answer, err := keptReviewFor(ctx, reader, body, &plan)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return nil, false
	}
	said := []GoingSaid{{Words: plan.Summary}}
	for _, row := range plan.Rows {
		said = append(said, GoingDispatchSaid(row.Reason))
	}
	written, err := GoingRowWords(plan.Rows)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return nil, false
	}
	hides, err := reader.PlanSaidHidden(ctx, append(said, written...))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return nil, false
	}
	lost, err := s.HidesRunWords(ctx, reader.Writer.Actor, id)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return nil, false
	}
	if slices.Contains(hides, true) || lost && !samePlanWords(&plan, s.planWithoutWords(&plan)) {
		core.WriteError(w, r, apicode.GoingPlanNotFound, "this run has proposed no plan")
		return nil, false
	}
	return answer, true
}

func keptReviewFor(ctx context.Context, reader *PlanBackend, stored []byte, plan *goingplan.Plan) ([]byte, error) {
	cut := false
	for i := range plan.Rows {
		row := &plan.Rows[i]
		before, after := row.Before, row.After
		if err := reader.withholdUnseen(ctx, &row.Observation); err != nil {
			return nil, err
		}
		cut = cut || !bytes.Equal(before, row.Before) || !bytes.Equal(after, row.After)
	}
	told, err := reader.TellKeptForAPI(ctx, plan)
	switch {
	case err != nil:
		return nil, err
	case !cut && !told:
		return stored, nil
	}
	return keptReviewCut(stored, *plan)
}

func keptReviewCut(stored []byte, plan goingplan.Plan) ([]byte, error) {
	var members map[string]json.RawMessage
	if err := json.Unmarshal(stored, &members); err != nil {
		return nil, fmt.Errorf("decode a kept review: %w", err)
	}
	var rows []json.RawMessage
	if err := json.Unmarshal(members["rows"], &rows); err != nil {
		return nil, fmt.Errorf("decode the rows of a kept review: %w", err)
	}
	for i, row := range plan.Rows {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(rows[i], &fields); err != nil {
			return nil, fmt.Errorf("decode a row of a kept review: %w", err)
		}
		fields["before"], fields["after"] = row.Before, row.After
		delete(fields, "reason")
		if row.Reason != "" {
			fields["reason"], _ = json.Marshal(row.Reason)
		}
		cut, err := contracts.EncodeInStoredOrder(rows[i], fields)
		if err != nil {
			return nil, err
		}
		rows[i] = cut
	}
	var err error
	if members["rows"], err = json.Marshal(rows); err != nil {
		return nil, err
	}
	delete(members, "titles")
	if len(plan.Titles) != 0 {
		if members["titles"], err = json.Marshal(plan.Titles); err != nil {
			return nil, err
		}
	}
	return contracts.EncodeInStoredOrder(stored, members)
}

func samePlanWords(plan, without *goingplan.Plan) bool {
	held, err := json.Marshal(plan)
	if err != nil {
		return false
	}
	bare, err := json.Marshal(without)
	return err == nil && goingplan.SameValue(held, bare)
}

func (s *Server) reviewGoingPlan(w http.ResponseWriter, r *http.Request) {
	id, person, signIn, ok := s.signedGoingPerson(w, r)
	if !ok {
		return
	}
	var input GoingReviewInput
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
	err = s.WithinReviewLimit(r.Context(), GoingCallTime, func(ctx context.Context) (err error) {
		plan, err = s.KeepGoingReview(ctx, GoingCallTime, id, person, signIn, input, hidden)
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
			plan = s.planWithoutWords(plan)
		}
		routing.WriteJSON(w, http.StatusOK, plan)
	}
}

func (s *Server) WithinReviewLimit(ctx context.Context, limit time.Duration, review func(context.Context) error) error {
	err := store.Within(ctx, s.Log(), limit, "the review of a command run's plan", review)
	var commit *documentkit.CommitUnknownError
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

func (s *Server) KeepGoingReview(ctx context.Context, limit time.Duration, id string, person model.Actor, signIn core.GoingGrant, input GoingReviewInput, lost bool) (*goingplan.Plan, error) {
	login := model.CanonicalLogin(person.ID)
	caller := GoingBarCaller(model.Actor{Kind: "user", ID: login, Credential: core.PersonCredential, Proven: true}, true, id)
	sights, err := s.goingReviewSights(ctx, id, caller.Actor, input)
	if err != nil {
		return nil, err
	}
	return s.keepGoingReviewOn(ctx, limit, id, person, signIn, input, lost, sights)
}

func (s *Server) keepGoingReviewOn(ctx context.Context, limit time.Duration, id string, person model.Actor, signIn core.GoingGrant, input GoingReviewInput, lost bool, sights goingplan.Sights) (*goingplan.Plan, error) {
	login := model.CanonicalLogin(person.ID)
	caller := GoingBarCaller(model.Actor{Kind: "user", ID: login, Credential: core.PersonCredential, Proven: true}, true, id)
	tx, err := s.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	if err := store.AllowIdle(ctx, tx, limit); err != nil {
		return nil, err
	}
	state, err := goingrun.LockOwned(ctx, tx, id, person)
	if err != nil {
		return nil, err
	}
	plan, err := goingplan.PlanOf(ctx, tx, id, model.CanonicalLogin(person.ID))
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
	if earlierPlan(plan) && input.Decision != "reject" {
		return nil, goingPlanFromEarlier()
	}
	_, err = ReadGoingGrant(ctx, tx, id, true)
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
	reader.Lookups.Sights = sights
	if err := reader.ReleaseForAPI(ctx, plan); err != nil {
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
			where run_id = $1::uuid and plan = $2`, id, next.Number, signIn.Kind, signIn.Generation, signIn.Expires); err != nil {
			return nil, err
		}
		if _, err := tx.Exec(ctx, `update going_plan_rows set tries = 0
			where run_id = $1::uuid and plan = $2 and state = 'approved'`, id, next.Number); err != nil {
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
		if _, err := ReadGoingGrant(ctx, tx, id, true); err != nil {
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
	if err := reader.ReleaseForAPI(ctx, &next); err != nil {
		return nil, err
	}
	if err := reader.TellForAPI(ctx, &next); err != nil {
		return nil, err
	}
	if err := documentkit.CommitMarkingUnknown(ctx, tx); err != nil {
		return nil, err
	}
	return &next, nil
}

func (s *Server) goingReviewSights(ctx context.Context, id string, person model.Actor, input GoingReviewInput) (goingplan.Sights, error) {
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
	reader.Lookups.Lists = &goingplan.ListReads{}
	sights.SeeReview(ctx, reader.Lookups, *plan, input.Rows)
	return sights, nil
}

func (s *Server) OwnGoingSignInStands(ctx context.Context, q core.Queryer, signIn core.GoingGrant) error {
	defer core.AuthTimeOf(ctx).Span()()
	return s.GoingSignInStands(ctx, q, signIn, true, CurrentGoingMembership)
}

// ConfirmGoingSignInOn checks, before a person's review or Undo commits, that the sign-in the request came
// with still stands, and refuses the request as its start would where it does not.
func (s *Server) ConfirmGoingSignInOn(ctx context.Context, q core.Queryer, grant core.GoingGrant) error {
	if grant.Kind == core.GoingGrantSignIn {
		if err := s.OwnGoingSignInStands(ctx, q, grant); err != nil {
			return endedSignInRefusal(err)
		}
	}
	return nil
}

func endedSignInRefusal(err error) error {
	switch {
	case errors.Is(err, identity.ErrSignInUnavailable):
		code, message := identity.Refusal(err)
		return core.Errorf(code, "%s", message)
	case goingApprovalDenied(err):
		return core.Errorf(apicode.NoIdentity, "your sign-in ended, so this write was not saved; sign in again")
	}
	return err
}
