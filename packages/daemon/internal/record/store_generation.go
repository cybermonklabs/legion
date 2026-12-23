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
	describe := fmt.Sprintf("clear the generation of %s", issue.Key)
	if err := s.forgetKept(ctx, tx, issue.Tree, issue.Key, forget, describe); err != nil {
		return nil, err
	}
	return s.clearGeneration(ctx, tx, clearedIssue, issue.Key, issue.Generation, describe, keptPulls{})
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
	emptied, err := s.clearGeneration(ctx, tx, clearedTree, tree, generation, describe, kept)
	if err != nil {
		return nil, err
	}
	tag, err = tx.Exec(ctx, `update phases set completed_at = default
		where issue in (select key from issues where tree = $1) and completed_at <> timestamptz '0001-01-01 00:00:00+00'`, tree)
	if err != nil {
		return nil, fmt.Errorf("%s: empty its rows' completions: %w", describe, err)
	}
	noteRowsWritten(ctx, tag)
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

type clearIssueBy string

const (
	clearedIssue clearIssueBy = "key"
	clearedTree  clearIssueBy = "tree"
)

func (by clearIssueBy) relatedRows() string {
	if by == clearedIssue {
		return "issue = $1"
	}
	return "issue in (select key from issues where " + string(clearedTree) + " = $1)"
}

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

func changesRequestKind(kind NoticeKind) bool {
	switch kind {
	case "design-changes-requested", "basis-changes-requested":
		return true
	default:
		return false
	}
}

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

func (s *Postgres) clearGeneration(ctx context.Context, tx pgx.Tx, by clearIssueBy, key string, generation uint64, describe string,
	kept keptPulls) ([]string, error) {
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
	statements := append(runStatements(where, where), "delete from design_news_told where "+where)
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

func runStatements(where, phases string) []string {
	return []string{
		"update pull_requests set " +
			"head_run = null, planned_red = false, checked_head = '', failing = '[]'::jsonb, cancelled = '[]'::jsonb, " +
			"check_runs = '[]'::jsonb, statuses = '[]'::jsonb, merge_forward = null, forward_read = null, review_decision = null where " + where,
		"update pull_request_links set told_at = null, cleared_read = false where (told_at is not null or cleared_read) and " + where,
		"delete from phases where " + phases + " and (issue, role, step_task, step_place) not in " +
			"(select distinct on (issue, role) issue, role, step_task, step_place from phases where " + phases +
			" order by issue, role, " + rowNowOrder("phases") + ")",
		"update step_starts set entry_task = '', given_task = '', given_pull_known = false, given_pull_repo = '', given_pull_number = 0 where " +
			where + " and (entry_task <> '' or given_task <> '')",
		"update phases set handoff_commit = '', handoff_record = '', handoff_version = 0, handoff_report = '', handoff_session = '', " +
			"backward_moves = '{}'::jsonb, verdict = '', summary = '', decision = null, reviewed_head = '', reviewed_heads = '{}'::jsonb, " +
			"entry_task = '', entry_awaiting = null, entry_given_task = '', entry_given_entry = 0, entry_given_generation = 0, step_task = '', step_place = 0 where " + phases,
	}
}

func clearNeverMergedConfirmations(ctx context.Context, tx pgx.Tx, where, key, describe string) error {
	tag, err := tx.Exec(ctx, `update issues set never_merged_confirmed = false where never_merged_confirmed
		and key in (select issue from (select key as issue from issues) covered where `+where+`)`, key)
	if err != nil {
		return fmt.Errorf("%s: reset the never-merged confirmation: %w", describe, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

func clearReviewAssignments(ctx context.Context, tx pgx.Tx, where, key, describe string) error {
	tag, err := tx.Exec(ctx, "delete from review_assignments where "+where, key)
	if err != nil {
		return fmt.Errorf("%s: delete the review assignments: %w", describe, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

func notOpen(where string) string {
	return where + " and state <> 'open' and not ended_while_left"
}

type keptPulls struct {
	repos   []string
	numbers []int64
}

const keptSQL = " and (lower(repo), number::bigint) not in (select r, n from unnest($2::text[], $3::bigint[]) as kept(r, n))"

func (s *Postgres) keptAtMerge(ctx context.Context, tx pgx.Tx, tree string) (keptPulls, error) {
	issues, err := s.TreeIssues(ctx, tx, tree)
	if err != nil {
		return keptPulls{}, err
	}
	kept := keptPulls{repos: []string{}, numbers: []int64{}}
	for _, issue := range issues {
		if issue.Key == tree || !StandsIn(issue, phase.Merging) {
			continue
		}
		pr, err := s.MergeRunPullRequestRow(ctx, tx, issue.Key)
		if err != nil {
			return keptPulls{}, fmt.Errorf("read the own pull request of %s, which stands at its merge: %w", issue.Key, err)
		}
		if pr != nil && pr.State != PullRequestOpen {
			kept.repos = append(kept.repos, strings.ToLower(pr.Repo))
			kept.numbers = append(kept.numbers, int64(pr.Number))
		}
	}
	return kept, nil
}

func (s *Postgres) clearPullRequests(ctx context.Context, tx pgx.Tx, selects, describe, key string, generation uint64, args ...any) error {
	rows, err := tx.Query(ctx, `select issue, branch, state, number, head_sha, merge_sha, base, repo, merged_at, head_updated_at,
		merged_into_issue_base, merged_as_own, `+pullRequestLinked+`,
		(select i.generation from issues i where i.key = pull_requests.issue),
		(select i.repo from issues i where i.key = pull_requests.issue),
		(select i.github_repo from issues i where i.key = pull_requests.issue),
		(select i.default_branch from issues i where i.key = pull_requests.issue) from pull_requests
		where `+selects+` order by issue for update`, args...)
	if err != nil {
		return fmt.Errorf("%s: read the pull requests to delete: %w", describe, err)
	}
	var merged [][]clearedRow
	for rows.Next() {
		var (
			row      clearedRow
			mergedAt *time.Time
			current  int64
		)
		pr := &row.pr
		if err := rows.Scan(&pr.Issue, &pr.Branch, &pr.State, &pr.Number, &pr.HeadSHA, &pr.MergeSHA, &pr.Base, &pr.Repo, &mergedAt,
			&pr.HeadUpdatedAt, &pr.MergedIntoIssueBase, &pr.MergedAsOwn, &pr.Linked, &current, &row.issueRepo, &row.issueGitHubRepo,
			&row.issueDefaultBranch); err != nil {
			rows.Close()
			return fmt.Errorf("%s: read the pull requests to delete: %w", describe, err)
		}
		if pr.State != PullRequestMerged || pr.MergedIntoIssueBase {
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
			head_updated_at = greatest(cleared_pull_requests.head_updated_at, excluded.head_updated_at), cleared_at = excluded.cleared_at`,
		args...)
	if err != nil {
		return fmt.Errorf("%s: %w", describe, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

type clearedRow struct {
	pr                                             PullRequest
	issueRepo, issueGitHubRepo, issueDefaultBranch string
	generation                                     uint64
}

func (row clearedRow) merge() Merge {
	return Merge{Number: row.pr.Number, Head: row.pr.HeadSHA, SHA: row.pr.MergeSHA, Base: row.pr.Base, Repo: row.pr.Repo,
		MergedAt: row.pr.MergedAt}
}

func (s *Postgres) clearedMerge(ctx context.Context, tx pgx.Tx, rows []clearedRow) (clearedRow, bool, error) {
	issue := Issue{Key: rows[0].pr.Issue, Repo: rows[0].issueRepo, GitHubRepo: rows[0].issueGitHubRepo, DefaultBranch: rows[0].issueDefaultBranch}
	plan, err := s.Plan(ctx, tx, issue.Key, rows[0].generation)
	if err != nil {
		return clearedRow{}, false, err
	}
	if plan == nil && len(rows) == 1 {
		return rows[0], true, nil
	}
	var merging string
	var merges bool
	if plan != nil {
		merging, merges = plan.MergingTask()
	}
	taskOf := func(row clearedRow) (string, bool) {
		if plan == nil {
			return "", false
		}
		return plan.TaskOfBranch(issue, row.pr.Repo, row.pr.Branch)
	}
	onMergingBranch := func(row clearedRow) bool {
		if plan == nil {
			return plan.HoldsBranch(issue, row.pr.Repo, row.pr.Branch)
		}
		task, held := taskOf(row)
		return held && merges && task == merging
	}
	var recorded *PullRequest
	if plan == nil || merges {
		byIssue, err := issueRows(ctx, tx, []string{issue.Key}, fmt.Sprintf("read the pull requests of %s to find its own", issue.Key), "clearedMerge")
		if err != nil {
			return clearedRow{}, false, err
		}
		every := byIssue[issue.Key]
		for at := range every {
			every[at].classify(issue, plan)
		}
		if at := ownPullRequest(every, merging); at >= 0 && every[at].MergedAsOwn {
			recorded = &every[at].PullRequest
		}
	}
	own := func(row clearedRow) bool {
		if recorded != nil {
			return row.pr.Number == recorded.Number && strings.EqualFold(row.pr.Repo, recorded.Repo)
		}
		return onMergingBranch(row)
	}
	ofSet := func(row clearedRow) bool {
		_, held := taskOf(row)
		return onMergingBranch(row) || own(row) || !held && row.pr.Linked
	}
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

func compareTrue(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return 1
	}
	return -1
}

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
