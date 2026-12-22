package record

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// MergeHistoryClass is what the record's rows show of an issue's merge: ANSWERED, PARTIAL or NONE.
// It is derived from the rows at each read (MergeEvidence.Class) and never stored, so no issue
// waits to be classified, and a row that moves to another issue or goes moves the class with it.
type MergeHistoryClass string

const (
	// MergeHistoryAnswered is positive merge evidence: the issue's merge snapshot, its retained pull
	// request row in state merged whose merge did not go into another issue's branch, or a
	// production check row, which only a merge writes, of a nonzero pull request the record does not
	// hold as another issue's or as a merge into another issue's branch (MergeEvidenceCheck.OtherMerge).
	MergeHistoryAnswered MergeHistoryClass = "ANSWERED"
	// MergeHistoryPartial is rows that bear on the merge and name the issue, none of them positive:
	// a pull request row that is not merged or whose merge went into another issue's branch, a
	// cleared pull request's clock, or a production check of pull request 0, or of a pull request
	// the record holds as another issue's or as a merge into another issue's branch: the carrier's
	// merge a stacked issue's check opens on (workflow's carriedMerge), or the issue's own stacked
	// merge a release before opened its check on. They are candidates of a merge read, and prove no
	// merge either way.
	MergeHistoryPartial MergeHistoryClass = "PARTIAL"
	// MergeHistoryNone is no row that bears on the merge. Silence proves no never-merged work: a
	// clear before the snapshot was kept, or a rename, can have taken every row.
	MergeHistoryNone MergeHistoryClass = "NONE"
)

// MergeHistoryClasses are the three classes, in the order a census prints them.
var MergeHistoryClasses = []MergeHistoryClass{MergeHistoryAnswered, MergeHistoryPartial, MergeHistoryNone}

// MergeEvidencePullRequest is an issue's own pull_requests row, its row on the issue's branch
// (mergeHistory), as the evidence reads it: its repository, number and state, the base, final
// head and merge commit it holds, each empty where unread, and whether its merge went into another
// issue's branch (PullRequest.MergedIntoIssueBase), false where the schema records no such decision.
type MergeEvidencePullRequest struct {
	Repo                string
	Number              int
	State               PullRequestState
	Base                string
	Head                string
	MergeSHA            string
	MergedIntoIssueBase bool
}

// MergeEvidenceCheck is an issue's production_checks row as the evidence reads it, closed or open:
// the repository, the pull request number (0 for an assessment no merge opened), the merge commit,
// and whether the record holds that pull request's merge as no merge of the issue (OtherMerge). It
// does where the pull_requests row of the check's repository, compared without case, and number
// names another issue or records its merge into another issue's branch
// (PullRequest.MergedIntoIssueBase, false where the schema records no such decision), or, where
// no such row stands, the clock a clear kept of that pull request names another issue: a clock
// keeps no base, so a check of the issue's own cleared pull request stays positive evidence. Where
// the record holds neither, it cannot judge the pull request, and OtherMerge is false, so the check
// stays positive evidence as before: the limit of 20261203030000_merged_into_issue_base's backfill
// too, which judges only the rows the record still holds.
type MergeEvidenceCheck struct {
	Repo       string
	Number     int
	MergeSHA   string
	OtherMerge bool
}

// MergeEvidenceClock is a cleared_pull_requests row whose issue column names the issue: the
// repository and number of a pull request row a clear deleted.
type MergeEvidenceClock struct {
	Repo   string
	Number int
}

// MergeEvidence is what one issue's rows show of its merge. Snapshot says the issue's merge_number
// is set, MergedRow that its own pull_requests row (MergeEvidencePullRequest) is merged and its merge
// did not go into another issue's branch, and MergeOnlyCheck that its production_checks row names a
// nonzero pull request whose merge the record does not hold as no merge of the issue
// (MergeEvidenceCheck.OtherMerge). OtherRows says a row bears on the merge and proves none: that
// pull request row where it is not merged or its merge went into another issue's branch, which is
// no merge of the issue, a cleared clock the issue column gives it, or a production check of pull
// request 0 or of a merge that is no merge of the issue. Merge is the known positive merge: the
// snapshot where Snapshot holds, else the merged row's fields, else the merge-only check's, and the
// zero Merge where none holds. A field no row holds stays empty. PullRequest, Check and Clocks are
// the rows themselves, nil or empty for none, which a merge read takes its candidates from.
type MergeEvidence struct {
	Snapshot       bool
	MergedRow      bool
	MergeOnlyCheck bool
	OtherRows      bool
	Merge          Merge
	PullRequest    *MergeEvidencePullRequest
	Check          *MergeEvidenceCheck
	Clocks         []MergeEvidenceClock
}

// Class is the merge history the evidence shows: ANSWERED where any positive evidence holds, else
// PARTIAL where another row bears on the merge, else NONE.
func (e MergeEvidence) Class() MergeHistoryClass {
	switch {
	case e.Snapshot || e.MergedRow || e.MergeOnlyCheck:
		return MergeHistoryAnswered
	case e.OtherRows:
		return MergeHistoryPartial
	}
	return MergeHistoryNone
}

// MergeHistoryRow is one issue's merge history as a read derives it: its key, repository and
// default branch, its evidence and class, its phase, whether a request stands on it (Requested: the
// issue is done and Dispatch shows it todo), and whether its known merge lacks the base or the final
// head that the branch of a next change starts from (MissingMetadata, ANSWERED alone). A merge read
// judges a candidate's base over the default branch (workflow's Engine.OtherIssueBase).
type MergeHistoryRow struct {
	Key             string
	Repo            string
	DefaultBranch   string
	Evidence        MergeEvidence
	Class           MergeHistoryClass
	Phase           phase.Phase
	Requested       bool
	MissingMetadata bool
}

// MergeHistoryOf reads one issue's merge history through the evidence projection (mergeHistory),
// and refuses a key the record holds no issue of.
func (s *Postgres) MergeHistoryOf(ctx context.Context, tx pgx.Tx, key string) (MergeHistoryRow, error) {
	rows, err := mergeHistory(ctx, tx, "i.key = $1", key)
	if err != nil {
		return MergeHistoryRow{}, fmt.Errorf("read the merge history of %s: %w", key, err)
	}
	if len(rows) == 0 {
		return MergeHistoryRow{}, fmt.Errorf("read the merge history of %s: the issue has no record", key)
	}
	return rows[0], nil
}

// MergeReadsOf is what a request for new work on issue at done is decided from, read through store
// and writing nothing: the merge read its request already waits for (nil for none) and its merge
// history (MergeHistoryOf). The workflow's RouteRequest decides by them, and RequestRunsToday asks
// the same question of them without deciding it. PendingMergeRead locks the row it reads, so a
// caller reads them in a transaction that may take a lock, never a read-only one.
func MergeReadsOf(ctx context.Context, store Store, tx pgx.Tx, issue string) (*PendingMergeRead, MergeHistoryRow, error) {
	pending, err := store.PendingMergeRead(ctx, tx, issue)
	if err != nil {
		return nil, MergeHistoryRow{}, err
	}
	history, err := store.MergeHistoryOf(ctx, tx, issue)
	return pending, history, err
}

// ClosedHistory says whether issue, at done, closed: its record's own status is done, or its
// request already waits for a merge read (pending), which only a closed issue's request queues.
// A park leaves an issue at done with the status it was parked at, and a non-person's move of a
// closed issue out of the workflow keeps the status done (workflow's closedHistoryMove), so a
// closed issue stays closed for every request but a person's confirmed one.
func ClosedHistory(issue Issue, pending *PendingMergeRead) bool {
	return pending != nil || issue.Status == DoneStatus
}

// RequestRunsToday says, writing nothing, whether a request for new work on issue, at done, runs it
// again at the first step of a new run (workflow's ReenterChild), as the workflow's RouteRequest
// routes such a request from the same reads (MergeReadsOf): an answered merge history starts a
// next change, whose first step takes no earlier generation's plan, and a closed issue
// (ClosedHistory) waits for the read of its merge, while every other issue runs as today. It does
// not read a person's confirmation that the work never merged, which RouteRequest takes and so
// spends; its answer is the one RouteRequest gives a request that carries none. Two readers ask it
// before any request is made: register_plan, which takes a plan for such an issue at generation 0
// to wait for that first step (api's planOwner), and the workflow, which judges whether that plan
// waits there (workflow's waitsAtZero and releasedToFirstStep).
func RequestRunsToday(ctx context.Context, store Store, tx pgx.Tx, issue Issue) (bool, error) {
	pending, history, err := MergeReadsOf(ctx, store, tx, issue.Key)
	if err != nil || history.Class == MergeHistoryAnswered {
		return false, err
	}
	return !ClosedHistory(issue, pending), nil
}

// ReentersAtFirstStep says, writing nothing, whether issue, a child of its tree parked at done
// (StandsAt phase.Done) and no next change of its own, runs again at a first step at the next
// request for new work on it: that request runs as today (RequestRunsToday), so its todo, from a
// person, rerun_child or release_children, re-enters it at a new generation (workflow's
// ReenterChild), whose first step takes the newest plan its owner gave. An adoption leaves such a
// record of each record it moves beneath a released member, and a person's move to the backlog
// leaves one of a child. register_plan takes such a record's plan at generation 0, to wait for that
// step (api's planOwner, workflow's waitsAtZero). A tree's root at done is admission's to re-admit,
// so it is none.
func ReentersAtFirstStep(ctx context.Context, store Store, tx pgx.Tx, issue Issue) (bool, error) {
	if StandsAt(issue) != phase.Done || claim.IsTreeRoot(issue.Key, issue.Tree) || OnNextChange(issue) {
		return false, nil
	}
	return RequestRunsToday(ctx, store, tx, issue)
}

// MergeHistoryRows reads the merge history of each recorded issue of project through the same
// projection, in key order: of the issues on one of repos, compared without case, or of every
// issue of the project where repos is empty.
func (s *Postgres) MergeHistoryRows(ctx context.Context, tx pgx.Tx, project string, repos []string) ([]MergeHistoryRow, error) {
	lowered := make([]string, 0, len(repos))
	for _, repo := range repos {
		lowered = append(lowered, strings.ToLower(repo))
	}
	rows, err := mergeHistory(ctx, tx, "i.project = $1 and (cardinality($2::text[]) = 0 or lower(i.repo) = any($2::text[]))", project, lowered)
	if err != nil {
		return nil, fmt.Errorf("read the merge history of project %s: %w", project, err)
	}
	return rows, nil
}

// mergeHistory is the one evidence projection: each issue where selects, with args, in key order,
// one row per issue. It reads the issue's snapshot, its own pull request, the production check
// matching its snapshot (or the newest check), and the cleared pull requests that name the issue,
// as the schema holds them (readMergeSchema). It also reads the record of the
// release before this one too, whose issues hold no snapshot: a column the catalog shows absent
// holds no fact. The clocks are aggregated by issue before the join, so an issue of many clocks is
// still one row. It writes nothing.
//
// It judges whose merge the production check's pull request is (MergeEvidenceCheck.OtherMerge)
// from the pull_requests rows of the check's repository, compared without case, and number, and,
// where none stands, from the cleared_pull_requests rows of the same: the check is the issue's own
// merge where every such row names the issue and, for a pull request row, records no merge into
// another issue's branch. Each is a scalar subquery that aggregates, so the judgment adds no row,
// and a table or column the catalog shows absent is read as holding no row.
func mergeHistory(ctx context.Context, tx pgx.Tx, where string, args ...any) ([]MergeHistoryRow, error) {
	schema, err := readMergeSchema(ctx, tx)
	if err != nil {
		return nil, err
	}
	snapshotColumns := "null::integer, null::text, null::text, null::text, null::text, null::timestamptz"
	if schema.snapshot {
		snapshotColumns = "i.merge_number, i.merge_head, i.merge_sha, i.merge_base, i.merge_repo, i.merged_at"
	}
	checkColumns, checkJoin := "null::integer, null::text, null::text, null::boolean", ""
	if schema.checks {
		stacked := "false"
		if schema.intoIssueBase {
			stacked = "cpr.merged_into_issue_base"
		}
		checkOwn := `(select bool_and(cpr.issue = i.key and not ` + stacked + `) from pull_requests cpr
			where lower(cpr.repo) = lower(pc.repo) and cpr.number = pc.pr_number)`
		if schema.cleared {
			checkOwn = `coalesce(` + checkOwn + `, (select bool_and(ccl.issue = i.key) from cleared_pull_requests ccl
				where lower(ccl.repo) = lower(pc.repo) and ccl.number = pc.pr_number))`
		}
		order := "opened_at desc"
		if schema.snapshot {
			order = "(lower(merge_sha) = lower(nullif(i.merge_sha, ''))) desc nulls last, " + order
		}
		checkColumns = "pc.pr_number, pc.repo, pc.merge_sha, " + checkOwn
		checkJoin = ` left join lateral (
			select pr_number, repo, merge_sha from production_checks where issue = i.key
			order by ` + order + ` limit 1) pc on true`
	}
	clockColumns, clockJoin := "null::text[], null::integer[]", ""
	if schema.cleared {
		clockColumns, clockJoin = "cl.repos, cl.numbers", ` left join (select issue, array_agg(repo order by repo, number) as repos,
			array_agg(number order by repo, number) as numbers from cleared_pull_requests group by issue) cl on cl.issue = i.key`
	}
	intoIssueBaseColumn := "false"
	if schema.intoIssueBase {
		intoIssueBaseColumn = "pull_requests.merged_into_issue_base"
	}
	ownFirst := ""
	if schema.mergedAsOwn {
		ownFirst = "pull_requests.merged_as_own desc, "
	}
	ownBranch := "'legion/' || i.key"
	branchPlan := "null::json"
	if schema.taskBranches {
		legacy := legacyTaskOwnsBare("t", "'legion/' || i.key")
		if schema.taskWork {
			legacy = legacyStarted("t") + ` and not exists (select from plan_tasks other
				where other.issue = t.issue and other.generation = t.generation and other.branch = 'legion/' || i.key)`
			branchPlan = `case when pr.branch = 'legion/' || i.key then ` +
				historicalTaskBranchPlanSQL(schema.subOwnerTasks, schema.boundWork) + ` end`
		}
		ownBranch = `case when exists (select from plan_tasks t where t.issue = i.key and t.generation = i.generation)
			then (select case when count(*) = 1 then max(case
				when t.branch <> '' then t.branch
				when ` + legacy + ` then 'legion/' || i.key
				end) end from plan_tasks t where t.issue = i.key and t.generation = i.generation
				and not exists (select from plan_tasks next where next.issue = t.issue and next.generation = t.generation
					and t.task = any(next.needs)))
			else 'legion/' || i.key end`
	}
	ownFilter := ""
	if schema.retiredTask {
		ownFilter += " and not " + pullRequestRetired
	}
	if schema.taskRefStarts {
		ownFilter += " and not " + pullRequestRefPreparing
	}
	rows, err := tx.Query(ctx, `select i.key, i.repo, i.default_branch, i.phase, i.dispatch_status, `+snapshotColumns+`,
		pr.repo, pr.number, pr.state, pr.base, pr.head_sha, pr.merge_sha, coalesce(pr.into_issue_base, false), `+checkColumns+`, `+clockColumns+`, `+branchPlan+`
		from issues i
		left join lateral (
			select repo, number, branch, state, base, head_sha, merge_sha, `+intoIssueBaseColumn+` as into_issue_base
			from pull_requests
			where issue = i.key and branch = `+ownBranch+`
				and (coalesce(nullif(i.github_repo, ''), i.repo) = '' or lower(repo) = lower(coalesce(nullif(i.github_repo, ''), i.repo)))`+ownFilter+`
			order by `+ownFirst+`case state when 'closed' then 1 else 0 end,
				coalesce(base = nullif(i.default_branch, ''), false) desc,
				case state when 'closed' then -number else number end
			limit 1
		) pr on true`+checkJoin+clockJoin+`
		where `+where+` order by i.key`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var read []MergeHistoryRow
	for rows.Next() {
		var (
			row                                                              MergeHistoryRow
			phaseValue, dispatchStatus                                       string
			number, prNumber, checkNumber                                    *int
			head, sha, base, repo                                            *string
			prRepo, prState, prBase, prHead, prMergeSHA, checkRepo, checkSHA *string
			prIntoIssueBase                                                  bool
			checkOwn                                                         *bool
			mergedAt                                                         *time.Time
			clockRepos                                                       []string
			clockNumbers                                                     []int
			branchTasks                                                      []taskBranchRow
		)
		if err := rows.Scan(&row.Key, &row.Repo, &row.DefaultBranch, &phaseValue, &dispatchStatus, &number, &head, &sha, &base, &repo, &mergedAt,
			&prRepo, &prNumber, &prState, &prBase, &prHead, &prMergeSHA, &prIntoIssueBase, &checkNumber, &checkRepo, &checkSHA, &checkOwn,
			&clockRepos, &clockNumbers, &branchTasks); err != nil {
			return nil, err
		}
		var snapshotMerge *Merge
		if number != nil {
			snapshotMerge = &Merge{Number: *number, Head: textOf(head), SHA: textOf(sha), Base: textOf(base), Repo: textOf(repo),
				MergedAt: utcOrZero(mergedAt)}
		}
		var pullRequest *MergeEvidencePullRequest
		if plan := storedBranchPlan(branchTasks); plan != nil {
			if _, assigned := plan.AssignedTaskOfBranch(row.Key, claim.IssueBranch(row.Key)); !assigned {
				prNumber = nil
			}
		}
		if prNumber != nil {
			pullRequest = &MergeEvidencePullRequest{Repo: textOf(prRepo), Number: *prNumber, State: PullRequestState(textOf(prState)),
				Base: textOf(prBase), Head: textOf(prHead), MergeSHA: textOf(prMergeSHA), MergedIntoIssueBase: prIntoIssueBase}
		}
		var check *MergeEvidenceCheck
		if checkNumber != nil {
			check = &MergeEvidenceCheck{Repo: textOf(checkRepo), Number: *checkNumber, MergeSHA: textOf(checkSHA), OtherMerge: checkOwn != nil && !*checkOwn}
		}
		if len(clockRepos) != len(clockNumbers) {
			return nil, fmt.Errorf("the clocks of %s read %d repositories and %d numbers", row.Key, len(clockRepos), len(clockNumbers))
		}
		var clocks []MergeEvidenceClock
		for i, clockRepo := range clockRepos {
			clocks = append(clocks, MergeEvidenceClock{Repo: clockRepo, Number: clockNumbers[i]})
		}
		row.Evidence = mergeEvidenceOf(snapshotMerge, pullRequest, check, clocks)
		row.Phase = phase.Phase(phaseValue)
		row.Class = row.Evidence.Class()
		row.Requested = row.Phase == phase.Done && dispatchStatus == "todo"
		row.MissingMetadata = row.Class == MergeHistoryAnswered && (row.Evidence.Merge.Head == "" || row.Evidence.Merge.Base == "")
		read = append(read, row)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return read, nil
}

// mergeEvidenceOf is the evidence of an issue's rows: its snapshot, its pull request row, its
// production check row and its clocks, each nil or empty where it holds none. Positive evidence is
// the snapshot, a merged row whose merge did not go into another issue's branch, or a check of a
// nonzero pull request whose merge the record does not hold as no merge of the issue
// (MergeEvidenceCheck.OtherMerge), and the known merge is the first of them that holds. Every other
// row bears on the merge and proves none (OtherRows): a merge into another issue's branch is no
// merge of the issue (PullRequest.MergedIntoIssueBase), and neither is another issue's merge, the
// carrier's that a stacked issue's check opens on (workflow's carriedMerge) included, so such a row
// or check is a candidate of a merge read, which judges its base again, and never the issue's merge.
func mergeEvidenceOf(snapshot *Merge, pullRequest *MergeEvidencePullRequest, check *MergeEvidenceCheck, clocks []MergeEvidenceClock) MergeEvidence {
	e := MergeEvidence{PullRequest: pullRequest, Check: check, Clocks: clocks, OtherRows: len(clocks) > 0}
	if snapshot != nil {
		e.Snapshot, e.Merge = true, *snapshot
	}
	if pullRequest != nil {
		if pullRequest.State == PullRequestMerged && !pullRequest.MergedIntoIssueBase {
			e.MergedRow = true
			if !e.Merge.Merged() {
				e.Merge = Merge{Number: pullRequest.Number, Head: pullRequest.Head, SHA: pullRequest.MergeSHA, Base: pullRequest.Base, Repo: pullRequest.Repo}
			}
		} else {
			e.OtherRows = true
		}
	}
	if check != nil {
		if check.Number > 0 && !check.OtherMerge {
			e.MergeOnlyCheck = true
			if !e.Merge.Merged() {
				e.Merge = Merge{Number: check.Number, SHA: check.MergeSHA, Repo: check.Repo}
			}
		} else {
			e.OtherRows = true
		}
	}
	return e
}

// mergeSchema is what the catalog shows of the parts of the record the projection reads that a
// release before this one can lack: the merge snapshot's columns of issues (snapshot), the columns
// pull_requests.merged_into_issue_base (intoIssueBase) and pull_requests.merged_as_own
// (mergedAsOwn), and the tables cleared_pull_requests (cleared) and production_checks (checks).
type mergeSchema struct {
	snapshot, intoIssueBase, mergedAsOwn, cleared, checks, taskBranches, retiredTask, taskRefStarts, taskWork bool
	subOwnerTasks, boundWork                                                                                  bool
}

// readMergeSchema reads the catalog before the projection reads the record, so a part the catalog
// shows absent is read as holding no row. pg_attribute and to_regclass answer whatever the reader
// may select. A failed read, and a catalog that shows no issues or pull_requests table, is an
// error: the record is unread, never a record of no merge.
func readMergeSchema(ctx context.Context, tx pgx.Tx) (mergeSchema, error) {
	var (
		schema               mergeSchema
		issues, pullRequests bool
	)
	if err := tx.QueryRow(ctx, `select to_regclass('issues') is not null, to_regclass('pull_requests') is not null,
		exists (select 1 from pg_attribute where attrelid = to_regclass('issues') and attname = 'merge_number' and attnum > 0 and not attisdropped),
		exists (select 1 from pg_attribute where attrelid = to_regclass('pull_requests') and attname = 'merged_into_issue_base' and attnum > 0 and not attisdropped),
		exists (select 1 from pg_attribute where attrelid = to_regclass('pull_requests') and attname = 'merged_as_own' and attnum > 0 and not attisdropped),
		to_regclass('cleared_pull_requests') is not null, to_regclass('production_checks') is not null,
		exists (select 1 from pg_attribute where attrelid = to_regclass('plan_tasks') and attname = 'branch' and attnum > 0 and not attisdropped),
		exists (select 1 from pg_attribute where attrelid = to_regclass('cleared_pull_requests') and attname = 'retired_task' and attnum > 0 and not attisdropped),
		exists (select 1 from pg_attribute where attrelid = to_regclass('plan_tasks') and attname = 'branch_allocation' and attnum > 0 and not attisdropped)
			and exists (select 1 from pg_attribute where attrelid = to_regclass('task_ref_starts') and attname = 'written' and attnum > 0 and not attisdropped),
		exists (select 1 from pg_attribute where attrelid = to_regclass('plan_tasks') and attname = 'skips_merge' and attnum > 0 and not attisdropped),
		(select count(*) = 2 from pg_attribute where attrelid = to_regclass('plan_tasks')
			and attname in ('owner', 'part_of') and attnum > 0 and not attisdropped),
		(select count(*) = 4 from pg_attribute where attrelid = to_regclass('sub_workflows')
			and attname in ('issue', 'generation', 'task', 'view') and attnum > 0 and not attisdropped)`).
		Scan(&issues, &pullRequests, &schema.snapshot, &schema.intoIssueBase, &schema.mergedAsOwn, &schema.cleared, &schema.checks,
			&schema.taskBranches, &schema.retiredTask, &schema.taskRefStarts, &schema.taskWork, &schema.subOwnerTasks, &schema.boundWork); err != nil {
		return mergeSchema{}, fmt.Errorf("read the record's catalog: %w", err)
	}
	if !issues || !pullRequests {
		return mergeSchema{}, fmt.Errorf("read the record's catalog: it shows no issues or pull_requests table, so the database holds no record")
	}
	return schema, nil
}

// textOf is a nullable column's text, empty for null.
func textOf(text *string) string {
	if text == nil {
		return ""
	}
	return *text
}
