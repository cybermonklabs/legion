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

// TurnCode is the code a turn ends with.
type TurnCode uint8

const (
	CodeDone TurnCode = iota
	CodeCancelled
	reservedTurnCode
	CodeCostLimit
	CodeContextOverflow
	CodeModelRefused
	CodeProviderError
	CodeRefusedLoop
	// reservedClosedCode keeps the numbering of the codes after it, which states and checkpoints
	// hold; no turn ends with it.
	reservedClosedCode
	CodeOutputLimit
	CodeStepLimit
	CodeHistoryRefused
)

// Fault is why a model call failed: FaultNone for a reply, else the turn code the failure ends the
// turn with.
type Fault uint8

const (
	FaultNone Fault = iota
	_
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

var (
	placementWords = [...]string{"executor", "driver"}
	resultWords    = [...]string{"ok", "error", "cancelled", "timeout", "may_have_run", "not_started"}
	codeWords      = [...]string{"done", "cancelled", "", "cost_limit", "context_overflow", "model_refused",
		"provider_error", "refused_loop", "", "output_limit", "step_limit", "history_refused"}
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
	Opened    int64
	Closed    int64
	EndsTurn  bool
}

// ToolCall is a call of a model reply.
type ToolCall struct {
	ID        CallID
	Placement Placement
}

// Stop is a pending stop of the session's work: its stop_requested's seq, whether its children's
// record is in (Asked), and whether CompleteStop was emitted for it (Completing) with the waiting
// inputs it settles (Settled).
type Stop struct {
	Seq               int64
	Asked, Completing bool
	Settled           []int64
}

// ChildAsk is a child whose stop a request waits for: the child's id and the parent's request seq.
type ChildAsk struct {
	Child   string
	Request int64
}

// Incarnation is one executor incarnation that started processes for the session.
type Incarnation struct{ Executor, ID string }

// EvidenceWait is an incarnation whose processes have no evidence of their end yet: it waits while
// Lost, or while its last start (LastStarted) is after the cutoff its newest report covered.
type EvidenceWait struct {
	Incarnation          Incarnation
	LastStarted, Covered int64
	Lost                 bool
}

// EvidenceScope is what a processes_ended report covers: one reaper generation, or the session's
// whole control group, which also covers a lost generation.
type EvidenceScope uint8

const (
	ScopeGeneration EvidenceScope = iota
	ScopeSessionCgroup
)

// State is everything Step decides from. It holds ids and seqs only, so it stays small while the
// log grows; the calls of a window are dropped at the checkpoint that covers them.
type State struct {
	Seq        int64
	Parent     string
	Turn       int64
	Phase      Phase
	Code       TurnCode
	EndedBy    CallID
	Step       int64
	Calling    bool
	Cancel     CancelState
	Started    []int64
	Taken      []int64
	Joined     []int64
	Waiting    []int64
	Calls      []Call
	Floor      int64
	Compacting bool
	Method     string
	CoversTo   int64
	// Stops are the pending stops, oldest first; Held, the origins of the holds on the session's
	// work. Either blocks every new turn.
	Stops            []Stop
	Awaiting         []ChildAsk
	Held             []string
	AwaitingEvidence []EvidenceWait
	// Asking is the request seq of the last EndProcesses emitted; EvidenceRound, the request seq of
	// the last evidence_asked read since the last tool_started.
	Asking        int64
	EvidenceRound int64
	Lost          bool
	Shown         int64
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

// ToolStarted is a committed tool_started; Incarnation is the executor incarnation that started
// the call, empty for a driver-placed call.
type ToolStarted struct {
	Seq         int64
	Call        CallID
	Incarnation Incarnation
}

type ToolResult struct {
	Seq    int64
	Call   CallID
	Status ResultStatus
}

// CancelRequested is a committed cancel input; it applies to the turn running when Step reads it.
type CancelRequested struct{ Seq int64 }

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

// StopRequested is a committed stop_requested: it stops the current turn, and its Origins hold the
// session's work until each is released.
type StopRequested struct {
	Seq     int64
	Origins []string
}

// ChildrenStopping is the record of the children that stop request Request waits for.
type ChildrenStopping struct {
	Seq, Request int64
	Children     []ChildAsk
}

// ChildStopped says that Child's stop for request Request completed.
type ChildStopped struct {
	Seq     int64
	Child   string
	Request int64
}

// StopComplete is a committed stop_complete of request Request.
type StopComplete struct{ Seq, Request int64 }

type HoldSet struct {
	Seq     int64
	Origins []string
}

type HoldReleased struct {
	Seq    int64
	Origin string
}

// ProcessesEnded is a reaper's report that the processes of Incarnation it started up to Cutoff
// have ended.
type ProcessesEnded struct {
	Seq                int64
	Incarnation        Incarnation
	Generation, Cutoff int64
	Scope              EvidenceScope
}

// ProcessesLost says that Incarnation's reaper generation was lost: only a fence ends its wait.
type ProcessesLost struct {
	Seq         int64
	Incarnation Incarnation
}

// CallsFenced says that Incarnation was fenced: none of its processes can run any more.
type CallsFenced struct {
	Seq         int64
	Incarnation Incarnation
}

// EvidenceAsked is a committed evidence_asked of request Request.
type EvidenceAsked struct {
	Seq, Request int64
	Unresolved   []Incarnation
}

// CompleteRefused tells Step that the log refused the stop_complete of request Request: something
// committed before it that the completion did not account for.
type CompleteRefused struct{ Request int64 }

// RetryStops tells Step to try again to complete its pending stops; the driver feeds it after a
// refused completion, once it has fed the events the refusal was about.
type RetryStops struct{}

// LeaseLost tells Step that the driver's lease is gone.
type LeaseLost struct{}

// Recovered is the executor's reconcile of the calls the driver found unfinished, fed once after
// the driver fed the events after the checkpoint.
type Recovered struct{ Live, Exited, Missing []CallID }

// ContextFull says the next request would not fit its window; Method is the next compaction method
// of the agent's order.
type ContextFull struct{ Method string }

// CompactFailed is an automatic or legacy compaction failure (request_seq == 0). HistoryRefused
// says the compaction repaired a window a provider refused, so its turn ends history_refused,
// not context_overflow. Stopping only records the compaction's terminal under a stop; it changes
// no turn's end reason. The driver's manual scheduler keeps correlated manual failures out of Step.
type CompactFailed struct {
	HistoryRefused bool
	Stopping       bool
}

// LimitReached says turn Turn reached its cost limit: its running calls are killed and it ends with
// CodeCostLimit.
type LimitReached struct{ Turn int64 }

func (Opened) isEvent()           {}
func (Input) isEvent()            {}
func (TurnStarted) isEvent()      {}
func (Reply) isEvent()            {}
func (ToolPlanned) isEvent()      {}
func (ToolStarted) isEvent()      {}
func (ToolResult) isEvent()       {}
func (CancelRequested) isEvent()  {}
func (CancelApplied) isEvent()    {}
func (TurnEnded) isEvent()        {}
func (Checkpoint) isEvent()       {}
func (StopRequested) isEvent()    {}
func (ChildrenStopping) isEvent() {}
func (ChildStopped) isEvent()     {}
func (StopComplete) isEvent()     {}
func (HoldSet) isEvent()          {}
func (HoldReleased) isEvent()     {}
func (ProcessesEnded) isEvent()   {}
func (ProcessesLost) isEvent()    {}
func (CallsFenced) isEvent()      {}
func (EvidenceAsked) isEvent()    {}
func (CompleteRefused) isEvent()  {}
func (RetryStops) isEvent()       {}
func (LeaseLost) isEvent()        {}
func (Recovered) isEvent()        {}
func (ContextFull) isEvent()      {}
func (LimitReached) isEvent()     {}
func (CompactFailed) isEvent()    {}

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

// EndProcesses asks each incarnation's reaper for evidence that the session's processes there have
// ended, for stop request Request.
type EndProcesses struct {
	Request      int64
	Incarnations []Incarnation
}

// CompleteStop writes stop_complete of request Request, which settles the waiting inputs Settled.
type CompleteStop struct {
	Request int64
	Settled []int64
}

// CompactSkipped writes that a compaction request found nothing to compact: no exchange boundary
// is above the newest checkpoint.
type CompactSkipped struct{ Reason string }

// ReasonNothingToCompact is CompactSkipped's reason when no boundary is above the newest checkpoint.
const ReasonNothingToCompact = "nothing_to_compact"

// ReasonStopping is CompactSkipped's reason while a stop or a hold is pending.
const ReasonStopping = "stopping"

func (StartTurn) isEffect()      {}
func (CallModel) isEffect()      {}
func (PlanTool) isEffect()       {}
func (RunTool) isEffect()        {}
func (KillTool) isEffect()       {}
func (ApplyCancel) isEffect()    {}
func (MarkMayHaveRun) isEffect() {}
func (Attach) isEffect()         {}
func (EndTurn) isEffect()        {}
func (Compact) isEffect()        {}
func (EndProcesses) isEffect()   {}
func (CompleteStop) isEffect()   {}
func (CompactSkipped) isEffect() {}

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
