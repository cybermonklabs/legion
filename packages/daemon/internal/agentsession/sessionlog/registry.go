package sessionlog

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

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

// HashToken is the hash an executor's record keeps of the bearer token it accepts: the hex
// SHA-256 of the token.
func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// RegisterExecutor records e, replacing an earlier record of its id.
func (l *PG) RegisterExecutor(ctx context.Context, e Executor) error {
	err := l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		_, err := tx.Exec(ctx, pg.Write(`insert into executors (id, url, token_hash) values ($1, $2, $3)
			on conflict (id) do update set url = excluded.url, token_hash = excluded.token_hash`, e.ID, e.URL, e.TokenHash))
		return err
	})
	if err != nil {
		return fmt.Errorf("sessionlog: register executor %s: %w", e.ID, err)
	}
	return nil
}

// ResolveExecutor reads executor id's record.
func (l *PG) ResolveExecutor(ctx context.Context, id string) (Executor, error) {
	e := Executor{ID: id}
	err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		err := tx.QueryRow(ctx, pg.Read(`select url, token_hash from executors where id = $1`, id)).Scan(&e.URL, &e.TokenHash)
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
