package api

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

const selectedPlanNeedsAtTheCut = "This field reads the current selected plan and its task identities. Historical issue reads do not reconstruct selected plan needs."

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/issues/{key}",
	Caller:      core.CallerRule{Kind: core.CallerSignedInForAPI},
	Sight:       core.SightPathForAPI,
	Description: "Read an issue with its open asks, primary document, children, and progress: {tasks, children}, its spec's task-list items (`- [ ]` / `- [x]`, nested lists included) and its direct children as {done, total}, each null when it has none. It carries " + core.IssuePriorityFields + ". blocks is the keys of the issues whose blocked_by names this one and that the caller can see, sorted, [] when none; GET /api/v1/issues lists no blocks. plan_needs is the stored qualified plan needs of the issue's selected task-form plan into other issues, each a task of it that needs another issue or a task of another issue, as {issue, task, reference}: the issue needed, the waiting task's key and the need as the plan stores it, sorted by issue then task, [] when none. plan_needed_by is the stored qualified plan needs of other issues' selected plans into this one, as {issue, task, reference} with issue the waiting issue, sorted the same way, [] when none. blocked_by and blocks hold issue links alone: a plan need is in neither. A need whose other issue the caller cannot see is left out of both lists, and each child carries plan_needs, its own stored plan needs, left out when it holds none the caller can see. At a cut the route reads no plan need and leaves plan_needs and plan_needed_by out. comment_count is how many comments GET /api/v1/issues/{key}/comments lists, left out when the issue holds none. conversation_nodes is true when the issue's conversation tree (GET /api/v2/issues/{key}/tree?view=conversation) holds a requirement or a check in any state, a gone one too, and false when it holds none: posts and asks do not count; GET /api/v1/issues lists no conversation_nodes. referenced_by_count is how many references to the issue stand; ?referenced_by_count=none reads no such count and answers it null, for a caller that shows none. artifacts=documents omits files and images and adds artifact_count, the count of all live artifacts. versions=latest returns only the latest and most recently reviewed versions of each artifact, with version_count for the full history. An invalid or repeated read form is 400 INVALID_QUERY. " +
		"duplicate_of and duplicate_of_title give the visible target issue's key and exact title when available. filed_from is the visible source comment, ask or message address in the issue's project. filed_from_line gives bounded Markdown for rendering the first worded block. An empty string gives a known blank. An edited source can carry filed_from_edited_at. A deleted source with a visible deletion mark can carry filed_from_deleted_at and filed_from_deleted_by. Its words are omitted. A historical cut omits these relation fields.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&server{Server: apiMoveServer}).getIssue(arg0, arg1)
	},
	Successor: core.SuccessorIs(http.MethodGet, "/issues/{key}"),
	Read:      core.ReadEntry{Writes: core.ReadWritesNothingForAPI, AsOf: core.AsOfAnswersForAPI, AtACut: "At a cut the route reads the issue from its newest state event at or before the cut, with the asks, the documents and the children that existed then. progress.tasks counts the task items of the primary document's newest version at the cut. An issue made after the cut is 404."},
	Judge:     &core.JudgeAdmission{},
	Shape:     core.RouteShape{Status: http.StatusOK, Response: core.IssueDetail{}, Params: issueReadQuery{}},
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
		{Pointer: "/duplicate_of", Reason: asof.ReasonGraph},
		{Pointer: "/duplicate_of_title", Reason: asof.ReasonGraph},
		{Pointer: "/filed_from", Reason: asof.ReasonGraph},
		{Pointer: "/filed_from_line", Reason: asof.ReasonGraph},
		{Pointer: "/filed_from_edited_at", Reason: asof.ReasonGraph},
		{Pointer: "/filed_from_deleted_at", Reason: asof.ReasonGraph},
		{Pointer: "/filed_from_deleted_by", Reason: asof.ReasonGraph},
		{Pointer: "/open_asks/*/referenced_by_count", Reason: asof.ReasonGraph},
		{Pointer: "/plan_needs", Reason: selectedPlanNeedsAtTheCut},
		{Pointer: "/plan_needed_by", Reason: selectedPlanNeedsAtTheCut},
		{Pointer: "/children/*/plan_needs", Reason: selectedPlanNeedsAtTheCut},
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
