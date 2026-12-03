package texts

import (
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

// This file holds the records of the notices of a design gate and of a basis: a person's decision on
// a design-gate step, and the end of a root's step's wait on an ancestor's approval. Each is one
// record.Notice on the wire, as every notice to an architect is, so the rules of records_notice.go
// hold here too.

// GateDecision is a person's decision on a design-gate step that a notice reports: the version
// decided, who decided (a Dispatch actor, user:<login> for a person, absent where nobody decided),
// the reference of the step's document (workflow's stepRef) and when.
type GateDecision struct {
	Version int       `json:"version,omitempty"`
	Actor   string    `json:"actor,omitempty"`
	Ref     string    `json:"ref,omitempty"`
	At      time.Time `json:"at,omitzero"`
}

// ReviewMark is where Dispatch recorded a person's review that a notice reports, as the record's
// event mark encodes it (record.EventMark): the sequence of its event (seq) and Dispatch's time of
// it (at), each absent where the event or the read gave none.
type ReviewMark struct {
	Seq int64     `json:"seq,omitempty"`
	At  time.Time `json:"at,omitzero"`
}

// DesignApprovedRecord is the notice that a design-gate step opened (workflow's gateRegistered
// and applyArtifact): the decision, where Dispatch recorded the approval (Review) and the artifact
// id of the document approved (Artifact), by which the daemon asks again at the delivery whether
// the approval is still the person's word (workflow.NoticeSuperseded). With a Dispatch that sends
// a digest verdict, the gate opens on that verdict for the version it opened at whatever version
// the person approved, so the decision's version is the version the person approved, which can be
// below the version the gate opened at, and an opening that Dispatch's verdict gives with no new
// approval names the approval the gate holds and no actor (dispatch://INFRA-6065 R3 and R5). A
// step that an ancestor's approval opened (workflow's tellOpened, which builds the notice with
// openedOnBasis, dispatch://INFRA-3320 R1 and R2) names that approval in
// the decision (the version of the ancestor's document that person's approval stands for, that
// person, and the ancestor's document for the step as its reference), the ancestor, and the
// version of the root's own document the step was registered at (UnapprovedVersion), which no
// person approved.
// Its builder is workflow's DesignApprovedNotice.
type DesignApprovedRecord struct {
	NoticeHead
	GateDecision
	Review            ReviewMark `json:"review,omitzero"`
	Artifact          string     `json:"artifact,omitempty"`
	Ancestor          string     `json:"ancestor,omitempty"`
	UnapprovedVersion int        `json:"unapproved_version,omitempty"`
}

// DesignChangesRequestedRecord is the notice of a person's changes request on a design-gate step
// (workflow's tellChanges): the decision, where Dispatch recorded the review (Review) and the
// artifact id of the document it is of (Artifact), by which the daemon asks again at the delivery
// whether an approval of that document followed it (workflow.SupersedingApproval), and the
// person's reason (words, bounded at OneAct).
// Its builder is workflow's ChangesRequestedNotice.
type DesignChangesRequestedRecord struct {
	NoticeHead
	GateDecision
	Review   ReviewMark           `json:"review,omitzero"`
	Artifact string               `json:"artifact,omitempty"`
	Reason   string               `json:"reason,omitempty" texts:"words"`
	Words    map[string]WordsMeta `json:"words,omitempty"`
}

// CarriedGateOpenedRecord is the notice that a person's approval opened the gate a carried root
// brought with it (workflow's applyArtifact): the decision, whose reference names the issue whose
// document the person approved. An opening that Dispatch's verdict gives with no new approval
// names the approval the gate holds, no actor, and the version Dispatch reports that approval
// current for (CurrentFor).
// Its builder is workflow's CarriedGateOpenedNotice.
type CarriedGateOpenedRecord struct {
	NoticeHead
	GateDecision
	CurrentFor int `json:"current_for,omitempty"`
}

// BasisEnd is what ended a root's step's wait on an ancestor's approval request, or the standing
// of a step on an ancestor's approval, as the basis-ended notice and the resting-root notice of
// that end name it (workflow's basisAct): a BasisEnded word (EndedBy), and the facts of that act.
// NewerVersion is a version of the
// ancestor's document newer than the version the request asks a person to approve. OwnVersion is
// the version of the root's own document an act on it names: the version a person approved or asked
// changes on, the version of the approval Dispatch's verdict reports current, or a version newer
// than the one the step was registered at (RegisteredVersion). OwnCurrentFor is the version of the
// root's own document that Dispatch reports an approval current for (EndedByOwnVerdict).
// VerdictVersion is the version of the ancestor's document that Dispatch's verdict says the
// approval the step stood open on no longer stands for (EndedByAncestorVerdict). RequestState is
// the state a closed request was closed as. AcceptedBy, AncestorStatus and AncestorPhase say how
// the ancestor was accepted, where that ended the wait: Dispatch showed it in an accepted status,
// or the daemon records it done or in an accepted phase, or the daemon moved it into one (an
// AcceptedBy word).
type BasisEnd struct {
	EndedBy           string      `json:"ended_by,omitempty"`
	NewerVersion      int         `json:"newer_version,omitempty"`
	OwnVersion        int         `json:"own_version,omitempty"`
	OwnCurrentFor     int         `json:"own_current_for,omitempty"`
	RegisteredVersion int         `json:"registered_version,omitempty"`
	VerdictVersion    int         `json:"verdict_version,omitempty"`
	RequestState      string      `json:"request_state,omitempty"`
	AcceptedBy        string      `json:"accepted_by,omitempty"`
	AncestorStatus    string      `json:"ancestor_status,omitempty"`
	AncestorPhase     phase.Phase `json:"ancestor_phase,omitempty"`
}

// The words of what ended a step's wait on an ancestor's approval request (BasisEnd.EndedBy).
const (
	// EndedByNewerVersion is a version of the ancestor's document newer than the one the request
	// asks a person to approve (NewerVersion).
	EndedByNewerVersion = "newer-version"
	// EndedByApprovedByNoPerson is an approval of the version by an actor who is no person.
	EndedByApprovedByNoPerson = "approved-by-no-person"
	// EndedByChangesRequested is a person's changes request on the version.
	EndedByChangesRequested = "changes-requested"
	// EndedByRequestClosed is the request closed with no approval of the version (RequestState).
	EndedByRequestClosed = "request-closed"
	// EndedByAncestorAccepted is the ancestor accepted (AcceptedBy).
	EndedByAncestorAccepted = "ancestor-accepted"
	// EndedByAncestorUnlabelled is the ancestor no longer carrying the legion label.
	EndedByAncestorUnlabelled = "ancestor-unlabelled"
	// EndedByOwnApproved is a person's approval of the root's own document (OwnVersion), which
	// opened the step.
	EndedByOwnApproved = "own-approved"
	// EndedByOwnChangesRequested is a person's changes request on the root's own document.
	EndedByOwnChangesRequested = "own-changes-requested"
	// EndedByOwnVerdict is Dispatch's verdict that the approval of the root's own document
	// (OwnVersion, absent where no person's approval is recorded) stands for the version
	// OwnCurrentFor, which opened the step on it.
	EndedByOwnVerdict = "own-verdict"
	// EndedByOwnNewerVersion is a version of the root's own document newer than the one the step
	// was registered at (RegisteredVersion), once Dispatch's digest settled it (OwnVersion).
	EndedByOwnNewerVersion = "own-newer-version"
	// EndedByAncestorVerdict is Dispatch's verdict that the approval of the ancestor's document
	// that the step stood open on no longer stands for the ancestor's document's version
	// VerdictVersion: the step no longer stands open on it.
	EndedByAncestorVerdict = "ancestor-verdict"
	// EndedByRegisteredAgain is the root's registration of its step again with no basis on the
	// ancestor, which only the resting-root notice tells: the root's own architect made it.
	EndedByRegisteredAgain = "registered-again"
)

// The words of how an ancestor was accepted (BasisEnd.AcceptedBy): Dispatch shows it in an
// accepted status (AncestorStatus); the daemon records it done (AncestorStatus) or in an accepted
// phase (AncestorPhase); or the daemon moved it into retro or merging (AncestorPhase).
const (
	AcceptedByDispatch = "dispatch"
	AcceptedByRecord   = "record"
	AcceptedByMove     = "move"
)

// BasisEndedRecord is the notice to a root's architect that its step's wait on an ancestor's
// approval request ended without opening the step (workflow's tellPendingEnded, which builds the
// notice with endedNotice), or that Dispatch's verdict closed a step that stood open on the
// ancestor's approval (EndedByAncestorVerdict, workflow's endOpenBasis): the version of
// the ancestor's document the request asks a person to approve, or the approval stood for
// (Version), who made the act that ended it (Actor, absent for Dispatch's verdict), the ancestor's
// document for the step (Ref, a dispatch:// link), the ancestor, the request (Ask, absent for a step
// that stood open), what ended the wait (BasisEnd), and the person's words of a changes request
// that ended it, by that person, bounded at OneAct. The step stays closed, registered on the root's
// own document with no basis, or, for an ended standing, on the person's own approval of its own
// document where it kept one: that is the architect's prompt's.
type BasisEndedRecord struct {
	NoticeHead
	GateDecision
	Ancestor string `json:"ancestor"`
	Ask      string `json:"ask,omitempty"`
	BasisEnd
	Reason string               `json:"reason,omitempty" texts:"words"`
	Words  map[string]WordsMeta `json:"words,omitempty"`
}

// BasisChangesRequestedRecord is the notice of a person's changes request on the version of an
// ancestor's document that a root's step stands open on (the version the ancestor's approval
// stands for), made after the approval the step opened on (workflow's tellBasisChanges, which
// builds it with BasisChangesNotice): to the root's architect, keyed by the root, and to the
// ancestor's architect, keyed by the ancestor. It names the version (Version), the person (Actor),
// the ancestor's document for the step (Ref, a dispatch:// link) and Dispatch's time of the review
// (At), Dispatch's mark of the review and the document reviewed (Review, Artifact), the ancestor
// and the root (RestingRoot), the ancestor's requirements the root's checks serve (Serves, on the
// ancestor's copy), and the person's reason, by that person, bounded at OneAct, where the read
// gave one. The step stays open.
type BasisChangesRequestedRecord struct {
	NoticeHead
	GateDecision
	Review      ReviewMark           `json:"review,omitzero"`
	Artifact    string               `json:"artifact,omitempty"`
	Ancestor    string               `json:"ancestor"`
	RestingRoot string               `json:"resting_root"`
	Serves      []string             `json:"serves,omitempty"`
	Reason      string               `json:"reason,omitempty" texts:"words"`
	Words       map[string]WordsMeta `json:"words,omitempty"`
}

// RestingRootRecord is the notice to the architect that owns an ancestor of an event of a root
// whose design-gate step rests on, or waits on, the ancestor's approval (workflow's
// tellRestingRoot, which builds it with restingRootNotice, as ChangesRequestEndedNotices does): the
// event (Change, a Resting word), the root (RestingRoot) and its steps that
// rest there (Steps), the version of the ancestor's document the step rests or waits on (Version:
// for a step standing open, the version the ancestor's approval stands for)
// and that document (Ref, a dispatch:// link), the request a pending step waits on (Ask), the
// root's status where it left the workflow (Status), the ancestor's requirements the root's checks
// serve (Serves, absent where the daemon records none), and, for the end of a wait, what ended it
// (BasisEnd, Actor) with the person's words of a changes request. The holds the root puts on the
// ancestor's sign-off, close and retro are the architect's prompt's.
type RestingRootRecord struct {
	NoticeHead
	Change      string   `json:"change"`
	RestingRoot string   `json:"resting_root"`
	Steps       []string `json:"steps"`
	GateDecision
	Ask    string   `json:"ask,omitempty"`
	Status string   `json:"status,omitempty"`
	Serves []string `json:"serves,omitempty"`
	BasisEnd
	Reason string               `json:"reason,omitempty" texts:"words"`
	Words  map[string]WordsMeta `json:"words,omitempty"`
}
