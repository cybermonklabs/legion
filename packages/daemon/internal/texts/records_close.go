package texts

import (
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// This file holds the records of the notices of an issue whose pull request merged and whose close
// waits in verifying for the checks of its goal (workflow's close_wait.go, defects.go and
// next_change.go), of the next changes that wait starts, and of the branch and the working copy of
// such a change (the daemon's outbox). What the architect does on each is its prompt's
// (roles/architect.md, its close-waits, close-wait-no-result and close-wait-standing records),
// and what the close waits for is close-wait.md, which the daemon writes on the issue. No release before
// legion-v26.106.0 decodes any of these kinds, so block A of the done-by-checks migration's way
// back deletes their unsent rows. A row of one of these kinds that legion-v26.106.0 or
// legion-v26.107.0 queued carries its facts in a sentence of its own (record.Notice.Reason) and no
// field of its record, and it is published once as it is.

// NoticeReason is one reason of a next change, as a notice names it: its id, its kind (a
// record.DefectKind word: check, production, defect or request), the check it is about where it
// names one, since when it waits (Since, on the daily close-wait-standing alone), and what it says
// (Text), which is another author's words: the role's that reported a defect, the asker's of a
// request, and the daemon's own sentence of a check's or a production check's fail. The notice's
// words object names that author and the time of the report.
type NoticeReason struct {
	ID    int64     `json:"id"`
	Kind  string    `json:"kind"`
	Check string    `json:"check,omitempty"`
	Since time.Time `json:"since,omitzero"`
	Text  string    `json:"text,omitempty" texts:"words"`
}

// CheckAnswer is one check of the issue's Verification document that has no pass, as Dispatch
// answers it in the newest read of the checks: its block id, Dispatch's answer and reason words
// (dispatch.PassStands: no and fail, unknown and pass_and_fail, and the others), and, on the daily
// close-wait-standing alone, since when it has stood without a pass.
type CheckAnswer struct {
	Check  string    `json:"check"`
	Answer string    `json:"answer,omitempty"`
	Reason string    `json:"reason,omitempty"`
	Since  time.Time `json:"since,omitzero"`
}

// WaitIssue is an issue a close waits for, as close-wait-standing names it: an issue beneath the
// waiting one still in the workflow, or a Dispatch child of it still open, with its status and
// since when it has held the close.
type WaitIssue struct {
	Key    string    `json:"key"`
	Status string    `json:"status"`
	Since  time.Time `json:"since"`
}

// The causes of a read of the checks that does not count (WaitUnread.Cause, record.WaitUnread.Cause):
// one word each, which the daemon writes from this set (workflow's UnreadOf). What the read's far
// side said is never in the word: it is in a field of its own (WaitUnread).
const (
	// UnreadNoRead is no read of the checks since the merge.
	UnreadNoRead = "no_read"
	// UnreadReadFailed is a read that failed. Its error is ReadError.
	UnreadReadFailed = "read_failed"
	// UnreadReadBeforeEntry is a read that began before the issue's newest entry into verifying.
	UnreadReadBeforeEntry = "read_before_entry"
	// UnreadUndecodable is a read whose answer does not decode.
	UnreadUndecodable = "undecodable"
	// UnreadNoBasis is a read in which no basis of a check names the merge commit of the newest
	// merge (MergeCommit). Said is each check Dispatch said something of, with its text.
	UnreadNoBasis = "no_basis"
	// UnreadEarlierRelease is only the cause of a wait an earlier release stored, whose sentence
	// (EarlierCause) opens with none of the sentences that release wrote for the five words above.
	// The daemon writes it of no read.
	UnreadEarlierRelease = "earlier_release"
)

// WaitUnread is the read of the checks that does not count, as close-wait-standing names it: since
// when the checks are unread, and why, as one Unread word (Cause). A failed read names its error
// (ReadError). A read whose bases name no merge commit names the merge commit (MergeCommit) and
// each check that Dispatch said something of, with Dispatch's text (Said). A wait an earlier
// release stored names that release's sentence of why (EarlierCause), and Cause is the word the
// sentence's start names, or earlier_release (UnreadEarlierRelease) where it opens with none of
// the starts that release wrote for the five words. ReadError, each text of Said and EarlierCause
// are the far side's text, bounded and quoted, so no line of them leaves its field (workflow's
// CloseWaitStandingNotice).
type WaitUnread struct {
	Since        time.Time    `json:"since"`
	Cause        string       `json:"cause"`
	ReadError    string       `json:"read_error,omitempty"`
	MergeCommit  string       `json:"merge_commit,omitempty"`
	Said         []UnreadSaid `json:"said,omitempty"`
	EarlierCause string       `json:"earlier_cause,omitempty"`
}

// UnreadSaid is what Dispatch said of one check in a read whose bases name no merge commit, as
// close-wait-standing names it: the check's block id and Dispatch's text, bounded and quoted.
type UnreadSaid struct {
	Check string `json:"check"`
	Text  string `json:"text"`
}

// WaitUnapproved is the checks of the Verification document that changed without a person's
// approval, as close-wait-standing names them, with since when.
type WaitUnapproved struct {
	Since  time.Time `json:"since"`
	Checks []string  `json:"checks"`
}

// WaitProduction is one production check that holds a close, as close-wait-standing names it: its
// generation, its merge commit, its state (record.ProductionCheck's), how it closed where it did
// (Outcome), the time of its next look where it is open and a look is due, since when it has
// held the close, and when it opened (OpenedAt), which tells apart the checks of one issue that
// each merge of its pull requests opens.
type WaitProduction struct {
	Generation  uint64    `json:"generation"`
	MergeCommit string    `json:"merge_commit"`
	State       string    `json:"state,omitempty"`
	Outcome     string    `json:"outcome,omitempty"`
	NextLookAt  time.Time `json:"next_look_at,omitzero"`
	Since       time.Time `json:"since"`
	OpenedAt    time.Time `json:"opened_at,omitzero"`
}

// WaitPullRequest is one pull request of the issue's set that holds its close, as
// close-wait-standing names it: the pull request (owner/name#n), what holds it (a hold word of
// workflow's links.go) and since when.
type WaitPullRequest struct {
	PullRequest string    `json:"pull_request"`
	Hold        string    `json:"hold"`
	Since       time.Time `json:"since"`
}

// CloseWaitsRecord is the notice that an issue's close waits in verifying for the checks of its
// goal. It is written at each entry into verifying (workflow's waitEntered, CloseWaitsEntered):
// the pull request that merged (PullRequest, owner/name#n), the status the issue waits with in
// Dispatch (Status: testing) and each issue beneath it the close also waits for (WaitingFor). It
// is also written where the daemon set back an architect's done on a merged child, whose checks or
// a person close it (workflow's architectsDoneSetBack, CloseWaitsSetBack): the status set back
// (SetBack: done) and, where the session that wrote it holds no architect claim of the tree, that
// session (Session); where it does, the notice goes on that architect's own issue and names the
// child as its issue. Where the pull request whose checks decide the close is not the one that
// merged, it names that one too (ChecksAtPullRequest). A set back the daemon could not end names
// why (HeldCause, a CloseHeld word) and, for unfinished tasks, the ids of those tasks (OpenTasks).
// Where the close waits is close-wait.md and `legion state`.
type CloseWaitsRecord struct {
	NoticeHead
	PullRequest         string   `json:"pull_request,omitempty"`
	Status              string   `json:"status,omitempty"`
	WaitingFor          []string `json:"waiting_for,omitempty"`
	SetBack             string   `json:"set_back,omitempty"`
	Session             string   `json:"session,omitempty"`
	ChecksAtPullRequest string   `json:"checks_at_pull_request,omitempty"`
	HeldCause           string   `json:"held_cause,omitempty"`
	OpenTasks           []string `json:"open_tasks,omitempty"`
}

// The CloseHeld words: why a set back of an architect's done still holds the close
// (CloseWaitsRecord.HeldCause).
const (
	CloseHeldOwningArchitect    = "owning-architect-required"
	CloseHeldNextChangeUnmerged = "next-change-unmerged"
	CloseHeldMergeUnrecorded    = "merge-unrecorded"
	CloseHeldUnfinishedTasks    = "unfinished-tasks"
	CloseHeldBootLinks          = "boot-links-pending"
	CloseHeldPullRequests       = "pull-requests-hold-close"
)

// CheckFailedRecord is the notice that Dispatch computes a check of an issue waiting in verifying
// as failed after its merge (workflow's tellAtOnce, CheckFailedNotice): the check's block id, and
// the deciding result and the commit it was recorded at where the newest read names them. Where it
// names none, `dispatch results <KEY>` reads it.
type CheckFailedRecord struct {
	NoticeHead
	Check  string `json:"check"`
	Result string `json:"result,omitempty"`
	Commit string `json:"commit,omitempty"`
}

// CheckUnknownRecord is the notice that a check of an issue waiting in verifying has a pass and a
// fail at one commit (workflow's tellAtOnce, CheckUnknownNotice): Dispatch counts no pass of it,
// and no later pass at that commit ends it.
type CheckUnknownRecord struct {
	NoticeHead
	Check string `json:"check"`
}

// CloseWaitNoResultRecord is the notice that the close of an issue waiting in verifying still has
// no pass of some check. At the close of its production check (workflow's closeWaitNoResult,
// ProductionClosedNoResult) it names how that check closed (Outcome), its generation and its merge
// commit, and each check with no pass in the newest read (NoPass); the issue stays open in
// verifying. Under `production_check: off` (NoCheckRole, workflow's tellAtOnce,
// NoCheckRoleNoResult) it names each check with no pass at the first read that counts after the
// entry: no role of the project runs a check after the merge, so an eligible agent runs each and
// records its result.
type CloseWaitNoResultRecord struct {
	NoticeHead
	Outcome     string        `json:"outcome,omitempty"`
	Generation  uint64        `json:"generation,omitempty"`
	MergeCommit string        `json:"merge_commit,omitempty"`
	NoCheckRole bool          `json:"no_check_role,omitempty"`
	NoPass      []CheckAnswer `json:"no_pass,omitempty"`
}

// ChecksUnapprovedRecord is the notice that checks of an issue waiting in verifying changed since
// the approved Verification document (workflow's tellAtOnce, ChecksUnapprovedNotice): each check's
// block id. A person approves the document's current version before the issue closes.
type ChecksUnapprovedRecord struct {
	NoticeHead
	Checks []string `json:"checks"`
}

// CloseWaitStandingRecord is the daily notice of an issue that still waits in verifying, at the
// first controller tick of each UTC day (workflow's tellEachStanding, CloseWaitStandingNotice):
// each term of the stored wait that still holds its close, with its cause and since when. The read
// that does not count (Unread), the checks changed without a person's approval (Unapproved), each
// issue beneath it in the workflow (Beneath) and each open Dispatch child (OpenChildren), each
// check with no pass (NoPass), the production check where it holds the close (Production), each
// reason a next change carries or will carry (Reasons), and whether the issue's tree lingers, so
// that no next change starts (TreeLingers, set only where a reason waits). The production check's
// way out, and the rest of the wait, are close-wait.md's.
type CloseWaitStandingRecord struct {
	NoticeHead
	Unread           *WaitUnread          `json:"unread,omitempty"`
	Unapproved       *WaitUnapproved      `json:"unapproved,omitempty"`
	Beneath          []WaitIssue          `json:"beneath,omitempty"`
	OpenChildren     []WaitIssue          `json:"open_children,omitempty"`
	NoPass           []CheckAnswer        `json:"no_pass,omitempty"`
	Production       *WaitProduction      `json:"production,omitempty"`
	ProductionChecks []WaitProduction     `json:"production_checks,omitempty"`
	PullRequests     []WaitPullRequest    `json:"held_pull_requests,omitempty"`
	Reasons          []NoticeReason       `json:"reasons,omitempty"`
	TreeLingers      bool                 `json:"tree_lingers,omitempty"`
	Words            map[string]WordsMeta `json:"words,omitempty"`
}

// DefectReportedRecord is the notice that a role other than the architect reported a defect of
// the change (workflow's defectReport, DefectReportedNotice): the role (ReportedBy), the defect's
// id, the head it saw the defect at, and the generation of the next change that carries it after
// the merge (NextChange). The defect's text is the stored wait's and close-wait.md's, not the
// notice's. A defect that is no defect is withdrawn by the owning architect (withdraw_defect).
type DefectReportedRecord struct {
	NoticeHead
	ReportedBy claim.Role `json:"reported_by"`
	Defect     int64      `json:"defect"`
	Head       string     `json:"head,omitempty"`
	NextChange uint64     `json:"next_change"`
}

// NextChangeRecord is the notice of a next change of an issue. Its start (workflow's
// StartNextChange, NextChangeStarted) names the change's generation and each reason it carries;
// the change runs on the issue's own branch with its approved design kept, and waits in the
// admission line for a slot. Reasons that joined the open change (Joined: workflow's joinReasons,
// NextChangeJoined) are named with that change's generation: the change carries them, and its later
// steps take them.
type NextChangeRecord struct {
	NoticeHead
	Generation uint64               `json:"generation"`
	Joined     bool                 `json:"joined,omitempty"`
	Reasons    []NoticeReason       `json:"reasons,omitempty"`
	Words      map[string]WordsMeta `json:"words,omitempty"`
}

// NextChangeCountRecord is the notice, to the owning architect and in a row of its own to the
// project's controller, that an issue started a multiple of the deployment's review round cap of
// next changes (workflow's tellChangeCount, NextChangeCountNotice): the count (Count), each reason
// the change that reached it carries, and each pull request of the issue's generations
// (PullRequests, #n: the numbers of the issue's pull requests as the merge history keeps them).
// Legion stops none of them; the issue goes to backlog or icebox where its work should stop.
type NextChangeCountRecord struct {
	NoticeHead
	Count        int                  `json:"count,omitempty"`
	Reasons      []NoticeReason       `json:"reasons,omitempty"`
	PullRequests []string             `json:"pull_requests,omitempty"`
	Words        map[string]WordsMeta `json:"words,omitempty"`
}

// The causes of a next-change-workspace notice (NextChangeWorkspaceRecord.Cause).
const (
	// WorkspaceNoMergedHead is a next change whose roles start at no branch yet: the daemon knows no
	// head that the last pull request merged, from the record or from GitHub, so each role's start
	// waits and runs at the branch once that head is known.
	WorkspaceNoMergedHead = "no_merged_head"
	// WorkspaceBranchLeft is a branch whose tip is neither the merged head nor holds the base's
	// head, which the daemon left where it stands: the change's task that starts the working copy
	// at the branch is told to merge the base into it (BranchStartNoteRecord.BaseAhead).
	WorkspaceBranchLeft = "branch_left"
	// WorkspaceStartRefused is a task of the change, written before the generation's start at the
	// branch ran, whose start of the working copy there the shim refused: the task waits.
	WorkspaceStartRefused = "start_refused"
)

// NextChangeWorkspaceRecord is the notice that a next change's branch or working copy needs the
// owning architect's look before the change's work goes on (the daemon's
// startBranchAtBase, noStartMergedHeadNotice, BranchLeftNotice, and startAtRefused,
// StartAtRefusedNotice): why (Cause, a Workspace word), the branch, and for each cause what the
// daemon read. A left branch names its tip, the merged head where the daemon knows it (MergedHead),
// the base and the head of the base the tip does not hold (BaseHead). A refused start names the
// role whose task waits, its phase, and the shim's answer (ShimAnswer, the far side's text,
// bounded and quoted, so no line of it leaves the field).
type NextChangeWorkspaceRecord struct {
	NoticeHead
	Role       claim.Role  `json:"role,omitempty"`
	Phase      phase.Phase `json:"phase,omitempty"`
	Cause      string      `json:"cause"`
	Branch     string      `json:"branch"`
	Tip        string      `json:"tip,omitempty"`
	MergedHead string      `json:"merged_head,omitempty"`
	Base       string      `json:"base,omitempty"`
	BaseHead   string      `json:"base_head,omitempty"`
	ShimAnswer string      `json:"shim_answer,omitempty"`
}

// The writes of a refused branch row (BranchRefusedRecord.Write).
const (
	BranchWriteCreate = "create"
	BranchWriteMove   = "move"
)

// BranchRefusedRecord is the notice of an issue_branch row that GitHub, or the deployment's
// private-name rules, refused in a way a retry meets again, so the row ended rather than retried
// (the daemon's BranchRefusedNotice): the branch, the write (Write: create, or move to the head of
// its base for a next change), the refusal's kind (Refusal, a ghbranch.RefusalKind word), and the
// write's error (Error, the far side's text, bounded and quoted, so no line of it leaves the
// field). A refused create is tried again by the issue's next branch row, its first phase's start
// or a re-admission, and until one passes a role's first push creates the branch (Retried). A
// person fixes the refusal. It is told once for each generation of the issue
// (record.Store.RefuseBranch).
type BranchRefusedRecord struct {
	NoticeHead
	Branch  string `json:"branch"`
	Write   string `json:"write"`
	Refusal string `json:"refusal"`
	Error   string `json:"error"`
	Retried bool   `json:"retried,omitempty"`
}

// ClosedCheckFailedRecord is the controller's notice of a fail recorded on an issue that closed on
// its checks (workflow's tellClosedCheckFailed, ClosedCheckFailedNotice): the check and the
// result. Legion opens and reopens nothing for the issue; the controller routes the fail as it
// routes any defect.
type ClosedCheckFailedRecord struct {
	NoticeHead
	Check  string `json:"check"`
	Result string `json:"result"`
}
