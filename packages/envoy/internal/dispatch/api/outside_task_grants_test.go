package api

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestOutsideTaskRosterReturnsOnlyTheExecutingProjectGrants(t *testing.T) {
	t.Parallel()
	rig := newTaskWorkflowRig(t)
	const repository = "acme/roster-source"
	setDefaultRepository(t, rig.handler, legionProjectOf(rig.issue.Key), repository)
	rig.setPlan(t, map[string]any{"id": "outside", "role": "reviewer"}, map[string]any{"id": "local", "role": "reviewer"})
	rig.take(t, "local", uuid.NewString())
	taker, team := activeTaskTeam(t, rig.routeTour)
	project := legionProjectOf(taker.issue.Key)
	const taskPath = "/tasks/outside"
	grant := decodeBody[taskTakeResult](t, wantStatus(t, "take the original outside task",
		rig.call(t, http.MethodPost, taskPath+"/take", taker.daemon,
			outsideTaskTakeBody(taker.issue.Key, team, rig.revision(t, "outside"), repository, "reviewer")), http.StatusOK))
	release := decodeBody[struct {
		ID string `json:"release_id"`
	}](t, wantStatus(t, "close the grant while the executing team retains it",
		rig.call(t, http.MethodPost, taskPath+"/release/close", taker.daemon,
			map[string]any{"team_run": team, "attempt": grant.Attempt}), http.StatusOK))
	route := apiRoute{routeRow: routeRow{Method: http.MethodGet, Pattern: "/api/v2/projects/" + project + "/outside-task-grants"}}
	own := rig.send(t, route, tourRequest{As: taker.daemon}, "")
	type rosterGrant struct {
		Issue     string `json:"issue"`
		Task      string `json:"task"`
		Attempt   string `json:"attempt"`
		TeamRun   string `json:"team_run"`
		TeamIssue string `json:"team_issue"`
		Revision  int64  `json:"revision"`
	}
	selected := readDependencyWorkflow(t, rig)
	var taskKey string
	for _, slot := range selected.Tasks {
		if slot.Attempt == grant.Attempt {
			taskKey = slot.Key
		}
	}
	if taskKey == "" || release.ID == "" {
		t.Fatalf("closed grant %v is missing from the original workflow: %+v", grant, selected.Tasks)
	}
	got := decodeBody[struct{ Grants []rosterGrant }](t, wantStatus(t, "read the executing project's outside grants", own, http.StatusOK)).Grants
	want := rosterGrant{Issue: rig.issue.Key, Task: taskKey, Attempt: grant.Attempt, TeamRun: team, TeamIssue: taker.issue.Key, Revision: selected.Revision}
	if len(got) != 1 || got[0] != want {
		t.Fatalf("executing project's roster = %+v, want the single closing grant %+v", got, want)
	}
	for _, caller := range []tourCaller{rig.daemon, tourPerson("alice")} {
		wantStatus(t, "another caller cannot read the daemon's roster", rig.send(t, route, tourRequest{As: caller}, ""), http.StatusForbidden)
	}
	visibility, err := rig.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer visibility.Rollback(t.Context())
	actor := model.Actor{Kind: "user", ID: "alice"}
	sourceProject := legionProjectOf(rig.issue.Key)
	if _, _, err := access.SetOwner(t.Context(), visibility, rig.served.deps.Events, sourceProject, actor.ID, actor); err != nil {
		t.Fatal(err)
	}
	if _, _, err := access.SetVisibility(t.Context(), visibility, rig.served.deps.Events, sourceProject, model.ProjectPrivate, actor); err != nil {
		t.Fatal(err)
	}
	if err := visibility.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	answer := rig.send(t, route, tourRequest{As: taker.daemon}, "")
	if got := decodeBody[struct{ Grants []rosterGrant }](t, wantStatus(t, "read the roster after the source becomes private", answer, http.StatusOK)).Grants; got == nil || len(got) != 0 {
		t.Fatalf("the roster disclosed a grant for the private source: %+v", got)
	}
	seedExec(t, rig.database, "restore source visibility", `update projects set visibility = 'public' where key = $1`, sourceProject)
	wantStatus(t, "release the exact task once the team has no launches left",
		rig.call(t, http.MethodPost, taskPath+"/release/open", taker.daemon,
			map[string]any{"team_run": team, "release_id": release.ID, "ended": []any{}}), http.StatusOK)
	answer = rig.send(t, route, tourRequest{As: taker.daemon}, "")
	if got := decodeBody[struct{ Grants []rosterGrant }](t, wantStatus(t, "read the roster after release", answer, http.StatusOK)).Grants; got == nil || len(got) != 0 {
		t.Fatalf("released grant roster = %+v, want an empty list", got)
	}
}
