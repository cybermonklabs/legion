package api

import (
	"context"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
			carried_from, ci_absent, created_at, run_branch
		)
		values ($1::uuid, $2, $3, $4::uuid, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $24, $25, $26, $27, $28)
		returning recorded_at
	`,
		result.ID, result.IssueKey, result.CheckIssueKey, result.CheckArtifactID, result.CheckBlockID,
		result.CheckVersion, result.CheckSHA256, result.Role, result.Surface, result.Run, result.Observed,
		result.CommitSHA, result.NegativeControl, result.Failed, result.Skipped, result.Excluded,
		result.Verdict, result.Screenshots, result.Session, actorJSON, result.EventSeq, result.CommitRepo, result.CheckSubject, result.CheckProgram,
		result.CarriedFrom, result.CIAbsent, result.CreatedAt, result.RunBranch,
	).Scan(&result.RecordedAt)
}

type storedCIFallbackAuthority struct{ pool *store.Pool }

func (a storedCIFallbackAuthority) Superseded(ctx context.Context, check *displaymodel.CheckBlock, repo, sha string) (bool, error) {
	state, err := core.ReadCISupersession(ctx, a.pool, check, strings.ToLower(repo), sha)
	return state != core.CiNeverSuperseded, err
}

func (a storedCIFallbackAuthority) Remember(ctx context.Context, check *displaymodel.CheckBlock, repo, sha string, run core.CiSupersedingRun) error {
	return core.MarkCISupersession(ctx, a.pool, check, repo, sha, run)
}
