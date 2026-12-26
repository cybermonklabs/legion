package api

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const checkResultSelect = `select id::text, issue_key, check_issue_key, check_artifact_id::text, check_block_id,
	check_version, check_sha256, role, surface, run, observed, commit_sha, negative_control,
	failed, skipped, excluded, verdict, screenshots, session, actor, check_results.created_at, event_seq, commit_repo,
	check_results.recorded_at, run_branch, check_subject, check_program,
	carried_from, ci_absent, ci_superseded, ci_superseding_run_id,
	coalesce(earlier_result_id::text, ''), coalesce(reason, ''), recorded_by,
	coalesce(earlier_context, '{}'::jsonb), coalesce(later_context, '{}'::jsonb),
	coalesce(legacy_branches_attested, false),
	coalesce(check_result_supersessions.created_at, check_results.created_at)
	from check_results left join check_result_supersessions on later_result_id = id`

func insertCheckResult(ctx context.Context, tx pgx.Tx, result *displaymodel.CheckResult) error {
	actorJSON, err := encodeJSON(result.Actor)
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

func loadCheckResults(ctx context.Context, q queryer, artifactID string) (map[string][]displaymodel.CheckResult, error) {
	rows, err := q.Query(ctx, checkResultSelect+`
		where check_artifact_id = $1::uuid
		order by check_block_id, coalesce(check_results.recorded_at, check_results.created_at) desc, id desc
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
	if err := annotateCIAttesters(ctx, q, results); err != nil {
		return nil, err
	}
	return results, nil
}

func scanCheckResult(row pgx.Row) (displaymodel.CheckResult, error) {
	var result displaymodel.CheckResult
	var supersession displaymodel.CheckResultSupersession
	var recordedAt *time.Time
	var actorJSON, supersessionActor []byte
	if err := row.Scan(
		&result.ID, &result.IssueKey, &result.CheckIssueKey, &result.CheckArtifactID, &result.CheckBlockID,
		&result.CheckVersion, &result.CheckSHA256, &result.Role, &result.Surface, &result.Run,
		&result.Observed, &result.CommitSHA, &result.NegativeControl, &result.Failed, &result.Skipped,
		&result.Excluded, &result.Verdict, &result.Screenshots, &result.Session, &actorJSON,
		&result.CreatedAt, &result.EventSeq, &result.CommitRepo,
		&recordedAt, &result.RunBranch, &result.CheckSubject, &result.CheckProgram,
		&result.CarriedFrom, &result.CIAbsent, &result.CISuperseded, &result.CISupersedingRunID,
		&supersession.Supersedes, &supersession.Reason, &supersessionActor,
		&supersession.EarlierContext, &supersession.LaterContext,
		&supersession.LegacyBranchesAttested, &supersession.CreatedAt,
	); err != nil {
		return displaymodel.CheckResult{}, err
	}
	if recordedAt != nil {
		result.RecordedAt = *recordedAt
	}
	if result.RunBranch == "" {
		result.RunBranch = switchedRunBranch(result.Run)
	}
	if err := json.Unmarshal(actorJSON, &result.Actor); err != nil {
		return displaymodel.CheckResult{}, fmt.Errorf("decode a result's actor: %w", err)
	}
	if supersession.Supersedes != "" {
		if err := json.Unmarshal(supersessionActor, &supersession.Actor); err != nil {
			return displaymodel.CheckResult{}, fmt.Errorf("decode a supersession's actor: %w", err)
		}
		result.Supersession = &supersession
	}
	return result, nil
}

type ciSupersession int16

const (
	ciNeverSuperseded ciSupersession = iota
	ciSupersededOther
	ciSupersededFailure
	ciSupersededPass
)

type ciSupersedingRun struct {
	id      int64
	outcome ciSupersession
}

const fallbackCommitScope = `check_artifact_id = $1::uuid and check_block_id = $2
	and commit_repo = $3 and commit_sha = $4 and ci_absent`

const fallbackSupersessionScope = fallbackCommitScope +
	` and (check_version = $5 or check_sha256 = $6 or check_version = any($7::integer[]))`

func equivalentFallbackVersions(ctx context.Context, q queryer, check *displaymodel.CheckBlock, repo, sha string) ([]int32, error) {
	rows, err := q.Query(ctx, `select distinct check_version from check_results where `+fallbackCommitScope+`
		and check_version <> $5 and check_sha256 <> $6`, check.ArtifactID, check.BlockID, repo, sha, check.Version, check.SHA256)
	if err != nil {
		return nil, fmt.Errorf("read fallback versions of check %s at %s in %s: %w", check.BlockID, sha, repo, err)
	}
	versions, err := pgx.CollectRows(rows, pgx.RowTo[int32])
	if err != nil {
		return nil, fmt.Errorf("read fallback versions of check %s at %s in %s: %w", check.BlockID, sha, repo, err)
	}
	var words checkWordsMemo
	matching := versions[:0]
	for _, version := range versions {
		moved, err := words.checkWordsMoved(ctx, q, check, &displaymodel.CheckResult{CheckVersion: int(version)})
		if err != nil {
			return nil, err
		}
		if !moved {
			matching = append(matching, version)
		}
	}
	return matching, nil
}

func readCISupersession(ctx context.Context, q queryer, check *displaymodel.CheckBlock, repo, sha string) (ciSupersession, error) {
	versions, err := equivalentFallbackVersions(ctx, q, check, repo, sha)
	if err != nil {
		return ciNeverSuperseded, err
	}
	var state int16
	err = q.QueryRow(ctx, `select coalesce((
		select ci_superseded from check_results where `+fallbackSupersessionScope+`
		order by ci_superseding_run_id desc, (ci_superseded = 2) desc, ci_superseded desc
		limit 1), 0)`,
		check.ArtifactID, check.BlockID, repo, sha, check.Version, check.SHA256, versions).Scan(&state)
	if err != nil {
		return ciNeverSuperseded, fmt.Errorf("read the CI authority of check %s at %s in %s: %w", check.BlockID, sha, repo, err)
	}
	return ciSupersession(state), nil
}

func markCISupersession(ctx context.Context, pool *store.Pool, check *displaymodel.CheckBlock, repo, sha string, run ciSupersedingRun) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin CI supersession for check %s: %w", check.BlockID, err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	versions, err := equivalentFallbackVersions(ctx, tx, check, repo, sha)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `with marked as (
		update check_results set ci_superseded = $8, ci_superseding_run_id = $9 where `+fallbackSupersessionScope+`
			and ($9 > ci_superseding_run_id or ($9 = ci_superseding_run_id and
				(ci_superseded = 0 or (ci_superseded = 1 and $8 in (2, 3)) or (ci_superseded = 3 and $8 = 2))))
		returning check_issue_key
	)
	select check_states_owe(check_issue_key) from (select distinct check_issue_key from marked) issues`,
		check.ArtifactID, check.BlockID, repo, sha, check.Version, check.SHA256, versions, int16(run.outcome), run.id)
	if err != nil {
		return fmt.Errorf("keep the CI authority of check %s at %s in %s: %w", check.BlockID, sha, repo, err)
	}
	return tx.Commit(ctx)
}
