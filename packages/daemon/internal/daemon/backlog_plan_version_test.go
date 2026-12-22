// A later version of an owner's plan given while Dispatch backlog stops the issue, through the
// whole daemon over the real Dispatch of this package's tests, the tasks rig's pods and its
// repository behind the fake GitHub (tasksRig, tasks_rig_test.go). The owner gives the version
// through register_plan with its architect's grant. The version is stored, and nothing of it starts
// while the issue stands in backlog. A person's todo then brings back the run that the stop ended,
// once, and starts the task the version added, once. A later Dispatch event of the issue starts
// nothing more.
package daemon

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// backlogVersionOne is version 1 of the plan of the issue the person moves to backlog: task a runs
// `implementer`, and z, the task that merges, needs a and runs `reviewer`, which attests a.
var backlogVersionOne = tasksPlan{order: []string{"a", "z"}, needs: map[string][]string{"z": {"a"}},
	steps: map[string]string{"a": "implementer", "z": "reviewer"}}

// backlogVersionTwo is version 2 of that plan. It adds b, which needs no task and so is ready, with
// an agent of its own (`implementer:b`), and makes z need b too, so z's reviewer attests b. It
// keeps a's block as it is: a runs, and a started task takes a later version of its text alone
// (plan.RunningChange).
var backlogVersionTwo = tasksPlan{order: []string{"a", "b", "z"}, needs: map[string][]string{"z": {"a", "b"}},
	steps: map[string]string{"a": "implementer", "b": "implementer:b", "z": "reviewer"}}

// The primary case. A root's gate opens and its task r starts. Its architect, the owner of the
// tree, gives a child version 1 of its plan and releases it; the root then waits on its open child
// (awaiting_children) while its architect stays live. The child's first phase starts the child's
// own architect and its task a's implementer. A person moves the child to Dispatch backlog. The
// sessions of both end and the child gives its slot back, while the root's architect runs on. The
// root's architect then gives the child version 2 through register_plan: Legion takes it and starts
// nothing of it while the child is in backlog. The person's todo resumes the child's architect and
// a's implementer once each and starts b's first step once, with one start row that raises the
// role's next entry, one launch and one delivery, and the return queues the plan node of version 2
// once. A later Dispatch event of the child starts nothing more.
//
// Controls (agents-b-red-plan-revision-*.patch beside the report of this test): without the
// backlog return in workflow's afterVersion, version 2 starts b while the child is in backlog, and
// the test fails at "task b, which version 2 added ..., started"; without the start of ready work
// in ReturnFromBacklog, b never starts after the todo, and the test fails at "the first step of
// task b ... to start after the person's todo"; without the plan node of the return, it fails at
// "the return of ... queued 0 plan nodes of version 2".
func TestAVersionGivenToAChildInBacklogStartsItsNewTaskOnceAtTodo(t *testing.T) {
	t.Parallel()
	testABacklogVersionStartsOnceAtTodo(t, true)
}

// The race case, on a root. A person moves the root to Dispatch backlog while its task a runs its
// implementer. The daemon applies the backlog, and its stop row (record.BacklogStop) stands held in
// the outbox, so the root's architect and a's implementer still run. The architect gives version 2:
// Legion takes it and starts nothing of it. The stop then runs and ends both sessions, and nothing of
// the version starts. The person's todo resumes the architect and a's implementer once each, and
// starts b's first step once. A later Dispatch event of the root starts nothing more.
//
// Once the stop has run, the root's own architect cannot give a version: its claim holds no
// capability, so the grants route refuses it. That refusal is the spec's (R36: an issue in backlog
// wants no agents), and this test does not reach it. The controls are the primary case's.
func TestAVersionTakenBeforeTheBacklogStopRunsStartsItsNewTaskOnceAtTodo(t *testing.T) {
	t.Parallel()
	testABacklogVersionStartsOnceAtTodo(t, false)
}

// testABacklogVersionStartsOnceAtTodo is the walk of both cases: ofChild is the primary case, and
// otherwise the race case on the root.
func testABacklogVersionStartsOnceAtTodo(t *testing.T, ofChild bool) {
	t.Helper()
	r := newTasksRig(t, false)
	key := r.key
	var artifact string
	if ofChild {
		// The root's task r has a tester to attest its implementer's work (plan.Unattested).
		r.giveTasksPlan(tasksPlan{order: []string{"r"}, steps: map[string]string{"r": "implementer tester"}})
		r.openGate(phase.Implementing)
		r.takeStarts("r")
		key = r.childInBacklog()
		artifact = r.documentOf(key, "plan.md", tasksPlanText(key, backlogVersionOne))
		if status, body := r.registerPlanOf(key, artifact, 1); status != http.StatusOK {
			t.Fatalf("register_plan of version 1 of %s's plan = %d %s, want 200", key, status, body)
		}
		if status, body := r.d.request(http.MethodPost, "/legion/v1/waves/release",
			api.WaveReleaseRequest{GrantID: r.worker(claim.RoleArchitect).grant(), Issues: []string{key}}, false); status != http.StatusOK {
			t.Fatalf("release_children of %s = %d %s, want 200", key, status, body)
		}
		r.waitPhaseOf(key, phase.Implementing)
	} else {
		artifact = r.document("plan.md", r.planText(backlogVersionOne))
		r.registeredRunning(artifact, 1)
		r.openGate(phase.Implementing)
	}
	implementer := r.takeStarts("a")["a"].agent
	aStands, aStarts := r.backlogTaskOf(key, "a"), r.taskStartsOf(key, "a")
	if want := fmt.Sprintf("step 1 starts 1 run %s claim %s ", record.RunOpen, implementer.token); len(aStarts) != 1 ||
		!strings.HasPrefix(aStarts[0], want) || !slotHeld(t, r.st.Pool(), key) {
		t.Fatalf("premise: task a of %s has the starts %v and %s holds a slot %t; want one open run of a's first step on %s, and a slot",
			key, aStarts, key, slotHeld(t, r.st.Pool(), key), implementer.token)
	}

	// The claims whose sessions the backlog stop ends, each of which the todo brings back once: the
	// issue's own architect and a's implementer. The child's first phase starts the child's own
	// architect (workflow's StartFirstPhase); the rig meets its launch here, before the stop, so its
	// return is read as a launch again of an agent the stop ended, whichever moment the rig would
	// otherwise first poll its launches at.
	ended := []claim.Token{implementer.token, r.tokenOf(key, claim.RoleArchitect)}
	if ofChild {
		r.awaitLaunch(r.tokenOf(key, claim.RoleArchitect))
		r.attach()
	} else {
		r.heldOutbox.hold(key, record.OutboxKindBacklogStop)
	}
	backlogged := len(r.rt.Calls())
	r.personWrites(key, map[string]any{"status": "backlog"})
	if ofChild {
		r.backlogStopped(key, implementer)
	} else {
		testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "the daemon to apply the Dispatch backlog of "+key+" with its stop row held", func() bool {
			issue := recordOf(t, r.st.Pool(), r.records, key)
			return issue.DispatchStatus == "backlog" && issue.BacklogAt != nil && !issue.BacklogStopped &&
				r.outboxRowsOf(key, record.OutboxKindBacklogStop) == 1
		})
		if served := r.d.claim(implementer.token); !claimHeldIn(served, supervise.StateWorking, nil) {
			t.Fatalf("premise: the stop row of %s is held, so a's implementer %s must still be in its turn; it stands %+v", key, implementer.token, served)
		}
	}

	given := r.uploadOn(key, "plan.md", tasksPlanText(key, backlogVersionTwo), r.live(artifact).Token)
	if given.id != artifact || given.version != 2 {
		t.Fatalf("the owner's replacement of %s's plan.md stored %+v, want version 2 of %s", key, given, artifact)
	}
	running := r.registeredRunningOf(key, artifact, 2)
	r.standsInBacklog(key, artifact, backlogged, aStands, aStarts, ofChild, "when version 2 was taken")
	if want := []runningAct{{Kind: "step", Place: 1, Role: string(claim.RoleImplementer)}}; !slices.Equal(running["a"], want) ||
		len(running["b"]) != 0 || len(running["z"]) != 0 {
		t.Fatalf("register_plan of version 2 of %s's plan names the running steps %+v, want a at %+v, and b and z waiting", key, running, want)
	}
	if !ofChild {
		r.heldOutbox.release(key)
		r.backlogStopped(key, implementer)
		r.standsInBacklog(key, artifact, backlogged, aStands, aStarts, true, "once the stop row ran")
	}

	for _, token := range ended {
		r.ended[token] = true
	}
	// The return queues the plan node the version taken in backlog did not publish; the test holds it
	// in the outbox to count it, and lets it go once counted.
	r.heldOutbox.hold(key, record.OutboxKindPlanRecord)
	// Entries count by role: b's first start raises the implementer's next entry after a's.
	entered := r.roleEntryOf(key, claim.RoleImplementer)
	returned := len(r.rt.Calls())
	r.personWrites(key, map[string]any{"status": "todo"})
	testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "a's implementer "+string(implementer.token)+" to come back after "+key+" returned to todo", func() bool {
		r.attach()
		return len(launchesSince(r.rt, implementer.token, returned)) > 0
	})
	testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond,
		"the first step of task b, which version 2 added while "+key+" was in Dispatch backlog, to start after the person's todo", func() bool {
			r.attach()
			return len(r.taskStartsOf(key, "b")) > 0
		})
	b := r.takeStarts("b")["b"].agent
	bStarts := r.taskStartsOf(key, "b")
	if want := fmt.Sprintf("step 1 starts 1 run %s claim %s entry %d", record.RunOpen, b.token, entered+1); len(bStarts) != 1 || bStarts[0] != want {
		t.Fatalf("task b of %s has the starts %v after the todo, want one, raising the implementer's next entry after %d: %s", key, bStarts, entered, want)
	}
	if launches := launchesSince(r.rt, b.token, returned); len(launches) != 1 || launches[0].Method != "Spawn" {
		t.Fatalf("b's agent %s was launched %d times after the todo (%v), want one Spawn", b.token, len(launches), launchMethods(launches))
	}
	for _, token := range ended {
		if launches := launchesSince(r.rt, token, returned); len(launches) != 1 || launches[0].Method != "Resume" {
			t.Fatalf("%s, whose session the backlog stop ended, was launched %v after the todo, want one Resume of its session", token, launchMethods(launches))
		}
	}
	if got := r.taskStartsOf(key, "a"); !slices.Equal(got, aStarts) {
		t.Fatalf("task a of %s has the starts %v after the todo, want the run it held before the backlog: %v", key, got, aStarts)
	}
	if !slotHeld(t, r.st.Pool(), key) {
		t.Fatalf("%s holds no slot after the todo brought its work back", key)
	}
	if nodes := r.planNodesOf(key, artifact, 2, "b"); nodes != 1 {
		t.Fatalf("the return of %s from Dispatch backlog queued %d plan nodes of version 2 of %s holding task b, want one", key, nodes, artifact)
	}
	r.heldOutbox.releaseKind(key, record.OutboxKindPlanRecord)

	// A later Dispatch event of the issue, a person's edit of its title, starts nothing more.
	settled, aNow := len(r.rt.Calls()), r.taskStartsOf(key, "a")
	edited := r.personWrites(key, map[string]any{"title": "The issue whose plan changed in backlog"})
	testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "the daemon to apply the person's later edit of "+key, func() bool {
		return recordOf(t, r.st.Pool(), r.records, key).LastDispatchSeq >= edited.LastSeq
	})
	testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "the outbox to hold no start and no task branch row of "+key, func() bool {
		return r.startsQueued(key) == 0 && r.outboxRowsOf(key, record.OutboxKindTaskBranch) == 0
	})
	if launches := launchesOfIssueSince(r.rt, key, settled); len(launches) != 0 {
		t.Fatalf("the later edit of %s launched %v, want nothing", key, launches)
	}
	if a, bNow := r.taskStartsOf(key, "a"), r.taskStartsOf(key, "b"); !slices.Equal(a, aNow) || !slices.Equal(bNow, bStarts) {
		t.Fatalf("the later edit of %s changed the starts of a to %v (was %v) and of b to %v (was %v), want neither changed", key, a, aNow, bNow, bStarts)
	}
	if again := r.stepPromptsOf("b"); len(again) != 0 {
		t.Fatalf("b's first step was delivered again after the agent took it: %v", again)
	}
}

// standsInBacklog fails the test unless key, which a person moved to Dispatch backlog, stands as
// version 2 of artifact leaves it there. Task b waits, and nothing of it started: no step start, and
// no start row or task branch row of key in the outbox. The stored plan is version 2, with a's
// appended step and z's new need. Task a stands at the place, the run and the entry it held before
// the move (aStands, aStarts). No claim of key was launched since the call since of the runtime.
// Where stopped, key also holds no slot. when names the moment for the failure.
func (r *tasksRig) standsInBacklog(key, artifact string, since int, aStands backlogTask, aStarts []string, stopped bool, when string) {
	t := r.t
	t.Helper()
	b, bStarts := r.backlogTaskOf(key, "b"), r.taskStartsOf(key, "b")
	queued, branches := r.startsQueued(key), r.outboxRowsOf(key, record.OutboxKindTaskBranch)
	if b.state != record.TaskWaiting || len(bStarts) != 0 || queued != 0 || branches != 0 {
		t.Fatalf("task b, which version 2 added while %s is in Dispatch backlog, started %s: it stands %+v with the starts %v, and the outbox holds %d start rows and %d task branch rows of %s; want b waiting with nothing started",
			key, when, b, bStarts, queued, branches, key)
	}
	stored := r.storedPlan(key, recordOf(t, r.st.Pool(), r.records, key).Generation)
	if stored == nil {
		t.Fatalf("%s holds no plan %s, want version 2 of %s", key, when, artifact)
	}
	z, _ := stored.TaskOf("z")
	if stored.Version.ArtifactID != artifact || stored.Version.Version != 2 || stepRoles(stored.Steps["a"]) != "implementer" ||
		!slices.Equal(slices.Sorted(slices.Values(z.Needs)), []string{"a", "b"}) {
		t.Fatalf("%s holds version %d of %s %s, with a's steps %q and z's needs %v; want version 2 of %s, a's steps implementer as a started them, z needing a and b",
			key, stored.Version.Version, stored.Version.ArtifactID, when, stepRoles(stored.Steps["a"]), z.Needs, artifact)
	}
	if a, starts := r.backlogTaskOf(key, "a"), r.taskStartsOf(key, "a"); a != aStands || !slices.Equal(starts, aStarts) {
		t.Fatalf("task a of %s stands %+v with the starts %v %s, want the place, run and entry it held before the backlog: %+v with %v",
			key, a, starts, when, aStands, aStarts)
	}
	if launches := launchesOfIssueSince(r.rt, key, since); len(launches) != 0 {
		t.Fatalf("a claim of %s was launched while it is in Dispatch backlog (%s): %v", key, when, launches)
	}
	if stopped && slotHeld(t, r.st.Pool(), key) {
		t.Fatalf("%s holds a slot while it is in Dispatch backlog (%s)", key, when)
	}
}

// backlogStopped waits for the backlog stop of key to finish: the issue records it, the claim of c
// is queued with its session kept, and key holds no slot.
func (r *tasksRig) backlogStopped(key string, c *stepClaimant) {
	r.t.Helper()
	testwait.WithinPolling(r.t, stepRecordsWait, 100*time.Millisecond, "the backlog stop of "+key+" to end the session of "+string(c.token)+" and give its slot back", func() bool {
		if !recordOf(r.t, r.st.Pool(), r.records, key).BacklogStopped || slotHeld(r.t, r.st.Pool(), key) {
			return false
		}
		served := r.d.claim(c.token)
		return claimHeldIn(served, supervise.StateQueued, nil) && served.Session != ""
	})
}

// personWrites is a person's write of fields on key in Dispatch, and the relay of the issue event
// that write stored (relayIssueEvent): the rig's Dispatch runs with NATS off. It answers Dispatch's
// answer to the write.
func (r *tasksRig) personWrites(key string, fields map[string]any) createdIssue {
	r.t.Helper()
	var written createdIssue
	r.person(http.MethodPatch, "/api/v1/issues/"+key, fields, http.StatusOK, &written)
	r.relayIssueEvent(key, fmt.Sprint(fields), "issue.updated", written)
	return written
}

// backlogTask is where one task of an issue's plan stands in the daemon's store: its state, the
// kind and position of its place, its pass count and what its step waits for.
type backlogTask struct {
	state          record.TaskState
	kind           string
	position, pass int
	wait           string
}

// backlogTaskOf is task of key's plan at the newest generation the store holds a plan of.
func (r *tasksRig) backlogTaskOf(key, task string) backlogTask {
	r.t.Helper()
	var got backlogTask
	var state string
	if err := r.st.Pool().QueryRow(context.Background(), `select state, running_kind, position, pass, step_wait from plan_tasks
		where issue = $1 and task = $2 and generation = (select max(generation) from plan_tasks where issue = $1)`, key, task).
		Scan(&state, &got.kind, &got.position, &got.pass, &got.wait); err != nil {
		r.t.Fatalf("read task %s of %s: %v", task, key, err)
	}
	got.state = record.TaskState(state)
	return got
}

// taskStartsOf is each step start of task of key, `<kind> <place> starts <n> run <mark> claim
// <token> entry <n>`, in order.
func (r *tasksRig) taskStartsOf(key, task string) []string {
	r.t.Helper()
	rows, err := r.st.Pool().Query(context.Background(), `select kind, place, starts, run, claim, entry from step_starts
		where issue = $1 and task = $2 order by generation, kind, place, starts`, key, task)
	if err != nil {
		r.t.Fatalf("read the starts of task %s of %s: %v", task, key, err)
	}
	defer rows.Close()
	var starts []string
	for rows.Next() {
		var kind, run, token string
		var place, count int
		var entry int64
		if err := rows.Scan(&kind, &place, &count, &run, &token, &entry); err != nil {
			r.t.Fatal(err)
		}
		starts = append(starts, fmt.Sprintf("%s %d starts %d run %s claim %s entry %d", kind, place, count, run, token, entry))
	}
	if err := rows.Err(); err != nil {
		r.t.Fatal(err)
	}
	return starts
}

// outboxRowsOf is how many rows of kind the daemon's outbox holds for key.
func (r *tasksRig) outboxRowsOf(key string, kind record.OutboxKind) int {
	r.t.Helper()
	var count int
	if err := r.st.Pool().QueryRow(context.Background(), `select count(*) from outbox where issue = $1 and kind = $2`, key, string(kind)).Scan(&count); err != nil {
		r.t.Fatalf("count the %s rows of %s: %v", kind, key, err)
	}
	return count
}

// roleEntryOf is the highest entry a start of role's steps of key has raised (step_starts.entry),
// 0 for none: entries count by role, so the next start of any step of role raises one more.
func (r *tasksRig) roleEntryOf(key string, role claim.Role) int64 {
	r.t.Helper()
	var entry int64
	if err := r.st.Pool().QueryRow(context.Background(), `select coalesce(max(entry), 0) from step_starts where issue = $1 and role = $2`,
		key, string(role)).Scan(&entry); err != nil {
		r.t.Fatalf("read the entries of %s's %s: %v", key, role, err)
	}
	return entry
}

// planNodesOf is how many plan nodes of key the daemon's outbox holds (record.PlanRecord) that name
// version of the document artifact and hold task.
func (r *tasksRig) planNodesOf(key, artifact string, version int, task string) int {
	r.t.Helper()
	var count int
	if err := r.st.Pool().QueryRow(context.Background(), `select count(*) from outbox where issue = $1 and kind = $2
		and payload->>'artifact_id' = $3 and (payload->>'version')::int = $4 and payload->'tasks' @> jsonb_build_array(jsonb_build_object('id', $5::text))`,
		key, string(record.OutboxKindPlanRecord), artifact, version, task).Scan(&count); err != nil {
		r.t.Fatalf("count the plan nodes of %s: %v", key, err)
	}
	return count
}

// stepPromptsOf takes every prompt the walk holds back (queue) or an agent holds unread, and
// answers each of them that tells a step of task.
func (r *tasksRig) stepPromptsOf(task string) []string {
	r.t.Helper()
	var told []string
	keep := func(c *stepClaimant, prompt shimwire.Prompt) {
		if step, ok := taskStepOf(prompt); ok && step.task == task {
			told = append(told, fmt.Sprintf("%s: %s step %d", c.token, step.phase, step.place))
		}
	}
	for _, held := range r.queue {
		keep(held.agent, held.prompt)
	}
	r.queue = nil
	for _, c := range r.claims {
		for drained := false; !drained; {
			select {
			case prompt := <-c.prompts:
				keep(c, prompt)
			default:
				drained = true
			}
		}
	}
	return told
}

// launchesOfIssueSince is each launch of a claim of issue after the first after calls of rt,
// `<method> <claim>`.
func launchesOfIssueSince(rt *fake.Runtime, issue string, after int) []string {
	var launches []string
	for _, call := range rt.Calls()[after:] {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == issue {
			launches = append(launches, call.Method+" "+string(call.Spec.Claim))
		}
	}
	return launches
}

// launchMethods is the method of each of launches, in order.
func launchMethods(launches []fake.Call) []string {
	methods := make([]string, len(launches))
	for i, call := range launches {
		methods[i] = call.Method
	}
	return methods
}
