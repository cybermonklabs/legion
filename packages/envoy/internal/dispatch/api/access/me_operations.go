package access

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/dispatchops/me"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// MeOperations binds the operations on the caller's own entry to handlers that run on the server that
// server answers.
func MeOperations(server func() *core.Server) []routing.Binding {
	handle := meHandlers{server}
	return []routing.Binding{routing.Bind(me.Read, handle.read, routing.Hooks{})}
}

type meHandlers struct{ server func() *core.Server }

func (h meHandlers) read(ctx context.Context, in *me.ReadInput) (*me.ReadAnswer, error) {
	caller, human, err := in.Callers().Admitted()
	if err != nil {
		return nil, err
	}
	request, _ := routing.RequestOf(ctx)
	who, err := (&Server{Server: h.server()}).whoIs(ctx, request.Headers, caller.(model.Actor), human)
	if err != nil {
		return nil, err
	}
	return &me.ReadAnswer{Body: who}, nil
}

func (s *Server) whoIs(ctx context.Context, sent http.Header, caller model.Actor, human bool) (me.MeV2, error) {
	who := MeOf(&http.Request{Header: sent}, caller, human)
	who.Origins = s.Deps.WhoamiOrigins
	if s.Deps.Store == nil || s.Deps.Store.Pool == nil {
		return who, nil
	}
	viewer, err := s.ViewerAt(ctx, caller)
	if err != nil {
		return me.MeV2{}, core.ViewerReadRefusal(err)
	}
	who.MemberKind = MemberKindOf(viewer, true)
	who.Admin = core.AdminReachesCaller(viewer, caller, human, "", s.Deps.Admins)
	return who, nil
}
