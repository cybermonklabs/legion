package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/controller"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
)

const controllerSelect = `select generation, capability_hash, session, secret_hash, registered_at, plugin_contract
	from controllers where project = $1`

type controllerPublication struct {
	project string
	queue   func(context.Context, pgx.Tx) error
}

func (s *Store) PublishProjectController(project string, queue func(context.Context, pgx.Tx) error) {
	s.controllerPublish.Store(&controllerPublication{project: project, queue: queue})
}

func (s *Store) queueProjectController(ctx context.Context, tx pgx.Tx, project string) error {
	if publish := s.controllerPublish.Load(); publish != nil && project == publish.project {
		return publish.queue(ctx, tx)
	}
	return nil
}

func (s *Store) MintController(ctx context.Context, project string, capabilityHash []byte) (uint64, error) {
	return s.mintController(ctx, project, capabilityHash, nil)
}

func (s *Store) MintControllerThen(ctx context.Context, project string, capabilityHash []byte, onCommit func(generation uint64)) (uint64, error) {
	if onCommit == nil {
		return 0, errors.New("a controller mint needs its commit hook")
	}
	return s.mintController(ctx, project, capabilityHash, onCommit)
}

func (s *Store) mintController(ctx context.Context, project string, capabilityHash []byte, onCommit func(generation uint64)) (uint64, error) {
	var generation uint64
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `insert into controllers (project, capability_hash, generation, publication_revision)
			values ($1, $2, 1, 1)
			on conflict (project) do update set capability_hash = excluded.capability_hash,
				generation = controllers.generation + 1, session = '', secret_hash = null, registered_at = null,
				publication_revision = controllers.publication_revision + 1
			returning generation`, project, capabilityHash).Scan(&generation); err != nil {
			return err
		}
		if onCommit != nil {
			minted := generation
			pg.OnCommit(ctx, func() { onCommit(minted) })
		}
		return s.queueProjectController(ctx, tx, project)
	})
	if err != nil {
		return 0, fmt.Errorf("record the controller capability for %s: %w", project, err)
	}
	return generation, nil
}

func (s *Store) Controller(ctx context.Context, project string) (controller.Record, bool, error) {
	var record controller.Record
	var found bool
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		record, found, err = scanController(tx.QueryRow(ctx, controllerSelect, project), project)
		return err
	})
	return record, found, err
}

func (s *Store) ControllerTx(ctx context.Context, tx pgx.Tx, project string) (controller.Record, bool, error) {
	return scanController(tx.QueryRow(ctx, controllerSelect, project), project)
}

func (s *Store) AdvanceControllerPublication(ctx context.Context, project string) error {
	publish := s.controllerPublish.Load()
	if publish == nil || publish.project != project || publish.queue == nil {
		return fmt.Errorf("controller publication is not configured for %s", project)
	}
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `update controllers set publication_revision = publication_revision + 1
			where project = $1`, project); err != nil {
			return fmt.Errorf("advance the controller publication of %s: %w", project, err)
		}
		return publish.queue(ctx, tx)
	})
}

func ControllerPublication(ctx context.Context, tx pgx.Tx, project string) (session string, revision int64, err error) {
	err = tx.QueryRow(ctx, `select session, publication_revision from controllers where project = $1`, project).
		Scan(&session, &revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", 0, nil
	}
	if err != nil {
		return "", 0, fmt.Errorf("read the controller publication of %s: %w", project, err)
	}
	return session, revision, nil
}

func (s *Store) RegisterController(ctx context.Context, project string, generation uint64, session string, secretHash []byte, at time.Time, pluginContract int) (bool, error) {
	var registered bool
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `update controllers set session = $3, secret_hash = $4, registered_at = $5,
			plugin_contract = $6, publication_revision = publication_revision + 1
			where project = $1 and generation = $2`, project, generation, session, secretHash, at, pluginContract)
		if err != nil {
			return err
		}
		registered = tag.RowsAffected() == 1
		if registered {
			return s.queueProjectController(ctx, tx, project)
		}
		return nil
	})
	if err != nil {
		return false, fmt.Errorf("record the controller registration for %s: %w", project, err)
	}
	return registered, nil
}
func scanController(row pgx.Row, project string) (controller.Record, bool, error) {
	var record controller.Record
	var registeredAt *time.Time
	err := row.Scan(&record.Generation, &record.CapabilityHash, &record.Session, &record.SecretHash, &registeredAt, &record.PluginContract)
	if errors.Is(err, pgx.ErrNoRows) {
		return controller.Record{}, false, nil
	}
	if err != nil {
		return controller.Record{}, false, fmt.Errorf("read the controller record for %s: %w", project, err)
	}
	record.RegisteredAt = orZero(registeredAt)
	return record, true, nil
}
