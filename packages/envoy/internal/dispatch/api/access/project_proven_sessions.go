package access

import (
	"context"
	"fmt"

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
