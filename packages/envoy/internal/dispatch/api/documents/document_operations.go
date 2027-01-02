package documents

import (
	"context"
	"errors"

	"github.com/sjawhar/envoy/dispatchops/documents"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// Operations binds the operations on documents to handlers that run on the server that server answers.
func Operations(server func() *core.Server) []routing.Binding {
	handle := documentHandlers{server}
	byID := documentkit.DocumentIDHook(server)
	blockByID := func(ctx context.Context, viewer any, path routing.PathValues, hole, prefix string) (string, error) {
		if hole == "block_id" {
			return requestkit.Of(server()).BlockOfDocument(ctx, viewer.(model.Viewer), path, prefix)
		}
		return byID(ctx, viewer, path, hole, prefix)
	}
	write := routing.Hooks{ID: byID, Project: func(ctx context.Context, path routing.PathValues) (string, bool, error) {
		s := server()
		return requestkit.Of(s).ProjectOfArtifact(ctx, s.Database(), path)
	}}
	return []routing.Binding{
		routing.Bind(documents.SpecForm, handle.specForm, routing.Hooks{ID: byID}),
		routing.Bind(documents.Rename, handle.rename, write),
		routing.Bind(documents.Remove, handle.remove, write),
		routing.Bind(documents.Changes, handle.changes, routing.Hooks{ID: byID}),
		routing.Bind(documents.Block, handle.block, routing.Hooks{ID: blockByID}),
		routing.Bind(documents.Rebuild, handle.rebuild, write),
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

func (h documentHandlers) changes(ctx context.Context, in *documents.ChangesInput) (*documents.ChangesAnswer, error) {
	s := &Server{Server: h.server()}
	artifact, err := s.liveDocument(ctx, in.ID, apicode.InvalidInput)
	if err != nil {
		return nil, err
	}
	from, to := in.VersionFrom, in.VersionTo
	switch {
	case !from.Set || !to.Set:
		return nil, core.Errorf(apicode.InvalidInput, "version_from and version_to name the two versions compared; both are required")
	case from.Value >= to.Value:
		return nil, core.Errorf(apicode.InvalidInput, "version_from (%d) must be below version_to (%d)", from.Value, to.Value)
	}
	changes, err := s.readArtifactChanges(ctx, artifact.ID, from.Value, to.Value, apicode.VersionNotFound, apicode.InvalidInput)
	if err != nil {
		return nil, err
	}
	return &documents.ChangesAnswer{Body: changes}, nil
}

func (h documentHandlers) block(ctx context.Context, in *documents.BlockInput) (*documents.BlockAnswer, error) {
	s := &Server{Server: h.server()}
	artifact, err := s.liveDocument(ctx, in.ID, apicode.InvalidInput)
	if err != nil {
		return nil, err
	}
	path, err := s.Deps.Docs.BlockPath(ctx, artifact.ID, in.BlockID)
	if errors.Is(err, pmdoc.ErrTargetNotFound) {
		return nil, core.Errorf(apicode.BlockNotFound, "the document holds no block %q", in.BlockID)
	}
	if err != nil {
		return nil, err
	}
	return &documents.BlockAnswer{Body: path}, nil
}

func (h documentHandlers) rebuild(ctx context.Context, in *documents.RebuildInput) (*documents.RebuildAnswer, error) {
	s := &Server{Server: h.server()}
	person, err := in.Callers().Person()
	if err != nil {
		return nil, err
	}
	request, _ := routing.RequestOf(ctx)
	report, err := s.rebuildDocument(ctx, request.Headers, in.ID, person.(model.Actor), in.Body)
	if err != nil {
		return nil, err
	}
	return &documents.RebuildAnswer{Body: report}, nil
}
