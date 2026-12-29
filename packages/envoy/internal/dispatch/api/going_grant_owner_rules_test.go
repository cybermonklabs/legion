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

func proposeRename(t *testing.T, w commandWitness, token, issue, title string) (string, agentwire.Client, error) {
	t.Helper()
	created := agentRequest(t, w.handler, http.MethodPost, commandBarRuns, goingRunInput{Words: "Rename the chart"}, token)
	requireTaken(t, "start the run with a personal token", created, http.StatusCreated)
	id := decodeBody[struct{ ID string }](t, created).ID
	client, proposal := e4Lease(t, w.server, id)
	proposal.Proposal = &agentwire.PlanProposal{Summary: "Rename the chart", Changes: []agentwire.PlanChange{e4Rename(t, issue, title)}}
	answer, err := client.Call(t.Context(), proposal)
	if err == nil && answer.Status != http.StatusOK {
		t.Fatalf("propose the plan: HTTP %d %s", answer.Status, answer.Body)
	}
	return id, client, err
}

func requireRenamed(t *testing.T, w commandWitness, token, issue, title string) {
	t.Helper()
	id, client, err := proposeRename(t, w, token, issue, title)
	if err != nil {
		t.Fatalf("propose to rename %s: %v", issue, err)
	}
	path := commandBarRuns + "/" + id
	reviewed := w.review(t, path, w.readPlan(t, path), commandTick{Row: 0, Tick: true})
	requireTaken(t, "approve the plan", reviewed, http.StatusOK)
	if plan := decodeBody[goingplan.Plan](t, reviewed); plan.State != "approved" {
		t.Fatalf("the review left the plan %s: %s", plan.State, reviewed.Body)
	}
	applyCommandRows(t, client, id, []int{0})
	e4IssueTitle(t, w.alice, issue, "", title)
}

func TestACommandBarPlanRunsWhereNoRequestReadsItsCredential(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Unpublished chart")
	token := mintPersonalToken(t, w.alice, "", "chart publisher", []string{model.ScopePerson})
	closeRunCredentialsToRequests(t, w.db)
	requireRenamed(t, w, token.Token, issue, "Published chart")
}

func TestARunKeepsItsTokensListOfProjects(t *testing.T) {
	t.Parallel()
	tokenListing := func(t *testing.T, w commandWitness, projects ...string) string {
		t.Helper()
		minted := dispatchRequest(t, w.alice, http.MethodPost, "/api/v2/me/agent-tokens",
			map[string]any{"name": "chart publisher", "scopes": []string{model.ScopePerson}, "projects": append([]string{}, projects...)}, "")
		requireTaken(t, "mint a personal token", minted, http.StatusCreated)
		return decodeBody[agentTokenResponse](t, minted).Token
	}
	requireOutOfReach := func(t *testing.T, w commandWitness, token, issue, title string) {
		t.Helper()
		_, _, err := proposeRename(t, w, token, issue, "Must not be written")
		requireAgentCode(t, err, agentwire.CodeCallRefused)
		e4IssueTitle(t, w.alice, issue, "", title)
	}
	t.Run("a full member's run reaches a private project only where its token lists it", func(t *testing.T) {
		t.Parallel()
		w := newCommandWitness(t)
		issue := createTestIssue(t, w.alice, "VAULT", "Unpublished chart")
		seedExec(t, w.db, "make VAULT private", `update projects set owner = $1, visibility = 'private' where key = 'VAULT'`, commandWitnessAlice)
		requireRenamed(t, w, tokenListing(t, w, "VAULT"), issue, "Published chart")
		requireOutOfReach(t, w, tokenListing(t, w), issue, "Published chart")
	})
	t.Run("a limited member's run reaches no public project that its token does not list", func(t *testing.T) {
		t.Parallel()
		w := newCommandWitness(t)
		listed := createTestIssue(t, w.alice, "DOCK", "Unpublished chart")
		beside := createTestIssue(t, w.alice, commandWitnessProject, "Another chart")
		for _, project := range []string{"DOCK", commandWitnessProject} {
			seedMember(t, w.db, w.server.deps, commandWitnessAlice, "restricted", project)
		}
		token := tokenListing(t, w, "DOCK")
		requireRenamed(t, w, token, listed, "Published chart")
		requireOutOfReach(t, w, token, beside, "Another chart")
	})
}
