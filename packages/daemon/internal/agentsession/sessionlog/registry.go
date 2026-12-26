package sessionlog

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

// Children reads parent's children that are not detached, oldest first.
func (l *PG) Children(ctx context.Context, parent uuid.UUID) ([]uuid.UUID, error) {
	var ids []uuid.UUID
	err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		ids = ids[:0]
		rows, err := tx.Query(ctx, pg.Read(`select id from sessions where parent_id = $1 and not detached
			order by created_at, id`, parent))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id uuid.UUID
			if err := rows.Scan(&id); err != nil {
				return err
			}
			ids = append(ids, id)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("sessionlog: children of %s: %w", parent, err)
	}
	return ids, nil
}

// PutAgentDefinition stores body under "sha256:" and the hex SHA-256 of its exact bytes.
func (l *PG) PutAgentDefinition(ctx context.Context, name string, body []byte) (string, error) {
	sum := sha256.Sum256(body)
	digest := "sha256:" + hex.EncodeToString(sum[:])
	err := l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		_, err := tx.Exec(ctx, pg.Write(`insert into agent_definitions (digest, name, body) values ($1, $2, $3)
			on conflict (digest) do nothing`, digest, name, body))
		return err
	})
	if err != nil {
		return "", fmt.Errorf("sessionlog: put agent definition %s: %w", name, err)
	}
	return digest, nil
}

// AgentDefinition reads the definition stored under digest.
func (l *PG) AgentDefinition(ctx context.Context, digest string) (string, []byte, error) {
	var (
		name string
		body []byte
	)
	err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		err := tx.QueryRow(ctx, pg.Read(`select name, body from agent_definitions where digest = $1`, digest)).Scan(&name, &body)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNoDefinition
		}
		return err
	})
	if err != nil {
		return "", nil, fmt.Errorf("sessionlog: agent definition %s: %w", digest, err)
	}
	return name, body, nil
}

func (l *PG) RecordAgentDefinition(ctx context.Context, sid uuid.UUID, epoch int64, origin, digest string) error {
	return l.fencedUpdate(ctx, "record agent definition for", sid, epoch, `definition_origin = $3, definition_digest = $4`, origin, digest)
}

// ExecutorLease is measured by Postgres. A process renews it several times within this window.
const ExecutorLease = 30 * time.Second

func (l *PG) RegisterExecutor(ctx context.Context, r Registration) (uuid.UUID, error) {
	if r.Incarnation == uuid.Nil {
		return uuid.Nil, fmt.Errorf("%w: incarnation must not be nil", ErrBadRegistration)
	}
	if r.Token == "" {
		return uuid.Nil, fmt.Errorf("%w: token must not be empty", ErrBadRegistration)
	}
	var namespace, name, container *string
	if r.Pod != nil {
		if r.Pod.Namespace != "" {
			namespace = &r.Pod.Namespace
		}
		if r.Pod.Name != "" {
			name = &r.Pod.Name
		}
		if r.Pod.Container != "" {
			container = &r.Pod.Container
		}
	}
	var recordDir *uuid.UUID
	if r.RecordDirID != uuid.Nil {
		recordDir = &r.RecordDirID
	}
	reasons := r.EvidenceReasons
	if reasons == nil {
		reasons = []string{}
	}
	var incarnation uuid.UUID
	err := l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		if err := redactBearerErrors(ctx, tx); err != nil {
			return err
		}
		return tx.QueryRow(ctx, pg.Write(`select public.agentsession_register_executor($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`,
			r.ID, r.Incarnation, r.URL, bearerParameter{token: r.Token}, r.HostRef, r.Evidence, reasons, recordDir, namespace, name, container)).Scan(&incarnation)
	})
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) {
			switch pgErr.Code {
			case "P1010":
				return uuid.Nil, fmt.Errorf("%w: %s", ErrIncarnationTaken, pgErr.Message)
			case "P1011":
				return uuid.Nil, fmt.Errorf("%w: %s", ErrBadRegistration, pgErr.Message)
			}
		}
		return uuid.Nil, fmt.Errorf("sessionlog: register executor %s: %w", r.ID, err)
	}
	return incarnation, nil
}

// RenewExecutor renews only the current, still-live incarnation. An expired process cannot
// make itself routable again or renew a replacement's lease.
func (l *PG) RenewExecutor(ctx context.Context, id string, incarnation uuid.UUID) error {
	return l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		var renewed bool
		err := tx.QueryRow(ctx, pg.Write(`select public.agentsession_renew_executor($1, $2)`, id, incarnation)).Scan(&renewed)
		if err == nil && !renewed {
			return ErrNoExecutor
		}
		return err
	})
}

func (l *PG) reapExecutors(ctx context.Context) error {
	return l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		_, err := tx.Exec(ctx, pg.Write(`select public.agentsession_reap_executors()`))
		return err
	})
}

// ResolveExecutor reads executor id's record.
func (l *PG) ResolveExecutor(ctx context.Context, id string) (Executor, error) {
	e := Executor{ID: id}
	err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		err := tx.QueryRow(ctx, pg.Read(`select url, token, incarnation from executors
			where id = $1 and expires_at > clock_timestamp()`, id)).
			Scan(&e.URL, &e.Token, &e.Incarnation)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNoExecutor
		}
		return err
	})
	if err != nil {
		return Executor{}, fmt.Errorf("sessionlog: resolve executor %s: %w", id, err)
	}
	return e, nil
}

// ExecutorIncarnations reads a single registry snapshot of the requested IDs without their tokens.
func (l *PG) ExecutorIncarnations(ctx context.Context, ids []string) (map[string]uuid.UUID, error) {
	rows, err := l.pool.QueryText(ctx, `select id, incarnation from executors
		where id = any($1) and expires_at > clock_timestamp()`, ids)
	if err != nil {
		return nil, fmt.Errorf("sessionlog: read executor incarnations: %w", err)
	}
	defer rows.Close()
	out := make(map[string]uuid.UUID, len(ids))
	for rows.Next() {
		var id string
		var incarnation uuid.UUID
		if err := rows.Scan(&id, &incarnation); err != nil {
			return nil, fmt.Errorf("sessionlog: scan executor incarnation: %w", err)
		}
		out[id] = incarnation
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("sessionlog: read executor incarnations: %w", err)
	}
	return out, nil
}

// RemoveExecutor retires an executor without requiring it to be running or still registered.
func (l *PG) RemoveExecutor(ctx context.Context, id string) error {
	err := l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		_, err := tx.Exec(ctx, pg.Write(`select public.agentsession_remove_executor($1)`, id))
		return err
	})
	if err != nil {
		return fmt.Errorf("sessionlog: remove executor %s: %w", id, err)
	}
	return nil
}
