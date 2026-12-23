package atefake

import (
	"context"

	ateapi "go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/grpc"
)

const adminService = "legion.atefake.Admin"
const crashMethod = "/" + adminService + "/Crash"
const terminateMethod = "/" + adminService + "/TerminateWorker"

// CrashRemote uses the fake-only admin service, not the upstream Control API.
func CrashRemote(ctx context.Context, conn grpc.ClientConnInterface, actor *ateapi.ObjectRef, uid string) (*ateapi.Actor, error) {
	result := new(ateapi.Actor)
	req := &ateapi.DeleteActorRequest{Actor: actor, Options: &ateapi.DeleteOptions{Uid: uid}}
	if err := conn.Invoke(ctx, crashMethod, req, result); err != nil {
		return nil, err
	}
	return result, nil
}

// TerminateWorkerRemote triggers the fake's worker shutdown hook.
func TerminateWorkerRemote(ctx context.Context, conn grpc.ClientConnInterface, name string) (*ateapi.Worker, error) {
	result := new(ateapi.Worker)
	if err := conn.Invoke(ctx, terminateMethod, &ateapi.ObjectRef{Name: name}, result); err != nil {
		return nil, err
	}
	return result, nil
}

type admin interface {
	Crash(*ateapi.ObjectRef, string) (*ateapi.Actor, error)
	TerminateWorker(string) (*ateapi.Worker, error)
}

func registerAdmin(g *grpc.Server, s *Server) {
	g.RegisterService(&grpc.ServiceDesc{
		ServiceName: adminService, HandlerType: (*admin)(nil),
		Methods: []grpc.MethodDesc{
			{MethodName: "Crash", Handler: adminHandler(crashMethod, func(a admin, req *ateapi.DeleteActorRequest) (any, error) {
				return a.Crash(req.GetActor(), req.GetOptions().GetUid())
			})},
			{MethodName: "TerminateWorker", Handler: adminHandler(terminateMethod, func(a admin, req *ateapi.ObjectRef) (any, error) {
				return a.TerminateWorker(req.GetName())
			})},
		},
	}, s)
}

func adminHandler[T any](method string, invoke func(admin, *T) (any, error)) grpc.MethodHandler {
	return func(s any, ctx context.Context, decode func(any) error, intercept grpc.UnaryServerInterceptor) (any, error) {
		r := new(T)
		if err := decode(r); err != nil {
			return nil, err
		}
		call := func(_ context.Context, raw any) (any, error) {
			return invoke(s.(admin), raw.(*T))
		}
		if intercept == nil {
			return call(ctx, r)
		}
		return intercept(ctx, r, &grpc.UnaryServerInfo{Server: s, FullMethod: method}, call)
	}
}
