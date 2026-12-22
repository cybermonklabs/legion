package workflow

import "github.com/sjawhar/legion/daemon/internal/core"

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
	// ReadyPass is the engine's own move of a task past its last step (its transition).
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

// FirstStepLost is a Task's FirstStepAvailability where the deployment defines no role, or lists no
// model, for its first step: it cannot start there.
const FirstStepLost = "lost"

func NewReady(at core.Time, r Ready) Event {
	return Event{Kind: EventReady, At: at, Ready: r}
}

func NewReadyFirstStart(at core.Time, r ReadyFirstStart) Event {
	return Event{Kind: EventReadyFirstStart, At: at, FirstStart: r}
}

// RestartWaits says whether the explicit restart of task leaves it waiting at no act. The red
// commit of the ready selection decides nothing yet.
func RestartWaits(State, string) bool { return false }

// selectAfter selects the ready tasks a step of the core made ready. The red commit of the ready
// selection selects nothing yet.
func selectAfter(_, next State, effects []Effect) (State, []Effect) { return next, effects }
