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
			"whose entry names public among them; a token that names a project writes other projects' objects as a " +
			"credential that names none does, a private project it does not name excepted. project_scope is the project scope of an access token the secrets " +
			"broker issued, null for every other credential: named for a token an operator's or a job's entry mapped " +
			"to its project, for a restricted member's machine login, which names its person and its one project, " +
			"and for an exchange entry's token naming its account and no project, public for a job's " +
			"token that names no one project, person for a person's own token and for a machine's token that names " +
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
			"reading Dispatch at that time. A Legion daemon's own broker token answers [\"legion-status\"], the " +
			"scope that proves it for its step records, its plans and its role-holder publications. A project " +
			"controller's own broker token, whose account entry the broker's BROKER_EXCHANGE_ISSUE_CREATE_ACCOUNTS " +
			"marks, answers [\"issue-create\"]: with DISPATCH_ISSUE_CREATE_SCOPE on, it creates issues only in the " +
			"one project it names. sign_in_required " +
			"is true where Dispatch refuses " +
			"every write of the credential with a 403 until a person signs in on its machine, which " +
			"is a broker-issued token of a machine nobody has signed in on, and false for every other credential, " +
			"including a job's token, an exchange entry's token naming its account and every read-only credential. " +
			"origins is the origins this Dispatch answers at and reads dashboard links of, as GET /auth/whoami names " +
			"them: the canonical origin (DISPATCH_SERVER_URL), then each served address (DISPATCH_SERVED_ORIGINS) and " +
			"each former address (DISPATCH_FORMER_ORIGINS), the list GET /api/v1/whoami names, for every credential; " +
			"it is absent where the server is configured with neither DISPATCH_SERVED_ORIGINS nor DISPATCH_FORMER_ORIGINS. " +
			"Where a broker is configured, this route also accepts its DPoP access tokens. A job's service identity " +
			"is system:serviceaccount:<namespace>:<name> for a pod, <repository>/<workflow path>@<ref> for a workflow, " +
			"or the Google account's address. If the CLI cannot read origins, or origins is absent, it recognizes " +
			"dashboard links only at its configured address. Older builds can omit sign_in_required. " +
			"A browser session's scopes are [\"person\", \"approve\", \"p0\", \"issue-create\"]. A personal token returns its stored " +
			"scopes. A confirmed box sign-in returns [\"person\", \"approve\"], in that order. An ordinary broker " +
			"token acting for a person without approve returns [\"person\"]. A Dispatch sign-in returns its " +
			"approved scopes in sorted order: [\"p0\", \"person\"], [\"person\"], [\"p0\"] or []. The shared and " +
			"service-account tokens return []. Other admitted broker tokens return [], except for the daemon's " +
			"legion-status scope, the project controller's issue-create scope and a read-only token's added read. An approve-only token is refused with " +
			"403 APPROVE_ONLY_TOKEN. A read-only token may call read routes and marked caller-introspection routes " +
			"only. This route reports its cut, not historical data. Historical reads use that cut. " +
			"Marked caller-introspection routes answer without a cut. Other reads refuse a cut token with " +
			"403 AS_OF_TOKEN_NOT_SERVED. A write records proven: true only for the actor its credential proved: " +
			"the browser's person or the broker token's session, never an unproved session named in the request.",
		Handler:  s.getMeV2,
		Resource: "me", Kind: kindSingleton,
		Shape:    routeShape{Status: http.StatusOK, Response: meV2{}},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal},
	}
})
