package texts

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// This file holds the records of the tasks: the prompts that the daemon sends a session. Render
// writes each of them. A task record holds the words of another author in Words or *Words fields,
// which Render draws as blocks after the fields.

// DesignApprovedWake is the sentence that a resume of a waiting root carries when the root's
// design gate is open. The daemon sends no design-approved notice to a root that waits on a
// person, so this resume is that root's design-approved wake. The architect's skill and the root
// architect's prompt name the sentence by its words, and a sentence a reader's guidance names by
// its words stays word for word (dispatch://INFRA-3686/spec R8).
const DesignApprovedWake = "this resume is your design-approved wake"

// ControllerStartMessage is fixed by the controller's startup contract.
const ControllerStartMessage = "Legion controller start: read your open records and the live state, as step 1 of your role's Workflow says. Then end the turn."

// The words of the act that answered a root's wait (RootResumeRecord.Act), as record.Answer
// names them, and the word of an act that none of them names. ActBasisEnded is the end of a
// step's wait on an ancestor's approval request, which record.Answer names as a changes request
// although no person asked for changes on the root's document (dispatch://INFRA-3320, R1).
const (
	ActApproved         = "approved"
	ActChangesRequested = "changes_requested"
	ActBasisEnded       = "basis_ended"
	ActVersion          = "version"
	ActRetracted        = "retracted"
	ActClosed           = "closed"
	ActAsk              = "ask"
	ActReply            = "reply"
	ActTurn             = "turn"
	ActDeclined         = "declined"
	ActActed            = "acted"
)

// What took the place of a person's approval that answered a root's wait and is no longer their
// word (RootResumeRecord.ApprovalEnded): a later approval, a later changes request, or another
// document now registered on the step.
const (
	ApprovalEndedLaterApproval = "later_approval"
	ApprovalEndedLaterChanges  = "later_changes_request"
	ApprovalEndedOtherDocument = "other_document"
)

// How the step a resume speaks of stands on an ancestor's approval (RootResumeRecord.Basis,
// dispatch://INFRA-3320 R1 and R2): the ancestor's approval that answered the wait opened it; it
// stands open on an ancestor's approval the act did not name; or it waits, closed, on the
// ancestor's open approval request.
const (
	BasisOpened   = "opened"
	BasisStanding = "standing"
	BasisPending  = "pending"
)

// PhaseAssignmentRecord is the task of a phase worker that the daemon starts on a phase
// (workflow's task): the issue's title and the phase, where the worker's work stands (Standing),
// the handoff that ended the phase before it (its phase word and its version, which dispatch
// handoff-read reads), the commit that handoff names, the tester's verdict, and the pull request.
// A role the deployment defines reports a verdict and writes no handoff record, so the phase after
// its step names its report in place of the tester's: the step's place, the role and its verdict
// (ReportStep, ReportRole, ReportVerdict), and the summary the role gave in the report_summary
// block, by that role, at the time it reported (ReportSummary).
// The text of the block of the worker's task, which the owner of the issue wrote in its plan, goes
// last, in the task_text block, by the architect claim that gave that version of the plan, at the
// time it gave it (TaskText): a step's worker and the retro are given one, and the merge never.
// Only a version an owner gave carries it, so a run on Legion's own text of the task default
// (version 0 of a default plan) is given none, and a later version of that plan that an owner gave
// is given the owner's (workflow's standingText).
//
// A move back names the phase it came from (MovedBackFrom), and the words of the role that moved
// it go in the reason block, by that role. A review's rejection names the head it reviewed and
// GitHub's id of the review (ReviewID, absent where the decision an older daemon recorded holds
// none), and the review's body goes in the body block, by its author: where the block names a
// rest, or that more follows, the whole body is that review's on the pull request, the item's
// reference dispatch://INFRA-3686's R1 has a cut text carry. A merger's task at the head that a
// merge forward left names the base the merge brought forward (MergedForward) and that head
// (Landed); that the merger merges that head once the checks the repository requires pass, with no
// new review, is the merger's prompt's (roles/merger.md).
// A retry names who retried (architect, operator, or a
// todo written on the held issue), and the architect's own words go in the reason block. A retry
// of a review round that nothing on its way ends names the round's cause (StuckRound, a
// ReviewStuckRecord cause), its head, the head the reviewer approved where that is other code
// (ReviewedHead), the review that ends it (EndsRound), and why the daemon set aside a review that
// would otherwise have decided it (SetAside). A round GitHub will not merge from names, as its
// review-stuck notice does, the merge state GitHub reports for the head, each check and each
// commit status of that head that did not pass, each check of that head GitHub skipped (skipped)
// with the field that says once that a skipped check ran nothing on the head (each_skipped_check,
// CheckConclusion), the count of the checks that passed (passed), the count of the commit statuses
// that passed (passed_statuses, absent where none did) and the command that lists them. A stopped
// task started again at its first step names what started it (Restarted: a todo
// written on the held issue, or a later version of the owner's plan), and, for a plan, that
// version (PlanVersion) and the stopped tasks it changed (StoppedTasks). An issue whose spec is a
// view on an ancestor's requirement blocks names that ancestor (ViewOf). A retro of an issue whose
// pull request merged, and each retro of no phase (Retro), name the role topic of the tree
// root's architect, where a requirement the retro finds unmet goes (FindingsTo). The return
// of an issue out of awaiting_children, where it waited on open children, names the start the
// wait held (HeldStart) and why it was held (HeldReason: the daemon's own sentence of the cause
// and the open children, with no word of any author's), and gives the words behind that cause, a
// move back's reason or the architect's retry's, in the held_words block, by their author at their
// time (HeldWords). A review that asked for changes holds implementing, whose return starts the
// held task, which carries the review's body in Body, so no person's words reach HeldWords.
//
// A start that an earlier release kept for after its step's wait for its agent (legion-v26.99.0 or
// a later tag before this release; workflow's startTaskOf, record.WaitedStart) kept its report as
// that release's prose, which names no field: the report of the step before (its handoff, its
// commit, the tester's verdict or the report of a role the deployment defines) and the pull request,
// each a sentence. The start after the wait gives it as that release wrote it, trimmed of the
// space its first sentence opened with, in EarlierReleaseReport, and the reason that release kept
// beside it, the move back's or the restart's as that release kept it (the daemon's own sentence or
// another author's words, which that release did not tell apart), in the reason block, with no
// author and no time, since that release kept neither.
//
// A move back out of the retro or the merge is a return for a cause that stays, and it carries
// each open defect a role reported in this generation that no change carries yet (CarriedDefects,
// workflow's carryReturn). The gate's opening of a next change starts its first phase, whose task
// names each reason the change carries, whatever its kind (ChangeReasons, workflow's
// carriedByChange). Each names its id, its kind, the check it is about where it names one, and
// what it says in its text block, by its author at the time it was reported. That the worker's
// work takes each is its prompt's (roles/pod.md).
type PhaseAssignmentRecord struct {
	TaskHead
	Title            string      `json:"title"`
	Phase            phase.Phase `json:"phase"`
	ViewOf           string      `json:"view_of,omitempty"`
	PullRequest      string      `json:"pull_request,omitempty"`
	PullRequestState string      `json:"pull_request_state,omitempty"`
	Standing
	Retro          string `json:"retro,omitempty"`
	Closer         string `json:"closer,omitempty"`
	FindingsTo     string `json:"findings_to,omitempty"`
	HandoffPhase   string `json:"handoff_phase,omitempty"`
	HandoffVersion int    `json:"handoff_version,omitempty"`
	HandoffCommit  string `json:"handoff_commit,omitempty"`
	TesterVerdict  string `json:"tester_verdict,omitempty"`
	ReportStep     int    `json:"report_step,omitempty"`
	ReportRole     string `json:"report_role,omitempty"`
	ReportVerdict  string `json:"report_verdict,omitempty"`
	*Readmission
	EarlierReleaseReport string            `json:"earlier_release_report,omitempty"`
	MovedBackFrom        phase.Phase       `json:"moved_back_from,omitempty"`
	ReviewedHead         string            `json:"reviewed_head,omitempty"`
	ReviewID             int64             `json:"review_id,omitempty"`
	MergedForward        string            `json:"merged_forward,omitempty"`
	Landed               string            `json:"landed,omitempty"`
	Head                 string            `json:"head,omitempty"`
	Retried              string            `json:"retried,omitempty"`
	StuckRound           string            `json:"stuck_round,omitempty"`
	EndsRound            string            `json:"ends_round,omitempty"`
	SetAside             string            `json:"set_aside,omitempty"`
	MergeState           string            `json:"merge_state,omitempty"`
	NotPassed            []CheckConclusion `json:"not_passed,omitempty"`
	Skipped              []string          `json:"skipped,omitempty"`
	EachSkippedCheck     string            `json:"each_skipped_check,omitempty"`
	Neutral              []string          `json:"neutral,omitempty"`
	NotPassedStatuses    []StatusState     `json:"not_passed_statuses,omitempty"`
	Passed               *int              `json:"passed,omitempty"`
	PassedStatuses       int               `json:"passed_statuses,omitempty"`
	ListPassed           string            `json:"list_passed,omitempty"`
	Restarted            string            `json:"restarted,omitempty"`
	PlanVersion          int               `json:"plan_version,omitempty"`
	StoppedTasks         []string          `json:"stopped_tasks,omitempty"`
	CarriedDefects       []ChangeReason    `json:"carried_defects,omitempty"`
	ChangeReasons        []ChangeReason    `json:"change_reasons,omitempty"`
	HeldStart            phase.Phase       `json:"held_start,omitempty"`
	HeldRole             claim.Role        `json:"held_role,omitempty"`
	HeldPosition         int               `json:"held_position,omitempty"`
	HeldReason           string            `json:"held_reason,omitempty"`
	HeldWords            *Words            `json:"held_words"`
	Reason               *Words            `json:"reason"`
	Body                 *Words            `json:"body"`
	ReportSummary        *Words            `json:"report_summary"`
	TaskText             *Words            `json:"task_text"`
}

// Retro is the case of a retro of no phase (PhaseAssignmentRecord.Retro). Closer names who
// can close an issue whose pull request merged into another issue's branch, and is set only
// for RetroMergedIntoBranch. The worker prompt gives each case's steps.
const (
	RetroAfterClose              = "after_close"
	RetroBesideMerge             = "beside_merge"
	RetroMergedBeforeMerge       = "merged_before_merge"
	RetroMergedIntoBranch        = "merged_into_branch"
	RetroCloserPerson            = "person"
	RetroCloserPersonOrArchitect = "person_or_architect"
)

// ChangeReason is one reason of a next change, or one defect a return carried, as a phase
// assignment names it (PhaseAssignmentRecord.CarriedDefects, ChangeReasons): its id, its kind (a
// record.DefectKind word: check, production, defect or request), the check it is about (empty
// where it names none, so every row of the list has the same keys, as a list of records must),
// and what it says in the text block (Text), by its author at the time it was reported: the role
// that reported a defect, who asked for a request, and the daemon for a check's or a production
// check's fail. The block names its path, such as change_reasons[1].text.
type ChangeReason struct {
	ID    int64  `json:"id"`
	Kind  string `json:"kind"`
	Check string `json:"check"`
	Text  *Words `json:"text"`
}

// Standing is where a phase worker's work stands, which its phase assignment and its resume task
// both name (workflow's standingPart), since a worker resumed in a fresh session has no earlier
// task to read it from. Every start names its working copy: the issue's branch, which its
// workspace's bookmark names (claim.IssueBranch), and the directory the runtime starts the worker
// in, where it gives one: the issue's workspace or the task working copy, shared by every role
// (workflow's WorkingCopy). An issue with plan rows also
// names its one task (the plan task's
// id) and the task's steps, each as its plan writes it, in the order they run, each at its place
// from 1; Legion runs its retro and its merge after them. A step's worker names its place in the
// task (Step, of len(Steps)) and each step before it whose role's completion named a handoff
// record (Reported). The retro and the merge run no step of the task, so their worker names the
// task and its steps alone: the merger reads from them whether the task has a reviewer step. An
// issue with no plan rows names the working copy alone, and a task with no task field is such an
// issue's.
type Standing struct {
	Branch             string              `json:"branch,omitempty"`
	Directory          string              `json:"directory,omitempty"`
	Task               string              `json:"task,omitempty"`
	Step               int                 `json:"step,omitempty"`
	Steps              []string            `json:"steps,omitempty"`
	Reported           []StepReport        `json:"reported,omitempty"`
	LinkedPullRequests []LinkedPullRequest `json:"linked_pull_requests,omitempty"`
	NoOwnPullRequest   bool                `json:"no_own_pull_request,omitempty"`
}

// LinkedPullRequest names an open linked pull request or a link whose unresolved hold matters.
// Approval is present only where the merging task knows whether the recorded approval stands.
type LinkedPullRequest struct {
	PullRequest string `json:"pull_request"`
	Head        string `json:"head"`
	Approval    *bool  `json:"approval"`
	Hold        string `json:"hold"`
}

// Readmission identifies the person's todo that a resumed start serves.
type Readmission struct {
	Root string `json:"readmitted_issue,omitempty"`
	Seq  int64  `json:"readmitted_seq,omitempty"`
}

// StepReport is one step before a worker's step that reported: its place in the task, its role
// as the plan writes it, and the handoff record its role's completion of that step named, by its
// phase word and its version (decision 9 of dispatch://INFRA-3686's plan), which dispatch
// handoff-read reads. A step whose role writes no handoff (the owner's acceptance) has none.
type StepReport struct {
	Step           int    `json:"step"`
	Role           string `json:"role"`
	HandoffPhase   string `json:"handoff_phase"`
	HandoffVersion int    `json:"handoff_version"`
}

// PhaseResumeRecord is the task of a worker started for a phase already under way
// (workflow's Engine.ResumeTask): the issue's title, the phase, the ancestor its spec is a view on
// (ViewOf), where the worker's work stands (Standing) and, last, the text of its task's block in
// the task_text block, as a phase assignment names them.
type PhaseResumeRecord struct {
	TaskHead
	Title            string      `json:"title"`
	Phase            phase.Phase `json:"phase"`
	ViewOf           string      `json:"view_of,omitempty"`
	PullRequest      string      `json:"pull_request,omitempty"`
	PullRequestState string      `json:"pull_request_state,omitempty"`
	Standing
	TaskText *Words `json:"task_text"`
}

// RootResumeRecord is the task that an answered root's architect resumes with (workflow's
// resumeTask).
//
// The act: what answered the wait (Act, one of the Act words), who acted and when, the ask it
// answered as a dispatch:// link, and the version the act was about. GateOffAtAnswer says that
// the design gate was off when the wait was answered. ClosedBy names who closed the ask. Options
// are the options the answer chose. DispatchWords are the sentences Dispatch wrote for the asking
// agent on a decline. ActDocument is the document a person's review or a newer version that
// answered was of, as a dispatch:// link, where it is not the document of the step in question
// (Document): under a deployment that gates more than one step the two can differ.
//
// A person's review that answered and is no longer their word: an approval that a later approval
// replaced, that a later changes request cleared, or whose step holds another document now
// (ApprovalEnded, one of the ApprovalEnded words, with LaterApproval, the version of that later
// approval, or OtherDocument, the artifact id of the document now registered on the step); an
// approval that still stands below a newer version that closed the gate (ApprovalStands, and
// ApprovalNotCurrent where Dispatch's verdict, which this gate follows, does not report that
// approval current for that newer version, or owes its digest, dispatch://INFRA-6065); a
// changes request a later approval superseded (LaterApproval, and no reason, since the person's
// word is that approval), and one of a document since replaced (OtherDocument).
//
// The ancestor's approval the step stands on (dispatch://INFRA-3320, R1 and R2): how (Basis, one
// of the Basis words), the ancestor's document for the step as a dispatch:// link, the version of
// it the approval stands for or that the request asks them to approve (no version a person
// approved: a Dispatch that sends a digest verdict can report the approval standing for a later
// one, dispatch://INFRA-6065 R5), and, for a step that waits on
// the request, that request as a dispatch:// link (BasisAsk). No person approved the root's
// version of a step that an ancestor's approval opened. BasisEnded is each end of a step's wait
// on an ancestor's request as the daemon recorded it: the end that answered the wait first, where
// it did (ActBasisEnded), then each that came after the act that answered. ActOnBasis says that a
// changes request of the document the review was of (ActDocument, which is not the step in
// question's where the two differ) was followed by an ancestor's approval that opened that step;
// the root architect's prompt (roles/architect-root.md) says what that means for the review. A step
// that an ancestor's approval opened and that stands open on another ancestor's approval now,
// because a registration on another basis came between the answer and the send, keeps Basis opened
// and the approval that opened it in BasisDocument and BasisVersion, and names the approval it
// stands on now (StandingDocument, with its version in StandingVersion), which is what says that it
// stands open on another approval.
//
// The gate of the step in question now, wherever that step has a gate, whatever the act: its
// document as a dispatch:// link (Document), its latest version, whether it is open, and whether
// the design gate is armed. An open gate whose person approved a version other than the one it
// stands at names the version the person approved (ApprovedVersion) and the version Dispatch's
// verdict reports that approval current for (CurrentFor), which is the version the gate stands
// at: below DocumentVersion while a newer version owes its digest (dispatch://INFRA-6065 R3). A
// step with no gate, as a question asked before any step of the gate
// was registered has, names no gate state: GateOpen is nil, as an earlier release's resume wrote no gate
// sentence for it, and so is GateArmed, but on an approval (ActApproved). An approval of such a
// step names GateArmed all the same; the root architect's prompt (roles/architect-root.md) says what
// GateArmed means for whether a person approved. A document an approval, a changes request or a
// version answered the wait on is that document too, but where ActDocument names another.
// LaterChangesVersion is a changes request made after the wait began that did not answer it, made
// on that document, whose reason goes in the later_reason block with its author and time.
//
// What is still with the person: the asks (dispatch:// links), and ApprovalRequest, the version of
// the document whose approval request is with the person. What waits on the architect: the asks
// (dispatch:// links), and RequestOpen, that the approval request's thread is open.
//
// The words of the act go in blocks: the answer, the reply, the reason of a changes request and
// the note of a decline, each bounded at OneAct, or at EachOfSeveral each where the task also
// carries a later changes request's reason. Where the gate is open, the task keeps
// DesignApprovedWake word for word.
type RootResumeRecord struct {
	TaskHead
	Act                 string    `json:"act"`
	By                  string    `json:"by,omitempty"`
	At                  time.Time `json:"at,omitzero"`
	Ask                 string    `json:"ask,omitempty"`
	Document            string    `json:"document,omitempty"`
	ActDocument         string    `json:"act_document,omitempty"`
	Version             int       `json:"version,omitempty"`
	GateOffAtAnswer     bool      `json:"gate_off_at_answer,omitempty"`
	ClosedBy            string    `json:"closed_by,omitempty"`
	Options             []string  `json:"options,omitempty"`
	DispatchWords       string    `json:"dispatch_words,omitempty"`
	ApprovalEnded       string    `json:"approval_ended,omitempty"`
	ApprovalStands      bool      `json:"approval_stands,omitempty"`
	ApprovalNotCurrent  bool      `json:"approval_not_current,omitempty"`
	ApprovedVersion     int       `json:"approved_version,omitempty"`
	CurrentFor          int       `json:"current_for,omitempty"`
	LaterApproval       int       `json:"later_approval,omitempty"`
	OtherDocument       string    `json:"other_document,omitempty"`
	Basis               string    `json:"basis,omitempty"`
	BasisDocument       string    `json:"basis_document,omitempty"`
	BasisVersion        int       `json:"basis_version,omitempty"`
	BasisAsk            string    `json:"basis_ask,omitempty"`
	StandingDocument    string    `json:"standing_document,omitempty"`
	StandingVersion     int       `json:"standing_version,omitempty"`
	BasisEnded          []string  `json:"basis_ended,omitempty"`
	ActOnBasis          bool      `json:"act_on_basis,omitempty"`
	DocumentVersion     int       `json:"document_version,omitempty"`
	GateOpen            *bool     `json:"gate_open,omitempty"`
	GateArmed           *bool     `json:"gate_armed,omitempty"`
	LaterChangesVersion int       `json:"later_changes_version,omitempty"`
	WithPerson          []string  `json:"with_person,omitempty"`
	ApprovalRequest     int       `json:"approval_request,omitempty"`
	WaitingOnYou        []string  `json:"waiting_on_you,omitempty"`
	RequestOpen         bool      `json:"request_open,omitempty"`
	Answer              *Words    `json:"answer"`
	Reply               *Words    `json:"reply"`
	Reason              *Words    `json:"reason"`
	Note                *Words    `json:"note"`
	LaterReason         *Words    `json:"later_reason"`
}

// Kept is DesignApprovedWake where the design gate is open at the resume.
func (r RootResumeRecord) Kept() []string {
	if r.GateOpen == nil || !*r.GateOpen {
		return nil
	}
	return []string{DesignApprovedWake}
}

// The words of what woke a look of a production check (CheckLookRecord.WokenBy). WokenByResult is a
// result of a check recorded after the check closed as not run (CheckLookRecord.ResultOf names the
// check), and WokenByRead a read of the checks after that close in which each check passes.
const (
	WokenByMerge  = "merge"
	WokenByBound  = "bound"
	WokenByNamed  = "named"
	WokenByRetry  = "retry"
	WokenByResult = "result"
	WokenByRead   = "read"
)

// The rule of a look's verdict, which every look's task states: a requirement of the issue that
// only the deploy can show and that a look observes as not met is a fail, on every look, the last
// among them (CheckLookRecord.NotMetRequirement), whose reason starts the next change of the issue;
// one that is still unobserved is a pending, on every look (CheckLookRecord.UnobservedRequirement);
// the last look's pending closes the check as not run (CheckLookRecord.Pending); and a last look
// that nobody reported gives no verdict, and the daemon closes the check as not run, which is no
// pass (CheckLookRecord.Unreported).
const (
	LookNotMetRequirement     = "fail"
	LookUnobservedRequirement = "pending"
	LastLookPending           = "not_run"
	LastLookUnreported        = "not_run"
)

// Where a check a look runs records its result (LookCheck.ResultAt): a check of the code at a commit
// of the merge's branch that holds the merge commit, and a check of production or of the graph at the
// commit of the build the live system runs, which holds the merge commit.
const (
	ResultAtMergeBranch = "merge_branch"
	ResultAtLiveBuild   = "live_build"
)

// LookCheck is one check of the issue's Verification document a look runs (CheckLookRecord.Checks):
// its block id, when it runs, as the document says it, and where its result is recorded (ResultAt).
type LookCheck struct {
	Check             string `json:"check"`
	When              string `json:"when"`
	ResultAt          string `json:"result_at"`
	Repository        string `json:"repository"`
	ResultBasis       string `json:"result_basis"`
	NoApplicableMerge bool   `json:"no_applicable_merge"`
}

// LookIDKey is the key of the field that gives a look's id in a look's task (the json key of
// CheckLookRecord.LookID), so the task has the line `look_id: <id>`. The operator claim view finds
// each such line by it and withholds the id (api's withheldLookIDLines).
const LookIDKey = "look_id"

// CheckLookRecord is the task of a look of an issue's production check, which runs after its merge
// while its close waits for the checks of its goal (workflow's checkTask). Its first line is its
// lead, kept word for word, since the legion tool's description names it; the lead names the issue
// and its title, so they are no fields.
//
// The fields: the look, what woke it (one of the WokenBy words), the cause of a retried look
// that nobody reported, the check whose result woke it (ResultOf), whether it is the last look,
// the rule of every look's verdict (NotMetRequirement and UnobservedRequirement, the Look words)
// and, beside it on the last look alone, the rest of that look's rule (Pending and Unreported, the
// LastLook words), the pull request, the merge commit (absent where the record holds none), each
// check the look runs with where its result is recorded (Checks), that a decoded read names none
// (NoChecks), or that the read is unusable (UnreadChecks), and the check's bound with the
// time it comes due (LastLook, the check's bound_at). The last look starts at that time, or, while
// a look is still open then, a look's bound later each time (workflow's checkBound), so LastLook
// is when the bound comes due rather than when the last look starts. The bound is in whole days
// (BoundDays) where it is whole days, and otherwise as Go writes the duration (BoundDuration,
// such as 36h0m0s, 1h30m0s or 0s), exact to the nanosecond: cut to whole days it would be no
// bound the check has, and a decimal number of hours names most bounds under an hour only nearly.
// The pending summary that named the wake goes in the summary block, by the checking role. A spec
// that is a view on an ancestor's requirement blocks names that ancestor (ViewOf, as every phase
// task of the issue does), CheckOpenedAt is when the check opened, the time a look's evidence is
// read from, and LookID is the look's own id.
// The report names both back, from this task alone: the task is the one text that gives the role
// the id, which is a secret (dispatch://INFRA-3518's R3).
type CheckLookRecord struct {
	Issue                 string      `json:"-"`
	Title                 string      `json:"-"`
	Kind                  Kind        `json:"kind"`
	ViewOf                string      `json:"view_of,omitempty"`
	Look                  int         `json:"look"`
	CheckOpenedAt         string      `json:"check_opened_at,omitempty"`
	LookID                string      `json:"look_id,omitempty"`
	WokenBy               string      `json:"woken_by"`
	RetryOf               string      `json:"retry_of,omitempty"`
	ResultOf              string      `json:"result_of,omitempty"`
	Last                  bool        `json:"last,omitempty"`
	NotMetRequirement     string      `json:"not_met_requirement,omitempty"`
	UnobservedRequirement string      `json:"unobserved_requirement,omitempty"`
	Pending               string      `json:"pending,omitempty"`
	Unreported            string      `json:"unreported,omitempty"`
	PullRequest           string      `json:"pull_request"`
	MergeCommit           string      `json:"merge_commit,omitempty"`
	Checks                []LookCheck `json:"checks,omitempty"`
	NoChecks              bool        `json:"no_checks,omitempty"`
	UnreadChecks          *Words      `json:"unread_checks"`
	FreshReadAsked        bool        `json:"fresh_read_asked,omitempty"`
	ProductionTarget      string      `json:"production_target,omitempty"`
	BoundDays             int         `json:"bound_days,omitempty"`
	BoundDuration         string      `json:"bound_duration,omitempty"`
	LastLook              time.Time   `json:"last_look,omitzero"`
	Summary               *Words      `json:"summary"`
}

// Lead is the first line of the look task: Production check of <KEY>: <title>. The title is a
// person's or a session's, and Dispatch keeps a line break inside a title, so the lead writes each
// line break of it as a space (oneLine): the lead stays one line, and no part of a title starts a
// line of the task, such as a second field or the opening tag of a block.
func (r CheckLookRecord) Lead() string {
	return "Production check of " + r.Issue + ": " + oneLine(r.Title) + "."
}

// oneLine is text with each character that breaks a line written as a space: the line feed, the
// carriage return, the vertical tab, the form feed, and the three that TOON has no escape for
// (unescapedBreak). Text with none is returned as it is.
func oneLine(text string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n', r == '\v', r == '\f', r == '\r', unescapedBreak(r):
			return ' '
		}
		return r
	}, text)
}

// The shapes of a root architect's start task (ArchitectStartRecord.Shape), one for each shape of
// workflow's ArchitectStartTask.
const (
	ShapeFreshTree         = "fresh-tree"
	ShapeCarriedPhase      = "carried-phase"
	ShapeGateStanding      = "gate-standing"
	ShapeGateOpen          = "gate-open"
	ShapeEarlierGeneration = "earlier-generation"
)

// ArchitectStartRecord is the first task of a root architect (workflow's ArchitectStartTask),
// in one of its shapes. The kept decisions that a start names go before it, as a task of their own
// (KeptDecisionsRecord).
//
// The facts and the first act that dispatch://INFRA-2614's R3 gives each shape: the shape, the
// run the tree is open at (Generation: workflow's record.Issue.TreeRun), whether the root holds an
// admission slot, the phase the root stands in, whether the hand-over that carried a root in
// brought its design gate (GateCarried) and whether its pull request has merged (Merged), and,
// where that merge went into another issue's branch, which is no merge of the root and leaves it
// in merging, that pull request (MergedPullRequest, owner/name#n) and the branch it merged into
// (MergedInto); whether the daemon starts the worker of that phase, whether a member of the tree
// runs, the gate step by step, the steps the deployment gates, the first act as words (FirstAct,
// such as claim, write_spec, decompose, request_approval and register_gate), whether the
// architect decomposes the tree, what the root's own first phase waits for (such as gate, slot,
// children and blockers), and whether nothing else starts the tree. What a merged root does next,
// and who closes a root whose merge went into another issue's branch, is the root architect's
// prompt's (roles/architect-root.md).
type ArchitectStartRecord struct {
	TaskHead
	Shape              string          `json:"shape"`
	Generation         uint64          `json:"generation"`
	HoldsSlot          bool            `json:"holds_slot,omitempty"`
	Phase              phase.Phase     `json:"phase"`
	GateCarried        *bool           `json:"gate_carried,omitempty"`
	Merged             bool            `json:"merged,omitempty"`
	MergedPullRequest  string          `json:"merged_pull_request,omitempty"`
	MergedInto         string          `json:"merged_into,omitempty"`
	DaemonStartsWorker *bool           `json:"daemon_starts_worker,omitempty"`
	MembersRun         bool            `json:"members_run,omitempty"`
	Gates              []ArchitectGate `json:"gates,omitempty"`
	Gated              []string        `json:"gated,omitempty"`
	FirstAct           []string        `json:"first_act"`
	Decompose          bool            `json:"decompose"`
	FirstPhaseWaitsFor []string        `json:"first_phase_waits_for,omitempty"`
	NothingElseStarts  bool            `json:"nothing_else_starts_it,omitempty"`
}

// The states of a design-gate step in a start task (ArchitectGate.State). A step open on an
// ancestor's approval (GateOpenOnBasis) lets the tree's work past it as an approval does, and no
// person approved the root's own version of it (dispatch://INFRA-3320, R2).
const (
	GateUnregistered     = "unregistered"
	GateRegistered       = "registered"
	GateApproved         = "approved"
	GateOpenOnBasis      = "open-on-basis"
	GateChangesRequested = "changes-requested"
	GateUnanswered       = "unanswered"
)

// ArchitectGate is one step of a root's design gate in a start task: the step, its document as a
// dispatch:// link, or as the bare artifact reference (ArtifactReference) where neither the
// daemon's record nor Dispatch, asked when the daemon queued the task or wrote it again at its
// send, named the issue that holds it, the version registered (0 where the step is not
// registered), and its state (one of the Gate words). A step open on an ancestor's approval names
// that approval: the ancestor (BasisIssue), its document for the step as a dispatch:// link and
// the version of it the approval stands for (no version a person approved). A step that stands
// approved on Dispatch's verdict, where a person approved an older version than the one the
// verdict reports the approval current for (dispatch://INFRA-6065 R3), names the version the
// person approved (ApprovedVersion) and the version the approval stands for (CurrentFor); every
// other step leaves the five empty, so each row of a gates table holds the same fields.
type ArchitectGate struct {
	Step            string `json:"step"`
	Document        string `json:"document"`
	Version         int    `json:"version"`
	State           string `json:"state"`
	ApprovedVersion int    `json:"approved_version"`
	CurrentFor      int    `json:"current_for"`
	BasisIssue      string `json:"basis_issue"`
	BasisDocument   string `json:"basis_document"`
	BasisVersion    int    `json:"basis_version"`
}

// NameStartDocuments is task, the text of an architect-start task as Render writes it
// (workflow's ArchitectStartTask), with the document of each gate step that it gives as an
// artifact reference (ArtifactReference) given instead as the document name answers for that step
// and artifact, where it answers one. It reads the gates rows of the task's own record alone: the
// last record of the text, after the kept decisions a task can carry before it, whose blocks hold
// a person's words. A row it names is written as Render writes a row, so a task whose gates give
// no artifact reference, or one name answers nothing for, comes back as it was.
func NameStartDocuments(task string, name func(step, artifact string) (string, bool)) string {
	if !strings.Contains(task, artifactPath) {
		return task
	}
	lines := strings.Split(task, "\n")
	kind := encodeKey("kind") + ": " + encodeStringLiteral(string(ArchitectStart))
	from := -1
	for i, line := range lines {
		if line == kind {
			from = i
		}
	}
	if from < 0 {
		return task
	}
	for i := from + 1; i < len(lines); i++ {
		fields, count, ok := gatesHeader(lines[i])
		if !ok {
			continue
		}
		step, document := slices.Index(fields, "step"), slices.Index(fields, "document")
		for j := i + 1; step >= 0 && document >= 0 && j <= i+count && j < len(lines); j++ {
			lines[j] = nameRowDocument(lines[j], len(fields), step, document, name)
		}
		i += count
	}
	return strings.Join(lines, "\n")
}

// gatesHeader is the field names and the row count of line where it is the header of a gates
// table as formatHeader writes it (gates[2]{step,document,version,state,basis_issue,basis_document,basis_version}:).
func gatesHeader(line string) ([]string, int, bool) {
	rest, found := strings.CutPrefix(line, encodeKey("gates")+"[")
	if !found {
		return nil, 0, false
	}
	count, names, found := strings.Cut(rest, "]{")
	if !found {
		return nil, 0, false
	}
	rows, err := strconv.Atoi(count)
	if err != nil {
		return nil, 0, false
	}
	names, found = strings.CutSuffix(names, "}:")
	if !found {
		return nil, 0, false
	}
	return strings.Split(names, toonDelimiter), rows, true
}

// nameRowDocument is line, one row of a gates table width cells wide, with its document cell (at
// document) named as name answers for its step cell (at step) where that cell is an artifact
// reference written unquoted, as Render writes one whose id needs no quote. Any other row comes
// back as it was.
func nameRowDocument(line string, width, step, document int, name func(step, artifact string) (string, bool)) string {
	row, indented := strings.CutPrefix(line, toonIndent)
	if !indented {
		return line
	}
	cells := strings.Split(row, toonDelimiter)
	if len(cells) != width {
		return line
	}
	artifact, bare := ArtifactOfReference(cells[document])
	if !bare || encodeStringLiteral(ArtifactReference(artifact)) != cells[document] || encodeStringLiteral(cells[step]) != cells[step] {
		return line
	}
	named, ok := name(cells[step], artifact)
	if !ok {
		return line
	}
	cells[document] = encodeStringLiteral(named)
	return toonIndent + strings.Join(cells, toonDelimiter)
}

// KeptDecisionsRecord is the task that names what a person decided on a tree while nobody in it
// could hear it (workflow's KeptDecisionsTask): each decision, and the approval that a
// re-admission kept (the step, its document as a dispatch:// link, the version a person approved
// and the version the document has reached since: the greater of the one kept with the approval
// and the one the step's gate records, a version that owes Dispatch's digest included).
type KeptDecisionsRecord struct {
	TaskHead
	Kept             []KeptDecision `json:"kept,omitempty"`
	ApprovalStep     string         `json:"approval_step,omitempty"`
	ApprovalDocument string         `json:"approval_document,omitempty"`
	Approved         int            `json:"approved,omitempty"`
	Latest           int            `json:"latest,omitempty"`
}

// KeptDecision is one decision a kept-decisions task names: its reference (a dispatch:// link),
// the issue it was made on, what the person did (a record.DecisionKind word), who and when, the
// options the answer chose, joined by a comma and a space, and the words of the act in the answer
// block, bounded at OneAct where the task names one decision and at EachOfSeveral each where it
// names several. The block names its path, such as kept[1].answer.
type KeptDecision struct {
	Ref      string    `json:"ref"`
	Issue    string    `json:"issue"`
	Decision string    `json:"decision"`
	By       string    `json:"by"`
	At       time.Time `json:"at"`
	Options  string    `json:"options"`
	Answer   *Words    `json:"answer"`
}

// PodWakeRecord is the task of a role whose released pod a wake brought back (workflow's
// WakeTask). Wake is the wake's word (pods.WakeChecks and the others), and StoppedBy what stopped
// the session the wake brings back: an idle release, which took the pod, or a project's pause,
// which kept the pod, its workspace and the work not pushed, unless a later release of the pod that
// did not stop the session took the pod (StoppedByRelease, StoppedByPause).
//
// A CI settlement names the pull request, the head, the issue's phase, the checks and the commit
// statuses that did not pass, the checks GitHub skipped (skipped) with the field that says once
// that a skipped check ran nothing on the head (each_skipped_check, CheckConclusion), the count of
// the checks that passed (passed), the count of the commit statuses that passed (passed_statuses,
// absent where none did) and the command that lists them. A message to the role's
// topic names the topic and the facts dispatch://INFRA-2846's R7 requires: how long Envoy keeps a
// role message, the field a kept card shows, that a kept card can come before this task, that a
// kept card whose time ended before the session came back does not reach it (ExpiredDoesNotReach),
// that Envoy tells the sender when it drops one, the setting a message that is not kept is sent
// with, and that its sender sends it again. A message to the session names the session and the
// facts dispatch://INFRA-3360's R3 has the woken role's task give: a message that Envoy or
// Dispatch stored for the session reaches it in this session (StoredReachesSession), for as long
// as the store keeps it after it was stored (StoredFor), and a direct Envoy message that Envoy
// refused reaches it only when its sender sends it again (RefusedSenderSendsAgain). A message
// published on a topic the session follows names the topic and the facts that Envoy kept the
// session's subscriptions (SubscriptionsKept), that the message and every other one published on
// the topics the session follows while it was away reach it from its own consumer
// (FollowedFromOwnConsumer), possibly before this task (FollowedMayComeFirst). The backstop names
// the role it was armed for. A wake of another word gives its detail.
type PodWakeRecord struct {
	TaskHead
	Wake                    string            `json:"wake"`
	PullRequest             string            `json:"pull_request,omitempty"`
	Head                    string            `json:"head,omitempty"`
	Phase                   phase.Phase       `json:"phase,omitempty"`
	NotPassed               []CheckConclusion `json:"not_passed,omitempty"`
	Skipped                 []string          `json:"skipped,omitempty"`
	EachSkippedCheck        string            `json:"each_skipped_check,omitempty"`
	Neutral                 []string          `json:"neutral,omitempty"`
	NotPassedStatuses       []StatusState     `json:"not_passed_statuses,omitempty"`
	Passed                  *int              `json:"passed,omitempty"`
	PassedStatuses          int               `json:"passed_statuses,omitempty"`
	ListPassed              string            `json:"list_passed,omitempty"`
	Topic                   string            `json:"topic,omitempty"`
	KeptFor                 string            `json:"kept_for,omitempty"`
	KeptCardField           string            `json:"kept_card_field,omitempty"`
	KeptCardMayComeFirst    bool              `json:"kept_card_may_come_first,omitempty"`
	ExpiredDoesNotReach     bool              `json:"expired_does_not_reach,omitempty"`
	SenderToldOfDrop        bool              `json:"sender_told_of_drop,omitempty"`
	NotKeptWith             string            `json:"not_kept_with,omitempty"`
	SenderSendsAgain        bool              `json:"sender_sends_again,omitempty"`
	Session                 string            `json:"session,omitempty"`
	StoredReachesSession    bool              `json:"stored_reaches_session,omitempty"`
	StoredFor               string            `json:"stored_for,omitempty"`
	RefusedSenderSendsAgain bool              `json:"refused_sender_sends_again,omitempty"`
	SubscriptionsKept       bool              `json:"subscriptions_kept,omitempty"`
	FollowedFromOwnConsumer bool              `json:"followed_from_own_consumer,omitempty"`
	FollowedMayComeFirst    bool              `json:"followed_may_come_first,omitempty"`
	ArmedFor                string            `json:"armed_for,omitempty"`
	Detail                  string            `json:"detail,omitempty"`
	RetroAfterClose         bool              `json:"retro_after_close,omitempty"`
	RetroWithinHours        int               `json:"retro_within_hours,omitempty"`
	StoppedBy               string            `json:"stopped_by"`
}

// The words of what stopped the session a wake brings back (PodWakeRecord.StoppedBy): an idle
// release, which took the pod; a project's pause, which kept it; or an idle release that was
// cancelled before it finished, so the pod never went away and the session, the workspace and any
// work not pushed are as the role left them.
const (
	StoppedByRelease          = "release"
	StoppedByPause            = "pause"
	StoppedByCancelledRelease = "release_cancelled"
	StoppedByWorkflowLeft     = "workflow_left"
)

// ControllerStartRecord is the controller's start message. It has no field: its text is
// ControllerStartMessage, word for word.
type ControllerStartRecord struct{}

// Kept is ControllerStartMessage.
func (ControllerStartRecord) Kept() []string {
	return []string{ControllerStartMessage}
}

// The audiences of news of an approved design (DesignNewsRecord.Audience): the session that holds
// the issue's phase, told what changed for that issue, and the tree root's architect, told of the
// whole tree in one summary.
const (
	NewsToHolder        = "holder"
	NewsToRootArchitect = "root_architect"
)

// The words of what one item of news says changed (DesignNewsItem.Changes).
const (
	// NewsChangesListed is a pair whose changed sections and blocks the rows of sections and blocks
	// that name the item list.
	NewsChangesListed = "listed"
	// NewsChangesNoneNamed is a pair Dispatch read and named no changed section or block of.
	NewsChangesNoneNamed = "none_named"
	// NewsChangesUnavailable is a pair Dispatch could not answer for, so nothing names what
	// changed; the item's reason block says why.
	NewsChangesUnavailable = "unavailable"
	// NewsChangesSameText is a new version that holds the same text as the version taken.
	NewsChangesSameText = "same_text"
	// NewsChangesAskBlocksOnly is a new version that differs from the version taken only in
	// ask blocks.
	NewsChangesAskBlocksOnly = "ask_blocks_only"
	// NewsChangesNoPair is an item with no earlier version to compare with: none was approved
	// before it (taken 0), or the version taken could not be read (taken null, its reason block
	// saying why).
	NewsChangesNoPair = "no_pair"
)

// The units of a document that a section row of news names (DesignNewsSection.Unit): a `##`
// section, or a run of the text outside every section, by where it stands: before the first
// section, after the `##` section directly before it, or nowhere Dispatch names.
const (
	NewsUnitSection            = "section"
	NewsUnitBeforeFirstSection = "before_first_section"
	NewsUnitAfterSection       = "after_section"
	NewsUnitOutsideSections    = "outside_sections"
)

// NewsBlockOther is the type a block row of news gives a block whose type the daemon does not
// name (DesignNewsBlock.Type), whose type as the document gives it goes in its other_type block.
const NewsBlockOther = "other"

// What a member of a tree is told of an approved version, in its root architect's summary
// (DesignNewsMember.Told): a task tells it now; the news waits until its holder takes the task it
// already holds; the next start of its phase carries it; the root architect answers it itself;
// nothing; or nothing yet.
const (
	NewsToldNow           = "now"
	NewsToldWhenTaskTaken = "when_task_taken"
	NewsToldAtNextStart   = "at_next_start"
	NewsToldByYou         = "by_you"
	NewsToldNothing       = "nothing"
	NewsToldNothingYet    = "not_yet"
)

// Why a member of a tree is told nothing, or nothing yet (DesignNewsMember.Why): no version it is
// owed changes its work; only the root's checks changed; its phase already took the approved
// version; it has not started; it waits on a person; it stands in held, whatever holds it (its
// stopped task, the issues beneath it or its failed worker), and the release that moves it back
// into a phase carries what it is owed then; it waits on its open children, and the return that
// moves it back into its phase once no child of it is open carries what it is owed then; its work
// is done; its status takes it out of the workflow; its pull request has merged; or the gate
// closed again before the summary was sent.
const (
	NewsWhyWorkUnchanged    = "work_unchanged"
	NewsWhyRootChecksOnly   = "root_checks_only"
	NewsWhyAlreadyTaken     = "already_taken"
	NewsWhyNotStarted       = "not_started"
	NewsWhyWaitsOnPerson    = "waits_on_person"
	NewsWhyStopped          = "stopped"
	NewsWhyAwaitingChildren = "awaiting_children"
	NewsWhyDone             = "done"
	NewsWhyOutOfWorkflow    = "out_of_workflow"
	NewsWhyMerged           = "merged"
	NewsWhyGateClosed       = "gate_closed"
)

// DesignNewsRecord is the news of an approved design that a task carries to one audience
// (workflow's RenderNews): a task of its own, or the record after a start's own record, joined to
// it by Joined. A task can carry several, one for each audience it speaks
// to. dispatch://INFRA-175's R2, R3 and R5 have it name the changed sections and checks of each
// document, and, for the root's architect, each issue of the tree with what changed for it; the
// readers' prompts give the answers its Design 7 names.
//
// The issue it speaks of and its tree, its audience (a NewsTo word) and, for the holder, the
// phase the reader holds the issue in, and, where that phase is accepting, the phases a move back
// of the issue reaches (Back: the phases of the steps of its task before the acceptance, which a
// request_backward_move may name). Where the gate's opening is owed to the audience, the gate as
// it stands at the send, with the fields a gate-moved message gives (GateMovedRecord): open or
// closed (Gate, a Gate word), the step, the step's document as a dispatch:// link, the artifact,
// the version, and what the gate does to a merge (Merge, a Merge word); none where it is not owed.
//
// Each item is one step's approved version (Items), each section and each block that changed is a
// row naming the index of its item in Items (Sections, Blocks), and, in the root architect's
// summary, each member of the tree is a row (Members), each item a member is owed a row naming
// the member and the index of its item (Owed), and each phase a move back of a member the root
// architect answers itself in accepting reaches a row naming the member and the phase
// (MemberBack). Dispatch's reason, a section's heading, a block's id and a type the daemon does
// not name are another author's words, each in a block of its row.
//
// GateApprovedVersion is the version a person approved where the opening's gate (Gate, GateVersion)
// opened on Dispatch's verdict that an older approval stands for the version it opened at
// (GateMovedRecord.ApprovedVersion, dispatch://INFRA-6065 R3); it is absent where the person
// approved GateVersion.
//
// Bases is each gated step that stands open on an ancestor's approval (BasisStep), where the gate
// is said open or an item names that step at the version the basis holds open: such a version
// stands approved on the ancestor's approval, and no person approved it (dispatch://INFRA-3320,
// R2).
type DesignNewsRecord struct {
	TaskHead
	Tree                string              `json:"tree"`
	Audience            string              `json:"audience"`
	Phase               string              `json:"phase,omitempty"`
	Back                []string            `json:"back,omitempty"`
	Gate                string              `json:"gate,omitempty"`
	GateStep            string              `json:"gate_step,omitempty"`
	GateDocument        string              `json:"gate_document,omitempty"`
	GateArtifact        string              `json:"gate_artifact,omitempty"`
	GateVersion         int                 `json:"gate_version,omitempty"`
	GateApprovedVersion int                 `json:"gate_approved_version,omitempty"`
	Merge               string              `json:"merge,omitempty"`
	Items               []DesignNewsItem    `json:"items,omitempty"`
	Sections            []DesignNewsSection `json:"sections,omitempty"`
	Blocks              []DesignNewsBlock   `json:"blocks,omitempty"`
	Bases               []BasisStep         `json:"bases,omitempty"`
	Members             []DesignNewsMember  `json:"members,omitempty"`
	Owed                []DesignNewsOwed    `json:"owed,omitempty"`
	MemberBack          []DesignNewsBack    `json:"member_back,omitempty"`
}

// BasisStep is one design-gate step that stands open on an ancestor's approval
// (record.DesignGate.OnBasis, dispatch://INFRA-3320 R2), as the news of an approved design and the
// gate-moved message name it: the step, the root's document for it (as the text names the step's
// document elsewhere), the root's version registered, which no person approved, the ancestor, the
// ancestor's document for the step as a dispatch:// link, and the version of it the ancestor's
// approval stands for (record.GateBasis.Version), which names no version a person approved
// (dispatch://INFRA-6065 R5).
type BasisStep struct {
	Step          string `json:"step"`
	Document      string `json:"document"`
	Version       int    `json:"version"`
	BasisIssue    string `json:"basis_issue"`
	BasisDocument string `json:"basis_document"`
	BasisVersion  int    `json:"basis_version"`
}

// DesignNewsBack is one phase a move back of a member reaches, in its root architect's summary,
// where that architect answers the member itself in accepting: the member's key and the phase.
type DesignNewsBack struct {
	Issue string `json:"issue"`
	Phase string `json:"phase"`
}

// DesignNewsItem is one step's approved version as news names it: the step, its document as a
// dispatch:// link (or the bare artifact reference, ArtifactReference, where no issue that holds
// it is named: the gate row of the step holds another document, or neither the daemon's record
// nor Dispatch names the issue of the row's document, workflow.GateDocuments), the artifact, the
// version a person approved now, and the version the audience took (Taken): 0 where no version
// was approved before it, and null where the review history could not say which version the
// audience took, its reason in the reason block. In the
// root architect's summary, Yours says whether that version is the one the architect took, and
// not the one each issue owed the item took. Changes is what the item says changed (a
// NewsChanges word).
type DesignNewsItem struct {
	Step     string `json:"step"`
	Document string `json:"document"`
	Artifact string `json:"artifact"`
	Version  int    `json:"version"`
	Taken    *int   `json:"taken"`
	Yours    *bool  `json:"yours,omitempty"`
	Changes  string `json:"changes"`
	Reason   *Words `json:"reason"`
}

// DesignNewsSection is one top-level unit of a document that changed, as Dispatch names it: the
// index of its item in Items, the unit (a NewsUnit word), its place among the sections of its
// heading counted from 1 (Nth, 0 for a run outside every section), how it changed (Dispatch's
// word: changed, added, removed or moved), and, for a run after a section, that section's place
// among the sections of its heading (AfterNth, 0 otherwise). The section's heading, and the
// heading of the section a run follows, go in blocks; an empty heading draws none.
type DesignNewsSection struct {
	Item         int    `json:"item"`
	Unit         string `json:"unit"`
	Nth          int    `json:"nth"`
	Change       string `json:"change"`
	AfterNth     int    `json:"after_nth"`
	Heading      *Words `json:"heading"`
	AfterHeading *Words `json:"after_heading"`
}

// DesignNewsBlock is one typed block of a document that changed: the index of its item in Items,
// its type (requirement, check, plan_task, callout, or NewsBlockOther), and how it changed
// (Dispatch's word). Its id goes in the id block, and a type the daemon does not name in the
// other_type block.
type DesignNewsBlock struct {
	Item      int    `json:"item"`
	Type      string `json:"type"`
	Change    string `json:"change"`
	ID        *Words `json:"id"`
	OtherType *Words `json:"other_type"`
}

// DesignNewsMember is one member of a tree in its root architect's summary: its key, its phase,
// how it is told (a NewsTold word) and, where it is told nothing or nothing yet, why (a NewsWhy
// word, empty otherwise), the role that holds its phase where a task tells it (empty for a member
// told nothing, and where its phase names no role), whether the task that tells it gives it the
// gate's opening (Opening: its holder row owes the opening while the standing gate is open), the
// count of the items it is owed that the daemon cannot name yet, whose change sets are not
// recorded, which no row of Owed names (Unnamed), and, for a member in accepting that an
// architect other than the tree root's holds, the issue whose architect that is (ArchitectOf: the
// member itself, or an issue above it; empty otherwise). A member told by a task is owed the
// opening, an item Owed names, an item Unnamed counts, or more than one of them; a member told
// nothing has no Opening and no Unnamed.
type DesignNewsMember struct {
	Issue       string `json:"issue"`
	Phase       string `json:"phase"`
	Told        string `json:"told"`
	Why         string `json:"why"`
	Holder      string `json:"holder"`
	Opening     bool   `json:"opening"`
	Unnamed     int    `json:"unnamed"`
	ArchitectOf string `json:"architect_of"`
}

// DesignNewsOwed is one item a member of a tree is owed, in its root architect's summary: the
// member's key and the index of the item in Items.
type DesignNewsOwed struct {
	Issue string `json:"issue"`
	Item  int    `json:"item"`
}

// ChildrenMergedRecord is the part the return of a parent out of awaiting_children puts after the
// task it starts, where children the wait was on merged during it (workflow's returnTask,
// mergedChildren, dispatch://INFRA-3320 R12): each such child, in the order the wait recorded
// them, with its pull request (owner/name#n). The task the wait held is kept as it was composed,
// and one an earlier release held is prose, so the fact is a record of its own that Joined joins
// after that task, as the news of an audience is joined after a start.
type ChildrenMergedRecord struct {
	TaskHead
	Merged []MergedChild `json:"merged"`
}

// MergedChild is one child a children-merged part names: its key and its pull request.
type MergedChild struct {
	Child       string `json:"child"`
	PullRequest string `json:"pull_request"`
}

// RestingRootsRecord is the part a root architect's start puts in front of its task, after the
// decisions a person made while nobody heard them, where roots rest on the root's approval and are
// still in the workflow (workflow's restingRootsTask, record.RestingRoots, dispatch://INFRA-3320
// R8): one row for each such root and each of its steps that rests there, with the phase the root
// stands in. That the daemon refuses the root's sign-off and close, and holds its retro where its
// task has no acceptance step, while any of them is in the workflow, and that each root's own
// architect or a person moves it, are the architect's prompt's.
type RestingRootsRecord struct {
	TaskHead
	Resting []RestingRootStep `json:"resting"`
}

// RestingRootStep is one step of a root that rests on an ancestor's approval: the root, the step
// and the phase the root stands in.
type RestingRootStep struct {
	Root  string      `json:"root"`
	Step  string      `json:"step"`
	Phase phase.Phase `json:"phase"`
}
