package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// A native task whose standalone recovery process died, with launch three reserved and the exact
// predecessor end still on its claim. The rig stops where
// TestANativeTaskRelaunchesAfterItsStandaloneRecoveryProcessDies reaches its refused confirmation.
type secondDeathRepair struct {
	t        *testing.T
	ctx      context.Context
	st       *store.Store
	rig      *issueRig
	w        *workflowRuntime
	m        *supervise.Machine
	client   *repairDispatch
	clock    *heldClock
	snapshot dispatch.WorkflowSnapshot
	slot     dispatch.WorkflowTaskSlot
	team     string
	second   store.SavedTaskLaunch
	notice   string
	dead     supervise.Claim
	writes   *stopAtLaunchWrite
}

type repairDispatch struct {
	*secondDeathDispatch
	confirms          map[uint64]int
	refuse            map[uint64]map[int]error
	resolveJoinedPull bool
	retireIdleJoin    func(uint64) (report.Retirement, error)
}

// ConfirmTaskLaunch refuses the nth confirmation of a launch where the test asked for a refusal
// there, so a test can name the confirmation the fresh fallback asks for after the launch is
// written, not only the one the reconcile asks for before it.
func (d *repairDispatch) ConfirmTaskLaunch(ctx context.Context, issue, attempt string, number uint64, binding report.Binding) (report.Confirmation, error) {
	d.confirms[number]++
	if err := d.refuse[number][d.confirms[number]]; err != nil {
		return report.Confirmation{}, err
	}
	if d.resolveJoinedPull && number > 1 && binding.PullRequest == 0 {
		binding.PullRequest = d.placement.PullRequest
	}
	return d.secondDeathDispatch.ConfirmTaskLaunch(ctx, issue, attempt, number, binding)
}

func (d *repairDispatch) RetireReportLaunch(ctx context.Context, issue, attempt string, number uint64) (report.Retirement, error) {
	if d.retireIdleJoin != nil && !slices.Contains(d.retired, number) {
		return d.retireIdleJoin(number)
	}
	return d.secondDeathDispatch.RetireReportLaunch(ctx, issue, attempt, number)
}

func (f *secondDeathRepair) latest() store.SavedTaskLaunch {
	f.t.Helper()
	l, found, err := f.st.LatestTaskLaunch(f.ctx, custodyTestIssue, secondDeathTask, custodyTestAttempt)
	if err != nil || !found {
		f.t.Fatalf("read the task's latest launch: found=%t err=%v", found, err)
	}
	return l
}

func (f *secondDeathRepair) persisted() supervise.Claim {
	f.t.Helper()
	c, found, err := f.st.ReadClaim(f.ctx, f.second.Claim)
	if err != nil || !found {
		f.t.Fatalf("read the durable claim: found=%t err=%v", found, err)
	}
	return c
}

func (f *secondDeathRepair) spawns() int { return len(f.rig.rt.CallsOf("Spawn")) }

func (f *secondDeathRepair) resumes() int { return len(f.rig.rt.CallsOf("Resume")) }

func (f *secondDeathRepair) starts() int { return f.spawns() + f.resumes() }

func (f *secondDeathRepair) reconcile(stage string) {
	f.t.Helper()
	if err := f.w.launchSelectedTask(f.ctx, f.snapshot, f.slot); err != nil {
		f.t.Fatalf("%s: %v", stage, err)
	}
}

func (f *secondDeathRepair) stop(by string) {
	f.t.Helper()
	if _, err := f.st.Pool().Exec(f.ctx, `update issues set stopped_by = $2 where key = $1`, custodyTestIssue, by); err != nil {
		f.t.Fatalf("set the stop of %s to %q: %v", custodyTestIssue, by, err)
	}
}

func (f *secondDeathRepair) stoppedBy() string {
	f.t.Helper()
	var by string
	if err := f.st.Pool().QueryRow(f.ctx, `select stopped_by from issues where key = $1`, custodyTestIssue).Scan(&by); err != nil {
		f.t.Fatalf("read the stop of %s: %v", custodyTestIssue, err)
	}
	return by
}

// newSecondLaunch is a task whose first process died in its turn, and whose second one works on the notice of that.
func newSecondLaunch(t *testing.T, configure ...func(*issueRig, *specs)) *secondDeathRepair {
	f := newFirstTaskProcess(t, secondDeathHead, configure...)
	f.replaceFirstTaskProcess()
	return f
}

func newFirstTaskProcess(t *testing.T, revision string, configure ...func(*issueRig, *specs)) *secondDeathRepair {
	t.Helper()
	return newFirstTaskProcessAt(t, "implementer", secondDeathPull, revision, configure...)
}

func newFirstTaskProcessAt(t *testing.T, role string, pull int, revision string, configure ...func(*issueRig, *specs)) *secondDeathRepair {
	t.Helper()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	clock := &heldClock{}
	r.rt.Now = clock.Now
	writes := &stopAtLaunchWrite{Store: st}
	r.sup.store, r.sup.deps.Store = st, writes
	r.sup.deps.Clock, r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = clock, st.HasTaskClaim, st.TaskProcessHeld
	builder := specs{project: r.project, stateDir: t.TempDir(), prompts: composer}
	r.sup.deps.Specs = &builder
	for _, set := range configure {
		set(r, &builder)
	}

	workspace := "worktree"
	placement := report.Placement{Workspace: workspace, PlaceKey: custodyTestIssue + "/" + secondDeathTask,
		Repository: secondDeathRepo, PullRequest: pull, Revision: revision}
	client := &repairDispatch{
		secondDeathDispatch: &secondDeathDispatch{store: st, placement: placement, confirmed: make(map[uint64]report.Binding)},
		confirms:            map[uint64]int{},
		refuse:              map[uint64]map[int]error{},
	}
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: r.project,
		outbox: &outbox{supervisor: r.sup}}
	f := &secondDeathRepair{t: t, ctx: ctx, st: st, rig: r, w: w, client: client, clock: clock, writes: writes}
	writes.f = f
	f.snapshot = dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true}
	if pull != 0 {
		f.snapshot.PullRequests = []dispatch.WorkflowPull{{Repository: secondDeathRepo, Number: pull, Head: revision}}
	}
	f.slot = dispatch.WorkflowTaskSlot{Key: secondDeathTask, Ready: true, ReadinessRevision: 5}

	f.reconcile("take the selected task")
	team, err := st.TaskTeamRun(ctx, custodyTestIssue)
	if err != nil || team == "" || team != client.team {
		t.Fatalf("selected task team = %q, Dispatch team = %q, err = %v", team, client.team, err)
	}
	f.team = team
	f.snapshot.Attempts = []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: secondDeathTask, TeamRun: team, Current: true,
		Definition: dispatch.WorkflowTask{ID: secondDeathTask, Role: role, Workspace: &workspace,
			Repository: secondDeathRepo, PullRequest: pull}}}
	if pull == 0 {
		f.snapshot.Attempts[0].Inputs = []dispatch.WorkflowInput{{Attempt: "component-b", Attests: true}}
		f.snapshot.Attempts = append(f.snapshot.Attempts, dispatch.WorkflowAttempt{
			ID: "component-b", Task: "component-b", Definition: dispatch.WorkflowTask{Repository: secondDeathRepo},
			Report: &report.Receipt{Facts: report.Facts{Commit: revision}},
		})
	}
	f.slot = dispatch.WorkflowTaskSlot{Key: secondDeathTask, TeamRun: team, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}

	f.reconcile("start the first confirmed process")
	first, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, secondDeathTask, custodyTestAttempt)
	if err != nil || !found || first.Launch != 1 || first.ProcessGeneration == 0 || first.ProcessLocator == nil || f.starts() != 1 {
		t.Fatalf("first launch=%+v found=%t err=%v starts=%d, want one bound process", first, found, err, f.starts())
	}
	f.second = first
	m, unpin, loaded, err := r.sup.MachineOf(ctx, first.Claim)
	if err != nil || !loaded {
		t.Fatalf("load the first launch's machine: found=%t err=%v", loaded, err)
	}
	t.Cleanup(unpin)
	f.m = m
	handle := func(event supervise.Event) {
		t.Helper()
		if err := m.Handle(ctx, event); err != nil {
			t.Fatalf("handle %T: %v", event, err)
		}
	}
	r.conns.Register(first.Claim, fake.NewConn())
	r.sayReady(first.Claim, m)
	f.snapshot.Attempts[0].Launches = []dispatch.WorkflowLaunch{{Number: 1, Placement: &placement}}
	f.reconcile("bind and deliver the first process's ordinary native task")
	m.Wait()
	active := f.persisted().Pending
	if active == nil || active.TaskLaunch == nil || *active.TaskLaunch != first.TaskLaunch {
		t.Fatalf("first process pending=%+v, want its bound native task", active)
	}
	handle(supervise.StreamTurnStart{Claim: first.Claim, DeliveryID: active.ID})
	return f
}

func (f *secondDeathRepair) replaceFirstTaskProcess() {
	t, ctx, r, m := f.t, f.ctx, f.rig, f.m
	t.Helper()
	first := f.second

	f.clock.advance(time.Second)
	r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
	if err := m.Handle(ctx, supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *first.ProcessLocator, Kind: runtime.Gone, At: f.clock.Now()}}); err != nil {
		t.Fatal(err)
	}
	f.reconcile("retire the first process and start launch two")
	second := f.latest()
	if second.Launch != 2 || second.Claim != first.Claim || second.ProcessGeneration != first.ProcessGeneration+1 ||
		second.ProcessLocator == nil || f.starts() != 2 || !slices.Equal(f.client.retired, []uint64{1}) {
		t.Fatalf("first replacement=%+v starts=%d retired=%v, want launch two bound to a new incarnation", second, f.starts(), f.client.retired)
	}
	f.second = second
	r.conns.Register(second.Claim, fake.NewConn())
	r.sayReady(second.Claim, m)
	m.Wait()
	notice := f.persisted().Pending
	if notice == nil || !notice.Relaunch() || notice.TaskLaunch != nil {
		t.Fatalf("second process pending=%+v, want a standalone recovery notice", notice)
	}
	f.notice = notice.ID
	if err := m.Handle(ctx, supervise.StreamTurnStart{Claim: second.Claim, DeliveryID: notice.ID}); err != nil {
		t.Fatal(err)
	}
	f.snapshot.Attempts[0].Launches[0].Retired = true
	f.snapshot.Attempts[0].Launches = append(f.snapshot.Attempts[0].Launches, dispatch.WorkflowLaunch{Number: 2, Placement: &f.client.placement})
}

func TestJoinedCheckRelaunchUsesTheRecordedPullInBothReportOrders(t *testing.T) {
	t.Parallel()
	const joinedHead = "abcdef0123456789abcdef0123456789abcdef01"
	const joinedPull = 70
	for _, row := range []struct {
		name        string
		reportFirst bool
		idle        bool
		joinMoved   bool
		pull        int
	}{
		{name: "retirement_first", pull: joinedPull},
		{name: "report_first", reportFirst: true, pull: joinedPull},
		{name: "report_first_idle", reportFirst: true, idle: true, pull: joinedPull},
		{name: "report_first_idle_join_moved", reportFirst: true, idle: true, joinMoved: true, pull: joinedPull},
		{name: "pull_free_retirement_first"},
		{name: "pull_free_report_first", reportFirst: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newFirstTaskProcessAt(t, "tester", 0, secondDeathHead)
			first := f.latest()
			live := f.persisted()
			if first.Session == "" || first.Session != live.Session {
				t.Fatalf("original launch session = %q, want its running session %q", first.Session, live.Session)
			}
			requireCheckout := func(launch store.SavedTaskLaunch, revision string) {
				t.Helper()
				starts := uint64(0)
				var spec *runtime.SpawnSpec
				calls := f.rig.rt.Calls()
				for i := range calls {
					if call := &calls[i]; call.Method == "Spawn" || call.Method == "Resume" {
						starts++
						spec = &call.Spec
					}
				}
				if spec == nil || starts != launch.Launch || launch.ProcessLocator == nil || launch.ProcessGeneration == 0 {
					t.Fatalf("launch %d recorded %d start orders and locator %v at generation %d",
						launch.Launch, starts, launch.ProcessLocator, launch.ProcessGeneration)
				}
				if spec.Claim != launch.Claim || spec.Generation != launch.ProcessGeneration || spec.Role != claim.RoleTester ||
					spec.Repository.String() != secondDeathRepo || spec.TaskWorktree == nil ||
					spec.TaskWorktree.Name == "" || spec.TaskWorktree.Revision != revision {
					t.Fatalf("process %s generation %d was ordered as %s in %s with checkout %+v; want tester in %s at %s",
						spec.Claim, spec.Generation, spec.Role, spec.Repository, spec.TaskWorktree, secondDeathRepo, revision)
				}
				loc, found, err := f.rig.rt.FindTaskProcess(f.ctx, launch.Claim, launch.ProcessGeneration)
				if err != nil || !found || loc.Incarnation != launch.ProcessLocator.Incarnation {
					t.Fatalf("no runtime process matches launch %d's locator %v: found=%t locator=%v err=%v",
						launch.Launch, launch.ProcessLocator, found, loc, err)
				}
			}
			requireCheckout(first, secondDeathHead)

			if _, err := f.st.Pool().Exec(f.ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, $2)`, custodyTestIssue, f.clock.Now()); err != nil {
				t.Fatal(err)
			}
			f.w.records, f.w.log, f.w.now = record.NewStore(), quietLogger(), f.clock.Now
			f.snapshot.Status, f.snapshot.Labeled, f.snapshot.Admission.Eligible = "testing", true, true
			f.slot.ID, f.slot.Role = secondDeathTask, "tester"
			f.snapshot.Tasks = []dispatch.WorkflowTaskSlot{f.slot}
			original := f.client.placement
			check := &f.snapshot.Attempts[0]
			check.Launches[0] = dispatch.WorkflowLaunch{Number: first.Launch, Session: first.Session, Placement: &original}
			check.Definition.Needs = []string{"join"}
			check.Definition.Attests = []string{"component-a", "component-b"}
			check.Inputs = append([]dispatch.WorkflowInput{{Attempt: "component-a", Attests: true}, {Attempt: "join"}}, check.Inputs...)
			f.snapshot.Plan = &dispatch.WorkflowPlan{ID: "selected", Tasks: []dispatch.WorkflowTask{check.Definition}}

			joined := original
			joined.Revision, joined.PullRequest = joinedHead, row.pull
			joining := dispatch.WorkflowAttempt{
				ID: "join", Task: "join", Definition: dispatch.WorkflowTask{Repository: secondDeathRepo},
				Report: &report.Receipt{Launch: 1, Session: "session-joining-process", Facts: report.Facts{Commit: joinedHead}},
			}
			if row.pull != 0 {
				joined.RepositoryID, joined.PullID = 3570, 7000
				joining.Launches = []dispatch.WorkflowLaunch{{Number: 1, Session: joining.Report.Session, Placement: &joined}}
				f.client.resolveJoinedPull = true
				f.snapshot.PullRequests = []dispatch.WorkflowPull{{
					Repository: secondDeathRepo, Number: row.pull, RepositoryID: joined.RepositoryID, PullID: joined.PullID,
					Head: joinedHead, State: "open",
				}}
			}
			f.snapshot.Attempts = append(f.snapshot.Attempts,
				dispatch.WorkflowAttempt{ID: "component-a", Task: "component-a", Definition: dispatch.WorkflowTask{Repository: secondDeathRepo},
					Report: &report.Receipt{Facts: report.Facts{Commit: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}}},
				joining)
			check = &f.snapshot.Attempts[0]
			if err := json.Unmarshal([]byte(`{"joined_input_attempt":"join"}`), check); err != nil {
				t.Fatal(err)
			}
			if row.reportFirst {
				check.Decision, check.TestedCommit = string(report.TaskWaiting), secondDeathHead
				check.Report = &report.Receipt{ID: "original", Issue: custodyTestIssue, Run: check.ID, Launch: first.Launch,
					Session: first.Session, Status: report.Accepted, Facts: report.Facts{Commit: secondDeathHead}}
				f.snapshot.Tasks[0].LaunchReady = false
			}
			apply := func(stage string) {
				t.Helper()
				if err := f.w.applyTaskSnapshot(f.ctx, f.snapshot, nil, nil); err != nil {
					t.Fatalf("%s: %v", stage, err)
				}
			}
			apply("read the joining attempt while the component process is live")
			still := f.persisted()
			if len(f.client.retired) != 0 || f.starts() != 1 || len(f.rig.rt.CallsOf("Stop")) != 0 ||
				still.State != supervise.StateWorking || !still.ProcessEndedAt().IsZero() ||
				still.Generation != first.ProcessGeneration || still.Session != first.Session ||
				still.Locator == nil || still.Locator.Incarnation != first.ProcessLocator.Incarnation {
				t.Fatalf("live component process changed: claim=%+v starts=%d retired=%v", still, f.starts(), f.client.retired)
			}
			retireCalls := 0

			if row.idle {
				for _, event := range []supervise.Event{
					supervise.StreamTurnEnd{Claim: first.Claim},
					supervise.StreamPromptResult{Claim: first.Claim, DeliveryID: first.BindingID, AgentInvoked: true, Status: shimwire.PromptStatusCompleted},
				} {
					if err := f.m.Handle(f.ctx, event); err != nil {
						t.Fatal(err)
					}
				}
				idle := f.persisted()
				if idle.State != supervise.StateIdle || idle.Session != first.Session || !idle.ProcessEndedAt().IsZero() {
					t.Fatalf("before retirement the checker is not idle in its original process: %+v", idle)
				}
				f.client.retireIdleJoin = func(number uint64) (report.Retirement, error) {
					retireCalls++
					c := f.persisted()
					if number != first.Launch || c.Session != first.Session || !c.ProcessEndedAt().IsZero() ||
						len(f.rig.rt.CallsOf("Stop")) != 0 {
						t.Fatalf("Dispatch did not decide retirement while the original process was live: launch=%d claim=%+v", number, c)
					}
					if row.joinMoved {
						return report.Retirement{Receipt: check.Report}, nil
					}
					f.client.retired = append(f.client.retired, number)
					return report.Retirement{}, nil
				}
			}
			f.clock.advance(time.Second)
			var componentEndedAt time.Time
			if !row.idle {
				f.rig.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
				if err := f.m.Handle(f.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{
					Locator: *first.ProcessLocator, Kind: runtime.Gone, At: f.clock.Now(),
				}}); err != nil {
					t.Fatal(err)
				}
				componentEndedAt = f.persisted().ProcessEndedAt()
			}
			f.client.placement = joined
			apply("request retirement of the component assignment")
			dead := f.persisted()
			if row.joinMoved {
				if retireCalls != 1 || len(f.client.retired) != 0 || len(f.rig.rt.CallsOf("Stop")) != 0 || f.starts() != 1 ||
					dead.Session != first.Session || !dead.ProcessEndedAt().IsZero() || f.latest().TaskLaunch != first.TaskLaunch ||
					f.latest().EndedAt != nil || check.Report == nil || check.Report.ID != "original" {
					t.Fatalf("refusal of the joined successor ended the original checker: claim=%+v launch=%+v", dead, f.latest())
				}
				return
			}
			if row.idle {
				if latest := f.latest(); latest.TaskLaunch != first.TaskLaunch || latest.EndedAt != nil {
					t.Fatalf("the local assignment changed before reading Dispatch's retirement: %+v", latest)
				}
				check.Launches[0].Retired = true
				check.Report, check.Decision, check.TestedCommit = nil, "", ""
				f.snapshot.Tasks[0].LaunchReady = true
				apply("read committed retirement and reserve the joined successor")
				reserved := f.latest()
				if retireCalls != 1 || !slices.Equal(f.client.retired, []uint64{first.Launch}) ||
					reserved.Launch != first.Launch+1 || reserved.ProcessGeneration != first.ProcessGeneration ||
					dead.Session != first.Session || !dead.ProcessEndedAt().IsZero() || len(f.rig.rt.CallsOf("Stop")) != 0 || f.starts() != 1 {
					t.Fatalf("the idle checker did not keep its process for one successor: claim=%+v launch=%+v", dead, reserved)
				}
				ended, err := f.st.ReadTaskLaunch(f.ctx, first.TaskLaunch, f.team)
				if err != nil || ended.EndedAt == nil || ended.ExecutionEndedAt != nil {
					t.Fatalf("handoff must end the assignment, not the checker process: launch=%+v err=%v", ended, err)
				}
				apply("deliver the joined assignment on the same checker process")
				bound := f.latest()
				got := f.client.confirmed[bound.Launch]
				if bound.TaskLaunch != reserved.TaskLaunch || bound.ProcessGeneration != first.ProcessGeneration ||
					bound.ProcessLocator == nil || bound.ProcessLocator.Incarnation != first.ProcessLocator.Incarnation || bound.Session != first.Session ||
					got.Session != first.Session || got.Revision != joinedHead || got.PullRequest != row.pull || f.starts() != 1 {
					t.Fatalf("the same checker did not take the exact joined checkout: launch=%+v confirmation=%+v", bound, got)
				}
				return
			}
			ended, err := f.st.ReadTaskLaunch(f.ctx, first.TaskLaunch, f.team)
			if err != nil || !slices.Equal(f.client.retired, []uint64{first.Launch}) || ended.EndedAt == nil ||
				!ended.EndedAt.Equal(componentEndedAt) || ended.Session != first.Session ||
				ended.ProcessGeneration != first.ProcessGeneration || ended.ProcessLocator == nil ||
				ended.ProcessLocator.Incarnation != first.ProcessLocator.Incarnation {
				t.Fatalf("ordinary retirement did not use the exact component process end: launch=%+v retired=%v err=%v",
					ended, f.client.retired, err)
			}

			check.Launches[0].Retired = true
			if row.reportFirst {
				if latest := f.latest(); latest.Launch != first.Launch || f.starts() != 1 {
					t.Fatalf("a successor started before the receiver's readback: launch=%+v starts=%d", latest, f.starts())
				}
				check.Report, check.Decision, check.TestedCommit = nil, "", ""
				f.snapshot.Tasks[0].LaunchReady = true
				apply("read the reopened check and start it on the joined revision")
			}

			replacement := f.latest()
			if replacement.Launch != first.Launch+1 || replacement.Claim != first.Claim ||
				replacement.ProcessGeneration != first.ProcessGeneration+1 || replacement.EndedAt != nil {
				t.Fatalf("replacement = %+v, want one later launch of the same check", replacement)
			}
			requireCheckout(replacement, joinedHead)
			check.Launches = append(check.Launches, dispatch.WorkflowLaunch{Number: replacement.Launch, Placement: &joined})
			apply("read back the local joined launch without a binding ID")
			if latest := f.latest(); latest.TaskLaunch != replacement.TaskLaunch || f.starts() != 2 ||
				!slices.Equal(f.client.retired, []uint64{first.Launch}) {
				t.Fatalf("joined launch readback changed the launch, starts or retirements: latest=%+v starts=%d retired=%v",
					latest, f.starts(), f.client.retired)
			}
		})
	}
}

func TestJoinedLaunchBindingRequestsOnlyTheSelectedRevision(t *testing.T) {
	t.Parallel()
	const joinedHead = "abcdef0123456789abcdef0123456789abcdef01"
	check := dispatch.WorkflowAttempt{
		Definition: dispatch.WorkflowTask{Repository: secondDeathRepo},
		Launches: []dispatch.WorkflowLaunch{{Number: 1, Retired: true,
			Placement: &report.Placement{Repository: secondDeathRepo, Revision: secondDeathHead}}},
	}
	slot := dispatch.WorkflowTaskSlot{Key: secondDeathTask}
	saved := store.SavedTaskLaunch{TaskLaunch: claim.TaskLaunch{Launch: 2}}
	snapshot := dispatch.WorkflowSnapshot{Attempts: []dispatch.WorkflowAttempt{{
		ID: "join", Report: &report.Receipt{Facts: report.Facts{Commit: joinedHead,
			PullRequest: &report.ResultPullRequest{Repository: secondDeathRepo, Number: 70}}},
	}}}
	old, err := taskLaunchBinding(snapshot, check, slot, saved, "tester")
	if err != nil || old.Revision != secondDeathHead {
		t.Fatalf("the control did not request the saved component without a join: %+v, %v", old, err)
	}
	check.JoinedInputAttempt = "join"
	bound, err := taskLaunchBinding(snapshot, check, slot, saved, "tester")
	if err != nil || bound.Revision != joinedHead || bound.PullRequest != 0 {
		t.Fatalf("the binding must request the selected revision and leave the pull to Dispatch: %+v, %v", bound, err)
	}
	snapshot.Attempts = nil
	if missing, err := taskLaunchBinding(snapshot, check, slot, saved, "tester"); err == nil || missing.Revision != "" {
		t.Fatalf("an unreadable selection fell back to another revision: %+v, %v", missing, err)
	}
}

type taskWorktreeUpgradeSpecs struct {
	*specs
	old bool
}

func (s *taskWorktreeUpgradeSpecs) SpawnSpec(ctx context.Context, c supervise.Claim) (runtime.SpawnSpec, error) {
	got, err := s.specs.SpawnSpec(ctx, c)
	if s.old {
		got.TaskWorktree = nil
	}
	return got, err
}

func TestSandboxTaskAttemptKeepsItsWorkspaceAcrossAnUpgrade(t *testing.T) {
	const nextAttempt = "3cc9d6fb-2f1e-4975-9359-b1075bc442d4"
	for _, legacy := range []bool{true, false} {
		name := "assigned"
		if legacy {
			name = "shared"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			layout := fixturegit.NewIssueLayout(t, claim.IssueBranch(custodyTestIssue), strings.ToLower(custodyTestIssue))
			revision := layout.Head("main")
			run := workspace.NewRunnerIn(procgroup.NoReaper, fixturegit.Isolated(t, filepath.Join(layout.Root, "home")).Env,
				workspace.CommandTimeout, map[string]string{"git": fixturegit.CompiledGit(t), "jj": layout.JJ})
			var started []string
			var builder *taskWorktreeUpgradeSpecs
			f := newFirstTaskProcess(t, revision, func(r *issueRig, s *specs) {
				s.runtimeName = "kubernetes"
				builder = &taskWorktreeUpgradeSpecs{specs: s, old: legacy}
				r.sup.deps.Specs = builder
				if !legacy {
					r.sup.deps.Runtime = &assignedTaskPodRuntime{productionPodRuntime{Runtime: r.rt}}
				}
				open := func(ctx context.Context, method string) error {
					calls := r.rt.CallsOf(method)
					spec := calls[len(calls)-1].Spec
					const pod = "kept-pod"
					loc := runtime.Locator{
						Claim: spec.Claim, Runtime: runtime.RuntimeSandbox, Incarnation: runtime.SandboxIncarnation(pod, spec.Generation),
						Sandbox: &runtime.SandboxLocator{Namespace: "test", Name: "issue-sandbox", PodUID: pod,
							Container: runtime.IssuePodContainer, Generation: spec.Generation},
					}
					if spec.PrepareTaskPodStart != nil {
						if err := spec.PrepareTaskPodStart(ctx, loc); err != nil {
							return errors.Join(runtime.ErrTaskPreparation, err)
						}
					}
					dir := layout.Issue
					if task := spec.TaskWorktree; task != nil {
						copy, err := workspace.ProvisionPodTaskAt(ctx, run, dir, "main", task.Name, task.Revision, workspace.GitOrigin{},
							func(line string) { t.Log(line) })
						if err != nil {
							return err
						}
						dir = copy.Dir
					}
					started = append(started, dir)
					result := fake.SpawnResult{Locator: loc}
					if method == "Spawn" {
						r.rt.ScriptSpawn(result)
					} else {
						r.rt.ScriptResume(result)
					}
					return nil
				}
				r.rt.OnSpawn = func(ctx context.Context) error { return open(ctx, "Spawn") }
				r.rt.OnResume = func(ctx context.Context) error { return open(ctx, "Resume") }
			})
			if len(started) != 1 || (started[0] == layout.Issue) != legacy || f.second.ProcessLocator.Sandbox == nil ||
				f.client.placement.Workspace != "worktree" || f.client.confirmed[1].Revision != revision {
				t.Fatalf("initial Sandbox start: directories=%v, launch=%+v, placement=%+v", started, f.second, f.client.placement)
			}
			dir := started[0]
			layout.Do(dir, "git", "switch", "-c", "local-work")
			layout.Do(dir, "git", "commit", "--allow-empty", "-m", "Unpushed task work")
			unpushed := layout.Do(dir, "git", "rev-parse", "HEAD")
			const dirty = "unsaved task work\n"
			if err := os.WriteFile(filepath.Join(dir, "base.txt"), []byte(dirty), 0o600); err != nil {
				t.Fatal(err)
			}

			builder.old = false
			f.rig.sup.deps.Runtime = &assignedTaskPodRuntime{productionPodRuntime{Runtime: f.rig.rt}}
			f.replaceFirstTaskProcess()
			if len(started) != 2 || started[1] != dir {
				t.Fatalf("after the upgrade the same attempt started in %v, want it to stay in %s", started, dir)
			}
			data, err := os.ReadFile(filepath.Join(started[1], "base.txt"))
			if head := layout.Do(started[1], "git", "rev-parse", "HEAD"); head != unpushed || err != nil || string(data) != dirty {
				t.Fatalf("resumed checkout: commit=%s file=%q (%v), want commit=%s file=%q", head, data, err, unpushed, dirty)
			}

			if !legacy {
				return
			}
			for _, event := range []supervise.Event{
				supervise.StreamTurnEnd{Claim: f.second.Claim},
				supervise.StreamPromptResult{Claim: f.second.Claim, DeliveryID: f.notice, AgentInvoked: true, Status: shimwire.PromptStatusCompleted},
			} {
				if err := f.m.Handle(f.ctx, event); err != nil {
					t.Fatalf("settle the recovery notice with %T: %v", event, err)
				}
			}
			f.m.Wait()
			if c := f.persisted(); c.State != supervise.StateIdle || c.Pending != nil || !c.ProcessEndedAt().IsZero() {
				t.Fatalf("before taking the new attempt, the old process is %s, end=%+v pending=%+v", c.State, c.ProcessEnded, c.Pending)
			}
			next := f.snapshot.Attempts[0]
			next.ID, next.Launches = nextAttempt, nil
			f.snapshot.Attempts[0].Current = false
			f.snapshot.Attempts = append(f.snapshot.Attempts, next)
			f.slot.Attempt = nextAttempt
			f.w.dispatch = &nativeTaskPlacementClient{placements: map[string]report.Placement{nextAttempt: f.client.placement}}
			f.reconcile("start the new attempt")
			if len(started) != 3 || started[2] == dir {
				l, found, err := f.st.LatestTaskLaunch(f.ctx, custodyTestIssue, secondDeathTask, nextAttempt)
				t.Fatalf("the new attempt started in %v, want a separate worktree from %s (new launch=%+v, found=%t, err=%v)", started, dir, l, found, err)
			}
			if head := layout.Do(started[2], "git", "rev-parse", "HEAD"); head != revision {
				t.Fatalf("the new attempt started at %s, want the confirmed %s", head, revision)
			}
		})
	}
}

// newSecondDeathRepair is that task after its second process died in its turn, too.
func newSecondDeathRepair(t *testing.T, configure ...func(*issueRig, *specs)) *secondDeathRepair {
	t.Helper()
	f := newSecondLaunch(t, configure...)
	f.clock.advance(time.Second)
	f.rig.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
	if err := f.m.Handle(f.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *f.second.ProcessLocator, Kind: runtime.Gone, At: f.clock.Now()}}); err != nil {
		t.Fatalf("observe the death of launch two: %v", err)
	}
	dead := f.persisted()
	if dead.State != supervise.StateQueued || dead.ProcessEndedAt().IsZero() || dead.Pending == nil || dead.Pending.ID != f.notice {
		t.Fatalf("launch two death: state=%s end=%+v pending=%+v, want the queued claim holding the same standalone notice %q",
			dead.State, dead.ProcessEnded, dead.Pending, f.notice)
	}
	f.dead = dead
	return f
}

// The replacement for the dead recovery process binds launch three, cannot resume the recorded
// session, and its fresh fallback asks Dispatch again. The claim's own write has already taken the
// predecessor's end with it, so the refusal must not strand the reservation: the next pass must
// prove no process runs at that generation and start launch three under the same binding.
func TestANativeTaskRelaunchesAfterItsRecoveryReplacementLosesItsResumeFallback(t *testing.T) {
	testNativeRecoveryAfterResumeFallback(t, false)
}

func TestANativeTaskRecoversItsUnstartedBindingAfterSupervisorRestart(t *testing.T) {
	testNativeRecoveryAfterResumeFallback(t, true)
}

func testNativeRecoveryAfterResumeFallback(t *testing.T, restart bool) {
	t.Helper()
	t.Parallel()
	f := newSecondDeathRepair(t)
	f.rig.rt.ScriptResume(fake.SpawnResult{Err: runtime.ErrSessionFileMissing})
	refused := errors.New("Dispatch refused the confirmation the fresh fallback asks for")
	f.client.refuse[3] = map[int]error{3: refused}
	resumes, spawns := f.resumes(), f.spawns()

	if err := f.w.launchSelectedTask(f.ctx, f.snapshot, f.slot); !errors.Is(err, refused) {
		t.Fatalf("reserve launch three and reach the fallback's refused confirmation: %v, want %v", err, refused)
	}
	if f.client.confirms[3] != 3 || f.resumes() != resumes+1 || f.spawns() != spawns {
		t.Fatalf("launch three asked Dispatch %d times over %d resumes and %d spawns, want its third ask from the fallback of one refused resume",
			f.client.confirms[3], f.resumes()-resumes, f.spawns()-spawns)
	}
	bound, c := f.latest(), f.persisted()
	if bound.Launch != 3 || bound.EndedAt != nil || bound.ProcessLocator != nil || bound.Session != "" ||
		bound.ProcessGeneration != c.Generation || c.Generation <= f.dead.Generation ||
		c.State != supervise.StateQueued || c.Locator != nil || !c.ProcessEndedAt().IsZero() ||
		c.Pending == nil || c.Pending.ID != f.notice || !c.Pending.Relaunch() || c.Pending.TaskLaunch != nil {
		t.Fatalf("after the fallback's refusal launch=%+v claim state=%s generation=%d locator=%v end=%+v pending=%+v, "+
			"want the unstarted third reservation bound to the queued claim's own generation under the same recovery notice %q",
			bound, c.State, c.Generation, c.Locator, c.ProcessEnded, c.Pending, f.notice)
	}
	var runtimeAfterRestart *recoveryProcessLookup
	if restart {
		if bound.RecoveryNotice != f.notice {
			t.Fatalf("the bound reservation recorded notice %q, want %q before restart", bound.RecoveryNotice, f.notice)
		}
		old := f.rig.sup
		old.stop()
		life, cancel := context.WithCancel(f.ctx)
		t.Cleanup(cancel)
		restored := newSupervisor(life, f.st, old.project, old.dispatchProject, old.stateDir, old.log)
		restored.deps = old.deps
		restored.deps.Store, restored.deps.Conns = f.st, fake.NewConns()
		runtimeAfterRestart = &recoveryProcessLookup{Runtime: f.rig.rt}
		restored.deps.Runtime = runtimeAfterRestart
		t.Cleanup(restored.stop)
		if _, err := restored.restore(f.ctx, []supervise.Claim{f.persisted()}); err != nil {
			t.Fatalf("restore the written claim from PostgreSQL: %v", err)
		}
		machine, found := restored.Machine(bound.Claim)
		if !found || machine == f.m || machine.View().Generation != c.Generation {
			t.Fatalf("the reconstructed supervisor did not restore a new machine for generation %d: found=%t", c.Generation, found)
		}
		f.w.outbox.supervisor = restored
	}

	f.reconcile("repair the bound but unstarted third launch and start it")
	if restart && (runtimeAfterRestart.calls != 1 || runtimeAfterRestart.claim != bound.Claim ||
		runtimeAfterRestart.generation != bound.ProcessGeneration || runtimeAfterRestart.found) {
		t.Fatalf("the reconstructed supervisor checked %+v, want one exact recovery lookup finding no process at %s/%d",
			runtimeAfterRestart, bound.Claim, bound.ProcessGeneration)
	}
	third, after := f.latest(), f.persisted()
	if third.Launch != 3 || third.BindingID != bound.BindingID || third.ProcessGeneration != bound.ProcessGeneration+1 ||
		third.ProcessLocator == nil || third.EndedAt != nil || f.spawns() != spawns+1 ||
		after.Generation != third.ProcessGeneration || after.Locator == nil ||
		after.Pending == nil || after.Pending.ID != f.notice || !after.Pending.Relaunch() || after.Pending.TaskLaunch != nil ||
		!slices.Equal(f.client.retired, []uint64{1, 2}) {
		t.Fatalf("after the repair launch=%+v claim generation=%d locator=%v pending=%+v spawns=%d retired=%v, "+
			"want launch three started under the same binding at the next generation with the same recovery notice %q",
			third, after.Generation, after.Locator, after.Pending, f.spawns()-spawns, f.client.retired, f.notice)
	}
}

// TestARecoveryNoticeForASessionOfAnotherRoleGoesBeforeTheTaskStarts: the worker of the dead recovery process ran the
// task in a session of another role. The notice tells that session what its process lost, so it goes with it.
func TestARecoveryNoticeForASessionOfAnotherRoleGoesBeforeTheTaskStarts(t *testing.T) {
	t.Parallel()
	f := newSecondDeathRepair(t)
	task := &f.snapshot.Attempts[0].Definition
	task.Agent, task.Role = task.Role, string(claim.RolePlanner)
	spawns, resumes := f.spawns(), f.resumes()
	for range 3 {
		f.reconcile("start the third launch in the role of its task")
	}
	started := f.rig.rt.CallsOf("Spawn")[spawns:]
	if len(started) != 1 || f.resumes() != resumes || started[0].Spec.Role != claim.RolePlanner {
		t.Fatalf("three passes made %d spawns (%+v) and %d resumes, want one process in a new session as role %s",
			len(started), started, f.resumes()-resumes, claim.RolePlanner)
	}
	conn := fake.NewConn()
	f.rig.conns.Register(f.second.Claim, conn)
	f.rig.sayReady(f.second.Claim, f.m)
	f.m.Wait()
	c := f.persisted()
	for _, prompt := range conn.Prompts() {
		if prompt.DeliveryID == f.notice || strings.Contains(prompt.Message, supervise.RelaunchSentence(f.dead.EndedWork)) {
			t.Fatalf("the new session was sent the recovery notice of the session before it: %+v", prompt)
		}
	}
	if c.Role != claim.RolePlanner || c.Abandoned.Session != f.dead.Session || c.Pending != nil && c.Pending.Relaunch() {
		t.Fatalf("the worker runs as role %s, abandoned session %q and holds %+v; want role %s, session %q abandoned and no recovery notice",
			c.Role, c.Abandoned.Session, c.Pending, claim.RolePlanner, f.dead.Session)
	}
}

// TestARecoveryWithNoSessionStartsInTheRoleOfItsTask: a retry in a fresh session leaves the worker of the dead recovery
// process with the notice, no session and the role of the work before. The task starts in its own role.
func TestARecoveryWithNoSessionStartsInTheRoleOfItsTask(t *testing.T) {
	t.Parallel()
	f := newSecondDeathRepair(t)
	task := &f.snapshot.Attempts[0].Definition
	task.Agent, task.Role = task.Role, string(claim.RolePlanner)
	if _, err := f.st.OpenTreeLifecycle(f.ctx, f.rig.project, custodyTestIssue, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	spawns, resumes := f.spawns(), f.resumes()
	if err := f.m.Handle(f.ctx, supervise.RequestAskedRetry{Claim: f.second.Claim, FreshSession: true, By: supervise.AskedByOperator}); err != nil {
		t.Fatal(err)
	}
	if c := f.persisted(); c.Session != "" || c.Role != claim.RoleImplementer || c.Pending == nil || c.Pending.ID != f.notice || f.starts() != spawns+resumes {
		t.Fatalf("premise: the retry left the worker %s as role %s with session %q, process %+v and message %+v, after %d starts; want role %s, no session, the recovery notice and no start",
			c.State, c.Role, c.Session, c.Locator, c.Pending, f.starts()-spawns-resumes, claim.RoleImplementer)
	}
	for range 3 {
		f.reconcile("start the third launch in the role of its task")
	}
	started := f.rig.rt.CallsOf("Spawn")[spawns:]
	if c := f.persisted(); len(started) != 1 || f.resumes() != resumes || started[0].Spec.Role != claim.RolePlanner || c.Role != claim.RolePlanner {
		t.Fatalf("three passes made %d spawns (%+v) and %d resumes and left the worker %s as role %s with message %+v, want one process as role %s",
			len(started), started, f.resumes()-resumes, c.State, c.Role, c.Pending, claim.RolePlanner)
	}
}

type recoveryProcessLookup struct {
	*fake.Runtime
	calls      int
	claim      claim.Token
	generation uint64
	found      bool
}

func (r *recoveryProcessLookup) FindTaskProcess(ctx context.Context, token claim.Token, generation uint64) (runtime.Locator, bool, error) {
	locator, found, err := r.Runtime.FindTaskProcess(ctx, token, generation)
	r.calls++
	r.claim, r.generation, r.found = token, generation, found
	return locator, found, err
}

// Control: an issue stop read before the launch path is entered refuses silently at
// launchSelectedTask's own gate, and must leave the exact predecessor end, the launch two row and
// the standalone notice as they were, so the repair above cannot be read as a licence to start a
// process a stop forbids.
func TestANativeTaskRecoveryReplacementWaitsOutTheIssueStop(t *testing.T) {
	t.Parallel()
	f := newSecondDeathRepair(t)
	starts := f.starts()

	f.stop("sami")
	if err := f.w.launchSelectedTask(f.ctx, f.snapshot, f.slot); err != nil {
		t.Fatalf("launch three while the issue is stopped: %v, want the gate's silent refusal", err)
	}
	held, c := f.latest(), f.persisted()
	if held.Launch != 2 || held.EndedAt != nil || held.ProcessGeneration != f.second.ProcessGeneration ||
		f.starts() != starts || len(f.client.retired) != 1 ||
		c.Generation != f.dead.Generation || c.Locator == nil || c.ProcessEndedAt().IsZero() ||
		c.Pending == nil || c.Pending.ID != f.notice {
		t.Fatalf("under the stop launch=%+v claim generation=%d locator=%v end=%+v pending=%+v starts=%d retired=%v, "+
			"want nothing reserved, started or retired and the exact predecessor end kept",
			held, c.Generation, c.Locator, c.ProcessEnded, c.Pending, f.starts()-starts, f.client.retired)
	}

	f.stop("")
	f.reconcile("start the third launch once the stop is lifted")
	third := f.latest()
	if third.Launch != 3 || third.ProcessGeneration != f.second.ProcessGeneration+1 || third.ProcessLocator == nil ||
		f.starts() != starts+1 || !slices.Equal(f.client.retired, []uint64{1, 2}) {
		t.Fatalf("after the stop was lifted launch=%+v starts=%d retired=%v, want launch three started once",
			third, f.starts()-starts, f.client.retired)
	}
}

// The stop lands after Dispatch confirmed launch three, while the claim's own launch write is in
// flight. The replacement's preparation refuses before it binds and before the runtime is called at
// all, so the reservation stays unbound while the claim's write has already taken the predecessor's
// end. Lifting the stop must start launch three under the same reservation and the same notice.
func TestANativeTaskRelaunchesAfterItsRecoveryReplacementIsStoppedBeforeItBinds(t *testing.T) {
	t.Parallel()
	f := newSecondDeathRepair(t)
	starts, writes := f.starts(), f.writes.calls
	f.writes.arm(f.dead.Generation)

	err := f.w.launchSelectedTask(f.ctx, f.snapshot, f.slot)

	// The injection first: a hook that never ran, or a stop that never landed, would read as a
	// clean pass at every assertion below it.
	if f.writes.fired != 1 || f.stoppedBy() != "sami" {
		t.Fatalf("the stop at the launch write fired %d times over %d claim writes and left the issue stopped by %q, "+
			"want one firing and the issue stopped", f.writes.fired, f.writes.calls-writes, f.stoppedBy())
	}
	c := f.persisted()
	if c.Generation != f.writes.wrote || c.Generation <= f.dead.Generation || c.Locator != nil || f.starts() != starts {
		t.Fatalf("after the stopped launch write the claim stands at generation %d with locator %v and %d starts, "+
			"want the generation %d that write took, no process and no runtime call",
			c.Generation, c.Locator, f.starts()-starts, f.writes.wrote)
	}
	if !errors.Is(err, errTaskLaunchHeld) || errors.Is(err, runtime.ErrProjectReleased) {
		t.Fatalf("launch three stopped while its launch write is in flight: %v, want the issue stop's own error, not %v", err, runtime.ErrProjectReleased)
	}
	reserved := f.latest()
	if reserved.Launch != 3 || reserved.ProcessGeneration != 0 || reserved.ProcessLocator != nil || reserved.Session != "" ||
		reserved.EndedAt != nil || c.State != supervise.StateQueued || !c.ProcessEndedAt().IsZero() ||
		c.Pending == nil || c.Pending.ID != f.notice || !c.Pending.Relaunch() || c.Pending.TaskLaunch != nil {
		t.Fatalf("after the stop at the launch write launch=%+v claim state=%s end=%+v pending=%+v, "+
			"want the third reservation unbound and unstarted under the same recovery notice %q",
			reserved, c.State, c.ProcessEnded, c.Pending, f.notice)
	}

	f.stop("")
	f.reconcile("start the third launch once the stop that caught its launch write is lifted")
	third, after := f.latest(), f.persisted()
	if third.Launch != 3 || third.BindingID != reserved.BindingID || third.ProcessGeneration != after.Generation ||
		third.ProcessLocator == nil || third.EndedAt != nil || f.starts() != starts+1 ||
		after.Locator == nil || after.Pending == nil || after.Pending.ID != f.notice ||
		!slices.Equal(f.client.retired, []uint64{1, 2}) {
		t.Fatalf("after the stop was lifted launch=%+v claim generation=%d locator=%v pending=%+v starts=%d retired=%v, "+
			"want launch three started under the same reservation and the same recovery notice %q",
			third, after.Generation, after.Locator, after.Pending, f.starts()-starts, f.client.retired, f.notice)
	}
}

// stopAtLaunchWrite stops the issue the moment the replacement's own launch write lands, which is
// the window between Dispatch's confirmation and the bind its preparation makes. It counts what it
// saw, so a test can say whether its injection ran at all.
type stopAtLaunchWrite struct {
	supervise.Store
	f     *secondDeathRepair
	armed bool
	after uint64
	calls int
	fired int
	wrote uint64
}

func (s *stopAtLaunchWrite) arm(after uint64) {
	s.armed, s.after = true, after
}

func (s *stopAtLaunchWrite) stopped(c supervise.Claim, err error) {
	s.calls++
	if err != nil || !s.armed || s.fired != 0 || c.Generation <= s.after || c.Locator != nil || c.State != supervise.StateLaunching {
		return
	}
	s.fired, s.wrote = s.fired+1, c.Generation
	s.f.stop("sami")
}

func (s *stopAtLaunchWrite) PutClaim(ctx context.Context, c supervise.Claim) (bool, error) {
	over, err := s.Store.PutClaim(ctx, c)
	s.stopped(c, err)
	return over, err
}

func (s *stopAtLaunchWrite) PutClaimAndDelivery(ctx context.Context, c supervise.Claim, d supervise.Delivery) (bool, error) {
	over, err := s.Store.PutClaimAndDelivery(ctx, c, d)
	s.stopped(c, err)
	return over, err
}
