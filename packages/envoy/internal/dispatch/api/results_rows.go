package api

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// results_rows.go holds the table of results, check_results: its column list, its one writer
// (insertCheckResult), and the read that loads the results of one Verification document's checks
// (loadCheckResults), in one shape (scanCheckResult).

// checkResultColumns is the column list every check_results read scans, in scanCheckResult's
// order.
const checkResultColumns = `id::text, issue_key, check_issue_key, check_artifact_id::text, check_block_id,
	check_version, check_sha256, role, surface, run, observed, commit_sha, negative_control,
	failed, skipped, excluded, verdict, screenshots, session, actor, created_at, event_seq, commit_repo, ci_absent, ci_superseded`

// insertCheckResult writes one result's row and fills in the created_at the row takes, which
// the record route answers with: the pointer is the caller's own value, not a copy of it.
func insertCheckResult(ctx context.Context, tx pgx.Tx, result *displaymodel.CheckResult) error {
	actorJSON, err := encodeJSON(result.Actor)
	if err != nil {
		return err
	}
	return tx.QueryRow(ctx, `
		insert into check_results (
			id, issue_key, check_issue_key, check_artifact_id, check_block_id, check_version,
			check_sha256, role, surface, run, observed, commit_sha, negative_control,
			failed, skipped, excluded, verdict, screenshots, session, actor, event_seq, commit_repo, check_subject, check_program, ci_absent
		)
		values ($1::uuid, $2, $3, $4::uuid, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $24, $25)
		returning created_at
	`,
		result.ID, result.IssueKey, result.CheckIssueKey, result.CheckArtifactID, result.CheckBlockID,
		result.CheckVersion, result.CheckSHA256, result.Role, result.Surface, result.Run, result.Observed,
		result.CommitSHA, result.NegativeControl, result.Failed, result.Skipped, result.Excluded,
		result.Verdict, result.Screenshots, result.Session, actorJSON, result.EventSeq, result.CommitRepo, result.CheckSubject, result.CheckProgram, result.CIAbsent,
	).Scan(&result.CreatedAt)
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

func scanCheckResult(row pgx.Row) (displaymodel.CheckResult, error) {
	var result displaymodel.CheckResult
	var actorJSON []byte
	if err := row.Scan(
		&result.ID, &result.IssueKey, &result.CheckIssueKey, &result.CheckArtifactID, &result.CheckBlockID,
		&result.CheckVersion, &result.CheckSHA256, &result.Role, &result.Surface, &result.Run,
		&result.Observed, &result.CommitSHA, &result.NegativeControl, &result.Failed, &result.Skipped,
		&result.Excluded, &result.Verdict, &result.Screenshots, &result.Session, &actorJSON,
		&result.CreatedAt, &result.EventSeq, &result.CommitRepo, &result.CIAbsent, &result.CISuperseded,
	); err != nil {
		return displaymodel.CheckResult{}, err
	}
	if err := json.Unmarshal(actorJSON, &result.Actor); err != nil {
		return displaymodel.CheckResult{}, fmt.Errorf("decode a result's actor: %w", err)
	}
	return result, nil
}

type ciSupersession int16

const (
	ciNeverSuperseded ciSupersession = iota
	ciSupersededOther
	ciSupersededFailure
)

// Both statements use the same words rule as checkWordsMoved. A digest-only render
// change does not let another agent result replace CI.
const fallbackSupersessionScope = `check_artifact_id = $1::uuid and check_block_id = $2
	and commit_repo = $3 and commit_sha = $4 and (check_version = $5 or check_sha256 = $6)
	and ci_absent`

func readCISupersession(ctx context.Context, q queryer, artifact, block, repo, sha string, version int, digest string) (ciSupersession, error) {
	var state int16
	err := q.QueryRow(ctx, `select coalesce(max(ci_superseded), 0) from check_results where `+fallbackSupersessionScope,
		artifact, block, repo, sha, version, digest).Scan(&state)
	if err != nil {
		return ciNeverSuperseded, fmt.Errorf("read the CI authority of check %s at %s in %s: %w", block, sha, repo, err)
	}
	return ciSupersession(state), nil
}

func markCISupersession(ctx context.Context, pool *store.Pool, artifact, block, repo, sha string, version int, digest string, state ciSupersession) error {
	_, err := pool.Exec(ctx, `with marked as (
		update check_results set ci_superseded = $7 where `+fallbackSupersessionScope+` and ci_superseded = 0
		returning check_issue_key
	)
	select check_states_owe(check_issue_key) from (select distinct check_issue_key from marked) issues`,
		artifact, block, repo, sha, version, digest, int16(state))
	if err != nil {
		return fmt.Errorf("keep the CI authority of check %s at %s in %s: %w", block, sha, repo, err)
	}
	return nil
}
