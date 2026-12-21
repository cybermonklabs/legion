package record

import (
	"slices"
	"strings"
	"time"
)

// DesignStep names a design document. It lives in record so the pure classifiers can use it
// without importing deployment configuration.
type DesignStep string

const (
	// DesignStepCriteria is the root issue's Verification document.
	DesignStepCriteria DesignStep = "criteria"
	// DesignStepSpec is the issue's primary document.
	DesignStepSpec DesignStep = "spec"
)

// OrSpec treats an empty step in a stored record as the primary document.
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

// DesignGate is a legacy document-approval row, kept for readers of recorded reviews and
// notices. It does not start or hold work. ApprovedByPerson distinguishes a person's review
// of the issue's document from an inherited approval stored in the same row.
type DesignGate struct {
	Issue string
	// Step and Issue form the stored row's key.
	Step               DesignStep
	ArtifactID         string
	LatestVersion      int
	ApprovedVersion    *int
	ApprovedMark       EventMark
	ToldChangesVersion *int
	ToldChangesReason  string
	ToldChangesMark    EventMark
	// EverOpened can be true even when a later review cleared ApprovedVersion.
	EverOpened bool
	// Basis records an ancestor's approval or an open request, not a person's review of this document.
	Basis *GateBasis
	// KeptPerson preserves the person's review while ApprovedVersion refers to the legacy basis.
	KeptPerson *PersonApproval
	// RestsOn lists the ancestors whose approvals opened this step during the recorded generation.
	RestsOn []string
	// BasisMoves counts changes of the basis or its pending request, not changes requests.
	BasisMoves int
	// Verdict is nil in a version-only row.
	Verdict *GateVerdict
	// ApprovedDigest is diagnostic; it does not decide whether approval stands.
	ApprovedDigest string
	// ToldOpen preserves the announced standing while the latest version owes its digest.
	ToldOpen *bool
	// Carried identifies a legacy copy of an old root's row; its document and reviews belong to that root.
	Carried bool
}

// GateVerdict records Dispatch's judgment for one document version, which may differ from the
// version the person approved.
type GateVerdict struct {
	// Version is the newest version of the document Dispatch gave a verdict for
	// (design_gates.latest_digest_version). Below the gate's LatestVersion, the newer version
	// owes its digest (DigestOwed).
	Version int
	// Current is that verdict: whether the approval stands for Version
	// (design_gates.approval_current).
	Current bool
	// Digest is Version's content_sha256 where the fact named it, "" otherwise
	// (design_gates.latest_digest). It is for a reader only: the daemon decides nothing from it.
	Digest string
	// Mark is where the fact that gave the verdict stands in Dispatch's order
	// (design_gates.latest_digest_seq and latest_digest_at): the digest event's own mark, the
	// review's, or a read's verdict mark.
	Mark EventMark
}

// GateBasis is the ancestor record stored on a legacy design gate. A pending basis names
// an approval request rather than an approval.
type GateBasis struct {
	// Issue is the ancestor, and ArtifactID its primary document.
	Issue      string
	ArtifactID string
	// Version is the ancestor's version named by the basis, not necessarily the version the person approved.
	Version int
	// Approval is ordered in the ancestor's Dispatch event log, not in the root's. It and
	// Approver are empty on a pending request.
	Approval EventMark
	Approver string
	// Serves identifies pinned ancestor requirements checked by the root.
	Serves []string
	// Reason and Session identify the architect's recorded basis request.
	Reason  string
	Session string
	// RegisteredAt is the daemon's time of the first registration of this basis.
	RegisteredAt time.Time
	// RootVersion pins the root's document independently of later updates to LatestVersion.
	RootVersion int
	// Pending is nil for an approved basis.
	Pending *PendingBasis
}

// PendingBasis names the ancestor's open approval request in a legacy row.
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

// SpecGate reads the primary document's legacy row.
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

// The ask kinds the mirror knows.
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

// GateRequestOf matches an approval request against the documents supplied by the caller.
func (a RootAsk) GateRequestOf(gateArtifacts ...string) bool {
	if a.Kind != AskApproval || a.Artifact == "" {
		return false
	}
	return slices.Contains(gateArtifacts, a.Artifact)
}

// PersonActSeq treats the artifact review as the answer for a matched approval request,
// because Dispatch publishes the review separately from the ask's resolution.
func (a RootAsk) PersonActSeq(gateArtifacts ...string) int64 {
	if a.GateRequestOf(gateArtifacts...) {
		return a.PersonSeq
	}
	return max(a.PersonSeq, a.PersonAnswerSeq)
}

// Question says whether the ask is an ordinary question (AskQuestion): an approval request, and
// an ask no event has named a kind this daemon knows of, are not.
func (a RootAsk) Question() bool { return a.Kind == AskQuestion }
