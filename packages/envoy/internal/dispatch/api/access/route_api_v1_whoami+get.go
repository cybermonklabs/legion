package access

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:       http.MethodGet,
	Pattern:      "/api/v1/whoami",
	Caller:       routing.Caller{Kind: routing.CallerSignedIn},
	Sight:        routing.SightOwn,
	DeploysScope: true,
	Description: "Who the server takes the caller for: {kind: user, login, scopes} (login is the person's lowercase email) or {kind: agent, owner, service, session, project, project_scope, project_lost, scopes, cut, sign_in_required} (owner is a personal token's owner or a broker-issued token's person by lowercase email, null for the shared token and for a broker-issued token that names a service; service is a verified service-account token's Kubernetes subject, or the service a broker-issued token naming no person names: the fleet of a machine nobody has signed in on, a read entry's service, the Kubernetes account an exchange entry lists, or a job's identity as its job entry lists it (a pod's service account as system:serviceaccount:<namespace>:<name>, a workflow as <repository>/<workflow path>@<ref>, or a Google account), null for every other credential; session is the session the caller's credential proved, null for a credential that proves none, which every one but an access token the secrets broker issued is; project is the project key that credential's token names, null where it names none: a job's token whose entry names one project answers that project, and a job's token whose entry names public, which names no one project, answers null; a token that names a project writes other projects' objects as a credential that names none does, a private project it does not name excepted; project_scope is the project scope of an access token the secrets broker issued, left out for every other credential: named for a token an operator's or a job's entry mapped to its project, and for an exchange entry's token naming its account and no project, public for a job's token that names no one project and so writes wherever a token that names no project may, person for a person's own token and for a machine's token that names no person, and none for a read entry's token, while a token narrowed to reading answers the word it narrows; project_lost is true for a token that was held to one project and lost it, left out for every other credential; cut is the past time a read-only credential reads at, an RFC 3339 time in UTC, null for a credential with no cut; sign_in_required is true where Dispatch refuses every write of the credential with 403 SIGN_IN_REQUIRED until a person signs in on its machine, which is a broker-issued token of a machine nobody has signed in on, under the project scope person, and false for every other credential, a job's token, an exchange entry's token naming its account and every read-only credential among them). scopes is the OAuth scopes the credential holds, an empty array for one that holds none: person acts as the person on every route the dashboard reaches, approve settles what a person settles, and p0 makes work P0: it sets an issue's own priority 0, and it lets a move under a parent, a clear of an issue's own priority and a new issue with no priority make an issue P0 by the priority it takes from an issue above it, though the parent's architect files such a new issue without it (a person at a browser holds all three, a personal token holds p0 only where its maker gave it, a Dispatch sign-in's broker-issued token holds it only where its person ticked it, and no other broker-issued token, shared token or service-account token holds it); a read-only credential, which may call only the GET routes Dispatch classes as reads and the caller-introspection routes, is answered read after them. A Legion daemon's own broker token answers [\"legion-status\"], the scope that proves it for its step records, its plans and its role-holder publications. A write records its actor with proven: true only where this credential proved that actor, the person at a browser or the session above, and never for a session a request names under a credential that proves none. origins, on both forms, is the server's origins as GET /auth/whoami names them: the canonical origin (DISPATCH_SERVER_URL), then each served address (DISPATCH_SERVED_ORIGINS) and each former address (DISPATCH_FORMER_ORIGINS); absent where the server is configured with neither list. The dispatch command reads a dashboard link at any of them as the reference its path names." +
		" Where a broker is configured, this route also accepts its DPoP access tokens. service is the " +
		"verified Kubernetes subject of a service-account token or the service named by a broker token with " +
		"no person. This can be a fleet, a read entry's service, an exchange entry's Kubernetes account, or a " +
		"job identity. The job identity is system:serviceaccount:<namespace>:<name> for a pod, " +
		"<repository>/<workflow path>@<ref> for a workflow, or the Google account's address. Other " +
		"credentials get null. Builds before sign_in_required omit that field. If the CLI " +
		"cannot read origins or the response omits it, the CLI recognizes links only at its configured " +
		"address. A browser session returns [\"person\", \"approve\", \"p0\", \"issue-create\"]. A personal token " +
		"returns its stored scopes. A confirmed box sign-in returns [\"person\", \"approve\"], in that order. An " +
		"ordinary broker token acting for a person without approve returns [\"person\"]. A Dispatch sign-in token " +
		"returns the scopes its person approved, in sorted order. The possible arrays are [\"p0\", \"person\"], " +
		"[\"person\"], [\"p0\"], and []. A Legion daemon's own broker token returns [\"legion-status\"]. The broker " +
		"token of the pod the broker's BROKER_EXCHANGE_ISSUE_CREATE_PODS names for its account, such as a project's " +
		"controller pod, returns [\"issue-create\"] when the trade proves its registered key and does not ask for read. " +
		"With DISPATCH_ISSUE_CREATE_SCOPE on, that scope lets it create issues only in the one project it names. " +
		"A deploy token returns [\"deploys\"]. The shared token and a service-account token return []. Every other " +
		"broker-issued token that this route accepts returns [], except that a read-only token adds read. " +
		"The route refuses an approve-only token with 403 APPROVE_ONLY_TOKEN. The `dispatch` client reads " +
		"the list of server origins from this route. Of a read-only token that carries a cut, a route that " +
		"answers as_of answers it as of its cut, GET /api/v2/me also names the cut, the caller-introspection " +
		"routes answer it with no cut, the reads of several records leave each member's route to answer it, " +
		"and every other read refuses it with 403 AS_OF_TOKEN_NOT_SERVED.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).Whoami(arg0, arg1)
	},
	Successor: core.SuccessorIs(http.MethodGet, "/me"),
	Read:      routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfCaller},
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: whoamiUser{},
		Also: []routing.StatusBody{{Status: http.StatusOK, Body: whoamiAgent{}}},
	},
})
