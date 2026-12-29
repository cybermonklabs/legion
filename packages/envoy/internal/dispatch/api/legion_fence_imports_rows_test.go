//go:build testhooks

package api

import (
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
)

// TestARaiseRefusesEachWorkflowImportBeforeItCommits: TestARaiseRefusesEachDaemonRouteBeforeItCommits's
// proof for the two writes that move an issue's workflow from FENCEA's daemon to Dispatch. The import
// carries a plan, a passed attempt with its launch and report, and a wait for a person's answer; the
// continuation carries the tester the daemon started after that import. Each is one transaction, so a
// refused one leaves no plan, attempt, launch, report, wait or event, and no import or continuation
// receipt that a repeat would be answered from.
func TestARaiseRefusesEachWorkflowImportBeforeItCommits(t *testing.T) {
	t.Parallel()
	memory := filestest.NewMemory()
	rig := newFenceRigOn(t, testServerOptions{settle: time.Hour, files: memory})
	requireFenceAnswer(t, "the raise to 2", rig.serve(rig.raiseBy(t, "v1", fenceTestProject, 2)), fenceTestProject, 2)
	issue := rig.issues[fenceTestProject]
	const builder, tester, agent = "session-0123456789abcdef", "session-fedcba9876543210", "legion-fencea-1-tester"
	importPath := "/api/v2/issues/" + issue + "/workflow/import"
	importID, planID, team, build := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	var testTask string
	if err := rig.database.Pool.QueryRow(t.Context(), `select 'converted-' || md5(jsonb_build_array($1::text, 1, 'default', 2)::text)`, issue).Scan(&testTask); err != nil {
		t.Fatalf("derive the converted tester task's id: %v", err)
	}
	place := map[string]any{"workspace": "issue", "place_key": "legion/" + issue, "revision": taskWorkflowHead}
	imported := map[string]any{
		"import_id": importID, "team_run": team,
		"plan": map[string]any{"id": planID, "source": "default", "generation": 1, "tasks": []map[string]any{
			{"id": "default", "role": "implementer", "type": "implementation", "needs": []string{}, "merges": false},
			{"id": testTask, "role": "tester", "type": "testing", "needs": []string{"default"}, "attests": []string{"default"}, "workspace": "issue", "merges": false},
		}},
		"attempts": []map[string]any{{
			"id": build, "task": "default", "team_run": team, "current": true, "started_at": stepStart, "decision": "pass",
			"role": "implementer", "type": "implementation", "legacy_task": "default", "legacy_place": 1,
			"launches": []map[string]any{{"number": 1, "session": builder, "binding_id": uuid.NewString(), "agent_key": "legion-fencea-1-implementer", "placement": place}},
			"report": map[string]any{"id": uuid.NewString(), "issue": issue, "run": build, "launch": 1, "session": builder,
				"status": "applied", "summary": "Built", "body": "", "commit": taskWorkflowHead},
		}},
	}
	run := uuid.NewSHA1(uuid.NewSHA1(uuid.NameSpaceOID, []byte("legion-step-record")), []byte(issue+"/1/default/step/2/1"))
	continued := map[string]any{"import_id": importID, "plan_id": planID, "generation": 1, "start": 1, "attempt": map[string]any{
		"id": run.String(), "task": testTask, "team_run": team, "current": true, "started_at": stepStart,
		"role": "tester", "type": "testing", "legacy_task": "default", "legacy_place": 2,
		"inputs": []map[string]any{{"attempt": build, "attests": true}},
		"launches": []map[string]any{{"number": 1, "session": tester, "binding_id": uuid.NewSHA1(run, []byte("launch/1")).String(),
			"agent_key": agent, "placement": place}},
	}}
	send := func(path string, body map[string]any) func(t *testing.T) *http.Request {
		return func(t *testing.T) *http.Request { return rig.daemonWrite(t, http.MethodPut, path, 2, body) }
	}
	rig.requireARaiseRefusesEach(t, memory, []fenceRouteWrite{
		{route: "PUT /api/v2/issues/{key}/workflow/import", before: func(t *testing.T) {
			imported["person_wait"] = map[string]any{"id": uuid.NewString(), "ask_revision": 1,
				"ask_id": createSessionAsk(t, rig.handler, issue, "Which version ships?")}
		}, request: send(importPath, imported)},
		{route: "PUT /api/v2/issues/{key}/workflow/import/continuation", before: func(t *testing.T) {
			wantStatus(t, "the same import at fence 2", rig.serve(send(importPath, imported)(t)), http.StatusOK)
			wantStatus(t, "the step the daemon records for its tester", rig.serve(rig.daemonWrite(t, http.MethodPut,
				"/api/v1/issues/"+issue+"/steps/"+run.String(), 2, withFields(implementerStart(daemonSessionOf(fenceTestProject)),
					map[string]any{"role": "tester", "type": "testing", "agent": agent}))), http.StatusOK)
		}, request: send(importPath+"/continuation", continued)},
	})
}
