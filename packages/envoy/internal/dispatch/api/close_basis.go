package api

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

type engineCloseBasis struct {
	RecordRevision      int64
	VerificationVersion *int64
	Unmet               []engineevent.EngineCloseCondition
}

func (b *engineCloseBasis) miss(condition, ref string) {
	b.Unmet = append(b.Unmet, engineevent.EngineCloseCondition{Condition: condition, Ref: ref})
}

type closeMerge struct{ repo, commit, branch string }

type closeDeliverySet struct {
	engineevent.EngineWorkDeliverySet
	documentCheck string
}

func (s *server) currentEngineCloseBasis(ctx context.Context, tx pgx.Tx, issue engineIssue, recordRevision int64) (engineCloseBasis, error) {
	return s.engineCloseBasisWithPlacement(ctx, tx, issue, recordRevision, nil)
}

func (s *server) engineCloseBasisWithPlacement(ctx context.Context, tx pgx.Tx, issue engineIssue, recordRevision int64, placement *closeCheckPlacement) (engineCloseBasis, error) {
	children, err := s.engineOpenChildren(ctx, tx, issue)
	if err != nil {
		return engineCloseBasis{}, err
	}
	return s.engineCloseBasisForChildren(ctx, tx, issue, recordRevision, placement, children)
}

func (s *server) engineOpenChildren(ctx context.Context, tx pgx.Tx, issue engineIssue) ([]parentStatusConflictIssue, error) {
	if !s.deps.ParentStatusRule.holds(issue.Project) {
		return nil, nil
	}
	rows, err := readRuleSubtrees(ctx, tx, []string{issue.Key})
	if err != nil {
		return nil, err
	}
	return openBelow(issue.Key, childrenOf(rows)), nil
}

func (s *server) engineCloseBasisForChildren(ctx context.Context, tx pgx.Tx, issue engineIssue, recordRevision int64, placement *closeCheckPlacement, children []parentStatusConflictIssue) (engineCloseBasis, error) {
	basis := engineCloseBasis{RecordRevision: recordRevision, Unmet: []engineevent.EngineCloseCondition{}}
	audience := access.Credential{Listed: []string{issue.Project}}
	basis.Unmet = append(basis.Unmet, openChildItems(children, func(child parentStatusConflictIssue) bool {
		return access.CredentialCovers(audience, child.project, child.private)
	})...)
	artifact, held, err := s.verificationDocument(ctx, tx, issue.Key, "")
	if err != nil {
		return basis, err
	}
	var reviewID string
	var latest int
	if held {
		review, err := docs.NewestReview(ctx, tx, artifact.ID)
		if err != nil {
			return basis, err
		}
		if review != nil {
			reviewID = review.ID
		}
		if err := tx.QueryRow(ctx, `select coalesce(max(number),0) from artifact_versions where artifact_id=$1`, artifact.ID).Scan(&latest); err != nil {
			return basis, err
		}
		if review != nil && review.State == "approved" && review.Version == latest {
			basis.VerificationVersion = new(int64(latest))
		}
	}
	set, invalidated, present, err := readCloseDeliverySet(ctx, tx, issue.Key)
	if err != nil {
		return basis, err
	}
	validKind := set.Delivers == "no_repository_change" || set.Delivers == "repository" && len(set.PullRequests) != 0
	reviewMoved := placement != nil && (placement.artifactID != artifact.ID || placement.reviewID != reviewID || placement.version != latest)
	if !present || invalidated || !validKind || reviewMoved || basis.VerificationVersion == nil || set.VerificationVersion != *basis.VerificationVersion {
		basis.miss("delivery_set", issue.Key)
	}
	merges, err := readCloseMerges(ctx, tx, issue.Key, set.PullRequests)
	if err != nil {
		return basis, err
	}
	for i, merge := range merges {
		if merge.commit == "" {
			member := set.PullRequests[i]
			basis.miss("delivery", fmt.Sprintf("%s#%d", member.Repo, member.Number))
		}
	}
	if err := readOpenCloseDefects(ctx, tx, issue.Key, &basis); err != nil {
		return basis, err
	}
	rows, err := tx.Query(ctx, `select request_id::text, state from work_session_requests
		where issue_key=$1 and run_epoch=$2 and mode_epoch=$3 and post_plan_role is distinct from 'retro' order by request_id`, issue.Key, issue.RunEpoch, issue.ModeEpoch)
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
	err = s.checkEngineCloseBasis(ctx, tx, artifact, issue.Key, latest, reviewID, set, merges, placement, &basis)
	return basis, err
}

func openChildItems(children []parentStatusConflictIssue, visible func(parentStatusConflictIssue) bool) []engineevent.EngineCloseCondition {
	var items []engineevent.EngineCloseCondition
	for _, child := range children {
		if visible(child) {
			items = append(items, engineevent.EngineCloseCondition{Condition: "open_child", Ref: child.Key})
		}
	}
	if len(children) != 0 && len(items) == 0 {
		items = append(items, engineevent.EngineCloseCondition{Condition: "open_child", Ref: "hidden"})
	}
	return items
}

func readCloseDeliverySet(ctx context.Context, q queryer, key string) (set closeDeliverySet, invalidated, present bool, err error) {
	err = q.QueryRow(ctx, `select record_revision,verification_version,delivers,pull_requests,invalidated_at_revision is not null
		from work_delivery_sets where issue_key=$1`, key).
		Scan(&set.RecordRevision, &set.VerificationVersion, &set.Delivers, &set.PullRequests, &invalidated)
	if errors.Is(err, pgx.ErrNoRows) {
		return set, false, false, nil
	}
	if err == nil && set.Delivers == "no_repository_change" {
		err = q.QueryRow(ctx, `select coalesce(delivery_check,'') from work_delivery_sets where issue_key=$1`, key).Scan(&set.documentCheck)
	}
	return set, invalidated, err == nil, err
}

func readCloseMerges(ctx context.Context, q queryer, key string, members []engineevent.EngineDeliveryPullRequest) ([]closeMerge, error) {
	merges := make([]closeMerge, len(members))
	for i, member := range members {
		merge := &merges[i]
		merge.repo = strings.ToLower(member.Repo)
		err := q.QueryRow(ctx, `select coalesce(merged_commit,''), base_ref from work_pr_finalized
			where issue_key=$1 and repo=$2 and number=$3 and task_id=$4 and outcome='merged' and protected_base`,
			key, merge.repo, member.Number, member.TaskID).Scan(&merge.commit, &merge.branch)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
	}
	return merges, nil
}

func readOpenCloseDefects(ctx context.Context, q queryer, key string, basis *engineCloseBasis) error {
	rows, err := q.Query(ctx, `select defect_id::text from issue_defects where issue_key=$1 and state='open' order by defect_id`, key)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return err
		}
		basis.miss("defect", id)
	}
	return rows.Err()
}
