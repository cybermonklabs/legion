package core

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func leaveOutAskWording(ctx context.Context, place string, trees bool) {
	LeaveOut(ctx, place+"/question", place+"/options", place+"/multiple", place+"/urgency")
	if trees {
		LeaveOut(ctx, place+"/question_tree")
	}
}

func LeaveOutRouteReach(ctx context.Context, route *string, place string) {
	if route != nil {
		LeaveOut(ctx, place+"/route_status", place+"/route_holder", place+"/route_status_reason")
	}
}

func queueListedAsksAtTheCut(ctx context.Context, b *pgx.Batch, ids []string, trees bool) func([]*model.Ask) {
	apply := QueueAsksAtTheCut(ctx, b, ids, trees)
	if apply == nil {
		return func([]*model.Ask) {}
	}
	at := ElementsOf("")
	return func(asks []*model.Ask) {
		for index, ask := range asks {
			apply(ask, at(index))
		}
	}
}

func QueueAsksAtTheCut(ctx context.Context, b *pgx.Batch, ids []string, trees bool) func(*model.Ask, string) bool {
	cut, atCut := asof.CutFrom(ctx)
	if !atCut {
		return nil
	}
	var wording, blocks map[string]bool
	queueIDsAtTheCut(b, asof.AsksWordingUnknownStatement, ids, cut, &wording)
	queueIDsAtTheCut(b, asof.AskAnchorBlocksNotGivenStatement, ids, cut, &blocks)
	leaveOutWaitingOn := queuePastWaitingOn(ctx, b, ids)
	return func(ask *model.Ask, at string) bool {
		leaveOutWaitingOn(ask, at)
		undatedBlock := anchorNamesNoBlock(ask.Anchor) && blocks[ask.ID]
		applyAskFieldsAtTheCut(ctx, ask, at, trees, wording[ask.ID], undatedBlock)
		return undatedBlock
	}
}

func LeaveOutInboxEntryAtTheCut(ctx context.Context, gate []displaymodel.ApprovalGateLine, place string) {
	LeaveOut(ctx, place+"/snoozed_until")
	ApprovalGateAtTheCut(ctx, gate, place)
}
