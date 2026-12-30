package core

import (
	"cmp"
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const liveSocketReaderWait = 3 * time.Second

func socketReaderContext(ctx context.Context, reader model.Actor) context.Context {
	ctx = model.WithSocketReader(ctx, reader)
	if reader.Viewer == nil {
		return ctx
	}
	viewer := *reader.Viewer
	ctx = withReadViewer(ctx, &LazyViewer{Caller: reader, Viewer: viewer})
	return store.WithViewer(ctx, store.Viewer{
		Sees: viewer.Sees, Person: viewer.Person, Session: viewer.Session, HeldTo: viewer.HeldTo, Open: viewer.Open,
	})
}

func (s *Server) socketReadContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, cmp.Or(s.SocketCheckBound, liveSocketReaderWait))
}

// LiveSocketReader returns the caller of socket with what it sees, and the access epoch in which that was read. The views
// of the socket, its writer and the delivery hub share one read for each epoch.
func (s *Server) LiveSocketReader(ctx context.Context, socket *LiveSocket) (model.Actor, <-chan struct{}, error) {
	ctx, cancel := s.socketReadContext(ctx)
	defer cancel()
	socket.ReadMu.Lock()
	defer socket.ReadMu.Unlock()
	epoch := s.SocketAccess.Epoch()
	caller := socket.Caller
	if socket.Read.Epoch != epoch {
		viewer, err := s.ViewerOf(ctx, caller)
		if err != nil {
			return model.Actor{}, nil, err
		}
		socket.Read = LiveSocketRead{Epoch: epoch, Viewer: &viewer}
	}
	caller.Viewer = socket.Read.Viewer
	return caller, epoch, nil
}

func epochEnded(epoch <-chan struct{}) bool {
	select {
	case <-epoch:
		return true
	default:
		return false
	}
}
