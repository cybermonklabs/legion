package inbox

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPatch, Pattern: "/me/marks", Caller: routing.Caller{Kind: routing.CallerPerson}, Versions: routing.OnlyV2,
		Sight: routing.SightOpenOnly,
		Description: "Write several of the caller's marks at once, answering updated, how many marks it wrote: an " +
			"issue item counts 1 and appends user_state.updated even where it moves no field. The body is either items, a named set, each " +
			"item {kind, id, ...fields} of one mark written as PATCH /api/v2/me/marks/{kind}/{id} writes it, every " +
			"target held to exist before anything is written, and " +
			"every item written in one transaction, so a refusal of any item writes none of them; or " +
			"the Inbox's own narrowing of its threads - filter {kind (reply, agent; both by default), priority (P0, P1, P2, P3, none, each matched " +
			"against the priority the thread's issue resolves to: its own, else that of the nearest issue above it " +
			"that has one, as the row's resolved_priority says), urgency (low, med, high, blocking, none), project (a " +
			"key, none), issue or artifact}, each " +
			"absent list meaning every value - with set read_through, marking read the unread threads it narrows " +
			"to whose newest reply is at or before read_through, an agent reply marked read by id; dismissed_through, " +
			"taking out of the Inbox the threads it narrows to whose newest reply is at or before it; or {dismissed: " +
			"false, dismissed_through?}, putting back the dismissed threads it narrows to, dismissed at or before " +
			"dismissed_through where it is given. Each time is RFC3339 and no more than a minute ahead of the server. " +
			"Both forms at once, neither, a malformed filter, and items naming one mark twice are 400 INVALID_QUERY. " +
			markWriteText + " Needs the person scope, which a project-scoped session's token does not hold. A " +
			"credential that proved a session, a token the secrets broker issued, writes through items the agent " +
			"marks of that session alone: an agent item of another session is 403 SESSION_SCOPE, and no item is " +
			"written. The filter form names no session, so with kind agent it marks the agent replies of each " +
			"session whose conversation the caller may read, as POST /api/v1/me/inbox/read does.",
		Going:    goingapi.Declared{Row: "Mark several items", Example: "mark all of these as read"},
		Handler:  (&Server{Server: s}).patchMarksV2,
		Resource: "marks", Kind: routing.KindCollection, Key: "{kind}/{id}",
		Body: routing.RequestBody{Kind: routing.BodyJSON, Type: marksPatchV2Input{}},
		Shape: core.RouteShape{
			Status: http.StatusOK, Response: markUpdatesV2{},
			Refusals: []routing.StatusBody{{Status: http.StatusConflict, Body: markStaleV2{}}},
		},
		Scope: routing.ScopeSession,
		Refusals: append(markWriteRefusals(),
			apicode.Refusal{Condition: apicode.MarksWriteFormInvalid, Code: apicode.InvalidQuery},
			apicode.Refusal{Condition: apicode.MarkMembersInvalid, Code: apicode.InvalidJSON}),
	}
})
