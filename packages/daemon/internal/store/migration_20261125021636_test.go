package store

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const sessionRunVersion = 20261125021636

func TestAClaimsSessionRunIsStoredWith20261125021636(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, sessionRunVersion-1)
	insert := func(statement, token, session string) {
		t.Helper()
		if _, err := store.Pool().Exec(ctx, statement, token, session); err != nil {
			t.Fatalf("record the claim %s: %v", token, err)
		}
	}
	const before = `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
		launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, 'legion', '', '', 'controller', 1, $2, '', 'idle', 0, 0, 0, 0)`
	const after = `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
		launch_failures, uncertain_streak)
		values ($1, 'legion', '', '', 'controller', 1, $2, '', 'idle', 0, 0)`
	insert(before, "legion-a-controller", "01a1f630-e11e-714b-bf51-e3c604e6ee47")
	insert(before, "legion-b-controller", "")
	var run string
	if err := store.Pool().QueryRow(ctx, `select session_run::text from claims limit 1`).Scan(&run); err == nil || !strings.Contains(err.Error(), "session_run") {
		t.Fatalf("reading session_run before the migration = %v, want the column to be unknown", err)
	}

	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the session's run: %v", err)
	}
	insert(after, "legion-c-controller", "01a20ff7-0000-7000-8000-000000000000")

	got := rowsAsText(t, store, `select row(token, session_run)::text from claims order by token`)
	want := []string{
		`(legion-a-controller,"{""turnFinished"": true}")`,
		`(legion-b-controller,{})`,
		`(legion-c-controller,{})`,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("the claims after the migration (token, session_run) = %v, want %v", got, want)
	}

	c := supervise.Claim{Token: claim.ControllerToken("legion"), Project: "legion", Role: claim.RoleController,
		State: supervise.StateIdle, Generation: 2, Session: "ses_controller", SessionFile: "/sessions/controller.jsonl",
		SessionRun: supervise.SessionRun{Ends: 2, Endings: []string{"its process died before the controller was ready: OOMKilled",
			"its turn stayed open longer than 1h30m0s, from 2026-11-24T22:53:47Z"}, TurnFinished: true}}
	if _, err := store.PutClaim(ctx, c); err != nil {
		t.Fatalf("put the claim: %v", err)
	}
	claims, err := everyStoredClaim(ctx, store)
	if err != nil {
		t.Fatalf("read the claims: %v", err)
	}
	for _, read := range claims {
		if read.Token == c.Token {
			if !reflect.DeepEqual(read.SessionRun, c.SessionRun) {
				t.Fatalf("the claim reads back the run %+v, want %+v", read.SessionRun, c.SessionRun)
			}
			return
		}
	}
	t.Fatalf("the claims read back hold no %s", c.Token)
}
