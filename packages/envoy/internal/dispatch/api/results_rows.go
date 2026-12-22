package api

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

// results_rows.go holds the table of results, check_results: its column list, its one writer
// (insertCheckResult), and the read that loads the results of one Verification document's checks
// (loadCheckResults), in one shape (scanCheckResult).

// checkResultColumns is the column list every check_results read scans, in scanCheckResult's
// order.
const checkResultColumns = `id::text, issue_key, check_issue_key, check_artifact_id::text, check_block_id,
	check_version, check_sha256, role, surface, run, observed, commit_sha, negative_control,
	failed, skipped, excluded, verdict, screenshots, session, actor, created_at, event_seq, commit_repo, request_id, outcome`

// insertCheckResult writes one result's row and fills in the created_at the row takes, which
// the record route answers with: the pointer is the caller's own value, not a copy of it. The row
// keeps the result's verdict as verdictColumns splits it.
func insertCheckResult(ctx context.Context, tx pgx.Tx, result *displaymodel.CheckResult) error {
	actorJSON, err := encodeJSON(result.Actor)
	if err != nil {
		return err
	}
	verdict, outcome := verdictColumns(result.Verdict)
	return tx.QueryRow(ctx, `
		insert into check_results (
			id, issue_key, check_issue_key, check_artifact_id, check_block_id, check_version,
			check_sha256, role, surface, run, observed, commit_sha, negative_control,
			failed, skipped, excluded, verdict, screenshots, session, actor, event_seq, commit_repo, check_subject, check_program,
			request_id, outcome
		)
		values ($1::uuid, $2, $3, $4::uuid, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $24, $25, $26)
		returning created_at
	`,
		result.ID, result.IssueKey, result.CheckIssueKey, result.CheckArtifactID, result.CheckBlockID,
		result.CheckVersion, result.CheckSHA256, result.Role, result.Surface, result.Run, result.Observed,
		result.CommitSHA, result.NegativeControl, result.Failed, result.Skipped, result.Excluded,
		verdict, result.Screenshots, result.Session, actorJSON, result.EventSeq, result.CommitRepo, result.CheckSubject, result.CheckProgram,
		result.RequestID, outcome,
	).Scan(&result.CreatedAt)
}

// verdictColumns is how check_results keeps a result's verdict: a pass or a fail in its verdict
// column with no outcome, and a could_not_run as a fail whose outcome column says could_not_run.
// The column says fail so that a release that reads no outcome, the one a rolling deploy still
// serves beside this one, reads such a result as a fail: it never makes a pass stand there, where
// a verdict it does not know would read as a pass to its live check's reading, which counts every
// verdict but fail as one (liveResultStands). This release reads the outcome back
// (scanCheckResult), so its every surface answers could_not_run and counts it for nothing.
func verdictColumns(verdict string) (column, outcome string) {
	if verdict == verdictCouldNotRun {
		return "fail", verdictCouldNotRun
	}
	return verdict, ""
}

// verdictNotCounted is the not_counted a result's verdict alone gives it: a could_not_run result
// counts for nothing on every read and in the record's own answer (couldNotRunNotCounted), and a
// pass or a fail is judged by what its read compares it with.
func verdictNotCounted(verdict string) string {
	if verdict == verdictCouldNotRun {
		return couldNotRunNotCounted
	}
	return ""
}

// loadCheckResults is every result recorded against the checks of one Verification document,
// from any issue, by the block id of the check each names, newest first within each. One query
// serves the whole document: a Verification document holding twenty checks is one round trip,
// not twenty.
func loadCheckResults(ctx context.Context, q queryer, artifactID string) (map[string][]displaymodel.CheckResult, error) {
	rows, err := q.Query(ctx, `
		select `+checkResultColumns+`
		from check_results
		where check_artifact_id = $1::uuid
		order by check_block_id, created_at desc, id desc
	`, artifactID)
	if err != nil {
		return nil, fmt.Errorf("read the results of document %s: %w", artifactID, err)
	}
	defer rows.Close()
	results := map[string][]displaymodel.CheckResult{}
	for rows.Next() {
		result, err := scanCheckResult(rows)
		if err != nil {
			return nil, fmt.Errorf("read the results of document %s: %w", artifactID, err)
		}
		results[result.CheckBlockID] = append(results[result.CheckBlockID], result)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the results of document %s: %w", artifactID, err)
	}
	return results, nil
}

// scanCheckResult reads one row of checkResultColumns: a row whose outcome says could_not_run
// (verdictColumns) answers that verdict in place of the fail its verdict column keeps, marked as
// counting for nothing (verdictNotCounted) whatever reads it.
func scanCheckResult(row pgx.Row) (displaymodel.CheckResult, error) {
	var result displaymodel.CheckResult
	var actorJSON []byte
	var outcome string
	if err := row.Scan(
		&result.ID, &result.IssueKey, &result.CheckIssueKey, &result.CheckArtifactID, &result.CheckBlockID,
		&result.CheckVersion, &result.CheckSHA256, &result.Role, &result.Surface, &result.Run,
		&result.Observed, &result.CommitSHA, &result.NegativeControl, &result.Failed, &result.Skipped,
		&result.Excluded, &result.Verdict, &result.Screenshots, &result.Session, &actorJSON,
		&result.CreatedAt, &result.EventSeq, &result.CommitRepo, &result.RequestID, &outcome,
	); err != nil {
		return displaymodel.CheckResult{}, err
	}
	if err := json.Unmarshal(actorJSON, &result.Actor); err != nil {
		return displaymodel.CheckResult{}, fmt.Errorf("decode a result's actor: %w", err)
	}
	if outcome != "" {
		result.Verdict = outcome
	}
	result.NotCounted = verdictNotCounted(result.Verdict)
	return result, nil
}
