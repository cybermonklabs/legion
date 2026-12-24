package api

import (
	"context"
	"errors"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func newCloseBasisRefresh(broker *events.Broker, attributor *delivery.Attributor, rule ParentStatusRule) delivery.CloseBasisRefresh {
	s := &server{deps: Deps{Events: broker, Attributor: attributor, ParentStatusRule: rule}}
	return s.captureCloseBasis
}

func wireVerificationCloseBasis(documents docs.API, refresh delivery.CloseBasisRefresh) {
	documents.SetVerificationRefresh(docs.VerificationRefresh{
		QueueTarget: queueVerificationCloseBasisTarget,
		Refresh:     refresh,
	})
}

func queueVerificationCloseBasisTarget(batch *store.WriteBatch, artifactID string, key *string) {
	batch.Queue("find the verification document's work record", `select artifacts.issue_key from artifacts
		where artifacts.id=$1 and `+verificationRolePredicate+`
		and exists (select from work_records w
			join issue_engine_state issue_state on issue_state.issue_key=w.issue_key
			where w.issue_key=artifacts.issue_key and issue_state.mode='a2')
		and not exists (select from artifact_deletions d where d.artifact_id=artifacts.id and d.deleted_at is not null)`,
		artifactID).QueryRow(func(row pgx.Row) error {
		err := row.Scan(key)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	})
}

func (s *server) captureCloseBasis(ctx context.Context, tx pgx.Tx, key string, actor model.Actor) ([]model.Event, error) {
	var written []model.Event
	ctx = context.WithValue(ctx, engineCommitEventsKey{}, &written)
	err := s.refreshEngineCloseBasis(ctx, tx, key, actor)
	return written, err
}

func (s *server) refreshEngineCloseBasis(ctx context.Context, tx pgx.Tx, key string, actor model.Actor) error {
	var issue engineIssue
	var revision int64
	err := tx.QueryRow(ctx, `select `+engineIssueColumns+`, w.record_revision`+issueRowFrom+`
		join work_records w on w.issue_key=i.key
		where i.key=$1 and i.status <> 'done' and issue_state.mode='a2'`, key).
		Scan(&issue.Key, &issue.Project, &issue.Mode, &issue.Custodian, &issue.RunEpoch, &issue.ModeEpoch, &issue.Revision, &revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	basis, err := s.currentEngineCloseBasis(ctx, tx, issue, revision)
	if err != nil {
		return err
	}
	return s.persistEngineCloseBasis(ctx, tx, issue, actor, basis, false)
}

func (s *server) closeBasisParents(ctx context.Context, tx pgx.Tx, issue string, proposed *string) (map[string]string, error) {
	chain, err := readRuleChain(ctx, tx, issue)
	if err != nil {
		return nil, err
	}
	if len(chain) > 0 {
		chain = chain[1:]
	}
	if proposed != nil {
		next, err := readRuleChain(ctx, tx, *proposed)
		if err != nil {
			return nil, err
		}
		chain = append(chain, next...)
	}
	parents := make(map[string]string)
	for _, row := range chain {
		if s.deps.ParentStatusRule.holds(row.project) {
			parents[row.key] = row.project
		}
	}
	return parents, nil
}

func (s *server) queueParentCloseBases(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, parents map[string]string, actor model.Actor, appended *[]*model.Event) error {
	if len(parents) == 0 {
		return nil
	}
	return ledger.AfterWrites(func(*store.WriteBatch) error {
		if err := events.LockEngineProjects(ctx, tx, slices.Collect(maps.Values(parents))); err != nil {
			return err
		}
		for _, key := range slices.Sorted(maps.Keys(parents)) {
			written, err := s.captureCloseBasis(ctx, tx, key, actor)
			if err != nil {
				return err
			}
			for _, event := range written {
				*appended = append(*appended, &event)
			}
		}
		return nil
	})
}
