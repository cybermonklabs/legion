package record

import (
	"slices"
	"strings"
	"time"
)

type DesignStep string

const (
	DesignStepCriteria DesignStep = "criteria"
	DesignStepSpec     DesignStep = "spec"
)

func (step DesignStep) OrSpec() DesignStep {
	if step == "" {
		return DesignStepSpec
	}
	return step
}

func (step DesignStep) Valid() bool {
	return slices.Contains(DesignSteps, step)
}

func (step DesignStep) Document() string {
	if step == DesignStepCriteria {
		return "Verification document"
	}
	return "primary document"
}

func StepNames(steps []DesignStep) []string {
	names := make([]string, len(steps))
	for i, step := range steps {
		names[i] = string(step)
	}
	return names
}

func StepWords() string {
	quoted := StepNames(DesignSteps)
	for i, name := range quoted {
		quoted[i] = "'" + name + "'"
	}
	return strings.Join(quoted[:len(quoted)-1], ", ") + " or " + quoted[len(quoted)-1]
}

type DesignGate struct {
	Issue              string
	Step               DesignStep
	ArtifactID         string
	LatestVersion      int
	ApprovedVersion    *int
	ApprovedMark       EventMark
	ToldChangesVersion *int
	ToldChangesReason  string
	ToldChangesMark    EventMark
	EverOpened         bool
	Basis              *GateBasis
	KeptPerson         *PersonApproval
	RestsOn            []string
	BasisMoves         int
	Verdict            *GateVerdict
	ApprovedDigest     string
	ToldOpen           *bool
	Carried            bool
}

type GateVerdict struct {
	Version int
	Current bool
	Digest  string
	Mark    EventMark
}

type GateBasis struct {
	Issue        string
	ArtifactID   string
	Version      int
	Approval     EventMark
	Approver     string
	Serves       []string
	Reason       string
	Session      string
	RegisteredAt time.Time
	RootVersion  int
	Pending      *PendingBasis
}

type PendingBasis struct {
	Ask string
}

type PersonApproval struct {
	Version int
	Mark    EventMark
}

func SpecGate(gates map[DesignStep]DesignGate) *DesignGate {
	gate, ok := gates[DesignStepSpec]
	if !ok {
		return nil
	}
	return &gate
}

type RootAsk struct {
	Issue           string
	Ask             string
	Kind            string
	Artifact        string
	Open            bool
	Seq             int64
	WaitingOn       string
	WaitingOnSeq    int64
	ClosedBy        string
	ClosedSeq       int64
	ByTree          bool
	PersonSeq       int64
	PersonAnswerSeq int64
	Decline         *AskDecline
}

type AskDecline struct {
	Note  string
	Words string
}

const (
	AskQuestion = "question"
	AskApproval = "approval"
)

const (
	ClosedByPerson     = "person"
	ClosedByTree       = "tree"
	ClosedBySettlement = "settlement"
	ClosedByOther      = "other"
)

func (a RootAsk) WithHuman() bool { return a.Open && a.WaitingOn != "agent" }

func (a RootAsk) GateRequestOf(gateArtifacts ...string) bool {
	if a.Kind != AskApproval || a.Artifact == "" {
		return false
	}
	return slices.Contains(gateArtifacts, a.Artifact)
}

func (a RootAsk) PersonActSeq(gateArtifacts ...string) int64 {
	if DaemonPersonAsk(a.Ask) {
		return 0
	}
	if a.GateRequestOf(gateArtifacts...) {
		return a.PersonSeq
	}
	return max(a.PersonSeq, a.PersonAnswerSeq)
}

func (a RootAsk) Question() bool { return a.Kind == AskQuestion }
