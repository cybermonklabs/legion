package access

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/projects/{key}/access", Caller: routing.Caller{Kind: routing.CallerPersonApprove}, Versions: routing.OnlyV2,
		Sight: routing.SightPath, AdminsReach: true,
		OwnerRules: []ownerrule.Rule{store.OwnerRecordsReachedProjects, store.OwnerManagesProjectAccess},
		Description: "Change the project's visibility, its owner, or both, in one write, as its owner or an administrator " +
			"(DISPATCH_ADMINS), each a full member. An administrator's agent credential writes only a project its own list " +
			"names, whatever its visibility; any other caller who sees the project is 403 PROJECT_OWNER_REQUIRED. " +
			"visibility public shows the project to every full member. visibility private hides it at once from everyone its list does not name, " +
			"and answers once Envoy holds the project as private too, some seconds later. When Envoy's list of private projects does not hold it " +
			"within 10 seconds, or by the end of the longer wait below where there is one, the project is private and the answer is 409 PRIVATE_LIST_BEHIND; the same request with a new Idempotency-Key waits again. " +
			"Where DISPATCH_PRIVATE_SWITCH_CONFIRMED_BY or DISPATCH_PRIVACY_STORES names the store session-databases and the project's Legion daemon has signed in, the answer also waits until that store " +
			"has acknowledged the project's newest switch to private. Without it 20 seconds after the request, the project is private and the answer is 409 " +
			"PRIVATE_STORE_BEHIND, or PRIVATE_LIST_AND_STORE_BEHIND where Envoy's list does not hold the project either. " +
			"Two refusals of visibility private change nothing. 409 PRIVATE_SWITCH_UNAVAILABLE: DISPATCH_PRIVATE_SWITCH does not name the project, or this Dispatch " +
			"signs in to NATS as a static user, which cannot tell Envoy which projects are private. 409 DAEMON_PERSON_NOT_LISTED, for a public project: its Legion daemon signs in for a person who is neither its owner " +
			"nor on its list, so the daemon would stop. The body has their email as person. The same request with add_daemon_person naming them adds them to " +
			"the list and makes the project private, or does neither. " +
			"owner gives the project to a full member who has signed in (400 OWNER_NOT_ALLOWED otherwise). " +
			"A body that names neither is 400 PROJECT_ACCESS_INPUT. Each change appends project.access_changed naming the caller. " +
			"A value the project has already is no change and writes nothing, except that visibility public cancels a switch " +
			"to private that is not cancelled yet. Answers the project's access as the write left it.",
		Handler:     (&Server{Server: s}).putProjectAccess,
		GoingExempt: GoingWriteProjectAccess,
		Body:        routing.RequestBody{Kind: routing.BodyJSON, Type: projectAccessInput{}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: model.ProjectAccess{},
			Refusals: []routing.StatusBody{{Status: http.StatusConflict, Body: projectAccessRefusedBody{}}}},
		Scope:     routing.ScopeProject,
		ProjectOf: routing.ProjectPathProject,
		Resource:  "access", Kind: routing.KindSingleton,
		Refusals: projectAccessWriteRefusals(core.OwnerBusyRefusal, accessOwnerRefusal, privateSwitchRefusal, daemonPersonRefusal, accessListFullRefusal, privateListRefusal, privateStoreRefusal, privateNeitherRefusal),
	}
})
