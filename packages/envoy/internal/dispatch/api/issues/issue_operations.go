package issues

import (
	"context"
	"net/http"

	issueops "github.com/sjawhar/envoy/dispatchops/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// IssueOperations binds the operations on issues to handlers that run on the server that server answers.
func IssueOperations(server func() *core.Server) []routing.Binding {
	handle := issueHandlers{server}
	return []routing.Binding{
		routing.Bind(issueops.Create, handle.create, routing.Hooks{AuthorizeStoredSuccess: handle.admitStored}),
	}
}

type issueHandlers struct{ server func() *core.Server }

func (h issueHandlers) create(ctx context.Context, in *issueops.CreateInput) (*issueops.CreateAnswer, error) {
	writer, err := core.IssueWriterOf(in.Callers())
	if err != nil {
		return nil, err
	}
	actor, err := in.Callers().From(in.Body.Actor)
	if err != nil {
		return nil, err
	}
	writer.Actor = actor.(model.Actor)
	created, err := issuekit.Of(h.server()).CreateIssue(ctx, writer, in.Body, nil)
	if err != nil {
		return nil, err
	}
	answer := &issueops.CreateAnswer{Body: displaymodel.WithSuggestions(created.Issue, created.Advice, created.Suggestions)}
	if created.Existing {
		answer.Status = http.StatusOK
	}
	return answer, nil
}

func (h issueHandlers) admitStored(ctx context.Context, request *routing.Request, stored []byte) ([]byte, error) {
	writer, err := core.IssueWriterOf(request.Callers)
	if err != nil {
		return nil, err
	}
	return stored, h.server().AdmitStoredIssue(ctx, writer, stored)
}
