package conversations

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const lockSessionHeld = `
	select coalesce(s.held_count, 0), coalesce(s.held_reason, ''), not $2::boolean and exists (
		select from public.projects p
		where p.proven_sessions and (p.key = s.project_key or p.key = any(s.target_project_keys)
			or p.key in (select written.project_key from public.session_projects written where written.session_id = s.id)))
	from public.agent_sessions s
	where s.id = $1
	for no key update of s`

func (s *Server) writeHeldMessages(ctx context.Context, session model.Actor, held core.HeldMessages) error {
	tx, err := s.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var stored core.HeldMessages
	var unproven bool
	err = store.AsOwner(ctx, tx, store.OwnerReadsAccess, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, lockSessionHeld, session.ID, session.Proven).Scan(&stored.Count, &stored.Reason, &unproven)
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return core.Errorf(apicode.SessionUnrecorded, "Dispatch holds no record of the session %s yet, so its held messages were not written; send the report again", session.ID)
	case err != nil:
		return fmt.Errorf("lock the row of the session %s: %w", session.ID, err)
	case unproven:
		return core.Errorf(apicode.ActorSessionMismatch, "a project of the session %s records proven sessions, and this credential does not prove the session: report its held messages with the session's own credential", session.ID)
	case stored == held:
		return nil
	}
	if _, err := tx.Exec(ctx, `update public.agent_sessions set held_count = nullif($2::bigint, 0), held_reason = nullif($3::text, '') where id = $1`,
		session.ID, held.Count, held.Reason); err != nil {
		return fmt.Errorf("write the held messages of the session %s: %w", session.ID, err)
	}
	return tx.Commit(ctx)
}
