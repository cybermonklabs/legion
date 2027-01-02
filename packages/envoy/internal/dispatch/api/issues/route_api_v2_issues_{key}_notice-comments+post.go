package issues

import (
	"net/http"

	legionops "github.com/sjawhar/envoy/dispatchops/legion"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/notice-comments", Caller: routing.Caller{Kind: routing.CallerNoticeDaemon}, Versions: routing.OnlyV2, TargetsPathIssue: true,
		Sight: routing.SightPath, FullMembersOnly: true,
		Description: legionops.PostNotice.Huma.Description,
		Recovery:    core.RecoverableWrite[core.CommentRecovery]{Write: (&Server{Server: s}).createNoticeCommentV2, Replay: conversationkit.Of(s).ReplayComment}.On(s),
		Resource:    "comments", Kind: routing.KindCollection, Key: "{id}",
		Body: routing.RequestBody{Kind: routing.BodyJSON, Type: noticeCommentInput{}}, BodyLimit: legionops.PostNotice.Policy.BodyLimit,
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
