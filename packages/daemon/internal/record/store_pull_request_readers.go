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

	"github.com/sjawhar/legion/daemon/internal/plan"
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
	conflicting_head, merge_sha, conflict_read, merge_forward, forward_read, conflict_notice, merged_at, merged_into_issue_base, merged_as_own, review_decision,
	approval`

// pullRequestPlan is the issue of a pull_requests row as one JSON object: its repository, as
// GitHub spells it and as the record keeps it, its default branch, and the tasks of its plan at
// its generation, each as its id, its branch, its needs, its state, its place and the pull request
// its merge is bound to (merge_pull, null for none), in task id order: the facts
// StoredPlan.TaskOfBranch, StoredPlan.MergingTask and the merge's binding (mergeStandsOn) read
// from. An issue with no plan rows there reads tasks null, which json_agg gives for no row, so a
// read tells no plan from a plan by its presence and never by its count of tasks (scanPullRequest).
const pullRequestPlan = `(select json_build_object('githubRepo', i.github_repo, 'repo', i.repo, 'defaultBranch', i.default_branch, 'tasks',
<<<<<<< HEAD
	(select json_agg(json_build_object('task', t.task, 'branch', t.branch, 'needs', t.needs, 'state', t.state,
	'place', json_build_object('kind', t.running_kind, 'position', t.position), 'mergePull', t.merge_pull) order by t.task)
||||||| merged common ancestors
	(select json_agg(json_build_object('task', t.task, 'branch', t.branch, 'needs', t.needs, 'state', t.state,
	'place', json_build_object('kind', t.running_kind, 'position', t.position)) order by t.task)
=======
	(select json_agg(json_build_object('task', t.task, 'branch', t.branch, 'needs', t.needs, 'state', t.state, 'work_repo', t.work_repo, 'work_number', t.work_number,
	'place', json_build_object('kind', t.running_kind, 'position', t.position)) order by t.task)
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
	from plan_tasks t where t.issue = i.key and t.generation = i.generation))
	from issues i where i.key = pull_requests.issue)`

// pullRequestLinked is whether a pull_requests row's issue links it, a link the daemon took
// (PullRequest.Linked): one lookup of pull_request_links_lower_repo_number.
const pullRequestLinked = `exists (select 1 from pull_request_links l where lower(l.repo) = lower(pull_requests.repo)
	and l.number = pull_requests.number and l.issue = pull_requests.issue and l.refused = '')`

// pullRequestRow is one row of pullRequestColumns as scanPullRequest reads it: the record, and
// beside it what the reads of an issue's pull requests choose by, which the record does not carry:
// whether a task of its issue's plan holds its branch in its issue's repository (held,
// StoredPlan.HoldsBranch), whether it is of its issue's repository (ownRepo), whether its issue
// has no plan rows at its generation (noPlan), its task's base (taskBase, the issue's default
// branch on main), the issue's merging task (mergeTask, hasMerge), and whether its task's merge is
// bound to it (boundMerge, mergeStandsOn).
type pullRequestRow struct {
	PullRequest
	held, ownRepo, noPlan bool
	taskBase              string
	mergeTask             string
	hasMerge              bool
	boundMerge            bool
}

// classify sets what row's reads choose by from issue and plan, its issue's plan at a generation
<<<<<<< HEAD
// (nil for a generation with no plan rows): its task (PullRequest.Task, StoredPlan.TaskOfBranch),
// Named (StoredPlan.NamesBranch), held, ownRepo, noPlan, taskBase, the merging task, and boundMerge:
// row is held and its task stands at its merge bound to it (PlanTask.MergeBound, MergePull).
// scanPullRequest classifies each row by its issue's plan at the issue's generation; a clear
// classifies them again by the plan of the generation it leaves (clearedMerge). A generation with
// no plan rows gives every row the task "" and the rule of the issue's own branch
// (StoredPlan.HoldsBranch of a nil plan), and has a merge.
||||||| merged common ancestors
// (nil for a generation with no plan rows): its task (PullRequest.Task, StoredPlan.TaskOfBranch),
// held, ownRepo, noPlan, taskBase and the merging task. scanPullRequest classifies each row by its
// issue's plan at the issue's generation; a clear classifies them again by the plan of the
// generation it leaves (clearedMerge). A generation with no plan rows gives every row the task ""
// and the rule of the issue's own branch (StoredPlan.HoldsBranch of a nil plan), and has a merge.
=======
// (nil for a generation with no plan rows): its task (PullRequest.Task, StoredPlan.TaskOfPullRequest),
// held, ownRepo, noPlan, taskBase and the merging task. scanPullRequest classifies each row by its
// issue's plan at the issue's generation; a clear classifies them again by the plan of the
// generation it leaves (clearedMerge). A generation with no plan rows gives every row the task ""
// and the rule of the issue's own branch (StoredPlan.HoldsBranch of a nil plan), and has a merge.
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
func (row *pullRequestRow) classify(issue Issue, plan *StoredPlan) {
	row.mergeTask, row.hasMerge = "", true
	row.Task, row.held = plan.TaskOfPullRequest(issue, row.Repo, row.Number, row.Branch)
	if plan != nil {
		row.mergeTask, row.hasMerge = plan.MergingTask()
	}
<<<<<<< HEAD
	row.held = plan.HoldsBranch(issue, row.Repo, row.Branch)
	row.Named = plan.NamesBranch(issue, row.Branch)
||||||| merged common ancestors
	row.held = plan.HoldsBranch(issue, row.Repo, row.Branch)
=======
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
	row.ownRepo = inIssueRepository(issue, row.Repo)
	row.noPlan = plan == nil
	row.taskBase = issue.DefaultBranch
	row.boundMerge = false
	if task, ok := plan.TaskOf(row.Task); ok && row.held && task.MergeBound() {
		row.boundMerge = task.MergePull == row.Number
	}
}

// ofTask says whether the reads of an issue's task pull requests answer row (TaskPullRequests): a
// task's pull request, its own or another of it, and a pull request of the issue's repository that
// no task holds and the issue does not link, such as one of an earlier run. A pull request of
// another repository is no task's, and neither is a linked pull request that no task holds.
func (row pullRequestRow) ofTask() bool {
	return row.held || row.ownRepo && !row.Linked
}

// ofSet says whether row is in its issue's set of pull requests (PullRequestSetsOf): a task's pull
// request, its own or another of it, or one the issue links that a run of its plan names.
func (row pullRequestRow) ofSet() bool {
	return row.held || row.Linked && row.Named
}

// ownPullRequest is the place among rows of task's own pull request, -1 for none: of the rows on
// the branch task holds in the issue's repository (held, Task), linked or not, the one pickOwnRow
// chooses. The pull request the task's merge stands on (mergeStandsOn) keeps its place there against
// every other row while it stands open or merged as the issue's own. A pull request that merged as
// its task's own (PullRequest.MergedAsOwn) keeps its place against every other row, onto any base; a
// merge that carries no flag keeps the place the ranking gives it against each pull request that
// opens or reopens from its branch onto its base after that merge (followsMerge); against any other
// row the ranking decides, as it does where none merged. An issue with no plan rows holds its own
// branch there (StoredPlan.HoldsBranch), so the pull request of its run is the one on that branch,
// linked or not, beside any other row of its repository (dispatch://INFRA-5910 D2, which holds in
// every run); only where no row stands on that branch is it chosen among its unlinked rows of its
// repository on any branch (noPlan).
func ownPullRequest(rows []pullRequestRow, task string) int {
	if at := pickOwnRow(rows, func(row pullRequestRow) bool { return row.Task == task && row.held }); at >= 0 {
		return at
	}
	return pickOwnRow(rows, func(row pullRequestRow) bool { return row.Task == task && row.noPlan && row.ownRepo && !row.Linked })
}

// pickOwnRow picks one row from the rows that match by the ranking of a task's own pull request
// (ownPullRequest). The row the task's merge stands on takes the place first (mergeStandsOn). Else a
// row that merged as its task's own (PullRequest.MergedAsOwn) takes it: no pull request of its
// branch that opens or reopens after that merge takes it, onto any base
// (dispatch://INFRA-5910/comment/3d9ee635-9b7a-4303-a5c6-67f9107b0cc9), and of several such rows
// the ranking picks among them alone. Where no row that matches merged as its task's own, the
// ranking picks among all of them (rankOwnRows).
func pickOwnRow(rows []pullRequestRow, match func(pullRequestRow) bool) int {
	if at := mergeStandsOn(rows, match); at >= 0 {
		return at
	}
	if at := rankOwnRows(rows, func(row pullRequestRow) bool { return row.MergedAsOwn && match(row) }); at >= 0 {
		return at
	}
	return rankOwnRows(rows, match)
}

// mergeStandsOn is the place among the rows that match of the pull request a task's merge stands on,
// the one rule every read of a task's pull request follows (INFRA-3570 S3; finding 1 of the reviews
// of PR #11469): the row the merge is bound to (boundMerge: plan_tasks.merge_pull, which the
// workflow core binds where the task enters its merge and moves to a replacement, core/workflow's
// bindMergePull and resetForReplacement), while that row stands open or merged as the issue's own
// (IssueMerged). It is -1 where no row that matches is bound so, and the ranking decides
// (rankOwnRows): a task bound to none, as one that stood at its merge before the upgrade, and a merge
// whose bound row closed unmerged, merged into another issue's branch (MergedIntoIssueBase, no merge
// of this issue, whose work a later pull request of the branch carries, as followsMerge reads it) or
// is gone, where a replacement opened on the branch ranks first and the core binds the merge to it.
// A run of a bound merge decides nothing (boundMergeRun), so every reader that reads a task's run
// first reads this row at the merge, the latest run of the merge naming a pull request the binding
// left included.
func mergeStandsOn(rows []pullRequestRow, match func(pullRequestRow) bool) int {
	for at, row := range rows {
		if row.boundMerge && (row.State == PullRequestOpen || IssueMerged(&row.PullRequest)) && match(row) {
			return at
		}
	}
	return -1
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
	at := pickOwnRow(scanned, func(row pullRequestRow) bool { return row.ownRepo })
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

func (s *Postgres) MergePullRequest(ctx context.Context, tx pgx.Tx, issue string) (*PullRequest, error) {
	return mergePullRequest(ctx, tx, issue, "")
}

// mergePullRequest reads the own pull request of issue's merging task, marked readBy ("" loads
// settled heads).
func mergePullRequest(ctx context.Context, tx pgx.Tx, issue, readBy string) (*PullRequest, error) {
	describe := fmt.Sprintf("read the merge pull request of %s", issue)
	byIssue, err := issueRows(ctx, tx, []string{issue}, describe, readBy)
	if err != nil {
		return nil, err
	}
	rows := byIssue[issue]
	if len(rows) == 0 || !rows[0].hasMerge {
		return nil, nil
	}
	at := ownPullRequest(rows, rows[0].mergeTask)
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

// BoundPullRequests loads the heads intake cannot route by a Legion branch name.
func BoundPullRequests(ctx context.Context, tx pgx.Tx, project string) ([]PullRequest, error) {
	rows, err := tx.Query(ctx, `select p.repo, p.number, p.branch
		from plan_tasks t join issues i on i.key = t.issue and i.generation = t.generation
		join pull_requests p on p.issue = t.issue and p.number = t.work_number and p.branch = t.branch
		where i.project = $1 and t.work_number <> 0 and t.branch <> ''
		and lower(p.repo) = lower(i.github_repo)`, project)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (PullRequest, error) {
		var pr PullRequest
		err := row.Scan(&pr.Repo, &pr.Number, &pr.Branch)
		return pr, err
	})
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

func (s *Postgres) MergePullRequestRow(ctx context.Context, tx pgx.Tx, issue string) (*PullRequest, error) {
	return mergePullRequest(ctx, tx, issue, "MergePullRequestRow")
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

// LeftPullRequests keeps, of issue's rows (issueRows), each open one of another repository than
// the issue's own that the issue does not link, as a correction of the issue's repository leaves
// one. A linked row that no run of the plan names is out of the set (ofSet) but is no row left
// behind.
func (s *Postgres) LeftPullRequests(ctx context.Context, tx pgx.Tx, issue string) ([]PullRequest, error) {
	byIssue, err := issueRows(ctx, tx, []string{issue}, fmt.Sprintf("read the pull requests %s left on another repository", issue), "LeftPullRequests")
	if err != nil {
		return nil, err
	}
	var left []PullRequest
	for _, row := range byIssue[issue] {
		if row.State == PullRequestOpen && !row.ownRepo && !row.Linked {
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

func (s *Postgres) ClearedPullRequestClock(ctx context.Context, tx pgx.Tx, repo string, number int) (time.Time, error) {
	var clock *time.Time
	if err := tx.QueryRow(ctx, `select max(head_updated_at) from cleared_pull_requests where lower(repo) = lower($1) and number = $2`,
		repo, number).Scan(&clock); err != nil {
		return time.Time{}, fmt.Errorf("read the clock of cleared pull request %s#%d: %w", repo, number, err)
	}
	if clock == nil {
		return time.Time{}, nil
	}
	return *clock, nil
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

// RecordedHead returns an empty head for an unrecorded pull request.
func RecordedHead(ctx context.Context, tx pgx.Tx, repo string, number int) (string, error) {
	var head string
	err := tx.QueryRow(ctx, `select head_sha from pull_requests
		where lower(repo) = lower($1) and number = $2`, repo, number).Scan(&head)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read the recorded head of %s#%d: %w", repo, number, err)
	}
	return head, nil
}

// OpenPullRequests is every open pull request of the Dispatch project's issues, by issue key, with
// none of what each remembers of its settled heads (PullRequest.SettledHeads).
func (s *Postgres) OpenPullRequests(ctx context.Context, tx pgx.Tx, project string) ([]PullRequest, error) {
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
// issue key.
func mergesOf(byIssue map[string][]pullRequestRow) map[string]PullRequest {
	requests := make(map[string]PullRequest, len(byIssue))
	for issue, rows := range byIssue {
		if len(rows) == 0 || !rows[0].hasMerge {
			continue
		}
		if at := ownPullRequest(rows, rows[0].mergeTask); at >= 0 {
			requests[issue] = rows[at].PullRequest
		}
	}
	return requests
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
// pull request of its merge (Merge), the pull requests of its set (Set) and each task's own pull
// request, by task (Tasks).
type ProjectedPullRequests struct {
	Merge *PullRequest
	Set   []PullRequest
	Tasks map[string]*PullRequest
}

// ProjectionPullRequests reads every row of issues in one statement (issueRows) and keeps, of each
// issue, the pull request of its merge (mergesOf, as PullRequestsOf answers it), the pull requests
// of its set (setsOf, as PullRequestSetsOf answers it) and each task's own pull request, by task:
// the one the latest run of the task's place names (taskRunPullRequests, as PullRequestRowOfRun
// answers it), an ended run's too, and where that place has no run of the issue's generation, the
// one the ranking chooses (ownPullRequest, as PullRequestOfTask answers it). An issue with none of
// the three has no entry, and no issues reads nothing.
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
				at = rowNamed(rows, run)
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

// taskRunPullRequests is, by issue and task, the pull request the latest run of the task's place
// names (Run.PullRequest, the run PullRequestRowOfRun reads), of each task of the plan of each of
// issues at the issue's generation, only that task where only is not "", whose place has a run of
// that generation, in one statement whatever the number of issues or of tasks, as the read of the
// handed-off runs finds each task's run (handedOffSQL). A task that has not started stands at no
// place, and has no run there. A task whose place has no run has no entry, and an entry that is
// nil is a run that names none. A task at its merge bound to a pull request has no entry either:
// no run of a bound merge decides its pull request (boundMergeRun), the binding does
// (mergeStandsOn, through ownPullRequest).
func taskRunPullRequests(ctx context.Context, tx pgx.Tx, issues []string, only, describe string) (map[string]map[string]*RunPullRequest, error) {
	rows, err := tx.Query(ctx, `select plan_tasks.issue, plan_tasks.task, run.pr_repo, run.pr_number
		from plan_tasks join issues on issues.key = plan_tasks.issue and issues.generation = plan_tasks.generation
		join lateral (select r.pr_repo, r.pr_number from step_starts r
			where r.issue = plan_tasks.issue and r.generation = plan_tasks.generation and r.task = plan_tasks.task
				and r.kind = plan_tasks.running_kind and r.place = plan_tasks.position
			order by r.starts desc limit 1) run on true
		where plan_tasks.issue = any($1) and ($2::text = '' or plan_tasks.task = $2) and plan_tasks.running_kind <> ''
			and not (`+boundMergeRun("plan_tasks")+`)`, issues, only)
	if err != nil {
		return nil, fmt.Errorf("%s: read the pull requests the runs of their tasks name: %w", describe, err)
	}
	defer rows.Close()
	runs := make(map[string]map[string]*RunPullRequest)
	for rows.Next() {
		var issue, task string
		var repo *string
		var number *int
		if err := rows.Scan(&issue, &task, &repo, &number); err != nil {
			return nil, fmt.Errorf("%s: read the pull requests the runs of their tasks name: %w", describe, err)
		}
		if runs[issue] == nil {
			runs[issue] = make(map[string]*RunPullRequest)
		}
		var named *RunPullRequest
		if repo != nil && number != nil {
			named = &RunPullRequest{Repo: *repo, Number: *number}
		}
		runs[issue][task] = named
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

// MergeRunPullRequestRow reads the row alone of the own pull request of issue's merging task: the
// one the latest run of that task's place names at the issue's generation, open or ended
// (taskRunPullRequests), none where that run names none or the record no longer holds it; where
// that place has no run of the generation, where the task stands at its merge bound to a pull
// request (boundMergeRun), or where the issue has no plan rows, the row MergePullRequestRow ranks
// for the merge (ownPullRequest), the bound one first (mergeStandsOn). It reads the issue's rows once
// (issueRows), and the run of the merging task's place only where the plan names a merging task.
func (s *Postgres) MergeRunPullRequestRow(ctx context.Context, tx pgx.Tx, issue string) (*PullRequest, error) {
	describe := fmt.Sprintf("read the merge pull request row of %s by its merging task's run", issue)
	byIssue, err := issueRows(ctx, tx, []string{issue}, describe, "MergeRunPullRequestRow")
	if err != nil {
		return nil, err
	}
	rows := byIssue[issue]
	if len(rows) == 0 || !rows[0].hasMerge {
		return nil, nil
	}
	task := rows[0].mergeTask
	at, ran := -1, false
	if !rows[0].noPlan {
		runs, err := taskRunPullRequests(ctx, tx, []string{issue}, task, describe)
		if err != nil {
			return nil, err
		}
		var named *RunPullRequest
		if named, ran = runs[issue][task]; ran {
			at = rowNamed(rows, named)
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
// has a run there that decides it (pullRequestOfLatestRun): the run of the merge of a task bound to
// a pull request decides nothing (boundMergeRun), and reads as no run, so its callers read the
// task's own, the one its merge stands on (mergeStandsOn).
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
// place at task's generation (Run.PullRequest), open or ended, and whether that place has a run that
// decides it (none at a bound merge, boundMergeRun). It decodes no run record and reads no pull
// request row, for a caller that already holds the rows to select among (workflowRuntime's
// issueRecord).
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
// place has no run of the generation, where it is the merge of a task bound to a pull request
// (boundMergeRun), or where place is no place, a task that has not started, which reads nothing.
// It reads the run's two columns alone, then the row they name. Whole where readBy is "", its row
// alone otherwise.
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

// boundMergeRun is the condition that p, a plan_tasks row, stands at its merge bound to a pull
// request (PlanTask.MergeBound): a run of that merge then decides nothing of the task's pull request,
// whatever it names, and every read that reads the run first reads the task's own, the one its merge
// stands on (mergeStandsOn). An ended run of the merge keeps the pull request it named
// (nameRunsPullRequest names only open runs), which can be one the binding no longer names.
func boundMergeRun(p string) string {
	return p + ".running_kind = '" + PlaceMerge + "' and " + p + ".merge_pull is not null"
}

// latestRunPullRequest is the stored pull request identity of the latest run of task's place at
// task's generation, and true where that place has such a run; nil and false for no place, a place
// with no run, and the merge of a task bound to a pull request (boundMergeRun).
func latestRunPullRequest(ctx context.Context, tx pgx.Tx, task TaskID, place TaskPlace, describe string) (*RunPullRequest, bool, error) {
	if !place.Started() {
		return nil, false, nil
	}
	var repo *string
	var number *int
	err := tx.QueryRow(ctx, `select pr_repo, pr_number from step_starts
		where issue = $1 and generation = $2 and task = $3 and kind = $4 and place = $5
			and not exists (select 1 from plan_tasks p where p.issue = $1 and p.generation = $2 and p.task = $3
				and p.running_kind = $4 and p.position = $5 and `+boundMergeRun("p")+`)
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
// issue, its branch and its repository (StoredPlan.TaskOfBranch), and beside the record whether a
// task of the plan holds its branch in its issue's repository, whether it is of that repository,
// its issue's default branch and merging task (pullRequestRow, classify). An issue with no plan
// rows at its generation reads tasks null (pullRequestPlan), which decodes to no plan at all: its
// rows read the task "" and the rule of the issue's own branch (StoredPlan.HoldsBranch of a nil
// plan).
func scanPullRequest(row scanner) (*pullRequestRow, error) {
	var scanned pullRequestRow
	pr := &scanned.PullRequest
<<<<<<< HEAD
	var plan, failing, cancelled, checkRuns, statuses, pushes, moves, run, conflictRead, mergeForward, forwardRead, conflictNotice, reviewDecision, approval []byte
||||||| merged common ancestors
	var plan, failing, cancelled, checkRuns, statuses, pushes, moves, run, conflictRead, mergeForward, forwardRead, conflictNotice, reviewDecision []byte
=======
	var planJSON, failing, cancelled, checkRuns, statuses, pushes, moves, run, conflictRead, mergeForward, forwardRead, conflictNotice, reviewDecision []byte
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
	var mergedAt, draftAt, draftChangedAt *time.Time
	if err := row.Scan(&pr.Issue, &planJSON, &pr.Linked, &pr.Repo, &pr.Number, &pr.Branch, &pr.Base, &pr.BaseMoved, &pr.HeadSHA,
		&pr.HeadUpdatedAt, &pr.Draft, &draftAt, &draftChangedAt, &failing, &cancelled, &checkRuns, &pr.Generation, &pr.Snapshot, &statuses,
		&pushes, &moves, &run, &pr.ReviewSeen.ID, &pr.ReviewSeen.SubmittedAt, &pr.State,
		&pr.CheckedHead, &pr.Mergeability, &pr.MergeState, &pr.ReviewsRequested, &pr.HeadChecks, &pr.NullMergeableReads,
		&pr.NullMergeableSince, &pr.EvidenceReadAt,
		&pr.StateReadAt, &pr.ConflictingHead, &pr.MergeSHA,
		&conflictRead, &mergeForward, &forwardRead, &conflictNotice, &mergedAt, &pr.MergedIntoIssueBase, &pr.MergedAsOwn, &reviewDecision,
		&approval); err != nil {
		return nil, err
	}
	if mergedAt != nil {
		pr.MergedAt = *mergedAt
	}
	pr.DraftAt, pr.DraftChangedAt = utcOrZero(draftAt), utcOrZero(draftChangedAt)
<<<<<<< HEAD
	var of struct {
		GitHubRepo    string `json:"githubRepo"`
		Repo          string `json:"repo"`
		DefaultBranch string `json:"defaultBranch"`
		Tasks         *[]struct {
			Task   string    `json:"task"`
			Branch string    `json:"branch"`
			Needs  []string  `json:"needs"`
			State  TaskState `json:"state"`
			Place  struct {
				Kind     string `json:"kind"`
				Position int    `json:"position"`
			} `json:"place"`
			MergePull int `json:"mergePull"`
		} `json:"tasks"`
||||||| merged common ancestors
	var of struct {
		GitHubRepo    string `json:"githubRepo"`
		Repo          string `json:"repo"`
		DefaultBranch string `json:"defaultBranch"`
		Tasks         *[]struct {
			Task   string    `json:"task"`
			Branch string    `json:"branch"`
			Needs  []string  `json:"needs"`
			State  TaskState `json:"state"`
			Place  struct {
				Kind     string `json:"kind"`
				Position int    `json:"position"`
			} `json:"place"`
		} `json:"tasks"`
=======
	issue, stored, err := pullRequestIssuePlan(pr.Issue, planJSON)
	if err != nil {
		return nil, err
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
	}
<<<<<<< HEAD
	if err := json.Unmarshal(plan, &of); err != nil {
		return nil, fmt.Errorf("decode the plan of %s: %w", pr.Issue, err)
	}
	var stored *StoredPlan
	if of.Tasks != nil {
		tasks := make([]PlanTask, len(*of.Tasks))
		for i, task := range *of.Tasks {
			tasks[i] = PlanTask{Task: task.Task, Branch: task.Branch, Needs: task.Needs, State: task.State,
				Place: TaskPlace{Kind: task.Place.Kind, Position: task.Place.Position}, MergePull: task.MergePull}
		}
		stored = &StoredPlan{Tasks: tasks}
	}
	scanned.classify(Issue{Key: pr.Issue, Repo: of.Repo, GitHubRepo: of.GitHubRepo, DefaultBranch: of.DefaultBranch}, stored)
||||||| merged common ancestors
	if err := json.Unmarshal(plan, &of); err != nil {
		return nil, fmt.Errorf("decode the plan of %s: %w", pr.Issue, err)
	}
	var stored *StoredPlan
	if of.Tasks != nil {
		tasks := make([]PlanTask, len(*of.Tasks))
		for i, task := range *of.Tasks {
			tasks[i] = PlanTask{Task: task.Task, Branch: task.Branch, Needs: task.Needs, State: task.State,
				Place: TaskPlace{Kind: task.Place.Kind, Position: task.Place.Position}}
		}
		stored = &StoredPlan{Tasks: tasks}
	}
	scanned.classify(Issue{Key: pr.Issue, Repo: of.Repo, GitHubRepo: of.GitHubRepo, DefaultBranch: of.DefaultBranch}, stored)
=======
	scanned.classify(issue, stored)
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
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
	if approval != nil {
		if err := json.Unmarshal(approval, &pr.Approval); err != nil {
			return nil, fmt.Errorf("decode the approval: %w", err)
		}
	}
	return &scanned, nil
}

// pullRequestIssuePlan decodes the issue and task rows needed to route a pull request.
func pullRequestIssuePlan(key string, planJSON []byte) (Issue, *StoredPlan, error) {
	var of struct {
		GitHubRepo    string `json:"githubRepo"`
		Repo          string `json:"repo"`
		DefaultBranch string `json:"defaultBranch"`
		Tasks         *[]struct {
			Task       string    `json:"task"`
			Branch     string    `json:"branch"`
			Needs      []string  `json:"needs"`
			State      TaskState `json:"state"`
			WorkRepo   string    `json:"work_repo"`
			WorkNumber int64     `json:"work_number"`
			Place      struct {
				Kind     string `json:"kind"`
				Position int    `json:"position"`
			} `json:"place"`
		} `json:"tasks"`
	}
	if err := json.Unmarshal(planJSON, &of); err != nil {
		return Issue{}, nil, fmt.Errorf("decode the plan of %s: %w", key, err)
	}
	var stored *StoredPlan
	if of.Tasks != nil {
		tasks := make([]PlanTask, len(*of.Tasks))
		for i, task := range *of.Tasks {
			tasks[i] = PlanTask{Task: task.Task, Branch: task.Branch, Needs: task.Needs, State: task.State,
				Place: TaskPlace{Kind: task.Place.Kind, Position: task.Place.Position}}
			pull, err := plan.PullRequestOf("task pull request", task.WorkRepo, task.WorkNumber)
			if err != nil {
				return Issue{}, nil, fmt.Errorf("decode the plan of %s: %w", key, err)
			}
			tasks[i].PullRequest = pull
		}
		stored = &StoredPlan{Tasks: tasks}
	}
	return Issue{Key: key, Repo: of.Repo, GitHubRepo: of.GitHubRepo, DefaultBranch: of.DefaultBranch}, stored, nil
}
