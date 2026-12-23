package atefake

import (
	"context"

	ateapi "go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/grpc"
)

const crashMethod = "/legion.atefake.Admin/Crash"

// CrashRemote uses the fake-only admin service, not the upstream Control API.
func CrashRemote(ctx context.Context, conn grpc.ClientConnInterface, actor *ateapi.ObjectRef, uid string) (*ateapi.Actor, error) {
	result := new(ateapi.Actor)
	req := &ateapi.DeleteActorRequest{Actor: actor, Options: &ateapi.DeleteOptions{Uid: uid}}
	if err := conn.Invoke(ctx, crashMethod, req, result); err != nil {
		return nil, err
	}
	return result, nil
}

type admin interface {
	Crash(*ateapi.ObjectRef, string) (*ateapi.Actor, error)
}

func registerCrash(g *grpc.Server, s *Server) {
	g.RegisterService(&grpc.ServiceDesc{
		ServiceName: "legion.atefake.Admin", HandlerType: (*admin)(nil),
		Methods: []grpc.MethodDesc{{MethodName: "Crash", Handler: crashHandler}},
	}, s)
}

func crashHandler(s any, ctx context.Context, decode func(any) error, intercept grpc.UnaryServerInterceptor) (any, error) {
	r := new(ateapi.DeleteActorRequest)
	if err := decode(r); err != nil {
		return nil, err
	}
	call := func(_ context.Context, raw any) (any, error) {
		req := raw.(*ateapi.DeleteActorRequest)
		return s.(admin).Crash(req.GetActor(), req.GetOptions().GetUid())
	}
	if intercept == nil {
		return call(ctx, r)
	}
	return intercept(ctx, r, &grpc.UnaryServerInfo{Server: s, FullMethod: crashMethod}, call)
}
