package agentsession

type ToolCall struct {
	ID        CallID
	Placement Placement
}

type Event interface{ isEvent() }

type Opened struct{ Parent string }

type Input struct {
	Seq  int64
	Wake bool
}

type TurnStarted struct{ Seq, Turn int64 }

type Reply struct {
	Seq, Turn, Step, RequestSeq int64
	Calls                       []ToolCall
	Final                       bool
	Fault                       Fault
}

func (r Reply) Answered() bool {
	return r.Fault == FaultNone || r.Fault == FaultOutputLimit || r.Fault == FaultRefusedLoop
}

type ToolPlanned struct {
	Seq      int64
	Call     CallID
	EndsTurn bool
}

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

type CancelRequested struct{ Seq int64 }

type CancelApplied struct {
	Seq, Turn int64
	Code      TurnCode
}

type TurnEnded struct {
	Seq, Turn int64
	Code      TurnCode
}

type Checkpoint struct{ Seq, CoversTo int64 }

type StopRequested struct {
	Seq     int64
	Origins []string
}

type ChildrenStopping struct {
	Seq, Request int64
	Children     []ChildAsk
}

type ChildStopped struct {
	Seq     int64
	Child   string
	Request int64
}

type StopComplete struct{ Seq, Request int64 }

type HoldSet struct {
	Seq     int64
	Origins []string
}

type HoldReleased struct {
	Seq    int64
	Origin string
}

type ProcessesEnded struct {
	Seq                int64
	Incarnation        Incarnation
	Generation, Cutoff int64
	Scope              EvidenceScope
}

type ProcessesLost struct {
	Seq         int64
	Incarnation Incarnation
}

type CallsFenced struct {
	Seq         int64
	Incarnation Incarnation
}

type LaunchReserved struct {
	Seq         int64
	Incarnation Incarnation
}

type EvidenceAsked struct {
	Seq, Request int64
	Unresolved   []Incarnation
}

type CompleteRefused struct{ Request int64 }

type RetryStops struct{}

type LeaseLost struct{}

type Recovered struct{ Live, Exited, Missing []CallID }

type ContextFull struct{ Method string }

type CompactFailed struct {
	HistoryRefused bool
	Stopping       bool
	Interrupted    bool
}

type LimitReached struct{ Turn int64 }

func (Opened) isEvent() {}

func (Input) isEvent() {}

func (TurnStarted) isEvent() {}

func (Reply) isEvent() {}

func (ToolPlanned) isEvent() {}

func (ToolStarted) isEvent() {}

func (ToolResult) isEvent() {}

func (CancelRequested) isEvent() {}

func (CancelApplied) isEvent() {}

func (TurnEnded) isEvent() {}

func (Checkpoint) isEvent() {}

func (StopRequested) isEvent() {}

func (ChildrenStopping) isEvent() {}

func (ChildStopped) isEvent() {}

func (StopComplete) isEvent() {}

func (HoldSet) isEvent() {}

func (HoldReleased) isEvent() {}

func (ProcessesEnded) isEvent() {}

func (ProcessesLost) isEvent() {}

func (CallsFenced) isEvent() {}

func (LaunchReserved) isEvent() {}

func (EvidenceAsked) isEvent() {}

func (CompleteRefused) isEvent() {}

func (RetryStops) isEvent() {}

func (LeaseLost) isEvent() {}

func (Recovered) isEvent() {}

func (ContextFull) isEvent() {}

func (LimitReached) isEvent() {}

func (CompactFailed) isEvent() {}
