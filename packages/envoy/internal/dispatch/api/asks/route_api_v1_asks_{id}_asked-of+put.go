package asks

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues/issuekit"
	askroutes "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks/routes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodPut,
	Pattern: "/api/v1/asks/{id}/asked-of",
	Caller:  routing.Caller{Kind: routing.CallerThePerson},
	Sight:   routing.SightPath,
	Description: "Hand an open ask to another person {asked_of}, the email of somebody who has signed in (400 ASSIGNEE_NOT_ALLOWED otherwise): the ask waits on them from now on, wherever its issue goes, and the Inbox lists it under them. It needs the person scope, since handing a question on is one person asking another. An ask that is not open is 409 ASK_NOT_OPEN and one whose issue is closed 409 ISSUE_CLOSED. Naming the assignee of the ask's own issue empties the field instead, so the ask follows its issue again; either way the row records who handed it on and when (asked_of_by, asked_of_at), and one ask.asked_of event names the person it waited on before and the one it waits on now. Answers the ask." +
		" " + issuekit.LimitedAssigneeDescription +
		" The route rejects a credential without the person scope with 403 OAUTH_SCOPE_REQUIRED before the " +
		"handler runs. An agent credential without the person scope cannot hand an existing ask on. " +
		"A token with the person scope acts as its person, but for a token the secrets broker minted for a person's " +
		"pod, which acts for its person and is not the person: it is 403 PERSON_POD_TOKEN and writes nothing.",
	Handler:     askRoute((*askroutes.Routes).PutAskedOf),
	GoingExempt: core.GoingWriteNoToolYet,
	Successor:   core.SuccessorIs(http.MethodPatch, "/asks/{id}"),
	WriteClass:  routing.ScopeProject,
	ID:          &routing.IDRoute{Kind: "ask", NotFound: apicode.NotFound},
	HidesRow:    core.MissingRowV1,
	Shape:       core.RouteShape{Status: http.StatusOK, Response: displaymodel.ShapedAsk{}, Request: askroutes.AskAskedOfInput{}},
})
