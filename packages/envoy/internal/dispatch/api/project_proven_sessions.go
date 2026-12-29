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
	lock := store.AdvisoryLock{Key: `hashtext('dispatch-proven-sessions'), hashtext($1)`, Arg: project}
	if err := store.LockAdvisory(ctx, tx, lock); err != nil {
		return fmt.Errorf("lock the proven-sessions setting of %s: %w", project, err)
	}
	return nil
}

func lockProvenSessionsShared(ctx context.Context, tx pgx.Tx, project string) error {
	lock := store.AdvisoryLock{Key: `hashtext('dispatch-proven-sessions'), hashtext($1)`, Arg: project}
	if err := store.LockAdvisoryShared(ctx, tx, lock); err != nil {
		return fmt.Errorf("lock the proven-sessions setting of %s for share: %w", project, err)
	}
	return nil
}

func readProvenSessionsShared(ctx context.Context, tx pgx.Tx, project string) (bool, error) {
	if err := lockProvenSessionsShared(ctx, tx, project); err != nil {
		return false, err
	}
	var on bool
	if err := tx.QueryRow(ctx, `select proven_sessions from projects where key = $1`, project).Scan(&on); err != nil {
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
	tx, err := s.beginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := lockProvenSessions(ctx, tx, key); err != nil {
			return err
		}
		return store.LockOwner(ctx, tx, store.ProjectOwner(key))
	})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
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
