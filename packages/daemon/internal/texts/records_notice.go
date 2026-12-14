package texts

import (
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
// phase ended, the phase, the phase the issue moved to, the worker's summary (words: bounded at
// Summary, with the rest counted, where the completion names a handoff record, and whole where it
// names none), the handoff's reference where there is one (its phase word and its version), the
// handoff commit, and the verdict (the tester's, or that of a role the deployment defines at its
// step). A worker's own move back says so (MovedBack), since its words may be none and a
// completion that moves the issue to an earlier phase (a tester's fail, a review's request for
// changes) names the same phases; it gives its words, where it gave any, in reason, by that role.
type PhaseFinishedRecord struct {
	NoticeHead
	Role           claim.Role              `json:"role,omitempty"`
	Phase          phase.Phase             `json:"phase,omitempty"`
	StepType       string                  `json:"step_type,omitempty"`
	To             phase.Phase             `json:"to,omitempty"`
	MovedBack      bool                    `json:"moved_back,omitempty"`
	Summary        string                  `json:"summary,omitempty" texts:"words"`
	Verdict        string                  `json:"verdict,omitempty"`
	HandoffPhase   string                  `json:"handoff_phase,omitempty"`
	HandoffVersion int                     `json:"handoff_version,omitempty"`
	HandoffCommit  string                  `json:"handoff_commit,omitempty"`
	PullRequests   []AcceptancePullRequest `json:"acceptance_pull_requests,omitempty"`
	Reason         string                  `json:"reason,omitempty" texts:"words"`
	Words          map[string]WordsMeta    `json:"words,omitempty"`
}

// AcceptancePullRequest is one pull request or unresolved link covered by the owner's acceptance.
type AcceptancePullRequest struct {
	PullRequest string `json:"pull_request"`
	Head        string `json:"head,omitempty"`
	Linked      bool   `json:"linked"`
	Hold        string `json:"hold,omitempty"`
}

// WorkerDiedRecord is the notice that a role's claim failed (workflow's claimFailed): the role,
// the issue's phase, the phase the issue works where the role does not work it (Working), the
// look of a production check that lost its checking role, and why the claim failed.
//
// A role that does not work the issue's phase also says that nothing is held (NothingHeld): its
// failure holds no phase. What that means for the architect is its prompt's
// (roles/architect.md). dispatch://INFRA-2009's R5 keeps the reason an earlier release's notice built, which
// said so ("the %s does not work %s's phase %s; nothing is held"), and R8 of dispatch://INFRA-3686
// keeps it as a field.
//
// Failure is the failure record, where the daemon recorded the failure's cause. Detail is the
// sentence the failing site wrote, on the three notices that name what ended the process (the tree
// architect's to its own role, the held phase's and the checking role's: workflow's diedOf), where
// the notice carries no failure record: on one line, cut where it is longer than the bound of a pod
// end, which DetailCut marks. PodEnd is the pod end that the claim's process was last found to have
// died of (an eviction, above all), as the runtime read it off the pod. Death is the first line of
// the runtime's account of the process's death, where the notice carries no failure record, the
// claim failed because its process died, and no pod end was read: cut where it is longer than the
// same bound, which DeathCut marks.
//
// The look of a production check that lost its checking role says whether that look ended
// (LookEnded), and the checking role's notice says how the check closed (ClosedAs) or, while it is
// open, the looks that failed (FailedLooks), whether the retry has one attempt left of the budget
// the failure spent (OneAttemptLeft), and the look that retries (RetryLook) and when (RetryAt), or
// that the retry comes at the check's bound (RetryAtBound, at RetryAt). A role whose claim failed
// outside its issue's phase while a merge forward was owed of it names the merge forward's base and
// head (OwedMergeBase, OwedMergeHead), and the worker that merge forward holds (MergeForwardHold),
// or, where one agent works the steps of both that worker and the failed role, that worker
// (MergeForwardOwn): the merge is that agent's own to make, and no worker is held for it
// (workflow's owedAskOf). The failure of the claim of an issue's own architect while the issue
// stands at its acceptance, which is that architect's own step and which no phase start follows
// while the issue waits, says what the daemon did about it (OwnerRestart, OwnerRestartNow or
// OwnerRestartQueued): it starts the claim again at once, or a start of it was queued already. A
// child's own architect's notice with no OwnerRestart is of a claim, away from its acceptance, that
// the daemon starts again at the child's next phase start. The tree architect's notice goes to its
// own role with no failure record and to the controller in a copy that carries the failure record
// (workflow's claimFailed); both name OwnerRestart where the daemon starts the claim again at the
// root's acceptance or a start of it was queued already.
// Its builder is workflow's WorkerDied.
type WorkerDiedRecord struct {
	NoticeHead
	Role             claim.Role     `json:"role,omitempty"`
	Phase            phase.Phase    `json:"phase,omitempty"`
	Working          phase.Phase    `json:"working,omitempty"`
	NothingHeld      bool           `json:"nothing_held,omitempty"`
	FailedClaim      claim.Token    `json:"failed_claim,omitempty"`
	Look             int            `json:"look,omitempty"`
	LookEnded        bool           `json:"look_ended,omitempty"`
	Failure          *NoticeFailure `json:"failure,omitempty"`
	Detail           string         `json:"detail,omitempty"`
	DetailCut        bool           `json:"detail_cut,omitempty"`
	PodEnd           string         `json:"pod_end,omitempty"`
	Death            string         `json:"death,omitempty"`
	DeathCut         bool           `json:"death_cut,omitempty"`
	ClosedAs         string         `json:"closed_as,omitempty"`
	FailedLooks      int            `json:"failed_looks,omitempty"`
	OneAttemptLeft   bool           `json:"one_attempt_left,omitempty"`
	RetryLook        int            `json:"retry_look,omitempty"`
	RetryAt          time.Time      `json:"retry_at,omitzero"`
	RetryAtBound     bool           `json:"retry_at_bound,omitempty"`
	OwedMergeBase    string         `json:"owed_merge_base,omitempty"`
	OwedMergeHead    string         `json:"owed_merge_head,omitempty"`
	MergeForwardHold claim.Role     `json:"merge_forward_hold,omitempty"`
	MergeForwardOwn  claim.Role     `json:"merge_forward_own,omitempty"`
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
// reports the work (Holder), which can be the waiting claim itself. Turn says that Holder holds the
// adoption with a turn or a send in flight rather than with background work, so the notice names
// no work and no ReportedAt. The notice releases neither hold. What the architect does with it is
// its prompt's.
// Its builders are workflow's WorkerBackgroundNotice and the daemon's adoptionBackgroundStalled.
type WorkerBackgroundStalledRecord struct {
	NoticeHead
	Role       claim.Role  `json:"role,omitempty"`
	Phase      phase.Phase `json:"phase,omitempty"`
	Work       []string    `json:"work,omitempty"`
	ReportedAt time.Time   `json:"reported_at,omitzero"`
	StoodFor   string      `json:"stood_for"`
	Bound      string      `json:"bound,omitempty"`
	Adopting   string      `json:"adopting,omitempty"`
	Claim      claim.Token `json:"claim,omitempty"`
	Holder     claim.Token `json:"holder,omitempty"`
	Turn       bool        `json:"turn,omitempty"`
}

// HeldRecord is the notice of an issue's hold (workflow's claimFailed, retryOrEscalate and
// HeldNotice): the role, the phase the hold came from, the plan task and its step where the plan
// holds several tasks (Task, and Step when held at a step rather than retro or merging), what held
// it (a Hold word, which the urgency rule reads), the hold's reason word (escalated for an
// escalation, which both agents' texts branch on), the architect's own words for its escalation,
// and why the claim failed.
// Its builders are workflow's HeldFailureNotice, HeldEscalationNotice and HeldNotice.
type HeldRecord struct {
	NoticeHead
	Role       claim.Role           `json:"role,omitempty"`
	Phase      phase.Phase          `json:"phase,omitempty"`
	Task       string               `json:"task,omitempty"`
	Step       int                  `json:"step,omitempty"`
	Hold       string               `json:"hold"`
	Reason     string               `json:"reason,omitempty"`
	Escalation string               `json:"escalation,omitempty" texts:"words"`
	Failure    *NoticeFailure       `json:"failure,omitempty"`
	Words      map[string]WordsMeta `json:"words,omitempty"`
}

// PRBlockedRecord is the notice that an issue reached the review round cap (workflow's
// recordRound): the plan task whose rounds reached it (Task), for a run with plan rows, which can
// hold more than one task, and absent for a run with none, as an earlier release's notice put
// `task <id>: ` before its reason; the cap, the rounds counted and the conflict rounds not
// counted, 0 included, since dispatch://INFRA-1442's R5 has the notice name how many conflict
// rounds were not counted, as an earlier release's cap message did on every cap ("%d conflict
// rounds not counted"), and, where the request for changes that reached the cap moved the issue
// into awaiting_children, the open Dispatch children that hold the implementing start, so no
// implementing round started (Children), as that release's cap message named them
// (dispatch://INFRA-3320 R10). The counts are the task's. Where the cap prompted the agents of the
// task (CapPromptRecord), Prompted names each by its agent identity, and Remedy names the
// planning and testing agents that revise the plan, in step order. PlanningUnnamed says a planning
// step's agent could not be prompted; NoPlanningStep says the architect writes the plan instead.
// Those facts are present only on the round that prompts the agents.
// Its builder is workflow's PRBlockedNotice.
type PRBlockedRecord struct {
	NoticeHead
	Task            string           `json:"task,omitempty"`
	Cap             int              `json:"cap"`
	Counted         int              `json:"counted"`
	ConflictRounds  int              `json:"conflict_rounds"`
	Children        []OpenChildFacts `json:"children,omitempty"`
	Prompted        []claim.Agent    `json:"prompted,omitempty"`
	Remedy          []claim.Agent    `json:"remedy,omitempty"`
	PlanningUnnamed bool             `json:"planning_unnamed,omitempty"`
	NoPlanningStep  bool             `json:"no_planning_step,omitempty"`
}

// PRMergedRecord is the notice that an issue's pull request merged outside merging (workflow's
// merged): the pull request and the phase the issue stood in. A merge in merging moves the issue
// to verifying, which the close-waits notice tells (CloseWaitsRecord). What the notice means for
// the architect is its prompt's (roles/architect.md).
// Its builder is workflow's PRMergedNotice.
type PRMergedRecord struct {
	NoticeHead
	PullRequest string      `json:"pull_request"`
	Phase       phase.Phase `json:"phase,omitempty"`
	NoTaskMoved bool        `json:"no_task_moved,omitempty"`
}

// PRMergedIntoBaseRecord is the notice that an issue's pull request merged into a non-default
// branch recorded as the head of another issue's pull request in the same project and repository
// (workflow's merged, which writes it through PRMergedIntoBaseNotice): the pull request, the branch
// it merged into (Base) and the default branch (DefaultBranch). It closes no issue and moves no
// phase. The notice goes to the architect above a child, or to a root's own architect
// (record.NoticeStartsAtParent). An issue that was done before the merge says that it was
// (AlreadyDone), and no more. Any other says how the change reaches the default branch (Reaches, a
// Reach word): through the merge of the pull request Through names into the branch ThroughBase
// names, or through a later merge of the branch WaitsFor names; and whether the project's
// production check follows that path (ProductionCheck). A child's notice keeps, word for word as
// an earlier release's notice gave them, the two texts dispatch://INFRA-3178's R6 has such a notice say,
// which R8 of dispatch://INFRA-3686 keeps: record.StatusNotTakenYet (StatusNotTakenYet) and the
// eight things of record.EndChildRule (EndChildRule). A root's notice says that the issue is a
// root (RootIssue) and carries neither. What the merge means for the issue, and what these fields
// mean to the architect, are its prompt's (roles/architect.md). Earlier releases decode outbox
// payloads strictly and refuse this kind, so the way back of migration 20261130100000 deletes its
// unsent rows before rollback. A row of this kind that an earlier release queued, with its facts
// in sentences and no record, is published once as it is.
// Its builder is workflow's PRMergedIntoBaseNotice.
type PRMergedIntoBaseRecord struct {
	NoticeHead
	PullRequest   string `json:"pull_request"`
	Base          string `json:"base"`
	DefaultBranch string `json:"default_branch"`
	// A linked merge removes a close hold; it does not end the issue's own child work.
	Linked               bool   `json:"linked,omitempty"`
	CloseJudgedAgain     bool   `json:"close_judged_again,omitempty"`
	NoOwnProductionCheck bool   `json:"no_own_production_check,omitempty"`
	AlreadyDone          bool   `json:"already_done,omitempty"`
	Reaches              string `json:"reaches,omitempty"`
	Through              string `json:"through,omitempty"`
	ThroughBase          string `json:"through_base,omitempty"`
	WaitsFor             string `json:"waits_for,omitempty"`
	ProductionCheck      bool   `json:"production_check,omitempty"`
	RootIssue            bool   `json:"root_issue,omitempty"`
	StatusNotTakenYet    string `json:"status_not_taken_yet,omitempty"`
	EndChildRule         string `json:"end_child_rule,omitempty"`
}

// The words of how the change of a pull request merged into another branch reaches the default
// branch (PRMergedIntoBaseRecord.Reaches): the merge of the pull request Through names carried it
// to the branch ThroughBase names, the default branch or a branch not recorded for another issue's
// pull request (ReachReached); a later merge of the branch WaitsFor names can carry it there,
// directly or through later base merges (ReachLater); the recorded merge of WaitsFor came before
// that branch received the change, so it does not carry it there (ReachOlder); Legion cannot tell
// whether the recorded merge of WaitsFor came before or after this merge, both having merged in
// the same second or no merge time being recorded, and does not count it as carrying the change
// (ReachUnordered); or the recorded merges do not confirm that the change reaches it
// (ReachUnconfirmed).
const (
	ReachReached     = "reached"
	ReachLater       = "later"
	ReachOlder       = "older"
	ReachUnordered   = "unordered"
	ReachUnconfirmed = "unconfirmed"
)

// PRClosedUnmergedRecord is the notice that the last open pull request of an issue's set closed
// without merging while no merge of the issue's task is in hand (workflow's lastClosed): the pull
// request and the issue's phase. Its builder is workflow's closedUnmergedNotice, which
// PRClosedUnmergedNotice calls with a recorded pull request.
type PRClosedUnmergedRecord struct {
	NoticeHead
	PullRequest string      `json:"pull_request"`
	Phase       phase.Phase `json:"phase,omitempty"`
}

// PullRequestMissingRecord is the notice that the implementer completed and GitHub shows no open
// pull request on its branch (workflow's pullRequestMissing): the handoff commit, the repository,
// the branch, and the topic of the implementer to tell (Topic): the role topic of the claim that
// works the implementer's step, not a topic spelled from the role. The same kind tells of a
// completion that waits while the pull request the daemon records open on the branch stands at
// another head than the handoff commit (workflow's tellPullRequestAtAnotherHead): that notice also
// names the pull request (PullRequest) and the head it stands at (Head), which the first notice
// never names, so the two are told apart by their fields.
// Its builders are workflow's PullRequestMissingNotice and PullRequestAtAnotherHeadNotice.
type PullRequestMissingRecord struct {
	NoticeHead
	HandoffCommit string `json:"handoff_commit,omitempty"`
	Repo          string `json:"repo"`
	Branch        string `json:"branch"`
	Topic         string `json:"topic,omitempty"`
	PullRequest   string `json:"pull_request,omitempty"`
	Head          string `json:"head,omitempty"`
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
// as an earlier release's notice said the body begins "". Begins is a words field, which the words object names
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
// on (workflow's leave, dispatch://INFRA-3178/spec R4): every open pull request in the child's
// own and linked set, as owner/name#n, since the daemon closes none and a later merge closes nothing,
// and each recorded issue under the child that is not done, with its status, in key order, since
// the move ends the child alone: an issue under it in the workflow runs on, and one out of the
// workflow stays out. The record holds no state that says a pull request is in the merge queue
// (the daemon hears only GitHub's removal from it), so the notice cannot say so.
type LeftBehind struct {
	OpenPullRequests []string       `json:"open_pull_requests,omitempty"`
	UnderNotDone     []NotDoneIssue `json:"under_not_done,omitempty"`
}

// NotDoneIssue is one issue that is not done, named by its key and its status: an issue under a
// child that left the workflow (LeftBehind.UnderNotDone), or an open child that holds its parent
// (PhaseEndedRecord.Children).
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
// whose head the daemon accepted (AcceptedAncestor), and, for a reparented root, the root, its new
// Dispatch parent, why it stays a tree of its own (a StaysOwn word) and, where the parent is not
// accepted and its primary document stands approved, the version of it a person's approval stands
// for (ParentBasisVersion, dispatch://INFRA-3320 R1); what that version lets the root do is the
// architect's prompt's (roles/architect.md).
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
// (workflow's ChildrenFirstNotice): every open child, and the eight things of record.EndChildRule
// word for word as an earlier release's notice gave them (EndChildRule), which dispatch://INFRA-3178's R6 has
// such a notice say and R8 of dispatch://INFRA-3686 keeps. What the notice means for the architect
// is its prompt's (roles/architect.md).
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
	// because no todo issue labelled for Legion or under a parent of its own project names it now.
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
// the sentence of what the architect's last process ended, which a row an earlier release queued
// carries in the catch-up: this daemon writes none, since the facts of that are CatchUpRecord's
// own Relaunch, and the key is here so that such a row still queued decodes (record.CatchUp says
// why, and the daemon's recomposedCatchUp.told what the delivery tells of it).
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
	Key      string      `json:"key"`
	Parent   string      `json:"parent,omitempty"`
	Title    string      `json:"title"`
	Phase    phase.Phase `json:"phase"`
	StepRole claim.Role  `json:"stepRole,omitempty"`
	Status   string      `json:"status"`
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
// HoldChildren; an earlier release's notice said such an issue "stays held from" that phase), the
// base, the head, the pull request, why the daemon acted (record.ConflictWhy's word) and the role
// asked (Asked, the role mergeForward addresses the ask to): in merging the merger, and before
// merging the agent of the task's implementation step (workflow's implementationAgent), which a
// custom step names, so the notice carries it rather than the phase implying it. That release's
// notice named the role asked in its reason ("the %s is asked to merge %s forward"). A held issue
// stays in the phase its hold came from, and no worker holds that phase (checksRedUrgency). The
// base is absent where the daemon has not recorded it, as for a pull request recorded before the
// daemon kept the base (record.PullRequest.Base). Its builder is workflow's ChecksRedNotice.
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
	Neutral            []string          `json:"neutral,omitempty"`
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

// SessionForgottenRecord names a kept session that the launcher could not resume. A failed id
// lookup says so in LauncherLookup. A kept pod on an old image that cannot show resume-in-cwd
// support instead names that Cause, without claiming the lookup failed. ResumedByID stays false;
// the store and workspace are kept, and the reader's prompt gives the recovery. Its builders are
// workflow's SessionForgottenNotice, for a failed lookup, and ResumeDirectoryUnknownNotice, for an
// image that cannot show resume-in-cwd support.
type SessionForgottenRecord struct {
	NoticeHead
	Role           claim.Role  `json:"role,omitempty"`
	Phase          phase.Phase `json:"phase,omitempty"`
	Session        string      `json:"session"`
	LauncherLookup string      `json:"launcher_lookup,omitempty"`
	ResumedByID    bool        `json:"resumed_by_id"`
	Cause          string      `json:"cause,omitempty"`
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
// stop_task, a failed step that no step before it of the type implementation can take the work
// back from, so the task stops where a return would have been, or a step whose role the deployment
// no longer defines (workflow's lostStop).
const (
	TaskStoppedByOwner   = "owner"
	TaskStoppedNoReturn  = "no_return"
	TaskStoppedLostRole  = "lost_role"
	TaskStoppedLostModel = "lost_model"
)

// TaskStoppedRecord is the notice that a task of the issue stopped where it stands, its issue held
// for it (record.HoldTaskStopped), told to the architect that owns the issue (workflow's
// taskStopped, stopUnreturned and lostStop): the role whose phase the hold is from (or the lost
// role), that phase, the task, what stopped it (a TaskStopped word), and the tasks of the plan
// that need the stopped task and wait for it while each other task goes on (Waiting, absent when
// none do). A stop by the owner's stop_task names the architect claim that made the call
// (StoppedBy, the one notice that carries it), and the daemon's notice executor publishes it only
// where the architect the issue's notices reach is another claim, since the call answers its own
// caller. A stop by a failed step names that step by its place in the task (Step), its role being
// Role. A stop for a lost role names the step whose role the deployment no longer defines (Step)
// and that role (Role), with Phase the phase the issue stands in. stop_task carries no words of
// its caller, so the notice carries none.
// Its builders are workflow's StopUnreturnedNotice, OwnerStoppedNotice and LostRoleStoppedNotice.
type TaskStoppedRecord struct {
	NoticeHead
	Role           claim.Role  `json:"role,omitempty"`
	Phase          phase.Phase `json:"phase,omitempty"`
	Task           string      `json:"task"`
	Cause          string      `json:"cause"`
	Step           int         `json:"step,omitempty"`
	Model          string      `json:"model,omitempty"`
	ListedModels   []string    `json:"listed_models,omitempty"`
	NoListedModels bool        `json:"no_listed_models,omitempty"`
	StoppedBy      claim.Token `json:"stoppedBy,omitempty"`
	Waiting        []string    `json:"waiting,omitempty"`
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
// version for each generation that version ran. Each such version is named with the dispatch://
// link to its document, that document's artifact and its giver (NotTaken), and the plan the first
// step runs instead is named too (Runs, a PlanRuns word), with its version, its link, its artifact
// and its giver where it is an owner's. The link is the reference register_plan read the version
// against, which the store keeps with it (record.PlanVersion.Document; api's registerPlan says why
// that reference), and the artifact id stays beside it, since register_plan takes that id. A
// version an earlier release stored kept no reference, so its Document, or RunsDocument, is empty
// and the version is named by its artifact alone; a notice an earlier release queued names no link
// either, and decodes and is delivered with Document empty and no RunsDocument.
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
	RunsDocument      string             `json:"runs_document,omitempty"`
	RunsArtifact      string             `json:"runs_artifact,omitempty"`
	RunsGivenBy       string             `json:"runs_given_by,omitempty"`
	RunsEarlierGivers []string           `json:"runs_earlier_givers,omitempty"`
	Experiment        string             `json:"experiment,omitempty"`
	Variant           string             `json:"variant,omitempty"`
}

// PlanVersionFacts is one version of an owner's plan as a notice names it: its version, the
// dispatch:// link to its document (Document, empty for a version an earlier release stored), the
// Dispatch artifact of that document, which register_plan takes (Artifact), the architect claim
// that gave it last (GivenBy) and every architect claim that gave it before that one
// (EarlierGivers), in the order the store holds them (record.PlanVersion). A notice names the
// version that runs the same way (RunsDocument, RunsArtifact, RunsGivenBy, RunsEarlierGivers).
type PlanVersionFacts struct {
	Version       int      `json:"version"`
	Document      string   `json:"document,omitempty"`
	Artifact      string   `json:"artifact"`
	GivenBy       string   `json:"given_by"`
	EarlierGivers []string `json:"earlier_givers,omitempty"`
}

// RetroHeldRecord is the notice that a parent whose task's last step is not the owner's
// acceptance passed its last step and is held before its retro, or its merge and its retro,
// while issues beneath it, roots resting on its approval or open children hold it
// (workflow's RetroHeldNotice). Before names what the hold is before: RetroBeforeRetro or
// RetroBeforeMergeAndRetro, by the phase the hold is from. The other facts name the retro and
// the implementer whose work the hold keeps (Phase, Role), the hold's code (Hold), each issue
// it waits for (WaitingFor), and whether a move back entered the hold (MovedBack). A hold over
// issues beneath it or open children carries record.StatusNotTakenYet and record.EndChildRule
// word for word; a resting root carries neither. The architect's prompt says what the notice
// means and when Legion starts the held work.
type RetroHeldRecord struct {
	NoticeHead
	Role              claim.Role  `json:"role,omitempty"`
	Phase             phase.Phase `json:"phase,omitempty"`
	Before            string      `json:"before"`
	Hold              string      `json:"hold,omitempty"`
	WaitingFor        []string    `json:"waiting_for"`
	MovedBack         bool        `json:"moved_back,omitempty"`
	StatusNotTakenYet string      `json:"status_not_taken_yet,omitempty"`
	EndChildRule      string      `json:"end_child_rule,omitempty"`
}

// What a retro-held notice's hold is before (RetroHeldRecord.Before).
const (
	RetroBeforeRetro         = "retro"
	RetroBeforeMergeAndRetro = "merge_and_retro"
)

// ProviderErrorsRecord is the notice that a role ended turns in a row in a provider error
// (supervise's tellOfProviderErrors): the role, the count of those turns, the model, the HTTP
// status the provider answered, Oh My Pi's class of the last of those errors where it is one the
// daemon names (Code: cyber_policy, OpenAI's refusal of the session's content; cost_cap, the
// session's cost cap, which a person raises; or no_route, no model the session may use can serve
// its turn, which clears when the usage that held the models back resets or a person raises the
// effort cap), and what the daemon does about the last of those turns. Where that turn ran a
// prompt of the daemon's, the daemon keeps its task and sends it again, and RetryEvery names how
// often at most. Where it ran none — a phase reminder, an Envoy message or a background job's
// result — LastTurnUnprompted says so, and the notice names no RetryEvery: the daemon has no task
// to send again for that turn. An earlier release's notice said
// each in its reason ("%d turns in a row%s ended in %s; %s", the last part either "the daemon keeps
// the task and sends it again every %s at most" or "the last of them ran no prompt of the daemon's
// (a phase reminder, an Envoy message or a background job's result), so the daemon sends no task
// again for it"), and R8 of dispatch://INFRA-3686 keeps each fact as a field. It reaches the
// controller and, for a run of a phase worker's claim, the architect that owns the issue, and for
// a run of a child's own architect's claim, the architect above that child
// (record.NoticeStartsAtParent; the daemon's providerErrorRunReached): what each does for it is
// its prompt's (roles/controller.md, roles/architect.md).
type ProviderErrorsRecord struct {
	NoticeHead
	Role               claim.Role  `json:"role,omitempty"`
	Claim              claim.Token `json:"claim,omitempty"`
	Turns              int         `json:"turns"`
	Model              string      `json:"model,omitempty"`
	HTTPStatus         int         `json:"http_status,omitempty"`
	Code               string      `json:"code,omitempty"`
	RetryEvery         string      `json:"retry_every,omitempty"`
	LastTurnUnprompted bool        `json:"last_turn_unprompted,omitempty"`
}

// ClaimWriteRefusedRecord is the notice that the store refused a write of a claim for good
// (supervise's refusedWrite and fault.ClaimWrite, told by workflow's claimWriteRefused with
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
// constraint leaves Constraint absent. An earlier release's notice said each in its reason ("The
// daemon did not keep the new state of the %s claim of %s at generation %d, because the store
// refused the claim write. The store call was %s. The state in the store is %s, and the refused
// state was %s. The SQLSTATE is %s, and the constraint is %s."), and R8 of dispatch://INFRA-3686
// keeps each fact as a field. It is told once for each claim, generation, SQLSTATE and
// constraint, also across a restart (the daemon's workflowRuntime.claimWriteRefused). It reaches
// the controller and, for a claim of a phase worker or of a child's own architect, the architect
// that owns the issue: the tree root's architect's own claim tells no architect, since the notice
// would reach the claim it is about, and a child's own architect's claim tells the architect above
// that child (record.NoticeStartsAtParent). What each does for it is its prompt's
// (roles/architect.md, roles/controller.md). No earlier release decodes it, so a rollback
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
// later copy of the same acceptance reads, are its prompt's (roles/architect.md). No earlier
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

// BaseMergedRecord is the notice that the pull request another issue's open pull request is based
// on merged (workflow's tellBaseMerged, which writes it through BaseMergedNotice as the daemon
// records that merge). It is written on the issue of the stacked pull request, once for each merge
// and each open pull request the record holds on the merged pull request's branch whose issue the
// daemon records on that repository and project, in whatever phase the merged issue stands, and
// before the merge's close or its pr-merged notice. It names the merged pull request
// (PullRequest), its issue (MergedIssue), the merge commit (MergeCommit), the branch the stacked
// pull request is still based on (Branch) and the stacked pull request (StackedPullRequest); the
// stacked issue is the notice's own issue (NoticeHead.Issue). It moves no phase, slot or hold.
// The notice reaches the architect that owns the stacked issue by the walk every notice of that
// issue takes, which starts at the issue (record.NoticeStartsAtParent): the architect of stacked
// work waits in accepting for that merge, and nothing else tells it. What the merge means for the
// stacked work is its prompt's (roles/architect.md). An earlier release refuses its keys, so a
// rollback deletes its unsent rows first (docs/kubernetes.md, "Rolling back the release that tells
// an architect its base merged"). A row of this kind that an earlier release queued, with its
// facts in a sentence and no record, is published once as it is.
type BaseMergedRecord struct {
	NoticeHead
	PullRequest        string `json:"pull_request"`
	MergedIssue        string `json:"merged_issue"`
	MergeCommit        string `json:"merge_commit"`
	Branch             string `json:"branch"`
	StackedPullRequest string `json:"stacked_pull_request"`
}

// AwaitingChildrenRecord is the notice of a parent that an open Dispatch child holds in
// awaiting_children (workflow's awaitingChildrenNotice), and of its return from there to a phase
// of the architect's own (workflow's ReturnFromChildren). The move in names the phase it left
// (Phase), the start the wait holds (HeldStart) and what that start was for (HeldFor: the daemon's
// own sentence of the trigger, the phase and the role, with no word of any author's), the words of
// another author behind that cause in a block of their own (HeldWords: a review's body, cut at
// OneAct where a person wrote it, or the reason of a worker's move back or of the architect's own
// retry, each by its author at its time) with, where those words are a review's body, the pull
// request (PullRequest, owner/name#n) and GitHub's id of the review (ReviewID), where a cut body is
// read whole (the item's reference dispatch://INFRA-3686's R1 has a cut text carry), the step the
// return starts instead where the pull request has not merged by then (ReturnsTo, absent where it
// is the held start), each open child with its Dispatch status, whether it was released and the
// issue above it that a blocked_by link of its own names (Children), and what the phase-finished
// notice it replaces carried: the worker's summary, by that worker (held to 1,000 characters with
// the rest counted where the replaced completion named a handoff record, and whole where it named
// none), the tester's verdict, and the handoff's reference where the replaced notice had one: its
// phase word, its version and its commit (HandoffPhase, HandoffVersion, HandoffCommit, as
// PhaseFinishedRecord names them). The notice carries the rules for ending a child word for word
// as an earlier release's notice gave them (EndChildRule, record.EndChildRule), which R8 of
// dispatch://INFRA-3686 keeps. The return names the phase it left (Phase, awaiting_children), the
// phase the parent is back in (To), the start the wait held (HeldStart) and why the return took
// it there (Why, a ReturnWhy word). What the wait does and what ends it are the architect's
// prompt's (roles/architect.md).
type AwaitingChildrenRecord struct {
	NoticeHead
	Phase           phase.Phase          `json:"phase,omitempty"`
	To              phase.Phase          `json:"to,omitempty"`
	HeldStart       phase.Phase          `json:"held_start,omitempty"`
	HeldRole        claim.Role           `json:"held_role,omitempty"`
	HeldPosition    int                  `json:"held_position,omitempty"`
	HeldFor         string               `json:"held_for,omitempty"`
	HeldWords       string               `json:"held_words,omitempty" texts:"words"`
	PullRequest     string               `json:"pull_request,omitempty"`
	ReviewID        int64                `json:"review_id,omitempty"`
	ReturnsTo       phase.Phase          `json:"returns_to,omitempty"`
	ReturnsRole     claim.Role           `json:"returns_role,omitempty"`
	ReturnsPosition int                  `json:"returns_position,omitempty"`
	Why             string               `json:"why,omitempty"`
	Children        []OpenChildFacts     `json:"children,omitempty"`
	Summary         string               `json:"summary,omitempty" texts:"words"`
	Verdict         string               `json:"verdict,omitempty"`
	HandoffPhase    string               `json:"handoff_phase,omitempty"`
	HandoffVersion  int                  `json:"handoff_version,omitempty"`
	HandoffCommit   string               `json:"handoff_commit,omitempty"`
	EndChildRule    string               `json:"end_child_rule,omitempty"`
	Words           map[string]WordsMeta `json:"words,omitempty"`
}

// The words of why a parent's return out of awaiting_children took it to a phase of the
// architect's own, where no worker starts (AwaitingChildrenRecord.Why): its pull request merged
// during the wait, or its walk holds no step between the implementer's and the held start.
const (
	ReturnMerged        = "merged"
	ReturnNoStepBetween = "no-step-between"
)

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

// PRClosedOthersOpenRecord is the notice that a pull request of an issue's set closed without
// merging while another pull request of the set that holds the close stays open (workflow's
// tellOthersOpen, at the close or at the end of the read of the tasks' branches the close queued):
// the issue's phase, the closed pull request and each pull request of the set still open (Open),
// each as owner/name#n. The close moves nothing. Its builder is workflow's closedOthersOpenNotice,
// which PRClosedOthersOpenNotice calls with a recorded pull request.
type PRClosedOthersOpenRecord struct {
	NoticeHead
	Phase       phase.Phase `json:"phase,omitempty"`
	PullRequest string      `json:"pull_request,omitempty"`
	Open        []string    `json:"open,omitempty"`
}

// PRLinkFacts is the link a pr-link-refused notice, or the pr-holds-close notice of a refusal,
// names: the pull request (owner/name#n), the refusal (a record.LinkRefusal word), the repository
// a fork's head is in (Fork, "" where GitHub no longer has the fork), the issue that holds the pull
// request (OtherIssue, as dispatch://KEY), and what Legion lacks to read an unserved or unreadable
// one (Detail, the daemon's words).
type PRLinkFacts struct {
	PullRequest string `json:"pull_request,omitempty"`
	Refusal     string `json:"refusal,omitempty"`
	Fork        string `json:"fork,omitempty"`
	OtherIssue  string `json:"other_issue,omitempty"`
	Detail      string `json:"detail,omitempty" texts:"words"`
}

// PRLinkRefusedRecord is the notice that the daemon refused a link of an issue to a pull request
// and took the pull request into no set, told once for each refusal (workflow's refuseLink): a
// fork's pull request (Refusal fork, Fork) or another issue's (Refusal other-issue, OtherIssue).
// The way out is the architect's prompt's. Its builder is workflow's PRLinkRefusedNotice.
type PRLinkRefusedRecord struct {
	NoticeHead
	PRLinkFacts
	Words map[string]WordsMeta `json:"words,omitempty"`
}

// PRHoldsCloseRecord is the notice that pull requests an issue links hold its close, each told once
// for each generation (record.PullRequestLink.ToldAt). The close of a merge in hand and the judge of
// the close in verifying name each link not yet told in Holds, with why it holds the close
// (workflow's tellHolds, PRHoldsCloseSetNotice). A link held refused as unserved or unreadable,
// whose pull request Legion cannot read or see merge, is told at its refusal instead, in PRLinkFacts
// (workflow's refuseLink, PRLinkRefusedNotice). The way out of each hold is the architect's
// prompt's.
type PRHoldsCloseRecord struct {
	NoticeHead
	PRLinkFacts
	Holds []PRHold             `json:"pull_request_holds,omitempty"`
	Words map[string]WordsMeta `json:"words,omitempty"`
}

// PRHold names each untold linked pull request that still holds the issue's close.
type PRHold struct {
	PullRequest string `json:"pull_request"`
	Hold        string `json:"hold"`
}
