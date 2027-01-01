package daemon

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/taskway"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

var forbiddenLaunch = &dispatch.Error{Status: http.StatusForbidden, Code: "RUN_REPORT_FORBIDDEN", Message: "the binding does not hold this launch"}

func toldOfTheLaunch(t *testing.T, st *store.Store, issue string, names ...string) {
	t.Helper()
	notices := noticesOfKind(t, st.Pool(), issue, "message-refused")
	if len(notices) != 1 || notices[0].Role != claim.RoleArchitect {
		t.Fatalf("the notices are %+v, want one for the architect", notices)
	}
	for _, name := range append(names, issue, forbiddenLaunch.Code, forbiddenLaunch.Message) {
		if !strings.Contains(notices[0].Reason, name) {
			t.Errorf("the architect hears %q, want it to name %q", notices[0].Reason, name)
		}
	}
}

func TestTheArchitectHearsOnceOfALaunchThatDispatchRefuses(t *testing.T) {
	t.Parallel()
	st := taskCustodyTestStore(t)
	for range 2 {
		rig := newNoticeRigOf(t)
		rig.authority.err = forbiddenLaunch
		row := startTaskLaunchRow(rig.token, startTaskSession, startTaskGeneration)
		agent := newStartTaskRig(t, workingClaim(), true, startTaskLaunches{rows: []store.SavedTaskLaunch{row}}, rig.authority)
		rig.notices.refusals = agent.runs.refusals
		agent.runs.refusals.tell = noticeKeeper(st)
		rig.passes(time.Minute)
		toldOfTheLaunch(t, st, startTaskIssue, "implementer", startTaskAttempt)
		agent.ask(t, startTaskGeneration, startTaskSession)
		rig.passes(10 * time.Minute)
		toldOfTheLaunch(t, st, startTaskIssue, "implementer")
	}
}

func TestTheArchitectHearsNothingOfALaunchThatAnotherOneReplaced(t *testing.T) {
	t.Parallel()
	rig := newNoticeRigOf(t)
	rig.authority.err = &dispatch.Error{Status: http.StatusConflict, Code: "RUN_REPORT_CONFLICT"}
	rig.notices.refusals.tell = func(_ context.Context, _, _, reason string) error {
		t.Errorf("the architect hears %q, want nothing", reason)
		return nil
	}
	rig.passes(10 * time.Minute)
}

func TestTheArchitectHearsOfARefusedLaunchWhenTheStoreIsBack(t *testing.T) {
	t.Parallel()
	rig := newNoticeRigOf(t)
	rig.authority.err = forbiddenLaunch
	away, told := true, 0
	rig.notices.refusals.tell = func(context.Context, string, string, string) error {
		if away {
			return errors.New("the store did not answer")
		}
		told++
		return nil
	}
	rig.passes(time.Minute)
	away = false
	rig.passes(10 * time.Minute)
	if told != 1 {
		t.Fatalf("the store is back, and the architect got %d notices, want one", told)
	}
}

func TestTheArchitectHearsOfARefusedLaunchWhileAnotherOneOfTheAgentGetsNoAnswer(t *testing.T) {
	t.Parallel()
	refused := startTaskLaunchRow(mustClaimToken(t, startTaskIssue, claim.RoleImplementer), startTaskSession, startTaskGeneration)
	other := refused
	other.Launch, other.BindingID = 2, "binding-2"
	for name, rows := range map[string][]store.SavedTaskLaunch{
		"the refusal comes first": {refused, other},
		"the refusal comes last":  {other, refused},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newTaskNoticeRig(t, givesWork, rows)
			rig.authority.current = rows
			rig.authority.errOf = map[string]error{refused.BindingID: forbiddenLaunch, other.BindingID: errors.New("connection refused")}
			told := 0
			rig.notices.refusals.tell = func(context.Context, string, string, string) error {
				told++
				return nil
			}
			rig.passes(time.Hour)
			if told != 1 {
				t.Fatalf("the architect got %d notices in an hour, want one", told)
			}
		})
	}
}

type forbiddenText struct{ taskConfirmationTestClient }

func (*forbiddenText) TaskLaunchText(context.Context, claim.TaskLaunch, string, claim.TaskLaunchProof) (dispatch.TaskLaunchWord, error) {
	return dispatch.TaskLaunchWord{}, forbiddenLaunch
}

func TestTheWiredDaemonTellsTheArchitectOfARefusedLaunch(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	life, err := st.OpenTreeLifecycle(ctx, r.project, custodyTestIssue, treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	worker, machine, _ := readyExecutionWorker(t, r, life.Epoch, "builder")
	c := machine.Claim()
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "build", 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	launch, err := st.ReserveTaskLaunch(ctx, claim.TaskLaunch{Issue: custodyTestIssue, Task: "build", Attempt: custodyTestAttempt, Launch: 1}, take.TeamRun, worker)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(st.BindTaskProcess(ctx, launch, c.Generation), st.RecordTaskSession(ctx, launch, c.Session)); err != nil {
		t.Fatal(err)
	}
	registry, runs := taskway.NewRegistry(), newTaskwayRuns()
	registry.Ordered(worker, taskway.Run{Generation: c.Generation, PodUID: "pod-1"})
	runs.serve(taskway.NewAgents(), registry, r.sup.post, st, time.Now, quietLogger())
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatchProject: "LEGION", projectID: r.project,
		dispatch: &forbiddenText{}, releaseMark: &projectRelease{}, log: quietLogger()}
	if err := decideAgentRuns(ctx, plan{agentRuns: runs}, r.sup, w, st); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the architect hears of the refused launch", func() bool {
		return len(noticesOfKind(t, st.Pool(), custodyTestIssue, "message-refused")) > 0
	})
	toldOfTheLaunch(t, st, custodyTestIssue, "builder", custodyTestAttempt)
}

type forbiddenConfirmation struct{ taskConfirmationTestClient }

func (*forbiddenConfirmation) ConfirmTaskLaunch(context.Context, string, string, uint64, report.Binding) (report.Confirmation, error) {
	return report.Confirmation{}, forbiddenLaunch
}

func TestTheArchitectHearsOnceOfALaunchThatDispatchDoesNotConfirm(t *testing.T) {
	t.Parallel()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	take, err := st.ReserveTaskTake(t.Context(), custodyTestIssue, "build", 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(t.Context(), take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true,
		Attempts: []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: "build", TeamRun: take.TeamRun, Current: true,
			Definition: dispatch.WorkflowTask{ID: "build", Role: "implementer", Repository: "acme/widgets"}}}}
	slot := dispatch.WorkflowTaskSlot{Key: "build", TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
	for range 2 {
		w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: &forbiddenConfirmation{}, dispatchProject: "LEGION", projectID: "legion",
			outbox: &outbox{supervisor: r.sup}}
		w.custodyRefusals.tell = noticeKeeper(st)
		for range 2 {
			if err := w.launchSelectedTask(t.Context(), snapshot, slot); !dispatchForbidden(err) {
				t.Fatalf("the launch ended with %v, want Dispatch's refusal", err)
			}
		}
		toldOfTheLaunch(t, st, custodyTestIssue, "build", custodyTestAttempt)
	}
}

func (p *pacedLaunchRig) tellsTheArchitect() {
	p.w.custodyRefusals.tell = noticeKeeper(p.st)
	p.w.custodyRefusals.now = func() time.Time {
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.now
	}
}

func (p *pacedLaunchRig) pacedReadsFor(d time.Duration) {
	p.t.Helper()
	for until := p.w.custodyRefusals.now().Add(d); p.w.custodyRefusals.now().Before(until); {
		p.nextPacedRead(p.dispatch.asked())
	}
}

func (p *pacedLaunchRig) noticesForTheArchitect() []string {
	p.t.Helper()
	var reasons []string
	for _, notice := range noticesOfKind(p.t, p.st.Pool(), p.issue, "message-refused") {
		reasons = append(reasons, notice.Reason)
	}
	return reasons
}

func TestTheArchitectHearsOnceOfALaunchWhoseFirstConfirmationStaysRefused(t *testing.T) {
	t.Parallel()
	for name, refusal := range map[string]*dispatch.Error{
		"not found": {Status: http.StatusNotFound, Code: "RUN_REPORT_NOT_FOUND", Message: "no such attempt"},
		"conflict":  {Status: http.StatusConflict, Code: "RUN_REPORT_CONFLICT", Message: "the team run is not current"},
		"identity":  {Status: http.StatusServiceUnavailable, Code: launchPullIdentityUnavailable, Message: "GitHub contradicts itself"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newProducingLaunchRig(t)
			p.tellsTheArchitect()
			p.dispatch.change(func() { p.dispatch.refuse = func(report.Binding) error { return refusal } })
			p.deliverSettled()
			p.pacedReadsFor(29 * time.Minute)
			if heard := p.noticesForTheArchitect(); len(heard) != 0 {
				t.Fatalf("the architect heard %q within 29 minutes, want nothing yet", heard)
			}
			p.pacedReadsFor(2 * time.Minute)
			heard := p.noticesForTheArchitect()
			if len(heard) != 1 {
				t.Fatalf("the architect heard %q after 31 minutes, want one notice", heard)
			}
			for _, part := range []string{strconv.Itoa(refusal.Status), refusal.Code, refusal.Message, custodyTestAttempt} {
				if !strings.Contains(heard[0], part) {
					t.Errorf("the architect heard %q, want it to name %q", heard[0], part)
				}
			}
			p.w.custodyRefusals = taskCustodyRefusals{}
			p.tellsTheArchitect()
			p.pacedReadsFor(time.Hour)
			if heard := p.noticesForTheArchitect(); len(heard) != 1 {
				t.Fatalf("the architect heard %q after a new start of the daemon, want the one notice", heard)
			}
			p.dispatch.change(func() { p.dispatch.refuse = func(report.Binding) error { return nil } })
			p.nextPacedRead(p.dispatch.asked())
			p.started(pacedLaunchHead)
		})
	}
}

func TestATaskIsReadAgainUntilItsStartWaitsForNoReportOfTheRunBefore(t *testing.T) {
	t.Parallel()
	p := newProducingLaunchRig(t)
	refused := fake.SpawnResult{Err: runtime.NoProcessStarted(runtime.ErrReportsWait)}
	p.rt.ScriptSpawn(refused, refused)
	if err := p.deliver(); err != nil {
		t.Fatalf("a start that waits for a report ended as a failed launch: %v", err)
	}
	first := p.launch()
	if first.ProcessLocator != nil {
		t.Fatalf("the first report wait recorded a process: %+v", first)
	}
	p.nextPacedRead(p.dispatch.asked())
	if second := p.launch(); second.TaskLaunchProof != first.TaskLaunchProof || second.ProcessLocator != nil {
		t.Fatalf("the second report wait changed the reserved launch or recorded a process: first %+v, second %+v", first, second)
	}
	p.nextPacedRead(p.dispatch.asked())
	if calls, launch := p.rt.CallsOf("Spawn"), p.launch(); len(calls) != 3 || launch.Launch != 1 ||
		launch.TaskLaunchProof != first.TaskLaunchProof || launch.ProcessGeneration == 0 || launch.ProcessLocator == nil || p.w.taskIssues.owesRetry() {
		t.Fatalf("after two starts that waited for a report: %d starts and the launch %+v, want a third start that gives launch 1 its process", len(calls), launch)
	}

	t.Run("uncertain start stays bound", func(t *testing.T) {
		p := newProducingLaunchRig(t)
		p.rt.ScriptSpawn(fake.SpawnResult{Err: runtime.ErrReportsWait})
		p.deliverSettled()
		before := p.launch()
		if before.ProcessGeneration == 0 || before.ProcessLocator != nil {
			t.Fatalf("report wait left %+v, want a bound generation without a recorded process", before)
		}
		err := p.deliver()
		after := p.launch()
		if after.TaskLaunchProof != before.TaskLaunchProof || after.ProcessGeneration != before.ProcessGeneration ||
			after.ProcessLocator != nil || after.EndedAt != nil || len(p.rt.CallsOf("Spawn")) != 1 {
			t.Fatalf("a report wait without proof changed its binding or started another process: before %+v, after %+v, error %v",
				before, after, err)
		}
		if err == nil || !strings.Contains(err.Error(), "the launcher has not accounted for bound task launch") {
			t.Fatalf("a report wait without proof returned %v, want the launch held", err)
		}
	})
}

func TestARefusalLastsAcrossTheLongestWaitBetweenTwoReadings(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		told := 0
		refusals := &taskCustodyRefusals{tell: func(context.Context, string, string, string) error {
			told++
			return nil
		}}
		role := mustClaimToken(t, startTaskIssue, claim.RoleImplementer)
		launch := startTaskLaunchRow(role, startTaskSession, startTaskGeneration)
		wait := productionRepositoryReads().retry.Max
		for since := time.Duration(0); since <= refusalLastsAfter+wait; since += wait {
			if err := refusals.refused(t.Context(), role, launch, staleLaunch); err != nil {
				t.Fatal(err)
			}
			time.Sleep(wait)
		}
		if told != 1 {
			t.Fatalf("Dispatch refused the launch every %s for over %s, and the architect got %d notices, want one", wait, refusalLastsAfter, told)
		}
	})
}

func TestTheArchitectHearsOfALaunchThatDispatchForbidsAtTheStartOfItsProcess(t *testing.T) {
	t.Parallel()
	p := newProducingLaunchRig(t)
	p.tellsTheArchitect()
	asked := 0
	p.dispatch.change(func() {
		p.dispatch.refuse = func(report.Binding) error {
			if asked++; asked == 2 {
				return forbiddenLaunch
			}
			return nil
		}
	})
	if err := p.deliver(); !dispatchForbidden(err) {
		t.Fatalf("the launch ended with %v, want Dispatch's refusal of the second confirmation", err)
	}
	if heard := p.noticesForTheArchitect(); len(heard) != 1 || !strings.Contains(heard[0], forbiddenLaunch.Message) {
		t.Fatalf("the architect heard %q, want one notice with Dispatch's words", heard)
	}
}

func TestTheArchitectHearsNothingOfAFirstRefusalThatEnds(t *testing.T) {
	t.Parallel()
	p := newProducingLaunchRig(t)
	p.tellsTheArchitect()
	p.dispatch.change(func() { p.dispatch.refuse = func(report.Binding) error { return staleLaunch } })
	p.deliverSettled()
	p.pacedReadsFor(29 * time.Minute)
	p.dispatch.change(func() { p.dispatch.refuse = func(report.Binding) error { return nil } })
	p.nextPacedRead(p.dispatch.asked())
	p.started(pacedLaunchHead)
	if heard := p.noticesForTheArchitect(); len(heard) != 0 {
		t.Fatalf("the architect heard %q of a launch that started, want nothing", heard)
	}
}

func TestTheArchitectHearsOfALaunchWhoseTextDispatchDoesNotTake(t *testing.T) {
	t.Parallel()
	for name, refusal := range map[string]*dispatch.Error{
		"not found": {Status: http.StatusNotFound, Code: "RUN_REPORT_NOT_FOUND", Message: "no such attempt"},
		"conflict":  {Status: http.StatusConflict, Code: "RUN_REPORT_CONFLICT", Message: "the plan of the text is not current"},
		"forbidden": forbiddenLaunch,
		"invalid":   {Status: http.StatusBadRequest, Code: "INVALID_INPUT", Message: "the text has no digest"},
		"identity":  {Status: http.StatusServiceUnavailable, Code: launchPullIdentityUnavailable, Message: "GitHub contradicts itself"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newProducingLaunchRig(t)
			p.tellsTheArchitect()
			p.w.agentProgramRole = func(claim.Role) bool { return true }
			p.dispatch.change(func() {
				p.dispatch.refuse = func(sent report.Binding) error {
					if sent.TaskText != nil {
						return refusal
					}
					return nil
				}
			})
			if err := p.deliver(); err != nil {
				p.w.taskIssues.deferRead(intake.IssueHint{Issue: p.issue, Revision: pacedLaunchRevision})
			}
			p.pacedReadsFor(31 * time.Minute)
			if heard := p.noticesForTheArchitect(); len(heard) != 1 || !strings.Contains(heard[0], refusal.Message) {
				t.Fatalf("the architect heard %q after 31 minutes, want one notice with Dispatch's words", heard)
			}
		})
	}
}

func TestWhoHearsOfARefusalOfALaunchThatHasItsAgent(t *testing.T) {
	t.Parallel()
	conflict := &dispatch.Error{Status: http.StatusConflict, Code: "RUN_REPORT_CONFLICT", Message: "the pull request is closed"}
	row := startTaskLaunchRow("", startTaskSession, startTaskGeneration)
	holds := func(r *taskNoticeRig, held bool) {
		if err := r.workflow.settleTaskDelivery(t.Context(), dispatch.WorkflowSnapshot{Issue: startTaskIssue,
			Attempts: []dispatch.WorkflowAttempt{{ID: startTaskAttempt, Current: true}},
			Tasks:    []dispatch.WorkflowTaskSlot{{Key: row.Task, TeamRun: row.TeamRun, Attempt: startTaskAttempt, LaunchReady: !held}}}, row); err != nil {
			t.Error(err)
		}
	}
	for name, tc := range map[string]struct {
		run  func(*taskNoticeRig)
		want int
	}{
		"it lasts":                        {func(r *taskNoticeRig) { r.passes(2 * time.Hour) }, 1},
		"it lasts less than half an hour": {func(r *taskNoticeRig) { r.passes(29 * time.Minute) }, 0},
		"Dispatch takes the launch between two refusals": {func(r *taskNoticeRig) {
			r.passes(20 * time.Minute)
			r.authority.err = nil
			r.passes(time.Hour)
			r.authority.err = conflict
			r.passes(20 * time.Minute)
		}, 0},
		"the workflow holds the task": {func(r *taskNoticeRig) {
			holds(r, true)
			r.passes(2 * time.Hour)
		}, 0},
		"the workflow holds the task for ten minutes between two refusals": {func(r *taskNoticeRig) {
			r.passes(20 * time.Minute)
			holds(r, true)
			r.passes(10 * time.Minute)
			holds(r, false)
			r.passes(29 * time.Minute)
			r.early = len(r.told)
			r.passes(2 * time.Minute)
		}, 1},
		"the workflow holds the task for a while, and the refusal goes on": {func(r *taskNoticeRig) {
			holds(r, true)
			r.passes(time.Hour)
			holds(r, false)
			r.passes(29 * time.Minute)
			r.early = len(r.told)
			r.passes(2 * time.Minute)
		}, 1},
		"the launch is over": {func(r *taskNoticeRig) {
			r.passes(10 * time.Minute)
			r.notices.refusals.settle(row.TaskLaunch, true, false)
			r.passes(2 * time.Hour)
		}, 0},
		"Dispatch finds the launch invalid": {func(r *taskNoticeRig) {
			r.authority.err = &dispatch.Error{Status: http.StatusBadRequest, Code: "INVALID_INPUT", Message: "the launch has no session"}
			r.passes(2 * time.Hour)
		}, 1},
		"GitHub contradicts itself about the pull request": {func(r *taskNoticeRig) {
			r.authority.err = &dispatch.Error{Status: http.StatusServiceUnavailable, Code: launchPullIdentityUnavailable, Message: "GitHub contradicts itself"}
			r.passes(2 * time.Hour)
		}, 1},
		"Dispatch takes no more requests for a while": {func(r *taskNoticeRig) {
			r.authority.err = &dispatch.Error{Status: http.StatusTooManyRequests, Message: "too many requests"}
			r.passes(2 * time.Hour)
		}, 0},
		"the daemon's login has ended": {func(r *taskNoticeRig) {
			r.authority.err = &dispatch.Error{Status: http.StatusUnauthorized, Message: "the token has expired"}
			r.passes(2 * time.Hour)
		}, 0},
		"Dispatch does not answer": {func(r *taskNoticeRig) {
			r.authority.err = &dispatch.Error{Status: http.StatusBadGateway, Message: "bad gateway"}
			r.passes(2 * time.Hour)
		}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newNoticeRigOf(t)
			rig.authority.err = conflict
			rig.workflow = &workflowRuntime{}
			rig.notices.refusals = &rig.workflow.custodyRefusals
			rig.notices.refusals.now = rig.notices.now
			rig.notices.refusals.tell = func(_ context.Context, _, _, reason string) error {
				rig.told = append(rig.told, reason)
				return nil
			}
			tc.run(rig)
			if len(rig.told) != tc.want || rig.early != 0 {
				t.Fatalf("the architect heard %q, want %d notices", rig.told, tc.want)
			}
		})
	}
}
