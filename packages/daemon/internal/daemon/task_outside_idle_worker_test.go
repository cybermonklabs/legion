package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	ownTaskKey       = "default/own"
	ownTaskAttempt   = "4be61017-a103-4c32-9f86-c7dc849da3fb"
	nextTaskKey      = "default/next"
	nextTaskAttempt  = "0d8f4a52-8d0b-4c54-9a1e-5c8b3f9e7a16"
	takenTaskKey     = "default/build"
	otherLaunchLine  = "a task waits for another launch of its agent"
	otherLaunchDelay = "the next pass over the task"
)

// teamPod is the pod of one team, which has a slot for each role.
type teamPod struct {
	*productionPodRuntime
	withdrawn bool
}

func (p *teamPod) TaskPodPlacement(context.Context, string, claim.Agent, claim.Role) (string, runtime.PodLack, error) {
	if p.withdrawn {
		return "", runtime.PodLack{}, nil
	}
	return newProductionPod, runtime.PodLack{}, nil
}

func (p *teamPod) StopTaskScope(ctx context.Context, loc runtime.Locator, _ uint64) error {
	return p.Stop(ctx, loc)
}

// oneSlotTeam has one slot of a role, for its own tasks and for those that it took from another issue.
type oneSlotTeam struct {
	*pacedLaunchRig
	role      claim.Role
	worker    claim.Token
	run       string
	own       *dispatch.WorkflowSnapshot
	source    *dispatch.WorkflowSnapshot
	pod       *teamPod
	conn      *fake.Conn
	teamReads func() error
}

func newOneSlotTeam(t *testing.T, key string) *oneSlotTeam {
	t.Helper()
	st, take := newOutsideTakeOf(t, key)
	source := outsideBeforeReservationSnapshot(take, true)
	source.Attempts[0].Definition.Repository = pacedLaunchRepo
	r := &oneSlotTeam{role: claim.RoleImplementer, run: take.TeamRun, source: &source, teamReads: func() error { return nil }}
	if key == "@plan" {
		r.role = claim.RolePlanner
		slot := source.Tasks[0]
		slot.Role, slot.LaunchReady = "planner", false
		source.Attempts[0].Definition.Role = "planner"
		source.Plan, source.Tasks, source.PlanTask = nil, nil, &slot
	}
	r.own = &dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true, Status: "in_progress", Labeled: true, Revision: pacedLaunchRevision}
	grantTeamPlan(r.own, take.TeamRun)
	r.pacedLaunchRig = runPacedLaunchRig(t, st, &source, key, func(ctx context.Context, p *pacedLaunchRig, read dispatch.WorkflowSnapshot) error {
		var failures []error
		if read.Issue == custodyTestIssue {
			failures = append(failures, p.w.settleTaskDeliveries(ctx, read))
			for _, slot := range read.Tasks {
				failures = append(failures, p.w.launchSelectedTask(ctx, read, slot))
			}
			return errors.Join(failures...)
		}
		failures = append(failures, p.w.settleTaskDeliveries(ctx, read))
		for _, slot := range taskSlots(read) {
			attempt, _ := taskAttemptOf(read, slot.Attempt)
			failures = append(failures, p.w.applyOutsideTask(ctx, read, slot, attempt, p.dispatch, nil))
		}
		return errors.Join(failures...)
	})
	r.worker = mustClaimToken(t, custodyTestIssue, r.role)
	r.pod = &teamPod{productionPodRuntime: &productionPodRuntime{Runtime: r.rt, startPod: newProductionPod}}
	r.sup.deps.Runtime, r.sup.deps.Specs = r.pod, pacedPodSpecs{}
	r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld, r.sup.deps.TaskSessionOwed = st.HasTaskClaim, st.TaskProcessHeld, st.TaskSessionOwed
	r.w.life = r.ctx
	r.sup.OnDurableState(r.w.claimDurableState)
	r.dispatch.change(func() {
		r.dispatch.own = r.own
		r.dispatch.team = func() (dispatch.WorkflowSnapshot, error) {
			shown := *r.own
			shown.Tasks, shown.Attempts = slices.Clone(shown.Tasks), slices.Clone(shown.Attempts)
			return shown, r.teamReads()
		}
	})
	go func() {
		for {
			select {
			case <-r.applied:
			case <-t.Context().Done():
				return
			}
		}
	}()
	return r
}

// has gives the team one more task of an issue, which Dispatch has ready for its agent.
func (r *oneSlotTeam) has(issue *dispatch.WorkflowSnapshot, key, attempt string) {
	r.t.Helper()
	take, err := r.st.ReserveTaskTake(r.ctx, issue.Issue, key, 5)
	if issue.Issue != custodyTestIssue {
		take, err = r.st.ReserveOutsideTaskTake(r.ctx, custodyTestIssue, r.run, issue.Issue, key, 7,
			`{"team_issue":"LEGION-209","capability":{"repository":"example/project","role":"implementer"}}`)
	}
	if err != nil {
		r.t.Fatal(err)
	}
	if err := r.st.RecordTaskTake(r.ctx, take, attempt); err != nil {
		r.t.Fatal(err)
	}
	task := dispatch.WorkflowTask{ID: strings.TrimPrefix(key, "default/"), Role: string(r.role), Agent: string(r.role), Repository: pacedLaunchRepo}
	r.dispatch.change(func() {
		issue.Attempts = append(issue.Attempts, dispatch.WorkflowAttempt{ID: attempt, Task: task.ID, TaskKey: key, TeamIssue: custodyTestIssue,
			TeamProject: "LEGION", TeamRun: take.TeamRun, Definition: task, Current: true})
		issue.Tasks = append(issue.Tasks, dispatch.WorkflowTaskSlot{ID: task.ID, Key: key, Role: task.Role, TeamRun: take.TeamRun, Attempt: attempt,
			LaunchReady: true, ReadinessRevision: pacedLaunchRevision})
	})
}

func (r *oneSlotTeam) read(issue string) error {
	r.t.Helper()
	settled := make(chan error, 1)
	if !r.w.taskIssues.offer(r.ctx, intake.IssueHint{Issue: issue, Reload: true}, func(err error) { settled <- err }) {
		r.t.Fatalf("the queue did not take the read of %s", issue)
	}
	return testwait.Receive(r.t, otherLaunchDelay, settled)
}

func (r *oneSlotTeam) pass(issue string) {
	r.t.Helper()
	if err := r.read(issue); err != nil {
		r.t.Fatalf("the pass over %s failed: %v", issue, err)
	}
}

func (r *oneSlotTeam) machine() *supervise.Machine {
	r.t.Helper()
	m, unpin, found, err := r.sup.MachineOf(r.ctx, r.worker)
	if err != nil || !found {
		r.t.Fatalf("load the worker: found %t, %v", found, err)
	}
	r.t.Cleanup(unpin)
	return m
}

func (r *oneSlotTeam) handle(events ...supervise.Event) {
	r.t.Helper()
	m := r.machine()
	for _, ev := range events {
		if err := m.Handle(r.ctx, ev); err != nil {
			r.t.Fatalf("handle %T: %v", ev, err)
		}
	}
	m.Wait()
}

func (r *oneSlotTeam) row(issue *dispatch.WorkflowSnapshot, key, attempt string) store.SavedTaskLaunch {
	r.t.Helper()
	launch, found, err := r.st.LatestTaskLaunch(r.t.Context(), issue.Issue, key, attempt)
	if err != nil {
		r.t.Fatal(err)
	}
	if !found {
		return store.SavedTaskLaunch{}
	}
	return launch
}

// begins registers the process that the slot has, and has it begin the turn of a task.
func (r *oneSlotTeam) begins(issue *dispatch.WorkflowSnapshot, key, attempt string) {
	r.t.Helper()
	generation := r.machine().Claim().Generation
	session := fmt.Sprintf("session-%d", generation)
	r.conn = fake.NewConn()
	r.conns.Register(r.worker, r.conn)
	r.handle(
		supervise.RequestRegister{Claim: r.worker, Generation: generation, Session: session,
			SessionFile: "/sessions/" + session + ".jsonl", PluginContract: api.DaemonAPIVersion()},
		supervise.RequestReady{Claim: r.worker, Generation: generation, Session: session})
	r.pass(issue.Issue)
	prompt := testwait.Until(r.t, "the text of the task", func() (fake.Prompt, bool) {
		prompts := r.conn.Prompts()
		if len(prompts) == 0 {
			return fake.Prompt{}, false
		}
		return prompts[len(prompts)-1], true
	})
	if launch := r.row(issue, key, attempt); launch.Session != session || launch.ProcessGeneration != generation {
		r.t.Fatalf("the launch = %+v, want it in %s of process %d", launch, session, generation)
	}
	r.handle(supervise.StreamTurnStart{Claim: r.worker, DeliveryID: prompt.DeliveryID})
}

func (r *oneSlotTeam) reports(issue *dispatch.WorkflowSnapshot, key, attempt string) {
	r.t.Helper()
	launch := r.row(issue, key, attempt)
	r.dispatch.change(func() {
		at := slices.IndexFunc(issue.Attempts, func(a dispatch.WorkflowAttempt) bool { return a.ID == attempt })
		issue.Attempts[at].Report = &report.Receipt{ID: "report-" + attempt, Issue: issue.Issue, Run: attempt, Launch: launch.Launch,
			Session: launch.Session, Status: report.Applied}
		for i := range issue.Tasks {
			if issue.Tasks[i].Attempt == attempt {
				issue.Tasks[i].LaunchReady = false
			}
		}
	})
}

// isOver starts a task of an issue in the slot, has its agent report it, and leaves the agent idle.
func (r *oneSlotTeam) isOver(issue *dispatch.WorkflowSnapshot, key, attempt string) {
	r.t.Helper()
	r.pass(issue.Issue)
	r.begins(issue, key, attempt)
	r.reports(issue, key, attempt)
	r.handle(supervise.StreamTurnEnd{Claim: r.worker})
	r.pass(issue.Issue)
	if c := r.machine().Claim(); c.State != supervise.StateIdle || c.Pending != nil {
		r.t.Fatalf("the agent of the finished task is %s and holds %+v, want it idle with nothing", c.State, c.Pending)
	}
}

func (r *oneSlotTeam) starts() int { return len(r.rt.CallsOf("Spawn")) + len(r.rt.CallsOf("Resume")) }

// endsTold counts the ends of a launch that the daemon has for Dispatch.
func (r *oneSlotTeam) endsTold(attempt string) int {
	r.t.Helper()
	var count int
	if err := r.st.Pool().QueryRow(r.t.Context(), `select count(*) from outbox where kind = $1 and payload->>'attempt' = $2
		and (payload#>>'{execution,ended_at}' is not null or payload#>>'{execution,scope_end}' is not null)`, taskExecutionKind, attempt).Scan(&count); err != nil {
		r.t.Fatal(err)
	}
	return count
}

// startedAfter checks that the slot ended the process of the first launch, and has a second process for the next one.
func (r *oneSlotTeam) startedAfter(ended, next store.SavedTaskLaunch) {
	r.t.Helper()
	if r.starts() != 2 || next.Launch != 1 || next.ProcessGeneration <= ended.ProcessGeneration || next.ProcessLocator == nil || next.EndedAt != nil {
		r.t.Fatalf("after %d starts the launch of the next task = %+v, want launch 1 in a second process", r.starts(), next)
	}
	if ended.EndedAt == nil || ended.ExecutionEndedAt == nil || r.endsTold(ended.Attempt) != 1 {
		r.t.Fatalf("the launch of the finished task = %+v with %d ends for Dispatch, want it ended and one end", ended, r.endsTold(ended.Attempt))
	}
	if c := r.machine().Claim(); c.Generation != next.ProcessGeneration || c.Session != "" {
		r.t.Fatalf("the slot runs process %d in session %q, want process %d in no session yet", c.Generation, c.Session, next.ProcessGeneration)
	}
}

// keptFor checks that the slot still has its first process, and that the next task says once what it waits for.
func (r *oneSlotTeam) keptFor(held store.SavedTaskLaunch, waiting string) {
	r.t.Helper()
	c := r.machine().Claim()
	if r.starts() != 1 || len(r.rt.CallsOf("Stop")) != 0 || c.Generation != held.ProcessGeneration || !c.ProcessEndedAt().IsZero() ||
		held.EndedAt != nil || r.endsTold(held.Attempt) != 0 {
		r.t.Fatalf("after %d starts and %d stops the slot has %+v for the launch %+v, want its first process",
			r.starts(), len(r.rt.CallsOf("Stop")), c, held)
	}
	lines := loggedLines(r.t, r.logs.String(), otherLaunchLine)
	if len(lines) != 1 || lines[0]["level"] != "INFO" || lines[0]["attempt"] != waiting || lines[0]["waits_for_issue"] != held.Issue ||
		lines[0]["waits_for_attempt"] != held.Attempt || lines[0]["waits_for_launch"] != float64(held.Launch) {
		r.t.Fatalf("the log says %v, want one INFO line in which attempt %s waits for launch %d of %s", lines, waiting, held.Launch, held.Attempt)
	}
}

func (r *oneSlotTeam) taken() store.SavedTaskLaunch {
	return r.row(r.source, r.task, custodyTestAttempt)
}

func (r *oneSlotTeam) ownLaunch() store.SavedTaskLaunch {
	return r.row(r.own, ownTaskKey, ownTaskAttempt)
}

func (r *oneSlotTeam) takenStarts() store.SavedTaskLaunch {
	r.t.Helper()
	return testwait.Until(r.t, "the start of the taken task", func() (store.SavedTaskLaunch, bool) {
		launch := r.taken()
		return launch, launch.ProcessLocator != nil
	})
}

func TestATakenTaskStartsInTheSlotOfAnIdleAgentWhoseOwnTaskIsOver(t *testing.T) {
	t.Parallel()
	for name, key := range map[string]string{"an implementer's task": takenTaskKey, "a planner's task": "@plan"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newOneSlotTeam(t, key)
			r.has(r.own, ownTaskKey, ownTaskAttempt)
			r.isOver(r.own, ownTaskKey, ownTaskAttempt)
			r.pass(r.source.Issue)
			r.startedAfter(r.ownLaunch(), r.taken())
			r.begins(r.source, key, custodyTestAttempt)
			r.pass(r.own.Issue)
			r.pass(r.source.Issue)
			if own := r.ownLaunch(); r.starts() != 2 || own.Launch != 1 || r.endsTold(ownTaskAttempt) != 1 {
				t.Fatalf("with the taken task at work, %d processes started, the own launch = %+v and Dispatch gets %d ends of it, want 2 and one end of launch 1",
					r.starts(), own, r.endsTold(ownTaskAttempt))
			}
		})
	}
}

func TestATaskOfTheTeamStartsInTheSlotOfAnIdleAgentWhoseTakenTaskIsOver(t *testing.T) {
	t.Parallel()
	r := newOneSlotTeam(t, takenTaskKey)
	r.isOver(r.source, takenTaskKey, custodyTestAttempt)
	r.has(r.own, ownTaskKey, ownTaskAttempt)
	r.pass(r.own.Issue)
	r.startedAfter(r.taken(), r.ownLaunch())
	if taken := r.taken(); taken.ScopeEnd == nil {
		t.Fatalf("the launch of the taken task = %+v, want the end of its scope", taken)
	}
}

func TestASecondTakenTaskStartsInTheSlotOfAnIdleAgentWhoseFirstOneIsOver(t *testing.T) {
	t.Parallel()
	r := newOneSlotTeam(t, takenTaskKey)
	r.isOver(r.source, takenTaskKey, custodyTestAttempt)
	r.has(r.source, nextTaskKey, nextTaskAttempt)
	r.pass(r.source.Issue)
	r.startedAfter(r.taken(), r.row(r.source, nextTaskKey, nextTaskAttempt))
	if taken := r.taken(); taken.ScopeEnd == nil {
		t.Fatalf("the launch of the first taken task = %+v, want the end of its scope", taken)
	}
}

func TestATakenTaskWaitsForTheAgentThatStillHasItsOwnTask(t *testing.T) {
	t.Parallel()
	r := newOneSlotTeam(t, takenTaskKey)
	r.has(r.own, ownTaskKey, ownTaskAttempt)
	r.pass(r.own.Issue)
	r.begins(r.own, ownTaskKey, ownTaskAttempt)
	r.pass(r.source.Issue)
	r.keptFor(r.ownLaunch(), custodyTestAttempt)
	r.reports(r.own, ownTaskKey, ownTaskAttempt)
	r.pass(r.source.Issue)
	r.keptFor(r.ownLaunch(), custodyTestAttempt)
	r.handle(supervise.StreamTurnEnd{Claim: r.worker})
	r.takenStarts()
	r.startedAfter(r.ownLaunch(), r.taken())
}

func TestATakenTaskWaitsForTheReportOfAnIdleAgent(t *testing.T) {
	t.Parallel()
	for name, end := range map[string]func(*oneSlotTeam){
		"reported": func(r *oneSlotTeam) { r.reports(r.own, ownTaskKey, ownTaskAttempt) },
		"cancelled": func(r *oneSlotTeam) {
			r.dispatch.change(func() { r.own.Tasks[0].Cancelled = true })
		},
		"released": func(r *oneSlotTeam) {
			r.dispatch.change(func() { r.own.Attempts[len(r.own.Attempts)-1].Current = false })
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newOneSlotTeam(t, takenTaskKey)
			r.has(r.own, ownTaskKey, ownTaskAttempt)
			r.pass(r.own.Issue)
			r.begins(r.own, ownTaskKey, ownTaskAttempt)
			r.handle(supervise.StreamTurnEnd{Claim: r.worker})
			r.pass(r.source.Issue)
			r.pass(r.source.Issue)
			r.keptFor(r.ownLaunch(), custodyTestAttempt)
			if !r.w.taskIssues.owesRetry() {
				t.Fatal("the waiting task owes no later read")
			}
			end(r)
			r.pass(r.source.Issue)
			r.startedAfter(r.ownLaunch(), r.taken())
		})
	}
}

func TestATakenTaskWaitsForATaskOfTheTeamThatIsReadyForTheIdleAgent(t *testing.T) {
	t.Parallel()
	r := newOneSlotTeam(t, takenTaskKey)
	r.has(r.own, ownTaskKey, ownTaskAttempt)
	r.isOver(r.own, ownTaskKey, ownTaskAttempt)
	r.has(r.own, nextTaskKey, nextTaskAttempt)
	r.pass(r.source.Issue)
	if taken := r.taken(); r.starts() != 1 || len(r.rt.CallsOf("Stop")) != 0 || taken.ProcessGeneration != 0 {
		t.Fatalf("after %d starts and %d stops the taken launch = %+v, want the agent kept for the task of its team", r.starts(), len(r.rt.CallsOf("Stop")), taken)
	}
}

func TestATakenTaskWaitsForTheMessageThatAnIdleAgentHolds(t *testing.T) {
	t.Parallel()
	r := newOneSlotTeam(t, takenTaskKey)
	r.has(r.own, ownTaskKey, ownTaskAttempt)
	r.isOver(r.own, ownTaskKey, ownTaskAttempt)
	r.handle(supervise.RequestDeliver{Claim: r.worker, ID: "message-to-the-agent", Task: "Read this.", Reason: "a person wrote it"})
	held := r.machine().Claim()
	if held.Pending == nil {
		t.Fatalf("the agent is %s and holds no message", held.State)
	}
	r.pass(r.source.Issue)
	if c, taken := r.machine().Claim(), r.taken(); r.starts() != 1 || len(r.rt.CallsOf("Stop")) != 0 || c.Pending == nil || taken.ProcessGeneration != 0 {
		t.Fatalf("after %d starts and %d stops the agent holds %+v and the taken launch = %+v, want the agent and its message kept",
			r.starts(), len(r.rt.CallsOf("Stop")), c.Pending, taken)
	}
	r.handle(supervise.StreamTurnStart{Claim: r.worker, DeliveryID: held.Pending.ID}, supervise.StreamTurnEnd{Claim: r.worker})
	r.takenStarts()
	r.startedAfter(r.ownLaunch(), r.taken())
}

func TestATakenTaskWaitsWhereItsTeamsIssueCannotBeRead(t *testing.T) {
	t.Parallel()
	r := newOneSlotTeam(t, takenTaskKey)
	r.has(r.own, ownTaskKey, ownTaskAttempt)
	r.isOver(r.own, ownTaskKey, ownTaskAttempt)
	outage, reads := errors.New("the record of the team cannot be read"), 0
	r.dispatch.change(func() {
		r.teamReads = func() error {
			if reads++; reads > 1 {
				return outage
			}
			return nil
		}
	})
	if err := r.read(r.source.Issue); !errors.Is(err, outage) || !r.w.taskIssues.owesRetry() {
		t.Fatalf("the pass = %v and owes a later read: %t, want %v and a later read", err, r.w.taskIssues.owesRetry(), outage)
	}
	if r.starts() != 1 || len(r.rt.CallsOf("Stop")) != 0 || reads < 2 {
		t.Fatalf("after %d starts, %d stops and %d reads of the team, want the agent kept after a second read", r.starts(), len(r.rt.CallsOf("Stop")), reads)
	}
	r.dispatch.change(func() { r.teamReads = func() error { return nil } })
	r.pass(r.source.Issue)
	r.startedAfter(r.ownLaunch(), r.taken())
}

func TestARestartAfterTheEndOfAnIdleAgentStartsTheTakenTaskOnce(t *testing.T) {
	t.Parallel()
	for name, end := range map[string]func(*oneSlotTeam){
		"before the end of its launch is saved": func(r *oneSlotTeam) {
			m := r.machine()
			if err := m.EndIncompatibleTaskSession(r.ctx, m.Claim(), supervise.EndsWithIssue, r.role, "its task is over"); err != nil {
				r.t.Fatal(err)
			}
		},
		"after the end of its launch is saved": func(r *oneSlotTeam) {
			r.pod.withdrawn = true
			r.pass(r.source.Issue)
			r.pod.withdrawn = false
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newOneSlotTeam(t, takenTaskKey)
			r.has(r.own, ownTaskKey, ownTaskAttempt)
			r.isOver(r.own, ownTaskKey, ownTaskAttempt)
			end(r)
			stored, found, err := r.st.ReadClaim(t.Context(), r.worker)
			if err != nil || !found || stored.ProcessEndedAt().IsZero() || r.starts() != 1 {
				t.Fatalf("before the restart the worker = %+v after %d starts (%v), want its process ended and no other", stored, r.starts(), err)
			}
			r.restartFrom(stored)
			r.sup.OnDurableState(r.w.claimDurableState)
			r.pass(r.own.Issue)
			r.pass(r.source.Issue)
			r.pass(r.source.Issue)
			r.startedAfter(r.ownLaunch(), r.taken())
		})
	}
}
