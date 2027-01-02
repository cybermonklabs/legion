package conversations

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Going: goingapi.Declared{Row: "Retry a mention of", Words: map[string]string{"delivery": "delivery", "target": "recipient"}, Example: "send the mention in that comment again"},

		Method: http.MethodPost, Pattern: "/comments/{id}/deliveries", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Description: "Retry delivering one of a comment's mentions: a new attempt in the mode delivery " +
			"names (btw, aside or steer) to the target, one of the comment's mentions, which a comment of several " +
			"mentions must name; another mode, no target on a comment of several mentions, and a target that is none of " +
			"its mentions are 400 MENTION_INPUT. A bearer names its session in actor. A post of a direct conversation " +
			"is retried by a person, by its session or by the session that wrote it: another session is 403 THREAD_FORBIDDEN. The new attempt has a key of its own, also while an earlier one " +
			"waits, which is settled failed once the new one delivered the comment. Answers 201 the attempt as the relay settled it within a second, or pending." +
			" For a post of a direct conversation with an agent that the caller may not see, it answers the first attempt as it was stored and write_recipients with known false and no item, whatever becomes of the new one. A comment with no " +
			"mentions is 404 COMMENT_NOT_FOUND, as is an id no comment has.",
		Handler:  (&Server{Server: s}).createCommentDeliveryV2,
		Resource: "deliveries", Kind: routing.KindCollection, Key: "{attempt}",
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: createCommentDeliveryInput{}},
		Shape: core.RouteShape{Status: http.StatusCreated, Response: model.CommentDelivery{}},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathComment,
		IDs:      V2CommentIDs(),
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, CommentMissingRefusal, conversationkit.MentionInvalidRefusal, core.PostDeletedRefusal, directThreadOutsideRefusal},
	}
})
