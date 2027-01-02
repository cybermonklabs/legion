package daemon

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// TestATaskOfAnotherRoleOfTheSameAgentStartsInASessionOfItsOwn gives one agent tasks of two roles on one model. A
// session keeps the prompt and the GitHub App of the role that it started with, so a task of another role starts a
// fresh one. A joiner task runs as an implementer, and an owner task of the architect runs as the architect.
func TestATaskOfAnotherRoleOfTheSameAgentStartsInASessionOfItsOwn(t *testing.T) {
	t.Parallel()
	implementing := roleSessionTask("previous", "implementer", "same-worker")
	for _, tc := range []struct {
		name        string
		agent       string
		role        claim.Role
		first, next dispatch.WorkflowTask
		stop, reuse bool
		want        claim.Role
	}{
		{name: "a reviewer task after the implementer's session that an end kept", agent: "same-worker", role: claim.RoleImplementer,
			first: implementing, next: roleSessionTask("check", "reviewer", "same-worker"), stop: true, want: claim.RoleReviewer},
		{name: "a reviewer task after the implementer's ready session", agent: "same-worker", role: claim.RoleImplementer,
			first: implementing, next: roleSessionTask("check", "reviewer", "same-worker"), want: claim.RoleReviewer},
		{name: "a joiner task in the implementer's ready session", agent: "same-worker", role: claim.RoleImplementer,
			first: implementing, next: roleSessionTask("join", "joiner", "same-worker"), reuse: true, want: claim.RoleImplementer},
		{name: "the architect's own acceptance task in its ready session", agent: string(claim.RoleArchitect), role: claim.RoleArchitect,
			first: roleSessionTask("design", "architect", "owner"), next: roleSessionTask("accept", "acceptance", "owner"), reuse: true, want: claim.RoleArchitect},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := newRoleSessionRig(t, tc.agent, tc.role, tc.first)
			held := g.m.Claim()
			if tc.stop {
				if err := g.m.Handle(g.ctx, supervise.RequestStop{Claim: g.worker, By: supervise.AskedByOperator, Asked: true}); err != nil {
					t.Fatalf("stop the ready worker on request: %v", err)
				}
				testwait.Returns(t, "the stop to settle", g.m.Wait)
			}
			mark, stops, prompts := movedTaskMark(g.r.rt), len(g.r.rt.CallsOf("Stop")), len(g.conn.Prompts())
			const attempt = "8c0d6e1e-4f0b-4b8a-9d11-5a1f4d0a7e21"
			team := g.take(tc.next.ID, attempt)
			g.pass(team, tc.next.ID, attempt, tc.next, nil, g.previous)
			starts, stopped, now := movedTaskStarts(g.r.rt, mark), len(g.r.rt.CallsOf("Stop"))-stops, g.m.Claim()
			if tc.reuse {
				if len(starts) != 0 || stopped != 0 || len(g.conn.Prompts()) != prompts+1 || now.Session != held.Session || now.Role != tc.want {
					t.Fatalf("the %s task %s started %s and stopped %d processes, and the session %q got %d prompts; want the ready session %q of role %s to take it, with nothing started or stopped",
						tc.next.Role, tc.next.ID, roleSessionStarts(starts), stopped, now.Session, len(g.conn.Prompts())-prompts, held.Session, tc.want)
				}
				return
			}
			wantStops := 1
			if tc.stop {
				wantStops = 0
			}
			if len(starts) != 1 || starts[0].Method != "Spawn" || starts[0].Spec.Role != tc.want || starts[0].Spec.ResumeSessionID != "" ||
				starts[0].Spec.ResumeSessionFile != "" || starts[0].Spec.ResumeSession != "" || stopped != wantStops || len(g.conn.Prompts()) != prompts {
				t.Fatalf("the %s task after the session %q of role %s started %s, stopped %d processes and gave that session %d prompts; want one fresh Spawn as role %s, %d stops and no prompt",
					tc.next.Role, held.Session, held.Role, roleSessionStarts(starts), stopped, len(g.conn.Prompts())-prompts, tc.want, wantStops)
			}
			if now.Role != tc.want || now.Abandoned.Session != held.Session {
				t.Fatalf("after the fresh start the claim runs as role %s and abandoned session %q, want role %s and session %q abandoned",
					now.Role, now.Abandoned.Session, tc.want, held.Session)
			}
		})
	}
}

// TestAnAgentOfTwoRolesStartsAFreshSessionAtEachChangeOfRole runs an implementer task, a reviewer task and an
// implementer task again on one agent. Each change of role starts one fresh session, and no later pass replaces it.
func TestAnAgentOfTwoRolesStartsAFreshSessionAtEachChangeOfRole(t *testing.T) {
	t.Parallel()
	g := newRoleSessionRig(t, "same-worker", claim.RoleImplementer, roleSessionTask("previous", "implementer", "same-worker"))
	others := []dispatch.WorkflowAttempt{g.previous}
	for i, step := range []struct {
		attempt string
		task    dispatch.WorkflowTask
	}{
		{"0e3b9a52-1f43-4c55-8a0e-7c2d9b6f1a01", roleSessionTask("check", "reviewer", "same-worker")},
		{"0e3b9a52-1f43-4c55-8a0e-7c2d9b6f1a02", roleSessionTask("rebuild", "implementer", "same-worker")},
	} {
		held := g.m.Claim()
		mark := movedTaskMark(g.r.rt)
		team := g.take(step.task.ID, step.attempt)
		g.pass(team, step.task.ID, step.attempt, step.task, nil, others...)
		starts, now := movedTaskStarts(g.r.rt, mark), g.m.Claim()
		want := claim.Role(step.task.Role)
		if len(starts) != 1 || starts[0].Method != "Spawn" || starts[0].Spec.Role != want || starts[0].Spec.ResumeSessionFile != "" ||
			starts[0].Spec.ResumeSessionID != "" || now.Role != want || now.Abandoned.Session != held.Session {
			t.Fatalf("step %d, the %s task after the session %q of role %s, started %s and left the claim as role %s with session %q abandoned; want one fresh Spawn as role %s, the claim of that role, and the earlier session abandoned",
				i+1, want, held.Session, held.Role, roleSessionStarts(starts), now.Role, now.Abandoned.Session, want)
		}
		fresh := now.Generation
		for _, ev := range []supervise.Event{
			supervise.RequestRegister{Claim: g.worker, Generation: fresh, Session: fmt.Sprintf("ses-step-%d", i+1),
				SessionFile: fmt.Sprintf("/sessions/step-%d.jsonl", i+1), PluginContract: api.DaemonAPIVersion()},
			supervise.RequestReady{Claim: g.worker, Generation: fresh, Session: fmt.Sprintf("ses-step-%d", i+1)},
		} {
			if err := g.m.Handle(g.ctx, ev); err != nil {
				t.Fatalf("step %d, handle %T at generation %d: %v", i+1, ev, fresh, err)
			}
		}
		launch, found, err := g.st.LatestTaskLaunch(g.ctx, custodyTestIssue, step.task.ID, step.attempt)
		if err != nil || !found {
			t.Fatalf("the launch of step %d: found %t, %v", i+1, found, err)
		}
		launches := []dispatch.WorkflowLaunch{{Number: launch.Launch, Agent: "same-worker", Placement: &g.place}}
		again := movedTaskMark(g.r.rt)
		g.pass(team, step.task.ID, step.attempt, step.task, launches, others...)
		if repeated := movedTaskStarts(g.r.rt, again); len(repeated) != 0 {
			t.Fatalf("step %d, the next pass of the same task started %s, want none: its fresh session runs as its role", i+1, roleSessionStarts(repeated))
		}
		pending := g.m.Claim().Pending
		if pending == nil || pending.TaskLaunch == nil || *pending.TaskLaunch != launch.TaskLaunch {
			t.Fatalf("step %d, the fresh session holds %+v, want the task's launch %+v", i+1, pending, launch.TaskLaunch)
		}
		session := g.m.Claim().Session
		for _, ev := range []supervise.Event{
			supervise.StreamTurnStart{Claim: g.worker, DeliveryID: pending.ID},
			supervise.StreamTurnEnd{Claim: g.worker},
			supervise.StreamPromptResult{Claim: g.worker, DeliveryID: pending.ID, AgentInvoked: true},
		} {
			if err := g.m.Handle(g.ctx, ev); err != nil {
				t.Fatalf("step %d, handle %T: %v", i+1, ev, err)
			}
		}
		testwait.Returns(t, "the turn to end", g.m.Wait)
		others = append(others, dispatch.WorkflowAttempt{ID: step.attempt, TaskKey: step.task.ID, TeamRun: team, Current: true, Definition: step.task,
			Launches: []dispatch.WorkflowLaunch{{Number: launch.Launch, Session: session, Agent: "same-worker", Placement: &g.place}},
			Report: &report.Receipt{ID: "report-" + step.task.ID, Issue: custodyTestIssue, Run: step.attempt, Launch: launch.Launch,
				Session: session, Status: report.Accepted}})
	}
}

// TestATaskOfAnotherRoleWaitsForATurnWhoseStartIsStillInTheInbox posts the start of a turn to the ready implementer.
// The launch of a review that reads the worker before its machine has decided that event must not stop it.
func TestATaskOfAnotherRoleWaitsForATurnWhoseStartIsStillInTheInbox(t *testing.T) {
	t.Parallel()
	const attempt = "0e3b9a52-1f43-4c55-8a0e-7c2d9b6f1a03"
	g := newRoleSessionRig(t, "same-worker", claim.RoleImplementer, roleSessionTask("previous", "implementer", "same-worker"))
	review := roleSessionTask("check", "reviewer", "same-worker")
	team := g.take(review.ID, attempt)
	release := g.holdsTheStartOfATurn()
	mark, stops := movedTaskMark(g.r.rt), len(g.r.rt.CallsOf("Stop"))
	untouched := func(when string, want supervise.ClaimState) {
		t.Helper()
		g.pass(team, review.ID, attempt, review, nil, g.previous)
		if starts, stopped := movedTaskStarts(g.r.rt, mark), len(g.r.rt.CallsOf("Stop"))-stops; len(starts) != 0 || stopped != 0 || g.m.Claim().State != want {
			t.Fatalf("%s the launch of the review started %s, stopped the implementer %d times and left it %s; want no start, no stop and %s",
				when, roleSessionStarts(starts), stopped, g.m.Claim().State, want)
		}
	}
	untouched("while the start of the turn waits in the inbox,", supervise.StateReady)
	release()
	moveTurnDecided(t, g.r.sup, g.worker)
	untouched("during the turn,", supervise.StateWorking)
	if !g.r.sup.post(g.worker, supervise.StreamTurnEnd{Claim: g.worker}) {
		t.Fatal("the supervisor took no end of the turn")
	}
	moveTurnDecided(t, g.r.sup, g.worker)
	g.pass(team, review.ID, attempt, review, nil, g.previous)
	if starts := movedTaskStarts(g.r.rt, mark); len(starts) != 1 || starts[0].Method != "Spawn" || starts[0].Spec.Role != claim.RoleReviewer {
		t.Fatalf("after the turn the launch of the review started %s, want one fresh Spawn as role %s", roleSessionStarts(starts), claim.RoleReviewer)
	}
}

// TestATaskOfAnotherRoleIsReadAgainAfterATurnThatNoTaskStarted begins a turn of the implementer after the review's launch
// was confirmed. No launch started that turn, so the pass that meets it asks the worker's machine to report its end, and
// that report alone brings the next read.
func TestATaskOfAnotherRoleIsReadAgainAfterATurnThatNoTaskStarted(t *testing.T) {
	t.Parallel()
	const attempt = "3c5d1f60-7a2e-4b0c-9a7d-51e0b6c2d804"
	g := newRoleSessionRig(t, "same-worker", claim.RoleImplementer, roleSessionTask("previous", "implementer", "same-worker"))
	review := roleSessionTask("check", "reviewer", "same-worker")
	team := g.take(review.ID, attempt)
	if _, err := g.st.Pool().Exec(g.ctx, "update issues set last_dispatch_seq = $2 where key = $1", custodyTestIssue, pacedLaunchRevision); err != nil {
		t.Fatal(err)
	}
	snapshot := &dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true, Status: "in_progress", Labeled: true, Revision: pacedLaunchRevision,
		Attempts: []dispatch.WorkflowAttempt{{ID: attempt, TaskKey: review.ID, TeamRun: team, Definition: review, Current: true}, g.previous},
		Tasks: []dispatch.WorkflowTaskSlot{{ID: review.ID, Key: review.ID, Role: review.Role, TeamRun: team, Attempt: attempt,
			LaunchReady: true, ReadinessRevision: pacedLaunchRevision}}}
	p := runPacedLaunchRig(t, g.st, snapshot, review.ID, func(ctx context.Context, p *pacedLaunchRig, read dispatch.WorkflowSnapshot) error {
		return p.w.launchSelectedTask(ctx, read, read.Tasks[0])
	})
	p.w.outbox.supervisor, p.w.life = g.r.sup, g.ctx
	g.r.sup.OnDurableState(p.w.claimDurableState)
	release := g.holdsTheStartOfATurn()
	p.dispatch.change(func() {
		p.dispatch.refuse = func(report.Binding) error {
			release()
			return nil
		}
	})
	mark, stops := movedTaskMark(g.r.rt), len(g.r.rt.CallsOf("Stop"))
	untouched := func(when string) {
		t.Helper()
		if starts, stopped := movedTaskStarts(g.r.rt, mark), len(g.r.rt.CallsOf("Stop"))-stops; len(starts) != 0 || stopped != 0 || g.m.Claim().State != supervise.StateWorking {
			t.Fatalf("%s the launch of the review started %s, stopped the implementer %d times and left it %s; want no start, no stop and %s",
				when, roleSessionStarts(starts), stopped, g.m.Claim().State, supervise.StateWorking)
		}
	}
	p.deliverSettled()
	if asked := p.dispatch.asked(); asked != 1 {
		t.Fatalf("premise: the first pass asked Dispatch for %d confirmations, want one before it met the turn", asked)
	}
	untouched("as the turn began,")
	if p.w.taskIssues.owesRetry() {
		t.Fatal("the task waits for the end of the turn and owes a paced read as well")
	}
	g.r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
	if !g.r.sup.post(g.worker, supervise.StreamTurnEnd{Claim: g.worker}) {
		t.Fatal("the supervisor took no end of the turn")
	}
	testwait.Receive(t, "the end of the turn to bring the next read", p.applied)
	if starts := movedTaskStarts(g.r.rt, mark); len(starts) != 1 || starts[0].Method != "Spawn" || starts[0].Spec.Role != claim.RoleReviewer {
		t.Fatalf("at the read after the turn the launch of the review started %s, want one fresh Spawn as role %s", roleSessionStarts(starts), claim.RoleReviewer)
	}
}

func TestATaskOfAnotherRoleOnAWorkerWithNoSessionStartsInItsOwnRole(t *testing.T) {
	t.Parallel()
	const agent = "same-worker"
	for _, held := range []claim.Role{claim.RolePlanner, claim.RoleImplementer} {
		t.Run("the worker's last task ran as "+string(held), func(t *testing.T) {
			t.Parallel()
			task := dispatch.WorkflowTask{ID: "build", Role: string(claim.RolePlanner), Agent: agent, Repository: pacedLaunchRepo, PullRequest: pacedLaunchPull}
			p := newPacedLaunchRig(t, task, func(s *dispatch.WorkflowSnapshot) { s.PullRequests = openPullAt(pacedLaunchHead) })
			worker := mustClaimToken(t, custodyTestIssue, claim.Role(agent))
			stored := supervise.Claim{Token: worker, Project: p.project, Tree: custodyTestIssue, Issue: custodyTestIssue, Role: held,
				State: supervise.StateQueued, Generation: 1}
			if _, err := p.st.PutClaim(p.ctx, stored); err != nil {
				t.Fatal(err)
			}
			if _, err := p.sup.restore(p.ctx, []supervise.Claim{stored}); err != nil {
				t.Fatal(err)
			}
			if err := p.deliver(); err != nil {
				t.Fatalf("the launch pass: %v", err)
			}
			spawns := p.rt.CallsOf("Spawn")
			if len(spawns) != 1 || spawns[0].Spec.Claim != worker {
				t.Fatalf("the pass spawned %d processes (%+v), want one of %s", len(spawns), spawns, worker)
			}
			if got := spawns[0].Spec.Role; got != claim.RolePlanner {
				t.Fatalf("the task of role %s started as role %s, with that role's prompt and GitHub App; want %s", claim.RolePlanner, got, claim.RolePlanner)
			}
		})
	}
}

const roleSessionRepo = "acme/widgets"

func roleSessionTask(id, role, agent string) dispatch.WorkflowTask {
	return dispatch.WorkflowTask{ID: id, Role: role, Agent: agent, Model: "test-provider/model", Repository: roleSessionRepo}
}

func roleSessionStarts(starts []fake.Call) string {
	described := make([]string, 0, len(starts))
	for _, call := range starts {
		described = append(described, fmt.Sprintf("%s as role %s at generation %d resuming session %q (file %q)",
			call.Method, call.Spec.Role, call.Spec.Generation, cmp.Or(call.Spec.ResumeSessionID, call.Spec.ResumeSession), call.Spec.ResumeSessionFile))
	}
	return fmt.Sprintf("%v", described)
}

type roleSessionRig struct {
	t        *testing.T
	ctx      context.Context
	st       *store.Store
	r        *issueRig
	m        *supervise.Machine
	worker   claim.Token
	conn     *fake.Conn
	place    report.Placement
	previous dispatch.WorkflowAttempt
	w        *workflowRuntime
}

func newRoleSessionRig(t *testing.T, agent string, role claim.Role, first dispatch.WorkflowTask) *roleSessionRig {
	t.Helper()
	ctx := t.Context()
	g := &roleSessionRig{t: t, ctx: ctx, st: taskCustodyTestStore(t), r: newIssueRig(t),
		place: report.Placement{Workspace: "issue", PlaceKey: custodyTestIssue, Repository: roleSessionRepo}}
	g.r.sup.store, g.r.sup.deps.Store = g.st, g.st
	g.r.sup.deps.TaskClaim, g.r.sup.deps.TaskProcessHeld = g.st.HasTaskClaim, g.st.TaskProcessHeld
	g.r.sup.deps.Specs = reuseModelSpecs{specs{models: []string{first.Model}}}
	_, err := g.st.OpenTreeLifecycle(ctx, g.r.project, custodyTestIssue, treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	if g.worker, err = claim.AgentToken(g.r.project, custodyTestIssue, claim.Agent(taskSlotName(agent))); err != nil {
		t.Fatal(err)
	}
	if g.m, _, err = createPinnedForTest(t, g.r.sup, ctx, supervise.Claim{Token: g.worker, Project: g.r.project, Issue: custodyTestIssue,
		Tree: custodyTestIssue, Role: role, State: supervise.StateQueued}); err != nil {
		t.Fatal(err)
	}
	g.conn = fake.NewConn()
	g.r.conns.Register(g.worker, g.conn)
	if err := g.m.Handle(withTaskLaunch(ctx, taskLaunchSpec{Definition: first, Placement: g.place}), supervise.RequestSpawn{Claim: g.worker}); err != nil {
		t.Fatal(err)
	}
	g.r.sayReady(g.worker, g.m)
	held := g.m.Claim()
	if err := g.m.Handle(ctx, supervise.StreamAnswered{Claim: g.worker, Generation: held.Generation, Model: first.Model}); err != nil {
		t.Fatal(err)
	}
	if held.State != supervise.StateReady || held.Session == "" || held.SessionRun.Role != role {
		t.Fatalf("the first worker is %s with session %q, its session running as role %q; want it ready, in a session of role %s", held.State, held.Session, held.SessionRun.Role, role)
	}
	g.previous = recordReadyTaskLaunch(t, g.st, held, first, &g.place)
	g.r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
	g.w = &workflowRuntime{pool: g.st.Pool(), bootStore: g.st, dispatch: &roleTaskConfirmation{placement: g.place}, dispatchProject: "LEGION",
		projectID: g.r.project, outbox: &outbox{supervisor: g.r.sup}}
	return g
}

func (g *roleSessionRig) take(task, attempt string) string {
	g.t.Helper()
	take, err := g.st.ReserveTaskTake(g.ctx, custodyTestIssue, task, 5)
	if err != nil {
		g.t.Fatal(err)
	}
	if err := g.st.RecordTaskTake(g.ctx, take, attempt); err != nil {
		g.t.Fatal(err)
	}
	return take.TeamRun
}

func (g *roleSessionRig) pass(team, task, attempt string, definition dispatch.WorkflowTask, launches []dispatch.WorkflowLaunch, others ...dispatch.WorkflowAttempt) {
	g.t.Helper()
	current := dispatch.WorkflowAttempt{ID: attempt, TaskKey: task, TeamRun: team, Definition: definition, Current: true, Launches: launches}
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true, Attempts: append([]dispatch.WorkflowAttempt{current}, others...)}
	slot := dispatch.WorkflowTaskSlot{ID: task, Key: task, TeamRun: team, Attempt: attempt, ReadinessRevision: 6, LaunchReady: true}
	g.r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
	if err := g.w.launchSelectedTask(g.ctx, snapshot, slot); err != nil {
		g.t.Fatalf("the launch pass of %s: %v", task, err)
	}
	testwait.Returns(g.t, "the launch to settle", g.m.Wait)
}

// holdsTheStartOfATurn posts the start of a turn to the worker and holds it before its machine decides it.
func (g *roleSessionRig) holdsTheStartOfATurn() (release func()) {
	g.t.Helper()
	reached, letGo := make(chan struct{}), make(chan struct{})
	release = sync.OnceFunc(func() { close(letGo) })
	g.t.Cleanup(release)
	g.r.sup.beforeDecision = func(token claim.Token, ev supervise.Event) {
		if _, starts := ev.(supervise.StreamTurnStart); starts && token == g.worker {
			close(reached)
			<-letGo
		}
	}
	if !g.r.sup.post(g.worker, supervise.StreamTurnStart{Claim: g.worker}) {
		g.t.Fatal("setup: the supervisor took no event for the worker")
	}
	testwait.Receive(g.t, "the start of the turn to reach the worker's machine", reached)
	return release
}

type roleTaskConfirmation struct {
	dispatch.Client
	dispatch.TaskWorkflowClient
	placement report.Placement
}

func (c *roleTaskConfirmation) ConfirmTaskLaunch(_ context.Context, issue, _ string, _ uint64, binding report.Binding) (report.Confirmation, error) {
	if issue != custodyTestIssue || binding.BindingID == "" || binding.TeamRun == "" {
		return report.Confirmation{}, &dispatch.Error{Status: http.StatusConflict}
	}
	return report.Confirmation{Placement: &c.placement}, nil
}
