package agentsession

type Effect interface{ isEffect() }

type StartTurn struct {
	Turn   int64
	Inputs []int64
}

type CallModel struct{ Turn, Step int64 }

type PlanTool struct {
	Call      CallID
	Placement Placement
}

type RunTool struct{ Call CallID }

type KillTool struct{ Call CallID }

type ApplyCancel struct {
	Turn int64
	Kill []CallID
	Code TurnCode
}

type MarkMayHaveRun struct{ Call CallID }

type Attach struct{ Call CallID }

type EndTurn struct {
	Code    TurnCode
	Inputs  []int64
	EndedBy CallID
}

type Compact struct {
	Method   string
	CoversTo int64
}

type EndProcesses struct {
	Request      int64
	Incarnations []Incarnation
}

type CompleteStop struct {
	Request int64
	Settled []int64
}

type CompactSkipped struct{ Reason string }

const ReasonNothingToCompact = "nothing_to_compact"

const ReasonStopping = "stopping"

func (StartTurn) isEffect() {}

func (CallModel) isEffect() {}

func (PlanTool) isEffect() {}

func (RunTool) isEffect() {}

func (KillTool) isEffect() {}

func (ApplyCancel) isEffect() {}

func (MarkMayHaveRun) isEffect() {}

func (Attach) isEffect() {}

func (EndTurn) isEffect() {}

func (Compact) isEffect() {}

func (EndProcesses) isEffect() {}

func (CompleteStop) isEffect() {}

func (CompactSkipped) isEffect() {}
