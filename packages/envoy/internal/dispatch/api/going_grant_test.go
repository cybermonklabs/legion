package api

import (
	"errors"
	"net/http"
	"testing"
	"time"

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

func TestCommandBarRunGrantOfRetiredIAPIdentityEnds(t *testing.T) {
	t.Parallel()
	handler, db, _, served := newRegisteredTestServer(t, testServerOptions{})
	run := startCommandBarRun(t, handler, "alice")
	tag, err := db.Pool.Exec(t.Context(), `update going_run_grants set kind = 'iap' where run_id = $1`, run)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("install a persisted IAP grant: %v (%v)", tag, err)
	}
	caller, err := served.goingGrantCaller(t.Context(), run, time.Now().Add(time.Hour))
	var ended goingGrantEnded
	if !errors.As(err, &ended) || ended.Reason != goingGrantSignInExpired || caller.actor.Credential != nil {
		t.Fatalf("persisted IAP grant: credential admitted=%t, err=%v; want SIGN_IN_EXPIRED and no caller", caller.actor.Credential != nil, err)
	}
}
