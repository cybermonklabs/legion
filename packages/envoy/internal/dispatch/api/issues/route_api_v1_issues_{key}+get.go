package issues

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/issues/{key}",
	Caller:      routing.Caller{Kind: routing.CallerSignedIn},
	Sight:       routing.SightPath,
	Description: "Read an issue with its open asks, primary document, children, and progress: {tasks, children}, its spec's task-list items (`- [ ]` / `- [x]`, nested lists included) and its direct children that the caller can see as {done, total}, each null when it has none. It carries " + issuekit.IssuePriorityFields + ". blocks is the keys of the issues whose blocked_by names this one and that the caller can see, sorted, [] when none; GET /api/v1/issues lists no blocks. comment_count is how many comments GET /api/v1/issues/{key}/comments lists, left out when the issue holds none. conversation_nodes is true when the issue's conversation tree (GET /api/v2/issues/{key}/tree?view=conversation) holds a requirement or a check in any state, except one that its own writer withdrew, and false when it holds none: posts and asks do not count; GET /api/v1/issues lists no conversation_nodes. referenced_by_count is how many references to the issue stand; ?referenced_by_count=none reads no such count and answers it null, for a caller that shows none. artifacts=documents omits files and images and adds artifact_count, the count of all live artifacts. versions=latest returns only the latest and most recently reviewed versions of each artifact, with version_count for the full history. An invalid or repeated read form is 400 INVALID_QUERY.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).getIssue(arg0, arg1)
	},
	Successor: core.SuccessorIs(http.MethodGet, "/issues/{key}"),
	Read:      routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfAnswers, AtACut: "At a cut the route reads the issue from its newest state event at or before the cut, with the asks, the documents and the children that existed then. progress.tasks counts the task items of the primary document's newest version at the cut. An issue made after the cut is 404."},
	Judge:     &routing.JudgeAdmission{},
	Shape:     core.RouteShape{Status: http.StatusOK, Response: IssueDetail{}, Params: issueReadQuery{}},
	AbsentFields: slices.Concat([]asof.AbsentField{
		{Pointer: "/route_status", Reason: asof.ReasonLiveness},
		{Pointer: "/route_holder", Reason: asof.ReasonLiveness},
		{Pointer: "/route_status_reason", Reason: asof.ReasonLiveness},
		{Pointer: "/holder_state", Reason: asof.ReasonLiveness},
		{Pointer: "/last_seen", Reason: asof.ReasonLiveness},
		{Pointer: "/takeable_at", Reason: asof.ReasonLiveness},
		{Pointer: "/design_gates", Reason: asof.ReasonNoEvent},
		{Pointer: "/pull_request", Reason: asof.ReasonPullRequest},
		{Pointer: "/referenced_by_count", Reason: asof.ReasonGraph},
		{Pointer: "/conversation_nodes", Reason: asof.ReasonGraph},
		{Pointer: "/open_asks/*/referenced_by_count", Reason: asof.ReasonGraph},
		{Pointer: "/components/ids", Reason: asof.ReasonComponents},
		{Pointer: "/components/unknown", Reason: asof.ReasonComponents},
		{Pointer: "/open_asks/*/revision", Reason: asof.ReasonParts},
		{Pointer: "/open_asks/*/options/*/id", Reason: asof.ReasonParts},
		{Pointer: "/open_asks/*/answer/id", Reason: asof.ReasonParts},
		{Pointer: "/open_asks/*/waiting_on_person", Reason: asof.ReasonProjectDefault},
		{Pointer: "/open_asks/*/approval/documents", Reason: asof.ReasonMigrationFill},
		{Pointer: "/open_asks/*/anchor/block_id", Reason: asof.ReasonAnchorBlockID},
		{Pointer: "/open_asks/*/rewrite", Reason: asof.ReasonRewrite},
	}, asof.DocumentFields("/artifacts/*"), asof.DocumentFields("/approval_gate/*"), asof.AskWordingFields("/open_asks/*")),
})
