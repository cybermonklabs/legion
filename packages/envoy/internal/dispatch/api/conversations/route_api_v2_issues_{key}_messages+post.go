package conversations

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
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
		Body: routing.RequestBody{Kind: routing.BodyJSON, Type: core.CreateMessageInput{}},
		Going: goingapi.Declared{Records: map[string]string{"in_reply_to": "GET /issues/{key}/messages", "target": "GET /agents"},
			Prefix: map[string]string{"target": "session:"}, Fills: []string{"target"}, Choices: goingDelivery, Row: "Post a message on",
			Heading: "Message to {target} on {key} · as {delivery}", Count: "Send message", Words: goingMessageWords, Leaves: goingapi.LeavesSent, Lead: "Ask or tell the agent of one issue something, for words that name the agent with its issue, such as the agent on OPS-5, the maintainer of DEMO-3, whoever works on this or a role alone on an issue's page, or that place the message on the issue, such as “on DEMO-3, tell …”", Example: "tell whoever works on this to rebase on main"},
		Shape:      core.RouteShape{Status: http.StatusCreated, Response: issueMessageResponse{}, Advice: displaymodel.WriteAdvice{}},
		Delegation: routing.DelegationIssueMessage,
		Scope:      routing.ScopeProject, ProjectOf: routing.ProjectPathIssue,
		Refusals: MessageWriteRefusals(documentkit.IssueMissingRefusal, core.OwnerBusyRefusal, RecoveryUnreadableRefusal),
	}
})
