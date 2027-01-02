package daemon

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelifecycle"
)

const (
	busyBuildAttempt = "1f6e2d3c-4b5a-4968-8776-a5b4c3d2e1f0"
	busyBuildFix     = "2a7f3e4d-5c6b-4a79-8887-b6c5d4e3f2a1"
	busyDocsAttempt  = "3b8a4f5e-6d7c-4b8a-9998-c7d6e5f4a3b2"
	busyPull         = 7
)

// TestABusyAgentHearsOfItsCIFailureAtOnceAndTakesTheFixAfterItsOtherTask gives two implementation
// tasks of one issue, build and docs, the same agent key. Build's first attempt runs on the key's
// one session and reports checksHead. The key then takes docs, and docs' turn runs. While it runs,
// the required CI job "build" fails at checksHead on the open pull request, and Dispatch selects
// build's CI fix attempt.
//
// The daemon queues the failure notice for the key's own worker at once, while docs' turn still
// runs: the evidence does not wait for the agent's other task. The fix starts nothing on the key
// while docs runs, before and after docs reports: no launch is reserved, Dispatch is asked to
// confirm nothing, no second process starts and the key holds docs' delivery alone. Once docs'
// turn ends, the fix is delivered on the same session.
//
// Negative controls: the notice addressed to the role's worker in place of the launched worker
// (taskCheckFailureLaunch finding no launch) fails the notice's recipient; a worker per task in
// place of one per agent key (claim.AgentToken taking the task's key) puts docs on a second
// process, so the key's tasks no longer take turns on its one session.
func TestABusyAgentHearsOfItsCIFailureAtOnceAndTakesTheFixAfterItsOtherTask(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	c := newBusyKeyRig(t)

	c.launch("build")
	worker := c.saved("build").Claim
	conn := fake.NewConn()
	c.r.conns.Register(worker, conn)
	m := c.machine(worker)
	c.r.sayReady(worker, m)
	c.confirmed("build")
	c.launch("build")
	testwait.Returns(t, "the build's delivery to settle", m.Wait)
	build := c.saved("build")
	turn := func(task string, events ...supervise.Event) {
		t.Helper()
		for _, ev := range events {
			if err := m.Handle(ctx, ev); err != nil {
				t.Fatalf("%s: handle %T: %v", task, ev, err)
			}
		}
		testwait.Returns(t, task+" to settle", m.Wait)
	}
	turn("the build's turn start", supervise.StreamTurnStart{Claim: worker})
	c.passed("build", build.Session)
	turn("the build's turn end", supervise.StreamTurnEnd{Claim: worker},
		supervise.StreamPromptResult{Claim: worker, DeliveryID: build.BindingID, AgentInvoked: true, Status: "completed"})

	c.launch("docs")
	testwait.Returns(t, "the docs' delivery to settle", m.Wait)
	docs, found := c.find("docs")
	if prompts := conn.Prompts(); !found || docs.Claim != worker || docs.Session != build.Session || len(prompts) != 2 ||
		prompts[1].DeliveryID != docs.BindingID || len(c.r.rt.CallsOf("Spawn")) != 1 {
		t.Fatalf("the docs launched %+v (found %t) with %d prompts and %d processes; want it delivered on %s's session %s",
			docs, found, len(prompts), len(c.r.rt.CallsOf("Spawn")), worker, build.Session)
	}
	turn("the docs' turn start", supervise.StreamTurnStart{Claim: worker})
	if state := m.View().State; state != supervise.StateWorking {
		t.Fatalf("the key's worker is %s while the docs' turn runs, want working", state)
	}

	// The required CI job fails at the build's reported commit, and Dispatch selects its fix.
	c.attempt("build").Current = false
	c.attempts = append(c.attempts, dispatch.WorkflowAttempt{ID: busyBuildFix, TaskKey: "build", TeamRun: c.slots["build"].TeamRun, Current: true,
		Definition: c.attempt("build").Definition})
	fix := c.slots["build"]
	fix.Attempt = busyBuildFix
	c.slots["build"] = fix
	failed := c.snapshot()
	failed.Plan.Tasks = []dispatch.WorkflowTask{c.attempt("docs").Definition, c.attempts[len(c.attempts)-1].Definition}
	failed.Tasks = []dispatch.WorkflowTaskSlot{withRole(c.slots["build"]), withRole(c.slots["docs"])}
	failed.PullRequests = []dispatch.WorkflowPull{{Repository: checksRepository, Number: busyPull, Head: checksHead, State: "open"}}
	failed.Checks = []dispatch.WorkflowCheckSet{{Repository: checksRepository, Head: checksHead, Current: true, Serial: 1,
		Checks: []dispatch.WorkflowCheck{{ID: "build", State: "no", Reason: "fail", CI: "failure", Cursor: 1}}}}
	if err := c.w.tellTaskCheckFailures(ctx, failed); err != nil {
		t.Fatal(err)
	}
	var recipients, bodies []string
	if err := c.st.Pool().QueryRow(ctx, `select array(select payload->>'role' from outbox where issue = $1 and kind = $2 order by id),
		array(select payload->>'body' from outbox where issue = $1 and kind = $2 order by id)`,
		custodyTestIssue, string(record.OutboxKindRoleMessage)).Scan(&recipients, &bodies); err != nil {
		t.Fatal(err)
	}
	want := "The CI job for check \"build\" failed for " + checksRepository + "#7 at " + checksHead + "."
	if len(bodies) != 1 || recipients[0] != string(worker) || !strings.HasPrefix(bodies[0], want) || m.View().State != supervise.StateWorking {
		t.Fatalf("while the docs' turn runs the outbox holds notices %q for %q (the worker is %s); want one notice beginning %q for the key's worker %s",
			bodies, recipients, m.View().State, want, worker)
	}

	held := func(when string) {
		t.Helper()
		c.launch("build")
		testwait.Returns(t, "the fix's pass to settle", m.Wait)
		if launch, found := c.find("build"); found {
			t.Fatalf("%s the build's fix reserved launch %+v on the key", when, launch)
		}
		if bound := c.client.bindings(busyBuildFix); len(bound) != 0 {
			t.Fatalf("%s Dispatch was asked to confirm the fix on %+v", when, bound)
		}
		if spawns, prompts := len(c.r.rt.CallsOf("Spawn")), len(conn.Prompts()); spawns != 1 || prompts != 2 {
			t.Fatalf("%s the key ran %d processes and holds %d prompts, want the one process with the build's and the docs' prompts alone", when, spawns, prompts)
		}
		if p := m.View().Claim.Pending; p == nil || p.TaskLaunch == nil || *p.TaskLaunch != docs.TaskLaunch {
			t.Fatalf("%s the key's worker holds %+v, want the docs' delivery", when, p)
		}
	}
	held("while the docs' turn runs before its report,")
	c.passed("docs", docs.Session)
	held("while the docs' turn runs after its report,")

	turn("the docs' turn end", supervise.StreamTurnEnd{Claim: worker},
		supervise.StreamPromptResult{Claim: worker, DeliveryID: docs.BindingID, AgentInvoked: true, Status: "completed"})
	c.launch("build")
	testwait.Returns(t, "the fix's delivery to settle", m.Wait)
	launched, found := c.find("build")
	prompts := conn.Prompts()
	if !found || launched.Claim != worker || launched.Session != build.Session || len(prompts) != 3 ||
		prompts[2].DeliveryID != launched.BindingID || len(c.r.rt.CallsOf("Spawn")) != 1 {
		t.Fatalf("after the docs' turn the fix launched %+v (found %t) with %d prompts and %d processes; want it delivered on %s's session %s",
			launched, found, len(prompts), len(c.r.rt.CallsOf("Spawn")), worker, build.Session)
	}
	if bound := c.client.bindings(busyBuildFix); len(bound) == 0 || bound[0].Session != build.Session {
		t.Fatalf("Dispatch confirmed the fix on %+v, want the key's session %s", bound, build.Session)
	}
}

func withRole(slot dispatch.WorkflowTaskSlot) dispatch.WorkflowTaskSlot {
	slot.Role = "implementer"
	return slot
}

// newBusyKeyRig holds two implementation tasks, build and docs, of custodyTestIssue, taken by this
// daemon with the one agent key "author".
func newBusyKeyRig(t *testing.T) *checksRig {
	t.Helper()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
	r.sup.deps.Specs = reuseModelSpecs{specs{models: []string{""}}}
	if _, err := st.OpenTreeLifecycle(ctx, r.project, custodyTestIssue, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	c := &checksRig{t: t, st: st, r: r, slots: make(map[string]dispatch.WorkflowTaskSlot)}
	var team string
	for _, task := range []struct{ key, attempt string }{{"build", busyBuildAttempt}, {"docs", busyDocsAttempt}} {
		take, err := st.ReserveTaskTake(ctx, custodyTestIssue, task.key, 5)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.RecordTaskTake(ctx, take, task.attempt); err != nil {
			t.Fatal(err)
		}
		team = take.TeamRun
		c.slots[task.key] = dispatch.WorkflowTaskSlot{ID: task.key, Key: task.key, TeamRun: team, Attempt: task.attempt,
			ReadinessRevision: 6, LaunchReady: true}
	}
	implementation := func(id, key string) dispatch.WorkflowAttempt {
		return dispatch.WorkflowAttempt{ID: id, TaskKey: key, TeamRun: team, Current: true,
			Definition: dispatch.WorkflowTask{ID: key, Role: "implementer", Type: "implementation", Agent: "author", Repository: checksRepository}}
	}
	c.attempts = []dispatch.WorkflowAttempt{implementation(busyBuildAttempt, "build"), implementation(busyDocsAttempt, "docs")}
	c.client = &checkLaunchConfirmations{team: team}
	c.w = &workflowRuntime{pool: st.Pool(), bootStore: st, records: record.NewStore(), log: quietLogger(), dispatch: c.client,
		dispatchProject: "LEGION", projectID: r.project, outbox: &outbox{supervisor: r.sup}}
	return c
}
