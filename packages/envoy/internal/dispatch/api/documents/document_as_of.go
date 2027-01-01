package documents

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func ApprovalsAtTheCut(ctx context.Context, artifacts []model.Artifact) {
	if _, atCut := asof.CutFrom(ctx); !atCut {
		return
	}
	at := asof.ElementsOf("")
	for index := range artifacts {
		documentkit.ApprovalAtTheCut(ctx, artifacts[index].Approval, at(index))
	}
}
