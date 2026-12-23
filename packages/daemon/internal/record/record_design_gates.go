package record

import (
	"slices"
	"strings"
	"time"
)

// DesignStep names one document of the root issue, and a deployment's design gate is the list of
// steps it holds the tree's work on. DesignStepCriteria names the issue's Verification document,
// and DesignStepSpec its primary document. The record keeps one DesignGate for each step a root
// registers, keyed by the issue and the step: each step the deployment gates, and criteria where
// its architect registers the Verification document beside a deployment that gates spec alone of
// the two (TreeSteps).
//
// The type lives in this package rather than beside the `gates.design` list that declares it,
// because internal/classify answers the questions the steps raise and may import no package of
// this module but this one.
type DesignStep string

const (
	// DesignStepCriteria is the root issue's Verification document.
	DesignStepCriteria DesignStep = "criteria"
	// DesignStepSpec is the root issue's primary document, the one document the gate held before a
	// deployment could name a list of steps.
	DesignStepSpec DesignStep = "spec"
)

// OrSpec is step itself, and DesignStepSpec when step is empty. A fact, a request or a row built
// with no step is of the spec step: spec is the step every deployment requires — `root-issues`
// resolves to it alone, and a deployment that gates nothing still holds its row — so a reader
// that defaults asks for the row the writers write (Postgres.PutGate, which defaults the same
// way). Every place that reads a step which may be empty asks this, so the rule is written once.
func (step DesignStep) OrSpec() DesignStep {
	if step == "" {
		return DesignStepSpec
	}
	return step
}

// Valid says whether step is one of DesignSteps. The stored columns admit `decisions` as well, a
// step this refuses: the store keeps the rows an earlier release wrote of it and hands none of them
// to a reader (Postgres.GatesOf).
func (step DesignStep) Valid() bool {
	return slices.Contains(DesignSteps, step)
}

// Document is the document of its issue the step records, as a refusal or a task names it. The
// caller supplies the possessive it needs - the issue's, or the architect's own.
func (step DesignStep) Document() string {
	if step == DesignStepCriteria {
		return "Verification document"
	}
	return "primary document"
}

// StepNames is the names of steps, in their order, for a caller that joins them into a sentence or
// hands them to Dispatch. It is never nil, so a hand-off that writes JSON writes an empty list
// rather than null.
func StepNames(steps []DesignStep) []string {
	names := make([]string, len(steps))
	for i, step := range steps {
		names[i] = string(step)
	}
	return names
}

// StepWords is the step names as a refusal spells them: each quoted, the last after "or".
// Every refusal of a value that is not one of them - the `gates.design` list a config file names,
// the step list a daemon answers the controller with - says this, so no refusal spells the names
// of its own.
func StepWords() string {
	quoted := StepNames(DesignSteps)
	for i, name := range quoted {
		quoted[i] = "'" + name + "'"
	}
	return strings.Join(quoted[:len(quoted)-1], ", ") + " or " + quoted[len(quoted)-1]
}

// DesignGate records the current document version, the version a human approved, if any, with
// where Dispatch recorded that approval (ApprovedMark, zero when the read that carried it gave
// none), and the changes request the architect has been told of, if any: its document version, the
// reviewer's reason and the review's place in the issue's Dispatch event log (ToldChangesMark,
// zero the same way). A re-read of that same changes request, by a later registration or the gate
// seed, tells the architect nothing new; another review does, even at that version with that
// reason. An approval clears the told record and a changes request clears the approval, so the two
// marks never stand together: the one that is set is the gate's newest applied review
// (classify.LatestReview).
//
// A step can also stand open on an ancestor's approval rather than on a person's approval of the
// issue's own document (dispatch://INFRA-3320, R1 to R3), or wait, closed, on an ancestor's open
// approval request: Basis records either. While a basis stands, ApprovedVersion is the version the
// root registered and ApprovedMark is empty, so every reader of whether the step is open
// (GateOpen) reads it open with no rule of its own; a person's approval of an earlier version of
// the issue's own document is held apart in KeptPerson, and every reader that names a person's
// approval reads ApprovedByPerson rather than ApprovedVersion. The transitions are written once,
// in gate_basis.go (OpenOnBasis, PendOnBasis, OpenPendingBasis, CloseBasis, EndPendingBasis) and
// in classify.ApplyDesignGateEvent, and no caller sets the three fields itself.
//
// A row also records Dispatch's verdict on whether the approval of its document stands
// (dispatch://INFRA-6065, R2). It is in hash mode while Verdict is set and in version mode while
// Verdict is nil, which is every row the daemon wrote before that migration and every row a
// Dispatch that sends no digest leaves. In version mode the gate opens on an approval of its
// latest version, as above; in hash mode it opens on Dispatch's verdict for the latest version
// whatever version the approval is of, and reads closed while a newer version owes its digest
// (GateOpen, DigestOwed). ToldOpen keeps, in hash mode, the standing the daemon last told, which
// such a version leaves as it was (ToldStanding).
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

// GateVerdict is Dispatch's verdict on whether the approval of a gate's document stands for one
// version of it (dispatch://INFRA-6065, R2), as the newest fact that gave one carried it: an
// artifact.digest, a review at or above the gate's latest version in hash mode, or a read of
// Dispatch whose approval carried digest_owed false.
type GateVerdict struct {
	Version int
	Current bool
	Digest  string
	Mark    EventMark
}

// GateBasis is an ancestor's approval that a step of a root stands open on, or the ancestor's
// approval request the step waits on while Pending is set: what the root's architect registered
// (register_gate's basis) and the daemon's own time of that registration.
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

// PendingBasis is the ancestor's open approval request a step waits on: Ask is its id, which the
// request's close finds the step by (Store.GatesByPendingAsk).
type PendingBasis struct {
	Ask string
}

// PersonApproval is a person's approval of one version of an issue's own document and where
// Dispatch recorded it in that issue's event log (DesignGate.ApprovedByPerson,
// DesignGate.KeptPerson).
type PersonApproval struct {
	Version int
	Mark    EventMark
}

// SpecGate is the DesignStepSpec row of gates, nil when the issue holds none. Every reader that
// still asks one question of one gate takes this entry: a deployment resolves `root-issues` to the
// single step spec, so that row is the gate those readers mean.
func SpecGate(gates map[DesignStep]DesignGate) *DesignGate {
	gate, ok := gates[DesignStepSpec]
	if !ok {
		return nil
	}
	return &gate
}

// RootAsk is the daemon's mirror of Dispatch's state of one ask of a root, written from the ask's
// own events alone. Each part has a fence of its own, the issue's event sequence of the newest
// event that gave it, so an older event changes none of that part and the same events in any order
// leave the same row: Open is fenced by Seq (0 while no event has said whether the ask is open),
// WaitingOn by WaitingOnSeq, and ClosedBy by ClosedSeq.
//
// WaitingOn is the turn Dispatch's own rule gives the ask after its newest event that names one
// ("" when none has, which on an open ask is the person's: an ask opens on it): a reply's turn, the
// person's for a reply on a closed ask (Dispatch takes the newest reply's turn, and a reply on a
// closed ask records none, so the person's), the person's for a hand-back, and the agent's for a
// version that moved an approval request past the version handed to the person. A close names no
// turn, so a closed ask keeps it, and an ask Dispatch's settlement restores reopens on it. ClosedBy
// is who made the ask's newest close, at ClosedSeq, kept when the ask reopens: a reply on a closed
// ask says it is closed but not who closed it, so a closed row whose close has not arrived yet has
// no ClosedBy, and one reopened and closed again by such a reply shows the earlier close until the
// later one arrives. Kind (AskQuestion, AskApproval, "" until an event names a kind this daemon
// knows), Artifact (the document an approval request asks a person to approve, "" for a question)
// and ByTree (a session of the root's tree opened it) are facts of the ask, kept whatever order its
// events arrive in. A design gate's approval request is an approval row whose Artifact is the
// gate's document: the mirror needs no binding to know it. PersonAnswerSeq is the newest answer of
// the ask by a person, and PersonSeq the newest other act of a person that would answer a root
// waiting on that person (workflow's personAct); PersonActSeq is the newest of the two that does.
//
// Decline is a person's decline to answer the ask, nil where nobody declined it: the resume
// prints Dispatch's own words and the person's note from it (workflow's resumeTask), so the
// daemon keeps no copy of those words and the two packages cannot drift apart. A decline is a
// fact of the ask, kept whatever order its events arrive in, and nothing takes it off the row:
// the question was closed with no answer, and no later event of that ask says otherwise, since
// Dispatch refuses every transition of a resolved ask and its settlement restores a retracted
// ask alone.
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

// AskDecline is a person's decline to answer an ask, which Dispatch records as the resolution
// kind `declined`: Note is the person's own note ("" where they wrote none) and Words the
// sentences Dispatch wrote beside it for the asking agent (Dispatch's model.DeclineDispatchWords),
// each as Dispatch recorded it. The two are one value because they are one act: a reader asks
// whether a decline is there, not whether three fields agree. It travels whole, from the
// Dispatch event (intake's DispatchAskClosed) through the mirror row (RootAsk.Decline) to the
// task the root's architect resumes with.
type AskDecline struct {
	Note  string
	Words string
}

// The ask kinds the mirror knows (RootAsk.Kind): an ordinary question, and the approval request
// of a document (a design gate's request among them).
const (
	AskQuestion = "question"
	AskApproval = "approval"
)

// Who closed an ask (RootAsk.ClosedBy).
const (
	ClosedByPerson     = "person"
	ClosedByTree       = "tree"
	ClosedBySettlement = "settlement"
	ClosedByOther      = "other"
)

// WithHuman says whether the ask is open and waits on the person.
func (a RootAsk) WithHuman() bool { return a.Open && a.WaitingOn != "agent" }

// GateRequestOf says whether the ask is an approval request of one of gateArtifacts, the
// documents design gates of the root are registered on. A root holds one gate for each step its
// deployment gates, so a caller that means one step passes that step's document alone.
func (a RootAsk) GateRequestOf(gateArtifacts ...string) bool {
	if a.Kind != AskApproval || a.Artifact == "" {
		return false
	}
	return slices.Contains(gateArtifacts, a.Artifact)
}

// PersonActSeq is the newest act of a person on the ask that would answer a root waiting on that
// person, 0 for none: every act PersonSeq records, and an answer of the ask unless it is an
// approval request of one of gateArtifacts, the documents the root's design gates are registered
// on (none for a root with no gate), whose answer is a review that answers through its own
// artifact.* event. It reads the row's own facts and those documents as they stand, so it gives
// the same whatever order the ask's events, the gates' registrations and their reviews arrive in.
func (a RootAsk) PersonActSeq(gateArtifacts ...string) int64 {
	if a.GateRequestOf(gateArtifacts...) {
		return a.PersonSeq
	}
	return max(a.PersonSeq, a.PersonAnswerSeq)
}

// Question says whether the ask is an ordinary question (AskQuestion): an approval request, and
// an ask no event has named a kind this daemon knows of, are not.
func (a RootAsk) Question() bool { return a.Kind == AskQuestion }
