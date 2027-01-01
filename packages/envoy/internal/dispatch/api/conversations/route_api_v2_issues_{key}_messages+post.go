package conversations

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
	"net/http"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/messages", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Description: "Post a message on an issue, a bearer naming its session in actor. " +
			issuekit.ProjectNamesDescription + issuekit.LimitedLinkMentionDescription +
			"A reply names the message of this issue it answers in in_reply_to and " +
			"one block of it in in_reply_to_block; target (role:<name> or session:<id>) with delivery (btw, aside or " +
			"steer) delivers it, and a person's reply that names no target is delivered as its thread was; urgency is " +
			"low, med, high or blocking. A closed issue takes it; a reply to a deleted message is 409 POST_DELETED, a " +
			"withdrawn post taking no new text. Answers 201 the message with a targeted one's first " +
			"attempt as the relay settled it within a second, or pending, with advice beside it; a repeat under its " +
			"Idempotency-Key answers the message as it stands. 400 INVALID_MESSAGE or MESSAGE_INPUT for a message it refuses, 404 " +
			"ISSUE_NOT_FOUND. " + core.ReplyQuoteDescription("in_reply_to_block", "INVALID_MESSAGE"),
		Recovery: core.RecoverableWrite[core.MessageRecovery]{Write: (&Server{Server: s}).createIssueMessageV2, Replay: (&Server{Server: s}).replayIssueMessage}.On(s),
		Resource: "messages", Kind: routing.KindCollection, Key: "{id}",
		Body:       routing.RequestBody{Kind: routing.BodyJSON, Type: core.CreateMessageInput{}},
		Shape:      core.RouteShape{Status: http.StatusCreated, Response: issueMessageResponse{}, Advice: displaymodel.WriteAdvice{}},
		Delegation: routing.DelegationIssueMessage,
		Scope:      routing.ScopeProject, ProjectOf: routing.ProjectPathIssue,
		Refusals: MessageWriteRefusals(documentkit.IssueMissingRefusal, core.OwnerBusyRefusal, RecoveryUnreadableRefusal),
	}
})
