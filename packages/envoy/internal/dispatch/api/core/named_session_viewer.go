package core

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/sessionanswers"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *Server) NamedSessionViewer(ctx context.Context, caller model.Actor, session string) (viewer model.Viewer, hidden bool, err error) {
	pool, err := s.ReadyPool()
	if err != nil {
		return model.Viewer{}, false, err
	}
	return s.namedSessionViewer(ctx, pool, caller, session, func() (model.Viewer, error) { return s.ViewerAt(ctx, caller) })
}

// NamedSessionViewerIn is NamedSessionViewer by what tx sees, for a read whose rows and rights come from one snapshot.
func (s *Server) NamedSessionViewerIn(ctx context.Context, tx pgx.Tx, caller model.Actor, session string) (viewer model.Viewer, hidden bool, err error) {
	return s.namedSessionViewer(ctx, tx, caller, session, func() (model.Viewer, error) {
		_, viewer, err := SnapshotViewerOf(ctx, tx)
		return viewer, err
	})
}

func (s *Server) namedSessionViewer(ctx context.Context, q Queryer, caller model.Actor, session string, viewerOf func() (model.Viewer, error)) (viewer model.Viewer, hidden bool, err error) {
	if CredentialProvesSession(caller) {
		return *model.ServerViewer, false, nil
	}
	if NamesDaemonSession(session) {
		if err := s.RefuseNamedConversationSession(ctx, q, caller, session); err != nil {
			return model.Viewer{}, false, err
		}
	}
	viewer, err = viewerOf()
	if err != nil || access.SeesEveryRow(viewer) {
		return viewer, false, err
	}
	if caller.Owner != nil {
		var own bool
		err := store.AsOwnerIn(ctx, q, store.OwnerReadsAccess, func(q store.Queryer) (err error) {
			own, err = access.SessionOfPerson(ctx, q, session, model.CanonicalLogin(*caller.Owner))
			return err
		})
		if err != nil || own {
			return *model.ServerViewer, false, err
		}
	}
	hidden, err = sessionanswers.OutOfSight(ctx, q, viewer, session)
	return viewer, hidden, err
}
