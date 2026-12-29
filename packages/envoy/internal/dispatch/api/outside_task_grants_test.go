package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type rosterGrant struct {
	Issue     string `json:"issue"`
	Task      string `json:"task"`
	Attempt   string `json:"attempt"`
	TeamRun   string `json:"team_run"`
	TeamIssue string `json:"team_issue"`
	Revision  int64  `json:"revision"`
}

func rosterGrantFromWorkflow(t *testing.T, source taskWorkflowRig, attempt, teamRun, teamIssue string) rosterGrant {
	t.Helper()
	selected := readDependencyWorkflow(t, source)
	for _, slot := range selected.Tasks {
		if attempt != "" && slot.Attempt == attempt && slot.Key != "" {
			return rosterGrant{Issue: source.issue.Key, Task: slot.Key, Attempt: attempt, TeamRun: teamRun,
				TeamIssue: teamIssue, Revision: selected.Revision}
		}
	}
	t.Fatalf("grant %s is missing from the original workflow: %+v", attempt, selected.Tasks)
	return rosterGrant{}
}

func requireOutsideRosterGrant(t *testing.T, answer *httptest.ResponseRecorder, want rosterGrant) {
	t.Helper()
	got := decodeBody[struct{ Grants []rosterGrant }](t, wantStatus(t, "read the executing project's outside grants", answer, http.StatusOK)).Grants
	if len(got) != 1 || got[0] != want {
		t.Fatalf("executing project's roster = %+v, want the single grant %+v", got, want)
	}
}

func seedOutsideTaskGrantRead(t *testing.T, broker *brokerTokenRig) (rosterGrant, tourCaller) {
	t.Helper()
	tour := &routeTour{handler: broker.handler, database: broker.database, brokerTokens: broker.broker}
	issue := tour.issue(t)
	source := taskWorkflowRig{routeTour: tour, issue: issue, daemon: outageByItsDaemon(t, tour, legionProjectOf(issue.Key), nil).As}
	const repository = "acme/roster-audit"
	setDefaultRepository(t, tour.handler, legionProjectOf(issue.Key), repository)
	source.setPlan(t, map[string]any{"id": readProbeTask, "role": "reviewer"})
	executor, team := activeTaskTeam(t, tour)
	grant := decodeBody[taskTakeResult](t, wantStatus(t, "seed an outside grant",
		source.call(t, http.MethodPost, "/tasks/"+readProbeTask+"/take", executor.daemon,
			outsideTaskTakeBody(executor.issue.Key, team, source.revision(t, readProbeTask), repository, "reviewer")), http.StatusOK))
	return rosterGrantFromWorkflow(t, source, grant.Attempt, team, executor.issue.Key), executor.daemon
}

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
	if release.ID == "" {
		t.Fatalf("closing grant %+v returned no release ID", grant)
	}
	requireOutsideRosterGrant(t, own, rosterGrantFromWorkflow(t, rig, grant.Attempt, team, taker.issue.Key))
	anonymous := wantStatus(t, "anonymous callers cannot read the roster", rig.send(t, route, tourRequest{}, ""), http.StatusUnauthorized)
	if code := responseCode(t, anonymous); code != apicode.NoIdentity.Name() {
		t.Fatalf("anonymous roster refusal = %s, want %s", code, apicode.NoIdentity.Name())
	}
	wantStatus(t, "a person cannot read the daemon's roster", rig.send(t, route, tourRequest{As: tourPerson("alice")}, ""), http.StatusForbidden)
	missingRoute := apiRoute{routeRow: routeRow{Method: http.MethodGet, Pattern: "/api/v2/projects/NOPE/outside-task-grants"}}
	forbidden := rig.send(t, route, tourRequest{As: rig.daemon}, "")
	requireRefused(t, forbidden, http.StatusForbidden, apicode.RunReportForbidden.Name())
	missing := rig.send(t, missingRoute, tourRequest{As: rig.daemon}, "")
	if missing.Body.String() != forbidden.Body.String() {
		t.Fatalf("a daemon from another project got different refusals for the existing and missing roster: %s and %s", forbidden.Body, missing.Body)
	}
	requireRefused(t, missing, http.StatusForbidden, apicode.RunReportForbidden.Name())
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
