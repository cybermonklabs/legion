package core

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

func LeaveOutInboxEntryAtTheCut(ctx context.Context, gate []displaymodel.ApprovalGateLine, place string) {
	asof.LeaveOut(ctx, place+"/snoozed_until")
	ApprovalGateAtTheCut(ctx, gate, place)
}
