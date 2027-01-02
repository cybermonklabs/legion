package sessionlog

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

// pinForkDefinition follows inherited fork prefixes to the session that owns the point.
// A rewind changes retained context, not which definition authorizes the source.
func pinForkDefinition(ctx context.Context, tx pg.Tx, spec *SessionSpec) error {
	source, point := spec.Fork.Session, spec.Fork.Seq
	for {
		var ancestor *uuid.UUID
		var ancestorPoint *int64
		var agent, origin, digest string
		var models []string
		err := tx.QueryRow(ctx, pg.Read(`select agent, definition_origin, agent_digest, agent_models,
			fork_session, fork_seq from sessions where id = $1`, source)).
			Scan(&agent, &origin, &digest, &models, &ancestor, &ancestorPoint)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNoSession
		}
		if err != nil {
			return err
		}
		if ancestor != nil && ancestorPoint != nil && point <= *ancestorPoint {
			source = *ancestor
			continue
		}
		if digest == "" {
			err = tx.QueryRow(ctx, pg.Read(`select e.body #>> '{definition,origin}', e.body #>> '{definition,digest}'
				from checkpoint_index as c join events as e on e.session_id = c.session_id and e.seq = c.seq
				where c.session_id = $1 and c.seq <= $2 and (e.body #>> '{definition,digest}') <> ''
				order by c.seq desc limit 1`, source, point)).Scan(&origin, &digest)
			if errors.Is(err, pgx.ErrNoRows) {
				return fmt.Errorf("fork of %s at %d: %w", source, point, ErrNoDefinition)
			}
			if err != nil {
				return err
			}
		}
		var stored bool
		if err := tx.QueryRow(ctx, pg.Read(`select exists (select 1 from agent_definitions where digest = $1)`, digest)).Scan(&stored); err != nil {
			return err
		}
		if !stored {
			return fmt.Errorf("fork of %s at %d: %w", source, point, ErrNoDefinition)
		}
		spec.Agent, spec.AgentOrigin, spec.AgentDigest, spec.AgentModels = agent, origin, digest, models
		return nil
	}
}
