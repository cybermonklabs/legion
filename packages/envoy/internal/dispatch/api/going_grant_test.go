package api

import (
	"errors"
	"net/http"
	"testing"
	"time"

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
	tag, err := db.Pool.Exec(t.Context(), "update agent_tokens set expires_at = statement_timestamp() where id = $1", token.ID)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("expire one token: %v (%v)", tag, err)
	}
	_, err = served.goingGrantCaller(t.Context(), run, budgetEnds)
	var ended goingGrantEnded
	if !errors.As(err, &ended) || ended.Reason != "TOKEN_EXPIRED" {
		t.Fatalf("expired token grant: got %v, want TOKEN_EXPIRED", err)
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
