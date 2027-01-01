package conversations

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/comments/{id}/deliveries", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Description: "Retry delivering one of a comment's mentions: a new attempt in the mode delivery " +
			"names (btw, aside or steer) to the target, one of the comment's mentions, which a comment of several " +
			"mentions must name; another mode, no target on a comment of several mentions, and a target that is none of " +
			"its mentions are 400 MENTION_INPUT. A bearer names its session in actor. Answers 201 the attempt as the " +
			"relay settled it within a second, or pending; a comment with no mentions " +
			"is 404 COMMENT_NOT_FOUND, as is an id no comment has.",
		Handler:  (&Server{Server: s}).createCommentDeliveryV2,
		Resource: "deliveries", Kind: routing.KindCollection, Key: "{attempt}",
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: createCommentDeliveryInput{}},
		Shape: core.RouteShape{Status: http.StatusCreated, Response: model.CommentDelivery{}},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathComment,
		IDs:      V2CommentIDs(),
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, CommentMissingRefusal, conversationkit.MentionInvalidRefusal, core.PostDeletedRefusal},
	}
})
