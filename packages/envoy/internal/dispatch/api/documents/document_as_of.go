package documents

import (
	"context"

	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *Server) artifactBlocksAtTheCut(ctx context.Context, artifactID string) ([]model.ArtifactBlock, error) {
	stored, _, digests, err := documentkit.Of(s.Server).VersionAtTheCut(ctx, artifactID, 0, documentkit.BlockDigestsAtTheCutStatement)
	if err != nil {
		return nil, fmt.Errorf("read the version of document %s at the cut: %w", artifactID, err)
	}
	rendered, blocks, err := docs.VersionRenderingBlocks(stored)
	if err != nil {
		return nil, err
	}
	documentkit.BlocksAtTheCut(ctx, rendered, blocks, digests, "")
	return blocks, nil
}

func ApprovalsAtTheCut(ctx context.Context, artifacts []model.Artifact) {
	if _, atCut := asof.CutFrom(ctx); !atCut {
		return
	}
	at := asof.ElementsOf("")
	for index := range artifacts {
		documentkit.ApprovalAtTheCut(ctx, artifacts[index].Approval, at(index))
	}
}
