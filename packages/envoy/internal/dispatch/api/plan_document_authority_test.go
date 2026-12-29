package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestPlanDocumentWritesRequireTheCurrentPlanHolder(t *testing.T) {
	t.Parallel()
	source := newTaskWorkflowRig(t)
	setDefaultRepository(t, source.handler, legionProjectOf(source.issue.Key), "acme/source")
	const original = "The original plan paragraph."
	official := uploadIssueDocument(t, source.handler, source.issue.Key, "plan.md", original)
	selected := uploadIssueDocument(t, source.handler, source.issue.Key, "workflow.md", original+"\n\n:::plan_task{#work}\nCarry out the work.\n:::\n")
	notes := uploadIssueDocument(t, source.handler, source.issue.Key, "notes.md", original)
	wantStatus(t, "select the workflow document by version", source.call(t, http.MethodPut, "/plans/"+uuid.NewString(), source.daemon,
		map[string]any{"source": "owner", "artifact_id": selected.ID, "version": 1, "generation": 1,
			"tasks": []map[string]any{graphTask("work")}}), http.StatusOK)

	edit := func(t *testing.T, actor tourCaller, document, text string, status int) {
		t.Helper()
		request := source.request(t, apiRoute{routeRow: routeRow{Method: http.MethodPost, Pattern: "/api/v1/artifacts/" + document + "/edits"}},
			tourRequest{As: actor, Body: map[string]any{
				"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": text}}, "summary": text,
			}}, "")
		response := source.serve(request)
		if response.Code != status {
			t.Errorf("edit %s as %s%s got %d, want %d: %s", document, actor.Login, actor.Token, response.Code, status, response.Body.String())
		}
		if stored := storedDocumentText(t, source.database, document); strings.Contains(stored, text) != (status == http.StatusOK) {
			t.Errorf("stored text after edit to %s as %s%s = %q, want %q present: %t", document, actor.Login, actor.Token, stored, text, status == http.StatusOK)
		}
	}
	edit(t, tourPerson("alice"), official.ID, "Written before plan custody.", http.StatusOK)

	holder, team := activeTaskTeam(t, source.routeTour)
	contributor, contributingTeam := activeTaskTeam(t, source.routeTour)
	planRevision := func() int64 {
		t.Helper()
		workflow := decodeBody[issueWorkflowSnapshot](t, wantStatus(t, "read the source workflow",
			source.call(t, http.MethodGet, "/workflow", tourPerson("alice"), nil), http.StatusOK))
		if workflow.PlanCustody == nil || workflow.PlanCustody.ReadinessRevision < 1 {
			t.Fatalf("no plan task in the source workflow: %+v", workflow)
		}
		return workflow.PlanCustody.ReadinessRevision
	}
	grant := decodeBody[taskTakeResult](t, wantStatus(t, "take the source plan",
		source.call(t, http.MethodPost, "/tasks/@plan/take", holder.daemon,
			outsideTaskTakeBody(holder.issue.Key, team, planRevision(), "acme/source", "planner")), http.StatusOK))
	tasks := source.snapshot(t).Plan.Tasks
	if len(tasks) != 1 || tasks[0].ID != "work" || tasks[0].BlockID == "" {
		t.Fatalf("the selected plan has no block identity for its implementation task: %+v", tasks)
	}
	taskKey := tasks[0].BlockID
	contribution := decodeBody[taskTakeResult](t, wantStatus(t, "take an implementation task on the same source issue",
		source.call(t, http.MethodPost, "/tasks/"+url.PathEscape(taskKey)+"/take", contributor.daemon,
			outsideTaskTakeBody(contributor.issue.Key, contributingTeam, source.revision(t, "work"), "acme/source", "implementer")), http.StatusOK))
	if grant.Attempt == "" || contribution.Attempt == "" || grant.Attempt == contribution.Attempt {
		t.Fatalf("want distinct plan and implementation grants, got %+v and %+v", grant, contribution)
	}
	previous := holder.worker(t, "session-architect")
	wantStatus(t, "replace the architect of the plan holder", holder.call(t, http.MethodPut, "/role-holder-session-set", holder.daemon,
		map[string]any{"holders": []map[string]any{{"role": "architect", "session": "session-plan-replacement"}}}), http.StatusOK)
	current := holder.worker(t, "session-plan-replacement")
	worker := contributor.worker(t, "session-plan-contributor")
	wantStatus(t, "confirm the contributor's implementation on the source issue",
		source.call(t, http.MethodPut, "/runs/"+contribution.Attempt+"/launches/1", contributor.daemon, map[string]any{
			"team_run": contributingTeam, "session": worker.Token, "binding_id": uuid.NewString(),
			"readiness_revision": source.launchRevision(t, contribution.Attempt),
		}), http.StatusOK)
	wantStatus(t, "the contributor can work the exact implementation attempt",
		source.call(t, http.MethodGet, "/runs/"+contribution.Attempt+"/launches/1?task="+url.QueryEscape(taskKey), worker, nil), http.StatusOK)

	t.Run("contributor cannot edit the official role", func(t *testing.T) {
		edit(t, worker, official.ID, "A contributor edits the official plan.", http.StatusForbidden)
	})
	t.Run("contributor cannot edit the selected source", func(t *testing.T) {
		edit(t, worker, selected.ID, "A contributor edits the selected source.", http.StatusForbidden)
	})
	t.Run("unrelated same-issue notes retain their own authority", func(t *testing.T) {
		edit(t, worker, notes.ID, "A contributor edits separate notes.", http.StatusOK)
	})
	t.Run("replaced architect cannot edit", func(t *testing.T) {
		edit(t, previous, official.ID, "The replaced architect edits the official plan.", http.StatusForbidden)
	})
	t.Run("current holder edits both plan documents", func(t *testing.T) {
		edit(t, current, official.ID, "The holder revises the official plan.", http.StatusOK)
		edit(t, current, selected.ID, "The holder revises the selected source.", http.StatusOK)
	})

	release := decodeBody[struct {
		ID string `json:"release_id"`
	}](t, wantStatus(t, "close the holder's plan attempt", source.call(t, http.MethodPost, "/tasks/@plan/release/close", tourPerson("alice"),
		map[string]any{"team_run": team, "attempt": grant.Attempt}), http.StatusOK))
	t.Run("closed grant cannot edit", func(t *testing.T) {
		edit(t, current, official.ID, "An architect edits after the grant closes.", http.StatusConflict)
	})
	wantStatus(t, "release the plan after confirming there are no planner launches", source.call(t, http.MethodPost, "/tasks/@plan/release/open", tourPerson("alice"),
		map[string]any{"team_run": team, "release_id": release.ID, "ended": []any{}, "verified_team_stop": true}), http.StatusOK)
	t.Run("released grant does not restore earlier write access", func(t *testing.T) {
		edit(t, current, selected.ID, "An architect edits after the grant opens.", http.StatusConflict)
		edit(t, tourPerson("alice"), official.ID, "Edit before anyone takes the released plan.", http.StatusConflict)
	})
}

func (rig taskWorkflowRig) class(name string, caller tourCaller) credentialClass {
	return credentialClass{name: name, request: func(t *testing.T, method, path string, body any) *http.Request {
		return rig.request(t, apiRoute{routeRow: routeRow{Method: method, Pattern: path}}, tourRequest{As: caller, Body: body}, "")
	}}
}

// judgedStep judges one request of a route whose path names target alone, and then sends it.
func (rig taskWorkflowRig) judgedStep(t *testing.T, as credentialClass, route, target string, body map[string]any) (capabilityStepForTest, callResult) {
	t.Helper()
	method, pattern, _ := strings.Cut(route, " ")
	wildcard := PatternWildcards(pattern)[0]
	step := plannedStep{route: routeMountedAt(rig.served.capabilityRoutes, method, pattern),
		path: strings.ReplaceAll(pattern, "{"+wildcard+"}", target), values: stepPath{wildcard: target}}
	if body != nil {
		var err error
		if step.body, err = json.Marshal(body); err != nil {
			t.Fatalf("encode the body of %s: %v", route, err)
		}
	}
	twin := &brokerTokenRig{handler: rig.handler, database: rig.database, served: rig.served}
	judged := directStepAdvice(t, twin, as, step).step
	answered := serveRawPairCall(t, twin, as, step)
	return *judged, callResult{status: answered.status, code: answered.code, body: answered.body}
}

// TestAWriteOfAHeldPlanIsJudgedAsItsCall: once a team holds an issue's plan, the check of a write
// to its plan documents answers each writer as the call does, for the plan of the team's own issue
// and for the plan of another issue that it took.
func TestAWriteOfAHeldPlanIsJudgedAsItsCall(t *testing.T) {
	t.Parallel()
	source := newTaskWorkflowRig(t)
	setDefaultRepository(t, source.handler, legionProjectOf(source.issue.Key), "acme/source")
	inserted := []string{"The person deletes this.", "The person rejects this.", "The person accepts this.", "The holder accepts this."}
	text := "The original plan paragraph.\n\n" + strings.Join(inserted, "\n\n")
	official := uploadIssueDocument(t, source.handler, source.issue.Key, "plan.md", text)
	selected := uploadIssueDocument(t, source.handler, source.issue.Key, "workflow.md", "The selected plan.\n\n:::plan_task{#work}\nCarry out the work.\n:::\n")
	notes := uploadIssueDocument(t, source.handler, source.issue.Key, "notes.md", text)
	documents := routedDocuments(t, source.served)
	suggestions := map[string]string{}
	for index, words := range inserted {
		for _, document := range []model.Artifact{official, notes} {
			mark := fmt.Sprintf("inserted-%d", index)
			writeBrowserMark(t, source.database, documents, document.ID, docs.MarkSpec{
				Kind: docs.MarkSuggestion, ID: mark, Attrs: browserSuggestionAttrs(mark, "user:alice", "insert"),
			}, words)
			suggestions[document.Slug+" "+words] = createThreadComment(t, source.handler, source.issue.Key, map[string]any{
				"body": "Add these words.", "anchor": map[string]string{"artifact": document.Slug, "mark_id": mark},
				"suggestion": map[string]string{"replace_with": words},
			}, "alice").ID
		}
	}
	wantStatus(t, "select the workflow document by version", source.call(t, http.MethodPut, "/plans/"+uuid.NewString(), source.daemon,
		map[string]any{"source": "owner", "artifact_id": selected.ID, "version": 1, "generation": 1,
			"tasks": []map[string]any{graphTask("work")}}), http.StatusOK)
	holder, team := activeTaskTeam(t, source.routeTour)
	workflow := decodeBody[issueWorkflowSnapshot](t, wantStatus(t, "read the source workflow",
		source.call(t, http.MethodGet, "/workflow", tourPerson("alice"), nil), http.StatusOK))
	if workflow.PlanCustody == nil {
		t.Fatalf("no plan task in the source workflow: %+v", workflow)
	}
	wantStatus(t, "take the source plan", source.call(t, http.MethodPost, "/tasks/@plan/take", holder.daemon,
		outsideTaskTakeBody(holder.issue.Key, team, workflow.PlanCustody.ReadinessRevision, "acme/source", "planner")), http.StatusOK)

	person, architect := source.class("a person", tourPerson("alice")), source.class("the holder's architect", holder.worker(t, "session-architect"))
	judged := func(name string, as credentialClass, route, target string, body map[string]any, want matrixWant, taken bool) {
		t.Helper()
		step, call := source.judgedStep(t, as, route, target, body)
		if step.Verdict != want.verdict || step.Reason != want.reason || step.Code != want.code {
			t.Errorf("%s by %s: the step is %+v, want %s; its call answered %d %s", name, as.name, step, want, call.status, call.body)
			return
		}
		if took := call.status >= http.StatusOK && call.status < http.StatusMultipleChoices; took != taken {
			t.Errorf("%s by %s: the call answered %d %s, want it taken: %t", name, as.name, call.status, call.body, taken)
		}
		requireStepAsCall(t, name+" by "+as.name, step, call, want)
	}
	const (
		editRoute, uploadRoute  = "POST /api/v2/artifacts/{id}/edits", "POST /api/v2/issues/{key}/artifacts"
		deleteRoute, stateRoute = "DELETE /api/v2/comments/{id}", "PUT /api/v2/comments/{id}/state"
	)
	addition := map[string]any{"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": "One more paragraph."}}}
	forbidden := wantDenied("RUN_REPORT_FORBIDDEN")
	forbiddenAtCall := wantRuleAtCallAnswering("RUN_REPORT_FORBIDDEN", http.StatusForbidden)

	judged("a deleted insertion in the plan", person, deleteRoute, suggestions[official.Slug+" "+inserted[0]], nil, forbiddenAtCall, false)
	judged("a deleted insertion in the notes", person, deleteRoute, suggestions[notes.Slug+" "+inserted[0]], nil, wantRuleAtCall("INVALID_OP"), true)
	rejected, accepted := map[string]any{"state": "rejected"}, map[string]any{"state": "accepted"}
	judged("a rejected insertion in the plan", person, stateRoute, suggestions[official.Slug+" "+inserted[1]], rejected, forbiddenAtCall, false)
	judged("a rejected insertion in the notes", person, stateRoute, suggestions[notes.Slug+" "+inserted[1]], rejected, wantRuleAtCall("ANCHOR_ORPHANED"), true)
	judged("an accepted suggestion in the plan", person, stateRoute, suggestions[official.Slug+" "+inserted[2]], accepted, forbidden, false)
	judged("an accepted suggestion in the notes", person, stateRoute, suggestions[notes.Slug+" "+inserted[2]], accepted, wantRuleAtCall("ANCHOR_ORPHANED"), true)
	judged("an accepted suggestion in the plan", architect, stateRoute, suggestions[official.Slug+" "+inserted[3]], accepted, wantRuleAtCall("ANCHOR_ORPHANED"), true)

	judged("an edit of the plan", person, editRoute, official.ID, addition, forbidden, false)
	judged("an edit of the selected document", person, editRoute, selected.ID, addition, forbidden, false)
	judged("an edit of the notes", person, editRoute, notes.ID, addition, wantRuleAtCall("TARGET_NOT_FOUND"), true)
	judged("an edit of the plan", architect, editRoute, official.ID, addition, wantRuleAtCall("TARGET_NOT_FOUND"), true)

	replacement := map[string]any{"name": "plan.md", "content": "A replaced plan.\n", "precondition": uploadBase(t, source.handler, official.ID)}
	judged("a replaced plan", person, uploadRoute, source.issue.Key, replacement, forbidden, false)
	judged("a replaced plan", architect, uploadRoute, source.issue.Key, replacement, wantRuleAtCall("PRECONDITION_FAILED"), true)

	empty, written := map[string]any{"name": "plan.md", "content": ""}, map[string]any{"name": "plan.md", "content": "The holder's own plan.\n"}
	judged("a new empty plan", person, uploadRoute, holder.issue.Key, empty, wantDenied("ARTIFACT_ROLE_NAME"), false)
	judged("a new plan", person, uploadRoute, holder.issue.Key, written, forbidden, false)
	judged("a new empty document", person, uploadRoute, holder.issue.Key, map[string]any{"name": "notes.md", "content": ""}, wantAllowed(), true)
	judged("a new plan", architect, uploadRoute, holder.issue.Key, written, wantRuleAtCall("INVALID_MARKDOWN"), true)
}
