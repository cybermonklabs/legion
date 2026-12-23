package record

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// Store contains only transactional operations. The caller owns each transaction so intake can
// atomically deduplicate an event, update the record, and enqueue all of its effects.
type Store interface {
	MarkProcessed(ctx context.Context, tx pgx.Tx, source, eventID string) (fresh bool, err error)
	// Processed reports whether source's event eventID is already marked (MarkProcessed), for a
	// caller that must read the mark rather than take it: a catch-up that finds itself superseded
	// reads whether it published what it named before deciding to forget it or hand it over.
	Processed(ctx context.Context, tx pgx.Tx, source, eventID string) (bool, error)
	Issue(ctx context.Context, tx pgx.Tx, key string) (*Issue, error)
	Issues(ctx context.Context, tx pgx.Tx) ([]Issue, error)
	// LiveIssues is every record of project that is not finished, by key: each not in phase done,
	// each set back to todo, and each done one that still holds a slot. It is what admission and
	// every per-fact read take, so a fact's cost does not grow with the done records a project
	// keeps; a done record is read only by key (Issue, IssuesOf) or by tree (TreeIssues).
	LiveIssues(ctx context.Context, tx pgx.Tx, project string) ([]Issue, error)
	// PublicationIssues is every issue of project that Dispatch does not show as done, with each
	// done root an unfinished issue of its tree still names, by key.
	PublicationIssues(ctx context.Context, tx pgx.Tx, project string) ([]Issue, error)
	// IssuesOf is the record of each of keys that is an issue of project, by key, leaving out a key
	// with no record; no keys read nothing.
	IssuesOf(ctx context.Context, tx pgx.Tx, project string, keys []string) ([]Issue, error)
	// IssuesByKey is the record of each of keys, whatever its project, by key, leaving out a key
	// with no record; no keys read nothing. It is Issue for many keys in one query.
	IssuesByKey(ctx context.Context, tx pgx.Tx, keys []string) ([]Issue, error)
	// AncestorsOf is the record of each of keys and of every issue above it on the chain of
	// recorded parents, by key, for the issues of project; it walks the chain in one query
	// whatever its depth. It is what the waiting line's pass reads of the issues its live read
	// leaves out, so the one chain walk (Ancestors) crosses a parent already done. No keys read
	// nothing.
	AncestorsOf(ctx context.Context, tx pgx.Tx, project string, keys []string) ([]Issue, error)
	// QueuedRootsUnder is every labelled todo root whose Ancestry holds key, by key: the roots the
	// waiting line may hold under a live root on a chain key is on (Waiting), whose Ancestry an
	// event of key reads again.
	QueuedRootsUnder(ctx context.Context, tx pgx.Tx, key string) ([]Issue, error)
	// QueuedMergeForwardAsk says whether the outbox still holds a merge-forward ask of head to role
	// on issue (MergeForwardMessage, MergeForwardAsk): a row whose end has not landed, which the
	// ready of a launch leaves the ask to, since that end tells a later launch the row did not
	// reach (workflow's MergeForwardAskEnded).
	QueuedMergeForwardAsk(ctx context.Context, tx pgx.Tx, issue string, role claim.Role, head string) (bool, error)
	// QueuedConflictNotice says whether a row of the conflict notice to owner about the conflict
	// queued for issue is still in the outbox: a role_message row carrying conflict, compared by its
	// named fields - owner, generation, phase, repository, number and head - and not by its
	// launch, so a row any launch was sent leaves a later send to that row (workflow's
	// tellConflictAgain), as QueuedMergeForwardAsk does for an ask.
	QueuedConflictNotice(ctx context.Context, tx pgx.Tx, issue string, owner claim.Token, conflict ConflictDelivery) (bool, error)
	// PutConflictNotice writes the delivery state on issue's pull request of repo numbered number
	// at the recorded head under the fact lock, without reading or replacing the rest of the pull
	// request or writing any other pull request of the issue. The repository and the number name
	// the row: two task rows of an issue can stand at the same head, and two repositories can each
	// hold a pull request of one number. repo is the row's own spelling, as its caller read it.
	PutConflictNotice(ctx context.Context, tx pgx.Tx, issue, repo string, number int, notice ConflictNoticeState) error
	// SlottedIssues is the record of each issue of project that holds an admission slot, in slot
	// order, in one read: another project's slot in the shared table, and every issue holding no
	// slot, are left out of the read rather than of the caller's loop.
	SlottedIssues(ctx context.Context, tx pgx.Tx, project string) ([]Issue, error)
	// PutStanding writes issue, the one write of an issue, and in the same statement the copy of
	// its phase and hold from stands alone (PhaseCopy), never from issue's Phase or Hold: the one
	// write of that copy, for Dispatch's status and Dispatch's API. Its one caller is the workflow's
	// one writer (workflow's putStanding), which hands it what the workflow's one function
	// computes. It refuses an issue without its repository, default branch or GitHub's spelling of
	// the repository, and one whose GitHub spelling names another repository. It never moves those
	// three on a recorded issue, whatever the copy it is given holds: an observation prepared before
	// a correction writes no old repository back. CorrectIssueRepository is what moves an issue onto
	// another repository, and this release's rename pass writes a configured rename's new name on a
	// recorded issue through RenameIssueRepository beside it, which a planned
	// change removes. It neither writes nor clears the merge snapshot (Issue.Merge): a whole new
	// record of the issue keeps it. It writes the start merge of a next change
	// (Issue.NextChangeStart) only where it records a new issue, and leaves a recorded issue's to
	// PutNextChangeStart and FillNextChangeStartHead.
	PutStanding(ctx context.Context, tx pgx.Tx, issue Issue, stands PhaseCopy) error
	// PutStandingNotingGatewayClass writes issue as PutStanding does, and answers the outbox key
	// (OutboxRow.Issue) of the gateway_class row the write queued, where it is a first write of an
	// issue that starts now (Issue.StartsNow) or a write that moves the issue's gateway class, or ""
	// where it queued none: the daemon's writer wakes that row's lane on commit, and no lane for a
	// write that queued no row.
	PutStandingNotingGatewayClass(ctx context.Context, tx pgx.Tx, issue Issue, stands PhaseCopy) (string, error)
	// BindSlot records an effective approval, or marks that approval as owing a slot again.
	BindSlot(ctx context.Context, tx pgx.Tx, issue string, binding SlotBinding) error
	// ClearSlotBinding ends the approval's claim to a slot.
	ClearSlotBinding(ctx context.Context, tx pgx.Tx, issue string) error
	// ClearSlotOwed marks an approval whose slot has been accounted for.
	ClearSlotOwed(ctx context.Context, tx pgx.Tx, issue string) error
	// MarkIssueMoved records at as when the daemon last saw key move (Issue.MovedAt), the one
	// writer of that column: the write sites hand it the fact's own moment, and PutStanding names the
	// column nowhere, so no stale copy of an issue can write a movement away.
	//
	// It is monotone — a time at or before the recorded one writes nothing — because the facts
	// that move an issue are not delivered in the order they were made: a GitHub webhook held up
	// behind a redelivery, or a boot that applies a listing beside live events, would otherwise
	// take the record back to an older moment and make a tree read as quieter than it is. An
	// unrecorded key matches no row and writes nothing, which is what a fact of an issue the
	// daemon does not run must do.
	MarkIssueMoved(ctx context.Context, tx pgx.Tx, key string, at time.Time) error
	// MarkHoldBegan records at as when key's hold began (Hold.Since), on its row of issue_holds,
	// replacing the time of any hold before it. It is the one writer of that row, and its callers
	// are the engine's four moves into held (workflow's holdBegan): a failed claim's hold
	// (claimFailed), the stop of a task (stopTask), a parent's hold before its retro
	// (holdBeforeRetro) and the move of a task that leaves the issue held for another task's hold
	// (arrive), each in the transaction that writes the hold. A write that keeps an issue already
	// held in held does not call it, so the hold keeps the moment it began. PutStanding names the row
	// nowhere, so no copy of an issue read before the hold can write its time away.
	MarkHoldBegan(ctx context.Context, tx pgx.Tx, key string, at time.Time) error
	// MarkTreeStalledTold records at as the movement the daemon has told root's tree stopped
	// for (Issue.TreeStalledToldAt), the one writer of that column: the admission pass hands it
	// the tree's newest movement in the transaction that queues the notice, and PutStanding names
	// the column nowhere, so no stale copy of a root can write the mark away.
	//
	// It is not monotone, because it is not a movement of its own: it is the movement that was
	// told about. The rule only ever tells a tree whose newest movement stands after the mark
	// (admit's tellStalledTrees), so each write carries the row forwards anyway, and a key with
	// no record matches no row and writes nothing.
	MarkTreeStalledTold(ctx context.Context, tx pgx.Tx, root string, at time.Time) error
	// UnfilledIssues is every record of the Dispatch project key project written before the record
	// carried its repository, by key; FillIssueRepository fills one such record, once.
	UnfilledIssues(ctx context.Context, tx pgx.Tx, project string) ([]Issue, error)
	FillIssueRepository(ctx context.Context, tx pgx.Tx, key, repo, defaultBranch, githubRepo string) error
	// UnnamedIssues is every record of the Dispatch project key project that carries its repository
	// but was written before the record carried GitHub's spelling of it, by key; NameIssueRepository
	// names one such record on repo, once, with a spelling of that repository, refusing another as
	// FillIssueRepository does.
	UnnamedIssues(ctx context.Context, tx pgx.Tx, project string) ([]Issue, error)
	NameIssueRepository(ctx context.Context, tx pgx.Tx, key, repo, githubRepo string) error
	// CorrectIssueRepository moves a recorded issue onto repo, defaultBranch and githubRepo,
	// keeping the repository the record held and at as Issue.RepoCorrection, and clearing
	// whatever change NoteIssueRepositoryChange noted. It answers whether it wrote the
	// record: false, and nothing written, for a record already on repo, so a pass that reads one
	// correction twice corrects once and the repository the issue left is kept as it was, and for
	// a record that holds no repository (Issue.Unfilled), which FillIssueRepository fills. It
	// refuses an empty repository, default branch or GitHub spelling, and a GitHub spelling that
	// names another repository, as FillIssueRepository does. Those two are a different act:
	// FillIssueRepository and NameIssueRepository fill in what an older record never carried, and
	// each refuses a record that carries it, while this one corrects a record that has a
	// repository, because the repository is Dispatch's fact and the daemon's record follows it.
	// This release's rename pass writes beside it (RenameIssueRepository), and is a third act: it
	// writes a configured pair's new name over its old one, which name one repository, so it
	// keeps no repository the issue left and clears no waiting change, and its statement matches
	// the old name rather than a copy read earlier. The two cannot undo each other: an issue
	// Dispatch still resolves to the pair's old name after the pass is on the same repository,
	// which the correction reads as no change (workflow's sameRepository).
	CorrectIssueRepository(ctx context.Context, tx pgx.Tx, key, repo, defaultBranch, githubRepo string, at time.Time) (bool, error)
	// MarkPullRequestEndedWhileLeft marks the row of repo's pull request number as ended where the
	// workflow wrote its close or merge on the row alone while the row's issue worked on another
	// repository, which told nobody and moved nothing (workflow's writeLeftRow). Only the reopens
	// below clear the mark, and no other write reads or changes it.
	MarkPullRequestEndedWhileLeft(ctx context.Context, tx pgx.Tx, repo string, number int) error
	// ReopenPullRequestsEndedWhileLeft sets open again each row of issue's pull requests in repo
	// that the issue does not link and that carries the mark, taking back a merge with it and
	// clearing the mark, and answers their numbers (reopened), with every open row of issue's pull
	// requests in repo that the issue does not link (open): a correction that brings the issue to
	// repo makes those pull requests its own again, and the end the workflow wrote on them alone, or
	// the head they moved to while left, applies once a read of each finds it (workflow's
	// ApplyRepositoryChange).
	ReopenPullRequestsEndedWhileLeft(ctx context.Context, tx pgx.Tx, issue, repo string) (reopened, open []int, err error)
	// ReopenPullRequestEndedWhileLeft sets open again the row of repo's pull request number where it
	// carries the mark, taking back a merge with it and clearing the mark, and answers whether it
	// did: an issue that links the pull request makes it its own again (workflow's linkAdded), and
	// GitHub's reopen at reopenedAt undoes a close written so (workflow's reopenLeftRow, which
	// reopens only a closed row), which reopens only a row whose clock is no later than reopenedAt
	// and moves its clock there.
	ReopenPullRequestEndedWhileLeft(ctx context.Context, tx pgx.Tx, repo string, number int, reopenedAt *time.Time) (bool, error)
	// NoteIssueRepositoryChange records change, the repository Dispatch names for the issue that
	// the daemon has not applied and why it has not, as Issue.RepoChange; it writes that and
	// nothing else, and nil clears it. So what the record holds here is always a change still to
	// be made: applying it clears the change through CorrectIssueRepository, which is the act this
	// note belongs to rather than FillIssueRepository or NameIssueRepository, whose records carry
	// no repository to change.
	NoteIssueRepositoryChange(ctx context.Context, tx pgx.Tx, key string, change *RepositoryChange) error
	// HandedOffWithoutOpenOrMergedPullRequest lists the running, unheld tasks of project's
	// issues, named on their repository as GitHub spells it, whose implementer recorded a
	// handoff with no pull request that LetsImplementationMove. Each task reads its latest stored
	// run at its current generation and place, whether open or ended, that run's immutable role
	// and branch, and the completion on that step's own phases row. A higher entry of the same
	// role, another task's pull request and the copied issue phase or hold decide nothing.
	// StandingOfTask supplies the task's standing, including the issue's wait on its children;
	// a held, stopped, done, left or agent-waiting task is not listed. Results are ordered by
	// issue and task, and retain the stored run's StepRef for the caller.
	HandedOffWithoutOpenOrMergedPullRequest(ctx context.Context, tx pgx.Tx, project string) ([]HandedOff, error)
	// RepoNote is what the daemon last said on issue about its repository, nil for nothing;
	// PutRepoNote records a note it posts.
	RepoNote(ctx context.Context, tx pgx.Tx, issue string) (*RepoNote, error)
	PutRepoNote(ctx context.Context, tx pgx.Tx, note RepoNote) error
	// PutDispatchIssue writes reading into the copy of Dispatch's issues. A reading writes only the
	// values it carries, and each value keeps the sequence of the reading that wrote it: a reading
	// changes a value only at a higher sequence than that value's own, or where no reading has
	// written it (sequence 0), so a reading at a value's own sequence replaces and removes nothing,
	// and an older one changes nothing at all. A value the reading does not carry stays as the copy
	// holds it, and on a new row takes its column's default at sequence 0, written by no reading.
	// A parent of "" is Dispatch showing no parent, a value written like any other. The row's Seq
	// becomes the highest sequence of any reading it took. An applied reading (Applied) also raises
	// the row's applied sequence to its own where that stands lower, whatever its values did, and
	// any other reading leaves it (DispatchIssueApplied). The claim is fenced apart, on ClaimSeq,
	// whatever the values did: a reading carrying a claim (ClaimSeq above zero) writes it only over
	// an older claim, and one carrying none leaves the stored claim as it stands. A reading whose
	// Seq is zero — a fact the daemon minted from its own record, which Dispatch never said — writes
	// nothing at all, and one that carries no value is refused, as a fault of its caller.
	PutDispatchIssue(ctx context.Context, tx pgx.Tx, reading DispatchReading) error
	// TakeDispatchRefill takes project's refill mark (a dispatch_issue_refills row whose
	// refilled_at is null): it stamps refilled_at, deletes every dispatch_issues row of project, and
	// answers the keys it deleted and true. With no mark it changes nothing and answers false.
	TakeDispatchRefill(ctx context.Context, tx pgx.Tx, project string) (removed []string, refilled bool, err error)
	// PutDispatchClaim writes holder (`<kind>:<id>`, "" for nobody) as key's claim at seq, over an
	// older claim only, and touches nothing of the status or the blockers. It is kept whether or not
	// the mirror has a row of key yet: an event carries the claim as of its own sequence, so a claim
	// event applied before an older issue event (one nak'd and redelivered) must outlast that
	// event's older claim. A claim of a key with no row is read by nothing until the key's row
	// arrives (DispatchIssues lists rows alone), so admission never sees an issue without its
	// status and blockers. A seq of zero writes nothing.
	PutDispatchClaim(ctx context.Context, tx pgx.Tx, key, holder string, seq int64) error
	// DispatchIssues is every mirrored row of the Dispatch project key project, by key.
	DispatchIssues(ctx context.Context, tx pgx.Tx, project string) ([]DispatchIssueRow, error)
	// DispatchIssuesOf is the mirrored row of each of keys and the row of each issue those rows
	// say they wait on, by key, read by primary key: what a judgement of keys reads
	// (blockers.Load), whatever the number of rows the project's mirror holds. No keys read
	// nothing. It names no project: a key is read whatever project it is in, since an issue may
	// wait on an issue of another project and a blocker whose row the judgement cannot read
	// counts as unfinished for ever.
	DispatchIssuesOf(ctx context.Context, tx pgx.Tx, keys []string) ([]DispatchIssueRow, error)
	// BlockerMergesEnabled says whether the store reads and writes merge evidence and acceptances.
	BlockerMergesEnabled() bool
	// PutBlockerMergeReads keeps the newest observation of each blocker for the configured project.
	PutBlockerMergeReads(ctx context.Context, tx pgx.Tx, reads []BlockerMerge) error
	// AcceptBlockerMerges records done or merge for each key and returns the keys changed. It
	// cannot downgrade a final acceptance or replace an acceptance of a newer generation.
	AcceptBlockerMerges(ctx context.Context, tx pgx.Tx, dependent string, generation uint64, kind string, keys []string) ([]string, error)
	// ReconcileProvisionalBlockerMerges tracks unread reopens and returns the generation's
	// provisional acceptances that lapsed or were refuted. It leaves other acceptances alone.
	ReconcileProvisionalBlockerMerges(ctx context.Context, tx pgx.Tx, dependent string, generation uint64, now time.Time, refuted, unread, done []string) ([]string, error)
	// DispatchChildren is every mirrored issue, of any Dispatch project, whose parent is one of
	// parents, grouped by parent and in key order within each group; a parent with no children has
	// no entry, and no parents reads nothing. A later step reads it to decide whether a parent's
	// own first phase waits for a child of its own that is still open.
	DispatchChildren(ctx context.Context, tx pgx.Tx, parents []string) (map[string][]DispatchIssueRow, error)
	// HasDispatchChildren is whether the mirror holds an issue, of any Dispatch project, whose
	// parent is parent, of any status: one row's existence, read without the rows themselves
	// (DispatchChildren reads them).
	HasDispatchChildren(ctx context.Context, tx pgx.Tx, parent string) (bool, error)
	// DispatchClaim is who the claims mirror shows holding key's claim (`<kind>:<id>`, "" for
	// nobody), "" when it holds no claim of key. It reads the claim alone (PutDispatchClaim), with
	// or without a mirrored row of the issue: a claim event applied before the issue's first row is
	// the newest claim Dispatch showed.
	DispatchClaim(ctx context.Context, tx pgx.Tx, key string) (string, error)
	// DispatchIssueApplied is the highest sequence of an issue fact of key the daemon applied (a
	// reading PutDispatchIssue took as Applied), 0 when it applied none or the copy holds no row of
	// key: blockers.Mirror writes every issue fact the daemon applies first, in the fact's own
	// transaction, whether or not the daemon records the issue, and no listing or turn's re-read
	// moves it.
	DispatchIssueApplied(ctx context.Context, tx pgx.Tx, key string) (int64, error)
	Phases(ctx context.Context, tx pgx.Tx, issue string) ([]PhaseRow, error)
	// DeferredReviewRows lists, of this project's issues whose tree does not linger, each task's
	// reviewer row now (rowNowOrder) that holds an outstanding notice and a completion no later
	// than completedBy, by issue and task, whatever phase the issue stands in: the reader judges
	// each row's task where it stands. A notice outstanding on another row of the reviewer is not
	// read.
	DeferredReviewRows(ctx context.Context, tx pgx.Tx, project string, completedBy time.Time) ([]PhaseRow, error)
	// AllPhases is the phases rows of project's issues, by issue, read in one statement: each
	// issue's rows are what Phases answers for it, in the same order, with only the columns the
	// state route reads (Postgres.AllPhases names them; every other field is zero), and an issue
	// with no row has no entry. A row of another project's issue is not read. The state route
	// reads it in place of a Phases read for each issue it lists (projection.Project,
	// projection.Observe).
	AllPhases(ctx context.Context, tx pgx.Tx, project string) (map[string][]PhaseRow, error)
	// ArchitectEntries is the entry the architect's phases row of each of issues names
	// (ArchitectRow), the moment that entry was raised and whether a resume raised it
	// (PhaseRow.Entry, PhaseRow.EntryRaisedAt, whether PhaseRow.EntryAwaiting is set), by issue, read
	// in one statement. The architect runs no step, and its entry stays on its row; every other
	// role's entry is its run's, which the open runs of the same issues answer (OpenRuns,
	// Run.Entry). Admission's sweep weighs a root's architect against that number (admit's
	// owedEntryRoles), reads whether a resume raised it to tell which roots past admitted its
	// architect reach keeps (workflow.ArchitectAtWork), and reads the moment beside them to tell how
	// long the architect has been owed the work the number names (admit's architectStalls), and a
	// read an issue would cost one round trip a slot on every pass of the project (the pass rule on
	// admit's Admission.Apply). An issue whose architect has no row is absent from the answer,
	// which reads as the zero entry.
	ArchitectEntries(ctx context.Context, tx pgx.Tx, issues []string) (map[string]PhaseEntry, error)
	// PhasesOf reads each issue's phase rows in one statement.
	PhasesOf(ctx context.Context, tx pgx.Tx, issues []string) (map[string][]PhaseRow, error)
	// PutPhase writes phase as the row of its issue, its role and its step (StepTask, StepPlace).
	// The entry facts it writes on the architect's row alone: a phase worker's entry is its run's,
	// and a worker's row keeps the entry columns as they stand (Postgres.PutPhase).
	PutPhase(ctx context.Context, tx pgx.Tx, phase PhaseRow) error
	// PutCheckState keeps state as the newest state of its check at its head of its issue, over a
	// state of a lower Dispatch sequence only, and answers whether it changed the row: a state
	// event delivered late, behind a newer one of the same check at the same head, changes nothing.
	PutCheckState(ctx context.Context, tx pgx.Tx, state HeldCheckState) (bool, error)
	// PutCheckSet keeps checks as the set of checks of issue at head of repo, behind the same
	// guard as PutCheckState, and answers whether it changed the row. An empty set is a head with
	// no check. A nil set is an event that told no set (intake.DispatchCheckState.Checks): it writes
	// nothing, so the set held stays, and a head with none held still reads as none (HeadStates).
	PutCheckSet(ctx context.Context, tx pgx.Tx, issue, repo, head string, checks []string, seq int64) (bool, error)
	// HeadStates is what the store holds of issue's checks at head of repo: the head's set, nil
	// where none is held, and the newest state of each check it holds a state of.
	HeadStates(ctx context.Context, tx pgx.Tx, issue, repo, head string) (HeadStates, error)
	// PutCheckStateSerial records that the daemon applied the issue's state event of serial,
	// whether or not it held a set or state from that event. It refuses a serial below 1.
	PutCheckStateSerial(ctx context.Context, tx pgx.Tx, issue string, serial int64) error
	// StatesFenceReached says whether a tester's handoff at serial may be judged on the states the
	// store holds: true where serial is 0, a handoff written while the issue had no state event, or
	// where the daemon holds every serial of the issue from 1 through serial. A serial it never
	// applied keeps the fence below it, the first serials of an issue the workflow recorded only
	// after them among them, and so does an otherwise readable event with an unknown state word.
	StatesFenceReached(ctx context.Context, tx pgx.Tx, issue string, serial int64) (bool, error)
	// MovePhaseToStep writes the step task and place on role's row of no step on issue (StepTask
	// ""), the row a new generation cleared or the release before wrote, so the step's entry
	// selects and moves that row rather than creating a second row beside it. A row of that step
	// standing beside the row of no step fails the move on the primary key.
	MovePhaseToStep(ctx context.Context, tx pgx.Tx, issue string, role claim.Role, task string, place int) error
	// PullRequestOfTask, PullRequestOfRun, PullRequestOfLatestRun, MergePullRequest,
	// TaskPullRequests, PullRequestOnBranch, OpenPullRequestsOnBranch and PullRequestByNumber read
	// pull requests whole, what each remembers of its settled heads with it, for a fact's handling
	// that may write the record back or weighs a settlement against that memory. None reads a pull
	// request by its issue alone: an issue's pull request is the one of the task its reader means,
	// of the run it means (Run.PullRequest), or every task's (TaskPullRequests).
	//
	// PullRequestOfTask is the own pull request of the stored task at its generation: of the pull
	// requests on the branch the task holds in the issue's repository (PullRequest.Task), linked or
	// not, the one ownPullRequest chooses, nil for none and for a task of a generation the issue no
	// longer stands at. A linked pull request that is no task's own is no task's pull request.
	// PullRequestOfRun is the pull request the run names by its stored repository and number
	// (Run.PullRequest), nil where it names none: the own pull request of its branch at its start and,
	// while the run is open, the one each write of a pull request of that branch leaves there,
	// renamed with it, and never a later pull request of the branch once the run has ended.
	// Both refuse a zero identity before reading the store.
	PullRequestOfTask(ctx context.Context, tx pgx.Tx, task TaskID) (*PullRequest, error)
	PullRequestOfRun(ctx context.Context, tx pgx.Tx, ref StepRef) (*PullRequest, error)
	// PullRequestOfLatestRun is the pull request the latest run of the stored task's place names at
	// the task's generation, open or ended, as PullRequestOfRun reads it, and true where that place
	// has a run there: nil and true for a run that names none, and nil and false for a place with no
	// run of the generation, a task that has not started among them, where a reader keeps the read
	// it makes before the task's first run (PullRequestOfTask). It reads the run's stored repository
	// and number alone, and refuses a zero identity before reading the store.
	PullRequestOfLatestRun(ctx context.Context, tx pgx.Tx, task TaskID, place TaskPlace) (*PullRequest, bool, error)
	// LatestRunPullRequest reads only that latest run's stored repository and number
	// (Run.PullRequest), not its record or the pull request row, for a caller that holds the rows
	// already. It distinguishes no run (nil, false) from an unnamed run (nil, true), including an
	// ended run, and reads nothing for an unstarted place. It refuses a zero task identity.
	LatestRunPullRequest(ctx context.Context, tx pgx.Tx, task TaskID, place TaskPlace) (*RunPullRequest, bool, error)
	// MergePullRequest is the own pull request of the task of issue that merges: the task of the
	// plan at the issue's generation that merges (StoredPlan.MergingTask), or task "" where the
	// issue has no plan rows at its generation; nil where that task has none, and where the plan
	// holds no task that merges.
	MergePullRequest(ctx context.Context, tx pgx.Tx, issue string) (*PullRequest, error)
	// TaskPullRequests is each pull request of issue that is a task's, own or other, and each in
	// the issue's repository that no task holds and the issue does not link, as a pull request of
	// an earlier run is, by task (PullRequest.Task), the task's own first among those of one task,
	// then by branch and number. A pull request of another repository is none of them, nor is a
	// linked pull request on no task's branch.
	TaskPullRequests(ctx context.Context, tx pgx.Tx, issue string) ([]PullRequest, error)
	// PullRequestOnBranch is the own pull request of issue on branch, nil for none.
	PullRequestOnBranch(ctx context.Context, tx pgx.Tx, issue, branch string) (*PullRequest, error)
	PullRequestByNumber(ctx context.Context, tx pgx.Tx, repo string, number int) (*PullRequest, error)
	// OpenPullRequestsOnBranch is each open pull request of repo on branch, whatever its issue, in
	// number order, repo compared without case: a read that has only a branch, a push's, answers
	// each open pull request on it, and none for no such row.
	OpenPullRequestsOnBranch(ctx context.Context, tx pgx.Tx, repo, branch string) ([]PullRequest, error)
	// PullRequestRowOfTask, PullRequestRowOfRun, PullRequestRowOfLatestRun, MergePullRequestRow,
	// TaskPullRequestRows, PullRequestRowOnBranch, PullRequestRowByNumber and
	// OpenPullRequestRowsOnBranch read what PullRequestOfTask, PullRequestOfRun,
	// PullRequestOfLatestRun, MergePullRequest, TaskPullRequests, PullRequestOnBranch,
	// PullRequestByNumber and OpenPullRequestsOnBranch read, by the same query, as each pull
	// request's row alone: none of what it remembers of its settled heads, and a record
	// PutPullRequest refuses, naming the read. They are the reads of every reader that never writes
	// the record back.
	PullRequestRowOfTask(ctx context.Context, tx pgx.Tx, task TaskID) (*PullRequest, error)
	PullRequestRowOfRun(ctx context.Context, tx pgx.Tx, ref StepRef) (*PullRequest, error)
	PullRequestRowOfLatestRun(ctx context.Context, tx pgx.Tx, task TaskID, place TaskPlace) (*PullRequest, bool, error)
	MergePullRequestRow(ctx context.Context, tx pgx.Tx, issue string) (*PullRequest, error)
	// MergeRunPullRequestRow is the row alone of the own pull request of the task of issue that
	// merges as the run of that task's place names it at the issue's generation, open or ended
	// (PullRequestRowOfLatestRun), and MergePullRequestRow's where that place has no run there or
	// the issue has no plan rows: the merge a reader of the merging task's work judges
	// (workflow's PhaseFinished, MergingAt, closeMerged's callers; FillIdleClaimsAt's MergedInMerging).
	// PutPullRequest refuses its record, naming the read.
	MergeRunPullRequestRow(ctx context.Context, tx pgx.Tx, issue string) (*PullRequest, error)
	TaskPullRequestRows(ctx context.Context, tx pgx.Tx, issue string) ([]PullRequest, error)
	// TaskPullRequestRowsOf is TaskPullRequestRows for each of issues, by issue key, in one read
	// whatever the number of issues. An issue the record holds no such pull request for has no entry,
	// and no issues reads nothing. PutPullRequest refuses its records, naming the read.
	TaskPullRequestRowsOf(ctx context.Context, tx pgx.Tx, issues []string) (map[string][]PullRequest, error)
	// LeftPullRequests is each open pull request of issue that neither its tasks' reads
	// (TaskPullRequests) nor its set (PullRequestSetsOf) answers: one of a repository other than
	// the issue's own that the issue does not link, which is what a correction of the issue's
	// repository leaves behind. PutPullRequest refuses their records, naming the read.
	LeftPullRequests(ctx context.Context, tx pgx.Tx, issue string) ([]PullRequest, error)
	PullRequestRowOnBranch(ctx context.Context, tx pgx.Tx, issue, branch string) (*PullRequest, error)
	PullRequestRowByNumber(ctx context.Context, tx pgx.Tx, repo string, number int) (*PullRequest, error)
	// PullRequestRepositoriesOfNumber reads repositories of issue's rows with number, in any state
	// and regardless of its set, for workflow.endsSlotBinding's number-only approval lookup.
	PullRequestRepositoriesOfNumber(ctx context.Context, tx pgx.Tx, issue string, number int) ([]string, error)
	OpenPullRequestRowsOnBranch(ctx context.Context, tx pgx.Tx, repo, branch string) ([]PullRequest, error)
	// PullRequestRowsOnBranch is each pull request of repo recorded on branch, whatever its state
	// and its issue, open ones first, then the newest merge first, then in number order, repo
	// compared without case, as rows alone.
	PullRequestRowsOnBranch(ctx context.Context, tx pgx.Tx, repo, branch string) ([]PullRequest, error)
	// ClearedPullRequestClock is the clock (updated_at) of the newest lifecycle event pull request
	// number of repo had applied when a new generation's clear deleted its row (ClearGeneration),
	// repo compared without case as PullRequestByNumber compares it, and the zero time when no clear
	// deleted it or its row held no clock.
	ClearedPullRequestClock(ctx context.Context, tx pgx.Tx, repo string, number int) (time.Time, error)
	// OpenPullRequests is every open pull request of the Dispatch project key project's issues.
	OpenPullRequests(ctx context.Context, tx pgx.Tx, project string) ([]PullRequest, error)
	// OpenPullRequestRepositories is each distinct repository an open pull request of the Dispatch
	// project key project's issues names, or one whose close or merge was written on its row alone
	// while its issue worked elsewhere (MarkPullRequestEndedWhileLeft), whose reopen GitHub can
	// still send, as its row spells it, which is GitHub's spelling.
	OpenPullRequestRepositories(ctx context.Context, tx pgx.Tx, project string) ([]string, error)
	// OpenPullRequestsOnBase is every open pull request of repo recorded on the base branch base,
	// repo compared without case, by issue: the pull requests one push onto that branch may have
	// taken behind or dirty.
	OpenPullRequestsOnBase(ctx context.Context, tx pgx.Tx, repo, base string) ([]PullRequest, error)
	// StackedMergesOnBase is every merged pull request of repo recorded on the base branch base as a
	// merge into another issue's branch (PullRequest.MergedIntoIssueBase), repo compared without
	// case, by issue: the stacked merges a merge of base carries on (workflow's
	// closeOtherTasksCarriedBy).
	StackedMergesOnBase(ctx context.Context, tx pgx.Tx, repo, base string) ([]PullRequest, error)
	// PullRequestsOf is the pull request of each of issues' merge (MergePullRequest), by issue key;
	// an issue the record holds no such pull request for has no entry, and no issues reads nothing.
	// It is one query whatever the number of issues, for a caller that must name the pull request
	// of every issue of a tree and may make no read per issue. It answers a merged and a closed pull
	// request as well as an open one, which OpenPullRequests cannot. It loads no settled heads, and
	// PutPullRequest refuses its records.
	PullRequestsOf(ctx context.Context, tx pgx.Tx, issues []string) (map[string]PullRequest, error)
	// PullRequestSetsOf is the set of pull requests of each of issues, by issue key: each pull
	// request of a task of the issue, its own and each other on its branch, and each pull request
	// the issue links, in any repository (dispatch://INFRA-5910 D2), in the order of their
	// repositories, compared without case, and numbers. A pull request on no task's branch that the
	// issue does not link is none of it. An issue whose set the record holds no row of has no
	// entry, and no issues reads nothing. It loads no settled heads, and PutPullRequest refuses its
	// records.
	PullRequestSetsOf(ctx context.Context, tx pgx.Tx, issues []string) (map[string][]PullRequest, error)
	// ProjectionPullRequests reads each issue's merge (PullRequestsOf), its set (PullRequestSetsOf)
	// and each task's own pull request (PullRequestRowOfRun where the task's place has a run,
	// PullRequestOfTask where it has none) in one read of the rows and one of the tasks' runs, by
	// issue key. It loads no settled heads, and PutPullRequest refuses its records.
	ProjectionPullRequests(ctx context.Context, tx pgx.Tx, issues []string) (map[string]ProjectedPullRequests, error)
	// PutPullRequest writes pr whole, what it remembers of its settled heads with it, as the row of
	// its repository and number, in place of the row the record holds for them in any spelling of
	// the repository, whose issue it keeps; pr.Task and pr.Linked are read and never written
	// (PullRequest.Task, PullRequest.Linked). Draft, DraftAt and DraftChangedAt belong to
	// SetPullRequestDraft, so a stale copy cannot undo a newer GitHub observation. A record that does
	// not say merged, written onto a row that merged, writes nothing: GitHub merges a pull request
	// once, so it was read before the merge. A merged record written onto a row that merged keeps
	// where the row merged (MergedIntoIssueBase). It refuses a record that a list read or a row read
	// made, which loads none of that memory (PullRequest.SettledHeads).
	PutPullRequest(ctx context.Context, tx pgx.Tx, pr PullRequest) error
	// SetPullRequestDraft fences GitHub's draft observation by its updated_at, accepting an equal
	// time or none and retaining the recorded clock where at is zero. Where the flag changes, it
	// stamps DraftChangedAt with recordedAt, the daemon's clock. It reports a changed flag; an
	// older observation or an absent row writes nothing.
	SetPullRequestDraft(ctx context.Context, tx pgx.Tx, repo string, number int, draft bool, at, recordedAt time.Time) (changed bool, err error)
	// SetPullRequestBaseMoved writes the BaseMoved of the pull request number of repo, after, and no
	// other field: the one write a list read's record calls for (workflow's basePush), which
	// PutPullRequest refuses.
	SetPullRequestBaseMoved(ctx context.Context, tx pgx.Tx, repo string, number int, after string) error
	// MovePullRequest writes to as the repository of the row of the pull request number of repo,
	// repo compared without case, and no other field: the row keeps its key's number and everything
	// it holds, and what it remembers of its settled heads follows it through their foreign key (on
	// update cascade, migration 20261204192929). A pull request the record holds no row of moves
	// nothing.
	MovePullRequest(ctx context.Context, tx pgx.Tx, repo string, number int, to string) error
	// DeletePullRequest deletes the row of the pull request number of repo, the table's key, and
	// what it remembers of its settled heads with it; a pull request the record holds no row of
	// deletes nothing.
	DeletePullRequest(ctx context.Context, tx pgx.Tx, repo string, number int) error
	// ClearEarlierRunPullRequest deletes issue's row of the pull request number of repo, repo
	// compared without case, as a clear deletes a row (clearPullRequests): its clock is kept in
	// cleared_pull_requests, so a late opened or reopen of it is fenced as after a clear, and what
	// it remembers of its settled heads goes with it. It is a fact that finds a pull request the
	// record holds open merged or closed before the issue's run began, which is no part of that run
	// (dispatch://INFRA-5910 D6), linked or not: the read of its link (the workflow's
	// pullRequestLinkRead) and its merge or close event (merged, closed, through earlierRunChange).
	// The row is open, so no merge of it is saved as the issue's snapshot. It names issue among the
	// writes of ctx (fact_writes.go) where it deleted a row; a pull request the record holds no row
	// of for issue deletes nothing and keeps no mark.
	ClearEarlierRunPullRequest(ctx context.Context, tx pgx.Tx, issue, repo string, number int) error
	// ReplacePullRequestLinks writes links as the whole of issue's links to pull requests
	// (PullRequestLink): a link of issue that links does not name goes, and each of links stays or
	// is written, its Issue, Refused, ToldAt and ClearedRead ignored. A link that stays keeps its
	// refusal and its marks; a new one is written taken, untold and unread. A link another issue
	// holds moves to issue, taken, untold and unread again, since Dispatch lets one URL link one
	// issue alone and its newest event says which.
	ReplacePullRequestLinks(ctx context.Context, tx pgx.Tx, issue string, links []PullRequestLink) error
	// PullRequestLinksOf is each link of issue, and PullRequestLinksWithRows each link the record
	// holds of any issue with what the row of its pull request says of it (LinkWithRow), in one
	// statement whatever the number of links, each in the order of their repositories, compared
	// without case, and numbers.
	PullRequestLinksOf(ctx context.Context, tx pgx.Tx, issue string) ([]PullRequestLink, error)
	PullRequestLinksWithRows(ctx context.Context, tx pgx.Tx) ([]LinkWithRow, error)
	// PullRequestLinkOf is the link of the pull request number of repo, whichever issue holds it,
	// repo compared without case, nil where no issue links it.
	PullRequestLinkOf(ctx context.Context, tx pgx.Tx, repo string, number int) (*PullRequestLink, error)
	// SetPullRequestLinkTold writes the told mark of the link of the pull request number of repo, at,
	// nil clearing it, and SetPullRequestLinkRefused its refusal, "" taking it; a link the record
	// does not hold writes nothing.
	SetPullRequestLinkTold(ctx context.Context, tx pgx.Tx, repo string, number int, at *time.Time) error
	SetPullRequestLinkRefused(ctx context.Context, tx pgx.Tx, repo string, number int, refused LinkRefusal) error
	// MarkPullRequestLinkClearedRead marks the link of the pull request number of repo read with
	// nothing recorded of its pull request (PullRequestLink.ClearedRead): by the read a clear queued,
	// or by a read of its link or its merge or close event that found its pull request merged or
	// closed before the issue's run began; a link the record does not hold writes nothing. A new
	// generation's clear and a next change's take the mark off (ClearGeneration,
	// ClearChangeGeneration), and a link written anew, or moved to another issue, carries none
	// (ReplacePullRequestLinks).
	MarkPullRequestLinkClearedRead(ctx context.Context, tx pgx.Tx, repo string, number int) error
	// PutReviewAssignment records assigned as its issue's assignment, replacing the one it held
	// (ReviewAssignment), and ReviewAssignmentOf reads issue's, nil where it holds none.
	PutReviewAssignment(ctx context.Context, tx pgx.Tx, assigned ReviewAssignment) error
	ReviewAssignmentOf(ctx context.Context, tx pgx.Tx, issue string) (*ReviewAssignment, error)
	// SetStackedCheckWait records on issue's pull request on branch, the table's key, the next base
	// branch its close waits for, and the merge time that branch must follow, so the pull request of
	// each other task of the issue is left as it was: the wait is the merged row's alone, which
	// pull_requests_stacked_check_shape (20261130100000) refuses on a row that has not merged. An
	// empty base clears that row's wait. Replacing the pull request clears it too.
	SetStackedCheckWait(ctx context.Context, tx pgx.Tx, issue, branch, base string, after time.Time) error
	// ClearStackedCheckWaits clears the wait of each of issue's pull requests, whichever task's row
	// holds it: an issue that leaves at a status other than done owes no production check.
	ClearStackedCheckWaits(ctx context.Context, tx pgx.Tx, issue string) error
	// StackedCheckWaits reads only closes in this project waiting for this repository and branch,
	// each with the branch of the row that holds it.
	StackedCheckWaits(ctx context.Context, tx pgx.Tx, project, repo, branch string) ([]StackedCheckWait, error)
	// StackedCheckWaitsOf returns issue's standing waits on its pull requests of repo, in branch
	// order.
	StackedCheckWaitsOf(ctx context.Context, tx pgx.Tx, issue, repo string) ([]StackedCheckWait, error)
	// ProductionCheckAt reads the check of issue opened at openedAt, nil for none. A zero time
	// is a legacy look fence and can name only the newest check, and only at generation zero.
	ProductionCheckAt(ctx context.Context, tx pgx.Tx, issue string, openedAt time.Time) (*ProductionCheck, error)
	// NewestProductionCheck reads the newest row, nil for none. It serves replay of facts that
	// carried no check identity, and the zero-time branch of ProductionCheckAt.
	NewestProductionCheck(ctx context.Context, tx pgx.Tx, issue string) (*ProductionCheck, error)
	// NewestOpenProductionCheck reads the newest open row for a refusal that names no open check.
	NewestOpenProductionCheck(ctx context.Context, tx pgx.Tx, issue string) (*ProductionCheck, error)
	// ProductionChecksOf reads every check of the generation, oldest first.
	ProductionChecksOf(ctx context.Context, tx pgx.Tx, issue string, generation uint64) ([]ProductionCheck, error)
	// ProductionChecksOfIssue reads all checks of the issue, oldest first, including closed rows.
	ProductionChecksOfIssue(ctx context.Context, tx pgx.Tx, issue string) ([]ProductionCheck, error)
	// OpenProductionChecksOfIssue reads the issue's open checks across generations, oldest first.
	OpenProductionChecksOfIssue(ctx context.Context, tx pgx.Tx, issue string) ([]ProductionCheck, error)
	PutProductionCheck(ctx context.Context, tx pgx.Tx, check ProductionCheck) error
	// CarryProductionChecks moves every check of the carried run, open or closed, to its
	// new generation and tree. Its opening, outcome, look and queued work do not change.
	CarryProductionChecks(ctx context.Context, tx pgx.Tx, issue, tree string, from, to uint64) error
	// OpenProductionChecks is every open check, oldest opened first, then by issue;
	// OpenProductionChecksOfTree those of tree's issues, in the same order.
	OpenProductionChecks(ctx context.Context, tx pgx.Tx) ([]ProductionCheck, error)
	OpenProductionChecksOfTree(ctx context.Context, tx pgx.Tx, tree string) ([]ProductionCheck, error)
	// MarkRunStarted records that the run (issue, generation) of tree started at at, keeping the
	// earliest start the row holds: the one write of RunRetro.StartedAt, made where an issue's
	// first phase starts and for each issue above it, and where a retro step of a run the record
	// holds no row of starts, at a start at which each merge of the issue's set the record holds
	// then counts (workflow's runStart). The row it inserts walks the line besideMerge names
	// (RunRetro.RetroBesideMerge), and a row it finds keeps its line. MarkRetroStarted records the
	// start of a retro step of the run in the transaction that writes the step's start, keeping the
	// first (RunRetro.RetroStartedAt), and refuses a run with no row. Both are what the close reads
	// to decide whether a retro is owed.
	MarkRunStarted(ctx context.Context, tx pgx.Tx, issue string, generation uint64, tree string, at time.Time, besideMerge bool) error
	MarkRetroStarted(ctx context.Context, tx pgx.Tx, issue string, generation uint64, at time.Time) error
	// OpenRetroAfterClose opens the retro Legion runs after the issue's close or beside its merge
	// on the run's row (openedAt, the bound it ends at, its agent's claim token, and the entry of a
	// retro already running at the close), and refuses a run with no row or one whose retro of no
	// phase was opened already. EndRetroAfterClose ends it with an outcome and its cause, and
	// answers the row and true, or the zero row and false where the retro is not open.
	// DropRetroQueued deletes queued retro_bound and retro start rows of the run from the outbox.
	OpenRetroAfterClose(ctx context.Context, tx pgx.Tx, issue string, generation uint64, tree string,
		openedAt, boundAt time.Time, agent claim.Token, entry int64) error
	EndRetroAfterClose(ctx context.Context, tx pgx.Tx, issue string, generation uint64,
		endedAt time.Time, outcome RetroOutcome, cause RetroEndCause) (RunRetro, bool, error)
	DropRetroQueued(ctx context.Context, tx pgx.Tx, issue string, generation uint64) error
	// RunRetro is the row of the issue's run generation, NewestRunRetro the row of its newest run,
	// and NewestRetroAfterClose the row of its newest run that holds a retro after a close; each
	// nil for none.
	RunRetro(ctx context.Context, tx pgx.Tx, issue string, generation uint64) (*RunRetro, error)
	NewestRunRetro(ctx context.Context, tx pgx.Tx, issue string) (*RunRetro, error)
	NewestRetroAfterClose(ctx context.Context, tx pgx.Tx, issue string) (*RunRetro, error)
	// OpenRetroOfIssue is the issue's open retro after a close, nil for none; OpenRetrosOfTree
	// those of tree's issues, by bound, then by issue.
	OpenRetroOfIssue(ctx context.Context, tx pgx.Tx, issue string) (*RunRetro, error)
	OpenRetrosOfTree(ctx context.Context, tx pgx.Tx, tree string) ([]RunRetro, error)
	// TreeTakesRetroWake is whether the architect of tree's root takes the wake of a retro's
	// finding at now: a retro after a close of the tree is open, or the last one ended within
	// pods.RetroWakeWindow of now, whatever the tree's linger. RetrosOfTreeEndedSince is every
	// retro after a close of tree's issues that ended at since or later, by its end.
	TreeTakesRetroWake(ctx context.Context, tx pgx.Tx, tree string, now time.Time) (bool, error)
	RetrosOfTreeEndedSince(ctx context.Context, tx pgx.Tx, tree string, since time.Time) ([]RunRetro, error)
	// CarryRunRetro copies the run's start and its retro's start from generation fromGen to toGen
	// of the same issue, in toTree, for an orphan carried into a tree of its own.
	CarryRunRetro(ctx context.Context, tx pgx.Tx, issue string, fromGen, toGen uint64, toTree string) error
	// SessionClaimsTree says whether the agent session holds a claim in the tree.
	SessionClaimsTree(ctx context.Context, tx pgx.Tx, tree, session string) (bool, error)
	// ArchitectIssueOfSession is the issue of the architect claim that the agent session holds in
	// the tree, and whether it holds one. It reads the claim in any state, as SessionClaimsTree
	// does: a suspended architect's session is still the session of its claim, and a write in
	// Dispatch names that session.
	ArchitectIssueOfSession(ctx context.Context, tx pgx.Tx, tree, session string) (string, bool, error)
	// SessionOfTree says whether a claim of the tree recorded the agent session: as its session now,
	// or as one it left behind, which claim_sessions still holds for that claim (kind session) while
	// the claim names another. Every name a claim records as its session is held for it in
	// claim_sessions first (supervise's holdRecorded), so the claim the hold names is the only claim
	// that can name the session now. A name held for no claim (claim = '', a conflict the boot logs)
	// is a session of the tree only where a claim of the tree names it as its session now: the
	// statement reads that off claims, whatever claim_sessions holds, and a hold of no claim is no
	// claim's left session. It reads a claim's hold under that claim's own project, so it takes no
	// project, in one statement that reads by claims_tree, claim_sessions' primary key and claims'
	// own. An empty session answers false.
	//
	// It answers whose claim stands on an issue, and two readers ask that: the claim release
	// executor, which may release a left session's claim as the tree's own leftover, and
	// workflow.Unresumable, which keeps a waiting root whose claim such a session holds. A reader
	// that asks whether an act carries the tree's authority (sessionStatusWrite,
	// owningArchitectsMove, the ask mirror's dispatchAskOpened, closer and replyToAsk) reads
	// SessionClaimsTree instead: a left session works no claim of the tree now, and the session that
	// replaced it holds that authority, so a status write or an ask of a left session is an
	// outsider's (dispatch://INFRA-3144/comment/5e38193d-eb7b-4eef-b740-e4b42c1f96ed).
	SessionOfTree(ctx context.Context, tx pgx.Tx, tree, session string) (bool, error)
	// SessionClaim is the claim of project that claim_sessions holds the agent session's name for
	// (kind session), with that claim's tree, role and current session, and whether there is one:
	// what tells the project controller's claim from another tree's, and a current session from a
	// left one. project is the spelling claims.project holds, the claim project token, which the
	// outbox carries as its project. A name held for no claim (claim = ''), a name not held, a hold
	// whose claim has no row and an empty session answer false. It reads the hold by
	// claim_sessions' primary key and the claim by claims' own.
	SessionClaim(ctx context.Context, tx pgx.Tx, project, session string) (SessionClaim, bool, error)
	// ProjectClaims is every claim of the named issues of the project, as the quiet measure reads
	// one (TreeClaim): the issue, the claim's state and its two step times, in no order. It is what
	// the admission pass's own measure reads (admit's quietTrees), handed the member issues of the
	// trees the pass measures (TreeMember) — one read of what the agents of every tree are doing,
	// for a pass that judges every tree of the project and may make no read per tree. A claim of an
	// issue that is no member moves no tree (QuietTrees), so it is not read: a done child's
	// retired claims, kept for ever, stay out of every pass.
	//
	// project is the claim project token (claim.ProjectToken): `claims.project` holds the token,
	// lowercased and alphanumeric, not the Dispatch project key the issue records carry (the
	// claim store's IssueRunsElsewhere reads the same column the same way), so the caller
	// converts. The read is through claims_issue, on (issue, project).
	ProjectClaims(ctx context.Context, tx pgx.Tx, project string, issues []string) ([]TreeClaim, error)
	// SuspendedClaims is every claim of the project on an issue that is suspended by source, in
	// token order: its token, issue and role. It is what the boot reads the claims the project
	// release stopped by (workflow's booted, its start of every such claim), whatever their role
	// and wherever their issue stands, since the release lists them nowhere the boot reads.
	//
	// project is the claim project token (claim.ProjectToken), as ProjectClaims takes it. A claim
	// on no issue — the project's own controller — is left out, since it stands in no tree and
	// its own keeper resumes it.
	SuspendedClaims(ctx context.Context, tx pgx.Tx, project string, source supervise.SuspendSource) ([]SuspendedClaim, error)
	// HolderClaims is every role of the project's issues holding a slot, as a slot holder's
	// state reads one (HolderClaim), in no order and never nil: each claim of the project on
	// such an issue, with the queued time of the task it holds that no turn has confirmed, the
	// moment its start under way began where it has not reached its agent's ready, when a report
	// first found gone the process it records and when the launch it is owed was raised, the
	// oldest start that names the claim the outbox holds and the wake of a released pod coming
	// back for it, both keyed by the claim, and each claim a start the outbox holds names on such
	// an issue that the project holds no claims row of.
	// It is what the admission pass reads for the slots reading of the tick notice, and what the
	// daemon's state source reads for its projection, so the two read a holder's roles through
	// one statement. The slots are the ones the caller's transaction holds. projectToken is the
	// claim project token; projectKey is the Dispatch project key used by the outbox.
	HolderClaims(ctx context.Context, tx pgx.Tx, projectToken, projectKey string) ([]HolderClaim, error)
	// HolderClaimsOfIssue is HolderClaims for one issue: its claims and its start-only claims where
	// it holds a slot, and nothing where it holds none. One issue's record reads it (the record
	// route), so it reads no claim of another slot holder.
	HolderClaimsOfIssue(ctx context.Context, tx pgx.Tx, projectToken, projectKey, issue string) ([]HolderClaim, error)
	// AddParkedDecision keeps a relayed decision under the issue it was decided on, for the next
	// start or catch-up of the tree that issue stands in. A ref that issue already keeps keeps its
	// newest decision: a later one, by At, replaces it, KEPT again, so a changes request the
	// person has since followed with an approval of the same spec is not what the start names.
	AddParkedDecision(ctx context.Context, tx pgx.Tx, decision ParkedDecision) error
	// ParkedDecisions is every decision owed to tree — every row whose issue stands in tree now,
	// in any state — newest first, ties by ref. It is what the close of a tree reads: the tree
	// ends owing each of them (workflow's warnKeptDecisionsOfAClosedTree).
	ParkedDecisions(ctx context.Context, tx pgx.Tx, tree string) ([]ParkedDecision, error)
	// UnclaimedKept is what a start or catch-up of tree may name: every row whose issue stands in
	// tree now and that no counting claim or hold holds — a claim counts only while the claiming
	// outbox row's issue stands in the same tree, and a hold only while the holding claim's tree
	// is that tree — newest first, ties by ref, and tree's own readmitted approval on the same
	// rule, the zero KeptApproval when there is none to name
	// (workflow.Engine.ParkedDecisionTask).
	UnclaimedKept(ctx context.Context, tx pgx.Tx, tree string) ([]ParkedDecision, KeptApproval, error)
	// ClaimKeptDecisions claims for outbox row what kept names of what tree is owed and nothing
	// counting claims or holds yet, in the transaction that enqueues row: from then on no other
	// start or catch-up of that tree names it until that row settles what it named. A published
	// catch-up tells it (ForgetKeptDecisions); a start whose task the claim queued leaves it to
	// that delivery, which holds it until its confirmation tells it; either lets go of a kept
	// approval that the told standing alone withholds from the text the architect is given, and
	// leaves it KEPT (workflow.KeptApprovalWithheld, ReleaseKeptClaims, ReleaseHeldApproval); a
	// start or catch-up that reached no architect hands it over (ReleaseKeptClaims,
	// workflow.Engine.HandOverKept), and a row's deletion releases it as a last resort (claimed_by
	// is set null with the row), for the next start or catch-up to name.
	ClaimKeptDecisions(ctx context.Context, tx pgx.Tx, tree string, kept KeptDecisions, row int64) error
	// MoveKeptClaims moves every claim of outbox row from to row to: the re-hold's copy of a catch-up
	// carries the claims of the row it copies, which then finishes.
	MoveKeptClaims(ctx context.Context, tx pgx.Tx, from, to int64) error
	// ReleaseKeptClaims unclaims every parked decision and readmitted approval outbox row holds,
	// and reports the tree each released row is owed to now, by key: the hand-over's first step,
	// since the row told no architect what it named, and what says which trees' architects the
	// hand-over must write a fresh catch-up to (workflow.Engine.HandOverKept). It is also the last
	// step of the settle of a catch-up whose key is marked as withholding the kept approval
	// (KeptApprovalWithheldSource): what the row still claims after the forget of the rest is that
	// approval, which the release leaves KEPT (the daemon's settleTold).
	ReleaseKeptClaims(ctx context.Context, tx pgx.Tx, row int64) ([]string, error)
	// ReleaseHeldDecisions clears the hold the delivery of claim token holds on the rows marks
	// names, and reports the tree each released row is owed to now, by key: the send-time drop of
	// what a held task names of another tree leaves those rows KEPT for that tree to name
	// (workflow's RootTask). A retired delivery's holds go the same way, in the write that retires
	// it (the claim store's RetireDelivery).
	ReleaseHeldDecisions(ctx context.Context, tx pgx.Tx, token claim.Token, delivery string, marks []DecisionMark) ([]string, error)
	// ReleaseHeldApproval clears the hold the delivery of claim token holds on the approval tree
	// keeps, the pair approval names, and leaves that row KEPT for the next start or ready of
	// tree to name: the send-time drop of a kept approval that the told standing alone withholds
	// from a held task (workflow.KeptApprovalWithheld, workflow's RootTask). It queues nothing,
	// and a row that delivery does not hold is left as it is.
	ReleaseHeldApproval(ctx context.Context, tx pgx.Tx, token claim.Token, delivery, tree string, approval KeptApproval) error
	// HeldKeptRefs is the reference of every decision the delivery of claim token still holds: what
	// a held task may still name when it is about to be sent (workflow's RootTask). A reference it
	// named that is gone from here was told by something else, or replaced by a newer decision on
	// the same reference, and this task names it no longer.
	HeldKeptRefs(ctx context.Context, tx pgx.Tx, token claim.Token, delivery string) ([]string, error)
	// ArchitectLaunches is the launch each tree's root architect claim stands at now, by tree, for
	// the trees that have one: what a catch-up queued to another tree's architect is written for
	// (record.CatchUp.Launch), so a failed forward of an older one is not queued again behind it.
	// project is the reading daemon's claim project token: where two claim projects hold a root
	// architect claim of one root, as an operator's spawn can make, that project's claim answers,
	// then the lowest token in byte order. It reads through claims_issue.
	ArchitectLaunches(ctx context.Context, tx pgx.Tx, project string, trees []string) (map[string]uint64, error)
	// ArchitectServed is what the root architect claim of tree has served: the issue generation
	// of the last confirmed delivery carrying one that the claim retired, and the phase entry of
	// the last confirmed delivery carrying one (supervise.Claim.ServingGeneration and
	// ServedEntry), each zero where the tree has no architect claim or its claim has retired no
	// confirmed task carrying one. It is what tells a tree whose architect ran before
	// (workflow.ArchitectStartTask's fourth rule). The launch ArchitectLaunches reads cannot tell
	// it: claims.generation counts the claim's launches, and the claim is kept from one run to
	// the next. project is the reading daemon's claim project token, which decides between two
	// claim projects' root architect claims as ArchitectLaunches does.
	ArchitectServed(ctx context.Context, tx pgx.Tx, project, tree string) (uint64, int64, error)
	// TreeMembersRun is whether an issue of tree other than its root stands past
	// phase.Admitted in the workflow (InWorkflow): its status is none of OutOfWorkflowStatuses
	// and its phase is neither admitted nor done. Those are the members a re-admitted tree's first
	// run starts again, its promotion or the admission pass that finds it running first (admit's
	// startMidPhaseMembers, which passes over a
	// member at admitted and one out of the workflow), and a member a person set todo once its
	// own first phase has started. It is what says a root architect's tree has work under way
	// whatever its claim has served (workflow.ArchitectStart.MembersRun). It answers one bool
	// from an exists over the tree's own issues (issues_tree), where TreeIssues would read every
	// member's whole record, done ones included.
	TreeMembersRun(ctx context.Context, tx pgx.Tx, tree string) (bool, error)
	// KeepReadmittedApproval keeps, for root's next architect start, the step whose document a
	// person approved, that document, the version they approved and that document's latest
	// version, which its re-admission found above the approved one before it cleared the old
	// generation's gate; a later keep replaces it, KEPT again. The step is what the start task
	// names the document by, so an architect told to request approval again is sent to the
	// document the person reviewed, and the document is what the start asks the approval of
	// (KeptApproval.Artifact).
	KeepReadmittedApproval(ctx context.Context, tx pgx.Tx, root string, approval KeptApproval) error
	// DropReadmittedApproval deletes the pair root keeps, if any: a re-admission whose gate holds no
	// stale approval, or under gates.design off, leaves nothing an earlier one kept.
	DropReadmittedApproval(ctx context.Context, tx pgx.Tx, root string) error
	// ReadmittedApproval is the pair root keeps, in any state, zeros when it keeps none.
	ReadmittedApproval(ctx context.Context, tx pgx.Tx, root string) (approved, latest int, err error)
	// TellChildrenFirst marks that the architect that owns issue has been told, for the run
	// generation of tree, that the issue's own first phase waits for the Dispatch children under
	// it, and reports whether this call is the telling. That architect is the root's own for a
	// root. For a child it is the architect above it, since the child's own starts only with that
	// first phase, unless a person set the child back to todo while it ran or was held: that
	// re-entry starts and stops nothing (workflow's ReenterChild), so a child's own architect that
	// held its role still holds it and is the one told. The wait itself is never stored, so that a
	// stale mirror row costs one pass; the telling is, so that the next pass (the pass rule on
	// admit's Admission.Apply, and the boot's) does not tell it again. A re-admission opens a new
	// generation of the tree and so tells it anew, and so does a hand-over, which gives the issue a
	// tree of its own.
	TellChildrenFirst(ctx context.Context, tx pgx.Tx, issue, tree string, generation uint64, at time.Time) (bool, error)
	// TellArchitectsStalled marks that the project's controller has been told each of stalls,
	// for the run its generation names of its tree, and answers, at each index of stalls,
	// whether this call is the telling of that one: a stall already marked, or one an earlier
	// index of the same call marked, answers false, so the one row decides who tells. Each arm has
	// a mark of its own, so a root two arms read wakes the controller twice and one arm hides no
	// other. Each arm is told once, because the pass that raises them runs again and again (the
	// pass rule on admit's Admission.Apply), and a wake that pass repeats would bury the
	// controller's topic. A re-admission opens a new generation and tells it anew, as
	// TellChildrenFirst does, and the tree is in the key for the same reason: a generation names a
	// run within one tree alone. It is one statement however many stalls it marks, and none for no
	// stall, since every pass of the project calls it
	// (admit's TestAFactAsksAsManyStatementsWhateverNumberOfSlotsIsHeld).
	TellArchitectsStalled(ctx context.Context, tx pgx.Tx, stalls []ArchitectStall) ([]bool, error)
	// ArchitectStallsUntold says whether any of stalls holds no mark yet, which is whether the
	// pass TellArchitectsStalled is called from would tell the controller anything. It writes
	// nothing, so the entry sweep's gate asks it in its read-only transaction (admit's
	// OwesEntryWork), in one statement, and in none for no stall.
	ArchitectStallsUntold(ctx context.Context, tx pgx.Tx, stalls []ArchitectStall) (bool, error)
	// ForgetKeptDecisions tells what outbox row's published catch-up named of what tree is owed
	// (KeptDecisions), of the rows row claims or nothing claims: every parked decision still
	// standing at the reference and time it named — a newer decision on the same reference, kept
	// since and unclaimed, survives — and the readmitted approval still standing at the pair of
	// versions it named. One whose issue has left tree since the row was composed is told nothing:
	// its claim and hold are cleared instead, so the tree it stands in now names it. A row whose
	// task reached no architect tells nothing and hands over instead (ReleaseKeptClaims).
	ForgetKeptDecisions(ctx context.Context, tx pgx.Tx, tree string, kept KeptDecisions, row int64) error
	// ClaimSession is the session claims records for token and the agent whose session it is
	// (claims.session_agent, supervise.Claim.SessionAgent, "" where the claim records none), "", ""
	// and no error when the token holds no row. A step's entry reads both: where the session is
	// another agent's than the step's, the record it writes names no session (workflow's
	// baselineTold).
	ClaimSession(ctx context.Context, tx pgx.Tx, token claim.Token) (string, plan.AgentID, error)
	// StartSubmittedReview, PutSubmittedReview, SubmittedReviewOf and SubmittedReviewsOf are the
	// reviews the daemon submits for a role as the review App (SubmittedReview, submitted_reviews):
	// the route records a submission before it asks GitHub and answers a retry from that row, the
	// workflow writes GitHub's review id on it in the transaction that judges the review, and reads
	// a review-App review's row to say whose it is.
	StartSubmittedReview(ctx context.Context, tx pgx.Tx, submitted SubmittedReview) (SubmittedReview, error)
	SetSubmittedReviewAttempt(ctx context.Context, tx pgx.Tx, submitted SubmittedReview) error
	PutSubmittedReview(ctx context.Context, tx pgx.Tx, submitted SubmittedReview) error
	SubmittedReviewOf(ctx context.Context, tx pgx.Tx, repo string, id int64) (*SubmittedReview, error)
	SubmittedReviewsOf(ctx context.Context, tx pgx.Tx, issues []string) (map[string][]SubmittedReview, error)
	// AdmitCloseComment, ReattemptCloseComment, RecordCloseComment and ClearCloseCommentAttempt are
	// the comments a close of task pull requests writes (CloseComment, close_comments): the close
	// admits a comment's key before it sends it, and a run after a send whose outcome is not known
	// reads the pull request's comments for the row's marker before it sends again.
	AdmitCloseComment(ctx context.Context, tx pgx.Tx, c CloseComment, now time.Time) (CloseCommentAdmission, error)
	ReattemptCloseComment(ctx context.Context, tx pgx.Tx, key string, attempted, now time.Time) (time.Time, bool, error)
	RecordCloseComment(ctx context.Context, tx pgx.Tx, key string, commentID int64, now time.Time) error
	ClearCloseCommentAttempt(ctx context.Context, tx pgx.Tx, key string, attempted time.Time) error
	// IssueClaims is every stored claim of issue in project (the claims' project token), in any
	// state, with its stored role, ordered by token: what a walk over every claim of an issue
	// reads (workflow's claimTargets), so each row it writes names one stored claim.
	IssueClaims(ctx context.Context, tx pgx.Tx, project, issue string) ([]IssueClaim, error)
	// ClearGeneration empties the facts one generation of issue owns: a merged or closed pull
	// request, the last generation's reading of a still-open one (the next generation runs on the
	// same branch and pull request), its design gates with what their holders took of them
	// (DesignTold), each role's handoff, review rounds, check states serial, return step, failed
	// inputs, deployment role verdict and summary, and the step each of its phases rows ran, a step
	// of the last generation's plan, the rows of a role folded first into its row now (RoleRowNowRun,
	// rowNowOrder). Each role keeps its claim and the handoff it last named, so a commit an earlier
	// generation reported is never new again; each run keeps its entry, and the task of that entry
	// goes with the generation (RunEntry.Task, RunEntry.Given). It answers each issue whose gate
	// rows it deleted, once, in key order, and queues nothing: the set Dispatch holds for such an
	// issue is the one those rows recorded, so the caller queues the empty set's publication for
	// each, in tx, through its own store, which is the one that wakes the issue's board lane on
	// commit (workflow.Engine.ClearGeneration, the daemon's projectRecords). issue is the record as
	// tx holds it.
	//
	// Before it clears, it runs forget over every decision the tree keeps on a cleared issue, and
	// every changes request the outbox holds on one (QueuedChanges), while that issue's gates
	// stand, and forget deletes each one that is no longer the person's word. The clear deletes
	// those gates, and a gate is the only record of what took a decision's place: a start or
	// catch-up that names a kept decision after the clear, or the delivery of a queued request or
	// the publish of its relay, asks a gate that is gone or new, and the decision would read as the
	// person's word again. A person who requested changes and then approved the latest version as
	// their hand-over would send the new architect, or the controller, to revise the spec they
	// approved. Which rows forget deletes, and which it leaves, is the forget's own rule
	// (workflow.ForgetSuperseded, ForgetKeptDecisions, DropOutboxRows). forget is required, so
	// no clear can skip it: a nil forget is refused before anything is written. The workflow
	// passes a forget that asks what every start, catch-up and delivery asks, through
	// workflow.Engine.ClearGeneration, the only caller, so the clear asks its one rule.
	ClearGeneration(ctx context.Context, tx pgx.Tx, issue Issue, forget KeptForget) ([]string, error)
	// ClearTreeGeneration empties them for every issue of tree, and runs forget over every
	// decision the tree keeps and every changes request the outbox holds on its issues first, as
	// ClearGeneration does, answering the issues whose gates it emptied in the same way
	// (workflow.Engine.ClearTreeGeneration, the only caller). generation is the generation the
	// root leaves, which a re-admission, writing the root's next one first, passes as the one
	// before; every other issue of the tree leaves its current one (Postgres.clearPullRequests).
	// It raises the tree's own run as it clears: the root's tree_generation takes the root's
	// generation, which the re-admission beside it raised. It keeps the own pull request of each
	// member that stands at its merge, whatever its state: the member keeps its generation and its
	// place, and that row is the merge it waits for (Postgres.keptAtMerge). It also empties each
	// phases row's completion (completed_at back to the zero time, as a step's next start clears
	// it), so a worker the return starts again is owed its turn; a clear of one issue and a next
	// change's clear keep the completion.
	ClearTreeGeneration(ctx context.Context, tx pgx.Tx, tree string, generation uint64, forget KeptForget) ([]string, error)
	// ClearChangeGeneration drops the facts generation, the generation of issue a next change
	// leaves, owns when that change starts, and keeps the design gate: ClearGeneration's
	// statements but the gate's and what its holders took of it. The merged pull request goes,
	// with its clock kept in cleared_pull_requests and its merge saved as the issue's snapshot, and
	// each role's handoff, review rounds, verdict and summary go, with the step each of its phases
	// rows ran, the rows of a role folded first into its row now (RoleRowNowRun), as ClearGeneration
	// folds them. For a tree root the tree's architect's phases rows stay whole as well, each with
	// its step, since the tree's architect runs on the tree's generation, which a next change does
	// not raise. No other issue's row is touched, nothing of the gate is published, and no forget
	// runs: the clear drops nothing of the person's word, so it empties no gate and answers no
	// issue.
	ClearChangeGeneration(ctx context.Context, tx pgx.Tx, issue string, generation uint64) error
	// PutMergeSnapshot records merge as issue's newest merge (Issue.Merge), in this transaction. It
	// is the one writer that replaces a snapshot: CompleteMergeSnapshot fills only the fields that
	// name nothing, the whole merge where no snapshot
	// stands. Where one stands, merge replaces it if its merged_at is known and later than the
	// stored one, or the stored one is unknown, and also, whatever its time, where merge is of one
	// of the issue's pull request rows, the one its number names, in state merged, and the stored
	// snapshot is of another pull request (Postgres.PutMergeSnapshot says why). It answers whether
	// the snapshot was written: false leaves the snapshot as it stands, while a standing
	// never-merged confirmation is taken all the same. A merge that names no pull request is
	// refused.
	PutMergeSnapshot(ctx context.Context, tx pgx.Tx, issue string, merge Merge) (bool, error)
	// PutNextChangeStart writes start as the merge issue's next change starts its branch from
	// (Issue.NextChangeStart), in this transaction, whole: a start whose Number is 0 names no merge,
	// and the record then names none, and an empty Base or Head leaves that field empty. It writes
	// those three fields alone, and refuses an issue with no record (Postgres.PutNextChangeStart).
	// PutStanding writes them only where it records a new issue, so a copy read before this write
	// never writes them back. workflow's StartNextChange writes each next change's start merge here.
	PutNextChangeStart(ctx context.Context, tx pgx.Tx, issue string, start Merge) error
	// FillNextChangeStartHead writes head, the final head a read of pull request number answered,
	// as the head of the merge issue's next change starts its branch from
	// (Issue.NextChangeStart.Head), in this transaction, and answers whether it wrote. It writes the
	// head alone, and only where that start merge names number and no head: a start merge whose
	// number changed since the read is of another pull request, and one that names a head already
	// holds what its merge gave, so either is left as it is (Postgres.FillNextChangeStartHead). An
	// empty head or a number below 1 is refused, and nothing is written. The outbox's start of a
	// next change writes the head GitHub answered with it (internal/daemon's startMergedHead), so
	// the record names that head from then on.
	FillNextChangeStartHead(ctx context.Context, tx pgx.Tx, issue string, number int, head string) (bool, error)
	// CompleteMergeSnapshot fills each field of issue's merge snapshot (Issue.Merge) that names
	// nothing with merge's value of it, in this transaction, and answers the snapshot as the record
	// holds it after the write and whether it wrote. It never replaces a field the snapshot names,
	// and writes only where the snapshot names no pull request or names merge's: merge is one pull
	// request's merge, read from its merged row or from GitHub, so its fields are of that pull
	// request alone (Postgres.CompleteMergeSnapshot). A write takes a standing never-merged
	// confirmation, as PutMergeSnapshot does; false writes nothing and answers the zero Merge, and
	// is the answer for an issue with no record too. A merge whose number is below 1 is refused,
	// and nothing is written. The workflow completes a snapshot from its merged row at an entry
	// into verifying from a merge and at the boot (workflow's completeSnapshotFromRow), and from
	// GitHub's answer that the close read carries (internal/daemon's closeRead, workflow's
	// mergeSnapshotRead), so the close's reads of the merge count (Merge.Complete).
	CompleteMergeSnapshot(ctx context.Context, tx pgx.Tx, issue string, merge Merge) (Merge, bool, error)
	// MergeHistoryOf is issue key's merge history as its rows show it now (MergeHistoryRow): its
	// evidence and the class derived from it, read through the one evidence projection. It writes
	// nothing, and refuses a key the record holds no issue of. The merge read reads it before it
	// chooses its next request (internal/daemon's mergeRead).
	MergeHistoryOf(ctx context.Context, tx pgx.Tx, key string) (MergeHistoryRow, error)
	// MergeHistoryRows is the merge history of each recorded issue of project, in key order, through
	// the same projection: of the issues on one of repos, compared without case, or of every issue
	// of the project where repos is empty. It writes nothing.
	MergeHistoryRows(ctx context.Context, tx pgx.Tx, project string, repos []string) ([]MergeHistoryRow, error)
	// ConfirmNeverMerged records, on issue key's row (issues.never_merged_confirmed), that a person
	// confirmed its work never merged. Only a person's move to backlog sets it, which the caller
	// judges.
	ConfirmNeverMerged(ctx context.Context, tx pgx.Tx, key string) error
	// ConsumeNeverMergedConfirmation takes issue key's confirmation in one statement and answers
	// whether one stood, so a confirmation set once is taken once. PutMergeSnapshot, a
	// CompleteMergeSnapshot that writes and every clear of a generation take it as well, and
	// PutStanding keeps it.
	ConsumeNeverMergedConfirmation(ctx context.Context, tx pgx.Tx, key string) (bool, error)
	// PendingMergeRead is issue's standing merge_read row, locked until the transaction ends, nil
	// for none: the request that waits for its merge read.
	PendingMergeRead(ctx context.Context, tx pgx.Tx, issue string) (*PendingMergeRead, error)
	// QueueMergeRead queues read as its issue's one merge_read row where none stands, and answers
	// whether it queued one.
	QueueMergeRead(ctx context.Context, tx pgx.Tx, read MergeRead, now time.Time) (bool, error)
	// TakeOverMergeRead writes a later request's asker, text and person over issue's standing
	// merge_read row, so it takes over the request that waits. Its caller has read that the row
	// stands, and judges whose request may take it over.
	TakeOverMergeRead(ctx context.Context, tx pgx.Tx, issue string, requester claim.Role, request, person string) error
	// RefreshMergeRead asks issue's standing merge_read row for one read of the issue's links, due at
	// now, and answers whether one stood.
	RefreshMergeRead(ctx context.Context, tx pgx.Tx, issue string, now time.Time) (bool, error)
	// CancelMergeRead deletes issue's standing merge_read row, where one stands.
	CancelMergeRead(ctx context.Context, tx pgx.Tx, issue string) error
	// UnreadMergeReads is each standing merge_read row of project whose read ended unread or
	// stopped, by issue.
	UnreadMergeReads(ctx context.Context, tx pgx.Tx, project string) ([]PendingMergeRead, error)
	// MarkMergeUnreadTold records at as the moment the controller was last told of merge_read row
	// id's empty read (MergeRead.ToldAt).
	MarkMergeUnreadTold(ctx context.Context, tx pgx.Tx, id int64, at time.Time) error
	// RecordOwnWriteAsker records asker, a status write the daemon is about to make in Dispatch
	// fenced on its reading and who asked for it, before that write goes, where no row stands at
	// that reading of the issue, and answers the row that holds the reading and whether this call
	// recorded it. A row that stands is answered as it is and never written over, whatever its age:
	// its write may land, so its asker stands until Dispatch refuses that write, the issue's
	// Dispatch event log shows that the write never landed (intake's SettleOwnWrites), an
	// acceptance's set-back cannot be queued so its request is never sent, or a real event of the
	// issue past the reading takes it. A row another transaction commits while the insert waits on
	// it holds the reading as well, and is answered as it stands. tx runs at read committed
	// (intake.WriteOwnStatus names it): at repeatable read that insert fails to serialize instead.
	RecordOwnWriteAsker(ctx context.Context, tx pgx.Tx, asker OwnWriteAsker) (OwnWriteAsker, bool, error)
	// DropOwnWriteAsker deletes asker's row, by its issue, reading and operation, where it stands,
	// once its write is known never to land, so no event of it comes: Dispatch refused that very
	// write, the issue's Dispatch event log shows that it never landed, or its request was never
	// sent. A row of another operation at the reading is left.
	DropOwnWriteAsker(ctx context.Context, tx pgx.Tx, asker OwnWriteAsker) error
	// LandOwnWriteAsker keeps on asker's row, by its issue, reading and operation, where it stands,
	// landedSeq: the sequence of the write's last event on the issue as Dispatch answered the write,
	// which must lie past the reading. Every event of the write then lies between the two.
	LandOwnWriteAsker(ctx context.Context, tx pgx.Tx, asker OwnWriteAsker, landedSeq int64) error
	// OwnWriteAskersBelow is every row of issue recorded at a reading below seq, lowest reading
	// first: the writes whose events, where they landed, lie below a fact at seq.
	OwnWriteAskersBelow(ctx context.Context, tx pgx.Tx, issue string, seq int64) ([]OwnWriteAsker, error)
	// OwnWriteAskerIssues is each issue that holds a row of a write a caller asked for (a
	// Requester), in key order: the issues a listing must not move past such a write's event.
	OwnWriteAskerIssues(ctx context.Context, tx pgx.Tx) ([]string, error)
	// TakeOwnWriteAsker deletes every asker of issue recorded at a reading below seq, the sequence
	// of a real event of issue, and answers the one of the highest reading, nil where none stood.
	// The fact path takes them only once no earlier caller's write among them may still hold an
	// event below seq that the daemon has not applied (intake's PendingOwnWrite).
	TakeOwnWriteAsker(ctx context.Context, tx pgx.Tx, issue string, seq int64) (*OwnWriteAsker, error)
	// PutDefect records a reason of a next change of the issue (Defect) and answers its id.
	PutDefect(ctx context.Context, tx pgx.Tx, defect Defect) (int64, error)
	// OpenDefects is every defect of issue that no withdrawal ended and no merged change carried,
	// oldest first.
	OpenDefects(ctx context.Context, tx pgx.Tx, issue string) ([]Defect, error)
	CarriedUnmergedHeads(ctx context.Context, tx pgx.Tx, issue string, generation uint64) ([]UnmergedHead, error)
	ProveCarriedUnmergedHeads(ctx context.Context, tx pgx.Tx, issue string, generation uint64, heads []string, at time.Time) error
	// OpenPersonRequests is, of keys, each issue that holds an open request of a person (a defect
	// of kind DefectKindRequest whose role is RequesterPerson, as OpenDefects would answer it),
	// true by its key, in one read.
	OpenPersonRequests(ctx context.Context, tx pgx.Tx, keys []string) (map[string]bool, error)
	// Defects is every reason of a next change the issue holds, of any kind and whatever its
	// state, oldest first: the judge of the close reads it before it records a check's fail as a
	// reason, so a fail whose deciding result an earlier change carried records none.
	Defects(ctx context.Context, tx pgx.Tx, issue string) ([]Defect, error)
	// Defect is the defect id of issue, of any kind and whether or not it holds still, nil where
	// issue holds no defect of that id: the one read that tells a withdrawal what it would end.
	Defect(ctx context.Context, tx pgx.Tx, issue string, id int64) (*Defect, error)
	// ClearWaitShown takes out of issue's stored wait (issues.close_wait) what shown, the wait a
	// version of close-wait.md that Dispatch took rendered, said once, so the next version does not
	// say it again: each withdrawal of shown (StoredWait.Withdrawn), matched by its defect and its
	// time, and the end of a change shown said (StoredWait.Ended) where the wait still holds that
	// end. The wait holds each until then, so a write of the wait between the withdrawal or the end
	// and that upload loses it from no version, and a withdrawal or an end the wait gained since
	// that version was rendered stays. It writes the wait only where it takes something out. The
	// caller holds the lock the workflow writes the wait under (the project barrier), so no write of
	// it falls between this read and this write.
	ClearWaitShown(ctx context.Context, tx pgx.Tx, issue string, shown StoredWait) error
	// WithdrawDefect ends the open reported defect or request id of issue with reason, at at. It
	// answers false where issue holds no such row: none of that id, a check's or a production
	// check's reason, one already withdrawn, or one a merged change carried. The reason is
	// required. Who may end a request is the workflow's to judge (a person's request is refused).
	WithdrawDefect(ctx context.Context, tx pgx.Tx, issue string, id int64, reason string, at time.Time) (bool, error)
	// CarryDefects marks each open defect of ids on issue as carried by generation, for task: the
	// change of that generation takes it, so its merge starts no second change for it. task is the
	// plan task whose return carries the defects (workflow's carryReturn) and "" for every other
	// carry, written over whatever an earlier carry left, so no carry keeps an earlier one's task.
	CarryDefects(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string, ids []int64) error
	CarryNextChangeDefects(ctx context.Context, tx pgx.Tx, issue string, generation uint64, ids []int64) ([]Defect, error)
	// A merge receipt alone is not containment evidence for an unmerged-head reason.
	MergeDefects(ctx context.Context, tx pgx.Tx, issue string, generation uint64, at time.Time) error
	// CloseDefectsByPerson accepts an empty person on the ordinary open-defect path, but
	// retirement of a carried head pending proof requires a Dispatch user.
	// It closes open defects and, for a named person, carried heads still awaiting proof, at at.
	// A person's request is ended only where person is the one it names,
	// or any person where it names none, and every other defect whoever closed. A person's done
	// closed the issue. It is the one statement of who ends what on a done. It answers the ids of
	// the defects it ended, in order, and the rows it left open, oldest first: each open request of
	// a person this done did not end.
	CloseDefectsByPerson(ctx context.Context, tx pgx.Tx, issue, person string, at time.Time) ([]int64, []Defect, error)
	// PutCheckRead stores read as the issue's newest read of the checks' states, where no read of a
	// later moment stands. It answers whether it was stored.
	PutCheckRead(ctx context.Context, tx pgx.Tx, read CheckRead) (bool, error)
	// NewestCheckRead is the issue's newest stored read, nil where none is stored.
	NewestCheckRead(ctx context.Context, tx pgx.Tx, issue string) (*CheckRead, error)
	// RefuseBranch records refusal, the refusal for good of an issue_branch row, as its issue's
	// refusal of its generation, where none of that generation stands. It answers whether it was
	// recorded: a second refused row of the generation finds the first, so its architect is told
	// once (internal/daemon's finishRefused).
	RefuseBranch(ctx context.Context, tx pgx.Tx, refusal BranchRefusal) (bool, error)
	// ClearBranchRefusals deletes every refusal issue records: a later row's create of its branch
	// ended with no error (so GitHub holds the branch under the issue's name), or a next change's
	// move took a write on GitHub.
	ClearBranchRefusals(ctx context.Context, tx pgx.Tx, issue string) error
	// BranchRefusals is the refusal of each issue of project at the generation it stands in now,
	// by issue key: what the state names (api.Issue.BranchRefused).
	BranchRefusals(ctx context.Context, tx pgx.Tx, project string) ([]BranchRefusal, error)
	// StartRun inserts the run of the stored task at place, open at the next count of starts,
	// with the claim, moment, entry, pull request decision and record start names. An undecided
	// pull request is chosen on the task's branch (ownOnBranch). TaskID supplies the generation.
	// Zero task identities, places with no kind and starts with no claim are refused.
	// Generation clears leave every run: the generation is part of the record's id already,
	// and the count only rises across generations.
	StartRun(ctx context.Context, tx pgx.Tx, task TaskID, place TaskPlace, start RunStart) (Run, error)
	// Run reads exactly the stored run ref names, whether open or ended, refusing a zero ref.
	Run(ctx context.Context, tx pgx.Tx, ref StepRef) (Run, bool, error)
	// Run-owned wait writes are fenced by the stored run reference and the declaration id.
	PutRunWait(ctx context.Context, tx pgx.Tx, ref StepRef, token claim.Token, wait RunWait) error
	EndRunWait(ctx context.Context, tx pgx.Tx, ref StepRef, id, cause, by string, at time.Time) (bool, error)
	RunOfWait(ctx context.Context, tx pgx.Tx, issue, id string) (Run, bool, error)
	// RunOfClaimWait is the run of issue whose claim is token and whose wait id is id, the whole
	// id: a news report reads its wait by both, so it never reads another claim's.
	RunOfClaimWait(ctx context.Context, tx pgx.Tx, issue string, token claim.Token, id string) (Run, bool, error)
	WaitingRuns(ctx context.Context, tx pgx.Tx, project string) ([]Run, error)
	// RunOfNotice resolves the wire notice at the issue's current generation.
	RunOfNotice(ctx context.Context, tx pgx.Tx, issue string, step NoticeStep) (Run, bool, error)
	// LatestRun is the latest run of place on issue, whatever its mark, and true; false where the
	// place has none (Postgres.LatestRun).
	LatestRun(ctx context.Context, tx pgx.Tx, issue string, place StepPlace) (Run, bool, error)
	// EntryRuns is, of each of issues, each run whose start raised the highest entry its role
	// raised at its place, whatever its mark and its generation, in one read: the runs every
	// reader of a phase worker's entry reads it from (Postgres.EntryRuns, RoleEntryRun,
	// EntryRunAt).
	EntryRuns(ctx context.Context, tx pgx.Tx, issues []string) ([]Run, error)
	// GiveRunTask writes task and its composed selection as the work the role of the run ref
	// names was given for that run's entry (RunEntry.Given, GivenPull), for a retry of the entry
	// (workflow's restart); a run the store does not hold is refused (Postgres.GiveRunTask).
	GiveRunTask(ctx context.Context, tx pgx.Tx, ref StepRef, task string, pull PullRequestSnapshot) error
	// MarkSignedOff records the obligation of task's acceptance place without creating a run, with
	// at, the moment of the fact that applies the sign-off, which a replay of the same generation
	// keeps. Its generation comes from the stored task. The next start of the place clears it.
	MarkSignedOff(ctx context.Context, tx pgx.Tx, task TaskID, place TaskPlace, at time.Time) error
	// TakeSignOff consumes task's acceptance obligation in the move's transaction.
	// It answers what the place held of task's generation, clearing an older obligation too.
	TakeSignOff(ctx context.Context, tx pgx.Tx, task TaskID, place TaskPlace) (SignOffTaken, error)
	// UnprovedSignOffs counts unfinished issues of project with an unproved sign-off.
	UnprovedSignOffs(ctx context.Context, tx pgx.Tx, project string) (int64, error)
	// QueueOpenAttestations queues the write onto Dispatch of each attestation an open issue of
	// project holds at its current generation that names its step record and that no queued row
	// already writes, and answers how many it queued (Postgres.QueueOpenAttestations): the boot's
	// send again of what left the queue.
	QueueOpenAttestations(ctx context.Context, tx pgx.Tx, project string) (int, error)
	// OpenStep is the open run of a step of issue at generation, of task where task is not "",
	// whose start wrote the latest moment, of the several an issue can have open (Postgres.OpenStep),
	// and the zero StepEntry where none is open.
	OpenStep(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string) (StepEntry, error)
	// EndRun marks the run ref names ended at endCommit, the commit its end names ("" for none),
	// and answers it and true, in the transaction that writes the run's end (workflow's endRun);
	// false where that run has its end already, so one run gets one end.
	EndRun(ctx context.Context, tx pgx.Tx, ref StepRef, endCommit string) (Run, bool, error)
	// OpenUncountedStep opens, at the daemon's boot, the run at place that no start of this release
	// counted, with what start names — at the count 0 for a place with no run, the next count after
	// a latest run that reads RunUncounted, which it marks ended — and answers true; it queues
	// nothing (workflow's OpenUncountedRuns). False, and nothing written, where the place's latest
	// run is open or ended.
	OpenUncountedStep(ctx context.Context, tx pgx.Tx, task TaskID, place TaskPlace, start RunStart) (bool, error)
	// OpenRuns is every open run of each of issues, in one read: what the end of a step's run reads
	// of the issues one fact touched (workflow's settleRuns).
	OpenRuns(ctx context.Context, tx pgx.Tx, issues []string) ([]Run, error)
	// Runs is the latest run of each place of each of issues, whatever its mark, in one read
	// (Postgres.Runs).
	Runs(ctx context.Context, tx pgx.Tx, issues []string) ([]Run, error)
	// LastRunOfRole is the run role works now or worked last on task at generation: its open run
	// first, else the run whose start came last; false where it ran none (Postgres.LastRunOfRole).
	// An empty task discovers one only where unambiguous; runs of several tasks are refused.
	// A newer generation's run at the same place does not hide the requested generation's run.
	LastRunOfRole(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string, role claim.Role) (Run, bool, error)
	// RunOfClaim is the run of issue at generation that token runs, and true: its open run there,
	// else its latest run there; false where it runs none at generation, whatever it runs at
	// another (Postgres.RunOfClaim). It is the run a fact a claim reports is of, whose task is the
	// fact's task.
	RunOfClaim(ctx context.Context, tx pgx.Tx, issue string, generation uint64, token claim.Token) (Run, bool, error)
	// RunOfEntry reads the run of the claim's reported entry for role at generation, even when
	// a newer run of that claim has started or the claim works another role at the same entry.
	RunOfEntry(ctx context.Context, tx pgx.Tx, issue string, generation uint64, token claim.Token, role claim.Role, entry int64) (Run, bool, error)
	// StepStands says whether token runs an open run of issue at generation whose place's phase is
	// at and whose task is neither held nor stopped (Postgres.StepStands): whether a delivery or a
	// start queued for at on that run is still its claim's work.
	StepStands(ctx context.Context, tx pgx.Tx, issue string, generation uint64, token claim.Token, at phase.Phase) (bool, error)
	// WaitsForItsSlot says whether issue owes a worker a current start that waits for its
	// admission slot while no slot of the issue stands, by the task/run fence admission reads
	// (Postgres.WaitsForItsSlot), so an obsolete start cannot silence a released worker's backstop.
	WaitsForItsSlot(ctx context.Context, tx pgx.Tx, issue string) (bool, error)
	// MarkOwnerStepTold records whom the owner-step of the run step names reached, told: the
	// daemon's outbox writes it as the listener takes the notice (Postgres.MarkOwnerStepTold). A
	// new run has reached nobody, and no notice of it has ended.
	MarkOwnerStepTold(ctx context.Context, tx pgx.Tx, ref StepRef, told OwnerTold) error
	// MarkOwnerStepEnded records at as the end of the owner-step of the run step names where the
	// outbox finished its row, told or not (Postgres.MarkOwnerStepEnded).
	MarkOwnerStepEnded(ctx context.Context, tx pgx.Tx, ref StepRef, at time.Time) error
	// ForgetOwnerStepTold clears whom the owner-step of the run step names reached, and keeps the
	// moment its notice ended (Postgres.ForgetOwnerStepTold).
	ForgetOwnerStepTold(ctx context.Context, tx pgx.Tx, ref StepRef) error
	// OwnerStepPending says whether issue's outbox still holds an unpublished owner-step of the
	// run step names (Postgres.OwnerStepPending).
	OwnerStepPending(ctx context.Context, tx pgx.Tx, issue string, step NoticeStep) (bool, error)
	// KeepStartTotals keeps what the start of the run ref names read of its agent, on that run's
	// row, which the run's end reads with the run (Postgres.KeepStartTotals).
	KeepStartTotals(ctx context.Context, tx pgx.Tx, ref StepRef, totals StartTotals) error
	// KeepLaunch records an actual process start's profile once, without changing existing rows.
	KeepLaunch(ctx context.Context, tx pgx.Tx, key LaunchKey, profile string) error
	// AgentLaunches is the claim agent's generation now, whether its row records a process, and
	// each of its launch rows from the generation since on (Postgres.AgentLaunches).
	AgentLaunches(ctx context.Context, tx pgx.Tx, agent claim.Token, since uint64) (AgentLaunches, error)
	// AgentLaunchNow is the claim agent's generation now, whether its row records a process, and
	// its launch row of that generation alone, the one row a step's start reads
	// (Postgres.AgentLaunchNow).
	AgentLaunchNow(ctx context.Context, tx pgx.Tx, agent claim.Token) (AgentLaunches, error)
	// KeepRead keeps read as the newest read of the launch key where its Read is above the one the
	// store holds. A launch with no row, one of a release before, gets its row with no profile.
	KeepRead(ctx context.Context, tx pgx.Tx, key LaunchKey, read LaunchRead) error
	// KeepFinal keeps final as the final totals of the launch key where the store holds none. A
	// launch with no row gets its row, with profile, the role profile the daemon started it on
	// ("" for none known), which a later claim write of the launch leaves as it stands.
	KeepFinal(ctx context.Context, tx pgx.Tx, key LaunchKey, final LaunchRead, profile string) error
	// KeepLateCount keeps what the end of a run counted where it lacked a launch's final totals,
	// replacing the count kept under the same record id.
	KeepLateCount(ctx context.Context, tx pgx.Tx, count LateCount) error
	// DropStaleLateCounts drops each late count of project kept more than LateCountKept ago and
	// answers them; several projects' daemons share one database, so it drops only project's rows.
	DropStaleLateCounts(ctx context.Context, tx pgx.Tx, project string) ([]LateCount, error)
	// PendingLateCounts is each late count of project with at least one awaited final already kept,
	// locked for the rest of tx: the boot counts those a stop between a final's write and its count
	// left waiting (workflow's CountStoredFinals).
	PendingLateCounts(ctx context.Context, tx pgx.Tx, project string) ([]LateCount, error)
	// DropLateCount drops the late count kept under the record id.
	DropLateCount(ctx context.Context, tx pgx.Tx, id string) error
	// StepAgentClaims is each claim not retired whose agent a fact of issue can start or end a
	// step of: the issue's own claims and the architect of its tree.
	StepAgentClaims(ctx context.Context, tx pgx.Tx, issue string) ([]claim.Token, error)
	// PutPlan stores version v of the plan of v's issue at v's generation, with the tasks it
	// gives and their steps. The same version given twice is refused, and so is a step of a task
	// it does not give. A task the generation holds already takes the version's text and
	// attributes and keeps where it stands (MoveTask, StopTask, PutReturnCounts); the steps of
	// each task it gives are its steps alone.
	PutPlan(ctx context.Context, tx pgx.Tx, v PlanVersion, tasks []PlanTask, steps []PlanStep) error
	// PutPlanRoles writes the roles version of the plan of issue at generation defines over every
	// role that generation holds: a role the version does not define is gone, and nil leaves none.
	PutPlanRoles(ctx context.Context, tx pgx.Tx, issue string, generation uint64, version int, roles []PlanRole) error
	// Plan is the plan of issue at generation: its highest version, every task, every step and
	// every role it defines. nil where the generation has no plan rows: an issue that ran before
	// plans, and a generation no plan reached yet.
	Plan(ctx context.Context, tx pgx.Tx, issue string, generation uint64) (*StoredPlan, error)
	// HasPlan reads whether the run has a plan without loading its tasks or steps.
	HasPlan(ctx context.Context, tx pgx.Tx, issue string, generation uint64) (bool, error)
	// PlansOf is each issue's plan at its own generation, as Plan answers it, read in one statement.
	// An issue with no plan rows at its generation has no entry. It is read beside PhasesOf.
	PlansOf(ctx context.Context, tx pgx.Tx, issues []string) (map[string]*StoredPlan, error)
	// PlanRoleOf is the role named role that the plan of issue defines at the issue's current
	// generation, and false, with no error, where it defines none of that name.
	PlanRoleOf(ctx context.Context, tx pgx.Tx, issue, role string) (PlanRole, bool, error)
	// PlanRoleDefinitions is each role the plan of issue at generation defines, by its name, its
	// type and its model, with no prompt, in name order; nil where it defines none.
	PlanRoleDefinitions(ctx context.Context, tx pgx.Tx, issue string, generation uint64) ([]plan.PlanRole, error)
	// PlanStepsOf is every plan_steps row of issue, of every generation, each with the name of its
	// agent, ordered by generation, task and place: the earlier rows NameAgents names a version's
	// agents from.
	PlanStepsOf(ctx context.Context, tx pgx.Tx, issue string) ([]PlanStep, error)
	// KeyNames is every name a key's agent held on issue (plan_key_names), the lasting record that
	// no deletion of a plan removes: NameAgents reserves each for its key beside the plan_steps rows.
	KeyNames(ctx context.Context, tx pgx.Tx, issue string) ([]KeyName, error)
	// PlansInForce is each owner's version of issue's plan that is the plan in force of its
	// generation, generation 0 and each carried copy included, in the order they were given. It
	// judges no giver: OwnersNewestPlan, PlansOfEarlierOwners and PlansOfOwners judge each through
	// the store their caller hands (GivenByOwner).
	PlansInForce(ctx context.Context, tx pgx.Tx, issue string) ([]PlanVersion, error)
	// AddPlanGiver adds giver, at at, to the givers of version of the plan of issue at generation
	// (PlanVersion.EarlierGivers), and answers whether it changed the row: it changes nothing where
	// the version names that giver already.
	AddPlanGiver(ctx context.Context, tx pgx.Tx, issue string, generation uint64, version int, giver claim.Token, at time.Time) (bool, error)
	// PlanAdded is the tasks version of the document artifactID of the plan of issue at
	// generation recorded it added (PlanVersion.Added), [] where it added none or the store holds
	// no such version: what register_plan answers once the fact of a give of it is taken.
	PlanAdded(ctx context.Context, tx pgx.Tx, issue string, generation uint64, artifactID string, version int) ([]string, error)
	// TasksAdded is, for each task id a version of the plan of issue at generation added, the
	// highest such version (Postgres.TasksAdded).
	TasksAdded(ctx context.Context, tx pgx.Tx, issue string, generation uint64) (map[string]int, error)
	// EarlierPlanTasks holds the task rows needed to attribute work before generation.
	EarlierPlanTasks(ctx context.Context, tx pgx.Tx, issue string, generation uint64) ([]PlanTask, error)
	// CarryPlan copies each version with its givers, added-task records and defined roles.
	// With carried, tasks retain their places, holds, counts, branches, joins and waiting starts,
	// and the generation retains every branch name it gave. Without carried, tasks wait at no act
	// with cleared runtime state. It writes nothing where from has no plan rows.
	CarryPlan(ctx context.Context, tx pgx.Tx, issue string, from, to uint64, carried bool) error
	// DeletePlan deletes the plan of issue at generation from its four tables.
	DeletePlan(ctx context.Context, tx pgx.Tx, issue string, generation uint64) error
	// DeleteTasks deletes each of tasks, waiting or stopped, with its steps, and gives back the
	// carry of each open reported defect the generation carries for one of them.
	DeleteTasks(ctx context.Context, tx pgx.Tx, issue string, generation uint64, tasks []string) error
	// RunningSteps is issue's running steps as a fresh read would answer them (Issue.Running),
	// read from its plan rows with issue standing where stands says (RunningOf): the caller's
	// standing, never issue's copy of its phase and hold.
	RunningSteps(ctx context.Context, tx pgx.Tx, issue Issue, stands PhaseCopy) ([]RunningStep, error)
	// StoppedStep is the step the stop of task, a task of issue's run, ended, read from its plan
	// rows as a running step is read; for task "" the step of the first stopped task while a stop
	// holds the issue. ok is false for a task that is not stopped, and for any other issue.
	StoppedStep(ctx context.Context, tx pgx.Tx, issue Issue, task string) (step RunningStep, ok bool, err error)
	// MoveTask writes where task stands and its state, which is not stopped (StopTask) or held
	// (HoldTask), clears a stop's reason and ends a hold's reason, its step's wait and what its
	// start kept for after that wait, and clears the hold's unknown-origin mark.
	MoveTask(ctx context.Context, tx pgx.Tx, task TaskID, place TaskPlace, state TaskState) error
	// StopTask writes task stopped for reason, at the place it stands, ending a hold's reason, its
	// step's wait and what its start kept for after that wait.
	StopTask(ctx context.Context, tx pgx.Tx, task TaskID, reason string) error
	// HoldTask writes a running or held task held at the place it stands, for reason: "" for a
	// failed claim, HoldEscalated or HoldForChildren.
	HoldTask(ctx context.Context, tx pgx.Tx, task TaskID, reason HoldReason) error
	// ReleaseTask releases a held task at its place: waiting at no act, running at an act. It
	// clears the hold reason and unknown-origin mark.
	ReleaseTask(ctx context.Context, tx pgx.Tx, task TaskID) error
	// SetStepWait writes what the step at a running task's place waits for, since at;
	// StepWaitNone with a nil at ends its wait.
	SetStepWait(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string, wait StepWait, at *time.Time) error
	// WaitForJoin writes that the step at a running task's place waits for the join of its task's
	// needs, since at, and answers the attempt of that join, one more than the task's last.
	WaitForJoin(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string, at time.Time) (int, error)
	// KeepWaitedStart writes what the start of the step at a running task's place, which waits for
	// its join or its agent, kept for the start after the wait.
	KeepWaitedStart(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string, start WaitedStart) error
	// ReportJoinedStep writes the report of the step at a place of the join at a running task's
	// place as taken, with the step a failed report named to return to where it is earlier than the
	// one the join kept.
	ReportJoinedStep(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string, place, returnTo int) error
	// RetractJoinedReport takes back the report of the step at a place of the join at a running
	// task's place, and writes the step the join returns to in place of the one it kept.
	RetractJoinedReport(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string, place, returnTo int) error
	// KeepStartAtNoAct writes the reason and person's re-admission the next start of a task
	// waiting at no act names, which that start reads from the task's row before moving it.
	KeepStartAtNoAct(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task, reason string, r *Readmission) error
	// AgentWaiters is each step of a running task that waits for its agent, the one that has waited
	// longest first (by the moment its wait began, then by task id).
	AgentWaiters(ctx context.Context, tx pgx.Tx, issue string, generation uint64) ([]RunningStep, error)
	// IssuesWithAgentWaiters is each of keys whose run holds a step that waits for its agent, in
	// one query for all of keys.
	IssuesWithAgentWaiters(ctx context.Context, tx pgx.Tx, keys []string) ([]string, error)
	// IssuesWithJoinWaiters is each issue whose current plan holds a running task waiting for its join.
	IssuesWithJoinWaiters(ctx context.Context, tx pgx.Tx, keys []string) ([]string, error)
	// AssignTaskBranch gives task its GitHub branch, once, and answers it: the issue's own branch
	// for the first task of the generation to start, else the first give of the task's slug that
	// the generation has given no task, even one a later version removed, and that no earlier
	// generation gave where this one is the issue's next change. The one task of a plan of one
	// takes the issue's own branch again where the generation gave each of its names to the one
	// task of a plan of one. The generation's task rows are locked first, so two starts at one time
	// never take one name.
	AssignTaskBranch(ctx context.Context, tx pgx.Tx, task TaskID) (string, error)
	// SetJoinResult writes, in place of what the task held, the needs of task whose merge into the
	// branch the join of its needs is made on GitHub refused as a conflict, and whether GitHub
	// refused as a conflict the merge of task's join branch into its own branch.
	SetJoinResult(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string, needs []string, unmerged bool) error
	// Attestation evidence survives phase clears and is keyed independently for each input.
	SetPassedHead(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task, head string) error
	SetJoinedHeads(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task, head string, inputs map[string]string) error
	PutAttestation(ctx context.Context, tx pgx.Tx, evidence Attestation) error
	Attestations(ctx context.Context, tx pgx.Tx, issue string, generation uint64) ([]Attestation, error)
	AddSharedReturnReport(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task, head string, place int64, report string, version int, body string) (bool, error)
	SharedReturnReports(ctx context.Context, tx pgx.Tx, run StepRef, head string) ([]string, error)
	// ReturnCounts is the counts of returns of task: on the task for a generation with plan rows,
	// on the implementer's phases row for one with none.
	ReturnCounts(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string) (ReturnCounts, error)
	// PutReturnCounts writes the counts of returns of task where ReturnCounts reads them, and
	// nothing else of that row.
	PutReturnCounts(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string, c ReturnCounts) error
	// PlanTasksOf is every task of the plan of each issue of the Dispatch project at the issue's
	// current generation, in one read; an issue with no plan rows at that generation has none.
	PlanTasksOf(ctx context.Context, tx pgx.Tx, project string) ([]PlanTask, error)
	// TaskActsOf reads every act of the project's current plans, by issue and task ID.
	TaskActsOf(ctx context.Context, tx pgx.Tx, project string) (map[string]map[string]RunningStep, error)
	// GatesOf is every design gate issue holds, by step: one entry for each step the issue's
	// architect has registered. An issue with no gate at all gives an empty map, and a step with
	// no row has no entry.
	GatesOf(ctx context.Context, tx pgx.Tx, issue string) (map[DesignStep]DesignGate, error)
	// Gates is the design gates of each of issues, by issue and then step, in one read: the
	// gates one look over many trees judges from (ReadLineFacts), rather than a read per tree
	// under the fact lock. An issue with no gate has no entry. An empty issues makes no read and
	// answers an empty map.
	Gates(ctx context.Context, tx pgx.Tx, issues []string) (map[string]map[DesignStep]DesignGate, error)
	// GatedIssues is the key of each issue of project that holds at least one design gate and that
	// Dispatch does not show as done, in key order: the issues a pass over every recorded gate
	// publishes (the daemon's boot publication), read in one query rather than one per record. An
	// issue with no gate, and one Dispatch shows done, is left out.
	GatedIssues(ctx context.Context, tx pgx.Tx, project string) ([]string, error)
	// GatesForArtifact is every gate registered on artifactID, in issue order: the document owner's
	// gate and each copy a hand-over carried to a child of its tree. Each row carries its own step.
	GatesForArtifact(ctx context.Context, tx pgx.Tx, artifactID string) ([]DesignGate, error)
	// GatesForBasisArtifact is every gate whose basis names artifactID as the ancestor's document,
	// in issue and then step order: the steps it stands open on and the steps pending on a request
	// of it, of every tree. A step whose basis has ended is not among them.
	GatesForBasisArtifact(ctx context.Context, tx pgx.Tx, artifactID string) ([]DesignGate, error)
	// GatesByPendingAsk is every gate pending on ask, the ancestor's open approval request, in
	// issue and then step order, of every tree.
	GatesByPendingAsk(ctx context.Context, tx pgx.Tx, ask string) ([]DesignGate, error)
	// GatesOnBasisOfOtherProjects is every gate of an issue of project that Dispatch does not show
	// done whose basis, standing or pending, is an issue of another project (the text of its key
	// before the first "-"), in issue and then step order: the steps whose ancestor's events the
	// daemon never hears, since it drops every event of another project's issue, so the controller
	// tick reads each again. A step whose basis has ended is not among them.
	GatesOnBasisOfOtherProjects(ctx context.Context, tx pgx.Tx, project string) ([]DesignGate, error)
	// QueuedSeedSteps is each step of an issue of project that a gate seed or a pending-basis seed
	// still in the outbox reads, whether it is due, running or waiting out its backoff: a seed
	// queued for a step is the read another one would make, so the controller tick queues none
	// beside it. A gate seed written before a deployment named steps reads the spec step.
	QueuedSeedSteps(ctx context.Context, tx pgx.Tx, project string) (map[SeedStep]struct{}, error)
	// GatesRestingOn is every gate that rests on one of ancestors in this generation
	// (DesignGate.RestsOnIssue), in issue and then step order, of every tree: each a basis on
	// such an ancestor opened at some point, and each whose basis names one now, standing or
	// pending. It is one query whatever the number of ancestors.
	GatesRestingOn(ctx context.Context, tx pgx.Tx, ancestors ...string) ([]DesignGate, error)
	// PutGate writes one gate row, keyed by its issue and its step. A gate built with no step is
	// written as DesignStepSpec (Postgres.PutGate). A basis it carries names its ancestor, the
	// ancestor's document and version and the daemon's time of the registration, and a pending
	// one its request, or the write is refused.
	PutGate(ctx context.Context, tx pgx.Tx, gate DesignGate) error
	// TreeTold is every told row of the issues of tree (DesignTold), by issue, audience and agent,
	// as each audience took it, the credit of every confirmed delivery not yet final counted on the
	// record of the agent it names (Postgres.TreeTold).
	TreeTold(ctx context.Context, tx pgx.Tx, tree string) ([]DesignTold, error)
	// BaselineTold writes the record the architect's entry starts from: the architect's row at the
	// approved versions root's gate rows hold in this transaction, when issue holds no such row
	// (Postgres.BaselineTold).
	BaselineTold(ctx context.Context, tx pgx.Tx, issue, root string, at time.Time) error
	// BaselineAgentTold writes the record a holder agent's entry starts from, by the fresh agent's
	// rule, from the agent before it on its task, where the agent has no record or its record was
	// written for another session (Postgres.BaselineAgentTold).
	BaselineAgentTold(ctx context.Context, tx pgx.Tx, issue string, agent ToldAgent, root string, at time.Time) error
	// RaiseTold raises the record of agent of issue's audience past each of items, from its From
	// (nil for none) to its To, as a final credit that reaches only a record that took its From,
	// writing the record when there is none; a step items do not name keeps what the record holds
	// (Postgres.RaiseTold).
	RaiseTold(ctx context.Context, tx pgx.Tx, issue string, audience DesignAudience, agent claim.Agent, items []NewsItem, at time.Time) error
	// SettleOpening settles the gate's opening on the record of agent of issue's audience as it
	// reaches the agent now: owed, for the task that carries its news to lead with, or told by the
	// opened role message; the record takes its next opening number either way
	// (Postgres.SettleOpening).
	SettleOpening(ctx context.Context, tx pgx.Tx, issue string, audience DesignAudience, agent claim.Agent, owed bool) error
	// CloseOpenings settles the gate's close on every told row of tree's issues: none owes an
	// opening, and each takes its next opening number (Postgres.CloseOpenings).
	CloseOpenings(ctx context.Context, tx pgx.Tx, tree string) error
	// FillTold writes each step of versions on the record of agent of issue's audience where the
	// record knows no version of that step, and leaves every step it knows as it stands
	// (Postgres.FillTold).
	FillTold(ctx context.Context, tx pgx.Tx, issue string, audience DesignAudience, agent claim.Agent, versions map[DesignStep]int, at time.Time) error
	// DesignNewsPending says whether a reconcile of tree's news (DesignNewsReconcile) is queued and
	// has not begun to run at now (Postgres.DesignNewsPending).
	DesignNewsPending(ctx context.Context, tx pgx.Tx, tree string, now time.Time) (bool, error)
	// DesignNewsWaiting says whether a reconcile of tree's news has not begun to run at now, and
	// holds each such row until tx ends, so no lane claims it before tx commits
	// (Postgres.DesignNewsWaiting).
	DesignNewsWaiting(ctx context.Context, tx pgx.Tx, tree string, now time.Time) (bool, error)
	// DesignChangesOf is the recorded change set of each of pairs that has one, by pair.
	DesignChangesOf(ctx context.Context, tx pgx.Tx, pairs []VersionPair) (map[VersionPair]DesignChanges, error)
	// PutDesignChanges records the change set of one pair; a pair already recorded read keeps
	// its row (Postgres.PutDesignChanges).
	PutDesignChanges(ctx context.Context, tx pgx.Tx, changes DesignChanges) error
	// DesignHistoryUnreadOf is the recorded unread review history of each of questions that has
	// one, by question, as the rows stand; a row counts only while no reconcile of the tree that
	// asks it is pending, which its caller weighs (DesignHistoryUnread).
	DesignHistoryUnreadOf(ctx context.Context, tx pgx.Tx, questions []DesignHistoryQuestion) (map[DesignHistoryQuestion]DesignHistoryUnread, error)
	// PutDesignHistoryUnread records that the review history could not answer one question,
	// replacing the reason and time an earlier reconcile recorded of it.
	PutDesignHistoryUnread(ctx context.Context, tx pgx.Tx, unread DesignHistoryUnread) error
	// ClearDesignHistoryUnread deletes what the record holds of question's unread review history,
	// once the history has answered it.
	ClearDesignHistoryUnread(ctx context.Context, tx pgx.Tx, question DesignHistoryQuestion) error
	// RootAsk is the mirror row of ask on issue, nil when it has none.
	RootAsk(ctx context.Context, tx pgx.Tx, issue, ask string) (*RootAsk, error)
	// PutRootAsk writes ask's mirror row, unless any of the stored row's fences (Seq, WaitingOnSeq,
	// ClosedSeq) or person's acts is newer than ask's: the caller merges an event into the row it
	// read, and a row it did not read is never rolled back.
	PutRootAsk(ctx context.Context, tx pgx.Tx, ask RootAsk) error
	// RootAsks is the mirror rows of each of issues, by issue and then ask, in one read.
	RootAsks(ctx context.Context, tx pgx.Tx, issues []string) (map[string][]RootAsk, error)
	// StartHandout records that the daemon gives issue's architect work now: HandoutSeq rises to
	// the highest Dispatch sequence the record holds of the issue (its last observation, the claim
	// its Dispatch mirror shows, its wait's start, every fence and person's act of its mirrored
	// asks, its gate's reviews), DeclaredSeq clears, and an issue with no catch-up cursor (recorded
	// before it existed) gets one at 0, so its next catch-up reads from this handout.
	StartHandout(ctx context.Context, tx pgx.Tx, issue string) error
	// TakeInThrough records work the daemon gives issue's architect about an event at seq (a
	// design-changes notice): HandoutSeq rises to seq, and DeclaredSeq clears only when it is at or
	// below seq, so a hand-back newer than that event, applied first, still stands.
	TakeInThrough(ctx context.Context, tx pgx.Tx, issue string, seq int64) error
	// Declare records a hand-back to a person at mark: DeclaredSeq becomes the greater of itself and
	// mark.Seq, and DeclaredAt the newest hand-back's time.
	Declare(ctx context.Context, tx pgx.Tx, issue string, mark EventMark) error
	// ClearDeclared clears DeclaredSeq: nothing the architect handed back is still with the person.
	ClearDeclared(ctx context.Context, tx pgx.Tx, issue string) error
	// CaughtUpSeq is the Dispatch sequence the boot catch-up last applied issue's event log
	// through, and whether the issue has a cursor at all: an issue recorded before the cursor
	// existed and given no work by this release since has none (its first catch-up replays
	// nothing); one recorded since, or handed work since (StartHandout), starts at 0.
	CaughtUpSeq(ctx context.Context, tx pgx.Tx, issue string) (int64, bool, error)
	// SetCaughtUp raises issue's catch-up cursor to seq; it is never lowered.
	SetCaughtUp(ctx context.Context, tx pgx.Tx, issue string, seq int64) error
	// RestartCaughtUp sets issue's catch-up cursor back to 0, so its next catch-up reads from its
	// last handout: a re-admission's new generation, whose old generation's events are not its own.
	RestartCaughtUp(ctx context.Context, tx pgx.Tx, issue string) error
	// CheckStatesSeqs is the cursor of the boot's catch-up of check states of each of issues, by
	// key, whether or not the store records the issue: the sequence of the issue's Dispatch event
	// log through which that catch-up has read its state events, the greater of the issue's row
	// (issues.check_states_seq) and its row of check_state_cursors, and 0 for an issue it has never
	// read.
	CheckStatesSeqs(ctx context.Context, tx pgx.Tx, issues []string) (map[string]int64, error)
	// SetCheckStatesSeq raises issue's cursor of the catch-up of check states to seq: on the
	// issue's row where the store records the issue, and on its row of check_state_cursors
	// otherwise. It is never lowered.
	SetCheckStatesSeq(ctx context.Context, tx pgx.Tx, issue string, seq int64) error
	// PutAssignments records rows, the answers drawn for issue, and reports how many rows it
	// wrote. Each is written once: an experiment issue already holds a row for keeps that row
	// whatever is passed for it now, so a later pass under another mode leaves a unit on the arm
	// it has been running under, and nothing ever updates a row. Writing nothing is no error, and
	// an issue the daemon holds no record of takes no row at all.
	PutAssignments(ctx context.Context, tx pgx.Tx, issue string, rows []Assignment) (int, error)
	// CarryAssignments settles the assignments of key, a child handed over as a tree of its own,
	// from the tree it left: every tree-unit assignment of from's root copied verbatim — its arm,
	// its mode and the instant it was drawn — and then each experiment of settled, the experiments
	// declared at the hand-over, written at no variant, no mode and no instant for the experiments
	// the copy left unwritten. Every row is marked carried, and every write is the write-once one,
	// so an experiment the old tree held a tree row for keeps the copy, one it held none for is
	// settled at no variant and is never drawn for later, and a row key already holds stands. It
	// reports how many rows it wrote.
	//
	// An issue-unit row of the old root is left where it is: it is that one issue's own answer,
	// shown to no other issue of the tree and read back under its own key alone, so the child
	// ran in no arm of that experiment before the hand-over and is settled at none by it.
	//
	// project is the normalized runtime token tree_lifecycles is keyed by, whose row for from is
	// the fact that the old tree was opened at all: a child out of a tree the daemon never opened
	// carries nothing, and its own first draw answers for it.
	CarryAssignments(ctx context.Context, tx pgx.Tx, project, key, from string, settled []DeclaredExperiment) (int, error)
	// MarkOwnerPlanSelected records a first-step owner-plan choice for a default draw.
	MarkOwnerPlanSelected(ctx context.Context, tx pgx.Tx, issue string, generation uint64) error
	// AssignmentsFor is the assignments of each of issues, by issue and then experiment, in one
	// read; an issue with no assignment has no entry, and an empty list reads nothing. It is the
	// read of the one or two keys a launch asks for.
	AssignmentsFor(ctx context.Context, tx pgx.Tx, issues []string) (map[string][]Assignment, error)
	// Assignments is every assignment the record holds for the issues of the Dispatch project,
	// by issue and then experiment, in one read: what the state's projection asks, which shows
	// every recorded issue of its own daemon's project its own.
	Assignments(ctx context.Context, tx pgx.Tx, project string) (map[string][]Assignment, error)
	Slots(ctx context.Context, tx pgx.Tx) ([]Slot, error)
	PutSlot(ctx context.Context, tx pgx.Tx, slot Slot) error
	ReleaseSlot(ctx context.Context, tx pgx.Tx, issue string) error
	// MarkSlotWait records whether issue's slot holder waits on another issue while it keeps the
	// slot (Slot.WaitsSince). Where waits is true it writes at on a row of slot_waits, and only
	// where no row stands, so the wait keeps the moment it began; where waits is false it deletes
	// the row. Its one caller is the admission pass (admit's markSlotWaits), which calls it for
	// each holder whose waits went from none to some or from some to none. A slot given back
	// takes its row with it.
	MarkSlotWait(ctx context.Context, tx pgx.Tx, issue string, waits bool, at time.Time) error
	// ReleaseSlotForWait takes issue's slot away because it waits on another issue and records
	// that it did, in one statement: the row is deleted and Issue.ReleasedForWaitAt set to at, so
	// no pass can ever read a row gone with no mark, which would say the issue never started, or
	// a mark beside a row, which would say it waits while it holds its place against the cap.
	ReleaseSlotForWait(ctx context.Context, tx pgx.Tx, issue string, at time.Time) error
	// ClearReleasedForWait sets Issue.ReleasedForWaitAt back to null: the issue holds a slot
	// again, or holds none for a reason that is not a wait.
	ClearReleasedForWait(ctx context.Context, tx pgx.Tx, issue string) error
	// ReleaseTreeSlots frees the slot of every issue of tree and clears Issue.ReleasedForWaitAt
	// from every issue of it, and answers the issues whose slot it freed, in slot order: the
	// re-admission of the tree's own root, which ends the generation those rows and marks were of
	// (admit's releaseTreeSlots).
	ReleaseTreeSlots(ctx context.Context, tx pgx.Tx, tree string) ([]string, error)
	// OweMembers sets Issue.MembersOwed on the root key: its re-admission, or the next change a
	// request started, has started a generation whose members are still to be brought back (admit's
	// readmit and continueChange).
	OweMembers(ctx context.Context, tx pgx.Tx, key string) error
	// ClearMembersOwed sets Issue.MembersOwed back to false on the root key: its members came back
	// with its promotion, or with the pass that found its tree running first.
	ClearMembersOwed(ctx context.Context, tx pgx.Tx, key string) error
	// RecordClaimLeft writes Issue.ClaimLeft of key, nil clearing it: a claim release's entry of why
	// it left the issue's claim, and its only writer. A key with no record writes nothing and is
	// no error, since the release runs for an issue the daemon may not record.
	RecordClaimLeft(ctx context.Context, tx pgx.Tx, key string, left *ClaimLeft) error
	// OpenTreeLifecycle binds an admission fact's root start rows to one durable tree epoch before
	// the fact commits. A reserved cleanup returns treelifecycle.ErrCleanupReserved without
	// admitting work.
	OpenTreeLifecycle(ctx context.Context, tx pgx.Tx, project, tree string, authority treelifecycle.Authority) (treelifecycle.Lifecycle, error)
	// TreeLifecycle is the tree's lifecycle under the project token, and whether it has one, read
	// without opening anything (treelifecycle.Read).
	TreeLifecycle(ctx context.Context, tx pgx.Tx, project, tree string) (treelifecycle.Lifecycle, bool, error)
	// TreeLifecycles is the lifecycle of each of trees, by tree, in one read, opening nothing: the
	// lifecycles a single look over many trees needs, rather than a read per tree under the fact
	// lock. A tree with no row has no entry, and no trees reads nothing. project is the claim
	// project token the tree_lifecycles table is keyed by, the value OpenTreeLifecycle takes, not
	// the Dispatch project key.
	TreeLifecycles(ctx context.Context, tx pgx.Tx, project string, trees []string) (map[string]treelifecycle.Lifecycle, error)
	// ControllerSession is the session that holds the current controller registration of the
	// Dispatch project key project (controller.Record.Session, which controller.Record.Registered
	// tests), read from the controllers table under the project token (claim.ProjectToken) `legion
	// controller start` mints under, and "" when no session holds one. A caller that wants whether
	// some session holds the registration reads this and compares against "".
	ControllerSession(ctx context.Context, tx pgx.Tx, project string) (string, error)
	// ControllerNoticePending says whether the outbox of the Dispatch project key project still
	// holds an unpublished controller notice of kind, so a wake is never queued behind an
	// identical one. Issue "" reads every issue of the project, which is what a wake about the
	// project alone asks; an issue, and with it a role and a claim, narrow the read to that one
	// claim's own rows, for a kind whose notice stands per claim (NoticePerClaim): a claim token
	// to the rows that name it (Notice.Claim), and a role with no token to that role's rows that
	// name no claim, its own claim's. A role and a token of "" narrow nothing further, so an issue
	// alone reads every row of that issue.
	ControllerNoticePending(ctx context.Context, tx pgx.Tx, project string, kind NoticeKind, issue string, role claim.Role, token claim.Token) (bool, error)
	// ControllerNoticesPending is that same read made of many issues at once: the issues among
	// issues whose own unpublished controller notice of kind the outbox of the Dispatch project
	// key project still holds, as a set keyed by issue. It is the one statement above with the
	// issue term taken as a list, in the caller's own transaction, so every issue's answer here is
	// the answer ControllerNoticePending gives it; role narrows each issue's rows to that role
	// exactly as it does there, and a role of "" narrows nothing. No issues at all reads nothing —
	// the query is not made — and a wake about the project alone, which names no issue, is the
	// single read's ask and not this one's.
	//
	// It is for the caller that must ask this of every root of one pass and may make no read per
	// root: the stalled-tree rule asks it of the trees it is about to tell (admit's
	// tellStalledTrees), on every pass (the pass rule on admit's Admission.Apply) and every boot.
	ControllerNoticesPending(ctx context.Context, tx pgx.Tx, project string, kind NoticeKind, issues []string, role claim.Role) (map[string]struct{}, error)

	// PersonHandoverPending says whether outbox still holds a dispatch_status row of issue whose
	// kind is PersonHandoverStatusRow: a finished row is deleted, so any such row
	// is one still to run or retrying. Admission and the workflow queue no second such row, and no
	// triage wake, for the issue while one is pending; the issue's other status rows, a hand-over
	// row among them, are not counted.
	PersonHandoverPending(ctx context.Context, tx pgx.Tx, issue string) (bool, error)
	// EnqueueGatedSteps writes the one gated_steps_publish row of publish's Dispatch project, due
	// at nextAt, with the project key as its issue. The boot publishes its configured list through
	// the outbox and keeps no record of what it last published, so the row the outbox holds is
	// replaced rather than left standing: a pending row can carry the list of the boot before this
	// one, and that is the list Dispatch would be shown. The table holds one such row per project
	// (20261106041346_gated_steps_publish), so a restart queues no second row, and a row that
	// already says this boot's list is left as it is.
	EnqueueGatedSteps(ctx context.Context, tx pgx.Tx, publish GatedStepsPublish, nextAt time.Time) error
	// EnqueueProjectController queues one publication per project, keyed by the bare project key.
	// If a runner holds the row, the row runs again after that attempt to read the current registration.
	EnqueueProjectController(ctx context.Context, tx pgx.Tx, project string, nextAt time.Time) error
	// EnqueueDesignGates writes the one design_gates_publish row of publish's issue, due at
	// nextAt, with the issue key as its issue. The row the outbox holds is replaced rather than
	// left standing: every change to a gate of that issue writes the whole set again, and a
	// pending row carries the set of the change before this one, which is the set Dispatch would
	// be shown. The table holds one such row per issue (20261110235320_design_gates_publish), so
	// a run of changes queues no second row, and a row that already says this set is left as it
	// is. A replacement of a row a lane holds, whose send carries the older set, marks that lease
	// queued again (queuedAgainMark): the lane keeps the row, and its finish frees the row to run
	// again with the newer set rather than delete it.
	EnqueueDesignGates(ctx context.Context, tx pgx.Tx, publish DesignGatesPublish, nextAt time.Time) error
	// RoleHolders is the session of each claim of issue that holds its role
	// (supervise.HoldsRole), by role, that the claim holds (claim_sessions holds every name of it
	// for that claim): the set a role-holder publication sends.
	RoleHolders(ctx context.Context, tx pgx.Tx, issue string) ([]RoleHolder, error)
	// RecentClaimIssues is the shown claims' issues that hold a role or changed since.
	RecentClaimIssues(ctx context.Context, tx pgx.Tx, dispatchProject string, since, now time.Time) ([]string, error)
	// StatePublished says whether the state events are on (Postgres.PublishState): the switch a
	// writer reads before it judges an event of its own, the admission pass before its block
	// (QueueAdmissionBlock).
	StatePublished() bool
	// JudgedWrites is how many rows tx has written so far to the tables an admission judgement
	// reads, and ok, false when Postgres keeps no such counts (Postgres.JudgedWrites): two counts
	// in one transaction, both ok and equal, say no such row was written between them.
	JudgedWrites(ctx context.Context, tx pgx.Tx) (count int64, ok bool, err error)
	// QueueAdmissionBlock writes block as project's admission block where it differs from the
	// one stored, and when that write changed it queues its state event (StateAdmission, carrying
	// the run the state events were turned on with); a block equal to the stored one writes and
	// queues nothing. It answers whether it queued the event. Its caller reads StatePublished
	// first: a call while the state events are off is refused.
	QueueAdmissionBlock(ctx context.Context, tx pgx.Tx, project string, block AdmissionBlock) (bool, error)
	RankState(ctx context.Context, tx pgx.Tx, project string) (RankState, error)
	PutRankState(ctx context.Context, tx pgx.Tx, project string, state RankState) error
	Enqueue(ctx context.Context, tx pgx.Tx, row OutboxRow) error
	// EnqueueID enqueues row as Enqueue does and returns its id, for a row that claims what it names
	// (ClaimKeptDecisions). A gateway_class row that Enqueue folds into the unfinished row of the
	// same issue and payload answers that row's id.
	EnqueueID(ctx context.Context, tx pgx.Tx, row OutboxRow) (int64, error)
	// EnqueueStart writes a phase worker's start as a row of its own, taking out the issue's
	// oldest pending start of a phase worker — the supervise start that names a phase and
	// carries its task — that waits for what row waits for, the issue's admission slot
	// (SuperviseRequest.NeedsSlot) or nothing, and that no live lease holds, so however many
	// starts are written before the worker runs the issue holds one per wait, the later one, in
	// the place in the waiting line the first one took: the row written carries the earlier
	// row's creation time, its attempts, when it is next due and the error it last recorded, and
	// its own values where the issue owed no such row. A start that waits for a slot takes out
	// no start that waits for none, nor the other way round: the place in the line is the
	// waiting row's own, and a start claimable at once may not pass what its lane has queued
	// behind that row. It is never the earlier row rewritten — one outbox row is one task, which
	// is what a claim's record of the rows it has taken a task from rests on. A row a lane holds
	// now is not touched, including one it takes while the call waits on its row lock, and the
	// caller's row is written beside it. A lapsed lease holds nothing and is taken out like any
	// other. A row taken out of another claim, of any generation, whose claim the project release
	// stopped leaves that claim its start in its place (ReleaseStoppedStart), at the generation a
	// start of its role serves now (Issue.GenerationOf).
	EnqueueStart(ctx context.Context, tx pgx.Tx, row OutboxRow) error
	// OwedStarts is every pending worker start of the Dispatch project key project that waits for
	// its issue's admission slot and that no live lease holds, a row whose lease has lapsed among
	// them, oldest first by creation time and then id — the waiting line's own ordering key for
	// the issues whose work came back (Waiting). An issue holding two of them appears twice,
	// oldest first.
	OwedStarts(ctx context.Context, tx pgx.Tx, project string) ([]OwedStart, error)
	// DueRows is every row of project a lane may run at now — due, under no live lease, in order
	// behind none of its issue's older rows, and, for a lifecycle row, with no other lifecycle row
	// of its issue under a live lease — oldest first, with no lease taken. Issue "" is every issue
	// of project, kinds nil every kind.
	DueRows(ctx context.Context, tx pgx.Tx, project, issue string, kinds []OutboxKind, now time.Time) ([]OutboxRow, error)
	// ClaimRow leases row id for leaseFor from now if a lane may still run it at now, in one
	// conditional update: false is another holder's lease, a lifecycle row of its issue since
	// leased, or a row no longer due, in order, or in the outbox. leaseFor must be positive.
	ClaimRow(ctx context.Context, tx pgx.Tx, id int64, now time.Time, leaseFor time.Duration) (OutboxRow, bool, error)
	// RenewOutboxLease moves the lease on row id to until while leaseToken holds it; renewed false
	// is a lease no longer the caller's, and gone is a row finished rather than leased by another.
	RenewOutboxLease(ctx context.Context, tx pgx.Tx, id int64, leaseToken string, until time.Time) (renewed, gone bool, err error)
	// NextDue is the earliest next_at after now among issue's rows of kinds no live lease holds;
	// false is none. Kinds nil is every kind.
	NextDue(ctx context.Context, tx pgx.Tx, issue string, kinds []OutboxKind, now time.Time) (time.Time, bool, error)
	// BranchQueued says whether the outbox still holds an issue_branch row of issue, whatever its
	// lease or its next_at: the branch the row creates may not exist on GitHub yet. It is
	// OutboxQueued of that kind.
	BranchQueued(ctx context.Context, tx pgx.Tx, issue string) (bool, error)
	// TaskBranchQueued says whether the outbox still holds a task_branch row of task of issue at
	// generation that serves the join of attempt, whatever its lease or its next_at: that join has
	// not ended.
	TaskBranchQueued(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string, attempt int) (bool, error)
	// TaskAttestationReadQueued fences a computed read to one step entry as well as its join.
	TaskAttestationReadQueued(ctx context.Context, tx pgx.Tx, issue string, read TaskBranch) (bool, error)
	// ForwardMergeReadQueued says whether the outbox still holds the forward_merge_read row of issue
	// whose observation is id, whatever its lease or its next_at: that read has not finished.
	ForwardMergeReadQueued(ctx context.Context, tx pgx.Tx, issue, id string) (bool, error)
	// StepStopQueued says whether the outbox still holds a supervise row of issue whose op is
	// step_stop, queued before the row before, whatever its lease or its next_at: the process of a
	// stopped task's step may still run.
	StepStopQueued(ctx context.Context, tx pgx.Tx, issue string, before int64) (bool, error)
	// OutboxQueued says whether the outbox still holds a row of kind for issue, whatever its lease
	// or its next_at, the row a lane runs now among them.
	OutboxQueued(ctx context.Context, tx pgx.Tx, issue string, kind OutboxKind) (bool, error)
	// OlderRoleMessageQueued says whether the outbox still holds a role_message row of issue for
	// role, other than a conflict notice, older than row id, whatever its lease or its next_at.
	OlderRoleMessageQueued(ctx context.Context, tx pgx.Tx, issue, role string, id int64) (bool, error)
	// OldestRoleMessage is the oldest role_message row of issue for role, other than a conflict
	// notice and row except, the outbox still holds, and whether it holds one.
	OldestRoleMessage(ctx context.Context, tx pgx.Tx, issue, role string, except int64) (OutboxRow, bool, error)
	// OutboxWaiting is the row of kind for issue that no live lease holds, and whether it found
	// one: a row still to run, which reads the record when it runs. A kind of which one row waits
	// for an issue at a time, as close_read and close_wait_publish do, is queued only where this
	// finds none. A row a lane runs now is not waiting, so a fact its run applies can queue the
	// next. The earliest waiting row is the one answered, and it is held until tx ends, so no lane
	// claims it before the change that relies on it commits.
	OutboxWaiting(ctx context.Context, tx pgx.Tx, issue string, kind OutboxKind) (OutboxRow, bool, error)
	// StackedCarryReadWaiting says whether a stacked_carry_read row of issue that no live lease holds
	// asks read itself: the same wait, merge and commits. The row found is held until tx ends, as
	// OutboxWaiting holds its own.
	StackedCarryReadWaiting(ctx context.Context, tx pgx.Tx, issue string, read StackedCarryRead) (bool, error)
	// UnfinishedLanes is each (issue, lane) with a row of project still in the outbox, by issue
	// then lane.
	UnfinishedLanes(ctx context.Context, tx pgx.Tx, project string) ([]LaneKey, error)
	// HeldRows is every due, unleased lifecycle row of project held at now behind a lifecycle row
	// of its issue under a live lease — the oldest such; for a start fenced by its issue_branch
	// row, that row while it runs — by next_at then id. A start behind a branch row no one is
	// running is not listed. Issue "" is every issue of project.
	HeldRows(ctx context.Context, tx pgx.Tx, project, issue string, now time.Time) ([]HeldRow, error)
	// StartsWaitingForPodSince is, for each issue of project, the starts whose row waits because the
	// issue's pod was built without the slot its claim runs in or the role of its step
	// (pods.StartWaitsForPodSQL), one for each role and claim and in the order of its oldest row,
	// each with the claim it acts on (SuperviseRequest.ClaimOf: the claim its row names, else the
	// role's own), the slot that claim runs in (claim.Token.Slot), and when its wait began: the
	// oldest awaits_pod_since of its rows that wait, the moment by the daemon's clock that the first
	// try of the wait ended (RetryOutbox). It is the daemon's one read of the starts that wait: the
	// served state names each by its claim, and the walk and a launch ask the pod for its slot. A
	// role, an issue or a named claim no token spells fails the read, a fault of the record.
	StartsWaitingForPodSince(ctx context.Context, tx pgx.Tx, project string) (map[string][]WaitingStart, error)
	// OpenIntakeGiveUps is what the state shows of project's open give-ups: each consumer's count
	// and newest stream sequence, and the newest records, at most newest, without their headers
	// and payload (intake_failures.go).
	OpenIntakeGiveUps(ctx context.Context, tx pgx.Tx, project string, newest int) (IntakeGiveUps, error)
	// GiveUpGoneKeptReview gives up, in the recording's transaction, a kept review GitHub reports
	// gone, whole, as given up gone, counted as every give-up is (intake_failures.go); the daemon's
	// records wake the controller notice's lane once it commits.
	GiveUpGoneKeptReview(ctx context.Context, tx pgx.Tx, id int64, lastError string, now time.Time) (IntakeFailure, bool, error)
	// FinishOutbox ends the run of row id that leaseToken holds: it deletes the row, or frees it to
	// run again at once where an enqueue queued it again during the run (Postgres's finishLease). A
	// stale lease's finish is a no-op, so a worker whose lease expired never removes or frees the
	// row its replacement now holds.
	FinishOutbox(ctx context.Context, tx pgx.Tx, id int64, leaseToken string) error
	// FinishLeasedOutbox is FinishOutbox for a transaction that writes another effect with the
	// finish: a stale lease is ErrOutboxLeaseLost, so the caller rolls that effect back rather than
	// committing it beside the replacement worker's own.
	FinishLeasedOutbox(ctx context.Context, tx pgx.Tx, id int64, leaseToken string) error
	// KeepFirstPublish keeps first as the first publish of row id, under the lease leaseToken
	// holds, where the row keeps none yet, and answers the first publish the row keeps: first, or
	// the one an earlier attempt kept. A lease that no longer holds the row is ErrOutboxLeaseLost,
	// so nothing is published for a row another run holds or that is gone.
	KeepFirstPublish(ctx context.Context, tx pgx.Tx, id int64, leaseToken string, first FirstPublish) (FirstPublish, error)
	// StateRowsAfter is every state row still in the outbox that committed in head's transaction
	// (OutboxRow.StateTx) with a higher sequence, in sequence order: the rows the state lane
	// publishes after head, in head's message or, past the message bound, in the next ones
	// (internal/daemon's stateEvents).
	StateRowsAfter(ctx context.Context, tx pgx.Tx, head OutboxRow) ([]OutboxRow, error)
	// FinishStateRows finishes head under its lease, and with it the rows of head's transaction
	// with sequences above head's and at most through; a lease no longer head's is
	// ErrOutboxLeaseLost and the caller's transaction finishes none of them. The project's
	// published sequence (PublishedStateSeq) rises to the highest it finishes.
	FinishStateRows(ctx context.Context, tx pgx.Tx, head OutboxRow, through int64) error
	// PublishedStateSeq is the highest state-lane sequence the outbox has published for project:
	// the highest of a message the listener took and FinishStateRows finished, 0 where none was. A
	// state row the listener refused, and one not yet published, never raise it.
	PublishedStateSeq(ctx context.Context, tx pgx.Tx, project string) (int64, error)
	// RefreshQueuedTick gives each tick of project's worker lane that no run has ever claimed seq
	// and at, and answers whether it gave one, by the statement's own count: the daemon queues a
	// tick only where no such tick waits, so a claim or a finish racing it never drops a due tick,
	// and a tick a run has claimed keeps its bytes for every attempt.
	RefreshQueuedTick(ctx context.Context, tx pgx.Tx, project string, seq int64, at time.Time) (bool, error)
	// NameUndeliveredHookPrompt names paragraph (HookPrompt.Undelivered) in the message on issue
	// that names role's undelivered hook prompts, inside tx, and answers when that message posts
	// and whether this call opened it. It takes tx's lock on that role's window of issue first,
	// held until tx ends, so two prompts that end together never both open one. The window it
	// joins is the oldest Dispatch message row of issue whose payload names role's undelivered
	// prompts (MessagePost.HookPrompts) and that no run has had: never attempted, made after
	// now less window, due after now, and under no live lease. A row a post already tried is no
	// open window, though it is held for its retry, since that retry may find the post made and
	// add nothing it carries. Joining appends paragraph to the row's data and renders its body
	// again (UndeliveredHookPrompts.Message), leaving when it is due as it is. With no window to
	// join it opens one: a new row made at now and due window after now.
	NameUndeliveredHookPrompt(ctx context.Context, tx pgx.Tx, issue string, role claim.Role, paragraph string, now time.Time, window time.Duration) (posts time.Time, opened bool, err error)
	RetryOutbox(ctx context.Context, tx pgx.Tx, id int64, leaseToken string, nextAt time.Time, lastErr string, awaitsPodAt *time.Time) error
	// HoldOutbox returns row id to the outbox unrun while leaseToken holds it, a lease an enqueue
	// marked queued again included: due again at nextAt with lastErr as its last error and its
	// lease cleared, and its attempts as they were, since nothing of the row was tried. A stale
	// lease's hold is a no-op.
	HoldOutbox(ctx context.Context, tx pgx.Tx, id int64, leaseToken string, nextAt time.Time, lastErr string) error
	RecordLiveStartFailure(ctx context.Context, tx pgx.Tx, token claim.Token, identity supervise.StartObligation, launchGeneration uint64, lastErr string) (bool, error)
	RecordRefusedStart(ctx context.Context, tx pgx.Tx, project, issue string, generation uint64, owedEffect int64, why string) (bool, error)
	StartFailure(ctx context.Context, tx pgx.Tx, project, issue string, generation, owedEffect int64) (string, bool, error)
	ClearStartFailure(ctx context.Context, tx pgx.Tx, project, issue string, generation, owedEffect int64) error
	PendingStatusWrites(ctx context.Context, tx pgx.Tx, project string) ([]OutboxRow, error)
	// StatePublication is project's counter row (state_publication): the sequence of the newest
	// state row project's daemon committed, 0 while the project has none, and the store id the
	// row was made with, empty while there is none.
	StatePublication(ctx context.Context, tx pgx.Tx, project string) (StatePublication, error)
	Handover(ctx context.Context, tx pgx.Tx, issue string) (*Handover, error)
	PutHandover(ctx context.Context, tx pgx.Tx, handover Handover) error
	CancelTreeHandovers(ctx context.Context, tx pgx.Tx, tree string, generation uint64) error
	DeleteHandover(ctx context.Context, tx pgx.Tx, issue string) error
	// DeleteHandoverAt deletes issue's fence only while it is the one tree and linger generation
	// name: a newer linger's fence on the same issue belongs to its own outbox row.
	DeleteHandoverAt(ctx context.Context, tx pgx.Tx, issue, tree string, generation uint64) error
	// PutStatusWriteAttempt keeps the attempt of the identity of a next change's status write,
	// made at the row's first attempt and moved to the attempt's read sequence at a later one,
	// only while leaseToken holds the row, and answers false, writing nothing, where it does not
	// (status_write_ids.go).
	PutStatusWriteAttempt(ctx context.Context, tx pgx.Tx, id StatusWriteID, leaseToken string) (bool, error)
	// StatusWriteOfRow is the identity outbox row row kept, nil for none.
	StatusWriteOfRow(ctx context.Context, tx pgx.Tx, row int64) (*StatusWriteID, error)
	// StatusWriteByID is the identity whose UUID writeID names, nil for none.
	StatusWriteByID(ctx context.Context, tx pgx.Tx, writeID string) (*StatusWriteID, error)
	// MatchStatusWrite records seq, the sequence of the write's event the consumer met, on the
	// identity writeID names where it has none.
	MatchStatusWrite(ctx context.Context, tx pgx.Tx, writeID string, seq int64) error
	// BumpStatusWriteKey adds one to the key round of outbox row row's identity while leaseToken
	// holds the row, and answers whether it did.
	BumpStatusWriteKey(ctx context.Context, tx pgx.Tx, row int64, leaseToken string) (bool, error)
	// OpenStatusWrites is whether issue has an identity the consumer has not matched whose read
	// sequence is at or above seq, the record's.
	OpenStatusWrites(ctx context.Context, tx pgx.Tx, issue string, seq int64) (bool, error)
	// SweepStatusWrites deletes each identity of project's issues whose outbox row is gone and
	// whose read sequence is below its issue's record's, and answers how many it deleted.
	SweepStatusWrites(ctx context.Context, tx pgx.Tx, project string) (int64, error)
	ReleaseRetry(ctx context.Context, tx pgx.Tx, issue string) (*ReleaseRetry, error)
	PutReleaseRetry(ctx context.Context, tx pgx.Tx, retry ReleaseRetry) error
	DeleteReleaseRetry(ctx context.Context, tx pgx.Tx, issue string) error
	// HandedOverRoot is issue's record as a root a hand-over created, nil for none;
	// PutHandedOverRoot records it.
	HandedOverRoot(ctx context.Context, tx pgx.Tx, issue string) (*HandedOverRoot, error)
	PutHandedOverRoot(ctx context.Context, tx pgx.Tx, root HandedOverRoot) error
	// WaitingNotices is every notice row of project's issues not yet due at now, oldest first.
	WaitingNotices(ctx context.Context, tx pgx.Tx, project string, now time.Time) ([]OutboxRow, error)
	// ExpediteOutbox makes row due at now if it was due later, returning whether it moved the row.
	// It takes the row, not its id, so a caller that wakes the row's lane has its issue and kind.
	ExpediteOutbox(ctx context.Context, tx pgx.Tx, row OutboxRow, now time.Time) (bool, error)
	// DropCatchUps deletes every catch-up notice row of issue the outbox still holds, a re-held copy
	// and a row the runner has leased included, but for two a drop would lose a person's decision
	// from. The first is a row whose publish told the decisions it named (KeptToldSource) and whose
	// forget has not committed yet: that row still owes them that forget, which its next run makes,
	// and dropping it would release them for the fresh catch-up to tell a second time. The second is
	// a row that carries kept decisions while any row of its telling (itself, the row it copies, or
	// a copy of either) holds a claim (a non-empty lease_token), whatever lease_until says: its lane
	// runs the row it claimed to its settle even past its lease, and the drop would release what it
	// named for the fresh catch-up, written in the same transaction, to name again — telling the
	// architect that already has the publish in its hands a person's decision twice. Such a row is
	// left for its own ending to settle what it claims (and a row a dead run left claimed waits for
	// the sweep to claim and settle it after its lease lapses): its publish forgets exactly what it
	// named (ForgetKeptDecisions), but for a kept approval that the told standing alone withheld from
	// a text published under its key before the telling (KeptApprovalWithheldSource), which it leaves
	// KEPT (workflow.KeptApprovalWithheld), a newer catch-up that supersedes it hands those rows over
	// (workflow.Engine.HandOverKept), and every other ending leaves them to the row's deletion, for the
	// architect's next ready to name. A claim of one of the issue's catch-ups and this drop are
	// serialized by an advisory lock keyed by the issue, which ClaimRow takes too: a claim either
	// commits before the drop reads the tokens, and is seen, or it waits for the drop and claims
	// nothing when the drop deleted its row (TestDroppingCatchUpsLeavesTheRowALaneIsLeasing,
	// TestDroppingCatchUpsWaitsForTheClaimOfACopyAReholdQueued). The drop locks no outbox row before
	// its delete, since a lane finishing a catch-up waits on the decisions its caller holds
	// (TestDroppingCatchUpsWaitsOnNoRowAFinishIsDeleting). A leased row with no decisions is
	// dropped as before: the runner executes it from memory, and the notice executor publishes it
	// only while OutboxLeased still finds it, so a dropped row is delivered only when the drop lands
	// during its publish, a duplicate the fresh catch-up follows. A dropped catch-up's decisions are
	// released with its row and named again by the fresh catch-up, written in the same transaction as
	// the drop: only a published catch-up forgets them. It answers the ids of the rows it dropped,
	// so that a caller whose wake pacing holds one of them gives up that row's place in its queue
	// (the daemon's projectRecords.DropCatchUps).
	DropCatchUps(ctx context.Context, tx pgx.Tx, issue string) ([]int64, error)
	// DropStatusWrites deletes every Dispatch status write of issue the outbox still holds, a row
	// the runner has leased included; one mid-attempt can still reach Dispatch, and its finish then
	// finds nothing to delete.
	DropStatusWrites(ctx context.Context, tx pgx.Tx, issue string) error
	// DropSetBacksOver deletes every set-back of issue (ReassertStatusRow) that undoes status, a
	// row the runner has leased included: a sign-off that is taken drops, in its own transaction,
	// the set-back of retro its route queued before its write, and any other set-back of a retro,
	// which the acceptance now stands for. A runner mid-attempt reads the record under the issue's
	// lock and finds the acceptance recorded, so it writes nothing back (the outbox's
	// overAcceptance).
	DropSetBacksOver(ctx context.Context, tx pgx.Tx, issue, status string) error
	// DropOutboxRow deletes row by id, kind and issue, returning whether it removed the row.
	// It takes the row so a caller can wake its lane after deletion. The executor restrictions
	// of DropOutboxRows apply here too.
	DropOutboxRow(ctx context.Context, tx pgx.Tx, row OutboxRow) (bool, error)
	// DropOutboxRows deletes each outbox row of rows by id, a row a runner has leased included. Pass
	// only rows whose executor reads its lease (OutboxLeased) before it acts, a notice or a status
	// row: such a runner mid-attempt finishes the row with nothing done, and its finish then finds
	// nothing to delete. Every other executor runs its payload and fences only at its finish, so a
	// row of another kind deleted under its lease would still act.
	DropOutboxRows(ctx context.Context, tx pgx.Tx, rows []int64) error
	// DropUnfencedCheckWakes deletes only the wakes of the named check that carry no wakeAt.
	// Unnamed legacy wakes can belong only to the newest check at generation zero.
	DropUnfencedCheckWakes(ctx context.Context, tx pgx.Tx, check ProductionCheck) error
	// OutboxLeased reports whether row id is still in the outbox under leaseToken: false once
	// another transaction deleted it while the runner held it (DropCatchUps, DropOutboxRows).
	OutboxLeased(ctx context.Context, tx pgx.Tx, id int64, leaseToken string) (bool, error)
	// TreeIssues is every issue of tree, the root included, by key.
	TreeIssues(ctx context.Context, tx pgx.Tx, tree string) ([]Issue, error)
	// EarlierNotices is every unfinished notice row of tree's issues written before row id, oldest
	// first: the rows the fence reads, from which the daemon keeps those that go to the same
	// architect as the later one (its earlierNoticeFor), since a child's own architect and the
	// root's each take notices of the one tree.
	// Each row comes whole, its next_at among it, so the holder can wait for the moment the row it
	// waits behind is due rather than climb a backoff to it (the daemon's deliverNotice, whose
	// fence waits with wait.Until for a catch-up the wake pacing holds).
	EarlierNotices(ctx context.Context, tx pgx.Tx, tree string, id int64) ([]OutboxRow, error)
	// TreeCloses is every tree-close row (SuperviseRequest's "tree_close") queued for tree on an
	// issue that still stands in tree, oldest first.
	TreeCloses(ctx context.Context, tx pgx.Tx, tree string) ([]OutboxRow, error)
	// RoleRun reads one claim's run of issue as its record stands (RunKey): the claim with token,
	// and the queued supervise rows of that claim of role.
	RoleRun(ctx context.Context, tx pgx.Tx, token claim.Token, issue Issue, role claim.Role) (RoleRun, error)
	// RoleRuns is RoleRun for a bounded batch, keyed by token. Each batch reads its queued starts
	// and claims from the caller's transaction snapshot rather than one query pair per role.
	RoleRuns(ctx context.Context, tx pgx.Tx, keys []RoleRunKey) (map[claim.Token]RoleRun, error)
	// RoleClaims is the claims of tokens alone, keyed by token: RoleRuns' second statement
	// without its first, for a caller that judges a run by its claim and reads no queued start
	// beside it. A token the store holds no claim for is absent, the nil claim RoleRuns reports.
	RoleClaims(ctx context.Context, tx pgx.Tx, tokens []claim.Token) (map[claim.Token]*RoleClaim, error)
	// QueuedLookStarts is every start row of a production check look (SuperviseRequest.CheckLook
	// above 0) queued on issue for role, oldest first, whatever generation it carries: a look's
	// start is fenced on its check, its look and the look's id rather than on the generation (the
	// outbox's checkLookHolds), so a row queued before the issue's last run carries the generation
	// before it. The boot reads it (workflow's RepairOpenChecks).
	QueuedLookStarts(ctx context.Context, tx pgx.Tx, issue string, role claim.Role) ([]SuperviseRequest, error)
	// PendingTestingWaitBounds is the wait of each testing_wait_bound row of issue whose bound the
	// daemon has not applied (no processed event of the outbox names TestingWaitBoundEventID of the
	// row), oldest first: the workflow core's pending bounds (workflow.State.WaitBounds).
	PendingTestingWaitBounds(ctx context.Context, tx pgx.Tx, issue string) ([]TestingWait, error)
}
