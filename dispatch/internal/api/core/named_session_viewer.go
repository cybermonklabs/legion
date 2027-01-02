package core

import (
	"context"

	"github.com/cybermonklabs/legion/dispatch/internal/access"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/sessionanswers"
)

func (s *Server) NamedSessionViewer(ctx context.Context, caller model.Actor, session string) (viewer model.Viewer, hidden bool, err error) {
	if CredentialProvesSession(caller) {
		return *model.ServerViewer, false, nil
	}
	pool, err := s.ReadyPool()
	if err != nil {
		return model.Viewer{}, false, err
	}
	if NamesDaemonSession(session) {
		if err := s.RefuseNamedConversationSession(ctx, pool, caller, session); err != nil {
			return model.Viewer{}, false, err
		}
	}
	viewer, err = s.ViewerAt(ctx, caller)
	if err != nil || access.SeesEveryRow(viewer) {
		return viewer, false, err
	}
	if caller.Owner != nil {
		own, err := access.SessionOfPerson(ctx, pool, session, model.CanonicalLogin(*caller.Owner))
		if err != nil || own {
			return *model.ServerViewer, false, err
		}
	}
	hidden, err = sessionanswers.OutOfSight(ctx, pool, viewer, session)
	return viewer, hidden, err
}
