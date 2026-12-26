package api

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"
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
