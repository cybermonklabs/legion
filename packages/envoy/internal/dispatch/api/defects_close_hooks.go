package api

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func lockResultDefectOwners(ctx context.Context, tx pgx.Tx, recording, checked, verdict string) error {
	if verdict != "fail" {
		_, err := lockIssueOwners(ctx, tx, recording, checked)
		return err
	}
	projects, err := lockDefectOwners(ctx, tx, checked, "", recording)
	if err != nil {
		return err
	}
	return events.LockEngineProjects(ctx, tx, projects)
}

func (s *server) captureResultCloseBasis(ctx context.Context, tx pgx.Tx, result displaymodel.CheckResult, actor model.Actor, checkOpen bool) ([]model.Event, error) {
	if checkOpen || result.Verdict != "fail" {
		return s.captureCloseBasis(ctx, tx, result.CheckIssueKey, actor)
	}
	var issue engineIssue
	err := tx.QueryRow(ctx, `select `+engineIssueColumns+` from issues where key=$1 and
		(mode='a2' or exists (select from work_records where issue_key=$1))`, result.CheckIssueKey).
		Scan(&issue.Key, &issue.Project, &issue.Mode, &issue.Custodian, &issue.RunEpoch, &issue.ModeEpoch, &issue.Revision, &issue.Parent, &issue.AuthorityEpoch)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	artifact, held, err := s.verificationDocument(ctx, tx, issue.Key, "")
	if err != nil || !held || artifact.ID != result.CheckArtifactID {
		return nil, err
	}
	review, err := docs.NewestReview(ctx, tx, artifact.ID)
	if err != nil || review == nil || review.State != "approved" {
		return nil, err
	}
	checks, err := readCloseChecks(ctx, tx, artifact, review.Version)
	if err != nil {
		return nil, err
	}
	for _, check := range checks {
		if check.BlockID != result.CheckBlockID || check.Version != result.CheckVersion || check.SHA256 != result.CheckSHA256 {
			continue
		}
		var written []model.Event
		ctx := context.WithValue(ctx, engineCommitEventsKey{}, &written)
		_, err := s.insertDefect(ctx, tx, issue, actor, defectRecord{ID: uuid.NewString(), Check: &result.CheckBlockID,
			Summary: fmt.Sprintf("Check %s failed after close.", result.CheckBlockID), EvidenceLink: "dispatch://result/" + result.ID, State: "open"})
		return written, err
	}
	return nil, nil
}

func (s *server) queueRetainedDefects(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, key string, actor model.Actor, appended *[]*model.Event) error {
	return ledger.AfterWrites(func(*store.WriteBatch) error {
		rows, err := tx.Query(ctx, `select d.defect_id::text from issue_defects d
			where d.issue_key=$1 and d.state='open' and not exists
			(select from work_obligations where kind='defect' and source_id=d.defect_id::text)
			order by d.recorded_at,d.defect_id`, key)
		if err != nil {
			return err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil || len(ids) == 0 {
			return err
		}
		var written []model.Event
		ctx := context.WithValue(ctx, engineCommitEventsKey{}, &written)
		for _, id := range ids {
			if _, err := s.addressDefect(ctx, tx, actor, key, key, id); err != nil {
				return err
			}
		}
		if err := s.refreshEngineCloseBasis(ctx, tx, key, actor); err != nil {
			return err
		}
		for _, event := range written {
			*appended = append(*appended, &event)
		}
		return nil
	})
}
