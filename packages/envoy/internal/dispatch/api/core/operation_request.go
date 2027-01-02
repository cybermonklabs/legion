package core

import (
	"context"
	"errors"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// OperationRequest is the request of a typed operation's handler in the form that a row's handler gets,
// so that one function can serve both. It holds ctx, the headers and the named values of the path, and
// no query and no body: the operation's input holds these.
func OperationRequest(ctx context.Context, path ...string) *http.Request {
	r := (&http.Request{}).WithContext(ctx)
	if request, ok := routing.RequestOf(ctx); ok {
		r.Header = request.Headers
		for _, name := range path {
			r.SetPathValue(name, request.PathValue(name))
		}
	}
	return r
}

// IssueProjectHooks gives the chain the project of an operation whose path names an issue as {key}.
func IssueProjectHooks(server func() *Server) routing.Hooks {
	return routing.Hooks{Project: func(ctx context.Context, path routing.PathValues) (string, bool, error) {
		return IssueProject(ctx, server().Database(), path.PathValue("key"))
	}}
}

// SharedInputRefusal is err with INVALID_INPUT, the code of a wrong input at every new address, in the
// place of the code that an older route has for it.
func SharedInputRefusal(err error) error {
	refused, ok := errors.AsType[*apicode.Refused](err)
	if !ok || refused.Code != apicode.RunReportInput && refused.Code != apicode.InvalidAsk {
		return err
	}
	shared := *refused
	shared.Code = apicode.InvalidInput
	return &shared
}
