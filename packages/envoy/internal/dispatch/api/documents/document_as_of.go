package documents

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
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
