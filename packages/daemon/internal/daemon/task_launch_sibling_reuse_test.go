package daemon

import (
	"cmp"
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// A worker the supervisor started before any task reached its claim is ready in its issue's
// workspace and repository with the task's model. Its first task goes to that session, and the
// session is not replaced.
func TestTaskLaunchKeepsAReadySiblingThatNoTaskPlaced(t *testing.T) {
	t.Parallel()
	const model, repo, agent, task = "old-provider/old-model", "acme/widgets", "same-worker", "build"
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
	r.sup.deps.Specs = reuseModelSpecs{specs{models: []string{model}}}
	var lostMu sync.Mutex
	var lost []string
	r.sup.deps.SessionLost = func(_ supervise.Claim, _ supervise.SessionLoss, detail string) {
		lostMu.Lock()
		defer lostMu.Unlock()
		lost = append(lost, detail)
	}
	life, err := st.OpenTreeLifecycle(ctx, r.project, custodyTestIssue, treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	worker, err := claim.AgentToken(r.project, custodyTestIssue, agent)
	if err != nil {
		t.Fatal(err)
	}
	sibling, _, err := createPinnedForTest(t, r.sup, ctx, supervise.Claim{Token: worker, Project: r.project,
		Issue: custodyTestIssue, Tree: custodyTestIssue, TreeEpoch: life.Epoch, Role: claim.RoleImplementer,
		State: supervise.StateQueued})
	if err != nil {
		t.Fatal(err)
	}
	conn := fake.NewConn()
	r.conns.Register(worker, conn)
	place := report.Placement{Workspace: "issue", PlaceKey: custodyTestIssue, Repository: repo}
	definition := dispatch.WorkflowTask{ID: task, Role: "implementer", Type: "implementation", Agent: agent, Model: model, Repository: repo}
	// The supervisor's own start, while the claim holds no task launch; the context only names the
	// model and repository the rig's spawn spec reads.
	if err := sibling.Handle(withTaskLaunch(ctx, taskLaunchSpec{Definition: definition, Placement: place}), supervise.RequestSpawn{Claim: worker}); err != nil {
		t.Fatal(err)
	}
	r.sayReady(worker, sibling)
	if err := sibling.Handle(ctx, supervise.StreamAnswered{Claim: worker, Generation: sibling.Claim().Generation, Model: model}); err != nil {
		t.Fatal(err)
	}
	before := sibling.Claim()
	if before.State != supervise.StateReady || before.Session == "" || before.Locator == nil || before.Pending != nil ||
		before.WorkingRepository == nil || before.WorkingRepository.String() != repo {
		t.Fatalf("the sibling must be ready, registered and free in %s: %+v", repo, before)
	}
	if held, err := st.TaskClaimLaunches(ctx, worker); err != nil || len(held) != 0 {
		t.Fatalf("the sibling must hold no task launch before its first task: %+v, %v", held, err)
	}

	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, task, 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	attempt := dispatch.WorkflowAttempt{ID: custodyTestAttempt, TaskKey: task, TeamRun: take.TeamRun, Definition: definition, Current: true}
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true, Attempts: []dispatch.WorkflowAttempt{attempt}}
	slot := dispatch.WorkflowTaskSlot{ID: task, Key: task, TeamRun: take.TeamRun, Attempt: custodyTestAttempt, ReadinessRevision: 6, LaunchReady: true}
	client := &holdReuseConfirmation{team: take.TeamRun, placement: place, entered: make(chan report.Binding, 1), proceed: make(chan struct{})}
	close(client.proceed)
	// A replacement, were one judged, finds the old process gone and runs to its new start.
	r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: r.project, outbox: &outbox{supervisor: r.sup}}
	if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
		t.Fatal(err)
	}
	testwait.Returns(t, "the sibling's task delivery to settle", sibling.Wait)

	var binding report.Binding
	select {
	case binding = <-client.entered:
	default:
		t.Fatal("the task launch never asked Dispatch to confirm it")
	}
	lostMu.Lock()
	replaced := slices.Clone(lost)
	lostMu.Unlock()
	after := sibling.Claim()
	launches, err := st.TaskClaimLaunches(ctx, worker)
	if err != nil {
		t.Fatal(err)
	}
	prompts := conn.Prompts()
	if binding.Session != before.Session {
		t.Errorf("Dispatch confirmed the launch with session %q, want the ready sibling's session %q", binding.Session, before.Session)
	}
	if len(replaced) != 0 {
		t.Errorf("the ready sibling's session was replaced %d times, want 0: %q", len(replaced), replaced)
	}
	if stops, probes, spawns := len(r.rt.CallsOf("Stop")), len(r.rt.CallsOf("Probe")), len(r.rt.CallsOf("Spawn")); stops != 0 || probes != 0 || spawns != 1 {
		t.Errorf("the runtime saw %d stops, %d probes and %d starts; want 0, 0 and the sibling's own 1", stops, probes, spawns)
	}
	if after.Session != before.Session || after.SessionFile != before.SessionFile || after.Generation != before.Generation ||
		after.Locator == nil || after.Locator.Incarnation != before.Locator.Incarnation || after.Abandoned.Session != "" {
		t.Errorf("the ready sibling's session changed: before %+v, after %+v", before, after)
	}
	if len(launches) != 1 || launches[0].BindingID != binding.BindingID || launches[0].Session != before.Session ||
		launches[0].ProcessGeneration != before.Generation {
		t.Errorf("the sibling holds launches %+v, want only the confirmed launch %s on session %q at generation %d",
			launches, binding.BindingID, before.Session, before.Generation)
	}
	if len(prompts) != 1 || prompts[0].DeliveryID != binding.BindingID {
		t.Errorf("the ready sibling received %d prompts, want the one task launch %s", len(prompts), binding.BindingID)
	}
}

func TestANeverPlacedSessionMatchesOnlyItsIssueWorkspace(t *testing.T) {
	t.Parallel()
	const issue, session = "LEGION-72", "ses-legacy-implementer"
	repository, err := ghrepo.Parse("test repository", "example-org/source")
	if err != nil {
		t.Fatal(err)
	}
	identity := claim.TaskLaunch{Issue: issue, Task: "build", Attempt: "current-attempt", Launch: 1}
	launch := store.SavedTaskLaunch{TaskLaunch: identity}
	issuePlace := &report.Placement{Workspace: "issue", PlaceKey: issue, Repository: repository.String()}
	worktree := "worktree"
	for _, tc := range []struct {
		name  string
		tree  string
		edit  func(*supervise.Claim, *dispatch.WorkflowSnapshot, *dispatch.WorkflowAttempt)
		match bool
	}{
		{name: "a session no launch placed matches its issue workspace", match: true},
		{name: "this launch's own binding of the session matches", match: true,
			edit: func(_ *supervise.Claim, s *dispatch.WorkflowSnapshot, a *dispatch.WorkflowAttempt) {
				a.Launches = []dispatch.WorkflowLaunch{{Number: identity.Launch, Session: session, Placement: issuePlace}}
				s.Attempts = []dispatch.WorkflowAttempt{*a}
			}},
		{name: "this launch placed by the import on its issue's branch matches", match: true,
			edit: func(_ *supervise.Claim, s *dispatch.WorkflowSnapshot, a *dispatch.WorkflowAttempt) {
				a.Launches = []dispatch.WorkflowLaunch{{Number: identity.Launch, Session: session, Placement: &report.Placement{
					Workspace: "issue", PlaceKey: claim.IssueBranch(issue), Repository: repository.String()}}}
				s.Attempts = []dispatch.WorkflowAttempt{*a}
			}},
		{name: "this launch placed by the import under its task's key matches", match: true,
			edit: func(_ *supervise.Claim, s *dispatch.WorkflowSnapshot, a *dispatch.WorkflowAttempt) {
				a.Launches = []dispatch.WorkflowLaunch{{Number: identity.Launch, Session: session, Placement: &report.Placement{
					Workspace: "issue", PlaceKey: identity.Task, Repository: repository.String()}}}
				s.Attempts = []dispatch.WorkflowAttempt{*a}
			}},
		{name: "this launch placed on another issue's branch does not match",
			edit: func(_ *supervise.Claim, s *dispatch.WorkflowSnapshot, a *dispatch.WorkflowAttempt) {
				a.Launches = []dispatch.WorkflowLaunch{{Number: identity.Launch, Session: session, Placement: &report.Placement{
					Workspace: "issue", PlaceKey: claim.IssueBranch("LEGION-71"), Repository: repository.String()}}}
				s.Attempts = []dispatch.WorkflowAttempt{*a}
			}},
		{name: "a task bound to another workspace does not match",
			edit: func(_ *supervise.Claim, _ *dispatch.WorkflowSnapshot, a *dispatch.WorkflowAttempt) {
				a.Definition.Workspace = &worktree
			}},
		{name: "a session Dispatch placed on another launch does not match",
			edit: func(_ *supervise.Claim, s *dispatch.WorkflowSnapshot, _ *dispatch.WorkflowAttempt) {
				s.Attempts = []dispatch.WorkflowAttempt{{ID: "previous-attempt", TaskKey: "previous", Launches: []dispatch.WorkflowLaunch{{
					Number: 1, Session: session, Placement: &report.Placement{Workspace: worktree, PlaceKey: issue + "/previous", Repository: repository.String()},
				}}}}
			}},
		{name: "a session of a child in its root's tree matches", tree: "LEGION-71", match: true,
			edit: func(c *supervise.Claim, _ *dispatch.WorkflowSnapshot, _ *dispatch.WorkflowAttempt) {
				c.Tree = "LEGION-71"
			}},
		{name: "a claim in another issue's tree does not match",
			edit: func(c *supervise.Claim, _ *dispatch.WorkflowSnapshot, _ *dispatch.WorkflowAttempt) {
				c.Tree = "LEGION-71"
			}},
		{name: "a session with no recorded repository does not match",
			edit: func(c *supervise.Claim, _ *dispatch.WorkflowSnapshot, _ *dispatch.WorkflowAttempt) {
				c.WorkingRepository = nil
			}},
		{name: "a claim with no session does not match",
			edit: func(c *supervise.Claim, _ *dispatch.WorkflowSnapshot, _ *dispatch.WorkflowAttempt) { c.Session = "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			recorded := repository
			state := supervise.Claim{Issue: issue, Tree: issue, Role: claim.RoleImplementer, Session: session, Generation: 1,
				WorkingRepository: &recorded}
			snapshot := dispatch.WorkflowSnapshot{Issue: issue}
			attempt := dispatch.WorkflowAttempt{ID: identity.Attempt, TaskKey: identity.Task}
			if tc.edit != nil {
				tc.edit(&state, &snapshot, &attempt)
			}
			if got := taskSessionPlacementMatches(snapshot, cmp.Or(tc.tree, issue), state, nil, launch, attempt, repository.String()); got != tc.match {
				t.Fatalf("placement match = %t, want %t", got, tc.match)
			}
		})
	}
}
