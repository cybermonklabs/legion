package workflow

import (
	"cmp"
	"fmt"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/childwait"
)

// The events of a ready task's first start. EventReady asks the core to select the tasks a trigger
// the core does not step itself made ready: the gate's opening, a version of the plan, the engine's
// own move of a task past its last step, and a restart that left a stopped task waiting for its
// needs. EventReadyFirstStart is the first start of one selected task after its branch is given:
// the core decides there whether open children hold that start.
const (
	EventReady           EventKind = "ready"
	EventReadyFirstStart EventKind = "ready_first_start"
)

// EffectStartReady carries one operation of a ready task's first start (ReadyOp), in the order the
// core selected them. It opens no obligation and the runner keeps no send of it: the start it leads
// to is the engine's, handed to the core as every start the core did not owe is.
const EffectStartReady EffectKind = "start_ready"

// ReadySource is the trigger that made tasks ready.
type ReadySource string

const (
	// ReadyGate is the gate's opening, the move out of admitted. Open children hold no start there.
	ReadyGate ReadySource = "gate"
	// ReadyVersion is a version of the plan taken once the work started, after its stopped tasks.
	ReadyVersion ReadySource = "version"
	// ReadyPass is the engine's own move of a task past its last step (its transition), or its own
	// take of a merge that is not the issue's last (enterVerifying): the core's take_merge selects in
	// its own step (selectAfter).
	ReadyPass ReadySource = "pass"
	// ReadyCompletion is a move of the core's own past a task's last step, or a task's work that
	// reached main, in the step that made it (selectAfter).
	ReadyCompletion ReadySource = "completion"
	// ReadyRestart is an explicit restart that left a stopped task waiting at no act for its needs.
	ReadyRestart ReadySource = "restart"
)

// ReadyOrigin is how a first start came to be asked.
type ReadyOrigin string

const (
	// ReadyOrdinary is the start of a task the core selected waiting at no act (readyTasks).
	ReadyOrdinary ReadyOrigin = ""
	// ReadyFromRestart is the authorized restart of a stopped task that needs no task: it starts at
	// its first step from where its stop left it.
	ReadyFromRestart ReadyOrigin = "restart"
)

// ReadyAct is one operation of a ready task's first start.
type ReadyAct string

const (
	// ReadyStop stops a task whose first step's role or model the deployment no longer provides,
	// before it gets a branch: no branch, join or worker.
	ReadyStop ReadyAct = "stop"
	// ReadyPrepare gives the task its branch, then asks its first start (EventReadyFirstStart).
	ReadyPrepare ReadyAct = "prepare"
	// ReadyHold holds the first start for the issue's open children: the task moves to its first
	// step, waiting for its first join where the operation names one (Join), and no worker starts.
	ReadyHold ReadyAct = "hold"
	// ReadyStart moves the task to its first step and starts it, behind the first join of its
	// needs where the operation names one (Join).
	ReadyStart ReadyAct = "start"
)

// Ready is a trigger the core does not step itself: its Generation, Source, the task that passed
// (CompletedTask) and the role of its last step (CompletedRole) where one did, the engine's journal
// trigger of the starts (Trigger, "" for none) and the words of what made the tasks ready (Cause).
type Ready struct {
	Generation    int64
	Source        ReadySource
	CompletedTask string
	CompletedRole string
	Trigger       string
	Cause         string
}

// ReadyFirstStart is the first start of Task at its first step, after its branch was given.
// Origin is how it was asked; a restart names the standing the restart read before it moved
// anything: the place it stood at (StoppedAt, 0 for no act), whether it waited there rather than
// stood stopped (Waiting), and its count of passes (Pass). Source, Trigger, CompletedRole, Cause and
// Opening are the selection's, which the start writes.
type ReadyFirstStart struct {
	Generation    int64
	Task          string
	Origin        ReadyOrigin
	Source        ReadySource
	Trigger       string
	CompletedRole string
	Cause         string
	Opening       bool
	StoppedAt     int64
	Waiting       bool
	Pass          int64
}

// ReadyOp is one operation of the start_ready effect: what to do (Act) for Task, and what the start
// writes: how it was asked and by what (Origin, Source, Trigger, CompletedTask, CompletedRole,
// Cause), whether it is the first start of the gate's opening, which writes the plan node and the
// gate's notice (Opening), a restart's standing (StoppedAt, Waiting, Pass), and, for a hold or a
// start, whether the move to the first step waits for the first join of the task's needs before
// any worker (Join, startJoins). A hold names the open children that hold it. The first step is
// the task's first place, which the writer reads on the plan it writes.
type ReadyOp struct {
	Act           ReadyAct
	Task          string
	Origin        ReadyOrigin
	Source        ReadySource
	Trigger       string
	CompletedTask string
	CompletedRole string
	Cause         string
	Opening       bool
	StoppedAt     int64
	Waiting       bool
	Pass          int64
	Join          bool
	Children      []OpenChild `json:",omitempty"`
}

// FirstStepLost is a Task's FirstStepAvailability where the deployment lists no model for the plan
// role of its first step: it cannot start there.
const FirstStepLost = "lost"

func NewReady(at core.Time, r Ready) Event {
	return Event{Kind: EventReady, At: at, Ready: r}
}

func NewReadyFirstStart(at core.Time, r ReadyFirstStart) Event {
	return Event{Kind: EventReadyFirstStart, At: at, FirstStart: r}
}

// NeedsDone says whether each need of t lets t start: the one readiness decision of a first start.
// A need must stand in the plan and must not have left it. A need that does not merge by itself
// (mergesByItself) is done, or passed on a plan that attests. A need that merges by itself lets a
// task that attests it start once it passed its last step, its wait at the merge's gate included,
// and any other task once its own work is on main (needOnMain): a merge into another issue's branch
// is not. inputDone, which counts work on main as done whether or not it merges, decides the
// attestation and the completion an input holds, not whether a need lets a task start.
func NeedsDone(s State, t Task) bool {
	for _, id := range t.Needs {
		need, ok := taskOf(s.Tasks, id)
		if !ok || need.RecordLeft || !needLets(s, t, need) {
			return false
		}
	}
	return true
}

func needLets(s State, t, need Task) bool {
	switch {
	case !mergesByItself(need):
		return isDone(need) || s.Attests && need.State == TaskPassed
	case taskAttestsInput(s, t, need.ID):
		return isDone(need) || WaitsAtMergeGate(need) || need.At > stepCount(need)
	}
	return needOnMain(need)
}

// mergesByItself says whether need merges by itself under the plan in force, several merges' fact:
// its line holds the merge (Merges), and no later version moved the merge away from it
// (Task.MergeMoved). A task the line keeps at its merge only because it stands there, or because
// the issue's verifying stands over it, is a need that does not merge by itself: the task that
// needs it now merges its work.
func mergesByItself(need Task) bool {
	return Merges(need) && !need.MergeMoved
}

// needOnMain is the on-main evidence of a need that merges by itself: onMain, the core's one reading
// of a task's own work on main (its own pull request merged to main, not into another issue's
// branch, or its passed head on main), whatever evidence onMain reads. It adds nothing of its own:
// no completion receipt, no issue-wide merge.
func needOnMain(need Task) bool {
	return onMain(need)
}

// readyTasks is each task of s that waits at no act for its needs (Task.WaitingForNeeds; a place of
// 0 alone is not waiting) and whose needs let it start (NeedsDone), in task key order. A task with
// no needs qualifies.
func readyTasks(s State) []Task {
	var ready []Task
	for _, t := range s.Tasks {
		if t.WaitingForNeeds && NeedsDone(s, t) {
			ready = append(ready, t)
		}
	}
	slices.SortFunc(ready, func(a, b Task) int { return cmp.Compare(a.ID, b.ID) })
	return ready
}

// RestartWaits says whether the explicit restart of a stopped task (or the task a version gave in
// its place) whose plan block names needs leaves it waiting at no act instead of starting it at its
// first step: it needs a task. The ready selection starts it once its needs let it (readyTasks), at
// the same fact's selection where they already do. The engine's restart reads it on the needs of
// the task's plan row, and the restart's first start reads it on the task the core holds.
func RestartWaits(needs []string) bool {
	return len(needs) > 0
}

// readyHeld says whether no first start may begin for source: while a task of the issue verifies,
// a task started would run at the generation whose work ended; a move past a task's last step
// starts nothing on an issue that left the workflow at done; and a step of the core starts nothing
// on an issue still admitted at its generation (its tasks have not started: the gate's opening
// starts them), as a merge of a task's own pull request before that gate would otherwise.
func readyHeld(s State, source ReadySource) bool {
	return aTaskVerifies(s.Tasks) || s.OwnState == ownStateDone && (source == ReadyPass || source == ReadyCompletion) ||
		s.OwnState == ownStateAdmitted && source == ReadyCompletion
}

// ready selects the tasks r's trigger made ready, on the state of r's generation.
func ready(s State, at core.Time, r Ready) (State, []Effect) {
	st := &stepping{s: s, at: at}
	if r.Generation != s.Generation || readyHeld(s, r.Source) {
		return s, nil
	}
	st.selectReady(r)
	return st.s, st.effects
}

// selectReady emits, for each ready task in task key order (readyTasks), a stop where its first
// step is lost (Task.FirstStepAvailability), else the preparation of its first start: the first
// one of the gate's opening is its opening.
func (st *stepping) selectReady(r Ready) {
	opening := r.Source == ReadyGate
	for _, t := range readyTasks(st.s) {
		op := ReadyOp{Act: ReadyPrepare, Task: t.ID, Origin: ReadyOrdinary, Source: r.Source, Trigger: r.Trigger,
			CompletedTask: r.CompletedTask, CompletedRole: r.CompletedRole, Cause: r.Cause}
		if t.FirstStepAvailability == FirstStepLost {
			op.Act = ReadyStop
		} else {
			op.Opening, opening = opening, false
		}
		st.emit(Effect{Kind: EffectStartReady, Ready: op})
	}
}

// selectAfter selects the ready tasks a step of the core made ready (ReadyCompletion): a task the
// step made passed or done (passedOrDone: a move into verifying starts nothing, and a verifying that
// ends at done is a completion), a task that merges by itself (mergesByItself, as needLets reads it:
// not a task whose line keeps a merge a later version moved away from it) whose work reached main in
// the step (needOnMain), or a task whose change in the step lets a task that waits for it start where
// it did not before (letsANewNeed: a pass into the merge's gate, which its attester reads, or its own
// pull request's merge to main, which Step reads as the event's, beforeMerge). The first such task in
// task key order is the cause, with the role of the step it left, kept in one pass over the tasks.
// A step that changed no task so selects nothing.
func selectAfter(s, next State, effects []Effect) (State, []Effect) {
	var cause string
	var left Task
	found := false
	for _, t := range next.Tasks {
		if found && t.ID >= cause {
			continue
		}
		was, _ := taskOf(s.Tasks, t.ID)
		if passedOrDone(t) && !passedOrDone(was) || mergesByItself(t) && needOnMain(t) && !needOnMain(was) || letsANewNeed(s, next, was, t) {
			cause, left, found = t.ID, was, true
		}
	}
	if !found || readyHeld(next, ReadyCompletion) {
		return next, effects
	}
	r := Ready{Generation: next.Generation, Source: ReadyCompletion, CompletedTask: cause,
		Cause: fmt.Sprintf("task %s passed its last step", cause)}
	if left.At >= 1 && left.At <= int64(len(left.Line)) {
		r.CompletedRole = left.Line[left.At-1].Role
	}
	st := &stepping{s: next, effects: effects}
	st.selectReady(r)
	return st.s, st.effects
}

// passedOrDone says a task passed its own steps and waits for its attestation, or is done.
func passedOrDone(t Task) bool {
	return t.State == TaskPassed || t.State == TaskDone
}

// letsANewNeed says whether need's change in a step, from was in s to need in next, lets a task that
// waits in next for its needs start on need where it did not before (needLets).
func letsANewNeed(s, next State, was, need Task) bool {
	return slices.ContainsFunc(next.Tasks, func(t Task) bool {
		return t.WaitingForNeeds && slices.Contains(t.Needs, need.ID) && needLets(next, t, need) && !needLets(s, t, was)
	})
}

// startJoins says whether t's first start waits for the first join of its needs before any worker
// starts: t works on a branch of its own (not OnIssueBranch), whose join makes it at the work of its
// needs, or it needs a task. The one task on the issue's own branch that needs none starts on it at
// once.
func startJoins(t Task) bool {
	return !t.OnIssueBranch || len(t.Needs) > 0
}

// readyFirstStart decides the first start r asks of its task's first step, after the task's branch
// was given; a task with no step starts nothing. An ordinary start needs the task still waiting at
// no act with its needs done; a restart needs the task where the restart read it, at the same place
// and count of passes, stopped or waiting as it was, and no need (RestartWaits). Anything else, a
// replay after the task moved among it, starts nothing. Open children hold the start, except at the
// gate's opening, as the issue's own boundary rule says (childwait.HoldsStart: only a plan the
// daemon chose takes its unbound children as inputs, and a merge of the task's own pull request to
// main ends that: onMainByOwnPullRequest, the row the loader read after the branch was given): the
// hold names them, and no join is queued or worker started while it holds. Otherwise the task
// starts. The start or the hold names whether the move to the first step waits for the task's first
// join (Join, startJoins), on the branch the start was given.
func readyFirstStart(s State, at core.Time, r ReadyFirstStart) (State, []Effect) {
	t, ok := taskOf(s.Tasks, r.Task)
	if r.Generation != s.Generation || !ok || stepCount(t) == 0 {
		return s, nil
	}
	switch r.Origin {
	case ReadyFromRestart:
		stands := r.Waiting && t.WaitingForNeeds || !r.Waiting && t.State == TaskHeld
		if !stands || t.At != r.StoppedAt || t.Pass != r.Pass || RestartWaits(t.Needs) {
			return s, nil
		}
	default:
		if !t.WaitingForNeeds || !NeedsDone(s, t) || readyHeld(s, r.Source) {
			return s, nil
		}
	}
	st := &stepping{s: s, at: at}
	op := ReadyOp{Act: ReadyStart, Task: t.ID, Origin: r.Origin, Source: r.Source, Trigger: r.Trigger, CompletedRole: r.CompletedRole,
		Cause: r.Cause, Opening: r.Opening, StoppedAt: r.StoppedAt, Waiting: r.Waiting, Pass: r.Pass, Join: startJoins(t)}
	if r.Source != ReadyGate && len(s.OpenChildren) > 0 &&
		childwait.HoldsStart(s.ExplicitPlan, onMainByOwnPullRequest(t), s.ChildrenWait.Start != "", string(t.Line[0].Phase)) {
		op.Act, op.Opening, op.Children = ReadyHold, false, slices.Clone(s.OpenChildren)
	}
	st.emit(Effect{Kind: EffectStartReady, Ready: op})
	return st.s, st.effects
}
