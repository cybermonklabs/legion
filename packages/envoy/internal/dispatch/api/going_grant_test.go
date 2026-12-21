package api

import (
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
