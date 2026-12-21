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
// Each route gets three rows of its own, on three issues, so no answer depends on what another
// route or another subtest wrote: the hidden issue's rows and the public hidden issue's rows for
// "hidden", the reader issue's for "reader". A server built at a base that leaks may write a hidden
// row, and the reader's rows are untouched by it. A base run takes
// `-run '^TestUnreadableRowsLiveTester$/^(reader|index)$'`, which seeds the same rows and sends no hidden
// pair at all.
//
// "reader" writes each reader's answer to the file UNREADABLE_ROWS_READER_OUT names, and "index"
// writes GET /api/v1's body to the file UNREADABLE_ROWS_INDEX_OUT names, so a run at the head and
// a run at the base are compared outside the test.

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
// that project, the last two with a body the decoder refuses as well. It records each answer to a
// caller who may read the row, and GET /api/v1's body. A missing input fails the proof rather than
// skipping a subtest.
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
	// The switch also names the project's owner, who with its list is all that reads a private
	// project (accessrule.PersonSeesProjectSQL).
	server.exec(t, "project "+unreadablePrivate+"'s switch to private",
		`update projects set visibility = 'private', owner = $2 where key = $1`, unreadablePrivate, unreadableOwner)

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
}

// requireUnreadablePair holds the answer for the row a caller may not read to the answer for an
// id no row holds, both with the body sent (a valid one, or one the decoder refuses), by status,
// code and body, the request's own id read as one placeholder, and the missing id's answer to the
// route's missing answer for that caller: its status and code, and for a token naming the project
// its message.
func requireUnreadablePair(t *testing.T, route unreadableRoute, caller unreadableCaller, sent string, missing, unseen serviceDescReply, id string) {
	t.Helper()
	missingCode, unseenCode := errorCodeOf(string(missing.body)), errorCodeOf(string(unseen.body))
	missingBody := strings.ReplaceAll(string(missing.body), unreadableMissingID, "{id}")
	unseenBody := strings.ReplaceAll(string(unseen.body), id, "{id}")
	t.Logf("%s, %s, %s: missing id %d %s; unreadable row %d %s", route.name(), caller.name, sent, missing.status, missingCode, unseen.status, unseenCode)
	if missing.status != unseen.status || missingCode != unseenCode || missingBody != unseenBody {
		t.Errorf("%s as the %s with %s: an id no row holds answered %d %q %.512s; a row it may not read answered %d %q %.512s; want one answer",
			route.name(), caller.name, sent, missing.status, missingCode, missingBody, unseen.status, unseenCode, unseenBody)
	}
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
	extra := http.Header{}
	if route.version() == "v2" {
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
