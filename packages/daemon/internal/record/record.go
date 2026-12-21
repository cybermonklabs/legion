// Package record owns the durable Postgres-backed facts of Legion's issue workflow.
package record

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/pods"
)

// Issue is one durable workflow record. Status is the issue's lifecycle status as the daemon holds
// it: set when the daemon queues a status write, and set again from each Dispatch event or boot
// listing that changes the status Dispatch shows, the daemon's own echoes included, except a
// session's write the daemon sets back (sessionStatusWrite), which leaves it. While a chain of
// writes is queued, it can briefly hold an earlier write's echo.
type Issue struct {
	Key     string
	Tree    string
	Project string
	Title   string
	Parent  *string
	// Phase and Hold are where the issue stands as the record keeps it for Dispatch's status and
	// Dispatch's API (issues.phase, held_from and hold_reason): the copy of what the workflow's one
	// function computes from the issue's plan rows and its own states (workflow's derivedStanding),
	// which only the workflow's one writer writes (putStanding, through Store.PutStanding), in the
	// transaction of each change to what the function reads. PutStanding never writes them from these
	// fields, and the workflow's reader of where a task stands never reads them (workflow's
	// TaskScope.standing): every other reader reads the copy as it was last written.
	Phase           phase.Phase
	Generation      uint64
	Status          string
	Rank            string
	LingerUntil     *time.Time
	Hold            *Hold
	LastDispatchSeq int64
	// RunPermit is the persisted permission of this run, read through Continues.
	// Only GrantRunPermit, the first slot grant and a project's one cutover
	// (CutOverRunPermits) create it. PutIssue ignores the copy's permit and ends the
	// stored one on a new generation or workflow exit.
	RunPermit *RunPermit
	// OwnState is the state of its own the issue was last moved into that no task row and no
	// Dispatch fact holds (issues.issue_state): admitted, at a generation whose tasks have not
	// started or that has no plan rows; verifying, while its merged work's close waits over its
	// done tasks; done, where it left the workflow or was parked at a generation with no task run;
	// and none (IssueStateNone) otherwise. Only the writers of those moves write it (workflow's
	// moveTask, and the writes of a new generation and a leave), and PutStanding writes it as given; it
	// is never taken from Phase.
	OwnState IssueState
	// HandedOver is whether the issue carried LegionLabel when Dispatch last showed it: what hands
	// a root, or an orphan admitted as one, to Legion. A child running under its tree needs none.
	HandedOver bool
	// TakenBack is whether the issue's run has stood in a phase of its own — one that carries a run
	// (CarriesRun's rule: neither phase.Admitted nor phase.Done) — as part of the tree it now roots or
	// belongs to. It is a fact about the run, not about the issue's history. Promotion reads it
	// because the spec exempts a tree Legion takes back after it finished and lingered: both that the
	// issue ran and that the tree coming back is its own, since re-admission leaves such a root at
	// phase.Admitted carrying no run, the same shape as a waiting root that only left the line and
	// returned, or a child handed over from a finished tree as a root of its own, both of which are
	// checked (blockers.Exempt).
	//
	// The workflow's transition writes the mark as the issue moves into such a phase
	// (workflow.Engine.transition), the only way an issue first leaves phase.Admitted for one. It
	// lasts through that phase's end and its root's leave into a linger, and re-admission keeps it
	// when the root's own tree comes back, the work that earned it. Every other path that opens a run
	// starts the run clean: a child's re-entry into its tree records its new generation without it
	// (workflow.Engine.enterChild), and re-admission clears it when another tree's work reaches a root
	// of its own without its run (admit.Admission.readmit), what that child ran being its old tree's.
	// An orphan that carries its run keeps the mark with it, the run being its new tree's from then
	// on. So no issue is exempt from the blocker check unless the run it is exempt for is the run it
	// arrived with. Nothing else writes it.
	TakenBack bool
	// DispatchStatus is the status Dispatch showed at the newest event or boot listing applied to the
	// record (LastDispatchSeq's), whatever the daemon has queued since: every event carries the whole
	// issue, so only an event whose status differs from it writes a status.
	DispatchStatus string
	// Priority is the issue's own Dispatch priority (P0 to P3, or none) as the newest Dispatch
	// observation applied to the record showed it: a live event, the boot listing or a detail
	// read, each of which carries it, written wherever the record takes that observation's rank.
	// It never takes a priority from the delivery rank decision or from the tree root.
	Priority Priority
	// Resolved is the priority Dispatch resolves the issue to, with the issue it comes from, as the
	// same observation showed it (record's Resolved), taken wherever Priority is taken: admission
	// reads it (AdmissionPriority), the issue's own priority keeps its meaning.
	Resolved Resolved
	// Repo is the GitHub repository (owner/name) the issue targets, and DefaultBranch that
	// repository's default branch: Dispatch's resolved repository and GitHub's default branch when
	// the daemon first recorded the issue (a root's admission, a child's recording under its tree, an
	// orphan's admission), and Dispatch's own correction of it from then on
	// (Store.CorrectIssueRepository, the one writer that moves an issue onto another repository).
	// No ordinary record of the issue moves them: a carried child, a re-admission, a hand-over and
	// an observation prepared before a correction all keep what the record holds (Store.PutStanding
	// names none of the three in its update). This release has one more writer, beside that one:
	// its rename pass writes a configured rename's new name, in GitHub's spelling, over its old one
	// on Repo and GitHubRepo once GitHub shows the transfer, while no pod of the issue is live,
	// under tmux while no workspace directory of it is under the old name (RenameIssueRepository),
	// and dispatch://INFRA-3532's own change removes that pass. It is no correction: a pair's two
	// names are one repository (ghrepo.Renames.Same), so the issue stays where it is, and its
	// statement matches the old name it replaces, never a copy read earlier, so it writes no stale
	// repository back. Every repository-dependent action reads them. Repo is spelled as the issue's
	// workspace and shared clone are, which can be a clone's spelling that differs from GitHub's in
	// case.
	Repo          string
	DefaultBranch string
	// GitHubRepo is GitHub's own spelling of Repo, taken with it and changed only with it: by a
	// correction of the pair, or by this release's rename pass (RenameIssueRepository). It is what
	// Envoy's event subjects carry, which NATS matches case-sensitively, so GitHub intake hears the
	// issue's repository by it, read from the record at boot. Under a configured repository rename
	// (`repository_renames`) whose two names are Repo and the name GitHub holds the repository
	// under, it is the pair's spelling of Repo's own side instead, which GitHub publishes nothing
	// under after the transfer: the record's two repository columns must name one repository, and
	// a record keeps the name it was recorded under until the rename pass writes the pair's new
	// name, in GitHub's spelling, on both. Intake still hears the issue, because the daemon
	// subscribes to both names of a pair (heardRepositories), and every GitHub call the daemon
	// makes for the record addresses the repository GitHub serves it under now
	// (ghrepo.Renames.Serving) rather than this field.
	GitHubRepo string
	// RepoCorrection is the newest correction of the issue's repository, nil for a record no
	// correction has reached, which is every record written before the correction existed. Only
	// Store.CorrectIssueRepository writes it: what a worker's next task names beside the new
	// repository, and what says that work saved before that moment is of another repository.
	RepoCorrection *RepositoryCorrection
	// RepoChange is a repository Dispatch has named that the daemon has not applied to the record
	// yet, and why it has not, nil when nothing waits. Store.NoteIssueRepositoryChange writes it,
	// and the correction that applies the change clears it (Store.CorrectIssueRepository), so what
	// is here is always a change still to be made.
	RepoChange *RepositoryChange
	// Ancestry is the keys of a root's Dispatch parent chain, from its parent upward to the top,
	// stopping only at a repeated key or back at the root, as the newest Dispatch observation
	// applied to the record was prepared with (intake's DispatchIssue.Ancestry), or as the
	// preparation of an event of an issue on that chain read it again (intake's
	// DispatchIssue.Reread): kept for a labelled todo root under a parent unrecorded or recorded as
	// a root, such as a child of a live tree that tree's architect has not released. Such a root
	// is held under that unreleased child (the ancestry hold) and waits for no slot while any live
	// root is on its chain (Waiting), exactly while that root's release would reach it; it is not
	// the hold on Dispatch blocked-by links (blockers.WaitsOn). Empty for every other record, for a
	// root that ran as a tree of its own (workflow's RanAsRoot), which no release adopts, and
	// cleared when adoption takes the record into a tree.
	Ancestry []string
	// HandedOverFrom is the key of the tree the issue left when it became a root of its own, while
	// the tree of its own has still to be opened: re-admission (admit.Admission.readmit) writes it
	// whenever it moves a member of another tree into a tree of its own, a child its finished tree
	// handed over (carrying its run or not) or an orphan a person admitted, and the promotion that
	// opens that tree clears it (admit's promoteHolds), because the run the record carries is this
	// tree's own from then on and the waiting line reads the mark as a tree still to be opened
	// (QueuedRoot, ran). Such a root stays its own tree whether or not the mark is still set
	// (workflow's RanAsRoot, which reads the opened lifecycle too): no admission sweep or release
	// of children adopts it, into the tree it left or any other, and no ancestry hold holds it.
	// Empty for every other record.
	HandedOverFrom string
	// ToldParent is the Dispatch parent the issue was last told it stays its own tree under: a root
	// that ran as a tree of its own, which no release of children and no admission sweep adopts
	// (workflow's RanAsRoot), that a person has made a child of a live tree. The telling is one
	// message on the issue and one notice to that tree's architect, sent once per parent value
	// (workflow's tellReparented), so every later event under the same parent repeats nothing while
	// a move under another live tree is told anew. Empty for every other record and for one never
	// told.
	ToldParent string
	// Awaiting is what a root in phase awaiting_person waits on, nil in every other phase: the two
	// change together, as Hold and held do.
	Awaiting *Awaiting
	// HandoutSeq is the highest Dispatch sequence of the issue the record held when the daemon last
	// gave the root's architect work (Store.StartHandout, Store.TakeInThrough), 0 for never. It is
	// never lowered, and only those two write it: PutStanding keeps the stored value.
	HandoutSeq int64
	// DeclaredSeq is the newest Dispatch sequence of a hand-back the architect made to a person
	// since its last handout (Store.Declare), 0 when it made none or when nothing it handed back is
	// still with the person (Store.ClearDeclared), and DeclaredAt Dispatch's time of that hand-back
	// (zero when its event gave none). Only Declare, ClearDeclared, StartHandout and TakeInThrough
	// write them: PutStanding keeps the stored values.
	DeclaredSeq int64
	DeclaredAt  time.Time
	// ReleasedForWaitAt is when the daemon took the issue's admission slot away because the issue
	// waits on another issue — a Dispatch blocker of it that is not done, or an open child its own
	// first phase waits for — and nil for every other record. It is the mark that stands an issue
	// whose row was taken away for a wait in the waiting line at the moment it lost that row
	// (Waiting). The row and the mark are written together, so no pass reads a mark beside a row:
	// only Store.ReleaseSlotForWait writes it, with the delete of the row in one statement. These
	// writes clear it (Store.ClearReleasedForWait, Store.ReleaseTreeSlots), and this is the one
	// list of them: the grant of a slot, the ordinary release of a row for good, the issue's
	// departure from the workflow, which the release's own read of the live issues no longer
	// reaches (workflow's leave), and the re-admission of its tree's root, for every issue of the
	// tree (admit's releaseTreeSlots). PutStanding keeps the stored value.
	ReleasedForWaitAt *time.Time
	// SlotBinding records the effective review approval of this task. PutStanding keeps the stored
	// value; the binding is internal to admission and is not part of an API response.
	SlotBinding *SlotBinding `json:"-"`
	// MovedAt is when the daemon last saw the issue move: the time of the newest fact it recorded
	// that meant the issue's own record changed — a Dispatch event of the issue, a GitHub event of
	// its pull request, a phase change, a recorded handoff, a start or a completion (the write
	// sites in internal/workflow). It is never zero: the column that carries it is not null, and
	// the issue is stamped at the moment it is first recorded.
	//
	// Only Store.MarkIssueMoved writes it, and it writes it forwards alone, so a fact delivered
	// late moves nothing backwards. PutStanding keeps the stored value, as it does for handout_seq
	// and the declared pair: a copy of the issue read before a movement would
	// otherwise write that movement away, and every one of the write sites holds a copy read
	// before its own fact.
	MovedAt time.Time
	// TreeStalledToldAt is the movement the daemon has already told this tree's controller the
	// tree stopped for: the newest movement of anything in the tree (TreeQuiet.MovedAt) at the
	// moment the stalled-tree notice went into the outbox, nil for a tree no stall of which has
	// been told. It is written on the tree's root alone, since the stall is the tree's and the
	// notice names its root, and a child's row never carries one.
	//
	// It is what holds the daemon to one notice per stall: the rule tells a quiet tree only
	// where its newest movement stands after this mark, so a tree that has stopped is told once
	// however many passes read it, and a tree that moves and stops again is told anew
	// (admit's tellStalledTrees). Only Store.MarkTreeStalledTold writes it, in the transaction
	// that queues the notice, and PutStanding keeps the stored value as it does for moved_at: every
	// pass that records an issue holds a copy read before its own telling.
	TreeStalledToldAt *time.Time
	// ViewOf is the ancestor whose requirement blocks the issue's spec is a view on (the view
	// fact of dispatch://INFRA-3320 R4): the nearest reviewed ancestor that marks requirement
	// blocks, written at each registration of the issue's spec step, "" where there is none. It
	// belongs to the issue whose documents were read, so a step a hand-over carries to a child
	// carries none.
	ViewOf string
	// ChildrenWait is the phase start the issue's one wait on its open Dispatch children holds, for
	// the one task it names (ChildrenWait.Owner), nil for none. The issue stands in awaiting_children
	// while that task waits and no other task of its plan runs; another task's work puts it where
	// that work stands, beside the wait (workflow's derivedStanding).
	ChildrenWait *ChildrenWait
	// ChildrenWaitedAt is when the parent last moved into awaiting_children, nil for a parent that
	// never did. It outlives the phase, which the late-completion guard needs: it refuses a
	// completion of a phase whose entry was raised before this moment (the workflow core's leftItsPhase).
	ChildrenWaitedAt *time.Time
	// MembersOwed says that a re-admission, or the next change a request started, started this
	// root's generation and its tree has not yet run in it, so the members left mid-phase, and the
	// members reopened at done, are still to be brought back. admit's
	// readmit and continueChange set it. It is cleared
	// in three places. Two bring the members back in the same transaction (admit's
	// returnOwedMembers): the root's promotion from the waiting line, and the first admission pass
	// that finds its tree running before any promotion while the root is still handed to Legion
	// and its design gate has opened (admit's returnMembersOfRunningTrees, MembersReturnOwed). The
	// third is that same pass meeting a root a daemon of an earlier release promoted, which brought
	// the members back and never names the column (admit's promotedByEarlierRelease). It clears
	// that mark and starts nothing. A root whose label a person takes off while it waits stops
	// being a queued root and keeps the mark until the label returns. While the mark stands, a
	// tree whose lifecycle is not open under the workflow, and a root on the next change a request
	// started (OnNextChange) whatever its lifecycle, keep the root queued whatever the gate says (ran).
	// It is false on a child's row and on every root neither started. Only Store.OweMembers
	// and Store.ClearMembersOwed write it, and PutStanding keeps the stored value, as it does for
	// released_for_wait_at: every write site that records the root holds a copy read before its own
	// fact, and a copy read before the clear would otherwise owe the members a second return.
	MembersOwed bool
	// TreeGeneration is the tree's run, read on a tree root: what fences each member's idle
	// release, its suspension and its design-news credits, and the run of the tree's architect.
	// A root's next change raises the root's Generation and leaves it, so the members and the
	// tree's architect run on. Only a rerun of the whole tree raises it (ClearTreeGeneration). A
	// record starts at its own generation where it gives none, and it is read through TreeRun,
	// which says so for a record built and not read back. PutStanding writes it when it records the
	// issue, and when a write moves the issue to another tree, at the issue's generation: a root a
	// hand-over made starts its tree's run at its own generation. It never writes it otherwise, so
	// a copy of the root read before a rerun never writes the tree's run back. On a child's row it
	// is the generation the child entered its tree at, and nothing reads it.
	TreeGeneration uint64
	// ReadmittedGeneration is the generation of the issue its newest re-admission opened — a
	// person's move of it back to todo: admission's re-admission of a root or an orphan (admit's
	// readmit), the workflow's re-entry of a child under its live tree (workflow's ReenterChild) —
	// and 0 for an issue no re-admission reopened. ReadmittedSeq is the sequence of that move in the
	// issue's Dispatch event log, which names the re-admission (Readmission): the starts of that
	// generation's first phase carry it (Readmitted, SuperviseRequest.Readmission), and they reset
	// the hour of each claim's failed launches once. Both are the issue's
	// own record, written whole by PutStanding from the copy as most fields are; a generation a next
	// change or an adoption raises later leaves them behind, which Readmitted reads as no
	// re-admission. A person's move back to todo that opens no generation, the release of a held
	// root (workflow's releaseHeldRoot), writes neither: its starts are written with the move, and
	// carry its re-admission themselves.
	ReadmittedGeneration uint64
	ReadmittedSeq        int64
	// Merge is the issue's newest merge, its merge snapshot: the pull request that merged, its final
	// reviewed head, the merge commit, the base it merged into, the repository the merge fact named
	// and GitHub's merged_at of that pull request. It is zero before the issue's first merge.
	// PutMergeSnapshot sets it, CompleteMergeSnapshot fills the fields an incomplete snapshot
	// lacks, and it replaces a snapshot only
	// with a later merge. PutStanding neither writes nor clears it, and no clear of a generation
	// touches it, so a copy of the issue read before a merge never writes that merge away, and a
	// next change keeps the merge it continues.
	Merge Merge
	// CloseWaitSince is since when the issue's close waits: GitHub's merged_at at an entry from a
	// merge, or the time the request applied for a change a request started. Nil for an issue
	// whose close waits for nothing.
	CloseWaitSince *time.Time
	// CloseWait is the stored wait, the record close-wait.md renders: each item the close waits for
	// with its state and since when it stands, the time of the issue's newest entry into
	// verifying, and the time of the close once it closed. It is the workflow's JSON, kept as the
	// workflow wrote it, and nil where no wait was stored.
	CloseWait json.RawMessage
	// ClosedOnChecksAt is when the issue closed because the checks of its goal passed, nil for
	// every issue that closed otherwise or has not closed. A failed result on a closed issue
	// tells the controller only where it is set.
	ClosedOnChecksAt *time.Time
	// NextChange is the generation of the next change of the issue that is open: one that started
	// and has neither merged, nor ended with no pull request, nor been ended by a person's done
	// (workflow's personClosedPast). It is 0 while none is open. A park during a change leaves it
	// set, and a request for new work takes it as ended (workflow's StartRequestedChange).
	NextChange uint64
	// NextChangeFollows is the number of the merged pull request the issue's newest next change
	// started from: Merge's number at that start (workflow's StartNextChange), 0 where none
	// started. With NextChangeFollowsRepo beside it, it tells the change's own pull request from
	// the merge it follows: Merge moves to the change's pull request when that merges, whichever
	// phase the change stands in, and these two do not.
	NextChangeFollows int
	// NextChangeFollowsRepo is the repository of the merge the newest next change follows
	// (NextChangeFollows): Merge's repository at that start, "" where none started. A pull request
	// is named by its repository and its number (dispatch://INFRA-5910 D1), and the merge a change
	// follows can be one of a pull request the issue links in another repository, whose number the
	// change's own pull request can carry too, so the two are read together and the repository is
	// compared without case (workflow's changeOpenedNoPullRequest). The rename pass writes a
	// configured rename's new name over it as it does over Merge's (RenameIssueRepository).
	NextChangeFollowsRepo string
	// NextChangeStart is the merge the newest next change starts its branch from, in the issue's
	// own repository: the newest merge of the run that change left whose pull request is of that
	// repository and merged into no other issue's branch (workflow's StartNextChange, read before
	// the start's clear deletes that run's rows), by its Number, its Base and its final Head, the
	// only fields kept; zero where that run merged nothing there, whose change has no start at the
	// branch and waits for no head, its branch made at the default branch only where GitHub holds
	// none. The merge snapshot (Merge) can be a linked merge of another repository, whose
	// base and head name another repository's branch and commit, so the branch start reads this
	// and never the snapshot (IssueBranchOf, workflow's nextChangeStartAt).
	// Its writers are workflow's StartNextChange, through Store.PutNextChangeStart, which replaces
	// it whole, FillNextChangeStartHead, which fills a head it lacks, PutStanding's insert of a new
	// record, and the backfill of the migration that added its columns (20261206031656). PutStanding's
	// update of a recorded issue leaves it, so a copy read before a write of it never writes it back.
	NextChangeStart Merge
	// BranchStartedGeneration is the newest generation of the issue whose start of the working
	// copy at the issue's branch has run (StartAt, runtime's StartAtBranch), 0 for none. Every
	// start of a phase worker on a next change whose start merge names a merge (NextChangeStart)
	// names that branch until it stands at the issue's generation (workflow's started). Only
	// Store.MarkBranchStarted writes it, and only raises it,
	// and PutStanding keeps the stored value, as it does for claim_left: the start runs on the
	// claim's own lane, and every write site that records the issue holds a copy read before its
	// own fact, which would otherwise write the mark away or write an older one back.
	BranchStartedGeneration uint64
	// NextChanges counts the next changes the issue has started, over its whole life.
	NextChanges int
	// MergerCompletionOwed says that the merger's completion of the generation that merged has not
	// landed yet. A next change waits for it, or for the hour after the merge.
	MergerCompletionOwed bool
	// StandingToldAt is when the owning architect was last told of the terms that still hold the
	// close (the daily notice), nil for never.
	StandingToldAt *time.Time
	// Running is the issue's running steps (RunningStep), read with the issue from its run's plan
	// rows (pods.RunningColumn, read as RunningOf reads it), in task id order, less the step of the
	// task its wait on its open children holds (besidesChildrenWait), which runs no step while it
	// waits. It is read only: PutStanding writes nothing of it, and the workflow reads it again on the
	// issue in hand where it moves the issue's task (moveTask), and where it sets or clears a hold
	// for children whose steps are read at another phase than the hold is from (workflow's arrive,
	// StartHeldRetro).
	Running []RunningStep
	// JoinedReviewTasks is each task of the issue's run, running or held, that stands at a join
	// holding the reviewer's step (pods.JoinedReviewColumn), in task id order, nil for none,
	// whether that step runs, waits for its agent or has reported. Where the task stands is all it
	// says: whether the round is open there is ReviewRoundOpen's, so a held task is listed while its
	// round is closed, and ReviewRoundStands still counts the round as standing there; whether the
	// reviewer's step runs is Running's. It is read only, as Running is: PutStanding writes nothing
	// of it.
	JoinedReviewTasks []string
	// ObservedStepRole is the role of the step the issue stands at where it stands at step, held
	// or not, as the one function of it computes it from the issue's step-run rows when the issue
	// is read (stepRoleSQL: the role of the open run of a step of the issue's run, else of the
	// run a stopped task's stop ended), empty at every other phase. It is read only: the state
	// route serves it (ObservationOf), and PutStanding writes issues.observed_step_role from the same
	// function and nothing of this field, the copy a state event compares before and after a write
	// (scanObservedIssue), since a move writes the rows before the issue: so the route and the
	// events answer with one value.
	ObservedStepRole claim.Role
	// ClaimLeft is why the newest claim release that judged the issue's Dispatch holder left that
	// holder's claim (ClaimRelease, which the outbox's releaseClaim runs), nil for none: a release
	// that took the claim, or that found none, clears it. Only Store.RecordClaimLeft writes it, and
	// PutStanding keeps the stored value, as it does for members_owed: the release runs on a lane of
	// its own, and every write site that records the issue holds a copy read before its own fact,
	// which would otherwise write the entry away or write an older one back.
	ClaimLeft *ClaimLeft
	// MergeReadWaits says that a request for new work on the issue waits for its merge read: a
	// merge_read outbox row of the issue stands (Store.PendingMergeRead). It is read beside the
	// record and never written by PutStanding. Such a root is no queued root (QueuedRoot), since its
	// record stands at done and nothing of its tree may open before the read places it.
	MergeReadWaits bool
}

// IssueState is the state of its own an issue was last moved into that no task row and no
// Dispatch fact holds (Issue.OwnState, issues.issue_state): the one record of whether an issue
// whose tasks have not started, or whose generation has no plan rows, is admitted or done, and of
// whether one whose tasks are done waits in verifying for its close. The issue's wait on a person
// (Awaiting), its wait on its open children (ChildrenWait) and a hold (its tasks' rows) each have
// a record of their own, and none is written here.
type IssueState string

const (
	// IssueStateNone is no state of the issue's own: it stands where its tasks put it.
	IssueStateNone IssueState = ""
	// IssueAdmitted is an issue admitted at its generation, whose tasks have not started: a new
	// record, a re-admission, a next change, a child entered into its tree.
	IssueAdmitted IssueState = "admitted"
	// IssueVerifying is an issue whose merged work's close waits for the checks of its goal
	// (workflow's enterVerifying, endChange), over the done of its tasks.
	IssueVerifying IssueState = "verifying"
	// IssueDone is an issue out of the workflow: closed, left, or parked at done at a generation no
	// task of which runs (workflow's moveIntoTree).
	IssueDone IssueState = "done"
)

// PhaseCopy is where an issue stands as the workflow's one function computed it (workflow's
// derivedStanding, over the issue's plan rows and its own states): its phase and its hold, nil
// where it is not held. It is what PutStanding writes into issues.phase, held_from and hold_reason,
// the copy for Dispatch's status and Dispatch's API, and only the workflow's one writer hands it
// (workflow's putStanding). A hold's Since is no part of it: issue_holds keeps it
// (MarkHoldBegan).
type PhaseCopy struct {
	Phase phase.Phase
	Hold  *Hold
}

// Merge is one merge of an issue's work as the record keeps it: the pull request's number, the
// final head that was reviewed (Head), the merge commit (SHA), the base branch the pull request
// merged into, the repository the merge fact named, and GitHub's merged_at of that pull request.
// A field that was not read is empty, and no reader invents it: an older issue's snapshot that a
// door saved from a retained row can know its number and not its commit, its base or its time.
type Merge struct {
	Number   int
	Head     string
	SHA      string
	Base     string
	Repo     string
	MergedAt time.Time
}

// Merged says whether the snapshot records a merge at all: it names the pull request that merged.
func (m Merge) Merged() bool { return m.Number > 0 }

// Complete says whether the snapshot names every field the close's reads of a merge need: the pull
// request, its final head, which the read of a check at the merge head takes
// (CloseFacts.checkAtMergeHead), and the merge commit, the base and the repository, which the
// basis of a check on the merge's branch takes (CloseFacts.mergeBranchBasis). A snapshot that
// lacks one leaves those reads uncounted, so the close of its issue never comes. MergedAt is not
// among them: a merge whose time is unknown is still read at its commit.
func (m Merge) Complete() bool {
	return m.Number > 0 && m.Head != "" && m.SHA != "" && m.Base != "" && m.Repo != ""
}

// TreeRun is the tree's run of the issue's record: TreeGeneration as the record holds it, and on a
// record that names none, one built and not read back, the issue's own generation, which is what
// PutStanding's insert writes for it. Every reader of the tree's run reads it here, so a root built in
// a transaction reads the run the record will hold.
func (i Issue) TreeRun() uint64 {
	if i.TreeGeneration == 0 {
		return i.Generation
	}
	return i.TreeGeneration
}

// Readmission names a person's re-admission of an issue, a move of it back to todo: the issue, a
// tree's root or a child, and the sequence of that move in the issue's Dispatch event log
// (intake.DispatchIssue.Seq). Dispatch numbers each issue's events from 1 in the order it appends
// them, so each move names a re-admission of its own, newer than every earlier move of that issue —
// the second move back to todo of a held root that opens no generation among them (workflow's
// releaseHeldRoot) — and an event the daemon applies again names the same one. The starts the
// re-admission produces carry it (SuperviseRequest.Readmission), and each claim they reach takes it
// once, where it is newer than every re-admission of its issue the claim took, which starts the hour
// of the claim's failed launches over once for each re-admission (supervise.Claim.Readmissions).
// A start the re-admission leaves to a later fact keeps it on the wait
// that holds it (ChildrenWait.Readmission, WaitedStart.Readmission).
type Readmission struct {
	Issue string `json:"issue"`
	Seq   int64  `json:"seq"`
}

// readmissionColumn is r as a wait's jsonb column holds it (issues.children_wait_readmission and
// plan_tasks.start_readmission), SQL null for none. The
// encoding of a string and an integer does not fail.
func readmissionColumn(r *Readmission) []byte {
	if r == nil {
		return nil
	}
	encoded, _ := json.Marshal(r)
	return encoded
}

// readmissionFrom is the re-admission a wait's jsonb column holds (readmissionColumn), nil for SQL
// null.
func readmissionFrom(raw []byte) (*Readmission, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var r Readmission
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, fmt.Errorf("decode a re-admission %s: %w", raw, err)
	}
	return &r, nil
}

// Readmitted is the re-admission that opened the issue's generation (ReadmittedGeneration,
// ReadmittedSeq), nil for a generation no re-admission opened: an issue never re-admitted, one
// admitted for the first time, and one whose generation a next change or an adoption has raised
// since.
func (i Issue) Readmitted() *Readmission {
	if i.ReadmittedGeneration == 0 || i.ReadmittedGeneration != i.Generation {
		return nil
	}
	return &Readmission{Issue: i.Key, Seq: i.ReadmittedSeq}
}

// ArchitectGeneration is the generation the issue's architect runs on, and its design gate's
// rows with it: the tree's run (TreeRun) on a tree root, whose architect is the tree's, and the
// issue's own generation on a child, whose own architect runs on the child's run. A root's next
// change raises its Generation alone, so it ends no run of its tree's architect.
func (i Issue) ArchitectGeneration() uint64 {
	return claim.StartGeneration(claim.RoleArchitect, i.Key, i.Tree, i.Generation, i.TreeGeneration)
}

// GenerationOf is the generation of the issue that a supervise row of op for role serves, the one
// the outbox's fence holds the row to (internal/daemon's supervise): a start of the architect
// serves the architect's run (ArchitectGeneration), which a tree root's next change leaves, and
// every other row serves the issue's own generation. The rule for a start is claim.StartGeneration,
// which the store reads too; every writer of a start, the fence and every reader of a role's run
// (RunKey) read it, so they agree.
func (i Issue) GenerationOf(op SuperviseOp, role claim.Role) uint64 {
	if op == "start" {
		return claim.StartGeneration(role, i.Key, i.Tree, i.Generation, i.TreeGeneration)
	}
	return i.Generation
}

// Repository is the repository the record names (Repo) in the spelling the record keeps: what
// every repository-dependent action of the issue works and mints for its owner.
func (i Issue) Repository() (ghrepo.Repository, error) {
	return ghrepo.Parse("the repository of "+i.Key, i.Repo)
}

// Unfilled says whether the record holds no repository: one written before records carried their
// repository, which the daemon's backfill has not filled yet (Store.UnfilledIssues). Nothing
// corrects such a record onto the repository Dispatch resolves it to (workflow's
// ApplyRepositoryChange), and no preparation reads GitHub for it, because a correction is no fill.
// The backfill fills it (the daemon's fillRepositories), and makes the checks a correction makes
// none of: what names the repository the issue worked in, and the spelling its workspace was made
// under.
func (i Issue) Unfilled() bool { return i.Repo == "" }

// SeqKind is what the Dispatch sequence a fact carries stands for, which decides whether a record
// at that same sequence already holds what the fact says (Issue.Outdates).
type SeqKind uint8

const (
	// EventSeq is a live Dispatch event's own sequence: the event is the issue as Dispatch held it
	// when the issue's log reached that sequence.
	EventSeq SeqKind = iota
	// ReadSeq is the sequence a read of Dispatch carried, a listing's summary or an issue's
	// detail (dispatch.IssueSummary.LastSeq, dispatch.Issue.LastSeq): how far the issue's log had
	// run when Dispatch answered. The read is the issue as Dispatch held it at that answer, which
	// is at or after the sequence it carries.
	ReadSeq
)

// Outdates says whether the record already holds what Dispatch said of the issue in a fact of
// kind at sequence seq, or something newer, so the fact is older than the record and moves
// nothing of it. A seq of 0 is a fact nothing read a sequence for, which is never older.
//
// The two kinds part at the record's own sequence. An event the record applied left its
// sequence on the record, so an event at that sequence is that event delivered again, through a
// second door to it (a route's own status write and its echo, intake.OwnStatusWrite): the record
// outdates it. Acting on it again would undo what was written since without moving the
// sequence, such as a follow's correction of the repository after the project's default
// repository moved, which Dispatch sends no event of the issue for (Store.CorrectIssueRepository
// writes no sequence). A read at the record's own sequence says only that the issue's log has
// run no further: what Dispatch resolves the issue's repository to can move with no event of the
// issue (an ancestor's repository or the project's default, dispatch.IssueSummary.ResolvedRepo),
// so the read carries that resolution as of the read, and the record does not outdate it. A read
// is older only below the record's sequence, where the record took a later event since.
func (i Issue) Outdates(kind SeqKind, seq int64) bool {
	return Outdated(kind, i.LastDispatchSeq, seq)
}

// Outdated is the rule Issue.Outdates keeps, for an issue that took Dispatch's issue facts up to
// sequence took: whether a fact of kind at sequence seq is older than what it took, so the fact
// moves nothing of it. An event at took or below is outdated, a read only below took, and a seq of
// 0 never is. A recorded issue's took is its record's sequence (Issue.LastDispatchSeq); an issue
// the workflow records nothing of has the sequence of the newest issue fact of it the daemon
// applied (Store.DispatchIssueApplied), which intake's settleObserved and admission's
// unrecordedSummaryStale read it by.
func Outdated(kind SeqKind, took, seq int64) bool {
	if seq == 0 {
		return false
	}
	if kind == EventSeq {
		return seq <= took
	}
	return seq < took
}

// Behind says whether Dispatch's log of the issue had run past the record's sequence where a fact
// carries seq: the fact shows at least one event the record has not applied. It asks where the
// record stands against the log, not whether the fact moves the record (Outdates). For every seq
// but 0 it is the opposite of Outdates as of an event; a seq of 0, a fact nothing read a sequence
// for, is neither ahead of the record nor older than it.
func (i Issue) Behind(seq int64) bool { return seq > i.LastDispatchSeq }

// RepositoryCorrection is what a correction of an issue's repository left on its record: the
// repository the record held before it (Before) and the moment the daemon applied it (At). The
// two are one value because neither says anything alone, so a record holds a correction or nil.
type RepositoryCorrection struct {
	Before string
	At     time.Time
}

// HoldsPullRequest says whether pr, a pull request row of issue, is its issue's by its own
// repository, so that a GitHub fact of it applies to it (workflow's ownPullRequest): the issue
// links it, in any repository (PullRequest.Linked, dispatch://INFRA-5910 D2), or it is in the
// issue's own repository (Issue.GitHubRepo), same saying whether two names are one repository
// under the deployment's configured renames. issue may be nil for a row the issue links, and is
// nil where the record holds no such issue. A row of another repository that the issue does not
// link is none of the issue's (LeftBehind).
func HoldsPullRequest(issue *Issue, pr *PullRequest, same func(a, b string) bool) bool {
	return pr.Linked || issue != nil && same(issue.GitHubRepo, pr.Repo)
}

// LeftBehind says whether pr, a pull request row of issue, is one issue left behind on another
// repository: the issue's record carries its repository (Issue.GitHubRepo) and does not hold pr
// (HoldsPullRequest). A correction that moved the issue leaves such rows (RepoCorrection), and so
// does a record that came to carry its repository after the row was written; a record that carries
// none yet left nothing behind, as the boot has still to name its repository. No GitHub fact of
// such a row applies to its issue but its close or merge, written on the row alone (workflow's
// writeLeftRow), and a reopen that undoes such a close (workflow's reopenLeftRow). No reader of the
// issue's work takes it as the issue's: the start's reads, the engine's and the workflow core's
// reading of a run that names it, and the API's completion, owed read and review of the task whose
// run names it. A nil issue left nothing behind.
func LeftBehind(issue *Issue, pr *PullRequest, same func(a, b string) bool) bool {
	return issue != nil && issue.GitHubRepo != "" && !HoldsPullRequest(issue, pr, same)
}

// RepositoryChange is a repository Dispatch has named for an issue that the daemon has not
// applied to the record (Pending), and why it has not (Reason). The two are one value because a
// change waits with its reason or not at all.
type RepositoryChange struct {
	Pending string
	Reason  string
}

// Lingers says whether the root lingers after its close: its linger deadline is set, and a
// re-admission or a request on the root clears it (admit's readmit and continueChange). A request
// on a closed root whose merge the record does not know waits for its merge read first, and clears
// the linger only when the read's answer starts the root's next change (admit's applyMergeRead).
func (i Issue) Lingers() bool { return i.LingerUntil != nil }

// Lingering says whether the root's linger is still running at now: its deadline is set and now
// is before it. It is not Lingers, which answers whether a deadline was ever armed and stays
// true for ever after: nothing clears LingerUntil but a re-admission or a request on the root
// (admit's readmit and continueChange, the latter after the request's merge read where it waits
// for one), so a tree whose linger expired long ago, and a root a person parked, each still answer
// Lingers.
// Where a rule asks whether the tree is being torn down now, rather than whether it ever left
// the workflow, it asks this: the held list's tree_closed word (HeldReasonOf), which reads a
// parked root's member as tree_parked once that root's linger has run out, and the route that
// takes a closed or a parked tree's member into a live tree (workflow's AdoptionRefusal), which
// opens only once no linger is left to run.
//
// The zero moment reads every armed linger as still running, which is the conservative answer: a
// reader with no clock of its own leaves the member where it stands rather than reading its tree
// as torn down already.
func Lingering(issue Issue, now time.Time) bool {
	return issue.LingerUntil != nil && now.Before(*issue.LingerUntil)
}

// ParkedPastLinger says whether root, the record of a tree's root, has its tree parked at now: the
// root stands in backlog or icebox, the two statuses of OutOfWorkflowStatuses that stop work
// without finishing it, and its linger has run out (Lingering), so nothing of the tree runs and
// nothing will before the root is re-admitted. The held list reads a member of such a tree
// tree_parked (HeldReasonOf), and a release takes such a member, with every record of its tree
// beneath it, into the tree whose architect releases it (workflow's AdoptionRefusal): both read
// this, so the word and the release agree about one root. Status is the daemon's own status field,
// which OutOfWorkflow reads, never DispatchStatus. It is not ParkedTree, the parked-decision
// relay's rule, which reads a root in done as parked too and a root still in its linger as well.
func ParkedPastLinger(root Issue, now time.Time) bool {
	return (root.Status == "backlog" || root.Status == "icebox") && !Lingering(root, now)
}

// NextLingerEnd is the earliest linger deadline after now among issues and roots, the zero time
// where none lies ahead: the next moment Lingering answers false for a record it answers true for
// at now. An admission block is judged from a pass's live records and the tree roots that read
// leaves out (LineFacts.Roots, where a lingering root stands, since its phase is done), and the
// held list's tree_closed word reads such a root's linger against the pass's clock (HeldReasonOf),
// so this is the next moment the block can change with no write: the daemon runs an admission pass
// then (admit's queueAdmissionBlock tells it, internal/daemon's wakeAtLingerDeadlines). A record
// whose linger is not a tree root's is read too, which can only add a wake whose pass finds nothing
// changed.
func NextLingerEnd(issues []Issue, roots map[string]Issue, now time.Time) time.Time {
	var next time.Time
	earlier := func(issue Issue) {
		if Lingering(issue, now) && (next.IsZero() || issue.LingerUntil.Before(next)) {
			next = *issue.LingerUntil
		}
	}
	for _, issue := range issues {
		earlier(issue)
	}
	for _, root := range roots {
		earlier(root)
	}
	return next
}

// LingersAt says whether the root lingers after the close of its generation: it lingers, and
// re-admission has not moved it to a later generation. A row a linger's expiry wrote acts in that
// linger only, not in the tree's next run nor in a later linger of it.
func (i Issue) LingersAt(generation uint64) bool {
	return i.Lingers() && i.Generation == generation
}

// Readmittable says whether a todo on this record starts a new generation of its tree: it is a
// root whose tree lingers after its close (Lingers), or a root that is done. A child's done is
// only the child's.
//
// It is the one definition of that question, because two readers decide opposite ways on it and
// neither may fire where the other does: admission re-admits such a todo at a new generation
// (admit's readmit), and the workflow releases a held root's hold on a todo that is not this one
// (workflow's releaseHeldRoot, whose branch reads `!issue.Readmittable()`). A case added to one
// expression and not to the other would let one todo do both.
func (i Issue) Readmittable() bool {
	return claim.IsTreeRoot(i.Key, i.Tree) && (i.Lingers() || i.Phase == phase.Done)
}

// Standing is where the issue stands for the gate every path that acts on an idle or released
// pod reads (pods.InWorkflowNotLingering).
func (i Issue) Standing() pods.Standing {
	return pods.Standing{Phase: i.Phase, Status: i.Status, Lingers: i.Lingers()}
}

// CarriesRun says whether the issue carries a run: it started a phase, and its tree neither left
// it admitted nor finished or parked it (phase done). It is one reading with two uses, and the
// only definition of it.
//
// A child moving to a root of its own carries its run there when it has one: a child still
// admitted never started under its old tree's gate, and a finished one (set back to todo during
// its tree's linger, say) has no run to carry — carried at done, its new root would take a slot
// and start an architect with nothing to run. Every path that moves a child to a tree of its own
// asks it: a hand-over's event, the outbox's direct consumption, and a person's labelling of an
// orphan. And the promotion never holds a candidate that carries a run by its links, whatever
// they say (blockers.Exempt); once it holds a slot, blockers.waitsOf reads its links like any
// other issue's.
//
// A record no read has computed a phase for, a new root built before its first write (admit's
// putNewRoot), carries no Phase: it stands nowhere yet, which is admitted, so it carries no run.
func (i Issue) CarriesRun() bool {
	return i.Phase != "" && i.Phase != phase.Admitted && i.Phase != phase.Done
}

// TaskHolds says whether a task queued for token, a claim of role, for phase queuedFor on run
// generation, is still the work of issue, read from the issue alone. An issue the record does not
// hold holds it. Otherwise the issue stands in queuedFor (at phase.Step with a running step of role
// there, since every role the deployment defines runs as that one phase) on the task's run
// (generation 0 for a task of no run); and, for the roles a join takes (the tester and the
// reviewer, plan.Supported), that claim's step still runs at that phase: the running step whose
// claim (RunningStep.RunsAsAgent) is the agent token names, or role's own agent where it names
// none. The steps of a join stand at the phase of its first step while the join runs, so a role
// whose step has reported (PlanTask.JoinReported) would hold a task of that phase until the other
// step reports too: a send of a task that a provider error took back would then hand the role the
// work it has reported. Every other role's task holds on the issue's phase and run alone. It reads
// no run: a reader that holds the claim's run reads where that run stands (Store.StepStands).
func TaskHolds(issue *Issue, role claim.Role, token claim.Token, queuedFor phase.Phase, generation uint64) bool {
	if issue == nil {
		return true
	}
	if issue.Phase != queuedFor || generation != 0 && generation != issue.Generation ||
		queuedFor == phase.Step && !issue.RunsAt(phase.Step, role) {
		return false
	}
	if role != claim.RoleTester && role != claim.RoleReviewer {
		return true
	}
	agent := claim.Agent(role)
	if _, named, ok := token.Cut(); ok {
		agent = named
	}
	for _, step := range issue.Running {
		if step.RunsAsAgent == agent {
			return step.Role == role && step.Phase == queuedFor
		}
	}
	return false
}

// ParentOf is an observed parent key as a record holds it: nil for none. Dispatch says "no parent"
// with an empty string, and the record says it with a nil pointer.
func ParentOf(key string) *string {
	if key == "" {
		return nil
	}
	return &key
}

// stepPhases is every phase in which an issue whose task's place derives it (PlacedAt) stands at a
// step of its task (standsAtStep): a step phase of today's line, its retro or its merge
// (phase.Order), and a step of a role the deployment defines (phase.Step). An issue at admitted
// has not started its task, one at awaiting_person or awaiting_children waits with no step of its
// own under way, one at verifying waits for its close after its merge, a phase no place of a line
// runs as, and one at done has left its task.
var stepPhases = append([]phase.Phase{phase.Step}, phase.Order...)

// TodaysSteps is the steps of the task default of a run with no plan rows, which walks today's
// line, phase.Order: the default steps of a project that names none (plan.DefaultSteps), each with
// the type of its role among Legion's own (BuiltinDeployment), at its place from 1, never the
// configured project's, so such a run walks today's line whatever `default_steps` says, and its
// places, and the ids of its records, stay where the release before put them. It is read once, and
// read only.
var TodaysSteps = func() []PlanStep {
	defaults := plan.DefaultSteps()
	steps := make([]PlanStep, len(defaults))
	for i, step := range defaults {
		steps[i] = PlanStep{Task: plan.DefaultTask, Position: i + 1, Role: step.Role, Type: BuiltinDeployment.Roles[step.Role].Type, AgentKey: step.Key}
	}
	return steps
}()

// implementationMoveStates are the pull request states that let an issue's implementation move on:
// one open, whose work is still on its way, and one merged, whose work landed. A pull request that
// merged into another issue's branch (PullRequest.MergedIntoIssueBase) is no merge of the issue and
// lets nothing move, and every reader leaves it out with the list. Every place that asks the
// question reads it from here, through LetsImplementationMove: the workflow's
// TriggerImplementationReady snapshot (workflow's transition), the notice that tells an architect
// no pull request is there (workflow's pullRequestMissing), the implementer's completion of
// implementing (api's implementationPullRequest), and the store's list of the issues whose
// completion waits for a pull request record (HandedOffWithoutOpenOrMergedPullRequest), which
// reads the pull request each selected run names, so no query keeps a state list of its own.
var implementationMoveStates = []PullRequestState{PullRequestOpen, PullRequestMerged}

// DesignSteps is every step, in the order a deployment that gates both takes them: the criteria
// first, then the spec they judge. The `decisions` step is gone, since a person's decisions are
// nodes of the spec (`gates.design` refuses it by name, config's readDesignSteps).
var DesignSteps = []DesignStep{DesignStepCriteria, DesignStepSpec}
