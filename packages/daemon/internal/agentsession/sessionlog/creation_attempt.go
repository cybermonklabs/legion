package sessionlog

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

// Root is a root session that its owner created under a key, and the creation attempt the root
// was created with, uuid.Nil where its creation named none. The attempt is written only with the
// root's row and never changes, so a repeated Create under the same key leaves it as the first
// Create stored it.
type Root struct {
	ID              uuid.UUID
	CreationAttempt uuid.UUID
}

// RootByKey reads owner's root under key, the session that Create with that key answers, and
// creates nothing. It answers ErrNoSession when owner has no root under key.
func (l *PG) RootByKey(ctx context.Context, owner event.Actor, key string) (Root, error) {
	if key == "" {
		return Root{}, errors.New("sessionlog: root by key: the key is empty")
	}
	var root Root
	err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		root = Root{}
		var attempt *uuid.UUID
		err := tx.QueryRow(ctx, pg.Read(`select id, creation_attempt from sessions
			where parent_id is null and owner = $1 and create_key = $2`, owner.String(), key)).Scan(&root.ID, &attempt)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNoSession
		}
		if attempt != nil {
			root.CreationAttempt = *attempt
		}
		return err
	})
	if err != nil {
		return Root{}, fmt.Errorf("sessionlog: %s's root under %q: %w", owner, key, err)
	}
	return root, nil
}

// creationAttempt is the value of a root's creation_attempt column, nil for none. Only a root
// with a key takes one: a repeat of its creation finds it by that key.
func creationAttempt(s SessionSpec) (*uuid.UUID, error) {
	if s.CreationAttempt == uuid.Nil {
		return nil, nil
	}
	if s.Parent != nil || s.Key == "" {
		return nil, errors.New("sessionlog: create: only a root with a key takes a creation attempt")
	}
	attempt := s.CreationAttempt
	return &attempt, nil
}
