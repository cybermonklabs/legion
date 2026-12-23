package api

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type engineCloseBasis struct {
	RecordRevision      int64
	VerificationVersion *int64
	Unmet               []engineevent.EngineCloseCondition
}

func (b *engineCloseBasis) miss(condition, ref string) {
	b.Unmet = append(b.Unmet, engineevent.EngineCloseCondition{Condition: condition, Ref: ref})
}

type closeMerge struct{ repo, commit string }

func (s *server) currentEngineCloseBasis(ctx context.Context, tx pgx.Tx, issue engineIssue, recordRevision int64) (engineCloseBasis, error) {
	basis := engineCloseBasis{RecordRevision: recordRevision, Unmet: []engineevent.EngineCloseCondition{}}
	artifact, held, err := s.verificationDocument(ctx, tx, issue.Key, "")
	if err != nil {
		return basis, err
	}
	if held {
		review, err := docs.NewestReview(ctx, tx, artifact.ID)
		if err != nil {
			return basis, err
		}
		if review != nil && review.State == "approved" {
			var latest int
			if err := tx.QueryRow(ctx, `select coalesce(max(number),0) from artifact_versions where artifact_id=$1`, artifact.ID).Scan(&latest); err != nil {
				return basis, err
			}
			if review.Version == latest {
				basis.VerificationVersion = new(int64(latest))
			}
		}
	}
	var set engineevent.EngineWorkDeliverySet
	err = tx.QueryRow(ctx, `select record_revision,verification_version,delivers,pull_requests from work_delivery_sets where issue_key=$1`, issue.Key).
		Scan(&set.RecordRevision, &set.VerificationVersion, &set.Delivers, &set.PullRequests)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return basis, err
	}
	if errors.Is(err, pgx.ErrNoRows) || basis.VerificationVersion == nil || set.RecordRevision != recordRevision ||
		set.VerificationVersion != *basis.VerificationVersion || (set.Delivers == "repository" && len(set.PullRequests) == 0) {
		basis.miss("delivery_set", issue.Key)
	}
	var merges []closeMerge
	for _, member := range set.PullRequests {
		var commit string
		err := tx.QueryRow(ctx, `select coalesce(merged_commit,'') from work_pr_finalized
			where issue_key=$1 and repo=$2 and number=$3 and task_id=$4 and outcome='merged' and protected_base`,
			issue.Key, strings.ToLower(member.Repo), member.Number, member.TaskID).Scan(&commit)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return basis, err
		}
		if commit == "" {
			basis.miss("delivery", fmt.Sprintf("%s#%d", member.Repo, member.Number))
		} else {
			merges = append(merges, closeMerge{member.Repo, commit})
		}
	}
	rows, err := tx.Query(ctx, `select request_id::text, state from work_session_requests
		where issue_key=$1 and run_epoch=$2 and mode_epoch=$3 order by request_id`, issue.Key, issue.RunEpoch, issue.ModeEpoch)
	if err != nil {
		return basis, err
	}
	for rows.Next() {
		var request, state string
		if err := rows.Scan(&request, &state); err != nil {
			rows.Close()
			return basis, err
		}
		if workRequestState(state, true) == "open" {
			basis.miss("request", request)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return basis, err
	}
	if !held {
		return basis, nil
	}
	err = s.checkEngineCloseBasis(ctx, tx, issue.Key, artifact, set, merges, &basis)
	return basis, err
}

func (s *server) checkEngineCloseBasis(ctx context.Context, tx pgx.Tx, key string, artifact model.Artifact, set engineevent.EngineWorkDeliverySet, merges []closeMerge, basis *engineCloseBasis) error {
	checks, err := s.checkBlocksOf(ctx, tx, artifact, nil)
	if err != nil {
		return err
	}
	if set.Delivers == "no_repository_change" && len(checks) == 0 {
		basis.miss("delivery", key)
	}
	recorded, err := loadCheckResults(ctx, tx, artifact.ID)
	if err != nil {
		return err
	}
	retracted, err := loadCheckResultRetractions(ctx, tx, artifact.ID)
	if err != nil {
		return err
	}
	var words checkWordsMemo
	var normal []displaymodel.CheckBlock
	for _, check := range checks {
		if check.When != checkWhenAfterMerge || check.CICheck != "" {
			normal = append(normal, check)
			continue
		}
		check.Results = recorded[check.BlockID]
		for i := range check.Results {
			if retraction, ok := retracted[check.Results[i].ID]; ok {
				check.Results[i].Retracted = &retraction
			}
		}
		if err := words.annotate(ctx, tx, &check); err != nil {
			return err
		}
		stands := len(merges) > 0 && len(merges) == len(set.PullRequests)
		for _, merge := range merges {
			for i := range check.Results {
				result := &check.Results[i]
				answer := model.CommitOtherCommit
				if result.CommitSHA == merge.commit && (result.CommitRepo == nil || strings.EqualFold(*result.CommitRepo, merge.repo)) {
					answer = model.CommitAtBasis
				}
				result.CommitStands = &model.ResultCommitStands{Answer: answer}
			}
			if passStandsOf(check, comparison{}).Answer != model.PassStandsYes {
				stands = false
			}
		}
		if !stands {
			basis.miss("after_merge", check.Ref)
		}
	}
	if len(normal) == 0 {
		return nil
	}
	resolved, _, _, err := s.readIssueChecks(ctx, key, noCommitNamed, nil, nil, nil)
	if err != nil {
		return err
	}
	standing := make(map[string]bool, len(resolved.Checks))
	for _, check := range resolved.Checks {
		standing[check.BlockID] = check.PassStands.Answer == model.PassStandsYes
	}
	for _, check := range normal {
		if !standing[check.BlockID] {
			condition := "check"
			if check.When == checkWhenAfterMerge {
				condition = "after_merge"
			}
			basis.miss(condition, check.Ref)
		}
	}
	return nil
}
