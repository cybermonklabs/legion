package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/notice-comments", Caller: routing.Caller{Kind: routing.CallerNoticeDaemon}, Versions: routing.OnlyV2, TargetsPathIssue: true,
		Internal: core.InternalAddress{Programs: []core.Program{core.LegionDaemon}, Pattern: "/issues/{key}/notices"},
		Sight:    routing.SightPath, FullMembersOnly: true,
		Description: "Post one raw queued notice as an ordinary root issue comment, including on a closed issue. " +
			"Only a credential proving legion-daemon:<PROJECT> for the issue's project may call it, with that exact actor; legion-status is not required. " +
			"body ends with \\n\\n<!-- legion-outbox:N --> for a positive int64 N. Normalize line endings once, then apply ordinary raw block count, 32000 UTF-16 units per block and decision-block rules. " +
			"The default Go JSON encoding of only normalized body and actor is at most 1048576 bytes; alternate spelling and additive members buy no base room. " +
			"Optional artifact_refusal has only status (400..599) and code ([A-Z][A-Z0-9_]{0,127}), at most 172 canonical bytes of overhead; the physical request ceiling is 1048748 bytes. " +
			"Malformed metadata is 400 NOTICE_ARTIFACT_REFUSAL_INVALID in the decoder before key claim. " +
			routing.AlwaysRefuses("an undeclared member", "artifact_refusal", apicode.NoticeArtifactRefusalInvalid) + " " +
			"Placement, mentions, delivery, turn, suggestion and visibility members are refused, including null. " +
			"Dispatch adds only required party-address backslashes and the fixed bounded artifact-refusal sentence before the marker, without reapplying ordinary source bounds to that generated growth. " +
			"A delivering party or decision in final source is 500 NOTICE_RENDER_FAILED and writes nothing; a caller that is no proven daemon is 403 NOTICE_DAEMON_REQUIRED, whatever issue the path names, but a limited token is refused before that with its own code, such as 403 READ_ONLY_TOKEN; another project's daemon, a missing issue and an issue that the caller does not see are 403 PROJECT_SCOPE; and a wrong supplied actor is 403 ACTOR_SESSION_MISMATCH. " +
			"Returns 201 with the ordinary comment response and keyed comment recovery under the original row key. A receiver without this route leaves the sender's row pending; no ordinary-route fallback is permitted.",
		Recovery: core.RecoverableWrite[core.CommentRecovery]{Write: (&Server{Server: s}).createNoticeCommentV2, Replay: conversationkit.Of(s).ReplayComment}.On(s),
		Resource: "comments", Kind: routing.KindCollection, Key: "{id}",
		Body: routing.RequestBody{Kind: routing.BodyJSON, Type: noticeCommentInput{}}, BodyLimit: noticeCommentBodyLimit,
		Shape: core.RouteShape{Status: http.StatusCreated, Response: conversationkit.CommentWriteResponse{}, Advice: displaymodel.WriteAdvice{}},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathIssue, OwnProjectOnly: true,
		NoCommand: "program-only:daemon notices",
		Refusals: conversationkit.UnanchoredCommentRefusals(
			apicode.Refusal{Condition: apicode.BodyTooLarge, Code: apicode.RequestTooLarge},
			apicode.Refusal{Condition: apicode.NoticeCallerNotDaemon, Code: apicode.NoticeDaemonRequired},
			apicode.Refusal{Condition: apicode.NoticeRefusalMalformed, Code: apicode.NoticeArtifactRefusalInvalid},
			apicode.Refusal{Condition: apicode.NoticeRenderingFailed, Code: apicode.NoticeRenderFailed}),
	}
})
