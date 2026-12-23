package api

import (
	"context"
	"errors"
	"sync"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The delivery hook receives a transaction, not the broker that started it.
// Scope its callback to that database so independent servers in one process do not share readers.
type closeBasisDatabase struct {
	host, name string
	port       uint16
}

func closeBasisDatabaseOf(config *pgx.ConnConfig) closeBasisDatabase {
	return closeBasisDatabase{host: config.Host, name: config.Database, port: config.Port}
}

var closeBasisServers sync.Map

func init() {
	delivery.RegisterFinalizedHook(func(ctx context.Context, tx pgx.Tx, key string, _ engineevent.EngineWorkFinalized) ([]model.Event, error) {
		served, ok := closeBasisServers.Load(closeBasisDatabaseOf(tx.Conn().Config()))
		if !ok {
			return nil, nil
		}
		return served.(*server).captureCloseBasis(ctx, tx, key, model.Actor{Kind: "system", ID: "pull-request-finalization"})
	})
}

func (s *server) registerCloseBasisHooks() {
	if s.deps.Docs != nil {
		s.deps.Docs.SetVerificationRefresh(docs.VerificationRefresh{
			QueueTarget: queueVerificationCloseBasisTarget,
			Refresh:     s.captureCloseBasis,
		})
	}
	if s.deps.Store != nil && s.deps.Store.Pool != nil {
		database := closeBasisDatabaseOf(s.deps.Store.Pool.Config().ConnConfig)
		closeBasisServers.Store(database, s)
		context.AfterFunc(s.lifetime, func() { closeBasisServers.CompareAndDelete(database, s) })
	}
}

func queueVerificationCloseBasisTarget(batch *store.WriteBatch, artifactID string, key *string) {
	batch.Queue("find the verification document's work record", `select artifacts.issue_key from artifacts
		where artifacts.id=$1 and `+verificationRolePredicate+`
		and exists (select from issues i join work_records w on w.issue_key=i.key
			where i.key=artifacts.issue_key and i.mode='a2')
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
	issue, err := scanEngineIssue(tx.QueryRow(ctx, `select `+engineIssueColumns+` from issues where key=$1`, key))
	if err != nil || issue.Mode != "a2" {
		return err
	}
	var revision int64
	err = tx.QueryRow(ctx, `select record_revision from work_records where issue_key=$1`, key).Scan(&revision)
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
