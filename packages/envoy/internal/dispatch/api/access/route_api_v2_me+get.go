package access

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/me", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight:        routing.SightOwn,
		Read:         s.DeclaredRead(AsOfCallerRow),
		DeploysScope: true,
		Description: "Who the server takes the caller for. " +
			"kind is user for a person at a browser and agent for every " +
			"other credential, a personal token holding the person scope included, since the kind names the " +
			"credential and not the act. person is the lowercase email of the person the credential acts for: the " +
			"person at the browser, a personal token's owner, or a broker-issued token's person, null for the shared " +
			"token, a service-account token and a broker-issued token that names a service. session is the session the credential proved, " +
			"null for every credential but an access token the secrets broker issued; service is a verified " +
			"service-account token's Kubernetes subject, or the service a broker-issued token naming no person " +
			"names: the fleet of a machine nobody has signed in on, a read entry's service, the Kubernetes account " +
			"an exchange entry lists, or a job's identity as its job entry lists it, null for every other; project " +
			"is the project key the credential's token names, null where it names none, a job's token " +
			"whose entry names public among them; a token that names a project writes other projects' objects as a " +
			"credential that names none does, a private project it does not name excepted. project_scope is the project scope of an access token the secrets " +
			"broker issued, null for every other credential: named for a token an operator's or a job's entry mapped " +
			"to its project, for a restricted member's machine login, which names its person and its one project, " +
			"and for an exchange entry's token naming its account and no project, public for a job's " +
			"token that names no one project, person for a person's own token and for a machine's token that names " +
			"no person, and none for a read entry's token; a token narrowed to reading answers the word it narrows. " +
			"project_lost is true for a token that was held to one project and lost it, and left out for every other credential. " +
			"scopes is the " +
			"OAuth scopes the credential holds, [] for none: person acts as the person on the routes the dashboard " +
			"reaches, approve settles what a person settles, and p0 makes work P0: it sets an issue's own priority 0, " +
			"and it lets a move under a parent, a clear of an issue's own priority and a new issue with no priority " +
			"make an issue P0 by the priority it takes from an issue above it, though the parent's architect files " +
			"such a new issue without it (a person at a browser holds all, a personal token holds p0 only where " +
			"its maker gave it, a Dispatch sign-in's broker-issued token holds it only where its person ticked it, and " +
			"no other broker-issued token, shared token or service-account token holds it). Read-only credentials " +
			"list read after those scopes. " +
			"cut is their past read time in UTC, or null when there is no cut; this route reports the cut rather than " +
			"reading Dispatch at that time. A Legion daemon's own broker token answers [\"legion-status\"], the " +
			"scope that proves it for its step records, its plans and its role-holder publications. The broker " +
			"token of the pod the broker's BROKER_EXCHANGE_ISSUE_CREATE_PODS names for its account, such as a project's " +
			"controller pod, answers [\"issue-create\"] when the trade proves its registered key and does not ask for read. " +
			"With DISPATCH_ISSUE_CREATE_SCOPE on, that scope lets it create issues only in the one project it names. " +
			"A deploy token answers [\"deploys\"]. sign_in_required " +
			"is true where Dispatch refuses " +
			"every write of the credential with a 403 until a person signs in on its machine, which " +
			"is a broker-issued token of a machine nobody has signed in on, and false for every other credential, " +
			"including a job's token, an exchange entry's token naming its account and every read-only credential. " +
			"admin is true only when the caller's own browser sign-in is authorized to manage members. " +
			"origins is the origins this Dispatch answers at and reads dashboard links of, the canonical one first, " +
			"absent where the server is configured with no other.",
		Handler:  (&Server{Server: s}).GetMeV2,
		Resource: "me", Kind: routing.KindSingleton,
		Shape:       core.RouteShape{Status: http.StatusOK, Response: MeV2{}},
		Refusals:    []apicode.Refusal{core.UndeclaredKeyRefusal},
		RefusalForm: routing.RefusalProblem,
	}
})
