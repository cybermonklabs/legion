package checkkit

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

const resultKindCheck = "check"

// NewestResultFirst orders the stored results as they were inserted, and two of one instant by id.
const NewestResultFirst = "coalesce(check_results.recorded_at, check_results.created_at) desc, check_results.id desc"

// ListedResult is one stored result as a row of a list, which names the kind of check that it is of.
type ListedResult struct {
	Kind string `json:"kind" enum:"check"`
	displaymodel.CheckResult
	SupersededBy string `json:"superseded_by,omitempty" description:"The newest later result that replaced this one and was not itself taken back."`
	CheckRemoved *bool  `json:"check_removed,omitempty" description:"Given with include=standing: whether the Verification document no longer holds the check, so this result has no standing."`
}

// ResultsFilter keeps the results of one check, at one commit, or both.
type ResultsFilter struct {
	Check, Commit *string
}

// ListIssueResults reads at most limit of the stored results of the checks of the issue's
// Verification document that the request's viewer sees, and how many of them there are.
func (s *Server) ListIssueResults(ctx context.Context, issue string, filter ResultsFilter, order string, limit int) (rows []ListedResult, total int, err error) {
	err = s.Deps.Store.Pool.InSnapshot(ctx, func(tx pgx.Tx) error {
		ctx, _, err := core.SnapshotViewerOf(ctx, tx)
		if err != nil {
			return err
		}
		if !core.IssueKeySeen(ctx)(issue) {
			return core.IssueNotFoundV2(issue)
		}
		artifact, held, err := s.VerificationDocument(ctx, tx, issue, "")
		if err != nil || !held {
			return err
		}
		where, args := "check_results.check_artifact_id = $1::uuid", []any{artifact.ID}
		for _, kept := range []struct {
			column string
			value  *string
		}{{"check_block_id", filter.Check}, {"commit_sha", filter.Commit}} {
			if kept.value != nil {
				args = append(args, *kept.value)
				where += fmt.Sprintf(" and check_results.%s = $%d", kept.column, len(args))
			}
		}
		seen := where + " and " + access.ProjectClause(access.KeyProjectSQL("check_results.issue_key"), fmt.Sprintf("$%d", len(args)+1))
		where, args = core.HeldStatement(ctx, where, seen, args...)
		if err := tx.QueryRow(ctx, `select count(*) from check_results where `+where, args...).Scan(&total); err != nil {
			return fmt.Errorf("count the results of %s: %w", issue, err)
		}
		if limit == 0 || total == 0 {
			return nil
		}
		if rows, err = readListedResults(ctx, tx, where, order, limit, args); err != nil {
			return fmt.Errorf("list the results of %s: %w", issue, err)
		}
		if err := addReplacements(ctx, tx, rows); err != nil {
			return fmt.Errorf("read what replaced the results of %s: %w", issue, err)
		}
		retracted, err := LoadCheckResultRetractions(ctx, tx, artifact.ID)
		if err != nil {
			return err
		}
		for index := range rows {
			if retraction, held := retracted[rows[index].ID]; held {
				rows[index].Retracted = &retraction
			}
		}
		return nil
	})
	return rows, total, err
}

func readListedResults(ctx context.Context, q core.Queryer, where, order string, limit int, args []any) ([]ListedResult, error) {
	rows, err := q.Query(ctx, fmt.Sprintf("%s where %s order by %s limit $%d", CheckResultSelect, where, order, len(args)+1), append(args, limit)...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (ListedResult, error) {
		result, err := ScanCheckResult(row)
		return ListedResult{Kind: resultKindCheck, CheckResult: result}, err
	})
}

// addReplacements names on each of rows the result that replaced it, and drops from each what it says
// of an earlier result whose issue the request's viewer does not see.
func addReplacements(ctx context.Context, q core.Queryer, rows []ListedResult) error {
	byID, ids := listedByID(rows)
	links, err := q.Query(ctx, `
		select earlier.id::text, earlier.issue_key, later.id::text, later.issue_key,
		       exists (select from check_result_retractions retraction where retraction.result_id = later.id)
		from check_result_supersessions supersession
		join check_results earlier on earlier.id = supersession.earlier_result_id
		join check_results later on later.id = supersession.later_result_id
		where supersession.earlier_result_id = any($1::uuid[]) or supersession.later_result_id = any($1::uuid[])
		order by coalesce(later.recorded_at, later.created_at), later.id
	`, ids)
	if err != nil {
		return err
	}
	seen := core.IssueKeySeen(ctx)
	var earlier, earlierIssue, later, laterIssue string
	var retracted bool
	_, err = pgx.ForEachRow(links, []any{&earlier, &earlierIssue, &later, &laterIssue, &retracted}, func() error {
		if row := byID[earlier]; row != nil && !retracted && seen(laterIssue) {
			row.SupersededBy = later
		}
		if row := byID[later]; row != nil && !seen(earlierIssue) {
			row.Supersession = nil
		}
		return nil
	})
	return err
}

func listedByID(rows []ListedResult) (map[string]*ListedResult, []string) {
	byID, ids := make(map[string]*ListedResult, len(rows)), make([]string, len(rows))
	for index := range rows {
		byID[rows[index].ID], ids[index] = &rows[index], rows[index].ID
	}
	return byID, ids
}

// AddStanding gives each of rows, which are results of the issue's checks, the verdict that the read
// of those checks gives it.
func (s *Server) AddStanding(ctx context.Context, issue string, readOnly bool, rows []ListedResult) error {
	if len(rows) == 0 {
		return nil
	}
	_, ids := listedByID(rows)
	compared := make(map[string]bool, len(ids))
	for _, id := range ids {
		compared[id] = true
	}
	read, _, err := s.ReadIssueChecksView(ctx, issue, NoCommitNamed, readOnly, nil, nil, ResultsView{Compared: compared, QueueWriters: true})
	if err != nil {
		return err
	}
	standing := make(map[string]*displaymodel.CheckResult, len(rows))
	for index := range read.Checks {
		results := read.Checks[index].Results
		for at := range results {
			standing[results[at].ID] = &results[at]
		}
	}
	for index := range rows {
		row := &rows[index]
		stands, held := standing[row.ID]
		removed := !held
		row.CheckRemoved = &removed
		if !held {
			continue
		}
		row.CommitStands, row.CheckWordsMoved, row.NotCounted = stands.CommitStands, stands.CheckWordsMoved, stands.NotCounted
	}
	return nil
}
