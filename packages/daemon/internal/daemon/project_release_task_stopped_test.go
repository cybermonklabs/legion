package daemon

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestTheReleaseLeavesAClaimOnAStoppedTasksStepToTheTasksRestartAndNoDeliveryWaitsForIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		role      claim.Role
		at        phase.Phase
		stops     func(issue record.Issue, architect claim.Token) intake.Fact
		lostModel string
	}{
		{name: "a task its architect stopped", role: claim.RoleTester, at: phase.Testing,
			stops: func(issue record.Issue, architect claim.Token) intake.Fact {
				return intake.TaskStopped{Issue: issue.Key, Task: "a", By: architect, Generation: issue.Generation}
			}},
		{name: "a task the boot stopped for a role whose model the deployment no longer lists", role: "checker", at: phase.Step, lostModel: "m-b",
			stops: func(record.Issue, claim.Token) intake.Fact { return intake.DaemonBooted{Boot: 1} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			left, started := stoppedByRelease(t, tc.role), stoppedByRelease(t, claim.RoleImplementer)
			rig := newReleaseDeliveryRig(t, left, started)
			issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
				Tree: "LEGION-208", Title: "Workflow", Phase: tc.at, Generation: 1, Status: "in_progress", Rank: "U", HandedOver: true}
			architect := mustClaimToken(t, issue.Key, claim.RoleArchitect)
			if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
				version := record.PlanVersion{Issue: issue.Key, Generation: 1, Version: 2, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
					GivenBy: architect, GivenAt: rig.clock.Now()}
				task := record.PlanTask{Issue: issue.Key, Generation: 1, Task: "a", PlanVersion: 2, BlockText: "Build the widget.",
					State: record.TaskWaiting}
				steps := []record.PlanStep{
					{Issue: issue.Key, Generation: 1, Task: "a", Position: 1, Role: string(claim.RoleImplementer), Type: "implementation"},
					{Issue: issue.Key, Generation: 1, Task: "a", Position: 2, Role: string(tc.role), Type: "testing"},
				}
				if err := rig.records.DeletePlan(ctx, tx, issue.Key, issue.Generation); err != nil {
					return err
				}
				if err := rig.records.PutPlan(ctx, tx, version, []record.PlanTask{task}, steps); err != nil {
					return err
				}
				if tc.lostModel != "" {
					if err := rig.records.PutPlanRoles(ctx, tx, issue.Key, 1, 2, []record.PlanRole{{Issue: issue.Key, Generation: 1,
						Role: string(tc.role), PlanVersion: 2, Type: stepplan.TypeTesting, Model: tc.lostModel}}); err != nil {
						return err
					}
				}
				if _, err := seedIssueAt(ctx, tx, rig.records, issue, tc.at); err != nil {
					return err
				}
				return rig.records.PutSlot(ctx, tx, record.Slot{Issue: issue.Key, Index: 0, AdmittedAt: rig.clock.Now()})
			}); err != nil {
				t.Fatalf("seed %s at step 2 of task a: %v", issue.Key, err)
			}
			openTree(t, rig.pool, "LEGION", issue.Tree)
			engine := workflow.New(rig.records, workflow.Config{Project: "LEGION", Repositories: testRepositories,
				Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
			if result, err := intake.ApplyFact(ctx, rig.pool, "test", "stop", tc.stops(issue, architect), engine); err != nil || result.Refusal != nil {
				t.Fatalf("the stop of task a = %+v, %v; want it taken", result.Refusal, err)
			}
			var held *record.Issue
			var stopped claim.Role
			if err := store.TransactWith(ctx, rig.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				if held, err = rig.records.Issue(ctx, tx, issue.Key); err != nil || held == nil {
					return err
				}
				stopped, err = workflow.StoppedStepRole(ctx, rig.records, tx, *held, "a")
				return err
			}); err != nil || held == nil || !record.HeldFor(*held, record.HoldTaskStopped) || stopped != tc.role {
				t.Fatalf("the premise: %s after the stop is %+v with its stopped step's role %q, %v; want it held for its stopped task, whose step is the %s's",
					issue.Key, held, stopped, err, tc.role)
			}
			if _, err := rig.pool.Exec(ctx, "delete from outbox"); err != nil {
				t.Fatalf("deliver the stop's rows: %v", err)
			}

			var stop []store.ProjectReleaseClaim
			for _, c := range []supervise.Claim{left, started} {
				rig.supervise(t, c)
				stop = append(stop, store.ProjectReleaseClaim{Token: c.Token, Tree: c.Tree, Issue: c.Issue, Role: c.Role, Session: c.Session,
					State: supervise.StateWorking})
			}
			saysEach := func(t *testing.T, lines []api.ReleasedClaim) {
				t.Helper()
				if len(lines) != len(stop) {
					t.Fatalf("the claim lines are %+v, want one for each of the %d claims stopped", lines, len(stop))
				}
				for _, line := range lines {
					if starts := line.Token == started.Token; line.Ended != api.ReleasedClaimStopped || line.BootStarts != starts {
						t.Errorf("the line of the %s is %+v, want it ended project_release, which the next boot starts: %t", line.Role, line, starts)
					}
				}
			}
			t.Run("the dry run", func(t *testing.T) {
				r := testReleaser(ctx, &projectRelease{}, stoppedRecord{&releaseRecord{claims: rig.sup.deps.Store.(*outboxClaimStore), stop: stop}}, rig.sup,
					&releasePods{})
				r.bootLeaves = rig.runner.bootLeaves
				view, dry, err := r.Start(ctx, time.Second, true)
				if err != nil || dry || !view.DryRun {
					t.Fatalf("the dry run answered %+v, started %v, %v; want a dry run", view, dry, err)
				}
				saysEach(t, view.Result.Claims)
			})
			t.Run("the release", func(t *testing.T) {
				released := &releaseRecord{claims: rig.sup.deps.Store.(*outboxClaimStore), finished: make(chan json.RawMessage, 1), stop: stop}
				saysEach(t, runRelease(t, released, rig.sup, &releasePods{}, func(r *projectReleaser) { r.bootLeaves = rig.runner.bootLeaves }).Claims)
			})

			rig.publisher.setAbsent(notify.RoleTopicPrefix + string(left.Token))
			rig.enqueue(t, record.RoleMessage{Role: string(left.Token), Body: "CI settled at the head"})
			rig.endsUndelivered(t, "for a claim left to its stopped task's restart", 0, 0)
		})
	}
}

// acceptanceTask is the owner's acceptance task of the owner-alone default graph (core/taskgraph
// DefaultGraph): role acceptance, agent owner, which the task path runs as the architect
// (task_launch.go taskAgentKey, runSelectedTask).
const acceptanceTask = "acceptance"

// acceptanceDispatch is Dispatch for one issue whose selected plan is that acceptance task. It keeps the
// custody rules the daemon acts on (workflowstore task_custody.go and task_snapshot.go): a take grants a
// fresh attempt only to an open slot that holds none; an attempt is current while its slot holds it and
// is open; a close freezes the slot's exact attempt under its release ID and names each unretired launch;
// an open clears the slot's attempt for a fresh take only for that release ID with each unretired launch's
// binding, and retires them; a slot whose attempt's accepted report stands is not ready to take again.
type acceptanceDispatch struct {
	dispatch.Client
	issue string

	mu        sync.Mutex
	revision  int64
	slot      dispatch.WorkflowTaskSlot
	attempts  []dispatch.WorkflowAttempt
	takes     map[string]string
	closes    []dispatch.TaskReleaseClose
	opens     []dispatch.TaskReleaseOpen
	refuse    map[string]int
	calls     map[string]int
	onConfirm func()
	onClose   func()
	holdOpen  func()
	readsFail bool
}

func newAcceptanceDispatch(issue string) *acceptanceDispatch {
	return &acceptanceDispatch{issue: issue, revision: 5, takes: map[string]string{}, refuse: map[string]int{}, calls: map[string]int{},
		slot: dispatch.WorkflowTaskSlot{ID: acceptanceTask, Key: acceptanceTask, Role: "acceptance"}}
}

func acceptanceDefinition() dispatch.WorkflowTask {
	return dispatch.WorkflowTask{ID: acceptanceTask, Role: "acceptance", Agent: "owner"}
}

func (d *acceptanceDispatch) attemptOf(id string) *dispatch.WorkflowAttempt {
	for i := range d.attempts {
		if d.attempts[i].ID == id {
			return &d.attempts[i]
		}
	}
	return nil
}

func (d *acceptanceDispatch) passStands() bool {
	return slices.ContainsFunc(d.attempts, func(a dispatch.WorkflowAttempt) bool {
		return a.Report != nil && a.Report.Status == report.Accepted
	})
}

func (d *acceptanceDispatch) unretired() []dispatch.TaskLaunchEnd {
	ends := []dispatch.TaskLaunchEnd{}
	for _, a := range d.attempts {
		for _, l := range a.Launches {
			if !l.Retired {
				ends = append(ends, dispatch.TaskLaunchEnd{Attempt: a.ID, Number: l.Number})
			}
		}
	}
	return ends
}

func acceptanceRefusal(status int, why string) error {
	return &dispatch.Error{Status: status, Message: why}
}

func (d *acceptanceDispatch) WorkflowSnapshot(_ context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if issue != d.issue {
		return dispatch.WorkflowSnapshot{}, acceptanceRefusal(http.StatusNotFound, "the test's Dispatch holds only "+d.issue)
	}
	if d.readsFail {
		return dispatch.WorkflowSnapshot{}, acceptanceRefusal(http.StatusServiceUnavailable, "Dispatch is unavailable")
	}
	slot := d.slot
	slot.TeamRun, slot.LaunchReady, slot.ReadinessRevision = "", false, d.revision
	attempts := make([]dispatch.WorkflowAttempt, 0, len(d.attempts))
	for _, a := range d.attempts {
		a.Current = slot.Attempt == a.ID && slot.ClosedAt == nil && !slot.Cancelled
		a.PassStands = a.Report != nil && a.Report.Status == report.Accepted
		a.Launches = slices.Clone(a.Launches)
		if slot.Attempt == a.ID {
			slot.TeamRun, slot.LaunchReady = a.TeamRun, a.Current && a.Report == nil
		}
		attempts = append(attempts, a)
	}
	slot.Ready = slot.ClosedAt == nil && slot.Attempt == "" && !slot.Cancelled && !d.passStands()
	return dispatch.WorkflowSnapshot{Issue: d.issue, Project: "LEGION", Revision: d.revision, Open: true, Status: "in_progress",
		Labeled: true, Admission: dispatch.WorkflowAdmission{Eligible: true},
		Plan: &dispatch.WorkflowPlan{ID: "selected", Generation: 1, Source: "owner", Group: "owner",
			Tasks: []dispatch.WorkflowTask{acceptanceDefinition()}},
		Tasks: []dispatch.WorkflowTaskSlot{slot}, Attempts: attempts}, nil
}

func (d *acceptanceDispatch) TakeTask(_ context.Context, issue, task string, take dispatch.TaskTake) (dispatch.TaskGrant, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls["take"]++
	if attempt, taken := d.takes[take.RequestID]; taken {
		return dispatch.TaskGrant{Task: task, Attempt: attempt, TeamRun: take.TeamRun}, nil
	}
	if issue != d.issue || task != acceptanceTask || take.TeamRun == "" || d.slot.ClosedAt != nil || d.slot.Cancelled || d.slot.Attempt != "" || d.passStands() {
		return dispatch.TaskGrant{}, acceptanceRefusal(http.StatusConflict, "the acceptance task is not ready to take")
	}
	var previous string
	if n := len(d.attempts); n > 0 {
		previous = d.attempts[n-1].ID
	}
	id := uuid.NewString()
	d.attempts = append(d.attempts, dispatch.WorkflowAttempt{ID: id, Task: acceptanceTask, TaskKey: acceptanceTask, TeamRun: take.TeamRun,
		TeamProject: "LEGION", PlanID: "selected", Definition: acceptanceDefinition(), Previous: previous})
	d.slot.Attempt = id
	d.takes[take.RequestID] = id
	d.revision++
	return dispatch.TaskGrant{Task: task, Attempt: id, TeamRun: take.TeamRun}, nil
}

func (d *acceptanceDispatch) ConfirmTaskLaunch(_ context.Context, issue, attempt string, number uint64, binding report.Binding) (report.Confirmation, error) {
	d.mu.Lock()
	d.calls["confirm"]++
	confirmation, err := d.confirm(issue, attempt, number, binding)
	onConfirm := d.onConfirm
	d.mu.Unlock()
	if err == nil && onConfirm != nil {
		onConfirm()
	}
	return confirmation, err
}

func (d *acceptanceDispatch) confirm(issue, attempt string, number uint64, binding report.Binding) (report.Confirmation, error) {
	a := d.attemptOf(attempt)
	if issue != d.issue || a == nil || d.slot.Attempt != attempt || d.slot.ClosedAt != nil || d.slot.Cancelled || a.Report != nil ||
		binding.TeamRun != a.TeamRun || binding.BindingID == "" {
		return report.Confirmation{}, acceptanceRefusal(http.StatusConflict, "the launch is not of the slot's open, unreported attempt")
	}
	i := slices.IndexFunc(a.Launches, func(l dispatch.WorkflowLaunch) bool { return l.Number == number })
	switch {
	case i < 0:
		a.Launches = append(a.Launches, dispatch.WorkflowLaunch{Number: number, Agent: binding.AgentKey, BindingID: binding.BindingID})
		i = len(a.Launches) - 1
	case a.Launches[i].BindingID != binding.BindingID || a.Launches[i].Retired:
		return report.Confirmation{}, acceptanceRefusal(http.StatusConflict, "the launch number is another binding's")
	}
	if binding.Session != "" {
		a.Launches[i].Session = binding.Session
	}
	placement := report.Placement{Workspace: "issue", PlaceKey: issue, Repository: binding.Repository, Revision: binding.Revision,
		PullRequest: binding.PullRequest}
	a.Launches[i].Placement, a.Launches[i].ReportWriteRoute = &placement, report.DurableWriteRoute
	answer := placement
	return report.Confirmation{Placement: &answer, ReportWriteRoute: report.DurableWriteRoute}, nil
}

func (d *acceptanceDispatch) TaskLaunchEligible(_ context.Context, launch claim.TaskLaunch, _ string, proof claim.TaskLaunchProof) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	a := d.attemptOf(launch.Attempt)
	if a == nil || d.slot.Attempt != a.ID || d.slot.ClosedAt != nil {
		return false, nil
	}
	return slices.ContainsFunc(a.Launches, func(l dispatch.WorkflowLaunch) bool {
		return l.Number == launch.Launch && !l.Retired && l.BindingID == proof.BindingID
	}), nil
}

func (d *acceptanceDispatch) CloseTaskRelease(_ context.Context, issue, task string, input dispatch.TaskReleaseClose) (dispatch.TaskRelease, error) {
	d.mu.Lock()
	onClose := d.onClose
	d.onClose = nil
	d.mu.Unlock()
	if onClose != nil {
		onClose()
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls["close"]++
	if status := d.refuse["close"]; status != 0 {
		return dispatch.TaskRelease{}, acceptanceRefusal(status, "Dispatch refuses the close")
	}
	a := d.attemptOf(d.slot.Attempt)
	if issue != d.issue || task != acceptanceTask || a == nil || input.Attempt != a.ID || input.TeamRun != a.TeamRun {
		return dispatch.TaskRelease{}, acceptanceRefusal(http.StatusConflict, "the close names another attempt or team")
	}
	result := dispatch.TaskRelease{Task: task, ReleaseID: d.slot.ReleaseID, ClosedAt: d.slot.ClosedAt, Launches: d.unretired(), ScopeEndCensus: true}
	if d.slot.ClosedAt != nil || input.ReleaseID != "" && d.slot.ReleaseID == input.ReleaseID {
		return result, nil
	}
	closedAt := time.Now()
	id := cmp.Or(input.ReleaseID, uuid.NewString())
	d.slot.ClosedAt, d.slot.ReleaseID = &closedAt, id
	d.closes = append(d.closes, input)
	d.revision++
	result.ReleaseID, result.ClosedAt = id, &closedAt
	return result, nil
}

func (d *acceptanceDispatch) OpenTaskRelease(_ context.Context, issue, task string, input dispatch.TaskReleaseOpen) (dispatch.TaskRelease, error) {
	d.mu.Lock()
	hold := d.holdOpen
	d.holdOpen = nil
	d.mu.Unlock()
	if hold != nil {
		hold()
		return dispatch.TaskRelease{}, acceptanceRefusal(http.StatusServiceUnavailable, "the daemon that asked died")
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls["open"]++
	if status := d.refuse["open"]; status != 0 {
		return dispatch.TaskRelease{}, acceptanceRefusal(status, "Dispatch refuses the open")
	}
	if issue != d.issue || task != acceptanceTask || d.slot.ReleaseID != input.ReleaseID {
		return dispatch.TaskRelease{}, acceptanceRefusal(http.StatusConflict, "the open names another release")
	}
	if d.slot.ClosedAt == nil {
		return dispatch.TaskRelease{Task: task, ReleaseID: input.ReleaseID, Launches: []dispatch.TaskLaunchEnd{}}, nil
	}
	if a := d.attemptOf(d.slot.Attempt); a == nil || input.TeamRun != a.TeamRun {
		return dispatch.TaskRelease{}, acceptanceRefusal(http.StatusConflict, "the open names another team")
	}
	unretired := d.unretired()
	if len(input.Ended) != len(unretired) {
		return dispatch.TaskRelease{}, acceptanceRefusal(http.StatusConflict, "the end proof must name each unretired launch")
	}
	for _, end := range unretired {
		a := d.attemptOf(end.Attempt)
		i := slices.IndexFunc(a.Launches, func(l dispatch.WorkflowLaunch) bool { return l.Number == end.Number })
		end.BindingID = a.Launches[i].BindingID
		if !slices.Contains(input.Ended, end) {
			return dispatch.TaskRelease{}, acceptanceRefusal(http.StatusConflict, "a confirmed launch is missing from the end proof")
		}
	}
	for i := range d.attempts {
		for j := range d.attempts[i].Launches {
			d.attempts[i].Launches[j].Retired = true
		}
	}
	d.slot.Attempt, d.slot.ClosedAt = "", nil
	d.opens = append(d.opens, input)
	d.revision++
	return dispatch.TaskRelease{Task: task, ReleaseID: input.ReleaseID, Launches: []dispatch.TaskLaunchEnd{}}, nil
}

func (d *acceptanceDispatch) RetireReportLaunch(_ context.Context, issue, run string, number uint64) (report.Retirement, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	a := d.attemptOf(run)
	if issue != d.issue || a == nil {
		return report.Retirement{}, acceptanceRefusal(http.StatusNotFound, "no such attempt")
	}
	i := slices.IndexFunc(a.Launches, func(l dispatch.WorkflowLaunch) bool { return l.Number == number })
	if i < 0 {
		return report.Retirement{}, acceptanceRefusal(http.StatusNotFound, "no such launch")
	}
	a.Launches[i].Retired = true
	retirement := report.Retirement{Retired: true}
	if a.Report != nil && a.Report.Launch == number {
		receipt := *a.Report
		retirement.Receipt = &receipt
	}
	return retirement, nil
}

func (*acceptanceDispatch) OutsideTaskGrants(context.Context, string) ([]dispatch.OutsideTaskGrant, error) {
	return nil, nil
}

func (*acceptanceDispatch) PutTaskPlan(context.Context, string, string, dispatch.TaskPlanWrite) (dispatch.WorkflowPlan, error) {
	return dispatch.WorkflowPlan{}, errors.New("the test's Dispatch takes no task plan")
}

// stopTask closes the slot as a person's stop_task does: under a release ID of its own, which no
// project release recorded.
func (d *acceptanceDispatch) stopTask() {
	d.mu.Lock()
	defer d.mu.Unlock()
	closedAt := time.Now()
	d.slot.ClosedAt, d.slot.ReleaseID = &closedAt, uuid.NewString()
	d.revision++
}

// reportAccepted gives the slot's attempt the accepted report of its latest launch.
func (d *acceptanceDispatch) reportAccepted(t *testing.T) {
	t.Helper()
	d.mu.Lock()
	defer d.mu.Unlock()
	a := d.attemptOf(d.slot.Attempt)
	if a == nil || len(a.Launches) == 0 {
		t.Fatalf("premise: the acceptance slot holds attempt %q with no launch to report", d.slot.Attempt)
	}
	last := a.Launches[len(a.Launches)-1]
	a.Report = &report.Receipt{ID: uuid.NewString(), Issue: d.issue, Run: a.ID, Launch: last.Number, Session: last.Session, Status: report.Accepted}
	d.revision++
}

// takeForAnotherTeam leaves the slot open and held by another team's attempt, as a take by another daemon
// that holds the issue's custody now does.
func (d *acceptanceDispatch) takeForAnotherTeam() {
	d.mu.Lock()
	defer d.mu.Unlock()
	id := uuid.NewString()
	d.attempts = append(d.attempts, dispatch.WorkflowAttempt{ID: id, Task: acceptanceTask, TaskKey: acceptanceTask, TeamRun: uuid.NewString(),
		TeamProject: "LEGION", PlanID: "selected", Definition: acceptanceDefinition()})
	d.slot.Attempt, d.slot.ClosedAt = id, nil
	d.revision++
}

// cancel cancels the acceptance slot, as a plan that no longer selects the task does: its attempt is no
// longer current and nothing of the task is owed.
func (d *acceptanceDispatch) cancel() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.slot.Cancelled = true
	d.revision++
}

// failReads makes every workflow read fail, as an unavailable Dispatch does, or answer again.
func (d *acceptanceDispatch) failReads(fail bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.readsFail = fail
}

func (d *acceptanceDispatch) callsOf(kind string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.calls[kind]
}

func (d *acceptanceDispatch) counts() (closes, opens int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.closes), len(d.opens)
}

func (d *acceptanceDispatch) slotNow() dispatch.WorkflowTaskSlot {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.slot
}

// acceptanceLog keeps what the daemon logged, so a failing case shows its reconciles' errors.
type acceptanceLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *acceptanceLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *acceptanceLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// interruptedRig holds one issue whose architect runs the owner's acceptance task on the task path, the
// store, the runtime and Dispatch every daemon of the case shares, and the daemon that runs now.
type interruptedRig struct {
	t         *testing.T
	ctx       context.Context
	issue     string
	epoch     uint64
	pool      *store.Pool
	st        *store.Store
	records   record.Store
	clock     *heldClock
	rt        *fake.Runtime
	dispatch  *acceptanceDispatch
	publisher *holderPublisher
	logs      *acceptanceLog
	log       *slog.Logger
	architect claim.Token
	daemon    *interruptedDaemon
}

// interruptedDaemon is one daemon process: its supervisor, its release mark, its task workflow and the
// issue reconciles it runs, and its outbox.
type interruptedDaemon struct {
	sup    *supervisor
	conns  *fake.Conns
	mark   *projectRelease
	work   *workflowRuntime
	queue  *taskIssueQueue
	runner *outbox
	end    context.CancelFunc
}

func newInterruptedRig(t *testing.T) *interruptedRig {
	t.Helper()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-208", Title: "Workflow", Phase: phase.Accepting, Generation: 1, Status: "in_progress", Rank: "U", HandedOver: true}
	logs := &acceptanceLog{}
	rig := &interruptedRig{t: t, ctx: ctx, issue: issue.Key, pool: pool, st: outboxTreeStore(t, pool), records: records, clock: microClock(),
		rt: fake.NewRuntime(), dispatch: newAcceptanceDispatch(issue.Key), publisher: &holderPublisher{}, logs: logs,
		log: slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the daemons' log:\n%s", logs.String())
		}
	})
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, records, issue, phase.Accepting); err != nil {
			return err
		}
		return records.PutSlot(ctx, tx, record.Slot{Issue: issue.Key, Index: 0, AdmittedAt: rig.clock.Now()})
	}); err != nil {
		t.Fatalf("seed %s at its acceptance: %v", issue.Key, err)
	}
	life, err := rig.st.OpenTreeLifecycle(ctx, "legion", issue.Key, treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatalf("open the tree of %s: %v", issue.Key, err)
	}
	rig.epoch, rig.architect = life.Epoch, mustClaimToken(t, issue.Key, claim.RoleArchitect)
	rig.boot()
	return rig
}

// boot stops the daemon that runs and starts the next on the same store, runtime and Dispatch, as
// daemon.go does: it ends the project releases an earlier process left (store.EndProjectReleasesAtBoot),
// reads the claims the newest release stopped (readReleaseStoppedClaims), and offers each issue's
// reconcile only as the boot's roster pass, Dispatch's notices and the daemon's own wakes do; this Dispatch
// sends no notice.
func (r *interruptedRig) boot() *interruptedDaemon {
	t, ctx := r.t, r.ctx
	t.Helper()
	if old := r.daemon; old != nil {
		old.end()
		old.sup.stop()
	}
	if _, err := r.st.EndProjectReleasesAtBoot(ctx, "legion", r.clock.Now()); err != nil {
		t.Fatalf("end the project releases at the boot: %v", err)
	}
	claims, err := r.st.IssuesClaims(ctx, "legion", []string{r.issue})
	if err != nil {
		t.Fatalf("read the stored claims at the boot: %v", err)
	}
	stopped, err := readReleaseStoppedClaims(ctx, r.st, "legion", claims, r.log)
	if err != nil {
		t.Fatalf("read the claims the project release stopped: %v", err)
	}
	mark, conns := &projectRelease{}, fake.NewConns()
	sup := newSupervisor(context.Background(), r.st, "legion", "LEGION", t.TempDir(), r.log)
	sup.deps = supervise.Deps{Runtime: r.rt, Conns: conns, Store: r.st, Specs: outboxSpecs{}, Clock: r.clock, Log: r.log,
		Limits:         supervise.Limits{LaunchFailures: 2, PromptFailures: 2, PromptRetires: 2},
		Timeouts:       supervise.Timeouts{Boot: time.Second, RegistrationIntervals: 2, RPC: time.Second, Probe: time.Second, Stop: time.Second, LaunchBackoff: time.Millisecond},
		PluginContract: api.DaemonAPIVersion(), RefreshGate: supervise.NewRefreshGate(0),
		TaskClaim: r.st.HasTaskClaim, TaskProcessHeld: r.st.TaskProcessHeld, StopRow: outboxStopRow(r.st), LiftStop: r.st.LiftClaimStop,
		ProjectReleaseHolds: mark.held}
	t.Cleanup(sup.stop)
	life, end := context.WithCancel(context.Background())
	t.Cleanup(end)
	runner := &outbox{dispatchProject: "LEGION", pool: r.pool, records: r.records, supervisor: sup, project: "legion", notices: r.publisher,
		log: r.log, now: r.clock.Now, releaseStopped: stopped, trees: r.st}
	w := &workflowRuntime{pool: r.pool, bootStore: r.st, dispatch: r.dispatch, dispatchProject: "LEGION", projectID: "legion",
		outbox: runner, log: r.log, releaseMark: mark, releaseStopped: stopped, issueReconcileWake: make(chan struct{}, 1), life: life,
		requestClose: func(context.Context, string, dispatch.CloseRequest) (dispatch.CloseRecord, error) {
			return dispatch.CloseRecord{}, &dispatch.Error{Status: http.StatusConflict, Code: "CLOSE_CHECK_PENDING"}
		}}
	queue, err := newTaskIssueQueue(w, r.dispatch, func(ctx context.Context, snapshot dispatch.WorkflowSnapshot, _ intake.IssueHint) error {
		return w.applyTaskSnapshot(ctx, snapshot, r.dispatch, nil)
	})
	if err != nil {
		t.Fatalf("open the issue reconciles: %v", err)
	}
	queue.life, w.taskIssues = life, queue
	// As workflowRuntime.newOutbox wires the outbox of a daemon on the task path.
	runner.taskBootStarts = w.taskBootStarts
	sup.OnDurableState(w.claimDurableState)
	r.daemon = &interruptedDaemon{sup: sup, conns: conns, mark: mark, work: w, queue: queue, runner: runner, end: end}
	return r.daemon
}

// reconcile offers the issue's reconcile, as the boot's roster pass or a Dispatch notice does, and waits
// until neither it nor any reconcile the daemon's own wakes offer after it runs any more.
func (r *interruptedRig) reconcile(when string) {
	t := r.t
	t.Helper()
	done := make(chan error, 1)
	if !r.daemon.queue.offer(r.ctx, intake.IssueHint{Issue: r.issue, Reload: true}, func(err error) { done <- err }) {
		t.Fatalf("%s: the queue refused the reconcile of %s", when, r.issue)
	}
	if err := testwait.ReceiveWithin(t, 20*time.Second, "the reconcile of "+r.issue+" "+when,
		"the queue must run the reconcile it took", done); err != nil {
		t.Fatalf("%s: the reconcile of %s: %v", when, r.issue, err)
	}
	r.settle(when)
}

func (r *interruptedRig) settle(when string) {
	t, q := r.t, r.daemon.queue
	t.Helper()
	deadline, idle := time.Now().Add(20*time.Second), 0
	for idle < 10 {
		if time.Now().After(deadline) {
			t.Fatalf("%s: the reconciles of %s kept running for 20 s", when, r.issue)
		}
		time.Sleep(30 * time.Millisecond)
		q.mu.Lock()
		running, retries := len(q.issues), len(q.retryReads)
		q.mu.Unlock()
		if retries != 0 {
			t.Fatalf("%s: a reconcile of %s failed and waits to be read again (the log shows why)", when, r.issue)
		}
		if running == 0 {
			idle++
		} else {
			idle = 0
		}
	}
	if m, found := r.daemon.sup.Machine(r.architect); found {
		testwait.Returns(t, "the architect's machine to settle "+when, m.Wait)
	}
}

// starts counts the processes the runtime started for the architect, spawned or resumed.
func (r *interruptedRig) starts() int {
	return len(slices.DeleteFunc(slices.Concat(r.rt.CallsOf("Spawn"), r.rt.CallsOf("Resume")), func(c fake.Call) bool {
		return c.Spec.Claim != r.architect
	}))
}

func (r *interruptedRig) machine() *supervise.Machine {
	r.t.Helper()
	m, unpin, found, err := r.daemon.sup.MachineOf(r.ctx, r.architect)
	if err != nil || !found {
		r.t.Fatalf("the daemon holds no machine of the architect %s: found %t, %v", r.architect, found, err)
	}
	unpin()
	return m
}

func (r *interruptedRig) stored() supervise.Claim {
	r.t.Helper()
	c, found, err := r.st.ReadClaim(r.ctx, r.architect)
	if err != nil || !found {
		r.t.Fatalf("read the architect's stored claim: found %t, %v", found, err)
	}
	return c
}

// architectReady starts the architect's claim and brings its session to ready, as a boot's start of an
// admitted tree's architect does.
func (r *interruptedRig) architectReady() {
	t, ctx := r.t, r.ctx
	t.Helper()
	m, _, err := createPinnedForTest(t, r.daemon.sup, ctx, supervise.Claim{Token: r.architect, Project: "legion", Issue: r.issue, Tree: r.issue,
		TreeEpoch: r.epoch, Role: claim.RoleArchitect, State: supervise.StateQueued})
	if err != nil {
		t.Fatalf("supervise the architect: %v", err)
	}
	r.daemon.conns.Register(r.architect, fake.NewConn())
	if err := m.Handle(ctx, supervise.RequestSpawn{Claim: r.architect}); err != nil {
		t.Fatalf("spawn the architect: %v", err)
	}
	r.comeUp(m)
}

// comeUp brings the architect's launching process to ready in its kept session.
func (r *interruptedRig) comeUp(m *supervise.Machine) {
	t, ctx := r.t, r.ctx
	t.Helper()
	if _, held := r.daemon.conns.Conn(r.architect); !held {
		r.daemon.conns.Register(r.architect, fake.NewConn())
	}
	c := m.Claim()
	session := cmp.Or(c.Session, "ses-architect")
	for _, ev := range []supervise.Event{
		supervise.StreamHello{Claim: r.architect, Generation: c.Generation},
		supervise.RequestRegister{Claim: r.architect, Generation: c.Generation, Session: session, SessionFile: "/sessions/architect.jsonl",
			PluginContract: api.DaemonAPIVersion()},
		supervise.RequestReady{Claim: r.architect, Generation: c.Generation, Session: session},
	} {
		if err := m.Handle(ctx, ev); err != nil {
			t.Fatalf("handle %T for the architect at launch %d: %v", ev, c.Generation, err)
		}
	}
	testwait.Returns(t, "the architect's machine to settle its ready", m.Wait)
}

// launchAcceptance has the running daemon take the acceptance task and send it to the ready architect.
func (r *interruptedRig) launchAcceptance() store.SavedTaskLaunch {
	t := r.t
	t.Helper()
	r.architectReady()
	r.reconcile("for the acceptance task's take and launch")
	m := r.machine()
	if c := m.Claim(); c.State == supervise.StateLaunching {
		r.comeUp(m)
		r.settle("once the acceptance task's process is ready")
	}
	snapshot, err := r.dispatch.WorkflowSnapshot(r.ctx, r.issue)
	if err != nil {
		t.Fatal(err)
	}
	launch, found, err := r.st.LatestTaskLaunch(r.ctx, r.issue, acceptanceTask, snapshot.Tasks[0].Attempt)
	c := m.Claim()
	t.Logf("the acceptance task's launch is %+v; the architect is %s at launch %d in session %q holding %+v", launch, c.State, c.Generation, c.Session, c.Pending)
	if err != nil || !found || launch.Claim != r.architect || launch.ProcessGeneration != c.Generation || launch.EndedAt != nil {
		t.Fatalf("premise: the acceptance task's launch is %+v, found %t, %v; want it bound to the architect's process", launch, found, err)
	}
	return launch
}

// currentLaunch answers the newest local launch of the attempt the acceptance slot holds now.
func (r *interruptedRig) currentLaunch() store.SavedTaskLaunch {
	r.t.Helper()
	slot := r.dispatch.slotNow()
	launch, found, err := r.st.LatestTaskLaunch(r.ctx, r.issue, acceptanceTask, slot.Attempt)
	if err != nil || !found {
		r.t.Fatalf("read the launch of the acceptance slot's attempt %q: found %t, %v", slot.Attempt, found, err)
	}
	return launch
}

// releaseDiesAtTheOpen runs the project release until it asks Dispatch to open the acceptance task again,
// and holds that ask there, as a daemon that dies at that moment leaves things: the release closed the
// task under its own release ID and ended the architect's claim project_release, and its row has no end.
// It answers the release ID the task is closed under.
func (r *interruptedRig) releaseDiesAtTheOpen() string {
	t := r.t
	t.Helper()
	opening, hold := make(chan struct{}), make(chan struct{})
	r.dispatch.mu.Lock()
	r.dispatch.holdOpen = func() { close(opening); <-hold }
	r.dispatch.mu.Unlock()
	t.Cleanup(func() { close(hold) })
	if _, started, err := r.releaser().Start(r.ctx, time.Minute, false); err != nil || !started {
		t.Fatalf("start the project release: started %t, %v", started, err)
	}
	testwait.ReceiveWithin(t, 20*time.Second, "the release's open of the acceptance task",
		"the release opens each task it closed once the claims it ended settle", opening)
	slot := r.dispatch.slotNow()
	if slot.ClosedAt == nil || slot.ReleaseID == "" || slot.Attempt == "" {
		t.Fatalf("premise: when the daemon dies the acceptance slot is %+v, want it closed under the release's ID with its attempt", slot)
	}
	if c := r.stored(); !c.ProjectReleased() {
		t.Fatalf("premise: when the daemon dies the architect is stored %s (project released %t), want it ended project_release", c.State, c.ProjectReleaseStopped)
	}
	if release, found, err := r.st.ReadProjectRelease(r.ctx, "legion"); err != nil || !found || !release.EndedAt.IsZero() {
		t.Fatalf("premise: when the daemon dies the newest release is %+v, found %t, %v; want it unended", release, found, err)
	}
	return slot.ReleaseID
}

// startNewerRelease records a newer project release that runs now, as another daemon process's release
// does: its row has no end, and this daemon holds no mark of it.
func (r *interruptedRig) startNewerRelease() {
	r.t.Helper()
	release, _, err := r.st.StartProjectRelease(r.ctx, "LEGION", r.clock.Now, time.Minute)
	if err != nil {
		r.t.Fatalf("record a newer project release: %v", err)
	}
	if newest, found, err := r.st.ReadProjectRelease(r.ctx, "legion"); err != nil || !found || newest.ID != release.ID || !newest.EndedAt.IsZero() {
		r.t.Fatalf("premise: the newest release is %+v, found %t, %v; want release %d, unended", newest, found, err, release.ID)
	}
}

// personStops stops the architect as a person's `legion stop` of the claim does.
func (r *interruptedRig) personStops() {
	r.t.Helper()
	if err := r.machine().Handle(r.ctx, supervise.RequestStop{Claim: r.architect, By: supervise.AskedByOperator, Asked: true}); err != nil {
		r.t.Fatalf("the person's stop of the architect: %v", err)
	}
	if c := r.stored(); !c.StopHolds() || c.ProjectReleased() {
		r.t.Fatalf("premise: after the person's stop the architect is stored %s (stopped row %d, last start row %d, project released %t), want its stop to hold",
			c.State, c.StoppedStartRow, c.LastStartRow, c.ProjectReleaseStopped)
	}
}

// personStopsTheIssue stops the issue's local work, as a person's stop of the issue does.
func (r *interruptedRig) personStopsTheIssue() {
	r.t.Helper()
	if _, err := r.pool.Exec(r.ctx, `update issues set stopped_by = $1, stop_actor = 'person' where key = $1`, r.issue); err != nil {
		r.t.Fatalf("stop the issue: %v", err)
	}
	if by, err := r.st.IssueStopSource(r.ctx, r.issue); err != nil || by != r.issue {
		r.t.Fatalf("premise: the issue's stop source is %q, %v; want %s", by, err, r.issue)
	}
}

// startsNothingAtTheBoot boots the next daemon and reconciles the issue twice, and requires no start of
// the architect.
func (r *interruptedRig) startsNothingAtTheBoot(why string) {
	r.t.Helper()
	before := r.starts()
	r.boot()
	r.reconcile("at the boot")
	r.reconcile("again after the boot")
	if got := r.starts() - before; got != 0 {
		r.t.Fatalf("the boot started the architect %d times, want none: %s", got, why)
	}
}

// saysNoStartOf requires the architect's line, if the release wrote one, to say the next boot does not
// start it.
func (r *interruptedRig) saysNoStartOf(when string, lines []api.ReleasedClaim) {
	r.t.Helper()
	for _, line := range lines {
		if line.Token == r.architect && line.BootStarts {
			r.t.Errorf("%s: the architect's line is %+v, want it to say the next boot does not start it", when, line)
		}
	}
}

// releaser is the running daemon's project release over the store and its task workflow.
func (r *interruptedRig) releaser() *projectReleaser {
	d := r.daemon
	s := &supervision{cfg: config.Config{Project: "LEGION", PodUpdateGrace: time.Second, WorkerStopTimeout: 2 * time.Second},
		log: r.log, plan: plan{project: "legion", release: d.mark}, supervisor: d.sup,
		runtime: releasePodRuntime{Runtime: r.rt, releasePods: &releasePods{}}}
	released := newProjectReleaser(s, r.st, d.work)
	released.ctx = r.ctx
	return released
}

// dryRun answers the project release's dry run's line of the architect.
func (r *interruptedRig) dryRun() []api.ReleasedClaim {
	r.t.Helper()
	view, started, err := r.releaser().Start(r.ctx, time.Minute, true)
	if err != nil || started || !view.DryRun {
		r.t.Fatalf("the dry run answered %+v, started %t, %v; want a dry run", view, started, err)
	}
	return view.Result.Claims
}

// release runs the project release to its finish and answers its claim lines. Each Dispatch refusal in
// refuse applies from the release's start.
func (r *interruptedRig) release() []api.ReleasedClaim {
	t := r.t
	t.Helper()
	if _, started, err := r.releaser().Start(r.ctx, time.Minute, false); err != nil || !started {
		t.Fatalf("start the project release: started %t, %v", started, err)
	}
	var finished store.ProjectRelease
	testwait.WithinPolling(t, 20*time.Second, 25*time.Millisecond, "the project release to finish", func() bool {
		release, found, err := r.st.ReadProjectRelease(r.ctx, "legion")
		if err != nil {
			t.Fatalf("read the project release: %v", err)
		}
		finished = release
		return found && !release.FinishedAt.IsZero()
	})
	view, err := api.ProjectReleaseResponseOf(finished)
	if err != nil {
		t.Fatalf("read the finished release's result: %v", err)
	}
	return view.Result.Claims
}

// saysOfArchitect requires the architect's line, ended project_release, to say whether the next boot
// starts it.
func (r *interruptedRig) saysOfArchitect(when string, lines []api.ReleasedClaim, starts bool) {
	r.t.Helper()
	for _, line := range lines {
		if line.Token == r.architect {
			if line.Ended != api.ReleasedClaimStopped || line.BootStarts != starts {
				r.t.Errorf("%s: the architect's line is %+v, want it ended project_release, which the next boot starts: %t", when, line, starts)
			}
			return
		}
	}
	r.t.Errorf("%s: the claim lines %+v have none of the architect", when, lines)
}

// roleMessage queues a role message to the architect.
func (r *interruptedRig) roleMessage() string {
	topic := notify.RoleTopicPrefix + string(r.architect)
	r.publisher.setAbsent(topic)
	enqueueOutbox(r.t, r.pool, r.records, mustOutboxRow(r.t, r.issue, record.RoleMessage{Role: string(r.architect), Body: "CI settled at the head"}, r.clock.Now()))
	return topic
}

func (r *interruptedRig) runOutbox() {
	r.clock.advance(5 * time.Minute)
	runDue(r.t, r.daemon.runner, r.clock.Now())
}

// messageWaits requires the role message to wait in the outbox for the architect's start.
func (r *interruptedRig) messageWaits(when string) {
	t := r.t
	t.Helper()
	r.runOutbox()
	if attempts, delivered := r.publisher.snapshot(); attempts != 0 || len(delivered) != 0 {
		t.Fatalf("%s: publish attempts = %d with %d delivered, want none: the row waits for the architect's start", when, attempts, len(delivered))
	}
	if _, lastError, present := outboxRowState(t, r.pool, r.issue); !present || !strings.Contains(lastError, "waits for") {
		t.Fatalf("%s: the row is present=%t with %q, want it waiting in the outbox", when, present, lastError)
	}
}

// messageEndsUndelivered requires the role message to go out once to a role nobody holds and end: no
// start of the architect is coming for it to wait for.
func (r *interruptedRig) messageEndsUndelivered(when string) {
	t := r.t
	t.Helper()
	r.runOutbox()
	if attempts, delivered := r.publisher.snapshot(); attempts != 1 || len(delivered) != 0 {
		t.Fatalf("%s: publish attempts = %d with %d delivered, want one refused publish to a role nobody holds", when, attempts, len(delivered))
	}
	if left := outboxRows(t, r.pool); left != 0 {
		t.Fatalf("%s: outbox rows left = %d, want the row finished undelivered", when, left)
	}
}

// interruptAcceptance launches the acceptance task to the architect and runs the project release that
// stops it there, which closes the task under the release, ends the architect's claim project_release and
// opens the task again; the release's dry run and its result each say the next boot starts the architect.
func (r *interruptedRig) interruptAcceptance() store.SavedTaskLaunch {
	t := r.t
	t.Helper()
	launch := r.launchAcceptance()
	r.saysOfArchitect("the dry run", r.dryRun(), true)
	r.saysOfArchitect("the release", r.release(), true)
	if c := r.stored(); !c.ProjectReleased() {
		t.Fatalf("premise: after the release the architect is stored %s (project released %t), want it ended project_release", c.State, c.ProjectReleaseStopped)
	}
	return launch
}

// TestProjectReleaseBootStartsTheArchitectOfATaskStoppedAtItsAcceptance gives an issue whose architect
// runs the owner's acceptance task on the task path a project release that interrupts that task. The
// release closes the task under its own release ID, ends the architect's claim project_release and opens
// the task again; its dry run and its result say the next boot starts the architect. The next boot, from
// current Dispatch facts and its normal startup alone, starts the architect once: a role message held for
// it waits for that start and reaches it once it is back, and a further reconcile starts nothing more.
func TestProjectReleaseBootStartsTheArchitectOfATaskStoppedAtItsAcceptance(t *testing.T) {
	t.Parallel()
	r := newInterruptedRig(t)
	r.interruptAcceptance()
	if closes, opens := r.dispatch.counts(); closes != 1 || opens != 1 {
		t.Fatalf("premise: the release closed the acceptance task %d times and opened it %d times, want once each", closes, opens)
	}

	before := r.starts()
	r.boot()
	topic := r.roleMessage()
	r.messageWaits("before the boot's reconcile")
	r.reconcile("at the boot")
	if got := r.starts() - before; got != 1 {
		t.Fatalf("the boot started the architect %d times, want once: acceptance is owed and the release interrupted it", got)
	}
	m := r.machine()
	if c, launch := m.Claim(), r.currentLaunch(); c.ProjectReleased() || launch.ProcessGeneration != c.Generation || launch.EndedAt != nil {
		t.Fatalf("after the boot's start the architect is %s at launch %d, and the acceptance task's launch is %+v; want the boot's process bound to that launch",
			c.State, c.Generation, launch)
	}
	r.messageWaits("while the boot's start brings the architect back")
	r.comeUp(m)
	r.publisher.setAbsent()
	r.runOutbox()
	if attempts, delivered := r.publisher.snapshot(); attempts != 1 || len(delivered) != 1 || delivered[0].topic != topic {
		t.Fatalf("once the architect is back: %d publish attempts delivered %+v, want the one publish to %s", attempts, delivered, topic)
	}
	if left := outboxRows(t, r.pool); left != 0 {
		t.Fatalf("once the architect is back: outbox rows left = %d, want the row finished", left)
	}
	r.reconcile("again after the boot")
	if got := r.starts() - before; got != 1 {
		t.Fatalf("after a further reconcile the boot's architect was started %d times, want still once", got)
	}
}

// TestProjectReleaseBootStartsTheArchitectOnceWhenTheReleaseDiedBeforeItOpenedTheAcceptanceTask gives the
// release a daemon that dies after it closed the acceptance task under its release ID and ended the
// architect's claim, before it opened the task again: the current release's completion was never seen.
// The next boot ends the release, opens the task it closed, and starts the architect once (R64: restart
// sees the current completion even if its notice was missed). A role message for the architect waits for
// that start from before the boot's first reconcile. A further reconcile and a further boot start nothing
// more.
func TestProjectReleaseBootStartsTheArchitectOnceWhenTheReleaseDiedBeforeItOpenedTheAcceptanceTask(t *testing.T) {
	t.Parallel()
	r := newInterruptedRig(t)
	r.launchAcceptance()
	r.releaseDiesAtTheOpen()

	before := r.starts()
	r.boot()
	r.roleMessage()
	r.messageWaits("before the boot's reconcile, while the task stays closed under the release that ended")
	r.reconcile("at the boot")
	if _, opens := r.dispatch.counts(); opens != 1 {
		t.Fatalf("the boot opened the acceptance task %d times, want once: the task stays closed under the release that ended", opens)
	}
	if got := r.starts() - before; got != 1 {
		t.Fatalf("the boot started the architect %d times, want once: acceptance is owed and the release that interrupted it ended", got)
	}
	m := r.machine()
	if c, launch := m.Claim(), r.currentLaunch(); c.ProjectReleased() || launch.ProcessGeneration != c.Generation || launch.EndedAt != nil {
		t.Fatalf("after the boot's start the architect is %s at launch %d, and the acceptance task's launch is %+v; want the boot's process bound to that launch",
			c.State, c.Generation, launch)
	}
	r.reconcile("again after the boot")
	r.comeUp(m)
	r.boot()
	r.reconcile("at a further boot")
	if got := r.starts() - before; got != 1 {
		t.Fatalf("after a further reconcile and a further boot the architect was started %d times, want still once", got)
	}
}

// TestAnEarlierProjectReleasesCompletionStartsNoArchitectWhileANewerReleaseRuns gives the boot an earlier
// release's completion, ended at the boot, while a newer release, which another daemon process runs, has
// no end. That completion does not clear the newer release's pause (R64): the boot starts no architect.
func TestAnEarlierProjectReleasesCompletionStartsNoArchitectWhileANewerReleaseRuns(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		interrupt func(r *interruptedRig)
	}{
		{"the earlier release finished", func(r *interruptedRig) { r.interruptAcceptance() }},
		{"the earlier release died with the task closed under its ID", func(r *interruptedRig) {
			r.launchAcceptance()
			r.releaseDiesAtTheOpen()
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newInterruptedRig(t)
			tc.interrupt(r)
			before := r.starts()
			r.boot()
			r.startNewerRelease()
			r.reconcile("at the boot, while the newer release runs")
			r.reconcile("again while the newer release runs")
			if got := r.starts() - before; got != 0 {
				t.Fatalf("while the newer release runs the boot started the architect %d times, want none: an earlier completion does not clear its pause", got)
			}
		})
	}
}

// TestAnActiveProjectReleaseHoldsTheBootsStartOfTheArchitectItInterrupted gives the boot, after a release
// that interrupted the architect at its acceptance, a release that is active now: by the daemon's own
// mark alone, or by the newest release row with no end alone. Neither lets the boot start the architect;
// once the active release is over, the boot's next reconcile starts it once.
func TestAnActiveProjectReleaseHoldsTheBootsStartOfTheArchitectItInterrupted(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		hold, over func(r *interruptedRig)
	}{
		{"the release's mark in the daemon",
			func(r *interruptedRig) {
				if !r.daemon.mark.mark() {
					r.t.Fatal("premise: the daemon's release mark was held already")
				}
			},
			func(r *interruptedRig) { r.daemon.mark.unmark() }},
		{"the newest release row with no end",
			func(r *interruptedRig) { r.startNewerRelease() },
			func(r *interruptedRig) {
				if _, err := r.st.EndProjectReleasesAtBoot(r.ctx, "legion", r.clock.Now()); err != nil {
					r.t.Fatalf("end the newer release: %v", err)
				}
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newInterruptedRig(t)
			r.interruptAcceptance()
			before := r.starts()
			r.boot()
			tc.hold(r)
			r.reconcile("at the boot, while a release is active")
			r.reconcile("again while a release is active")
			if got := r.starts() - before; got != 0 {
				t.Fatalf("while a release is active the boot started the architect %d times, want none", got)
			}
			tc.over(r)
			r.reconcile("once the active release is over")
			if got := r.starts() - before; got != 1 {
				t.Fatalf("control: once the active release is over the architect was started %d times, want once: the check cannot see a start", got)
			}
		})
	}
}

// TestTheBootUndoesNoPersonsStopOfTheArchitectTheReleaseInterrupted gives the architect that a release
// interrupted at its acceptance a person's stop: of the claim before the release or after it, of the
// issue, or of the task in Dispatch while the release runs. The boot starts no architect, and no release
// line says it would.
func TestTheBootUndoesNoPersonsStopOfTheArchitectTheReleaseInterrupted(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		stop func(r *interruptedRig)
	}{
		{"the person stopped the architect before the release", func(r *interruptedRig) {
			r.launchAcceptance()
			r.personStops()
			r.saysNoStartOf("the release", r.release())
		}},
		{"the person stopped the architect after the release", func(r *interruptedRig) {
			r.interruptAcceptance()
			r.personStops()
		}},
		{"the person stopped the issue after the release", func(r *interruptedRig) {
			r.interruptAcceptance()
			r.personStopsTheIssue()
		}},
		{"the person stopped the task in Dispatch while the release ran", func(r *interruptedRig) {
			r.launchAcceptance()
			r.dispatch.mu.Lock()
			r.dispatch.onClose = r.dispatch.stopTask
			r.dispatch.mu.Unlock()
			r.saysNoStartOf("the release", r.release())
			if slot := r.dispatch.slotNow(); slot.ClosedAt == nil {
				r.t.Fatalf("premise: after the release the acceptance slot is %+v, want it closed by the person's stop", slot)
			}
			if _, opens := r.dispatch.counts(); opens != 0 {
				r.t.Fatalf("premise: the release opened the task the person closed %d times, want none", opens)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newInterruptedRig(t)
			tc.stop(r)
			r.startsNothingAtTheBoot("a person's stop holds")
		})
	}
}

// TestTheBootUndoesNoLostCustodyOfTheAcceptanceTaskTheReleaseInterrupted gives the acceptance task that a
// release interrupted a custody this daemon no longer holds: another team holds the task now, or Dispatch
// refuses the boot's close or open of the task the dead release left closed. The boot starts no
// architect, and a role message for the architect does not wait for a start that never comes.
func TestTheBootUndoesNoLostCustodyOfTheAcceptanceTaskTheReleaseInterrupted(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		lose func(r *interruptedRig)
	}{
		{"another team holds the task now", func(r *interruptedRig) {
			r.interruptAcceptance()
			r.dispatch.takeForAnotherTeam()
		}},
		{"Dispatch refuses the boot's close with 409", func(r *interruptedRig) {
			r.launchAcceptance()
			r.releaseDiesAtTheOpen()
			r.dispatch.refuse["close"] = http.StatusConflict
		}},
		{"Dispatch refuses the boot's close with 404", func(r *interruptedRig) {
			r.launchAcceptance()
			r.releaseDiesAtTheOpen()
			r.dispatch.refuse["close"] = http.StatusNotFound
		}},
		{"Dispatch refuses the boot's open with 409", func(r *interruptedRig) {
			r.launchAcceptance()
			r.releaseDiesAtTheOpen()
			r.dispatch.refuse["open"] = http.StatusConflict
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newInterruptedRig(t)
			tc.lose(r)
			r.startsNothingAtTheBoot("this daemon no longer holds the task's custody")
			r.roleMessage()
			r.messageEndsUndelivered("after the boot left the task where the lost custody holds it")
		})
	}
}

// TestTheBootUndoesNoSatisfiedAcceptanceOfTheArchitectTheReleaseInterrupted gives the acceptance that a
// release interrupted an end that satisfies it: the attempt has its accepted report, or the task is
// cancelled after the release, so its attempt is no longer current. The boot starts no architect, a
// release line written once acceptance was satisfied says it would not, and a role message for the
// architect does not wait for a start that never comes.
func TestTheBootUndoesNoSatisfiedAcceptanceOfTheArchitectTheReleaseInterrupted(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		satisfy func(r *interruptedRig)
	}{
		{"the attempt has its accepted report", func(r *interruptedRig) {
			r.launchAcceptance()
			r.dispatch.reportAccepted(r.t)
			r.saysOfArchitect("the dry run", r.dryRun(), false)
			r.saysOfArchitect("the release", r.release(), false)
		}},
		{"the task is cancelled after the release", func(r *interruptedRig) {
			r.launchAcceptance()
			r.release()
			r.dispatch.cancel()
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newInterruptedRig(t)
			tc.satisfy(r)
			r.startsNothingAtTheBoot("acceptance is satisfied")
			r.roleMessage()
			r.messageEndsUndelivered("after the boot")
		})
	}
}

// TestAProjectReleaseByItselfStartsNoArchitectAtTheBoot gives the release an architect that runs with no
// owed, eligible task: its issue's acceptance task is cancelled. The release ends the architect's claim
// project_release; neither its dry run nor its result says the next boot starts it, the boot starts
// nothing, and a role message held for the architect does not wait for a start that never comes.
func TestAProjectReleaseByItselfStartsNoArchitectAtTheBoot(t *testing.T) {
	t.Parallel()
	r := newInterruptedRig(t)
	r.dispatch.cancel()
	r.architectReady()
	r.reconcile("with the acceptance task cancelled")
	r.saysOfArchitect("the dry run", r.dryRun(), false)
	r.saysOfArchitect("the release", r.release(), false)
	if c := r.stored(); !c.ProjectReleased() {
		t.Fatalf("premise: after the release the architect is stored %s (project released %t), want it ended project_release", c.State, c.ProjectReleaseStopped)
	}
	before := r.starts()
	r.boot()
	r.roleMessage()
	r.reconcile("at the boot")
	r.reconcile("again after the boot")
	if got := r.starts() - before; got != 0 {
		t.Fatalf("the boot started the architect %d times, want none: a release by itself starts nothing", got)
	}
	r.messageEndsUndelivered("after the boot")
}

// TestARoleMessageWaitsWhileDispatchCannotSayWhetherTheBootStartsTheArchitect gives the boot, after a
// release that interrupted the architect at its acceptance, a Dispatch that cannot be read. A role message
// for the architect does not take the failed read for "no start is coming": it waits in the outbox and
// reads again, and once Dispatch answers, the boot starts the architect and the message keeps waiting for
// it.
func TestARoleMessageWaitsWhileDispatchCannotSayWhetherTheBootStartsTheArchitect(t *testing.T) {
	t.Parallel()
	r := newInterruptedRig(t)
	r.interruptAcceptance()
	before := r.starts()
	r.boot()
	r.dispatch.failReads(true)
	r.roleMessage()
	r.runOutbox()
	if attempts, delivered := r.publisher.snapshot(); attempts != 0 || len(delivered) != 0 {
		t.Fatalf("while Dispatch cannot be read: publish attempts = %d with %d delivered, want none: the row waits and reads again", attempts, len(delivered))
	}
	if _, lastError, present := outboxRowState(t, r.pool, r.issue); !present ||
		!strings.Contains(lastError, "waits for a read of whether the boot's task reconcile starts it again") {
		t.Fatalf("while Dispatch cannot be read the row is present=%t with %q, want it waiting for the read", present, lastError)
	}
	r.dispatch.failReads(false)
	r.reconcile("at the boot, once Dispatch answers")
	if got := r.starts() - before; got != 1 {
		t.Fatalf("control: once Dispatch answers the boot started the architect %d times, want once", got)
	}
	r.messageWaits("while the boot's start brings the architect back")
}
