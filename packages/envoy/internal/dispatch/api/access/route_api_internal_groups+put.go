package access

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// PUT /api/internal/groups takes the group set that the role front's feed read from Google
// Workspace, for DISPATCH_ROLE_FRONT=enforce.
var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/groups", Caller: routing.Caller{Kind: routing.CallerGroupSetter}, Versions: routing.OnlyInternal,
		Internal: core.InternalAddress{Programs: []core.Program{core.GroupSetFeed}},
		Sight:    routing.SightDeployment,
		Description: "Make the body the whole group set that Google Workspace was read for at as_of. Only a verified " +
			"service-account token that the role front gave the role group-set sends it, under DISPATCH_ROLE_FRONT=enforce; " +
			"while the front is off no caller does. Each group is an address of DISPATCH_ROLE_GROUP's domain, kept as " +
			"workspace.<local part> with exactly the members given; a workspace group the set does not name keeps its name " +
			"and loses every member. A set read more than 15 minutes before Dispatch's clock empties every workspace group, " +
			"and Dispatch empties them too once the set it holds is that old. A set whose as_of is not after the held one " +
			"is 409 GROUPS_OUTDATED with held_as_of, and nothing is written. Each group whose members change appends " +
			"access_group.changed. Answers the held as_of and the groups this write changed.",
		Handler:     (&Server{Server: s}).putGroups,
		GoingExempt: GoingWriteGroupSet,
		BodyLimit:   core.BodyLimitOf(maxGroupsBodyBytes, core.Errorf(apicode.RequestTooLarge, "request body exceeds %d bytes", maxGroupsBodyBytes)),
		Body:        routing.RequestBody{Kind: routing.BodyJSON, Type: groupsInput{}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: groupsAnswer{},
			Refusals: []routing.StatusBody{{Status: http.StatusConflict, Body: groupsOutdated{}}}},
		Resource: "groups", Kind: routing.KindCollection,
		Scope: routing.ScopeDeployment, NoRequestKey: true, NoSession: true,
		NoCommand: "program-only:role-front-group-feed",
		Refusals: []apicode.Refusal{
			groupSetterRefusal, groupsBodyRefusal, groupAddressRefusal, groupNamedTwiceRefusal, groupMembersNullRefusal,
			groupsAsOfAheadRefusal, groupsOutdatedRefusal,
		},
	}
})
