package record

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/stateevent"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

const maxInt64 = uint64(^uint64(0) >> 1)

// builtSQL holds SQL built once at init. The linker's -X cannot set a variable of this defined
// string type (the link fails), so no build flag can change these texts.
type builtSQL string

// Postgres implements Store exclusively through caller-owned pgx transactions. It has no pool:
// opening, committing, and retrying a transaction belong to the layer that owns its boundary.
type Postgres struct {
	// An empty project keeps the mirror independent of merge evidence and acceptances.
	blockerMergeProject string
	blockerMergeMaxAge  time.Duration
	blockerMergeNow     func() time.Time
	// state is what PublishState turned the state events on with, nil until the daemon turns them
	// on. While it is nil the writes PublishState lists queue no state change, and
	// QueueAdmissionBlock refuses a block. It gates neither EnqueueStateChange, which the claim
	// writes of internal/store call under their own switch (store.Store.PublishState), nor Enqueue,
	// which takes each run's boot row, and the design-gate changes of its reset, before this switch
	// is on (internal/daemon's queueStateBoot).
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
// moves what Dispatch observes of it — the issue's phase, tree, waitingOn or step role (PutStanding,
// IssueObservation, scanObservedIssue), its slot's index (PutSlot, ReleaseSlot,
// ReleaseSlotForWait, ReleaseTreeSlots) — and each write of a design gate that moves one step's
// answer (PutGate, and a generation's clear of its gates, clearGates: stateevent.FieldDesignGate)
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
// the transaction commits (its commit hooks, pg.OnCommit). A nil queued calls nothing.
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
// Issue.Running), the daemon's claims, whose recorded role says whether each such step is of its
// agent's own role and so which claim it runs on (pods.AgentRoleSQL, PlanStep.OfAnotherRole), the
// step-run and plan rows the record of an issue at step, or held from step, computes its step role
// and that standing from (observedStepRoleColumn, standsAtStepSQL, stepRoleSQL,
// Issue.ObservedStepRole), the delivery rank state the line is ordered by (RankState), and, with
// merge-ended waits on, each blocker's merge evidence and the merges each dependent's generation
// accepted (DispatchIssuesOf).
// TestAnAdmissionJudgementReadsOnlyTheJudgedTables holds a judgement's reads to this list.
var judgedTables = []string{"issues", "issue_holds", "slots", "slot_waits", "tree_lifecycles", "design_gates", "outbox",
	"dispatch_issues", "dispatch_claims", "issue_plans", "plan_tasks", "plan_steps", "claims", "step_starts", "admission_rank",
	"blocker_merge_reads", "blocker_merge_acceptances"}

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

func (s *Postgres) ProcessedOf(ctx context.Context, tx pgx.Tx, source string, eventIDs []string) ([]string, error) {
	rows, err := tx.Query(ctx, `select event_id from processed_events where source = $1 and event_id = any($2::text[])`, source, eventIDs)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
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
// no document (PutStanding). It reads claim_left, the entry of the newest claim release that left the
// issue's claim (RecordClaimLeft), as the JSON it stores, null for none, the step role the issue
// stands at, computed from its step-run rows as it is read (observedStepRoleColumn,
// Issue.ObservedStepRole), and not
// the copy its last write recorded, the issue's own state (issues.issue_state, Issue.OwnState) as
// it stands, and tree_generation, the tree's run (Issue.TreeGeneration). The four issues.memory_*
// columns are no part of it: what a unit was drawn is an assignment row of its own (AssignmentsOf,
// AssignmentsFor), and nothing this release's daemon runs reads the columns but the back-fill of
// 20261111045636_experiment_assignments. The merge snapshot reads as the empty Merge where none
// stands. After the slot binding comes the time the issue's hold began (Hold.Since), read off
// issue_holds, which only the engine's four moves into held write (MarkHoldBegan: a failed claim's
// hold, the stop of a task, a parent's hold before its retro and the move of a task that leaves the
// issue held for another task's hold); the lookup runs only where the copy names the phase the
// hold came from (held_from), so a hold whose origin the record does not know, which began before
// this release and which no move of it begins, reads no time an earlier hold left in the table
// (Hold). Its last three columns are no columns of issues: the tasks of the plan rows of its
// generation that stand at a join holding the reviewer's step (pods.JoinedReviewColumn), which
// scanIssue reads as Issue.JoinedReviewTasks, and the read of the issue's running steps from those
// plan rows (pods.RunningColumn), one row for each task whose step runs, which scanIssue reads
// as Issue.Running, and whether a merge_read outbox row stands, read as Issue.MergeReadWaits.
// Each statement selecting issueColumns is built once.
var issueColumns = builtSQL(`key, tree, project, title, parent, phase, issues.issue_state, generation, status, rank, handed_over, taken_back, linger_until, held_from, last_dispatch_seq, coalesce(hold_reason, ''), dispatch_status, repo, default_branch, github_repo, repo_before, repo_corrected_at, repo_change_pending, repo_change_reason, awaiting_ask, awaiting_gate_version, coalesce(awaiting_artifact, ''), awaiting_answered_at, coalesce(awaiting_answered_by, ''), coalesce(awaiting_answered_detail, ''), coalesce(awaiting_answered_document_at = awaiting_answered_at, false), coalesce(awaiting_answered_version, 0), coalesce(awaiting_answered_artifact, ''), coalesce(awaiting_answered_step, ''), awaiting_since_seq, awaiting_since, handout_seq, coalesce(declared_seq, 0), declared_at, nullif(ancestry, '{}'), handed_over_from, coalesce(told_parent, ''), moved_at, tree_stalled_told_at, released_for_wait_at, coalesce(view_of, ''), children_wait_start, children_wait_task, children_wait_reason, children_wait_since, nullif(children_wait_children, '{}'), children_waited_at, members_owed, priority, resolved_known, resolved_priority, priority_from, ` +
	`coalesce(merge_number, 0), coalesce(merge_head, ''), coalesce(merge_sha, ''), coalesce(merge_base, ''), coalesce(merge_repo, ''), merged_at, ` +
	`close_wait_since, close_wait, closed_on_checks_at, coalesce(next_change, 0), coalesce(next_change_follows, 0), coalesce(next_change_follows_repo, ''), coalesce(next_change_start_number, 0), coalesce(next_change_start_base, ''), coalesce(next_change_start_head, ''), next_changes, merger_completion_owed, standing_told_at, ` + string(observedStepRoleColumn) + `, tree_generation, readmitted_generation, readmitted_seq, children_wait_readmission, children_wait_owner, claim_left, ` +
	`children_wait_pull_known, children_wait_pull_repo, children_wait_pull_number, ` +
	`slot_binding_tree, slot_binding_generation, slot_binding_task, slot_binding_pr, slot_binding_entry, ` +
	`slot_binding_head, slot_binding_at, slot_binding_owed, ` +
	`case when held_from is not null then (select held_at from issue_holds where issue_holds.issue = issues.key) end, ` +
	pods.JoinedReviewColumn("issues.key", "issues.generation") + `, ` +
	pods.RunningColumn("issues.key", "issues.generation") + `, ` +
	`exists(select 1 from outbox where outbox.issue = issues.key and outbox.kind = '` + string(OutboxKindMergeRead) + `')`)

// observedStepRoleColumn is the step role of the issue of the outer row of issues, as its read
// computes it from the issue's step-run rows (stepRoleSQL, the one function of it), where those
// rows put the issue at step, held from step or not (standsAtStepSQL), and the empty role
// wherever they put it at another phase: Issue.ObservedStepRole, which the state route serves. It
// reads no copy of the issue's phase (issues.phase). PutStanding writes issues.observed_step_role
// from the same function, gated on the standing the workflow computed from the same rows, the copy
// a state event compares, so the route and the events answer with one value.
var observedStepRoleColumn = builtSQL(`case when ` + standsAtStepSQL("issues") + ` then ` +
	stepRoleSQL("issues.key", "issues.generation") + ` else '' end`)

var issueByKeySQL builtSQL = "select " + issueColumns + " from issues where key = $1"

var issuesSQL builtSQL = "select " + issueColumns + " from issues order by key"

var liveIssuesSQL builtSQL = "select " + issueColumns + ` from issues
		where project = $1 and (phase <> 'done' or status = 'todo')
		union all select ` + issueColumns + ` from issues
		where project = $1 and phase = 'done' and status <> 'todo' and key in (select issue from slots)
		order by key`

var publicationIssuesSQL builtSQL = `select ` + issueColumns + ` from issues
	where project = $1 and (dispatch_status <> 'done' or key in
		(select tree from issues where project = $1 and dispatch_status <> 'done'))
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

// putIssueSQL is PutStanding's upsert of an issue, returning what Dispatch observes of the row it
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
// and claim_left, which is RecordClaimLeft's. For the repository that is what lets a correction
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
// entry away, and a copy that carries an older entry would write that one back. The four
// memory_* columns are named here no more than they are on Issue, which no longer carries
// them: nothing writes those columns from this release on, since what a unit was drawn is an
// assignment row of its own now (PutAssignments), and nothing this release's daemon runs reads
// them but the back-fill of 20261111045636_experiment_assignments, and the copy by hand an
// operator runs on a roll forward (docs/kubernetes/pinning-a-release-that-drops-what-a-running-pod-still-uses.md), so an update this statement makes
// leaves them at whatever the draw before this release left, and a row it inserts takes the
// columns' defaults. The slot binding is also named in neither half: only the approval and the
// end or carry of its task can write its identity, and no PutStanding can put back an owed mark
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
// next_change_follows (Issue.NextChangeFollowsRepo), the insert's value $61. The merge that
// change starts its branch from, next_change_start_number, _base and _head
// (Issue.NextChangeStart), is written by the insert alone, $62 to $64, none where its number is 0,
// as the insert alone writes tree_generation from the copy: a new row holds nothing another writer
// set. The update names none of the three, so a copy read before a write of them never writes them
// back: workflow's StartNextChange sets them whole through PutNextChangeStart,
// FillNextChangeStartHead fills a missing head on the supervise lane, outside the lock a fact's
// PutStanding holds, and the migration that added them (20261206031656) filled them from the
// snapshot. tree_generation is the
// tree's run (Issue.TreeGeneration): an insert writes the record's ($55), or its generation where
// it gives none, and an update writes it only where the write moves the issue to another tree,
// which takes the issue's generation: a root that a hand-over or an orphan's re-admission made
// starts its tree's run at its own generation, and the tree it left keeps its own. Every other
// update leaves it, so a root's next change, which raises the root's generation, leaves the tree's
// run, and only a rerun of the whole tree raises it (ClearTreeGeneration). newest_next_change, the
// generation the issue's newest next change opened, which no field of Issue carries, only rises: an
// insert writes the next change the copy names ($49), and an update the greater of what the row
// holds and that next change, so the end of the change and a re-admission, which write next_change
// back to none, keep it (AssignTaskBranch reads it).
//
// The answered document's three columns (awaiting_answered_version, awaiting_answered_artifact
// and awaiting_answered_step) are written with the answer's own moment beside them
// (awaiting_answered_document_at), because a daemon of an earlier release names none of the
// four columns: its write of a later answer leaves them as they were, and the read
// (issueColumns) takes the document only while that moment is the answer's now standing. A
// zero version and an empty document or step are written as null, as the migration leaves them.
//
// The phase copy (phase $6, held_from $13, hold_reason $15 and observed_step_role) is the
// standing PutStanding is handed, which only the workflow's one writer computes (workflow's
// putStanding, PhaseCopy), and never a field of the issue handed in. issue_state ($59) is the
// issue's own state as given (Issue.OwnState), never taken from the phase. observed_step_role is no value of the issue handed
// in either: where the standing stands at step ($54, StandsAtOf), it is the one function of the
// step role over the issue's step-run rows as they stand when the issue is written
// (stepRoleSQL over the key, $1, and the generation, $7), which a start of the step wrote
// first, and it is empty at every other phase. So each write of the copy records in the column the
// role of the step the issue stands at as that write left it, the copy a state event compares; the
// issue's read computes the same function (observedStepRoleColumn). The copy is written in the one
// statement that writes the issue, since the checks of the issues table hold the waits' columns
// to the phase in one row (issues_awaiting_shape, issues_children_wait_shape), and Postgres defers
// no check. children_wait_owner ($65) is the name alone of the task the wait on the children
// holds (ChildrenWait.Owner); the issue row's own key and generation qualify it.
//
// gateway_class_seq is the fencing counter of the issue's gateway-class mark. It is named nowhere
// in the insert column list, so every newly recorded issue starts at the column's default 1. In the
// update set it is raised by one only when $68 is true (PutStanding found the stored row's StartsNow
// differs from the written issue's); otherwise the column keeps its stored value unchanged so a
// copy read before another writer never writes it back. Its only other writer is
// store.Store.RaiseGatewayClass, which also holds the row's lock (`for update`).
var putIssueSQL = builtSQL(`insert into issues (key, tree, project, title, parent, phase, generation, status, rank, handed_over, taken_back, linger_until, held_from, last_dispatch_seq, hold_reason, dispatch_status, repo, default_branch, github_repo,
		awaiting_ask, awaiting_gate_version, awaiting_artifact, awaiting_answered_at, awaiting_answered_by, awaiting_answered_detail, awaiting_since_seq, awaiting_since,
		ancestry, handed_over_from, told_parent, awaiting_answered_version, awaiting_answered_document_at, awaiting_answered_artifact, awaiting_answered_step, view_of,
		children_wait_start, children_wait_task, children_wait_reason, children_wait_since, children_wait_children, children_waited_at, priority,
		resolved_known, resolved_priority, priority_from,
		close_wait_since, close_wait, closed_on_checks_at, next_change, next_change_follows, next_changes, merger_completion_owed, standing_told_at, tree_generation,
		observed_step_role, readmitted_generation, readmitted_seq, children_wait_readmission, issue_state, next_change_follows_repo,
		next_change_start_number, next_change_start_base, next_change_start_head, children_wait_owner,
		children_wait_pull_known, children_wait_pull_repo, children_wait_pull_number, newest_next_change)
		values ($1, $2, $3, $4, $5, $6::text, $7, $8, $9, $10, $11, $12, $13::text, $14,
		nullif($15::text, ''), $16, $17, $18, $19, $20, $21, $22, $23, nullif($24::text, ''), nullif($25::text, ''), $26, $27,
		coalesce($28::text[], '{}'), $29, nullif($30::text, ''), nullif($31::integer, 0), $32, nullif($33::text, ''), nullif($34::text, ''), nullif($35::text, ''),
		$36, $37, $38, $39, nullif($40::text[], '{}'), $41, $42, $43, $44, $45, $46, $47, $48, nullif($49::bigint, 0), nullif($50::integer, 0), $51, $52, $53,
		coalesce(nullif($55::bigint, 0), $7),
		case when $54::boolean then ` + stepRoleSQL("$1", "$7") + ` else '' end, $56, $57, $58, $59, nullif($60::text, ''),
		nullif($61::integer, 0), case when $61::integer > 0 then nullif($62::text, '') end, case when $61::integer > 0 then nullif($63::text, '') end,
		$64::text, $65::boolean, $66::text, $67::integer, $49::bigint)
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
		newest_next_change = greatest(issues.newest_next_change, excluded.newest_next_change),
		merger_completion_owed = excluded.merger_completion_owed,
		standing_told_at = excluded.standing_told_at,
		tree_generation = case when issues.tree = excluded.tree then issues.tree_generation else excluded.generation end,
		observed_step_role = excluded.observed_step_role,
		readmitted_generation = excluded.readmitted_generation,
		readmitted_seq = excluded.readmitted_seq,
		children_wait_readmission = excluded.children_wait_readmission,
		issue_state = excluded.issue_state, children_wait_owner = excluded.children_wait_owner,
		children_wait_pull_known = excluded.children_wait_pull_known, children_wait_pull_repo = excluded.children_wait_pull_repo,
		children_wait_pull_number = excluded.children_wait_pull_number,
		gateway_class_seq = case when $68::boolean then issues.gateway_class_seq + 1 else issues.gateway_class_seq end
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
// It is the one queue of a state change a write makes while the state events are on; package
// stateevent's comment says whose writes use it and why internal/store is handed it. The admission
// block's row, the boot row and the design-gate changes of the boot's reset, which the boot queues
// right after its boot row before the events are on, go in through Enqueue instead
// (QueueAdmissionBlock, internal/daemon's queueStateBoot).
func (s *Postgres) EnqueueStateChange(ctx context.Context, tx pgx.Tx, change stateevent.Change, due time.Time) error {
	row, err := NewOutboxRow(change.Project, StateChange(change), due)
	if err != nil {
		return fmt.Errorf("queue the state change of %s: %w", change.Issue, err)
	}
	return s.Enqueue(ctx, tx, row)
}

var unfilledIssuesSQL builtSQL = "select " + issueColumns + " from issues where project = $1 and (repo = '' or default_branch = '') order by key"

var unnamedIssuesSQL builtSQL = "select " + issueColumns + " from issues where project = $1 and repo <> '' and github_repo = '' order by key"

// handedOffSQL reads each running task's latest stored run at its current place and generation,
// whether open or ended, and the completion on that step's own row. A later attempt with no
// completion cannot inherit an earlier attempt's dated report. completed_at is non-null: $2 is
// Go's zero time, its existing unknown-time value. An unknown completion or start keeps its
// existing meaning; starts and generation clears empty old handoffs.
// The run's stored role decides which worker the read concerns; its stored pull request repository
// and number identify the row the method reads in one batch (issueRows, pullRequestOfRunSQL).
// No later pull request on the same branch replaces an ended run's own. StandingOfTask applies
// the issue's own waits after decoding; plan.Line needs only the ordered step roles and keys,
// not their agents' claim roles.
// Group the select, joins and conditions separately so the claims-inventory walk can read the
// composed statement without an unnecessarily deep concatenation chain.
var handedOffSQL = builtSQL(("select issue.*, " + planTaskColumns +
	", run.kind, run.place, run.starts, run.pr_repo, run.pr_number, f.handoff_commit, steps.roles, steps.keys" +
	" from (select " + string(issueColumns) + " from issues where project = $1 and github_repo <> '') issue") +
	(" join plan_tasks on plan_tasks.issue = issue.key and plan_tasks.generation = issue.generation" +
		" join lateral (select r.kind, r.place, r.starts, r.role, r.pr_repo, r.pr_number, r.started_at from step_starts r" +
		" where r.issue = plan_tasks.issue and r.generation = plan_tasks.generation and r.task = plan_tasks.task" +
		" and r.kind = plan_tasks.running_kind and r.place = plan_tasks.position order by r.starts desc limit 1) run on true" +
		" join phases f on f.issue = plan_tasks.issue and f.role = " + runRoleSQL("run") +
		" and f.step_task = plan_tasks.task and f.step_place = run.place") +
	(" join lateral (select coalesce(array_agg(s.role order by s.position), '{}') roles," +
		" coalesce(array_agg(s.agent_key order by s.position), '{}') keys from plan_steps s where s.issue = plan_tasks.issue" +
		" and s.generation = plan_tasks.generation and s.task = plan_tasks.task) steps on true") +
	(" where plan_tasks.state = '" + string(TaskRunning) + "' and plan_tasks.running_kind = '" + PlaceStep + "'" +
		" and plan_tasks.step_wait = '" + string(StepWaitNone) + "' and " + runRoleSQL("run") + " = '" + string(claim.RoleImplementer) + "'" +
		" and f.handoff_commit <> '' and (f.completed_at = $2 or run.started_at is null or f.completed_at >= run.started_at)" +
		" order by issue.key, plan_tasks.task"))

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
	var childrenWaitStart, childrenWaitTask, childrenWaitReason, childrenWaitOwner *string
	var childrenWaitChildren []string
	var childrenWaitPull PullRequestSnapshot
	var priority, resolvedPriority *int
	var claimLeft, running []byte
	var observedStepRole string
	var mergedAt *time.Time
	var closeWait, childrenWaitReadmission []byte
	var nextChange, treeGeneration, readmittedGeneration int64
	var bindingTree, bindingTask, bindingHead *string
	var bindingGeneration, bindingEntry *int64
	var bindingPR *int
	var bindingAt *time.Time
	var bindingOwed *bool
	if err := row.Scan(&issue.Key, &issue.Tree, &issue.Project, &issue.Title, &issue.Parent, &phaseValue, &issue.OwnState, &generation, &issue.Status,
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
		&issue.NextChangeStart.Number, &issue.NextChangeStart.Base, &issue.NextChangeStart.Head, &issue.NextChanges, &issue.MergerCompletionOwed, &issue.StandingToldAt,
		&observedStepRole, &treeGeneration, &readmittedGeneration, &issue.ReadmittedSeq, &childrenWaitReadmission, &childrenWaitOwner, &claimLeft,
		&childrenWaitPull.Known, &childrenWaitPull.Repo, &childrenWaitPull.Number,
		&bindingTree, &bindingGeneration, &bindingTask, &bindingPR, &bindingEntry,
		&bindingHead, &bindingAt, &bindingOwed, &heldSince, &issue.JoinedReviewTasks, &running, &issue.MergeReadWaits); err != nil {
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
	// A held issue has a hold whether or not the copy names the phase it came from: a null
	// held_from in held is a hold whose origin the record does not know (Hold.From ""), with its
	// reason, as the one writer wrote it (PutStanding), never no hold.
	if heldFrom != nil || issue.Phase == phase.Held {
		issue.Hold = &Hold{Reason: HoldReason(holdReason)}
		if heldFrom != nil {
			issue.Hold.From = phase.Phase(*heldFrom)
		}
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
		// The owner column keeps the task's name alone: the row's own key and generation, scanned
		// above, make it the task's stored identity. The check issues_children_wait_shape holds the
		// name beside every wait.
		if childrenWaitOwner == nil {
			return nil, fmt.Errorf("issue %s's wait on its children names no task whose start it holds: %w", issue.Key, ErrIssueUnreadable)
		}
		owner := TaskID{issue: issue.Key, generation: uint64(generation), id: *childrenWaitOwner}
		wait := ChildrenWait{Owner: owner, Start: phase.Phase(*childrenWaitStart), Children: childrenWaitChildren, TaskPull: childrenWaitPull}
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
		issue.SetChildrenWait(&wait)
	}
	// The mark the row holds is read after the wait, so it stands over any the write of the wait
	// took (Issue.SetChildrenWait).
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
	// Decode running steps only where the stored standing names a step.
	if standsAtStep(PlacedAt(issue)) {
		rows, planned, err := pods.DecodeRunning(running)
		if err != nil {
			return nil, fmt.Errorf("issue %s: %w", issue.Key, err)
		}
		issue.Running = issue.besidesChildrenWait(RunningOf(PhaseCopy{Phase: issue.Phase, Hold: issue.Hold}, planned, rows))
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
// (Issue.Running), read in tx at issue.Key and issue.Generation from the plan rows alone, with the
// issue standing where stands says (RunningOf), never at issue's copy of its phase and hold, and
// with no step of the task issue's wait on its children holds (besidesChildrenWait, on the wait
// issue carries in hand): the read of an issue whose task the caller has just changed (workflow's
// moveTask), or whose hold for children it has just set or cleared in hand (workflow's
// readRunning), before its write of the issue, each at the standing that move leaves (workflow's
// runningAt), and a backstop's read at the phase the store read (internal/daemon's
// outbox.getsBackstop).
func (s *Postgres) RunningSteps(ctx context.Context, tx pgx.Tx, issue Issue, stands PhaseCopy) ([]RunningStep, error) {
	rows, planned, err := readStepRows(ctx, tx, runningStepsSQL, "the running steps", issue)
	if err != nil {
		return nil, err
	}
	return issue.besidesChildrenWait(RunningOf(stands, planned, rows)), nil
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

// StoppedStep is the step that the stop of task, a task of issue's run, ended, read in tx from the
// plan rows of its generation as a running step is read (pods.StoppedColumn, stepOfRow): the step
// task stands stopped at, since a stopped task keeps its place, whatever the issue's other tasks
// do. For task "", the read of a reader that holds the issue and names no task of it (a start that
// names no plan task, admission's stalled-tree notice, the stranded claims), it is the step of the
// first stopped task, in task id order, whose phase is the one the issue's hold is from, while a
// task-stopped hold holds the issue (HoldTaskStopped, on the copy of its standing issue was read
// with, which the workflow's one function wrote: a stop holds the issue only while no task of it
// runs). A run with no plan rows has no task row a stop holds, since a stop settles the plan of its
// first step first (workflow's stopTask); for task "" such a run walks the one task default on
// today's line, as its running steps are read (RunningOf), so the step its stop ended is that
// task's step at the phase the hold is from. A stopped task's step is no running step
// (Issue.Running), and its role still answers for the step the stop ended: the role a stop stopped
// and that starts again only with its task, and the role a late report, a failed claim and an
// operator's retry of that step each meet the stop with. ok is false for a task that is not
// stopped, for a stop at no act, for task "" where no stop holds the issue, and for a named task of
// a run with no plan rows.
func (s *Postgres) StoppedStep(ctx context.Context, tx pgx.Tx, issue Issue, task string) (step RunningStep, ok bool, err error) {
	if task == "" && !HeldFor(issue, HoldTaskStopped) {
		return RunningStep{}, false, nil
	}
	rows, planned, err := readStepRows(ctx, tx, stoppedStepSQL, "the stopped step", issue)
	if err != nil {
		return RunningStep{}, false, err
	}
	if !planned {
		if task != "" {
			return RunningStep{}, false, nil
		}
		standing := RunningOf(PhaseCopy{Phase: issue.Hold.From}, false, nil)
		if len(standing) == 0 {
			return RunningStep{}, false, nil
		}
		return standing[0], true, nil
	}
	for _, row := range rows {
		step := stepOfRow(row)
		if task == "" && step.Phase == issue.Hold.From || task != "" && step.Task == task {
			return step, true, nil
		}
	}
	return RunningStep{}, false, nil
}

// TaskActsOf reads the current task places in one statement.
func (s *Postgres) TaskActsOf(ctx context.Context, tx pgx.Tx, project string) (map[string]map[string]RunningStep, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `select i.key, `+pods.ActsColumn("i.key", "i.generation")+`
		from issues i where i.project = $1 and exists (
			select 1 from plan_tasks t where t.issue = i.key and t.generation = i.generation and t.running_kind <> ''
		)`, project)
	if err != nil {
		return nil, fmt.Errorf("list the task acts of %s: %w", project, err)
	}
	defer rows.Close()
	acts := make(map[string]map[string]RunningStep)
	for rows.Next() {
		var key string
		var raw []byte
		if err := rows.Scan(&key, &raw); err != nil {
			return nil, fmt.Errorf("read the task acts of %s: %w", project, err)
		}
		steps, _, err := pods.DecodeRunning(raw)
		if err != nil {
			return nil, fmt.Errorf("decode the task acts of %s: %w", key, err)
		}
		if len(steps) == 0 {
			continue
		}
		byTask := make(map[string]RunningStep, len(steps))
		for _, row := range steps {
			byTask[row.Task] = stepOfRow(row)
		}
		acts[key] = byTask
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list the task acts of %s: %w", project, err)
	}
	return acts, nil
}

// WorkingRoles reads the roles of the issue's running steps and any step its stop ended.
func WorkingRoles(ctx context.Context, s Store, tx pgx.Tx, issue Issue, p phase.Phase) ([]claim.Role, error) {
	roles := issue.RolesAt(p)
	if StandsAt(issue) != p {
		return roles, nil
	}
	stopped, ok, err := s.StoppedStep(ctx, tx, issue, "")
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
// a generation, next change or tree generation below zero, each of which the row's own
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

// KeptSet names what LockKept locks: every kept row of Trees and Trees' readmitted approvals; with
// ClaimedBy (0 for none) every one that outbox row claims, whatever tree its issue stands in now;
// and with CatchUps every one a catch-up row of a root of Trees claims, which a drop of that root's
// catch-ups releases (DropCatchUps, from the catch-up a hand-over queues).
type KeptSet struct {
	Trees     []string
	ClaimedBy int64
	CatchUps  bool
}

// LockKept locks the kept rows and readmitted approvals of set, each table in one statement in the
// stable issue/ref order every taker of them uses. One statement per table is one ascending pass,
// so two takers of overlapping sets wait for each other rather than each holding a row the other
// needs. A caller takes it before any catch-up, logical-key or outbox-row lock (UnclaimedKept, and
// the settlements a notice row's run writes under its lease).
func LockKept(ctx context.Context, tx pgx.Tx, set KeptSet) error {
	decisions, approvals := "owner.tree = any($1)", "issue = any($1)"
	args := []any{set.Trees}
	if set.ClaimedBy != 0 || set.CatchUps {
		claimers := `$2::bigint union all select id from outbox where $3::boolean and issue = any($1) and kind = 'notice' and payload->>'kind' = 'catch-up'`
		decisions = "(owner.tree = any($1) or kept.claimed_by in (select " + claimers + "))"
		approvals = "(issue = any($1) or claimed_by in (select " + claimers + "))"
		args = append(args, set.ClaimedBy, set.CatchUps)
	}
	named := strings.Join(set.Trees, ", ")
	if _, err := tx.Exec(ctx, `select 1 from parked_decisions kept left join issues owner on owner.key = kept.issue
		where `+decisions+` order by kept.issue, kept.ref for update of kept`, args...); err != nil {
		return fmt.Errorf("lock the decisions owed to %s: %w", named, err)
	}
	if _, err := tx.Exec(ctx, `select 1 from readmitted_approvals where `+approvals+` order by issue for update`, args...); err != nil {
		return fmt.Errorf("lock the approval kept for %s: %w", named, err)
	}
	return nil
}

// KeptClaimTrees is every tree an issue of a kept row or readmitted approval that outbox row row
// claims stands in now, read as a hand-over of those claims reads them (releasedTrees): the trees
// whose catch-ups the hand-over composes (workflow.Engine.HandOverKept). Its caller holds the
// project barrier exclusive (treelock.Ensure), so no issue moves tree between this read and the
// hand-over, and locks those trees (LockKept) before its key.
func KeptClaimTrees(ctx context.Context, tx pgx.Tx, row int64) ([]string, error) {
	trees, err := releasedTrees(ctx, tx, `with released as (
		select issue from parked_decisions where claimed_by = $1
		union all select issue from readmitted_approvals where claimed_by = $1
	)`, row)
	if err != nil {
		return nil, fmt.Errorf("read the trees of the claims of outbox row %d: %w", row, err)
	}
	return trees, nil
}

// UnclaimedKept locks every kept row of tree, and tree's readmitted approval (LockKept), before it
// reads which of them nothing claims: the composer that reads them claims what it names in the
// same transaction (ClaimKeptDecisions), so a second composer of the tree waits here until the
// first commits and then reads the first's claims. The lock is its own statement, so the read
// after it judges each claim against a snapshot that holds every claimer committed before the lock
// was granted. Without it the second composer would read a claim the first has not committed as
// no claim, name the decision too, and two tellings would name it.
func (s *Postgres) UnclaimedKept(ctx context.Context, tx pgx.Tx, tree string) ([]ParkedDecision, KeptApproval, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, KeptApproval{}, err
	}
	if err := LockKept(ctx, tx, KeptSet{Trees: []string{tree}}); err != nil {
		return nil, KeptApproval{}, err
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
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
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
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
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
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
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

// nullableText is text, or SQL null when it is empty.
func nullableText(text string) any {
	if text == "" {
		return nil
	}
	return text
}

// roleHoldingStates and roleHoldingSources are the claim rows whose session holds its role, as
// pairs a statement reads together (claims.state, claims.suspended_by): each state and suspension
// source, the empty source of a claim that is not suspended among them, that supervise.HoldsRole
// answers true for. They are derived from that one rule over every state and source the supervise
// package declares, which are every value the claims table's checks allow, so no statement spells
// the rule again and a state or a source added there is read here with nothing added. So a claim
// the idle release or a pause's stop suspended (supervise.SuspendedByReleased) holds its role, as
// does one the project release stopped (supervise.SuspendedByProjectRelease), and so does one
// launched again over the session it kept; a failed or a retired claim holds none, and neither
// does one any other source suspended.
var roleHoldingStates, roleHoldingSources = roleHoldingPairs()

// joinRoles is plan.RolesThatRunTogether, read once: the roles whose pending starts of one plan
// task and one phase EnqueueStart leaves side by side.
var joinRoles = plan.RolesThatRunTogether()

var owedStartsSQL = builtSQL(`select issue, created_at, id, write_mark, coalesce(payload->>'role', ''),
		coalesce(payload->>'phase', ''), coalesce((payload->>'generation')::bigint, 0), lease_token,
		` + queuedStartClaimSQL("outbox") + `, ` + queuedStartStandsSQL("outbox") + `, coalesce((payload->>'owedEffect')::bigint, 0)
	from outbox where kind = '` + string(OutboxKindSupervise) + `' and project = $1
		and payload->>'op' = 'start' and payload->>'needsSlot' = 'true'
		and (lease_until is null or lease_until <= now())
	order by created_at, id`)

// The outbox's runnable predicates are one SQL text, so the lanes' list of due rows (DueRows), their
// claim (ClaimRow), the state report's held rows (HeldRows, PauseHeldRows) and the resume's mark of
// the rows its pause held (MarkPauseHeldRows) can never disagree about which row may run. Each
// refers to the statement's first seven parameters, which outboxDueArgs supplies — $1 is now, $2
// to $4 and $6 the kinds the ordering rules name, $5 the lifecycle lane's kinds, $7 the state
// lane's kinds — so a statement embedding one numbers its own parameters from $8; the pause rule
// (outboxPauseFree) refers to none. The outer table is `outbox`, unaliased, which the rules'
// subqueries name.
//
// The state lane's list of due rows is the one reader built otherwise (stateHeadSQL): it reads the
// lane's head alone, which is all these rules admit of a state row, and
// TestTheStateLanesListOffersWhatTheOutboxRulesOffer holds it to the rows they offer.

// outboxUnleasedDue is a row due at $1 that no live lease holds.
const outboxUnleasedDue = `outbox.next_at <= $1 and (outbox.lease_until is null or outbox.lease_until <= $1)`

// outboxInOrder holds a due row back behind the named rows of its issue. An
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
// it is where the cap is applied (startWaitsForSlot). The store repeats this last rule (its
// slotWaitingStart, which TestTheIdleRuleAndTheOutboxAgreeOnAStartWaitingForItsSlot holds to this
// one), so the idle release keeps no pod for such a start; whether it silences a backstop is
// WaitsForItsSlot's, which reads this rule with the same task/run fence as admission. A start
// carrying work also waits behind an earlier first-message start of that claim and generation
// (SuperviseRequest.FirstMessage) while that row stands: the outbox finishes it once that message
// starts a turn, or once the message's keep has ended and no turn can start from it. Supervise
// rows need no other such rule: a stop names the run it ends through the claim's own record of
// the newest start run against it (claims.last_start_row), so ordering them here would buy nothing
// that survives a retry the runtime delayed. And a state row ($7 is the state lane's kinds) waits
// while an unfinished state row of its project has a lower sequence: every state row carries the
// bare project key as its issue, and takes its sequence when its transaction commits
// (OutboxRow.StateSeq), so the project's one state lane publishes its rows strictly in sequence
// order (OutboxLane's comment on LaneState says what a failed row holds). And a worker event row
// waits while an older worker event row of its project is in the outbox: every worker event row
// carries the bare project key as its issue (internal/daemon's queueWorkerEvent), so the project's
// worker lane runs its rows one at a time, in id order among committed rows.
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
// None of these rules holds back a row other than the ones it names. A row that is merely unclaimable
// takes no lease, and the lane rule (outboxLaneFree) blocks only on a live lease, so an issue whose
// worker start waits for a slot still runs its close's suspend, its Dispatch status writes and its
// notices as they come due. That is what lets a transition apply at once and hold only the start.
// The publish kind is written in as an SQL literal, as the pause rule's kinds are
// (pauseFreeClause), so no statement's parameters move.
//
// Each probe of another row of the issue also names the row's project. An issue's rows all have
// its project, so the probe reads no other row; but the project-keyed indexes then get their key,
// and no plan can answer a probe through outbox_project_kind_due or outbox_project_kind by kind
// alone, skipping over the project column and reading every project's rows of that kind, as the
// custom plans did wherever the statistics said no lifecycle row exists
// (TestTheDueReadsProbeOnlyTheirOwnProject). outboxLaneFree and heldRowsSQL's waits_on do the same.
//
// An attestation_record row waits while an older row of the same attestation, its issue's
// generation, task, attester and place, is queued. Dispatch replaces an attestation's fact with a
// write whose attempt and entry are not below the ones it holds, and the core writes one key twice
// at one attempt and entry (a reviewer's read at its completion, then its pass or fail at the
// round), so the rows of one key go out in the order they were made: a first row whose write fails
// and backs off holds the second, which would otherwise land first and be overwritten by the older
// verdict.
var outboxInOrder = builtSQL(`not (outbox.kind = $2 and exists (select 1 from outbox older
			where older.project = outbox.project and older.kind = $2 and older.issue = outbox.issue and older.id < outbox.id))
		and not (outbox.kind = $2 and exists (select 1 from outbox publish
			where publish.project = outbox.project and publish.kind = ` + sqlText(string(OutboxKindCloseWaitPublish)) + ` and publish.issue = outbox.issue and publish.id < outbox.id))
		and not (outbox.kind = $3 and outbox.payload->>'op' = 'start' and exists (select 1 from outbox branch
			where branch.project = outbox.project and branch.kind = $4 and branch.issue = outbox.issue and branch.id < outbox.id))
		and not (outbox.kind = $3 and outbox.payload->>'op' = 'start' and exists (select 1 from outbox teardown
			where teardown.project = outbox.project and teardown.kind = $6 and teardown.issue = outbox.issue and (teardown.id < outbox.id
				or exists (select 1 from issue_releases mark
					where mark.issue = teardown.issue and mark.last_row = teardown.id and mark.committed))))
		and not (outbox.kind = $3 and ` + startWaitsForSlot + `)
		and not (outbox.kind = $3 and outbox.payload->>'op' = 'start'
			and (coalesce(outbox.payload->>'phase', '') <> '' or coalesce(outbox.payload->>'task', '') <> '')
			and exists (select 1 from outbox first_message
				where first_message.project = outbox.project and first_message.kind = $3 and first_message.issue = outbox.issue and first_message.id < outbox.id
				and coalesce((first_message.payload->>'firstMessage')::boolean, false)
				and coalesce(first_message.payload->>'generation', '') = coalesce(outbox.payload->>'generation', '')
				and ` + supervisedClaimSQL("first_message") + ` = ` + supervisedClaimSQL("outbox") + `))
		and not (outbox.kind = any($7::text[]) and exists (select 1 from outbox earlier
			where earlier.project = outbox.project and earlier.kind = any($7::text[]) and earlier.issue = outbox.issue and earlier.state_seq < outbox.state_seq))
		and not (outbox.kind = ` + sqlText(string(OutboxKindWorkerEvent)) + ` and exists (select 1 from outbox earlier
			where earlier.project = outbox.project and earlier.kind = ` + sqlText(string(OutboxKindWorkerEvent)) + ` and earlier.issue = outbox.issue and earlier.id < outbox.id))
		and not (outbox.kind = ` + sqlText(string(OutboxKindAttestationRecord)) + ` and exists (select 1 from outbox attested
			where attested.project = outbox.project and attested.kind = outbox.kind and attested.issue = outbox.issue
			and attested.payload->'generation' = outbox.payload->'generation' and attested.payload->>'task' = outbox.payload->>'task'
			and attested.payload->>'attester' = outbox.payload->>'attester' and attested.payload->'place' = outbox.payload->'place'
			and coalesce(attested.payload->>'task_block_id', '') = coalesce(outbox.payload->>'task_block_id', '')
			and coalesce(attested.payload->>'attester_block_id', '') = coalesce(outbox.payload->>'attester_block_id', '')
			and attested.id < outbox.id))`)

// startWaitsForSlot is outboxInOrder's rule for a supervise row the statement names outbox: a start
// marked as waiting for its issue's admission slot (SuperviseRequest.NeedsSlot) while the slots
// table names no slot of that issue. WaitsForItsSlot reads the same rule.
const startWaitsForSlot = `outbox.payload->>'op' = 'start' and coalesce(outbox.payload->>'needsSlot', '') = 'true'
			and not exists (select 1 from slots where slots.issue = outbox.issue)`

// supervisedClaimSQL is the claim token the supervise row named alias is for: the claim it names,
// or its role's own token where it names none (SuperviseRequest.ClaimOf), spelled with the row's
// stored project lowercased as the project's token, as HolderClaims spells a row's claim.
func supervisedClaimSQL(alias string) string {
	return `coalesce(nullif(` + alias + `.payload->>'claim', ''), 'legion-' || lower(` + alias + `.project) || '-' || lower(` +
		alias + `.issue) || '-' || coalesce(` + alias + `.payload->>'role', ''))`
}

// outboxLaneFree is the rule that a lifecycle row ($5 is the lifecycle lane's kinds) runs only while
// no other lifecycle row of its issue is under a live lease. Each lifecycle row reads the issue and
// its claims and then acts on what it read — a start launches the role of the issue's phase, or of its running step at step, a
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
			where running.project = outbox.project and running.issue = outbox.issue and running.id <> outbox.id and running.kind = any($5::text[]) and running.lease_until > $1))`

// outboxPauseFree is the rule that a row a project's pause holds (pauseHolds) waits while an open
// pause names its project (decision 9 of dispatch://INFRA-3759). A row's project is the Dispatch
// key its issue column starts with, as DueRows scopes it, and project_pauses keys a pause by that
// same key, so a row of another project on the same database is never held. The rule is built
// once from pauseHolds with each kind and op written in as an SQL literal, so the one list is what
// holds the rows and no statement's parameters move. It reads:
//
//	not ((outbox.kind in ('notice', 'hook_prompt', …) or (outbox.kind = 'supervise' and outbox.payload->>'op' = 'start'))
//		and exists (select 1 from project_pauses pause
//			where pause.project = outbox.project and pause.ended_at is null))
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
				where pause.project = outbox.project and pause.ended_at is null))`
}

// sqlText is s as an SQL string literal.
func sqlText(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

// outboxClaimable is a row a lane may run now: due, under no live lease, in order, with no other
// lifecycle row of its issue running, and not held by its project's pause.
var outboxClaimable builtSQL = outboxUnleasedDue + ` and ` + outboxInOrder + ` and ` + outboxLaneFree + ` and ` + outboxPauseFree

// lifecycleKindNames is the lifecycle lane's kinds as the outbox stores them, the $5 every
// statement embedding the predicates takes: the lane rule is the lifecycle lane's alone.
var lifecycleKindNames = kindNames(laneKinds[LaneLifecycle])

// lifecycleIndexKinds is the lifecycle lane's kinds, which outbox_project_kind_due's predicate
// names (20261211232919) with the core-point lane's (projectKindDueKinds).
// TestLifecycleIndexKindsAreTheLifecycleLanesKinds holds it equal to laneKinds[LaneLifecycle].
var lifecycleIndexKinds = []OutboxKind{OutboxKindSupervise, OutboxKindIssueSuspend, OutboxKindIssueBundle, OutboxKindIssueRelease,
	OutboxKindLingerClose, OutboxKindWorkspaceRemove, OutboxKindGateSeed, OutboxKindPendingBasisSeed, OutboxKindReparentSeed,
	OutboxKindIssueBranch, OutboxKindTaskBranch, OutboxKindTaskPullRequestsClose, OutboxKindTaskCopyRemove,
	OutboxKindCheckWake, OutboxKindCheckLook, OutboxKindCheckBound, OutboxKindRetroBound, OutboxKindWaitDue}

// projectKindDueKinds is the kinds the partial predicate of outbox_project_kind_due names (store
// migration 20261217084910_core_point_due_index): the lifecycle lane's, and the core-point lane's,
// whose every row is due at the time of the point it carries.
// TestTheProjectKindDueIndexMatchesTheCodeDefinition holds the index's predicate to it.
var projectKindDueKinds = append(slices.Clone(lifecycleIndexKinds), laneKinds[LaneCorePoint]...)

// lifecycleKindInList is the lifecycle lane's kinds as an SQL IN-list of literals, each one a kind
// the partial index predicate of outbox_project_kind_due names, so the generic plan can prove the
// predicate (an IN-list of literals implies one that holds them all) and use that index. HeldRows
// embeds it in place of `kind = any($5::text[])`, prefixed with the table alias.
var lifecycleKindInList = builtSQL(func() string {
	names := make([]string, len(lifecycleIndexKinds))
	for i, kind := range lifecycleIndexKinds {
		names[i] = sqlText(string(kind))
	}
	return `(` + strings.Join(names, ", ") + `)`
}())

// stateKindNames is the state lane's kinds as the outbox stores them, the $7 every statement
// embedding the predicates takes: the sequence rule is the state lane's alone.
var stateKindNames = kindNames(laneKinds[LaneState])

// dueRowsWhere is the project, kind and claimability filter shared by both due-row reads.
var dueRowsWhere builtSQL = ` where outbox.project = $8
		and (cardinality($9::text[]) = 0 or outbox.kind = any($9::text[]))
		and ` + outboxClaimable

// dueRowsSQL lists due rows for every issue of the project.
var dueRowsSQL = `select ` + outboxColumns + ` from outbox` + dueRowsWhere + ` order by next_at, id`

// dueRowsOfIssueSQL first reads this issue's rows through outbox_issue. OFFSET 0 keeps the
// issue read separate from the due filter: otherwise a generic plan can intersect outbox_issue
// with outbox_due, reading every due row of the project to answer one issue.
var dueRowsOfIssueSQL = `select ` + outboxColumns + ` from
		(select * from outbox where issue = $10::text offset 0) outbox` + dueRowsWhere + ` order by next_at, id`

// stateHeadSQL is DueRows' list of the state lane of issue $3: its head, the state row ($5 is the
// state lane's kinds) with the lowest sequence, kept where its kind is one of the kinds asked for
// ($4), it is due at $1 and under no live lease (outboxUnleasedDue), and its project is $2, the
// scope of DueRows' other lists. The inner read takes the first entry of issue $3 in
// outbox_state_seq_unique (issue, state_seq), whose predicate its `state_seq is not null` matches,
// so it reads one row however many are queued behind the head, in a generic plan as in a custom
// one. PostgreSQL pushes no condition into a subquery that has a limit, so the outer tests run on
// the head alone: a head that is not due, is leased or is of a kind not asked for answers nothing,
// never the row behind it.
//
// That is what outboxClaimable admits of a state row. The state kinds are in neither the lifecycle
// lane (outboxLaneFree) nor the rows a pause holds (outboxPauseFree), outboxInOrder's other rules
// name other kinds, and its state rule holds back every state row of the project with a sequence
// above the head's, whatever the head's own state. That rule would also offer a state row with no
// sequence, which this read passes over, but a state row lacks one only inside the transaction
// that queued it: the commit trigger of migration 20261126163320_state_events gives each its
// sequence when that transaction commits (TestEveryCommittedStateRowCarriesItsSequence).
var stateHeadSQL builtSQL = `select ` + outboxColumns + ` from (select * from outbox head
		where head.issue = $3::text and head.kind = any($5::text[]) and head.state_seq is not null
		order by head.state_seq limit 1) outbox
		where outbox.project = $2 and outbox.kind = any($4::text[]) and ` + outboxUnleasedDue

// claimRowSQL is ClaimRow's update, built once from the outbox's rules (outboxClaimable).
var claimRowSQL builtSQL = `update outbox set lease_token = $9, lease_until = $10
		where outbox.id = $8 and ` + outboxClaimable + `
		returning ` + outboxColumns

// heldRowsSQL is HeldRows' statement, built once from the outbox's rules (outboxClaimable,
// outboxLaneFree). The lifecycle-kind filter is written as an IN-list of SQL literals
// (lifecycleKindInList), each a kind the partial index predicate of outbox_project_kind_due names, so the
// generic plan can prove the predicate and use the index instead of a bitmap merge with
// outbox_due. The embedded predicates (outboxClaimable, outboxLaneFree) still reference $5 as a
// parameter: the outboxDueArgs position is unchanged.
var heldRowsSQL builtSQL = `select ` + outboxColumns + `, (select min(running.id) from outbox running
			where running.project = outbox.project and running.issue = outbox.issue and running.id <> outbox.id and running.kind in ` + lifecycleKindInList + ` and running.lease_until > $1) as waits_on
		from outbox where outbox.project = $8 and ($9::text = '' or outbox.issue = $9::text)
		and outbox.kind in ` + lifecycleKindInList + `
		and ` + outboxUnleasedDue + ` and not (` + outboxClaimable + `) and not ` + outboxLaneFree + `
		order by next_at, id`

// pauseHeld is the rows of the project $2 that its open pause holds at $1 and that are due and
// under no live lease: the outbox's own rules (outboxUnleasedDue, outboxPauseFree), the pause's
// negated, which PauseHeldRows lists and MarkPauseHeldRows marks.
var pauseHeld builtSQL = `outbox.project = $2 and ` + outboxUnleasedDue + ` and not ` + outboxPauseFree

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
