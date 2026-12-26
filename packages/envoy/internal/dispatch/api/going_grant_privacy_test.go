package api

import (
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestGoingRunGrantKeepsItsPersonalTokensProjectScope(t *testing.T) {
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{})
	seedGoingProject(t, handler, "SCOPE")
	minted := dispatchRequest(t, handler, http.MethodPost, "/api/v2/me/agent-tokens", map[string]any{
		"name": "scoped going writer", "scopes": []string{model.ScopePerson}, "projects": []string{"SCOPE"},
	}, "alice")
	requireTaken(t, "mint the project-scoped personal token", minted, http.StatusCreated)
	token := decodeBody[agentTokenResponse](t, minted).Token
	created := agentRequest(t, handler, http.MethodPost, commandBarRuns, goingRunInput{Words: "Read my project"}, token)
	requireTaken(t, "start a project-scoped run", created, http.StatusCreated)
	id := decodeBody[struct{ ID string }](t, created).ID
	caller, err := served.goingGrantCaller(store.WithSystemWork(t.Context()), id, time.Now().Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if caller.actor.Credential == nil || !slices.Equal(caller.actor.Credential.Projects, []string{"SCOPE"}) {
		t.Fatalf("resumed credential = %+v; want the token's one project", caller.actor.Credential)
	}
	viewer, err := served.viewerOf(t.Context(), caller.actor)
	if err != nil || viewer.HeldTo != "SCOPE" {
		t.Fatalf("resumed writer project = %q, %v; want SCOPE", viewer.HeldTo, err)
	}
}

func TestGoingRunGrantValidationReadsOnlyItsDeclaredServerReference(t *testing.T) {
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	run := startCommandBarRun(t, handler, "alice")
	requests := storetest.Request(t, database)
	ctx := store.WithViewer(t.Context(), store.Viewer{Person: "alice", Open: true})
	ctx = store.WithOwnerRules(ctx, "PUT /going-runs/{id}/plan-review", []store.OwnerRule{store.OwnerReadsGoingRunGrant})
	tx, err := requests.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	assertRequestRole := func() {
		t.Helper()
		var role string
		var grants int
		if err := tx.QueryRow(ctx, `select current_user::text,
			(select count(*) from going_run_grants where run_id=$1::uuid)`, run).Scan(&role, &grants); err != nil {
			t.Fatal(err)
		}
		if role != store.RequestRole || grants != 0 {
			t.Fatalf("ordinary grant read = role %q, %d rows; want dispatch_app and no server references", role, grants)
		}
	}
	assertRequestRole()
	caller, err := served.goingGrantCallerOn(ctx, tx, run, time.Now().Add(time.Minute), true)
	if err != nil || caller.actor.Kind != "user" || caller.actor.ID != "alice" ||
		caller.actor.Act == nil || caller.actor.Act.Run != run {
		t.Fatalf("declared grant validation = %+v, %v; want Alice acting for her run", caller.actor, err)
	}
	assertRequestRole()
	undeclared := store.WithOwnerRules(ctx, "GET /going-runs/{id}", nil)
	if _, err := served.goingGrantCallerOn(undeclared, tx, run, time.Now().Add(time.Minute), true); !errors.Is(err, store.ErrOwnerRuleNotDeclared) {
		t.Fatalf("undeclared grant validation = %v; want the owner-rule refusal", err)
	}
	if _, err := served.goingGrantCallerOn(ctx, tx, "00000000-0000-4000-8000-000000000000", time.Now().Add(time.Minute), true); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("missing grant validation = %v; want no admitted run", err)
	}
	assertRequestRole()
}
