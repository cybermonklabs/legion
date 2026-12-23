package sessionlog

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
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

type TaskChild struct {
	ID        uuid.UUID
	Agent     string
	Fork      bool
	Delivered bool
}

func (l *PG) TaskChild(ctx context.Context, parent uuid.UUID, callID string) (TaskChild, error) {
	var child TaskChild
	err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		err := tx.QueryRow(ctx, pg.Read(`
			select s.id, s.agent, s.fork_session is not null, exists (
				select 1 from events e where e.session_id = s.id and e.delivery_id = 'task:' || s.id::text
					and e.kind = 'input' and e.author = 'driver' and e.actor = $3 and e.body->>'source' = 'parent')
			from sessions s where s.parent_id = $1 and s.create_key = $2`,
			parent, callID, event.SessionActor(parent).String())).Scan(&child.ID, &child.Agent, &child.Fork, &child.Delivered)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	})
	if err != nil {
		return TaskChild{}, fmt.Errorf("sessionlog: task %s of %s: %w", callID, parent, err)
	}
	return child, nil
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
	err := l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		tag, err := tx.Exec(ctx, pg.Write(`update sessions set definition_origin = $3, definition_digest = $4
			where id = $1 and `+fence("$2", "clock_timestamp()"), sid, epoch, origin, digest))
		if err == nil && tag.RowsAffected() == 0 {
			return missingOr(ctx, tx, sid, ErrFenced)
		}
		return err
	})
	if err != nil {
		return fmt.Errorf("sessionlog: record agent definition for %s at epoch %d: %w", sid, epoch, err)
	}
	return nil
}

// RegisterExecutor records e, replacing an earlier record of its id with a fresh incarnation.
func (l *PG) RegisterExecutor(ctx context.Context, e Executor) (uuid.UUID, error) {
	var incarnation uuid.UUID
	err := l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		return tx.QueryRow(ctx, pg.Write(`insert into executors (id, url, token, incarnation)
			values ($1, $2, $3, gen_random_uuid())
			on conflict (id) do update set url = $2, token = $3, incarnation = gen_random_uuid()
			returning incarnation`, e.ID, e.URL, e.Token)).Scan(&incarnation)
	})
	if err != nil {
		return uuid.Nil, fmt.Errorf("sessionlog: register executor %s: %w", e.ID, err)
	}
	return incarnation, nil
}

// ResolveExecutor reads executor id's record.
func (l *PG) ResolveExecutor(ctx context.Context, id string) (Executor, error) {
	e := Executor{ID: id}
	err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		err := tx.QueryRow(ctx, pg.Read(`select url, token, incarnation from executors where id = $1`, id)).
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
	rows, err := l.pool.QueryText(ctx, `select id, incarnation from executors where id = any($1)`, ids)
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
		_, err := tx.Exec(ctx, pg.Write(`delete from executors where id = $1`, id))
		return err
	})
	if err != nil {
		return fmt.Errorf("sessionlog: remove executor %s: %w", id, err)
	}
	return nil
}
