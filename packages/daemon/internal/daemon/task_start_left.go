package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/taskgraph"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// load takes the worker, if the daemon knows it, and reads what earlier launches left.
func (s *taskStart) load(ctx context.Context) error {
	m, unpin, exists, err := s.w.outbox.supervisor.MachineOf(ctx, s.worker)
	if err != nil {
		return err
	}
	s.m, s.unpin, s.facts.Left.Exists = m, unpin, exists
	s.readLeft()
	return nil
}

// release lets the worker go at the end of the pass. A retro that waits for a pod round keeps it, because
// only its machine holds that wait.
func (s *taskStart) release(err error) {
	if s.moved != nil {
		s.moved()
	}
	switch {
	case s.unpin == nil:
	case s.kind != supervise.EndsWithIssue && errors.Is(err, runtime.ErrAwaitingPodRound):
		s.w.keepWaitingRetro(waitingRetro{issue: s.snapshot.Issue, attempt: s.attempt.ID, worker: s.worker}, s.unpin)
	default:
		s.unpin()
	}
}

// readLeft takes what the claim and the launch say now of earlier launches, stops and moves.
func (s *taskStart) readLeft() {
	l := &s.facts.Left
	if l.Exists {
		s.c = s.m.View().Claim
	}
	c, launch, over := s.c, s.launch, s.c
	running := c.Locator != nil && c.ProcessEndedAt().IsZero()
	if launch.ProcessGeneration == c.Generation && running {
		// The claim runs the start, so an earlier look that had no answer says nothing more.
		s.w.unprovedEnds.Delete(launch.TaskLaunch)
	}
	s.facts.Outside, s.facts.RunsByCommand = s.outside, s.w.agentRunOrdered(c.Token, c.Generation)
	s.facts.Worker.State, s.facts.Worker.Process = startWorkerState(c.State), startProcess(c)
	s.facts.Launch.Ended = launch.EndedAt != nil
	open := s.found && launch.EndedAt == nil
	l.Found, l.Imported = s.found, s.queued.ID != ""
	l.Slot = s.podPlacement != nil
	l.SlotBusy = l.Slot && (running || c.State == supervise.StateLaunching || c.UnfinishedLaunch() || c.Pending != nil)
	l.StopHolds = c.StopHolds()
	l.Over = supervise.ClaimOver(&over) && (s.kind != supervise.RetroAfterClose || c.Role != claim.RoleRetro)
	l.SessionPassed = open && claimPassedLaunchSession(c, launch)
	l.StartUnfinished = c.UnfinishedLaunch() || s.found && !l.StopHolds && taskProcessSearchOwed(c, []store.SavedTaskLaunch{launch})
	l.OwnProcess = launch.ProcessGeneration == c.Generation
	l.EndUnrecorded = open && l.OwnProcess && !c.ProcessEndedAt().IsZero()
	l.ProcessLeft = open && claimLeftLaunchProcess(c, launch)
	l.Failed = c.State == supervise.StateFailed
	l.SessionLost = open && taskSessionLost(c, s.abandoned())
	p := c.Pending
	l.MessageUnbound = p != nil && p.TaskLaunch == nil
	switch {
	case p == nil || p.TaskLaunch == nil || open && *p.TaskLaunch == launch.TaskLaunch:
		l.Message = taskgraph.LeftMessageNone
	case l.Message == taskgraph.LeftMessageNone:
		l.Message = taskgraph.LeftMessageUnread
	}
	l.Merges = s.role == claim.RoleMerger && !s.outside
	if launches := s.attempt.Launches; l.Merges && len(launches) != 0 {
		l.ImportOpen = !launches[len(launches)-1].Retired
	}
}

// abandoned is the launch with the session that Dispatch bound to it, where the worker gave up that session
// before the daemon recorded it.
func (s *taskStart) abandoned() store.SavedTaskLaunch {
	c, launch := s.c, s.launch
	if s.outside || launch.TeamRun != s.attempt.TeamRun || launch.Session != "" || launch.ProcessGeneration != 0 || launch.ProcessLocator != nil ||
		c.Abandoned.Session == "" || c.State != supervise.StateQueued || c.Locator != nil && c.ProcessEndedAt().IsZero() {
		return launch
	}
	for _, prior := range s.attempt.Launches {
		if prior.Session == c.Abandoned.Session && dispatchOpenTaskBinding(prior, launch) {
			launch.Session = prior.Session
			break
		}
	}
	return launch
}

// settleLeft carries out one step for what earlier launches left, and reads the facts again.
func (s *taskStart) settleLeft(ctx context.Context, step taskgraph.StartStep) (over bool, err error) {
	w, l := s.w, &s.facts.Left
	switch step.Do {
	case taskgraph.EndFormerAgents:
		return s.endFormerAgents(ctx)
	case taskgraph.ReadSlotTasks:
		exact, err := w.bootStore.HasTaskClaim(ctx, s.worker)
		l.SlotHoldsTasks = startAnswer(exact)
		return false, err
	case taskgraph.LiftStop:
		err = s.liftStop(ctx)
	case taskgraph.ReserveSlot:
		s.launch, err = w.bootStore.ReserveTaskLaunch(ctx, claim.TaskLaunch{
			Issue: s.snapshot.Issue, Task: s.slot.Key, Attempt: s.attempt.ID, Launch: 1,
		}, s.attempt.TeamRun, s.worker)
		s.found = err == nil
	case taskgraph.FollowSession:
		l.SessionFollowed = true
		s.launch, err = w.bootStore.FollowTaskSession(ctx, s.launch)
	case taskgraph.RecoverStart:
		l.StartRecovered = true
		err = s.recoverStart(ctx)
	case taskgraph.RecordEnd:
		err = s.recordEnd(ctx)
	case taskgraph.ReadLeftProcess:
		l.ProcessLeftRead = true
		err = s.readLeftProcess(ctx)
	case taskgraph.RequeueFailed:
		l.Requeued = taskgraph.No
		_, err = s.m.ResumeImportedFailedTaskClaim(ctx, s.c.Generation, func(ctx context.Context) (bool, error) {
			return w.bootStore.ImportedLaunchOfAFailedClaim(ctx, s.launch)
		})
	case taskgraph.TellFailure:
		return true, w.noticeTaskLaunchFailure(ctx, s.c, s.launch)
	case taskgraph.SettleRetired:
		l.RetiredSettled = true
		err = w.settleRetiredOutsideTaskProcess(ctx, s.m, s.c, s.snapshot, s.slot.Key)
	case taskgraph.EndLostSession:
		lost := s.abandoned()
		if err = w.bootStore.EndLostTaskSession(ctx, lost, s.c.Abandoned.At); err == nil {
			at := s.c.Abandoned.At
			s.launch.Session, s.launch.EndedAt = lost.Session, &at
		}
	case taskgraph.DropPassedMessage:
		var passed bool
		if passed, err = w.passedImportedTaskDelivery(ctx, s.launch, s.c.Pending.ID); passed && err == nil {
			err = s.m.DropImportedTaskDelivery(ctx, s.c.Pending.ID)
		}
		l.MessagePassed = startAnswer(passed)
	case taskgraph.ReadMessageLaunch:
		return false, s.readMessageLaunch(ctx)
	case taskgraph.DropLeftMessage:
		err = s.dropLeftMessage(ctx)
	case taskgraph.FollowTree:
		err = s.followTree(ctx)
	case taskgraph.EndOtherLaunches:
		// A merger can have entered a turn during that read, and then no gate is asked for one that is typed its tasks.
		err = s.endOtherLaunches(ctx)
	case taskgraph.ReadMergeGate:
		return false, s.readMergeGate(ctx)
	case taskgraph.TellLaunchEnd:
		return s.tellLaunchEnd(ctx)
	case taskgraph.ReserveLaunch:
		err = s.reserve(ctx)
		l.Reserved = true
	case taskgraph.AdmitWorker:
		return false, s.admit(ctx)
	case taskgraph.HoldWorker:
		return false, s.hold(ctx)
	default:
		return true, fmt.Errorf("the start of task %s has no step %d", s.slot.Key, step.Do)
	}
	if err != nil {
		return true, err
	}
	s.readLeft()
	return false, nil
}

func startAnswer(yes bool) taskgraph.Answer {
	if yes {
		return taskgraph.Yes
	}
	return taskgraph.No
}

func (s *taskStart) endFormerAgents(ctx context.Context) (over bool, err error) {
	free, err := s.w.endFormerTaskAgents(ctx, s.snapshot, s.slot.Key, s.worker)
	if errors.Is(err, wait.ErrWaiting) && s.w.taskIssues != nil {
		// As an error it would bring each notification of the issue back every second.
		s.w.log.Warn("a task waits for its former agent", "error", err)
		s.w.taskIssues.readSoon(s.hint())
		return true, nil
	}
	if err != nil {
		return true, err
	}
	if s.facts.Left.FormerAgents = startAnswer(free); !free {
		return false, nil
	}
	return false, s.load(ctx)
}

func (s *taskStart) liftStop(ctx context.Context) error {
	position, err := s.w.bootStore.TaskTakePosition(ctx, s.snapshot.Issue, s.slot.Key, s.attempt.TeamRun, s.attempt.ID)
	if err != nil {
		return err
	}
	if err := s.m.LiftStopBefore(ctx, position); errors.Is(err, supervise.ErrStopHolds) {
		s.facts.Left.StopNewer = true
	} else if err != nil {
		return err
	}
	return nil
}

func (s *taskStart) recoverStart(ctx context.Context) error {
	w := s.w
	recovery := supervision{supervisor: w.outbox.supervisor, runtime: w.outbox.supervisor.deps.Runtime}
	if _, err := recovery.recoverUnfinishedTaskProcess(ctx, s.m, true); err != nil {
		if held := (unprovedEnd{}); errors.As(err, &held) {
			return errors.Join(err, w.noticeUnprovedTaskEnd(ctx, held.launch, err))
		}
		return err
	}
	w.unprovedEnds.Delete(s.launch.TaskLaunch)
	if !s.found {
		return nil
	}
	launch, err := w.bootStore.ReadTaskLaunch(ctx, s.launch.TaskLaunch, s.launch.TeamRun)
	if err == nil {
		s.launch = launch
	}
	return err
}

// recordEnd gives the launch the end that the claim has for its process.
func (s *taskStart) recordEnd(ctx context.Context) error {
	w, c := s.w, s.c
	outside := isOutsideTaskLaunch(s.launch)
	if outside {
		if err := w.endOutsideTaskScope(ctx, s.launch, nil); err != nil {
			return err
		}
	}
	if c.EndedWork.Generation == c.Generation && c.EndedWork.Death == runtime.DeathMissingCheckout && s.launch.Session == "" {
		if err := w.bootStore.RecordTaskCheckoutMismatch(ctx, s.launch, c.Generation); err != nil {
			return err
		}
		s.launch.ProcessGeneration = 0
	} else if !outside {
		if err := w.bootStore.RecordTaskProcessExit(ctx, s.launch); err != nil {
			return err
		}
	}
	s.launch.EndedAt = &c.ProcessEnded.At
	s.wakeSlot()
	return nil
}

func (s *taskStart) wakeSlot() {
	if s.w.life != nil {
		go s.w.wakeTaskClaimSlot(s.w.life, s.c)
	}
}

func (s *taskStart) readLeftProcess(ctx context.Context) error {
	w, c, launch := s.w, s.c, s.launch
	observed, err := w.outbox.supervisor.deps.Runtime.Probe(ctx, *launch.ProcessLocator)
	if err != nil {
		return err
	}
	if observed.Kind != runtime.Gone && observed.Kind != runtime.NotRecordedProcess {
		if !s.outside || supervise.IsGone(c.State) || supervise.ClaimOver(&c) || c.StopHolds() {
			return nil
		}
		// The task waits for the end of this start, and nothing asks for that end.
		return w.noticeUnprovedTaskEnd(ctx, launch, fmt.Errorf("its process is %s: %s", observed.Kind, observed.Detail))
	}
	if err := w.recordObservedTaskLaunchExit(ctx, launch, observed); err != nil {
		return err
	}
	s.launch.EndedAt = &observed.At
	s.wakeSlot()
	if observed.Cause.Kind == runtime.DeathMissingCheckout && launch.Session == "" {
		s.launch.ProcessGeneration = 0
	}
	return nil
}

// readMessageLaunch looks for the end of the launch that the held message belongs to.
func (s *taskStart) readMessageLaunch(ctx context.Context) error {
	c, p, snapshot := s.c, s.c.Pending, s.snapshot
	left := &s.facts.Left.Message
	*left = taskgraph.LeftMessageOpen
	if p.TaskLaunch.Issue != snapshot.Issue {
		return nil
	}
	if s.outside {
		if p.TaskLaunchProof.TeamRun == "" || p.TaskLaunchProof.BindingID == "" {
			return nil
		}
		prior, err := s.w.bootStore.ReadTaskLaunch(ctx, *p.TaskLaunch, p.TaskLaunchProof.TeamRun)
		if errors.Is(err, store.ErrTaskCustodyChanged) {
			return nil
		}
		if err == nil && prior.Claim == c.Token && prior.TaskLaunchProof == p.TaskLaunchProof &&
			(prior.EndedAt != nil || outsideScopeEndedInSnapshot(snapshot, prior)) {
			*left = taskgraph.LeftMessageEnded
		}
		return err
	}
	previous, recorded := taskAttemptOf(snapshot, p.TaskLaunch.Attempt)
	ended := s.found && *p.TaskLaunch == s.launch.TaskLaunch && s.launch.EndedAt != nil
	if !ended && recorded && !previous.Current && c.RunsNothing() && p.TaskLaunch.Task == s.slot.Key &&
		p.TaskLaunchProof.TeamRun != "" && p.TaskLaunchProof.TeamRun == previous.TeamRun {
		prior, err := s.w.bootStore.ReadTaskLaunch(ctx, *p.TaskLaunch, p.TaskLaunchProof.TeamRun)
		if err != nil && !errors.Is(err, store.ErrTaskCustodyChanged) {
			return err
		}
		ended = err == nil && prior.Claim == s.worker && prior.TaskLaunchProof == p.TaskLaunchProof && prior.EndedAt != nil
	}
	switch {
	case ended:
		*left = taskgraph.LeftMessageEnded
	case recorded && previous.Report != nil && previous.Report.ForLaunch(snapshot.Issue, p.TaskLaunch.Attempt, p.TaskLaunch.Launch, c.Session):
		*left = taskgraph.LeftMessageReported
	}
	return nil
}

func (s *taskStart) dropLeftMessage(ctx context.Context) error {
	p := s.c.Pending
	var err error
	switch {
	case s.outside:
		err = s.m.DropBoundTaskDelivery(ctx, *p.TaskLaunch, p.TaskLaunchProof)
	case s.facts.Left.Message == taskgraph.LeftMessageEnded:
		err = s.m.DropTaskDelivery(ctx, *p.TaskLaunch)
	default:
		// The drop for a reported task waits for the result of its turn, as settleTaskDelivery's does.
		err = s.m.DropSettledTaskDelivery(ctx, *p.TaskLaunch)
	}
	s.facts.Left.Message = taskgraph.LeftMessageNone
	if held := s.m.View().Claim.Pending; held != nil && held.TaskLaunch != nil && *held.TaskLaunch == *p.TaskLaunch {
		s.facts.Left.Message = taskgraph.LeftMessageStays
	}
	return err
}

func (s *taskStart) followTree(ctx context.Context) error {
	follows, err := s.w.followIssueTree(ctx, s.m, s.snapshot, s.issue, s.tree)
	s.facts.Left.FollowsTree = startAnswer(follows)
	if follows {
		s.tree = s.m.View().Claim.Tree
	}
	return err
}

// endOtherLaunches ends the launches of other tasks that are over, where the worker no longer runs their process, and says
// if the rest let it take the task.
func (s *taskStart) endOtherLaunches(ctx context.Context) (err error) {
	l := &s.facts.Left
	l.OthersEnded, l.OthersOver, s.over = taskgraph.No, false, nil
	if s.held, err = s.w.bootStore.TaskClaimLaunches(ctx, s.worker); err != nil {
		return err
	}
	for _, other := range s.held {
		switch {
		case s.found && other.TaskLaunch == s.launch.TaskLaunch:
		case isOutsideTaskLaunch(other):
			if outsideTaskNeverStarted(other) || other.ScopeEnd != nil || outsideScopeEndedInSnapshot(s.snapshot, other) {
				continue
			}
			if over, err := s.endOver(ctx, other); !over || err != nil {
				return err
			}
		case s.outside:
			if other.ProcessGeneration == 0 || other.EndedAt != nil {
				continue
			}
			if over, err := s.endOver(ctx, other); !over || err != nil {
				return err
			}
		default:
			if a, recorded := taskAttemptOf(s.snapshot, other.Attempt); recorded && a.Current && !taskReportReceipted(a, other) {
				s.waitsFor = other.TaskLaunch
				return nil
			}
		}
	}
	if l.OthersOver = len(s.over) != 0; l.OthersOver {
		s.waitsFor = s.over[0].TaskLaunch
		return nil
	}
	l.OthersEnded = taskgraph.Yes
	s.w.formerWaits.Delete(s.otherLaunchWait())
	return nil
}

func (s *taskStart) endOver(ctx context.Context, other store.SavedTaskLaunch) (over bool, err error) {
	s.waitsFor = other.TaskLaunch
	if other.EndedAt == nil {
		if over, err := s.otherTaskOver(ctx, other); !over || err != nil {
			return false, err
		}
		if other.ProcessGeneration == s.c.Generation && !s.c.RunsNothing() {
			s.over = append(s.over, other)
			return true, nil
		}
	}
	return true, s.w.endReleasedTaskLaunch(ctx, other)
}

func (s *taskStart) otherTaskOver(ctx context.Context, other store.SavedTaskLaunch) (bool, error) {
	snapshot, err := readOutsideTaskSnapshot(ctx, s.client.WorkflowSnapshot, other.Issue)
	if err != nil {
		return false, fmt.Errorf("read if task %s of %s is over: %w", other.Task, other.Issue, err)
	}
	a, recorded := taskAttemptOf(snapshot, other.Attempt)
	closed := slices.ContainsFunc(taskSlots(snapshot), func(slot dispatch.WorkflowTaskSlot) bool {
		return slot.Attempt == other.Attempt && (slot.Cancelled || slot.ClosedAt != nil)
	})
	if !recorded || a.Current && !closed && !taskReportReceipted(a, other) {
		return false, nil
	}
	if isOutsideTaskLaunch(other) {
		return true, nil
	}
	name, _ := s.worker.Slot()
	for _, slot := range taskSlots(snapshot) {
		next, held := taskAttemptOf(snapshot, slot.Attempt)
		if held && launchReady(slot, next, other.TeamRun) && taskSlotName(taskAgentKey(snapshot, next)) == string(name) {
			s.waitsFor = claim.TaskLaunch{Issue: snapshot.Issue, Task: slot.Key, Attempt: next.ID, Launch: uint64(len(next.Launches) + 1)}
			return false, nil
		}
	}
	return true, nil
}

func (s *taskStart) endOverWithProcess(ctx context.Context) error {
	for _, other := range s.over {
		if err := s.w.endReleasedTaskLaunch(ctx, other); err != nil {
			return err
		}
	}
	s.w.formerWaits.Delete(s.otherLaunchWait())
	return nil
}

type otherLaunchWait struct{ issue, task, attempt string }

func (s *taskStart) otherLaunchWait() otherLaunchWait {
	return otherLaunchWait{s.snapshot.Issue, s.slot.Key, s.attempt.ID}
}

func (s *taskStart) tellOtherLaunchWait() {
	other := s.waitsFor
	if other == (claim.TaskLaunch{}) {
		return
	}
	if told, _ := s.w.formerWaits.Swap(s.otherLaunchWait(), other); told != other {
		s.w.log.Info("a task waits for another launch of its agent", "issue", s.snapshot.Issue, "task", s.slot.Key, "attempt", s.attempt.ID,
			"worker", s.worker, "worker_state", s.c.State, "waits_for_issue", other.Issue, "waits_for_task", other.Task,
			"waits_for_attempt", other.Attempt, "waits_for_launch", other.Launch)
	}
}

func (s *taskStart) readMergeGate(ctx context.Context) error {
	s.facts.Left.MayMerge = taskgraph.No
	if !s.found {
		if failed, err := s.w.importedMergerFailed(ctx, s.snapshot.Issue, s.attempt.ID); err != nil || failed {
			return err
		}
	}
	if err := s.w.taskMergerGate(ctx, s.snapshot.Issue); err != nil {
		return err
	}
	s.facts.Left.MayMerge = taskgraph.Yes
	return nil
}

// tellLaunchEnd ends the launch in Dispatch. The pass is over when Dispatch answers that the launch has a
// report, because that ends the task.
func (s *taskStart) tellLaunchEnd(ctx context.Context) (over bool, err error) {
	w, launch := s.w, s.launch
	if isOutsideTaskLaunch(launch) && launch.ScopeEnd == nil {
		if err := w.endReleasedTaskLaunch(ctx, launch); err != nil {
			return true, err
		}
		proved, err := w.bootStore.ReadTaskLaunch(ctx, launch.TaskLaunch, launch.TeamRun)
		if err != nil {
			return true, err
		}
		if proved.ScopeEnd == nil {
			return true, fmt.Errorf("outside launch %s/%d still has no scope end", launch.Attempt, launch.Launch)
		}
	}
	if s.byCommand = w.agentProgramOf != nil && w.agentProgramOf(s.role) != ""; !claim.IsBuiltin(s.role) {
		if s.byCommand, err = w.ranByCommand(ctx, launch); err != nil {
			return true, err
		}
	}
	if why := w.awaitsReport(launch, s.byCommand); why != "" {
		w.log.Info("an ended task launch stays open in Dispatch", "issue", launch.Issue, "task", launch.Task,
			"attempt", launch.Attempt, "launch", launch.Launch, "reason", why)
		s.facts.Left.ReportsOwed = true
		return false, nil
	}
	retirement, err := w.endTaskLaunch(ctx, launch)
	if err != nil {
		return true, w.launchRefused(ctx, s.client, s.issue, s.snapshot.Revision, s.slot, launch, err)
	}
	w.formerWaits.Delete(reportWait{launch.TaskLaunch})
	if retirement.Receipt != nil {
		w.readTaskIssueAgain(s.snapshot.Issue)
		return true, nil
	}
	s.facts.Left.EndTold, s.endedLaunch = true, launch.Launch
	return false, nil
}

// reserve saves the next launch of the attempt. A living process whose session was lost serves it from the
// start.
func (s *taskStart) reserve(ctx context.Context) (err error) {
	w, number := s.w, uint64(1)
	if s.found {
		number = s.launch.Launch + 1
	} else if launches := s.attempt.Launches; s.facts.Left.Merges && len(launches) != 0 {
		number = launches[len(launches)-1].Number + 1
	}
	// Before the reservation: once launch 1 is saved, a later pass reads the attempt as launched and only
	// repeats the old failure.
	if s.facts.Left.Exists && s.newAttempt {
		position, err := w.bootStore.TaskTakePosition(ctx, s.snapshot.Issue, s.slot.Key, s.attempt.TeamRun, s.attempt.ID)
		if err != nil {
			return err
		}
		if err := s.m.TakeNewTaskAttempt(ctx, position); err != nil {
			return err
		}
	}
	next := claim.TaskLaunch{Issue: s.snapshot.Issue, Task: s.slot.Key, Attempt: s.attempt.ID, Launch: number}
	if s.facts.Left.Exists {
		// The process can have ended while Dispatch took the end of the launch before.
		s.c = s.m.View().Claim
	}
	var launch store.SavedTaskLaunch
	if c := s.c; s.found && s.facts.Left.Exists && taskSessionLost(c, s.launch) && c.Locator != nil && c.ProcessEndedAt().IsZero() {
		if launch, err = w.bootStore.ReserveRunningTaskLaunch(ctx, next, s.attempt.TeamRun, s.worker, c.Generation); err == nil {
			s.held = append(s.held, launch)
		}
	} else {
		launch, err = w.bootStore.ReserveTaskLaunch(ctx, next, s.attempt.TeamRun, s.worker)
	}
	if err != nil {
		return err
	}
	s.launch, s.found = launch, true
	return nil
}

func (s *taskStart) admit(ctx context.Context) error {
	w := s.w
	if !s.outside {
		recorded, err := store.ReadIssueTree(ctx, w.bootStore.Pool(), w.dispatchProject, s.issue)
		if err != nil {
			return err
		}
		s.tree = cmp.Or(recorded, s.tree)
	}
	if err := w.bootStore.AdmitTaskClaim(ctx, supervise.Claim{Token: s.worker, Project: w.projectID, Issue: s.issue, Tree: s.tree,
		Role: s.role, State: supervise.StateQueued}); err != nil {
		return err
	}
	m, unpin, exists, err := w.outbox.supervisor.MachineOf(ctx, s.worker)
	if err != nil || !exists {
		return errors.Join(err, errors.New("the admitted task claim could not be loaded"))
	}
	s.m, s.unpin = m, unpin
	// The worker is new, so it has nothing left: only the hold is still to come.
	s.c, s.facts.Left.Exists, s.facts.Left.FollowsTree = m.View().Claim, true, taskgraph.Yes
	return nil
}

// hold keeps the worker in its tree for the rest of the pass and reads the facts of the start itself.
func (s *taskStart) hold(ctx context.Context) error {
	w, m := s.w, s.m
	if !s.outside {
		if err := s.followTree(ctx); err != nil || s.facts.Left.FollowsTree != taskgraph.Yes {
			return err
		}
	} else if c := m.View().Claim; c.Tree != s.tree && c.RunsNothing() {
		if err := m.Retree(ctx, s.tree); err != nil {
			return err
		}
	}
	if err := w.takeTaskReadmission(ctx, m, s.issue); err != nil {
		return err
	}
	moved, unmoved := w.outbox.launchSettle.confirm(s.worker)
	if !unmoved {
		s.facts.Left.Moves = true
		return nil
	}
	s.moved, s.facts.Left.Settled = moved, true
	return s.read(ctx)
}
