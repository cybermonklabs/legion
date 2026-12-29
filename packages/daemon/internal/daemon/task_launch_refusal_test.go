package daemon

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	pacedLaunchRepo     = "acme/widgets"
	pacedLaunchPull     = 41
	pacedLaunchHead     = "afc27ea4919b09d87d4eded8c9fd40ff2636f666"
	pacedLaunchNextHead = "3c1f0a7b5d2e49886f0c1b7e24d95a6083bfe711"
	pacedLaunchInput    = "0b7c1c52-5f0c-4a53-9d2f-6d9d3a1f7f10"
	pacedLaunchRevision = 6
	pacedLaunchLine     = "task launch: Dispatch has not confirmed it"
)

var (
	contradictedLaunch = &dispatch.Error{Status: http.StatusServiceUnavailable, Code: "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE"}
	staleLaunch        = &dispatch.Error{Status: http.StatusConflict, Code: "RUN_REPORT_STALE"}
	unknownLaunch      = &dispatch.Error{Status: http.StatusNotFound, Code: "NOT_FOUND"}
)

type pacedLaunchDispatch struct {
	dispatch.Client
	dispatch.TaskIssueClient
	mu       sync.Mutex
	snapshot *dispatch.WorkflowSnapshot
	unread   error
	refuse   func(sent report.Binding) error
	sent     []report.Binding
}

func (d *pacedLaunchDispatch) WorkflowSnapshot(context.Context, string) (dispatch.WorkflowSnapshot, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.snapshot == nil {
		return dispatch.WorkflowSnapshot{}, unknownLaunch
	}
	if d.unread != nil {
		return dispatch.WorkflowSnapshot{}, d.unread
	}
	shown := *d.snapshot
	shown.Tasks, shown.Attempts = slices.Clone(shown.Tasks), slices.Clone(shown.Attempts)
	return shown, nil
}

func (d *pacedLaunchDispatch) ConfirmTaskLaunch(_ context.Context, issue, _ string, _ uint64, sent report.Binding) (report.Confirmation, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.sent = append(d.sent, sent)
	if err := d.refuse(sent); err != nil {
		return report.Confirmation{}, err
	}
	return report.Confirmation{ReportWriteRoute: report.DurableWriteRoute, Placement: &report.Placement{Workspace: "issue", PlaceKey: issue,
		Repository: sent.Repository, PullRequest: sent.PullRequest, Revision: sent.Revision}}, nil
}

func (d *pacedLaunchDispatch) change(edit func()) {
	d.mu.Lock()
	defer d.mu.Unlock()
	edit()
}

func (d *pacedLaunchDispatch) asked() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.sent)
}

type pacedLaunchRig struct {
	*issueRig
	t        *testing.T
	st       *store.Store
	w        *workflowRuntime
	dispatch *pacedLaunchDispatch
	logs     *syncBuffer
	task     string
	applied  chan struct{}
	fire     chan time.Time
	mu       sync.Mutex
	now      time.Time
	wait     time.Duration
}

func newPacedLaunchRig(t *testing.T, task dispatch.WorkflowTask, change func(*dispatch.WorkflowSnapshot)) *pacedLaunchRig {
	t.Helper()
	ctx := t.Context()
	p := &pacedLaunchRig{issueRig: newIssueRig(t), t: t, st: taskCustodyTestStore(t), logs: &syncBuffer{}, task: task.ID,
		applied: make(chan struct{}, 1), fire: make(chan time.Time), now: time.Unix(1_800_000_000, 0)}
	p.sup.store, p.sup.deps.Store, p.sup.deps.Specs = p.st, p.st, custodyPlacementSpecs{}
	take, err := p.st.ReserveTaskTake(ctx, custodyTestIssue, task.ID, 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	if _, err := p.st.Pool().Exec(ctx, "update issues set last_dispatch_seq = $2 where key = $1", custodyTestIssue, pacedLaunchRevision); err != nil {
		t.Fatal(err)
	}
	snapshot := &dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true, Status: "in_progress", Labeled: true, Revision: pacedLaunchRevision,
		Attempts: []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: task.ID, TeamRun: take.TeamRun, Definition: task, Current: true}},
		Tasks: []dispatch.WorkflowTaskSlot{{ID: task.ID, Key: task.ID, Role: task.Role, TeamRun: take.TeamRun, Attempt: custodyTestAttempt,
			LaunchReady: true, ReadinessRevision: pacedLaunchRevision}}}
	if change != nil {
		change(snapshot)
	}
	p.dispatch = &pacedLaunchDispatch{snapshot: snapshot, refuse: func(report.Binding) error { return nil }}
	p.w = &workflowRuntime{pool: p.st.Pool(), bootStore: p.st, records: record.NewStore(), dispatch: p.dispatch, dispatchProject: "LEGION",
		projectID: p.project, outbox: &outbox{supervisor: p.sup}, log: slog.New(slog.NewJSONHandler(p.logs, nil)), issueReconcileWake: make(chan struct{}, 1)}
	p.w.taskIssues, err = newTaskIssueQueue(p.w, p.dispatch, func(ctx context.Context, read dispatch.WorkflowSnapshot, _ intake.IssueHint) error {
		err := p.w.launchSelectedTask(ctx, read, read.Tasks[0])
		p.applied <- struct{}{}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	p.w.recheckAfter = func(wait time.Duration) <-chan time.Time {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.wait = wait
		return p.fire
	}
	loop, stop := context.WithCancel(ctx)
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		p.w.runIssueReconciliation(loop, nil, func() time.Time {
			p.mu.Lock()
			defer p.mu.Unlock()
			return p.now
		})
	}()
	t.Cleanup(func() { stop(); <-ended })
	return p
}

func (p *pacedLaunchRig) deliver() error {
	p.t.Helper()
	settled := make(chan error, 2)
	hint := intake.IssueHint{Issue: custodyTestIssue, Revision: pacedLaunchRevision, Event: 1, Kind: report.TaskGitHubReadinessChangedEvent}
	if !p.w.taskIssues.offer(p.ctx, hint, func(err error) { settled <- err }) {
		p.t.Fatal("the queue did not take the event")
	}
	testwait.Receive(p.t, "the event to reach the launch", p.applied)
	return testwait.Receive(p.t, "the event to settle", settled)
}

func (p *pacedLaunchRig) deliverSettled() {
	p.t.Helper()
	if err := p.deliver(); err != nil {
		p.t.Fatalf("the refused launch returned its event to the bus, which delivers it again every second: %v", err)
	}
}

func (p *pacedLaunchRig) nextPacedRead(asked int) {
	p.t.Helper()
	wait := testwait.Until(p.t, "the wait before the next paced read", func() (time.Duration, bool) {
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.wait, p.wait != 0
	})
	if least := productionRepositoryReads().retry.Initial; wait < least {
		p.t.Fatalf("the refused launch is read again after %s, want at least %s", wait, least)
	}
	if got := p.dispatch.asked(); got != asked {
		p.t.Fatalf("Dispatch got %d confirmations before the paced read, want %d", got, asked)
	}
	p.mu.Lock()
	p.now, p.wait = p.now.Add(wait), 0
	p.mu.Unlock()
	select {
	case p.fire <- time.Time{}:
	case <-testwait.Context(p.t).Done():
		p.t.Fatal("the loop took no due wait")
	}
	testwait.Receive(p.t, "the paced read to reach the launch", p.applied)
}

func (p *pacedLaunchRig) refuseBeforeTheProcess(refusal error) {
	p.dispatch.change(func() {
		p.dispatch.refuse = func(report.Binding) error {
			if len(p.dispatch.sent)%2 == 0 {
				return refusal
			}
			return nil
		}
	})
}

func (p *pacedLaunchRig) launch() store.SavedTaskLaunch {
	p.t.Helper()
	launch, found, err := p.st.LatestTaskLaunch(p.t.Context(), custodyTestIssue, p.task, custodyTestAttempt)
	if err != nil || !found {
		p.t.Fatalf("read the launch: found %t, %v", found, err)
	}
	return launch
}

func (p *pacedLaunchRig) waiting(warnings int, reason string) {
	p.t.Helper()
	launch := p.launch()
	c, found, err := p.st.ReadClaim(p.t.Context(), launch.Claim)
	if err != nil || !found || c.State != supervise.StateQueued || c.Locator != nil || c.Budgets.LaunchFailures != 0 {
		p.t.Fatalf("the refused launch's claim = %+v, found %t, %v, want it queued with no process and no launch charged", c, found, err)
	}
	if launch.Launch != 1 || launch.ProcessGeneration != 0 || launch.ProcessLocator != nil || len(p.rt.CallsOf("Spawn")) != 0 {
		p.t.Fatalf("the refused launch = %+v after %d spawns, want launch 1 bound to no process", launch, len(p.rt.CallsOf("Spawn")))
	}
	lines := loggedLines(p.t, p.logs.String(), pacedLaunchLine)
	if len(lines) != warnings {
		p.t.Fatalf("the log holds %d warnings of the refused launch, want %d", len(lines), warnings)
	}
	last := lines[len(lines)-1]
	if got, _ := last["error"].(string); last["level"] != "WARN" || last["issue"] != custodyTestIssue || last["task"] != p.task ||
		last["attempt"] != custodyTestAttempt || last["launch"] != float64(1) || !strings.Contains(got, reason) {
		p.t.Fatalf("the warning of the refused launch = %v, want its issue, task, attempt, launch and %q", last, reason)
	}
}

func (p *pacedLaunchRig) started(revision string) {
	p.t.Helper()
	calls, launch := p.rt.CallsOf("Spawn"), p.launch()
	if len(calls) != 1 || calls[0].Spec.ReviewHead != revision || launch.Launch != 1 || launch.ProcessGeneration == 0 {
		p.t.Fatalf("the confirmed launch = %+v with spawns %+v, want one process of launch 1 at %s", launch, calls, revision)
	}
	if p.w.taskIssues.owesRetry() {
		p.t.Fatal("the started launch still owes a paced read")
	}
}

func newProducingLaunchRig(t *testing.T) *pacedLaunchRig {
	t.Helper()
	task := dispatch.WorkflowTask{ID: "build", Role: "implementer", Repository: pacedLaunchRepo, PullRequest: pacedLaunchPull}
	return newPacedLaunchRig(t, task, func(s *dispatch.WorkflowSnapshot) {
		s.Attempts[0].PreparedPlacement = &report.Placement{Workspace: "issue", PlaceKey: custodyTestIssue,
			Repository: pacedLaunchRepo, PullRequest: pacedLaunchPull, Revision: pacedLaunchHead}
	})
}

func openPullAt(head string) []dispatch.WorkflowPull {
	return []dispatch.WorkflowPull{{Repository: pacedLaunchRepo, Number: pacedLaunchPull, Head: head, State: "open"}}
}

func TestARefusedLaunchSettlesItsEventAndStartsFromAPacedRead(t *testing.T) {
	t.Parallel()
	for name, refusal := range map[string]*dispatch.Error{
		"GitHub's answers contradict each other": contradictedLaunch,
		"the launch reads as stale":              staleLaunch,
		"the launch reads as unknown":            unknownLaunch,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newProducingLaunchRig(t)
			p.dispatch.change(func() { p.dispatch.refuse = func(report.Binding) error { return refusal } })
			p.deliverSettled()
			p.waiting(1, refusal.Code)
			p.nextPacedRead(1)
			p.waiting(2, refusal.Code)
			p.dispatch.change(func() { p.dispatch.refuse = func(report.Binding) error { return nil } })
			p.nextPacedRead(2)
			p.started(pacedLaunchHead)
			for i, sent := range p.dispatch.sent {
				if sent.BindingID != p.dispatch.sent[0].BindingID || sent.ReadinessRevision != pacedLaunchRevision {
					t.Fatalf("confirmation %d = %+v, want the first one's launch %+v", i+1, sent, p.dispatch.sent[0])
				}
			}
		})
	}
}

func TestACheckOfAHiddenReportStartsAtItsCommitOnceTheReportCanBeRead(t *testing.T) {
	t.Parallel()
	hidden := report.Receipt{ID: "report", Issue: custodyTestIssue, Run: pacedLaunchInput, Launch: 1, Status: report.Applied}
	p := newPacedLaunchRig(t, dispatch.WorkflowTask{ID: "check", Role: "tester", Repository: pacedLaunchRepo}, func(s *dispatch.WorkflowSnapshot) {
		s.Attempts[0].Inputs = []dispatch.WorkflowInput{{Attempt: pacedLaunchInput, Attests: true}}
		s.Attempts = append(s.Attempts, dispatch.WorkflowAttempt{ID: pacedLaunchInput, TaskKey: "build", TeamRun: s.Attempts[0].TeamRun,
			Definition: dispatch.WorkflowTask{ID: "build", Role: "implementer"}, Report: &hidden})
	})
	p.dispatch.change(func() {
		p.dispatch.refuse = func(sent report.Binding) error {
			if sent.Revision != pacedLaunchHead {
				return staleLaunch
			}
			return nil
		}
	})
	p.deliverSettled()
	p.waiting(1, staleLaunch.Code)
	p.nextPacedRead(1)
	p.waiting(2, staleLaunch.Code)
	p.dispatch.change(func() {
		readable := hidden
		readable.Commit = pacedLaunchHead
		p.dispatch.snapshot.Attempts[1].Report = &readable
	})
	p.nextPacedRead(2)
	p.started(pacedLaunchHead)
}

func TestALaunchWithoutAReadableHeadWaitsForAPacedRead(t *testing.T) {
	t.Parallel()
	p := newPacedLaunchRig(t, dispatch.WorkflowTask{ID: "check", Role: "tester", Repository: pacedLaunchRepo, PullRequest: pacedLaunchPull}, nil)
	p.deliverSettled()
	p.waiting(1, "names no commit of acme/widgets#41")
	p.nextPacedRead(0)
	p.waiting(2, "names no commit of acme/widgets#41")
	p.dispatch.change(func() {
		p.dispatch.snapshot.PullRequests = openPullAt(pacedLaunchNextHead)
	})
	p.nextPacedRead(0)
	p.started(pacedLaunchNextHead)
}

func TestAPreparedLaunchWhosePullMovedWaitsForItsPreparedCommit(t *testing.T) {
	t.Parallel()
	p := newProducingLaunchRig(t)
	p.dispatch.change(func() { p.dispatch.snapshot.PullRequests = openPullAt(pacedLaunchNextHead) })
	p.deliverSettled()
	p.waiting(1, "names no commit of acme/widgets#41")
	p.nextPacedRead(0)
	p.waiting(2, "names no commit of acme/widgets#41")
	p.dispatch.change(func() { p.dispatch.snapshot.PullRequests = openPullAt(pacedLaunchHead) })
	p.nextPacedRead(0)
	p.started(pacedLaunchHead)
}

func TestALaunchThatLostItsCustodyIsNotAskedAgain(t *testing.T) {
	t.Parallel()
	const successor = "5a0ad1f0-52a7-4a5e-b1c9-0ad8b3a9f0d2"
	at := time.Unix(1_800_000_000, 0)
	launchOf := func(l dispatch.WorkflowLaunch) func(*dispatch.WorkflowSnapshot) {
		return func(s *dispatch.WorkflowSnapshot) { s.Attempts[0].Launches = []dispatch.WorkflowLaunch{l} }
	}
	for name, lose := range map[string]func(*dispatch.WorkflowSnapshot){
		"another attempt holds the task": func(s *dispatch.WorkflowSnapshot) {
			replaced := s.Attempts[0]
			replaced.ID = successor
			s.Attempts[0].Current, s.Tasks[0].Attempt = false, successor
			s.Attempts = append(s.Attempts, replaced)
		},
		"another team run holds the task":           func(s *dispatch.WorkflowSnapshot) { s.Tasks[0].TeamRun = successor },
		"the attempt belongs to another team run":   func(s *dispatch.WorkflowSnapshot) { s.Attempts[0].TeamRun = successor },
		"the task became ready again":               func(s *dispatch.WorkflowSnapshot) { s.Tasks[0].ReadinessRevision++ },
		"the task is no longer ready":               func(s *dispatch.WorkflowSnapshot) { s.Tasks[0].LaunchReady = false },
		"the attempt is no longer current":          func(s *dispatch.WorkflowSnapshot) { s.Attempts[0].Current = false },
		"the attempt has its report":                func(s *dispatch.WorkflowSnapshot) { s.Attempts[0].Report = &report.Receipt{ID: "report"} },
		"the task is closed":                        func(s *dispatch.WorkflowSnapshot) { s.Tasks[0].ClosedAt = &at },
		"the task is cancelled":                     func(s *dispatch.WorkflowSnapshot) { s.Tasks[0].Cancelled = true },
		"the task left the plan":                    func(s *dispatch.WorkflowSnapshot) { s.Tasks = nil },
		"the issue is closed":                       func(s *dispatch.WorkflowSnapshot) { s.Open = false },
		"the launch is retired":                     launchOf(dispatch.WorkflowLaunch{Number: 1, Retired: true}),
		"the launch ended":                          launchOf(dispatch.WorkflowLaunch{Number: 1, EndedAt: &at}),
		"a later launch follows it":                 launchOf(dispatch.WorkflowLaunch{Number: 2}),
		"Dispatch shows this project no such issue": nil,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newProducingLaunchRig(t)
			p.dispatch.change(func() {
				p.dispatch.refuse = func(report.Binding) error {
					if lose == nil {
						p.dispatch.snapshot = nil
					} else {
						lose(p.dispatch.snapshot)
					}
					return staleLaunch
				}
			})
			p.deliverSettled()
			if asked, spawns := p.dispatch.asked(), len(p.rt.CallsOf("Spawn")); asked != 1 || spawns != 0 || p.w.taskIssues.owesRetry() {
				t.Fatalf("the lost launch got %d confirmations and %d processes, and owes a paced read: %t; want one confirmation alone",
					asked, spawns, p.w.taskIssues.owesRetry())
			}
			if lines := loggedLines(t, p.logs.String(), pacedLaunchLine); len(lines) != 0 {
				t.Fatalf("the lost launch is logged as waiting: %v", lines)
			}
		})
	}
}

func TestARefusedLaunchOfAStoppedIssueOwesNoRead(t *testing.T) {
	t.Parallel()
	p := newProducingLaunchRig(t)
	p.dispatch.change(func() {
		p.dispatch.refuse = func(report.Binding) error {
			if _, err := p.st.Pool().Exec(p.ctx, `update issues set stopped_by = 'LEGION-208' where key = $1`, custodyTestIssue); err != nil {
				return err
			}
			return staleLaunch
		}
	})
	p.deliverSettled()
	if p.w.taskIssues.owesRetry() || p.dispatch.asked() != 1 {
		t.Fatalf("the stopped issue's launch got %d confirmations and owes a paced read: %t", p.dispatch.asked(), p.w.taskIssues.owesRetry())
	}
}

func TestAnOutageDuringALaunchReturnsItsEvent(t *testing.T) {
	t.Parallel()
	p := newProducingLaunchRig(t)
	outage := &dispatch.Error{Status: http.StatusServiceUnavailable, Code: "RUN_REPORT_BUSY"}
	p.dispatch.change(func() { p.dispatch.refuse = func(report.Binding) error { return outage } })
	if err := p.deliver(); !errors.Is(err, outage) || p.w.taskIssues.owesRetry() {
		t.Fatalf("the event of a launch Dispatch could not answer settled with %v and owes a paced read: %t, want it returned to the bus",
			err, p.w.taskIssues.owesRetry())
	}
}

func TestAFailedCustodyReadAfterARefusalLeavesTheLaunchToThePacedRead(t *testing.T) {
	t.Parallel()
	p := newProducingLaunchRig(t)
	outage := &dispatch.Error{Status: http.StatusBadGateway, Code: "UPSTREAM_DOWN"}
	p.dispatch.change(func() {
		p.dispatch.refuse = func(report.Binding) error {
			p.dispatch.unread = outage
			return staleLaunch
		}
	})
	p.deliverSettled()
	p.waiting(1, outage.Code)
	p.dispatch.change(func() {
		p.dispatch.unread = nil
		p.dispatch.refuse = func(report.Binding) error { return nil }
	})
	p.nextPacedRead(1)
	p.started(pacedLaunchHead)
}

func TestAnImportedStartRefusedAfterItsAdoptionIsDeliveredOnce(t *testing.T) {
	t.Parallel()
	task := dispatch.WorkflowTask{ID: "build", Role: "implementer", Repository: pacedLaunchRepo, PullRequest: pacedLaunchPull}
	p := newPacedLaunchRig(t, task, func(s *dispatch.WorkflowSnapshot) { s.PullRequests = openPullAt(pacedLaunchHead) })
	worker := mustClaimToken(t, custodyTestIssue, claim.RoleImplementer)
	recordImportedQueuedStart(t, p.st, worker, p.dispatch.snapshot.Attempts[0].TeamRun)
	queued := supervise.Delivery{ID: bootStoreQueuedDelivery, Task: "Build it as the earlier release asked.", Role: claim.RoleImplementer,
		Generation: 1, Entry: 7, PlanTask: "build", QueuedAt: time.Now().UTC().Add(-time.Minute)}
	held := supervise.Claim{Token: worker, Project: p.project, Tree: custodyTestIssue, Issue: custodyTestIssue,
		Role: claim.RoleImplementer, State: supervise.StateQueued, Pending: &queued}
	if _, err := p.st.PutClaimAndDelivery(p.ctx, held, queued); err != nil {
		t.Fatal(err)
	}
	if _, err := p.sup.restore(p.ctx, []supervise.Claim{held}); err != nil {
		t.Fatal(err)
	}
	conn := fake.NewConn()
	p.conns.Register(worker, conn)

	p.refuseBeforeTheProcess(staleLaunch)
	p.deliverSettled()
	p.waiting(1, staleLaunch.Code)
	if c, _, err := p.st.ReadClaim(p.ctx, worker); err != nil || c.Pending == nil || c.Pending.ID != queued.ID || c.Pending.TaskLaunch == nil {
		t.Fatalf("the refused start's claim holds %+v, %v, want the imported delivery bound to the launch", c.Pending, err)
	}
	p.nextPacedRead(2)
	p.waiting(2, staleLaunch.Code)
	p.dispatch.change(func() {
		p.dispatch.snapshot.PullRequests = openPullAt(pacedLaunchNextHead)
		p.dispatch.refuse = func(report.Binding) error { return nil }
	})
	p.nextPacedRead(4)
	p.started(pacedLaunchNextHead)

	machine, unpin, found, err := p.sup.MachineOf(p.ctx, worker)
	if err != nil || !found {
		t.Fatalf("load the started worker: found %t, %v", found, err)
	}
	defer unpin()
	p.sayReady(worker, machine)
	p.deliverSettled()
	machine.Wait()
	prompts := conn.Prompts()
	if len(prompts) != 1 || prompts[0].DeliveryID != queued.ID || !strings.Contains(prompts[0].Message, pacedLaunchNextHead) ||
		strings.Contains(prompts[0].Message, pacedLaunchHead) {
		t.Fatalf("the started worker got %+v, want the imported delivery once, naming %s alone", prompts, pacedLaunchNextHead)
	}
}

type heldStartOutage struct {
	supervise.Store
	down atomic.Bool
}

func (s *heldStartOutage) PutClaim(ctx context.Context, c supervise.Claim) (bool, error) {
	if s.down.Load() && c.State == supervise.StateQueued && c.Generation != 0 {
		return false, &pgconn.PgError{Code: "57P03", Message: "the database system is starting up"}
	}
	return s.Store.PutClaim(ctx, c)
}

func TestARefusalWhoseQueuedClaimIsNotWrittenReturnsItsEvent(t *testing.T) {
	t.Parallel()
	p := newProducingLaunchRig(t)
	writes := &heldStartOutage{Store: p.st}
	p.sup.deps.Store = writes
	p.refuseBeforeTheProcess(staleLaunch)
	writes.down.Store(true)
	var unwritten *pgconn.PgError
	if err := p.deliver(); !errors.As(err, &unwritten) || p.w.taskIssues.owesRetry() {
		t.Fatalf("the event of a refused start whose claim was not written settled with %v and owes a paced read: %t, want the failed write returned to the bus",
			err, p.w.taskIssues.owesRetry())
	}
	writes.down.Store(false)
	p.dispatch.change(func() { p.dispatch.refuse = func(report.Binding) error { return nil } })
	p.deliverSettled()
	p.started(pacedLaunchHead)
}

type pacedPodSpecs struct{ custodyPlacementSpecs }

func (s pacedPodSpecs) SpawnSpec(ctx context.Context, c supervise.Claim) (runtime.SpawnSpec, error) {
	spec, err := s.custodyPlacementSpecs.SpawnSpec(ctx, c)
	launch, _ := taskLaunchFrom(ctx)
	spec.Claim, spec.Generation, spec.WaitForPodRound = c.Token, c.Generation, true
	spec.PrepareTaskPodStart = func(ctx context.Context, loc runtime.Locator) error {
		return launch.PreparePod(ctx, loc, spec.RoleType)
	}
	return spec, err
}

func TestARefusalRightBeforeTheProcessStartsBindsNoneAndChargesNoLaunch(t *testing.T) {
	t.Parallel()
	for _, pod := range []bool{false, true} {
		t.Run(map[bool]string{false: "tmux", true: "pod"}[pod], func(t *testing.T) {
			t.Parallel()
			task := dispatch.WorkflowTask{ID: "check", Role: "reviewer", Type: "review", Repository: pacedLaunchRepo, PullRequest: pacedLaunchPull}
			p := newPacedLaunchRig(t, task, func(s *dispatch.WorkflowSnapshot) {
				s.PullRequests = openPullAt(pacedLaunchHead)
			})
			if pod {
				p.sup.deps.Runtime, p.sup.deps.Specs = &productionPodRuntime{Runtime: p.rt}, pacedPodSpecs{}
			}
			p.refuseBeforeTheProcess(staleLaunch)
			p.deliverSettled()
			p.waiting(1, staleLaunch.Code)
			for pass := range p.sup.deps.Limits.LaunchFailures + 1 {
				p.nextPacedRead(2 * (pass + 1))
				p.waiting(pass+2, staleLaunch.Code)
			}
			p.dispatch.change(func() { p.dispatch.refuse = func(report.Binding) error { return nil } })
			p.nextPacedRead(p.dispatch.asked())
			p.started(pacedLaunchHead)
		})
	}
}
