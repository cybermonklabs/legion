package core

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
)

func LeaveOutInboxEntryAtTheCut(ctx context.Context, gate []displaymodel.ApprovalGateLine, place string) {
	asof.LeaveOut(ctx, place+"/snoozed_until")
	ApprovalGateAtTheCut(ctx, gate, place)
}
