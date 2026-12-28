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
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type goingReviewInput struct {
	Decision string           `json:"decision" required:"true" enum:"approve,reject"`
	Plan     int              `json:"plan" required:"true"`
	Version  string           `json:"version" required:"true"`
	Rows     []goingplan.Tick `json:"rows,omitempty"`
}

type goingRevisionInput struct {
	Plan        int     `json:"plan" required:"true"`
	Version     string  `json:"version" required:"true"`
	Row         *int    `json:"row" required:"true" nullable:"false"`
	ReplaceWith *string `json:"replace_with" required:"true" nullable:"false"`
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
	s.protectGoingWrite(r, id, person, grant)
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
	if err := s.checkGoingReplay(r, person, id); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeGoingRunNotFound(w, r)
		} else {
			s.writeHandlerError(w, r, err)
		}
		return "", nil, false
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
	if err := protectGoingPlan(r, &plan); err != nil {
		s.writeHandlerError(w, r, err)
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
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if input.Plan < 1 || input.Version == "" || (input.Decision != "approve" && input.Decision != "reject") ||
		(input.Decision == "reject" && len(input.Rows) != 0) || len(input.Rows) > 50 {
		writeError(w, r, apicode.GoingPlanReviewInput, "send the displayed plan and version with an approve or reject decision")
		return
	}
	plan, err := s.keepGoingReview(s.withGoingSignIn(r.Context(), signIn), id, person, signIn, input, nil)
	s.sendGoingPlanChange(w, r, id, plan, http.StatusOK, err)
}

func (s *server) reviseGoingPlan(w http.ResponseWriter, r *http.Request) {
	id, person, signIn, ok := s.signedGoingPerson(w, r)
	if !ok {
		return
	}
	var input goingRevisionInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if input.Plan < 1 || input.Version == "" || input.Row == nil || input.ReplaceWith == nil {
		writeError(w, r, apicode.GoingPlanReviewInput, "send the displayed plan, version, row and new replacement text")
		return
	}
	review := goingReviewInput{Plan: input.Plan, Version: input.Version}
	plan, err := s.keepGoingReview(s.withGoingSignIn(r.Context(), signIn), id, person, signIn, review, &input)
	s.sendGoingPlanChange(w, r, id, plan, http.StatusCreated, err)
}

func (s *server) sendGoingPlanChange(w http.ResponseWriter, r *http.Request, id string, plan *goingplan.Plan, status int, err error) {
	var refused goingplan.Refusal
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		writeGoingRunNotFound(w, r)
	case errors.As(err, &refused):
		writeError(w, r, apicode.GoingPlanReviewInput, refused.Error())
	case err != nil:
		s.writeHandlerError(w, r, err)
	default:
		if out := goingResponseOf(r); out != nil {
			// Claim skips the run while the approval response holds its row lock.
			out.wakeRun = id
		} else {
			s.goingRunEvents.NotifyRunChanged(id)
		}
		if err := protectGoingPlan(r, plan); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		WriteJSON(w, status, plan)
	}
}

func (s *server) keepGoingReview(ctx context.Context, id string, person model.Actor, signIn goingGrant, input goingReviewInput, revision *goingRevisionInput) (*goingplan.Plan, error) {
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
	if err := checkGoingInputs(ctx, tx, person, id, false); err != nil {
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
	if revision != nil && state != "waiting" {
		return nil, errorf(apicode.GoingPlanChanged, "wait for the draft to be ready for review")
	}
	// A new owner sign-in can replace an older cookie. A token-started run
	// must still pass the original token's scope, owner, expiry and revocation
	// checks before transfer. Lock both the run grant and the live token.
	var replacingCookie bool
	if input.Decision == "approve" {
		if signIn.login != login || signIn.kind == goingGrantToken {
			return nil, errorf(apicode.GoingPlanChanged, "only the signed-in owner can approve")
		}
		if err := tx.QueryRow(ctx, `select kind='sign_in' and token_id is null
			from going_run_grants where run_id=$1::uuid and login=$2 for update`, id, login).Scan(&replacingCookie); err != nil {
			return nil, err
		}
	}
	var caller resolvedCaller
	if replacingCookie {
		if err := s.confirmGoingSignInOn(ctx, tx, signIn); err != nil {
			return nil, err
		}
		caller = goingBarCaller(person, true, id)
	} else {
		caller, err = s.goingGrantCallerOn(ctx, tx, id, until, true)
		if err != nil || !caller.actor.SameAs(person) {
			return nil, errorf(apicode.GoingPlanChanged, "the run's original credential no longer permits approval")
		}
	}
	if caller.actor.Credential != nil && caller.actor.Credential.TokenID != "" {
		if err := checkGoingInputs(ctx, tx, caller.actor, id, false); err != nil {
			return nil, err
		}
	}
	reader, err := s.goingPlanBackend(ctx, tx, caller.actor)
	if err != nil {
		return nil, err
	}
	if err := reader.release(ctx, plan); err != nil {
		return nil, err
	}
	next, refreshed := *plan, false
	switch {
	case revision != nil:
		next, err = goingplan.ReviseSuggestion(ctx, *plan, *revision.Row, *revision.ReplaceWith, reader)
		if errors.Is(err, goingplan.ErrDraftChanged) {
			return nil, errorf(apicode.GoingPlanChanged, "the document changed after this draft was shown")
		}
		refreshed = true
	case input.Decision == "reject":
		next.State = "rejected"
		for i := range next.Rows {
			if next.Rows[i].State == "waiting" || next.Rows[i].State == "approved" {
				next.Rows[i].State = "skipped"
			}
		}
		next.Version, err = goingplan.Version(next)
	default:
		next, refreshed, err = goingplan.Review(ctx, *plan, input.Rows, reader)
	}
	if err != nil {
		return nil, err
	}
	if err := goingplan.UpdateReview(ctx, tx, next); err != nil {
		return nil, err
	}
	if next.State == "approved" {
		if caller.actor.Credential != nil && caller.actor.Credential.TokenID != "" {
			if err := reader.keepTransferredReviewRevisions(ctx, tx, next); err != nil {
				return nil, err
			}
		}
		available, err := goingrun.ReserveResume(ctx, tx, login)
		if err != nil {
			return nil, err
		}
		if !available {
			return nil, errorf(apicode.GoingPlanChanged, "the run cannot rejoin the queue yet; wait for a slot and approve again")
		}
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
	if err := s.holdGoingAuthority(ctx, tx, id, person, signIn); err != nil {
		return nil, err
	}
	reader, err = s.goingPlanReader(ctx, tx, caller.actor)
	if err != nil {
		return nil, err
	}
	if err := reader.release(ctx, &next); err != nil {
		return nil, err
	}
	if !replacingCookie {
		if _, err := s.goingGrantCallerOn(ctx, tx, id, until, true); err != nil {
			return nil, errorf(apicode.GoingPlanChanged, "the run's original credential expired or was revoked during review")
		}
	}
	if next.State == "approved" {
		// The token row is held against revocation and scope changes. Expiry
		// keeps advancing even under that lock, so test it at the handoff.
		tag, err := tx.Exec(ctx, `update going_run_grants
			set kind=$3, generation=$4, expires_at=$5, token_id=null, granted_at=clock_timestamp()
			where run_id=$1::uuid and login=$2 and (token_id is null or exists (
				select from agent_tokens t where t.id=going_run_grants.token_id and t.expires_at > clock_timestamp()
			))`, id, login, signIn.kind, signIn.generation, signIn.expires)
		if err != nil {
			return nil, err
		}
		if tag.RowsAffected() != 1 {
			return nil, errorf(apicode.GoingPlanChanged, "the starting credential expired before approval")
		}
		if _, err := s.goingGrantCallerOn(ctx, tx, id, until, true); err != nil {
			return nil, errorf(apicode.GoingPlanChanged, "the approving credential is no longer current")
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &next, nil
}

func (b *planBackend) keepTransferredReviewRevisions(ctx context.Context, tx pgx.Tx, plan goingplan.Plan) error {
	type keptRow struct {
		Row   int `json:"row"`
		Shown struct {
			goingplan.Observation
			ReviewedIssueSequence int `json:"reviewed_issue_sequence"`
		} `json:"shown"`
	}
	var kept []keptRow
	for _, row := range plan.Rows {
		if row.State != "approved" || !goingPlanRelationshipRow(row) {
			continue
		}
		issue, err := b.issue(ctx, row.Issue)
		if err != nil {
			return err
		}
		saved := keptRow{Row: row.Number}
		saved.Shown.Observation = row.Observation
		saved.Shown.ReviewedIssueSequence = issue.LastSeq
		kept = append(kept, saved)
	}
	if len(kept) == 0 {
		return nil
	}
	body, err := json.Marshal(kept)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `update going_plan_rows n set shown = r.shown
		from json_to_recordset($3::json) as r(row integer, shown json)
		where n.run_id=$1::uuid and n.plan=$2 and n.row=r.row`, plan.Run, plan.Number, body)
	return err
}

// Check the recorded inputs again under the same transaction as the write.
// Hold the sign-in generation through commit, not just through the last SELECT.
func (s *server) holdGoingAuthority(ctx context.Context, tx pgx.Tx, id string, person model.Actor, grant goingGrant) error {
	if err := checkGoingInputs(ctx, tx, person, id, true); err != nil {
		return err
	}
	if grant.kind == goingGrantSignIn {
		if err := store.ExecLockWait(ctx, tx, `select generation from user_sessions where login=$1 for share`, grant.login); err != nil {
			return err
		}
	}
	return s.confirmGoingSignInOn(ctx, tx, grant)
}

func (s *server) withGoingSignIn(ctx context.Context, grant goingGrant) context.Context {
	if grant.kind != goingGrantIAP {
		return ctx
	}
	return store.WithBeforeCommit(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return s.confirmGoingSignInOn(ctx, tx, grant)
	})
}

func (s *server) confirmGoingSignInOn(ctx context.Context, q queryer, grant goingGrant) error {
	if grant.kind == goingGrantIAP && grant.assertion != "" {
		if err := s.checkGoingReaderOn(ctx, q, grant); err != nil {
			return errorf(apicode.GoingPlanChanged, "your proxy sign-in ended")
		}
	}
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
