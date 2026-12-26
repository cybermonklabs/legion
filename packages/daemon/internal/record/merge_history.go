package record

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

type MergeHistoryClass string

const (
	MergeHistoryAnswered MergeHistoryClass = "ANSWERED"
	MergeHistoryPartial  MergeHistoryClass = "PARTIAL"
	MergeHistoryNone     MergeHistoryClass = "NONE"
)

var MergeHistoryClasses = []MergeHistoryClass{MergeHistoryAnswered, MergeHistoryPartial, MergeHistoryNone}

type MergeEvidencePullRequest struct {
	Repo          string
	Number        int
	State         PullRequestState
	Base          string
	Head          string
	HeadConfirmed bool
	MergeSHA      string
}

type MergeEvidenceCheck struct {
	Repo       string
	Number     int
	MergeSHA   string
	OtherMerge bool
}

type MergeEvidenceClock struct {
	Repo   string
	Number int
}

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

func (e MergeEvidence) Class() MergeHistoryClass {
	switch {
	case e.Snapshot || e.MergedRow || e.MergeOnlyCheck:
		return MergeHistoryAnswered
	case e.OtherRows:
		return MergeHistoryPartial
	}
	return MergeHistoryNone
}

type MergeHistoryRow struct {
	Key             string
	Repo            string
	Evidence        MergeEvidence
	Class           MergeHistoryClass
	Phase           phase.Phase
	Requested       bool
	MissingMetadata bool
}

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

func MergeReadsOf(ctx context.Context, store Store, tx pgx.Tx, issue string) (*PendingMergeRead, MergeHistoryRow, error) {
	pending, err := store.PendingMergeRead(ctx, tx, issue)
	if err != nil {
		return nil, MergeHistoryRow{}, err
	}
	history, err := store.MergeHistoryOf(ctx, tx, issue)
	return pending, history, err
}

func ClosedHistory(issue Issue, pending *PendingMergeRead) bool {
	return pending != nil || issue.Status == DoneStatus
}

func RequestRunsToday(ctx context.Context, store Store, tx pgx.Tx, issue Issue) (bool, error) {
	pending, history, err := MergeReadsOf(ctx, store, tx, issue.Key)
	if err != nil || history.Class == MergeHistoryAnswered {
		return false, err
	}
	return !ClosedHistory(issue, pending), nil
}

func ReentersAtFirstStep(ctx context.Context, store Store, tx pgx.Tx, issue Issue) (bool, error) {
	if StandsAt(issue) != phase.Done || claim.IsTreeRoot(issue.Key, issue.Tree) || OnNextChange(issue) {
		return false, nil
	}
	return RequestRunsToday(ctx, store, tx, issue)
}

func (s *Postgres) MergeHistoryRows(ctx context.Context, tx pgx.Tx, project string, repos []string) ([]MergeHistoryRow, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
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

func mergeHistory(ctx context.Context, tx pgx.Tx, where string, args ...any) ([]MergeHistoryRow, error) {
	schema, err := readMergeSchema(ctx, tx)
	if err != nil {
		return nil, err
	}
	snapshotColumns := "null::integer, null::text, null::text, null::text, null::text, null::timestamptz"
	if schema.snapshot {
		snapshotColumns = "i.merge_number, i.merge_head, i.merge_sha, i.merge_base, i.merge_repo, i.merged_at"
	}
	snapshotHeadConfirmed, pullHeadConfirmed := "false", "false"
	if schema.snapshotHeadConfirmed {
		snapshotHeadConfirmed = "i.merge_head_confirmed"
	}
	if schema.pullHeadConfirmed {
		pullHeadConfirmed = "pr.head_confirmed"
	}
	checkColumns, checkJoin := "null::integer, null::text, null::text, null::boolean", ""
	if schema.checks {
		checkOwn := `(select bool_and(cpr.issue = i.key) from pull_requests cpr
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
	ownFirst := ""
	if schema.mergedAsOwn {
		ownFirst = "pr.merged_as_own desc, "
	}
	rows, err := tx.Query(ctx, `select i.key, i.repo, i.phase, i.dispatch_status, `+snapshotColumns+`, `+snapshotHeadConfirmed+`,
		pr.repo, pr.number, pr.state, pr.base, pr.head_sha, pr.merge_sha, coalesce(pr.head_confirmed, false), `+checkColumns+`, `+clockColumns+`
		from issues i
		left join lateral (
			select pr.repo, pr.number, pr.state, pr.base, pr.head_sha, pr.merge_sha, `+pullHeadConfirmed+` as head_confirmed
			from pull_requests pr
			where pr.issue = i.key and pr.branch = 'legion/' || i.key
				and (coalesce(nullif(i.github_repo, ''), i.repo) = '' or lower(pr.repo) = lower(coalesce(nullif(i.github_repo, ''), i.repo)))
			order by `+ownFirst+`case pr.state when 'closed' then 1 else 0 end,
				coalesce(pr.base = nullif(i.default_branch, ''), false) desc,
				case pr.state when 'closed' then -pr.number else pr.number end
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
			checkOwn                                                         *bool
			snapshotConfirmed, pullConfirmed                                 bool
			mergedAt                                                         *time.Time
			clockRepos                                                       []string
			clockNumbers                                                     []int
		)
		if err := rows.Scan(&row.Key, &row.Repo, &phaseValue, &dispatchStatus, &number, &head, &sha, &base, &repo, &mergedAt, &snapshotConfirmed,
			&prRepo, &prNumber, &prState, &prBase, &prHead, &prMergeSHA, &pullConfirmed, &checkNumber, &checkRepo, &checkSHA, &checkOwn,
			&clockRepos, &clockNumbers); err != nil {
			return nil, err
		}
		var snapshotMerge *Merge
		if number != nil {
			snapshotMerge = &Merge{Number: *number, Head: textOf(head), HeadConfirmed: snapshotConfirmed, SHA: textOf(sha),
				Base: textOf(base), Repo: textOf(repo), MergedAt: utcOrZero(mergedAt)}
		}
		var pullRequest *MergeEvidencePullRequest
		if prNumber != nil {
			pullRequest = &MergeEvidencePullRequest{Repo: textOf(prRepo), Number: *prNumber, State: PullRequestState(textOf(prState)),
				Base: textOf(prBase), Head: textOf(prHead), HeadConfirmed: pullConfirmed, MergeSHA: textOf(prMergeSHA)}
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

func mergeEvidenceOf(snapshot *Merge, pullRequest *MergeEvidencePullRequest, check *MergeEvidenceCheck, clocks []MergeEvidenceClock) MergeEvidence {
	e := MergeEvidence{PullRequest: pullRequest, Check: check, Clocks: clocks, OtherRows: len(clocks) > 0}
	if snapshot != nil {
		e.Snapshot, e.Merge = true, *snapshot
	}
	if pullRequest != nil {
		if pullRequest.State == PullRequestMerged {
			e.MergedRow = true
			if !e.Merge.Merged() {
				e.Merge = Merge{Number: pullRequest.Number, Head: pullRequest.Head, HeadConfirmed: pullRequest.HeadConfirmed,
					SHA: pullRequest.MergeSHA, Base: pullRequest.Base, Repo: pullRequest.Repo}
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

type mergeSchema struct {
	snapshot, mergedAsOwn, cleared, checks   bool
	snapshotHeadConfirmed, pullHeadConfirmed bool
}

func readMergeSchema(ctx context.Context, tx pgx.Tx) (mergeSchema, error) {
	var (
		schema               mergeSchema
		issues, pullRequests bool
	)
	if err := tx.QueryRow(ctx, `select to_regclass('issues') is not null, to_regclass('pull_requests') is not null,
		exists (select 1 from pg_attribute where attrelid = to_regclass('issues') and attname = 'merge_number' and attnum > 0 and not attisdropped),
		exists (select 1 from pg_attribute where attrelid = to_regclass('pull_requests') and attname = 'merged_as_own' and attnum > 0 and not attisdropped),
		to_regclass('cleared_pull_requests') is not null, to_regclass('production_checks') is not null,
		exists (select 1 from pg_attribute where attrelid = to_regclass('issues') and attname = 'merge_head_confirmed' and attnum > 0 and not attisdropped),
		exists (select 1 from pg_attribute where attrelid = to_regclass('pull_requests') and attname = 'head_confirmed' and attnum > 0 and not attisdropped)`).
		Scan(&issues, &pullRequests, &schema.snapshot, &schema.mergedAsOwn, &schema.cleared, &schema.checks,
			&schema.snapshotHeadConfirmed, &schema.pullHeadConfirmed); err != nil {
		return mergeSchema{}, fmt.Errorf("read the record's catalog: %w", err)
	}
	if !issues || !pullRequests {
		return mergeSchema{}, fmt.Errorf("read the record's catalog: it shows no issues or pull_requests table, so the database holds no record")
	}
	return schema, nil
}

func textOf(text *string) string {
	if text == nil {
		return ""
	}
	return *text
}
