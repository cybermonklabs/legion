//go:build e2e

package main

// The live proof that a caller who may not read a row's project learns nothing of the row from a
// write route whose worker a /api/v2 route shares, on the real envoy-dispatch the e2e rig starts
// (served_addresses_e2e_test.go): a person signs in through dev-oidc-issuer, and the rig's stub
// broker answers the broker tokens.
//
// Three people take part. e2ePerson, the one person the issuer signs in, is the person of the four
// callers held to the rule on project unreadablePrivate: the browser sign-in, a personal token it
// mints, a broker token that names that project (its scope gate lets a row of that project
// through, since the token lists it), and the broker's delegation of that project to its Legion
// daemon's session. unreadableRestricted, a restricted member, is the person of a fifth caller, a
// broker token that names the public project unreadablePublic: a restricted member reads a public
// project only where its access list names them, and none names them. unreadableOwner owns both
// projects through broker tokens alone, and writes every row through the routes while both are
// still public. No route makes a project private, lists a person on it or sets a person's member
// kind, and no route signs in a person the issuer does not, so four rows are written in SQL: the
// owner's people row (a project's default assignee must have signed in), the restricted member's,
// the switch to private, and, for the reader subtest, the access list's row naming e2ePerson.
//
// A token that names the project is held at the project gate, before the body decoder and the
// authority gates, so "hidden" also sends it a body the decoder refuses: the gate answers it for
// a row it may not read as for an id no row holds, whatever the body.
//
// Each route gets rows of its own, on issues of their own, so no answer depends on what another
// route or another subtest wrote: the hidden issue's rows and the public hidden issue's rows for
// "hidden" (and, once e2ePerson reads the private project, for "hidden-reader"), the reader issue's
// for "reader", and for the later subtests rows of their own (unreadableLater). A server built at
// a base that leaks may write a hidden row, and the readers' rows are untouched by it. A base run
// takes `-run '^TestUnreadableRowsLiveTester$/^(reader|index|result-readers|approve-readers)$'`,
// which seeds the same rows, sends the same requests under the same keys while the projects are
// public, and sends no hidden pair at all.
//
// "reader" writes each reader's answer to the file UNREADABLE_ROWS_READER_OUT names, and
// "result-readers" and "approve-readers" add theirs after it; "index" writes GET /api/v1's body to
// the file UNREADABLE_ROWS_INDEX_OUT names, so a run at the head and a run at the base are compared
// outside the test.

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	unreadableReaderOutEnv = "UNREADABLE_ROWS_READER_OUT"
	unreadableIndexOutEnv  = "UNREADABLE_ROWS_INDEX_OUT"

	unreadablePrivate = "URPRIV"
	// unreadablePublic holds the child issue whose results are recorded against a check of a
	// private issue: a retraction is appended to the check's issue too.
	unreadablePublic        = "URPUB"
	unreadableOwner         = "unreadable-owner@example.test"
	unreadableOwnerSession  = "unreadable-rows-owner-session"
	unreadableScopedSession = "unreadable-rows-scoped-session"
	// unreadableDelegatedSession is the session the delegation is for: its subject.
	unreadableDelegatedSession = "unreadable-rows-delegated-session"
	// unreadableRestricted is a restricted member (people.member_kind) whom no access list names.
	unreadableRestricted        = "unreadable-restricted@example.test"
	unreadableRestrictedSession = "unreadable-rows-restricted-session"
	// unreadableSecret is a private project no caller of e2ePerson's ever reads, the reader's grant
	// included: the project of the result and read-order rows a browser and a personal token are
	// held to. unreadableKept is a private project whose access list names e2ePerson from before it
	// turns private, the project of the keys e2ePerson's credentials keep.
	unreadableSecret = "URSEC"
	unreadableKept   = "URKEEP"
	// The sessions of the broker tokens the later subtests add.
	unreadableSecretScopedSession = "unreadable-rows-secret-scoped-session"
	unreadableCheckScopedSession  = "unreadable-rows-check-scoped-session"
	unreadablePersonSession       = "unreadable-rows-person-session"
	unreadableApproveSession      = "unreadable-rows-approve-session"
	// unreadableStaleTag is an ETag no comment body answers: a stale If-Match.
	unreadableStaleTag = `"0-unreadable-rows-stale"`
	// unreadableMissingID is a full id no row holds: every row's id is gen_random_uuid's.
	unreadableMissingID = "0195d1a0-7640-4000-8000-0000000000aa"
	// unreadableNoState is a body naming a state no /api/v2 state route declares an arm for.
	unreadableNoState = `{"state":"unreadable-rows-no-such-state"}`

	// The refusals of a token naming a project for an id no row holds: the project gate's
	// (outsideProjectScopeError, unreadableScopeRefusal), and the delegation's, by the project gate
	// on a route the delegation admits and by the limited-token gate on every other
	// (delegationRefusal).
	unreadableDelegationPrefix  = "this credential is a delegation-only token: it may read as its session and write only text answers and thread resolutions in its own project, or reply to its own delivered conversation; "
	unreadableDelegationOutside = unreadableDelegationPrefix + "this write does not resolve within the delegated project"
	unreadableDelegationRoute   = unreadableDelegationPrefix + "this route is not a session read or a permitted text answer operation"

	unreadableCheck        = "c-unreadable-rows"
	unreadableCommit       = "7640764076407640764076407640764076407640"
	unreadableSpec         = "The proof names amber, birch, cedar and dune.\n"
	unreadableVerification = ":::check{#" + unreadableCheck + " run=\"Send each write to a row its caller may not read.\"}\n" +
		"Each write answers as for a row that does not exist.\n:::\n"
)

// unreadableQuotes are the words of unreadableSpec a suggestion row replaces, one a row.
var unreadableQuotes = []string{"amber", "birch", "cedar", "dune"}

// unreadableSeed is the row a route takes, written by the owner before the project turns private.
type unreadableSeed int

const (
	unreadableComment unreadableSeed = iota
	unreadableSuggestion
	// unreadableResolved is a resolved thread, the one a reopen takes.
	unreadableResolved
	unreadableMessage
	unreadableResult
	// unreadablePrivateCheck is a result recorded on a public child issue against its private
	// parent's check.
	unreadablePrivateCheck
	unreadableAsk
)

// unreadableRoute is one request of the proof: a body its handler takes from a caller that may
// write the row, so that only whether the row exists and may be read tells two requests apart.
type unreadableRoute struct {
	label, method, pattern string
	// arm names the body's kind where one route takes several: a state, or a PATCH's write.
	arm  string
	seed unreadableSeed
	body map[string]any
	// actor is a body that takes actor, where a credential that proves no session names its own.
	actor bool
	// personScope is a /api/v1 route that declares the person scope. A project-scoped token holds
	// none, and the scope gate runs outside the project check (server.go's routeLayers), so it
	// answers that token 403 OAUTH_SCOPE_REQUIRED for a missing id and for a row alike.
	personScope bool
	// ifMatch is the body PUT, held to the ETag its editor read.
	ifMatch bool
	// refused is a body the route's decoder refuses: a state no arm declares on a /api/v2 state
	// route, and elsewhere a member of the wrong JSON type, which the /api/v2 decoder and the
	// /api/v1 handler's decode both refuse.
	refused string
	// delegation is a route the delegation policy admits (delegationAdmits): a delegated token
	// passes the limited-token gate there and is answered at the project gate.
	delegation bool
}

func (route unreadableRoute) name() string {
	name := route.method + " " + route.pattern
	if route.arm != "" {
		name += " " + route.arm
	}
	if route.seed == unreadablePrivateCheck {
		name += " (its check's issue private)"
	}
	return name
}

func (route unreadableRoute) version() string {
	if strings.HasPrefix(route.pattern, "/api/v2/") {
		return "v2"
	}
	return "v1"
}

func (route unreadableRoute) path(id string) string {
	return strings.Replace(route.pattern, "{id}", id, 1)
}

// missingAnswer is the status and code the route answers caller for an id no row holds: each
// version's own missing row, and 403 PROJECT_SCOPE for a token that names a project.
func (route unreadableRoute) missingAnswer(caller unreadableCaller) (int, string) {
	switch {
	case caller.delegated:
		return http.StatusForbidden, "DELEGATION_ONLY_TOKEN"
	case caller.scoped && route.personScope:
		return http.StatusForbidden, "OAUTH_SCOPE_REQUIRED"
	case caller.scoped:
		return http.StatusForbidden, "PROJECT_SCOPE"
	}
	v1 := route.version() == "v1"
	switch route.seed {
	case unreadableResult, unreadablePrivateCheck:
		return http.StatusNotFound, "RESULT_NOT_FOUND"
	case unreadableMessage:
		if !v1 {
			return http.StatusNotFound, "MESSAGE_NOT_FOUND"
		}
	case unreadableAsk:
		if !v1 {
			return http.StatusNotFound, "ASK_NOT_FOUND"
		}
	default:
		if !v1 {
			return http.StatusNotFound, "COMMENT_NOT_FOUND"
		}
	}
	return http.StatusNotFound, "NOT_FOUND"
}

// missingMessage is the error message the route answers caller for an id no row holds, where the
// proof holds the message too: a token naming a project, outside the scope gate's refusal.
func (route unreadableRoute) missingMessage(caller unreadableCaller) string {
	switch {
	case caller.delegated && route.delegation:
		return unreadableDelegationOutside
	case caller.delegated:
		return unreadableDelegationRoute
	case caller.scoped && !route.personScope:
		return unreadableScopeRefusal(caller.project)
	}
	return ""
}

// unreadableScopeRefusal is the project gate's refusal of a write that resolves to no project, to
// a token naming project (outsideProjectScopeError).
func unreadableScopeRefusal(project string) string {
	return "this request's credential names project " + project + ", and this write resolves to no project"
}

// bodyFor is the route's body as caller sends it: a personal token proves no session, so it names
// the acting session wherever the body takes one.
func (route unreadableRoute) bodyFor(t *testing.T, caller unreadableCaller) string {
	t.Helper()
	fields := map[string]any{}
	for name, value := range route.body {
		fields[name] = value
	}
	if caller.namesActor && route.actor {
		fields["actor"] = map[string]string{"kind": "session", "id": e2eSession}
	}
	if len(fields) == 0 {
		return ""
	}
	return unreadableJSON(t, fields)
}

// unreadableRoutes are the /api/v1 write routes whose workers a /api/v2 route shares, each beside
// its /api/v2 twins.
var unreadableRoutes = []unreadableRoute{
	// The comment edit (editCommentAs).
	{label: "v1-comment-edit", method: http.MethodPatch, pattern: "/api/v1/comments/{id}", seed: unreadableComment,
		body: map[string]any{"body": "The proof's edit of the comment."}, actor: true, refused: `{"body":7}`},
	{label: "v2-comment-edit", method: http.MethodPatch, pattern: "/api/v2/comments/{id}", seed: unreadableComment,
		body: map[string]any{"body": "The proof's edit of the comment."}, actor: true, refused: `{"body":7}`},
	{label: "v2-comment-body", method: http.MethodPut, pattern: "/api/v2/comments/{id}/body", seed: unreadableComment,
		body: map[string]any{"body": "The proof's body of the comment."}, actor: true, ifMatch: true, refused: `{"body":7}`},
	// The comment delete (deleteCommentAs).
	{label: "v1-comment-delete", method: http.MethodDelete, pattern: "/api/v1/comments/{id}", seed: unreadableComment, actor: true,
		refused: `{"actor":7}`},
	{label: "v2-comment-delete", method: http.MethodDelete, pattern: "/api/v2/comments/{id}", seed: unreadableComment, actor: true,
		refused: `{"actor":7}`},
	// The resolve, accept and reject (commentActionAs) and the reopen (reopenCommentAs). The
	// delegation admits a thread's resolution: the /api/v1 resolve and its /api/v2 state route.
	{label: "v1-comment-resolve", method: http.MethodPost, pattern: "/api/v1/comments/{id}/resolve", seed: unreadableComment, actor: true,
		refused: `{"actor":7}`, delegation: true},
	{label: "v2-comment-resolved", method: http.MethodPut, pattern: "/api/v2/comments/{id}/state", arm: "resolved",
		seed: unreadableComment, body: map[string]any{"state": "resolved"}, actor: true, refused: unreadableNoState, delegation: true},
	{label: "v1-comment-accept", method: http.MethodPost, pattern: "/api/v1/comments/{id}/accept", seed: unreadableSuggestion, actor: true,
		refused: `{"actor":7}`},
	{label: "v2-comment-accepted", method: http.MethodPut, pattern: "/api/v2/comments/{id}/state", arm: "accepted",
		seed: unreadableSuggestion, body: map[string]any{"state": "accepted"}, actor: true, refused: unreadableNoState, delegation: true},
	{label: "v1-comment-reject", method: http.MethodPost, pattern: "/api/v1/comments/{id}/reject", seed: unreadableSuggestion, actor: true,
		refused: `{"actor":7}`},
	{label: "v2-comment-rejected", method: http.MethodPut, pattern: "/api/v2/comments/{id}/state", arm: "rejected",
		seed: unreadableSuggestion, body: map[string]any{"state": "rejected"}, actor: true, refused: unreadableNoState, delegation: true},
	{label: "v1-comment-reopen", method: http.MethodPost, pattern: "/api/v1/comments/{id}/reopen", seed: unreadableResolved, actor: true,
		refused: `{"actor":7}`},
	{label: "v2-comment-open", method: http.MethodPut, pattern: "/api/v2/comments/{id}/state", arm: "open",
		seed: unreadableResolved, body: map[string]any{"state": "open"}, actor: true, refused: unreadableNoState, delegation: true},
	// The message edit and delete (editMessageAs, deleteMessageAs).
	{label: "v1-message-edit", method: http.MethodPatch, pattern: "/api/v1/messages/{id}", seed: unreadableMessage,
		body: map[string]any{"body": "The proof's edit of the message."}, actor: true, refused: `{"body":7}`},
	{label: "v2-message-edit", method: http.MethodPatch, pattern: "/api/v2/messages/{id}", seed: unreadableMessage,
		body: map[string]any{"body": "The proof's edit of the message."}, actor: true, refused: `{"body":7}`},
	{label: "v1-message-delete", method: http.MethodDelete, pattern: "/api/v1/messages/{id}", seed: unreadableMessage, actor: true,
		refused: `{"actor":7}`},
	{label: "v2-message-delete", method: http.MethodDelete, pattern: "/api/v2/messages/{id}", seed: unreadableMessage, actor: true,
		refused: `{"actor":7}`},
	// The retraction (retractCheckResultAs), of a result of the private issue and of a result of a
	// public child recorded against the private issue's check.
	{label: "v1-result-retract", method: http.MethodPost, pattern: "/api/v1/results/{id}/retract", seed: unreadableResult,
		body: map[string]any{"reason": "The proof retracts the result."}, actor: true, refused: `{"reason":7}`},
	{label: "v2-result-retracted", method: http.MethodPut, pattern: "/api/v2/results/{id}/state", arm: "retracted", seed: unreadableResult,
		body: map[string]any{"state": "retracted", "reason": "The proof retracts the result."}, actor: true, refused: unreadableNoState},
	{label: "v1-result-retract-private-check", method: http.MethodPost, pattern: "/api/v1/results/{id}/retract", seed: unreadablePrivateCheck,
		body: map[string]any{"reason": "The proof retracts the result."}, actor: true, refused: `{"reason":7}`},
	{label: "v2-result-retracted-private-check", method: http.MethodPut, pattern: "/api/v2/results/{id}/state", arm: "retracted",
		seed: unreadablePrivateCheck, body: map[string]any{"state": "retracted", "reason": "The proof retracts the result."}, actor: true,
		refused: unreadableNoState},
	// The reword (rewordAsk) and the hand-on (handAskOn).
	{label: "v1-ask-edit", method: http.MethodPatch, pattern: "/api/v1/asks/{id}", seed: unreadableAsk,
		body: map[string]any{"question": "Does the proof's reworded ask stay hidden?"}, actor: true, refused: `{"question":7}`},
	{label: "v2-ask-edit", method: http.MethodPatch, pattern: "/api/v2/asks/{id}", arm: "question", seed: unreadableAsk,
		body: map[string]any{"question": "Does the proof's reworded ask stay hidden?"}, actor: true, refused: `{"question":7}`},
	{label: "v1-ask-asked-of", method: http.MethodPut, pattern: "/api/v1/asks/{id}/asked-of", seed: unreadableAsk,
		body: map[string]any{"asked_of": e2ePerson}, personScope: true, refused: `{"asked_of":7}`},
	{label: "v2-ask-asked-of", method: http.MethodPatch, pattern: "/api/v2/asks/{id}", arm: "asked_of", seed: unreadableAsk,
		body: map[string]any{"asked_of": e2ePerson}, refused: `{"asked_of":7}`},
	// The close (recordResolution), the answer (recordAnswer) and the decline (recordDecline).
	{label: "v1-ask-resolve", method: http.MethodPost, pattern: "/api/v1/asks/{id}/resolve", seed: unreadableAsk,
		body: map[string]any{"kind": "resolved", "reason": "The proof settles the ask."}, actor: true, refused: `{"kind":7,"reason":7}`},
	{label: "v2-ask-resolved", method: http.MethodPut, pattern: "/api/v2/asks/{id}/state", arm: "resolved", seed: unreadableAsk,
		body: map[string]any{"state": "resolved", "reason": "The proof settles the ask."}, actor: true, refused: unreadableNoState},
	{label: "v2-ask-retracted", method: http.MethodPut, pattern: "/api/v2/asks/{id}/state", arm: "retracted", seed: unreadableAsk,
		body: map[string]any{"state": "retracted", "reason": "The proof withdraws the ask."}, actor: true, refused: unreadableNoState},
	{label: "v1-ask-answer", method: http.MethodPost, pattern: "/api/v1/asks/{id}/answer", seed: unreadableAsk,
		body: map[string]any{"selected": []string{"Yes"}, "expected_edited_at": nil}, actor: true, personScope: true,
		refused: `{"selected":7,"expected_edited_at":null}`},
	{label: "v2-ask-answered", method: http.MethodPut, pattern: "/api/v2/asks/{id}/state", arm: "answered", seed: unreadableAsk,
		body: map[string]any{"state": "answered", "selected": []string{"Yes"}, "expected_edited_at": nil}, actor: true, refused: unreadableNoState},
	{label: "v1-ask-decline", method: http.MethodPost, pattern: "/api/v1/asks/{id}/decline", seed: unreadableAsk,
		body: map[string]any{"note": "The proof declines the ask."}, actor: true, personScope: true, refused: `{"note":7}`},
	{label: "v2-ask-declined", method: http.MethodPut, pattern: "/api/v2/asks/{id}/state", arm: "declined", seed: unreadableAsk,
		body: map[string]any{"state": "declined", "reason": "The proof declines the ask."}, actor: true, refused: unreadableNoState},
}

// unreadableCaller is one credential the proof sends as.
type unreadableCaller struct {
	name    string
	headers func(t *testing.T, method, path string) http.Header
	// namesActor is a credential that proves no session: the personal token.
	namesActor bool
	// scoped is a broker token that names a project.
	scoped bool
	// delegated is the broker's delegation of a project, which reads that project's visibility as a
	// named token does and writes only what the delegation policy admits.
	delegated bool
	// project is the one project a broker token names, which the project gate's refusal names.
	project string
}

// unreadableRow is a route's row on one issue, and for the body PUT the ETag of the body its
// owner read.
type unreadableRow struct{ id, etag string }

// unreadableReaderLine is one answer to a reader, as the reader file holds it. A /api/v1 refusal
// carries its body with each id and time made a placeholder (unreadableNormalBody).
type unreadableReaderLine struct {
	Route   string `json:"route"`
	Version string `json:"version"`
	Caller  string `json:"caller"`
	Status  int    `json:"status"`
	Code    string `json:"code,omitempty"`
	Body    string `json:"body,omitempty"`
}

type unreadableProof struct {
	client *http.Client
	server *e2eServer
	// owner is the owner's broker token scoped to its person, which writes every row while the
	// project is public.
	owner unreadableCaller
}

// TestUnreadableRowsLiveTester holds each write route whose worker a /api/v2 route shares, on both
// versions, to one answer for an id no row holds and for a row of a project its caller may not
// read, for a browser sign-in, a personal token, a token naming that project and the delegation of
// that project, the last two with a body the decoder refuses as well; then the results' rows, the
// rows each of whose rules reads the stored row, with their key headers and kept keys, and the
// credentials that read less than their person. It records each answer to a caller who may read
// the row, and GET /api/v1's body. A missing input fails the proof rather than skipping a subtest.
func TestUnreadableRowsLiveTester(t *testing.T) {
	if strings.TrimSpace(os.Getenv(storetest.DatabaseURLEnv)) == "" {
		t.Fatalf("%s is required", storetest.DatabaseURLEnv)
	}
	head := openAPILiveBinary(t, e2eDispatchBinEnv)
	t.Setenv(e2eIssuerBinEnv, openAPILiveBinary(t, e2eIssuerBinEnv))
	t.Setenv(e2eDispatchBinEnv, head)
	dispatchSlots.reserve(t, 1)
	rig := newE2ERig(t)
	server := rig.start(t, head, rig.settings(rig.atCanonical))
	client := openAPILiveClient(t, "127.0.0.1")
	signIn := server.signIn(t, e2eCanonicalHost)
	if signIn.cookie == nil {
		t.Fatalf("issuer sign-in did not set a session cookie: %s; %s; %s", signIn.started, signIn.authorized, signIn.called)
	}

	expires := time.Now().Add(time.Hour).Unix()
	broker := func(name, token string, answer ciphertoken.Introspection) unreadableCaller {
		answer.Active, answer.ExpiresAt = true, expires
		answer.ClientID, answer.Thumbprint = ciphertoken.ExchangeClientID, rig.agent.JKT()
		rig.broker.Says(token, answer)
		return unreadableCaller{name: name, scoped: answer.ProjectScope == ciphertoken.ProjectScopeNamed,
			delegated: answer.ProjectScope == ciphertoken.ProjectScopeDelegated, project: strings.Join(answer.Projects, ","),
			headers: func(t *testing.T, method, path string) http.Header {
				return openAPILiveProof(t, rig.agent, method, e2eCanonical+path, token)
			}}
	}
	proof := &unreadableProof{client: client, server: server, owner: broker("owner", "unreadable-rows-owner",
		ciphertoken.Introspection{Session: unreadableOwnerSession, Person: unreadableOwner, ProjectScope: ciphertoken.ProjectScopePerson,
			Scope: "dispatch.write"})}
	// The owner's named token, the one of the owner's credentials that reads the project once it
	// is private: an agent credential reads a private project only where its list names it
	// (access.CredentialCovers). It proves the session the rows were written as.
	ownerReader := broker("owner", "unreadable-rows-owner-named", ciphertoken.Introspection{Session: unreadableOwnerSession,
		Person: unreadableOwner, ProjectScope: ciphertoken.ProjectScopeNamed, Projects: []string{unreadablePrivate}, Scope: "dispatch.write"})
	scoped := broker("project-scoped", "unreadable-rows-project-scoped", ciphertoken.Introspection{Session: unreadableScopedSession,
		Person: e2ePerson, ProjectScope: ciphertoken.ProjectScopeNamed, Projects: []string{unreadablePrivate}, Scope: "dispatch.write"})
	// The broker's registered-session delegation, as capabilityLiveDelegated mints it at the head:
	// its subject is the session it proves, and its act is the Legion daemon of the one project it
	// names. Its person is e2ePerson, who may not read that project.
	delegated := broker("delegated", "unreadable-rows-delegated", ciphertoken.Introspection{Subject: unreadableDelegatedSession,
		Session: unreadableDelegatedSession, Person: e2ePerson, ProjectScope: ciphertoken.ProjectScopeDelegated,
		Projects: []string{unreadablePrivate}, Act: &oauthwire.Actor{Subject: ciphertoken.LegionDaemonSessionPrefix + unreadablePrivate}})
	// A restricted member's token naming the public project: the scope gate lets a row of that
	// project through, and the member reads none of it, since its access list does not name them.
	restricted := broker("restricted-scoped", "unreadable-rows-restricted-scoped", ciphertoken.Introspection{
		Session: unreadableRestrictedSession, Person: unreadableRestricted, ProjectScope: ciphertoken.ProjectScopeNamed,
		Projects: []string{unreadablePublic}, Scope: "dispatch.write"})
	browser := unreadableCaller{name: "browser", headers: func(*testing.T, string, string) http.Header {
		return http.Header{"Cookie": {openAPILiveCookie(signIn.cookie)}}
	}}
	minted := proof.send(t, browser, http.MethodPost, "/api/v1/me/agent-tokens", nil, `{"name":"Unreadable rows proof","scopes":["person"]}`)
	minted.require(t, http.StatusCreated, "")
	personalToken := openAPILiveJSON[struct{ Token string }](t, minted).Token
	if personalToken == "" {
		t.Fatal("the personal token mint returned no token")
	}
	personal := unreadableCaller{name: "personal", namesActor: true, headers: func(*testing.T, string, string) http.Header {
		return http.Header{"Authorization": {"Bearer " + personalToken}}
	}}
	// The later subtests' callers. Each broker token's person is e2ePerson: a token naming the
	// secret project, one naming the public project (the check's project of a result whose own
	// issue is secret), one scoped to its person and naming no project, and an approve-only token
	// (the broker's person approve, as openAPILiveCredentials mints it). The shared agent token
	// every test process takes names its session in the body, as a personal token does.
	secretScoped := broker("secret-scoped", "unreadable-rows-secret-scoped", ciphertoken.Introspection{
		Session: unreadableSecretScopedSession, Person: e2ePerson, ProjectScope: ciphertoken.ProjectScopeNamed,
		Projects: []string{unreadableSecret}, Scope: "dispatch.write"})
	checkScoped := broker("check-scoped", "unreadable-rows-check-scoped", ciphertoken.Introspection{
		Session: unreadableCheckScopedSession, Person: e2ePerson, ProjectScope: ciphertoken.ProjectScopeNamed,
		Projects: []string{unreadablePublic}, Scope: "dispatch.write"})
	personBroker := broker("person-broker", "unreadable-rows-person-broker", ciphertoken.Introspection{
		Session: unreadablePersonSession, Person: e2ePerson, ProjectScope: ciphertoken.ProjectScopePerson, Scope: "dispatch.write"})
	approveOnly := broker("approve-only", "unreadable-rows-approve-only", ciphertoken.Introspection{
		Session: unreadableApproveSession, Person: e2ePerson, ProjectScope: ciphertoken.ProjectScopePerson, Scope: ciphertoken.ScopeApprove})
	agent := unreadableCaller{name: "shared-agent", namesActor: true, headers: func(*testing.T, string, string) http.Header {
		return http.Header{"Authorization": {"Bearer " + dispatchTestAgentToken}}
	}}

	server.exec(t, "the owner's people row", `insert into people (email) values ($1) on conflict (email) do nothing`, unreadableOwner)
	server.exec(t, "the restricted member's people row",
		`insert into people (email, member_kind) values ($1, 'restricted') on conflict (email) do update set member_kind = 'restricted'`,
		unreadableRestricted)
	proof.create(t, "/api/v1/projects", map[string]any{"key": unreadablePrivate, "name": "Rows a reader may not see"})
	proof.create(t, "/api/v1/projects", map[string]any{"key": unreadablePublic, "name": "Rows checked in a private project"})
	hiddenIssue, hidden := proof.seedIssue(t, unreadablePrivate, unreadablePublic, "Rows no caller of the proof reads")
	_, readable := proof.seedIssue(t, unreadablePrivate, unreadablePublic, "Rows a reader of the proof is given")
	// The public project's own rows, which only the restricted member's caller is sent to. Their
	// results are recorded on a child in the same project, so the retraction's second project is
	// the public one too.
	publicIssue, public := proof.seedIssue(t, unreadablePublic, unreadablePublic, "Rows a restricted member of the proof does not read")
	// The later subtests' rows, made while every project is public, and the keys e2ePerson's
	// credentials use then: the access list of unreadableKept names e2ePerson before any of it.
	proof.create(t, "/api/v1/projects", map[string]any{"key": unreadableSecret, "name": "Rows no caller of e2ePerson's reads"})
	proof.create(t, "/api/v1/projects", map[string]any{"key": unreadableKept, "name": "Rows whose keys e2ePerson keeps"})
	server.exec(t, "the access list's row of "+unreadableKept+" naming "+e2ePerson,
		`insert into project_access (project_key, principal_kind, principal, added_by) values ($1, 'person', $2, $3::jsonb)`,
		unreadableKept, e2ePerson, `{"kind":"user","id":"`+unreadableOwner+`"}`)
	extra := proof.seedLater(t, browser, personal)
	// The switch also names the project's owner, who with its list is all that reads a private
	// project (accessrule.PersonSeesProjectSQL).
	server.exec(t, "project "+unreadablePrivate+"'s switch to private",
		`update projects set visibility = 'private', owner = $2 where key = $1`, unreadablePrivate, unreadableOwner)
	server.exec(t, "projects "+unreadableSecret+" and "+unreadableKept+" switched to private",
		`update projects set visibility = 'private', owner = $2 where key = any($1)`, []string{unreadableSecret, unreadableKept}, unreadableOwner)

	t.Run("hidden", func(t *testing.T) {
		groups := []struct {
			person, project, issue string
			rows                   []unreadableRow
			callers                []unreadableCaller
		}{
			{e2ePerson, unreadablePrivate, hiddenIssue, hidden, []unreadableCaller{browser, personal, scoped, delegated}},
			{unreadableRestricted, unreadablePublic, publicIssue, public, []unreadableCaller{restricted}},
		}
		for _, group := range groups {
			probe := unreadableProbe(t, group.rows)
			for _, caller := range group.callers {
				read := proof.send(t, caller, http.MethodGet, "/api/v2/comments/"+probe+"/followers", nil, "")
				if read.status != http.StatusNotFound {
					t.Fatalf("the %s reads comment %s of issue %s of project %s, which %s may not read: %s answered %d: %.512s",
						caller.name, probe, group.issue, group.project, group.person, read.request, read.status, read.body)
				}
			}
		}
		for index, route := range unreadableRoutes {
			t.Run(route.label, func(t *testing.T) {
				for _, group := range groups {
					row := group.rows[index]
					for _, caller := range group.callers {
						key := "unreadable-rows-hidden-" + route.label + "-" + caller.name
						missing := proof.write(t, route, caller, unreadableMissingID, row.etag, key+"-missing")
						unseen := proof.write(t, route, caller, row.id, row.etag, key+"-row")
						requireUnreadablePair(t, route, caller, "a valid body", missing, unseen, row.id)
						if !caller.scoped && !caller.delegated {
							continue
						}
						// The project gate answers a token naming the project before the body is read.
						missing = proof.writeBody(t, route, caller, unreadableMissingID, row.etag, key+"-refused-missing", route.refused)
						unseen = proof.writeBody(t, route, caller, row.id, row.etag, key+"-refused-row", route.refused)
						requireUnreadablePair(t, route, caller, "a body its decoder refuses", missing, unseen, row.id)
					}
				}
			})
		}
	})

	t.Run("reader", func(t *testing.T) {
		server.exec(t, "the access list's row naming "+e2ePerson,
			`insert into project_access (project_key, principal_kind, principal, added_by) values ($1, 'person', $2, $3::jsonb)`,
			unreadablePrivate, e2ePerson, `{"kind":"user","id":"`+unreadableOwner+`"}`)
		// A personal token is no reader: it lists no project, and an agent credential reads a
		// private project only where its list names it.
		readers := []unreadableCaller{browser, scoped, ownerReader}
		probe := unreadableProbe(t, readable)
		for _, caller := range readers {
			proof.send(t, caller, http.MethodGet, "/api/v2/comments/"+probe+"/followers", nil, "").require(t, http.StatusOK, "")
		}
		var lines bytes.Buffer
		for index, route := range unreadableRoutes {
			row := readable[index]
			for _, caller := range readers {
				answer := proof.write(t, route, caller, row.id, row.etag, "unreadable-rows-reader-"+route.label+"-"+caller.name)
				line := unreadableReaderLine{Route: route.name(), Version: route.version(), Caller: caller.name, Status: answer.status}
				if answer.status >= http.StatusBadRequest {
					line.Code = errorCodeOf(string(answer.body))
					if route.version() == "v1" {
						line.Body = unreadableNormalBody(answer.body, row.id)
					}
				}
				if answer.status >= http.StatusInternalServerError {
					t.Errorf("%s as the %s answered %d: %.512s", answer.request, caller.name, answer.status, answer.body)
				}
				t.Logf("%s, %s: %d %s", line.Route, caller.name, line.Status, line.Code)
				lines.Write(unreadableEncode(t, line))
				lines.WriteByte('\n')
			}
		}
		unreadableWriteOut(t, unreadableReaderOutEnv, lines.Bytes())
	})

	t.Run("index", func(t *testing.T) {
		index := readOpenAPILive(t, client, http.MethodGet, server.process.url("/api/v1"), e2eCanonicalHost, nil, "")
		index.require(t, http.StatusOK, "")
		unreadableWriteOut(t, unreadableIndexOutEnv, index.body)
	})

	// The two retraction routes, by version, and the approval answers both versions take.
	retractions := [2]string{"v1-result-retract", "v2-result-retracted"}
	approveV1 := map[string]any{"selected": []string{"Approve"}, "expected_edited_at": nil}
	approveV2 := map[string]any{"state": "answered", "selected": []string{"Approve"}, "expected_edited_at": nil}

	// The results' rows, on each version, by full ids: a result of a public issue whose check is
	// a secret issue's, one of a secret issue retracted already, and an id no result holds. The
	// grant of the reader subtest stands: e2ePerson reads unreadablePrivate, never unreadableSecret.
	t.Run("result-rows", func(t *testing.T) {
		proof.requireFollowers(t, extra.open, http.StatusNotFound, browser, personal)
		for v, label := range retractions {
			route := unreadableRouteNamed(t, label)
			for _, caller := range []unreadableCaller{browser, personal, secretScoped, agent} {
				proof.pair(t, "rr-check", "a public result checked in "+unreadableSecret, route, caller,
					extra.checkSecret[v], "", route.bodyFor(t, caller), unreadableKeyAuto, true)
				proof.pair(t, "rr-retracted", "a result of "+unreadableSecret+" retracted already", route, caller,
					extra.retractedSecret[v], "", route.bodyFor(t, caller), unreadableKeyAuto, true)
			}
			// A token naming the check's project, whose person reads it, and not the result's own.
			proof.pair(t, "rr-own", "a result of "+unreadableSecret+" checked in "+unreadablePublic, route, checkScoped,
				extra.ownSecret[v], "", route.bodyFor(t, checkScoped), unreadableKeyAuto, true)
		}
	})

	// The results' readers, whose answers the reader file holds beside the reader subtest's.
	t.Run("result-readers", func(t *testing.T) {
		unreadableGrant(t, server, unreadablePrivate)
		var lines bytes.Buffer
		for at, row := range []struct {
			caller unreadableCaller
			what   string
			ids    [2]string
		}{
			{browser, "a public result checked in " + unreadablePrivate, extra.checkPrivate},
			{browser, "a result of " + unreadableSecret + " checked in " + unreadablePublic, extra.ownSecretBrowser},
			{personal, "a result of " + unreadableSecret + " checked in " + unreadablePublic, extra.ownSecretPersonal},
			{personal, "a public result checked in " + unreadablePublic, extra.ownPublic},
		} {
			for v, label := range retractions {
				route := unreadableRouteNamed(t, label)
				key := ""
				if route.version() == "v2" {
					key = "ur-result-reader-" + strconv.Itoa(at) + "-" + route.label + "-" + row.caller.name
				}
				answer := proof.writeKeyed(t, route, row.caller, row.ids[v], "", key, route.bodyFor(t, row.caller))
				lines.Write(unreadableLine(t, route.name()+" ("+row.what+")", route, row.caller, answer, row.ids[v]))
			}
		}
		unreadableAppendOut(t, unreadableReaderOutEnv, lines.Bytes())
	})

	// The rows each of whose rules reads the stored row, all of unreadableSecret: each answers a
	// browser sign-in and a personal token that lists no project as an id no row holds does, with
	// the same key headers.
	t.Run("read-order", func(t *testing.T) {
		callers := []unreadableCaller{browser, personal}
		proof.requireFollowers(t, extra.open, http.StatusNotFound, callers...)
		for _, c := range []struct {
			tag, what, label, id string
			body                 map[string]any
			also                 []unreadableCaller
		}{
			{"reply", "a reopen of a reply", "v1-comment-reopen", extra.reply, nil, nil},
			{"reply", "a reopen of a reply", "v2-comment-open", extra.reply, nil, nil},
			{"noop", "a comment state that changes nothing", "v2-comment-open", extra.open, nil, nil},
			{"accepted", "a suggestion accepted already", "v1-comment-accept", extra.accepted, nil, nil},
			{"accepted", "a suggestion accepted already", "v2-comment-accepted", extra.accepted, nil, nil},
			{"answered", "an ask answered", "v1-ask-answer", extra.answered, nil, nil},
			{"answered", "an ask answered", "v2-ask-answered", extra.answered, nil, nil},
			{"resolved", "an ask resolved", "v1-ask-resolve", extra.resolved, nil, nil},
			{"resolved", "an ask resolved", "v2-ask-resolved", extra.resolved, nil, nil},
			{"notopen", "an ask not open", "v1-ask-edit", extra.notOpen, nil, nil},
			{"notopen", "an ask not open", "v2-ask-edit", extra.notOpen, nil, nil},
			{"notopen", "an ask not open", "v1-ask-asked-of", extra.notOpen, nil, nil},
			{"notopen", "an ask not open", "v2-ask-asked-of", extra.notOpen, nil, nil},
			{"closed", "an ask on a closed issue", "v1-ask-answer", extra.closedAsk, nil, nil},
			{"closed", "an ask on a closed issue", "v2-ask-answered", extra.closedAsk, nil, nil},
			{"closed", "an ask on a closed issue", "v1-ask-decline", extra.closedAsk, nil, nil},
			{"closed", "an ask on a closed issue", "v2-ask-declined", extra.closedAsk, nil, nil},
			{"approval", "an approval request", "v1-ask-answer", extra.approval, approveV1, nil},
			{"approval", "an approval request", "v2-ask-answered", extra.approval, approveV2, nil},
			{"approval", "an approval request", "v1-ask-decline", extra.approval, nil, nil},
			{"approval", "an approval request", "v2-ask-declined", extra.approval, nil, nil},
			{"result", "a public result checked in " + unreadableSecret + " and retracted already", "v1-result-retract",
				extra.retractedPublic, nil, []unreadableCaller{agent}},
			{"result", "a public result checked in " + unreadableSecret + " and retracted already", "v2-result-retracted",
				extra.retractedPublic, nil, []unreadableCaller{agent}},
		} {
			if c.id == "" {
				t.Errorf("%s on %s: the owner did not make the row: %s", c.what, c.label, extra.unmade[c.tag])
				continue
			}
			route := unreadableRouteNamed(t, c.label)
			if c.body != nil {
				route.body = c.body
			}
			for _, caller := range append(append([]unreadableCaller{}, callers...), c.also...) {
				proof.pair(t, c.tag, c.what, route, caller, c.id, "", route.bodyFor(t, caller), unreadableKeyAuto, true)
			}
		}
		// The approve-only token, with an Idempotency-Key and without one. /api/v2 takes no PUT
		// without one, so that pair is held to one answer alone.
		for _, c := range []struct {
			label string
			body  map[string]any
		}{{"v1-ask-answer", approveV1}, {"v2-ask-answered", approveV2}} {
			if extra.approval == "" {
				break
			}
			route := unreadableRouteNamed(t, c.label)
			route.body = c.body
			proof.pair(t, "approve-keyed", "an approval request, with an Idempotency-Key", route, approveOnly,
				extra.approval, "", route.bodyFor(t, approveOnly), unreadableKeyAlways, true)
			proof.pair(t, "approve-unkeyed", "an approval request, with no Idempotency-Key", route, approveOnly,
				extra.approval, "", route.bodyFor(t, approveOnly), unreadableKeyNever, route.version() == "v1")
		}
		// A stale If-Match from the comment's author: e2ePerson's browser wrote it while the project
		// was public, and the personal token names no session, so it writes as that person too.
		body := unreadableRouteNamed(t, "v2-comment-body")
		for _, caller := range callers {
			proof.pair(t, "stale", "a stale If-Match from the comment's author", body, caller,
				extra.authored, unreadableStaleTag, unreadableJSON(t, body.body), unreadableKeyAuto, true)
		}
		t.Run("direct-message", func(t *testing.T) {
			if extra.direct == "" {
				t.Fatalf("the owner's direct message to %s was not made: %s", unreadableOwnerSession, extra.unmade["direct"])
			}
			// The pair is the proof: GET /api/v2/messages/{id} judges a thread otherwise than the
			// conversation rule the writes are held to, so no read precondition is asked here.
			for _, label := range []string{"v1-message-edit", "v2-message-edit", "v1-message-delete", "v2-message-delete"} {
				route := unreadableRouteNamed(t, label)
				for _, caller := range callers {
					proof.pair(t, "direct", "a direct message the conversation rule does not admit", route, caller,
						extra.direct, "", route.bodyFor(t, caller), unreadableKeyAuto, true)
				}
			}
		})
		// Each route that keeps keys: the personal token repeats, once the project is private, the
		// request that it, or its person's browser, made under a key while the project was public,
		// and the same request for an id no row holds, made then under a key of its own.
		t.Run("kept-keys", func(t *testing.T) {
			probe := unreadableProbe(t, extra.keptPersonal)
			proof.requireFollowers(t, probe, http.StatusOK, browser)
			proof.requireFollowers(t, probe, http.StatusNotFound, personal)
			for index, route := range unreadableRoutes {
				if !route.keepsKeys() {
					continue
				}
				for _, kept := range []struct {
					by   string
					rows []unreadableRow
				}{{"personal", extra.keptPersonal}, {"browser", extra.keptBrowser}} {
					row, key := kept.rows[index], unreadableKeptKey(route, kept.by)
					what := "a repeat under the key the " + kept.by + " used while the project was public"
					body := route.bodyFor(t, personal)
					missing := proof.writeKeyed(t, route, personal, unreadableMissingID, row.etag, key+"-missing", body)
					repeat := proof.writeKeyed(t, route, personal, row.id, row.etag, key, body)
					requireUnreadableSame(t, route, personal, what, missing, repeat, row.id)
					requireUnreadableMissing(t, route, personal, what, missing)
					requireUnreadableKeyHeaders(t, route, personal, what, missing, repeat, key+"-missing", key)
				}
			}
		})
	})

	// Credentials of a person who reads a private project, each reading less than its person: a
	// personal token and a broker token, neither naming a project, on the hidden rows; then
	// e2ePerson made a restricted member, whose browser sign-in and personal token read no public
	// project that does not list them, on the public project's rows.
	t.Run("hidden-reader", func(t *testing.T) {
		unreadableGrant(t, server, unreadablePrivate)
		probe := unreadableProbe(t, hidden)
		proof.requireFollowers(t, probe, http.StatusOK, browser)
		callers := []unreadableCaller{personal, personBroker}
		proof.requireFollowers(t, probe, http.StatusNotFound, callers...)
		for index, route := range unreadableRoutes {
			row := hidden[index]
			for _, caller := range callers {
				proof.pair(t, "hr", "a row of a project the caller's person reads", route, caller,
					row.id, row.etag, route.bodyFor(t, caller), unreadableKeyAuto, true)
			}
		}
		t.Run("restricted", func(t *testing.T) {
			server.exec(t, e2ePerson+" made a restricted member", `update people set member_kind = 'restricted' where email = $1`, e2ePerson)
			// A defer, not t.Cleanup: exec connects under t.Context(), which is canceled before
			// the cleanups run.
			defer server.exec(t, e2ePerson+" made a full member again", `update people set member_kind = 'full' where email = $1`, e2ePerson)
			callers := []unreadableCaller{browser, personal}
			proof.requireFollowers(t, unreadableProbe(t, public), http.StatusNotFound, callers...)
			for index, route := range unreadableRoutes {
				row := public[index]
				for _, caller := range callers {
					proof.pair(t, "hr-restricted", "a row of a public project whose access list does not name the member", route, caller,
						row.id, row.etag, route.bodyFor(t, caller), unreadableKeyAuto, true)
				}
			}
		})
	})

	// An approve-only token of a person who reads the private project answers an approval request
	// of it, with an Idempotency-Key and without one, on each version: the reader file holds each
	// answer beside the reader subtest's.
	t.Run("approve-readers", func(t *testing.T) {
		unreadableGrant(t, server, unreadablePrivate)
		var lines bytes.Buffer
		for at, c := range []struct {
			label, what string
			body        map[string]any
			keyed       bool
		}{
			{"v1-ask-answer", "an approval request, with an Idempotency-Key", approveV1, true},
			{"v1-ask-answer", "an approval request, with no Idempotency-Key", approveV1, false},
			{"v2-ask-answered", "an approval request, with an Idempotency-Key", approveV2, true},
			{"v2-ask-answered", "an approval request, with no Idempotency-Key", approveV2, false},
		} {
			if extra.approvals[at] == "" {
				t.Errorf("%s on %s: the owner's approval request was not made: %s", c.what, c.label, extra.approvalAnswers[at])
				continue
			}
			route := unreadableRouteNamed(t, c.label)
			route.body = c.body
			key := ""
			if c.keyed {
				key = "ur-approve-reader-" + route.label
			}
			answer := proof.writeKeyed(t, route, approveOnly, extra.approvals[at], "", key, route.bodyFor(t, approveOnly))
			lines.Write(unreadableLine(t, route.name()+" ("+c.what+")", route, approveOnly, answer, extra.approvals[at]))
		}
		unreadableAppendOut(t, unreadableReaderOutEnv, lines.Bytes())
	})
}

// requireUnreadablePair holds the answer for the row a caller may not read to the answer for an
// id no row holds, both with the body sent (a valid one, or one the decoder refuses), by status,
// code and body, the request's own id read as one placeholder, and the missing id's answer to the
// route's missing answer for that caller: its status and code, and for a token naming the project
// its message.
func requireUnreadablePair(t *testing.T, route unreadableRoute, caller unreadableCaller, sent string, missing, unseen serviceDescReply, id string) {
	t.Helper()
	requireUnreadableSame(t, route, caller, sent, missing, unseen, id)
	requireUnreadableMissing(t, route, caller, sent, missing)
}

// requireUnreadableSame holds unseen, the answer for the row id, to missing, the answer for an id
// no row holds, by status, code and body, the request's own id read as one placeholder.
func requireUnreadableSame(t *testing.T, route unreadableRoute, caller unreadableCaller, sent string, missing, unseen serviceDescReply, id string) {
	t.Helper()
	missingCode, unseenCode := errorCodeOf(string(missing.body)), errorCodeOf(string(unseen.body))
	missingBody := strings.ReplaceAll(string(missing.body), unreadableMissingID, "{id}")
	unseenBody := strings.ReplaceAll(string(unseen.body), id, "{id}")
	t.Logf("%s, %s, %s: missing id %d %s; unreadable row %d %s", route.name(), caller.name, sent, missing.status, missingCode, unseen.status, unseenCode)
	if missing.status != unseen.status || missingCode != unseenCode || missingBody != unseenBody {
		t.Errorf("%s as the %s with %s: an id no row holds answered %d %q %.512s; a row it may not read answered %d %q %.512s; want one answer",
			route.name(), caller.name, sent, missing.status, missingCode, missingBody, unseen.status, unseenCode, unseenBody)
	}
}

// requireUnreadableMissing holds missing, the answer for an id no row holds, to the route's missing
// answer for caller: its status and code, and for a token naming a project its message.
func requireUnreadableMissing(t *testing.T, route unreadableRoute, caller unreadableCaller, sent string, missing serviceDescReply) {
	t.Helper()
	missingCode := errorCodeOf(string(missing.body))
	if status, code := route.missingAnswer(caller); missing.status != status || missingCode != code {
		t.Errorf("%s as the %s with %s: an id no row holds answered %d %q, want %s's %d %q: %.512s",
			route.name(), caller.name, sent, missing.status, missingCode, route.version(), status, code, missing.body)
	}
	if message := route.missingMessage(caller); message != "" {
		var refusal struct {
			Error string `json:"error"`
		}
		if err := json.Unmarshal(missing.body, &refusal); err != nil || refusal.Error != message {
			t.Errorf("%s as the %s with %s: an id no row holds answered the message %q, want %q: %.512s",
				route.name(), caller.name, sent, refusal.Error, message, missing.body)
		}
	}
}

// requireUnreadableKeyHeaders holds unseen's key headers to missing's: each echoes the key its own
// request sent, or neither carries one, and both say alike whether they were replayed.
func requireUnreadableKeyHeaders(t *testing.T, route unreadableRoute, caller unreadableCaller, sent string, missing, unseen serviceDescReply, missingKey, unseenKey string) {
	t.Helper()
	echo := func(answer serviceDescReply, key string) string {
		got := answer.header.Get("Idempotency-Key")
		switch {
		case got == "":
			return "no Idempotency-Key"
		case key != "" && (got == key || got == strconv.Quote(key)):
			return "the Idempotency-Key its request sent"
		}
		return "the Idempotency-Key " + got
	}
	if want, got := echo(missing, missingKey), echo(unseen, unseenKey); want != got {
		t.Errorf("%s as the %s with %s: an id no row holds answered with %s, a row it may not read with %s",
			route.name(), caller.name, sent, want, got)
	}
	if want, got := missing.header.Get("Idempotency-Replayed"), unseen.header.Get("Idempotency-Replayed"); want != got {
		t.Errorf("%s as the %s with %s: an id no row holds answered Idempotency-Replayed %q, a row it may not read %q",
			route.name(), caller.name, sent, want, got)
	}
}

// unreadableKeyMode is when pair sends an Idempotency-Key.
type unreadableKeyMode int

const (
	// unreadableKeyAuto sends one on /api/v2 alone, as the hidden subtest does.
	unreadableKeyAuto unreadableKeyMode = iota
	unreadableKeyAlways
	unreadableKeyNever
)

// pair sends body as caller to the row id and to an id no row holds, each under a key of its own
// where mode sends one, and holds the two answers to one (requireUnreadableSame) with the same key
// headers (requireUnreadableKeyHeaders), and, where wantMissing is set, the missing id's answer to
// the route's missing answer (requireUnreadableMissing). tag keeps the keys of one subtest's rows
// apart.
func (p *unreadableProof) pair(t *testing.T, tag, what string, route unreadableRoute, caller unreadableCaller, id, etag, body string, mode unreadableKeyMode, wantMissing bool) {
	t.Helper()
	key := func(which string) string {
		if mode == unreadableKeyNever || (mode == unreadableKeyAuto && route.version() != "v2") {
			return ""
		}
		return "ur-" + tag + "-" + route.label + "-" + caller.name + "-" + which
	}
	missingKey, unseenKey := key("missing"), key("row")
	missing := p.writeKeyed(t, route, caller, unreadableMissingID, etag, missingKey, body)
	unseen := p.writeKeyed(t, route, caller, id, etag, unseenKey, body)
	requireUnreadableSame(t, route, caller, what, missing, unseen, id)
	if wantMissing {
		requireUnreadableMissing(t, route, caller, what, missing)
	}
	requireUnreadableKeyHeaders(t, route, caller, what, missing, unseen, missingKey, unseenKey)
}

// requireFollowers holds each of callers to status on GET /api/v2/comments/{id}/followers, which
// answers a comment of a project its caller does not read as one that does not exist
// (readsProjectOf): 404 for a caller that may not read id's project, 200 for one that may.
func (p *unreadableProof) requireFollowers(t *testing.T, id string, status int, callers ...unreadableCaller) {
	t.Helper()
	for _, caller := range callers {
		read := p.send(t, caller, http.MethodGet, "/api/v2/comments/"+id+"/followers", nil, "")
		if read.status != status {
			t.Fatalf("the %s on comment %s: %s answered %d, want %d: %.512s", caller.name, id, read.request, read.status, status, read.body)
		}
	}
}

// keepsKeys is whether the route keeps an Idempotency-Key's answer (keyedMethod): every POST and
// PATCH, and every /api/v2 route.
func (route unreadableRoute) keepsKeys() bool {
	return route.version() == "v2" || route.method == http.MethodPost || route.method == http.MethodPatch
}

// unreadableKeptKey is the key that by, e2ePerson's personal token or browser, used on route's
// kept row while the project was public, and that the personal token repeats.
func unreadableKeptKey(route unreadableRoute, by string) string {
	return "ur-kept-" + route.label + "-" + by
}

// unreadableRouteNamed is the route of unreadableRoutes labelled label.
func unreadableRouteNamed(t *testing.T, label string) unreadableRoute {
	t.Helper()
	for _, route := range unreadableRoutes {
		if route.label == label {
			return route
		}
	}
	t.Fatalf("no route is labelled %s", label)
	return unreadableRoute{}
}

// unreadableGrant names e2ePerson on project's access list, as the reader subtest does, where no
// row names them yet.
func unreadableGrant(t *testing.T, server *e2eServer, project string) {
	t.Helper()
	server.exec(t, "the access list's row of "+project+" naming "+e2ePerson,
		`insert into project_access (project_key, principal_kind, principal, added_by) values ($1, 'person', $2, $3::jsonb)
		on conflict do nothing`,
		project, e2ePerson, `{"kind":"user","id":"`+unreadableOwner+`"}`)
}

// unreadableLine is one line of the reader file: answer to caller on route, named name, with a
// /api/v1 refusal's body, id made a placeholder (unreadableNormalBody), as the reader subtest
// writes its own.
func unreadableLine(t *testing.T, name string, route unreadableRoute, caller unreadableCaller, answer serviceDescReply, id string) []byte {
	t.Helper()
	line := unreadableReaderLine{Route: name, Version: route.version(), Caller: caller.name, Status: answer.status}
	if answer.status >= http.StatusBadRequest {
		line.Code = errorCodeOf(string(answer.body))
		if route.version() == "v1" {
			line.Body = unreadableNormalBody(answer.body, id)
		}
	}
	if answer.status >= http.StatusInternalServerError {
		t.Errorf("%s as the %s answered %d: %.512s", answer.request, caller.name, answer.status, answer.body)
	}
	t.Logf("%s, %s: %d %s", line.Route, caller.name, line.Status, line.Code)
	return append(unreadableEncode(t, line), '\n')
}

// unreadableAppendOut adds content to the file setting names, where it names one, after what an
// earlier subtest wrote there.
func unreadableAppendOut(t *testing.T, setting string, content []byte) {
	t.Helper()
	path := os.Getenv(setting)
	if path == "" {
		return
	}
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("%s: %v", setting, err)
	}
	if _, err := file.Write(content); err != nil {
		file.Close()
		t.Fatalf("%s: %v", setting, err)
	}
	if err := file.Close(); err != nil {
		t.Fatalf("%s: %v", setting, err)
	}
	t.Logf("added %d bytes to %s (%s)", len(content), path, setting)
}

// unreadableProbe is the id of the first plain comment of rows, the row a subtest reads to learn
// whether its callers read the rows' project: GET /api/v2/comments/{id}/followers answers a comment
// of a project its caller does not read as one that does not exist (readsProjectOf), and GET
// /api/v1/issues/{key} reads an issue by its key for every caller.
func unreadableProbe(t *testing.T, rows []unreadableRow) string {
	t.Helper()
	for index, route := range unreadableRoutes {
		if route.seed == unreadableComment {
			return rows[index].id
		}
	}
	t.Fatal("no route takes a plain comment for the proof to read")
	return ""
}

// seedIssue makes, as the owner, an issue of project with a spec and a Verification document, a
// child of it in childProject, and one row of it for each route, in the routes' order.
func (p *unreadableProof) seedIssue(t *testing.T, project, childProject, title string) (string, []unreadableRow) {
	t.Helper()
	type created struct {
		Key string `json:"key"`
	}
	key := openAPILiveJSON[created](t, p.create(t, "/api/v1/issues", map[string]any{
		"project": project, "title": title, "spec": unreadableSpec, "force": true,
	})).Key
	p.create(t, "/api/v1/issues/"+key+"/artifacts", map[string]any{"name": "verification.md", "content": unreadableVerification})
	child := openAPILiveJSON[created](t, p.create(t, "/api/v1/issues", map[string]any{
		"project": childProject, "title": title + ", checked by its parent", "parent": key, "force": true,
	})).Key
	rows := make([]unreadableRow, len(unreadableRoutes))
	quotes := 0
	for index, route := range unreadableRoutes {
		var id string
		switch route.seed {
		case unreadableComment, unreadableResolved:
			id = unreadableID(t, p.create(t, "/api/v1/issues/"+key+"/comments", map[string]any{"body": "The comment of the " + route.label + " row."}))
			if route.seed == unreadableResolved {
				p.send(t, p.owner, http.MethodPost, "/api/v1/comments/"+id+"/resolve", nil, "").require(t, http.StatusOK, "")
			}
		case unreadableSuggestion:
			if quotes == len(unreadableQuotes) {
				t.Fatalf("the spec holds %d words to suggest over, and the routes take more", len(unreadableQuotes))
			}
			quote := unreadableQuotes[quotes]
			quotes++
			id = unreadableID(t, p.create(t, "/api/v1/issues/"+key+"/comments", map[string]any{
				"body":       "The suggestion of the " + route.label + " row.",
				"anchor":     map[string]any{"artifact": "spec", "quote": quote},
				"suggestion": map[string]any{"replace_with": strings.ToUpper(quote)},
			}))
		case unreadableMessage:
			id = unreadableID(t, p.create(t, "/api/v1/issues/"+key+"/messages", map[string]any{"body": "The message of the " + route.label + " row."}))
		case unreadableResult:
			id = p.recordResult(t, key, route.label)
		case unreadablePrivateCheck:
			id = p.recordResult(t, child, route.label)
		case unreadableAsk:
			id = unreadableID(t, p.create(t, "/api/v1/issues/"+key+"/asks", map[string]any{
				"question": "Does the " + route.label + " row stay hidden?",
				"options":  []map[string]string{{"label": "Yes"}, {"label": "No"}},
			}))
		default:
			t.Fatalf("route %s takes no row the proof seeds (%d)", route.label, route.seed)
		}
		rows[index] = unreadableRow{id: id}
		if route.ifMatch {
			rows[index].etag = p.bodyTag(t, id)
		}
	}
	return key, rows
}

// unreadableLater are the rows of the subtests after "index", made by the owner, but the one comment
// e2ePerson writes, while every project is public. A result changed by a request has one row for
// each version: [0] for /api/v1, [1] for /api/v2.
type unreadableLater struct {
	// result-rows: a result of a public child whose check is a secret issue's, one of a secret issue
	// retracted already, and one of a secret child whose check is a public issue's.
	checkSecret, retractedSecret, ownSecret [2]string
	// result-readers: a result of a public child whose check is a private issue's, for the browser;
	// results of a secret child checked in the public project, one for the browser and one for the
	// personal token; and a result of a public issue checked there, for the personal token.
	checkPrivate, ownSecretBrowser, ownSecretPersonal, ownPublic [2]string
	// read-order, all of unreadableSecret: a public result checked there and retracted already, a
	// reply, an open thread, a suggestion accepted already, an ask answered, two resolved, one on a
	// closed issue, an approval request, and a comment e2ePerson's browser wrote.
	retractedPublic, reply, open, accepted, answered, resolved, notOpen, closedAsk, approval, authored string
	// direct is the owner's direct message to its own session. unmade is, by the read-order tag of
	// the row ("closed", "approval", "direct"), what the owner's request answered where it did not
	// make the row, whose subtest then fails on it alone.
	direct string
	unmade map[string]string
	// approvals are approval requests of unreadablePrivate, one for each answer of approve-readers,
	// and approvalAnswers what each request answered where it made none.
	approvals, approvalAnswers [4]string
	// keptPersonal and keptBrowser are unreadableKept's rows, one for each route, on which the
	// personal token and the browser sent their request under a key while the project was public
	// (unreadableKeptKey).
	keptPersonal, keptBrowser []unreadableRow
}

// seedLater makes the later subtests' rows, and sends the requests whose keys kept-keys repeats.
func (p *unreadableProof) seedLater(t *testing.T, browser, personal unreadableCaller) unreadableLater {
	t.Helper()
	later := unreadableLater{unmade: map[string]string{}}
	owned := func(method, path, body string, status int) {
		p.send(t, p.owner, method, path, nil, body).require(t, status, "")
	}
	retract := func(id string) {
		owned(http.MethodPost, "/api/v1/results/"+id+"/retract", `{"reason":"The owner retracts it before the proof."}`, http.StatusCreated)
	}
	secretCheck, _ := p.issue(t, unreadableSecret, "", "A check of the secret project", true)
	secretChild, _ := p.issue(t, unreadablePublic, secretCheck, "A public child checked in the secret project", false)
	publicCheck, _ := p.issue(t, unreadablePublic, "", "A check of the public project", true)
	publicChild, _ := p.issue(t, unreadableSecret, publicCheck, "A secret child checked in the public project", false)
	privateCheck, _ := p.issue(t, unreadablePrivate, "", "A check of the private project", true)
	privateChild, _ := p.issue(t, unreadablePublic, privateCheck, "A public child checked in the private project", false)
	for v, version := range []string{"v1", "v2"} {
		later.checkSecret[v] = p.recordResult(t, secretChild, "check-secret-"+version)
		later.retractedSecret[v] = p.recordResult(t, secretCheck, "retracted-secret-"+version)
		retract(later.retractedSecret[v])
		later.ownSecret[v] = p.recordResult(t, publicChild, "own-secret-"+version)
		later.checkPrivate[v] = p.recordResult(t, privateChild, "check-private-"+version)
		later.ownSecretBrowser[v] = p.recordResult(t, publicChild, "own-secret-browser-"+version)
		later.ownSecretPersonal[v] = p.recordResult(t, publicChild, "own-secret-personal-"+version)
		later.ownPublic[v] = p.recordResult(t, publicCheck, "own-public-"+version)
	}
	later.retractedPublic = p.recordResult(t, secretChild, "retracted-public")
	retract(later.retractedPublic)

	order, _ := p.issue(t, unreadableSecret, "", "Rows whose rules read the stored row", false)
	root := p.comment(t, order, map[string]any{"body": "The thread root of the proof's reply."})
	later.reply = p.comment(t, order, map[string]any{"body": "The proof's reply.", "reply_to": root})
	later.open = p.comment(t, order, map[string]any{"body": "A thread the proof leaves open."})
	later.accepted = p.comment(t, order, map[string]any{
		"body":       "A suggestion the owner accepts.",
		"anchor":     map[string]any{"artifact": "spec", "quote": unreadableQuotes[0]},
		"suggestion": map[string]any{"replace_with": strings.ToUpper(unreadableQuotes[0])},
	})
	owned(http.MethodPost, "/api/v1/comments/"+later.accepted+"/accept", "", http.StatusOK)
	later.answered = p.ask(t, order, "Does the proof's answered ask stay hidden?")
	owned(http.MethodPost, "/api/v1/asks/"+later.answered+"/answer", `{"selected":["Yes"],"expected_edited_at":null}`, http.StatusOK)
	later.resolved = p.ask(t, order, "Does the proof's resolved ask stay hidden?")
	later.notOpen = p.ask(t, order, "Does the proof's settled ask stay hidden?")
	for _, id := range []string{later.resolved, later.notOpen} {
		owned(http.MethodPost, "/api/v1/asks/"+id+"/resolve", `{"kind":"resolved","reason":"The owner settles it before the proof."}`, http.StatusOK)
	}
	closed, _ := p.issue(t, unreadableSecret, "", "An issue the owner closes", false)
	later.closedAsk = p.ask(t, closed, "Does the proof's ask of a closed issue stay hidden?")
	if answer := p.send(t, p.owner, http.MethodPatch, "/api/v1/issues/"+closed, nil, `{"status":"done"}`); answer.status != http.StatusOK {
		later.closedAsk, later.unmade["closed"] = "", unreadableUnmade(answer)
	}
	_, spec := p.issue(t, unreadableSecret, "", "A spec whose approval the owner asks", false)
	later.approval, later.unmade["approval"] = p.approval(t, spec)
	authored := p.send(t, browser, http.MethodPost, "/api/v1/issues/"+order+"/comments", nil,
		`{"body":"A comment e2ePerson writes while the project is public."}`)
	authored.require(t, http.StatusCreated, "")
	later.authored = unreadableID(t, authored)
	// A message of no issue, to the owner's session, which wrote in every private project: the
	// conversation rule admits a viewer to it only where that viewer sees each private project the
	// session's person sees (access.SessionContentClause), and no caller of e2ePerson's sees
	// unreadableSecret.
	direct := p.send(t, p.owner, http.MethodPost, "/api/v1/agents/"+unreadableOwnerSession+"/messages", nil,
		`{"body":"The owner's direct message to its own session.","delivery":"btw"}`)
	if direct.status == http.StatusCreated {
		later.direct = unreadableID(t, direct)
	} else {
		later.unmade["direct"] = unreadableUnmade(direct)
	}
	for at := range later.approvals {
		_, spec := p.issue(t, unreadablePrivate, "", "A spec whose approval an approve-only token answers, "+strconv.Itoa(at), false)
		later.approvals[at], later.approvalAnswers[at] = p.approval(t, spec)
	}
	_, later.keptPersonal = p.seedIssue(t, unreadableKept, unreadablePublic, "Rows the personal token keys while public")
	_, later.keptBrowser = p.seedIssue(t, unreadableKept, unreadablePublic, "Rows the browser keys while public")
	for index, route := range unreadableRoutes {
		if !route.keepsKeys() {
			continue
		}
		for _, kept := range []struct {
			by     string
			caller unreadableCaller
			row    unreadableRow
		}{{"personal", personal, later.keptPersonal[index]}, {"browser", browser, later.keptBrowser[index]}} {
			key := unreadableKeptKey(route, kept.by)
			answer := p.writeKeyed(t, route, kept.caller, kept.row.id, kept.row.etag, key, route.bodyFor(t, kept.caller))
			t.Logf("%s by the %s while %s is public, under its key: %d %s", route.name(), kept.by, unreadableKept, answer.status, errorCodeOf(string(answer.body)))
			// The same request for an id no row holds, kept under its own key, which the repeat of
			// the hidden row is held to (a kept answer replays alike for both).
			missing := p.writeKeyed(t, route, kept.caller, unreadableMissingID, kept.row.etag, key+"-missing", route.bodyFor(t, kept.caller))
			t.Logf("%s by the %s while %s is public, for an id no row holds, under its own key: %d %s", route.name(), kept.by, unreadableKept, missing.status, errorCodeOf(string(missing.body)))
		}
	}
	return later
}

// issue makes, as the owner, an issue of project under parent where it is not empty, with the
// proof's spec and, where verified, its Verification document, and answers its key and its spec's
// id.
func (p *unreadableProof) issue(t *testing.T, project, parent, title string, verified bool) (string, string) {
	t.Helper()
	fields := map[string]any{"project": project, "title": title, "spec": unreadableSpec, "force": true}
	if parent != "" {
		fields["parent"] = parent
	}
	type created struct {
		Key  string `json:"key"`
		Spec string `json:"primary_artifact_id"`
	}
	issue := openAPILiveJSON[created](t, p.create(t, "/api/v1/issues", fields))
	if issue.Key == "" || issue.Spec == "" {
		t.Fatalf("the issue %q of %s was answered with no key or no spec", title, project)
	}
	if verified {
		p.create(t, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{"name": "verification.md", "content": unreadableVerification})
	}
	return issue.Key, issue.Spec
}

// comment writes, as the owner, the comment fields name on issue key, and answers its id.
func (p *unreadableProof) comment(t *testing.T, key string, fields map[string]any) string {
	t.Helper()
	return unreadableID(t, p.create(t, "/api/v1/issues/"+key+"/comments", fields))
}

// ask opens, as the owner, an ask of question with the options Yes and No on issue key, and
// answers its id.
func (p *unreadableProof) ask(t *testing.T, key, question string) string {
	t.Helper()
	return unreadableID(t, p.create(t, "/api/v1/issues/"+key+"/asks", map[string]any{
		"question": question, "options": []map[string]string{{"label": "Yes"}, {"label": "No"}},
	}))
}

// approval asks, as the owner, the approval of the document spec, and answers the ask's id, or no
// id and what the request answered: the subtests that take the request fail on it alone.
func (p *unreadableProof) approval(t *testing.T, spec string) (string, string) {
	t.Helper()
	answer := p.send(t, p.owner, http.MethodPost, "/api/v1/artifacts/"+spec+"/approval-requests", nil, "")
	type requested struct {
		Ask struct {
			ID string `json:"id"`
		} `json:"ask"`
	}
	var made requested
	if answer.status != http.StatusCreated || json.Unmarshal(answer.body, &made) != nil || made.Ask.ID == "" {
		return "", unreadableUnmade(answer)
	}
	return made.Ask.ID, ""
}

// unreadableUnmade is what a request that did not make its row answered, for the failure of the
// subtest that takes the row.
func unreadableUnmade(answer serviceDescReply) string {
	return answer.request + " answered " + strconv.Itoa(answer.status) + ": " + string(answer.body)
}

// recordResult records a passing result of the private issue's check on issue key, as the owner,
// and answers its id. The check is read from the Verification document as soon as its upload
// stores it; a check it does not find yet is asked again. Each result observes its route, so no
// two results are one record.
func (p *unreadableProof) recordResult(t *testing.T, key, label string) string {
	t.Helper()
	path := "/api/v1/issues/" + key + "/results"
	// A pass of a before_merge check states its negative control (NEGATIVE_CONTROL_REQUIRED).
	body := unreadableJSON(t, map[string]any{
		"check": unreadableCheck, "verdict": "pass", "commit": unreadableCommit, "observed": "The result of the " + label + " row.",
		"negative_control": "Remove the row's read check from its worker: the two answers differ.",
	})
	answer := testwait.Until(t, "a result of "+unreadableCheck+" on "+key+" to be recorded", func() (serviceDescReply, bool) {
		answer := p.send(t, p.owner, http.MethodPost, path, nil, body)
		return answer, answer.status != http.StatusBadRequest || errorCodeOf(string(answer.body)) != "UNKNOWN_CHECK"
	})
	answer.require(t, http.StatusCreated, "")
	type recorded struct {
		Result struct {
			ID string `json:"id"`
		} `json:"result"`
	}
	id := openAPILiveJSON[recorded](t, answer).Result.ID
	if id == "" {
		t.Fatalf("%s answered no result id: %.512s", answer.request, answer.body)
	}
	return id
}

// bodyTag is the ETag of comment id's body once its blocks are indexed, read by the owner: the tag
// every body PUT of the row names, so a reader's PUT is held to the body it would have read.
func (p *unreadableProof) bodyTag(t *testing.T, id string) string {
	t.Helper()
	path := "/api/v2/comments/" + id + "/body"
	return testwait.Until(t, "the blocks of comment "+id+" to be indexed", func() (string, bool) {
		answer := p.send(t, p.owner, http.MethodGet, path, nil, "")
		answer.require(t, http.StatusOK, "")
		type body struct {
			Indexed bool `json:"indexed"`
		}
		tag := answer.header.Get("ETag")
		return tag, tag != "" && openAPILiveJSON[body](t, answer).Indexed
	})
}

// write sends route's body to the row id as caller (writeBody).
func (p *unreadableProof) write(t *testing.T, route unreadableRoute, caller unreadableCaller, id, etag, key string) serviceDescReply {
	t.Helper()
	return p.writeBody(t, route, caller, id, etag, key, route.bodyFor(t, caller))
}

// writeBody sends body to route's row id as caller: a /api/v2 write with an Idempotency-Key of its
// own, and the body PUT with the If-Match of etag.
func (p *unreadableProof) writeBody(t *testing.T, route unreadableRoute, caller unreadableCaller, id, etag, key, body string) serviceDescReply {
	t.Helper()
	if route.version() != "v2" {
		key = ""
	}
	return p.writeKeyed(t, route, caller, id, etag, key, body)
}

// writeKeyed sends body to route's row id as caller, under the Idempotency-Key key where it is
// not empty, on either version, and the body PUT with the If-Match of etag.
func (p *unreadableProof) writeKeyed(t *testing.T, route unreadableRoute, caller unreadableCaller, id, etag, key, body string) serviceDescReply {
	t.Helper()
	extra := http.Header{}
	if key != "" {
		extra.Set("Idempotency-Key", strconv.Quote(key))
	}
	if route.ifMatch {
		extra.Set("If-Match", etag)
	}
	return p.send(t, caller, route.method, route.path(id), extra, body)
}

// send sends one request as caller straight to the process under the canonical Host, with the
// Origin a browser's write carries.
func (p *unreadableProof) send(t *testing.T, caller unreadableCaller, method, path string, extra http.Header, body string) serviceDescReply {
	t.Helper()
	headers := caller.headers(t, method, path)
	if headers.Get("Cookie") != "" {
		headers.Set("Origin", e2eCanonical)
	}
	for name, values := range extra {
		headers[name] = values
	}
	return readOpenAPILive(t, p.client, method, p.server.process.url(path), e2eCanonicalHost, headers, body)
}

// create posts fields to path as the owner and requires 201.
func (p *unreadableProof) create(t *testing.T, path string, fields map[string]any) serviceDescReply {
	t.Helper()
	answer := p.send(t, p.owner, http.MethodPost, path, nil, unreadableJSON(t, fields))
	answer.require(t, http.StatusCreated, "")
	return answer
}

func unreadableID(t *testing.T, answer serviceDescReply) string {
	t.Helper()
	type created struct {
		ID string `json:"id"`
	}
	id := openAPILiveJSON[created](t, answer).ID
	if id == "" {
		t.Fatalf("%s answered no id: %.512s", answer.request, answer.body)
	}
	return id
}

func unreadableJSON(t *testing.T, value any) string {
	t.Helper()
	return string(unreadableEncode(t, value))
}

func unreadableEncode(t *testing.T, value any) []byte {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

var (
	unreadableUUID = regexp.MustCompile(`[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`)
	unreadableTime = regexp.MustCompile(`\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]\d{2}:\d{2})`)
)

// unreadableNormalBody is body with what differs between two runs of one build made a placeholder:
// the row's own id, every other uuid, and every time.
func unreadableNormalBody(body []byte, id string) string {
	text := strings.ReplaceAll(string(body), id, "{id}")
	text = unreadableUUID.ReplaceAllString(text, "{uuid}")
	return unreadableTime.ReplaceAllString(text, "{time}")
}

// unreadableWriteOut writes content to the file setting names, where it names one.
func unreadableWriteOut(t *testing.T, setting string, content []byte) {
	t.Helper()
	path := os.Getenv(setting)
	if path == "" {
		return
	}
	if err := os.WriteFile(path, content, 0o644); err != nil {
		t.Fatalf("%s: %v", setting, err)
	}
	t.Logf("wrote %d bytes to %s (%s)", len(content), path, setting)
}
