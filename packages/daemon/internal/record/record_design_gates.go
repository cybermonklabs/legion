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
// this module but this one (TestClassifyImportsArePure in internal/textcheck, which reads
// internal/classify's source).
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

// Document is the document of its issue the step records, as a refusal or a task names it: the
// words the architect's own guide uses for the steps (skill://legion-architect/references/
// design-gate.md, "Which steps are gated"). The caller supplies the possessive it needs - the
// issue's, or the architect's own.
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
	Issue string
	// Step is the document of Issue this gate holds, and the second half of the record's key: one
	// issue holds one gate for each step its deployment gates.
	Step               DesignStep
	ArtifactID         string
	LatestVersion      int
	ApprovedVersion    *int
	ApprovedMark       EventMark
	ToldChangesVersion *int
	ToldChangesReason  string
	ToldChangesMark    EventMark
	// EverOpened records that the step has not held the tree's first release in this generation
	// of the issue: the gate's document version was approved at some point, by a human or by the
	// ancestor's approval a basis opened it on, whether or not the gate stands open now, or the
	// step joined the tree after that release — a Verification document its architect registered
	// as criteria once the spec had opened the tree (workflow's gateRegistered), which that
	// release never waited on. Nothing else remembers it: classify.DesignGateOpen is
	// point-in-time, reading the approval against LatestVersion as both stand, and a changes
	// request clears ApprovedVersion, so a gate that opened and was sent back reads exactly like
	// one that never opened. Under the children-first rule a root stays at admitted while its
	// children run, which is the state the later rule must tell from a root still waiting for its
	// first approval. It lives on the gate row rather than on the issue because a re-admission's
	// clear deletes the gate (Store.ClearTreeGeneration), and a re-admitted root's architect
	// writes its spec again: the mark belongs to the generation whose release it records.
	EverOpened bool
	// Basis is the ancestor's approval the step stands open on (OnBasis), or, while its Pending is
	// set, the ancestor's approval request the step waits on with the step closed
	// (PendingOnBasis). It is nil for a step no basis opened or waits on, which is every step
	// registered without one, and for a step whose basis has ended.
	Basis *GateBasis
	// KeptPerson is a person's approval of an earlier version of the issue's own document, held
	// apart while a basis stands, so no reader shows that person's review beside a version they
	// did not approve. It is what the step falls back to when the basis ends (CloseBasis), and nil
	// whenever no basis stands.
	KeptPerson *PersonApproval
	// RestsOn is every ancestor a basis has opened this step on in this generation, in the order
	// the bases first opened it, nil for a step no basis has opened: each ancestor's sign-off waits
	// on the issue from then until the generation ends, whether the step is open or closed later
	// (R8), so a root that rests on a far ancestor and then registers on a nearer one rests on
	// both. Only a re-admission takes them away, by clearing the generation's rows, and
	// Store.PutGate keeps each one written. A step pending on an ancestor rests on that ancestor
	// through its basis instead, and stops resting on it when the wait ends without opening
	// (RestsOnIssue).
	RestsOn []string
	// BasisMoves is how many times the step's basis has moved in this generation: a basis set on a
	// step that had none, a change of the ancestor, its document, the version or the request a
	// pending basis waits on (an opening on the person's answer included), and the end of a basis.
	// Store.PutGate counts each write that makes such a move and no other, and a write never sets
	// it; a re-admission clears it with the generation's rows. It is the row's own reading of
	// whether its basis has moved, which a register_gate fact's id names (api's gateRegister), so a
	// call made again over a step whose basis a registration moved since is a fact of its own, and
	// one made again over a step whose basis its first attempt left as it was is not. It is no count
	// of changes requests: a person's changes request on the basis document moves no basis (R3).
	BasisMoves int
	// Verdict is Dispatch's verdict on the approval of the document (GateVerdict): nil while the
	// row is in version mode, set while it is in hash mode. The transition function moves a row
	// between the two modes on what each fact carries.
	Verdict *GateVerdict
	// ApprovedDigest is the approved_sha256 an artifact.digest named for the approval the row
	// holds, "" where none did. It is for a reader only: the daemon decides nothing from it, and
	// Store.PutGate writes it only with an approval.
	ApprovedDigest string
	// ToldOpen is, in hash mode, whether the step read open when the daemon last told the tree's
	// standing (Departure D1 of dispatch://INFRA-6065): a version that owes its digest leaves it
	// as it was, so a fill window tells nothing. It is nil in version mode, where the told
	// standing is GateOpen, and Store.PutGate writes it only with a verdict (ToldStanding).
	ToldOpen *bool
	// Carried says the row is a copy the re-admission's carry brought from an old root's gate
	// (admit's carriedGate, Departure D3), on the old root's document, whose events arrive keyed
	// by that root; false on every step registered on the issue's own document. The migration
	// that added it marked each copy it found by the hand-over that carried it.
	Carried bool
}

// GateVerdict is Dispatch's verdict on whether the approval of a gate's document stands for one
// version of it (dispatch://INFRA-6065, R2), as the newest fact that gave one carried it: an
// artifact.digest, a review at or above the gate's latest version in hash mode, or a read of
// Dispatch whose approval carried digest_owed false.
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

// GateBasis is an ancestor's approval that a step of a root stands open on, or the ancestor's
// approval request the step waits on while Pending is set: what the root's architect registered
// (register_gate's basis) and the daemon's own time of that registration.
type GateBasis struct {
	// Issue is the ancestor, and ArtifactID its primary document.
	Issue      string
	ArtifactID string
	// Version is the ancestor's latest version when the root registered, whose approval by a
	// person Dispatch reported standing for it (dispatch.Approval.Stands): the version that person
	// approved, or, with a Dispatch that sends a digest verdict, a later version Dispatch reported
	// that approval current for (dispatch://INFRA-6065, R5), so it names no version a person
	// approved. While pending, it is the version the open request asks a person to approve.
	Version int
	// Approval is where Dispatch recorded the person's approval that stands for Version in the
	// ancestor's own event log, and Approver who gave it as Dispatch names an actor
	// (`user:<login>`). Both are zero while the basis is pending. The mark is a place in another
	// issue's log than the root's own reviews, so no rule compares the two (classify.LatestReview
	// reads KeptPerson instead).
	Approval EventMark
	Approver string
	// Serves is the ancestor's requirement references the root's checks serve, as the
	// registration named them (`dispatch://<KEY>/spec#b-<id>@v<N>`); nil for none.
	Serves []string
	// Reason is the architect's reason for the registration, and Session the architect session
	// that made it.
	Reason  string
	Session string
	// RegisteredAt is the daemon's own time of the registration: the moment the waiting line
	// takes for a step a basis opened (TreeGate.OpenedAt). A registration of the same step again on
	// the same basis, standing open or pending on the same request at the same version, keeps the
	// first one's time, so that moment does not move (workflow's registeredBasis). It is never zero
	// (Store.PutGate refuses a basis without it).
	RegisteredAt time.Time
	// RootVersion is the version of the issue's own document the registration stood at
	// (Departure D2 of dispatch://INFRA-6065): the latest version the gate held when the basis
	// was set (OpenOnBasis, PendOnBasis), or, for a pending basis a person's approval of the
	// request opened (OpenPendingBasis), the version that pending registration stood at. A
	// version of that document that owes its digest raises the gate's LatestVersion and leaves
	// the basis, so nothing else on a pending row keeps it; a step open on the basis keeps it as
	// its ApprovedVersion too, which is where RegisteredRootVersion reads it for such a
	// step. It is 0 on a basis written before the migration that added it.
	RootVersion int
	// Pending is the open approval request the step waits on, nil for a basis that stands.
	Pending *PendingBasis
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
