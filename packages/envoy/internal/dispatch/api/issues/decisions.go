package issues

import (
	"context"
	"errors"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *Server) issueDecisionOf(ctx context.Context, who model.Actor, key, blockID string) (model.Artifact, displaymodel.Decision, error) {
	documents, err := documentkit.Of(s.Server).LoadDocumentReferences(ctx, s.StoreOf(ctx).Pool, core.ArtifactTarget{IssueKey: &key})
	if err != nil {
		return model.Artifact{}, displaymodel.Decision{}, err
	}
	var deleted *model.Artifact
	for index, document := range documents {
		decision, err := issuekit.Of(s.Server).KeptDecision(ctx, s.StoreOf(ctx).Pool, who, document, blockID)
		if refused, ok := errors.AsType[*apicode.Refused](err); ok && refused.Code == apicode.BlockNotFound {
			continue
		}
		if err != nil {
			return model.Artifact{}, displaymodel.Decision{}, err
		}
		if core.ArtifactDeletedError(document) != nil {
			if deleted == nil {
				deleted = &documents[index]
			}
			continue
		}
		return document, decision, nil
	}
	if deleted != nil {
		return *deleted, displaymodel.Decision{}, nil
	}
	return model.Artifact{}, displaymodel.Decision{}, core.Errorf(apicode.BlockNotFound, "issue %s has no document holding a decision %q", key, blockID)
}
