package record

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/stateevent"
)

const maxInt64 = uint64(^uint64(0) >> 1)

// builtSQL holds SQL built once at init. The linker's -X cannot set a variable of this defined
// string type (the link fails), so no build flag can change these texts.
type builtSQL string

// Postgres implements Store exclusively through caller-owned pgx transactions. It has no pool:
// opening, committing, and retrying a transaction belong to the layer that owns its boundary.
type Postgres struct {
	// state is what PublishState turned the state events on with, nil until the daemon turns them
	// on. While it is nil the issue and slot writes PublishState lists queue no state change, and
	// QueueAdmissionBlock refuses a block. It gates neither EnqueueStateChange, which the claim
	// writes of internal/store call under their own switch (store.Store.PublishState), nor Enqueue,
	// which takes each run's boot row before this switch is on (internal/daemon's queueStateBoot).
	state atomic.Pointer[statePublication]
}

// statePublication is what PublishState turns the state events on with: the id of the daemon run
// every state row carries, and the call each of the writes PublishState lists makes once it has
// queued a state row (queueStateChange, QueueAdmissionBlock).
type statePublication struct {
	run    string
	queued func(ctx context.Context)
}

var _ Store = (*Postgres)(nil)

// NewStore returns the Postgres record implementation, with its state events off (PublishState).
func NewStore() *Postgres { return &Postgres{} }

// PublishState turns the state events on: from this call on, each write of an issue or a slot that
// moves what Dispatch observes of it — the issue's phase, tree, waitingOn or step role (PutIssue,
// IssueObservation, scanObservedIssue), its slot's index (PutSlot, ReleaseSlot,
// ReleaseSlotForWait, ReleaseTreeSlots) —
// queues one state_change row for each issue it moved, naming each field of it the write moved, in
// the write's own transaction, so the change and its event commit together or not at all, and a
// write of the admission block that moves it queues its state_admission row (QueueAdmissionBlock).
// Each row carries run, the id of the daemon run that wrote it, which a row that names none is
// refused for (StateChange). Only a daemon with a workflow turns the events on (internal/daemon's
// run says why); every other store queues none.
//
// Each of these writes calls queued with its own context once for each state row it queued, inside
// its transaction and once the row is queued, and a write that queued none calls nothing: the
// store knows nothing of the lanes, and the daemon wakes the project's state lane from there once
// the transaction commits (its commit hooks, store.OnCommit). A nil queued calls nothing.
func (s *Postgres) PublishState(run string, queued func(ctx context.Context)) {
	if queued == nil {
		queued = func(context.Context) {}
	}
	s.state.Store(&statePublication{run: run, queued: queued})
}

// StatePublished says whether the state events are on (PublishState). A writer whose event costs a
// judgement of its own before its statement, the admission pass's block (QueueAdmissionBlock),
// reads it first, so that with the events off it judges nothing.
func (s *Postgres) StatePublished() bool { return s.state.Load() != nil }

// judgedTables is every table an admission judgement reads (blockers.JudgeLine over
// ReadLineFacts): the issue records with the moment each hold began (issue_holds, Hold.Since),
// the slots with the moment each holder's wait began (slot_waits, Slot.WaitsSince), the tree
// lifecycles, the design gates, the outbox rows of the starts owed (OwedStarts), the Dispatch
// mirror with its claims (DispatchIssuesOf, DispatchChildren), the plan rows each issue's
// record reads its running steps from (issueColumns' last column, pods.RunningColumn,
// Issue.Running), and the delivery rank state the line is ordered by (RankState).
// TestAnAdmissionJudgementReadsOnlyTheJudgedTables holds a judgement's reads to this list.
var judgedTables = []string{"issues", "issue_holds", "slots", "slot_waits", "tree_lifecycles", "design_gates", "outbox",
	"dispatch_issues", "dispatch_claims", "issue_plans", "plan_tasks", "plan_steps", "admission_rank"}

// JudgedWrites is how many rows tx has inserted, updated or deleted so far in the tables an
// admission judgement reads (judgedTables), as Postgres counts the current transaction's own
// writes (pg_stat_get_xact_tuples_inserted and its two siblings, which include the writes of the
// open subtransactions). ok is false when Postgres keeps no such counts (track_counts off), and
// count is then 0 and says nothing. Two counts in one transaction that are both ok and equal say
// that no row any judgement reads was written between them, whichever code wrote it, so a
// judgement made over reads taken at the first stands at the second (admit's finalJudgement).
func (s *Postgres) JudgedWrites(ctx context.Context, tx pgx.Tx) (count int64, ok bool, err error) {
	if err = tx.QueryRow(ctx, `select current_setting('track_counts')::boolean,
			coalesce(sum(pg_stat_get_xact_tuples_inserted(t) + pg_stat_get_xact_tuples_updated(t) + pg_stat_get_xact_tuples_deleted(t)), 0)::bigint
		from unnest($1::regclass[]) as t`, judgedTables).Scan(&ok, &count); err != nil {
		return 0, false, fmt.Errorf("count the rows this transaction wrote to what an admission judgement reads: %w", err)
	}
	if !ok {
		return 0, false, nil
	}
	return count, true, nil
}

func (s *Postgres) MarkProcessed(ctx context.Context, tx pgx.Tx, source, eventID string) (bool, error) {
	tag, err := tx.Exec(ctx, `insert into processed_events (source, event_id) values ($1, $2)
		on conflict (source, event_id) do nothing`, source, eventID)
	if err != nil {
		return false, fmt.Errorf("mark %s event %s processed: %w", source, eventID, err)
	}
	return tag.RowsAffected() == 1, nil
}

// ForgetProcessed removes the processed-events row of one fact, so the same fact id applies again
// when it is sent anew. ApplyFact uses it for a refused production check report — the report of
// a look is one fact id, and a refusal of it must not stand as the answer to the implementer's
// next report of that same look (dispatch://INFRA-714/spec R12) — and for a fact a handler left
// unspent (intake.Result.Unspent).
func (s *Postgres) ForgetProcessed(ctx context.Context, tx pgx.Tx, source, eventID string) error {
	if _, err := tx.Exec(ctx, "delete from processed_events where source = $1 and event_id = $2", source, eventID); err != nil {
		return fmt.Errorf("forget processed event %s/%s: %w", source, eventID, err)
	}
	return nil
}

func (s *Postgres) Processed(ctx context.Context, tx pgx.Tx, source, eventID string) (bool, error) {
	var marked bool
	if err := tx.QueryRow(ctx, "select exists (select 1 from processed_events where source = $1 and event_id = $2)",
		source, eventID).Scan(&marked); err != nil {
		return false, fmt.Errorf("read whether %s event %s is processed: %w", source, eventID, err)
	}
	return marked, nil
}

// issueColumns reads an empty ancestry as NULL, so a record with none scans as a nil Ancestry, as
// it was written, and so an empty list of the children a wait was on, and a NULL view_of as "", an
// issue that is a view on no ancestor; and it reads the priority column as it stands, Dispatch's
// own level (0 for P0 to 3 for P3, null for none), which scanIssue reads through
// DispatchPriority, and the resolved priority beside it the same way, with resolved_known and
// priority_from (Issue.Resolved). It reads what it records of the document the act that answered
// a wait was of (Awaiting.AnsweredDocument: awaiting_answered_version, awaiting_answered_artifact
// and awaiting_answered_step) only beside the answer it was written with, the one fence
// awaiting_answered_document_at = awaiting_answered_at: a daemon of an earlier release writes a
// later answer and leaves the four columns as they were, and that answer then reads as one with
// no document (PutIssue). It reads claim_left, the entry of the newest claim release that left the
// issue's claim (RecordClaimLeft), as the JSON it stores, null for none, and
// branch_started_generation, the newest generation whose start of the working copy at the issue's
// branch has run (MarkBranchStarted), as it stands, observed_step_role, the step role the issue's
// last write recorded (Issue.ObservedStepRole), as it stands, and tree_generation, the tree's run
// (Issue.TreeGeneration). The four issues.memory_*
// columns are no part of it: what a unit was drawn is an assignment row of its own (AssignmentsOf,
// AssignmentsFor), and nothing this release's daemon runs reads the columns but the back-fill of
// 20261111045636_experiment_assignments. The merge snapshot reads as the empty Merge where none
// stands. Its second-last column is the time the issue's hold began (Hold.Since), read off
// issue_holds, which only the engine's four moves into held write (MarkHoldBegan: a failed claim's
// hold, the stop of a task, a parent's hold before its retro and the move of a task that leaves the
// issue held for another task's hold); scanIssue keeps it for a held issue alone, so the lookup
// runs for a held issue alone too. Its last column is no column of issues: it is the read of the
// issue's running steps from the plan rows of its generation (pods.RunningColumn), one row for each
// task whose step runs, which scanIssue reads as Issue.Running. So issueColumns is no constant, and
// each statement that selects it is a package variable built once (issueByKeySQL and those beside
// each reader below), never text built again at every call.
var issueColumns = builtSQL(`key, tree, project, title, parent, phase, generation, status, rank, handed_over, taken_back, linger_until, held_from, last_dispatch_seq, coalesce(hold_reason, ''), dispatch_status, repo, default_branch, github_repo, repo_before, repo_corrected_at, repo_change_pending, repo_change_reason, awaiting_ask, awaiting_gate_version, coalesce(awaiting_artifact, ''), awaiting_answered_at, coalesce(awaiting_answered_by, ''), coalesce(awaiting_answered_detail, ''), coalesce(awaiting_answered_document_at = awaiting_answered_at, false), coalesce(awaiting_answered_version, 0), coalesce(awaiting_answered_artifact, ''), coalesce(awaiting_answered_step, ''), awaiting_since_seq, awaiting_since, handout_seq, coalesce(declared_seq, 0), declared_at, nullif(ancestry, '{}'), handed_over_from, coalesce(told_parent, ''), moved_at, tree_stalled_told_at, released_for_wait_at, coalesce(view_of, ''), children_wait_start, children_wait_task, children_wait_reason, children_wait_since, nullif(children_wait_children, '{}'), children_waited_at, members_owed, priority, resolved_known, resolved_priority, priority_from, ` +
	`coalesce(merge_number, 0), coalesce(merge_head, ''), coalesce(merge_sha, ''), coalesce(merge_base, ''), coalesce(merge_repo, ''), merged_at, ` +
	`close_wait_since, close_wait, closed_on_checks_at, coalesce(next_change, 0), coalesce(next_change_follows, 0), coalesce(next_change_follows_repo, ''), coalesce(next_change_start_number, 0), coalesce(next_change_start_base, ''), coalesce(next_change_start_head, ''), branch_started_generation, next_changes, merger_completion_owed, standing_told_at, coalesce(observed_step_role, ''), tree_generation, readmitted_generation, readmitted_seq, children_wait_readmission, claim_left, ` +
	`slot_binding_tree, slot_binding_generation, slot_binding_task, slot_binding_pr, slot_binding_entry, ` +
	`slot_binding_head, slot_binding_at, slot_binding_owed, ` +
	`case when held_from is not null then (select held_at from issue_holds where issue_holds.issue = issues.key) end, ` +
	pods.RunningColumn("issues.key", "issues.generation"))

var issueByKeySQL builtSQL = "select " + issueColumns + " from issues where key = $1"

var issuesSQL builtSQL = "select " + issueColumns + " from issues order by key"

var liveIssuesSQL builtSQL = "select " + issueColumns + ` from issues
		where project = $1 and (phase <> 'done' or status = 'todo')
		union all select ` + issueColumns + ` from issues
		where project = $1 and phase = 'done' and status <> 'todo' and key in (select issue from slots)
		order by key`

var issuesOfSQL builtSQL = "select " + issueColumns + " from issues where project = $1 and key = any($2) order by key"

var issuesByKeySQL builtSQL = "select " + issueColumns + " from issues where key = any($1) order by key"

var ancestorsOfSQL builtSQL = `with recursive chain as (
			select key, parent from issues where project = $1 and key = any($2)
			union
			select above.key, above.parent from issues above
				join chain on above.key = chain.parent and above.project = $1
		)
		select ` + issueColumns + ` from issues where project = $1 and key in (select key from chain) order by key`

var queuedRootsUnderSQL builtSQL = "select " + issueColumns + ` from issues
		where status = 'todo' and handed_over and key = tree and $1 = any(ancestry)
		order by key`

var slottedIssuesSQL builtSQL = `select ` + issueColumns + ` from issues
		join (select index, issue from slots) slot (slot_index, slot_issue) on slot.slot_issue = issues.key
		where issues.project = $1 order by slot.slot_index, slot.slot_issue`

// putIssueSQL is PutIssue's upsert of an issue, returning what Dispatch observes of the row it
// wrote (observedIssueColumns) and the transaction's time.
//
// These columns are named nowhere in the update set, so a copy of the issue read before a
// write of any of them never writes the stored value back: repo, default_branch and
// github_repo; repo_before and repo_corrected_at, which are CorrectIssueRepository's alone;
// repo_change_pending and repo_change_reason, which are NoteIssueRepositoryChange's and which
// CorrectIssueRepository clears; handout_seq, declared_seq and declared_at, which are
// StartHandout's, TakeInThrough's, Declare's and ClearDeclared's alone; moved_at, which is
// MarkIssueMoved's; released_for_wait_at, which is ReleaseSlotForWait's, ClearReleasedForWait's
// and ReleaseTreeSlots's; members_owed, which is OweMembers's and ClearMembersOwed's;
// claim_left, which is RecordClaimLeft's; and branch_started_generation, which is
// MarkBranchStarted's. For the repository that is what lets a correction
// stand: an observation prepared before it carries the old repository and writes none of it,
// so it neither writes over repo_before nor restores a pending change the correction cleared,
// and a correction has a writer of its own, CorrectIssueRepository, beside which this
// release's rename pass writes a configured rename's new name (RenameIssueRepository). For the
// movement it is what keeps it safe, since every write site that marks one holds a copy of the
// issue read before its own fact and records the issue through this statement in that same
// transaction. An insert names moved_at nowhere either, so a newly recorded issue takes the
// column's default, the moment of its own write, and tree_stalled_told_at, which is
// MarkTreeStalledTold's alone, is named in neither half, so a root recorded again carries the
// stall it was already told about with it. claim_left is named in neither half either: a claim
// release runs on a lane of its own, so a copy read before it wrote its entry would write the
// entry away, and a copy that carries an older entry would write that one back. Nor is
// branch_started_generation, for the same reason: the supervisor marks a start at the branch
// on the claim's own lane (MarkBranchStarted), so a newly recorded issue takes the column's
// default, 0, and a copy read before the mark never writes it away. The four
// memory_* columns are named here no more than they are on Issue, which no longer carries
// them: nothing writes those columns from this release on, since what a unit was drawn is an
// assignment row of its own now (PutAssignments), and nothing this release's daemon runs reads
// them but the back-fill of 20261111045636_experiment_assignments, and the copy by hand an
// operator runs on a roll forward (docs/kubernetes.md), so an update this statement makes
// leaves them at whatever the draw before this release left, and a row it inserts takes the
// columns' defaults. The slot binding is also named in neither half: only the approval and the
// end or carry of its task can write its identity, and no PutIssue can put back an owed mark
// already cleared.
//
// ready_pending_version and ready_pending_step are neither written nor read: READY is gone,
// and the columns are left as the rows hold them so a rollback to a daemon that still reads
// them finds its data. awaiting_slot_notice_at is named nowhere because the column is gone
// with the notice it marked (20261109060737_drop_awaiting_slot_notice): a root keeps its row
// through its wait, so no architect is ever told a slot has freed under it. view_of is the
// record's like every column above it, written whole by both halves, so a registration that
// finds no ancestor to be a view on writes the view away.
//
// The merge snapshot (merge_number, merge_head, merge_sha, merge_base, merge_repo, merged_at)
// is PutMergeSnapshot's alone, save the missing fields of one pull request's snapshot, which
// CompleteMergeSnapshot fills, so neither
// half names it: a whole new record of a merged issue, a re-entered child's among them, keeps its
// merge, which stands on the issue's own row and scanIssue reads into Issue.Merge. The wait's
// columns (close_wait_since to standing_told_at) are
// the record's own, written whole from the copy as every other field is, and so is
// next_change_follows_repo, the repository of the merge the newest next change follows beside
// next_change_follows (Issue.NextChangeFollowsRepo), the insert's value $59. The merge that
// change starts its branch from, next_change_start_number, _base and _head
// (Issue.NextChangeStart), is written by the insert alone, $60 to $62, none where its number is 0,
// as the insert alone writes tree_generation from the copy: a new row holds nothing another writer
// set. The update names none of the three, so a copy read before a write of them never writes them
// back: workflow's StartNextChange sets them whole through PutNextChangeStart,
// FillNextChangeStartHead fills a missing head on the supervise lane, outside the lock a fact's
// PutIssue holds, and the migration that added them (20261206031656) filled them from the
// snapshot. tree_generation is the
// tree's run (Issue.TreeGeneration): an insert writes the record's ($55), or its generation where
// it gives none, and an update writes it only where the write moves the issue to another tree,
// which takes the issue's generation: a root that a hand-over or an orphan's re-admission made
// starts its tree's run at its own generation, and the tree it left keeps its own. Every other
// update leaves it, so a root's next change, which raises the root's generation, leaves the tree's
// run, and only a rerun of the whole tree raises it (ClearTreeGeneration).
//
// The answered document's three columns (awaiting_answered_version, awaiting_answered_artifact
// and awaiting_answered_step) are written with the answer's own moment beside them
// (awaiting_answered_document_at), because a daemon of an earlier release names none of the
// four columns: its write of a later answer leaves them as they were, and the read
// (issueColumns) takes the document only while that moment is the answer's now standing. A
// zero version and an empty document or step are written as null, as the migration leaves them.
//
// observed_step_role is no value of the issue handed in: where the issue stands at step ($54,
// StandsAt), it is read from the plan rows as they stand when the issue is written
// (pods.StepRoleSQL over the key, $1, and the generation, $7), which a move of the task wrote
// first, and it is empty at every other phase. So each write records in the column the role of
// the step the issue stands at as that write left it.
var putIssueSQL = builtSQL(`insert into issues (key, tree, project, title, parent, phase, generation, status, rank, handed_over, taken_back, linger_until, held_from, last_dispatch_seq, hold_reason, dispatch_status, repo, default_branch, github_repo,
		awaiting_ask, awaiting_gate_version, awaiting_artifact, awaiting_answered_at, awaiting_answered_by, awaiting_answered_detail, awaiting_since_seq, awaiting_since,
		ancestry, handed_over_from, told_parent, awaiting_answered_version, awaiting_answered_document_at, awaiting_answered_artifact, awaiting_answered_step, view_of,
		children_wait_start, children_wait_task, children_wait_reason, children_wait_since, children_wait_children, children_waited_at, priority,
		resolved_known, resolved_priority, priority_from,
		close_wait_since, close_wait, closed_on_checks_at, next_change, next_change_follows, next_changes, merger_completion_owed, standing_told_at, tree_generation,
		observed_step_role, readmitted_generation, readmitted_seq, children_wait_readmission, next_change_follows_repo,
		next_change_start_number, next_change_start_base, next_change_start_head)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, nullif($15::text, ''), $16, $17, $18, $19, $20, $21, $22, $23, nullif($24::text, ''), nullif($25::text, ''), $26, $27,
		coalesce($28::text[], '{}'), $29, nullif($30::text, ''), nullif($31::integer, 0), $32, nullif($33::text, ''), nullif($34::text, ''), nullif($35::text, ''),
		$36, $37, $38, $39, nullif($40::text[], '{}'), $41, $42, $43, $44, $45, $46, $47, $48, nullif($49::bigint, 0), nullif($50::integer, 0), $51, $52, $53,
		coalesce(nullif($55::bigint, 0), $7),
		case when $54::boolean then ` + pods.StepRoleSQL("$1", "$7") + ` else '' end, $56, $57, $58, nullif($59::text, ''),
		nullif($60::integer, 0), case when $60::integer > 0 then nullif($61::text, '') end, case when $60::integer > 0 then nullif($62::text, '') end)
		on conflict (key) do update set tree = excluded.tree, project = excluded.project, title = excluded.title,
		parent = excluded.parent, phase = excluded.phase, generation = excluded.generation,
		status = excluded.status, rank = excluded.rank, handed_over = excluded.handed_over, taken_back = excluded.taken_back,
		linger_until = excluded.linger_until,
		held_from = excluded.held_from, last_dispatch_seq = excluded.last_dispatch_seq,
		hold_reason = excluded.hold_reason, dispatch_status = excluded.dispatch_status,
		awaiting_ask = excluded.awaiting_ask, awaiting_gate_version = excluded.awaiting_gate_version,
		awaiting_artifact = excluded.awaiting_artifact,
		awaiting_answered_at = excluded.awaiting_answered_at, awaiting_answered_by = excluded.awaiting_answered_by,
		awaiting_answered_detail = excluded.awaiting_answered_detail,
		awaiting_answered_version = excluded.awaiting_answered_version, awaiting_answered_document_at = excluded.awaiting_answered_document_at,
		awaiting_answered_artifact = excluded.awaiting_answered_artifact, awaiting_answered_step = excluded.awaiting_answered_step,
		awaiting_since_seq = excluded.awaiting_since_seq, awaiting_since = excluded.awaiting_since,
		ancestry = excluded.ancestry, handed_over_from = excluded.handed_over_from, told_parent = excluded.told_parent,
		view_of = excluded.view_of,
		children_wait_start = excluded.children_wait_start, children_wait_task = excluded.children_wait_task,
		children_wait_reason = excluded.children_wait_reason, children_wait_since = excluded.children_wait_since,
		children_wait_children = excluded.children_wait_children, children_waited_at = excluded.children_waited_at,
		priority = excluded.priority, resolved_known = excluded.resolved_known, resolved_priority = excluded.resolved_priority,
		priority_from = excluded.priority_from,
		close_wait_since = excluded.close_wait_since, close_wait = excluded.close_wait, closed_on_checks_at = excluded.closed_on_checks_at,
		next_change = excluded.next_change, next_change_follows = excluded.next_change_follows,
		next_change_follows_repo = excluded.next_change_follows_repo, next_changes = excluded.next_changes,
		merger_completion_owed = excluded.merger_completion_owed,
		standing_told_at = excluded.standing_told_at,
		tree_generation = case when issues.tree = excluded.tree then issues.tree_generation else excluded.generation end,
		observed_step_role = excluded.observed_step_role,
		readmitted_generation = excluded.readmitted_generation,
		readmitted_seq = excluded.readmitted_seq,
		children_wait_readmission = excluded.children_wait_readmission
		returning ` + observedIssueColumns + `, now()`)

// queueStateChange queues the state event of one write that moved changes of issue (StateChange),
// carrying state's run, in tx and due at due (EnqueueStateChange), and tells state it queued it
// (PublishState). A write that moved nothing (no changes) queues nothing.
func (s *Postgres) queueStateChange(ctx context.Context, tx pgx.Tx, state *statePublication, project, issue string, changes []StateFieldChange, due time.Time) error {
	if len(changes) == 0 {
		return nil
	}
	if err := s.EnqueueStateChange(ctx, tx, stateevent.Change{Project: project, Run: state.run, Issue: issue, Changes: changes}, due); err != nil {
		return err
	}
	state.queued(ctx)
	return nil
}

// EnqueueStateChange queues change in tx, due at due, through the checks every outbox row takes
// (NewOutboxRow, which holds a state row to stateevent's) and the insert every outbox row takes
// (Enqueue). Its issue column is change's project, the bare Dispatch project key, so it runs on the
// project's one state lane (LaneState), and the commit trigger of migration
// 20261126163320_state_events gives it its sequence and its time when tx commits. It tells
// nothing: the writer wakes the lane once tx commits.
//
// It is the one queue of a state change; package stateevent's comment says whose writes use it and
// why internal/store is handed it. The admission block's row and the boot row go in through
// Enqueue instead (QueueAdmissionBlock, internal/daemon's queueStateBoot).
func (s *Postgres) EnqueueStateChange(ctx context.Context, tx pgx.Tx, change stateevent.Change, due time.Time) error {
	row, err := NewOutboxRow(change.Project, StateChange(change), due)
	if err != nil {
		return fmt.Errorf("queue the state change of %s: %w", change.Issue, err)
	}
	return s.Enqueue(ctx, tx, row)
}

var unfilledIssuesSQL builtSQL = "select " + issueColumns + " from issues where project = $1 and (repo = '' or default_branch = '') order by key"

var unnamedIssuesSQL builtSQL = "select " + issueColumns + " from issues where project = $1 and repo <> '' and github_repo = '' order by key"

// handedOffSQL is the statement of HandedOffWithoutOpenOrMergedPullRequest: for each issue, the
// listing of its run's one row (handedOffNowSQL) or of its tasks (handedOffTasksSQL), whichever the
// count of the tasks of its plan at its generation calls for (handedOffTaskCount), each with the
// branch whose pull requests it is waiting for (handed_branch, "" for every pull request of the
// issue). It reads no pull request: the method keeps a listed row whose issue's task pull requests
// on that branch (Store.TaskPullRequestRowsOf) hold none that lets its implementation move
// (LetsImplementationMove), so a linked pull request, and one of another repository, holds no
// completion back.
var handedOffSQL builtSQL = "select " + issueColumns + ", handed.handed_commit, handed.handed_task, handed.handed_branch from issues" +
	" join lateral (" + builtSQL(handedOffNowSQL) + " union all " + handedOffTasksSQL + ") handed (handed_commit, handed_task, handed_branch)" +
	" on handed.handed_commit <> ''" +
	" where project = $1 and github_repo <> '' order by key, handed.handed_task"

// handedOffTaskCount is the count of the tasks of the plan of the issue of the outer row at its
// generation: 0 for a run with no plan rows.
const handedOffTaskCount = "(select count(*) from plan_tasks n where n.issue = issues.key and n.generation = issues.generation)"

// handedOffNowSQL lists an issue in implementing of a run with no plan rows or of a plan of one
// task once, with no task and no branch, at the commit of the implementer's row now
// (phaseRowNowOrder): it waits for no pull request of the issue to be open or merged.
const handedOffNowSQL = "select now_row.handoff_commit, '', '' from (select f.handoff_commit from phases f" +
	" where f.issue = issues.key and f.role = '" + string(claim.RoleImplementer) + "' order by " + phaseRowNowOrder + " limit 1) now_row" +
	" where issues.phase = '" + string(phase.Implementing) + "' and " + handedOffTaskCount + " <= 1"

// handedOffTasksSQL lists each task of a plan of several tasks that runs, unheld and waiting for no
// agent, at its implementer's step while its issue stands at a step (issueStandsAtStepSQL), at the
// commit of that step's row, with the task's branch: it waits for no pull request on that branch to
// be open or merged, and for none of the issue for a task with no branch of its own. The row is
// StepRowOf's, whose rule its lateral read states in SQL: the row of the task's step, else the
// implementer's row of no step, which its `order by` puts after it, on whether the row names no
// step. A change of that rule changes StepRowOf and this statement together.
var handedOffTasksSQL = builtSQL("select own.handoff_commit, t.task, t.branch from plan_tasks t" +
	" join plan_steps s on s.issue = t.issue and s.generation = t.generation and s.task = t.task and s.position = t.position" +
	" and s.role = '" + string(claim.RoleImplementer) + "'" +
	" join lateral (select f.handoff_commit from phases f where f.issue = issues.key and f.role = '" + string(claim.RoleImplementer) + "'" +
	" and (f.step_task = t.task and f.step_place = t.position or f.step_task = '' and f.step_place = 0)" +
	" order by f.step_task = '' limit 1) own on true" +
	" where t.issue = issues.key and t.generation = issues.generation and t.state = '" + string(TaskRunning) + "'" +
	" and t.running_kind = '" + PlaceStep + "' and t.step_wait = '" + string(StepWaitNone) + "' and " + handedOffTaskCount + " > 1" +
	" and " + string(issueStandsAtStepSQL))

// issueStandsAtStepSQL is the issue of the outer row standing at a step of its task, as RunningOf
// reads it (standsAtStep, on PlacedAt: the phase its hold is from while it is held, else
// its phase), with each of stepPhases written in as an SQL literal: an issue at no step, as one in
// awaiting_children is, has no running step, so the per-issue read tells none of its tasks'
// missing pull requests (internal/daemon's tellMissing) and the start lists none of them.
var issueStandsAtStepSQL = builtSQL(func() string {
	phases := make([]string, len(stepPhases))
	for i, p := range stepPhases {
		phases[i] = sqlText(string(p))
	}
	return "coalesce(issues.held_from, issues.phase) in (" + strings.Join(phases, ", ") + ")"
}())

func scanIssue(row scanner) (*Issue, error) {
	var issue Issue
	var phaseValue string
	var generation int64
	var heldFrom *string
	var holdReason string
	var awaitingAsk *string
	var awaitingGate *int
	var awaitingArtifact string
	var answeredAt *time.Time
	var answeredBy, answeredDetail string
	var answeredFenced bool
	var answeredDocument AnsweredDocument
	var answeredStep string
	var repoBefore, repoChangePending, repoChangeReason string
	var sinceSeq *int64
	var since, declaredAt, repoCorrectedAt, treeStalledToldAt, releasedForWaitAt, childrenWaitSince, childrenWaitedAt, heldSince *time.Time
	var childrenWaitStart, childrenWaitTask, childrenWaitReason *string
	var childrenWaitChildren []string
	var priority, resolvedPriority *int
	var claimLeft, running []byte
	var observedStepRole string
	var mergedAt *time.Time
	var closeWait, childrenWaitReadmission []byte
	var nextChange, branchStarted, treeGeneration, readmittedGeneration int64
	var bindingTree, bindingTask, bindingHead *string
	var bindingGeneration, bindingEntry *int64
	var bindingPR *int
	var bindingAt *time.Time
	var bindingOwed *bool
	if err := row.Scan(&issue.Key, &issue.Tree, &issue.Project, &issue.Title, &issue.Parent, &phaseValue, &generation, &issue.Status,
		&issue.Rank, &issue.HandedOver, &issue.TakenBack, &issue.LingerUntil, &heldFrom, &issue.LastDispatchSeq, &holdReason, &issue.DispatchStatus,
		&issue.Repo, &issue.DefaultBranch, &issue.GitHubRepo, &repoBefore, &repoCorrectedAt, &repoChangePending, &repoChangeReason,
		&awaitingAsk, &awaitingGate, &awaitingArtifact, &answeredAt, &answeredBy, &answeredDetail,
		&answeredFenced, &answeredDocument.Version, &answeredDocument.Artifact, &answeredStep,
		&sinceSeq, &since, &issue.HandoutSeq, &issue.DeclaredSeq, &declaredAt, &issue.Ancestry, &issue.HandedOverFrom,
		&issue.ToldParent, &issue.MovedAt, &treeStalledToldAt, &releasedForWaitAt,
		&issue.ViewOf, &childrenWaitStart, &childrenWaitTask, &childrenWaitReason, &childrenWaitSince, &childrenWaitChildren,
		&childrenWaitedAt, &issue.MembersOwed, &priority, &issue.Resolved.Known, &resolvedPriority, &issue.Resolved.From,
		&issue.Merge.Number, &issue.Merge.Head, &issue.Merge.SHA, &issue.Merge.Base, &issue.Merge.Repo, &mergedAt,
		&issue.CloseWaitSince, &closeWait, &issue.ClosedOnChecksAt, &nextChange, &issue.NextChangeFollows, &issue.NextChangeFollowsRepo,
		&issue.NextChangeStart.Number, &issue.NextChangeStart.Base, &issue.NextChangeStart.Head, &branchStarted, &issue.NextChanges, &issue.MergerCompletionOwed, &issue.StandingToldAt,
		&observedStepRole, &treeGeneration, &readmittedGeneration, &issue.ReadmittedSeq, &childrenWaitReadmission, &claimLeft,
		&bindingTree, &bindingGeneration, &bindingTask, &bindingPR, &bindingEntry,
		&bindingHead, &bindingAt, &bindingOwed, &heldSince, &running); err != nil {
		return nil, err
	}
	issue.Merge.MergedAt = utcOrZero(mergedAt)
	inUTC(issue.CloseWaitSince)
	inUTC(issue.ClosedOnChecksAt)
	inUTC(issue.StandingToldAt)
	if len(closeWait) > 0 {
		issue.CloseWait = json.RawMessage(closeWait)
	}
	if nextChange < 0 {
		return nil, fmt.Errorf("issue %s has negative next change %d: %w", issue.Key, nextChange, ErrIssueUnreadable)
	}
	issue.NextChange = uint64(nextChange)
	if branchStarted < 0 {
		return nil, fmt.Errorf("issue %s has negative branch start generation %d: %w", issue.Key, branchStarted, ErrIssueUnreadable)
	}
	issue.BranchStartedGeneration = uint64(branchStarted)
	if treeGeneration < 0 {
		return nil, fmt.Errorf("issue %s has negative tree generation %d: %w", issue.Key, treeGeneration, ErrIssueUnreadable)
	}
	issue.TreeGeneration = uint64(treeGeneration)
	if readmittedGeneration < 0 {
		return nil, fmt.Errorf("issue %s has negative re-admitted generation %d: %w", issue.Key, readmittedGeneration, ErrIssueUnreadable)
	}
	issue.ReadmittedGeneration = uint64(readmittedGeneration)
	// The columns' checks hold both to Dispatch's 0 to 3 or null, each of which DispatchPriority
	// reads, and the resolved one to null wherever Dispatch sent none.
	issue.Priority, _ = DispatchPriority(priority)
	issue.Resolved.Priority, _ = DispatchPriority(resolvedPriority)
	if declaredAt != nil {
		issue.DeclaredAt = declaredAt.UTC()
	}
	// A correction is the repository it moved the record off and its moment. A change is the
	// repository still to be changed to, with its reason, and no repository is nothing waiting.
	if repoCorrectedAt != nil {
		issue.RepoCorrection = &RepositoryCorrection{Before: repoBefore, At: repoCorrectedAt.UTC()}
	}
	if repoChangePending != "" {
		issue.RepoChange = &RepositoryChange{Pending: repoChangePending, Reason: repoChangeReason}
	}
	// The column is not null, so the movement is scanned straight into the record; it is read in
	// UTC as every other time the record answers is.
	issue.MovedAt = issue.MovedAt.UTC()
	if treeStalledToldAt != nil {
		utc := treeStalledToldAt.UTC()
		issue.TreeStalledToldAt = &utc
	}
	if releasedForWaitAt != nil {
		utc := releasedForWaitAt.UTC()
		issue.ReleasedForWaitAt = &utc
	}
	// The all-or-none check makes the tree's presence sufficient.
	if bindingTree != nil {
		issue.SlotBinding = &SlotBinding{Tree: *bindingTree, Generation: uint64(*bindingGeneration), Task: *bindingTask,
			PullRequest: *bindingPR, ReviewEntry: *bindingEntry, Head: *bindingHead, ApprovedAt: bindingAt.UTC(), Owed: *bindingOwed}
	}
	if generation < 0 {
		return nil, fmt.Errorf("issue %s has negative generation %d: %w", issue.Key, generation, ErrIssueUnreadable)
	}
	issue.Phase = phase.Phase(phaseValue)
	if heldFrom != nil {
		issue.Hold = &Hold{From: phase.Phase(*heldFrom), Reason: HoldReason(holdReason)}
		if heldSince != nil {
			utc := heldSince.UTC()
			issue.Hold.Since = &utc
		}
	}
	issue.Awaiting = awaitingOf(awaitingAsk, awaitingGate, awaitingArtifact, answeredAt, answeredBy, answeredDetail, sinceSeq, since)
	if issue.Awaiting != nil && answeredFenced {
		answeredDocument.Step = DesignStep(answeredStep)
		issue.Awaiting.AnsweredDocument = new(answeredDocument)
	}
	if childrenWaitStart != nil {
		wait := ChildrenWait{Start: phase.Phase(*childrenWaitStart), Children: childrenWaitChildren}
		if childrenWaitTask != nil {
			wait.Task = *childrenWaitTask
		}
		if childrenWaitReason != nil {
			wait.Reason = *childrenWaitReason
		}
		if childrenWaitSince != nil {
			wait.Since = childrenWaitSince.UTC()
		}
		readmission, err := readmissionFrom(childrenWaitReadmission)
		if err != nil {
			return nil, fmt.Errorf("issue %s's wait on its children: %w: %w", issue.Key, err, ErrIssueUnreadable)
		}
		wait.Readmission = readmission
		issue.ChildrenWait = &wait
	}
	if childrenWaitedAt != nil {
		utc := childrenWaitedAt.UTC()
		issue.ChildrenWaitedAt = &utc
	}
	if claimLeft != nil {
		var left ClaimLeft
		if err := json.Unmarshal(claimLeft, &left); err != nil {
			return nil, fmt.Errorf("issue %s: decode the claim a release left: %w", issue.Key, err)
		}
		left.At = left.At.UTC()
		issue.ClaimLeft = &left
	}
	issue.Generation = uint64(generation)
	issue.ObservedStepRole = claim.Role(observedStepRole)
	// An issue that stands at no step has no running steps whatever its plan rows hold (RunningOf),
	// so its column is not decoded.
	if standsAtStep(PlacedAt(issue)) {
		rows, planned, err := pods.DecodeRunning(running)
		if err != nil {
			return nil, fmt.Errorf("issue %s: %w", issue.Key, err)
		}
		issue.Running = RunningOf(issue, planned, rows)
	}
	return &issue, nil
}

// runningStepsSQL and stoppedStepSQL read the running steps of one issue at one generation, and
// the step its stop ended, from its plan rows alone (RunningSteps, StoppedStep).
var (
	runningStepsSQL = builtSQL("select " + pods.RunningColumn("$1::text", "$2::bigint"))
	stoppedStepSQL  = builtSQL("select " + pods.StoppedColumn("$1::text", "$2::bigint"))
)

// RunningSteps is the running steps of issue as a fresh read of it would answer them
// (Issue.Running), read in tx at issue.Key and issue.Generation from the plan rows alone and with
// issue's own phase and hold (RunningOf): the read of an issue whose task the caller has just
// changed (workflow's moveTask), or whose hold for children it has just set or cleared in hand
// (workflow's readRunning), before its write of the issue.
func (s *Postgres) RunningSteps(ctx context.Context, tx pgx.Tx, issue Issue) ([]RunningStep, error) {
	rows, planned, err := readStepRows(ctx, tx, runningStepsSQL, "the running steps", issue)
	if err != nil {
		return nil, err
	}
	return RunningOf(issue, planned, rows), nil
}

// readStepRows is the read query makes of issue's plan rows at issue.Key and issue.Generation
// (runningStepsSQL, stoppedStepSQL), decoded as pods.DecodeRunning reads it; what names what the
// read is of in its error. query is one of the SQL texts built at init.
func readStepRows(ctx context.Context, tx pgx.Tx, query builtSQL, what string, issue Issue) ([]pods.RunningRow, bool, error) {
	var raw []byte
	if err := tx.QueryRow(ctx, string(query), issue.Key, int64(issue.Generation)).Scan(&raw); err != nil {
		return nil, false, fmt.Errorf("read %s of %s at generation %d: %w", what, issue.Key, issue.Generation, err)
	}
	rows, planned, err := pods.DecodeRunning(raw)
	if err != nil {
		return nil, false, fmt.Errorf("read %s of %s at generation %d: %w", what, issue.Key, issue.Generation, err)
	}
	return rows, planned, nil
}

// StoppedStep is the step that the stop of issue's task ended while a task-stopped hold holds the
// issue (HoldTaskStopped), read in tx from the plan rows of its generation as a running step is
// read (pods.StoppedColumn, stepOfRow): the step of its first stopped task, in task id order, whose
// phase is the one the hold is from, and of a copy read for one task (Issue.ViewTask) that task's
// own step there, so a copy of one stopped task reads no other stopped task's step. A
// run with no plan rows walks the one task default on today's line, as its running steps are read
// (RunningOf), so the step its stop ended is that task's step at the phase the hold is from, with
// the role of that phase. A stopped task's step is no running step (Issue.Running), and its role
// still answers for the step the stop ended: the role a stop stopped and that starts again only
// with its task, and the role a late report, a failed claim and an operator's retry of that step
// each meet the stop with. ok is false for any other issue, and for a stop at no act.
func (s *Postgres) StoppedStep(ctx context.Context, tx pgx.Tx, issue Issue) (step RunningStep, ok bool, err error) {
	if !HeldFor(issue, HoldTaskStopped) {
		return RunningStep{}, false, nil
	}
	rows, planned, err := readStepRows(ctx, tx, stoppedStepSQL, "the stopped step", issue)
	if err != nil {
		return RunningStep{}, false, err
	}
	if !planned {
		standing := RunningOf(Issue{Key: issue.Key, Phase: issue.Hold.From}, false, nil)
		if len(standing) == 0 {
			return RunningStep{}, false, nil
		}
		return standing[0], true, nil
	}
	for _, row := range rows {
		if step := stepOfRow(row); step.Phase == issue.Hold.From && (issue.ViewTask == "" || step.Task == issue.ViewTask) {
			return step, true, nil
		}
	}
	return RunningStep{}, false, nil
}

// WorkingRoles is the role of each step that works issue at p: each running step there, held or
// not (Issue.RolesAt), and, where issue is held at p for its stopped task, the step the stop
// ended (Store.StoppedStep, read in tx on s; the architect at accepting among them). A stopped
// task's step is no running step, and its role still answers for the step the stop ended: a late
// report of it, its claim's failure, an operator's retry of it and a CI settlement each meet that
// stop rather than a phase another role works.
func WorkingRoles(ctx context.Context, s Store, tx pgx.Tx, issue Issue, p phase.Phase) ([]claim.Role, error) {
	roles := issue.RolesAt(p)
	if StandsAt(issue) != p {
		return roles, nil
	}
	stopped, ok, err := s.StoppedStep(ctx, tx, issue)
	if err != nil || !ok {
		return roles, err
	}
	return append(roles, stopped.Role), nil
}

// WorksAt says whether role works a step of issue at p (WorkingRoles).
func WorksAt(ctx context.Context, s Store, tx pgx.Tx, issue Issue, p phase.Phase, role claim.Role) (bool, error) {
	roles, err := WorkingRoles(ctx, s, tx, issue, p)
	return slices.Contains(roles, role), err
}

// ErrIssueUnreadable is a stored issue record no daemon can act on, which scanIssue refuses in Go:
// a generation, next change, branch start generation or tree generation below zero, each of which the row's own
// CHECK keeps any write from storing. A write that reads the record on its way, a project pause's
// stop among them (internal/daemon's stopTx), meets it again for as long as the row holds it, so
// that write reads it as refused.
var ErrIssueUnreadable = errors.New("the stored issue record is unreadable")

// keptCounts is the validity rule as SQL: the claim and the hold a kept row carries count only
// while they stand in the same tree as the row's own issue. row is the kept row's alias and owner
// the alias of the issues row of its issue, which is where the tree it is owed to is read. A void
// claim or hold is ignored, so a hand-over, an orphaning, an adoption or a grandchild's
// hand-over leaves nothing to move: the tree the row's issue stands in now names it.
func keptCounts(row, owner string) string {
	return `(` + row + `.claimed_by is null or not exists (
		select 1 from outbox claimer join issues claimed on claimed.key = claimer.issue
		where claimer.id = ` + row + `.claimed_by and claimed.tree = ` + owner + `.tree))
		and (` + row + `.held_by_claim is null or not exists (
		select 1 from claims holder join pending_task_deliveries held on held.claim_token = holder.token
		where holder.token = ` + row + `.held_by_claim and held.delivery_id = ` + row + `.held_by_delivery
		and held.confirmed_at is null and holder.tree = ` + owner + `.tree))`
}

// keptNameable and approvalNameable are keptCounts for a kept decision and for a readmitted
// approval, each read through the issues row of its own issue.
var (
	keptNameable     = builtSQL(keptCounts("kept", "owner"))
	approvalNameable = builtSQL(keptCounts("readmitted_approvals", "owner"))
)

func (s *Postgres) AddParkedDecision(ctx context.Context, tx pgx.Tx, decision ParkedDecision) error {
	if _, err := tx.Exec(ctx, `insert into parked_decisions (issue, ref, decision, actor, at, seq, artifact, version)
		values ($1, $2, $3, $4, $5, nullif($6::bigint, 0), $7, nullif($8::integer, 0))
		on conflict (issue, ref) do update set decision = excluded.decision, actor = excluded.actor,
		at = excluded.at, seq = excluded.seq, artifact = excluded.artifact, version = excluded.version,
		claimed_by = null, held_by_claim = null, held_by_delivery = null
		where parked_decisions.at <= excluded.at`,
		decision.Issue, decision.Ref, string(decision.Decision), decision.Actor, decision.At, decision.Seq,
		decision.Artifact, decision.Version); err != nil {
		return fmt.Errorf("keep the decision %s on %s: %w", decision.Ref, decision.Issue, err)
	}
	return nil
}

func (s *Postgres) ParkedDecisions(ctx context.Context, tx pgx.Tx, tree string) ([]ParkedDecision, error) {
	return parkedDecisions(ctx, tx, tree, false)
}

// UnclaimedKept locks every kept row of tree, and tree's readmitted approval, before it reads which
// of them nothing claims: the composer that reads them claims what it names in the same
// transaction (ClaimKeptDecisions), so a second composer of the tree waits here until the first
// commits and then reads the first's claims. The lock is its own statement, so the read after it
// judges each claim against a snapshot that holds every claimer committed before the lock was
// granted. Without it the second composer would read a claim the first has not committed as no
// claim, name the decision too, and two tellings would name it.
func (s *Postgres) UnclaimedKept(ctx context.Context, tx pgx.Tx, tree string) ([]ParkedDecision, KeptApproval, error) {
	if _, err := tx.Exec(ctx, `select 1 from parked_decisions kept join issues owner on owner.key = kept.issue
		where owner.tree = $1 order by kept.issue, kept.ref for update of kept`, tree); err != nil {
		return nil, KeptApproval{}, fmt.Errorf("lock the decisions owed to %s: %w", tree, err)
	}
	if _, err := tx.Exec(ctx, `select 1 from readmitted_approvals where issue = $1 for update`, tree); err != nil {
		return nil, KeptApproval{}, fmt.Errorf("lock the approval kept for %s: %w", tree, err)
	}
	decisions, err := parkedDecisions(ctx, tx, tree, true)
	if err != nil {
		return nil, KeptApproval{}, err
	}
	var approval KeptApproval
	err = tx.QueryRow(ctx, `select step, readmitted_approvals.artifact, approved_version, latest_version from readmitted_approvals
		join issues owner on owner.key = readmitted_approvals.issue
		where readmitted_approvals.issue = $1 and `+string(approvalNameable), tree).Scan(&approval.Step, &approval.Artifact,
		&approval.Approved, &approval.Latest)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, KeptApproval{}, fmt.Errorf("read the approval kept for %s: %w", tree, err)
	}
	// A pair an earlier release kept of its `decisions` step names a document no step of this
	// release records, so no task names it; the row stays as GatesOf leaves that step's rows.
	// kept for one release: design-gate-rows
	if err == nil && !approval.Step.Valid() {
		approval = KeptApproval{}
	}
	return decisions, approval, nil
}

// parkedDecisions is every decision owed to tree — every row whose issue stands in tree now — or
// only those a start or catch-up of tree may name (keptCounts), newest first, ties by ref.
func parkedDecisions(ctx context.Context, tx pgx.Tx, tree string, nameable bool) ([]ParkedDecision, error) {
	rows, err := tx.Query(ctx, `select kept.issue, kept.ref, kept.decision, kept.actor, kept.at,
		coalesce(kept.seq, 0), kept.artifact, coalesce(kept.version, 0), coalesce(kept.claimed_by, 0),
		coalesce(kept.held_by_claim, ''), coalesce(kept.held_by_delivery, '')
		from parked_decisions kept join issues owner on owner.key = kept.issue
		where owner.tree = $1 and (not $2 or (`+string(keptNameable)+`)) order by kept.at desc, kept.ref`, tree, nameable)
	if err != nil {
		return nil, fmt.Errorf("read the decisions owed to %s: %w", tree, err)
	}
	defer rows.Close()
	var decisions []ParkedDecision
	for rows.Next() {
		var decision ParkedDecision
		if err := rows.Scan(&decision.Issue, &decision.Ref, &decision.Decision, &decision.Actor,
			&decision.At, &decision.Seq, &decision.Artifact, &decision.Version, &decision.ClaimedBy,
			&decision.HeldBy.Claim, &decision.HeldBy.Delivery); err != nil {
			return nil, fmt.Errorf("scan a decision owed to %s: %w", tree, err)
		}
		decisions = append(decisions, decision)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the decisions owed to %s: %w", tree, err)
	}
	return decisions, nil
}

func (s *Postgres) KeepReadmittedApproval(ctx context.Context, tx pgx.Tx, root string, approval KeptApproval) error {
	if _, err := tx.Exec(ctx, `insert into readmitted_approvals (issue, step, artifact, approved_version, latest_version)
		values ($1, $2, $3, $4, $5)
		on conflict (issue) do update set step = excluded.step, artifact = excluded.artifact,
		approved_version = excluded.approved_version, latest_version = excluded.latest_version,
		claimed_by = null, held_by_claim = null, held_by_delivery = null`,
		root, string(approval.Step), approval.Artifact, approval.Approved, approval.Latest); err != nil {
		return fmt.Errorf("keep the approval of %s's %s step at version %d below version %d: %w",
			root, approval.Step, approval.Approved, approval.Latest, err)
	}
	return nil
}

func (s *Postgres) DropReadmittedApproval(ctx context.Context, tx pgx.Tx, root string) error {
	if _, err := tx.Exec(ctx, "delete from readmitted_approvals where issue = $1", root); err != nil {
		return fmt.Errorf("drop the approval kept for %s: %w", root, err)
	}
	return nil
}

// TellChildrenFirst records that the architect that owns issue has been told, for the run
// generation of tree, that the issue waits for its own Dispatch children, and reports whether
// this call is the telling: a second call for the same tree and generation changes nothing and
// answers false, so the one row decides who tells. That architect is the root's own for a root.
// For a child it is the architect above it, since the child's own starts only with that first
// phase, unless a person set the child back to todo while it ran or was held: that re-entry starts
// and stops nothing (workflow's ReenterChild), so a child's own architect that held its role still
// holds it and is the one told. The tree is part of the key because the generation is the root's
// and only names a run within one tree: an issue handed over as a root of its own waits in a tree
// of its own, at a generation of its own numbering (admit's readmit), and is told there again. at
// is the moment the pass ran, kept for a reader of the table alone.
func (s *Postgres) TellChildrenFirst(ctx context.Context, tx pgx.Tx, issue, tree string, generation uint64, at time.Time) (bool, error) {
	tag, err := tx.Exec(ctx, `insert into children_first_notices (issue, tree, generation, told_at) values ($1, $2, $3, $4)
		on conflict (issue, tree, generation) do nothing`, issue, tree, int64(generation), at)
	if err != nil {
		return false, fmt.Errorf("mark %s told it waits for its children: %w", issue, err)
	}
	return tag.RowsAffected() == 1, nil
}

// TellArchitectsStalled records, in one statement, that the controller has been told each of
// stalls, and answers at each index whether this call is the telling of that one: a mark that
// already stands, or one an earlier index of this call wrote, answers false, so the one row
// decides who tells. The arm is part of the key because each arm is a fact of its own and a root
// that two of them read must wake the controller twice. The tree is part of it for the reason
// TellChildrenFirst states, and each stall's At is the moment its pass read it, kept for a reader
// of the table alone.
func (s *Postgres) TellArchitectsStalled(ctx context.Context, tx pgx.Tx, stalls []ArchitectStall) ([]bool, error) {
	told := make([]bool, len(stalls))
	if len(stalls) == 0 {
		return told, nil
	}
	issues, trees, generations, arms := architectStallKeys(stalls)
	at := make([]time.Time, len(stalls))
	for i, stall := range stalls {
		at[i] = stall.At
	}
	rows, err := tx.Query(ctx, `insert into architect_stalled_notices (issue, tree, generation, arm, told_at)
		select * from unnest($1::text[], $2::text[], $3::bigint[], $4::text[], $5::timestamptz[])
		on conflict (issue, tree, generation, arm) do nothing
		returning issue, tree, generation, arm`, issues, trees, generations, arms, at)
	if err != nil {
		return nil, fmt.Errorf("mark the controller told of %d architect stalls: %w", len(stalls), err)
	}
	defer rows.Close()
	written := make(map[ArchitectStall]bool, len(stalls))
	for rows.Next() {
		var mark ArchitectStall
		var generation int64
		var arm string
		if err := rows.Scan(&mark.Issue, &mark.Tree, &generation, &arm); err != nil {
			return nil, fmt.Errorf("scan an architect stall marked told: %w", err)
		}
		mark.Generation, mark.Arm = uint64(generation), ArchitectStallArm(arm)
		written[mark] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("mark the controller told of %d architect stalls: %w", len(stalls), err)
	}
	for i, stall := range stalls {
		key := ArchitectStall{Issue: stall.Issue, Tree: stall.Tree, Generation: stall.Generation, Arm: stall.Arm}
		told[i] = written[key]
		delete(written, key)
	}
	return told, nil
}

// ArchitectStallsUntold says, in one statement, whether any of stalls holds no mark yet.
func (s *Postgres) ArchitectStallsUntold(ctx context.Context, tx pgx.Tx, stalls []ArchitectStall) (bool, error) {
	if len(stalls) == 0 {
		return false, nil
	}
	issues, trees, generations, arms := architectStallKeys(stalls)
	var untold bool
	if err := tx.QueryRow(ctx, `select exists (
		select 1 from unnest($1::text[], $2::text[], $3::bigint[], $4::text[]) as w (issue, tree, generation, arm)
		where not exists (select 1 from architect_stalled_notices n
			where n.issue = w.issue and n.tree = w.tree and n.generation = w.generation and n.arm = w.arm))`,
		issues, trees, generations, arms).Scan(&untold); err != nil {
		return false, fmt.Errorf("read whether any of %d architect stalls is untold: %w", len(stalls), err)
	}
	return untold, nil
}

// architectStallKeys is the key of each of stalls' marks as four parallel arrays, for unnest.
func architectStallKeys(stalls []ArchitectStall) (issues, trees []string, generations []int64, arms []string) {
	issues = make([]string, len(stalls))
	trees = make([]string, len(stalls))
	generations = make([]int64, len(stalls))
	arms = make([]string, len(stalls))
	for i, stall := range stalls {
		issues[i], trees[i], generations[i], arms[i] = stall.Issue, stall.Tree, int64(stall.Generation), string(stall.Arm)
	}
	return issues, trees, generations, arms
}

func (s *Postgres) ReadmittedApproval(ctx context.Context, tx pgx.Tx, root string) (approved, latest int, err error) {
	err = tx.QueryRow(ctx, "select approved_version, latest_version from readmitted_approvals where issue = $1", root).Scan(&approved, &latest)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, 0, nil
	}
	if err != nil {
		return 0, 0, fmt.Errorf("read the approval kept for %s: %w", root, err)
	}
	return approved, latest, nil
}

// keptMarks is kept's decisions as two parallel arrays, the reference and the time of each, which
// is what identifies the rows it names within one tree, for unnest. The reference spells the
// issue it was decided on and the document of that decision (workflow's stepRef, itemRef), so no
// two rows of one tree answer to one reference.
func keptMarks(kept KeptDecisions) ([]string, []time.Time) {
	refs := make([]string, 0, len(kept.Decisions))
	at := make([]time.Time, 0, len(kept.Decisions))
	for _, named := range kept.Decisions {
		refs = append(refs, named.Ref)
		at = append(at, named.At)
	}
	return refs, at
}

// ClaimKeptDecisions claims for outbox row what it names of what tree is owed and nothing else
// claims or holds (keptNameable). A row is claimed or held, never both: a hold the claim overrides
// is one keptNameable found void (its holder serves another tree than the row's issue now), and
// the claim clears it, so no later release of that hold can touch this claim.
//
// What stops a second composer from naming a decision another telling claims is UnclaimedKept's
// lock, which the composer takes before it reads what it names: each row it names is still there
// to claim when this runs. The count check below is defensive and does not catch that race on its
// own: without the lock, a second composer's UPDATE waits on the first's row lock and then
// re-checks the row, but keptNameable's subquery reads the statement's old snapshot, which does
// not see the first composer's outbox row, so it claims anyway and the count matches. The check
// catches a caller that names what it did not read under the lock, and rolls it back.
func (s *Postgres) ClaimKeptDecisions(ctx context.Context, tx pgx.Tx, tree string, kept KeptDecisions, row int64) error {
	if len(kept.Decisions) > 0 {
		refs, at := keptMarks(kept)
		claimed, err := tx.Exec(ctx, `update parked_decisions kept set claimed_by = $4, held_by_claim = null, held_by_delivery = null
			from unnest($2::text[], $3::timestamptz[]) as named (ref, at), issues owner
			where owner.key = kept.issue and owner.tree = $1 and kept.ref = named.ref
			and kept.at = named.at and `+string(keptNameable), tree, refs, at, row)
		if err != nil {
			return fmt.Errorf("claim the decisions named to %s for outbox row %d: %w", tree, row, err)
		}
		if claimed.RowsAffected() != int64(len(kept.Decisions)) {
			return fmt.Errorf("outbox row %d names %d decisions owed to %s and could claim %d: a row names only what it claims",
				row, len(kept.Decisions), tree, claimed.RowsAffected())
		}
	}
	if kept.Approved > 0 {
		claimed, err := tx.Exec(ctx, `update readmitted_approvals set claimed_by = $4, held_by_claim = null, held_by_delivery = null
			from issues owner
			where owner.key = readmitted_approvals.issue and readmitted_approvals.issue = $1
			and approved_version = $2 and latest_version = $3 and `+string(approvalNameable),
			tree, kept.Approved, kept.Latest, row)
		if err != nil {
			return fmt.Errorf("claim the approval named to %s for outbox row %d: %w", tree, row, err)
		}
		if claimed.RowsAffected() != 1 {
			return fmt.Errorf("outbox row %d names the approval kept for %s and could not claim it: a row names only what it claims", row, tree)
		}
	}
	return nil
}

func (s *Postgres) MoveKeptClaims(ctx context.Context, tx pgx.Tx, from, to int64) error {
	for _, table := range []string{"parked_decisions", "readmitted_approvals"} {
		if _, err := tx.Exec(ctx, "update "+table+" set claimed_by = $2 where claimed_by = $1", from, to); err != nil {
			return fmt.Errorf("move the claims of outbox row %d to %d: %w", from, to, err)
		}
	}
	return nil
}

func (s *Postgres) ReleaseKeptClaims(ctx context.Context, tx pgx.Tx, row int64) ([]string, error) {
	trees, err := releasedTrees(ctx, tx, `with decisions as (
		update parked_decisions set claimed_by = null where claimed_by = $1 returning issue
	), approvals as (
		update readmitted_approvals set claimed_by = null where claimed_by = $1 returning issue
	), released as (
		select issue from decisions union all select issue from approvals
	)`, row)
	if err != nil {
		return nil, fmt.Errorf("release the claims of outbox row %d: %w", row, err)
	}
	return trees, nil
}

func (s *Postgres) ReleaseHeldDecisions(ctx context.Context, tx pgx.Tx, token claim.Token, delivery string,
	marks []DecisionMark) ([]string, error) {
	if len(marks) == 0 {
		return nil, nil
	}
	refs := make([]string, 0, len(marks))
	for _, mark := range marks {
		refs = append(refs, mark.Ref)
	}
	trees, err := releasedTrees(ctx, tx, `with released as (
		update parked_decisions set held_by_claim = null, held_by_delivery = null
		where held_by_claim = $1 and held_by_delivery = $3 and ref = any($2::text[]) returning issue
	)`, string(token), refs, delivery)
	if err != nil {
		return nil, fmt.Errorf("release what the task %s held for %s names of another tree: %w", delivery, token, err)
	}
	return trees, nil
}

func (s *Postgres) ReleaseHeldApproval(ctx context.Context, tx pgx.Tx, token claim.Token, delivery, tree string,
	approval KeptApproval) error {
	if _, err := tx.Exec(ctx, `update readmitted_approvals set held_by_claim = null, held_by_delivery = null
		where issue = $1 and approved_version = $2 and latest_version = $3 and held_by_claim = $4 and held_by_delivery = $5`,
		tree, approval.Approved, approval.Latest, string(token), delivery); err != nil {
		return fmt.Errorf("release the approval of %s the task %s held for %s names: %w", tree, delivery, token, err)
	}
	return nil
}

func (s *Postgres) HeldKeptRefs(ctx context.Context, tx pgx.Tx, token claim.Token, delivery string) ([]string, error) {
	rows, err := tx.Query(ctx, `select ref from parked_decisions where held_by_claim = $1 and held_by_delivery = $2`,
		string(token), delivery)
	if err != nil {
		return nil, fmt.Errorf("read what the delivery %s on %s holds: %w", delivery, token, err)
	}
	defer rows.Close()
	var refs []string
	for rows.Next() {
		var ref string
		if err := rows.Scan(&ref); err != nil {
			return nil, fmt.Errorf("scan what the delivery %s on %s holds: %w", delivery, token, err)
		}
		refs = append(refs, ref)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read what the delivery %s on %s holds: %w", delivery, token, err)
	}
	return refs, nil
}

// releasedTrees runs a release whose common table expressions return, under the name released, the
// issue of every row it released, and reports the tree each of those issues stands in now, by key:
// the trees whose architects the release must write a fresh catch-up to (workflow.Engine.HandOverKept).
func releasedTrees(ctx context.Context, tx pgx.Tx, release string, args ...any) ([]string, error) {
	rows, err := tx.Query(ctx, release+`
		select distinct owner.tree from issues owner
		where owner.key in (select issue from released) order by owner.tree`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var trees []string
	for rows.Next() {
		var tree string
		if err := rows.Scan(&tree); err != nil {
			return nil, err
		}
		trees = append(trees, tree)
	}
	return trees, rows.Err()
}

func (s *Postgres) ForgetKeptDecisions(ctx context.Context, tx pgx.Tx, tree string, kept KeptDecisions, row int64) error {
	if len(kept.Decisions) > 0 {
		refs, at := keptMarks(kept)
		if _, err := tx.Exec(ctx, `delete from parked_decisions kept
			using unnest($2::text[], $3::timestamptz[]) as named (ref, at), issues owner
			where owner.key = kept.issue and owner.tree = $1 and kept.ref = named.ref
			and kept.at = named.at and (kept.claimed_by = $4 or kept.claimed_by is null)`,
			tree, refs, at, row); err != nil {
			return fmt.Errorf("tell the decisions named to %s: %w", tree, err)
		}
		// What the teller named of an issue that has left its tree since the row was composed is
		// not this architect's to be told: the row's claim goes instead, so the tree the issue
		// stands in now names it. The old architect hearing it as well is the lesser fault, and the
		// telling that reached it is one this row has already made. Only this row's own claim is
		// cleared: a row is claimed or held, never both, and no other claim or hold is this row's.
		if _, err := tx.Exec(ctx, `update parked_decisions kept set claimed_by = null
			from unnest($2::text[], $3::timestamptz[]) as named (ref, at), issues owner
			where owner.key = kept.issue and owner.tree <> $1 and kept.ref = named.ref
			and kept.at = named.at and kept.claimed_by = $4`, tree, refs, at, row); err != nil {
			return fmt.Errorf("leave the decisions named to %s that its tree no longer owes: %w", tree, err)
		}
	}
	if kept.Approved > 0 {
		if _, err := tx.Exec(ctx, `delete from readmitted_approvals using issues owner
			where owner.key = readmitted_approvals.issue and owner.tree = $1 and readmitted_approvals.issue = $1
			and approved_version = $2 and latest_version = $3 and (claimed_by = $4 or claimed_by is null)`,
			tree, kept.Approved, kept.Latest, row); err != nil {
			return fmt.Errorf("tell the approval named to %s: %w", tree, err)
		}
	}
	return nil
}

// productionCheckColumns reads the look id's three columns and opened_generation, which an older
// binary leaves null on a check it inserts, as the empty id, look 0, the zero time and generation 0.
const productionCheckColumns = `issue, project, tree, repo, pr_number, merge_sha, opened_at, bound_at, role, looks, look_open,
	look_wake_at, last_wake_kind, last_wake_detail, last_wake_at, wake_at, last, closed_at, outcome, failed_looks,
	coalesce(look_id, ''), coalesce(look_id_look, 0), look_id_opened_at, coalesce(opened_generation, 0), relook_seq, generation, task,
	owed_closes`

func (s *Postgres) ProductionCheckAt(ctx context.Context, tx pgx.Tx, issue string, openedAt time.Time) (*ProductionCheck, error) {
	if openedAt.IsZero() {
		check, err := s.NewestProductionCheck(ctx, tx, issue)
		if check != nil && !check.NamedBy(openedAt) {
			return nil, err
		}
		return check, err
	}
	row := tx.QueryRow(ctx, "select "+productionCheckColumns+" from production_checks where issue = $1 and opened_at = $2", issue, openedAt)
	return readProductionCheck(row, issue)
}

// NewestProductionCheck supplies the row for legacy facts that named only the issue.
func (s *Postgres) NewestProductionCheck(ctx context.Context, tx pgx.Tx, issue string) (*ProductionCheck, error) {
	row := tx.QueryRow(ctx, "select "+productionCheckColumns+" from production_checks where issue = $1 order by opened_at desc limit 1", issue)
	return readProductionCheck(row, issue)
}

func (s *Postgres) NewestOpenProductionCheck(ctx context.Context, tx pgx.Tx, issue string) (*ProductionCheck, error) {
	row := tx.QueryRow(ctx, "select "+productionCheckColumns+" from production_checks where issue = $1 and closed_at is null order by opened_at desc limit 1", issue)
	return readProductionCheck(row, issue)
}

func readProductionCheck(row pgx.Row, issue string) (*ProductionCheck, error) {
	check, err := scanProductionCheck(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read production check of %s: %w", issue, err)
	}
	return check, nil
}

func (s *Postgres) ProductionChecksOf(ctx context.Context, tx pgx.Tx, issue string, generation uint64) ([]ProductionCheck, error) {
	if generation > maxInt64 {
		return nil, fmt.Errorf("list production checks of %s: generation %d does not fit a bigint", issue, generation)
	}
	return listProductionChecks(ctx, tx, "where issue = $1 and generation = $2 order by opened_at",
		fmt.Sprintf("list production checks of %s generation %d", issue, generation), issue, int64(generation))
}

func (s *Postgres) ProductionChecksOfIssue(ctx context.Context, tx pgx.Tx, issue string) ([]ProductionCheck, error) {
	return listProductionChecks(ctx, tx, "where issue = $1 order by opened_at",
		"list production checks of "+issue, issue)
}

func (s *Postgres) OpenProductionChecksOfIssue(ctx context.Context, tx pgx.Tx, issue string) ([]ProductionCheck, error) {
	return listProductionChecks(ctx, tx, "where issue = $1 and closed_at is null order by opened_at",
		"list open production checks of "+issue, issue)
}

// PutProductionCheck writes the whole check. The look id's columns and opened_generation are
// written null for their zero values, as an older binary, which names none of them, leaves them on
// a check it inserts. owed_closes is not null and defaults to the empty array, which an older
// binary's insert takes, so a check that owes no close is written as that same empty array, which
// scanProductionCheck reads back as none.
func (s *Postgres) PutProductionCheck(ctx context.Context, tx pgx.Tx, check ProductionCheck) error {
	if check.Generation > maxInt64 {
		return fmt.Errorf("put production check of %s: generation %d does not fit a bigint", check.Issue, check.Generation)
	}
	if check.OpenedGeneration > maxInt64 {
		return fmt.Errorf("put production check of %s: opened generation %d does not fit a bigint", check.Issue, check.OpenedGeneration)
	}
	var lookIDOpenedAt any
	if !check.LookIDOpenedAt.IsZero() {
		lookIDOpenedAt = check.LookIDOpenedAt
	}
	owedCloses := []byte("[]")
	if len(check.OwedCloses) > 0 {
		var err error
		if owedCloses, err = json.Marshal(check.OwedCloses); err != nil {
			return fmt.Errorf("put production check of %s: encode the closes that owe a judgement: %w", check.Issue, err)
		}
	}
	_, err := tx.Exec(ctx, `insert into production_checks (issue, project, tree, repo, pr_number, merge_sha, opened_at, bound_at,
		role, looks, look_open, look_wake_at, last_wake_kind, last_wake_detail, last_wake_at, wake_at,
		last, closed_at, outcome, failed_looks, look_id, look_id_look, look_id_opened_at, opened_generation, relook_seq, generation, task,
		owed_closes)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, nullif($19::text, ''), $20,
		nullif($21::text, ''), nullif($22::integer, 0), $23, nullif($24::bigint, 0), $25, $26, $27, $28)
		on conflict (issue, opened_at) do update set project = excluded.project, tree = excluded.tree, repo = excluded.repo,
		pr_number = excluded.pr_number, merge_sha = excluded.merge_sha, bound_at = excluded.bound_at,
		role = excluded.role, looks = excluded.looks, look_open = excluded.look_open, look_wake_at = excluded.look_wake_at,
		last_wake_kind = excluded.last_wake_kind, last_wake_detail = excluded.last_wake_detail, last_wake_at = excluded.last_wake_at,
		wake_at = excluded.wake_at, last = excluded.last, closed_at = excluded.closed_at, outcome = excluded.outcome,
		failed_looks = excluded.failed_looks, look_id = excluded.look_id, look_id_look = excluded.look_id_look,
		look_id_opened_at = excluded.look_id_opened_at, opened_generation = excluded.opened_generation,
		relook_seq = excluded.relook_seq, generation = excluded.generation, task = excluded.task,
		owed_closes = excluded.owed_closes`,
		check.Issue, check.Project, check.Tree, check.Repo, check.Number, check.MergeSHA, check.OpenedAt, check.BoundAt,
		string(check.Role), check.Looks, check.LookOpen, check.LookWakeAt, check.LastWakeKind, check.LastWakeDetail, check.LastWakeAt,
		check.WakeAt, check.Last, check.ClosedAt, string(check.Outcome), check.FailedLooks,
		check.LookID, check.LookIDLook, lookIDOpenedAt, int64(check.OpenedGeneration), check.RelookSeq, int64(check.Generation), check.Task,
		owedCloses,
	)
	if err != nil {
		return fmt.Errorf("put production check of %s: %w", check.Issue, err)
	}
	return nil
}

func (s *Postgres) CarryProductionChecks(ctx context.Context, tx pgx.Tx, issue, tree string, from, to uint64) error {
	if from > maxInt64 || to > maxInt64 {
		return fmt.Errorf("carry the production checks of %s from generation %d to %d: a generation does not fit a bigint", issue, from, to)
	}
	if _, err := tx.Exec(ctx, `update production_checks set tree = $2, generation = $4 where issue = $1 and generation = $3`,
		issue, tree, int64(from), int64(to)); err != nil {
		return fmt.Errorf("carry the production checks of %s from generation %d to %d: %w", issue, from, to, err)
	}
	return nil
}

func (s *Postgres) OpenProductionChecks(ctx context.Context, tx pgx.Tx) ([]ProductionCheck, error) {
	return openProductionChecks(ctx, tx, "", "list the open production checks")
}

func (s *Postgres) OpenProductionChecksOfTree(ctx context.Context, tx pgx.Tx, tree string) ([]ProductionCheck, error) {
	return openProductionChecks(ctx, tx, tree, fmt.Sprintf("list the open production checks of tree %s", tree))
}

// openProductionChecks is every open check, of tree when tree is not "", oldest opened first.
func openProductionChecks(ctx context.Context, tx pgx.Tx, tree, describe string) ([]ProductionCheck, error) {
	return listProductionChecks(ctx, tx, `where closed_at is null and ($1::text = '' or tree = $1::text) order by opened_at, issue`, describe, tree)
}

func listProductionChecks(ctx context.Context, tx pgx.Tx, clause, describe string, values ...any) ([]ProductionCheck, error) {
	rows, err := tx.Query(ctx, "select "+productionCheckColumns+" from production_checks "+clause, values...)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", describe, err)
	}
	defer rows.Close()
	checks := []ProductionCheck{}
	for rows.Next() {
		check, err := scanProductionCheck(rows)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", describe, err)
		}
		checks = append(checks, *check)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", describe, err)
	}
	return checks, nil
}

func scanProductionCheck(row scanner) (*ProductionCheck, error) {
	var check ProductionCheck
	var outcome *string
	var role string
	var lookIDOpenedAt *time.Time
	var openedGeneration int64
	var generation int64
	var owedCloses []byte
	if err := row.Scan(&check.Issue, &check.Project, &check.Tree, &check.Repo, &check.Number, &check.MergeSHA, &check.OpenedAt, &check.BoundAt,
		&role, &check.Looks, &check.LookOpen, &check.LookWakeAt, &check.LastWakeKind, &check.LastWakeDetail, &check.LastWakeAt,
		&check.WakeAt, &check.Last, &check.ClosedAt, &outcome, &check.FailedLooks,
		&check.LookID, &check.LookIDLook, &lookIDOpenedAt, &openedGeneration, &check.RelookSeq, &generation, &check.Task,
		&owedCloses); err != nil {
		return nil, err
	}
	// The empty array is what nearly every check holds, so it reads as no owed close without a
	// decode of its own.
	if string(owedCloses) != "[]" {
		if err := json.Unmarshal(owedCloses, &check.OwedCloses); err != nil {
			return nil, fmt.Errorf("the production check of %s: decode the closes that owe a judgement: %w", check.Issue, err)
		}
	}
	if generation < 0 {
		return nil, fmt.Errorf("the production check of %s has negative generation %d", check.Issue, generation)
	}
	check.Generation = uint64(generation)
	check.Role = claim.Role(role)
	if outcome != nil {
		check.Outcome = CheckOutcome(*outcome)
	}
	if lookIDOpenedAt != nil {
		check.LookIDOpenedAt = *lookIDOpenedAt
	}
	if openedGeneration < 0 {
		return nil, fmt.Errorf("the production check of %s has negative opened generation %d", check.Issue, openedGeneration)
	}
	check.OpenedGeneration = uint64(openedGeneration)
	return &check, nil
}

// markValues is mark as its two nullable columns, a sequence and a time, each null when unknown.
func markValues(mark EventMark) (seq, at any) {
	if mark.Seq > 0 {
		seq = mark.Seq
	}
	if !mark.At.IsZero() {
		at = mark.At
	}
	return seq, at
}

// scannedMark is the EventMark markValues stored.
func scannedMark(seq *int64, at *time.Time) EventMark {
	var mark EventMark
	if seq != nil {
		mark.Seq = *seq
	}
	if at != nil {
		mark.At = at.UTC()
	}
	return mark
}

// gateColumns reads the basis's text columns as "" where no basis stands, its served references
// as nil where it names none, and rests_on as nil for a step that rests on nothing; the verdict's
// digests as "" where no fact named one, and a basis's root version as 0 where a basis written
// before the hash gate recorded none. digest_owed is not read: DigestOwed derives it from the two
// versions as the database does.
const gateColumns = `issue, step, artifact_id, latest_version, approved_version, approved_seq, approved_at, told_changes_version, told_changes_reason, told_changes_seq, told_changes_at, ever_opened,
	coalesce(basis_issue, ''), coalesce(basis_artifact_id, ''), coalesce(basis_version, 0), basis_approved_seq, basis_approved_at, coalesce(basis_approver, ''),
	nullif(basis_serves, '{}'), coalesce(basis_reason, ''), coalesce(basis_session, ''), basis_registered_at, coalesce(basis_pending_ask, ''),
	kept_person_version, kept_person_seq, kept_person_at, nullif(rests_on, '{}'), basis_moves,
	latest_digest_version, approval_current, coalesce(latest_digest, ''), latest_digest_seq, latest_digest_at, coalesce(approved_digest, ''),
	told_open, coalesce(basis_root_version, 0), carried`

// scanGate reads a gate row in the shape PutGate writes: an approval's mark and digest only with
// the approval, a told changes request's reason and mark only with its version, a basis only with
// its document, its approval only while it is not pending, a kept person's approval only while a
// basis stands, and a verdict, and the told standing, only in hash mode. A release before the
// basis, which knows none of the basis columns, may clear a version and leave the rest, so the
// shape is the reader's and the writer's to keep rather than a constraint that would refuse that
// release's write: a basis such a release's write moved is read as ended (basisAsWritten).
//
// A release before the hash gate names none of the columns the hash gate added, so its writes
// leave them as this release last wrote them. No rule here reads past that: a rollback runs the
// migration's way back for the project first, which puts its rows in version mode, and the boot
// after such a release's boot puts every row of the project in version mode again before any fact
// applies (ResetGatesAfterEarlierRelease) (dispatch://INFRA-6065, R2).
func scanGate(row scanner) (DesignGate, error) {
	var gate DesignGate
	var approvedSeq, toldSeq, basisSeq, keptSeq, digestSeq *int64
	var approvedAt, toldAt, basisAt, registeredAt, keptAt, digestAt *time.Time
	var keptVersion, digestVersion *int
	var current, toldOpen *bool
	var step, pendingAsk, digest string
	var basis GateBasis
	if err := row.Scan(&gate.Issue, &step, &gate.ArtifactID, &gate.LatestVersion, &gate.ApprovedVersion, &approvedSeq, &approvedAt,
		&gate.ToldChangesVersion, &gate.ToldChangesReason, &toldSeq, &toldAt, &gate.EverOpened,
		&basis.Issue, &basis.ArtifactID, &basis.Version, &basisSeq, &basisAt, &basis.Approver,
		&basis.Serves, &basis.Reason, &basis.Session, &registeredAt, &pendingAsk,
		&keptVersion, &keptSeq, &keptAt, &gate.RestsOn, &gate.BasisMoves,
		&digestVersion, &current, &digest, &digestSeq, &digestAt, &gate.ApprovedDigest,
		&toldOpen, &basis.RootVersion, &gate.Carried); err != nil {
		return DesignGate{}, err
	}
	gate.Step = DesignStep(step)
	if gate.ApprovedVersion != nil {
		gate.ApprovedMark = scannedMark(approvedSeq, approvedAt)
	} else {
		gate.ApprovedDigest = ""
	}
	if gate.ToldChangesVersion != nil {
		gate.ToldChangesMark = scannedMark(toldSeq, toldAt)
	} else {
		gate.ToldChangesReason = ""
	}
	if basis.ArtifactID != "" {
		if registeredAt != nil {
			basis.RegisteredAt = registeredAt.UTC()
		}
		if pendingAsk != "" {
			basis.Approver, basis.Pending = "", &PendingBasis{Ask: pendingAsk}
		} else {
			basis.Approval = scannedMark(basisSeq, basisAt)
		}
		gate.Basis = &basis
	}
	if gate.OnBasis() && keptVersion != nil {
		gate.KeptPerson = &PersonApproval{Version: *keptVersion, Mark: scannedMark(keptSeq, keptAt)}
	}
	if digestVersion != nil && current != nil {
		gate.Verdict = &GateVerdict{Version: *digestVersion, Current: *current, Digest: digest, Mark: scannedMark(digestSeq, digestAt)}
		gate.ToldOpen = toldOpen
	}
	return basisAsWritten(gate), nil
}

// GatesOf is every gate issue holds, by step. An issue with no gate gives an empty map.
//
// A row of a step that is not one of DesignSteps is left out here, and in Gates and
// GatesForArtifact: the `decisions` rows an earlier release wrote stay in the table, which still
// admits that step, and no reader of this release is handed one, so none acts on it, writes it
// again or publishes it to Dispatch (GateDocuments). Nothing of this release deletes such a row
// either, but for the clear of a re-admitted tree's whole generation (clearGates).
func (s *Postgres) GatesOf(ctx context.Context, tx pgx.Tx, issue string) (map[DesignStep]DesignGate, error) {
	rows, err := tx.Query(ctx, `select `+gateColumns+` from design_gates where issue = $1 order by step`, issue)
	if err != nil {
		return nil, fmt.Errorf("read design gates for %s: %w", issue, err)
	}
	defer rows.Close()
	gates := map[DesignStep]DesignGate{}
	for rows.Next() {
		gate, err := scanGate(rows)
		if err != nil {
			return nil, fmt.Errorf("read design gates for %s: %w", issue, err)
		}
		// kept for one release: design-gate-rows
		if !gate.Step.Valid() {
			continue
		}
		gates[gate.Step] = gate
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read design gates for %s: %w", issue, err)
	}
	return gates, nil
}

// Gates is the design gates of each of issues, by issue and then step, in one read; an issue with
// no gate has no entry.
func (s *Postgres) Gates(ctx context.Context, tx pgx.Tx, issues []string) (map[string]map[DesignStep]DesignGate, error) {
	gates := make(map[string]map[DesignStep]DesignGate, len(issues))
	if len(issues) == 0 {
		return gates, nil
	}
	rows, err := tx.Query(ctx, `select `+gateColumns+` from design_gates where issue = any($1) order by issue, step`, issues)
	if err != nil {
		return nil, fmt.Errorf("read the design gates of %d issues: %w", len(issues), err)
	}
	defer rows.Close()
	for rows.Next() {
		gate, err := scanGate(rows)
		if err != nil {
			return nil, fmt.Errorf("read the design gates of %d issues: %w", len(issues), err)
		}
		// kept for one release: design-gate-rows
		if !gate.Step.Valid() {
			continue
		}
		if gates[gate.Issue] == nil {
			gates[gate.Issue] = map[DesignStep]DesignGate{}
		}
		gates[gate.Issue][gate.Step] = gate
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the design gates of %d issues: %w", len(issues), err)
	}
	return gates, nil
}

// GatedIssues is the key of each issue of project that holds at least one design gate and that
// Dispatch does not show as done, in key order. It is the boot's look over every recorded gate
// (the daemon's queueRecordedGatesPublish), which publishes the gates of these issues (Gates):
// two queries whatever the number of issues the project has recorded, rather than a read per
// record. The done ones are left out here rather than by the caller, since the rows nobody
// publishes are rows nobody need read, and the key is the whole of what the caller carries on
// with. The status read is dispatch_status, what Dispatch last showed (DoneStatus), rather than
// status, which is what the daemon means by the issue.
func (s *Postgres) GatedIssues(ctx context.Context, tx pgx.Tx, project string) ([]string, error) {
	rows, err := tx.Query(ctx, `select key from issues
		where project = $1 and dispatch_status <> 'done'
		and exists (select 1 from design_gates where design_gates.issue = issues.key)
		order by key`, project)
	if err != nil {
		return nil, fmt.Errorf("list the gated issues of project %s: %w", project, err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("list the gated issues of project %s: %w", project, err)
	}
	return keys, nil
}

// GatesForArtifact is every gate registered on artifactID, in issue and then step order: one row
// for each step of the document's owner that names it, and each copy a hand-over carried to a
// child of its tree. Each row carries its own step.
func (s *Postgres) GatesForArtifact(ctx context.Context, tx pgx.Tx, artifactID string) ([]DesignGate, error) {
	return gatesWhere(ctx, tx, "artifact_id = $1", artifactID, "for artifact "+artifactID)
}

// GatesForBasisArtifact is every gate whose basis names artifactID as the ancestor's document,
// standing or pending, of every tree, in issue and then step order. PutGate writes the basis
// columns only while a basis stands or waits, so an ended basis names no document here. The
// condition is the indexed prefilter, and the row as read decides, as GatesRestingOn's does: a row
// whose basis an earlier release moved still names the document in basis_artifact_id, but reads
// back with no basis (basisAsWritten), so it is no step on that document and is left out.
func (s *Postgres) GatesForBasisArtifact(ctx context.Context, tx pgx.Tx, artifactID string) ([]DesignGate, error) {
	gates, err := gatesWhere(ctx, tx, "basis_artifact_id = $1", artifactID, "on the ancestor's document "+artifactID)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(gates, func(gate DesignGate) bool { return gate.Basis == nil }), nil
}

// GatesByPendingAsk is every gate pending on ask, the ancestor's open approval request, of every
// tree, in issue and then step order.
func (s *Postgres) GatesByPendingAsk(ctx context.Context, tx pgx.Tx, ask string) ([]DesignGate, error) {
	return gatesWhere(ctx, tx, "basis_pending_ask = $1", ask, "pending on request "+ask)
}

// GatesOnBasisOfOtherProjects is every gate of an issue of project, which Dispatch does not show
// done, whose basis names an issue of another project, standing or pending, in issue and then
// step order. An issue key's project is the text before its first "-", as everywhere the daemon
// reads one. PutGate writes basis_issue only while a basis stands or waits, and the row as read
// decides, as GatesForBasisArtifact's does: a row an earlier release left naming an ancestor reads
// back with no basis (basisAsWritten) and is left out. A done issue is left out as GatedIssues
// leaves it out: its steps are read by nothing.
func (s *Postgres) GatesOnBasisOfOtherProjects(ctx context.Context, tx pgx.Tx, project string) ([]DesignGate, error) {
	gates, err := gatesWhere(ctx, tx, `basis_issue is not null and split_part(basis_issue, '-', 1) <> $1
		and issue in (select key from issues where project = $1 and dispatch_status <> 'done')`, project, "of project "+project+" on a basis of another project")
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(gates, func(gate DesignGate) bool { return gate.Basis == nil }), nil
}

// QueuedSeedSteps is each step of an issue of project that a gate seed or a pending-basis seed
// still in the outbox reads, by issue, kind and step; a finished row has left the outbox. A gate
// seed with no step, written before a deployment named steps, reads the spec step
// (DesignStep.OrSpec).
func (s *Postgres) QueuedSeedSteps(ctx context.Context, tx pgx.Tx, project string) (map[SeedStep]struct{}, error) {
	rows, err := tx.Query(ctx, `select distinct issue, kind, coalesce(nullif(payload->>'step', ''), $3) from outbox
		where kind = any($2) and split_part(issue, '-', 1) = $1`,
		project, []string{string(OutboxKindGateSeed), string(OutboxKindPendingBasisSeed)}, string(DesignStepSpec))
	if err != nil {
		return nil, fmt.Errorf("list the queued seeds of %s: %w", project, err)
	}
	defer rows.Close()
	queued := map[SeedStep]struct{}{}
	for rows.Next() {
		var seed SeedStep
		if err := rows.Scan(&seed.Issue, &seed.Kind, &seed.Step); err != nil {
			return nil, fmt.Errorf("scan a queued seed of %s: %w", project, err)
		}
		queued[seed] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list the queued seeds of %s: %w", project, err)
	}
	return queued, nil
}

// GatesRestingOn is every gate that rests on one of ancestors in this generation
// (DesignGate.RestsOnIssue), of every tree, in issue and then step order: rests_on names each
// ancestor a basis opened the step on, and basis_issue the ancestor of the basis the step stands
// open on or waits on now. The condition is the indexed prefilter, and the rule over each row as
// read decides: a pending row an earlier release's write of a person's approval opened still
// names its ancestor in basis_issue, but reads back with no basis (basisAsWritten), and so rests
// on nothing.
func (s *Postgres) GatesRestingOn(ctx context.Context, tx pgx.Tx, ancestors ...string) ([]DesignGate, error) {
	gates, err := gatesWhere(ctx, tx, "rests_on && $1::text[] or basis_issue = any($1)", ancestors, "resting on "+strings.Join(ancestors, ", "))
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(gates, func(gate DesignGate) bool { return !slices.ContainsFunc(ancestors, gate.RestsOnIssue) }), nil
}

// gatesWhere is every gate the condition selects with arg as its one parameter, in issue and then
// step order, nil for none; what names them in an error.
func gatesWhere(ctx context.Context, tx pgx.Tx, condition string, arg any, what string) ([]DesignGate, error) {
	rows, err := tx.Query(ctx, `select `+gateColumns+` from design_gates where `+condition+` order by issue, step`, arg)
	if err != nil {
		return nil, fmt.Errorf("list design gates %s: %w", what, err)
	}
	defer rows.Close()
	var gates []DesignGate
	for rows.Next() {
		gate, err := scanGate(rows)
		if err != nil {
			return nil, fmt.Errorf("scan design gate %s: %w", what, err)
		}
		// kept for one release: design-gate-rows
		if !gate.Step.Valid() {
			continue
		}
		gates = append(gates, gate)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list design gates %s: %w", what, err)
	}
	return gates, nil
}

// PutGate writes the gate of one step of one issue, which is the record's key, keeping the row's
// shape itself: an approval's mark and digest are written only with the approval, a told changes
// request's reason and mark only with its version, a basis's approval only while it is not
// pending, a kept person's approval only while a basis stands, and a verdict and the told standing
// only in hash mode (scanGate). A gate with no basis writes every basis column null, its root
// version among them, which is how a basis that ended leaves the row, and a gate in version mode
// writes every verdict column null. digest_owed is the database's to derive, and no write names it.
// It is the single writer of every gate change, so it is also the only place ever_opened can rise.
//
// A gate built with no step is written as DesignStepSpec (DesignStep.OrSpec, the one place that
// rule is written). Go names no missing field at build time, so a caller that forgets the step
// would otherwise be found only by the stored column's check, at run time, in whatever deployment
// reached that path first. A basis that names no ancestor, document, version or registration time,
// or a pending one that names no request, is refused for the same reason: the readers that find a
// step by its basis (GatesForBasisArtifact, GatesByPendingAsk, GatesRestingOn) and the waiting
// line's moment (TreeGate.OpenedAt) read each. A verdict that names no version is refused too:
// the version is the one GateOpen holds against the latest.
func (s *Postgres) PutGate(ctx context.Context, tx pgx.Tx, gate DesignGate) error {
	step := gate.Step.OrSpec()
	approvedSeq, approvedAt := markValues(gate.ApprovedMark)
	if gate.ApprovedVersion == nil {
		approvedSeq, approvedAt = nil, nil
	}
	toldSeq, toldAt := markValues(gate.ToldChangesMark)
	toldReason := gate.ToldChangesReason
	if gate.ToldChangesVersion == nil {
		toldSeq, toldAt, toldReason = nil, nil, ""
	}
	var basisIssue, basisArtifact, basisVersion, basisSeq, basisAt, basisApprover, basisReason, basisSession, registeredAt, pendingAsk, rootVersion any
	var basisServes []string
	if basis := gate.Basis; basis != nil {
		switch {
		case basis.Issue == "" || basis.ArtifactID == "" || basis.Version <= 0:
			return fmt.Errorf("put design gate for %s: a basis names its ancestor, the ancestor's document and a version of it", gate.Issue)
		case basis.RegisteredAt.IsZero():
			return fmt.Errorf("put design gate for %s: a basis names the daemon's own time of its registration", gate.Issue)
		case basis.Pending != nil && basis.Pending.Ask == "":
			return fmt.Errorf("put design gate for %s: a pending basis names the approval request it waits on", gate.Issue)
		}
		basisIssue, basisArtifact, basisVersion = basis.Issue, basis.ArtifactID, basis.Version
		basisServes, basisReason, basisSession, registeredAt = basis.Serves, basis.Reason, basis.Session, basis.RegisteredAt
		if basis.RootVersion > 0 {
			rootVersion = basis.RootVersion
		}
		if basis.Pending != nil {
			pendingAsk = basis.Pending.Ask
		} else {
			basisSeq, basisAt = markValues(basis.Approval)
			basisApprover = basis.Approver
		}
	}
	var keptVersion, keptSeq, keptAt any
	if kept := gate.KeptPerson; kept != nil && gate.OnBasis() {
		keptVersion = kept.Version
		keptSeq, keptAt = markValues(kept.Mark)
	}
	var approvedDigest any
	if gate.ApprovedVersion != nil {
		approvedDigest = nullableText(gate.ApprovedDigest)
	}
	var digestVersion, current, digest, digestSeq, digestAt, toldOpen any
	if verdict := gate.Verdict; verdict != nil {
		if verdict.Version <= 0 {
			return fmt.Errorf("put design gate for %s: a verdict names the version of the document it is for", gate.Issue)
		}
		digestVersion, current, digest = verdict.Version, verdict.Current, nullableText(verdict.Digest)
		digestSeq, digestAt = markValues(verdict.Mark)
		if gate.ToldOpen != nil {
			toldOpen = *gate.ToldOpen
		}
	}
	// ever_opened only ever rises: the write ORs what the row holds with what this gate opens with,
	// because a changes request's write carries a gate whose approval it has just cleared and would
	// otherwise put out a mark a past approval lit. What counts as opened is the one statement of
	// it (GateOpen), which classify.DesignGateOpen calls too, and which reads a step a basis opened
	// as open. rests_on only ever grows, for the same reason: each ancestor a basis opened the step
	// on is rested on until a re-admission deletes the row (DesignGate.RestsOn), and a registration
	// builds the step afresh, carrying the one ancestor it opens the step on. So the write keeps
	// every ancestor the row names and adds those the gate names that it does not, in the order
	// each was first written, and a write that carries none takes nothing away.
	//
	// basis_moves is the write's own count of the basis moving (DesignGate.BasisMoves): a new
	// row starts at one where it carries a basis and at zero where it does not, and a write over a
	// row adds one where the basis it writes differs from the row's in its ancestor, document,
	// version or request, which counts a basis set on a row that had none and the end of one, and
	// adds nothing otherwise. The gate's own value is never written.
	_, err := tx.Exec(ctx, `insert into design_gates (issue, step, artifact_id, latest_version, approved_version, approved_seq, approved_at,
		told_changes_version, told_changes_reason, told_changes_seq, told_changes_at, ever_opened,
		basis_issue, basis_artifact_id, basis_version, basis_approved_seq, basis_approved_at, basis_approver, basis_serves,
		basis_reason, basis_session, basis_registered_at, basis_pending_ask, kept_person_version, kept_person_seq, kept_person_at, rests_on,
		basis_moves, latest_digest_version, approval_current, latest_digest, latest_digest_seq, latest_digest_at, approved_digest, told_open,
		basis_root_version, carried)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12,
		$13, $14, $15, $16, $17, $18, $19::text[], $20, $21, $22, $23, $24, $25, $26, nullif($27::text[], '{}'),
		case when $13::text is null then 0 else 1 end, $28, $29, $30, $31, $32, $33, $34, $35, $36)
		on conflict (issue, step) do update set artifact_id = excluded.artifact_id,
		latest_version = excluded.latest_version, approved_version = excluded.approved_version,
		approved_seq = excluded.approved_seq, approved_at = excluded.approved_at,
		told_changes_version = excluded.told_changes_version, told_changes_reason = excluded.told_changes_reason,
		told_changes_seq = excluded.told_changes_seq, told_changes_at = excluded.told_changes_at,
		ever_opened = design_gates.ever_opened or excluded.ever_opened,
		basis_issue = excluded.basis_issue, basis_artifact_id = excluded.basis_artifact_id, basis_version = excluded.basis_version,
		basis_approved_seq = excluded.basis_approved_seq, basis_approved_at = excluded.basis_approved_at,
		basis_approver = excluded.basis_approver, basis_serves = excluded.basis_serves, basis_reason = excluded.basis_reason,
		basis_session = excluded.basis_session, basis_registered_at = excluded.basis_registered_at,
		basis_pending_ask = excluded.basis_pending_ask, kept_person_version = excluded.kept_person_version,
		kept_person_seq = excluded.kept_person_seq, kept_person_at = excluded.kept_person_at,
		latest_digest_version = excluded.latest_digest_version, approval_current = excluded.approval_current,
		latest_digest = excluded.latest_digest, latest_digest_seq = excluded.latest_digest_seq, latest_digest_at = excluded.latest_digest_at,
		approved_digest = excluded.approved_digest, told_open = excluded.told_open, basis_root_version = excluded.basis_root_version,
		carried = excluded.carried,
		rests_on = (select array_agg(ancestor order by first) from (
			select ancestor, min(place) as first
			from unnest(coalesce(design_gates.rests_on, '{}') || coalesce(excluded.rests_on, '{}')) with ordinality as named (ancestor, place)
			group by ancestor) as kept),
		basis_moves = design_gates.basis_moves + case
			when (design_gates.basis_issue, design_gates.basis_artifact_id, design_gates.basis_version, design_gates.basis_pending_ask)
				is distinct from (excluded.basis_issue, excluded.basis_artifact_id, excluded.basis_version, excluded.basis_pending_ask) then 1
			else 0 end`,
		gate.Issue, string(step), gate.ArtifactID, gate.LatestVersion, gate.ApprovedVersion, approvedSeq, approvedAt,
		gate.ToldChangesVersion, toldReason, toldSeq, toldAt,
		gate.EverOpened || GateOpen(gate),
		basisIssue, basisArtifact, basisVersion, basisSeq, basisAt, basisApprover, basisServes,
		basisReason, basisSession, registeredAt, pendingAsk, keptVersion, keptSeq, keptAt, gate.RestsOn,
		digestVersion, current, digest, digestSeq, digestAt, approvedDigest, toldOpen, rootVersion, gate.Carried)
	if err != nil {
		return fmt.Errorf("put design gate for %s: %w", gate.Issue, err)
	}
	noteRecordWrite(ctx)
	return nil
}

// A row keeps a decline as three columns and Go as one optional value (RootAsk.Decline): declined
// is the column that says there is one, and the note and the words are its two parts, each null
// where Dispatch recorded none. The scan below builds the value from the three, and the write
// takes it apart again.
const rootAskColumns = `issue, ask, coalesce(kind, ''), coalesce(artifact, ''), open, seq, coalesce(waiting_on, ''), waiting_on_seq,
	coalesce(closed_by, ''), closed_seq, by_tree, person_seq, person_answer_seq, declined, coalesce(declined_note, ''), coalesce(declined_words, '')`

func scanRootAsk(row scanner) (RootAsk, error) {
	var ask RootAsk
	var declined bool
	var decline AskDecline
	err := row.Scan(&ask.Issue, &ask.Ask, &ask.Kind, &ask.Artifact, &ask.Open, &ask.Seq, &ask.WaitingOn, &ask.WaitingOnSeq, &ask.ClosedBy,
		&ask.ClosedSeq, &ask.ByTree, &ask.PersonSeq, &ask.PersonAnswerSeq, &declined, &decline.Note, &decline.Words)
	if err == nil && declined {
		ask.Decline = &decline
	}
	return ask, err
}

func (s *Postgres) RootAsk(ctx context.Context, tx pgx.Tx, issue, ask string) (*RootAsk, error) {
	row, err := scanRootAsk(tx.QueryRow(ctx, `select `+rootAskColumns+` from root_asks where issue = $1 and ask = $2`, issue, ask))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read ask %s of %s: %w", ask, issue, err)
	}
	return &row, nil
}

func (s *Postgres) PutRootAsk(ctx context.Context, tx pgx.Tx, ask RootAsk) error {
	declined, note, words := false, "", ""
	if ask.Decline != nil {
		declined, note, words = true, ask.Decline.Note, ask.Decline.Words
	}
	tag, err := tx.Exec(ctx, `insert into root_asks (issue, ask, kind, artifact, open, seq, waiting_on, waiting_on_seq, closed_by, closed_seq,
		by_tree, person_seq, person_answer_seq, declined, declined_note, declined_words)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16)
		on conflict (issue, ask) do update set kind = excluded.kind, artifact = excluded.artifact, open = excluded.open, seq = excluded.seq,
		waiting_on = excluded.waiting_on, waiting_on_seq = excluded.waiting_on_seq, closed_by = excluded.closed_by,
		closed_seq = excluded.closed_seq, by_tree = excluded.by_tree,
		person_seq = excluded.person_seq, person_answer_seq = excluded.person_answer_seq,
		declined = excluded.declined, declined_note = excluded.declined_note, declined_words = excluded.declined_words
		where root_asks.seq <= excluded.seq and root_asks.waiting_on_seq <= excluded.waiting_on_seq
		and root_asks.closed_seq <= excluded.closed_seq and root_asks.person_seq <= excluded.person_seq
		and root_asks.person_answer_seq <= excluded.person_answer_seq`,
		ask.Issue, ask.Ask, nullableText(ask.Kind), nullableText(ask.Artifact), ask.Open, ask.Seq, nullableText(ask.WaitingOn), ask.WaitingOnSeq,
		nullableText(ask.ClosedBy), ask.ClosedSeq, ask.ByTree, ask.PersonSeq, ask.PersonAnswerSeq,
		declined, nullableText(note), nullableText(words))
	if err != nil {
		return fmt.Errorf("put ask %s of %s: %w", ask.Ask, ask.Issue, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

func (s *Postgres) RootAsks(ctx context.Context, tx pgx.Tx, issues []string) (map[string][]RootAsk, error) {
	asks := make(map[string][]RootAsk, len(issues))
	if len(issues) == 0 {
		return asks, nil
	}
	rows, err := tx.Query(ctx, `select `+rootAskColumns+` from root_asks where issue = any($1) order by issue, ask`, issues)
	if err != nil {
		return nil, fmt.Errorf("read the asks of %d issues: %w", len(issues), err)
	}
	defer rows.Close()
	for rows.Next() {
		ask, err := scanRootAsk(rows)
		if err != nil {
			return nil, fmt.Errorf("read the asks of %d issues: %w", len(issues), err)
		}
		asks[ask.Issue] = append(asks[ask.Issue], ask)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the asks of %d issues: %w", len(issues), err)
	}
	return asks, nil
}

func (s *Postgres) StartHandout(ctx context.Context, tx pgx.Tx, issue string) error {
	// A root recorded before the catch-up cursor existed gets one at its first handout from this
	// release (caught_up_seq 0, read from the handout), since this release took in everything up to it.
	tag, err := tx.Exec(ctx, `update issues i set declared_seq = null, declared_at = null, caught_up_seq = coalesce(i.caught_up_seq, 0),
		handout_seq = greatest(i.handout_seq, i.last_dispatch_seq,
		coalesce(i.awaiting_since_seq, 0),
		coalesce((select c.claim_seq from dispatch_claims c where c.key = i.key), 0),
		coalesce((select max(greatest(a.seq, a.waiting_on_seq, a.closed_seq, a.person_seq, a.person_answer_seq)) from root_asks a where a.issue = i.key), 0),
		-- max over the issue's gate rows, one for each step it gates: the handout takes in the
		-- newest review the record holds of any of them, and a scalar subquery of several rows
		-- would refuse the handout instead. A person's approval a basis holds apart
		-- (kept_person_seq) is one of them; the basis's own approval is a place in the
		-- ancestor's event log, not this issue's, and is no part of it.
		coalesce((select max(greatest(coalesce(g.approved_seq, 0), coalesce(g.told_changes_seq, 0), coalesce(g.kept_person_seq, 0))) from design_gates g where g.issue = i.key), 0))
		where i.key = $1`, issue)
	if err != nil {
		return fmt.Errorf("start a handout to %s: %w", issue, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

func (s *Postgres) RestartCaughtUp(ctx context.Context, tx pgx.Tx, issue string) error {
	tag, err := tx.Exec(ctx, `update issues set caught_up_seq = 0 where key = $1`, issue)
	if err != nil {
		return fmt.Errorf("restart the catch-up cursor of %s: %w", issue, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

const assignmentColumns = `issue_key, experiment, unit, variant, mode, drawn_at, carried, plan`

// scanAssignment reads an assignment row with the issue it is keyed by, since the readers of many
// issues' rows group by that key and the reader of one issue's rows already knows it.
func scanAssignment(row scanner) (string, Assignment, error) {
	var issue string
	var assignment Assignment
	var drawnAt *time.Time
	if err := row.Scan(&issue, &assignment.Experiment, &assignment.Unit, &assignment.Variant,
		&assignment.Mode, &drawnAt, &assignment.Carried, &assignment.Plan); err != nil {
		return "", Assignment{}, err
	}
	if drawnAt != nil {
		utc := drawnAt.UTC()
		assignment.DrawnAt = &utc
	}
	return issue, assignment, nil
}

// PutAssignments records what issue's unit runs each of rows' experiments under, once: the insert
// does nothing where a row for that issue and experiment stands, so an experiment the unit has
// been running under keeps the arm, the mode, the instant and the plan it was drawn with, whatever
// the project's file says by now. Nothing here ever updates a row. It reports how many rows it
// wrote.
//
// The write is guarded by the issue's own record, which it selects from: a key the daemon holds no
// record for — an operator's spawn, whose tree's root the daemon never recorded — writes no row
// and raises nothing. Without the guard the row's foreign key would refuse such a write instead,
// and an operator's tree would fail its admission rather than quietly run under no recorded arm.
func (s *Postgres) PutAssignments(ctx context.Context, tx pgx.Tx, issue string, rows []Assignment) (int, error) {
	if len(rows) == 0 {
		return 0, nil
	}
	experiments := make([]string, len(rows))
	units := make([]string, len(rows))
	variants := make([]string, len(rows))
	modes := make([]string, len(rows))
	drawnAt := make([]*time.Time, len(rows))
	carried := make([]bool, len(rows))
	plans := make([]string, len(rows))
	for i, row := range rows {
		experiments[i], units[i] = row.Experiment, row.Unit
		variants[i], modes[i] = row.Variant, row.Mode
		drawnAt[i], carried[i] = row.DrawnAt, row.Carried
		plans[i] = row.Plan
	}
	tag, err := tx.Exec(ctx, `insert into experiment_assignments (issue_key, experiment, unit, variant, mode, drawn_at, carried, plan)
		select target.key, drawn.experiment, drawn.unit, drawn.variant, drawn.mode, drawn.drawn_at, drawn.carried, drawn.plan
		from issues target
		cross join unnest($2::text[], $3::text[], $4::text[], $5::text[], $6::timestamptz[], $7::boolean[], $8::text[])
			as drawn(experiment, unit, variant, mode, drawn_at, carried, plan)
		where target.key = $1
		on conflict (issue_key, experiment) do nothing`,
		issue, experiments, units, variants, modes, drawnAt, carried, plans)
	if err != nil {
		return 0, fmt.Errorf("record %d experiment assignments of %s: %w", len(rows), issue, err)
	}
	return int(tag.RowsAffected()), nil
}

// CarryAssignments settles the assignments of key, a child handed over as a tree of its own, from
// the tree it left. The copy comes first: every tree-unit assignment row of from's root, onto key
// with its arm, its mode and its instant verbatim and the carried mark set, so the work that has
// been running under those arms goes on running under them. Then each experiment of settled — the
// experiments declared at the hand-over — is written at no variant, no mode and no instant, under
// the same write-once insert, so it lands only for an experiment the copy left unwritten: an
// experiment the old tree held a tree row for keeps the copy, and one it held none for is settled
// here at no variant and is never drawn for later. A row key already holds stands either way. It
// reports how many rows the two wrote.
//
// Only the tree rows are copied. A tree row is the whole tree's answer, which every issue of the
// tree is shown (internal/projection's assignmentViews) and which a launch of any of them reads
// off the root's key, so the child takes it on as the root of its own tree. An issue row of the
// old root is that one issue's own answer, drawn for it and read back under its own key alone: it
// says nothing about the child, which held no row of its own for that experiment and so ran in no
// arm of it before the hand-over. Copied, the child would run in the old root's arm afterwards
// and be marked as having carried it, where the settling below is what answers for it — at no
// variant, as for any experiment the tree it left held no row for.
//
// The driver row is the old tree's lifecycle row, under project, the normalized runtime token
// tree_lifecycles is keyed by (issues.project is the Dispatch key). A tree with no such row was
// never opened and hands nothing over, so key is drawn for at its own first open. The old tree's
// root record is not required — an operator opened a tree the daemon recorded no root for —
// since the copy reads the assignment rows themselves, of which such a tree has none, and the
// settled rows then answer for it. key's own record is required, as PutAssignments' target is: a
// child the daemon holds no record of takes no row and raises nothing.
func (s *Postgres) CarryAssignments(ctx context.Context, tx pgx.Tx, project, key, from string, settled []DeclaredExperiment) (int, error) {
	tag, err := tx.Exec(ctx, `insert into experiment_assignments (issue_key, experiment, unit, variant, mode, drawn_at, carried)
		select target.key, source.experiment, source.unit, source.variant, source.mode, source.drawn_at, true
		from tree_lifecycles life
		join issues target on target.key = $2
		join experiment_assignments source on source.issue_key = $3 and source.unit = 'tree'
		where life.project = $1 and life.tree = $3
		on conflict (issue_key, experiment) do nothing`, project, key, from)
	if err != nil {
		return 0, fmt.Errorf("carry the experiment assignments of %s to %s: %w", from, key, err)
	}
	written := int(tag.RowsAffected())
	if len(settled) == 0 {
		return written, nil
	}
	experiments := make([]string, len(settled))
	units := make([]string, len(settled))
	for i, row := range settled {
		experiments[i], units[i] = row.Experiment, row.Unit
	}
	tag, err = tx.Exec(ctx, `insert into experiment_assignments (issue_key, experiment, unit, variant, mode, drawn_at, carried)
		select target.key, declared.experiment, declared.unit, '', '', null::timestamptz, true
		from tree_lifecycles life
		join issues target on target.key = $2
		cross join unnest($4::text[], $5::text[]) as declared(experiment, unit)
		where life.project = $1 and life.tree = $3
		on conflict (issue_key, experiment) do nothing`, project, key, from, experiments, units)
	if err != nil {
		return 0, fmt.Errorf("settle %d experiments of %s at the hand-over out of %s: %w", len(settled), key, from, err)
	}
	return written + int(tag.RowsAffected()), nil
}

// AssignmentsOf is every assignment recorded for issue, in experiment order, so two reads of one
// unit agree. An issue with no assignment gives none. It is the one-unit read of AssignmentsFor,
// and no method of the Store interface: nothing the daemon runs reads one unit's rows alone — a
// launch reads a tree's and an issue's in one call, the state reads its project's rows — so the
// tests that check what one unit was recorded read the store itself.
func (s *Postgres) AssignmentsOf(ctx context.Context, tx pgx.Tx, issue string) ([]Assignment, error) {
	assignments, err := s.AssignmentsFor(ctx, tx, []string{issue})
	return assignments[issue], err
}

// AssignmentsFor is the assignments of each of issues, by issue and then experiment, in one read;
// an issue with no assignment has no entry, and an empty list reads nothing. It is the read of one
// or two keys a launch makes; a reader of every issue's answers asks Assignments.
func (s *Postgres) AssignmentsFor(ctx context.Context, tx pgx.Tx, issues []string) (map[string][]Assignment, error) {
	if len(issues) == 0 {
		return map[string][]Assignment{}, nil
	}
	rows, err := tx.Query(ctx, `select `+assignmentColumns+` from experiment_assignments
		where issue_key = any($1) order by issue_key, experiment`, issues)
	return assignmentsByIssue(rows, err, fmt.Sprintf("%d issues", len(issues)), len(issues))
}

// Assignments is every experiment assignment the record holds for the issues of the Dispatch
// project, by issue and then experiment, in one read. The database is shared by every project's
// daemon (internal/daemon's workflow), and a row is keyed by an issue of it
// (experiment_assignments.issue_key references issues(key) on delete cascade), so the issue's own
// record is where its project is written and the join is what keeps one daemon's state out of
// another's rows. The state's projection asks this rather than AssignmentsFor over every issue it
// has in hand: the join selects the same rows and costs no parameter the size of the table.
func (s *Postgres) Assignments(ctx context.Context, tx pgx.Tx, project string) (map[string][]Assignment, error) {
	rows, err := tx.Query(ctx, `select `+assignmentColumns+` from experiment_assignments
		join issues on issues.key = experiment_assignments.issue_key
		where issues.project = $1
		order by issue_key, experiment`, project)
	return assignmentsByIssue(rows, err, "every issue of "+project, 0)
}

// assignmentsByIssue groups the rows of an assignment query under the issue each is keyed by,
// keeping the query's order within each issue. err is the query's own failure, read here so each
// reader above is one statement; what names the rows a failure is about, and size is the number
// of issues the caller expects.
func assignmentsByIssue(rows pgx.Rows, err error, what string, size int) (map[string][]Assignment, error) {
	if err != nil {
		return nil, fmt.Errorf("read the experiment assignments of %s: %w", what, err)
	}
	defer rows.Close()
	assignments := make(map[string][]Assignment, size)
	for rows.Next() {
		issue, assignment, err := scanAssignment(rows)
		if err != nil {
			return nil, fmt.Errorf("read the experiment assignments of %s: %w", what, err)
		}
		assignments[issue] = append(assignments[issue], assignment)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the experiment assignments of %s: %w", what, err)
	}
	return assignments, nil
}

func (s *Postgres) Declare(ctx context.Context, tx pgx.Tx, issue string, mark EventMark) error {
	if mark.Seq <= 0 {
		return fmt.Errorf("declare a hand-back of %s: the hand-back has no sequence", issue)
	}
	var at any
	if !mark.At.IsZero() {
		at = mark.At
	}
	// The time is the newest hand-back's: an older one keeps the newer's, and the same hand-back
	// read again keeps the time it already had when this read gives none.
	tag, err := tx.Exec(ctx, `update issues set declared_seq = greatest(coalesce(declared_seq, $2), $2),
		declared_at = case when declared_seq is null or $2 > declared_seq then $3::timestamptz
			when $2 = declared_seq then coalesce($3::timestamptz, declared_at) else declared_at end
		where key = $1`, issue, mark.Seq, at)
	if err != nil {
		return fmt.Errorf("declare a hand-back of %s at %d: %w", issue, mark.Seq, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

func (s *Postgres) TakeInThrough(ctx context.Context, tx pgx.Tx, issue string, seq int64) error {
	tag, err := tx.Exec(ctx, `update issues set handout_seq = greatest(handout_seq, $2),
		declared_at = case when declared_seq <= $2 then null else declared_at end,
		declared_seq = case when declared_seq <= $2 then null else declared_seq end
		where key = $1`, issue, seq)
	if err != nil {
		return fmt.Errorf("take in the hand-backs of %s through %d: %w", issue, seq, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

func (s *Postgres) ClearDeclared(ctx context.Context, tx pgx.Tx, issue string) error {
	tag, err := tx.Exec(ctx, `update issues set declared_seq = null, declared_at = null where key = $1`, issue)
	if err != nil {
		return fmt.Errorf("clear the hand-back of %s: %w", issue, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

func (s *Postgres) CaughtUpSeq(ctx context.Context, tx pgx.Tx, issue string) (int64, bool, error) {
	var seq *int64
	if err := tx.QueryRow(ctx, `select caught_up_seq from issues where key = $1`, issue).Scan(&seq); err != nil {
		return 0, false, fmt.Errorf("read the catch-up cursor of %s: %w", issue, err)
	}
	if seq == nil {
		return 0, false, nil
	}
	return *seq, true, nil
}

func (s *Postgres) SetCaughtUp(ctx context.Context, tx pgx.Tx, issue string, seq int64) error {
	if seq < 0 {
		return fmt.Errorf("set the catch-up cursor of %s: sequence %d is negative", issue, seq)
	}
	tag, err := tx.Exec(ctx, `update issues set caught_up_seq = greatest(coalesce(caught_up_seq, 0), $2) where key = $1`, issue, seq)
	if err != nil {
		return fmt.Errorf("set the catch-up cursor of %s at %d: %w", issue, seq, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

// nullableText is text, or SQL null when it is empty.
func nullableText(text string) any {
	if text == "" {
		return nil
	}
	return text
}

// Slots is every slot of the database, in slot order, each with the time its holder began to wait
// on another issue while it keeps the slot, where the pass marked one (Slot.WaitsSince, the row of
// slot_waits that goes with the slot's).
func (s *Postgres) Slots(ctx context.Context, tx pgx.Tx) ([]Slot, error) {
	rows, err := tx.Query(ctx, `select slots.issue, slots.index, slots.admitted_at, slot_waits.since from slots
		left join slot_waits on slot_waits.issue = slots.issue order by slots.index, slots.issue`)
	if err != nil {
		return nil, fmt.Errorf("list slots: %w", err)
	}
	defer rows.Close()
	slots := []Slot{}
	for rows.Next() {
		var slot Slot
		var waitsSince *time.Time
		if err := rows.Scan(&slot.Issue, &slot.Index, &slot.AdmittedAt, &waitsSince); err != nil {
			return nil, fmt.Errorf("list slots: %w", err)
		}
		if waitsSince != nil {
			utc := waitsSince.UTC()
			slot.WaitsSince = &utc
		}
		slots = append(slots, slot)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list slots: %w", err)
	}
	return slots, nil
}

// MarkSlotWait writes or deletes issue's row of slot_waits (Slot.WaitsSince): the insert keeps a
// row that stands, so a wait keeps the moment it began across every pass that reads it again, and
// a holder holding no slot has no row to write, since the row references the slot's and goes
// with it.
func (s *Postgres) MarkSlotWait(ctx context.Context, tx pgx.Tx, issue string, waits bool, at time.Time) error {
	if !waits {
		if _, err := tx.Exec(ctx, "delete from slot_waits where issue = $1", issue); err != nil {
			return fmt.Errorf("clear the wait of %s's slot holder: %w", issue, err)
		}
		return nil
	}
	if _, err := tx.Exec(ctx, `insert into slot_waits (issue, since) select issue, $2 from slots where issue = $1
		on conflict (issue) do nothing`, issue, at); err != nil {
		return fmt.Errorf("mark the wait of %s's slot holder begun at %s: %w", issue, at, err)
	}
	return nil
}

// PutSlot grants issue its slot, or moves it to another index. With the state events on
// (PublishState) it reads the index the issue holds with its row locked, and where the write moved
// it queues the state change naming the slot: null to the index for a grant, one index to another
// for a move, none for an index written again. The read and the upsert are two statements for the
// reason PutIssue's are, and the switch decides the read and the queue alone, as in PutIssue. The
// row is due at the transaction's own time, now(), read with the write.
func (s *Postgres) PutSlot(ctx context.Context, tx pgx.Tx, slot Slot) error {
	state := s.state.Load()
	var held *int
	if state != nil {
		if err := tx.QueryRow(ctx, "select index from slots where issue = $1 for update", slot.Issue).Scan(&held); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("put slot for %s: read the slot it holds: %w", slot.Issue, err)
		}
	}
	var due time.Time
	if err := tx.QueryRow(ctx, `insert into slots (issue, index, admitted_at) values ($1, $2, $3)
		on conflict (issue) do update set index = excluded.index, admitted_at = excluded.admitted_at
		returning now()`, slot.Issue, slot.Index, slot.AdmittedAt).Scan(&due); err != nil {
		return fmt.Errorf("put slot for %s: %w", slot.Issue, err)
	}
	noteRecordWrite(ctx)
	if state == nil || (held != nil && *held == slot.Index) {
		return nil
	}
	old := stateevent.Null
	if held != nil {
		old = json.RawMessage(strconv.Itoa(*held))
	}
	return s.queueStateChange(ctx, tx, state, keyProject(slot.Issue), slot.Issue,
		[]StateFieldChange{{Field: StateFieldSlot, Old: old, New: json.RawMessage(strconv.Itoa(slot.Index))}}, due)
}

// ReleaseSlot takes issue's slot away. The delete returns the index it took and the transaction's
// own time, now(), and with the state events on (PublishState) the release queues the state change
// naming the slot, from that index to null, due at that time (slotReleased). A release of an issue
// holding no slot deletes nothing and queues nothing.
func (s *Postgres) ReleaseSlot(ctx context.Context, tx pgx.Tx, issue string) error {
	if err := s.slotReleased(ctx, tx, issue, tx.QueryRow(ctx, `delete from slots where issue = $1 returning index, now()`, issue)); err != nil {
		return fmt.Errorf("release slot for %s: %w", issue, err)
	}
	return nil
}

// ReleaseSlotForWait deletes the row and writes the mark in one statement, because the two are
// one fact: the delete's returning feeds the update, so a transaction can neither take the row
// away without the mark nor mark an issue that kept its row. An issue holding no row is marked
// by neither, which is the truth about it — nothing released it for a wait. The statement returns
// the index the delete took and the transaction's own time, and with the state events on
// (PublishState) the release queues the state change naming the slot, as ReleaseSlot's does.
func (s *Postgres) ReleaseSlotForWait(ctx context.Context, tx pgx.Tx, issue string, at time.Time) error {
	if err := s.slotReleased(ctx, tx, issue, tx.QueryRow(ctx, `with released as (delete from slots where issue = $1 returning issue, index),
			marked as (update issues set released_for_wait_at = $2 from released where issues.key = released.issue)
		select index, now() from released`, issue, at)); err != nil {
		return fmt.Errorf("release the slot of %s for what it waits on: %w", issue, err)
	}
	return nil
}

// slotReleased reads the index and the time a release's delete of issue's slot returned (deleted),
// keeps that the release wrote a record admission reads (noteRecordWrite), and with the state
// events on queues the state change naming the slot (queueSlotRelease). A delete that found no
// slot returns no row, keeps nothing and queues nothing.
func (s *Postgres) slotReleased(ctx context.Context, tx pgx.Tx, issue string, deleted pgx.Row) error {
	var index int
	var due time.Time
	if err := deleted.Scan(&index, &due); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	}
	noteRecordWrite(ctx)
	state := s.state.Load()
	if state == nil {
		return nil
	}
	return s.queueSlotRelease(ctx, tx, state, issue, index, due)
}

// queueSlotRelease queues the state change of a release of issue's slot, carrying state's run: the
// slot, from index, the index the release's delete took, to null, due at due, the time that delete
// returned. A slot names its issue by key alone, so the change is queued on the lane of the
// project the key names (keyProject).
func (s *Postgres) queueSlotRelease(ctx context.Context, tx pgx.Tx, state *statePublication, issue string, index int, due time.Time) error {
	return s.queueStateChange(ctx, tx, state, keyProject(issue), issue,
		[]StateFieldChange{{Field: StateFieldSlot, Old: json.RawMessage(strconv.Itoa(index)), New: stateevent.Null}}, due)
}

// keyProject is the Dispatch project of an issue key, the part before its hyphen, read as DueRows
// reads a row's project (split_part(outbox.issue, '-', 1)). A slot names its issue by key alone,
// so its state change is queued on the lane of the project the key names.
func keyProject(key string) string {
	project, _, _ := strings.Cut(key, "-")
	return project
}

func (s *Postgres) ClearReleasedForWait(ctx context.Context, tx pgx.Tx, issue string) error {
	tag, err := tx.Exec(ctx, "update issues set released_for_wait_at = null where key = $1", issue)
	if err != nil {
		return fmt.Errorf("clear the release of %s's slot for what it waits on: %w", issue, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

// ReleaseTreeSlots's delete returns each slot it took, its issue and its index, with the
// transaction's own time, now(), and with the state events on (PublishState) the release queues,
// slot by slot in the order it answers them, the state change naming that slot, as ReleaseSlot's
// does (queueSlotRelease). A tree holding no slot deletes nothing and queues nothing.
func (s *Postgres) ReleaseTreeSlots(ctx context.Context, tx pgx.Tx, tree string) ([]string, error) {
	tag, err := tx.Exec(ctx, "update issues set released_for_wait_at = null where tree = $1 and released_for_wait_at is not null", tree)
	if err != nil {
		return nil, fmt.Errorf("clear the releases for a wait of %s's tree: %w", tree, err)
	}
	noteRowsWritten(ctx, tag)
	type releasedSlot struct {
		issue string
		index int
		due   time.Time
	}
	rows, err := tx.Query(ctx, `with released as (delete from slots using issues
		where slots.issue = issues.key and issues.tree = $1 returning slots.issue, slots.index)
		select issue, index, now() from released order by index, issue`, tree)
	if err != nil {
		return nil, fmt.Errorf("release the slots of %s's tree: %w", tree, err)
	}
	slots, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (releasedSlot, error) {
		var slot releasedSlot
		err := row.Scan(&slot.issue, &slot.index, &slot.due)
		return slot, err
	})
	if err != nil {
		return nil, fmt.Errorf("release the slots of %s's tree: %w", tree, err)
	}
	if len(slots) > 0 {
		noteRecordWrite(ctx)
	}
	state := s.state.Load()
	released := make([]string, 0, len(slots))
	for _, slot := range slots {
		released = append(released, slot.issue)
		if state == nil {
			continue
		}
		if err := s.queueSlotRelease(ctx, tx, state, slot.issue, slot.index, slot.due); err != nil {
			return nil, fmt.Errorf("release the slot of %s in %s's tree: %w", slot.issue, tree, err)
		}
	}
	return released, nil
}

// roleHoldingStates and roleHoldingSources are the claim rows whose session holds its role, as
// pairs a statement reads together (claims.state, claims.suspended_by): each state and suspension
// source, the empty source of a claim that is not suspended among them, that supervise.HoldsRole
// answers true for. They are derived from that one rule over every state and source the supervise
// package declares, which are every value the claims table's checks allow, so no statement spells
// the rule again and a state or a source added there is read here with nothing added. So a claim
// the idle release or a pause's stop suspended (supervise.SuspendedByReleased) holds its role, and
// so does one launched again over the session it kept; a failed or a retired claim holds none, and
// neither does one any other source suspended.
var roleHoldingStates, roleHoldingSources = roleHoldingPairs()

// The outbox's runnable predicates are one SQL text, so the lanes' list of due rows (DueRows), their
// claim (ClaimRow), the state report's held rows (HeldRows, PauseHeldRows) and the resume's mark of
// the rows its pause held (MarkPauseHeldRows) can never disagree about which row may run. Each
// refers to the statement's first seven parameters, which outboxDueArgs supplies — $1 is now, $2
// to $4 and $6 the kinds the ordering rules name, $5 the lifecycle lane's kinds, $7 the state
// lane's kinds — so a statement embedding one numbers its own parameters from $8; the pause rule
// (outboxPauseFree) refers to none. The outer table is `outbox`, unaliased, which the rules'
// subqueries name.

// outboxUnleasedDue is a row due at $1 that no live lease holds.
const outboxUnleasedDue = `outbox.next_at <= $1 and (outbox.lease_until is null or outbox.lease_until <= $1)`

// outboxInOrder is the five rules that hold a due row back behind something else of its issue. An
// issue's Dispatch status writes run one at a time in the order they were made: a status row waits
// while an older one for the same issue is unfinished, because each carries the status its
// predecessor leaves, and a newer write run first would find the board short of it and finish
// unwritten as though a human had moved it. A status row also waits while an older
// close_wait_publish row of the issue is unfinished: the close on the checks queues close-wait.md's
// last version before the done (CloseWaitPublish), and Dispatch refuses an upload to a closed
// issue, so a done run while the publish backs off for its retry would leave the document saying
// the closed issue still waits. A start of an issue's role waits while an older
// issue_branch row of the issue is unfinished, so no role starts before its issue's branch exists
// on GitHub (IssueBranch), and a create GitHub keeps failing holds the issue's roles back while
// the row retries, until it passes or a refusal for good ends it (internal/daemon's
// permanentRefusal). A task_branch row holds no start: a task's branch serves the steps of that task
// alone (TaskBranch). A start of an issue's role also waits while an older issue_release row of the
// issue is in the outbox, and, once that release is committed, while its teardown row is, whatever
// the start's age, so no role starts in the pod the release's teardown is about to take
// (IssueRelease). And a start marked as waiting for the issue's admission slot
// (SuperviseRequest.NeedsSlot) waits while the slots table names no slot of that issue: the
// admission cap counts the issues the daemon has started, and this row is the delivery that puts one to work, so
// it is where the cap is applied. The store repeats this last rule (its slotWaitingStart, which
// TestTheIdleRuleAndTheOutboxAgreeOnAStartWaitingForItsSlot holds to this one), so the idle release
// keeps no pod for such a start; what the start means for a backstop is the store's
// PodRecords.WaitsForItsSlot's to say. Supervise rows need no other such rule: a stop names the
// run it ends through the claim's own record of the newest start run against it
// (claims.last_start_row), so ordering them here would buy nothing that survives a retry the
// runtime delayed. And a state row ($7 is the state lane's kinds) waits while an unfinished state
// row of its project has a lower sequence: every state row carries the bare project key as its
// issue, and takes its sequence when its transaction commits (OutboxRow.StateSeq), so the
// project's one state lane publishes its rows strictly in sequence order (OutboxLane's comment on
// LaneState says what a failed row holds).
//
// The teardown rule has two halves. Before the release commits, a start waits only for an older
// teardown row. That is what makes a wake taken after a release recorded its role's claim as
// `released` start that role once, in the pod that comes back (store.IssueRelease passes over that
// wake's start). The lifecycle lane lists its rows by next_at and then by id, so without it a
// teardown on its backoff would let a newer start run first: the start would launch the role in
// the old pod, under the runtime's pod lock, and the teardown would then cancel the release. A
// start older than the teardown row still runs when it comes due: it is work the pod was given,
// and the teardown's read of the queued starts cancels the release for it (store.IssueRelease,
// releaseOvertaken), or passes over it while it waits for its slot (store's idleWaitingRow).
//
// Once the runtime's read under the pod's launch turn commits the release (issue_releases.committed,
// store.CommitIssueRelease), nothing cancels it, and the teardown's retry takes the pod whatever
// runs in it. So from that commit until the teardown finishes, every start of the issue waits,
// whatever its id: an older start that comes due during the teardown's backoff — a worker start
// whose slot came since, or a start on its own retry backoff — would otherwise launch its role in
// the pod the retry then takes. The mark is read by its issue alone, since its project column is
// the daemon's project name, not the Dispatch key an issue key starts with, and one issue key
// names one issue across projects. It is tied to the teardown row by its last_row, which is always
// its release's teardown (store.ReleaseIdleIssue writes the release's rows with the teardown last),
// so a teardown row of an earlier release still on the lane holds nothing for it, and the hold
// ends when the committed release's own row leaves the outbox. The teardown clears the mark before
// that, and its live lease holds the issue's other lifecycle rows until the row is gone
// (outboxLaneFree).
//
// Neither half can deadlock. Only a `start` is held. The release's own role stops are supervise
// rows of op `release`, below the teardown, and the teardown waits for no start: store's
// issueStopFences reads the stop ops and the claims that may hold a process, never a start row,
// and a committed teardown reads not even those, since store.IssueRelease answers a committed mark
// ReleaseActs first. A cancel's resumes are queued above the teardown row and run once it
// finishes, the teardown of a release that is over finishes at once (store.ReleaseOver), and a
// committed release is never cancelled (store.CancelIssueRelease refuses it).
//
// None of the five holds back any row but the ones it names. A row that is merely unclaimable
// takes no lease, and the lane rule (outboxLaneFree) blocks only on a live lease, so an issue whose
// worker start waits for a slot still runs its close's suspend, its Dispatch status writes and its
// notices as they come due. That is what lets a transition apply at once and hold only the start.
// The publish kind is written in as an SQL literal, as the pause rule's kinds are
// (pauseFreeClause), so no statement's parameters move.
var outboxInOrder = builtSQL(`not (outbox.kind = $2 and exists (select 1 from outbox older
			where older.kind = $2 and older.issue = outbox.issue and older.id < outbox.id))
		and not (outbox.kind = $2 and exists (select 1 from outbox publish
			where publish.kind = ` + sqlText(string(OutboxKindCloseWaitPublish)) + ` and publish.issue = outbox.issue and publish.id < outbox.id))
		and not (outbox.kind = $3 and outbox.payload->>'op' = 'start' and exists (select 1 from outbox branch
			where branch.kind = $4 and branch.issue = outbox.issue and branch.id < outbox.id))
		and not (outbox.kind = $3 and outbox.payload->>'op' = 'start' and exists (select 1 from outbox teardown
			where teardown.kind = $6 and teardown.issue = outbox.issue and (teardown.id < outbox.id
				or exists (select 1 from issue_releases mark
					where mark.issue = teardown.issue and mark.last_row = teardown.id and mark.committed))))
		and not (outbox.kind = $3 and outbox.payload->>'op' = 'start' and coalesce(outbox.payload->>'needsSlot', '') = 'true'
			and not exists (select 1 from slots where slots.issue = outbox.issue))
		and not (outbox.kind = any($7::text[]) and exists (select 1 from outbox earlier
			where earlier.kind = any($7::text[]) and earlier.issue = outbox.issue and earlier.state_seq < outbox.state_seq))`)

// outboxLaneFree is the rule that a lifecycle row ($5 is the lifecycle lane's kinds) runs only while
// no other lifecycle row of its issue is under a live lease. Each lifecycle row reads the issue and
// its claims and then acts on what it read — a start launches the role the issue's phase names, a
// suspend stops the roles a start launched, a workspace removal takes the workspace they used — and
// they were written to run one after another, each in the state its predecessor leaves (OutboxLane).
// A lifecycle lane runs its rows that way on its own, but a lane is one daemon's: with the rule in
// SQL, no daemon runs one of an issue's lifecycle rows beside another's lease of one — a daemon of
// an earlier release during an upgrade, which takes no project hold, beside this one, or this
// boot beside a lease a stopped daemon left, until that lease lapses — since a daemon lists and
// claims nothing of the issue's while another's lease is live. The state's held-rows read
// (HeldRows) is this rule negated, so what it shows held is exactly what the lanes hold back.
// Board rows are not under it: their lane runs them as they come due.
const outboxLaneFree = `not (outbox.kind = any($5::text[]) and exists (select 1 from outbox running
			where running.issue = outbox.issue and running.id <> outbox.id and running.kind = any($5::text[]) and running.lease_until > $1))`

// outboxPauseFree is the rule that a row a project's pause holds (pauseHolds) waits while an open
// pause names its project (decision 9 of dispatch://INFRA-3759). A row's project is the Dispatch
// key its issue column starts with, as DueRows scopes it, and project_pauses keys a pause by that
// same key, so a row of another project on the same database is never held. The rule is built
// once from pauseHolds with each kind and op written in as an SQL literal, so the one list is what
// holds the rows and no statement's parameters move. It reads:
//
//	not ((outbox.kind in ('notice', 'hook_prompt', …) or (outbox.kind = 'supervise' and outbox.payload->>'op' = 'start'))
//		and exists (select 1 from project_pauses pause
//			where pause.project = split_part(outbox.issue, '-', 1) and pause.ended_at is null))
//
// A held row takes no lease, so it keeps its place, spends no attempt and holds none of its
// issue's other rows back, as a start waiting for its slot does (outboxInOrder). A row a lane
// leased before the pause committed runs to its end; the pause's catch-up stops what it launches.
var outboxPauseFree = builtSQL(pauseFreeClause(pauseHolds))

// pauseFreeClause writes outboxPauseFree from the list of the rows a pause holds.
func pauseFreeClause(holds []pauseHold) string {
	var kinds, shapes []string
	for _, hold := range holds {
		if hold.op == "" {
			kinds = append(kinds, sqlText(string(hold.kind)))
			continue
		}
		shapes = append(shapes, `(outbox.kind = `+sqlText(string(hold.kind))+` and outbox.payload->>'op' = `+sqlText(string(hold.op))+`)`)
	}
	held := append([]string{`outbox.kind in (` + strings.Join(kinds, ", ") + `)`}, shapes...)
	return `not ((` + strings.Join(held, " or ") + `)
			and exists (select 1 from project_pauses pause
				where pause.project = split_part(outbox.issue, '-', 1) and pause.ended_at is null))`
}

// sqlText is s as an SQL string literal.
func sqlText(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

// outboxClaimable is a row a lane may run now: due, under no live lease, in order, with no other
// lifecycle row of its issue running, and not held by its project's pause.
var outboxClaimable builtSQL = outboxUnleasedDue + ` and ` + outboxInOrder + ` and ` + outboxLaneFree + ` and ` + outboxPauseFree

// lifecycleKindNames is the lifecycle lane's kinds as the outbox stores them, the $5 every
// statement embedding the predicates takes: the lane rule is the lifecycle lane's alone.
var lifecycleKindNames = kindNames(laneKinds[LaneLifecycle])

// stateKindNames is the state lane's kinds as the outbox stores them, the $7 every statement
// embedding the predicates takes: the sequence rule is the state lane's alone.
var stateKindNames = kindNames(laneKinds[LaneState])

// dueRowsSQL is DueRows' statement, built once from the outbox's rules (outboxClaimable). Its
// project scope, `split_part(outbox.issue, '-', 1) = $8`, is the rule every write of a row by key
// takes from the other side (claim.KeyOfProject): a daemon writes no row keyed by another
// project's issue, because only that project's daemon runs it here.
var dueRowsSQL builtSQL = `select ` + outboxColumns + ` from outbox
		where split_part(outbox.issue, '-', 1) = $8 and ($9::text = '' or outbox.issue = $9::text)
		and (cardinality($10::text[]) = 0 or outbox.kind = any($10::text[]))
		and ` + outboxClaimable + `
		order by next_at, id`

// claimRowSQL is ClaimRow's update, built once from the outbox's rules (outboxClaimable).
var claimRowSQL builtSQL = `update outbox set lease_token = $9, lease_until = $10
		where outbox.id = $8 and ` + outboxClaimable + `
		returning ` + outboxColumns

// catchUpLockKey is the key of the transaction-scoped advisory lock of an issue's catch-ups, for
// the issue the SQL expression issue names: the one lock a catch-up's claim (ClaimRow) and the
// drop of the issue's queued catch-ups (DropCatchUps, through LockCatchUps) take.
func catchUpLockKey(issue string) string {
	return "hashtext('legion.outbox.catch-up:' || " + issue + ")"
}

// claimCatchUpLockSQL is ClaimRow's take of the catch-up lock of row $1's issue, a select over the
// row, so a row that is no catch-up notice, or one finished and gone, locks nothing.
var claimCatchUpLockSQL = builtSQL(`select pg_advisory_xact_lock(` + catchUpLockKey("issue") + `) from outbox
		where id = $1 and kind = $2 and payload->>'kind' = 'catch-up'`)

// lockCatchUpsSQL is LockCatchUps' take of the catch-up lock of the issue $1.
var lockCatchUpsSQL = builtSQL(`select pg_advisory_xact_lock(` + catchUpLockKey("$1::text") + `)`)

// heldRowsSQL is HeldRows' statement, built once from the outbox's rules (outboxClaimable,
// outboxLaneFree).
var heldRowsSQL builtSQL = `select ` + outboxColumns + `, (select min(running.id) from outbox running
			where running.issue = outbox.issue and running.id <> outbox.id and running.kind = any($5::text[]) and running.lease_until > $1) as waits_on
		from outbox where split_part(outbox.issue, '-', 1) = $8 and ($9::text = '' or outbox.issue = $9::text)
		and outbox.kind = any($5::text[])
		and ` + outboxUnleasedDue + ` and not (` + outboxClaimable + `) and not ` + outboxLaneFree + `
		order by next_at, id`

// pauseHeld is the rows of the project $2 that its open pause holds at $1 and that are due and
// under no live lease: the outbox's own rules (outboxUnleasedDue, outboxPauseFree), the pause's
// negated, which PauseHeldRows lists and MarkPauseHeldRows marks.
var pauseHeld builtSQL = `split_part(outbox.issue, '-', 1) = $2 and ` + outboxUnleasedDue + ` and not ` + outboxPauseFree

// pauseHeldRowsSQL is PauseHeldRows' statement, and markPauseHeldRowsSQL MarkPauseHeldRows', which
// writes the pause $3 on each row it answers; both are built once from the rows a pause holds
// (pauseHeld).
var (
	pauseHeldRowsSQL builtSQL = `select ` + outboxColumns + `, coalesce(outbox.payload->>'role', ''), coalesce(outbox.payload->>'claim', '') from outbox
		where ` + pauseHeld + `
		order by next_at, id`
	markPauseHeldRowsSQL builtSQL = `with held as (update outbox set held_by_pause = $3 where ` + pauseHeld + `
			returning ` + outboxColumns + `, coalesce(outbox.payload->>'role', '') as role, coalesce(outbox.payload->>'claim', '') as named)
		select * from held order by next_at, id`
)

var treeIssuesSQL builtSQL = "select " + issueColumns + " from issues where tree = $1 order by key"

// ErrOutboxLeaseLost is FinishLeasedOutbox finding the row no longer held by the caller's lease:
// another worker reclaimed it after this lease expired, or it is already gone.
var ErrOutboxLeaseLost = errors.New("outbox row lease is no longer held")

type scanner interface {
	Scan(dest ...any) error
}
