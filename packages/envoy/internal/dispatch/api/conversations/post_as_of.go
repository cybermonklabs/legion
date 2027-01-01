package conversations

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

var (
	undatedMessageAttempt = asof.UndatedMessageAttempt()
)

func messagesAtTheCut(ctx context.Context, reads []messageRead, at func(index int) string, trees bool) {
	cut, atCut := asof.CutFrom(ctx)
	if !atCut {
		return
	}
	var places []string
	var blocks []*model.ReplyBlock
	visit := func(place string, message model.Message) {
		if core.DeletedSinceTheCut(message.DeletedAt, cut) {
			asof.LeaveOut(ctx, place+"/body")
		}
		conversationkit.LeaveOutUndatedAttempts(ctx, place, message.Deliveries, func(attempt model.MessageDelivery) string { return attempt.State }, undatedMessageAttempt)
		places, blocks = append(places, place), append(blocks, message.ReplyBlock)
	}
	for index, read := range reads {
		thread := at(index)
		visit(thread+"/message", read.Message.Message)
		replyAt := asof.ElementsOf(thread + "/replies")
		for reply, shaped := range read.Replies {
			visit(replyAt(reply), shaped.Message)
		}
	}
	replyBlocksAtTheCut(ctx, blocks, func(index int) string { return places[index] }, trees)
}

func replyBlocksAtTheCut(ctx context.Context, blocks []*model.ReplyBlock, at func(index int) string, trees bool) {
	for index, block := range blocks {
		conversationkit.ReplyBlockAtTheCut(ctx, block, at(index), trees)
	}
}
