package api

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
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

func TestCommandBarRunGrantEndsWhenItsTokenExpires(t *testing.T) {
	t.Parallel()
	handler, db, _, served := newRegisteredTestServer(t, testServerOptions{})
	token := mintPersonalToken(t, handler, "alice", "command runner", []string{model.ScopePerson})
	res := agentRequest(t, handler, http.MethodPost, commandBarRuns, map[string]string{"words": "What changed?"}, token.Token)
	if res.Code != http.StatusCreated {
		t.Fatalf("token starts run: HTTP %d %s", res.Code, res.Body)
	}
	run := decodeBody[struct{ ID string }](t, res).ID
	revision, err := graphstore.NodeRevision(t.Context(), db.Pool, graphstore.KindInteraction, run)
	if err != nil || revision == "" {
		t.Fatalf("new run interaction revision = %q, err=%v", revision, err)
	}
	var writer, person, credential string
	var protocol int
	if err := db.Pool.QueryRow(t.Context(), `
		select writer_kind, coalesce(person_id, ''), coalesce(acting_credential_id, ''), protocol
		from graph_transactions where id = $1::uuid
	`, revision).Scan(&writer, &person, &credential, &protocol); err != nil {
		t.Fatal(err)
	}
	if writer != "person" || person != "alice" || credential != token.ID || protocol != 0 {
		t.Fatalf("run writer = %s %q, credential matches=%t, protocol=%d", writer, person, credential == token.ID, protocol)
	}
	var tuples, written, linked int
	var positioned bool
	if err := db.Pool.QueryRow(t.Context(), `
		select count(*), count(*) filter (where t.xmin::text::bigint = g.xid::text::bigint % 4294967296),
		       count(a.seq), exists (select 1 from graph_commit_positions where transaction_id = $2::uuid)
		from graph_tuples t
		join graph_transactions g on g.id = $2::uuid
		left join graph_tuple_transactions a on a.seq = t.seq
		where t.from_kind = 'interaction' and t.from_id = $1
	`, run, revision).Scan(&tuples, &written, &linked, &positioned); err != nil ||
		tuples == 0 || tuples != written || linked != 0 || positioned {
		t.Fatalf("run graph tuples from its creation = %d of %d, links=%d, position=%t, err=%v",
			written, tuples, linked, positioned, err)
	}
	budgetEnds := time.Now().Add(time.Hour)
	caller, err := served.goingGrantCaller(t.Context(), run, budgetEnds)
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
	_, err = served.goingGrantCaller(t.Context(), run, budgetEnds)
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
