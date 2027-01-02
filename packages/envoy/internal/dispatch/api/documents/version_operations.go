package documents

import (
	"context"
	"errors"
	"slices"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchops/artifacts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func (h artifactHandlers) version(ctx context.Context, in *artifacts.VersionInput) (*artifacts.VersionAnswer, error) {
	s := &Server{Server: h.server()}
	var shape core.ReadShape
	shape.Flag("download", in.Download)
	shape.List("include", in.Include)
	shape.Flag("task-identities", in.TaskIdentities)
	core.NoteReadShape(ctx, shape)
	artifact, err := documentkit.LoadLiveArtifactRowByID(ctx, s.Deps.Store.Pool, in.ID)
	if err != nil {
		return nil, err
	}
	missing := core.Errorf(apicode.VersionNotFound, "%s has no version %s", artifact.Name, in.Number)
	number, valid := ParseVersionNumber(in.Number)
	if !valid {
		return nil, missing
	}
	request, _ := routing.RequestOf(ctx)
	write, err := s.versionAnswer(ctx, versionRequest{api: core.ApiV2, headers: request.Headers, writer: request.Writer()}, artifact, number, ArtifactVersionOptions{
		Download:       in.Download,
		Blocks:         slices.Contains(in.Include, "blocks"),
		TaskIdentities: in.TaskIdentities,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, missing
	case err != nil:
		return nil, err
	}
	return &artifacts.VersionAnswer{Body: func(huma.Context) { write(request.Writer()) }}, nil
}
