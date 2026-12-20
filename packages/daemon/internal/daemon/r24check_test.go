// R24Check's scenarios S1 to S3 of INFRA-6532's r24-unattested-refusal, through the whole daemon
// (tasksRig, tasks_rig_test.go): an owner gives plans through register_plan over HTTP, and the test
// reads the answer, the daemon's own JSON log (the rig's logs) and the plan rows of the store. This
// file is a reviewer's proof, applied as a patch in a build Job; it is not part of the change.
package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// r24checkReason is the reason register_plan gives task when its one implementation step is the
// implementer at step 1 and no step attests its work.
func r24checkReason(task string) api.PlanReason {
	return api.PlanReason{Task: task, Reason: "task " + task + " has no step that attests its work: add a tester or reviewer step after its last step of the type implementation, " +
		"implementer at step 1, or a task that needs " + task + " with a tester or reviewer step and no step of the type implementation."}
}

// r24checkEventLines is each line of the daemon's JSON log for the rig's issue with event.
func (r *tasksRig) r24checkEventLines(event string) []string {
	var lines []string
	for _, line := range strings.Split(r.logs.String(), "\n") {
		if strings.Contains(line, `"event":"`+event+`"`) && strings.Contains(line, `"issue":"`+r.key+`"`) {
			lines = append(lines, line)
		}
	}
	return lines
}

// r24checkLines is each line of the daemon's JSON log, over every boot of the rig, that records a
// plan the daemon took and a later release would refuse (event plan_would_refuse) for the rig's
// issue.
func (r *tasksRig) r24checkLines() []string {
	var lines []string
	for _, line := range strings.Split(r.logs.String(), "\n") {
		if strings.Contains(line, `"event":"plan_would_refuse"`) && strings.Contains(line, `"issue":"`+r.key+`"`) {
			lines = append(lines, line)
		}
	}
	return lines
}

// r24checkRows is each version issue_plans holds for the rig's issue, in order, and how many rows
// plan_tasks and plan_steps hold for it.
func (r *tasksRig) r24checkRows() (versions []int, tasks, steps int) {
	r.t.Helper()
	ctx := context.Background()
	rows, err := r.st.Pool().Query(ctx, `select version from issue_plans where issue = $1 order by generation, version`, r.key)
	if err != nil {
		r.t.Fatalf("read the versions of %s: %v", r.key, err)
	}
	if versions, err = pgx.CollectRows(rows, pgx.RowTo[int]); err != nil {
		r.t.Fatalf("read the versions of %s: %v", r.key, err)
	}
	if err := r.st.Pool().QueryRow(ctx, `select (select count(*) from plan_tasks where issue = $1), (select count(*) from plan_steps where issue = $1)`,
		r.key).Scan(&tasks, &steps); err != nil {
		r.t.Fatalf("count the plan rows of %s: %v", r.key, err)
	}
	return versions, tasks, steps
}

// r24checkRefused fails the test unless register_plan answered 409 PLAN_REFUSED with exactly want.
func (r *tasksRig) r24checkRefused(what string, status int, body string, want ...api.PlanReason) {
	r.t.Helper()
	var refusal api.PlanRefusal
	if status != http.StatusConflict || json.Unmarshal([]byte(body), &refusal) != nil || refusal.Code != "PLAN_REFUSED" || !slices.Equal(refusal.Reasons, want) {
		r.t.Errorf("%s: register_plan = %d %s, want 409 PLAN_REFUSED with exactly %+v", what, status, body, want)
		return
	}
	r.t.Logf("OUTCOME %s: register_plan = %d %s %+v", what, status, refusal.Code, refusal.Reasons)
}

// r24checkSeed stores version 1 of artifact as the plan in force of the rig's issue at generation 1,
// its one task a with the one step implementer, given by the issue's architect: a plan a release
// before the check of attestation took, which this release never judged.
func (r *tasksRig) r24checkSeed(artifact string) {
	r.t.Helper()
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		v := record.PlanVersion{Issue: r.key, Generation: 1, Version: 1, ArtifactID: strings.ToLower(artifact), Source: record.PlanSourceOwner,
			GivenBy: r.token(claim.RoleArchitect), GivenAt: time.Now().UTC()}
		task := record.PlanTask{Issue: r.key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Write a.txt, the work of task a.", State: record.TaskWaiting}
		steps := []record.PlanStep{{Issue: r.key, Generation: 1, Task: "a", Position: 1, Role: string(claim.RoleImplementer), Type: "implementation"}}
		return r.records.PutPlan(ctx, tx, v, []record.PlanTask{task}, record.NameAgents(nil, nil, nil, steps))
	}); err != nil {
		r.t.Fatalf("store version 1 of the plan of %s as a release before the check took it: %v", r.key, err)
	}
}

// S1: a new plan of each of the four unattested shapes is refused 409 PLAN_REFUSED, naming task a
// and how to attest it, and nothing is stored and nothing is logged as would-refuse. The version
// shape gives version 1 with c, whose tester attests a, which is taken, and then version 2, which
// deletes c before any work: refused, with version 1 and its two tasks left as they were.
func TestR24CheckS1ANewPlanOfEachUnattestedShapeIsRefusedWithNothingStored(t *testing.T) {
	t.Parallel()
	for _, shape := range []struct {
		name             string
		plan             tasksPlan
		deleteBeforeWork string
	}{
		{name: "lone_implementer", plan: tasksPlan{order: []string{"a"}, steps: map[string]string{"a": "implementer"}}},
		{name: "only_reader_implements_too", plan: tasksPlan{order: []string{"a", "b"}, needs: map[string][]string{"b": {"a"}},
			steps: map[string]string{"a": "implementer", "b": "implementer tester"}}},
		{name: "version_deletes_the_only_reader", plan: tasksPlan{order: []string{"a", "c"}, needs: map[string][]string{"c": {"a"}},
			steps: map[string]string{"a": "implementer", "c": "tester"}}, deleteBeforeWork: "c"},
		{name: "only_reader_is_the_owners_acceptance", plan: tasksPlan{order: []string{"a", "c"}, needs: map[string][]string{"c": {"a"}},
			steps: map[string]string{"a": "implementer", "c": "acceptance:owner"}}},
	} {
		t.Run(shape.name, func(t *testing.T) {
			t.Parallel()
			r := newTasksRig(t, false)
			artifact := r.document("plan.md", r.planText(shape.plan))
			status, body := r.registerPlan(artifact, 1)
			version, wantVersions, wantTasks, wantSteps := 1, []int{}, 0, 0
			if shape.deleteBeforeWork != "" {
				if status != http.StatusOK {
					t.Fatalf("premise: register_plan version 1 of %s = %d %s, want 200: c's tester attests a", shape.name, status, body)
				}
				wantVersions, wantTasks, wantSteps = []int{1}, 2, 2
				r.editPlan(artifact, map[string]any{"op": "delete", "block": shape.deleteBeforeWork}, 2)
				version = 2
				status, body = r.registerPlan(artifact, version)
			}
			r.r24checkRefused(fmt.Sprintf("%s version %d", shape.name, version), status, body, r24checkReason("a"))
			versions, tasks, steps := r.r24checkRows()
			t.Logf("OUTCOME %s: stored versions %v, %d task rows, %d step rows", shape.name, versions, tasks, steps)
			if !slices.Equal(versions, wantVersions) || tasks != wantTasks || steps != wantSteps {
				t.Errorf("%s: the store holds versions %v, %d task rows and %d step rows of %s, want %v, %d and %d: the refusal stored something",
					shape.name, versions, tasks, steps, r.key, wantVersions, wantTasks, wantSteps)
			}
			if lines := r.r24checkLines(); len(lines) != 0 {
				t.Errorf("%s: the daemon logged %q, want no plan_would_refuse line for a refused plan", shape.name, lines)
			}
			if refused := r.r24checkEventLines("plan_refused_unattested"); len(refused) != 1 || !strings.Contains(refused[0], fmt.Sprintf(`"version":%d`, version)) {
				t.Errorf("%s: the daemon logged %q, want one plan_refused_unattested line for version %d", shape.name, refused, version)
			}
		})
	}
}

// S2 and S3: the plan in force of the issue is version 1, task a with the one step implementer,
// stored as a release before the check took it; the daemon then restarts on the same store. After
// the restart, a give again of version 1, and version 2, which changes only a's text, are each
// taken with exactly one plan_would_refuse line at Warn that names the version, a and the reason
// (S2). Version 3, which changes a's steps to `implementer planner`, and version 4, which gives its
// implementer a key, are each refused naming a, store nothing and log nothing (S3). The control,
// version 5, attests a with a reviewer, and is taken with no such line.
func TestR24CheckS2S3AStoredPlanAfterARestart(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	artifact := r.document("plan.md", r.planText(tasksPlan{order: []string{"a"}, steps: map[string]string{"a": "implementer"}}))
	r.r24checkSeed(artifact)
	r.restartAttestation()
	reason := r24checkReason("a")
	give := func(version int) (int, string, []string) {
		t.Helper()
		before := len(r.r24checkLines())
		status, body := r.registerPlan(artifact, version)
		return status, body, r.r24checkLines()[before:]
	}
	warned := func(what string, version, status int, body string, lines []string) {
		t.Helper()
		if status != http.StatusOK {
			t.Errorf("S2 %s: register_plan = %d %s, want 200", what, status, body)
		}
		if len(lines) != 1 || !strings.Contains(lines[0], `"level":"WARN"`) || !strings.Contains(lines[0], fmt.Sprintf(`"version":%d`, version)) ||
			!strings.Contains(lines[0], `"tasks":["a"]`) || !strings.Contains(lines[0], reason.Reason) {
			t.Errorf("S2 %s: the daemon logged %q, want exactly one plan_would_refuse line at Warn for version %d naming a with the reason %q", what, lines, version, reason.Reason)
			return
		}
		t.Logf("OUTCOME S2 %s: register_plan = %d; the line: %s", what, status, lines[0])
	}
	stored := func(what string, want ...int) {
		t.Helper()
		if versions, _, _ := r.r24checkRows(); !slices.Equal(versions, want) {
			t.Errorf("%s: the store holds versions %v of %s, want %v", what, versions, r.key, want)
		}
	}

	status, body, lines := give(1)
	warned("a give again of version 1 after the restart", 1, status, body, lines)
	stored("after the give again", 1)

	r.editPlan(artifact, map[string]any{"op": "replace", "find": "Write a.txt, the work of task a.", "with": "Write a.txt, the work of task a, as before."}, 2)
	status, body, lines = give(2)
	warned("version 2, which changes only a's text", 2, status, body, lines)
	stored("after version 2", 1, 2)

	for _, change := range []struct {
		what, steps string
		version     int
	}{
		{what: "version 3, which changes a's steps to implementer planner", steps: "implementer planner", version: 3},
		{what: "version 4, which gives a's implementer a key", steps: "implementer:solo", version: 4},
	} {
		r.editPlan(artifact, map[string]any{"op": "retype", "block": "a", "type": "plan_task", "attributes": map[string]any{"steps": change.steps}}, change.version)
		status, body, lines = give(change.version)
		r.r24checkRefused("S3 "+change.what, status, body, reason)
		if len(lines) != 0 {
			t.Errorf("S3 %s: the daemon logged %q, want no plan_would_refuse line", change.what, lines)
		}
		stored("S3 after "+change.what, 1, 2)
	}

	r.editPlan(artifact, map[string]any{"op": "retype", "block": "a", "type": "plan_task", "attributes": map[string]any{"steps": "implementer reviewer"}}, 5)
	status, body, lines = give(5)
	if status != http.StatusOK || len(lines) != 0 {
		t.Errorf("control: version 5, which attests a, = %d %s with the lines %q, want 200 and no plan_would_refuse line", status, body, lines)
	}
	stored("control: after version 5", 1, 2, 5)
}
