//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type TaskContinuation struct {
	Import, Plan, Handoff string
	Attempt               map[string]any
}

func (c TaskContinuation) Body(attempt map[string]any) map[string]any {
	return map[string]any{"import_id": c.Import, "plan_id": c.Plan, "generation": 1, "start": 1, "attempt": attempt}
}

type EarlierTester string

const (
	TesterRunning         EarlierTester = "running"
	TesterPassed          EarlierTester = "passed"
	TesterWithEmptyPlan   EarlierTester = "running, with no implementer in the plan"
	TesterWithEmptyInputs EarlierTester = "running, with an empty list of dependency inputs in the plan"
)

const earlierTesterAgent = "legion-leg-leg-1-tester"

func earlierTesterRun(issue string) uuid.UUID {
	return uuid.NewSHA1(uuid.NewSHA1(uuid.NameSpaceOID, []byte("legion-step-record")), []byte(issue+"/1/default/step/2/1"))
}

func (rig TaskWorkflowRig) WriteEarlierTester(t *testing.T, ended, commits map[string]any) {
	t.Helper()
	rig.writeEarlierTester(t, "tester", ended, commits)
}

func (rig TaskWorkflowRig) writeEarlierTester(t *testing.T, role string, ended, commits map[string]any) {
	t.Helper()
	run := earlierTesterRun(rig.Issue.Key).String()
	rig.WriteStep(t, rig.Issue, run, apitest.WithFields(apitest.WithFields(
		apitest.ImplementerStart(apitest.DaemonSessionOf(core.LegionProjectOfForTest(rig.Issue.Key))),
		map[string]any{"role": role, "type": "testing", "agent": earlierTesterAgent}), ended))
	apitest.WantStatus(t, "publish the earlier daemon's exact checkout commits", rig.Send(t,
		rig.StepRoute(t, TourStep{Method: http.MethodPut, Pattern: "/issues/{key}/steps/{id}/commit-set"}),
		StepWriteOf(rig.Issue, run, apitest.WithFields(map[string]any{"start_commit": apitest.TaskWorkflowHead}, commits)), ""), http.StatusOK)
}

func PrepareTaskContinuation(t *testing.T, rig TaskWorkflowRig, session string, tester EarlierTester) TaskContinuation {
	t.Helper()
	return PrepareTaskContinuationOf(t, rig, session, tester, "tester")
}

// PrepareTaskContinuationOf is PrepareTaskContinuation with a testing step of the given role.
func PrepareTaskContinuationOf(t *testing.T, rig TaskWorkflowRig, session string, tester EarlierTester, role string) TaskContinuation {
	t.Helper()
	issue, team := rig.Issue.Key, uuid.NewString()
	continuation := TaskContinuation{Import: uuid.NewString(), Plan: uuid.NewString()}
	var task string
	if err := rig.Database.Pool.QueryRow(t.Context(), `select 'converted-' || md5(jsonb_build_array($1::text, 1, 'default', 2)::text)`, issue).Scan(&task); err != nil {
		t.Fatal(err)
	}
	planned := map[string]any{"id": task, "role": role, "type": "testing", "merges": false, "workspace": "issue", "model": "provider/test"}
	if tester == TesterWithEmptyInputs {
		planned["dependency_inputs"] = []any{}
	}
	tasks, attempts := []map[string]any{planned}, []map[string]any{}
	id := earlierTesterRun(issue)
	attempt := map[string]any{"id": id.String(), "task": task, "team_run": team, "current": true, "role": role, "type": "testing",
		"legacy_task": "default", "legacy_place": 2, "started_at": apitest.StepStart,
		"launches": []map[string]any{{"number": 1, "binding_id": uuid.NewSHA1(id, []byte("launch/1")).String(), "agent_key": earlierTesterAgent, "session": session,
			"placement": map[string]any{"workspace": "issue", "place_key": "legion/" + issue, "revision": apitest.TaskWorkflowHead}}}}
	if tester != TesterWithEmptyPlan {
		build := uuid.NewString()
		planned["needs"], planned["attests"] = []string{"default"}, []string{"default"}
		tasks = append([]map[string]any{{"id": "default", "role": "implementer", "merges": false}}, tasks...)
		attempts = append(attempts, map[string]any{"id": build, "task": "default", "team_run": team, "current": true, "decision": "pass",
			"launches": []map[string]any{{"number": 1, "session": "session-first-worker", "binding_id": uuid.NewString(),
				"agent_key": "implementer", "placement": map[string]any{"workspace": "issue", "place_key": "legion/" + issue}}},
			"report": map[string]any{"id": uuid.NewString(), "issue": issue, "run": build, "launch": 1, "session": "session-first-worker",
				"status": "applied", "summary": "Built", "body": "", "commit": apitest.TaskWorkflowHead}})
		attempt["inputs"] = []map[string]any{{"attempt": build, "attests": true}}
	}
	apitest.CheckImportReceipt(t, rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, map[string]any{
		"import_id": continuation.Import, "team_run": team, "attempts": attempts,
		"plan": map[string]any{"id": continuation.Plan, "source": "default", "generation": 1, "tasks": tasks},
	}), continuation.Import, continuation.Plan, 1)
	var ended, commits map[string]any
	if tester == TesterPassed {
		if err := rig.Database.Pool.QueryRow(t.Context(), `insert into handoffs (issue_key, phase, version, body, author, step_session)
			values ($1,'test',1,'{"tested":"HEAD"}',jsonb_build_object('kind','session','id',$2::text),$2) returning id::text`, issue, session).Scan(&continuation.Handoff); err != nil {
			t.Fatal(err)
		}
		ended = map[string]any{"ended_at": apitest.StepEnd, "result": "passed", "report": continuation.Handoff, "session": session}
		commits = map[string]any{"end_commit": apitest.TaskWorkflowHead}
		attempt["report"] = map[string]any{"id": uuid.NewSHA1(id, []byte("settled report")).String(), "run": id.String(), "issue": issue,
			"launch": 1, "session": session, "summary": "Tested", "body": `{"tested":"HEAD"}`, "verdict": "pass", "commit": apitest.TaskWorkflowHead,
			"status": "applied", "handoff_id": continuation.Handoff, "handoff_version": 1}
	}
	rig.writeEarlierTester(t, role, ended, commits)
	continuation.Attempt = attempt
	return continuation
}
