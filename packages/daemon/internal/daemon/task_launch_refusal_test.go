package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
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
	pacedLaunchPlan     = "c1d7e3f4-60a5-4f0e-8f6c-2b4a7d9e5c31"
	pacedLaunchRevision = 6
	pacedLaunchLine     = "task launch: Dispatch has not confirmed it"
)

var (
	contradictedLaunch = &dispatch.Error{Status: http.StatusServiceUnavailable, Code: "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE"}
	staleLaunch        = &dispatch.Error{Status: http.StatusConflict, Code: "RUN_REPORT_CONFLICT"}
	unknownLaunch      = &dispatch.Error{Status: http.StatusNotFound, Code: "NOT_FOUND"}
	launchNotHeld      = &dispatch.Error{Status: http.StatusNotFound, Code: "RUN_REPORT_NOT_FOUND"}
)

type pacedLaunchDispatch struct {
	dispatch.Client
	dispatch.TaskIssueClient
	dispatch.TaskPlanClient
	mu       sync.Mutex
	snapshot *dispatch.WorkflowSnapshot
	own      *dispatch.WorkflowSnapshot
	team     func() (dispatch.WorkflowSnapshot, error)
	unread   error
	event    json.RawMessage
	refuse   func(sent report.Binding) error
	worktree bool
	sent     []report.Binding
}

func (d *pacedLaunchDispatch) WorkflowSnapshot(_ context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.team != nil && issue == custodyTestIssue {
		return d.team()
	}
	if d.snapshot == nil {
		return dispatch.WorkflowSnapshot{}, unknownLaunch
	}
	if d.unread != nil {
		return dispatch.WorkflowSnapshot{}, d.unread
	}
	shown := *d.of(issue)
	shown.Tasks, shown.Attempts = slices.Clone(shown.Tasks), slices.Clone(shown.Attempts)
	return shown, nil
}

func (d *pacedLaunchDispatch) of(issue string) *dispatch.WorkflowSnapshot {
	if d.own != nil && issue == d.own.Issue {
		return d.own
	}
	return d.snapshot
}

func (d *pacedLaunchDispatch) ListIssues(ctx context.Context, project string, statuses []string) ([]dispatch.IssueSummary, error) {
	if d.Client != nil {
		return d.Client.ListIssues(ctx, project, statuses)
	}
	return nil, nil
}

func (*pacedLaunchDispatch) OutsideTaskGrants(context.Context, string) ([]dispatch.OutsideTaskGrant, error) {
	return nil, nil
}

func (d *pacedLaunchDispatch) IssueEvent(ctx context.Context, issue string, id int64) (json.RawMessage, bool, error) {
	if d.Client != nil {
		return d.Client.IssueEvent(ctx, issue, id)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.event, d.event != nil, nil
}

func (d *pacedLaunchDispatch) IssueRow(ctx context.Context, issue string) (dispatch.Issue, error) {
	if d.Client != nil {
		return d.Client.IssueRow(ctx, issue)
	}
	shown, err := d.WorkflowSnapshot(ctx, issue)
	if err != nil {
		return dispatch.Issue{}, err
	}
	row := dispatch.Issue{Key: shown.Issue, Project: shown.Project, Title: "Build the fixture", Status: shown.Status, Rank: "A",
		HandedOver: shown.Labeled, LastSeq: shown.Revision, ResolvedRepo: pacedLaunchRepo}
	if shown.Parent != nil {
		row.Parent = &shown.Parent.Issue
	}
	return row, nil
}

func (d *pacedLaunchDispatch) EventsPage(ctx context.Context, issue string, after int64) (dispatch.EventPage, error) {
	if d.Client != nil {
		return d.Client.EventsPage(ctx, issue, after)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	page := dispatch.EventPage{Last: d.snapshot.Revision}
	if d.event != nil && after < d.snapshot.Revision {
		page.Events = []json.RawMessage{d.event}
	}
	return page, nil
}

func (d *pacedLaunchDispatch) EventsAfter(ctx context.Context, issue string, after int64) ([]json.RawMessage, error) {
	if d.Client != nil {
		return d.Client.EventsAfter(ctx, issue, after)
	}
	page, err := d.EventsPage(ctx, issue, after)
	return page.Events, err
}

func (d *pacedLaunchDispatch) ConfirmTaskLaunch(_ context.Context, issue, attempt string, number uint64, sent report.Binding) (report.Confirmation, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.sent = append(d.sent, sent)
	if err := d.refuse(sent); err != nil {
		return report.Confirmation{}, err
	}
	held := d.of(issue)
	at := slices.IndexFunc(held.Attempts, func(a dispatch.WorkflowAttempt) bool { return a.ID == attempt })
	if at < 0 {
		return report.Confirmation{}, unknownLaunch
	}
	placement := report.Placement{Workspace: "issue", PlaceKey: issue, Repository: sent.Repository, PullRequest: sent.PullRequest, Revision: sent.Revision}
	if d.worktree {
		placement.Workspace = "worktree"
		placement.PlaceKey = claim.TaskBranch(issue, held.Attempts[at].TaskKey)
	}
	launches := slices.Clone(held.Attempts[at].Launches)
	row := slices.IndexFunc(launches, func(l dispatch.WorkflowLaunch) bool { return l.Number == number })
	if row < 0 {
		row = len(launches)
		launches = append(launches, dispatch.WorkflowLaunch{Number: number, BindingID: sent.BindingID, Placement: &placement, ReportWriteRoute: report.DurableWriteRoute})
	}
	if launches[row].BindingID != sent.BindingID || *launches[row].Placement != placement {
		return report.Confirmation{}, staleLaunch
	}
	launches[row].Session = cmp.Or(sent.Session, launches[row].Session)
	held.Attempts[at].Launches = launches
	return report.Confirmation{ReportWriteRoute: report.DurableWriteRoute, Placement: &placement}, nil
}

func (d *pacedLaunchDispatch) TaskLaunchEligible(_ context.Context, launch claim.TaskLaunch, session string, proof claim.TaskLaunchProof) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return session != "" && slices.ContainsFunc(d.snapshot.Attempts, func(a dispatch.WorkflowAttempt) bool {
		return a.ID == launch.Attempt && a.Current && a.TeamRun == proof.TeamRun && slices.ContainsFunc(a.Launches, func(l dispatch.WorkflowLaunch) bool {
			return l.Number == launch.Launch && l.BindingID == proof.BindingID && l.Session == session && !l.Retired
		})
	}), nil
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
	issue    string
	task     string
	applied  chan struct{}
	fire     chan time.Time
	mu       sync.Mutex
	now      time.Time
	wait     time.Duration
}

func newPacedLaunchRig(t *testing.T, task dispatch.WorkflowTask, change func(*dispatch.WorkflowSnapshot)) *pacedLaunchRig {
	t.Helper()
	ctx, st := t.Context(), taskCustodyTestStore(t)
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, task.ID, 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, "update issues set last_dispatch_seq = $2 where key = $1", custodyTestIssue, pacedLaunchRevision); err != nil {
		t.Fatal(err)
	}
	snapshot := &dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true, Status: "in_progress", Labeled: true, Revision: pacedLaunchRevision,
		Attempts: []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: task.ID, TeamRun: take.TeamRun, Definition: task, Current: true}},
		Tasks: []dispatch.WorkflowTaskSlot{{ID: task.ID, Key: task.ID, Role: task.Role, TeamRun: take.TeamRun, Attempt: custodyTestAttempt,
			LaunchReady: true, ReadinessRevision: pacedLaunchRevision}}}
	if change != nil {
		change(snapshot)
	}
	return runPacedLaunchRig(t, st, snapshot, task.ID, func(ctx context.Context, p *pacedLaunchRig, read dispatch.WorkflowSnapshot) error {
		var failures []error
		for _, slot := range read.Tasks {
			failures = append(failures, p.w.launchSelectedTask(ctx, read, slot))
		}
		return errors.Join(failures...)
	})
}

func runPacedLaunchRig(t *testing.T, st *store.Store, snapshot *dispatch.WorkflowSnapshot, task string,
	apply func(context.Context, *pacedLaunchRig, dispatch.WorkflowSnapshot) error,
) *pacedLaunchRig {
	t.Helper()
	ctx := t.Context()
	p := &pacedLaunchRig{issueRig: newIssueRig(t), t: t, st: st, logs: &syncBuffer{}, issue: snapshot.Issue, task: task,
		applied: make(chan struct{}, 1), fire: make(chan time.Time), now: time.Unix(1_800_000_000, 0)}
	p.sup.store, p.sup.deps.Store, p.sup.deps.Specs = p.st, p.st, custodyPlacementSpecs{}
	p.dispatch = &pacedLaunchDispatch{snapshot: snapshot, refuse: func(report.Binding) error { return nil }}
	p.w = &workflowRuntime{pool: p.st.Pool(), bootStore: p.st, records: record.NewStore(), dispatch: p.dispatch, dispatchProject: "LEGION",
		projectID: p.project, outbox: &outbox{supervisor: p.sup}, log: slog.New(slog.NewJSONHandler(p.logs, nil)), issueReconcileWake: make(chan struct{}, 1)}
	queue, err := newTaskIssueQueue(p.w, p.dispatch, func(ctx context.Context, read dispatch.WorkflowSnapshot) error {
		err := apply(ctx, p, read)
		p.applied <- struct{}{}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	queue.life = ctx
	p.w.taskIssues = queue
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
	hint := intake.IssueHint{Issue: p.issue, Revision: pacedLaunchRevision, Event: 1, Kind: report.TaskGitHubReadinessChangedEvent}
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
	p.firePacedRead(asked)
	testwait.Receive(p.t, "the paced read to reach the launch", p.applied)
}

func (p *pacedLaunchRig) firePacedRead(asked int) {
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
	launch, found, err := p.st.LatestTaskLaunch(p.t.Context(), p.issue, p.task, custodyTestAttempt)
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
	p.warned(warnings, reason)
}

func (p *pacedLaunchRig) warned(warnings int, reason string) {
	p.t.Helper()
	lines := loggedLines(p.t, p.logs.String(), pacedLaunchLine)
	if len(lines) != warnings {
		p.t.Fatalf("the log holds %d warnings of the refused launch, want %d", len(lines), warnings)
	}
	last := lines[len(lines)-1]
	if got, _ := last["error"].(string); last["level"] != "WARN" || last["issue"] != p.issue || last["task"] != p.task ||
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
		grantOwnTeamPlan(s)
	})
}

func grantOwnTeamPlan(s *dispatch.WorkflowSnapshot) {
	s.Attempts[0].TeamIssue, s.Attempts[0].TeamProject = custodyTestIssue, "LEGION"
	grantTeamPlan(s, s.Attempts[0].TeamRun)
}

func grantTeamPlan(s *dispatch.WorkflowSnapshot, run string) {
	s.PlanTask = &dispatch.WorkflowTaskSlot{ID: "@plan", Key: "@plan", Role: "architect", TeamRun: run, Attempt: pacedLaunchPlan}
	s.Attempts = append(s.Attempts, dispatch.WorkflowAttempt{ID: pacedLaunchPlan, TaskKey: "@plan", TeamProject: "LEGION", TeamRun: run, Current: true})
}

func closeTeamPlan(s *dispatch.WorkflowSnapshot) {
	at, closed := time.Unix(1_800_000_000, 0), *s.PlanTask
	closed.ClosedAt, s.PlanTask = &at, &closed
	s.Attempts[slices.IndexFunc(s.Attempts, func(a dispatch.WorkflowAttempt) bool { return a.ID == pacedLaunchPlan })].Current = false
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
			p.refusedUntilConfirmed(refusal, pacedLaunchHead)
			for i, sent := range p.dispatch.sent {
				if sent.BindingID != p.dispatch.sent[0].BindingID || sent.ReadinessRevision != pacedLaunchRevision {
					t.Fatalf("confirmation %d = %+v, want the first one's launch %+v", i+1, sent, p.dispatch.sent[0])
				}
			}
		})
	}
}

func TestAJoinedReviewWaitsForChecksWithoutATaskCustodyNotice(t *testing.T) {
	t.Parallel()
	p := newPacedLaunchRig(t, dispatch.WorkflowTask{ID: "review", Role: "reviewer", Repository: pacedLaunchRepo}, func(s *dispatch.WorkflowSnapshot) {
		s.Attempts[0].JoinedInputAttempt = pacedLaunchInput
		s.Attempts[0].Inputs = []dispatch.WorkflowInput{{Attempt: pacedLaunchInput}}
		s.Attempts = append(s.Attempts, dispatch.WorkflowAttempt{ID: pacedLaunchInput, TaskKey: "join",
			Definition: dispatch.WorkflowTask{ID: "join", Role: "implementer"},
			Report:     &report.Receipt{Status: report.Applied, Commit: pacedLaunchHead}})
	})
	recordOutboxWrites(t, p.st.Pool())
	p.tellsTheArchitect()
	now := p.w.custodyRefusals.now
	notices := func() []record.Notice {
		return writtenNotices(t, p.st.Pool(), custodyTestIssue, record.MessageRefusedNotice)
	}
	pending := &dispatch.Error{Status: http.StatusConflict, Code: "RUN_REPORT_REVIEW_CHECKS_PENDING",
		Message: "Pull request acme/widgets#41 is waiting for checks ci-ok, smoke."}
	p.dispatch.change(func() { p.dispatch.refuse = func(report.Binding) error { return staleLaunch } })
	genericStart := now()
	p.deliverSettled()
	p.waiting(1, staleLaunch.Code)
	asked := 1
	for now().Sub(genericStart) < refusalLastsAfter/2 {
		p.nextPacedRead(asked)
		asked++
		p.waiting(asked, staleLaunch.Code)
	}

	p.dispatch.change(func() { p.dispatch.refuse = func(report.Binding) error { return pending } })
	p.nextPacedRead(asked)
	asked++
	p.waiting(asked, pending.Code)
	start := now()
	for now().Sub(start) < refusalLastsAfter {
		if got := notices(); len(got) != 0 {
			t.Fatalf("review waiting for %s sent notices before the threshold: %+v", now().Sub(start), got)
		}
		p.nextPacedRead(asked)
		asked++
		p.waiting(asked, pending.Code)
	}
	got := notices()
	if len(got) != 1 {
		t.Errorf("review waiting past the threshold sent %d notices, want one", len(got))
	} else if reason := got[0].Reason; !strings.Contains(reason, "acme/widgets#41") ||
		!strings.Contains(reason, "ci-ok") || !strings.Contains(reason, "smoke") ||
		strings.Contains(reason, "Dispatch refuses") {
		t.Errorf("notice = %q, want the pull and its pending checks without custody wording", reason)
	}
	asked = p.dispatch.asked()
	p.nextPacedRead(asked)
	p.waiting(asked+1, pending.Code)
	if got := notices(); len(got) != 1 {
		t.Errorf("review retry left %d notices, want one", len(got))
	}
	held := p.launch()
	asked = p.dispatch.asked()
	p.dispatch.change(func() { p.dispatch.refuse = func(report.Binding) error { return nil } })
	p.nextPacedRead(asked)
	p.started(pacedLaunchHead)
	if after := p.launch(); after.TaskLaunchProof != held.TaskLaunchProof {
		t.Fatalf("review started with launch binding %+v, want the waiting binding %+v", after.TaskLaunchProof, held.TaskLaunchProof)
	}
	if got := notices(); len(got) != 1 {
		t.Errorf("starting the review left %d notices, want one", len(got))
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
	identified := openPullAt("")
	identified[0].RepositoryID, identified[0].PullID = 102, 785
	other := dispatch.WorkflowPull{Repository: "acme/other", Number: pacedLaunchPull, Head: pacedLaunchNextHead,
		State: "open", RepositoryID: 200, PullID: 900}
	for name, pulls := range map[string][]dispatch.WorkflowPull{
		"Dispatch has not read the pull request":           nil,
		"Dispatch knows the pull request but not a head":   identified,
		"another repository has a head at the same number": append(slices.Clone(identified), other),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newPacedLaunchRig(t, dispatch.WorkflowTask{ID: "check", Role: "tester", Repository: pacedLaunchRepo, PullRequest: pacedLaunchPull},
				func(s *dispatch.WorkflowSnapshot) { s.PullRequests = pulls })
			p.deliverSettled()
			p.waiting(1, "names no commit of acme/widgets#41")
			p.nextPacedRead(0)
			p.waiting(2, "names no commit of acme/widgets#41")
			p.dispatch.change(func() {
				p.dispatch.snapshot.PullRequests = openPullAt(pacedLaunchNextHead)
			})
			p.nextPacedRead(0)
			p.started(pacedLaunchNextHead)
		})
	}
}

func TestAnUnreadPullNoticeUsesTheAssignedPullIdentity(t *testing.T) {
	t.Parallel()
	const repository, number, repositoryID, pullID = "acme/wanted", 70, 81, 81070
	missing := taskPullRevisionMissing{source: report.ResultPullRequest{Repository: repository, Number: number},
		architectIssue: custodyTestIssue}
	unread := dispatch.WorkflowPull{Repository: repository, Number: number, RepositoryID: repositoryID, PullID: pullID}
	for _, c := range []struct {
		name       string
		repository string
		repoID     int64
		pullID     int64
		want       bool
	}{
		{"same number in another repository", "acme/other", 82, 82070, true},
		{"reused repository name", repository, 82, 82070, true},
		{"different pull ID", "acme/other", repositoryID, 82070, true},
		{"different repository ID", "acme/other", 82, pullID, true},
		{"the assigned pull is readable", "Acme/Wanted", repositoryID, pullID, false},
		{"the renamed pull is readable", "acme/renamed", repositoryID, pullID, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			readable := dispatch.WorkflowPull{Repository: c.repository, Number: number, RepositoryID: c.repoID,
				PullID: c.pullID, Head: pacedLaunchHead}
			snapshot := dispatch.WorkflowSnapshot{PullRequests: []dispatch.WorkflowPull{unread, readable}}
			got := missing.unreadPull(snapshot)
			if (got != nil) != c.want || (got != nil && *got != unread) {
				t.Fatalf("unread notice for %s#%d with readable pull %+v: got %+v, want assigned pull = %t", repository, number, readable, got, c.want)
			}
		})
	}
	t.Run("an unread replacement does not describe the assigned pull", func(t *testing.T) {
		held := missing
		held.source.RepositoryID, held.source.PullID = repositoryID, pullID
		replacement := dispatch.WorkflowPull{Repository: repository, Number: number, RepositoryID: 82, PullID: 82070}
		if held.unreadPull(dispatch.WorkflowSnapshot{PullRequests: []dispatch.WorkflowPull{replacement}}) != nil {
			t.Fatal("an unread replacement produced a notice for the assigned pull")
		}
	})
	t.Run("the renamed pull is unread", func(t *testing.T) {
		held := missing
		held.source.RepositoryID, held.source.PullID = repositoryID, pullID
		renamed := unread
		renamed.Repository = "acme/renamed"
		replacement := dispatch.WorkflowPull{Repository: repository, Number: number, RepositoryID: 82, PullID: 82070, Head: pacedLaunchHead}
		if got := held.unreadPull(dispatch.WorkflowSnapshot{PullRequests: []dispatch.WorkflowPull{replacement, renamed}}); got == nil || *got != renamed {
			t.Fatal("the unread renamed pull did not produce a notice for the assigned pull")
		}
	})
	t.Run("a rename needs both provider IDs", func(t *testing.T) {
		renamed := unread
		renamed.Repository = "acme/renamed"
		snapshot := dispatch.WorkflowSnapshot{PullRequests: []dispatch.WorkflowPull{renamed}}
		for _, ids := range [][2]int64{{0, 0}, {repositoryID, 0}, {0, pullID}} {
			held := missing
			held.source.RepositoryID, held.source.PullID = ids[0], ids[1]
			if held.unreadPull(snapshot) != nil {
				t.Errorf("provider IDs %v matched the unread renamed pull", ids)
			}
		}
	})
}

func TestAnotherUnreadEpisodeOfTheAssignedPullGetsItsOwnNotice(t *testing.T) {
	t.Parallel()
	unread := dispatch.WorkflowPull{Repository: pacedLaunchRepo, Number: pacedLaunchPull, State: "open", RepositoryID: 102, PullID: 785}
	p := newPacedLaunchRig(t, dispatch.WorkflowTask{ID: "check", Role: "tester", Repository: pacedLaunchRepo, PullRequest: pacedLaunchPull},
		func(s *dispatch.WorkflowSnapshot) {
			grantOwnTeamPlan(s)
			s.PullRequests = []dispatch.WorkflowPull{unread}
		})
	recordOutboxWrites(t, p.st.Pool())
	wantNotices := func(want int) {
		t.Helper()
		if got := writtenNotices(t, p.st.Pool(), custodyTestIssue, "pull-request-missing"); len(got) != want {
			t.Fatalf("outbox has %d unread-pull notices, want %d", len(got), want)
		}
	}
	p.deliverSettled()
	p.waiting(1, "names no commit of acme/widgets#41")
	wantNotices(1)
	p.nextPacedRead(0)
	p.waiting(2, "names no commit of acme/widgets#41")
	wantNotices(1)

	p.dispatch.change(func() { p.dispatch.snapshot.Tasks[0].ReadinessRevision++ })
	p.nextPacedRead(0)
	p.waiting(3, "names no commit of acme/widgets#41")
	wantNotices(1)

	p.dispatch.change(func() {
		readable := unread
		readable.Head = pacedLaunchHead
		p.dispatch.snapshot.PullRequests = []dispatch.WorkflowPull{readable}
		p.dispatch.refuse = func(report.Binding) error { return staleLaunch }
	})
	p.nextPacedRead(0)
	p.waiting(4, staleLaunch.Code)
	wantNotices(1)

	p.dispatch.change(func() {
		p.dispatch.snapshot.PullRequests = []dispatch.WorkflowPull{unread}
	})
	p.nextPacedRead(1)
	p.waiting(5, "names no commit of acme/widgets#41")
	wantNotices(2)
	p.nextPacedRead(1)
	p.waiting(6, "names no commit of acme/widgets#41")
	wantNotices(2)
}

func TestALaunchWithoutAReadableHeadWhoseReadinessMovesUnseenIsReadAgain(t *testing.T) {
	t.Parallel()
	for name, move := range map[string]func(*dispatch.WorkflowTaskSlot){
		"the task became ready again": func(slot *dispatch.WorkflowTaskSlot) { slot.ReadinessRevision++ },
		"the task is not ready":       func(slot *dispatch.WorkflowTaskSlot) { slot.LaunchReady = false },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newPacedLaunchRig(t, dispatch.WorkflowTask{ID: "check", Role: "tester", Repository: pacedLaunchRepo, PullRequest: pacedLaunchPull}, grantOwnTeamPlan)
			apply, before := p.w.taskIssues.apply, dispatch.WorkflowTaskSlot{}
			p.w.taskIssues.apply = func(ctx context.Context, read dispatch.WorkflowSnapshot) error {
				if before.Key == "" {
					before = read.Tasks[0]
					p.dispatch.change(func() { move(&p.dispatch.snapshot.Tasks[0]) })
				}
				return apply(ctx, read)
			}
			p.deliverSettled()
			p.dispatch.change(func() {
				p.dispatch.snapshot.Tasks[0].LaunchReady = true
				p.dispatch.snapshot.PullRequests = openPullAt(pacedLaunchNextHead)
			})
			p.nextPacedRead(0)
			p.started(pacedLaunchNextHead)
		})
	}
}

func TestALaunchWithoutAReadableHeadIsReadNoMoreOnceItsTeamClosedItsPlan(t *testing.T) {
	t.Parallel()
	p := newPacedLaunchRig(t, dispatch.WorkflowTask{ID: "check", Role: "tester", Repository: pacedLaunchRepo, PullRequest: pacedLaunchPull}, grantOwnTeamPlan)
	p.deliverSettled()
	p.waiting(1, "names no commit of acme/widgets#41")
	p.dispatch.change(func() { closeTeamPlan(p.dispatch.snapshot) })
	p.nextPacedRead(0)
	p.waiting(1, "names no commit of acme/widgets#41")
	if p.w.taskIssues.owesRetry() {
		t.Fatal("the launch of a team that closed its plan still owes a paced read")
	}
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
		"another team run holds the task":         func(s *dispatch.WorkflowSnapshot) { s.Tasks[0].TeamRun = successor },
		"the attempt belongs to another team run": func(s *dispatch.WorkflowSnapshot) { s.Attempts[0].TeamRun = successor },
		"the task became ready again":             func(s *dispatch.WorkflowSnapshot) { s.Tasks[0].ReadinessRevision++ },
		"the task is no longer ready":             func(s *dispatch.WorkflowSnapshot) { s.Tasks[0].LaunchReady = false },
		"the attempt is no longer current":        func(s *dispatch.WorkflowSnapshot) { s.Attempts[0].Current = false },
		"the attempt has its report":              func(s *dispatch.WorkflowSnapshot) { s.Attempts[0].Report = &report.Receipt{ID: "report"} },
		"the task is closed":                      func(s *dispatch.WorkflowSnapshot) { s.Tasks[0].ClosedAt = &at },
		"the task is cancelled":                   func(s *dispatch.WorkflowSnapshot) { s.Tasks[0].Cancelled = true },
		"the task left the plan":                  func(s *dispatch.WorkflowSnapshot) { s.Tasks = nil },
		"the issue is closed":                     func(s *dispatch.WorkflowSnapshot) { s.Open = false },
		"its team closed its plan":                closeTeamPlan,
		"another team run holds the plan": func(s *dispatch.WorkflowSnapshot) {
			held := *s.PlanTask
			held.TeamRun, s.PlanTask = successor, &held
		},
		"the launch is retired":                     launchOf(dispatch.WorkflowLaunch{Number: 1, Retired: true}),
		"the launch ended":                          launchOf(dispatch.WorkflowLaunch{Number: 1, EndedAt: &at}),
		"a later launch follows it":                 launchOf(dispatch.WorkflowLaunch{Number: 2}),
		"Dispatch shows this project no such issue": nil,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newProducingLaunchRig(t)
			p.lostWhenRefused(func() {
				if lose == nil {
					p.dispatch.snapshot = nil
				} else {
					lose(p.dispatch.snapshot)
				}
			})
		})
	}
}

func (p *pacedLaunchRig) lostWhenRefused(lose func()) {
	p.t.Helper()
	p.dispatch.change(func() {
		p.dispatch.refuse = func(report.Binding) error {
			lose()
			return staleLaunch
		}
	})
	p.deliverSettled()
	if asked, spawns := p.dispatch.asked(), len(p.rt.CallsOf("Spawn")); asked != 1 || spawns != 0 || p.w.taskIssues.owesRetry() {
		p.t.Fatalf("the lost launch got %d confirmations and %d processes, and owes a paced read: %t; want one confirmation alone",
			asked, spawns, p.w.taskIssues.owesRetry())
	}
	if lines := loggedLines(p.t, p.logs.String(), pacedLaunchLine); len(lines) != 0 {
		p.t.Fatalf("the lost launch is logged as waiting: %v", lines)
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

type deliveryCheckedConn struct {
	*fake.Conn
	mayRun  func(context.Context, runtime.Send) error
	refused atomic.Int64
}

func (c *deliveryCheckedConn) Prompt(ctx context.Context, send runtime.Send, message string) error {
	if err := c.mayRun(ctx, send); err != nil {
		c.refused.Add(1)
		return errors.Join(runtime.ErrPromptRefused, err)
	}
	return c.Conn.Prompt(ctx, send, message)
}

type importedStart struct {
	*pacedLaunchRig
	worker claim.Token
	queued supervise.Delivery
	conn   *deliveryCheckedConn
	daemon string
}

func newImportedStart(t *testing.T) *importedStart {
	t.Helper()
	task := dispatch.WorkflowTask{ID: "build", Role: "implementer", Repository: pacedLaunchRepo, PullRequest: pacedLaunchPull}
	return newImportedStartOf(t, task, func(s *dispatch.WorkflowSnapshot) { s.PullRequests = openPullAt(pacedLaunchHead) })
}

func newImportedStartOf(t *testing.T, task dispatch.WorkflowTask, change func(*dispatch.WorkflowSnapshot)) *importedStart {
	t.Helper()
	return newImportedStartOn(t, task, change, supervise.Claim{State: supervise.StateQueued})
}

// newImportedStartOn gives the imported task to the worker that held describes.
func newImportedStartOn(t *testing.T, task dispatch.WorkflowTask, change func(*dispatch.WorkflowSnapshot), held supervise.Claim) *importedStart {
	t.Helper()
	role := claim.Role(task.Role)
	p := &importedStart{pacedLaunchRig: newPacedLaunchRig(t, task, change), worker: mustClaimToken(t, custodyTestIssue, role)}
	p.sup.deps.TaskSessionOwed = p.st.TaskSessionOwed
	recordImportedQueuedStart(t, p.st, p.worker, role, p.dispatch.snapshot.Attempts[0].TeamRun)
	p.queued = supervise.Delivery{ID: bootStoreQueuedDelivery, Task: "Build it as the earlier release asked.", Role: role,
		Generation: 1, Entry: 7, PlanTask: task.ID, QueuedAt: time.Now().UTC().Add(-time.Minute)}
	held.Token, held.Project, held.Tree, held.Issue = p.worker, p.project, custodyTestIssue, custodyTestIssue
	held.Role, held.Pending = role, &p.queued
	if _, err := p.st.PutClaimAndDelivery(p.ctx, held, p.queued); err != nil {
		t.Fatal(err)
	}
	if _, err := p.sup.restore(p.ctx, []supervise.Claim{held}); err != nil {
		t.Fatal(err)
	}
	p.conn = &deliveryCheckedConn{Conn: fake.NewConn(), mayRun: p.mayRun}
	p.conns.Register(p.worker, p.conn)
	p.serve()
	return p
}

func (p *importedStart) serve() {
	server := httptest.NewServer(api.NewServer("127.0.0.1", 0, api.Options{Supervisor: p.sup, BootTokens: api.NewBootTokens(p.st), Project: p.project,
		DispatchProject: "LEGION", Pool: p.st.Pool(), Record: record.NewStore(), Trees: p.st, Dispatch: p.dispatch,
		Pause: retroLaunchPause{store: p.st}, Log: quietLogger()}).Handler)
	p.t.Cleanup(server.Close)
	p.daemon = server.URL
}

func (p *importedStart) mayRun(ctx context.Context, send runtime.Send) error {
	spawns := p.rt.CallsOf("Spawn")
	if send.TaskLaunch == nil || len(spawns) == 0 {
		return errors.New("the task names no launch, or no process of it started")
	}
	spec := spawns[len(spawns)-1].Spec
	return claim.TaskDeliveryRequest{BootCaller: claim.BootCaller{BootToken: spec.BootToken}, Generation: spec.Generation,
		DeliveryID: send.Delivery, TaskLaunch: *send.TaskLaunch}.Check(ctx, http.DefaultClient, p.daemon)
}

func (p *importedStart) machine() *supervise.Machine {
	p.t.Helper()
	machine, unpin, found, err := p.sup.MachineOf(p.ctx, p.worker)
	if err != nil || !found {
		p.t.Fatalf("load the worker: found %t, %v", found, err)
	}
	p.t.Cleanup(unpin)
	return machine
}

func (p *importedStart) stored() supervise.Claim {
	p.t.Helper()
	c, found, err := p.st.ReadClaim(p.ctx, p.worker)
	if err != nil || !found {
		p.t.Fatalf("read the worker's claim: found %t, %v", found, err)
	}
	return c
}

func (p *importedStart) readyWorker() supervise.Claim {
	p.t.Helper()
	p.started(pacedLaunchHead)
	machine := p.machine()
	p.sayReady(p.worker, machine)
	machine.Wait()
	p.untold()
	return p.stored()
}

func (p *importedStart) untold() {
	p.t.Helper()
	if prompts, refused, launch := p.conn.Prompts(), p.conn.refused.Load(), p.launch(); len(prompts) != 0 || refused != 0 || launch.Session != "" {
		p.t.Fatalf("the ready worker was sent %d tasks and refused %d while its launch records the session %q, want none before it records one",
			len(prompts), refused, launch.Session)
	}
}

func (p *importedStart) sessionWaits(worker supervise.Claim, warnings int, reason string) {
	p.t.Helper()
	p.machine().Wait()
	p.untold()
	c, launch := p.stored(), p.launch()
	if c.State != supervise.StateReady || c.Generation != worker.Generation || c.Locator == nil || !c.ProcessEndedAt().IsZero() ||
		launch.Launch != 1 || launch.EndedAt != nil || launch.ProcessGeneration != worker.Generation || len(p.rt.CallsOf("Spawn")) != 1 {
		p.t.Fatalf("the waiting worker = %+v of launch %+v after %d spawns, want the one process kept", c, launch, len(p.rt.CallsOf("Spawn")))
	}
	p.warned(warnings, reason)
}

func (p *importedStart) told(worker supervise.Claim) {
	p.t.Helper()
	machine := p.machine()
	machine.Wait()
	c, launch := p.stored(), p.launch()
	if worker.Session == "" || launch.Session != worker.Session || launch.ProcessGeneration != worker.Generation ||
		c.Session != worker.Session || c.Generation != worker.Generation || len(p.rt.CallsOf("Spawn")) != 1 {
		p.t.Fatalf("the launch %+v of worker %+v after %d spawns, want session %q of process %d recorded",
			launch, c, len(p.rt.CallsOf("Spawn")), worker.Session, worker.Generation)
	}
	prompts, refused := p.conn.Prompts(), p.conn.refused.Load()
	if len(prompts) != 1 || refused != 0 || prompts[0].DeliveryID != p.queued.ID || !strings.Contains(prompts[0].Message, pacedLaunchHead) {
		p.t.Fatalf("the worker got %+v and refused %d, want the imported delivery once, naming %s", prompts, refused, pacedLaunchHead)
	}
	if c.Budgets != (supervise.Budgets{}) || c.Pending == nil || c.Pending.SendFailures != 0 {
		p.t.Fatalf("the told worker's claim charges %+v and holds %+v, want no failed launch, prompt or send", c.Budgets, c.Pending)
	}
	if err := machine.Handle(p.ctx, supervise.StreamTurnStart{Claim: p.worker, DeliveryID: p.queued.ID}); err != nil {
		p.t.Fatal(err)
	}
	if c := p.stored(); c.State != supervise.StateWorking {
		p.t.Fatalf("the worker's claim is %s once its turn started, want %s", c.State, supervise.StateWorking)
	}
	p.deliverSettled()
	machine.Wait()
	if again := p.conn.Prompts(); len(again) != 1 || p.w.taskIssues.owesRetry() {
		p.t.Fatalf("another pass over the running task sent %d prompts and owes a paced read: %t, want neither", len(again), p.w.taskIssues.owesRetry())
	}
}

func (p *pacedLaunchRig) restartFrom(stored ...supervise.Claim) {
	p.t.Helper()
	p.restart(p.st, p.w, stored...)
}

// restart ends the supervisor and starts another, which restores the stored claims, as a new daemon does.
func (r *issueRig) restart(st *store.Store, w *workflowRuntime, stored ...supervise.Claim) {
	r.t.Helper()
	r.sup.stop()
	restarted := newSupervisor(r.ctx, st, "legion", "LEGION", r.t.TempDir(), quietLogger())
	restarted.deps = r.sup.deps
	r.t.Cleanup(restarted.stop)
	if _, err := restarted.restore(r.ctx, stored); err != nil {
		r.t.Fatal(err)
	}
	r.sup, w.outbox = restarted, &outbox{supervisor: restarted}
}

func (p *importedStart) restart() {
	p.t.Helper()
	stored := p.stored()
	p.restartFrom(stored)
	p.serve()
	p.conns.Register(p.worker, p.conn)
	if err := p.machine().Handle(p.ctx, supervise.StreamHello{Claim: p.worker, Generation: stored.Generation}); err != nil {
		p.t.Fatal(err)
	}
	p.machine().Wait()
}

func TestAnImportedStartGetsItsTaskOnceItsLaunchRecordsItsSession(t *testing.T) {
	t.Parallel()
	p := newImportedStart(t)
	p.deliverSettled()
	worker := p.readyWorker()
	p.deliverSettled()
	p.told(worker)
}

func TestAPassLeavesATaskToItsWaitAfterAProviderError(t *testing.T) {
	t.Parallel()
	for _, resultFirst := range []bool{false, true} {
		t.Run(map[bool]string{false: "the turn ends, then its result", true: "the result comes first"}[resultFirst], func(t *testing.T) {
			t.Parallel()
			p := newImportedStart(t)
			p.deliverSettled()
			worker := p.readyWorker()
			p.deliverSettled()
			p.told(worker)
			machine := p.machine()
			ends := []supervise.Event{
				supervise.StreamTurnEnd{Claim: p.worker},
				supervise.StreamPromptResult{Claim: p.worker, DeliveryID: p.queued.ID, AgentInvoked: true, Error: "overloaded_error", HTTPStatus: 529},
			}
			if resultFirst {
				slices.Reverse(ends)
			}
			for _, end := range ends {
				if err := machine.Handle(p.ctx, end); err != nil {
					t.Fatal(err)
				}
			}
			p.deliverSettled()
			machine.Wait()
			if c, prompts := p.stored(), p.conn.Prompts(); len(prompts) != 1 || c.State != supervise.StateIdle || c.Pending == nil || c.Pending.ProviderErrorRetries != 1 {
				t.Fatalf("the pass after the provider error sent %d prompts in all and left the claim %s holding %+v, want the one, and the task kept for its wait", len(prompts), c.State, c.Pending)
			}
		})
	}
}

func TestAnImportedStartRefusedAfterItsAdoptionIsDeliveredOnce(t *testing.T) {
	t.Parallel()
	p := newImportedStart(t)
	p.refuseBeforeTheProcess(staleLaunch)
	p.deliverSettled()
	p.waiting(1, staleLaunch.Code)
	if c := p.stored(); c.Pending == nil || c.Pending.ID != p.queued.ID || c.Pending.TaskLaunch == nil {
		t.Fatalf("the refused start's claim holds %+v, want the imported delivery bound to the launch", c.Pending)
	}
	p.nextPacedRead(2)
	p.waiting(2, staleLaunch.Code)
	const later = "Build it with the names of the later plan."
	p.dispatch.change(func() {
		p.dispatch.snapshot.Attempts[0].Definition.Text = later
		p.dispatch.refuse = func(report.Binding) error { return nil }
	})
	p.nextPacedRead(4)
	worker := p.readyWorker()
	p.deliverSettled()
	p.told(worker)
	if sent := p.conn.Prompts()[0].Message; !strings.Contains(sent, later) {
		t.Fatalf("the adopted task was sent as %q, want the instructions the plan held when the launch was confirmed", sent)
	}
}

func TestAReadyWorkerKeepsItsTaskWhileDispatchRefusesItsSession(t *testing.T) {
	t.Parallel()
	p := newImportedStart(t)
	p.deliverSettled()
	worker := p.readyWorker()
	p.dispatch.change(func() { p.dispatch.refuse = func(report.Binding) error { return staleLaunch } })
	p.deliverSettled()
	p.sessionWaits(worker, 1, staleLaunch.Code)
	p.nextPacedRead(3)
	p.sessionWaits(worker, 2, staleLaunch.Code)
	p.dispatch.change(func() { p.dispatch.refuse = func(report.Binding) error { return nil } })
	p.nextPacedRead(4)
	p.told(worker)
}

func TestAReadyWorkerKeepsItsTaskWhileItsPullCannotBeRead(t *testing.T) {
	t.Parallel()
	const plan = "7d9b0f9e-8a51-4b51-9a8c-6b8b1f3f1c11"
	p := newImportedStartOf(t, dispatch.WorkflowTask{ID: "build", Role: "tester"}, func(s *dispatch.WorkflowSnapshot) {
		s.Plan = &dispatch.WorkflowPlan{ID: plan, Source: "default"}
		s.Attempts[0].PlanID = plan
		s.OpeningPullRequest = &report.ResultPullRequest{Repository: pacedLaunchRepo, Number: pacedLaunchPull}
		s.PullRequests = openPullAt(pacedLaunchHead)
	})
	p.deliverSettled()
	worker := p.readyWorker()
	p.dispatch.change(func() { p.dispatch.snapshot.PullRequests = nil })
	p.deliverSettled()
	p.sessionWaits(worker, 1, "names no commit of acme/widgets#41")
	p.nextPacedRead(2)
	p.sessionWaits(worker, 2, "names no commit of acme/widgets#41")
	p.dispatch.change(func() { p.dispatch.snapshot.PullRequests = openPullAt(pacedLaunchHead) })
	p.nextPacedRead(2)
	p.told(worker)
}

func TestARestartedDaemonGivesAnImportedStartItsTaskOnce(t *testing.T) {
	t.Parallel()
	t.Run("before its launch records its session", func(t *testing.T) {
		t.Parallel()
		p := newImportedStart(t)
		p.deliverSettled()
		worker := p.readyWorker()
		p.restart()
		p.untold()
		p.deliverSettled()
		p.told(worker)
	})
	t.Run("after its launch records its session", func(t *testing.T) {
		t.Parallel()
		p := newImportedStart(t)
		p.deliverSettled()
		worker := p.readyWorker()
		p.conns.Remove(p.worker)
		p.deliverSettled()
		p.machine().Wait()
		if launch := p.launch(); launch.Session != worker.Session || len(p.conn.Prompts()) != 0 {
			t.Fatalf("the launch of the unconnected worker records the session %q with %d prompts, want %q and none",
				launch.Session, len(p.conn.Prompts()), worker.Session)
		}
		p.restart()
		p.deliverSettled()
		p.told(worker)
	})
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
				p.sup.deps.Runtime, p.sup.deps.Specs = &productionPodRuntime{Runtime: p.rt, startPod: newProductionPod}, pacedPodSpecs{}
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
