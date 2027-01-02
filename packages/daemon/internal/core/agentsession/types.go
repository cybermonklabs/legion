package agentsession

type CallID string

type Phase uint8

const (
	Idle Phase = iota

	Starting

	Running

	Ending
)

type CancelState uint8

const (
	CancelNone CancelState = iota

	Cancelling

	Cancelled
)

type CallStatus uint8

const (
	Planning CallStatus = iota

	Planned

	Started

	Marking

	Done
)

type Placement uint8

const (
	PlaceExecutor Placement = iota
	PlaceDriver
)

type ResultStatus uint8

const (
	ResultOK ResultStatus = iota
	ResultError
	ResultCancelled
	ResultTimeout
	ResultMayHaveRun
	ResultNotStarted
)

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

	reservedClosedCode
	CodeOutputLimit
	CodeStepLimit
	CodeHistoryRefused
)

type Fault uint8

const (
	FaultNone Fault = iota
	_
	FaultCostLimit
	FaultContextOverflow
	FaultModelRefused
	FaultProviderError
	FaultRefusedLoop

	FaultOutputLimit
	FaultStepLimit
	FaultHistoryRefused
)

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

func (p Placement) String() string { return word(placementWords[:], uint8(p)) }

func (r ResultStatus) String() string { return word(resultWords[:], uint8(r)) }

func (c TurnCode) String() string { return word(codeWords[:], uint8(c)) }

func (f Fault) String() string { return word(faultWords[:], uint8(f)) }

type Call struct {
	ID        CallID
	Placement Placement
	Turn      int64
	Status    CallStatus
	Opened    int64
	Closed    int64
	EndsTurn  bool
}

type Stop struct {
	Seq               int64
	Asked, Completing bool
	Settled           []int64
}

type ChildAsk struct {
	Child   string
	Request int64
}

type Incarnation struct{ Executor, ID string }

type EvidenceWait struct {
	Incarnation          Incarnation
	LastStarted, Covered int64
	Lost                 bool
}

type EvidenceScope uint8

const (
	ScopeGeneration EvidenceScope = iota
	ScopeSessionCgroup
)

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

	Stops            []Stop
	Awaiting         []ChildAsk
	Held             []string
	AwaitingEvidence []EvidenceWait

	Asking        int64
	EvidenceRound int64
	Lost          bool
	Shown         int64
}
