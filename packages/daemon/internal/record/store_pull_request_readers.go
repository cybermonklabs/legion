package record

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// pullRequestColumns are the columns of a pull request row, with, in place of a task the table
// does not store, the repository, default branch and tasks of the plan of the row's issue at the
// issue's generation (pullRequestPlan), and whether the row's issue links it (pullRequestLinked):
// scanPullRequest derives the row's task from them, its branch and its repository
// (PullRequest.Task), so a row's task is always the task whose branch it is on now, whatever task
// held that branch when the row was written, and a row's link is the link the issue holds now. A
// query that selects them names the table pull_requests with no alias, since pullRequestPlan and
// pullRequestLinked refer to pull_requests.
const pullRequestColumns = `issue, ` + pullRequestPlan + `, ` + pullRequestLinked + `, repo, number, branch, base, base_moved, head_sha,
	head_updated_at, draft, draft_at, draft_changed_at, failing, cancelled, check_runs,
	generation, snapshot, statuses, pushes, head_moves, head_run, review_seen, review_seen_at, state,
	checked_head, mergeability, merge_state, reviews_requested, head_checks, null_mergeable_reads, null_mergeable_since,
	evidence_read_at, state_read_at,
	conflicting_head, merge_sha, conflict_read, merge_forward, forward_read, conflict_notice, merged_at, merged_into_issue_base, merged_as_own, review_decision`

// pullRequestPlan is the issue of a pull_requests row as one JSON object: its repository, as
// GitHub spells it and as the record keeps it, its default branch, and the tasks of its plan at
// its generation, each as its id, its branch, its needs, whether its block says it merges, whether
// it does work of the type implementation (a step of that type, or no stored step, as stepsImplement
// reads it), its state and its place, in task id order: the facts StoredPlan.PullRequestTask and
// StoredPlan.MergingTasks read from. An issue with no plan rows there reads tasks null, which
// json_agg gives for no row. A retired number or a ref being prepared for new work cannot belong
// to a current task.
const pullRequestPlan = `(select json_build_object('githubRepo', i.github_repo, 'repo', i.repo, 'defaultBranch', i.default_branch, 'tasks',
	(select json_agg(json_build_object('task', t.task, 'branch', t.branch, 'needs', t.needs, 'merges', t.merges,
	'implements', exists (select 1 from plan_steps s where s.issue = t.issue and s.generation = t.generation and s.task = t.task
		and s.type = 'implementation')
		or not exists (select 1 from plan_steps s where s.issue = t.issue and s.generation = t.generation and s.task = t.task),
	'state', t.state, 'place', json_build_object('kind', t.running_kind, 'position', t.position)) order by t.task)
	from plan_tasks t where t.issue = i.key and t.generation = i.generation),
	'unowned', ` + pullRequestRetired + ` or ` + pullRequestRefPreparing + `)
	from issues i where i.key = pull_requests.issue)`

const pullRequestRetired = `exists (select from cleared_pull_requests p where lower(p.repo) = lower(pull_requests.repo)
	and p.number = pull_requests.number and p.retired_task)`

const taskRefPreparing = `t.branch_allocation <> 0
	and not exists (select from task_ref_starts s where s.allocation = t.branch_allocation and s.branch = t.branch and s.written)`

const pullRequestRefPreparing = `exists (select from plan_tasks t where t.issue = i.key and t.generation = i.generation
	and t.branch = pull_requests.branch and ` + taskRefPreparing + `)`

// pullRequestLinked is whether a pull_requests row's issue links it, a link the daemon took
// (PullRequest.Linked): one lookup of pull_request_links_lower_repo_number.
const pullRequestLinked = `exists (select 1 from pull_request_links l where lower(l.repo) = lower(pull_requests.repo)
	and l.number = pull_requests.number and l.issue = pull_requests.issue and l.refused = '')`

// pullRequestRow is one row of pullRequestColumns as scanPullRequest reads it: the record, and
// beside it what the reads of an issue's pull requests choose by, which the record does not carry:
// whether a task of its issue's plan holds its branch in its issue's repository (held,
// StoredPlan.HoldsBranch), whether it is of its issue's repository (ownRepo), whether its issue
// has no plan rows at its generation (noPlan), its task's base (taskBase, the issue's default
// branch on main), the tasks that merge by themselves (merging), and whether the pull request
// cannot belong to a current task (unowned).
type pullRequestRow struct {
	PullRequest
	held, ownRepo, noPlan, unowned bool
	taskBase                       string
	merging                        []string
}

// classify sets what row's reads choose by from issue and plan, its issue's plan at a generation
// (nil for a generation with no plan rows), and merging, that plan's tasks that merge by themselves
// (StoredPlan.MergingTasks): its task (PullRequest.Task, StoredPlan.PullRequestTask), held, ownRepo,
// noPlan, taskBase and merging. scanPullRequest classifies each row by its issue's plan at the
// issue's generation. A clear classifies them again by the plan of the generation it leaves
// (clearedMerge). A generation with no plan rows gives every row the task "" and the rule of
// the issue's own branch (StoredPlan.HoldsBranch of a nil plan), and its one task, named "", merges.
// A row #11579 marks unowned (a retired number, or a branch still being prepared) is held by no
// task, with or without plan rows.
func (row *pullRequestRow) classify(issue Issue, plan *StoredPlan, merging []string) {
	row.Task, row.held, row.merging = "", false, merging
	switch {
	case row.unowned:
	case plan != nil:
		row.Task, row.held = plan.PullRequestTask(issue, row.Repo, row.Branch)
	default:
		row.held = plan.HoldsBranch(issue, row.Repo, row.Branch)
	}
	row.ownRepo = inIssueRepository(issue, row.Repo)
	row.noPlan = plan == nil
	row.taskBase = issue.DefaultBranch
}

// mergeTaskOf is the task of rows' issue (one issue's rows, issueRows) whose merge a reader of task
// reads, and whether there is one: task itself, where it is a task of the issue's plan that merges
// by itself (StoredPlan.MergesTask); and for task "", the issue's one task that merges, the task of a
// run with no plan rows or the one task of its plan that merges by itself, none where several do,
// so no read picks one of several tasks that merge for a reader that names none.
func mergeTaskOf(rows []pullRequestRow, task string) (string, bool) {
	switch {
	case len(rows) == 0:
		return "", false
	case rows[0].noPlan:
		return "", task == ""
	case task == "" && len(rows[0].merging) == 1:
		return rows[0].merging[0], true
	}
	return task, task != "" && slices.Contains(rows[0].merging, task)
}

// ofTask says whether the reads of an issue's task pull requests answer row (TaskPullRequests): a
// task's pull request, its own or another of it, and a pull request of the issue's repository that
// no task holds and the issue does not link, such as one of an earlier run. A pull request of
// another repository is no task's, and neither is a linked pull request that no task holds, which
// is worked as the issue's link.
func (row pullRequestRow) ofTask() bool {
	return row.held || row.ownRepo && !row.Linked
}

// ofSet says whether row is in its issue's set of pull requests (PullRequestSetsOf): a task's pull
// request, its own or another of it, or one the issue links (dispatch://INFRA-5910 D2).
func (row pullRequestRow) ofSet() bool {
	return row.held || row.Linked
}

// ownPullRequest is the place among rows of task's own pull request, -1 for none: of the rows on
// the branch task holds in the issue's repository (held, Task), linked or not, the one pickOwnRow
// chooses. A pull request that merged as its task's own (PullRequest.MergedAsOwn) keeps its place
// there against every other row, onto any base; a merge that carries no flag keeps the place the
// ranking gives it against each pull request that opens or reopens from its branch onto its base
// after that merge (followsMerge); against any other row the ranking decides, as it does where
// none merged. An issue with no plan rows holds its own branch there
// (StoredPlan.HoldsBranch), so the pull request of its run is the one on that branch, linked or
// not, beside any other row of its repository (dispatch://INFRA-5910 D2, which holds in every run);
// only where no row stands on that branch is it chosen among its unlinked rows of its repository on
// any branch (noPlan).
func ownPullRequest(rows []pullRequestRow, task string) int {
	if at := pickOwnRow(rows, func(row pullRequestRow) bool { return row.Task == task && row.held }); at >= 0 {
		return at
	}
	return pickOwnRow(rows, func(row pullRequestRow) bool {
		return row.Task == task && row.noPlan && row.ownRepo && !row.Linked && !row.unowned
	})
}

// pickOwnRow picks one row from the rows that match by the ranking of a task's own pull request
// (ownPullRequest). A row that merged as its task's own (PullRequest.MergedAsOwn) takes the place:
// no pull request of its branch that opens or reopens after that merge takes it, onto any base
// (dispatch://INFRA-5910/comment/3d9ee635-9b7a-4303-a5c6-67f9107b0cc9), and of several such rows
// the ranking picks among them alone. Where no row that matches merged as its task's own, the
// ranking picks among all of them (rankOwnRows).
func pickOwnRow(rows []pullRequestRow, match func(pullRequestRow) bool) int {
	if at := rankOwnRows(rows, func(row pullRequestRow) bool { return row.MergedAsOwn && match(row) }); at >= 0 {
		return at
	}
	return rankOwnRows(rows, match)
}

// rankOwnRows picks one row from the rows that match by the ranking of a task's own pull request.
// It passes over a row that follows the issue's merge (followsMerge), which takes that merge's
// place in nothing. Of the others: among rows not closed unmerged, the lowest number whose base is
// the task's base (taskBase, the issue's default branch), else the lowest number on any base; where
// every row closed unmerged, the highest number.
func rankOwnRows(rows []pullRequestRow, match func(pullRequestRow) bool) int {
	own, open, onBase := -1, -1, -1
	for at, row := range rows {
		if !match(row) || followsMerge(rows, match, &rows[at]) {
			continue
		}
		if row.State == PullRequestClosed {
			if own < 0 || row.Number > rows[own].Number {
				own = at
			}
			continue
		}
		if open < 0 || row.Number < rows[open].Number {
			open = at
		}
		if row.taskBase != "" && row.Base == row.taskBase && (onBase < 0 || row.Number < rows[onBase].Number) {
			onBase = at
		}
	}
	switch {
	case onBase >= 0:
		return onBase
	case open >= 0:
		return open
	}
	return own
}

// followsMerge says whether row, an open pull request, opened or reopened after the issue's merge
// among the rows that match: a row of its repository, its branch and its base that merged, and not
// into another issue's branch (IssueMerged). GitHub holds one open pull request of a branch onto a
// base at a time and reopens no merged one, so row stood closed, or was not yet opened, while that
// one stood open, and stands open only since its merge. It is what keeps a merge that carries no
// PullRequest.MergedAsOwn flag in its place; a merge that flag records takes its place before any
// ranking (pickOwnRow). Nothing else the record holds says which of two rows of different bases
// opened first, so a merged row passes over no open row of another base here: the merge of a
// second pull request of the branch, onto a base of its own, while the task's own
// stands open is no merge of the task (workflow's mergedNotOwn). A row whose base the record does
// not hold follows none, since nothing says the two share a base. A merge into another issue's
// branch (PullRequest.MergedIntoIssueBase) is no merge of the issue, whose work a later pull
// request may still carry, so no row follows it.
func followsMerge(rows []pullRequestRow, match func(pullRequestRow) bool, row *pullRequestRow) bool {
	if row.State != PullRequestOpen || row.Base == "" {
		return false
	}
	for at := range rows {
		merged := &rows[at]
		if IssueMerged(&merged.PullRequest) && merged.Branch == row.Branch && merged.Base == row.Base &&
			strings.EqualFold(merged.Repo, row.Repo) && match(*merged) {
			return true
		}
	}
	return false
}

// issueRows is every row of issues, by issue key, each in branch and number order, read by one
// statement whatever the number of issues and marked with readBy (PullRequest.readBy): the read
// every read of the pull requests of an issue makes, which then keeps the rows its rule answers.
func issueRows(ctx context.Context, tx pgx.Tx, issues []string, describe, readBy string) (map[string][]pullRequestRow, error) {
	rows, err := tx.Query(ctx, "select "+pullRequestColumns+" from pull_requests where issue = any($1) order by issue, branch, number", issues)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", describe, err)
	}
	scanned, err := collectPullRequestRows(rows, describe, readBy)
	if err != nil {
		return nil, err
	}
	byIssue := make(map[string][]pullRequestRow, len(issues))
	for _, row := range scanned {
		byIssue[row.Issue] = append(byIssue[row.Issue], row)
	}
	return byIssue, nil
}

// taskPullRequestsOf is the rows of one issue that TaskPullRequests answers (ofTask), in task order,
// each task's own pull request first among its rows (ownPullRequest), the others in branch and
// number order, as the issue's rows came.
func taskPullRequestsOf(rows []pullRequestRow) []pullRequestRow {
	kept := slices.DeleteFunc(slices.Clone(rows), func(row pullRequestRow) bool { return !row.ofTask() })
	slices.SortStableFunc(kept, func(a, b pullRequestRow) int { return strings.Compare(a.Task, b.Task) })
	for start := 0; start < len(kept); {
		end := start + 1
		for end < len(kept) && kept[end].Task == kept[start].Task {
			end++
		}
		if own := ownPullRequest(kept[start:end], kept[start].Task); own > 0 {
			first := kept[start+own]
			copy(kept[start+1:start+own+1], kept[start:start+own])
			kept[start] = first
		}
		start = end
	}
	return kept
}

// rowRecords is the record of each of rows, in order.
func rowRecords(rows []pullRequestRow) []PullRequest {
	prs := make([]PullRequest, len(rows))
	for at, row := range rows {
		prs[at] = row.PullRequest
	}
	return prs
}

// taskPullRequestRows is issue's rows that TaskPullRequests answers, in its order, marked readBy.
func taskPullRequestRows(ctx context.Context, tx pgx.Tx, issue, describe, readBy string) ([]pullRequestRow, error) {
	byIssue, err := issueRows(ctx, tx, []string{issue}, describe, readBy)
	if err != nil {
		return nil, err
	}
	return taskPullRequestsOf(byIssue[issue]), nil
}

// ownOfTask is task's own pull request among issue's rows (ownPullRequest), read as readBy, nil
// for none, with what it remembers of its settled heads where readBy is "", the mark of a whole
// read.
func ownOfTask(ctx context.Context, tx pgx.Tx, issue, task, readBy string) (*PullRequest, error) {
	describe := fmt.Sprintf("read the pull request of task %q of %s", task, issue)
	rows, err := taskPullRequestRows(ctx, tx, issue, describe, readBy)
	if err != nil {
		return nil, err
	}
	at := ownPullRequest(rows, task)
	if at < 0 {
		return nil, nil
	}
	pr := rows[at].PullRequest
	if readBy == "" {
		if err := loadSettledHeads(ctx, tx, &pr); err != nil {
			return nil, fmt.Errorf("%s: %w", describe, err)
		}
	}
	return &pr, nil
}

// Linked rows can share a branch name with an own pull request, so repository ownership
// must constrain the ranking.
func ownOnBranch(ctx context.Context, tx pgx.Tx, issue, branch, describe, readBy string) (*PullRequest, error) {
	rows, err := tx.Query(ctx, "select "+pullRequestColumns+" from pull_requests where issue = $1 and branch = $2 order by number", issue, branch)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", describe, err)
	}
	scanned, err := collectPullRequestRows(rows, describe, readBy)
	if err != nil {
		return nil, err
	}
	at := pickOwnRow(scanned, func(row pullRequestRow) bool { return row.ownRepo && !row.unowned })
	if at < 0 {
		return nil, nil
	}
	pr := scanned[at].PullRequest
	if readBy == "" {
		if err := loadSettledHeads(ctx, tx, &pr); err != nil {
			return nil, fmt.Errorf("%s: %w", describe, err)
		}
	}
	return &pr, nil
}

// PullRequestOnBranch reads the own pull request of issue on branch whole, nil for none.
func (s *Postgres) PullRequestOnBranch(ctx context.Context, tx pgx.Tx, issue, branch string) (*PullRequest, error) {
	return ownOnBranch(ctx, tx, issue, branch, fmt.Sprintf("read the pull request of %s on %s", issue, branch), "")
}

// pullRequestOfTask is task's own pull request (ownOfTask), whole where readBy is "" and its row
// alone otherwise. A task of another generation than the issue's current one holds no pull
// request of the issue: a row's task is the task of the issue's plan at the issue's generation
// whose branch it is on (pullRequestPlan).
func pullRequestOfTask(ctx context.Context, tx pgx.Tx, task TaskID, readBy string) (*PullRequest, error) {
	var current int64
	err := tx.QueryRow(ctx, `select generation from issues where key = $1`, task.issue).Scan(&current)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("read the pull request of task %q of %s at generation %d: %w", task.id, task.issue, task.generation, err)
	case uint64(current) != task.generation:
		return nil, nil
	}
	return ownOfTask(ctx, tx, task.issue, task.id, readBy)
}

// pullRequestOfRunSQL is the row of the pull request the run of the key (runKey) names by the
// repository and the number it stores (step_starts.pr_repo, pr_number), the repository compared
// without case, of the run's own issue: no row where the store holds no such run, the run names
// none, or the record no longer holds that pull request.
const pullRequestOfRunSQL = "select " + pullRequestColumns + ` from pull_requests where issue = $1
	and (lower(repo), number) = (select lower(pr_repo), pr_number from step_starts where ` + runKey + `)`

// pullRequestOfRun is the pull request the run ref names (Run.PullRequest): the own pull request of
// its branch at its start and, while it is open, the one each write of a pull request of that
// branch leaves there (insertRun, nameRunsPullRequest), under the name a rename or a move gave it
// since (RenameIssueRepository, MovePullRequest). It reads nothing of the branch: an ended run never
// takes a later pull request of its branch, and a late read of a run reads the pull request that
// run worked on. Whole where readBy is "", its row alone otherwise; nil where the run names none
// or the store holds no such run.
func pullRequestOfRun(ctx context.Context, tx pgx.Tx, ref StepRef, describe, readBy string) (*PullRequest, error) {
	pr, err := queryPullRequestRow(ctx, tx, readBy, pullRequestOfRunSQL, ref.keyArgs()...)
	if err == nil && pr != nil && readBy == "" {
		err = loadSettledHeads(ctx, tx, pr)
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", describe, err)
	}
	return pr, nil
}

// PullRequestOfTask reads the stored task's own pull request whole, including its settled heads.
func (s *Postgres) PullRequestOfTask(ctx context.Context, tx pgx.Tx, task TaskID) (*PullRequest, error) {
	if task.zero() {
		return nil, fmt.Errorf("read the pull request of task %q of %s: %w", task.id, task.issue, errNoTask)
	}
	return pullRequestOfTask(ctx, tx, task, "")
}

// PullRequestOfRun reads the pull request the run names (Run.PullRequest) whole.
func (s *Postgres) PullRequestOfRun(ctx context.Context, tx pgx.Tx, ref StepRef) (*PullRequest, error) {
	if ref.zero() {
		return nil, fmt.Errorf("read the pull request of %s: %w", ref.describe(), errNoRun)
	}
	return pullRequestOfRun(ctx, tx, ref, fmt.Sprintf("read the pull request of %s", ref.describe()), "")
}

func (s *Postgres) MergePullRequest(ctx context.Context, tx pgx.Tx, issue, task string) (*PullRequest, error) {
	return mergePullRequest(ctx, tx, issue, task, "")
}

// mergePullRequest reads the own pull request of the task of issue whose merge a reader of task
// reads (mergeTaskOf), marked readBy ("" loads settled heads).
func mergePullRequest(ctx context.Context, tx pgx.Tx, issue, task, readBy string) (*PullRequest, error) {
	describe := fmt.Sprintf("read the merge pull request of %s", issue)
	if task != "" {
		describe += " by task " + task
	}
	byIssue, err := issueRows(ctx, tx, []string{issue}, describe, readBy)
	if err != nil {
		return nil, err
	}
	rows := byIssue[issue]
	task, ok := mergeTaskOf(rows, task)
	if !ok {
		return nil, nil
	}
	at := ownPullRequest(rows, task)
	if at < 0 {
		return nil, nil
	}
	pr := rows[at].PullRequest
	if readBy == "" {
		if err := loadSettledHeads(ctx, tx, &pr); err != nil {
			return nil, fmt.Errorf("%s: %w", describe, err)
		}
	}
	return &pr, nil
}

// TaskPullRequests loads what each row remembers of its settled heads in one query for all of them
// (loadEachSettledHeads), not one for each row.
func (s *Postgres) TaskPullRequests(ctx context.Context, tx pgx.Tx, issue string) ([]PullRequest, error) {
	describe := fmt.Sprintf("read the pull requests of %s", issue)
	rows, err := taskPullRequestRows(ctx, tx, issue, describe, "")
	if err != nil {
		return nil, err
	}
	prs := rowRecords(rows)
	if err := loadEachSettledHeads(ctx, tx, issue, prs); err != nil {
		return nil, fmt.Errorf("%s: %w", describe, err)
	}
	return prs, nil
}

// The reads by repository compare its name without case, as every other comparison of two
// repository names in the daemon does (PutStanding's strings.EqualFold above, ghrepo.Renames.Same),
// and each is bounded by an index on the expression it writes: pull_requests_lower_repo_number for
// a number (unique since migration 20261204192929) and pull_requests_lower_repo_branch for a branch.
const (
	pullRequestsOnBranch = "select " + pullRequestColumns + ` from pull_requests where lower(repo) = lower($1) and branch = $2
		and state = 'open' order by number`
	pullRequestsOnBranchInEveryState = "select " + pullRequestColumns + ` from pull_requests where lower(repo) = lower($1) and branch = $2
		order by state = 'open' desc, merged_at desc nulls last, number`
	pullRequestByNumber = "select " + pullRequestColumns + " from pull_requests where lower(repo) = lower($1) and number = $2"
)

// PullRequestByNumber reads the pull request a GitHub event names. The engine reached it by
// listing every issue and reading each one's pull request — a read per issue for every check,
// review and push event — and the row is one query away.
func (s *Postgres) PullRequestByNumber(ctx context.Context, tx pgx.Tx, repo string, number int) (*PullRequest, error) {
	pr, err := queryPullRequestRow(ctx, tx, "", pullRequestByNumber, repo, number)
	if err == nil && pr != nil {
		err = loadSettledHeads(ctx, tx, pr)
	}
	if err != nil {
		return nil, fmt.Errorf("read pull request %s#%d: %w", repo, number, err)
	}
	return pr, nil
}

func (s *Postgres) OpenPullRequestsOnBranch(ctx context.Context, tx pgx.Tx, repo, branch string) ([]PullRequest, error) {
	describe := fmt.Sprintf("read the open pull requests of %s on %s", repo, branch)
	prs, err := s.openPullRequestsOnBranch(ctx, tx, repo, branch, describe, "")
	if err != nil {
		return nil, err
	}
	for at := range prs {
		if err := loadSettledHeads(ctx, tx, &prs[at]); err != nil {
			return nil, fmt.Errorf("%s: %w", describe, err)
		}
	}
	return prs, nil
}

func (s *Postgres) PullRequestRowOfTask(ctx context.Context, tx pgx.Tx, task TaskID) (*PullRequest, error) {
	if task.zero() {
		return nil, fmt.Errorf("read the pull request row of task %q of %s: %w", task.id, task.issue, errNoTask)
	}
	return pullRequestOfTask(ctx, tx, task, "PullRequestRowOfTask")
}

// PullRequestRowOfRun reads only the row of the pull request the run names (Run.PullRequest).
func (s *Postgres) PullRequestRowOfRun(ctx context.Context, tx pgx.Tx, ref StepRef) (*PullRequest, error) {
	if ref.zero() {
		return nil, fmt.Errorf("read the pull request row of %s: %w", ref.describe(), errNoRun)
	}
	return pullRequestOfRun(ctx, tx, ref, fmt.Sprintf("read the pull request row of %s", ref.describe()), "PullRequestRowOfRun")
}

// runPullRequestRowsSQL is pullRequestOfRunSQL for many runs at once: the row of each pull request
// by the issue of its run and the repository and number the run stores, the repository compared
// without case.
const runPullRequestRowsSQL = "select " + pullRequestColumns + ` from pull_requests
	where (issue, lower(repo), number) in (select named.issue, lower(named.repo), named.number
		from unnest($1::text[], $2::text[], $3::int[]) as named (issue, repo, number))`

// RunPullRequestRows reads what PullRequestRowOfRun reads for each of runs, by run, in one statement
// whatever the number of runs, for a reader inside a fact's shared transaction. A run that names no
// pull request, or one the record no longer holds, has no entry.
func RunPullRequestRows(ctx context.Context, tx pgx.Tx, runs []Run) (map[StepRef]*PullRequest, error) {
	type named struct {
		issue, repo string
		number      int
	}
	var issues, repos []string
	var numbers []int
	for _, run := range runs {
		if run.PullRequest != nil {
			issues, repos, numbers = append(issues, run.Ref.Issue()), append(repos, run.PullRequest.Repo), append(numbers, run.PullRequest.Number)
		}
	}
	if len(issues) == 0 {
		return nil, nil
	}
	const describe = "read the pull request rows the runs name"
	rows, err := tx.Query(ctx, runPullRequestRowsSQL, issues, repos, numbers)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", describe, err)
	}
	read, err := collectPullRequests(rows, describe, "RunPullRequestRows")
	if err != nil {
		return nil, err
	}
	byName := make(map[named]*PullRequest, len(read))
	for at := range read {
		byName[named{read[at].Issue, strings.ToLower(read[at].Repo), read[at].Number}] = &read[at]
	}
	rowsOfRuns := make(map[StepRef]*PullRequest, len(read))
	for _, run := range runs {
		if run.PullRequest == nil {
			continue
		}
		if pr := byName[named{run.Ref.Issue(), strings.ToLower(run.PullRequest.Repo), run.PullRequest.Number}]; pr != nil {
			rowsOfRuns[run.Ref] = pr
		}
	}
	return rowsOfRuns, nil
}

func (s *Postgres) MergePullRequestRow(ctx context.Context, tx pgx.Tx, issue, task string) (*PullRequest, error) {
	return mergePullRequest(ctx, tx, issue, task, "MergePullRequestRow")
}

// MergePullRequestRows reads the issue's rows once (issueRows) and answers, of each task of issue
// that has a merge, the row of its own pull request as the merge door reads it
// (MergeRunPullRequestRow): each task of its plan that merges by itself, in task id order, and the
// one task of a run with no plan rows. A task whose place has a run of the generation answers the
// pull request that run names, open or ended, and none where it names none or the record no longer
// holds it, so a merged pull request the branch ranks first and the run does not name is no merge
// of the run's; a task with no run there, and the task of a run with no plan rows, answer the row
// the branch ranks (ownPullRequest). The runs of every task are read in one statement
// (taskRunPullRequests). Each answered row names the task it was selected for (PullRequest.Task).
func (s *Postgres) MergePullRequestRows(ctx context.Context, tx pgx.Tx, issue string) ([]PullRequest, error) {
	describe := fmt.Sprintf("read the merge pull request rows of %s", issue)
	byIssue, err := issueRows(ctx, tx, []string{issue}, describe, "MergePullRequestRows")
	if err != nil {
		return nil, err
	}
	rows := byIssue[issue]
	if len(rows) == 0 {
		return nil, nil
	}
	merging := rows[0].merging
	var runs map[string]taskRun
	if rows[0].noPlan {
		merging = []string{""}
	} else if len(merging) > 0 {
		byTask, err := taskRunPullRequests(ctx, tx, []string{issue}, "", describe)
		if err != nil {
			return nil, err
		}
		runs = byTask[issue]
	}
	var merges []PullRequest
	for _, task := range merging {
		at := -1
		if run, ran := runs[task]; ran {
			at = rowNamed(rows, run.named)
		} else {
			at = ownPullRequest(rows, task)
		}
		if at >= 0 {
			pr := rows[at].PullRequest
			pr.Task = task
			merges = append(merges, pr)
		}
	}
	return merges, nil
}

// RankedMergePullRequestRows reads the issue's rows once (issueRows) and answers, of each task of
// issue that has a merge, the row of its own pull request as MergePullRequestRow ranks it
// (ownPullRequest): each task of its plan that merges by itself, in task id order, and the one task
// of a run with no plan rows. Unlike MergePullRequestRows it reads no run, so the rows are the
// ranked ones, whatever a run names. Each answered row names the task it was selected for
// (PullRequest.Task).
func (s *Postgres) RankedMergePullRequestRows(ctx context.Context, tx pgx.Tx, issue string) ([]PullRequest, error) {
	byIssue, err := issueRows(ctx, tx, []string{issue}, fmt.Sprintf("read the ranked merge pull request rows of %s", issue),
		"RankedMergePullRequestRows")
	if err != nil {
		return nil, err
	}
	rows := byIssue[issue]
	if len(rows) == 0 {
		return nil, nil
	}
	merging := rows[0].merging
	if rows[0].noPlan {
		merging = []string{""}
	}
	var merges []PullRequest
	for _, task := range merging {
		if at := ownPullRequest(rows, task); at >= 0 {
			pr := rows[at].PullRequest
			pr.Task = task
			merges = append(merges, pr)
		}
	}
	return merges, nil
}

func (s *Postgres) TaskPullRequestRows(ctx context.Context, tx pgx.Tx, issue string) ([]PullRequest, error) {
	rows, err := taskPullRequestRows(ctx, tx, issue, fmt.Sprintf("read the pull request rows of %s", issue), "TaskPullRequestRows")
	if err != nil {
		return nil, err
	}
	return rowRecords(rows), nil
}

// TaskPullRequestRowsOf reads what TaskPullRequestRows reads for each of issues, by issue key, in
// one read whatever the number of issues.
func (s *Postgres) TaskPullRequestRowsOf(ctx context.Context, tx pgx.Tx, issues []string) (map[string][]PullRequest, error) {
	if len(issues) == 0 {
		return nil, nil
	}
	byIssue, err := issueRows(ctx, tx, issues, issuesRead("read the pull request rows of", "read the pull request rows of", issues),
		"TaskPullRequestRowsOf")
	if err != nil {
		return nil, err
	}
	of := make(map[string][]PullRequest, len(byIssue))
	for issue, rows := range byIssue {
		if kept := taskPullRequestsOf(rows); len(kept) > 0 {
			of[issue] = rowRecords(kept)
		}
	}
	return of, nil
}

// LeftPullRequests keeps, of issue's rows (issueRows), each open one that is neither a task's
// (ofTask) nor in the issue's set (ofSet): a row of another repository than the issue's own that
// the issue does not link, as a correction of the issue's repository leaves one.
func (s *Postgres) LeftPullRequests(ctx context.Context, tx pgx.Tx, issue string) ([]PullRequest, error) {
	byIssue, err := issueRows(ctx, tx, []string{issue}, fmt.Sprintf("read the pull requests %s left on another repository", issue), "LeftPullRequests")
	if err != nil {
		return nil, err
	}
	var left []PullRequest
	for _, row := range byIssue[issue] {
		if row.State == PullRequestOpen && !row.ofTask() && !row.ofSet() {
			left = append(left, row.PullRequest)
		}
	}
	slices.SortFunc(left, func(a, b PullRequest) int {
		return cmp.Or(strings.Compare(strings.ToLower(a.Repo), strings.ToLower(b.Repo)), cmp.Compare(a.Number, b.Number))
	})
	return left, nil
}

func (s *Postgres) PullRequestRowOnBranch(ctx context.Context, tx pgx.Tx, issue, branch string) (*PullRequest, error) {
	return ownOnBranch(ctx, tx, issue, branch, fmt.Sprintf("read the row of the pull request of %s on %s", issue, branch), "PullRequestRowOnBranch")
}

func (s *Postgres) PullRequestRowByNumber(ctx context.Context, tx pgx.Tx, repo string, number int) (*PullRequest, error) {
	pr, err := queryPullRequestRow(ctx, tx, "PullRequestRowByNumber", pullRequestByNumber, repo, number)
	if err != nil {
		return nil, fmt.Errorf("read the row of pull request %s#%d: %w", repo, number, err)
	}
	return pr, nil
}

// PullRequestRepositoriesOfNumber reads the repositories of issue's recorded pull requests with
// number, in any state and whether or not they remain in its set. workflow.endsSlotBinding uses
// these rows to distinguish a new pull request from the approval's number-only slot binding.
func (s *Postgres) PullRequestRepositoriesOfNumber(ctx context.Context, tx pgx.Tx, issue string, number int) ([]string, error) {
	rows, err := tx.Query(ctx, "select repo from pull_requests where issue = $1 and number = $2", issue, number)
	if err != nil {
		return nil, fmt.Errorf("read the repositories of %s's pull requests numbered %d: %w", issue, number, err)
	}
	defer rows.Close()
	var repositories []string
	for rows.Next() {
		var repo string
		if err := rows.Scan(&repo); err != nil {
			return nil, fmt.Errorf("scan the repositories of %s's pull requests numbered %d: %w", issue, number, err)
		}
		repositories = append(repositories, repo)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the repositories of %s's pull requests numbered %d: %w", issue, number, err)
	}
	return repositories, nil
}

func (s *Postgres) OpenPullRequestRowsOnBranch(ctx context.Context, tx pgx.Tx, repo, branch string) ([]PullRequest, error) {
	return s.openPullRequestsOnBranch(ctx, tx, repo, branch, fmt.Sprintf("read the open pull request rows of %s on %s", repo, branch),
		"OpenPullRequestRowsOnBranch")
}

func (s *Postgres) PullRequestRowsOnBranch(ctx context.Context, tx pgx.Tx, repo, branch string) ([]PullRequest, error) {
	describe := fmt.Sprintf("read the pull request rows of %s on %s", repo, branch)
	rows, err := tx.Query(ctx, pullRequestsOnBranchInEveryState, repo, branch)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", describe, err)
	}
	return collectPullRequests(rows, describe, "PullRequestRowsOnBranch")
}

// openPullRequestsOnBranch is the rows of the query of OpenPullRequestsOnBranch, marked readBy.
func (s *Postgres) openPullRequestsOnBranch(ctx context.Context, tx pgx.Tx, repo, branch, describe, readBy string) ([]PullRequest, error) {
	rows, err := tx.Query(ctx, pullRequestsOnBranch, repo, branch)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", describe, err)
	}
	return collectPullRequests(rows, describe, readBy)
}

// queryPullRequestRow is the row query selects alone, with none of what it remembers of its
// settled heads, nil for no row, marked with readBy, the read that made it (PullRequest.readBy):
// "" for whole reads, which load that memory next.
func queryPullRequestRow(ctx context.Context, tx pgx.Tx, readBy, query string, args ...any) (*PullRequest, error) {
	row, err := scanPullRequest(tx.QueryRow(ctx, query, args...))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	row.readBy = readBy
	return &row.PullRequest, nil
}

// PullRequestClear is what a clear of a pull request left (cleared_pull_requests): the latest head
// clock it kept, and whether a plan version retired the number from its task.
type PullRequestClear struct {
	Clock       time.Time
	RetiredTask bool
}

// PullRequestOpening reads retirement by pull request identity even when it was cleared by a
// different issue. That read needs the project barrier, not just the opening issue's tree.
func (s *Postgres) PullRequestOpening(ctx context.Context, tx pgx.Tx, repo, otherRepo string, number int, issue, branch string) (PullRequestClear, bool, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return PullRequestClear{}, false, err
	}
	var clock *time.Time
	var retired, preparing bool
	err := tx.QueryRow(ctx, `select coalesce(max(head_updated_at) filter (where lower(repo) = lower($1)), max(head_updated_at)),
		coalesce(bool_or(retired_task), false),
		exists (select from issues i join plan_tasks t on t.issue = i.key and t.generation = i.generation
			where i.key = $4 and t.branch = $5 and `+taskRefPreparing+`)
		from cleared_pull_requests where lower(repo) in (lower($1), lower($2)) and number = $3`,
		repo, otherRepo, number, issue, branch).Scan(&clock, &retired, &preparing)
	if err != nil {
		return PullRequestClear{}, false, fmt.Errorf("read the clear and ref preparation of pull request %s#%d: %w", repo, number, err)
	}
	return PullRequestClear{Clock: utcOrZero(clock), RetiredTask: retired}, preparing, nil
}

// PullRequestRecorded says whether a pull request of repo is recorded by number, as
// PullRequestByNumber looks it up.
func PullRequestRecorded(ctx context.Context, tx pgx.Tx, repo string, number int) (bool, error) {
	var recorded bool
	if err := tx.QueryRow(ctx, `select exists(select 1 from pull_requests where lower(repo) = lower($1) and number = $2)`, repo, number).Scan(&recorded); err != nil {
		return false, fmt.Errorf("read whether %s#%d is recorded: %w", repo, number, err)
	}
	return recorded, nil
}

// OpenPullRequests is every open pull request of the Dispatch project's issues, by issue key, with
// none of what each remembers of its settled heads (PullRequest.SettledHeads).
func (s *Postgres) OpenPullRequests(ctx context.Context, tx pgx.Tx, project string) ([]PullRequest, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	describe := fmt.Sprintf("list the open pull requests of %s", project)
	rows, err := tx.Query(ctx, "select "+pullRequestColumns+` from pull_requests where state = $1 and issue in (select key from issues where project = $2)
		order by issue, branch, number`, PullRequestOpen, project)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", describe, err)
	}
	return collectPullRequests(rows, describe, "OpenPullRequests")
}

// OpenPullRequestRepositories is Store.OpenPullRequestRepositories: each distinct repository an
// open pull request row of the Dispatch project's issues names, or a row whose close or merge was
// written while its issue worked on another repository (ended_while_left), as the row spells it,
// in order.
func (s *Postgres) OpenPullRequestRepositories(ctx context.Context, tx pgx.Tx, project string) ([]string, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `select distinct repo from pull_requests where (state = $1 or ended_while_left)
		and issue in (select key from issues where project = $2) order by repo`, PullRequestOpen, project)
	if err != nil {
		return nil, fmt.Errorf("list the repositories of the open pull requests of %s: %w", project, err)
	}
	repos, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("list the repositories of the open pull requests of %s: %w", project, err)
	}
	return repos, nil
}

// OpenPullRequestsOnBase is every open pull request of repo whose recorded base branch is base,
// repo compared without case, by issue key. It is one indexed lookup (pull_requests_open_on_base,
// a partial index of the open rows by the lowered repository and the base, migration
// 20261204192929). It reads none of what each pull request remembers of its settled heads
// (PullRequest.SettledHeads).
func (s *Postgres) OpenPullRequestsOnBase(ctx context.Context, tx pgx.Tx, repo, base string) ([]PullRequest, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	if base == "" {
		return nil, nil
	}
	describe := fmt.Sprintf("list the open pull requests of %s on %s", repo, base)
	rows, err := tx.Query(ctx, "select "+pullRequestColumns+` from pull_requests where lower(repo) = lower($1) and base = $2 and state = $3
		order by issue, branch, number`, repo, base, PullRequestOpen)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", describe, err)
	}
	return collectPullRequests(rows, describe, "OpenPullRequestsOnBase")
}

// stackedMergesOnBaseSQL is StackedMergesOnBase's query. It names the state as a literal, so the
// generic plan of the prepared statement can use the partial index pull_requests_stacked_on_base
// (migration 20261220204641), whose predicate a parameter could not imply.
const stackedMergesOnBaseSQL = "select " + pullRequestColumns + ` from pull_requests where lower(repo) = lower($1) and base = $2
	and state = 'merged' and merged_into_issue_base order by issue, branch, number`

// StackedMergesOnBase is every merged pull request of repo whose recorded base branch is base and
// whose merge went into another issue's branch (PullRequest.MergedIntoIssueBase), repo compared
// without case, by issue key. It is one indexed lookup (pull_requests_stacked_on_base). It reads
// none of what each pull request remembers of its settled heads (PullRequest.SettledHeads).
func (s *Postgres) StackedMergesOnBase(ctx context.Context, tx pgx.Tx, repo, base string) ([]PullRequest, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	if base == "" {
		return nil, nil
	}
	describe := fmt.Sprintf("list the merges into another issue's branch of %s on %s", repo, base)
	rows, err := tx.Query(ctx, stackedMergesOnBaseSQL, repo, base)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", describe, err)
	}
	return collectPullRequests(rows, describe, "StackedMergesOnBase")
}

func (s *Postgres) StackedCheckWaits(ctx context.Context, tx pgx.Tx, project, repo, branch string) ([]StackedCheckWait, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `select pr.issue, pr.branch, pr.stacked_check_after, pr.stacked_check_base from pull_requests pr
		join issues i on i.key = pr.issue
		where i.project = $1 and lower(pr.repo) = lower($2) and pr.stacked_check_base = $3 and pr.stacked_check_base <> ''
		order by pr.issue, pr.branch`, project, repo, branch)
	if err != nil {
		return nil, fmt.Errorf("read stacked check waits on %s %s: %w", repo, branch, err)
	}
	waits, err := pgx.CollectRows(rows, pgx.RowToStructByPos[StackedCheckWait])
	if err != nil {
		return nil, fmt.Errorf("read stacked check waits on %s %s: %w", repo, branch, err)
	}
	return waits, nil
}

func (s *Postgres) StackedCheckWaitsOf(ctx context.Context, tx pgx.Tx, issue, repo string) ([]StackedCheckWait, error) {
	rows, err := tx.Query(ctx, `select issue, branch, stacked_check_after, stacked_check_base from pull_requests
		where issue = $1 and lower(repo) = lower($2) and stacked_check_base <> '' order by branch`, issue, repo)
	if err != nil {
		return nil, fmt.Errorf("read the stacked check waits of %s in %s: %w", issue, repo, err)
	}
	waits, err := pgx.CollectRows(rows, pgx.RowToStructByPos[StackedCheckWait])
	if err != nil {
		return nil, fmt.Errorf("read the stacked check waits of %s in %s: %w", issue, repo, err)
	}
	return waits, nil
}

// collectPullRequests reads every row of a pull request listing, naming the listing in any failure
// as describe, and marks each record with readBy, the read that made it (PullRequest.readBy).
func collectPullRequests(rows pgx.Rows, describe, readBy string) ([]PullRequest, error) {
	scanned, err := collectPullRequestRows(rows, describe, readBy)
	if err != nil {
		return nil, err
	}
	return rowRecords(scanned), nil
}

// collectPullRequestRows is collectPullRequests with what each row's reads choose by beside its
// record (pullRequestRow).
func collectPullRequestRows(rows pgx.Rows, describe, readBy string) ([]pullRequestRow, error) {
	defer rows.Close()
	collected := []pullRequestRow{}
	for rows.Next() {
		row, err := scanPullRequest(rows)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", describe, err)
		}
		row.readBy = readBy
		collected = append(collected, *row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", describe, err)
	}
	return collected, nil
}

// PullRequestsOf is the pull request of each of issues' merge, by issue key, in one query whatever
// the number of issues (issueRows).
func (s *Postgres) PullRequestsOf(ctx context.Context, tx pgx.Tx, issues []string) (map[string]PullRequest, error) {
	if len(issues) == 0 {
		return nil, nil
	}
	describe := issuesRead("read the pull request of", "read the pull requests of", issues)
	byIssue, err := issueRows(ctx, tx, issues, describe, "PullRequestsOf")
	if err != nil {
		return nil, err
	}
	return mergesOf(byIssue), nil
}

// PullRequestSetsOf reads every row of issues in one statement (issueRows) and keeps, of each
// issue, each pull request of its set (setsOf).
func (s *Postgres) PullRequestSetsOf(ctx context.Context, tx pgx.Tx, issues []string) (map[string][]PullRequest, error) {
	if len(issues) == 0 {
		return nil, nil
	}
	byIssue, err := issueRows(ctx, tx, issues, issuesRead("read the set of pull requests of", "read the sets of pull requests of", issues),
		"PullRequestSetsOf")
	if err != nil {
		return nil, err
	}
	return setsOf(byIssue), nil
}

// issuesRead names a read of issues in its failure: one names its one issue after one, and more
// name their count and the first of them after many, not every key.
func issuesRead(one, many string, issues []string) string {
	if len(issues) > 1 {
		return fmt.Sprintf("%s %d issues from %s", many, len(issues), issues[0])
	}
	return one + " " + issues[0]
}

// mergesOf is the pull request of each issue's merge among byIssue's rows (PullRequestsOf), by
// issue key: the own pull request of its one task that merges (mergeTaskOf of no task); of a plan of
// several tasks that merge, the newest merge among their own pull requests (newestMerge), none while
// none of them has merged.
func mergesOf(byIssue map[string][]pullRequestRow) map[string]PullRequest {
	requests := make(map[string]PullRequest, len(byIssue))
	for issue, rows := range byIssue {
		if task, one := mergeTaskOf(rows, ""); one {
			if at := ownPullRequest(rows, task); at >= 0 {
				requests[issue] = rows[at].PullRequest
			}
			continue
		}
		if len(rows) == 0 {
			continue
		}
		if at := newestMerge(rows, rows[0].merging); at >= 0 {
			requests[issue] = rows[at].PullRequest
		}
	}
	return requests
}

// newestMerge is the place among rows, one issue's, of the newest merge of the issue (IssueMerged)
// among the own pull requests of merging, tasks of its plan (ownPullRequest), by the moment GitHub
// made it (CompareMergeTimes), then by the higher number; -1 where none of them merged.
func newestMerge(rows []pullRequestRow, merging []string) int {
	newest := -1
	for _, task := range merging {
		at := ownPullRequest(rows, task)
		if at < 0 || !IssueMerged(&rows[at].PullRequest) {
			continue
		}
		if newest < 0 || cmp.Or(CompareMergeTimes(&rows[at].PullRequest, &rows[newest].PullRequest),
			cmp.Compare(rows[at].Number, rows[newest].Number)) > 0 {
			newest = at
		}
	}
	return newest
}

// setsOf is each pull request of the set of each issue of byIssue (pullRequestRow.ofSet), by issue
// key, in the order of their repositories, lowered, and numbers; an issue none of whose rows is of
// its set has no entry.
func setsOf(byIssue map[string][]pullRequestRow) map[string][]PullRequest {
	sets := make(map[string][]PullRequest, len(byIssue))
	for issue, rows := range byIssue {
		var set []PullRequest
		for _, row := range rows {
			if row.ofSet() {
				set = append(set, row.PullRequest)
			}
		}
		if len(set) == 0 {
			continue
		}
		slices.SortFunc(set, func(a, b PullRequest) int {
			return cmp.Or(strings.Compare(strings.ToLower(a.Repo), strings.ToLower(b.Repo)), cmp.Compare(a.Number, b.Number))
		})
		sets[issue] = set
	}
	return sets
}

// ProjectedPullRequests is what the state's projection reads of one issue's pull requests: the
// pull request of its merge (Merge), the pull requests of its set (Set), each task's own pull
// request, by task (Tasks), and the tasks of the issue's plan that merge by themselves, in id order
// (Merging, StoredPlan.MergingTasks; nil for an issue with no plan rows).
type ProjectedPullRequests struct {
	Merge   *PullRequest
	Set     []PullRequest
	Tasks   map[string]*PullRequest
	Merging []string
}

// ProjectionPullRequests reads every row of issues in one statement (issueRows) and keeps, of each
// issue, the pull request of its merge (mergesOf, as PullRequestsOf answers it), the pull requests
// of its set (setsOf, as PullRequestSetsOf answers it), each task's own pull request, by task: the
// one the latest run of the task's place names (taskRunPullRequests, as PullRequestRowOfRun answers
// it), an ended run's too, and where that place has no run of the issue's generation, the one the
// ranking chooses (ownPullRequest, as PullRequestOfTask answers it), and the tasks of its plan that
// merge by themselves. An issue with none of the three pull request reads has no entry, and no
// issues reads nothing.
func (s *Postgres) ProjectionPullRequests(ctx context.Context, tx pgx.Tx, issues []string) (map[string]ProjectedPullRequests, error) {
	if len(issues) == 0 {
		return nil, nil
	}
	describe := issuesRead("read the pull requests for the projection of", "read the pull requests for the projection of", issues)
	byIssue, err := issueRows(ctx, tx, issues, describe, "ProjectionPullRequests")
	if err != nil {
		return nil, err
	}
	merges, sets := mergesOf(byIssue), setsOf(byIssue)
	runs, err := taskRunPullRequests(ctx, tx, issues, "", describe)
	if err != nil {
		return nil, err
	}
	requests := make(map[string]ProjectedPullRequests, len(byIssue))
	for issue, rows := range byIssue {
		projected := ProjectedPullRequests{Set: sets[issue]}
		if len(rows) > 0 {
			projected.Merging = rows[0].merging
		}
		if merge, merged := merges[issue]; merged {
			projected.Merge = &merge
		}
		read := make(map[string]bool)
		for _, row := range rows {
			if row.Task == "" || read[row.Task] {
				continue
			}
			read[row.Task] = true
			var at int
			if run, ran := runs[issue][row.Task]; ran {
				at = rowNamed(rows, run.named)
			} else {
				at = ownPullRequest(rows, row.Task)
			}
			if at < 0 {
				continue
			}
			if projected.Tasks == nil {
				projected.Tasks = make(map[string]*PullRequest)
			}
			own := rows[at].PullRequest
			projected.Tasks[row.Task] = &own
		}
		if projected.Merge != nil || projected.Set != nil || projected.Tasks != nil {
			requests[issue] = projected
		}
	}
	return requests, nil
}

// taskRun is what the latest ordinary run of a task's place names (Run.PullRequest), nil where it
// names none, and whether that run is still open (RunOpen), as taskRunPullRequests reads it.
type taskRun struct {
	named *RunPullRequest
	open  bool
}

// taskRunPullRequests is, by issue and task, what the latest ordinary run of the task's place names
// (Run.PullRequest, the run PullRequestRowOfLatestRun reads) and whether that run is open, of each
// task of the plan of each of issues at the issue's generation, only that task where only is not "",
// whose place has a run of that generation, in one statement whatever the number of issues or of
// tasks, as the read of the handed-off runs finds each task's run (handedOffSQL). An extra run of
// the place (Run.AuxiliaryRead) has its own entry and never stands for the place's run. A task that
// has not started stands at no place, and has no run there. A task whose place has no run has no
// entry, and an entry whose named is nil is a run that names none.
func taskRunPullRequests(ctx context.Context, tx pgx.Tx, issues []string, only, describe string) (map[string]map[string]taskRun, error) {
	rows, err := tx.Query(ctx, `select plan_tasks.issue, plan_tasks.task, run.pr_repo, run.pr_number, run.is_open
		from plan_tasks join issues on issues.key = plan_tasks.issue and issues.generation = plan_tasks.generation
		join lateral (select r.pr_repo, r.pr_number, r.run = 'open' as is_open from step_starts r
			where r.issue = plan_tasks.issue and r.generation = plan_tasks.generation and r.task = plan_tasks.task
				and r.kind = plan_tasks.running_kind and r.place = plan_tasks.position and r.auxiliary_read is null
			order by r.starts desc limit 1) run on true
		where plan_tasks.issue = any($1) and ($2::text = '' or plan_tasks.task = $2) and plan_tasks.running_kind <> ''`, issues, only)
	if err != nil {
		return nil, fmt.Errorf("%s: read the pull requests the runs of their tasks name: %w", describe, err)
	}
	defer rows.Close()
	runs := make(map[string]map[string]taskRun)
	for rows.Next() {
		var issue, task string
		var repo *string
		var number *int
		var open bool
		if err := rows.Scan(&issue, &task, &repo, &number, &open); err != nil {
			return nil, fmt.Errorf("%s: read the pull requests the runs of their tasks name: %w", describe, err)
		}
		if runs[issue] == nil {
			runs[issue] = make(map[string]taskRun)
		}
		run := taskRun{open: open}
		if repo != nil && number != nil {
			run.named = &RunPullRequest{Repo: *repo, Number: *number}
		}
		runs[issue][task] = run
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%s: read the pull requests the runs of their tasks name: %w", describe, err)
	}
	return runs, nil
}

// rowNamed is the place among rows of the pull request named, a run's (RunPullRequest.Names), -1
// where named is nil, a run that names none, or rows hold none of it.
func rowNamed(rows []pullRequestRow, named *RunPullRequest) int {
	if named == nil {
		return -1
	}
	for at := range rows {
		if named.Names(rows[at].Repo, rows[at].Number) {
			return at
		}
	}
	return -1
}

// RunPullRequestRow is what the latest ordinary run of a task's place names at its issue's
// generation (PlanPullRequests.Run): the pull request it names (Run.PullRequest), nil where it
// names none, and the row of that pull request among its issue's rows, nil where they hold none of
// it; and whether that run is still open (RunOpen), which a run whose step's report already came
// (a pass the merge's gate holds among them) is not.
type RunPullRequestRow struct {
	Named *RunPullRequest
	Row   *PullRequest
	Open  bool
}

// PlanPullRequests is what one read of an issue's pull requests answers of each task of its plan
// at its generation (ReadPlanPullRequests): the issue's rows, read once, of which it answers each
// task's own pull request as the read of one task's ranks it (Ranked), and what the latest
// ordinary run of the place each task stands at names there (Run). It holds rows alone, whose
// records PutPullRequest refuses.
type PlanPullRequests struct {
	// rows is every row of the issue, in branch and number order (issueRows); tasks is those the
	// reads of the tasks' pull requests answer, in their order (taskPullRequestsOf).
	rows, tasks []pullRequestRow
	// runs is what the run of each task's place names and whether it is open (taskRunPullRequests):
	// no entry for a place with no run of the generation, named nil for a run that names none.
	runs map[string]taskRun
}

// ReadPlanPullRequests reads issue's pull request rows once (issueRows) and, in one statement, the
// pull request the latest ordinary run of the place each task of its plan at its generation stands
// at names there, open or ended (taskRunPullRequests, the run ProjectionPullRequests and
// MergeRunPullRequestRow read for a task).
func ReadPlanPullRequests(ctx context.Context, tx pgx.Tx, issue string) (PlanPullRequests, error) {
	describe := fmt.Sprintf("read the pull requests of the tasks of %s and what their runs name", issue)
	byIssue, err := issueRows(ctx, tx, []string{issue}, describe, "ReadPlanPullRequests")
	if err != nil {
		return PlanPullRequests{}, err
	}
	runs, err := taskRunPullRequests(ctx, tx, []string{issue}, "", describe)
	if err != nil {
		return PlanPullRequests{}, err
	}
	rows := byIssue[issue]
	return PlanPullRequests{rows: rows, tasks: taskPullRequestsOf(rows), runs: runs[issue]}, nil
}

// Ranked is the own pull request of task, a task of the plan at the issue's generation, as
// PullRequestRowOfTask ranks it (ownPullRequest among the rows TaskPullRequests answers), nil for
// none.
func (p PlanPullRequests) Ranked(task string) *PullRequest {
	at := ownPullRequest(p.tasks, task)
	if at < 0 {
		return nil
	}
	pr := p.tasks[at].PullRequest
	return &pr
}

// Run is what the latest ordinary run of the place task stands at names at the issue's
// generation, with its row among the issue's rows (rowNamed) and whether it is open, and whether
// that place has such a run. A task whose place has no run of the generation, a task that has not
// started among them, has none, which is not a run that names none (Named nil).
func (p PlanPullRequests) Run(task string) (RunPullRequestRow, bool) {
	stored, ran := p.runs[task]
	if !ran {
		return RunPullRequestRow{}, false
	}
	run := RunPullRequestRow{Named: stored.named, Open: stored.open}
	if at := rowNamed(p.rows, stored.named); at >= 0 {
		row := p.rows[at].PullRequest
		run.Row = &row
	}
	return run, true
}

// MergeRunPullRequestRow reads the row alone of the own pull request of the task of issue whose
// merge a reader of task reads (mergeTaskOf): the one the latest run of that task's place names at
// the issue's generation, open or ended (taskRunPullRequests), none where that run names none or the
// record no longer holds it; where that place has no run of the generation, or the issue has no plan
// rows, the row MergePullRequestRow ranks for that task (ownPullRequest). It reads the issue's rows
// once (issueRows), and the run of that task's place only where the issue has plan rows.
func (s *Postgres) MergeRunPullRequestRow(ctx context.Context, tx pgx.Tx, issue, task string) (*PullRequest, error) {
	describe := fmt.Sprintf("read the merge pull request row of %s by the run of its task %q", issue, task)
	byIssue, err := issueRows(ctx, tx, []string{issue}, describe, "MergeRunPullRequestRow")
	if err != nil {
		return nil, err
	}
	rows := byIssue[issue]
	task, ok := mergeTaskOf(rows, task)
	if !ok {
		return nil, nil
	}
	at, ran := -1, false
	if !rows[0].noPlan {
		runs, err := taskRunPullRequests(ctx, tx, []string{issue}, task, describe)
		if err != nil {
			return nil, err
		}
		var run taskRun
		if run, ran = runs[issue][task]; ran {
			at = rowNamed(rows, run.named)
		}
	}
	if !ran {
		at = ownPullRequest(rows, task)
	}
	if at < 0 {
		return nil, nil
	}
	pr := rows[at].PullRequest
	return &pr, nil
}

// PullRequestOfLatestRun reads whole, with what it remembers of its settled heads, the pull request
// the latest run of task's place names at task's generation, open or ended, and whether that place
// has a run there (pullRequestOfLatestRun).
func (s *Postgres) PullRequestOfLatestRun(ctx context.Context, tx pgx.Tx, task TaskID, place TaskPlace) (*PullRequest, bool, error) {
	describe := fmt.Sprintf("read the pull request of the latest run of task %q of %s at %s %d", task.id, task.issue, place.Kind, place.Position)
	if task.zero() {
		return nil, false, fmt.Errorf("%s: %w", describe, errNoTask)
	}
	return pullRequestOfLatestRun(ctx, tx, task, place, describe, "")
}

// PullRequestRowOfLatestRun reads what PullRequestOfLatestRun reads, as its row alone.
func (s *Postgres) PullRequestRowOfLatestRun(ctx context.Context, tx pgx.Tx, task TaskID, place TaskPlace) (*PullRequest, bool, error) {
	describe := fmt.Sprintf("read the pull request row of the latest run of task %q of %s at %s %d", task.id, task.issue, place.Kind, place.Position)
	if task.zero() {
		return nil, false, fmt.Errorf("%s: %w", describe, errNoTask)
	}
	return pullRequestOfLatestRun(ctx, tx, task, place, describe, "PullRequestRowOfLatestRun")
}

// LatestRunPullRequest reads only the stored pull request identity of the latest run of task's
// place at task's generation (Run.PullRequest), open or ended, and whether that place has a run.
// It decodes no run record and reads no pull request row, for a caller that already holds the
// rows to select among (workflowRuntime's issueRecord).
func (s *Postgres) LatestRunPullRequest(ctx context.Context, tx pgx.Tx, task TaskID, place TaskPlace) (*RunPullRequest, bool, error) {
	describe := fmt.Sprintf("read the pull request identity of the latest run of task %q of %s at %s %d", task.id, task.issue, place.Kind, place.Position)
	if task.zero() {
		return nil, false, fmt.Errorf("%s: %w", describe, errNoTask)
	}
	return latestRunPullRequest(ctx, tx, task, place, describe)
}

// pullRequestOfLatestRun is the pull request the latest run of task's place names at task's
// generation, open or ended (Run.PullRequest, as pullRequestOfRunSQL reads it: of the run's own
// issue, the repository compared without case), and true where that place has a run there: nil
// and true where the run names none or the record no longer holds it, and nil and false where the
// place has no run of the generation, or place is no place, a task that has not started, which
// reads nothing. It reads the run's two columns alone, then the row they name. Whole where readBy
// is "", its row alone otherwise.
func pullRequestOfLatestRun(ctx context.Context, tx pgx.Tx, task TaskID, place TaskPlace, describe, readBy string) (*PullRequest, bool, error) {
	named, ran, err := latestRunPullRequest(ctx, tx, task, place, describe)
	if err != nil || named == nil {
		return nil, ran, err
	}
	pr, err := queryPullRequestRow(ctx, tx, readBy, "select "+pullRequestColumns+" from pull_requests where issue = $1 and lower(repo) = lower($2) and number = $3",
		task.issue, named.Repo, named.Number)
	if err == nil && pr != nil && readBy == "" {
		err = loadSettledHeads(ctx, tx, pr)
	}
	if err != nil {
		return nil, true, fmt.Errorf("%s: %w", describe, err)
	}
	return pr, true, nil
}

func latestRunPullRequest(ctx context.Context, tx pgx.Tx, task TaskID, place TaskPlace, describe string) (*RunPullRequest, bool, error) {
	if !place.Started() {
		return nil, false, nil
	}
	var repo *string
	var number *int
	err := tx.QueryRow(ctx, `select pr_repo, pr_number from step_starts
		where issue = $1 and generation = $2 and task = $3 and kind = $4 and place = $5 and auxiliary_read is null
		order by starts desc limit 1`,
		task.issue, int64(task.generation), task.id, place.Kind, place.Position).Scan(&repo, &number)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, false, nil
	case err != nil:
		return nil, false, fmt.Errorf("%s: %w", describe, err)
	case repo == nil || number == nil:
		return nil, true, nil
	}
	return &RunPullRequest{Repo: *repo, Number: *number}, true, nil
}

// scanPullRequest reads one row of pullRequestColumns, its task derived from the plan of its
// issue, its branch and its repository (StoredPlan.PullRequestTask), and beside the record whether a
// task of the plan holds its branch in its issue's repository, whether it is of that repository,
// its issue's default branch, and which tasks merge by themselves (pullRequestRow, classify).
// An issue with no plan rows at its generation reads tasks null (pullRequestPlan), which decodes
// to no plan at all: its rows read the task "" and the issue's own branch rule (HoldsBranch), but
// an unowned row (classify) is held by no task either way.
func scanPullRequest(row scanner) (*pullRequestRow, error) {
	var scanned pullRequestRow
	pr := &scanned.PullRequest
	var plan, failing, cancelled, checkRuns, statuses, pushes, moves, run, conflictRead, mergeForward, forwardRead, conflictNotice, reviewDecision []byte
	var mergedAt, draftAt, draftChangedAt *time.Time
	if err := row.Scan(&pr.Issue, &plan, &pr.Linked, &pr.Repo, &pr.Number, &pr.Branch, &pr.Base, &pr.BaseMoved, &pr.HeadSHA,
		&pr.HeadUpdatedAt, &pr.Draft, &draftAt, &draftChangedAt, &failing, &cancelled, &checkRuns, &pr.Generation, &pr.Snapshot, &statuses,
		&pushes, &moves, &run, &pr.ReviewSeen.ID, &pr.ReviewSeen.SubmittedAt, &pr.State,
		&pr.CheckedHead, &pr.Mergeability, &pr.MergeState, &pr.ReviewsRequested, &pr.HeadChecks, &pr.NullMergeableReads,
		&pr.NullMergeableSince, &pr.EvidenceReadAt,
		&pr.StateReadAt, &pr.ConflictingHead, &pr.MergeSHA,
		&conflictRead, &mergeForward, &forwardRead, &conflictNotice, &mergedAt, &pr.MergedIntoIssueBase, &pr.MergedAsOwn, &reviewDecision); err != nil {
		return nil, err
	}
	if mergedAt != nil {
		pr.MergedAt = *mergedAt
	}
	pr.DraftAt, pr.DraftChangedAt = utcOrZero(draftAt), utcOrZero(draftChangedAt)
	var of struct {
		GitHubRepo    string `json:"githubRepo"`
		Repo          string `json:"repo"`
		DefaultBranch string `json:"defaultBranch"`
		Unowned       bool   `json:"unowned"`
		Tasks         *[]struct {
			Task       string    `json:"task"`
			Branch     string    `json:"branch"`
			Needs      []string  `json:"needs"`
			Merges     bool      `json:"merges"`
			Implements bool      `json:"implements"`
			State      TaskState `json:"state"`
			Place      struct {
				Kind     string `json:"kind"`
				Position int    `json:"position"`
			} `json:"place"`
		} `json:"tasks"`
	}
	if err := json.Unmarshal(plan, &of); err != nil {
		return nil, fmt.Errorf("decode the plan of %s: %w", pr.Issue, err)
	}
	var stored *StoredPlan
	var merging []string
	if of.Tasks != nil {
		tasks := make([]PlanTask, len(*of.Tasks))
		implementing := make(map[string]bool, len(tasks))
		for i, task := range *of.Tasks {
			tasks[i] = PlanTask{Task: task.Task, Branch: task.Branch, Needs: task.Needs, Merges: task.Merges, State: task.State,
				Place: TaskPlace{Kind: task.Place.Kind, Position: task.Place.Position}}
			implementing[task.Task] = task.Implements
		}
		stored = &StoredPlan{Tasks: tasks}
		merging = mergingOf(tasks, func(id string) bool { return implementing[id] })
	}
	scanned.unowned = of.Unowned
	scanned.classify(Issue{Key: pr.Issue, Repo: of.Repo, GitHubRepo: of.GitHubRepo, DefaultBranch: of.DefaultBranch}, stored, merging)
	if err := json.Unmarshal(failing, &pr.Failing); err != nil {
		return nil, fmt.Errorf("decode failing checks: %w", err)
	}
	if err := json.Unmarshal(cancelled, &pr.Cancelled); err != nil {
		return nil, fmt.Errorf("decode cancelled checks: %w", err)
	}
	if err := json.Unmarshal(checkRuns, &pr.CheckRuns); err != nil {
		return nil, fmt.Errorf("decode check runs: %w", err)
	}
	if err := json.Unmarshal(statuses, &pr.Statuses); err != nil {
		return nil, fmt.Errorf("decode commit statuses: %w", err)
	}
	if err := json.Unmarshal(pushes, &pr.Pushes); err != nil {
		return nil, fmt.Errorf("decode pushes: %w", err)
	}
	if err := json.Unmarshal(moves, &pr.Moves); err != nil {
		return nil, fmt.Errorf("decode moves: %w", err)
	}
	if run != nil {
		if err := json.Unmarshal(run, &pr.Run); err != nil {
			return nil, fmt.Errorf("decode the head run: %w", err)
		}
	}
	if conflictRead != nil {
		if err := json.Unmarshal(conflictRead, &pr.ConflictRead); err != nil {
			return nil, fmt.Errorf("decode the first conflicting read: %w", err)
		}
	}
	if mergeForward != nil {
		if err := json.Unmarshal(mergeForward, &pr.MergeForward); err != nil {
			return nil, fmt.Errorf("decode the ask to merge forward: %w", err)
		}
	}
	if forwardRead != nil {
		if err := json.Unmarshal(forwardRead, &pr.ForwardRead); err != nil {
			return nil, fmt.Errorf("decode the forward-merge read: %w", err)
		}
	}
	if conflictNotice != nil {
		if err := json.Unmarshal(conflictNotice, &pr.ConflictNotice); err != nil {
			return nil, fmt.Errorf("decode the conflict notice: %w", err)
		}
	}
	if reviewDecision != nil {
		if err := json.Unmarshal(reviewDecision, &pr.ReviewDecision); err != nil {
			return nil, fmt.Errorf("decode the review decision: %w", err)
		}
	}
	return &scanned, nil
}
