package record

import (
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

// PullRequest is the daemon's latest GitHub observation for one pull request of an issue: the table
// holds one row for each pull request, keyed by its repository and its number, GitHub's own name of
// it (store migration 20261204192929_pull_requests_by_repository_and_number), the repository
// compared without case, and Issue is a column of the row, since a pull request belongs to one
// issue. One branch can hold several of them, of one issue or in several repositories, and each
// keeps its own row.
type PullRequest struct {
	Issue string
	// Task is the task of Issue's plan at the issue's generation whose branch the pull request is on
	// in Issue's repository (StoredPlan.TaskOfBranch), "" where it is no one task's, which every pull
	// request of an issue with no plan rows and every pull request of another repository is. It is
	// read, never stored: every read derives it from the plan's rows, and PutPullRequest writes
	// nothing of it, so no row holds a task the branch contradicts. Several pull requests can be of
	// one task; the task's own is the one the reads of a task's pull request choose
	// (Store.PullRequestOfTask), and each other is another pull request of the task.
	Task string
	// Linked is whether Issue links the pull request in Dispatch, a link the daemon took
	// (pull_request_links, PullRequestLink.Refused empty). It is read at each read, as Task is, and
	// stored on no pull_requests row, so a link removed is no longer read as one.
	Linked bool
	Repo   string
	Number int
	Branch string
	// Base is the branch the pull request's head merges into, as GitHub's pull-request webhook
	// names it (`base_ref`) and the daemon's own read of the pull request names it (`base.ref`);
	// "" is a pull request recorded before the daemon kept the base, which the next read fills. A
	// push to this branch is what tells the daemon the head may have gone behind or dirty, since
	// GitHub sends no event for the pull request when its base moves (workflow's basePush).
	Base string
	// BaseMoved is the commit the latest push onto Base left that branch at, "" when no such push
	// is recorded. It says which base the mergeability and merge state recorded below were read
	// against: while it is set, GitHub may have recomputed both, so the next read of the pull
	// request is known to be needed rather than waited for.
	BaseMoved string
	HeadSHA   string
	// HeadUpdatedAt is the latest updated_at among the lifecycle observations applied (opened,
	// reopened, synchronize or closed; one with no clock never lowers it): an older one is a late
	// redelivery and changes nothing (classify.LateLifecycle). A close stores its updated_at here,
	// not its closed_at.
	HeadUpdatedAt time.Time
	// Draft is GitHub's draft flag as the newest applied observation found it, written only by
	// Store.SetPullRequestDraft; false also covers a row no observation has reached.
	Draft bool
	// DraftAt is GitHub's updated_at of that observation, written by Store.SetPullRequestDraft;
	// zero means no applied observation carried a clock.
	DraftAt time.Time
	// DraftChangedAt is the daemon's own clock when Store.SetPullRequestDraft last changed Draft;
	// zero where no observation has changed it. GitHub's updated_at moves on any activity, so a
	// merge-state read, timed by the daemon's clock, is ordered against this and not DraftAt.
	DraftChangedAt time.Time
	// CheckedHead is the head whose CI settlement Failing, Cancelled, CheckRuns, Generation,
	// Snapshot and Statuses record, empty while none is recorded: the current head, or an earlier
	// head whose settlement no longer counts, since a settlement stands only for the head it names.
	// A settlement moves no issue (dispatch://INFRA-714/spec R1): what it names is told to the
	// roles that work the issue and judged by them (workflow's checks).
	CheckedHead string
	// CheckRuns is the latest run observed of each check name, and Failing and Cancelled the
	// checks that come to failed and to cancelled. All three stand for the checked head alone: a
	// settlement of another head is applied to the fence the pull request remembers for that head
	// (SettledHeads), or to an empty one where it remembers none (classify.SettlementFor). A run's
	// own conclusion is what puts its name in Failing, in Cancelled, or in neither
	// (classify.ApplySettlement), so a name whose newest run passed is in none of them however an
	// older run of it concluded. A name whose newest run GitHub concluded skipped takes that run's
	// Verdict, the newest run of its name the settlements reported that was not skipped, or, with
	// none, the lists as they stood (classify.EffectiveOutcome); CheckRuns keeps the
	// skipped run all the same. A name the settlements report no run for at all - a check GitHub
	// never started - keeps the conclusion the lists were given (classify.EffectiveOutcome), and a
	// check with no concluded run anywhere is in none of them.
	Failing    []string
	Cancelled  []string
	CheckRuns  []AttemptRun
	Generation int64
	Snapshot   string
	// Statuses are the commit statuses the settlements applied for the checked head named, the
	// newest of each context, in context order and each stamped with that head
	// (CommitStatus.Head). A settlement's list is the whole list the head's CI record holds, which
	// can be fewer than GitHub holds: pending statuses are not recorded, a token without Commit
	// statuses names none, the record's size bound can drop them, and a listener of an earlier
	// release names none. So each applied settlement of the checked head is merged into it per
	// context, the entry with the later created_at kept (classify.ApplySettlement): a context the
	// settlement leaves out stays as it is kept, and an older status never puts back a state a
	// newer one replaced. A settlement that names a newer status and whose check runs are older
	// than the kept ones, or the same at a generation no higher than the kept one, is applied to
	// this list alone, the kept entry standing on an equal created_at, and leaves the check runs,
	// Failing, Cancelled, Generation and Snapshot as they are (classify.SettlementStatusesOnly). A
	// settlement the daemon does not apply leaves it as it is. A reopen and a new generation clear
	// it with the check runs (the reopen step of a head run, Store.ClearGeneration), and a
	// settlement of a new checked head puts back the statuses remembered for that head with its
	// check runs (classify.SettlementFor). A move of the head leaves it stamped with the head it was
	// of, so no text names it for the new head (workflow's headChecks).
	Statuses []CommitStatus
	// SettledHeads is what the pull request remembers of each of the last heads a CI settlement
	// applied on: that head's fence as the last settlement applied on it left it, the head a
	// settlement applied on last at the end, at most classify.maxSettledHeads heads. Each entry is
	// a Settlement whose fields are the pull request's fields of the same name as they stood with
	// CheckedHead at the entry's Head (Settlement says what each holds). The fence above is one
	// head's: a reopen and a new generation's clear empty it, and a settlement of another head
	// moves it there. A settlement of a head the fence does not stand at is weighed against, and
	// applied to, that head's entry here, which is the fence it would have met had nothing moved
	// or emptied it (classify.SettlementFor): each check name keeps its run of highest id and each
	// context its status of latest created_at, so an earlier settlement of the head, delivered
	// late or replayed from a message the intake gave up on, however late, is stale as it is
	// against the fence, and never puts back a run or a status a newer one replaced. A reset
	// clears the fence and never this. A head run keeps it as it stood at the run's anchor
	// (HeadRun.Settled), and a reopen and a new generation keep it, as the pull request's row is.
	//
	// The store keeps it in a table of its own, pull_request_settled_heads, one row for each head
	// of the pull request's repository and number (migration 20261120144241 says why, and
	// 20261204192929 keys it by the repository and number), which only the whole reads load.
	SettledHeads []Settlement
	// readBy names the read that made the record with none of what it remembers, and is "" for a
	// record a whole read made, or that no read made. A write of such a record would delete every
	// remembered head, so PutPullRequest refuses it, naming the read.
	readBy string
	// Pushes are the branch's pushes the daemon still reads: every push whose own move, its two
	// heads, the record has not made (Moves) - a push still on its way from the head, a link of a
	// chain still to complete, or one that returns the branch to a commit it held before
	// (classify.unspentPushes) - in the order they were delivered, two pushes of the same two heads
	// kept apart.
	Pushes []ClassifiedPush
	// Moves are the moves the record has made, newest last and at most the last 32, each pair of
	// heads once: each head's arrival from the head before it, and each push on the chain of pushes
	// it found between them. A push whose own move is among them is spent (classify.unspentPushes),
	// whenever it arrives: as the move's own push when the move has none recorded yet (Move.Pushed),
	// and otherwise queued on the move (Move.Repeats). A push for a move not made yet - one that
	// returns the branch to a commit it held before, say - is not spent.
	Moves []Move
	// Run is the head run: the pull request's judgement as it stood before the first head still
	// waiting for a push of its move, and every head, settlement and reopen applied since,
	// replayed at each step and each push (classify.ApplyPush). Nil when no head waits for a push,
	// and once a run is cut to its bound with none left waiting.
	Run *HeadRun
	// ReviewSeen fences deciding reviews against the newest deciding submission consumed.
	// It lasts across rounds, a reopen, and a new generation while the pull request is open;
	// a new generation deletes a record that is not open.
	ReviewSeen ReviewOrder
	// DismissedReviewIDs holds the GitHub id of each review of this pull request that GitHub
	// dismissed, whether its submission arrived before or after the dismissal. A dismissal advances
	// ReviewSeen only where the review it names could decide the round (workflow's review), as its
	// submission would.
	DismissedReviewIDs []int64
	// ReviewApplied is the latest review applied to this target, including one from a pull request
	// sharing its head. It outlives the decision so a late submission cannot revive an older verdict.
	ReviewApplied ReviewOrder
	// ReviewAppliedHead is the shared head of ReviewApplied where that review was copied from
	// another pull request at that head, and empty for a review submitted on this one: a copied
	// review holds back no review of the head this pull request has moved to.
	ReviewAppliedHead string
	// ReviewFences is, for each head a copied review (ReviewAppliedHead) stood at when an older
	// review took ReviewApplied's place, the newest such copied review: it still holds back this
	// pull request's older reviews of that head once ReviewApplied names another review.
	ReviewFences map[string]ReviewOrder
	// DirectReview is the newest review submitted on this pull request itself. A copied review
	// (ReviewAppliedHead) can hold it back while this pull request stands at another head; a push
	// that then brings this pull request to the head the review is of applies it (workflow's
	// applyDirectReview). A new generation clears it (Store.ClearGeneration).
	DirectReview *DirectReview
	// ReviewDecision is the newest deciding review of the review round for this pull request, at
	// its head, in the shape of the reviewer's decision (PhaseRow.Decision), nil while none decided:
	// a round over several open pull requests judges each of them by its own. The store keeps it as
	// the jsonb of pull_requests.review_decision (migration 20261204192929), and a new generation
	// clears it (Store.ClearGeneration), as it clears the reviewer's decision.
	ReviewDecision *ReviewDecision
	State          PullRequestState
	// Mergeability is GitHub's lazily computed verdict for whether this head can be merged into
	// its base branch without a conflict, as the daemon's own read of
	// GitHub's /pulls/{number} last found it (daemon.readIssuePullRequest), decoding GitHub's
	// nullable `mergeable` field: MergeabilityUnknown while GitHub is still computing it (never a
	// transient conflict - GitHub reports no checks run on a mergeability GitHub has not computed
	// yet, either), MergeabilityMergeable once GitHub can merge the head automatically, and
	// MergeabilityConflicting once it cannot. "" means the record holds none for this head
	// (StateReadAt below says when that is).
	Mergeability Mergeability
	// MergeState is GitHub's own merge state for this head, read from `mergeable_state` on the
	// same /pulls/{number} answer Mergeability is decoded from (daemon.readIssuePullRequest), in
	// GitHub's lowercase spelling; "" means the record holds none for this head (StateReadAt below
	// says when that is). It is kept beside
	// Mergeability because the tri-state cannot tell a head GitHub holds on the repository's own
	// required checks or reviews (MergeStateBlocked) from one GitHub would merge now
	// (MergeStateClean): GitHub answers `mergeable: true` for both.
	MergeState MergeState
	// ReviewsRequested is how many review requests GitHub holds open on the pull request, people,
	// Apps and teams alike, as the read that recorded MergeState found them: a base's GraphQL batch
	// reads `reviewRequests { totalCount }` beside the merge state, a REST read of a `blocked`,
	// MERGEABLE head takes its whole answer from the same GraphQL query, and any other REST read
	// counts its `requested_reviewers` and `requested_teams`. Nil means no read has counted them:
	// a row written before migration 20261124130001, a head no read has answered for, or a GraphQL
	// answer that left the count null or named it in an error. It speaks of the read at
	// EvidenceReadAt alone. A review GitHub asked for and that is not given yet is the one cause of
	// a `blocked` head the daemon can read without a ruleset (classify.MergeOutcomeOf). GitHub does
	// not ask again after it dismisses an approval, so 0 does not say that no review is required;
	// the merger's merge names any review still required.
	ReviewsRequested *int
	// HeadChecks reports running check runs and commit statuses on this head. On a blocked,
	// mergeable head the review wait leaves out Dispatch's own check runs. Conflict reads
	// keep GitHub's full counts. A new run can start on the same commit after its last
	// settlement. The context read follows the count read stamped at EvidenceReadAt.
	HeadChecks HeadChecks
	// NullMergeableReads is how many reads of this head in a row GitHub answered `mergeable` null,
	// the answer it gives while it computes whether the head merges, whatever merge state it gave
	// beside it (`blocked` or `unknown`), and NullMergeableSince is when the first of them was read
	// (its StateReadAt). The round waits quietly while the run is younger than
	// classify.NullMergeableFloor, read to read, which is routine after a push, and tells the
	// architect once a null read of the run comes at least that long after its first, or once the
	// first is classify.NullMergeableTellAfter old by the clock, whichever comes first
	// (classify.MergeOutcomeOf). A computed answer (MERGEABLE or CONFLICTING), another head, or a
	// reopen, sets both back to zero.
	NullMergeableReads int
	NullMergeableSince time.Time
	// EvidenceReadAt is the StateReadAt of the read that wrote ReviewsRequested, HeadChecks and the
	// null reads. They speak of that read alone, and classify reads them as unread unless
	// EvidenceReadAt equals StateReadAt (classify.EvidenceStands): a release before migration
	// 20261124130001 writes its own read time beside a new head or a new read of the same head and
	// leaves them where they stood, so after a rollback and a roll-forward they can be an older
	// read's. The zero time means no read wrote them.
	EvidenceReadAt time.Time
	// StateReadAt is the moment the daemon last got GitHub's answer about the merge state of the
	// head this record stands at, taken from the reader's own clock when that answer was in hand.
	// This is the one full account of the stamp; every other comment that needs part of it points
	// here.
	//
	// Who stamps it: both readers of the pull request, the per-issue read (daemon's
	// readIssuePullRequest) and the merge-state ladder (daemon's readMergeState), each through the
	// mergeability fact (workflow's mergeability). An answer about a head the record has moved past
	// is dropped with its time, and so is an answer read before the one the record holds: the
	// readers run apart, and the per-issue read dates its answer before it waits on the fact lock,
	// so an older answer can be applied after a newer one, and it would put back what GitHub has
	// answered otherwise since. So the stamp is the moment of the newest read the record holds of
	// its head. A read that only confirms what is recorded moves the stamp exactly as one that
	// changes something does: it is the age of the knowledge, not of the last change to it, and
	// that is what tells a head read a minute ago from one nothing has read for a day. No webhook
	// stamps it, and a fact with no read time behind it writes none, erases none and is never
	// dropped for its time.
	//
	// What clears it, always with MergeState and Mergeability: any fact that moves the head
	// (classify's advance: a synchronize, a reopen or a close at another head), because the stamp
	// would then be the time of a read about the head before; and a reopen at any head, which
	// builds the record afresh (workflow's pullRequestOpened).
	//
	// What carries it: a replay of the head run moves it with MergeState and Mergeability
	// (classify's replayRun and withJudgement), so a replay never pairs one read's state with
	// another read's time. withJudgement decides on MergeState and not on the stamp: wherever the
	// record holds no state, a replay puts in place of the record's pair the one the replayed run
	// ends with, which is the anchor's pair as the run's steps leave it, a head step among them
	// clearing it (advance). So a stamp held beside no state can go with no head move of the record
	// and no reopen. A run anchored before migration 20261112070503 holds a state with no stamp,
	// and a replay gives that pair back as it is.
	//
	// What the zero time means, after any of those: the record holds no read time for its head.
	// Beside a recorded MergeState it is a state whose read time the record does not hold, a row
	// written before migration 20261112070503 or a pair a replay gave back from an anchor that
	// predates it; beside MergeState's "" the record holds no read of its head at all. Neither says
	// when GitHub was last asked.
	StateReadAt time.Time
	// SentRead is the read of the pull request sent latest whose answer named the head this record
	// stands at, by the moment the reader sent it, nil where no read that says when it was sent has
	// answered for this head. GitHub answers a request at some moment after it is sent, so a read sent
	// after a moment shows where the pull request stood after it; StateReadAt cannot show that, since
	// an answer that comes after a moment can be to a request sent before it. The testing move takes
	// it as the proof that the pull request left the head the tester tested (workflowcore.PullSentAt).
	//
	// Who writes it: the mergeability fact (workflow's mergeability), from its SentAt, where the read
	// is not dropped and its send is later than the one held for this head; a fact with no send time
	// leaves it as it is. It names its head, so a move of the head needs to clear nothing: a SentRead
	// of another head than HeadSHA is no read of this one. Stored as the jsonb of
	// pull_requests.sent_read (migration 20261223191225), null for nil.
	SentRead *SentRead
	// ConflictingHead is the head the daemon last judged conflicting with its base, written only
	// when a conflict is confirmed: a second CONFLICTING read of this head and the same base branch,
	// made at least a minute after the first read (ConflictRead below), in workflow's
	// mergeability. A read that finds the same head mergeable clears it, and so does the record of
	// the pull request's merge (workflow's markMerged), since a merged pull request merges nothing
	// more; a read of MergeabilityUnknown, GitHub's answer for a head sitting in the merge queue,
	// neither writes nor clears it. "" means no head is held conflicting.
	//
	// Mergeability cannot carry this fact, because GitHub can answer UNKNOWN after the daemon
	// confirms a conflict. A recorded conflict alone does not exempt a move from any counter.
	ConflictingHead string
	// ConflictRead is a first read of the record's head that found it conflicting with its base,
	// which no second read has confirmed or released yet (dispatch://INFRA-4374 R2), nil while the
	// record holds none. GitHub computes mergeability in a background job and can answer
	// CONFLICTING about a base it has not caught up with, so one read acts on nothing: the daemon
	// acts on a conflict only once a second CONFLICTING read of the same head and the same base
	// branch, made at least a minute after the first (ConflictRead.At), confirms it.
	//
	// Who writes and clears it: workflow's mergeability. A CONFLICTING read that finds no first
	// read of its head and base branch writes one, queues the conflict_confirm read that asks
	// GitHub again once the minute has passed, and acts on nothing: ConflictingHead above is
	// written only at the confirmation. A MERGEABLE read, from any reader, clears it, and so does
	// the confirmation, which hands the conflict to ConflictingHead and the act on it (R0). An
	// UNKNOWN read leaves it as it is, as it leaves ConflictingHead; when the conflict_confirm
	// row's last read still answers UNKNOWN, the fact that row applies
	// (intake.ConflictConfirmDone) clears it, but only while it is that row's first read, of the
	// row's head and made at the row's time (ConflictConfirm.FirstReadAt): a row of a first read
	// already released leaves a newer first read of the same head standing. After any of these
	// clears the next CONFLICTING read is a first read again. A read made before the one the record
	// holds (StateReadAt above) neither writes, confirms nor clears it: it is dropped whole with its
	// time, as one about a head the record has moved past is, so a MERGEABLE answer read before the
	// first read and applied after it leaves the first read standing. A merge also clears it
	// (workflow's markMerged), since a completed merge needs no confirmation.
	//
	// Who reads it: mergeability, to tell a confirming read from a first one; workflow's
	// conflictConfirmDone, which releases it only while it is the row's own first read; the
	// conflict_confirm row's executor in internal/daemon, which finishes without a read once the
	// record no longer holds the row's first read, of its head and made at its time; the daemon's
	// read of a CONFLICTING answer (readMergeabilityAnswer), which asks GitHub for the head's
	// checks while it stands; classify.FirstConflictReadWaits, so an approval of the head waits for
	// the second read (MergeOutcomeOf) and a settlement of the head's checks owes a read
	// (workflow's settlementRedecidesConflict); the workflow core, which loads its head
	// (corerun/workflowcore) for the same wait; and the log line of the read that releases it,
	// which names both reads.
	//
	// It is GitHub's answer about a head and a base, as ConflictingHead is, not the issue's run's,
	// so a new generation keeps it (Store.ClearGeneration). It is no part of a head run's
	// judgement (Judgement), so a replay of the run leaves it as it is (classify's replayRun and
	// withJudgement), and so does a move of the head (classify's advance): it names its own head,
	// and a read of another head confirms nothing of it.
	ConflictRead *ConflictRead
	// MergeForward is the daemon's ask that a role merge the base forward onto a head whose
	// conflict was confirmed and acted on (dispatch://INFRA-4374 R1), nil while none stands: the
	// agent of the task's implementation step (the implementer of the default steps) before
	// merging, and the merger in merging. The issue keeps its phase, and the ask is a message on the
	// role's own topic rather than a phase start: it names the head and the base branch of the
	// conflict, the role asked, the phase the issue stood in and stays in, why the act was needed,
	// when it was asked, and, once a new head arrives, that head (MergeForward.Landed). It also keeps
	// every merge forward that landed before it in the same stretch of work (MergeForward.Earlier).
	//
	// Who writes it: Engine.mergeForward, in the transaction that queues the merge_forward rows,
	// and pullRequestSynchronized, which sets Landed on the first head that moves off
	// MergeForward.Head. An ask that replaces the one the record holds - of a new head whose
	// conflict was confirmed, or of the same head asked again on a phase entry - carries that
	// ask's Earlier, and the ask itself, its head and the head that landed, once it landed.
	// What clears it: a move into the task's implementation step (workflow's
	// mergeForwardOnEntry), a move into awaiting_children, the issue
	// leaving the workflow, and a new generation (Store.ClearGeneration), since it is an ask of the
	// run before. That ends the stretch of work, Earlier with it.
	//
	// Who reads it: Engine.mergeForward, which asks once for each head, so a later confirmed
	// conflict or a transition at the head it names sends nothing (an ask made at the task's
	// implementation step (MergeForward.Own) covers that step only); the merge_forward row's
	// executor in internal/daemon, which finishes undelivered once the record's ask no longer names
	// the row's head; the workflow core's report (mergedForwardRefusal), which refuses a completion at MergeForward.Head once the
	// record's head has moved off it, or at the head of any merge forward of Earlier the record's
	// head is not (HANDOFF_HEAD_MERGED_FORWARD); and the merger's start task, which names the landed
	// head as the head to merge as MergedHeadApproval says, while the pull request is open.
	//
	// It is no part of a head run's judgement (Judgement), so a replay of the run and a move of
	// the head leave it as it is (classify's replayRun, withJudgement and advance): the arrival of
	// a new head is what Landed records, not a reason to drop the ask.
	MergeForward *MergeForward
	// ForwardRead is the newest forward-merge observation of the pull request and its one Dispatch
	// answer, nil while none was observed in this stretch of work. It is independent of the
	// merge-forward ask: making, replacing, withdrawing or landing an ask never changes it,
	// and recording a read or its answer never changes the ask.
	//
	// Who writes it: Engine.readForwardMerge, after a synchronize or changed-head reopen in
	// merging, which replaces the observation with a new identity even at a previously observed
	// head; Engine.ReadForward, the read a pass of the task waits for (ForwardMergeRead.Carry, the
	// workflow core's read_forward), in any phase, unless the pull request already holds an
	// observation of the same pair that Dispatch decided, or one still pending whose outbox row has
	// not finished; and Engine.forwardMergeComputed, which records its answer and
	// frozen Clean verdict once, only while its generation, task, repository, number, base, head
	// and identity still match, the tree does not linger, and the issue still stands in merging
	// or the read is a Carry read.
	// What clears it: any transition into implementing (dropMergeForward), a move into
	// awaiting_children, the issue leaving the workflow (clearMergeForward), and a new generation
	// (Store.ClearGeneration), which end the stretch of work. A close and same-head reopen keep it.
	//
	// Who reads it: workflow's ForwardMergeReadAt, the outbox executor's fence before a read;
	// Engine.forwardMergeComputed, which applies the same fence before recording the answer; and
	// the workflow core's loader, which gives a read answer to the core as the task's Forward
	// (a pass stands across merges of main). No observation moves a phase, starts a role
	// or sends a message by itself; the core's settle reads the answer.
	ForwardRead *ForwardRead
	// ConflictNotice is the delivery state of the notice of a confirmed conflict that no merge
	// forward covers (workflow's tellConfirmedConflict), nil while no notice was assigned. It
	// names the head and the issue generation it is of, and stands for that head and generation
	// alone. A new issue generation leaves it ineligible.
	//
	// tellConfirmedConflict queues the first row and ConflictNoticeEnded records delivery.
	// putPullRequest clears it when the final head moves. A MERGEABLE read clears it if undelivered.
	// A merge clears it with the conflict it tells of (workflow's markMerged), since a merged pull
	// request merges nothing more. Reopening the same head keeps only a delivered assignment.
	// Who reads it: those two; the row's executor, whose fence delivers a row only to the owner it
	// names (workflow's ConflictNoticeAt); and the ready of a launch of that owner's claim
	// (workflow's conflictNoticesAtLaunch).
	ConflictNotice *ConflictNoticeState
	// MergeSHA is the merge commit GitHub reported for the pull request, which the production
	// check's agent looks for in production: empty until the merge, and for a pull request merged
	// before the column existed. Nothing fills it later — no compare is left to — so the check's
	// task says the commit is unknown and the agent reads it from GitHub (workflow.checkTask).
	MergeSHA string
	// MergedAt is GitHub's merge time, not the time the daemon received the observation.
	// It is zero when no merge time has been recorded.
	MergedAt time.Time
	// MergedIntoIssueBase records whether the merge went into a base that holds no merge of the
	// issue (workflow's Engine.OtherIssueBase): another Legion issue's branch, whether or not that
	// issue had a pull request then, or any join branch, the issue's own among them.
	// It is decided when the merge is recorded, not from the base's later state.
	MergedIntoIssueBase bool
	// MergedAsOwn records whether the merge was its task's own merge: the pull request was its
	// task's own pull request when its merge was recorded (workflow's ownOfTask, read over the row
	// written merged) and did not merge into another issue's branch or a join branch
	// (IssueMerged), so for the task that merges it is the issue's merge. Like MergedIntoIssueBase
	// it is decided when the merge is recorded, not from the rows recorded later: such a row stays
	// its task's own pull request, whatever base a pull request of its branch that opens or reopens
	// after it targets (pickOwnRow). It is false on every other row: one not merged, a merge into
	// another issue's branch or a join branch, and the merge of another pull request of the branch
	// while the task's own stood open.
	// The migration that adds it (20261204192929) sets it on each merge the release before
	// recorded, but a merge into another issue's branch: that release kept one row of a branch, its
	// task's pull request, and took each such merge as its task's own.
	MergedAsOwn bool
}

// ChangedAfter says whether GitHub changed pr after other, the order an issue's pull requests are
// read newest first by where the record keeps no moment of its own: pr's HeadUpdatedAt is the later
// (a pull request with none the oldest), or, at the same moment, pr's number is the higher.
func (pr *PullRequest) ChangedAfter(other *PullRequest) bool {
	return pr.HeadUpdatedAt.After(other.HeadUpdatedAt) || pr.HeadUpdatedAt.Equal(other.HeadUpdatedAt) && pr.Number > other.Number
}

// MergeMadeAt is the time by which the merges of an issue's set are ordered (CompareMergeTimes):
// GitHub's merge time (MergedAt), which a merge event and a read of a link carry alike, and for a
// row that holds none, one an earlier release's read of a link wrote, the moment GitHub last
// changed the pull request as the record holds it (HeadUpdatedAt); zero where it holds neither.
// This legacy fallback orders merges only: workflow's madeInRun places a merge in a run by
// MergedAt alone, since the head's last update gives no merge time.
func MergeMadeAt(pr *PullRequest) time.Time {
	if pr.MergedAt.IsZero() {
		return pr.HeadUpdatedAt
	}
	return pr.MergedAt
}

// CompareMergeTimes orders the merges of two pull requests of an issue's set by the moments GitHub
// made them (MergeMadeAt), the one rule of the newest merge of the set (dispatch://INFRA-5910 D6):
// negative where a merged before b, positive where a merged after b, and 0 at one moment, which
// each reader breaks by a rule of its own and only then. The move into verifying takes by it the
// merge it writes as the issue's merge snapshot (workflow's newestMergeOfRun), a tie going to the
// merge the daemon applied last, and a clear the merge it keeps as the issue's snapshot
// (clearedMerge), a tie going to the task's own pull request.
func CompareMergeTimes(a, b *PullRequest) int {
	return MergeMadeAt(a).Compare(MergeMadeAt(b))
}

// MergeSnapshot is the merge p records as a merged row, in the merge snapshot's fields (Merge):
// its number, its final head, its merge commit, its base, its repository and GitHub's merged_at,
// each empty where the row names none.
func (p PullRequest) MergeSnapshot() Merge {
	return Merge{Number: p.Number, Head: p.HeadSHA, SHA: p.MergeSHA, Base: p.Base, Repo: p.Repo, MergedAt: p.MergedAt}
}

// SentRead is a read of a pull request by when it was sent: GitHub answered Head as the pull
// request's head to a request the daemon sent at At (PullRequest.SentRead).
type SentRead struct {
	Head string    `json:"head"`
	At   time.Time `json:"at"`
}

// PullRequestState is whether a pull request is open, merged, or closed unmerged.
type PullRequestState string

const (
	PullRequestOpen   PullRequestState = "open"
	PullRequestMerged PullRequestState = "merged"
	PullRequestClosed PullRequestState = "closed"
)

// LetsImplementationMove reports whether pr lets an issue's implementation move on
// (implementationMoveStates), which a merge into another issue's branch or a join branch never
// does. It is nil-safe: no pull request recorded lets nothing move.
func LetsImplementationMove(pr *PullRequest) bool {
	return pr != nil && slices.Contains(implementationMoveStates, pr.State) && !pr.MergedIntoIssueBase
}

// IssueMerged reports whether pr records the issue's own merge: merged, and not into another
// issue's branch or a join branch (MergedIntoIssueBase), which is no merge of the issue. It is
// nil-safe: no pull request recorded is no merge. Every reader of a recorded PullRequest that asks
// whether the issue's work merged asks it. Three readers hold no PullRequest and spell the same
// rule over their own fields: the merge evidence over a MergeEvidencePullRequest's State and
// MergedIntoIssueBase (mergeEvidenceOf), and the store over the state and merged_into_issue_base
// columns it scans of a row (Postgres.PutPullRequest, clearPullRequests).
func IssueMerged(pr *PullRequest) bool {
	return pr != nil && pr.State == PullRequestMerged && !pr.MergedIntoIssueBase
}

// MergedIntoIssueBranch reports whether pr records a merge into another Legion issue's branch or a
// join branch (MergedIntoIssueBase): merged, but no merge of the issue (IssueMerged). It is
// nil-safe: no pull request recorded is no such merge. A retro of such an issue sends its findings
// to the tree's root architect, since the issue never reaches a next change, and the two readers
// that say so ask it: the task of the retro beside the merge (workflow's handRetroTask) and the
// report of a start in retro (workflow's startReport).
func MergedIntoIssueBranch(pr *PullRequest) bool {
	return pr != nil && pr.State == PullRequestMerged && pr.MergedIntoIssueBase
}

// MergedInMerging is whether the issue stands in merging (at) with pr, its pull request, merged:
// the fact that finishes merging, by the rule workflow.PhaseFinished applies, since the merger
// merges and the merge then moves the issue on to verifying (workflow's closeMerged), where its
// close waits for its checks and for the issues beneath it; a merge into another issue's branch or
// a join branch (PullRequest.MergedIntoIssueBase) moves nothing, and still leaves the merger
// nothing to merge. A
// merger in merging owes nothing once it holds (PhaseOwed), and owes the merge while the pull
// request is not merged. A pull request the record does not hold (nil) is not merged.
func MergedInMerging(pr *PullRequest, at phase.Phase) bool {
	return at == phase.Merging && pr != nil && pr.State == PullRequestMerged
}

// Mergeability is GitHub's lazily computed verdict for whether a pull request's head can be merged
// into its base without a conflict, decoded from GitHub's nullable `mergeable` field
// (daemon.readIssuePullRequest). "" (the zero value) means the record holds no verdict for its
// head; PullRequest.StateReadAt's doc says when that is.
type Mergeability string

const (
	MergeabilityUnknown     Mergeability = "UNKNOWN"
	MergeabilityMergeable   Mergeability = "MERGEABLE"
	MergeabilityConflicting Mergeability = "CONFLICTING"
)

// MergeState is GitHub's merge state for a pull request's head, read from `mergeable_state` on
// GitHub's /pulls/{number} answer (daemon.readIssuePullRequest). It is kept in GitHub's own
// lowercase spelling rather than one of the daemon's: the state is GitHub's judgement, weighing the
// repository's required checks and reviews, and the daemon only records what it read. "" (the zero
// value) means the record holds no merge state for its head; PullRequest.StateReadAt's doc says
// what that means beside a read time and beside none.
type MergeState string

// The eight states GitHub spells in `mergeable_state`: clean, which GitHub would merge now;
// unstable, where a check that the repository does not require failed; has_hooks, clean on a
// repository whose pre-receive hooks run on the merge; blocked, held by a check or review the
// repository requires; dirty, conflicting with the base; behind, whose base requires the head be
// up to date and it is not; draft; and unknown, which GitHub answers while it is still computing
// the merge.
const (
	MergeStateUnread   MergeState = ""
	MergeStateClean    MergeState = "clean"
	MergeStateUnstable MergeState = "unstable"
	MergeStateHasHooks MergeState = "has_hooks"
	MergeStateBlocked  MergeState = "blocked"
	MergeStateDirty    MergeState = "dirty"
	MergeStateBehind   MergeState = "behind"
	MergeStateDraft    MergeState = "draft"
	MergeStateUnknown  MergeState = "unknown"
)

// Mergeable says whether this is a merge state the issue may advance on. The spec's R1 reads:
// "Mergeable means GitHub's merge state for the head is CLEAN, UNSTABLE (only checks the
// repository does not require failed) or HAS_HOOKS" (dispatch://INFRA-714/spec). unstable counts
// because the only thing it says failed is a check the repository does not require, which is no
// reason to hold the work; has_hooks counts because it is clean on a repository whose pre-receive
// hooks run on the merge. blocked does not count: GitHub holds the head on a check or a review
// the repository itself requires, and GitHub weighs those rules, so this judgement reads no
// rulesets of the daemon's own. The daemon reads the base's rules for its required checks only on
// a read that finds the head conflicting with its base (BaseRules), which R0 decides a confirmed
// conflict on (dispatch://INFRA-4374 R0), not whether a head may advance. dirty, behind, draft and
// unknown are not states GitHub would merge from either.
func (m MergeState) Mergeable() bool {
	return m == MergeStateClean || m == MergeStateUnstable || m == MergeStateHasHooks
}

// HeadChecks reports whether the merge-state read found any running contexts on the exact head.
// Its zero value means unread.
type HeadChecks string

// A required check nobody has reported is not running; GitHub can still refuse the merge.
const (
	HeadChecksUnread    HeadChecks = ""
	HeadChecksRunning   HeadChecks = "running"
	HeadChecksConcluded HeadChecks = "concluded"
)

// PullRequestLink is one link of an issue to a pull request, the daemon's copy of a link Dispatch
// holds on the issue (its external_links) whose URL names a pull request,
// https://github.com/<owner>/<name>/pull/<number>. Dispatch is the source: each event of the issue
// that carries its links, and the boot's read, replace the issue's links whole
// (Store.ReplacePullRequestLinks). The store keeps the links in pull_request_links (migration
// 20261204192929), keyed by Repo and Number, the repository compared without case, since Dispatch
// lets one URL link one issue alone, so a pull request is linked by one issue at most.
//
// Refused is why the daemon took the link into no set of pull requests, "" (LinkRefusedNone) for a
// link it took (LinkRefusal). ToldAt is when a notice to the issue's architect named the link, nil
// while none did, so each link is told once. ClearedRead is whether a read of the link recorded
// nothing of its pull request, which GitHub showed merged or closed, as no part of the issue's run
// (the workflow's pullRequestLinkRead): the read a clear of the issue's generation queued (the
// workflow's rereadLinks) that found the pull request as the clear left it (dispatch://INFRA-5910
// D3), or a read of a pull request GitHub merged or closed before the run began (D6). The link is
// read, and, while the record holds no row of its pull request, holds nothing of the issue's close
// (the workflow's setHolds). No later read of a link so marked, the boot's or a link change's,
// records its pull request while GitHub shows it merged or closed; the first read that finds it
// open records it, and the mark weighs nothing while the record holds that row. A link that stays
// across a replacement keeps all three, and a link removed and added again is a new link, written
// with no mark; a new generation of the issue, and a next change, clear ToldAt and ClearedRead and
// keep the link (Store.ClearGeneration, Store.ClearChangeGeneration), since the links are
// Dispatch's and outlive a run, and the read the clear queues is owed until it lands.
type PullRequestLink struct {
	Issue       string
	Repo        string
	Number      int
	Refused     LinkRefusal
	ToldAt      *time.Time
	ClearedRead bool
}

// LinkWithRow is a link (PullRequestLink) with what the record's row of its pull request, of the
// link's issue, says of it: RowRepo, the repository as that row spells it, which is GitHub's own,
// and RowBranch, its head branch; each is "" where the record holds no row of that pull request for
// that issue.
type LinkWithRow struct {
	PullRequestLink
	RowRepo, RowBranch string
}

// LinkRefusal is why the daemon took a link of an issue to a pull request into no set
// (PullRequestLink.Refused), "" (LinkRefusedNone) for a link it took. The column's check names the
// same values.
type LinkRefusal string

// The refusals of a link: none for a link the daemon took; the pull request's head is in a fork,
// which is in no set (D2); the record holds the pull request for another issue, whose row stays
// with its issue; its repository fails the checks the daemon makes of a recorded repository; and
// GitHub answered 404 for it. A link refused as unserved or unreadable is read again at each boot
// and at each change of the issue's links.
const (
	LinkRefusedNone       LinkRefusal = ""
	LinkRefusedFork       LinkRefusal = "fork"
	LinkRefusedOtherIssue LinkRefusal = "other-issue"
	LinkRefusedUnserved   LinkRefusal = "unserved"
	LinkRefusedUnreadable LinkRefusal = "unreadable"
)

// OutOfSet says whether r takes its link's pull request into no set of pull requests, a fork's or
// another issue's: such a link holds no close, names no repository the daemon works, and stays
// refused whatever a read of it shows.
func (r LinkRefusal) OutOfSet() bool {
	return r == LinkRefusedFork || r == LinkRefusedOtherIssue
}

// HoldsClose says whether r holds the close of its link's issue, a refusal whose pull request Legion
// cannot read or see merge, unserved or unreadable: such a link is read again at each boot and at
// each change of the issue's links.
func (r LinkRefusal) HoldsClose() bool {
	return r == LinkRefusedUnserved || r == LinkRefusedUnreadable
}
