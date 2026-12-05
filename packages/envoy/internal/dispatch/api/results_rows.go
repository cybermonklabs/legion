package api

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// results_rows.go holds the table of results, check_results: its column list and the read that
// loads the results of one Verification document's checks (loadCheckResults), in one shape
// (scanCheckResult). Its one writer is writeRecordedResult (results.go), which writes the row in
// the batch that writes the result's node.

// checkResultColumns is the column list every check_results read scans, in scanCheckResult's
// order.
const checkResultColumns = `id::text, issue_key, check_issue_key, check_artifact_id::text, check_block_id,
	check_version, check_sha256, role, surface, run, observed, commit_sha, negative_control,
	failed, skipped, excluded, verdict, screenshots, session, actor, created_at, event_seq, commit_repo`

// loadCheckResults is every result recorded against the checks of one Verification document,
// from any issue, by the block id of the check each names, newest first within each. One query
// serves the whole document: a Verification document holding twenty checks is one round trip,
// not twenty. A document of an issue room keys its results by the room's tree artifact, so the
// rows are read through its room (refs.CheckResultsOfDocumentSQL). A read at a cut reads them
// with no placement of the room's blocks (checkResultsStatementAt).
func loadCheckResults(ctx context.Context, q queryer, artifactID string) (map[string][]model.CheckResult, error) {
	rows, err := q.Query(ctx, checkResultsStatementAt(ctx), artifactID)
	if err != nil {
		return nil, fmt.Errorf("read the results of document %s: %w", artifactID, err)
	}
	defer rows.Close()
	results := map[string][]model.CheckResult{}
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

// checkResultsStatement reads the results of the checks of document $1, newest first by check
// (loadCheckResults); checkResultsAtCutStatement is the statement of a read at a cut, which reads
// every result keyed by the document or by its room at the cut whichever document of the room
// holds its check block (refs.CheckResultsOfDocumentAtCutSQL). Its reader keeps the results of
// the checks of the document's version at the cut alone, by block id (readIssueChecks): a result
// of a check block that version holds is answered though the block stands in another document of
// the room now, or in none, as the check stood in the document at the cut, where the present
// placement would drop it.
var (
	checkResultsStatement      = checkResultsSelecting(refs.CheckResultsOfDocumentSQL("check_results", "$1::uuid"))
	checkResultsAtCutStatement = checkResultsSelecting(refs.CheckResultsOfDocumentAtCutSQL("check_results", "$1::uuid"))
)

// checkResultsSelecting is checkResultsStatement with of, the test that a row is a result of a
// check of the document.
func checkResultsSelecting(of string) string {
	return `
		select ` + checkResultColumns + `
		from check_results
		where ` + of + `
		order by check_block_id, created_at desc, id desc
	`
}

// checkResultsStatementAt is checkResultsStatement, or at the cut ctx carries
// checkResultsAtCutStatement.
func checkResultsStatementAt(ctx context.Context) string {
	if _, atCut := asof.CutFrom(ctx); atCut {
		return checkResultsAtCutStatement
	}
	return checkResultsStatement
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
