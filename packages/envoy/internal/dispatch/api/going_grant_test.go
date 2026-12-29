package api

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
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
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Original ferry timetable")
	path, _ := w.propose(t, "Rename the ferry timetable", e4Rename(t, issue, "Approved ferry timetable"))
	plan := w.readPlan(t, path)
	if _, err := pool.Exec(ctx, `update people set sub = null, confirmed_at = now() - interval '2 hours' where email = $1`, session.Login); err != nil {
		t.Fatal(err)
	}
	var refusal *apiError
	if err := w.server.confirmGoingSignInOn(ctx, pool, grant); !errors.As(err, &refusal) || refusal.code != apicode.GoingPlanChanged {
		t.Fatalf("lapsed membership: %v, want GOING_PLAN_CHANGED", err)
	}
	refusal = nil
	if _, err := w.server.keepGoingReview(ctx, goingCallTime, plan.Run, model.Actor{Kind: "user", ID: session.Login}, grant,
		goingReviewInput{Decision: "approve", Plan: plan.Number, Version: plan.Version}); !errors.As(err, &refusal) || refusal.code != apicode.GoingPlanChanged {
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

func TestCommandBarWorkerChecksAStoredIAPGrant(t *testing.T) {
	t.Parallel()
	hold := newGoogleHold(t)
	const person = "ada@" + holdDomainOfTheseTests
	hold.signIn(person, "g-ada")
	ctx := t.Context()
	generation, err := hold.sessions.EnsureSession(ctx, person)
	if err != nil {
		t.Fatal(err)
	}
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(person, generation, testSigningKey, false))
	if err != nil {
		t.Fatal(err)
	}
	handler, db, _, served := newRegisteredTestServer(t, testServerOptions{
		store: hold.database, standing: hold.membership,
		identity: identity.CookieIdentity{SigningKey: testSigningKey, Sessions: hold.sessions, Membership: hold.membership},
	})
	if _, err := hold.membership.Confirm(ctx, person); err != nil {
		t.Fatalf("fixture membership must stand: %v", err)
	}
	create := httptest.NewRequest(http.MethodPost, commandBarRuns, strings.NewReader(`{"words":"What changed?"}`))
	create.Header.Set("Content-Type", "application/json")
	create.AddCookie(cookie)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, create)
	if response.Code != http.StatusCreated {
		t.Fatalf("create a run with a cookie: HTTP %d %s", response.Code, response.Body)
	}
	run := decodeBody[struct{ ID string }](t, response).ID
	client, call := claimCommandBarGrant(t, served, run)
	t.Run("stored sign-in grant refuses a hold", func(t *testing.T) {
		holdPerson(t, db, person, "")
		defer releasePerson(t, db, person)
		requireHeldCommandBarGrant(t, client, call)
	})
	tag, err := db.Pool.Exec(ctx, `
		update going_run_grants set kind = 'iap', generation = null, expires_at = null
		where run_id = $1 and kind = 'sign_in' and login = $2`, run, person)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("convert one real cookie grant to a stored IAP grant: %v (%v)", tag, err)
	}
	t.Run("transaction refuses a lapsed membership without refreshing it", func(t *testing.T) {
		hold.confirmedAgo(person, 2*time.Hour)
		before := hold.google.Refreshes()
		tx, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		_, err = served.goingGrantCallerOn(ctx, tx, run, time.Now().Add(time.Hour), true)
		if !errors.Is(err, identity.ErrSignInUnavailable) {
			t.Fatalf("lapsed membership under the grant lock: got %v, want a refusal without refresh", err)
		}
		if got := hold.google.Refreshes(); got != before {
			t.Fatalf("the grant check under the lock asked the issuer %d times, want none", got-before)
		}
	})
	t.Run("worker refreshes the lapsed membership within budget", func(t *testing.T) {
		before := hold.google.Refreshes()
		requireCommandBarGrantRead(t, client, call, person)
		if got := hold.google.Refreshes(); got != before+1 {
			t.Fatalf("the worker asked the issuer %d times, want one refresh", got-before)
		}
	})
	t.Run("refused while held within budget", func(t *testing.T) {
		holdPerson(t, db, person, "")
		if _, err := hold.membership.Confirm(ctx, person); err != nil {
			t.Fatalf("the hold must be what stops the run: membership does not stand: %v", err)
		}
		requireHeldCommandBarGrant(t, client, call)
	})
	t.Run("transaction refuses a recorded hold within budget", func(t *testing.T) {
		tx, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		_, err = served.goingGrantCallerOn(ctx, tx, run, time.Now().Add(time.Hour), true)
		var ended goingGrantEnded
		if !errors.As(err, &ended) || ended.Reason != "MEMBERSHIP_HELD" {
			t.Fatalf("stored grant under the lock: got %v, want MEMBERSHIP_HELD", err)
		}
	})
	t.Run("expired budget wins over the hold", func(t *testing.T) {
		tag, err := db.Pool.Exec(ctx, `
			update going_runs set budget_used = budget_used || '{"working_ms": 1200000}'::jsonb
			where id = $1 and lease_token = $2 and lease_ends_at > clock_timestamp()`, run, call.LeaseToken)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("exhaust a still-live lease's work budget: %v (%v)", tag, err)
		}
		requireCommandBarGrantRefusal(t, client, call, "SIGN_IN_EXPIRED", "SIGN_IN_EXPIRED: the sign-in this run acts with has expired")
	})
}

func TestCommandBarWorkerRefusesAHeldPersonalTokenGrant(t *testing.T) {
	t.Parallel()
	hold := newGoogleHold(t)
	const person = "ada@" + holdDomainOfTheseTests
	hold.signIn(person, "g-ada")
	handler, db, _, served := newRegisteredTestServer(t, testServerOptions{store: hold.database, standing: hold.membership})
	token := personalTokenOwnedBy(t, db, person, model.ScopePerson)
	response := agentRequest(t, handler, http.MethodPost, commandBarRuns, goingRunInput{Words: "What changed?"}, token)
	if response.Code != http.StatusCreated {
		t.Fatalf("create a run with a personal token: HTTP %d %s", response.Code, response.Body)
	}
	run := decodeBody[struct{ ID string }](t, response).ID
	client, call := claimCommandBarGrant(t, served, run)
	requireCommandBarGrantRead(t, client, call, person)
	t.Run("grace crosses after authorization", func(t *testing.T) {
		ctx := t.Context()
		hold.google.FailToken(http.StatusServiceUnavailable, "")
		defer hold.google.FailToken(0, "")
		defer hold.confirmedAgo(person, 0)
		hold.confirmedAgo(person, 24*time.Hour-time.Minute)
		requireCommandBarGrantRead(t, client, call, person)
		refreshes := hold.google.Refreshes()
		locked := func() (resolvedCaller, error) {
			t.Helper()
			tx, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			return served.goingGrantCallerOn(ctx, tx, run, time.Now().Add(time.Hour), true)
		}
		if caller, err := locked(); err != nil || caller.actor.ID != person {
			t.Fatalf("locked recheck before grace expires: actor %q, %v; want %s", caller.actor.ID, err, person)
		}
		hold.confirmedAgo(person, 24*time.Hour+time.Second)
		if hold.recordsAHold(person) {
			t.Fatal("the fixture must cross the grace boundary without recording a hold")
		}
		_, err := locked()
		var ended goingGrantEnded
		if !errors.As(err, &ended) || ended.Reason != "MEMBERSHIP_HELD" {
			t.Errorf("locked recheck after grace expires: got %v, want MEMBERSHIP_HELD", err)
		}
		if got := hold.google.Refreshes(); got != refreshes {
			t.Errorf("locked rechecks asked the issuer %d times, want none", got-refreshes)
		}
	})
	t.Run("refused while held", func(t *testing.T) {
		holdPerson(t, db, person, "")
		requireHeldCommandBarGrant(t, client, call)
	})
	t.Run("revocation wins over the hold", func(t *testing.T) {
		tag, err := db.Pool.Exec(t.Context(), `
			update agent_tokens set revoked_at = clock_timestamp()
			where id = (select token_id from going_run_grants where run_id = $1 and kind = 'token')`, run)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("revoke the personal token in the run's grant: %v (%v)", tag, err)
		}
		requireCommandBarGrantRefusal(t, client, call, "TOKEN_REVOKED", "TOKEN_REVOKED: the agent token this run acts with was revoked")
	})
}

func claimCommandBarGrant(t *testing.T, served *server, run string) (agentwire.Client, agentwire.CallRequest) {
	t.Helper()
	listener, err := served.listenAgentAtItsDirectory("")
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
	client := agentwire.Client{Path: listener.Path(), Secret: listener.Secret()}
	claim, err := client.Claim(t.Context(), agentwire.ClaimRequest{Instance: "stored-grant-test"})
	if err != nil || claim.Run == nil || claim.Run.ID != run {
		t.Fatalf("claim run %s: %+v, %v", run, claim.Run, err)
	}
	return client, agentwire.CallRequest{Run: run, LeaseToken: claim.Run.LeaseToken, Kind: agentwire.KindRoute, Tool: "dispatch_whoami"}
}

func requireCommandBarGrantRead(t *testing.T, client agentwire.Client, call agentwire.CallRequest, person string) {
	t.Helper()
	answer, err := client.Call(t.Context(), call)
	if err != nil || answer.Status != http.StatusOK || !strings.Contains(string(answer.Body), person) {
		t.Fatalf("otherwise-valid grant: HTTP %d %s, %v; want a successful read as %s", answer.Status, answer.Body, err, person)
	}
}

func requireHeldCommandBarGrant(t *testing.T, client agentwire.Client, call agentwire.CallRequest) {
	t.Helper()
	requireCommandBarGrantRefusal(t, client, call, "MEMBERSHIP_HELD", "MEMBERSHIP_HELD: the person this run acts for is held by Dispatch")
}

func requireCommandBarGrantRefusal(t *testing.T, client agentwire.Client, call agentwire.CallRequest, reason, message string) {
	t.Helper()
	answer, err := client.Call(t.Context(), call)
	var refusal *agentwire.Error
	if !errors.As(err, &refusal) || refusal.Code != agentwire.CodeGrantEnded || refusal.Reason != reason ||
		refusal.Message != message || answer.Status != 0 || len(answer.Body) != 0 {
		t.Fatalf("worker call: HTTP %d %s, %v; want no payload and GRANT_ENDED/%s: %s", answer.Status, answer.Body, err, reason, message)
	}
}
