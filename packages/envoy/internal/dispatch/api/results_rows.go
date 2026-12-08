package api

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// results_rows.go holds check_results' writer and its full and standing-only reads.
// The full scanner also serves the v2 result and retraction routes.

// checkResultColumns is the full column list, in scanCheckResult's order.
const checkResultColumns = `id::text, issue_key, check_issue_key, check_artifact_id::text, check_block_id,
	check_version, check_sha256, role, surface, run, observed, commit_sha, negative_control,
	failed, skipped, excluded, verdict, screenshots, session, actor, created_at, event_seq, commit_repo`

// standingResultColumns keeps every input to comparison and standing, without the evidence
// and authorship fields that a standing-only answer omits.
const standingResultColumns = `id::text, issue_key, check_issue_key, check_artifact_id::text, check_block_id,
	check_version, check_sha256, role, commit_sha, verdict, created_at, event_seq, commit_repo`

// insertCheckResult writes one result's row and fills in the created_at the row takes, which
// the record route answers with: the pointer is the caller's own value, not a copy of it.
func insertCheckResult(ctx context.Context, tx pgx.Tx, result *model.CheckResult) error {
	actorJSON, err := encodeJSON(result.Actor)
	if err != nil {
		return err
	}
	return tx.QueryRow(ctx, `
		insert into check_results (
			id, issue_key, check_issue_key, check_artifact_id, check_block_id, check_version,
			check_sha256, role, surface, run, observed, commit_sha, negative_control,
			failed, skipped, excluded, verdict, screenshots, session, actor, event_seq, commit_repo, check_subject, check_program
		)
		values ($1::uuid, $2, $3, $4::uuid, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $24)
		returning created_at
	`,
		result.ID, result.IssueKey, result.CheckIssueKey, result.CheckArtifactID, result.CheckBlockID,
		result.CheckVersion, result.CheckSHA256, result.Role, result.Surface, result.Run, result.Observed,
		result.CommitSHA, result.NegativeControl, result.Failed, result.Skipped, result.Excluded,
		result.Verdict, result.Screenshots, result.Session, actorJSON, result.EventSeq, result.CommitRepo, result.CheckSubject, result.CheckProgram,
	).Scan(&result.CreatedAt)
}

// loadCheckResults is every result recorded against the checks of one Verification document,
// from any issue, by the block id of the check each names, newest first within each. One round
// trip serves the whole document. With full and a named block, a batch reads that check's evidence
// and its siblings' standing columns alone; without full, every check is standing-only.
func loadCheckResults(ctx context.Context, q queryer, artifactID, block string, full bool) (map[string][]model.CheckResult, error) {
	results := map[string][]model.CheckResult{}
	if full && block != "" {
		batch := &pgx.Batch{}
		batch.Queue(`
			select `+checkResultColumns+`
			from check_results
			where check_artifact_id = $1::uuid and check_block_id = $2
			order by check_block_id, created_at desc, id desc
		`, artifactID, block).Query(func(rows pgx.Rows) error {
			return collectCheckResults(rows, scanCheckResult, results)
		})
		batch.Queue(`
			select `+standingResultColumns+`
			from check_results
			where check_artifact_id = $1::uuid and check_block_id <> $2
			order by check_block_id, created_at desc, id desc
		`, artifactID, block).Query(func(rows pgx.Rows) error {
			return collectCheckResults(rows, scanStandingResult, results)
		})
		if err := q.SendBatch(ctx, batch).Close(); err != nil {
			return nil, fmt.Errorf("read the results of document %s: %w", artifactID, err)
		}
		return results, nil
	}
	columns, scan := standingResultColumns, scanStandingResult
	if full {
		columns, scan = checkResultColumns, scanCheckResult
	}
	rows, err := q.Query(ctx, `
		select `+columns+`
		from check_results
		where check_artifact_id = $1::uuid
		order by check_block_id, created_at desc, id desc
	`, artifactID)
	if err != nil {
		return nil, fmt.Errorf("read the results of document %s: %w", artifactID, err)
	}
	defer rows.Close()
	if err := collectCheckResults(rows, scan, results); err != nil {
		return nil, fmt.Errorf("read the results of document %s: %w", artifactID, err)
	}
	return results, nil
}

// collectCheckResults appends rows in their query order, grouped by the check they name.
func collectCheckResults(rows pgx.Rows, scan func(pgx.Row) (model.CheckResult, error), results map[string][]model.CheckResult) error {
	for rows.Next() {
		result, err := scan(rows)
		if err != nil {
			return err
		}
		results[result.CheckBlockID] = append(results[result.CheckBlockID], result)
	}
	return rows.Err()
}

func scanCheckResult(row pgx.Row) (model.CheckResult, error) {
	var result model.CheckResult
	var actorJSON []byte
	if err := row.Scan(
		&result.ID, &result.IssueKey, &result.CheckIssueKey, &result.CheckArtifactID, &result.CheckBlockID,
		&result.CheckVersion, &result.CheckSHA256, &result.Role, &result.Surface, &result.Run,
		&result.Observed, &result.CommitSHA, &result.NegativeControl, &result.Failed, &result.Skipped,
		&result.Excluded, &result.Verdict, &result.Screenshots, &result.Session, &actorJSON,
		&result.CreatedAt, &result.EventSeq, &result.CommitRepo,
	); err != nil {
		return model.CheckResult{}, err
	}
	if err := json.Unmarshal(actorJSON, &result.Actor); err != nil {
		return model.CheckResult{}, fmt.Errorf("decode a result's actor: %w", err)
	}
	return result, nil
}

// scanStandingResult reads standingResultColumns, including the fields comparison needs that
// standingOf does not serialize.
func scanStandingResult(row pgx.Row) (model.CheckResult, error) {
	var result model.CheckResult
	err := row.Scan(
		&result.ID, &result.IssueKey, &result.CheckIssueKey, &result.CheckArtifactID, &result.CheckBlockID,
		&result.CheckVersion, &result.CheckSHA256, &result.Role, &result.CommitSHA, &result.Verdict,
		&result.CreatedAt, &result.EventSeq, &result.CommitRepo,
	)
	return result, err
}
