package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type goingPriorityFixture struct {
	target, parent, source string
}

func newGoingPriorityFixture(t *testing.T, w commandWitness, hidden bool) goingPriorityFixture {
	t.Helper()
	f := goingPriorityFixture{
		target: createTestIssue(t, w.alice, commandWitnessProject, "Original ferry timetable"),
		source: createTestIssue(t, w.alice, "VAULT", "Private priority source"),
	}
	requireCommandStatus(t, "set the source priority", dispatchRequest(t, w.alice, http.MethodPatch,
		"/api/v2/issues/"+f.source, map[string]any{"priority": 1}, ""), http.StatusOK)
	f.parent = w.newChild(t, "Inherited ferry priority", f.source)
	requireCommandStatus(t, "give the target its own priority under the inheriting parent", dispatchRequest(t, w.alice,
		http.MethodPatch, "/api/v2/issues/"+f.target, map[string]any{"priority": 2, "parent": f.parent}, ""), http.StatusOK)
	seedExec(t, w.db, "make the priority source private", `update projects set owner=$1, visibility='private' where key='VAULT'`, commandWitnessBob)
	if !hidden {
		seedMember(t, w.db, w.server.deps, commandWitnessAlice, "full", "VAULT")
	}
	want := http.StatusOK
	if hidden {
		want = http.StatusNotFound
	}
	requireCommandStatus(t, "read the source with the run owner's browser", dispatchRequest(t, w.alice,
		http.MethodGet, "/api/v2/issues/"+f.source, nil, ""), want)
	res := dispatchRequest(t, w.alice, http.MethodGet, "/api/v2/issues/"+f.parent, nil, "")
	requireCommandStatus(t, "read the visible inheriting parent", res, http.StatusOK)
	parent := decodeBody[model.Issue](t, res)
	if parent.Priority != nil || parent.ResolvedPriority == nil || *parent.ResolvedPriority != 1 {
		t.Fatalf("parent priority = own %v, resolved %v; want no own priority and inherited 1", parent.Priority, parent.ResolvedPriority)
	}
	if hidden {
		if parent.Parent != nil || parent.PriorityFrom != nil || bytes.Contains(res.Body.Bytes(), []byte(f.source)) {
			t.Fatalf("visible parent disclosed its hidden priority source: %s", res.Body)
		}
	} else if parent.Parent == nil || *parent.Parent != f.source || parent.PriorityFrom == nil || *parent.PriorityFrom != f.source {
		t.Fatalf("visible parent lost its authorized priority source: %s", res.Body)
	}
	return f
}

func (f goingPriorityFixture) change(t *testing.T, operation string) agentwire.PlanChange {
	t.Helper()
	tool := "dispatch_issue_update"
	var body map[string]any
	switch operation {
	case "create":
		tool = "dispatch_issue"
		body = map[string]any{"project": commandWitnessProject, "title": "Check the harbor lights", "parent": f.parent}
	case "reparent":
		body = map[string]any{"issue": f.target, "parent": f.parent}
	case "clear":
		body = map[string]any{"issue": f.target, "priority": nil, "title": "Approved ferry timetable"}
	default:
		t.Fatalf("unknown priority operation %q", operation)
	}
	return agentwire.PlanChange{Tool: tool, Arguments: commandJSON(t, body)}
}

func startGoingPriorityPlan(t *testing.T, w commandWitness, token agentTokenResponse, change agentwire.PlanChange) (string, agentwire.Client) {
	t.Helper()
	if !slices.Equal(token.Scopes, []string{model.ScopePerson}) {
		t.Fatalf("the original token scopes = %v, want person alone without p0", token.Scopes)
	}
	return proposeGoingPriorityChange(t, w, agentRequest(t, w.handler, http.MethodPost, commandBarRuns,
		goingRunInput{Words: "Organize the ferry work"}, token.Token), change)
}

func proposeGoingPriorityChange(t *testing.T, w commandWitness, created *httptest.ResponseRecorder, change agentwire.PlanChange) (string, agentwire.Client) {
	t.Helper()
	requireCommandStatus(t, "start the priority run", created, http.StatusCreated)
	id := decodeBody[struct{ ID string }](t, created).ID
	client, proposal := e4Lease(t, w.server, id)
	proposal.Proposal = &agentwire.PlanProposal{Summary: "Organize the ferry work", Changes: []agentwire.PlanChange{change}}
	answer, err := client.Call(t.Context(), proposal)
	if err != nil || answer.Status != http.StatusOK || answer.Cut {
		t.Fatalf("propose the inherited-priority change: HTTP %d %s, %v", answer.Status, answer.Body, err)
	}
	return commandBarRuns + "/" + id, client
}

func testGoingPriorityReview(t *testing.T, operation string) {
	t.Helper()
	for _, hidden := range []bool{false, true} {
		for _, p0 := range []bool{false, true} {
			name := "visible_source"
			if hidden {
				name = "hidden_source"
			}
			if p0 {
				name += "/inherited_P0_refused"
			} else {
				name += "/inherited_P1_approved"
			}
			t.Run(name, func(t *testing.T) {
				w := newCommandWitness(t)
				f := newGoingPriorityFixture(t, w, hidden)
				if operation == "reparent" {
					requireCommandStatus(t, "prepare a root with no own priority", dispatchRequest(t, w.alice,
						http.MethodPatch, "/api/v2/issues/"+f.target, map[string]any{"parent": nil, "priority": nil}, ""), http.StatusOK)
				}
				token := mintPersonalToken(t, w.alice, "", "no-P0 priority planner", []string{model.ScopePerson})
				beforeP0 := w.issues(t)
				requireRefused(t, agentRequest(t, w.handler, http.MethodPatch, "/api/v2/issues/"+f.target,
					map[string]any{"priority": 0, "actor": sessionActor()}, token.Token), http.StatusForbidden, apicode.OAuthScopeRequired.Name())
				w.unchanged(t, beforeP0)
				change := f.change(t, operation)
				path, client := startGoingPriorityPlan(t, w, token, change)
				plan := w.readPlan(t, path)
				tick := commandTick{Row: 0, Tick: true}
				refused := agentRequest(t, w.handler, http.MethodPut, path+"/plan-review", map[string]any{
					"decision": "approve", "plan": plan.Number, "version": plan.Version, "rows": []commandTick{tick},
				}, token.Token)
				requireRefused(t, refused, http.StatusForbidden, apicode.OAuthScopeRequired.Name())
				if p0 {
					tag, err := w.db.Pool.Exec(t.Context(), `update issues set priority=0 where key=$1`, f.source)
					if err != nil || tag.RowsAffected() != 1 {
						t.Fatalf("make the inherited source P0 after proposal: %s, %v", tag, err)
					}
				}
				before := w.issues(t)
				reviewed := w.review(t, path, plan, tick)
				w.unchanged(t, before)
				if p0 {
					requireRefused(t, reviewed, http.StatusBadRequest, apicode.GoingPlanReviewInput.Name())
					if !strings.Contains(reviewed.Body.String(), "p0 scope") {
						t.Fatalf("review did not preserve the original credential's P0 refusal: %s", reviewed.Body)
					}
					kept := w.readPlan(t, path)
					if kept.State != "waiting" || kept.Version != plan.Version || len(kept.Rows) != 1 || kept.Rows[0].State != "waiting" {
						t.Fatalf("P0 refusal changed the waiting plan: %+v", kept)
					}
					if hidden && bytes.Contains(reviewed.Body.Bytes(), []byte(f.source)) {
						t.Fatalf("P0 refusal disclosed the hidden source: %s", reviewed.Body)
					}
					return
				}
				requireCommandStatus(t, "browser approves the inherited-priority change", reviewed, http.StatusOK)
				approved := decodeBody[goingplan.Plan](t, reviewed)
				if approved.State != "approved" || len(approved.Rows) != 1 || approved.Rows[0].State != "approved" {
					t.Fatalf("browser did not approve the inherited-priority row: %s", reviewed.Body)
				}
				applyCommandRows(t, client, plan.Run, []int{0})
				key := f.target
				if operation == "create" {
					if err := w.db.Pool.QueryRow(t.Context(), `select key from issues where project_key=$1 and title=$2`,
						commandWitnessProject, "Check the harbor lights").Scan(&key); err != nil {
						t.Fatalf("read the approved new child: %v", err)
					}
				}
				res := dispatchRequest(t, w.alice, http.MethodGet, "/api/v2/issues/"+key, nil, "")
				requireCommandStatus(t, "read the applied inherited-priority issue", res, http.StatusOK)
				got := decodeBody[model.Issue](t, res)
				if got.Parent == nil || *got.Parent != f.parent || got.Priority != nil || got.ResolvedPriority == nil || *got.ResolvedPriority != 1 {
					t.Fatalf("applied change lost its inherited priority: %s", res.Body)
				}
				if hidden {
					if got.PriorityFrom != nil || bytes.Contains(res.Body.Bytes(), []byte(f.source)) || bytes.Contains(reviewed.Body.Bytes(), []byte(f.source)) {
						t.Fatalf("review or applied issue disclosed the hidden source: review %s; issue %s", reviewed.Body, res.Body)
					}
				} else if got.PriorityFrom == nil || *got.PriorityFrom != f.source {
					t.Fatalf("applied issue lost its visible source: %s", res.Body)
				}
			})
		}
	}
}

func TestAReviewJudgesATokensPlanByWhatTheRunSees(t *testing.T) {
	t.Parallel()
	for _, member := range []string{"needs_add", "parent"} {
		t.Run(member, func(t *testing.T) {
			t.Parallel()
			w := newCommandWitness(t)
			blocker := createTestIssue(t, w.alice, "VAULT", "A private blocker")
			target := createTestIssue(t, w.alice, commandWitnessProject, "Original ferry timetable")
			file := func(project, title string) string {
				t.Helper()
				filed := dispatchRequest(t, w.alice, http.MethodPost, "/api/v2/issues", map[string]any{"project": project, "title": title, "force": true}, "")
				requireCommandStatus(t, "file "+title, filed, http.StatusCreated)
				return decodeBody[model.Issue](t, filed).Key
			}
			parent, more := file("VAULT", "A private parent"), file(commandWitnessProject, "Another ferry's timetable")
			requireCommandStatus(t, "put the target below and behind the private issue", dispatchRequest(t, w.alice, http.MethodPatch,
				"/api/v2/issues/"+target, map[string]any{"parent": parent, "blocked_by": []string{blocker}, "priority": 2}, ""), http.StatusOK)
			seedExec(t, w.db, "make the blocker's project private", `update projects set owner=$1, visibility='private' where key='VAULT'`, commandWitnessBob)
			seedMember(t, w.db, w.server.deps, commandWitnessAlice, "full", "VAULT")
			token := mintPersonalToken(t, w.alice, "", "planner", []string{model.ScopePerson})
			tool, arguments := "dispatch_issue_blocker_add", map[string]any{"issue": target, "blocked_by": []string{more}}
			if member == "parent" {
				tool, arguments = "dispatch_issue_update", map[string]any{"issue": target, "parent": more}
			}
			path, client := startGoingPriorityPlan(t, w, token, agentwire.PlanChange{Tool: tool, Arguments: commandJSON(t, arguments)})
			plan := w.readPlan(t, path)
			reviewed := w.review(t, path, plan, commandTick{Row: 0, Tick: true})
			requireCommandStatus(t, "approve the plan", reviewed, http.StatusOK)
			if approved := decodeBody[goingplan.Plan](t, reviewed); approved.State != "approved" {
				t.Fatalf("the first review leaves the plan %s: %s", approved.State, reviewed.Body)
			}
			applyCommandRows(t, client, plan.Run, []int{0})
			kept, err := goingplan.PlanOf(t.Context(), w.db.Pool, plan.Run, commandWitnessAlice)
			if err != nil || kept == nil || kept.State != "done" {
				t.Fatalf("the applied plan = %+v, %v", kept, err)
			}
			for _, private := range []string{blocker, parent} {
				if stored := string(commandJSON(t, kept)); strings.Contains(stored, private) {
					t.Errorf("the stored plan names %s, which the run does not see: %s", private, stored)
				}
			}
		})
	}
}

func TestTokenStartedGoingChildReviewChecksInheritedPriority(t *testing.T) {
	t.Parallel()
	testGoingPriorityReview(t, "create")
}

func TestTokenStartedGoingReparentReviewChecksInheritedPriority(t *testing.T) {
	t.Parallel()
	testGoingPriorityReview(t, "reparent")
}

func TestTokenStartedGoingPriorityClearReviewChecksInheritedPriority(t *testing.T) {
	t.Parallel()
	testGoingPriorityReview(t, "clear")
}

// TestAWorkersProposalNamesNoHiddenPrioritySource: a worker proposes changes on a context that carries no viewer. The
// refusal of a clear that would take P0 names the issue it comes from only where the run sees that issue.
func TestAWorkersProposalNamesNoHiddenPrioritySource(t *testing.T) {
	t.Parallel()
	for name, listed := range map[string][]string{"visible_source": {"VAULT"}, "hidden_source": nil} {
		t.Run(name, func(t *testing.T) {
			w := newCommandWitness(t)
			hidden := listed == nil
			f := newGoingPriorityFixture(t, w, hidden)
			seedExec(t, w.db, "make the inherited source P0", `update issues set priority = 0 where key = $1`, f.source)
			token := mintPersonalToken(t, w.alice, "", "no-P0 priority planner", []string{model.ScopePerson}, listed...)
			created := agentRequest(t, w.handler, http.MethodPost, commandBarRuns, goingRunInput{Words: "Organize the ferry work"}, token.Token)
			requireCommandStatus(t, "start the priority run", created, http.StatusCreated)
			client, proposal := e4Lease(t, w.server, decodeBody[struct{ ID string }](t, created).ID)
			proposal.Proposal = &agentwire.PlanProposal{Summary: "Organize the ferry work", Changes: []agentwire.PlanChange{f.change(t, "clear")}}
			_, err := client.Call(t.Context(), proposal)
			var refusal *agentwire.Error
			if !errors.As(err, &refusal) || refusal.Code != agentwire.CodeCallRefused || !strings.Contains(refusal.Message, "would take priority 0 from") {
				t.Fatalf("propose the clear: %v, want it refused for the P0 that it would inherit", err)
			}
			if named := strings.Contains(refusal.Message, f.source); named == hidden {
				t.Errorf("the refusal names the source %s: %t, want %t: %s", f.source, named, !hidden, refusal.Message)
			}
		})
	}
}

func reviewGoingPlanKeyed(t *testing.T, w commandWitness, path string, plan goingplan.Plan, key string, tick map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	request := newDispatchRequest(t, http.MethodPut, path+"/plan-review", map[string]any{
		"decision": "approve", "plan": plan.Number, "version": plan.Version, "rows": []map[string]any{tick},
	}, "")
	request.Header.Set(contracts.IdempotencyKeyHeader, key)
	response := httptest.NewRecorder()
	w.alice.ServeHTTP(response, request)
	return response
}

func TestKeptGoingReviewRefusalsHideEachIssueMadePrivate(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		change func(f goingPriorityFixture, private, bare string) (tool string, arguments map[string]any)
	}{
		{"inherited source", func(f goingPriorityFixture, _, _ string) (string, map[string]any) {
			return "dispatch_issue_update", map[string]any{"issue": f.target, "priority": nil, "title": "Approved ferry timetable"}
		}},
		{"new child", func(f goingPriorityFixture, _, _ string) (string, map[string]any) {
			return "dispatch_issue", map[string]any{"project": commandWitnessProject, "title": "Check the harbor lights", "parent": f.source}
		}},
		{"move", func(f goingPriorityFixture, _, bare string) (string, map[string]any) {
			return "dispatch_issue_update", map[string]any{"issue": bare, "parent": f.source}
		}},
		{"cleared issue", func(_ goingPriorityFixture, private, _ string) (string, map[string]any) {
			return "dispatch_issue_update", map[string]any{"issue": private, "priority": nil, "title": "Approved ferry timetable"}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			w := newCommandWitness(t)
			file := func(fields map[string]any) string {
				fields["force"] = true
				filed := dispatchRequest(t, w.alice, http.MethodPost, "/api/v2/issues", fields, "")
				requireCommandStatus(t, "file an issue", filed, http.StatusCreated)
				return decodeBody[model.Issue](t, filed).Key
			}
			bare := createTestIssue(t, w.alice, commandWitnessProject, "Ferry work with no priority")
			f := goingPriorityFixture{source: createTestIssue(t, w.alice, "VAULT", "Priority source")}
			f.parent = w.newChild(t, "Inherited ferry priority", f.source)
			f.target = file(map[string]any{"project": commandWitnessProject, "title": "Original ferry timetable", "priority": 2, "parent": f.parent})
			private := file(map[string]any{"project": "VAULT", "title": "Vault ferry timetable", "priority": 2, "parent": f.source})
			tool, arguments := test.change(f, private, bare)
			token := mintPersonalToken(t, w.alice, "", "no-P0 priority planner", []string{model.ScopePerson})
			path, _ := startGoingPriorityPlan(t, w, token, agentwire.PlanChange{Tool: tool, Arguments: commandJSON(t, arguments)})
			seedExec(t, w.db, "make the source P0 after the proposal", `update issues set priority = 0 where key = $1`, f.source)
			plan := w.readPlan(t, path)
			before := w.issues(t)
			send := func() *httptest.ResponseRecorder {
				return reviewGoingPlanKeyed(t, w, path, plan, "review-before-the-project-is-hidden", map[string]any{"row": 0, "tick": true})
			}
			first := send()
			requireRefused(t, first, http.StatusBadRequest, apicode.GoingPlanReviewInput.Name())
			if !strings.Contains(first.Body.String(), "VAULT-") || !strings.Contains(first.Body.String(), "p0 scope") || replayed(first) {
				t.Fatalf("the first refusal does not name its readable issue: %s", first.Body)
			}
			if again := send(); !replayed(again) || again.Body.String() != first.Body.String() {
				t.Fatalf("the refusal changed for a reviewer who still reads each issue: %d %s", again.Code, again.Body)
			}
			accessWrite(t, w.db, "make the source's project private", func(tx pgx.Tx) error {
				by := model.Actor{Kind: "user", ID: commandWitnessBob}
				if _, _, err := access.SetOwner(t.Context(), tx, w.server.deps.Events, "VAULT", commandWitnessBob, by); err != nil {
					return err
				}
				_, _, err := access.SetVisibility(t.Context(), tx, w.server.deps.Events, "VAULT", model.ProjectPrivate, by, noWaitRestriction)
				return err
			})
			requireCommandStatus(t, "read the source once its project is private", dispatchRequest(t, w.alice, http.MethodGet,
				"/api/v2/issues/"+f.source, nil, ""), http.StatusNotFound)
			requireWithheldRefusal(t, "the review", send(), http.StatusBadRequest, apicode.GoingPlanReviewInput.Name(), "")
			w.unchanged(t, before)
			kept, err := goingplan.PlanOf(t.Context(), w.db.Pool, strings.TrimPrefix(path, commandBarRuns+"/"), commandWitnessAlice)
			if err != nil || kept == nil || kept.State != "waiting" || len(kept.Rows) != 1 || kept.Rows[0].State != "waiting" {
				t.Errorf("replaying the refusal changed the stored plan: %+v, %v", kept, err)
			}
		})
	}
}

func TestKeptGoingReviewRefusalDoesNotTellAHiddenIssueFromAMissingOne(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	f := newGoingPriorityFixture(t, w, true)
	hiddenKey, missingKey := commandWitnessProject+"-9007", commandWitnessProject+"-9999"
	seedExec(t, w.db, "store a private issue under a public-looking key", `insert into issues
		(key, project_key, number, title, status, rank, created_by)
		values ($1, 'VAULT', 9007, 'Private', 'triage', 'zz', '{"kind":"user","id":"alice"}')`, hiddenKey)
	path, _ := w.propose(t, "Organize the ferry work", f.change(t, "clear"))
	plan := w.readPlan(t, path)
	var replays [2]string
	for index, key := range []string{hiddenKey, missingKey} {
		tick := map[string]any{"row": 0, "tick": true, "values": map[string]any{
			"x would take priority 0 from " + key + ", and so would y": true,
		}}
		first := reviewGoingPlanKeyed(t, w, path, plan, "review-naming-"+key, tick)
		requireRefused(t, first, http.StatusBadRequest, apicode.GoingPlanReviewInput.Name())
		if !strings.Contains(first.Body.String(), key) || replayed(first) {
			t.Fatalf("the first refusal does not repeat the caller's own text: %s", first.Body)
		}
		again := reviewGoingPlanKeyed(t, w, path, plan, "review-naming-"+key, tick)
		requireWithheldRefusal(t, "a review naming "+key, again, http.StatusBadRequest, apicode.GoingPlanReviewInput.Name(), "")
		replays[index] = again.Body.String()
	}
	if replays[0] != replays[1] {
		t.Errorf("a replay tells a hidden issue %s from a missing one %s", replays[0], replays[1])
	}
}

func TestGoingPlanKeepsInheritedPriorityWithoutItsHiddenSource(t *testing.T) {
	t.Parallel()
	for _, hidden := range []bool{false, true} {
		name := "visible_source"
		if hidden {
			name = "hidden_source"
		}
		t.Run(name, func(t *testing.T) {
			w := newCommandWitness(t)
			f := newGoingPriorityFixture(t, w, hidden)
			change := agentwire.PlanChange{Tool: "dispatch_issue_update", Arguments: commandJSON(t, map[string]any{
				"issue": f.parent, "priority": nil, "title": "Approved inherited ferry priority",
			})}
			path, client := proposeGoingPriorityChange(t, w, dispatchRequest(t, w.alice, http.MethodPost, commandBarRuns,
				goingRunInput{Words: "Organize the ferry work"}, ""), change)
			requireBefore := func(stage string, plan goingplan.Plan) {
				t.Helper()
				if len(plan.Rows) != 1 {
					t.Fatalf("%s: got %d rows, want one inherited-priority clear", stage, len(plan.Rows))
				}
				var before struct {
					Priority         *int    `json:"priority"`
					ResolvedPriority *int    `json:"resolved_priority"`
					PriorityFrom     *string `json:"priority_from"`
				}
				if err := json.Unmarshal(plan.Rows[0].Before, &before); err != nil || before.Priority != nil ||
					before.ResolvedPriority == nil || *before.ResolvedPriority != 1 {
					t.Fatalf("%s: inherited Before = %s, %v; want own null and resolved priority 1", stage, plan.Rows[0].Before, err)
				}
				if hidden {
					if before.PriorityFrom != nil || bytes.Contains(plan.Rows[0].Before, []byte(f.source)) {
						t.Fatalf("%s: inherited Before disclosed its hidden source: %s", stage, plan.Rows[0].Before)
					}
				} else if before.PriorityFrom == nil || *before.PriorityFrom != f.source {
					t.Fatalf("%s: inherited Before lost its visible source: %s", stage, plan.Rows[0].Before)
				}
			}
			plan := w.readPlan(t, path)
			requireBefore("plan GET", plan)
			run := dispatchRequest(t, w.alice, http.MethodGet, path, nil, "")
			requireCommandStatus(t, "read the run with inherited Before", run, http.StatusOK)
			shown := decodeBody[struct {
				Plan *goingplan.Plan `json:"plan"`
			}](t, run)
			if shown.Plan == nil {
				t.Fatalf("run GET omitted the reviewed plan: %s", run.Body)
			}
			requireBefore("run GET", *shown.Plan)
			before := w.issues(t)
			review := w.review(t, path, plan, commandTick{Row: 0, Tick: true})
			requireCommandStatus(t, "approve a clear on an already inheriting issue", review, http.StatusOK)
			w.unchanged(t, before)
			approved := decodeBody[goingplan.Plan](t, review)
			if approved.State != "approved" || len(approved.Rows) != 1 || approved.Rows[0].State != "approved" {
				t.Fatalf("review did not approve the inheriting issue's clear: %s", review.Body)
			}
			requireBefore("plan review", approved)
			requireBefore("saved plan GET", w.readPlan(t, path))
			applyCommandRows(t, client, plan.Run, []int{0})
			e4IssueTitle(t, w.alice, f.parent, "", "Approved inherited ferry priority")
		})
	}
}

func TestGoingPriorityWalkRequiresItsDeclaredOwnerRule(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	f := newGoingPriorityFixture(t, w, true)
	ctx := store.WithOwnerRules(t.Context(), "GET /api/v2/going-runs/{id}/plan", everyRouteOwnerRules)
	ctx = withHeldViewer(ctx, model.Viewer{Sees: []string{commandWitnessProject}})
	if _, _, err := readIssuePriorityStanding(ctx, w.server.deps.Store.Pool, f.parent); !errors.Is(err, store.ErrOwnerRuleNotDeclared) {
		t.Fatalf("undeclared priority walk returned %v, want ErrOwnerRuleNotDeclared", err)
	}
}

func TestInheritedPriorityApprovalKeepsTheOriginalTokenLifetime(t *testing.T) {
	t.Parallel()
	for _, stage := range []string{"review", "call"} {
		for _, ended := range []string{"revoked", "expired"} {
			t.Run(stage+"/"+ended, func(t *testing.T) {
				w := newCommandWitness(t)
				f := newGoingPriorityFixture(t, w, true)
				token := mintPersonalToken(t, w.alice, "", "ending priority planner", []string{model.ScopePerson})
				path, client := startGoingPriorityPlan(t, w, token, f.change(t, "clear"))
				plan := w.readPlan(t, path)
				var call agentwire.CallRequest
				if stage == "call" {
					requireCommandStatus(t, "approve before the original token ends", w.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
					run, step := claimCommandRows(t, client, plan.Run, []int{0})
					row := run.Rows[0]
					call = agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken, Step: step, Call: 1,
						Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments}
				}
				var err error
				wantReason := goingGrantTokenRevoked
				if ended == "revoked" {
					_, err = w.db.Pool.Exec(t.Context(), `update agent_tokens set revoked_at=clock_timestamp() where id=$1`, token.ID)
				} else {
					_, err = w.db.Pool.Exec(t.Context(), `update agent_tokens set expires_at=clock_timestamp() where id=$1`, token.ID)
					wantReason = goingGrantTokenExpired
				}
				if err != nil {
					t.Fatalf("end the run's original token: %v", err)
				}
				_, grantErr := w.server.goingGrantCaller(store.WithSystemWork(t.Context()), plan.Run, time.Now().Add(time.Hour))
				var grantRefusal goingGrantEnded
				if !errors.As(grantErr, &grantRefusal) || grantRefusal.Reason != wantReason {
					t.Fatalf("ended token grant = %v, want %s", grantErr, wantReason)
				}
				before := w.issues(t)
				if stage == "review" {
					requireRefused(t, w.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusConflict, apicode.GoingPlanChanged.Name())
				} else {
					_, err := client.Call(t.Context(), call)
					var refusal *agentwire.Error
					if !errors.As(err, &refusal) || refusal.Code != agentwire.CodeGrantEnded || refusal.Reason != wantReason {
						t.Fatalf("approved call after original token ended: %v, want %s/%s", err, agentwire.CodeGrantEnded, wantReason)
					}
				}
				w.unchanged(t, before)
				var kind, id string
				if err := w.db.Pool.QueryRow(t.Context(), `select kind, token_id::text from going_run_grants where run_id=$1`, plan.Run).
					Scan(&kind, &id); err != nil || kind != "token" || id != token.ID {
					t.Fatalf("approval replaced the original credential: kind=%q, token=%q, err=%v", kind, id, err)
				}
			})
		}
	}
}

func TestAPlansPriorityRefusalNamesNoHiddenSource(t *testing.T) {
	t.Parallel()
	for _, source := range []string{"every project is public", "another project is private", "hidden", "hidden from the run alone"} {
		t.Run(source, func(t *testing.T) {
			t.Parallel()
			hidden := strings.HasPrefix(source, "hidden")
			w := newCommandWitness(t)
			f := newGoingPriorityFixture(t, w, source == "hidden")
			if !hidden {
				seedExec(t, w.db, "make every project public", `update projects set visibility = 'public'`)
			}
			if source == "another project is private" {
				createTestProject(t, w.alice, "LOCKED")
				seedExec(t, w.db, "make another project private", `update projects set owner = $1, visibility = 'private' where key = 'LOCKED'`, commandWitnessBob)
			}
			seedExec(t, w.db, "make the source P0", `update issues set priority = 0 where key = $1`, f.source)
			token := mintPersonalToken(t, w.alice, "", "no-P0 priority planner", []string{model.ScopePerson})
			created := agentRequest(t, w.handler, http.MethodPost, commandBarRuns, goingRunInput{Words: "Organize the ferry work"}, token.Token)
			requireCommandStatus(t, "start the priority run", created, http.StatusCreated)
			client, proposal := e4Lease(t, w.server, decodeBody[struct{ ID string }](t, created).ID)
			proposal.Proposal = &agentwire.PlanProposal{Summary: "Organize the ferry work", Changes: []agentwire.PlanChange{f.change(t, "clear")}}
			answer, err := client.Call(t.Context(), proposal)
			refused := fmt.Sprintf("%s %v", answer.Body, err)
			if !strings.Contains(refused, "p0") {
				t.Fatalf("the proposal that would inherit P0 was not refused for the p0 scope: %s", refused)
			}
			if strings.Contains(refused, f.source) == hidden || strings.Contains(refused, hiddenAncestor) != hidden {
				t.Errorf("the refusal reads %s, want it to name %s only to a run that sees it", refused, f.source)
			}
		})
	}
}
