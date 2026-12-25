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

func (s *Postgres) OpenTreeLifecycle(ctx context.Context, tx pgx.Tx, project, tree string, authority treelifecycle.Authority) (treelifecycle.Lifecycle, error) {
	return treelifecycle.Open(ctx, tx, project, tree, authority)
}

func (s *Postgres) TreeLifecycle(ctx context.Context, tx pgx.Tx, project, tree string) (treelifecycle.Lifecycle, bool, error) {
	return treelifecycle.Read(ctx, tx, project, tree)
}

func (s *Postgres) TreeLifecycles(ctx context.Context, tx pgx.Tx, project string, trees []string) (map[string]treelifecycle.Lifecycle, error) {
	return treelifecycle.ReadMany(ctx, tx, project, trees)
}

func (s *Postgres) ClearGeneration(ctx context.Context, tx pgx.Tx, issue Issue) error {
	describe := fmt.Sprintf("clear the generation of %s", issue.Key)
	return s.clearGeneration(ctx, tx, clearedIssue, issue.Key, issue.Generation, describe, keptPulls{})
}

func (s *Postgres) ClearTreeGeneration(ctx context.Context, tx pgx.Tx, tree string, generation uint64) error {
	describe := fmt.Sprintf("clear the generation of tree %s", tree)
	kept, err := s.keptAtMerge(ctx, tx, tree)
	if err != nil {
		return fmt.Errorf("%s: %w", describe, err)
	}
	tag, err := tx.Exec(ctx, `update issues set tree_generation = generation where key = $1 and tree = key`, tree)
	if err != nil {
		return fmt.Errorf("%s: raise its tree generation: %w", describe, err)
	}
	noteRowsWritten(ctx, tag)
	if err := s.clearGeneration(ctx, tx, clearedTree, tree, generation, describe, kept); err != nil {
		return err
	}
	tag, err = tx.Exec(ctx, `update phases set completed_at = default
		where issue in (select key from issues where tree = $1) and completed_at <> timestamptz '0001-01-01 00:00:00+00'`, tree)
	if err != nil {
		return fmt.Errorf("%s: empty its rows' completions: %w", describe, err)
	}
	noteRowsWritten(ctx, tag)
	tag, err = tx.Exec(ctx, `update plan_tasks task set backward_moves = '{}'::jsonb from issues member
		where task.legacy_phase_counts and member.tree = $1 and member.key <> $1
		and task.issue = member.key and task.generation = member.generation
		and task.backward_moves <> '{}'::jsonb`, tree)
	if err != nil {
		return fmt.Errorf("%s: reset its converted members' counts: %w", describe, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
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

func (s *Postgres) clearGeneration(ctx context.Context, tx pgx.Tx, by clearIssueBy, key string, generation uint64, describe string,
	kept keptPulls) error {
	where := by.relatedRows()
	if err := s.clearPullRequests(ctx, tx, notOpen(where)+keptSQL, describe, key, generation, key, kept.repos, kept.numbers); err != nil {
		return err
	}
	if err := clearNeverMergedConfirmations(ctx, tx, where, key, describe); err != nil {
		return err
	}
	if err := clearReviewAssignments(ctx, tx, where, key, describe); err != nil {
		return err
	}
	if err := s.clearSlotBindings(ctx, tx, by, key); err != nil {
		return fmt.Errorf("%s: %w", describe, err)
	}
	return runClearStatements(ctx, tx, runStatements(where, where), key, describe)
}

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
			"check_runs = '[]'::jsonb, statuses = '[]'::jsonb, forward_read = null, review_decision = null, direct_review = null where " + where,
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
		if issue.Key == tree {
			continue
		}
		plan, err := s.Plan(ctx, tx, issue.Key, issue.Generation)
		if err != nil {
			return keptPulls{}, err
		}
		if plan == nil && !StandsIn(issue, phase.Merging) {
			continue
		}
		merges, err := s.MergeRunPullRequestRows(ctx, tx, issue.Key)
		if err != nil {
			return keptPulls{}, fmt.Errorf("read the merge pull requests of %s: %w", issue.Key, err)
		}
		for _, pr := range merges {
			if pr.State == PullRequestOpen {
				continue
			}
			if plan != nil {
				task, found := plan.TaskOf(pr.Task)
				if !found || task.Place.Kind != PlaceMerge || !task.State.RunningOrHeld() {
					continue
				}
			}
			kept.repos = append(kept.repos, strings.ToLower(pr.Repo))
			kept.numbers = append(kept.numbers, int64(pr.Number))
		}
	}
	return kept, nil
}

func (s *Postgres) clearPullRequests(ctx context.Context, tx pgx.Tx, selects, describe, key string, generation uint64, args ...any) error {
	rows, err := tx.Query(ctx, `select issue, branch, state, number, head_sha, merge_sha, base, repo, merged_at, head_updated_at,
		merged_as_own, `+pullRequestLinked+`,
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
			&pr.HeadUpdatedAt, &pr.MergedAsOwn, &pr.Linked, &current, &row.issueRepo, &row.issueGitHubRepo,
			&row.issueDefaultBranch); err != nil {
			rows.Close()
			return fmt.Errorf("%s: read the pull requests to delete: %w", describe, err)
		}
		if !IssueMerged(pr) {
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
	merging := plan.MergingTasks()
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
		return held && slices.Contains(merging, task)
	}
	var recorded map[string]PullRequest
	owners := merging
	if plan == nil {
		owners = []string{""}
	}
	if len(owners) != 0 {
		byIssue, err := issueRows(ctx, tx, []string{issue.Key}, fmt.Sprintf("read the pull requests of %s to find its own", issue.Key), "clearedMerge")
		if err != nil {
			return clearedRow{}, false, err
		}
		every := byIssue[issue.Key]
		for at := range every {
			every[at].classify(issue, plan)
		}
		for _, task := range owners {
			if at := ownPullRequest(every, task); at >= 0 && every[at].MergedAsOwn {
				if recorded == nil {
					recorded = make(map[string]PullRequest, len(owners))
				}
				recorded[task] = every[at].PullRequest
			}
		}
	}
	own := func(row clearedRow) bool {
		task, _ := taskOf(row)
		if pr, found := recorded[task]; found {
			return row.pr.Number == pr.Number && strings.EqualFold(row.pr.Repo, pr.Repo)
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
