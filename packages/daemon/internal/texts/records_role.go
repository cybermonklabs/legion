package texts

import (
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// This file holds the records of the role messages: the messages that the daemon publishes to a
// role. Each is published as an object of its fields, apart from the hook prompt, which is
// published as its text (HookPromptRecord.Text).

// CISettledRecord is the CI settlement on a pull request's head (workflow's tellChecks): the pull
// request, the head, the issue's phase (which the urgency rule reads), each check that did not
// pass with its conclusion, each check GitHub skipped (skipped) with the field that says once that
// a skipped check ran nothing on the head (each_skipped_check, CheckConclusion), each commit
// status that did not pass with its state, the count of the checks that passed (passed), the
// count of the commit statuses that passed (passed_statuses, absent where none did), and the
// command that lists them. A check run and a commit status are counted apart, so a head that
// reports no check names none that did not pass, none skipped and passed: 0, whatever its statuses.
type CISettledRecord struct {
	RoleHead
	PullRequest       string            `json:"pull_request"`
	Head              string            `json:"head"`
	Phase             phase.Phase       `json:"phase"`
	NotPassed         []CheckConclusion `json:"not_passed,omitempty"`
	Skipped           []string          `json:"skipped,omitempty"`
	EachSkippedCheck  string            `json:"each_skipped_check,omitempty"`
	NotPassedStatuses []StatusState     `json:"not_passed_statuses,omitempty"`
	Passed            int               `json:"passed"`
	PassedStatuses    int               `json:"passed_statuses,omitempty"`
	ListPassed        string            `json:"list_passed"`
}

// The words of a design gate's move (GateMovedRecord.Gate) and of what it does to a merge
// (GateMovedRecord.Merge).
const (
	GateOpened    = "open"
	GateClosed    = "closed"
	MergeHeld     = "held"
	MergeReleased = "released"
)

// GateMovedRecord is the message that the design gate of the tree opened or closed (workflow's
// tellGateMoved): the gate (a Gate word), the step, the step's document (a dispatch:// link that
// names the issue the document is of: the tree's root, or, for a gate the root carried, the old
// root whose document a person approves), the artifact id, the version, and what the move does to
// a merge the gate holds (a Merge word). An opening names the version a person approved
// (ApprovedVersion) where it is below the version, which Dispatch's verdict reports that approval
// current for (dispatch://INFRA-6065 R3); it is absent where the person approved the version. An
// opening sent to a reader owed no news of the approved
// design names, where the record shows it, the version of that step's document the reader took,
// since which nothing it holds changed (UnchangedSince, workflow's openingDelivery): for a phase
// worker the version its phase took, nothing its issue holds having changed since, and for the
// root's architect the version it took, nothing the tree holds having changed since. An opening
// names each gated step that stands open on an ancestor's approval (Bases, BasisStep), none where
// no step does: where the step it names is one of them, no person approved its version.
type GateMovedRecord struct {
	RoleHead
	Gate            string      `json:"gate"`
	Step            string      `json:"step"`
	Document        string      `json:"document"`
	Artifact        string      `json:"artifact"`
	Version         int         `json:"version"`
	ApprovedVersion int         `json:"approved_version,omitempty"`
	Merge           string      `json:"merge"`
	UnchangedSince  int         `json:"unchanged_since,omitempty"`
	Bases           []BasisStep `json:"bases,omitempty"`
}

// ApprovedRoundStuckRecord is the message to the reviewer that the round it approved is stuck
// because GitHub will not merge the head (workflow's tellStuckMergeState): the pull request, the
// head, its merge state, each check of that head that did not pass, each check of that head GitHub
// skipped (skipped) with the field that says once that a skipped check ran nothing on the head
// (each_skipped_check, CheckConclusion), each commit status of that head that did not pass, the
// count of the checks that passed (passed), the count of the commit statuses that passed
// (passed_statuses, absent where none did), and the command that lists them. A head GitHub answers
// `mergeable` null for names how many reads in a row answered so (mergeable_null_reads) and when
// the first of them was read (mergeable_null_since); a head GitHub holds a review request open on
// names how many are open (review_requests_open), as the architect's review-stuck notice does.
type ApprovedRoundStuckRecord struct {
	RoleHead
	PullRequest       string            `json:"pull_request"`
	Head              string            `json:"head"`
	MergeState        string            `json:"merge_state"`
	NotPassed         []CheckConclusion `json:"not_passed,omitempty"`
	Skipped           []string          `json:"skipped,omitempty"`
	EachSkippedCheck  string            `json:"each_skipped_check,omitempty"`
	NotPassedStatuses []StatusState     `json:"not_passed_statuses,omitempty"`
	Passed            int               `json:"passed"`
	PassedStatuses    int               `json:"passed_statuses,omitempty"`
	ListPassed        string            `json:"list_passed"`

	MergeableNullReads int       `json:"mergeable_null_reads,omitempty"`
	MergeableNullSince time.Time `json:"mergeable_null_since,omitzero"`
	ReviewRequestsOpen int       `json:"review_requests_open,omitempty"`
}

// The words of what stopped a process for memory (MemoryKillRecord.Cause,
// MemoryGuardKillRecord.Cause). KillGuardAgent is the memory guard's end of a role's own agent
// (shimwire.MemoryKillCauseGuardAgent), which only an issue pod's guard makes.
const (
	KillGuard           = "guard"
	KillGuardAgent      = "guard-agent"
	KillKernel          = "kernel"
	KillKernelProtected = "kernel-protected"
)

// MemoryKillRecord is the message to a role whose process was stopped for memory (workflow's
// MemoryKillMessage): what stopped it (a Kill word), the
// process's executable and pid, how much it held, the pod's memory reading and its limit, each in
// binary units, and where heavy work runs (HeavyWorkRuns, MemoryKillHeavyWork): an earlier release's note said
// so after every cause, as dispatch://INFRA-3557's W4 has it say, and R8 of
// dispatch://INFRA-3686 keeps it as a field.
type MemoryKillRecord struct {
	RoleHead
	Cause         string `json:"cause"`
	Process       string `json:"process"`
	PID           int    `json:"pid"`
	Size          string `json:"size"`
	PodMemory     string `json:"pod_memory"`
	Limit         string `json:"limit"`
	HeavyWorkRuns string `json:"heavy_work_runs"`
}

// MemoryKillHeavyWork is where heavy work runs, which every memory-kill message says
// (MemoryKillRecord.HeavyWorkRuns): where the deployment's instructions say. That heavy work runs
// not in the pod is the prompt's (go/architect-common.md, roles/mechanics/headless.md).
const MemoryKillHeavyWork = "where_deployment_instructions_say"

// MergeForwardAskRecord is the merge-forward ask to the role asked to merge the base forward
// (record.MergeForwardMessage, its ask; record.MergeForwardAsker): the implementer before merging,
// and in merging the merger, each with the same fields. They are the
// pull request, the head that conflicts with its base, the base, that the head conflicts with its
// base (HeadConflictsWithBase, true on every ask), how many of GitHub's reads found it conflicting
// before the daemon acted (ConflictReads, ConflictReadsConfirmed on every ask), the phase the
// issue stays in, why the daemon acted (record.ConflictWhy's word), and the branch the role asked
// pushes the merge to (PushTo, the issue branch). The base is absent where the daemon has not
// recorded it (record.PullRequest.Base); the conflict is stated all the same.
// dispatch://INFRA-4374's R0 and R1 have the ask say that the head conflicts with its base and that
// the implementer merges the base forward and pushes, and R8 of dispatch://INFRA-3686 keeps the
// conflict as HeadConflictsWithBase and the branch pushed to as PushTo. An earlier release's ask said that a
// second read of GitHub confirmed the conflict, and the merger's prompt says that the message says
// two reads found the head conflicting (roles/merger.md, #4979), so the count is a field too. What
// the merger's ask said beside them - that the merge and its conflict are its own, and that, once
// its merge lands, the new head needs no new review and the merger merges it once the checks the
// repository requires pass - is the merger's prompt's (go/merger.md).
//
// An ask whose why is that a check the base requires has not passed on the head
// (record.ConflictCheckNotGreen) also says that GitHub runs no check on that head
// (ChecksOnHead, ChecksOnHeadNone), so the required check cannot pass on it until a merge lands:
// R0 of dispatch://INFRA-4374 has the ask say that GitHub runs no required check on it, as an earlier release's
// ask said for that why ("GitHub runs no checks on a head that conflicts with its base"), and R8
// of dispatch://INFRA-3686 keeps it as a field.
type MergeForwardAskRecord struct {
	RoleHead
	PullRequest           string      `json:"pull_request"`
	Head                  string      `json:"head"`
	ConflictsWith         string      `json:"conflicts_with,omitempty"`
	HeadConflictsWithBase bool        `json:"head_conflicts_with_base"`
	ConflictReads         int         `json:"conflict_reads"`
	Phase                 phase.Phase `json:"phase"`
	Why                   string      `json:"why"`
	ChecksOnHead          string      `json:"checks_on_head,omitempty"`
	PushTo                string      `json:"push_to"`
}

// ConflictReadsConfirmed is what a merge-forward ask's conflict_reads says
// (MergeForwardAskRecord): two of GitHub's reads found the head conflicting with its base, which is
// the confirmed conflict every ask is made for (dispatch://INFRA-4374 R2, classify.ConflictRound).
const ConflictReadsConfirmed = 2

// ChecksOnHeadNone is what a merge-forward ask's checks_on_head says (MergeForwardAskRecord):
// GitHub runs no check on a head that conflicts with its base.
const ChecksOnHeadNone = "none"

// MergeForwardHoldRecord is the message to the planner, the tester or the reviewer that holds the
// phase, or to the merger of an issue that entered merging while the implementer's merge of the
// head had not landed, that the implementer is asked to merge the base forward
// (record.MergeForwardMessage, its hold): the facts of the ask, and the role asked to merge the
// base forward (Asked), which on every hold is the implementer: before merging the implementer is
// the role asked (record.MergeForwardAsker), and the merger is held only behind an ask of the
// implementer that has not landed (record.MergeForwardHolds). An earlier release's hold said "The implementer is
// asked to merge %s forward", and the merger's prompt says that such a message says the
// implementer is asked (roles/merger.md, #4979), so it is a field. Which roles share the issue's
// workspace with the implementer is the prompt's (go/worker-common.md).
//
// The reviewer shares no workspace with the implementer: it reads from a clone of its own, which
// the merge does not change, and the daemon starts its process again in a clone at the new head
// before it tells it that head (supervise's ReviewHeadHolds). An earlier release's hold to the reviewer said so,
// that it was to stop its review where every other worker was to stop writing the workspace, and
// that its session was kept while the relaunch ended its process and the jobs of its turn. The
// reviewer's hold alone carries the two fields that say so: Workspace (HoldWorkspaceOwnClone) and
// Relaunch (HoldRelaunchAtNewHead), as R8 of dispatch://INFRA-3686 keeps a fact the text gives as a
// field. That the reviewer stops its review, and what the relaunch ends and keeps, are its
// prompt's (go/worker-common.md). Every other worker's hold has neither.
type MergeForwardHoldRecord struct {
	RoleHead
	PullRequest   string      `json:"pull_request"`
	Head          string      `json:"head"`
	ConflictsWith string      `json:"conflicts_with,omitempty"`
	Phase         phase.Phase `json:"phase"`
	Why           string      `json:"why"`
	Asked         claim.Role  `json:"asked"`
	Workspace     string      `json:"workspace,omitempty"`
	Relaunch      string      `json:"relaunch,omitempty"`
}

// HoldWorkspaceOwnClone is what a merge-forward hold's workspace says (MergeForwardHoldRecord): the
// reviewer's $LEGION_WORKSPACE is its own clone of the issue, not the issue workspace the
// implementer merges in, and the merge does not change it.
const HoldWorkspaceOwnClone = "own_clone"

// HoldRelaunchAtNewHead is what a merge-forward hold's relaunch says (MergeForwardHoldRecord): the
// daemon starts the reviewer's process again, in a clone at the new head, before it tells the
// reviewer that head. What the relaunch keeps and ends is the prompt's (go/worker-common.md).
const HoldRelaunchAtNewHead = "at_new_head"

// MergeForwardLandedRecord is the message to that same worker that the merge forward landed
// (record.MergeForwardMessage, its landed): the pull request, the head the merge replaced, the
// head it left (Landed), the base it brought forward, absent where the daemon has not recorded it,
// and the phase the issue stays in. What the merger does with the head the merge left is its
// prompt's (roles/merger.md).
type MergeForwardLandedRecord struct {
	RoleHead
	PullRequest   string      `json:"pull_request"`
	Head          string      `json:"head"`
	Landed        string      `json:"landed"`
	ConflictsWith string      `json:"conflicts_with,omitempty"`
	Phase         phase.Phase `json:"phase"`
}

// MergeForwardReviewRecord is the ask to the reviewer for a review of the merge forward that landed
// on an issue whose task's reviewer step already ran (record.MergeForwardMessage, its review): the
// facts of the landed, the phase being the one the issue stands in, and the review it asks for
// (ReviewAsked, MergeForwardReviewAsked): an approval of the new head by its SHA, with the Legion
// footer of the review naming that head, or a request for changes, as an earlier release's review said ("Then
// approve the new head %s by its SHA, with the Legion footer of your review naming that head, or
// request changes."). dispatch://INFRA-4374's R1 has the reviewer asked to read the merge and
// approve the new head, and R8 of dispatch://INFRA-3686 keeps the review it asks for as a field
// (ReviewAsked). That the reviewer reads the merge, and how, is its prompt's (go/reviewer.md).
type MergeForwardReviewRecord struct {
	RoleHead
	PullRequest   string      `json:"pull_request"`
	Head          string      `json:"head"`
	Landed        string      `json:"landed"`
	ConflictsWith string      `json:"conflicts_with,omitempty"`
	Phase         phase.Phase `json:"phase"`
	ReviewAsked   string      `json:"review_asked"`
}

// MergeForwardReviewAsked is the review a merge-forward review asks for
// (MergeForwardReviewRecord.ReviewAsked): approve the landed head by its SHA, with the Legion
// footer naming that head, or request changes.
const MergeForwardReviewAsked = "approve_landed_by_sha_with_footer_naming_it_or_request_changes"

// HookPromptRecord is a hook of the deployment that fired on a move back of the issue
// (record.HookPrompt). It is published as text (Text), in an order that the hook's own words fix
// and that dispatch://INFRA-3686/spec R8 keeps word for word: its first line names the hook, the
// issue and the move, then come the hook's words as written, then its facts.
type HookPromptRecord struct {
	Hook   string      `json:"-"`
	Issue  string      `json:"-"`
	From   phase.Phase `json:"-"`
	To     phase.Phase `json:"-"`
	Prompt string      `json:"-"`
	HookFacts
}

// HookFacts is the facts of a hook prompt, below the hook's words: the plan task whose returns
// fired it (Task, absent for a run with no plan rows, as an earlier release put `task <id>: `
// before the hook's words), the hook's own count at the firing, the counts of every move back the
// hook selects added up after the move that fired it (workflow's hookCount, a whole multiple of
// the hook's every), every backward-move count of the task in phase.MovePairs order, and the
// task's pull request where it has one.
type HookFacts struct {
	Count       int         `json:"count"`
	Counts      []MoveCount `json:"counts"`
	PullRequest string      `json:"pull_request,omitempty"`
	Task        string      `json:"task,omitempty"`
}

// MoveCount is one backward-move count: the move as <from>-<to> and its count.
type MoveCount struct {
	Move  string `json:"move"`
	Count int    `json:"count"`
}

// Text is the hook prompt as it is published: its first line, kept word for word, a blank line,
// the hook's words exactly as written, a blank line, and the facts in the form Render writes.
func (r HookPromptRecord) Text() (string, error) {
	facts, err := Render(r.HookFacts)
	if err != nil {
		return "", err
	}
	return "Legion hook " + r.Hook + " on " + r.Issue + ": work went back from " + string(r.From) + " to " + string(r.To) + ".\n\n" +
		r.Prompt + "\n\n" + facts, nil
}

// The facts that every update round ask gives, which dispatch://INFRA-2981's R4 keeps: the
// tool op that answers the round, what goes with the pod when the round ends, and where the
// daemon starts the role's process again. The rest are dispatch://INFRA-4203's, which
// dispatch://INFRA-3686's R8 keeps as fields, each as short fixed words: its R2's five steps in
// its order, push (the branch, push_to), UpdateBackgroundStep (let each subagent and each
// background job finish, or stop one that cannot end before the round ends, then commit and push
// what it made), UpdateEvidenceStep (put a scratch file needed as evidence on Dispatch),
// UpdateAnswerOp (the answer) and UpdateThen (end the turn); its R2's rule for background work
// that ends after the answer, UpdateLateBackgroundWork (push what it made and answer again with
// the same round, before that turn ends); UpdateEarlyEnd, when every answer brings the round's
// end forward, its R1's rule: only once no role is in a turn or reports background work; and
// UpdateNamedServices, the second of the four things its R2's steps say: a named service that the
// role started is in no activity report and holds nothing (and goes with the pod, which
// goes_with_pod says).
//
// A role that creates no commit and pushes nothing (the reviewer, supervise's createsNoCommit)
// is asked the same two steps of background work with no commit and no push in them:
// UpdateBackgroundStepNoCommit (let each subagent and each background job finish, or stop one that
// cannot end before the round ends) and UpdateLateBackgroundWorkNoCommit (answer again with the
// same round, before that turn ends), as an earlier release's ask to such a role said.
const (
	UpdateAnswerOp                   = "ready_for_update"
	UpdateRestartsIn                 = "same_session"
	UpdateBackgroundStep             = "finish_or_stop_then_push"
	UpdateBackgroundStepNoCommit     = "finish_or_stop"
	UpdateEvidenceStep               = "scratch_files_on_dispatch"
	UpdateThen                       = "end_turn"
	UpdateLateBackgroundWork         = "push_and_answer_again"
	UpdateLateBackgroundWorkNoCommit = "answer_again"
	UpdateEarlyEnd                   = "when_no_turn_or_background_work"
	UpdateNamedServices              = "in_no_report_hold_nothing"
)

// updateGoesWithPod is what goes with the pod when an update round ends, for a pod whose volume
// is not kept: the turn in progress, each subagent, each background job and each named service
// that still runs, each commit and each file the role did not push, the pod's test database and
// its caches. The round's end waits for no named service, since no activity report names one
// (dispatch://INFRA-4203). The list is the same for every ask: the daemon queues the ask with no
// read of the pod's volume, and whether the replacement keeps a kept volume is settled only when
// the pod is replaced (a reset or a change of the disk's shape deletes it), so the readers'
// prompts say what a kept volume keeps.
var updateGoesWithPod = []string{"turn", "subagents", "background_jobs", "named_services", "unpushed_work", "test_database", "caches"}

// UpdateAskRecord is an update round's ask to one role of the issue (supervise's UpdateTask):
// the round, the pod it was opened over, each changed image by its short digest and each changed
// setting by its key, the text of the drift that a round an older daemon opened records, and the
// moment the round ends. The facts that dispatch://INFRA-2981's R4 keeps: the branch to push to,
// the op that answers, when every answer brings the end forward and that no answer delays it,
// that only the role's own push keeps its work, what goes with the pod, where the process starts
// again, and that the daemon holds the next task until it runs again. The five steps of
// dispatch://INFRA-4203's R2 come in its order, each a field: push_to, background_work, evidence,
// answer and then; late_background_work after them is its R2's rule for background work that
// ends after the answer; every_answer_brings_it_forward says that every answer brings the end
// forward only once no role is in a turn or reports background work (dispatch://INFRA-4203 R1
// and R3); and named_services, beside goes_with_pod, says that a named service the role started
// is in no report and holds nothing (its R2). NewUpdateAsk sets them all. The ask to a role that
// creates no commit (the reviewer) names no push_to, since that role pushes nothing, and its
// background_work and late_background_work are the forms with no commit and no push
// (UpdateBackgroundStepNoCommit, UpdateLateBackgroundWorkNoCommit). breaks_pod says that the round
// is over a drift that stops each role from working in the pod (runtime.Breaks), so the daemon
// replaces the pod whatever the read of its workspace finds and tells the issue's architect what
// it took; a round without it keeps the pod where that read finds work origin does not hold, or
// fails (R7 of #5285). A round over a repository correction (its settings name `repository`)
// names the repository the pod was built from (built_from) and the one the issue's record holds
// now (repository). The readers' prompts give the steps, and say what each of these fields
// names.
type UpdateAskRecord struct {
	RoleHead
	Round                      string    `json:"round"`
	Pod                        string    `json:"pod,omitempty"`
	Images                     []string  `json:"images,omitempty"`
	Settings                   []string  `json:"settings,omitempty"`
	BuiltFrom                  string    `json:"built_from,omitempty"`
	Repository                 string    `json:"repository,omitempty"`
	Reasons                    string    `json:"reasons,omitempty"`
	EndsAt                     time.Time `json:"ends_at"`
	BreaksPod                  bool      `json:"breaks_pod,omitempty"`
	PushTo                     string    `json:"push_to,omitempty"`
	BackgroundWork             string    `json:"background_work"`
	Evidence                   string    `json:"evidence"`
	Answer                     string    `json:"answer"`
	Then                       string    `json:"then"`
	LateBackgroundWork         string    `json:"late_background_work"`
	EveryAnswerBringsItForward string    `json:"every_answer_brings_it_forward"`
	NoAnswerDelaysIt           bool      `json:"no_answer_delays_it"`
	KeptByPushOnly             bool      `json:"kept_by_push_only"`
	GoesWithPod                []string  `json:"goes_with_pod"`
	NamedServices              string    `json:"named_services"`
	Restart                    string    `json:"restart"`
	NextTaskHeld               bool      `json:"next_task_held"`
}

// NewUpdateAsk is the ask of round, opened over pod, to the role of issue: the changed images
// (each by ShortDigest), the changed settings by their keys, and the moment the round ends, with
// the facts every ask gives.
func NewUpdateAsk(issue, round, pod string, images, settings []string, endsAt time.Time) UpdateAskRecord {
	return UpdateAskRecord{
		RoleHead:                   RoleHead{Kind: UpdateAsk, Issue: issue},
		Round:                      round,
		Pod:                        pod,
		Images:                     images,
		Settings:                   settings,
		EndsAt:                     endsAt,
		PushTo:                     claim.IssueBranch(issue),
		BackgroundWork:             UpdateBackgroundStep,
		Evidence:                   UpdateEvidenceStep,
		Answer:                     UpdateAnswerOp,
		Then:                       UpdateThen,
		LateBackgroundWork:         UpdateLateBackgroundWork,
		EveryAnswerBringsItForward: UpdateEarlyEnd,
		NoAnswerDelaysIt:           true,
		KeptByPushOnly:             true,
		GoesWithPod:                append([]string(nil), updateGoesWithPod...),
		NamedServices:              UpdateNamedServices,
		Restart:                    UpdateRestartsIn,
		NextTaskHeld:               true,
	}
}

// MergeQueueRemovalRecord is the message to the merger that its pull request left the merge
// queue (record.MergeQueueRemoval): the pull request, the head that left the queue, whether no
// read of GitHub succeeded, so the daemon does not know whether GitHub merged it, that the event as
// the daemon got it names no reason for the removal (EventReason, QueueEventReasonNone), and that
// the merger reads the pull request and its removals on GitHub (ReadOn, QueueReadOnGitHub), read
// or unread. dispatch://INFRA-3274's R1 has the message say the last two, and R8 of
// dispatch://INFRA-3686 keeps them as fields.
type MergeQueueRemovalRecord struct {
	RoleHead
	PullRequest string `json:"pull_request"`
	Head        string `json:"head"`
	Unread      bool   `json:"unread,omitempty"`
	EventReason string `json:"event_reason"`
	ReadOn      string `json:"read_on"`
}

// What every merge-queue-removal message says of its event and of where the merger reads the
// removal (MergeQueueRemovalRecord.EventReason and ReadOn): GitHub's event names no reason for
// the removal, so the merger reads the pull request and its removals on GitHub.
const (
	QueueEventReasonNone = "none"
	QueueReadOnGitHub    = "github"
)

// IdleReleaseDeclinedRecord is the message to the role an idle release's workspace check read the
// workspace through, or the check of the close of a pod whose issue left the workflow, that the
// check found work that no branch or tag on origin holds and so the daemon did not take the pod
// (internal/daemon's declineFor): the issue, whether the working copy
// holds a change (changed) with the commit it sits on where it does (head), the count of the
// commits on a working copy or a bookmark that origin does not hold (commits), and their ids
// (commit_ids), the first ones the read names (shimwire.MaxWorkspaceWorkCommits at most), with the
// count of the others where the read named fewer than the count (more_commit_ids). An earlier release's message
// gave the rest as sentences: that the idle release does not take a pod whose workspace holds such
// work, so the pod stays and the release waits for the role's push; that the daemon does not push
// for it; the step, to push the work it keeps to legion/<KEY> and abandon the rest; and that it is
// told once. Those are the passage on this kind of each reader's prompt. The reader is the role the
// check read through: the worker of the issue's open phase where it is live, otherwise the first
// live role, the architect among them, so every role of an issue pod is a reader.
type IdleReleaseDeclinedRecord struct {
	RoleHead
	Changed       bool     `json:"changed"`
	Head          string   `json:"head,omitempty"`
	Commits       int      `json:"commits"`
	CommitIDs     []string `json:"commit_ids,omitempty"`
	MoreCommitIDs int      `json:"more_commit_ids,omitempty"`
}

// PodKeptRecord is the message to the worker of an issue's open phase that the daemon kept the
// issue's pod for its disk (the daemon's podKeptRecord): an update round's read of the workspace
// before its replacement found work that no branch or tag on origin holds, and the round ended
// with no replacement. It names the pod, the drift the round was opened for
// (Drift, absent where the daemon recorded none), and what the read found (WorkFound). What the
// worker does with it is its prompt's.
type PodKeptRecord struct {
	RoleHead
	Pod   string `json:"pod"`
	Drift string `json:"drift,omitempty"`
	WorkFound
}

// PhaseEndedRecord is the message to the worker of a parent that the admission pass moved into
// awaiting_children in the middle of its phase (record.PhaseEnded, workflow's StopForChildren,
// dispatch://INFRA-3320 R10): the phase that ended (Phase), the phase the issue is in now (To,
// awaiting_children), what the start of that phase was for (HeldReason: the daemon's own sentence
// of the trigger, the phase and the role, with no child in it), the open children that hold the
// parent, the first PhaseEndedChildren of them in the order the hold names them, each with its
// Dispatch status (Children), the count of the others where there are any (MoreChildren) and the
// command that lists them all (ListChildren), and the merge forward of the parent's
// pull request that the move dropped while it was open, where it dropped one: its head, the base
// it was to bring forward and the role it was asked of. A message that an earlier release queued
// names no child in a field: its HeldReason is the reason the held start kept, which names the
// open children in its words, and it carries no Children, MoreChildren or ListChildren. That no
// task of the worker's follows, that a completion of the phase is refused, what the worker does
// with its work, and that nothing of its own is stopped are its prompt's (go/worker-common.md).
type PhaseEndedRecord struct {
	RoleHead
	Phase             phase.Phase    `json:"phase"`
	To                phase.Phase    `json:"to"`
	HeldReason        string         `json:"held_reason,omitempty"`
	Children          []NotDoneIssue `json:"children,omitempty"`
	MoreChildren      int            `json:"more_children,omitempty"`
	ListChildren      string         `json:"list_children,omitempty"`
	MergeForwardHead  string         `json:"merge_forward_head,omitempty"`
	MergeForwardBase  string         `json:"merge_forward_base,omitempty"`
	MergeForwardAsked claim.Role     `json:"merge_forward_asked,omitempty"`
}

// PhaseEndedChildren is the most open children a phase-ended message names
// (PhaseEndedRecord.Children): the rest are counted, and the command lists them all.
const PhaseEndedChildren = 20

// MergeForwardDroppedRecord is the message to the role a merge forward was asked of that a move of
// the issue into awaiting_children, which ended no phase of that role's, dropped that merge forward
// while it was open (record.DroppedMergeForward, workflow's awaitChildren, dispatch://INFRA-3320
// R10): the phase the issue is in now (Phase), the head the merge forward was asked of and the base
// it was to bring forward. What the role does with a merge it began, and when it merges the base
// forward again, are its prompt's.
type MergeForwardDroppedRecord struct {
	RoleHead
	Phase         phase.Phase `json:"phase"`
	Head          string      `json:"head"`
	ConflictsWith string      `json:"conflicts_with"`
}

// MergeForwardWithdrawnRecord is the message to the implementer that the merge forward it was asked
// for is no longer its work (record.MergeForwardMessage, its withdrawal): the merger is asked for
// that head, or the issue moved where the ask no longer stands (workflow's withdrawUnowed). It
// names the pull request, the head, the base and the phase the issue stands in. That the
// implementer merges and pushes nothing for that ask, with no handoff and no completion, is its
// prompt's.
type MergeForwardWithdrawnRecord struct {
	RoleHead
	PullRequest   string      `json:"pull_request"`
	Head          string      `json:"head"`
	ConflictsWith string      `json:"conflicts_with,omitempty"`
	Phase         phase.Phase `json:"phase"`
}

// ConflictNoticeRecord is the message to the owner of the phase an issue stands in that the head
// of its pull request conflicts with its base while no merge forward request covers the conflict
// (record.ConflictNotice, which the workflow queues in tellConfirmedConflict): the pull request,
// the head, the base it conflicts with, absent where the daemon has not recorded the base, and
// that no merge forward request is open (MergeForward, MergeForwardNone). It asks nothing of its
// reader; the daemon tells each launch of the owner once for that head, and what the reader does
// is its prompt's.
type ConflictNoticeRecord struct {
	RoleHead
	PullRequest   string `json:"pull_request"`
	Head          string `json:"head"`
	ConflictsWith string `json:"conflicts_with,omitempty"`
	MergeForward  string `json:"merge_forward"`
}

// MergeForwardNone is what a conflict notice's merge_forward says (ConflictNoticeRecord): no merge
// forward request is open for the head.
const MergeForwardNone = "none"

// CapPromptRecord is the review round cap's prompt to each agent of a task (workflow's
// recordRound). It names the issue, the task, the cap and the counted rounds, each prompted
// agent's role and Envoy topic in step order, and the roles among them of implementation
// steps (Writers). A deployment's own roles of these types are included. The readers' prompts
// give the steps for agreeing one list of open findings and closing it with one final patch.
type CapPromptRecord struct {
	RoleHead
	Task    string           `json:"task"`
	Cap     int              `json:"cap"`
	Counted int              `json:"counted"`
	Agents  []CapPromptAgent `json:"agents"`
	Writers []claim.Role     `json:"writers"`
}

// CapPromptAgent is one agent the cap prompted, at the role topic of its step's claim.
type CapPromptAgent struct {
	Role  claim.Role `json:"role"`
	Topic string     `json:"topic"`
}
