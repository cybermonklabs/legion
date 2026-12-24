package agentsession

// CallID names one tool call of a session. The driver keeps it unique in the session, as the
// model's own call ids can repeat across replies.
type CallID string

// Phase is where the session's current turn stands.
type Phase uint8

const (
	// Idle: no turn runs, and the last turn's turn_ended is in the log.
	Idle Phase = iota
	// Starting: StartTurn was emitted and its turn_started is not in yet.
	Starting
	// Running: the turn's turn_started is in.
	Running
	// Ending: EndTurn was emitted and its turn_ended is not in yet.
	Ending
)

// CancelState is how far a cancel of the current turn has come.
type CancelState uint8

const (
	CancelNone CancelState = iota
	// Cancelling: ApplyCancel was emitted and its cancel_applied is not in yet.
	Cancelling
	// Cancelled: the cancel_applied is in.
	Cancelled
)

// SessionState is how far the end of the session has come. A child session ends when its first turn
// ends; any session ends when a close request reaches it.
type SessionState uint8

const (
	SessionOpen SessionState = iota
	// SessionClosing: a close request came while a turn was open; the session ends when it ends.
	SessionClosing
	// SessionEnding: EndSession was emitted and its session_ended is not in yet.
	SessionEnding
	// SessionPublishing: the session_ended is in, PublishChildEnd was emitted, and its
	// child_end_published is not in yet.
	SessionPublishing
	// SessionClosed: the end is written, and a child's is published.
	SessionClosed
)

// CallStatus is how far a tool call has come. A status only moves forward, in this order, and may
// skip ahead: planning and planned may become done (a cancel closes a call that never started),
// and planned may become started without RunTool (Recovered found the process).
type CallStatus uint8

const (
	// Planning: PlanTool was emitted and its tool_planned is not in yet.
	Planning CallStatus = iota
	// Planned: the tool_planned is in, and no tool_started is.
	Planned
	// Started: the tool_started is in, or Recovered found the process live or exited.
	Started
	// Marking: Recovered found no record of a started call; MarkMayHaveRun was emitted and its
	// tool_result is not in yet.
	Marking
	// Done: a tool_result is in, or a cancel closed the call before it started.
	Done
)

// Placement says which part runs a tool: the executor beside the workspace, or the driver.
type Placement uint8

const (
	PlaceExecutor Placement = iota
	PlaceDriver
)

// ResultStatus is the status of a tool_result. Any result closes its call; only OK can end a turn.
// ResultNotStarted says the tool never ran: the executor writes it when its executor ended, or a
// kill came, before the tool was released, so its tool_started may already be in. A call that
// cancel_applied closes as never started gets no tool_result at all.
type ResultStatus uint8

const (
	ResultOK ResultStatus = iota
	ResultError
	ResultCancelled
	ResultTimeout
	ResultMayHaveRun
	ResultNotStarted
)

// TurnCode is the code a turn ends with, and a session's end code.
type TurnCode uint8

const (
	CodeDone TurnCode = iota
	CodeCancelled
	reservedTurnCode // Checkpoints already store the numbers that follow.
	CodeCostLimit
	CodeContextOverflow
	CodeModelRefused
	CodeProviderError
	CodeRefusedLoop
	// CodeClosed ends a session that a close request ended.
	CodeClosed
	CodeOutputLimit
	CodeStepLimit
	CodeHistoryRefused
)

// Fault is why a model call failed: FaultNone for a reply, else the turn code the failure ends the
// turn with.
type Fault uint8

const (
	FaultNone Fault = iota
	_               // The Lean wire codec uses the numbers that follow.
	FaultCostLimit
	FaultContextOverflow
	FaultModelRefused
	FaultProviderError
	FaultRefusedLoop
	// FaultOutputLimit is a terminal stop on a partial reply, not a provider failure.
	FaultOutputLimit
	FaultStepLimit
	FaultHistoryRefused
)

// Code is the turn code a failed model call ends its turn with.
func (f Fault) Code() TurnCode {
	switch f {
	case FaultCostLimit:
		return CodeCostLimit
	case FaultContextOverflow:
		return CodeContextOverflow
	case FaultModelRefused:
		return CodeModelRefused
	case FaultRefusedLoop:
		return CodeRefusedLoop
	case FaultOutputLimit:
		return CodeOutputLimit
	case FaultStepLimit:
		return CodeStepLimit
	case FaultHistoryRefused:
		return CodeHistoryRefused
	}
	return CodeProviderError
}

// The words the log's event bodies use for each value.
var (
	placementWords = [...]string{"executor", "driver"}
	resultWords    = [...]string{"ok", "error", "cancelled", "timeout", "may_have_run", "not_started"}
	codeWords      = [...]string{"done", "cancelled", "", "cost_limit", "context_overflow", "model_refused",
		"provider_error", "refused_loop", "closed", "output_limit", "step_limit", "history_refused"}
	faultWords = [...]string{"none", "", "cost_limit", "context_overflow", "model_refused", "provider_error",
		"refused_loop", "output_limit", "step_limit", "history_refused"}
)

func word(words []string, v uint8) string {
	if int(v) < len(words) && words[v] != "" {
		return words[v]
	}
	return "unknown"
}

func (p Placement) String() string    { return word(placementWords[:], uint8(p)) }
func (r ResultStatus) String() string { return word(resultWords[:], uint8(r)) }
func (c TurnCode) String() string     { return word(codeWords[:], uint8(c)) }
func (f Fault) String() string        { return word(faultWords[:], uint8(f)) }

// Call is a tool call the state remembers: every call since the newest checkpoint.
type Call struct {
	ID        CallID
	Placement Placement
	Turn      int64
	Status    CallStatus
	// Opened is the seq of the model_reply that holds the call, or of the event that first named
	// a call no reply of the state holds.
	Opened int64
	// Closed is the seq of its tool_result or of the cancel_applied that closed it; 0 while open.
	Closed int64
	// EndsTurn is cleared when the call finishes unsuccessfully.
	EndsTurn bool
}

// ToolCall is a call of a model reply.
type ToolCall struct {
	ID        CallID
	Placement Placement
}

// State is everything Step decides from. It holds ids and seqs only, so it stays small while the
// log grows; the calls of a window are dropped at the checkpoint that covers them.
type State struct {
	// Seq is the seq of the newest log event applied.
	Seq int64
	// Parent is the parent session of a child, "" for a root.
	Parent string
	// Turn is the current turn, or the last one; 0 before the first.
	Turn  int64
	Phase Phase
	// Code is the code the turn ends with: its EndTurn's while Phase is Ending, and under a cancel
	// or a limit the one it ends with once it waits on nothing.
	Code TurnCode
	// EndedBy is the call whose result ended the turn, "" for any other end.
	EndedBy CallID
	// Step is the step of the turn's newest CallModel.
	Step int64
	// Calling is true from a CallModel until its Reply.
	Calling bool
	Cancel  CancelState
	// Started is every input that started the turn: its StartTurn lists them, and so does its end,
	// whatever the code.
	Started []int64
	// Taken is every input of the turn that a recorded model reply's request held: the turn's end
	// lists these too.
	Taken []int64
	// Joined is each input a later model call took whose reply never came. The turn's end lists
	// them, unless it ends on its cost limit or the session is closing: then they wait again.
	Joined []int64
	// Waiting is each wake input no model call has taken yet: it joins the running turn at its
	// next model call, or starts the next turn.
	Waiting []int64
	Calls   []Call
	// Floor is the CoversTo of the newest checkpoint.
	Floor int64
	// Compacting is true from a Compact until its checkpoint, whose method and boundary are Method
	// and CoversTo.
	Compacting bool
	Method     string
	CoversTo   int64
	Session    SessionState
	// EndCode is the code of the session's end.
	EndCode TurnCode
	// Lost is true once the lease is lost: Step emits nothing more.
	Lost bool
	// Shown is the newest request seq of an answered model reply: the model has read the log up to
	// it, and no further. A compaction covers nothing above it.
	Shown int64
}

// Event is one input of Step: an event of the session's log, as ids, or one of the driver's own
// (Opened, LeaseLost, Recovered, ContextFull, CompactFailed, LimitReached).
type Event interface{ isEvent() }

// Opened tells a new session its parent ("" for a root). The driver feeds it first when Init got an
// empty state, from the session's head row.
type Opened struct{ Parent string }

// Input is a committed input: wake starts a turn, or joins the running one; quiet only waits for
// the next model call.
type Input struct {
	Seq  int64
	Wake bool
}

type TurnStarted struct{ Seq, Turn int64 }

// Reply is a committed model_reply of step Step of turn Turn. A reply with calls asks for them; a
// reply with none ends the turn if Final, and asks for the next step if not (a paused turn).
// RequestSeq is the highest seq its request held (the model_reply's request_seq).
type Reply struct {
	Seq, Turn, Step, RequestSeq int64
	Calls                       []ToolCall
	Final                       bool
	Fault                       Fault
}

// Answered reports whether this reply saw its request, including a partial reply cut at
// the output limit and a reply that took the session to its tool-refusal limit.
func (r Reply) Answered() bool {
	return r.Fault == FaultNone || r.Fault == FaultOutputLimit || r.Fault == FaultRefusedLoop
}

// ToolPlanned is a committed tool_planned; EndsTurn marks a call whose result ends the turn.
type ToolPlanned struct {
	Seq      int64
	Call     CallID
	EndsTurn bool
}

type ToolStarted struct {
	Seq  int64
	Call CallID
}

type ToolResult struct {
	Seq    int64
	Call   CallID
	Status ResultStatus
}

// CancelRequested is a committed cancel input; it applies to the turn running when Step reads it.
type CancelRequested struct{ Seq int64 }

// CloseRequested is a committed close input: it cancels an open turn as CancelRequested does, then
// ends the session with CodeClosed, a root's too.
type CloseRequested struct{ Seq int64 }

// CancelApplied is a committed cancel_applied: a cancel, a cost limit or a failed compaction stopped
// turn Turn, which ends with Code once no call is open.
type CancelApplied struct {
	Seq, Turn int64
	Code      TurnCode
}

type TurnEnded struct {
	Seq, Turn int64
	Code      TurnCode
}

type Checkpoint struct{ Seq, CoversTo int64 }

type SessionEnded struct {
	Seq  int64
	Code TurnCode
}

type ChildEndPublished struct{ Seq int64 }

// LeaseLost tells Step that the driver's lease is gone.
type LeaseLost struct{}

// Recovered is the executor's reconcile of the calls the driver found unfinished, fed once after
// the driver fed the events after the checkpoint.
type Recovered struct{ Live, Exited, Missing []CallID }

// ContextFull says the next request would not fit its window; Method is the next compaction method
// of the agent's order.
type ContextFull struct{ Method string }

// CompactFailed says no compaction method produced a checkpoint. HistoryRefused says the compaction
// was the repair of a window a provider refused for good (its compaction_failed names the refused
// reply), so the turn it stops ends history_refused, not context_overflow.
type CompactFailed struct{ HistoryRefused bool }

// LimitReached says turn Turn reached its cost limit: its running calls are killed and it ends with
// CodeCostLimit.
type LimitReached struct{ Turn int64 }

func (Opened) isEvent()            {}
func (Input) isEvent()             {}
func (TurnStarted) isEvent()       {}
func (Reply) isEvent()             {}
func (ToolPlanned) isEvent()       {}
func (ToolStarted) isEvent()       {}
func (ToolResult) isEvent()        {}
func (CancelRequested) isEvent()   {}
func (CancelApplied) isEvent()     {}
func (TurnEnded) isEvent()         {}
func (Checkpoint) isEvent()        {}
func (SessionEnded) isEvent()      {}
func (ChildEndPublished) isEvent() {}
func (LeaseLost) isEvent()         {}
func (Recovered) isEvent()         {}
func (ContextFull) isEvent()       {}
func (CloseRequested) isEvent()    {}
func (LimitReached) isEvent()      {}
func (CompactFailed) isEvent()     {}

// Effect is what Step asks the driver to do.
type Effect interface{ isEffect() }

// StartTurn writes turn_started.
type StartTurn struct {
	Turn   int64
	Inputs []int64
}

// CallModel calls the model for step Step of turn Turn; the driver writes the reply as model_reply.
type CallModel struct{ Turn, Step int64 }

// PlanTool writes tool_planned.
type PlanTool struct {
	Call      CallID
	Placement Placement
}

// RunTool sends Run to the call's placement.
type RunTool struct{ Call CallID }

// KillTool sends Kill.
type KillTool struct{ Call CallID }

// ApplyCancel writes cancel_applied: Kill names the calls it kills, and Code is the code the turn
// ends with (cancelled, cost_limit, context_overflow or history_refused).
type ApplyCancel struct {
	Turn int64
	Kill []CallID
	Code TurnCode
}

// MarkMayHaveRun writes tool_result{may_have_run}.
type MarkMayHaveRun struct{ Call CallID }

// Attach waits for the result of a live or exited call through its executor.
type Attach struct{ Call CallID }

// EndTurn writes turn_ended, listing every input the turn took; EndedBy names the call whose result
// ended it, "" for any other end.
type EndTurn struct {
	Code    TurnCode
	Inputs  []int64
	EndedBy CallID
}

// Compact writes a checkpoint by Method that covers the events up to CoversTo, an exchange
// boundary: no call opened at or before it has its result after it, or none.
type Compact struct {
	Method   string
	CoversTo int64
}

// EndSession writes session_ended.
type EndSession struct{ Code TurnCode }

// PublishChildEnd appends the child's end to the parent's log, then writes child_end_published.
type PublishChildEnd struct{ Parent string }

// CompactSkipped writes that a compaction request found nothing to compact: no exchange boundary
// is above the newest checkpoint.
type CompactSkipped struct{ Reason string }

// ReasonNothingToCompact is CompactSkipped's reason when no boundary is above the newest checkpoint.
const ReasonNothingToCompact = "nothing_to_compact"

func (StartTurn) isEffect()       {}
func (CallModel) isEffect()       {}
func (PlanTool) isEffect()        {}
func (RunTool) isEffect()         {}
func (KillTool) isEffect()        {}
func (ApplyCancel) isEffect()     {}
func (MarkMayHaveRun) isEffect()  {}
func (Attach) isEffect()          {}
func (EndTurn) isEffect()         {}
func (Compact) isEffect()         {}
func (EndSession) isEffect()      {}
func (PublishChildEnd) isEffect() {}
func (CompactSkipped) isEffect()  {}

// Head is the lease of a session's head row: its epoch and when it expires, in microseconds since
// the Unix epoch by the database clock.
type Head struct{ Epoch, ExpiresAt int64 }

// Write is a fenced write's epoch.
type Write struct{ Epoch int64 }

// Entry is a log entry an input reached: the one it committed, or the earlier one with its
// delivery id.
type Entry struct {
	Seq int64
	Dup bool
}

// Ack is the gateway's answer to an input.
type Ack struct {
	Seq int64
	Dup bool
}
