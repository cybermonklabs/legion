package api

import (
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func closeRunCredentialsToRequests(t *testing.T, database *store.Store) {
	t.Helper()
	seedExec(t, database, "let row security withhold the runs' grants from requests", `alter table going_run_grants enable row level security`)
	seedExec(t, database, "let row security withhold every personal token from requests", `alter table agent_tokens enable row level security`)
}

func TestARunsGrantIsReadOnlyUnderItsOwnerRule(t *testing.T) {
	t.Parallel()
	for _, start := range []struct {
		name  string
		token bool
	}{
		{"a run started in a browser", false},
		{"a run started with a personal token", true},
	} {
		t.Run(start.name, func(t *testing.T) {
			t.Parallel()
			handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
			var token agentTokenResponse
			var run string
			if start.token {
				token = mintPersonalToken(t, handler, "alice", "command runner", []string{model.ScopePerson})
				created := agentRequest(t, handler, http.MethodPost, commandBarRuns, goingRunInput{Words: "What changed?"}, token.Token)
				requireTaken(t, "start a run with a personal token", created, http.StatusCreated)
				run = decodeBody[struct{ ID string }](t, created).ID
			} else {
				run = startCommandBarRun(t, handler, "alice")
			}
			closeRunCredentialsToRequests(t, database)
			budgetEnds := time.Now().Add(time.Minute)
			ctx := store.WithViewer(t.Context(), store.Viewer{Person: "alice", Open: true})
			ctx = store.WithOwnerRules(ctx, "a route of this test", []store.OwnerRule{store.OwnerReadsGoingRunGrant})
			tx, err := storetest.Request(t, database).Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			requireWithheld := func(when string) {
				t.Helper()
				var role string
				var rows int
				if err := tx.QueryRow(ctx, `select current_user::text, (select count(*) from going_run_grants) + (select count(*) from agent_tokens)`).Scan(&role, &rows); err != nil ||
					role != store.RequestRole || rows != 0 {
					t.Fatalf("%s the request runs as %q and reads %d credentials, %v; want %s and none", when, role, rows, err, store.RequestRole)
				}
			}
			requireWithheld("before the check")
			caller, err := served.goingGrantCallerOn(ctx, tx, run, budgetEnds, true)
			if err != nil {
				t.Fatal(err)
			}
			before, err := served.goingGrantCallerOn(store.WithSystemWork(t.Context()), database.Pool, run, budgetEnds, false)
			if err != nil {
				t.Fatal(err)
			}
			got, want := caller.actor, before.actor
			if !caller.human || !got.SameCredential(want) || got.Act == nil || got.Act.Run != run || got.Act.TokenID != token.ID ||
				got.Credential.TokenID != token.ID || start.token && (got.Credential.TokenName != "command runner" || !slices.Equal(got.Credential.Scopes, []string{model.ScopePerson})) {
				t.Fatalf("under the rule the grant names %+v acting as %+v, want what the owner reads: %+v", got, got.Act, want)
			}
			requireWithheld("after the check")
			if _, err := served.goingGrantCallerOn(ctx, tx, "00000000-0000-4000-8000-000000000000", budgetEnds, true); !errors.Is(err, pgx.ErrNoRows) {
				t.Fatalf("a run with no grant answers %v, want no row", err)
			}
			requireWithheld("after a run with no grant")
			undeclared := store.WithOwnerRules(ctx, "another route of this test", []store.OwnerRule{store.OwnerRecordsGoingRunGrant})
			if _, err := served.goingGrantCallerOn(undeclared, tx, run, budgetEnds, true); !errors.Is(err, store.ErrOwnerRuleNotDeclared) {
				t.Fatalf("a route that does not declare the rule reads the grant: %v", err)
			}
		})
	}
}

func TestACommandBarPlanRunsWhereNoRequestReadsItsCredential(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Unpublished chart")
	token := mintPersonalToken(t, w.alice, "", "chart publisher", []string{model.ScopePerson})
	closeRunCredentialsToRequests(t, w.db)
	created := agentRequest(t, w.handler, http.MethodPost, commandBarRuns, goingRunInput{Words: "Publish the chart title"}, token.Token)
	requireTaken(t, "start the run with a personal token", created, http.StatusCreated)
	id := decodeBody[struct{ ID string }](t, created).ID
	client, proposal := e4Lease(t, w.server, id)
	proposal.Proposal = &agentwire.PlanProposal{Summary: "Publish the chart title", Changes: []agentwire.PlanChange{e4Rename(t, issue, "Published chart")}}
	proposed, err := client.Call(t.Context(), proposal)
	if err != nil || proposed.Status != http.StatusOK {
		t.Fatalf("propose the plan: HTTP %d %s, %v", proposed.Status, proposed.Body, err)
	}
	path := commandBarRuns + "/" + id
	reviewed := w.review(t, path, w.readPlan(t, path), commandTick{Row: 0, Tick: true})
	requireTaken(t, "approve the plan", reviewed, http.StatusOK)
	if plan := decodeBody[goingplan.Plan](t, reviewed); plan.State != "approved" {
		t.Fatalf("the review left the plan %s: %s", plan.State, reviewed.Body)
	}
	applyCommandRows(t, client, id, []int{0})
	e4IssueTitle(t, w.alice, issue, "", "Published chart")
}
