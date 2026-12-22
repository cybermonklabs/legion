package api

import (
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
	caller, err := served.goingGrantCaller(t.Context(), run, time.Now().Add(time.Hour))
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
	// An old domain sign-in with no stored subject is ended by a renewal, without contacting Google.
	if _, err := pool.Exec(ctx, `update people set sub = null, confirmed_at = now() - interval '2 hours' where email = $1`, session.Login); err != nil {
		t.Fatal(err)
	}
	var refusal *apiError
	if err := w.server.confirmGoingSignInOn(ctx, pool, grant); !errors.As(err, &refusal) || refusal.code != apicode.GoingPlanChanged {
		t.Fatalf("lapsed membership: %v, want GOING_PLAN_CHANGED", err)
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
