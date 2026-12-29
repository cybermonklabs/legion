package api

import (
	"fmt"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var issuePriorityFields = fmt.Sprintf("priority, the issue's own, null where it sets none; resolved_priority, the priority it works at: its own, else that of the nearest issue above it on its parent chain that has one, in any project and within %d links, else null; and priority_from, the key of the issue resolved_priority comes from, null where it is the issue's own or there is none. resolved_priority and priority_from are always present, null included", parentDepthCap)

const selectedPlanNeedsAtTheCut = "This field reads the current selected plan and its task identities. Historical issue reads do not reconstruct selected plan needs."

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/issues/{key}",
	Caller:      callerRule{Kind: callerSignedIn},
	Sight:       sightPath,
	OwnerRules:  []store.OwnerRule{store.OwnerFiltersIssueKeys, store.OwnerReadsIssueEligibility, store.OwnerReadsIssueInheritance},
	Description: "Read an issue with its open asks, primary document, children, and progress: {tasks, children}, its spec's task-list items (`- [ ]` / `- [x]`, nested lists included) and its direct children as {done, total}, each null when it has none. It carries " + issuePriorityFields + ". blocks is the keys of the issues whose blocked_by names this one, sorted, [] when none; GET /api/v1/issues lists no blocks. plan_needs is the stored qualified plan needs of the issue's selected task-form plan into other issues, each a task of it that needs another issue or a task of another issue, as {issue, task, reference}: the issue needed, the waiting task's key and the need as the plan stores it, sorted by issue then task, [] when none. plan_needed_by is the stored qualified plan needs of other issues' selected plans into this one, as {issue, task, reference} with issue the waiting issue, sorted the same way, [] when none. blocked_by and blocks hold issue links alone: a plan need is in neither. A need whose other issue the caller cannot see is left out of both lists, and each child carries plan_needs, its own stored plan needs, left out when it holds none the caller can see. At a cut the route reads no plan need and leaves plan_needs and plan_needed_by out. comment_count is how many comments GET /api/v1/issues/{key}/comments lists, left out when the issue holds none. referenced_by_count is how many references to the issue stand; ?referenced_by_count=none reads no such count and answers it null, for a caller that shows none. artifacts=documents omits files and images and adds artifact_count, the count of all live artifacts. versions=latest returns only the latest and most recently reviewed versions of each artifact, with version_count for the full history. An invalid or repeated read form is 400 INVALID_QUERY.",
	Handler:     (*server).getIssue,
	Successor:   successorIs(http.MethodGet, "/issues/{key}"),
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfAnswers, AtACut: "At a cut the route reads the issue from its newest state event at or before the cut, with the asks, the documents and the children that existed then. progress.tasks counts the task items of the primary document's newest version at the cut. An issue made after the cut is 404."},
	Judge:       &JudgeAdmission{},
	Shape:       routeShape{Status: http.StatusOK, Response: issueDetail{}, Params: issueReadQuery{}},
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
