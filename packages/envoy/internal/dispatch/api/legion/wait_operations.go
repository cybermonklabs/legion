package legion

import (
	"context"
	"net/http"

	legionops "github.com/sjawhar/envoy/dispatchops/legion"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// WaitOperations binds the declaration of a wait to a handler that runs on the server that server answers.
// A worker's own declaration keeps its first answer under the wait's ID, so its key has no row of its own.
func WaitOperations(server func() *core.Server) []routing.Binding {
	s := func() *Server { return &Server{Server: server()} }
	targetOf := func(ctx context.Context, request *routing.Request) waitTarget {
		return waitTarget{
			issue: request.PathValue("key"), id: request.PathValue("id"), body: request.Raw,
			writer: func() (core.IssueWriter, error) { return core.WriterOf(request.Callers, nil) },
			key: func() (core.ParsedRequestKey, bool, error) {
				return core.RequestKeyHeader((&http.Request{Header: request.Headers}).WithContext(ctx))
			},
		}
	}
	taskWaitOf := func(request *routing.Request) *report.TaskWaitDeclaration {
		var body legionops.WaitDeclaration
		if err := routing.ReadJSON(request.Raw, &body); err != nil {
			return nil
		}
		return body.TaskWait
	}
	worker := func(ctx context.Context, request *routing.Request) bool {
		return workerDeclares(taskWaitOf(request), targetOf(ctx, request).writer)
	}
	declare := func(ctx context.Context, in *legionops.DeclareWaitInput) (*legionops.DeclareWaitAnswer, error) {
		request, _ := routing.RequestOf(ctx)
		answer, err := s().declareWait(ctx, targetOf(ctx, request), workflowWaitRequest(in.Body))
		answer.echoKey(request.Writer())
		if err != nil {
			return nil, err
		}
		wait, err := answer.body()
		if err != nil {
			return nil, err
		}
		return &legionops.DeclareWaitAnswer{Body: wait}, nil
	}
	repeat := func(ctx context.Context, request *routing.Request, _, id, _ string) (routing.Recovered, bool, error) {
		answer, err := s().repeatWorkerTaskWait(ctx, targetOf(ctx, request), id, *taskWaitOf(request))
		if err != nil || answer.reply == nil {
			return routing.Recovered{}, false, err
		}
		wait, err := answer.body()
		return routing.Recovered{Body: wait}, err == nil, err
	}
	return []routing.Binding{routing.Bind(legionops.DeclareWait, declare, routing.Hooks{
		Project: func(ctx context.Context, path routing.PathValues) (string, bool, error) {
			return core.IssueProject(ctx, server().Database(), path.PathValue("key"))
		},
		AuthorizeBeforeRun: func(ctx context.Context, request *routing.Request) error {
			return s().checkWorkerWaitBeforeRun(ctx, targetOf(ctx, request), taskWaitOf(request))
		},
		AuthorizeRequestKey: func(ctx context.Context, request *routing.Request) error {
			return refuseWorkerWaitInvocation(request.Headers, func() bool { return worker(ctx, request) })
		},
		KeepsDecision: func(ctx context.Context, request *routing.Request, _, key string) (bool, error) {
			return s().keepsWorkerWaitReply(ctx, request.PathValue("key"), request.PathValue("id"), key)
		},
		KeyedFor: func(ctx context.Context, request *routing.Request) (routing.KeyedRule, bool) {
			return routing.KeyedRule{Unkeyed: true, KeyedInInvocation: true, BeforeClaim: repeat}, worker(ctx, request)
		},
	})}
}
