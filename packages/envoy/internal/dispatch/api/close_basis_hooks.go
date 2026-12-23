package api

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func init() {
	// A delivery transaction does not run inside an API handler. It uses the same
	// stored-fact reader and returns the new event for its own after-commit publication.
	reader := &server{deps: Deps{Attributor: delivery.NewAttributor(), Events: events.NewBroker()}}
	delivery.RegisterFinalizedHook(func(ctx context.Context, tx pgx.Tx, key string, _ engineevent.EngineWorkFinalized) ([]model.Event, error) {
		var written []model.Event
		ctx = context.WithValue(ctx, engineCommitEventsKey{}, &written)
		err := reader.refreshEngineCloseBasis(ctx, tx, key, model.Actor{Kind: "system", ID: "pull-request-finalization"})
		return written, err
	})
}

func (s *server) refreshEngineCloseBasis(ctx context.Context, tx pgx.Tx, key string, actor model.Actor) error {
	issue, err := scanEngineIssue(tx.QueryRow(ctx, `select `+engineIssueColumns+` from issues where key=$1`, key))
	if err != nil || issue.Mode != "a2" {
		return err
	}
	var revision int64
	if err := tx.QueryRow(ctx, `select coalesce((select record_revision from work_records where issue_key=$1),0)`, key).Scan(&revision); err != nil {
		return err
	}
	basis, err := s.currentEngineCloseBasis(ctx, tx, issue, revision)
	if err != nil {
		return err
	}
	return s.persistEngineCloseBasis(ctx, tx, issue, actor, basis, false)
}
