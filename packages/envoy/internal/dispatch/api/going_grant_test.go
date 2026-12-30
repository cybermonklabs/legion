package api

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestCommandBarRunGrantResolvesWithAnActingMark(t *testing.T) {
	t.Parallel()
	handler, db, _, served := newRegisteredTestServer(t, testServerOptions{})
	run := startCommandBarRun(t, handler, "alice")
	var kind, login string
	var token *string
	if err := db.Pool.QueryRow(t.Context(), `select kind, login, token_id::text from going_run_grants where run_id = $1`, run).Scan(&kind, &login, &token); err != nil {
		t.Fatal(err)
	}
	if kind != "header" || login != "alice" || token != nil {
		t.Fatalf("grant = %q, %q, %v; want Alice's header identity and no token", kind, login, token)
	}
	caller, err := served.goingGrantCallerOn(t.Context(), served.deps.Store.Pool, run, time.Now().Add(time.Hour), false)
	if err != nil {
		t.Fatal(err)
	}
	actor := caller.actor.Recorded()
	if actor.Act == nil || actor.Act.Agent != model.ActAgentCommandBar || actor.Act.Run != run {
		t.Fatalf("recorded act = %+v, want command bar run %s", actor.Act, run)
	}
	unmarked := actor
	unmarked.Act = nil
	if !actor.SameCredential(unmarked) {
		t.Fatal("the acting mark changed the credential")
	}
}

func TestCommandSignInFenceRefusesLapsedMembershipWithoutEndingTheSession(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	ctx, pool := t.Context(), w.db.Pool
	cookieIdentity := w.server.deps.Identity.(identity.CookieIdentity)
	cookieIdentity.Membership.Rule = identity.DomainRule{}
	session, ok := auth.VerifySession(w.aliceCookie.Value, cookieIdentity.SigningKey)
	if !ok {
		t.Fatal("the fixture's session did not verify")
	}
	grant := goingGrant{kind: goingGrantSignIn, login: session.Login, generation: &session.Generation, expires: &session.Expires}
	if err := w.server.confirmGoingSignInOn(ctx, pool, grant); err != nil {
		t.Fatalf("fresh membership: %v", err)
	}
	broken, breakIt := context.WithCancel(ctx)
	breakIt()
	var refusal *apiError
	if err := w.server.confirmGoingSignInOn(broken, pool, grant); err == nil || errors.As(err, &refusal) {
		t.Fatalf("a read that failed: %v, want the fault itself and not an ended sign-in", err)
	}
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Original ferry timetable")
	path, _ := w.propose(t, "Rename the ferry timetable", e4Rename(t, issue, "Approved ferry timetable"))
	plan := w.readPlan(t, path)
	if _, err := pool.Exec(ctx, `update people set sub = null, confirmed_at = now() - interval '2 hours' where email = $1`, session.Login); err != nil {
		t.Fatal(err)
	}
	if err := w.server.confirmGoingSignInOn(ctx, pool, grant); !errors.As(err, &refusal) || refusal.code != apicode.GoingPlanChanged {
		t.Fatalf("lapsed membership: %v, want GOING_PLAN_CHANGED", err)
	}
	refusal = nil
	if _, err := w.server.keepGoingReview(ctx, goingCallTime, plan.Run, model.Actor{Kind: "user", ID: session.Login}, grant,
		goingReviewInput{Decision: "approve", Plan: plan.Number, Version: plan.Version}, false); !errors.As(err, &refusal) || refusal.code != apicode.GoingPlanChanged {
		t.Fatalf("review of a run whose person's membership lapsed: %v, want GOING_PLAN_CHANGED", err)
	}
	generation, found, err := cookieIdentity.Sessions.CurrentSessionGeneration(ctx, session.Login)
	if err != nil || !found || generation != session.Generation {
		t.Fatalf("the command fence changed the session generation: %d, found=%t, err=%v; want %d", generation, found, err, session.Generation)
	}
	membership, found, err := cookieIdentity.Membership.People.Membership(ctx, session.Login)
	if err != nil || !found || membership.RefreshToken != "fixture-refresh-token" {
		t.Fatalf("the command fence changed the recorded membership: found=%t, err=%v", found, err)
	}
}

func TestCommandBarRunGrantEndsWhenItsTokenExpires(t *testing.T) {
	t.Parallel()
	handler, db, _, served := newRegisteredTestServer(t, testServerOptions{})
	token := mintPersonalToken(t, handler, "alice", "command runner", []string{model.ScopePerson})
	res := agentRequest(t, handler, http.MethodPost, commandBarRuns, map[string]string{"words": "What changed?"}, token.Token)
	if res.Code != http.StatusCreated {
		t.Fatalf("token starts run: HTTP %d %s", res.Code, res.Body)
	}
	run := decodeBody[struct{ ID string }](t, res).ID
	budgetEnds := time.Now().Add(time.Hour)
	caller, err := served.goingGrantCallerOn(t.Context(), served.deps.Store.Pool, run, budgetEnds, false)
	if err != nil || caller.actor.Credential == nil || caller.actor.Credential.TokenID != token.ID {
		t.Fatalf("live token grant did not resolve the run's credential: %v", err)
	}
	ctx := t.Context()
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := served.goingGrantCallerOn(ctx, tx, run, budgetEnds, true); err != nil {
		t.Fatalf("live token did not resolve under the grant lock: %v", err)
	}
	var expiredAfterBegin bool
	err = tx.QueryRow(ctx, `update agent_tokens set expires_at = statement_timestamp()
		where id = $1 returning expires_at > transaction_timestamp()`, token.ID).Scan(&expiredAfterBegin)
	if err != nil || !expiredAfterBegin {
		t.Fatalf("expire the token after the transaction began: after=%t (%v)", expiredAfterBegin, err)
	}
	_, err = served.goingGrantCallerOn(ctx, tx, run, budgetEnds, true)
	var heldEnded goingGrantEnded
	if !errors.As(err, &heldEnded) || heldEnded.Reason != "TOKEN_EXPIRED" {
		t.Fatalf("held token grant: got %v, want TOKEN_EXPIRED", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	_, err = served.goingGrantCallerOn(t.Context(), served.deps.Store.Pool, run, budgetEnds, false)
	var ended goingGrantEnded
	if !errors.As(err, &ended) || ended.Reason != "TOKEN_EXPIRED" {
		t.Fatalf("expired token grant: got %v, want TOKEN_EXPIRED", err)
	}

	if _, err := db.Pool.Exec(ctx, `update agent_tokens set expires_at = statement_timestamp() + interval '1 hour' where id = $1`, token.ID); err != nil {
		t.Fatal(err)
	}
	holder, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx, `select id from agent_tokens where id = $1 for update`, token.ID); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		waiter, err := db.Pool.Begin(ctx)
		if err != nil {
			done <- err
			return
		}
		defer waiter.Rollback(ctx)
		_, err = served.goingGrantCallerOn(ctx, waiter, run, budgetEnds, true)
		done <- err
	}()
	waitForDatabaseLocks(t, holder, 1)
	if _, err := holder.Exec(ctx, `update agent_tokens set expires_at = statement_timestamp() where id = $1`, token.ID); err != nil {
		t.Fatal(err)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	err = testwait.Receive(t, "the token grant after the row lock", done)
	var afterLock goingGrantEnded
	if !errors.As(err, &afterLock) || afterLock.Reason != "TOKEN_EXPIRED" {
		t.Fatalf("token grant after lock wait: got %v, want TOKEN_EXPIRED", err)
	}
}
