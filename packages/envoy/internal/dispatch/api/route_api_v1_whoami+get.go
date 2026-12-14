package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/whoami",
	Auth:    authAny,
	Description: "Who the server takes the caller for: {kind: user, login, scopes} (login is the person's lowercase email) or {kind: agent, owner, service, session, project, project_scope, scopes, cut, sign_in_required} (owner is a personal token's owner or a broker-issued token's person by lowercase email, null for the shared token and for a broker-issued token that names a service; service is a verified service-account token's Kubernetes subject, or the service a broker-issued token naming no person names: the fleet of a machine nobody has signed in on, a read entry's service, the Kubernetes account an exchange entry lists, or a job's identity as its job entry lists it (a pod's service account as system:serviceaccount:<namespace>:<name>, a workflow as <repository>/<workflow path>@<ref>, or a Google account), null for every other credential; session is the session the caller's credential proved, null for a credential that proves none, which every one but an access token the secrets broker issued is; project is the project key that credential's token names, null where it names none: a job's token whose entry names one project answers that project, and a job's token whose entry names public, which names no one project, answers null; a token that names a project writes other projects' objects as a credential that names none does, a private project it does not name excepted; project_scope is the project scope of an access token the secrets broker issued, left out for every other credential: named for a token an operator's or a job's entry mapped to its project, and for an exchange entry's token naming its account and no project, public for a job's token that names no one project and so writes wherever a token that names no project may, person for a person's own token and for a machine's token that names no person, and none for a read entry's token, while a token narrowed to reading answers the word it narrows; cut is the past time a read-only credential reads at, an RFC 3339 time in UTC, null for a credential with no cut; sign_in_required is true where Dispatch refuses every write of the credential with 403 SIGN_IN_REQUIRED until a person signs in on its machine, which is a broker-issued token of a machine nobody has signed in on, under the project scope person, and false for every other credential, a job's token, an exchange entry's token naming its account and every read-only credential among them). scopes is the OAuth scopes the credential holds, an empty array for one that holds none: inbox, asks, messages, people, subscribers, documents, comments, credentials, claims and results each open their resource's routes and checks, approve settles what a person settles, issue-create creates an issue while DISPATCH_ISSUE_CREATE_SCOPE is on, and p0 makes work P0: it sets an issue's own priority 0, and it lets a move under a parent, a clear of an issue's own priority and a new issue with no priority make an issue P0 by the priority it takes from an issue above it, though the parent's architect files such a new issue without it (a person at a browser holds every one of them, a personal token holds p0 only where its maker gave it, a Dispatch sign-in's broker-issued token holds it only where its person ticked it, and no other broker-issued token, shared token or service-account token holds it); a read-only credential, which may call only the GET routes Dispatch classes as reads and the caller-introspection routes, is answered read after them. A Legion daemon's own broker token answers [\"legion-status\"], the scope that proves it for its step records, its plans and its role-holder publications. A write records its actor with proven: true only where this credential proved that actor, the person at a browser or the session above, and never for a session a request names under a credential that proves none. origins, on both forms, is the server's origins as GET /auth/whoami names them: the canonical origin (DISPATCH_SERVER_URL), then each served address (DISPATCH_SERVED_ORIGINS) and each former address (DISPATCH_FORMER_ORIGINS); absent where the server is configured with neither list. The dispatch command reads a dashboard link at any of them as the reference its path names." +
		" Where a broker is configured, this route also accepts its DPoP access tokens. service is the " +
		"verified Kubernetes subject of a service-account token or the service named by a broker token with " +
		"no person. This can be a fleet, a read entry's service, an exchange entry's Kubernetes account, or a " +
		"job identity. The job identity is system:serviceaccount:<namespace>:<name> for a pod, " +
		"<repository>/<workflow path>@<ref> for a workflow, or the Google account's address. Other " +
		"credentials get null. Builds before sign_in_required omit that field. If the CLI " +
		"cannot read origins or the response omits it, the CLI recognizes links only at its configured " +
		"address. A browser session returns the ten resource scopes, then approve, p0 and issue-create. A " +
		"personal token returns its stored scopes. A confirmed box sign-in returns the ten resource scopes, " +
		"approve and issue-create, in that order. An ordinary broker token acting for a person without approve " +
		"returns the ten resource scopes and issue-create; one narrowed to reading returns the ten resource " +
		"scopes and read. A Dispatch sign-in token returns the ten resource scopes and issue-create where its " +
		"person approved person, issue-create where they approved only that word, and [\"p0\"] where they " +
		"approved p0 alone; an approved p0 is added after either set, and no approval returns []. A Legion " +
		"daemon's own broker token returns [\"legion-status\"]. A project controller's own broker token, whose " +
		"account entry the broker's BROKER_EXCHANGE_ISSUE_CREATE_ACCOUNTS marks, returns [\"issue-create\"]: with " +
		"DISPATCH_ISSUE_CREATE_SCOPE on, it creates issues only in the one project it names. The shared " +
		"token and a service-account token return []. Every other broker-issued " +
		"token that this route accepts returns [], except that a read-only token adds read. " +
		"The route refuses an approve-only token with 403 APPROVE_ONLY_TOKEN. The `dispatch` client reads " +
		"the list of server origins from this route. Of a read-only token that carries a cut, a route that " +
		"answers as_of answers it as of its cut, GET /api/v2/me also names the cut, the caller-introspection " +
		"routes answer it with no cut, and every other read refuses it with 403 AS_OF_TOKEN_NOT_SERVED.",
	Handler:   (*server).whoami,
	Successor: successorIs(http.MethodGet, "/me"),
	Read:      readEntry{Writes: readWritesNothing, AsOf: asOfCaller},
	Shape: routeShape{
		Status: http.StatusOK, Response: whoamiUser{},
		// A caller the server takes for an agent is answered the other shape at the same
		// status (issue_assignee.go).
		Also: []routeAnswer{{Status: http.StatusOK, Body: whoamiAgent{}}},
	},
})
