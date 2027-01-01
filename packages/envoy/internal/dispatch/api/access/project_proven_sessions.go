package access

import (
	"context"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func lockProvenSessions(ctx context.Context, tx pgx.Tx, project string) error {
	lock := store.AdvisoryLock{Key: `hashtext('dispatch-proven-sessions'), hashtext($1)`, Arg: project}
	if err := store.LockAdvisory(ctx, tx, lock); err != nil {
		return fmt.Errorf("lock the proven-sessions setting of %s: %w", project, err)
	}
	return nil
}

func (s *Server) putProjectProvenSessions(w http.ResponseWriter, r *http.Request) {
	var input core.ActorInput
	if !s.DecodeOptionalJSON(w, r, &input) {
		return
	}
	actor, ok := s.RequireActor(w, r, input.Actor)
	if !ok {
		return
	}
	s.setProjectProvenSessions(w, r, actor, true)
}

func (s *Server) deleteProjectProvenSessions(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.SettingsWriter(w, r, nil)
	if !ok {
		return
	}
	s.setProjectProvenSessions(w, r, actor, false)
}

func (s *Server) setProjectProvenSessions(w http.ResponseWriter, r *http.Request, actor model.Actor, on bool) {
	key := r.PathValue("key")
	if err := s.storeProjectProvenSessions(r.Context(), key, actor, on); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	project, err := scanListedProject(s.Deps.Store.Pool.QueryRow(r.Context(), projectRowQuery, key))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, project)
}

func (s *Server) storeProjectProvenSessions(ctx context.Context, key string, actor model.Actor, on bool) error {
	tx, err := s.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) error {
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
	s.Publish(ctx, *event)
	return nil
}

func (s *Server) writeProjectProvenSessions(ctx context.Context, tx pgx.Tx, actor model.Actor, project *model.Project, on bool) (*model.Event, error) {
	read, err := s.LoadProject(ctx, tx, project.Key)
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
	event, err := s.AppendEvent(ctx, tx, model.ProjectUpdated.New(model.Event{ProjectKey: &project.Key}, actor, model.ProjectUpdatedEventPayload{Project: *project}))
	if err != nil {
		return nil, err
	}
	return &event, nil
}
