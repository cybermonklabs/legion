package documents

import (
	"context"

	"github.com/sjawhar/envoy/dispatchops/documents"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Operations binds the operations on documents to handlers that run on the server that server answers.
func Operations(server func() *core.Server) []routing.Binding {
	handle := documentHandlers{server}
	return []routing.Binding{
		routing.Bind(documents.SpecForm, handle.specForm, routing.Hooks{ID: core.DocumentIDHook(server)}),
	}
}

type documentHandlers struct{ server func() *core.Server }

func (h documentHandlers) specForm(ctx context.Context, in *documents.SpecFormInput) (*documents.SpecFormAnswer, error) {
	s := &Server{Server: h.server()}
	artifact, err := s.specFormDocument(ctx, in.ID, apicode.InvalidInput)
	if err != nil {
		return nil, err
	}
	answer, err := s.readSpecForm(ctx, artifact, in.Version.Value)
	if err != nil {
		return nil, err
	}
	return &documents.SpecFormAnswer{Body: answer}, nil
}
