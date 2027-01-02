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

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

// Children reads parent's children that are not detached, oldest first.
func (l *PG) Children(ctx context.Context, parent uuid.UUID) ([]uuid.UUID, error) {
	return l.childSessions(ctx, parent, "", false)
}

// Subagents reads a parent's direct children, including detached children shown by ACP, or
// just the child whose creation key matches a completed task call.
func (l *PG) Subagents(ctx context.Context, parent uuid.UUID, callID string) ([]uuid.UUID, error) {
	return l.childSessions(ctx, parent, callID, true)
}

func (l *PG) childSessions(ctx context.Context, parent uuid.UUID, callID string, includeDetached bool) ([]uuid.UUID, error) {
	var ids []uuid.UUID
	err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		ids = ids[:0]
		rows, err := tx.Query(ctx, pg.Read(`select id from sessions where parent_id = $1
			and ($2 = '' or create_key = $2) and ($3 or not detached)
			order by created_at, id`, parent, callID, includeDetached))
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

// ExecutorLease is measured by Postgres. A process renews it several times within this window.
const ExecutorLease = 30 * time.Second

// RegisterExecutor records e, replacing an earlier record of its id with a fresh incarnation.
func (l *PG) RegisterExecutor(ctx context.Context, e Executor) (uuid.UUID, error) {
	var incarnation uuid.UUID
	err := l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		return tx.QueryRow(ctx, pg.Write(`insert into executors (id, url, token, incarnation, expires_at, workdir)
			values ($1, $2, $3, gen_random_uuid(), clock_timestamp() + $4 * interval '1 second', $5)
			on conflict (id) do update set url = $2, token = $3, incarnation = gen_random_uuid(),
				expires_at = clock_timestamp() + $4 * interval '1 second', workdir = $5
			returning incarnation`, e.ID, e.URL, e.Token, ExecutorLease.Seconds(), e.Workdir)).Scan(&incarnation)
	})
	if err != nil {
		return uuid.Nil, fmt.Errorf("sessionlog: register executor %s: %w", e.ID, err)
	}
	return incarnation, nil
}

// RenewExecutor renews only the current, still-live incarnation. An expired process cannot
// make itself routable again or renew a replacement's lease.
func (l *PG) RenewExecutor(ctx context.Context, id string, incarnation uuid.UUID) error {
	return l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		tag, err := tx.Exec(ctx, pg.Write(`update executors
			set expires_at = clock_timestamp() + $3 * interval '1 second'
			where id = $1 and incarnation = $2 and expires_at > clock_timestamp()`, id, incarnation, ExecutorLease.Seconds()))
		if err == nil && tag.RowsAffected() == 0 {
			return ErrNoExecutor
		}
		return err
	})
}

func (l *PG) reapExecutors(ctx context.Context) error {
	return l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		_, err := tx.Exec(ctx, pg.Write(`delete from executors where expires_at <= clock_timestamp()`))
		return err
	})
}

// ResolveExecutor reads executor id's record.
func (l *PG) ResolveExecutor(ctx context.Context, id string) (Executor, error) {
	e := Executor{ID: id}
	err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		err := tx.QueryRow(ctx, pg.Read(`select url, token, incarnation, workdir from executors
			where id = $1 and expires_at > clock_timestamp()`, id)).
			Scan(&e.URL, &e.Token, &e.Incarnation, &e.Workdir)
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

// ExecutorWorkdir is readable by the gateway's role, unlike ResolveExecutor's bearer token.
func (l *PG) ExecutorWorkdir(ctx context.Context, id string) (string, error) {
	var dir string
	err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		err := tx.QueryRow(ctx, pg.Read(`select workdir from executors where id = $1 and workdir <> ''`, id)).Scan(&dir)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNoExecutor
		}
		return err
	})
	if err != nil {
		return "", fmt.Errorf("sessionlog: resolve workdir of executor %s: %w", id, err)
	}
	return dir, nil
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
		_, err := tx.Exec(ctx, pg.Write(`delete from executors where id = $1`, id))
		return err
	})
	if err != nil {
		return fmt.Errorf("sessionlog: remove executor %s: %w", id, err)
	}
	return nil
}
