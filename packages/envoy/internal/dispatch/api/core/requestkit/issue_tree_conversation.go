package requestkit

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore/conversationnodes"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/issuetree"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

const ConversationView = "conversation"

func ConversationProjection(ctx context.Context) issuetree.ConversationProjection {
	if !core.ViewerHidesRows(ctx) {
		return func(_ model.Actor, text string) string { return text }
	}
	sees := core.ProjectSeen(ctx)
	return func(author model.Actor, text string) string {
		if contracts.IsDispatchStatusCommentActor(author.Kind, author.ID) {
			text, _ = contracts.RedactDispatchStatusComment(text, sees)
		}
		return text
	}
}

var ConversationSettle = []byte(`{"ops":[{"op":"` + conversationnodes.OpSettle + `"}]}`)
