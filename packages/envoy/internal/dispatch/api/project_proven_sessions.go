package api

import (
	"context"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func lockProvenSessions(ctx context.Context, tx pgx.Tx, project string) error {
	if err := store.ExecLockWait(ctx, tx, `select pg_advisory_xact_lock(hashtext('dispatch-proven-sessions'), hashtext($1))`, project); err != nil {
		return fmt.Errorf("lock the proven-sessions setting of %s: %w", project, err)
	}
	return nil
}

func lockProvenSessionsShared(ctx context.Context, tx pgx.Tx, project string) error {
	if err := store.ExecLockWait(ctx, tx, `select pg_advisory_xact_lock_shared(hashtext('dispatch-proven-sessions'), hashtext($1))`, project); err != nil {
		return fmt.Errorf("lock the proven-sessions setting of %s for share: %w", project, err)
	}
	return nil
}

func readProvenSessionsShared(ctx context.Context, tx pgx.Tx, project string) (bool, error) {
	if err := lockProvenSessionsShared(ctx, tx, project); err != nil {
		return false, err
	}
	return readProvenSessions(ctx, tx, project)
}

func readProvenSessions(ctx context.Context, q queryer, project string) (bool, error) {
	var on bool
	if err := q.QueryRow(ctx, `select proven_sessions from projects where key = $1`, project).Scan(&on); err != nil {
		return false, fmt.Errorf("read the proven-sessions setting of %s: %w", project, err)
	}
	return on, nil
}

func (s *server) putProjectProvenSessions(w http.ResponseWriter, r *http.Request) {
	var input actorInput
	if !s.decodeOptionalJSON(w, r, &input) {
		return
	}
	actor, ok := s.requireActor(w, r, input.Actor)
	if !ok {
		return
	}
	s.setProjectProvenSessions(w, r, actor, true)
}

func (s *server) deleteProjectProvenSessions(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.settingsWriter(w, r, nil)
	if !ok {
		return
	}
	s.setProjectProvenSessions(w, r, actor, false)
}

func (s *server) setProjectProvenSessions(w http.ResponseWriter, r *http.Request, actor model.Actor, on bool) {
	key := r.PathValue("key")
	if err := s.storeProjectProvenSessions(r.Context(), key, actor, on); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	project, err := scanListedProject(s.deps.Store.Pool.QueryRow(r.Context(), projectRowQuery, key))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, project)
}

func (s *server) storeProjectProvenSessions(ctx context.Context, key string, actor model.Actor, on bool) error {
	tx, err := s.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := lockProvenSessions(ctx, tx, key); err != nil {
		return err
	}
	project := model.Project{Key: key}
	event, err := s.writeProjectProvenSessions(ctx, tx, actor, &project, on)
	if err != nil || event == nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	s.publish(ctx, *event)
	return nil
}

func (s *server) writeProjectProvenSessions(ctx context.Context, tx pgx.Tx, actor model.Actor, project *model.Project, on bool) (*model.Event, error) {
	if err := store.LockOwner(ctx, tx, store.ProjectOwner(project.Key)); err != nil {
		return nil, err
	}
	read, err := s.loadProject(ctx, tx, project.Key)
	if err != nil {
		return nil, err
	}
	*project = read
	written, err := tx.Exec(ctx, `
		update projects set proven_sessions = $2
		where key = $1 and proven_sessions is distinct from $2
	`, project.Key, on)
	if err != nil {
		return nil, err
	}
	if written.RowsAffected() == 0 {
		return nil, nil
	}
	project.ProvenSessions = on
	event, err := s.appendEvent(ctx, tx, projectOwner(project.Key).event("project.updated", actor, *project))
	if err != nil {
		return nil, err
	}
	return &event, nil
}
