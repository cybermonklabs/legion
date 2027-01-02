package documents

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/dispatchops/artifacts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func (h artifactHandlers) nameVersion(ctx context.Context, in *artifacts.NameVersionInput) (*artifacts.NameVersionOutput, error) {
	s := &Server{Server: h.server()}
	pool, err := s.ReadyPool()
	if err != nil {
		return nil, err
	}
	artifact, err := documentkit.LoadLiveArtifactRowByID(ctx, pool, in.ID)
	if err != nil {
		return nil, err
	}
	actor, err := in.Callers().From(in.Body.Actor)
	if err != nil {
		return nil, err
	}
	summary, err := versionSummary(in.Body.Summary)
	if err != nil {
		return nil, err
	}
	sent, _ := routing.RequestOf(ctx)
	r := (&http.Request{Header: sent.Headers}).WithContext(ctx)
	version, err := s.nameVersion(r, artifact, summary, actor.(model.Actor))
	if err != nil {
		return nil, err
	}
	return &artifacts.NameVersionOutput{Body: version}, nil
}
