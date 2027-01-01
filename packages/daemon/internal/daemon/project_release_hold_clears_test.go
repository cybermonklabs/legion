package daemon

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

// TestProjectReleaseKeepsAnUnfinishedTaskPastTheBoundAndTakesItsPodOnceItsHoldClears releases two issue pods,
// each with a started implementer that has begun a task Dispatch holds no report of: LEGION-212's agent is in a
// wait it declared on the task, LEGION-213's is between turns. Both send a quiet activity report. Past the bound,
// each keeps its original agent, task and pod. The release then takes each pod once its last hold clears: the
// holder exits, the task completes, or the plan removes the task.
func TestProjectReleaseKeepsAnUnfinishedTaskPastTheBoundAndTakesItsPodOnceItsHoldClears(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		clear func(t *testing.T, a *heldTaskAgent, ends *taskEnds)
	}{
		{
			name: "the last holder exits",
			clear: func(t *testing.T, a *heldTaskAgent, _ *taskEnds) {
				if err := a.machine.Handle(context.Background(), supervise.RequestExit{Claim: a.row.Claim, Generation: a.row.ProcessGeneration,
					Session: a.row.Session, Reason: "the agent ended"}); err != nil {
					t.Fatalf("report the exit of %s's implementer: %v", a.issue, err)
				}
				a.machine.Wait()
			},
		},
		{
			name:  "the task completes",
			clear: func(_ *testing.T, a *heldTaskAgent, ends *taskEnds) { a.read(ends, taskReportTaken) },
		},
		{
			name:  "the task is lost by removal",
			clear: func(_ *testing.T, a *heldTaskAgent, ends *taskEnds) { a.read(ends, taskRemoved) },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			waiting, between := startHeldTaskAgent(t, sup, "LEGION-212", true, false), startHeldTaskAgent(t, sup, "LEGION-213", false, false)
			ends := &taskEnds{}
			waiting.read(ends, taskRunning)
			between.read(ends, taskRunning)
			rel := startHeldRelease(t, sup, ends, waiting, between)

			past := time.Until(rel.boundAt) + 2*time.Second
			if testwait.Holds(past, testwait.Poll, func() bool { return len(rel.deleted()) != 0 || rel.finishWrites() != 0 }) {
				t.Fatalf("the release deleted the pods of %v and wrote its finish %d times by %s past its bound %s, while each pod's implementer had an unfinished task; want both pods kept",
					rel.deleted(), rel.finishWrites(), 2*time.Second, rel.boundAt.Format(time.RFC3339Nano))
			}
			for _, a := range []*heldTaskAgent{waiting, between} {
				a.kept(t, ends, rel)
			}

			tc.clear(t, waiting, ends)
			testwait.Eventually(t, "the waiting implementer's pod deleted once its hold cleared, or the release's finish", func() bool {
				return slices.Contains(rel.deleted(), waiting.issue) || rel.finishWrites() != 0
			})
			from := rel.readsOf(between.row.Claim)
			testwait.Eventually(t, "three more reads of the activity report of the implementer between turns", func() bool {
				return rel.readsOf(between.row.Claim) >= from+3 || rel.finishWrites() != 0
			})
			if deleted, finishes := rel.deleted(), rel.finishWrites(); !slices.Equal(deleted, []string{waiting.issue}) || finishes != 0 {
				t.Fatalf("once the hold of %s cleared, the release deleted the pods of %v and wrote its finish %d times, want only %s's pod deleted and %s's kept",
					waiting.issue, deleted, finishes, waiting.issue, between.issue)
			}
			between.kept(t, ends, rel)

			tc.clear(t, between, ends)
			var result api.ProjectReleaseResult
			if err := json.Unmarshal(testwait.Receive(t, "the release's finish", rel.finished), &result); err != nil {
				t.Fatalf("decode the finished result: %v", err)
			}
			for _, a := range []*heldTaskAgent{waiting, between} {
				if line := releaseLine(t, api.ProjectReleaseResponse{Result: result}, a.sandbox.Name); line.Outcome != api.ReleaseDeleted || len(line.Asked) != 0 {
					t.Errorf("the line of %s's pod is %s, want it deleted with nobody asked", a.issue, lineJSON(line))
				}
			}
			if deleted := rel.deleted(); !slices.Equal(deleted, []string{waiting.issue, between.issue}) {
				t.Errorf("the release deleted the pods of %v, want %s's and %s's", deleted, waiting.issue, between.issue)
			}
			rel.pods.mu.Lock()
			defer rel.pods.mu.Unlock()
			if reads := len(rel.pods.reads) + len(rel.pods.launcherReads); reads != 0 {
				t.Errorf("the release read a workspace %d times through a role's shim and %d through a pod's launcher, want no read",
					len(rel.pods.reads), len(rel.pods.launcherReads))
			}
		})
	}
}

// TestProjectReleaseTakesThePodOfATaskAgentWhoseProcessEnded releases two issue pods whose implementers began a
// task Dispatch holds no report of. The daemon recorded the end of LEGION-214's process while its idle claim still
// names that process, as a boot restores a claim whose stored end its machine has not yet acted on: an agent whose
// process ended holds nothing, so the release takes that pod without waiting. LEGION-212's agent, alive in a wait it
// declared, is the control: the same release keeps its pod until Dispatch takes its report.
func TestProjectReleaseTakesThePodOfATaskAgentWhoseProcessEnded(t *testing.T) {
	t.Parallel()
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	waiting, exited := startHeldTaskAgent(t, sup, "LEGION-212", true, false), startHeldTaskAgent(t, sup, "LEGION-214", false, true)
	if c := exited.machine.View().Claim; c.State != supervise.StateIdle || c.Locator == nil || c.ProcessEndedAt().IsZero() || c.Pending == nil {
		t.Fatalf("the premise: %s's implementer is %s at %+v with its process end at %s and the delivery %+v, want it idle, naming its process, with that process's end recorded and its begun task",
			exited.issue, c.State, c.Locator, c.ProcessEndedAt(), c.Pending)
	}
	ends := &taskEnds{}
	waiting.read(ends, taskRunning)
	exited.read(ends, taskRunning)
	rel := startHeldRelease(t, sup, ends, waiting, exited)

	past := time.Until(rel.boundAt) + 2*time.Second
	if !testwait.Holds(past, testwait.Poll, func() bool { return slices.Contains(rel.deleted(), exited.issue) || rel.finishWrites() != 0 }) {
		t.Fatalf("by %s past its bound %s the release deleted the pods of %v, want %s's pod deleted: its implementer's process ended, so its task holds nothing",
			2*time.Second, rel.boundAt.Format(time.RFC3339Nano), rel.deleted(), exited.issue)
	}
	if deleted, finishes := rel.deleted(), rel.finishWrites(); !slices.Equal(deleted, []string{exited.issue}) || finishes != 0 {
		t.Fatalf("the release deleted the pods of %v and wrote its finish %d times, want only %s's pod deleted and %s's kept",
			deleted, finishes, exited.issue, waiting.issue)
	}
	waiting.kept(t, ends, rel)

	waiting.read(ends, taskReportTaken)
	var result api.ProjectReleaseResult
	if err := json.Unmarshal(testwait.Receive(t, "the release's finish", rel.finished), &result); err != nil {
		t.Fatalf("decode the finished result: %v", err)
	}
	for _, a := range []*heldTaskAgent{waiting, exited} {
		if line := releaseLine(t, api.ProjectReleaseResponse{Result: result}, a.sandbox.Name); line.Outcome != api.ReleaseDeleted || len(line.Asked) != 0 {
			t.Errorf("the line of %s's pod is %s, want it deleted with nobody asked", a.issue, lineJSON(line))
		}
	}
}

// heldTaskAgent is the implementer of an issue pod, idle with a task it began an hour ago, whose activity report
// is quiet: it names no subagent and no background job. When waiting, Dispatch holds the wait the agent declared
// on the task's attempt; between turns, it holds none. When ended, the daemon recorded the end of its process while
// its claim still names it.
type heldTaskAgent struct {
	issue   string
	sandbox runtime.ProjectSandbox
	machine *supervise.Machine
	row     store.SavedTaskLaunch
	waiting bool
	before  supervise.Claim
}

func startHeldTaskAgent(t *testing.T, sup *supervisor, issue string, waiting, ended bool) *heldTaskAgent {
	t.Helper()
	token := mustClaimToken(t, issue, claim.RoleImplementer)
	lower := strings.ToLower(issue)
	row := store.SavedTaskLaunch{Claim: token, Session: "ses_" + lower, ProcessGeneration: 1}
	row.Issue, row.Task, row.Attempt, row.Launch = issue, "build", "attempt-"+lower, 1
	row.TeamRun, row.BindingID = "team-"+lower, "binding-"+lower
	launch := row.TaskLaunch
	begun := time.Now().Add(-time.Hour)
	c := supervise.Claim{Token: token, Project: "legion", Tree: issue, Issue: issue,
		Role: claim.RoleImplementer, Generation: row.ProcessGeneration, Session: row.Session, State: supervise.StateIdle,
		Locator: workingPane(token), ActivityAt: time.Now(),
		Pending: &supervise.Delivery{ID: "delivery-" + lower, TaskLaunch: &launch, Prompted: true, DeliveredAt: begun, ConfirmedAt: begun}}
	if ended {
		c.ProcessEnded = supervise.EndedProcess{At: time.Now(), Generation: c.Generation, Incarnation: c.Locator.Incarnation}
	}
	m, _, err := createPinnedForTest(t, sup, context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	return &heldTaskAgent{issue: issue, machine: m, row: row, waiting: waiting, before: m.View().Claim,
		sandbox: runtime.ProjectSandbox{Name: "legion-legion-" + lower, Kind: runtime.ProjectSandboxIssue, Issue: issue, Tree: issue,
			PodUID: "uid-" + lower, ConfiguredImage: true}}
}

type taskReading int

const (
	taskRunning taskReading = iota
	taskReportTaken
	taskRemoved
)

// read is the task reconcile's reading of the agent's issue: the task's attempt current, its report taken or its
// slot cancelled as the reading says, and the agent's declared wait standing while it waits.
func (a *heldTaskAgent) read(ends *taskEnds, reading taskReading) {
	attempt := dispatch.WorkflowAttempt{ID: a.row.Attempt, TaskKey: a.row.Task, TeamRun: a.row.TeamRun, Current: true}
	if reading == taskReportTaken {
		attempt.Report = takenReport(a.row)
	}
	snapshot := dispatch.WorkflowSnapshot{Issue: a.issue, Attempts: []dispatch.WorkflowAttempt{attempt}}
	if reading == taskRemoved {
		snapshot.Tasks = []dispatch.WorkflowTaskSlot{{Key: a.row.Task, TeamRun: a.row.TeamRun, Attempt: a.row.Attempt, Cancelled: true}}
	}
	if a.waiting {
		id := "wait-" + a.row.Attempt
		snapshot.People = &dispatch.WorkflowPeople{Waits: []dispatch.WorkflowWait{{ID: id, TaskWait: &report.TaskWait{ID: id,
			Task: a.row.Task, Attempt: a.row.Attempt, Launch: a.row.Launch, Session: a.row.Session, WaitingOn: "the merge queue",
			WakeAt: time.Now().Add(time.Hour), DeclaredAt: time.Now(), Current: true}}}}
	}
	ends.read(snapshot, []store.SavedTaskLaunch{a.row})
}

// kept fails the test unless the release keeps what it found: the same claim, session, generation and process,
// unstopped; the same begun task, its launch still bound to that process; the same Sandbox, listed waiting and
// neither suspended nor deleted; and the quiet report read while it waits.
func (a *heldTaskAgent) kept(t *testing.T, ends *taskEnds, rel *heldRelease) {
	t.Helper()
	now := a.machine.View().Claim
	if now.Token != a.before.Token || now.Session != a.before.Session || now.Generation != a.before.Generation ||
		now.State != supervise.StateIdle || now.ProjectReleaseStopped || !reflect.DeepEqual(now.Locator, a.before.Locator) ||
		!now.ProcessEndedAt().IsZero() {
		t.Errorf("%s's implementer is %s %s on session %q generation %d at %+v (release mark %t, process ended %s), want the original agent: idle on session %q generation %d at %+v",
			a.issue, now.Token, now.State, now.Session, now.Generation, now.Locator, now.ProjectReleaseStopped, now.ProcessEndedAt(),
			a.before.Session, a.before.Generation, a.before.Locator)
	}
	if p := now.Pending; p == nil || p.ID != a.before.Pending.ID || p.TaskLaunch == nil || *p.TaskLaunch != a.row.TaskLaunch ||
		!p.ConfirmedAt.Equal(a.before.Pending.ConfirmedAt) {
		t.Errorf("%s's implementer holds the delivery %+v, want its begun delivery %s of attempt %s launch %d", a.issue, p,
			a.before.Pending.ID, a.row.Attempt, a.row.Launch)
	}
	if a.row.Claim != now.Token || a.row.Session != now.Session || a.row.ProcessGeneration != now.Generation || !ends.boundOpen(now) ||
		ends.ended(a.row.TaskLaunch) {
		t.Errorf("the launch of %s's task (binding %s) is bound to %s session %q generation %d, open %t, ended %t; want it bound open to the implementer's process",
			a.issue, a.row.BindingID, a.row.Claim, a.row.Session, a.row.ProcessGeneration, ends.boundOpen(now), ends.ended(a.row.TaskLaunch))
	}
	if stored, ok, err := rel.ReadClaim(context.Background(), a.row.Claim); err != nil || !ok || stored.State != supervise.StateIdle ||
		stored.Session != a.row.Session || stored.Generation != a.row.ProcessGeneration || stored.ProjectReleaseStopped {
		t.Errorf("%s's implementer is stored %s on session %q generation %d with the release mark %t (%t, %v), want it stored idle as it was",
			a.issue, stored.State, stored.Session, stored.Generation, stored.ProjectReleaseStopped, ok, err)
	}
	line, listed := rel.line(a.sandbox.Name)
	if !listed || line.Issue != a.issue || line.Kind != runtime.ProjectSandboxIssue || line.Outcome != api.ReleaseWaiting {
		t.Errorf("the release records %s's pod as %s (listed %t), want it listed waiting", a.issue, lineJSON(line), listed)
	}
	rel.pods.mu.Lock()
	suspended, removed := slices.Contains(rel.pods.deleted, a.issue), slices.Contains(rel.pods.removed, a.sandbox.Name)
	rel.pods.mu.Unlock()
	if suspended || removed {
		t.Errorf("the release suspended (%t) or deleted (%t) the Sandbox %s of pod %s, want it standing", suspended, removed, a.sandbox.Name, a.sandbox.PodUID)
	}
	if reads := rel.readsOf(a.row.Claim); reads == 0 {
		t.Errorf("the release read no activity report of %s's implementer, want its quiet report read while the task holds the pod", a.issue)
	}
}

// heldRelease is a release over the pods of held task agents. It keeps the result the release last recorded and
// counts the reads of each claim's activity report.
type heldRelease struct {
	*releaseRecord
	pods    *releasePods
	boundAt time.Time

	mu       sync.Mutex
	recorded api.ProjectReleaseResult
	reads    map[claim.Token]int
}

func startHeldRelease(t *testing.T, sup *supervisor, ends *taskEnds, agents ...*heldTaskAgent) *heldRelease {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	rel := &heldRelease{pods: &releasePods{}, reads: map[claim.Token]int{}}
	var stop []store.ProjectReleaseClaim
	for _, a := range agents {
		rel.pods.sandboxes = append(rel.pods.sandboxes, a.sandbox)
		stop = append(stop, store.ProjectReleaseClaim{Token: a.row.Claim, Tree: a.issue, Issue: a.issue, Role: claim.RoleImplementer,
			Session: a.row.Session, State: supervise.StateIdle})
	}
	rel.releaseRecord = &releaseRecord{claims: sup.deps.Store.(*outboxClaimStore), finished: make(chan json.RawMessage, 1), stop: stop,
		activityRead: func(token claim.Token) {
			rel.mu.Lock()
			defer rel.mu.Unlock()
			rel.reads[token]++
		}}
	r := testReleaser(ctx, &projectRelease{}, rel, sup, rel.pods)
	r.reread, r.taskEnds = reportReleaseReread, ends
	view, started, err := r.Start(ctx, taskReleaseBound, false)
	if err != nil || !started {
		t.Fatalf("Start = started %v, %v; want the release started", started, err)
	}
	rel.boundAt = view.BoundAt
	return rel
}

func (rel *heldRelease) RecordProjectRelease(_ context.Context, _ int64, result json.RawMessage) error {
	var recorded api.ProjectReleaseResult
	if err := json.Unmarshal(result, &recorded); err != nil {
		return err
	}
	rel.mu.Lock()
	defer rel.mu.Unlock()
	rel.recorded = recorded
	return nil
}

func (rel *heldRelease) line(name string) (api.ReleasedSandbox, bool) {
	rel.mu.Lock()
	defer rel.mu.Unlock()
	return releaseLineNow(api.ProjectReleaseResponse{Result: rel.recorded}, name)
}

func (rel *heldRelease) readsOf(token claim.Token) int {
	rel.mu.Lock()
	defer rel.mu.Unlock()
	return rel.reads[token]
}

func (rel *heldRelease) deleted() []string {
	rel.pods.mu.Lock()
	defer rel.pods.mu.Unlock()
	deleted := slices.Clone(rel.pods.deleted)
	slices.Sort(deleted)
	return deleted
}
