//go:build e2e

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The check's projects and rows. The private project is capabilityLiveProject, the project
// server.seed makes and capabilityLiveProjectScoped's token names: unreadableLiveOwner owns it and
// its access list names nobody, so e2ePerson, for whom every caller acts, reads none of it.
const (
	unreadableLivePublic  = "PUB"
	unreadableLiveOwner   = "grace@example.test"
	unreadableLiveMissing = "0195d1a0-5491-7000-8000-0000000dead0"
	unreadableLiveCommit  = "0123456789abcdef0123456789abcdef01234567"
	// unreadableLiveActing is the session a personal token names as its writer where a route takes
	// one from the body: no author of any row here.
	unreadableLiveActing = "0195d1a0-5491-7000-8000-0000000ac7ed"
	// unreadableLiveStranger is the session whose conversation holds the rows of no project: no
	// caller is a party to it, and no proved write ties it to anybody.
	unreadableLiveStranger    = "0195d1a0-5491-7000-8000-0000005e55e0"
	unreadableLiveFileComment = "0195d1a0-5491-7000-8000-00000000c0de"
	unreadableLiveFileAsk     = "0195d1a0-5491-7000-8000-000000000a5c"
	unreadableLiveSpec        = "# Spec\n\n:::requirement{#kept}\nThe row is kept.\n:::\n"
	// A child issue with no Verification document of its own records its results against its
	// parent's check c1, so the check's issue can be of another project than the result's.
	unreadableLiveVerification = ":::check{#c1 negative_control=\"A row that is not kept.\"}\nThe row is kept.\n:::\n"
	unreadableLiveETag         = `"unreadable-rows"`
)

type unreadableLiveKind string

const (
	unreadableLiveComment  unreadableLiveKind = "comment"
	unreadableLiveMessage  unreadableLiveKind = "message"
	unreadableLiveResult   unreadableLiveKind = "result"
	unreadableLiveAsk      unreadableLiveKind = "ask"
	unreadableLiveApproval unreadableLiveKind = "approval request"
)

// unreadableLiveRoute is one request the check sends, its path naming the row at {id}. person is
// a /api/v1 route whose row declares the person scope, which no project-scoped token holds: a
// broker token naming one project carries no scope (brokerTokenActor). acting is a route that
// takes the writer of a credential proving no session from its body's actor, which a personal
// token must name there.
type unreadableLiveRoute struct {
	label, method, path     string
	kind                    unreadableLiveKind
	body                    string
	ifMatch, person, acting bool
}

func (r unreadableLiveRoute) version() string {
	if strings.HasPrefix(r.path, "/api/v1/") {
		return "/api/v1"
	}
	return "/api/v2"
}

// unreadableLiveRoutes are the write routes whose worker /api/v1 and /api/v2 share and hides a
// row of a project the caller may not read, on both versions: each comment state, each ask arm and
// each kind of ask a route treats apart is a request of its own.
func unreadableLiveRoutes() []unreadableLiveRoute {
	const (
		body   = `{"body":"Edited by the unreadable rows check."}`
		reason = `"reason":"Closed by the unreadable rows check."`
	)
	routes := []unreadableLiveRoute{
		{method: http.MethodPatch, path: "/api/v1/comments/{id}", kind: unreadableLiveComment, body: body},
		{method: http.MethodDelete, path: "/api/v1/comments/{id}", kind: unreadableLiveComment},
		{method: http.MethodPost, path: "/api/v1/comments/{id}/resolve", kind: unreadableLiveComment, acting: true},
		{method: http.MethodPost, path: "/api/v1/comments/{id}/accept", kind: unreadableLiveComment},
		{method: http.MethodPost, path: "/api/v1/comments/{id}/reject", kind: unreadableLiveComment},
		{method: http.MethodPost, path: "/api/v1/comments/{id}/reopen", kind: unreadableLiveComment},
		{method: http.MethodPatch, path: "/api/v1/messages/{id}", kind: unreadableLiveMessage, body: body},
		{method: http.MethodDelete, path: "/api/v1/messages/{id}", kind: unreadableLiveMessage},
		{method: http.MethodPost, path: "/api/v1/results/{id}/retract", kind: unreadableLiveResult, body: "{" + reason + "}", acting: true},
		{method: http.MethodPatch, path: "/api/v2/comments/{id}", kind: unreadableLiveComment, body: body},
		{method: http.MethodDelete, path: "/api/v2/comments/{id}", kind: unreadableLiveComment},
		{method: http.MethodPut, path: "/api/v2/comments/{id}/body", kind: unreadableLiveComment, body: body, ifMatch: true},
		{method: http.MethodPatch, path: "/api/v2/messages/{id}", kind: unreadableLiveMessage, body: body},
		{method: http.MethodDelete, path: "/api/v2/messages/{id}", kind: unreadableLiveMessage},
		{label: "retracted", method: http.MethodPut, path: "/api/v2/results/{id}/state", kind: unreadableLiveResult,
			body: `{"state":"retracted",` + reason + "}", acting: true},
	}
	for _, state := range []string{"resolved", "accepted", "rejected", "open"} {
		routes = append(routes, unreadableLiveRoute{label: state, method: http.MethodPut, path: "/api/v2/comments/{id}/state",
			kind: unreadableLiveComment, body: `{"state":"` + state + `"}`, acting: state == "resolved"})
	}
	for _, kind := range []unreadableLiveKind{unreadableLiveAsk, unreadableLiveApproval} {
		answer := `"text":"An answer of the unreadable rows check.","expected_edited_at":null`
		if kind == unreadableLiveApproval {
			answer = `"selected":["Approve"],"expected_edited_at":null`
		}
		question := `{"question":"Is the row kept, reworded?"}`
		askedOf := `{"asked_of":"` + e2ePerson + `"}`
		routes = append(routes,
			unreadableLiveRoute{method: http.MethodPatch, path: "/api/v1/asks/{id}", kind: kind, body: question, acting: true},
			unreadableLiveRoute{method: http.MethodPost, path: "/api/v1/asks/{id}/resolve", kind: kind,
				body: `{"kind":"resolved",` + reason + "}", acting: true},
			unreadableLiveRoute{method: http.MethodPost, path: "/api/v1/asks/{id}/answer", kind: kind, body: "{" + answer + "}", person: true},
			unreadableLiveRoute{method: http.MethodPost, path: "/api/v1/asks/{id}/decline", kind: kind,
				body: `{"note":"Declined by the unreadable rows check."}`, person: true},
			unreadableLiveRoute{method: http.MethodPut, path: "/api/v1/asks/{id}/asked-of", kind: kind, body: askedOf, person: true},
			unreadableLiveRoute{label: "question", method: http.MethodPatch, path: "/api/v2/asks/{id}", kind: kind, body: question, acting: true},
			unreadableLiveRoute{label: "asked_of", method: http.MethodPatch, path: "/api/v2/asks/{id}", kind: kind, body: askedOf},
			unreadableLiveRoute{label: "answered", method: http.MethodPut, path: "/api/v2/asks/{id}/state", kind: kind,
				body: `{"state":"answered",` + answer + "}"},
			unreadableLiveRoute{label: "resolved", method: http.MethodPut, path: "/api/v2/asks/{id}/state", kind: kind,
				body: `{"state":"resolved",` + reason + "}", acting: true},
			unreadableLiveRoute{label: "retracted", method: http.MethodPut, path: "/api/v2/asks/{id}/state", kind: kind,
				body: `{"state":"retracted",` + reason + "}", acting: true},
			unreadableLiveRoute{label: "declined", method: http.MethodPut, path: "/api/v2/asks/{id}/state", kind: kind,
				body: `{"state":"declined","reason":"Declined by the unreadable rows check."}`},
		)
	}
	for i, route := range routes {
		label := route.method + " " + route.path
		if route.label != "" {
			label += " " + route.label
		}
		routes[i].label = label + " (" + string(route.kind) + ")"
	}
	return routes
}

// unreadableLiveCaller is one of the check's three callers on one server. A caller that is scoped
// names the private project, which its person may not read, so the scope gate passes its rows; a
// caller that is acting proves no session and is no browser, so it names the session it acts as
// in an acting route's body.
type unreadableLiveCaller struct {
	name           string
	credential     openAPILiveCredential
	scoped, acting bool
}

// unreadableLiveRow is a row no caller may read, and the author its refusal would name if it told
// a caller more than an id no row holds.
type unreadableLiveRow struct{ name, id, author string }

// unreadableLiveServer is one server of the check: its callers there, the rows no caller may read
// of each kind (the private project's, and the conversation rows of no project), and the public
// issue that every fresh row but an approval request is made on.
type unreadableLiveServer struct {
	name         string
	server       *e2eServer
	client       *http.Client
	callers      []unreadableLiveCaller
	hidden       map[unreadableLiveKind][]unreadableLiveRow
	conversation map[unreadableLiveKind]unreadableLiveRow
	readable     string
}

// unreadableLiveAnswer is an answer as the check compares two: its status, its code for a
// refusal, and its body with the request's own row id written {id}, since a /api/v2 refusal of a
// missing row names the id asked for.
type unreadableLiveAnswer struct {
	status     int
	code, body string
}

func (a unreadableLiveAnswer) String() string {
	return fmt.Sprintf("%d %q %.600s", a.status, a.code, strings.TrimSpace(a.body))
}

// TestUnreadableRowsLive holds real head and base processes to this: a caller who may not read a
// row, one of a project it does not read or one of no project whose conversation access refuses
// it, gets from each write route whose worker /api/v1 and /api/v2 share the answer of an id no row
// holds; a caller who may read the row gets the base's answer; and GET /api/v1 is the base's
// bytes. A missing input fails the proof rather than skipping a subtest.
func TestUnreadableRowsLive(t *testing.T) {
	if strings.TrimSpace(os.Getenv(storetest.DatabaseURLEnv)) == "" {
		t.Fatalf("%s is required", storetest.DatabaseURLEnv)
	}
	head := openAPILiveBinary(t, e2eDispatchBinEnv)
	base := openAPILiveBinary(t, e2eBaseBinEnv)
	t.Setenv(e2eIssuerBinEnv, openAPILiveBinary(t, e2eIssuerBinEnv))
	t.Setenv(e2eDispatchBinEnv, head)
	dispatchSlots.reserve(t, 2)
	rig := newE2ERig(t)
	settings := rig.settings(rig.atCanonical)
	client := openAPILiveClient(t, "127.0.0.1")
	servers := [2]*unreadableLiveServer{
		unreadableLiveFixtures(t, rig, client, "head", rig.start(t, head, settings)),
		unreadableLiveFixtures(t, rig, client, "base", rig.start(t, base, settings)),
	}
	routes := unreadableLiveRoutes()
	servers[0].requireUnread(t)

	t.Run("hidden-rows", func(t *testing.T) {
		for _, route := range routes {
			t.Run(route.label, func(t *testing.T) { proveUnreadableRows(t, servers[0], servers[1], route) })
		}
	})
	t.Run("readable-rows", func(t *testing.T) {
		for _, route := range routes {
			t.Run(route.label, func(t *testing.T) { proveReadableRows(t, servers, route) })
		}
	})
	t.Run("v1-index", func(t *testing.T) {
		var bodies [2][]byte
		for i, live := range servers {
			answer := readOpenAPILive(t, client, http.MethodGet, live.server.process.url("/api/v1"), e2eCanonicalHost, nil, "")
			answer.require(t, http.StatusOK, "")
			bodies[i] = answer.body
		}
		t.Logf("GET /api/v1: head %d bytes, base %d bytes", len(bodies[0]), len(bodies[1]))
		openAPILiveBodies(t, "head and base GET /api/v1", bodies[0], bodies[1])
		if !bytes.Equal(bodies[0], bodies[1]) {
			unreadableLiveIndexChanges(t, bodies[0], bodies[1])
		}
	})
}

// unreadableLiveIndexChanges names each route whose entry of GET /api/v1 the head and the base
// answer apart, or that one of them alone lists.
func unreadableLiveIndexChanges(t *testing.T, head, base []byte) {
	t.Helper()
	entries := func(body []byte) map[string]string {
		var index struct {
			Routes []json.RawMessage `json:"routes"`
		}
		if err := json.Unmarshal(body, &index); err != nil {
			t.Fatalf("GET /api/v1 answered no route index: %v", err)
		}
		byRoute := map[string]string{}
		for _, raw := range index.Routes {
			var entry struct{ Method, Path string }
			if err := json.Unmarshal(raw, &entry); err != nil {
				t.Fatalf("GET /api/v1 answered a route entry with no method and path: %v", err)
			}
			byRoute[entry.Method+" "+entry.Path] = string(raw)
		}
		return byRoute
	}
	headEntries, baseEntries := entries(head), entries(base)
	for route, entry := range headEntries {
		baseEntry, found := baseEntries[route]
		if !found {
			t.Errorf("GET /api/v1: the head lists %s and the base does not", route)
			continue
		}
		if baseEntry == entry {
			continue
		}
		at := 0
		for at < len(entry) && at < len(baseEntry) && entry[at] == baseEntry[at] {
			at++
		}
		from := max(at-80, 0)
		t.Errorf("GET /api/v1: the entry of %s differs from byte %d: head %q; base %q",
			route, at, entry[from:min(at+200, len(entry))], baseEntry[from:min(at+200, len(baseEntry))])
	}
	for route := range baseEntries {
		if _, found := headEntries[route]; !found {
			t.Errorf("GET /api/v1: the base lists %s and the head does not", route)
		}
	}
}

// unreadableLiveFixtures signs e2ePerson in at server, takes the three callers' credentials there
// and makes the check's rows. Every server makes the same rows in the same order, so an issue
// takes the same key on each. The private project's rows are made while it is still public, by
// the agent session, which reads only public projects once it is private.
func unreadableLiveFixtures(t *testing.T, rig *e2eRig, client *http.Client, name string, server *e2eServer) *unreadableLiveServer {
	t.Helper()
	signIn := server.signIn(t, e2eCanonicalHost)
	if signIn.cookie == nil {
		t.Fatalf("%s: the issuer sign-in set no session cookie: %s; %s; %s", name, signIn.started, signIn.authorized, signIn.called)
	}
	credentials := openAPILiveCredentials(t, rig, server, client, signIn.cookie)
	live := &unreadableLiveServer{name: name, server: server, client: client, hidden: map[unreadableLiveKind][]unreadableLiveRow{},
		callers: []unreadableLiveCaller{
			{name: "browser", credential: capabilityLiveCredential(t, credentials, "browser")},
			{name: "personal token", credential: capabilityLiveCredential(t, credentials, "writing-personal"), acting: true},
			{name: "project-scoped token", credential: capabilityLiveProjectScoped(rig), scoped: true},
		}}
	server.seed(t)
	live.write(t, "project "+unreadableLivePublic, "/api/v1/projects",
		map[string]any{"key": unreadableLivePublic, "name": "Readable rows", "default_assignee": e2ePerson}, nil)
	private, spec := live.issue(t, capabilityLiveProject, "The rows a caller may not read", "", true)
	for _, kind := range []unreadableLiveKind{unreadableLiveComment, unreadableLiveMessage, unreadableLiveAsk, unreadableLiveApproval} {
		live.hidden[kind] = []unreadableLiveRow{{"the " + string(kind) + " of " + private, live.row(t, kind, private, spec), e2eSession}}
	}
	child, _ := live.issue(t, unreadableLivePublic, "A child whose check is its private parent's", private, false)
	own, _ := live.result(t, private)
	second, checkIssue := live.result(t, child)
	if checkIssue != private {
		t.Fatalf("%s: the result recorded on %s names the check of %s, want %s's", name, child, checkIssue, private)
	}
	live.hidden[unreadableLiveResult] = []unreadableLiveRow{
		{"the result recorded on " + private, own, e2eSession},
		{"the result recorded on " + child + " against " + private + "'s check", second, e2eSession},
	}
	live.conversation = live.conversationRows(t, rig)
	for _, kind := range unreadableLiveConversationKinds {
		live.hidden[kind] = append(live.hidden[kind], live.conversation[kind])
	}
	server.exec(t, "project "+capabilityLiveProject+" made private",
		`update projects set visibility = 'private', owner = $2 where key = $1`, capabilityLiveProject, unreadableLiveOwner)
	live.readable, _ = live.issue(t, unreadableLivePublic, "The rows every caller reads", "", true)
	return live
}

// unreadableLiveConversationKinds are the kinds of row that a conversation of no project holds.
var unreadableLiveConversationKinds = []unreadableLiveKind{unreadableLiveMessage, unreadableLiveComment, unreadableLiveAsk}

// conversationRows makes a row of each conversation kind that no project owns and that access's
// conversation rule refuses every caller: a direct message the private project's owner sends to
// unreadableLiveStranger (MessageClause), and a comment and a question of that session on a file
// of its own conversation (ItemOwnerClause). Each rule reads the row through PartyClause, which
// holds every session party to SessionClause and SessionContentClause. While a project is private
// those pass a viewer only its own session until session_projects_filled holds its row, and once
// it does, no session that no proved write ties to a person, as none ties unreadableLiveStranger.
func (l *unreadableLiveServer) conversationRows(t *testing.T, rig *e2eRig) map[unreadableLiveKind]unreadableLiveRow {
	t.Helper()
	path := "/api/v1/agents/" + unreadableLiveStranger + "/messages"
	sent := capabilityLiveSend(t, l.client, l.server.process, unreadableLiveOwnerToken(rig), http.MethodPost, path, "",
		`{"body":"A direct message of the unreadable rows check.","delivery":"steer"}`)
	sent.require(t, http.StatusCreated, "")
	message := openAPILiveJSON[struct{ ID string }](t, sent)
	if message.ID == "" {
		t.Fatalf("%s: the direct message to session %s was answered with no id", l.name, unreadableLiveStranger)
	}
	file := l.conversationFile(t)
	// No route writes a comment or an ask on a conversation's file (ARTIFACT_AGENT_OWNED); a row an
	// older binary left is what the write routes are held to, so the two are stored as it left them.
	author := `{"kind":"session","id":"` + unreadableLiveStranger + `"}`
	l.server.exec(t, "a comment on "+file, `insert into comments (id, artifact_id, author, body) values ($1, $2, $3, $4)`,
		unreadableLiveFileComment, file, author, "A comment on a conversation file of the unreadable rows check.")
	l.server.exec(t, "a question on "+file, `insert into asks (id, artifact_id, author, question) values ($1, $2, $3, $4)`,
		unreadableLiveFileAsk, file, author, "Is the conversation file kept?")
	files := "session " + unreadableLiveStranger + "'s conversation file"
	return map[unreadableLiveKind]unreadableLiveRow{
		unreadableLiveMessage: {"the direct message from " + unreadableLiveOwner + " to session " + unreadableLiveStranger, message.ID, unreadableLiveOwner},
		unreadableLiveComment: {"the comment on " + files, unreadableLiveFileComment, unreadableLiveStranger},
		unreadableLiveAsk:     {"the question on " + files, unreadableLiveFileAsk, unreadableLiveStranger},
	}
}

// conversationFile uploads a text file to unreadableLiveStranger's conversation as that session,
// a multipart upload, since a conversation takes no document, and answers the file's id.
func (l *unreadableLiveServer) conversationFile(t *testing.T) string {
	t.Helper()
	var form bytes.Buffer
	writer := multipart.NewWriter(&form)
	part, err := writer.CreateFormFile("file", "kept.txt")
	if err == nil {
		_, err = part.Write([]byte("A file of the unreadable rows check.\n"))
	}
	if err == nil {
		err = writer.WriteField("name", "kept.txt")
	}
	if err == nil {
		err = writer.WriteField("actor", `{"kind":"session","id":"`+unreadableLiveStranger+`"}`)
	}
	if err == nil {
		err = writer.Close()
	}
	if err != nil {
		t.Fatal(err)
	}
	header := http.Header{"Authorization": {"Bearer " + dispatchTestAgentToken}, "Content-Type": {writer.FormDataContentType()}}
	answer := l.server.send(t, l.server.caller, http.MethodPost, e2eCanonical+"/api/v1/agents/"+unreadableLiveStranger+"/artifacts", header, form.String())
	var uploaded struct {
		Artifact struct{ ID string } `json:"artifact"`
	}
	if answer.status != http.StatusCreated || json.Unmarshal(answer.body, &uploaded) != nil || uploaded.Artifact.ID == "" {
		t.Fatalf("%s: upload a file to session %s's conversation: %s", l.name, unreadableLiveStranger, answer)
	}
	return uploaded.Artifact.ID
}

// requireUnread holds each caller's read of each conversation row to 404, so the row is one the
// caller may not read.
func (l *unreadableLiveServer) requireUnread(t *testing.T) {
	t.Helper()
	reads := map[unreadableLiveKind]string{
		unreadableLiveMessage: "/api/v2/messages/", unreadableLiveComment: "/api/v2/comments/", unreadableLiveAsk: "/api/v2/asks/",
	}
	for _, kind := range unreadableLiveConversationKinds {
		row := l.conversation[kind]
		path := reads[kind] + row.id
		for _, caller := range l.callers {
			read := capabilityLiveSend(t, l.client, l.server.process, caller.credential, http.MethodGet, path, "", "")
			t.Logf("%s: the %s's read of %s: %d", l.name, caller.name, row.name, read.status)
			if read.status != http.StatusNotFound {
				t.Fatalf("%s: the %s reads %s (GET %s answered %d), want 404: %.512s", l.name, caller.name, row.name, path, read.status, read.body)
			}
		}
	}
}

// unreadableLiveOwnerToken is a broker token of unreadableLiveOwner, a person no caller acts for.
func unreadableLiveOwnerToken(rig *e2eRig) openAPILiveCredential {
	const token = "unreadable-rows-owner"
	rig.broker.Says(token, ciphertoken.Introspection{
		Active: true, Session: "unreadable-rows-owner-session", Person: unreadableLiveOwner, ProjectScope: ciphertoken.ProjectScopePerson,
		Scope: "dispatch.write", ExpiresAt: time.Now().Add(time.Hour).Unix(), ClientID: ciphertoken.ExchangeClientID, Thumbprint: rig.agent.JKT(),
	})
	return openAPILiveCredential{name: "owner", headers: func(t *testing.T, method, path string) http.Header {
		return openAPILiveProof(t, rig.agent, method, e2eCanonical+path, token)
	}}
}

// write makes a row as the agent session on the shared agent token and decodes its 201 answer
// into out, where out is not nil.
func (l *unreadableLiveServer) write(t *testing.T, what, path string, fields map[string]any, out any) {
	t.Helper()
	answer := l.server.api(t, http.MethodPost, path, e2eWrite(fields))
	if answer.status != http.StatusCreated {
		t.Fatalf("%s: make %s: %s", l.name, what, answer)
	}
	if out != nil {
		if err := json.Unmarshal(answer.body, out); err != nil {
			t.Fatalf("%s: make %s: %v: %s", l.name, what, err, answer.body)
		}
	}
}

// issue makes an issue of project with a spec, under parent where it is not empty, gives it the
// Verification document of check c1 where checked, and answers its key and its spec's id.
func (l *unreadableLiveServer) issue(t *testing.T, project, title, parent string, checked bool) (string, string) {
	t.Helper()
	fields := map[string]any{"project": project, "title": title, "spec": unreadableLiveSpec, "force": true}
	if parent != "" {
		fields["parent"] = parent
	}
	var issue struct {
		Key  string `json:"key"`
		Spec string `json:"primary_artifact_id"`
	}
	l.write(t, "an issue of "+project, "/api/v1/issues", fields, &issue)
	if issue.Key == "" || issue.Spec == "" {
		t.Fatalf("%s: the issue of %s was answered with no key or no spec", l.name, project)
	}
	if checked {
		l.write(t, "the Verification document of "+issue.Key, "/api/v1/issues/"+issue.Key+"/artifacts",
			map[string]any{"name": "verification.md", "content": unreadableLiveVerification}, nil)
	}
	return issue.Key, issue.Spec
}

// row makes a row of kind on issue as the agent session and answers its id: an approval request
// is the request of the spec whose id spec holds.
func (l *unreadableLiveServer) row(t *testing.T, kind unreadableLiveKind, issue, spec string) string {
	t.Helper()
	what := "a " + string(kind) + " of " + issue
	var made struct {
		ID string `json:"id"`
	}
	switch kind {
	case unreadableLiveComment:
		l.write(t, what, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "A comment of the unreadable rows check."}, &made)
	case unreadableLiveMessage:
		l.write(t, what, "/api/v1/issues/"+issue+"/messages", map[string]any{"body": "A message of the unreadable rows check."}, &made)
	case unreadableLiveAsk:
		l.write(t, what, "/api/v1/issues/"+issue+"/asks", map[string]any{"question": "Is the row kept?"}, &made)
	case unreadableLiveApproval:
		var request struct {
			Ask struct {
				ID string `json:"id"`
			} `json:"ask"`
		}
		l.write(t, what, "/api/v1/artifacts/"+spec+"/approval-requests", map[string]any{}, &request)
		made.ID = request.Ask.ID
	case unreadableLiveResult:
		made.ID, _ = l.result(t, issue)
	}
	if made.ID == "" {
		t.Fatalf("%s: %s was answered with no id", l.name, what)
	}
	return made.ID
}

// result records a failing result of check c1 on issue as the agent session and answers its id
// and the key of the check's issue.
func (l *unreadableLiveServer) result(t *testing.T, issue string) (string, string) {
	t.Helper()
	var recorded struct {
		Result struct {
			ID            string `json:"id"`
			CheckIssueKey string `json:"check_issue_key"`
		} `json:"result"`
	}
	l.write(t, "a result of "+issue, "/api/v1/issues/"+issue+"/results", map[string]any{
		"check": "c1", "verdict": "fail", "commit": unreadableLiveCommit, "observed": "The row is not kept.",
	}, &recorded)
	if recorded.Result.ID == "" || recorded.Result.CheckIssueKey == "" {
		t.Fatalf("%s: the result of %s was answered with no id or no check issue", l.name, issue)
	}
	return recorded.Result.ID, recorded.Result.CheckIssueKey
}

// fresh makes a public row of kind for one request: on the public issue, or, for an approval
// request, which asks about a spec, of the spec of a new public issue.
func (l *unreadableLiveServer) fresh(t *testing.T, kind unreadableLiveKind) string {
	t.Helper()
	if kind == unreadableLiveApproval {
		key, spec := l.issue(t, unreadableLivePublic, "An approval request every caller reads", "", false)
		return l.row(t, kind, key, spec)
	}
	return l.row(t, kind, l.readable, "")
}

// send sends route as caller, naming the row id, under an Idempotency-Key of its own on /api/v2.
func (l *unreadableLiveServer) send(t *testing.T, caller unreadableLiveCaller, route unreadableLiveRoute, id string) unreadableLiveAnswer {
	t.Helper()
	credential := caller.credential
	if route.ifMatch {
		credential.headers = func(t *testing.T, method, path string) http.Header {
			headers := caller.credential.headers(t, method, path)
			headers.Set("If-Match", unreadableLiveETag)
			return headers
		}
	}
	key := ""
	if route.version() == "/api/v2" {
		key = "unreadable-rows-" + e2eRandom(t)
	}
	body := route.body
	if route.acting && caller.acting {
		actor := `"actor":{"kind":"session","id":"` + unreadableLiveActing + `"}`
		if body == "" {
			body = "{" + actor + "}"
		} else {
			body = "{" + actor + "," + strings.TrimPrefix(body, "{")
		}
	}
	reply := capabilityLiveSend(t, l.client, l.server.process, credential, route.method, strings.Replace(route.path, "{id}", id, 1), key, body)
	answer := unreadableLiveAnswer{status: reply.status, body: strings.ReplaceAll(string(reply.body), id, "{id}")}
	if reply.status >= http.StatusBadRequest {
		answer.code = errorCodeOf(answer.body)
	}
	return answer
}

// unreadableLiveWant is the answer an id no row holds must get: the version's own missing-row
// answer, or the scope gate's 403 PROJECT_SCOPE for a project-scoped token. A /api/v1 route that
// declares the person scope refuses that token 403 OAUTH_SCOPE_REQUIRED before the scope gate
// (gateRouteScopes), whatever its id names.
func unreadableLiveWant(route unreadableLiveRoute, caller unreadableLiveCaller) (status int, code string) {
	v1 := route.version() == "/api/v1"
	switch {
	case caller.scoped && route.person:
		return http.StatusForbidden, "OAUTH_SCOPE_REQUIRED"
	case caller.scoped:
		return http.StatusForbidden, "PROJECT_SCOPE"
	case v1 && route.kind == unreadableLiveResult:
		return http.StatusNotFound, "RESULT_NOT_FOUND"
	case v1:
		return http.StatusNotFound, "NOT_FOUND"
	}
	return http.StatusNotFound, map[unreadableLiveKind]string{
		unreadableLiveComment: "COMMENT_NOT_FOUND", unreadableLiveMessage: "MESSAGE_NOT_FOUND", unreadableLiveResult: "RESULT_NOT_FOUND",
		unreadableLiveAsk: "ASK_NOT_FOUND", unreadableLiveApproval: "ASK_NOT_FOUND",
	}[route.kind]
}

// proveUnreadableRows sends route, as each caller, to the head for an id no row holds and for each
// row of its kind that no caller may read, and holds each pair to one status, code and body. On
// /api/v1 the answer for the id no row holds is also the base's.
func proveUnreadableRows(t *testing.T, head, base *unreadableLiveServer, route unreadableLiveRoute) {
	for i, caller := range head.callers {
		status, code := unreadableLiveWant(route, caller)
		missing := head.send(t, caller, route, unreadableLiveMissing)
		t.Logf("%s, an id no row holds: %s", caller.name, missing)
		if missing.status != status || missing.code != code {
			t.Errorf("%s on %s as the %s: an id no row holds answered %s, want %d %s", route.label, route.version(), caller.name, missing, status, code)
		}
		if route.version() == "/api/v1" {
			before := base.send(t, base.callers[i], route, unreadableLiveMissing)
			if before != missing {
				t.Errorf("%s on %s as the %s: an id no row holds answered %s at the head and %s at the base, want the base's",
					route.label, route.version(), caller.name, missing, before)
			}
		}
		for _, row := range head.hidden[route.kind] {
			hidden := head.send(t, caller, route, row.id)
			t.Logf("%s, %s: %s", caller.name, row.name, hidden)
			if hidden != missing {
				author := ""
				if strings.Contains(hidden.body, row.author) {
					author = "; it names the row's author, " + row.author
				}
				t.Errorf("%s on %s as the %s: %s answered %s, and an id no row holds %s, want the same status, code and body%s",
					route.label, route.version(), caller.name, row.name, hidden, missing, author)
			}
		}
	}
}

// proveReadableRows sends route, as each caller, to the head and to the base, each time for a
// public row made for that request alone on each server, so no request meets a row an earlier
// one changed, and holds the head to the base's status, a refusal's code and, on /api/v1, a
// refusal's body.
func proveReadableRows(t *testing.T, servers [2]*unreadableLiveServer, route unreadableLiveRoute) {
	for i, caller := range servers[0].callers {
		var answers [2]unreadableLiveAnswer
		for j, live := range servers {
			answers[j] = live.send(t, live.callers[i], route, live.fresh(t, route.kind))
		}
		head, base := answers[0], answers[1]
		t.Logf("%s: head %s; base %s", caller.name, head, base)
		refused := head.status >= http.StatusBadRequest
		if head.status != base.status || (refused && head.code != base.code) || (refused && route.version() == "/api/v1" && head.body != base.body) {
			t.Errorf("%s on %s as the %s, a row the caller reads: the head answered %s and the base %s, want the base's",
				route.label, route.version(), caller.name, head, base)
		}
	}
}
