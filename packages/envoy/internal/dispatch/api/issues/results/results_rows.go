package results

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

func insertCheckResult(ctx context.Context, tx pgx.Tx, result *displaymodel.CheckResult) error {
	actorJSON, err := core.EncodeJSON(result.Actor)
	if err != nil {
		return err
	}
	return tx.QueryRow(ctx, `
		insert into check_results (
			id, issue_key, check_issue_key, check_artifact_id, check_block_id, check_version,
			check_sha256, role, surface, run, observed, commit_sha, negative_control,
			failed, skipped, excluded, verdict, screenshots, session, actor, event_seq, commit_repo, check_subject, check_program,
			carried_from, ci_absent, created_at, run_branch,
			request_id, attempt_id, ran, check_revision, commit_repository_id
		)
		values ($1::uuid, $2, $3, nullif($4, '')::uuid, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $24, $25, $26, $27, $28, $29, $30, $31, $32,
			nullif($33::bigint, 0))
		returning recorded_at
	`,
		result.ID, result.IssueKey, result.CheckIssueKey, result.CheckArtifactID, result.CheckBlockID,
		result.CheckVersion, result.CheckSHA256, result.Role, result.Surface, result.Run, result.Observed,
		result.CommitSHA, result.NegativeControl, result.Failed, result.Skipped, result.Excluded,
		result.Verdict, result.Screenshots, result.Session, actorJSON, result.EventSeq, result.CommitRepo, result.CheckSubject, result.CheckProgram,
		result.CarriedFrom, result.CIAbsent, result.CreatedAt, result.RunBranch,
		result.RequestID, result.AttemptID, result.Ran, result.CheckRevision, result.CommitRepoID,
	).Scan(&result.RecordedAt)
}
