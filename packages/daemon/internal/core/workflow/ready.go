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
	// ReadyQualified is a move of a task of another issue that a task of this issue needs
	// (Task.Qualified), settled by that issue's fact: this issue's own steps never see it.
	ReadyQualified ReadySource = "qualified"
)

// NoticeQualifiedNeedHeld tells the owner that a waiting task's qualified need cannot arrive
// (qualifiedStuck), and ToldQualifiedHeld marks that told, once for each task, need and block of a
// generation.
const (
	NoticeQualifiedNeedHeld = "qualified-need-held"
	ToldQualifiedHeld       = "qualified-need-held"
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
	// ReadyHold holds the first start for the issue's open children.
	ReadyHold ReadyAct = "hold"
	// ReadyStart moves the task to its first step and starts it, behind the first join of its
	// needs where it waits for one.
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

// ReadyFirstStart is the first start of Task at Place, its first step, after its branch was given.
// Origin is how it was asked; a restart names the standing the restart read before it moved
// anything: the place it stood at (StoppedAt, 0 for no act), whether it waited there rather than
// stood stopped (Waiting), and its count of passes (Pass). Source, Trigger, CompletedRole, Cause and
// Opening are the selection's, which the start writes.
type ReadyFirstStart struct {
	Generation    int64
	Task          string
	Place         int64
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

// ReadyOp is one operation of the start_ready effect: what to do (Act) for Task at Place, the first
// step's Role and Phase, and what the start writes: how it was asked and by what (Origin, Source,
// Trigger, CompletedTask, CompletedRole, Cause), whether it is the first start of the gate's opening,
// which writes the plan node and the gate's notice (Opening), and a restart's standing (StoppedAt,
// Waiting, Pass). A hold names the open children that hold it.
type ReadyOp struct {
	Act           ReadyAct
	Task          string
	Place         int64
	Role          string
	Phase         Phase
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
// A need must stand in the plan and must not have left it. A need that does not merge by itself is
// done, or passed on a plan that attests. A need that merges by itself lets a task that attests it
// start once it passed its last step, its wait at the merge's gate included, and any other task once
// its own work is on main (needOnMain): a merge into another issue's branch is not. inputDone, which
// counts work on main as done whether or not it merges, decides the attestation and the completion
// an input holds, not whether a need lets a task start.
func NeedsDone(s State, t Task) bool {
	for _, id := range t.Needs {
		need, ok := taskOf(s.Tasks, id)
		if !ok || need.RecordLeft || !needLets(s, t, need) {
			return false
		}
	}
	return qualifiedNeedsDone(s, t)
}

// qualifiedNeedsDone says whether each qualified need of t (Task.Qualified) lets t start
// (qualifiedLets). A need the loader gave no task for (State.Qualified) lets no task start, and
// neither does one that cannot arrive; the selection tells the owner of such a need
// (tellQualifiedStuck).
func qualifiedNeedsDone(s State, t Task) bool {
	for _, ref := range t.Qualified {
		if need, ok := qualifiedOf(s, ref); !ok || !qualifiedLets(need) {
			return false
		}
	}
	return true
}

// qualifiedLets is needLets' milestone for a task that attests no work of another issue, since a
// need names no attestation (R24): the merge on main of a need that merges by itself, which needs no
// revision since t's join starts from the default branch that holds it; else its pass, with the head
// the join takes where its work shares t's repository.
func qualifiedLets(need QualifiedTask) bool {
	if need.Task.RecordLeft {
		return false
	}
	if Merges(need.Task) {
		return needOnMain(need.Task)
	}
	passed := isDone(need.Task) || need.Attests && need.Task.State == TaskPassed
	return passed && (!need.SameRepository || need.Task.PassedHead != "")
}

// qualifiedStuck is why ref's need cannot let a task start as the record stands, "" where it can
// still arrive: its occurrence is absent from its issue's selected plan, it left that plan, or it
// passed in the same repository with no recorded head, as a run of an earlier release passes.
func qualifiedStuck(s State, ref TaskRef) string {
	need, ok := qualifiedOf(s, ref)
	switch {
	case !ok:
		return fmt.Sprintf("the selected plan of %s holds no task %s at block %s", ref.Issue, ref.Task, ref.Block)
	case need.Task.RecordLeft:
		return fmt.Sprintf("task %s left the plan of %s", ref.Task, ref.Issue)
	case !Merges(need.Task) && need.SameRepository && need.Task.PassedHead == "" &&
		(isDone(need.Task) || need.Attests && need.Task.State == TaskPassed):
		return fmt.Sprintf("task %s of %s passed with no recorded head, so no join can take its work", ref.Task, ref.Issue)
	}
	return ""
}

// tellQualifiedStuck tells the owner once, for each task waiting at no act, each qualified need
// that cannot arrive (qualifiedStuck): no task waits silently for work that will not come.
func (st *stepping) tellQualifiedStuck() {
	for _, t := range st.s.Tasks {
		if !t.WaitingForNeeds {
			continue
		}
		for _, ref := range t.Qualified {
			why := qualifiedStuck(st.s, ref)
			if why == "" {
				continue
			}
			told := Told{Kind: ToldQualifiedHeld, Key: fmt.Sprintf("%s:%d:%s:%s:%s", st.s.Issue, st.s.Generation, t.ID, ref.Key(), ref.Block)}
			if slices.Contains(st.s.Told, told) {
				continue
			}
			st.s.Told = putTold(st.s.Told, told)
			st.emit(Effect{Kind: EffectNotice, Notice: Notice{To: st.s.Owner, Kind: NoticeQualifiedNeedHeld, Task: t.ID,
				Why: fmt.Sprintf("Task %s of %s waits for task %s of %s, which cannot arrive: %s. "+
					"Give a version of the plan that changes the need, or restore that task.", t.ID, st.s.Issue, ref.Task, ref.Issue, why)}})
		}
	}
}

func qualifiedOf(s State, ref TaskRef) (QualifiedTask, bool) {
	for _, need := range s.Qualified {
		if need.Ref == ref {
			return need, true
		}
	}
	return QualifiedTask{}, false
}

func needLets(s State, t, need Task) bool {
	switch {
	case !Merges(need):
		return isDone(need) || s.Attests && need.State == TaskPassed
	case attestsInput(s, t, need.ID):
		return isDone(need) || WaitsAtMergeGate(need) || need.At > stepCount(need)
	}
	return needOnMain(need)
}

// needOnMain is the on-main evidence of a need that merges by itself: its own pull request merged to
// main, or its passed head on main (onMain). It is the one place S5's taken witness, a persisted
// take of the task's run-selected pull request in this generation, joins that evidence.
func needOnMain(need Task) bool {
	return onMain(need)
}

// attestsInput says whether a step of t attests the work of input (attestedInputs).
func attestsInput(s State, t Task, input string) bool {
	for p := int64(1); p <= int64(len(t.Line)); p++ {
		if slices.Contains(attestedInputs(s, t, p), input) {
			return true
		}
	}
	return false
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

// RestartWaits says whether the explicit restart of task, a stopped task of s (or the task a version
// gave in its place), leaves it waiting at no act instead of starting it at its first step: it needs
// a task, of its own plan or another's. The ready selection starts it once its needs let it
// (readyTasks), at the same fact's selection where they already do. A task s does not hold waits.
func RestartWaits(s State, task string) bool {
	t, ok := taskOf(s.Tasks, task)
	return !ok || len(t.Needs) > 0 || len(t.Qualified) > 0
}

// readyHeld says whether no first start may begin for source: while a task of the issue verifies,
// a task started would run at the generation whose work ended; and a move past a task's last step
// starts nothing on an issue that left the workflow at done.
func readyHeld(s State, source ReadySource) bool {
	return aTaskVerifies(s.Tasks) || s.OwnState == ownStateDone && (source == ReadyPass || source == ReadyCompletion || source == ReadyQualified)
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
	st.tellQualifiedStuck()
	opening := r.Source == ReadyGate
	for _, t := range readyTasks(st.s) {
		op := ReadyOp{Act: ReadyPrepare, Task: t.ID, Origin: ReadyOrdinary, Source: r.Source, Trigger: r.Trigger,
			CompletedTask: r.CompletedTask, CompletedRole: r.CompletedRole, Cause: r.Cause}
		if stepCount(t) > 0 {
			op.Place, op.Role, op.Phase = 1, t.Line[0].Role, t.Line[0].Phase
		}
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
// ends at done is a completion), or a task that merges whose work reached main in the step
// (needOnMain). The first such task in task key order is the cause, with the role of the step it
// left. A step that made no task pass and put no work on main selects nothing.
func selectAfter(s, next State, effects []Effect) (State, []Effect) {
	var done []Task
	var before []Task
	for _, t := range next.Tasks {
		was, _ := taskOf(s.Tasks, t.ID)
		if passedOrDone(t) && !passedOrDone(was) || Merges(t) && needOnMain(t) && !needOnMain(was) {
			done, before = append(done, t), append(before, was)
		}
	}
	if len(done) == 0 || readyHeld(next, ReadyCompletion) {
		return next, effects
	}
	first := 0
	for i := range done {
		if done[i].ID < done[first].ID {
			first = i
		}
	}
	r := Ready{Generation: next.Generation, Source: ReadyCompletion, CompletedTask: done[first].ID,
		Cause: fmt.Sprintf("task %s passed its last step", done[first].ID)}
	if was := before[first]; was.At >= 1 && was.At <= int64(len(was.Line)) {
		r.CompletedRole = was.Line[was.At-1].Role
	}
	st := &stepping{s: next, effects: effects}
	st.selectReady(r)
	return st.s, st.effects
}

// passedOrDone says a task passed its own steps and waits for its attestation, or is done.
func passedOrDone(t Task) bool {
	return t.State == TaskPassed || t.State == TaskDone
}

// readyFirstStart decides the first start r asks, after the task's branch was given. An ordinary
// start needs the task still waiting at no act with its needs done; a restart needs the task where
// the restart read it, at the same place and count of passes, stopped or waiting as it was, and no
// need (RestartWaits). Anything else, a replay after the task moved among it, starts nothing. Open
// children hold the start, except at the gate's opening, as the issue's own boundary rule says
// (childwait.HoldsStart: only a plan the daemon chose takes its unbound children as inputs, and a
// merge of the issue's own pull request to main ends that): the hold names them, and no join or
// worker starts. Otherwise the task starts.
func readyFirstStart(s State, at core.Time, r ReadyFirstStart) (State, []Effect) {
	t, ok := taskOf(s.Tasks, r.Task)
	if r.Generation != s.Generation || !ok || r.Place < 1 || r.Place > stepCount(t) {
		return s, nil
	}
	switch r.Origin {
	case ReadyFromRestart:
		stands := r.Waiting && t.WaitingForNeeds || !r.Waiting && t.State == TaskHeld
		if !stands || t.At != r.StoppedAt || t.Pass != r.Pass || RestartWaits(s, t.ID) {
			return s, nil
		}
	default:
		if !t.WaitingForNeeds || !NeedsDone(s, t) || readyHeld(s, r.Source) {
			return s, nil
		}
	}
	st := &stepping{s: s, at: at}
	step := t.Line[r.Place-1]
	op := ReadyOp{Act: ReadyStart, Task: t.ID, Place: r.Place, Role: step.Role, Phase: step.Phase, Origin: r.Origin, Source: r.Source,
		Trigger: r.Trigger, CompletedRole: r.CompletedRole, Cause: r.Cause, Opening: r.Opening, StoppedAt: r.StoppedAt, Waiting: r.Waiting,
		Pass: r.Pass}
	if r.Source != ReadyGate && len(s.OpenChildren) > 0 &&
		childwait.HoldsStart(s.ExplicitPlan, mergedToMain(s.PullRequest), s.ChildrenWait.Start != "", string(step.Phase)) {
		op.Act, op.Opening, op.Children = ReadyHold, false, slices.Clone(s.OpenChildren)
	}
	st.emit(Effect{Kind: EffectStartReady, Ready: op})
	return st.s, st.effects
}
