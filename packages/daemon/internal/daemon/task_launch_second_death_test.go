package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/prompts"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

const (
	secondDeathTask = "build"
	secondDeathRepo = "acme/widgets"
	secondDeathHead = "afc27ea4919b09d87d4eded8c9fd40ff2636f666"
	secondDeathPull = 41
)

func TestANativeTaskRelaunchesAfterItsStandaloneRecoveryProcessDies(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	clock := &heldClock{}
	r.rt.Now = clock.Now
	r.sup.store, r.sup.deps.Store = st, st
	r.sup.deps.Clock, r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = clock, st.HasTaskClaim, st.TaskProcessHeld
	faultedSpecs := &secondDeathSpecs{Specs: specs{project: r.project, stateDir: t.TempDir(), prompts: composer}}
	r.sup.deps.Specs = faultedSpecs

	workspace := "worktree"
	placement := report.Placement{Workspace: workspace, PlaceKey: custodyTestIssue + "/" + secondDeathTask,
		Repository: secondDeathRepo, PullRequest: secondDeathPull, Revision: secondDeathHead}
	client := &secondDeathDispatch{store: st, placement: placement, confirmed: make(map[uint64]report.Binding)}
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: r.project,
		outbox: &outbox{supervisor: r.sup}}
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true,
		PullRequests: []dispatch.WorkflowPull{{Repository: secondDeathRepo, Number: secondDeathPull, Head: secondDeathHead}}}
	slot := dispatch.WorkflowTaskSlot{Key: secondDeathTask, Ready: true, ReadinessRevision: 5}
	reconcile := func(stage string) {
		t.Helper()
		if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
			t.Fatalf("%s: %v", stage, err)
		}
	}
	latest := func() store.SavedTaskLaunch {
		t.Helper()
		l, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, secondDeathTask, custodyTestAttempt)
		if err != nil || !found {
			t.Fatalf("read the task's latest launch: found=%t err=%v", found, err)
		}
		return l
	}
	starts := func() int {
		return len(r.rt.CallsOf("Spawn")) + len(r.rt.CallsOf("Resume"))
	}

	reconcile("take the selected task")
	team, err := st.TaskTeamRun(ctx, custodyTestIssue)
	if err != nil || team == "" || team != client.team {
		t.Fatalf("selected task team = %q, Dispatch team = %q, err = %v", team, client.team, err)
	}
	snapshot.Attempts = []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: secondDeathTask, TeamRun: team, Current: true,
		Definition: dispatch.WorkflowTask{ID: secondDeathTask, Role: "implementer", Workspace: &workspace,
			Repository: secondDeathRepo, PullRequest: secondDeathPull}}}
	slot = dispatch.WorkflowTaskSlot{Key: secondDeathTask, TeamRun: team, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}

	reconcile("start the first confirmed process")
	first := latest()
	if first.Launch != 1 || first.ProcessGeneration == 0 || first.ProcessLocator == nil || starts() != 1 {
		t.Fatalf("first launch=%+v starts=%d, want one bound process", first, starts())
	}
	m, unpin, found, err := r.sup.MachineOf(ctx, first.Claim)
	if err != nil || !found {
		t.Fatalf("load the first launch's machine: found=%t err=%v", found, err)
	}
	defer unpin()
	persisted := func() supervise.Claim {
		t.Helper()
		c, found, err := st.ReadClaim(ctx, first.Claim)
		if err != nil || !found {
			t.Fatalf("read the durable claim: found=%t err=%v", found, err)
		}
		return c
	}
	handle := func(event supervise.Event) {
		t.Helper()
		if err := m.Handle(ctx, event); err != nil {
			t.Fatalf("handle %T: %v", event, err)
		}
	}
	observe := func(loc runtime.Locator, at time.Time) {
		t.Helper()
		handle(supervise.RuntimeObservation{Observation: runtime.Observation{Locator: loc, Kind: runtime.Gone, At: at}})
	}
	requireEnded := func(l store.SavedTaskLaunch) supervise.Claim {
		t.Helper()
		c := persisted()
		if c.State != supervise.StateQueued || c.ProcessEndedAt().IsZero() ||
			c.ProcessEnded.Generation != l.ProcessGeneration || c.ProcessEnded.Incarnation != l.ProcessLocator.Incarnation {
			t.Fatalf("launch %d death: state=%s generation=%d end=%+v, want queued with observed end of generation %d incarnation %s",
				l.Launch, c.State, c.Generation, c.ProcessEnded, l.ProcessGeneration, l.ProcessLocator.Incarnation)
		}
		return c
	}
	r.conns.Register(first.Claim, fake.NewConn())
	r.sayReady(first.Claim, m)
	snapshot.Attempts[0].Launches = []dispatch.WorkflowLaunch{{Number: 1, Placement: &placement}}
	reconcile("bind and deliver the first process's ordinary native task")
	m.Wait()
	active := persisted().Pending
	if active == nil || active.TaskLaunch == nil || *active.TaskLaunch != first.TaskLaunch || active.ID != first.BindingID || active.Relaunch() {
		t.Fatalf("first process pending=%+v, want its bound native task", active)
	}
	handle(supervise.StreamTurnStart{Claim: first.Claim, DeliveryID: active.ID})
	if c := persisted(); c.State != supervise.StateWorking || c.Pending == nil || c.Pending.ID != active.ID {
		t.Fatalf("first process state=%s pending=%+v, want the ordinary task in its turn", c.State, c.Pending)
	}
	reconcile("preserve the live ordinary task")
	if l := latest(); l.Launch != 1 || l.EndedAt != nil || starts() != 1 || len(client.retired) != 0 {
		t.Fatalf("the live ordinary task's custody changed: launch=%d ended=%v started=%d retired=%v", l.Launch, l.EndedAt, starts(), client.retired)
	}

	clock.advance(time.Second)
	r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
	observe(*first.ProcessLocator, clock.Now())
	requireEnded(first)
	reconcile("retire the first process and start launch two")
	second := latest()
	if second.Launch != 2 || second.Claim != first.Claim || second.ProcessGeneration != first.ProcessGeneration+1 ||
		second.ProcessLocator == nil || second.ProcessLocator.Incarnation == first.ProcessLocator.Incarnation || starts() != 2 ||
		!slices.Equal(client.retired, []uint64{1}) {
		t.Fatalf("first replacement=%+v starts=%d retired=%v, want launch two bound to a new incarnation", second, starts(), client.retired)
	}
	r.conns.Register(second.Claim, fake.NewConn())
	r.sayReady(second.Claim, m)
	m.Wait()
	notice := persisted().Pending
	if notice == nil || !notice.Relaunch() || notice.TaskLaunch != nil {
		t.Fatalf("second process pending=%+v, want a standalone recovery notice", notice)
	}
	ready := persisted()
	if ready.Session == "" || ready.State != supervise.StateReady || ready.Generation != second.ProcessGeneration {
		t.Fatalf("replacement is not registered and ready: session=%q state=%s generation=%d",
			ready.Session, ready.State, ready.Generation)
	}
	snapshot.Attempts[0].Launches[0].Retired = true
	snapshot.Attempts[0].Launches = append(snapshot.Attempts[0].Launches, dispatch.WorkflowLaunch{Number: 2, Placement: &placement})
	reconcile("attach the ready replacement while its standalone notice is pending")
	if saved := latest(); saved.Session != ready.Session || client.confirmed[2].Session != ready.Session {
		t.Fatalf("the ready replacement's session %q did not reach its exact launch: recorded=%q confirmed=%q",
			ready.Session, saved.Session, client.confirmed[2].Session)
	}
	if p := persisted().Pending; p == nil || p.ID != notice.ID || p.TaskLaunch != nil {
		t.Fatalf("attaching the replacement displaced its recovery notice %q: %+v", notice.ID, p)
	}
	handle(supervise.StreamTurnStart{Claim: second.Claim, DeliveryID: notice.ID})
	observe(*first.ProcessLocator, clock.Now())
	reconcile("keep the second process after stale death evidence and while its recovery turn is live")
	c := persisted()
	if l := latest(); c.State != supervise.StateWorking || c.Generation != second.ProcessGeneration || !c.ProcessEndedAt().IsZero() ||
		c.Pending == nil || c.Pending.ID != notice.ID || l.Launch != 2 || l.EndedAt != nil || starts() != 2 ||
		!slices.Equal(client.retired, []uint64{1}) {
		t.Fatalf("live recovery was displaced: state=%s generation=%d end=%+v pending=%+v launch=%d started=%d retired=%v",
			c.State, c.Generation, c.ProcessEnded, c.Pending, l.Launch, starts(), client.retired)
	}

	clock.advance(time.Second)
	r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
	observe(*second.ProcessLocator, clock.Now())
	c = requireEnded(second)
	if c.Pending == nil || c.Pending.ID != notice.ID || !c.Pending.Relaunch() || c.Pending.TaskLaunch != nil {
		t.Fatalf("second process ended with pending=%+v, want the same standalone recovery notice %q", c.Pending, notice.ID)
	}
	t.Logf("launch two ended durably at generation %d incarnation %s with recovery %q pending", c.ProcessEnded.Generation, c.ProcessEnded.Incarnation, notice.ID)
	buildFailure := errors.New("the launch spec cannot be built")
	faultedSpecs.refusal = buildFailure
	if err := w.launchSelectedTask(ctx, snapshot, slot); !errors.Is(err, buildFailure) {
		t.Fatalf("build the third launch: %v, want %v", err, buildFailure)
	}
	afterBuildRefusal := requireEnded(second)
	if afterBuildRefusal.Pending == nil || afterBuildRefusal.Pending.ID != notice.ID ||
		afterBuildRefusal.Budgets != c.Budgets || starts() != 2 {
		t.Fatalf("failed launch spec changed the retained recovery: pending=%+v budgets=%+v starts=%d",
			afterBuildRefusal.Pending, afterBuildRefusal.Budgets, starts())
	}
	refused := errors.New("Dispatch is unavailable at the final launch confirmation")
	client.refuseFinalThird = refused
	if err := w.launchSelectedTask(ctx, snapshot, slot); !errors.Is(err, refused) {
		l := latest()
		prior, priorErr := st.ReadTaskLaunch(ctx, second.TaskLaunch, team)
		current := m.View().Claim
		t.Fatalf("retire launch two and reach the refused confirmation: err=%v, launch=%d generation=%d locator=%v, want %v; prior=%+v read=%v, current state=%s end=%+v kept=%t pending=%+v recovery matches=%t",
			err, l.Launch, l.ProcessGeneration, l.ProcessLocator, refused, prior, priorErr, current.State, current.ProcessEnded, current.EndKeptTask, current.Pending,
			taskRecoveryNoticeMatches(current, prior, notice.ID))
	}
	reserved := latest()
	if reserved.Launch != 3 || reserved.Claim != second.Claim || reserved.ProcessGeneration != 0 ||
		reserved.ProcessLocator != nil || reserved.Session != "" || reserved.EndedAt != nil || starts() != 2 {
		t.Fatalf("after Dispatch refused, launch=%+v starts=%d, want the unbound third launch", reserved, starts())
	}
	afterRefusal := requireEnded(second)
	if afterRefusal.Pending == nil || afterRefusal.Pending.ID != notice.ID || !afterRefusal.Pending.Relaunch() ||
		afterRefusal.Pending.TaskLaunch != nil || afterRefusal.Pending.Task != c.Pending.Task || afterRefusal.Budgets != c.Budgets {
		t.Fatalf("after Dispatch refused, pending=%+v budgets=%+v, want notice %q and budgets %+v",
			afterRefusal.Pending, afterRefusal.Budgets, notice.ID, c.Budgets)
	}
	reconcile("retry the same reservation and start launch three")
	if !slices.Equal(client.retired, []uint64{1, 2}) {
		t.Fatalf("Dispatch retirements=%v, want both exact process ends retired", client.retired)
	}
	third := latest()
	binding, confirmed := client.confirmed[3]
	if third.Launch != 3 || third.Claim != second.Claim || third.ProcessGeneration != second.ProcessGeneration+1 ||
		third.ProcessLocator == nil || third.ProcessLocator.Incarnation == second.ProcessLocator.Incarnation || starts() != 3 ||
		third.BindingID != reserved.BindingID || third.BindingID == second.BindingID ||
		!confirmed || binding.BindingID != third.BindingID || binding.TeamRun != team {
		t.Fatalf("after the second process died and was retired: launch=%d generation=%d locator=%v starts=%d launch-three-confirmed=%t, want a third process under the current binding",
			third.Launch, third.ProcessGeneration, third.ProcessLocator, starts(), confirmed)
	}
	if p := persisted().Pending; p == nil || p.ID != notice.ID || !p.Relaunch() || p.TaskLaunch != nil {
		t.Fatalf("after launch three started, pending=%+v, want the same standalone recovery notice %q", p, notice.ID)
	}
	for _, call := range append(r.rt.CallsOf("Spawn"), r.rt.CallsOf("Resume")...) {
		if call.Spec.Repository.String() != secondDeathRepo || call.Spec.ReviewHead != secondDeathHead {
			t.Fatalf("process generation %d started at %s/%s, want the bound %s/%s",
				call.Spec.Generation, call.Spec.Repository, call.Spec.ReviewHead, secondDeathRepo, secondDeathHead)
		}
	}
}

type secondDeathSpecs struct {
	supervise.Specs
	refusal error
}

func (s *secondDeathSpecs) SpawnSpec(ctx context.Context, c supervise.Claim) (runtime.SpawnSpec, error) {
	if err := s.refusal; err != nil {
		s.refusal = nil
		return runtime.SpawnSpec{}, err
	}
	return s.Specs.SpawnSpec(ctx, c)
}

type secondDeathDispatch struct {
	dispatch.Client
	dispatch.TaskWorkflowClient
	dispatch.RunReports
	store            *store.Store
	placement        report.Placement
	team             string
	confirmed        map[uint64]report.Binding
	retired          []uint64
	refuseFinalThird error
}

func (d *secondDeathDispatch) TakeTask(_ context.Context, issue, task string, input dispatch.TaskTake) (dispatch.TaskGrant, error) {
	if issue != custodyTestIssue || task != secondDeathTask || input.ReadinessRevision != 5 || input.RequestID == "" || input.TeamRun == "" {
		return dispatch.TaskGrant{}, fmt.Errorf("unexpected selected task take: issue=%s task=%s input=%+v", issue, task, input)
	}
	d.team = input.TeamRun
	return dispatch.TaskGrant{Task: task, Attempt: custodyTestAttempt, TeamRun: d.team}, nil
}

func (d *secondDeathDispatch) ConfirmTaskLaunch(ctx context.Context, issue, attempt string, number uint64, binding report.Binding) (report.Confirmation, error) {
	if issue != custodyTestIssue || attempt != custodyTestAttempt || binding.TeamRun != d.team || binding.BindingID == "" ||
		binding.ReadinessRevision != 6 || binding.AgentKey == "" || binding.Repository != d.placement.Repository ||
		binding.PullRequest != d.placement.PullRequest || binding.Revision != d.placement.Revision ||
		number > 1 && !slices.Contains(d.retired, number-1) {
		return report.Confirmation{}, fmt.Errorf("unexpected confirmation of launch %d: binding=%+v retired=%v", number, binding, d.retired)
	}
	key := claim.TaskLaunch{Issue: issue, Task: secondDeathTask, Attempt: attempt, Launch: number}
	l, err := d.store.ReadTaskLaunch(ctx, key, d.team)
	if err != nil || l.BindingID != binding.BindingID || l.EndedAt != nil {
		return report.Confirmation{}, fmt.Errorf("launch %d confirmation has no matching active reservation: launch=%+v err=%v", number, l, err)
	}
	if number == 3 && d.refuseFinalThird != nil {
		if _, placed := d.confirmed[number]; placed {
			err := d.refuseFinalThird
			d.refuseFinalThird = nil
			return report.Confirmation{}, err
		}
	}
	d.confirmed[number] = binding
	return report.Confirmation{Placement: &d.placement}, nil
}

func (d *secondDeathDispatch) RetireReportLaunch(ctx context.Context, issue, attempt string, number uint64) (report.Retirement, error) {
	if slices.Contains(d.retired, number) {
		return report.Retirement{}, nil
	}
	key := claim.TaskLaunch{Issue: issue, Task: secondDeathTask, Attempt: attempt, Launch: number}
	l, err := d.store.ReadTaskLaunch(ctx, key, d.team)
	if err != nil || l.EndedAt == nil || l.ProcessGeneration == 0 || l.ProcessLocator == nil ||
		l.BindingID != d.confirmed[number].BindingID {
		return report.Retirement{}, fmt.Errorf("retirement of launch %d has no matching durable end: launch=%+v err=%v", number, l, err)
	}
	c, found, err := d.store.ReadClaim(ctx, l.Claim)
	if err != nil || !found || c.ProcessEndedAt().IsZero() || c.ProcessEnded.Generation != l.ProcessGeneration ||
		c.ProcessEnded.Incarnation != l.ProcessLocator.Incarnation || !l.EndedAt.Equal(c.ProcessEnded.At) {
		return report.Retirement{}, fmt.Errorf("retirement of launch %d used different process-end evidence: end=%+v found=%t err=%v", number, c.ProcessEnded, found, err)
	}
	d.retired = append(d.retired, number)
	return report.Retirement{}, nil
}
