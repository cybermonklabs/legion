package record

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// OpenTreeLifecycle is the admission fact's transactional entry point into the shared lifecycle
// barrier.
func (s *Postgres) OpenTreeLifecycle(ctx context.Context, tx pgx.Tx, project, tree string, authority treelifecycle.Authority) (treelifecycle.Lifecycle, error) {
	return treelifecycle.Open(ctx, tx, project, tree, authority)
}

// TreeLifecycle reads the tree's lifecycle without opening it.
func (s *Postgres) TreeLifecycle(ctx context.Context, tx pgx.Tx, project, tree string) (treelifecycle.Lifecycle, bool, error) {
	return treelifecycle.Read(ctx, tx, project, tree)
}

// TreeLifecycles reads the lifecycle of each of trees in one query, opening nothing; a tree with
// no row has no entry. project is the claim project token the tree_lifecycles table is keyed by,
// the value OpenTreeLifecycle takes, not the Dispatch project key.
func (s *Postgres) TreeLifecycles(ctx context.Context, tx pgx.Tx, project string, trees []string) (map[string]treelifecycle.Lifecycle, error) {
	return treelifecycle.ReadMany(ctx, tx, project, trees)
}

// ClearGeneration empties one issue's generation-scoped facts: its admission slot binding,
// a merged or closed pull request, the counters of one still open, its design gates, what its
// holders took of the approved design and its recorded handoffs, once forget has been run over
// the decisions kept on it and the changes requests queued on it (forgetKept), and answers the
// issues whose gates it emptied (clearGates): issue itself where it held a gate, else none. The
// generation it leaves is issue.Generation, so issue is the record before any write of its next
// generation.
func (s *Postgres) ClearGeneration(ctx context.Context, tx pgx.Tx, issue Issue, forget KeptForget) ([]string, error) {
	return s.clearIssueGeneration(ctx, tx, issue, forget, true)
}

func (s *Postgres) ClearGenerationKeepingWorkStart(ctx context.Context, tx pgx.Tx, issue Issue, forget KeptForget) ([]string, error) {
	return s.clearIssueGeneration(ctx, tx, issue, forget, false)
}

func (s *Postgres) clearIssueGeneration(ctx context.Context, tx pgx.Tx, issue Issue, forget KeptForget, clearWorkStart bool) ([]string, error) {
	describe := fmt.Sprintf("clear the generation of %s", issue.Key)
	if err := s.forgetKept(ctx, tx, issue.Tree, issue.Key, forget, describe); err != nil {
		return nil, err
	}
	return s.clearGeneration(ctx, tx, clearedIssue, issue.Key, issue.Generation, clearWorkStart, describe, keptPulls{})
}

// ClearTreeGeneration empties them for every issue of the tree. A root set back to todo starts a
// new generation of the whole tree, and its children carried the old one's pull request, gate and
// handoffs into it — a child re-entered at the new generation read a handoff of the last.
// generation is as Store.ClearTreeGeneration says. The clear is the one rerun of the whole tree,
// so it raises the tree's run too: the root's tree_generation takes the root's generation, which
// the re-admission beside it raised. A root's next change raises its generation alone and never
// calls this (ClearChangeGeneration).
//
// The members keep their generation and stand where they stood, so the clear keeps the own pull
// request of each member standing at its merge, whatever its state (keptAtMerge): that row is the
// one merge the member waits for, and with it gone its restarted merger finds nothing to merge and
// nobody is told. A clear of one issue
// (ClearGeneration) starts that issue's own next generation, whose tasks no longer stand at the old
// run's merge, and keeps no such row.
func (s *Postgres) ClearTreeGeneration(ctx context.Context, tx pgx.Tx, tree string, generation uint64, forget KeptForget) ([]string, error) {
	describe := fmt.Sprintf("clear the generation of tree %s", tree)
	if err := s.forgetKept(ctx, tx, tree, "", forget, describe); err != nil {
		return nil, err
	}
	kept, err := s.keptAtMerge(ctx, tx, tree)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", describe, err)
	}
	tag, err := tx.Exec(ctx, `update issues set tree_generation = generation where key = $1 and tree = key`, tree)
	if err != nil {
		return nil, fmt.Errorf("%s: raise its tree generation: %w", describe, err)
	}
	noteRowsWritten(ctx, tag)
	emptied, err := s.clearGeneration(ctx, tx, clearedTree, tree, generation, true, describe, kept)
	if err != nil {
		return nil, err
	}
	// The members keep their generation and their place, and the return starts each one's worker
	// again: each row's completion goes with the handoff the clear emptied (completed_at back to its
	// default, the zero time of a row with no completion, migration 0026), as clearHandoff empties
	// both at a step's next start (workflow's phaseHandoff{}), so that worker is owed its turn
	// (workflow's PhaseWorkerOwedTurn) and is not read as having completed it. The clear nulled each
	// row's decision, so no reader meets a zero completion with a decision (dueReviewRows reads
	// `completed_at <= $3` of a deferred decision alone). A clear of one issue starts its own next
	// generation, and a next change's clear keeps a completion the change reads (ClearGeneration,
	// ClearChangeGeneration), so neither resets it.
	tag, err = tx.Exec(ctx, `update phases set completed_at = default
		where issue in (select key from issues where tree = $1) and completed_at <> timestamptz '0001-01-01 00:00:00+00'`, tree)
	if err != nil {
		return nil, fmt.Errorf("%s: empty its rows' completions: %w", describe, err)
	}
	noteRowsWritten(ctx, tag)
	// Converted generations marked as phases-owned keep their reset rule on every tree return.
	// Native tasks, the root and earlier generations keep their counts.
	tag, err = tx.Exec(ctx, `update plan_tasks task set backward_moves = '{}'::jsonb from issues member
		where task.legacy_phase_counts and member.tree = $1 and member.key <> $1
		and task.issue = member.key and task.generation = member.generation
		and task.backward_moves <> '{}'::jsonb`, tree)
	if err != nil {
		return nil, fmt.Errorf("%s: reset its converted members' counts: %w", describe, err)
	}
	noteRowsWritten(ctx, tag)
	return emptied, nil
}

// clearIssueBy is the column a clear matches against $1: the issue's key or its tree.
type clearIssueBy string

const (
	clearedIssue clearIssueBy = "key"
	clearedTree  clearIssueBy = "tree"
)

// relatedRows selects rows by their issue column. A clear by key reaches its rows even if the
// issue itself is absent; a clear by tree finds the keys through the issues that belong to it.
// The tree's text names clearedTree, the one value left past the key's branch, so a reader that
// does not follow the branch reads the two texts the clears send and no third.
func (by clearIssueBy) relatedRows() string {
	if by == clearedIssue {
		return "issue = $1"
	}
	return "issue in (select key from issues where " + string(clearedTree) + " = $1)"
}

// forgetKept runs forget in tx over what the clear owes it, before the clear deletes the gates
// forget's rule reads: the decisions tree keeps on issue, or on any of its issues when issue is
// "", whoever claims or holds them, as one KeptDecisions, and the changes requests the outbox
// holds on the same issues (queuedChanges). Only the cleared issues' are handed over: a kept
// decision is asked of the gates of the issue it was made on, and a queued changes request of its
// row's issue's, which for the root's copy of a basis-changes-requested notice is the root and not
// the ancestor whose document the person reviewed, so that copy stands (workflow.RefSuperseded).
// Every other issue keeps its gates. The set carries decisions alone: it is read from the
// decisions kept (ParkedDecisions), and the approval a re-admission keeps for its root
// (KeepReadmittedApproval) is a row of another table, which this read leaves out, so this forget
// deletes no kept approval. That approval is owed to the root's next architect start, which asks
// it of the gates as they stand then, and with no gate row it stands (workflow.KeptDecisionsTask).
// A nil forget is refused before anything is read or written, so a clear handed no forget clears
// nothing.
func (s *Postgres) forgetKept(ctx context.Context, tx pgx.Tx, tree, issue string, forget KeptForget, describe string) error {
	if forget == nil {
		return fmt.Errorf("%s: no forget to run over the decisions kept on it, which the clear must run before it deletes the gates the forget's rule reads", describe)
	}
	decisions, err := s.ParkedDecisions(ctx, tx, tree)
	if err != nil {
		return fmt.Errorf("%s: %w", describe, err)
	}
	var owed KeptDecisions
	for _, d := range decisions {
		if issue == "" || d.Issue == issue {
			owed.Decisions = append(owed.Decisions, d.Mark())
		}
	}
	by, key := clearedTree, tree
	if issue != "" {
		by, key = clearedIssue, issue
	}
	queued, err := queuedChanges(ctx, tx, by, key)
	if err != nil {
		return fmt.Errorf("%s: %w", describe, err)
	}
	if err := forget(ctx, tx, tree, owed, queued); err != nil {
		return fmt.Errorf("%s: forget what is no longer the person's word: %w", describe, err)
	}
	return nil
}

// ChangesRequest is the person's changes request payload holds, read as the Notice it is, and
// whether it holds one: a notice whose kind reports a changes request (changesRequestKind), or the
// parked-decision controller notice that relays one. It is the one rule for which queued rows a
// reader of the outbox asks again whether the person's approval followed (workflow's
// NoticeSuperseded): the daemon's delivery of a notice and its publish of a relay (its stillOwed),
// and the clear of a generation (queuedChanges, whose select names the same rows by the fields
// this reads, which a test holds to this rule). An approval's own notice, or its relay, is the
// person's later word, so neither is asked again, nor is any other row.
func ChangesRequest(payload OutboxPayload) (Notice, bool) {
	switch payload := payload.(type) {
	case Notice:
		if changesRequestKind(payload.Kind) {
			return payload, true
		}
	case ControllerNotice:
		if payload.Kind == ParkedDecisionNotice && payload.Decision == DecisionDesignChangesRequested {
			return Notice(payload), true
		}
	}
	return Notice{}, false
}

// changesRequestKind says whether a notice of kind reports a person's changes request on a design
// document, which ChangesRequest takes: design-changes-requested, the spec decision a review of an
// issue's own document writes (SpecDecision), and basis-changes-requested, a review of the version
// of an ancestor's document that a step of a root stands open on (workflow's tellBasisChanges),
// which is no spec decision. That one is queued on the root and on the ancestor, and each copy
// names the ancestor's document (Notice.Ref) and carries the review's mark and the document
// reviewed (Notice.Review, Notice.Artifact). Asked on the ancestor, it is asked of the ancestor's
// own gate, so a person's approval of that document after the review answers it
// (dispatch://INFRA-3136/spec R2); asked on the root, whose gates hold no step of another issue's
// document, it stands (workflow.RefSuperseded). The daemon's test of the senders of a person's
// decision reads this switch, as it reads SpecDecision's, so a kind added here is a kind it holds
// every writer of to the one predicate.
func changesRequestKind(kind NoticeKind) bool {
	switch kind {
	case "design-changes-requested", "basis-changes-requested":
		return true
	default:
		return false
	}
}

// queuedChanges is every person's changes request the outbox holds on the selected issue or tree,
// a row a runner has leased included, oldest first: each row ChangesRequest
// accepts, read as the Notice it is (QueuedChanges). A row the select names that the rule refuses
// is an error, since the two have drifted apart.
func queuedChanges(ctx context.Context, tx pgx.Tx, by clearIssueBy, key string) ([]QueuedChanges, error) {
	rows, err := tx.Query(ctx, `select `+outboxColumns+` from outbox where `+by.relatedRows()+`
		and ((kind = $2 and payload->>'kind' in ($3, $4))
			or (kind = $5 and payload->>'kind' = $6 and payload->>'decision' = $7))
		order by id`, key, string(OutboxKindNotice), "design-changes-requested", "basis-changes-requested",
		string(OutboxKindControllerNotice), string(ParkedDecisionNotice),
		string(DecisionDesignChangesRequested))
	if err != nil {
		return nil, fmt.Errorf("read the changes requests the outbox holds: %w", err)
	}
	defer rows.Close()
	var queued []QueuedChanges
	for rows.Next() {
		row, err := scanOutbox(rows)
		if err != nil {
			return nil, fmt.Errorf("scan a changes request the outbox holds: %w", err)
		}
		payload, err := DecodeOutboxPayload(row)
		if err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		request, ok := ChangesRequest(payload)
		if !ok {
			return nil, fmt.Errorf("outbox row %d of kind %s holds no changes request by ChangesRequest's rule, "+
				"which the select of the changes requests must match", row.ID, row.Kind)
		}
		queued = append(queued, QueuedChanges{Row: row.ID, Kind: row.Kind, Issue: row.Issue, Notice: request})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the changes requests the outbox holds: %w", err)
	}
	return queued, nil
}

// clearGeneration clears bindings by issue key or tree and the corresponding records in other
// tables by their issue column, with key as $1. It clears the design gates in a statement of its
// own (clearGates) and answers the issues whose gates it emptied. What each holder took of those
// gates goes with them. A person's confirmation that the issue's work never merged goes too
// (clearNeverMergedConfirmations): a clear starts a generation, and the confirmation of the one
// it leaves authorizes nothing of the next.
//
// A pull request that is not open goes, and its clock — the updated_at of the newest lifecycle
// event it applied — is kept in cleared_pull_requests at its repository and number, the latest of
// every clear's, with the issue whose row the latest clear deleted and the moment of the clear's
// transaction (clearPullRequests). A row whose close or merge was written on it alone while its
// issue worked on another repository stays, with its mark and no clock (notOpen). GitHub can
// deliver an opened or a reopen of a deleted row after the clear, late or replayed from a message
// the intake gave up on, however late, and the workflow records such an event only when it is
// newer than that clock (workflow's pullRequestOpened,
// PullRequestOpening). The merge task's merged row, where present, is saved as the issue's
// snapshot before the rows go, so the merge outlives them (clearPullRequests, which chooses that
// row in generation for issue key, the current generation for every other issue).
// The clock's row is never deleted: a pull request recorded again is fenced by its own row from
// then on. The one-time rename pass moves it to a configured rename's new name with the issue's
// other rows, and where it merges the moved row into one the new name already holds, that row
// names the moved row's issue (RenameIssueRepository). A row of kept, the own pull request of a
// member that stands at its merge (keptAtMerge), stays whatever its state.
func (s *Postgres) clearGeneration(ctx context.Context, tx pgx.Tx, by clearIssueBy, key string, generation uint64, clearWorkStart bool,
	describe string, kept keptPulls) ([]string, error) {
	where := by.relatedRows()
	if err := s.clearPullRequests(ctx, tx, notOpen(where)+keptSQL, describe, key, generation, key, kept.repos, kept.numbers); err != nil {
		return nil, err
	}
	if err := clearNeverMergedConfirmations(ctx, tx, where, key, describe); err != nil {
		return nil, err
	}
	if err := clearReviewAssignments(ctx, tx, where, key, describe); err != nil {
		return nil, err
	}
	if err := s.clearSlotBindings(ctx, tx, by, key); err != nil {
		return nil, fmt.Errorf("%s: %w", describe, err)
	}
	// What each holder took of the approved design goes with the gate it was taken from: the
	// next generation registers its gate again, and its work starts from what that gate
	// approves, which its first working phase takes as its baseline (workflow's Engine.enter),
	// and the root's architect row from its tree's first opening. A row kept across the clear
	// would hold the new generation's work to versions of a design its architect has written
	// again, and owe it news of changes it never stood on. A delivery's copy of what a prompt
	// carried (the claim store's pending_task_deliveries.carried_news) is left as it stands:
	// each item and opening of it is marked with the run it was rendered in, the generation of
	// its issue and of its tree's root (DeliveryNewsItem.Generation and TreeGeneration), and
	// the write beside this clear raises one of the two for every issue it covers (its callers:
	// workflow's ReenterChild and moveIntoTree raise the issue's own, admit's readmit the
	// root's, and ClearTreeGeneration the tree's). So that copy counts as a credit nowhere after
	// the clear, neither in the read of what an audience took nor in the fold of its turn's
	// result (the SQL function design_news_current), and a prompt of it whose turn starts after
	// the clear confirms nothing for the next run: the news stays owed to that run, which its own
	// start tells.
	statements := append(runStatements(where, where), "delete from design_news_told where "+where)
	if clearWorkStart {
		// A tree readmission advances the root's generation, not its members'.
		statements = append(statements, "update issues set work_start = null where key = $1 and work_start is not null")
	}
	if err := runClearStatements(ctx, tx, statements, key, describe); err != nil {
		return nil, err
	}
	return s.clearGates(ctx, tx, where, key, describe)
}

// ClearChangeGeneration empties one issue's facts of the generation a next change leaves,
// generation: its merged pull request, with its clock kept and its merge saved as the issue's
// snapshot (clearPullRequests, which chooses that merge in generation's plan), the reading of one
// still open, and its recorded handoffs and the step each phases row ran, the rows of a role folded
// first into its row now (runStatements), as ClearGeneration empties them. It keeps the design
// gate and what each holder took of it (design_news_told), so the change asks no person for a new
// approval and owes nobody news of a design that did not change, and it runs no forget for the
// same reason: nothing of the person's word is dropped, so there is nothing to forget and no
// emptied gate to publish. For a tree root it keeps the tree's architect's phases rows whole too,
// each row of each step it ran, unfolded: the tree's architect runs on the tree's generation,
// which a next change leaves, so its entries' tasks, their steps and its counts are of a run that
// goes on. It touches no other issue's rows.
func (s *Postgres) ClearChangeGeneration(ctx context.Context, tx pgx.Tx, issue string, generation uint64) error {
	describe := fmt.Sprintf("clear the generation of %s for its next change", issue)
	where := clearedIssue.relatedRows()
	if err := s.clearPullRequests(ctx, tx, notOpen(where), describe, issue, generation, issue); err != nil {
		return err
	}
	if err := clearNeverMergedConfirmations(ctx, tx, where, issue, describe); err != nil {
		return err
	}
	if err := clearReviewAssignments(ctx, tx, where, issue, describe); err != nil {
		return err
	}
	phases := where + " and not (role = '" + string(claim.RoleArchitect) +
		"' and exists (select 1 from issues root where root.key = $1 and root.tree = root.key))"
	return runClearStatements(ctx, tx, runStatements(where, phases), issue, describe)
}

// runClearStatements runs each statement of a clear with key as $1.
func runClearStatements(ctx context.Context, tx pgx.Tx, statements []string, key, describe string) error {
	for _, statement := range statements {
		tag, err := tx.Exec(ctx, statement, key)
		if err != nil {
			return fmt.Errorf("%s: %w", describe, err)
		}
		noteRowsWritten(ctx, tag)
	}
	return nil
}

// runStatements are the statements that empty the facts one run owns: the last run's reading of a
// pull request still open and the task of each run's entry, over the issues where selects, and the
// handoffs and counts of the phases rows phases selects, and the step each ran, with the
// rows of one role among them folded first into its row now (rowNowOrder), each run with the key
// as $1. The two predicates are the same for
// a whole generation's clear and differ for the clear a next change makes, which keeps a tree
// root's architect rows, every one of them, as they stand (ClearChangeGeneration). Native task
// counts belong to their plan generation and stay there. ClearTreeGeneration resets only the
// converted members whose counts followed the phases-owned rule. A pull request that is not open
// is cleared first.
func runStatements(where, phases string) []string {
	return []string{
		// An open pull request is kept across a new generation, but the last one's reading of it is
		// not: its checks settlement is of a head nobody has judged since, and the
		// review round's decision goes with the phases below, and so does its head run, whose
		// replay would put the old generation's judgement back. Its pushes stay, each a fact about
		// two commits, and so does its newest review, which orders every review it will have, and
		// the checks its base branch requires, which belong to the base, not the generation. So
		// does conflicting_head, the head the daemon last judged conflicting with its base: like
		// mergeability beside it, it is GitHub's answer about that head and that base, which a new
		// generation of the issue's work does not make false. A head that still does not merge
		// still does not merge, and the moves back it excuses are counted again from the clear of
		// the counts below, so nothing of the old generation's counting survives it. conflict_read, a first conflicting
		// read still waiting for its second (PullRequest.ConflictRead), stays for the same reason:
		// it is GitHub's answer, and the second read that confirms or releases it is still owed.
		// merge_forward goes (PullRequest.MergeForward): it is the old run's ask that a role - the
		// agent of its task's implementation step, or in merging the merger - merge the base
		// forward, and the new generation decides afresh, on its own confirmed conflict, whether to
		// ask again. forward_read goes too (PullRequest.ForwardRead): the observation and its answer
		// belong to the old generation's work in merging. What the pull request remembers of its
		// settled heads stays (PullRequest.SettledHeads, pull_request_settled_heads). Its head run's
		// rows stay too, until the next write of the pull request deletes them: a record with no run
		// open reads none of them (loadSettledHeads).
		"update pull_requests set " +
			"head_run = null, planned_red = false, checked_head = '', failing = '[]'::jsonb, cancelled = '[]'::jsonb, " +
			"check_runs = '[]'::jsonb, statuses = '[]'::jsonb, merge_forward = null, forward_read = null, review_decision = null where " + where,
		// The issue's links stay: they are Dispatch's, and outlive a run. What the old run told of
		// them goes (PullRequestLink.ToldAt), so the new run tells its architect of each link that
		// holds its close once again, and so does the mark of the old run's clear's read
		// (PullRequestLink.ClearedRead): this clear queues the read again (workflow's rereadLinks),
		// which is owed until it lands. Each link keeps its refusal, which is a fact of the pull
		// request and not of the run.
		"update pull_request_links set told_at = null, cleared_read = false where (told_at is not null or cleared_read) and " + where,
		// The step goes from each row below, and a role keeps a row for each step it ran, the
		// implementer one for its retro beside them, so the rows of one role fold first into its
		// row now, the first in rowNowOrder: the row of the step whose runs raised the role's
		// highest entry, the number the role's next entry rises above, which is never reset, or,
		// where its runs raised none above the entry a row holds, a release before's, that row. The
		// other rows are the last generation's steps, whose reports go with the generation. The
		// fold reads the rows the update below clears (phases), so a row the clear keeps whole, a
		// tree root's architect's on a next change, keeps every row of its role.
		"delete from phases where " + phases + " and (issue, role, step_task, step_place) not in " +
			"(select distinct on (issue, role) issue, role, step_task, step_place from phases where " + phases +
			" order by issue, role, " + rowNowOrder("phases") + ")",
		// The entry's task goes with the run, and the entry itself stays where it stands: the
		// number is never reset, so a worker still holding the old entry's task is behind the role
		// rather than level with it, and the first run of the re-admitted tree — its promotion, or
		// the admission pass that finds it running first — raises the entry again and writes the
		// task of that entry on its own run (admit's startMidPhaseMembers). A phase worker's entry is
		// its run's (RunEntry), so the task of each run's entry goes from the run, with the task its
		// role was given for it (RunEntry.Given): they were the old run's. The generation alone would
		// not retire them on a member of a re-admitted tree, which keeps its own generation while its
		// root takes a new one. That the number is never reset is also what keeps a review of the
		// old entry from moving the reviewer's commit after that run begins: the daemon recorded it at a
		// number the reviewer's run has left (PhaseRow.ReviewedHead), and until then the run holds
		// no entry's task. The number the run's start raised stays, and so do the moment, the move
		// that raised it (entry_moved_back) and the phase it moved from, which the promotion writes
		// again on the run it starts.
		"update step_starts set entry_task = '', given_task = '', given_pull_known = false, given_pull_repo = '', given_pull_number = 0 where " +
			where + " and (entry_task <> '' or given_task <> '')",
		// The architect's row keeps its own entry the same way: its task goes, and so does the wait
		// a resume kept on the entry, with the task it was about, and the step each row ran
		// (step_task, step_place), a step of the last generation's plan, whose task ids the new
		// generation's plan need not share. The counts go too: the new generation counts its moves
		// back from nothing. Every agent's reviewed
		// commit and history go with the step's report: the new generation reads the whole change.
		// Legacy worker-entry columns are cleared as the release that wrote them cleared them.
		"update phases set handoff_commit = '', handoff_record = '', handoff_version = 0, handoff_report = '', handoff_session = '', " +
			"backward_moves = '{}'::jsonb, verdict = '', summary = '', decision = null, reviewed_head = '', reviewed_heads = '{}'::jsonb, " +
			"entry_task = '', entry_awaiting = null, entry_given_task = '', entry_given_entry = 0, entry_given_generation = 0, step_task = '', step_place = 0 where " + phases,
	}
}

// clearNeverMergedConfirmations resets the never-merged confirmation of each issue where selects,
// with key as $1: a clear starts a generation, and a confirmation given for the one it leaves
// authorizes nothing of the next (ConsumeNeverMergedConfirmation). where reads the issue column,
// as every other statement of a clear does, so the issues table is read under that name.
func clearNeverMergedConfirmations(ctx context.Context, tx pgx.Tx, where, key, describe string) error {
	tag, err := tx.Exec(ctx, `update issues set never_merged_confirmed = false where never_merged_confirmed
		and key in (select issue from (select key as issue from issues) covered where `+where+`)`, key)
	if err != nil {
		return fmt.Errorf("%s: reset the never-merged confirmation: %w", describe, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

// clearReviewAssignments deletes the review assignments of the issues where selects, with key as
// $1: an architect's assignment of a pull request to an issue's reviewer is of the run it was
// written in (ReviewAssignment), so it goes with the run, and the next run's reviewer reviews its
// own pull request or what its architect assigns it again. It is a statement of its own, not one
// of runStatements, so the texts each clear's loop sends stay within what the claims-read
// inventory walks (textcheck/claimwalk's maxCombinations).
func clearReviewAssignments(ctx context.Context, tx pgx.Tx, where, key, describe string) error {
	tag, err := tx.Exec(ctx, "delete from review_assignments where "+where, key)
	if err != nil {
		return fmt.Errorf("%s: delete the review assignments: %w", describe, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

// notOpen is where, a clear's predicate over its issues' rows, narrowed to the pull requests that
// are not open and carry no end written while their issue worked on another repository: a clear
// keeps an open pull request across a new generation, and clears its own stale reading of it beside
// the generation's other facts (clearGeneration). It keeps a row whose close or merge was written
// on the row alone while its issue worked elsewhere (ended_while_left, MarkPullRequestEndedWhileLeft)
// too: that end is no fact of the issue's work, so its merge is never the issue's snapshot and its
// clock fences nothing, and the row and its mark must stand until a return or a link reopens it and
// a read applies the end in full (ReopenPullRequestsEndedWhileLeft, ReopenPullRequestEndedWhileLeft).
func notOpen(where string) string {
	return where + " and state <> 'open' and not ended_while_left"
}

// keptPulls is the rows a clear keeps whatever their state, by repository (lower case) and number,
// as keptSQL reads them at $2 and $3.
type keptPulls struct {
	repos   []string
	numbers []int64
}

// keptSQL narrows a clear's delete of the pull requests to the rows not of keptPulls ($2, $3).
const keptSQL = " and (lower(repo), number::bigint) not in (select r, n from unnest($2::text[], $3::bigint[]) as kept(r, n))"

// keptAtMerge is the own pull request of each task of each member of tree that stands at its merge
// and that is not open: of a member with no plan rows that stands in merging (StandsIn, the reading
// the workflow's judge of a merge wait takes, awaitsMerge), its one task's, and of a member with a
// plan, each task of it that merges by itself (StoredPlan.MergesTask) and stands, running or held,
// at its merge place; the row that task's run names, else the one the record ranks its own
// (MergeRunPullRequestRow, which the workflow's merge reads as that task's merge). A tree clear
// keeps it (ClearTreeGeneration): the member keeps its generation and the task still stands at its
// merge, so its merge or close is the task's, as an earlier run's clear keeps it (workflow's
// earlierRunChange). The root is re-admitted at the generation the clear starts and stands at no
// merge of the old one.
func (s *Postgres) keptAtMerge(ctx context.Context, tx pgx.Tx, tree string) (keptPulls, error) {
	issues, err := s.TreeIssues(ctx, tx, tree)
	if err != nil {
		return keptPulls{}, err
	}
	kept := keptPulls{repos: []string{}, numbers: []int64{}}
	for _, issue := range issues {
		if issue.Key == tree {
			continue
		}
		plan, err := s.Plan(ctx, tx, issue.Key, issue.Generation)
		if err != nil {
			return keptPulls{}, err
		}
		var atMerge []string
		switch {
		case plan == nil && StandsIn(issue, phase.Merging):
			atMerge = []string{""}
		case plan != nil:
			for _, task := range plan.Tasks {
				if task.Place.Kind == PlaceMerge && task.State.RunningOrHeld() && plan.MergesTask(task.Task) {
					atMerge = append(atMerge, task.Task)
				}
			}
		}
		for _, task := range atMerge {
			pr, err := s.MergeRunPullRequestRow(ctx, tx, issue.Key, task)
			if err != nil {
				return keptPulls{}, fmt.Errorf("read the own pull request of %s, whose task %q stands at its merge: %w", issue.Key, task, err)
			}
			if pr != nil && pr.State != PullRequestOpen {
				kept.repos = append(kept.repos, strings.ToLower(pr.Repo))
				kept.numbers = append(kept.numbers, int64(pr.Number))
			}
		}
	}
	return kept, nil
}

// clearPullRequests deletes the pull requests where selects, with args from $1, and keeps each
// deleted row's clock, in the caller's transaction. It is the one writer of a clear's clocks, so
// the clock of a deleted row is recorded one way whichever writer deleted it: the clear of a whole
// generation and the clear a next change makes (ClearChangeGeneration), which take every row of
// the issues they cover that is not open, whichever task's branch it is on, but a row whose end
// was written on it alone while its issue worked on another repository (notOpen), the
// rename pass's delete of each row a configured rename would hold twice, the issue's row on the
// old name and that row's branch alone (RenameIssueRepository), which takes the row whatever its
// state, and the delete of one open row of an issue whose pull request a read of its link or its
// merge or close event found merged or closed before the issue's run began
// (ClearEarlierRunPullRequest).
//
// Before the delete it locks those rows and saves, of each issue among them, the merge of one
// merged row as the issue's snapshot (putMergeSnapshot): the row's number, repository, merge
// commit, base, final head and merged_at. A row whose merge went into another issue's branch
// (PullRequest.MergedIntoIssueBase) is no merge of the issue and is never saved: only its clock is
// kept. The same holds for a retired number: a later task can reuse its branch, not its merge.
// Every row of the issue stands until the delete, and PutMergeSnapshot lets any merged row's
// merge replace a snapshot of another, so a save of each would keep whichever the read gave last,
// in an order nothing fixes. The one row saved is the same in any order (clearedMerge): the newest
// merge of the issue's set, as the move into verifying takes the merge snapshot (workflow's
// newestMergeOfRun), by the moment GitHub made it (CompareMergeTimes: its merged_at, else the
// moment GitHub last changed the pull request). A merge of the set is a row on the branch of a task
// that merges by itself in the plan of the generation the clear leaves (StoredPlan.MergesTask, as
// MergePullRequest reads it), or, where that generation has no plan rows, on the issue's own branch
// in its repository (StoredPlan.HoldsBranch); each such task's own row where it merged as its
// task's own (PullRequest.MergedAsOwn), as the shared rule takes it among every row of the issue,
// open ones and those the clear keeps included, by that plan (ownPullRequest), which, of an issue
// with no plan rows, can stand on another branch of its repository; and a row the issue links on no
// task's branch. A row of a task of the plan that does not merge by itself, or one neither held nor
// linked, is no merge of the set. Of a generation with plan rows it is never saved, so a pull request
// of such a task merged outside the plan is no merge of the issue, and a clear that deletes no merge
// of the set saves no snapshot; of a generation with no plan rows it is saved only where the clear
// deletes no merge of the set. At one moment a task's own row is the newer, then the higher number,
// then the repository's name: that row alone where it merged as its task's own, and every row on
// the branch of a task that merges where none of that task's did.
// That generation is generation for issue key and the current one for every other issue: a
// re-admission writes its root's next generation before its tree's clear and passes the one before
// (ClearTreeGeneration, admit's readmit), and a next change, written before its clear too, passes
// the generation it leaves (ClearChangeGeneration). A row written before pull_requests had
// merged_at holds none and saves no time; a known merged_at lets the save replace an older
// snapshot or fill a missing time as PutMergeSnapshot's rule says, and the save never replaces a
// snapshot of a merge GitHub made later than the one it keeps (putMergeSnapshot), so the snapshot
// a clear leaves is the newest merge it knows. The snapshot is on the issue's own row
// (Issue.Merge), which no clear touches, so the merge outlives the row this deletes and the issue
// keeps its positive evidence (MergeHistoryOf).
func (s *Postgres) clearPullRequests(ctx context.Context, tx pgx.Tx, selects, describe, key string, generation uint64, args ...any) error {
	rows, err := tx.Query(ctx, `select issue, branch, state, number, head_sha, merge_sha, base, repo, merged_at, head_updated_at,
		merged_into_issue_base, merged_as_own, `+pullRequestLinked+`, `+pullRequestRetired+`,
		(select i.generation from issues i where i.key = pull_requests.issue),
		(select i.repo from issues i where i.key = pull_requests.issue),
		(select i.github_repo from issues i where i.key = pull_requests.issue),
		(select i.default_branch from issues i where i.key = pull_requests.issue) from pull_requests
		where `+selects+` order by issue for update`, args...)
	if err != nil {
		return fmt.Errorf("%s: read the pull requests to delete: %w", describe, err)
	}
	var merged [][]clearedRow // each issue's merged rows, the issues in the read's order
	for rows.Next() {
		var (
			row      clearedRow
			mergedAt *time.Time
			retired  bool
			current  int64
		)
		pr := &row.pr
		if err := rows.Scan(&pr.Issue, &pr.Branch, &pr.State, &pr.Number, &pr.HeadSHA, &pr.MergeSHA, &pr.Base, &pr.Repo, &mergedAt,
			&pr.HeadUpdatedAt, &pr.MergedIntoIssueBase, &pr.MergedAsOwn, &pr.Linked, &retired,
			&current, &row.issueRepo, &row.issueGitHubRepo, &row.issueDefaultBranch); err != nil {
			rows.Close()
			return fmt.Errorf("%s: read the pull requests to delete: %w", describe, err)
		}
		if pr.State != PullRequestMerged || pr.MergedIntoIssueBase || retired {
			continue
		}
		pr.MergedAt, row.generation = utcOrZero(mergedAt), uint64(current)
		if pr.Issue == key {
			row.generation = generation
		}
		if n := len(merged); n > 0 && merged[n-1][0].pr.Issue == pr.Issue {
			merged[n-1] = append(merged[n-1], row)
		} else {
			merged = append(merged, []clearedRow{row})
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("%s: read the pull requests to delete: %w", describe, err)
	}
	for _, issueRows := range merged {
		kept, found, err := s.clearedMerge(ctx, tx, issueRows)
		if err == nil && found {
			_, err = s.putMergeSnapshot(ctx, tx, kept.pr.Issue, kept.merge(), MergeMadeAt(&kept.pr))
		}
		if err != nil {
			return fmt.Errorf("%s: keep the merge of the pull request to delete: %w", describe, err)
		}
	}
	tag, err := tx.Exec(ctx, `with cleared as (
			delete from pull_requests where `+selects+` returning issue, repo, number, head_updated_at)
		insert into cleared_pull_requests (repo, number, issue, head_updated_at, cleared_at)
		select repo, number, issue, head_updated_at, now() from cleared
		on conflict (repo, number) do update set issue = excluded.issue,
			head_updated_at = greatest(cleared_pull_requests.head_updated_at, excluded.head_updated_at),
			cleared_at = excluded.cleared_at`,
		args...)
	if err != nil {
		return fmt.Errorf("%s: %w", describe, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

// clearedRow is a merged row a clear deletes, as much of its record as the choice of the merge it
// keeps reads (clearPullRequests), with its issue's repository and default branch and the
// generation the clear leaves of its issue.
type clearedRow struct {
	pr                                             PullRequest
	issueRepo, issueGitHubRepo, issueDefaultBranch string
	generation                                     uint64
}

// merge is the merge of row's pull request, as the issue's snapshot holds it (Issue.Merge).
func (row clearedRow) merge() Merge {
	return Merge{Number: row.pr.Number, Head: row.pr.HeadSHA, SHA: row.pr.MergeSHA, Base: row.pr.Base, Repo: row.pr.Repo,
		MergedAt: row.pr.MergedAt}
}

// clearedMerge is the row whose merge a clear saves of rows, the merged rows of one issue it
// deletes, by the rule clearPullRequests states, whatever their order, and true; false where the
// generation the clear leaves has plan rows and none of rows is a merge of the issue's set, which
// saves no snapshot.
func (s *Postgres) clearedMerge(ctx context.Context, tx pgx.Tx, rows []clearedRow) (clearedRow, bool, error) {
	issue := Issue{Key: rows[0].pr.Issue, Repo: rows[0].issueRepo, GitHubRepo: rows[0].issueGitHubRepo, DefaultBranch: rows[0].issueDefaultBranch}
	plan, err := s.Plan(ctx, tx, issue.Key, rows[0].generation)
	if err != nil {
		return clearedRow{}, false, err
	}
	if plan == nil && len(rows) == 1 {
		return rows[0], true, nil
	}
	var merging []string
	if plan != nil {
		merging = plan.MergingTasks()
	}
	// taskOf is the task of the plan whose branch row stands on, none for every row of a
	// generation with no plan rows.
	taskOf := func(row clearedRow) (string, bool) {
		if plan == nil {
			return "", false
		}
		return plan.PullRequestTask(issue, row.pr.Repo, row.pr.Branch)
	}
	// onMergingBranch says whether row stands on the branch of a task that merges by itself, or, of
	// a generation with no plan rows, on the issue's own branch in its repository.
	onMergingBranch := func(row clearedRow) bool {
		if plan == nil {
			return plan.HoldsBranch(issue, row.pr.Repo, row.pr.Branch)
		}
		task, held := taskOf(row)
		return held && slices.Contains(merging, task)
	}
	// recorded is, by task, the own pull request of each task that merges as the shared rule takes
	// it (ownPullRequest) among every row of the issue, an open row and a row this clear does not
	// delete included, each classified again by the plan of the generation the clear leaves
	// (classify), where that row merged as its task's own (PullRequest.MergedAsOwn); a task with no
	// entry has none, and then every row on that task's branch is its own (onMergingBranch). The
	// one task of a generation with no plan rows is "".
	recorded := make(map[string]PullRequest)
	owners := merging
	if plan == nil {
		owners = []string{""}
	}
	if len(owners) > 0 {
		byIssue, err := issueRows(ctx, tx, []string{issue.Key}, fmt.Sprintf("read the pull requests of %s to find its own", issue.Key), "clearedMerge")
		if err != nil {
			return clearedRow{}, false, err
		}
		every := byIssue[issue.Key]
		for at := range every {
			every[at].classify(issue, plan, merging)
		}
		for _, task := range owners {
			if at := ownPullRequest(every, task); at >= 0 && every[at].MergedAsOwn {
				recorded[task] = every[at].PullRequest
			}
		}
	}
	own := func(row clearedRow) bool {
		task, _ := taskOf(row)
		if mine, ok := recorded[task]; ok {
			return row.pr.Number == mine.Number && strings.EqualFold(row.pr.Repo, mine.Repo)
		}
		return onMergingBranch(row)
	}
	ofSet := func(row clearedRow) bool {
		_, held := taskOf(row)
		return onMergingBranch(row) || own(row) || !held && row.pr.Linked
	}
	// Of a generation with plan rows, only a merge of the set is the issue's: a sibling task's
	// merged pull request is none, and saves nothing even where the clear deletes no other.
	candidates := rows
	if plan != nil {
		candidates = slices.DeleteFunc(slices.Clone(rows), func(row clearedRow) bool { return !ofSet(row) })
		if len(candidates) == 0 {
			return clearedRow{}, false, nil
		}
	}
	return slices.MaxFunc(candidates, func(a, b clearedRow) int {
		return cmp.Or(compareTrue(ofSet(a), ofSet(b)), CompareMergeTimes(&a.pr, &b.pr), compareTrue(own(a), own(b)),
			cmp.Compare(a.pr.Number, b.pr.Number), strings.Compare(strings.ToLower(a.pr.Repo), strings.ToLower(b.pr.Repo)))
	}), true, nil
}

// compareTrue orders false before true, as cmp.Compare orders two numbers.
func compareTrue(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return 1
	}
	return -1
}

// clearGates deletes the design gates of every issue the clear covers and answers each issue it
// emptied, once, in key order: those gates recorded a document until this statement, and
// Dispatch holds the set they recorded until something tells it otherwise, so the clear's caller
// queues a publication of the empty set for each (workflow's Engine.ClearGeneration). The
// caller queues it, not this store, because the caller's store is the one that wakes the
// issue's board lane when the clear commits (the daemon's projectRecords), which this store
// knows nothing of. The delete names the issues it emptied rather than the clear naming every
// issue it covers, so an issue that held no gate row — the ordinary child of a re-entry, and
// every member of a re-admitted tree whose architect registered nothing — costs no Dispatch
// write. A row comes back for each step, so an issue gated on several steps is answered once.
//
// The delete takes each step's answer away too. It returns each row it deleted, as scanGate reads
// it, and the transaction's own time, and with the state events on (PublishState) queues one state
// change for each issue it emptied, naming each step's designGate from its answer to null
// (gateChange), in step order (DesignSteps) and due at that time. The switch decides the queue
// alone, so the delete is one statement either way. This store queues that change itself, as
// PutGate does, since the state lane is the project's and its wake is the one PublishState was
// handed.
func (s *Postgres) clearGates(ctx context.Context, tx pgx.Tx, where, key, describe string) ([]string, error) {
	rows, err := tx.Query(ctx, "delete from design_gates where "+where+" returning "+gateColumns+", now()", key)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", describe, err)
	}
	var due time.Time
	cleared, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (DesignGate, error) { return scanGate(row, &due) })
	if err != nil {
		return nil, fmt.Errorf("%s: %w", describe, err)
	}
	if len(cleared) > 0 {
		noteRecordWrite(ctx)
	}
	slices.SortFunc(cleared, func(a, b DesignGate) int {
		return cmp.Or(strings.Compare(a.Issue, b.Issue), cmp.Compare(slices.Index(DesignSteps, a.Step), slices.Index(DesignSteps, b.Step)))
	})
	state := s.state.Load()
	emptied := make([]string, 0, len(cleared))
	for at := 0; at < len(cleared); {
		issue := cleared[at].Issue
		var changes []StateFieldChange
		for ; at < len(cleared) && cleared[at].Issue == issue; at++ {
			changes = append(changes, gateChange(cleared[at].Step, &cleared[at], nil)...)
		}
		emptied = append(emptied, issue)
		if state == nil {
			continue
		}
		if err := s.queueStateChange(ctx, tx, state, keyProject(issue), issue, changes, due); err != nil {
			return nil, fmt.Errorf("%s: %w", describe, err)
		}
	}
	return emptied, nil
}
