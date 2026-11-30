package texts

import (
	"encoding/json"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// This file holds the records of the notices to the architect that owns an issue. A notice stays
// one record.Notice on the wire, so the json name of each field is a key of record.Notice, and a
// key has one Go type in every notice record. A key keeps the shape its readers take. A nested
// shape (the failure, the catch-up) is declared here, and record either names it as an alias
// (record.NoticeFailure) or keeps a copy of the same shape (record.CatchUp).
//
// A field that holds another author's words is a string with the struct tag texts:"words". A
// record with such a field declares the words key, the payload's words object, which names each
// words field that is set by its path (WordsPaths) with its author and its time.

// NoticeFailure is why a claim failed, as the notices of that failure name it
// (record.NoticeFailure is this type): the one word the site that failed the claim
// chose, the sentence beside it, the four counts against their limits, and what the runtime and the
// launcher last said of the claim's death and its start.
type NoticeFailure struct {
	Cause          string        `json:"cause"`
	Detail         string        `json:"detail,omitempty"`
	LaunchFailures FailureBudget `json:"launchFailures"`
	Deaths         FailureBudget `json:"deaths"`
	PromptFailures FailureBudget `json:"promptFailures"`
	PromptRetires  FailureBudget `json:"promptRetires"`
	Death          string        `json:"death,omitempty"`
	StartFailure   string        `json:"startFailure,omitempty"`
}

// FailureBudget is one count of a failed claim beside the limit it is measured against
// (record.FailureBudget is this type).
type FailureBudget struct {
	Count int `json:"count"`
	Limit int `json:"limit"`
}

// PhaseFinishedRecord is the notice that a phase ended (workflow's NoticeFor): the role whose
// phase ended, the phase, the phase the issue moved to, the worker's summary (words, bounded at
// Summary) with the handoff's reference (its phase word, its version and its commit), and the
// tester's verdict. A worker's own move back says so (MovedBack), since its words may be none and
// a completion that moves the issue to an earlier phase (a tester's fail, a review's request for
// changes) names the same phases; it gives its words, where it gave any, in reason, by that role.
type PhaseFinishedRecord struct {
	NoticeHead
	Role           claim.Role           `json:"role,omitempty"`
	Phase          phase.Phase          `json:"phase,omitempty"`
	To             phase.Phase          `json:"to,omitempty"`
	MovedBack      bool                 `json:"moved_back,omitempty"`
	Summary        string               `json:"summary,omitempty" texts:"words"`
	Verdict        string               `json:"verdict,omitempty"`
	HandoffPhase   string               `json:"handoff_phase,omitempty"`
	HandoffVersion int                  `json:"handoff_version,omitempty"`
	HandoffCommit  string               `json:"handoff_commit,omitempty"`
	Reason         string               `json:"reason,omitempty" texts:"words"`
	Words          map[string]WordsMeta `json:"words,omitempty"`
}

// WorkerDiedRecord is the notice that a role's claim failed (workflow's claimFailed): the role,
// the issue's phase, the phase the issue works where the role does not work it (Working), the
// look of a production check that lost its checking role, and why the claim failed.
//
// A role that does not work the issue's phase also says that nothing is held (NothingHeld): its
// failure holds no phase, so the phase runs on and nothing waits on the architect's
// retry_or_escalate. dispatch://INFRA-2009's R5 keeps the reason main's notice built, which said so
// ("the %s does not work %s's phase %s; nothing is held"), and R8 of dispatch://INFRA-3686 keeps
// it as a field.
//
// Failure is the failure record, where the daemon recorded the failure's cause. Detail is the
// sentence the failing site wrote, where the notice carries no failure record (the tree
// architect's own notice, and a notice whose failure recorded no cause): on one line, cut where it
// is longer than the bound of a pod end, which DetailCut marks. PodEnd is the pod end that the
// claim's process was last found to have died of (an eviction, above all), as the runtime read it
// off the pod. Death is the first line of the runtime's account of the process's death, where the
// notice carries no failure record, the claim failed because its process died, and no pod end
// was read: cut where it is longer than the same bound, which DeathCut marks.
//
// A claim that does not start again by itself (NoStartOfItsOwn: one that failed on a refusal no
// start of the daemon's own gets past) says so. The look of a production check that lost its
// checking role says whether that look ended (LookEnded), and the checking role's notice says how
// the check closed (ClosedAs) or, while it is open, the looks that failed (FailedLooks), whether
// the retry has one attempt left of the budget the failure spent (OneAttemptLeft), and the look
// that retries (RetryLook) and when (RetryAt), or that the retry comes at the check's bound
// (RetryAtBound, at RetryAt). A worker whose claim failed while a merge forward was owed of it
// names the merge forward's base and head (OwedMergeBase, OwedMergeHead), and the worker that
// merge forward holds (MergeForwardHold). The failure of the claim of an issue's own architect while
// the issue stands at its acceptance, which is that architect's own step and which no phase start
// follows while the issue waits, says what the daemon did about it (OwnerRestart, OwnerRestartNow
// or OwnerRestartQueued): it starts the claim again at once, or a start of it was queued already.
// A notice with no OwnerRestart is of a claim that no start of the daemon's own brings back
// (NoStartOfItsOwn) or, for a child's own architect away from its acceptance, one the daemon
// starts again at the child's next phase start. The same notice of the architect of a tree's
// root, which reaches the controller, names it the same way.
// Its builder is workflow's WorkerDied.
type WorkerDiedRecord struct {
	NoticeHead
	Role             claim.Role     `json:"role,omitempty"`
	Phase            phase.Phase    `json:"phase,omitempty"`
	Working          phase.Phase    `json:"working,omitempty"`
	NothingHeld      bool           `json:"nothing_held,omitempty"`
	Look             int            `json:"look,omitempty"`
	LookEnded        bool           `json:"look_ended,omitempty"`
	Failure          *NoticeFailure `json:"failure,omitempty"`
	Detail           string         `json:"detail,omitempty"`
	DetailCut        bool           `json:"detail_cut,omitempty"`
	PodEnd           string         `json:"pod_end,omitempty"`
	Death            string         `json:"death,omitempty"`
	DeathCut         bool           `json:"death_cut,omitempty"`
	NoStartOfItsOwn  bool           `json:"no_start_of_its_own,omitempty"`
	ClosedAs         string         `json:"closed_as,omitempty"`
	FailedLooks      int            `json:"failed_looks,omitempty"`
	OneAttemptLeft   bool           `json:"one_attempt_left,omitempty"`
	RetryLook        int            `json:"retry_look,omitempty"`
	RetryAt          time.Time      `json:"retry_at,omitzero"`
	RetryAtBound     bool           `json:"retry_at_bound,omitempty"`
	OwedMergeBase    string         `json:"owed_merge_base,omitempty"`
	OwedMergeHead    string         `json:"owed_merge_head,omitempty"`
	MergeForwardHold claim.Role     `json:"merge_forward_hold,omitempty"`
	OwnerRestart     string         `json:"owner_restart,omitempty"`
}

// The words of what became of a stalled process (WorkerStalledRecord.Stop).
const (
	StopStopped     = "stopped"
	StopUnconfirmed = "unconfirmed"
	StopNotMade     = "not-made"
)

// The words of what the daemon did about the failed claim of an issue's own architect at the issue's
// acceptance (WorkerDiedRecord.OwnerRestart): it started the claim again at once, or a start of the
// claim was queued already, which stands for the restart.
const (
	OwnerRestartNow    = "now"
	OwnerRestartQueued = "queued"
)

// WorkerStalledRecord is the notice of the stall backstop (the daemon's stallBackstopRecord): the
// role, when its agent last stepped and for how long it has been silent, the bound the deployment
// gives the role (worker_stall_backstop_hours), when the turn began, the last call the daemon saw
// (its tool, its id, when it started and when it ended), how the backstop's recovery ended (a
// supervise.ProcessEnd word), when a queued launch is due, what became of the stalled process (one
// of the Stop words) and the launch failures the replacement charged.
type WorkerStalledRecord struct {
	NoticeHead
	Role           claim.Role `json:"role,omitempty"`
	LastStep       time.Time  `json:"last_step"`
	SilentFor      string     `json:"silent_for"`
	Bound          string     `json:"bound,omitempty"`
	TurnStarted    time.Time  `json:"turn_started,omitzero"`
	CallTool       string     `json:"call_tool,omitempty"`
	CallID         string     `json:"call_id,omitempty"`
	CallStarted    time.Time  `json:"call_started,omitzero"`
	CallEnded      time.Time  `json:"call_ended,omitzero"`
	End            string     `json:"end"`
	WakeDue        time.Time  `json:"wake_due,omitzero"`
	Stop           string     `json:"stop,omitempty"`
	LaunchFailures int        `json:"launch_failures,omitempty"`
}

// The words of the start a worker-silent notice says the daemon wrote (WorkerSilentRecord.Sent):
// the owed entry, the phase's task, or none, for a worker whose issue the daemon released to wait
// on another issue (ReleasedForWait), which the first sweep after the issue holds a slot again
// sends its phase's task if it is still quiet.
const (
	SentOwedEntry = "owed-entry"
	SentPhaseTask = "phase-task"
	SentNone      = "none"
)

// WorkerSilentRecord is the notice of a phase worker that nothing will prompt (workflow's
// repairSilence): the role, the phase, when its agent last stepped and for how long it has been
// silent, the bound (worker_silence_minutes), the start the daemon wrote (one of the Sent words),
// the phase entry the phase row names and the entry the claim was last given, and whether the
// daemon released the issue to wait on another issue (ReleasedForWait), whose silence is read
// against WaitSilenceBound and sent no start.
// Its builders are workflow's WorkerSilentNotice and, for the worker of an issue the daemon
// released to wait on another issue, WorkerSilentWaitNotice.
type WorkerSilentRecord struct {
	NoticeHead
	Role            claim.Role  `json:"role,omitempty"`
	Phase           phase.Phase `json:"phase,omitempty"`
	LastStep        time.Time   `json:"last_step"`
	SilentFor       string      `json:"silent_for"`
	Bound           string      `json:"bound,omitempty"`
	Sent            string      `json:"sent"`
	Entry           int64       `json:"entry,omitempty"`
	Given           int64       `json:"given,omitempty"`
	ReleasedForWait bool        `json:"released_for_wait,omitempty"`
}

// WorkerBackgroundStalledRecord is the notice of a phase worker that waits on background work of
// its own past its bound (workflow's workerBackgroundStalled), or of a phase task whose adoption
// waits on background work that a live claim of the issue reports (the daemon's
// adoptionBackgroundStalled): the role, the phase, each kind of work the session reported, when
// it reported it, how long the report has stood, and, for a worker, the bound
// (worker_background_hours). A task's adoption has no bound; it names the task that cannot adopt
// (Adopting), the claim it waits for, whose role Role is (Claim), and the claim whose session
// reports the work (Holder), which can be the waiting claim itself. The notice releases neither
// hold. What the architect does with it is its prompt's.
// Its builders are workflow's WorkerBackgroundNotice and the daemon's adoptionBackgroundStalled.
type WorkerBackgroundStalledRecord struct {
	NoticeHead
	Role       claim.Role  `json:"role,omitempty"`
	Phase      phase.Phase `json:"phase,omitempty"`
	Work       []string    `json:"work,omitempty"`
	ReportedAt time.Time   `json:"reported_at"`
	StoodFor   string      `json:"stood_for"`
	Bound      string      `json:"bound,omitempty"`
	Adopting   string      `json:"adopting,omitempty"`
	Claim      claim.Token `json:"claim,omitempty"`
	Holder     claim.Token `json:"holder,omitempty"`
}

// HeldRecord is the notice of an issue's hold (workflow's claimFailed, retryOrEscalate and
// HeldNotice): the role, the phase the hold came from, what held it (a Hold word, which the
// urgency rule reads), the hold's reason word (escalated for an escalation, which both agents'
// texts branch on), the architect's own words for its escalation, and why the claim failed.
// Its builders are workflow's HeldFailureNotice and HeldEscalationNotice.
type HeldRecord struct {
	NoticeHead
	Role       claim.Role           `json:"role,omitempty"`
	Phase      phase.Phase          `json:"phase,omitempty"`
	Hold       string               `json:"hold"`
	Reason     string               `json:"reason,omitempty"`
	Escalation string               `json:"escalation,omitempty" texts:"words"`
	Failure    *NoticeFailure       `json:"failure,omitempty"`
	Words      map[string]WordsMeta `json:"words,omitempty"`
}

// PRBlockedRecord is the notice that an issue reached the review round cap (workflow's
// recordRound): the cap, the rounds counted and the conflict rounds not counted, 0 included, since
// dispatch://INFRA-1442's R5 has the notice name how many conflict rounds were not counted, as
// main's cap message did on every cap ("%d conflict rounds not counted"), and, where the request
// for changes that reached the cap moved the issue into awaiting_children, the open Dispatch
// children that hold the implementing start, so no implementing round started (Children), as
// main's cap message named them (dispatch://INFRA-3320 R10).
// Its builder is workflow's PRBlockedNotice.
type PRBlockedRecord struct {
	NoticeHead
	Cap            int              `json:"cap"`
	Counted        int              `json:"counted"`
	ConflictRounds int              `json:"conflict_rounds"`
	Children       []OpenChildFacts `json:"children,omitempty"`
}

// PRMergedRecord is the notice that an issue's pull request merged (workflow's merged and
// closeMergedTelling): the pull request, the phase the issue stood in where it was not merging,
// and each issue the close waits for. A notice whose close waits (WaitingFor) tells the architect
// to end a child, so it keeps, word for word as main's notice gave them, the two texts
// dispatch://INFRA-3178's R6 has such a notice say, which R8 of dispatch://INFRA-3686 keeps:
// record.StatusNotTakenYet (StatusNotTakenYet) and the eight things of record.EndChildRule
// (EndChildRule). A notice of a merge that closed the issue or found it out of merging tells the
// architect to end nothing and carries neither.
// Its builder is workflow's PRMergedNotice.
type PRMergedRecord struct {
	NoticeHead
	PullRequest       string      `json:"pull_request"`
	Phase             phase.Phase `json:"phase,omitempty"`
	WaitingFor        []string    `json:"waiting_for,omitempty"`
	StatusNotTakenYet string      `json:"status_not_taken_yet,omitempty"`
	EndChildRule      string      `json:"end_child_rule,omitempty"`
}

// PRClosedUnmergedRecord is the notice that an issue's pull request closed without merging
// (workflow's closed): the pull request and the issue's phase.
// Its builder is workflow's PRClosedUnmergedNotice.
type PRClosedUnmergedRecord struct {
	NoticeHead
	PullRequest string      `json:"pull_request"`
	Phase       phase.Phase `json:"phase,omitempty"`
}

// PullRequestMissingRecord is the notice that the implementer completed and GitHub shows no open
// pull request on its branch (workflow's pullRequestMissing): the handoff commit, the repository
// and the branch.
// Its builder is workflow's PullRequestMissingNotice.
type PullRequestMissingRecord struct {
	NoticeHead
	HandoffCommit string `json:"handoff_commit,omitempty"`
	Repo          string `json:"repo"`
	Branch        string `json:"branch"`
}

// The words of what Dispatch refused (MessageRefusedRecord.Refused).
const (
	RefusedMessage = "message"
	RefusedStatus  = "status"
)

// ByDaemon is the author a text names for words that are the daemon's own: the words object of a
// message-refused notice, for a first line that is the daemon's own text
// (MessageRefusedRecord.Begins), and the reason block of an item of news, the daemon's sentence of
// a read of Dispatch it gave up on, which quotes Dispatch's error (workflow's dispatchReason).
const ByDaemon = "daemon"

// BeforeFirstPhase is what a message-refused notice's refused_close says: the refused line is the
// close its architect made of the issue before its first phase (MessageRefusedRecord.RefusedClose).
const BeforeFirstPhase = "before_first_phase"

// MessageRefusedRecord is the notice of a Dispatch write the daemon could not make (the daemon's
// messagePostRefused and statusWriteRefused): what Dispatch refused (one of the Refused words) and
// its answer. A refused message gives its length and how its first line begins. A refused status
// write gives the status, whether the status is set, whether the reason posted beside it is on the
// issue, and, where it is not, the reason's length and how its first line begins. The length, like
// every count of carried words (Carry), is in UTF-16 units, as Dispatch counts a body. A line ends
// at a line feed, or at a carriage return and a line feed, and neither is part of it. Two bodies
// open with the daemon's own sentence and go on with another author's words: a worker's backward
// move, whose move and asker the sentence states, and a close before the issue's first phase,
// whose words are the architect's. Of such a body the record gives the daemon's sentence as a
// field, RefusedMove (the move, "<from>-<to>") or RefusedClose (BeforeFirstPhase), and the first
// line of the other author's words alone in Begins: those words begin at their first line that
// holds a character other than white space, since the lines of white space alone they open with,
// as the line endings they end with, are no words.
// Every other first line, such a sentence with no words after it among them, is the daemon's own,
// and Begins gives it whole. A first line that is empty gives no Begins: FirstLineEmpty says so,
// as main's notice said the body begins "". Begins is a words field, which the words object names
// with its author, the role whose words it holds (the asker of the move, the architect of the
// close) or ByDaemon for the daemon's own text, with the time the daemon queued the write, and,
// where the words go on past what Begins holds, with the count of the rest (rest): every unit of
// those words after Begins, the lines after the first among them, so the count is 0 only where
// Begins holds the words whole. The line endings the words end with are no words, and the count
// leaves them out. Begins holds the first line's head and nothing else, cut where it parts none of
// these as its writer wrote them (the daemon's wholeCharacters): a letter and the combining marks
// after it, by Go's own Unicode tables, an emoji and its skin-tone modifier, the characters a zero
// width joiner joins, the two regional indicators of a flag, the jamo of one Hangul syllable,
// unless the line's first character alone runs past the bound. Two characters UAX #29 keeps whole
// it can part: a prepended concatenation mark or a reph and the character after it (GB9b), and
// the consonants of an Indic conjunct with no joiner between them (GB9c).
type MessageRefusedRecord struct {
	NoticeHead
	Refused        string               `json:"refused"`
	DispatchAnswer string               `json:"dispatch_answer"`
	Length         int                  `json:"length,omitempty"`
	RefusedMove    string               `json:"refused_move,omitempty"`
	RefusedClose   string               `json:"refused_close,omitempty"`
	FirstLineEmpty bool                 `json:"first_line_empty,omitempty"`
	Begins         string               `json:"begins,omitempty" texts:"words"`
	Status         string               `json:"status,omitempty"`
	StatusSet      *bool                `json:"status_set,omitempty"`
	ReasonPosted   *bool                `json:"reason_posted,omitempty"`
	Words          map[string]WordsMeta `json:"words,omitempty"`
}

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
// event mark encodes it (record.EventMark): the sequence of its event and Dispatch's time of it,
// each zero where the event or the read gave none.
type ReviewMark struct {
	Seq int64
	At  time.Time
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

// ChildClosedRecord is the notice that a child is done (workflow's leave and closeMerged). The
// issue is the child. A child that left the workflow done (leave) names what it leaves behind
// (LeftBehind); a child of a lingering tree that closed at its merge (closeMerged) names nothing
// more.
// Its builder is workflow's ChildClosedNotice.
type ChildClosedRecord struct {
	NoticeHead
	LeftBehind
}

// LeftBehind is what a child's move out of the workflow leaves for the architect above it to act
// on (workflow's leave, dispatch://INFRA-3178/spec R4): the child's pull request while it is open,
// as owner/name#n, since the daemon closes no pull request and a merge of it later closes nothing,
// and each recorded issue under the child that is not done, with its status, in key order, since
// the move ends the child alone: an issue under it in the workflow runs on, and one out of the
// workflow stays out. The record holds no state that says a pull request is in the merge queue
// (the daemon hears only GitHub's removal from it), so the notice cannot say so.
type LeftBehind struct {
	OpenPullRequest string         `json:"open_pull_request,omitempty"`
	UnderNotDone    []NotDoneIssue `json:"under_not_done,omitempty"`
}

// NotDoneIssue is one issue under a child that left the workflow, which is not done: its key and
// its status.
type NotDoneIssue struct {
	Key    string `json:"key"`
	Status string `json:"status"`
}

// The words of why a reparented root stays a tree of its own (ChildStatusRecord.StaysOwn), one for
// each reason of workflow's RanAsRoot.
const (
	StaysOwnOperator   = "operator"
	StaysOwnRan        = "ran"
	StaysOwnCarriesRun = "carries-run"
	StaysOwnHandedOver = "handed-over"
)

// ChildStatusRecord is the notice of a change of a child (workflow's leave, ChildReenteredNotice,
// ChildStartedNotice, ChildUnderAcceptedParentNotice, JoinedTheTreeNotice and ReparentedNotice):
// the change (a Change word, which the urgency rule reads), the tree it runs under, the phase a
// child that starts starts in (the first step of its plan: planning on today's default steps),
// every issue it waited on, the root of the closed tree it came from (absent for the admission
// queue), the status it left with and what that move leaves behind (LeftBehind), the ancestor
// whose reviewed head the daemon accepted, and, for a reparented root, the root, its new Dispatch
// parent, why it stays a tree of its own (a StaysOwn word) and, where the parent is not accepted
// and its primary document stands approved, the version of it a person's approval stands for
// (ParentBasisVersion): the root can be written as a view on the parent and register its design
// gate on that approval (dispatch://INFRA-3320, R1).
// The notice of a child that left the workflow is built by workflow's ChildLeftNotice.
type ChildStatusRecord struct {
	NoticeHead
	Change   string      `json:"change"`
	Child    string      `json:"child,omitempty"`
	Tree     string      `json:"tree,omitempty"`
	Phase    phase.Phase `json:"phase,omitempty"`
	WaitedOn []string    `json:"waited_on,omitempty"`
	FromTree string      `json:"from_tree,omitempty"`
	Status   string      `json:"status,omitempty"`
	LeftBehind
	AcceptedAncestor   string `json:"accepted_ancestor,omitempty"`
	Parent             string `json:"parent,omitempty"`
	StaysOwn           string `json:"stays_own,omitempty"`
	ParentBasisVersion int    `json:"parent_basis_version,omitempty"`
}

// ChildrenFirstRecord is the notice that a parent's own first phase waits for its open children
// (workflow's ChildrenFirstNotice): every open child, and, since the notice tells the architect
// how a child leaves, the eight things of record.EndChildRule word for word as main's notice gave
// them (EndChildRule), which dispatch://INFRA-3178's R6 has such a notice say and R8 of
// dispatch://INFRA-3686 keeps.
type ChildrenFirstRecord struct {
	NoticeHead
	Children     []OpenChildFacts `json:"children"`
	EndChildRule string           `json:"end_child_rule"`
}

// OpenChildFacts is one open child of a children-first notice: its key, the Dispatch status it
// holds its parent with, whether the daemon released it, and the issue above it on its own parent
// chain that a blocked_by link of it names (empty where there is no such cycle).
type OpenChildFacts struct {
	Key      string `json:"key"`
	Status   string `json:"status"`
	Released bool   `json:"released"`
	Cycle    string `json:"cycle"`
}

// The words of why a released child is not recorded (ChildReleaseStalledRecord.Stall).
const (
	StallUnrecordedAncestor  = "unrecorded-ancestor"
	StallUnrecordedBlocker   = "unrecorded-blocker"
	StallAttemptsSpent       = "attempts-spent"
	StallRecoveredUnrecorded = "recovered-unrecorded"
	// StallLetGoNoTodo is a repository the daemon no longer waits for GitHub to answer for,
	// because no todo issue labelled for Legion or under a parent names it now.
	StallLetGoNoTodo = "let-go-no-todo"
)

// ChildReleaseStalledRecord is the notice that a child a release released is not recorded (api's
// tellReleaseWait and release retry, the daemon's recovery of an unread repository, and the
// daemon's letting go of one): why (a Stall word), the child, its parent, the unrecorded issue
// above it, the unrecorded issue on its parent chain that blocks it with that issue's status, the
// repository GitHub did not answer for, the releases tried, the repositories recovered or let go,
// each child still not recorded after a recovery, and each child a letting go leaves that no
// recovery will record.
type ChildReleaseStalledRecord struct {
	NoticeHead
	Stall         string            `json:"stall"`
	Child         string            `json:"child,omitempty"`
	Parent        string            `json:"parent,omitempty"`
	Ancestor      string            `json:"ancestor,omitempty"`
	Blocker       string            `json:"blocker,omitempty"`
	BlockerStatus string            `json:"blocker_status,omitempty"`
	Repo          string            `json:"repo,omitempty"`
	Attempts      int               `json:"attempts,omitempty"`
	Repos         []string          `json:"repos,omitempty"`
	Unrecorded    []UnrecordedChild `json:"unrecorded,omitempty"`
	LetGo         []LetGoChild      `json:"let_go,omitempty"`
}

// UnrecordedChild is one child a recovery left unrecorded: the child, its parent and whether the
// parent is recorded now.
type UnrecordedChild struct {
	Child          string `json:"child"`
	Parent         string `json:"parent"`
	ParentRecorded bool   `json:"parent_recorded"`
}

// LetGoChild is one child a release_children left to the recovery of a repository the daemon let
// go, which no recovery will record now: the child, its parent and whether the parent is recorded
// now, whether Dispatch's listing still holds the child (Listed) with the status it gives the child
// (empty where the listing no longer holds it), and the repository its wait was filed under.
type LetGoChild struct {
	Child          string `json:"child"`
	Parent         string `json:"parent"`
	ParentRecorded bool   `json:"parent_recorded"`
	Listed         bool   `json:"listed"`
	Status         string `json:"status"`
	Repo           string `json:"repo"`
}

// ChildNotRecordedRecord is the notice that a child was not recorded under the tree (workflow's
// refuseChild): the child, the repository it resolved to, and the refusal.
// Its builder is workflow's ChildNotRecordedNotice.
type ChildNotRecordedRecord struct {
	NoticeHead
	Child    string `json:"child"`
	Resolved string `json:"resolved,omitempty"`
	Refusal  string `json:"refusal"`
}

// CatchUpRecord is the notice that tells an architect at a launch the issues it owns (workflow's
// QueueCatchUp, which queueCatchUp writes, held where the wake pacing holds the launch's ready):
// the account of the tree, and what the last let-go of the architect's process
// ended where the launch's ready carried it.
type CatchUpRecord struct {
	NoticeHead
	CatchUp  *CatchUpFacts        `json:"catch_up,omitempty"`
	Relaunch *RelaunchFacts       `json:"relaunch,omitempty"`
	Words    map[string]WordsMeta `json:"words,omitempty"`
}

// CatchUpFacts is a catch-up's account of the issues an architect owns (the shape of
// record.CatchUp, whose keys it keeps). It names each issue that is not done with its fields, each
// done issue by its key alone, each child not yet released whole, the keys of the issues that wait
// in accepting for this architect's acceptance, and each root that rests on the approval of an
// issue it owns and is still in the workflow (Resting, CatchUpResting). Kept is what a person
// decided on the tree while nobody could hear it, with the words of each decision. Decided is the
// text of those decisions that an older daemon wrote, which this daemon writes no more. Relaunch is
// the sentence of what the architect's last process ended, which the release before the list's
// records wrote in the catch-up beside the same sentence in front of its reason (main's
// da1b3f82): this daemon writes none, since the facts of that are CatchUpRecord's own Relaunch,
// and the key is here so that a row of that release still queued decodes. It is told once, in the
// row's reason, and goes out in no copy (the daemon's withoutMainsRelaunch).
type CatchUpFacts struct {
	Generation uint64            `json:"generation"`
	Launch     uint64            `json:"launch"`
	Relaunch   string            `json:"relaunch,omitempty"`
	HandedOver bool              `json:"handed_over,omitempty"`
	Carried    bool              `json:"carried,omitempty"`
	Gates      []CatchUpGate     `json:"gates"`
	Issues     []CatchUpIssue    `json:"issues"`
	Done       []string          `json:"done,omitempty"`
	Unreleased []UnreleasedChild `json:"unreleased,omitempty"`
	Accepting  []string          `json:"accepting,omitempty"`
	Resting    []CatchUpResting  `json:"resting,omitempty"`
	Decided    string            `json:"decided,omitempty"`
	Kept       *KeptFacts        `json:"kept,omitempty"`
}

// CatchUpResting is one root that rests on the approval of an issue the architect owns, as a
// catch-up names it (the shape of record.CatchUpResting, dispatch://INFRA-3320 R8): the root, the
// issue whose approval it rests on, the steps of the root that rest on it and the phase the root
// stands in. Its work holds that issue's sign-off and close, and its retro where its task has no
// acceptance step.
type CatchUpResting struct {
	Root  string      `json:"root"`
	On    string      `json:"on"`
	Steps []string    `json:"steps"`
	Phase phase.Phase `json:"phase"`
}

// CatchUpGate is one design-gate step as a catch-up states it (the shape of record.CatchUpGate):
// the step, whether a person must approve its document, and the document as a dispatch:// link,
// or as the bare artifact reference (ArtifactReference) where neither the daemon's record nor
// Dispatch, asked when the daemon published the catch-up, named the issue that holds it, with the
// artifact it is registered as, its latest version and the version approved. Pending says that the
// step waits on an ancestor's open approval request and Basis names that request or the ancestor's
// approval the step stands open on (CatchUpBasis).
type CatchUpGate struct {
	Step         string        `json:"step"`
	Gated        bool          `json:"gated"`
	Unregistered bool          `json:"unregistered,omitempty"`
	Document     string        `json:"document,omitempty"`
	Artifact     string        `json:"artifact,omitempty"`
	Version      int           `json:"version,omitempty"`
	Approved     int           `json:"approved,omitempty"`
	Open         bool          `json:"open"`
	Pending      bool          `json:"pending,omitempty"`
	Basis        *CatchUpBasis `json:"basis,omitempty"`
}

// CatchUpBasis is the ancestor's approval a step stands open on, or the ancestor's open approval
// request it waits on, as a catch-up names it (record.CatchUpBasis is this type): the ancestor, its
// document and a version of it, which for an approval is the ancestor's latest version whose
// approval by a person Dispatch reported standing when the root registered, and so names no
// version a person approved, and for a request the version it asks a person to approve; for an
// approval, who gave it and Dispatch's time of it; for a request, its ask id.
type CatchUpBasis struct {
	Issue      string    `json:"issue"`
	Artifact   string    `json:"artifact"`
	Version    int       `json:"version"`
	Approver   string    `json:"approver,omitempty"`
	ApprovedAt time.Time `json:"approved_at,omitzero"`
	Ask        string    `json:"ask,omitempty"`
}

// CatchUpIssue is one issue of the tree as a catch-up names it (record.CatchUpIssue is this
// type): an issue that is not done.
type CatchUpIssue struct {
	Key    string      `json:"key"`
	Parent string      `json:"parent,omitempty"`
	Title  string      `json:"title"`
	Phase  phase.Phase `json:"phase"`
	Status string      `json:"status"`
}

// UnreleasedChild is one child that its architect filed and has not released: its key, its parent
// and its Dispatch status.
type UnreleasedChild struct {
	Key    string `json:"key"`
	Parent string `json:"parent"`
	Status string `json:"status"`
}

// KeptFacts is what one architect start task or catch-up names of what its tree is owed (the
// shape of record.KeptDecisions): each decision, and the approval a re-admission kept.
type KeptFacts struct {
	Decisions []DecisionMark `json:"decisions,omitempty"`
	KeptApproval
}

// KeptApproval is the approval a root's re-admission kept for its next architect start (the shape
// of record.KeptApproval): the step whose document a person approved, that document as a
// dispatch:// link, the artifact it was registered as, the version approved and the version the
// document has reached since.
type KeptApproval struct {
	Step     string `json:"step,omitempty"`
	Document string `json:"document,omitempty"`
	Artifact string `json:"artifact,omitempty"`
	Approved int    `json:"approved,omitempty"`
	Latest   int    `json:"latest,omitempty"`
}

// DecisionMark is one kept decision (the shape of record.DecisionMark): its reference, the time of
// the decision, the issue it was made on, what the person did, who, the options the answer chose,
// the words of the act (bounded at OneAct where a catch-up names one decision and at
// EachOfSeveral each where it names several), when the person wrote them, and whether more follows
// than the act's event carried (Carry's more). A catch-up gives the count of the rest in its words
// object, so it leaves Rest, the record's count of what a text had cut off the words before they
// were kept, empty. Seq is Dispatch's sequence of the review a spec decision is of, Artifact the
// document reviewed and Version its version reviewed, which a send asks the gate with.
type DecisionMark struct {
	Ref      string    `json:"ref"`
	At       time.Time `json:"at"`
	Issue    string    `json:"issue,omitempty"`
	Decision string    `json:"decision,omitempty"`
	Actor    string    `json:"actor,omitempty"`
	Options  []string  `json:"options,omitempty"`
	Answer   string    `json:"answer,omitempty" texts:"words"`
	AnswerAt time.Time `json:"answer_at,omitzero"`
	More     bool      `json:"more,omitempty"`
	Rest     int       `json:"rest,omitempty"`
	Seq      int64     `json:"seq,omitempty"`
	Artifact string    `json:"artifact,omitempty"`
	Version  int       `json:"version,omitempty"`
}

// ChecksRedRecord is the notice that the daemon asked a role to merge the base forward onto a
// head that conflicts with its base (workflow's mergeForward): the phase the issue stays in, what
// holds the issue where it is held (a Hold word: HoldFailure, HoldEscalation, HoldStoppedTask or
// HoldChildren; main's notice said such an issue "stays held from" that phase), the base, the
// head, the pull request, why the daemon acted (record.ConflictWhy's word) and the role asked
// (Asked, record.MergeForwardAsker): the implementer before merging, and in merging the merger,
// which main's notice named in its reason ("the %s is asked to merge %s forward",
// cybermonklabs/legion#4979). A held issue stays in the phase its hold came from, and no worker
// holds that phase (checksRedUrgency). The base is absent where the daemon has not recorded it, as
// for a pull request recorded before the daemon kept the base (record.PullRequest.Base).
// Its builder is workflow's ChecksRedNotice.
type ChecksRedRecord struct {
	NoticeHead
	Phase         phase.Phase `json:"phase,omitempty"`
	Hold          string      `json:"hold,omitempty"`
	ConflictsWith string      `json:"conflicts_with,omitempty"`
	Head          string      `json:"head"`
	PullRequest   string      `json:"pull_request"`
	Why           string      `json:"why"`
	Asked         claim.Role  `json:"asked"`
}

// The summary words of a review-stuck notice: the fact that wrote it. dispatch://INFRA-3498's R4
// keeps them, and the architect's prompt reads them.
const (
	StuckByCompletion       = "the reviewer's completion"
	StuckByAnswer           = "the reviewer's review"
	StuckByOtherReview      = "a review that is not the reviewer's answer"
	StuckByPush             = "a push"
	StuckByMergeState       = "GitHub's merge state for the head"
	StuckByMergeStateUnread = "a read of GitHub's merge state for the head that failed"
	StuckByWaitExpired      = "the wait for a merge-state answer expired"
	StuckByMerge            = "the pull request's merge"
)

// The causes of a stuck review round (ReviewStuckRecord.Cause).
const (
	CauseUndecided         = "undecided"
	CauseApprovedOtherCode = "approved-other-code"
	CauseMergeState        = "merge-state"
)

// CompletedAtNone is the word ReviewStuckRecord.CompletedAt gives for a reviewer that completed
// its round at no head.
const CompletedAtNone = "none"

// ReviewStuckRecord is the notice of a review round that nothing on its way ends (workflow's
// settleRound and tellStuckMergeState): the reviewer's role and the phase, the summary words (a
// StuckBy constant), the reviewer's role topic where the reviewer decides it, the cause (a Cause
// word), the pull request and the head, the head that was approved where it is not the head, a
// person's approval of it (approved_by_person) with the head the reviewer completed its round at
// (completed_at, CompletedAtNone for a completion at no head), since the reviewer has not read the
// code the person approved, the review that ends the round (EndsRound, which keeps APPROVE of head
// <sha>), the reason the daemon set a review aside, and, for a head GitHub will not merge, its
// merge state, the checks and
// the commit statuses of that head that did not pass, the checks of that head GitHub skipped
// (skipped) with the field that says once that a skipped check ran nothing on the head
// (each_skipped_check, CheckConclusion), the count of the checks that passed (passed), the count
// of the commit statuses that passed (passed_statuses, absent where none did) and the command that
// lists them. A head GitHub answers `mergeable` null for, which GitHub has not computed whether it
// merges cleanly (classify.MergeWaitsToldNullMergeable), names how many reads in a row answered so
// (mergeable_null_reads) and when the first of them was read (mergeable_null_since). A head GitHub
// holds a review request open on (classify.MergeWaitsToldReviewRequested), a review it asked a
// person, a team or a code owner for that is not given yet, names how many are open
// (review_requests_open).
// Its builder is workflow's ReviewStuckNotice.
type ReviewStuckRecord struct {
	NoticeHead
	Role               claim.Role        `json:"role,omitempty"`
	Phase              phase.Phase       `json:"phase,omitempty"`
	Summary            string            `json:"summary,omitempty"`
	Topic              string            `json:"topic,omitempty"`
	Cause              string            `json:"cause"`
	PullRequest        string            `json:"pull_request"`
	Head               string            `json:"head"`
	ApprovedHead       string            `json:"approved_head,omitempty"`
	ApprovedByPerson   bool              `json:"approved_by_person,omitempty"`
	CompletedAt        string            `json:"completed_at,omitempty"`
	EndsRound          string            `json:"ends_round,omitempty"`
	SetAside           string            `json:"set_aside,omitempty"`
	MergeState         string            `json:"merge_state,omitempty"`
	NotPassed          []CheckConclusion `json:"not_passed,omitempty"`
	Skipped            []string          `json:"skipped,omitempty"`
	EachSkippedCheck   string            `json:"each_skipped_check,omitempty"`
	NotPassedStatuses  []StatusState     `json:"not_passed_statuses,omitempty"`
	Passed             *int              `json:"passed,omitempty"`
	PassedStatuses     int               `json:"passed_statuses,omitempty"`
	ListPassed         string            `json:"list_passed,omitempty"`
	MergeableNullReads int               `json:"mergeable_null_reads,omitempty"`
	MergeableNullSince time.Time         `json:"mergeable_null_since,omitzero"`
	ReviewRequestsOpen int               `json:"review_requests_open,omitempty"`
}

// StatusReassertedRecord is the notice that a session wrote a lifecycle status and the daemon set
// its own back (workflow's StatusReassertedNotice): the session, the status it wrote and the
// status the daemon set.
type StatusReassertedRecord struct {
	NoticeHead
	Session string `json:"session"`
	Wrote   string `json:"wrote"`
	Status  string `json:"status"`
}

// VolumeNearFullRecord is the notice that a sweep of the issue pod's volume left that volume above
// its low mark, or that the pod's cache trimmer switched itself off (workflow's volumeNearFull):
// the sweep as the pod's launcher reported it, with the pod it was of (VolumeSweep). Its readers'
// prompt says how to read the sweep's fields.
// Its builder is workflow's VolumeNearFullNotice.
type VolumeNearFullRecord struct {
	NoticeHead
	Volume *VolumeSweep `json:"volume,omitempty"`
}

// VolumeSweep is one sweep of an issue pod's volume as the cache trimmer in the pod's launcher
// reported it (record.VolumeNearFull is this type): the pod; the trimmer's identifier, its
// episode and what raised the episode; the bytes used and free at the sweep's last reading and the
// bytes the sweep freed (negative where the used bytes grew while it ran); why the sweep stopped,
// in the trimmer's own words; the /proc reads the kernel refused; the sizes of the size walk
// (VolumeSize) with the time they were measured, whether a cut ended the walk early and the
// targets it did not measure (VolumeMissing); the faults the trimmer recovered from; and whether
// the trimmer switched itself off. Each Omitted count is how many entries the launcher's bound
// left out of a list. The keys are the shape main's release keeps in its outbox rows. SizesAt is
// left out where it is zero, since then no walk measured the sizes, as in the report of a trimmer
// that switched itself off: a row main's release queued, which writes the zero time, reads back as
// zero all the same.
type VolumeSweep struct {
	PodUID              string          `json:"podUid"`
	Trimmer             string          `json:"trimmer"`
	Episode             int             `json:"episode"`
	RaisedBy            string          `json:"raisedBy"`
	UsedBytes           int64           `json:"usedBytes"`
	FreeBytes           int64           `json:"freeBytes"`
	FreedBytes          int64           `json:"freedBytes"`
	StopReason          string          `json:"stopReason"`
	RefusedReads        []string        `json:"refusedReads,omitempty"`
	RefusedReadsOmitted int             `json:"refusedReadsOmitted,omitempty"`
	Sizes               []VolumeSize    `json:"sizes"`
	SizesOmitted        int             `json:"sizesOmitted,omitempty"`
	SizesAt             time.Time       `json:"sizesAt,omitzero"`
	SizesPartial        bool            `json:"sizesPartial,omitempty"`
	SizesMissing        []VolumeMissing `json:"sizesMissing,omitempty"`
	SizesMissingOmitted int             `json:"sizesMissingOmitted,omitempty"`
	Faults              []string        `json:"faults,omitempty"`
	FaultsOmitted       int             `json:"faultsOmitted,omitempty"`
	SwitchedOff         bool            `json:"switchedOff,omitempty"`
}

// MarshalJSON keeps sizes an array on the wire, empty rather than null, as UpdateRound keeps
// waiting one: the plugin's strict reader refuses a null.
func (v VolumeSweep) MarshalJSON() ([]byte, error) {
	type wire VolumeSweep
	out := wire(v)
	if out.Sizes == nil {
		out.Sizes = []VolumeSize{}
	}
	return json.Marshal(out)
}

// VolumeSize is one target of the trimmer's size walk (record.VolumeSize is this type): its path,
// the bytes of the regular files at or under it, and of those the bytes more than an hour old and
// more than a day old. Refused names the first read under the path that the walk did not make, and
// Refusals counts such reads: a size that carries them is a lower bound.
type VolumeSize struct {
	Path          string `json:"path"`
	Bytes         int64  `json:"bytes"`
	BytesOverHour int64  `json:"bytesOverHour"`
	BytesOverDay  int64  `json:"bytesOverDay"`
	Refused       string `json:"refused,omitempty"`
	Refusals      int    `json:"refusals,omitempty"`
}

// VolumeMissing is one target the size walk measured none of, or a part of the volume it did not
// list in full (record.VolumeMissing is this type), with the kernel's answer where a read was
// refused.
type VolumeMissing struct {
	Path   string `json:"path"`
	Reason string `json:"reason,omitempty"`
}

// SessionLostRecord is the notice that a worker's recorded session is in no session store
// (workflow's sessionLost): the role, the phase and the runtime's account of the failed resume.
// Its builder is workflow's SessionLostNotice.
type SessionLostRecord struct {
	NoticeHead
	Role   claim.Role  `json:"role,omitempty"`
	Phase  phase.Phase `json:"phase,omitempty"`
	Detail string      `json:"detail"`
}

// LookupFailed is what a session-forgotten notice's launcher_lookup says: the pod's launcher could
// not look the session up by its id (SessionForgottenRecord.LauncherLookup).
const LookupFailed = "failed"

// SessionForgottenRecord is the notice that a worker's claim forgot the session it recorded
// (workflow's sessionLost): the role, the phase, the session forgotten, and why it was forgotten,
// as dispatch://INFRA-4108's R3 has each of its texts say: the pod's launcher, older than the
// release that added the kind, could not look that session up by its id (LauncherLookup,
// LookupFailed), and Oh My Pi did not resume it by that id (ResumedByID, false on every notice of
// the kind). It is a kind of its own, and not session-lost, because the kind is the notice's
// one-line message and that session was not lost: nothing of it was deleted, and a store may hold
// it still. No earlier release decodes the kind, so the way back of migration 20261120042902
// deletes its unsent rows.
// Its builder is workflow's SessionForgottenNotice.
type SessionForgottenRecord struct {
	NoticeHead
	Role           claim.Role  `json:"role,omitempty"`
	Phase          phase.Phase `json:"phase,omitempty"`
	Session        string      `json:"session"`
	LauncherLookup string      `json:"launcher_lookup"`
	ResumedByID    bool        `json:"resumed_by_id"`
}

// SessionStoreFaultRecord is the notice that no worker of the issue can start because the session
// store cannot be asked (workflow's sessionStoreFault): the role, the phase, the runtime's account,
// and how often the daemon tries again.
// Its builder is workflow's SessionStoreFaultNotice.
type SessionStoreFaultRecord struct {
	NoticeHead
	Role       claim.Role  `json:"role,omitempty"`
	Phase      phase.Phase `json:"phase,omitempty"`
	Detail     string      `json:"detail"`
	RetryEvery string      `json:"retry_every"`
}

// What stopped the task a task-stopped notice names (TaskStoppedRecord.Cause): its owner's
// stop_task, or a failed step that no step before it of the type implementation can take the work
// back from, so the task stops where a return would have been.
const (
	TaskStoppedByOwner  = "owner"
	TaskStoppedNoReturn = "no_return"
)

// TaskStoppedRecord is the notice that a task of the issue stopped where it stands, its issue held
// for it (record.HoldTaskStopped), told to the architect that owns the issue (workflow's
// taskStopped and stopUnreturned): the role whose phase the hold is from, that phase, the task, and
// what stopped it (a TaskStopped word). A stop by the owner's stop_task names the architect claim
// that made the call (StoppedBy, the one notice that carries it), and the daemon's notice executor
// publishes it only where the architect the issue's notices reach is another claim, since the call
// answers its own caller. A stop by a failed step names that step by its place in the task (Step),
// its role being Role. stop_task carries no words of its caller, so the notice carries none.
// Its builders are workflow's StopUnreturnedNotice and OwnerStoppedNotice.
type TaskStoppedRecord struct {
	NoticeHead
	Role      claim.Role  `json:"role,omitempty"`
	Phase     phase.Phase `json:"phase,omitempty"`
	Task      string      `json:"task"`
	Cause     string      `json:"cause"`
	Step      int         `json:"step,omitempty"`
	StoppedBy claim.Token `json:"stoppedBy,omitempty"`
}

// The words of the plan the first step of an issue runs, which a plan-not-taken notice names
// (PlanNotTakenRecord.Runs): a version an owner of the issue's tree gave, or the project's default
// steps (record.PlanSourceOwner, record.PlanSourceDefault).
const (
	PlanRunsOwner   = "owner"
	PlanRunsDefault = "default"
)

// The words of why the first step of an issue took no plan given for it, which a plan-not-taken
// notice names (PlanNotTakenRecord.Why): the plan was an earlier owner's, whose giver is no
// architect of the issue's tree now (workflow's tellPassedOver), or the issue's experiment drew
// it into a group whose issues run the project's default steps, which takes no plan from the
// issue's owner (workflow's tellNotTaken, takesNoPlan).
const (
	PlanNotTakenEarlierOwner = "earlier_owner"
	PlanNotTakenGroup        = "group"
)

// PlanNotTakenRecord is the notice that the first step of the issue took no plan given for it, in
// one of two meanings, which Why names (a PlanNotTaken word). Either way the first step deletes
// the rows of each plan it passed over and tells the architect that owns the issue once, whatever
// number of versions it passed over, and it names each version once (workflow's namedOnce): a
// rerun carries a plan to its new generation, so the plans it passed over can hold a copy of one
// version for each generation that version ran. Each such version is named with its document's
// artifact and its giver (NotTaken), and the plan the first step runs instead is named too (Runs,
// a PlanRuns word), with its version, its artifact and its giver where it is an owner's.
//
// PlanNotTakenEarlierOwner is a plan an earlier owner gave (workflow's passOverEarlierOwners,
// tellPassedOver, PlanNotTakenNotice): its giver is no architect of the issue's tree now
// (record.ArchitectOfTree), as after an orphan is admitted again as a root of its own or an
// adoption moves a member to another tree, and the plan the first step runs is an owner's, of the
// issue's generation or carried to it, or the default steps. The architect may give such a plan
// again with register_plan as its own, which its prompt says.
//
// PlanNotTakenGroup is every plan its owner or an earlier owner gave for an issue whose
// experiment's group takes no plan from its owner (workflow's passOverOwners, tellNotTaken,
// GroupPlanNotTakenNotice): the experiment and the variant the issue was drawn into, which name
// that group (intake's GroupClause), and the run takes the project's default steps, so Runs is
// PlanRunsDefault. No plan given for such an issue is taken: register_plan on it is answered
// PLAN_NOT_TAKEN, and the architect's prompt says to give it none.
type PlanNotTakenRecord struct {
	NoticeHead
	Why               string             `json:"why"`
	NotTaken          []PlanVersionFacts `json:"not_taken"`
	Runs              string             `json:"runs"`
	RunsVersion       int                `json:"runs_version,omitempty"`
	RunsArtifact      string             `json:"runs_artifact,omitempty"`
	RunsGivenBy       string             `json:"runs_given_by,omitempty"`
	RunsEarlierGivers []string           `json:"runs_earlier_givers,omitempty"`
	Experiment        string             `json:"experiment,omitempty"`
	Variant           string             `json:"variant,omitempty"`
}

// PlanVersionFacts is one version of an owner's plan as a notice names it: its version, the
// Dispatch artifact of its document, the architect claim that gave it last (GivenBy) and every
// architect claim that gave it before that one (EarlierGivers), in the order the store holds
// them (record.PlanVersion). A notice names the version that runs the same way (RunsGivenBy,
// RunsEarlierGivers).
type PlanVersionFacts struct {
	Version       int      `json:"version"`
	Artifact      string   `json:"artifact"`
	GivenBy       string   `json:"given_by"`
	EarlierGivers []string `json:"earlier_givers,omitempty"`
}

// RetroHeldRecord is the notice that the issue, a parent whose task's last step is not the owner's
// acceptance, passed its last step and is held before its retro while issues beneath it are still
// in the workflow, or while roots resting on its approval or open children of it hold it
// (workflow's retroHeldNotice, record.HoldForChildren): the retro and the implementer whose work
// the hold keeps (Phase, Role), what holds it (Hold, the code of the hold: an issue beneath it,
// a root resting on its approval, or an open child), each issue the retro waits for
// (WaitingFor), whether the parent came back to its retro by a move back (MovedBack), and, since
// the notice tells the architect to end a child, the two texts dispatch://INFRA-3178's R6 has such
// a notice say, word for word as main's notice gave them, which R8 of dispatch://INFRA-3686 keeps:
// record.StatusNotTakenYet (StatusNotTakenYet) and the eight things of record.EndChildRule
// (EndChildRule). The daemon starts the retro by itself when the last of them leaves the workflow
// (workflow's releaseHeldParents).
type RetroHeldRecord struct {
	NoticeHead
	Role              claim.Role  `json:"role,omitempty"`
	Phase             phase.Phase `json:"phase,omitempty"`
	Hold              string      `json:"hold,omitempty"`
	WaitingFor        []string    `json:"waiting_for"`
	MovedBack         bool        `json:"moved_back,omitempty"`
	StatusNotTakenYet string      `json:"status_not_taken_yet,omitempty"`
	EndChildRule      string      `json:"end_child_rule,omitempty"`
}

// ProviderErrorsRecord is the notice that a role ended turns in a row in a provider error
// (supervise's tellOfProviderErrors): the role, the count of those turns, the model, the HTTP
// status the provider answered, Oh My Pi's class of the last of those errors where it is one the
// daemon names (Code: cyber_policy, OpenAI's refusal of the session's content, or cost_cap, the
// session's cost cap, which a person raises), and what the daemon does about the last of those
// turns. Where that turn ran a prompt of the daemon's, the daemon keeps its task and sends it
// again, and RetryEvery names how often at most. Where it ran none — a phase reminder, an Envoy
// message or a background job's result — LastTurnUnprompted says so, and the notice names no
// RetryEvery: the daemon has no task to send again for that turn. Main's notice (1e54a54b) said
// each in its reason ("%d turns in a row%s ended in %s; %s", the last part either "the daemon keeps
// the task and sends it again every %s at most" or "the last of them ran no prompt of the daemon's
// (a phase reminder, an Envoy message or a background job's result), so the daemon sends no task
// again for it"), and R8 of dispatch://INFRA-3686 keeps each fact as a field. It reaches the
// controller and, for a run of a phase worker's claim or of a child's own architect's claim, the
// architect that owns the issue (the daemon's providerErrorRunReached): what each does for it is
// its prompt's (roles/controller-root.md, go/architect-common.md).
type ProviderErrorsRecord struct {
	NoticeHead
	Role               claim.Role `json:"role,omitempty"`
	Turns              int        `json:"turns"`
	Model              string     `json:"model,omitempty"`
	HTTPStatus         int        `json:"http_status,omitempty"`
	Code               string     `json:"code,omitempty"`
	RetryEvery         string     `json:"retry_every,omitempty"`
	LastTurnUnprompted bool       `json:"last_turn_unprompted,omitempty"`
}

// ClaimWriteRefusedRecord is the notice that the store refused a write of a claim for good
// (supervise's refusedWrite and SortClaimWriteFailure, told by workflow's claimWriteRefused with
// the notice that workflow's ClaimWriteRefusedNotice builds): the store, the server or the driver
// judged the row the daemon's memory held, so the same write would be refused again. The daemon
// put the claim back to the row the store holds and asks the agent for its state. It names the
// claim's role and generation (Role, Generation), the store call that was refused (StoreCall:
// PutClaim, PutDelivery, PutClaimAndDelivery, RetireDelivery, AdmitClaim, ReleaseHolds or
// PauseStopped), the state the store holds (StoredState) and the state the daemon tried to write
// (RefusedState), the server's code (SQLState) and the constraint it names
// (Constraint). A refusal the store made itself has no SQLState, and Constraint holds the store's
// rule word in its place: bigint-fit, int4-fit, json-encode or pause-stop, a row the store
// refused before it sent a statement, or other-delivery, a retirement it refused because the
// claim's row holds another delivery than the one the retirement deletes. A server that named no
// constraint leaves Constraint absent. Main's notice (c296381d4) said each in its reason ("The
// daemon did not keep the new state of the %s claim of %s at generation %d, because the store
// refused the claim write. The store call was %s. The state in the store is %s, and the refused
// state was %s. The SQLSTATE is %s, and the constraint is %s."), and R8 of dispatch://INFRA-3686
// keeps each fact as a field. It is told once for each claim, generation, SQLSTATE and
// constraint, also across a restart (the daemon's workflowRuntime.claimWriteRefused). It reaches
// the controller and, for a claim of a phase worker or of a child's own architect, the architect
// that owns the issue: the tree root's architect's own claim tells no architect, since the notice
// would reach the claim it is about, and a child's own architect's claim tells the architect above
// that child (record.NoticeStartsAtParent). What each does for it is its prompt's
// (go/architect-common.md, roles/controller-root.md). No earlier release decodes it, so a rollback
// deletes its unsent rows first (docs/kubernetes.md, "Rolling back the release that reads a claim
// again after the store refuses its write").
type ClaimWriteRefusedRecord struct {
	NoticeHead
	Role         claim.Role `json:"role,omitempty"`
	Generation   uint64     `json:"generation"`
	StoreCall    string     `json:"store_call"`
	StoredState  string     `json:"stored_state"`
	RefusedState string     `json:"refused_state"`
	SQLState     string     `json:"sqlstate,omitempty"`
	Constraint   string     `json:"constraint,omitempty"`
}

// OwnerStepRecord is the notice of the owner's acceptance (workflow's tellOwner, its one writer):
// the step `acceptance:owner`, which the issue's own architect does and no worker runs. It names the
// role of the step (Role), the phase the issue stands in (Phase) and the run it tells (OwnerStep: the
// place of the step in its task and the count of starts that began its run), and carries the task of
// the step in a block of its own by the daemon (Reason): the task record as the agent of the step
// would be given it, a phase assignment where the step starts and a phase resume where the daemon
// tells the step again. The owner is the issue's own architect (record.OwnerClaim), and no architect
// above it is told the step, so the notice waits for that architect's claim (the daemon's
// noticeArchitect) as a catch-up does.
//
// The move into accepting writes it beside the phase-finished notice of the step before, and a
// parent's return from awaiting_children to its acceptance writes it (workflow's
// tellOwnersAcceptance, from start and from ReturnFromChildren). The daemon writes it again, once
// for each telling, where no turn of the owner heard the step: after each catch-up of the owner
// (workflow's tellOwedAfterCatchUp, from claimReady and from CatchUpTheTreesOwed), at the periodic
// pass over a silent owner (ownerSilent), at the fire of the backstop of the owner's released pod
// (ownerBackstopFired), and at the boot's repair of an acceptance a release before left with no
// owner at work (ownersAcceptanceRepair). The daemon delivers it only while the run it names is
// open: a notice of a run that ended finishes undelivered. What the owner does with it, and how a
// later copy of the same acceptance reads, are its prompt's (go/architect-common.md). No earlier
// release decodes it, so a rollback deletes its unsent rows first (docs/kubernetes.md, "Rolling
// back below the release whose owner does a step").
type OwnerStepRecord struct {
	NoticeHead
	Role      claim.Role           `json:"role,omitempty"`
	Phase     phase.Phase          `json:"phase,omitempty"`
	Reason    string               `json:"reason,omitempty" texts:"words"`
	OwnerStep *OwnerStepRun        `json:"ownerStep,omitempty"`
	Words     map[string]WordsMeta `json:"words,omitempty"`
}

// OwnerStepRun is one run of a step of an issue as an owner-step notice names it
// (OwnerStepRecord.OwnerStep; record.NoticeStep keeps a copy of this shape): the task the step is
// of, its kind, its place in the task, and the count of starts of that place that began the run.
type OwnerStepRun struct {
	Task   string `json:"task"`
	Kind   string `json:"kind"`
	Place  int    `json:"place"`
	Starts int64  `json:"starts"`
}

// AwaitingChildrenRecord is the notice of a parent that an open Dispatch child holds in
// awaiting_children (workflow's awaitingChildrenNotice), and of its return from there to a phase
// of the architect's own (workflow's ReturnFromChildren). The move in names the phase it left
// (Phase), the start the wait holds (HeldStart) and what that start was for (HeldFor: the daemon's
// own sentence of the trigger, the phase and the role, with no word of any author's), the words of
// another author behind that cause in a block of their own (HeldWords: a review's body, cut at
// OneAct where a person wrote it, or the reason of a worker's move back or of the architect's own
// retry, each by its author at its time), the step the
// return starts instead where the pull request has not merged by then (ReturnsTo, absent where it
// is the held start), each open child with its Dispatch status, whether it was released and the
// issue above it that a blocked_by link of its own names (Children), and what the phase-finished
// notice it replaces carried: the worker's summary, by that worker, and the tester's verdict. Since
// the notice tells the architect to act on its children, it carries the rules for ending a child
// word for word as main's notice gave them (record.EndChildRule), which R8 of dispatch://INFRA-3686
// keeps. The return names the phase it left (Phase, awaiting_children), the phase the parent is
// back in (To), the start the wait held (HeldStart) and why the return took it there (Why, a
// ReturnWhy word). What the wait does and what ends it are the architect's prompt's.
type AwaitingChildrenRecord struct {
	NoticeHead
	Phase        phase.Phase          `json:"phase,omitempty"`
	To           phase.Phase          `json:"to,omitempty"`
	HeldStart    phase.Phase          `json:"held_start,omitempty"`
	HeldFor      string               `json:"held_for,omitempty"`
	HeldWords    string               `json:"held_words,omitempty" texts:"words"`
	ReturnsTo    phase.Phase          `json:"returns_to,omitempty"`
	Why          string               `json:"why,omitempty"`
	Children     []OpenChildFacts     `json:"children,omitempty"`
	Summary      string               `json:"summary,omitempty" texts:"words"`
	Verdict      string               `json:"verdict,omitempty"`
	EndChildRule string               `json:"end_child_rule,omitempty"`
	Words        map[string]WordsMeta `json:"words,omitempty"`
}

// The words of why a parent's return out of awaiting_children took it to a phase of the
// architect's own, where no worker starts (AwaitingChildrenRecord.Why): its pull request merged
// during the wait, or its walk holds no step between the implementer's and the held start.
const (
	ReturnMerged        = "merged"
	ReturnNoStepBetween = "no-step-between"
)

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
// stands for), made after the approval the step opened
// on (workflow's tellBasisChanges): to the root's architect, keyed by the root, and to the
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
// tellRestingRoot): the event (Change, a Resting word), the root (RestingRoot) and its steps that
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

// HookPromptUndeliveredRecord is the notice to the issue's architect of a hook's prompt to a role
// of the issue that ended with no session of that role handed it (the daemon's
// tellHookPromptUndelivered): the hook, the role, why (Why, an Undelivered word) with the claim's
// state where it failed or was retired (ClaimState) or the moment the prompt's hour was counted
// from where it passed (Since), and when the message on the issue that names it with its words
// posts (MessagePosts).
type HookPromptUndeliveredRecord struct {
	NoticeHead
	Hook         string     `json:"hook"`
	Role         claim.Role `json:"role,omitempty"`
	Why          string     `json:"why"`
	ClaimState   string     `json:"claim_state,omitempty"`
	Since        time.Time  `json:"since,omitzero"`
	MessagePosts time.Time  `json:"message_posts"`
}

// The words of why a hook's prompt was not delivered (HookPromptUndeliveredRecord.Why): the
// role's claim failed or was retired, so no session of it will hold the role again, or the hour
// after the prompt was made, or after the role's last ready, passed and no session of the role
// took it.
const (
	UndeliveredClaimEnded = "claim-ended"
	UndeliveredHourPassed = "hour-passed"
)

// ClaimState is one claim of an issue that a notice of its pod names: its role and its state.
type ClaimState struct {
	Role  claim.Role `json:"role"`
	State string     `json:"state"`
}

// WorkFound is what a read of an issue's workspace found that no branch or tag on origin holds,
// as a notice of its pod names it: whether the working copy holds a change (Changed) with the
// commit it sits on (Head), the count of the commits on a working copy or a bookmark that origin
// does not hold (Commits) and their ids (CommitIDs), the first ones the read names, with the count
// of the others where the read named fewer than the count (MoreCommitIDs). A read that failed
// names none of them and gives its error (ReadError, the far side's text, bounded and quoted).
type WorkFound struct {
	Changed       bool     `json:"changed,omitempty"`
	Head          string   `json:"head,omitempty"`
	Commits       int      `json:"commits,omitempty"`
	CommitIDs     []string `json:"commit_ids,omitempty"`
	MoreCommitIDs int      `json:"more_commit_ids,omitempty"`
	ReadError     string   `json:"read_error,omitempty"`
}

// WorkspaceKeptRecord is the notice that the daemon keeps an issue's pod for its disk, because a
// read of its workspace found work that no branch or tag on origin holds, or could not be made
// (the daemon's keptNotice, roundKeptNotice): what made the read (Keep, a Keep word), the pod, the
// drift the update round was opened for (Drift, absent where the daemon recorded none), what the
// read found (WorkFound), and the state of each claim of the issue (Claims, absent where the
// daemon holds none). It goes to the issue's architect, or to the project's controller where that
// architect will not hold its role again (the daemon's tellControllerOfKeptPod). What ends the
// keep and how the work is pushed are the readers' prompts'.
type WorkspaceKeptRecord struct {
	NoticeHead
	Keep  string `json:"keep"`
	Pod   string `json:"pod,omitempty"`
	Drift string `json:"drift,omitempty"`
	WorkFound
	Claims []ClaimState `json:"claims,omitempty"`
}

// The words of what made the read that kept a pod (WorkspaceKeptRecord.Keep): the pod's launcher,
// since no role process runs in the pod, or an update round, before its replacement.
const (
	KeepLauncher = "launcher"
	KeepRound    = "round"
)

// WorkspaceTakenRecord is the notice that a replacement of an issue's pod took a disk that may
// hold work no branch or tag on origin holds (the daemon's workspaceTakenNotice,
// launchTakenNotice): what made it (TakenBy, a Taken word), the pod, and what the read before it
// found (WorkFound). An update round's replacement names the round and its drift, whether that
// drift breaks the pod (BreaksPod), whether the disk is a kept volume that is still there
// (VolumeKept), and each role that had not answered the round and whose process did not run in the
// pod (NotAnswered). A launch's names the role whose launch made it and why (Why), and, for an act
// that took the issue's kept volume, the Sandbox it deleted (Sandbox) and whether the pod went with
// it (WithPod); the pod is then the last pod known to have used the volume. Repo is the repository
// whose branches and tags the read checked, where it is not the issue's origin now or the daemon
// cannot tell: the repository the round's pod was built from, where the issue's record has moved
// to another (MovedTo, or MovedToUnread where the record could not be read), with the path of its
// workspace on a kept volume (OldWorkspace); and a launch's pod repository. It goes to the issue's
// architect, or to the project's controller where that architect will not hold its role again.
// Where the work is and how a role keeps it are the readers' prompts'.
type WorkspaceTakenRecord struct {
	NoticeHead
	TakenBy     string       `json:"taken_by"`
	Pod         string       `json:"pod,omitempty"`
	Round       string       `json:"round,omitempty"`
	Drift       string       `json:"drift,omitempty"`
	BreaksPod   bool         `json:"breaks_pod,omitempty"`
	VolumeKept  bool         `json:"volume_kept,omitempty"`
	NotAnswered []ClaimState `json:"not_answered,omitempty"`
	Role        claim.Role   `json:"role,omitempty"`
	Why         string       `json:"why,omitempty"`
	Sandbox     string       `json:"sandbox,omitempty"`
	WithPod     bool         `json:"with_pod,omitempty"`
	WorkFound
	Repo          string `json:"repo,omitempty"`
	MovedTo       string `json:"moved_to,omitempty"`
	MovedToUnread bool   `json:"moved_to_unread,omitempty"`
	OldWorkspace  string `json:"old_workspace,omitempty"`
}

// The words of what replaced a pod (WorkspaceTakenRecord.TakenBy): an update round, or a launch
// on its own account.
const (
	TakenByRound  = "round"
	TakenByLaunch = "launch"
)
