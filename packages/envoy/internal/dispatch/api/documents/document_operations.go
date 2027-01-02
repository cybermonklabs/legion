package documents

import (
	"context"

	"github.com/sjawhar/envoy/dispatchops/documents"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Operations binds the operations on documents to handlers that run on the server that server answers.
func Operations(server func() *core.Server) []routing.Binding {
	handle := documentHandlers{server}
	byID := documentkit.DocumentIDHook(server)
	write := routing.Hooks{ID: byID, Project: func(ctx context.Context, path routing.PathValues) (string, bool, error) {
		s := server()
		return requestkit.Of(s).ProjectOfArtifact(ctx, s.Database(), path)
	}}
	return []routing.Binding{
		routing.Bind(documents.SpecForm, handle.specForm, routing.Hooks{ID: byID}),
		routing.Bind(documents.Rename, handle.rename, write),
		routing.Bind(documents.Remove, handle.remove, write),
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

func (h documentHandlers) rename(ctx context.Context, in *documents.RenameInput) (*documents.ArtifactAnswer, error) {
	s := &Server{Server: h.server()}
	actor, err := conversationkit.CorrectionActorOf(in.Callers(), in.Body.Actor)
	if err != nil {
		return nil, err
	}
	renamed, err := s.renameArtifactTo(ctx, in.ID, actor, in.Body.Name)
	if err != nil {
		return nil, err
	}
	heads, err := documentkit.ReadArtifactHeads(ctx, s.StoreOf(ctx).Pool, []string{renamed.ID})
	if err != nil {
		return nil, err
	}
	request, _ := routing.RequestOf(ctx)
	row, err := s.ArtifactRowV2(ctx, request.Headers, renamed, heads, documentkit.ArtifactV2Include{})
	if err != nil {
		return nil, err
	}
	return &documents.ArtifactAnswer{Body: row}, nil
}

func (h documentHandlers) remove(ctx context.Context, in *documents.RemoveInput) (*struct{}, error) {
	s := &Server{Server: h.server()}
	person, err := in.Callers().Person()
	if err != nil {
		return nil, err
	}
	return nil, s.removeDocument(ctx, in.ID, person.(model.Actor))
}
