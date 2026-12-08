package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/me", Auth: authAny, Versions: onlyV2,
		Read: declaredRead(asOfCallerRow),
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
			"whose entry names public among them, and null for a person-scoped token even where it lists one project; " +
			"a token that names a project writes other projects' objects as a " +
			"credential that names none does, a private project it does not name excepted. project_scope is the project scope of an access token the secrets " +
			"broker issued, null for every other credential: named for a token an operator's or a job's entry mapped " +
			"to its project, " +
			"and for an exchange entry's token naming its account and no project, public for a job's " +
			"token that names no one project, person for a person's own token, a limited member's machine login and " +
			"Dispatch sign-in among them, and for a machine's token that names " +
			"no person, and none for a read entry's token; a token narrowed to reading answers the word it narrows. " +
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
			"reading Dispatch at that time. A Legion daemon's own broker token answers [\"legion-status\"]: with " +
			"DISPATCH_LEGION_STATUS_SCOPE on, legion-status or person lets a credential make the writes of a " +
			"Legion issue that PATCH /api/v2/issues/{key} refuses to every other credential, but " +
			"for the owning architect's status write: a broker-issued token whose session the daemon's own token " +
			"published as the architect of an issue above writes done, backlog, icebox or triage. sign_in_required " +
			"is true where Dispatch refuses " +
			"every write of the credential with a 403 until a person signs in on its machine, which " +
			"is a broker-issued token of a machine nobody has signed in on, and false for every other credential, " +
			"including a job's token, an exchange entry's token naming its account and every read-only credential. " +
			"projects is the key of each project the credential sees at the moment of the request, sorted, [] for " +
			"none and never null: each public project its person sees and each private project its person sees that " +
			"its list names, every project the person sees for a person at a browser, and for a credential that names " +
			"no person each public project and each private project its list names, as GET /api/v2/projects lists " +
			"them to it. token_id is the id of the personal agent token the request presents, a writing or a " +
			"read-only one, and null for every other credential: a person at a browser, the shared token, a " +
			"broker-issued token and a service-account token.",
		Handler:  s.getMeV2,
		Resource: "me", Kind: kindSingleton,
		Shape:    routeShape{Status: http.StatusOK, Response: meV2{}},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal},
	}
})
