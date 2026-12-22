//go:build e2e

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The check's projects, people and rows. The private project is capabilityLiveProject, the project
// server.seed makes and the tokens of capabilityLiveProjectScoped and capabilityLiveDelegated name:
// unreadableLiveOwner owns it and its access list names nobody, so e2ePerson, for whom every caller
// but the restricted member's acts, reads none of it.
const (
	unreadableLivePublic = "PUB"
	unreadableLiveOwner  = "grace@example.test"
	// unreadableLiveRestricted is a restricted member whom no access list names, so it reads no
	// project, public ones included. unreadableLiveOther is the second person of the thread between
	// two people, to which no caller is a party.
	unreadableLiveRestricted = "heidi@example.test"
	unreadableLiveOther      = "ivan@example.test"
	unreadableLiveMissing    = "0195d1a0-5491-7000-8000-0000000dead0"
	unreadableLiveCommit     = "0123456789abcdef0123456789abcdef01234567"
	// unreadableLiveActing is the session a personal token names as its writer where a route takes
	// one from the body: no author of any row here.
	unreadableLiveActing = "0195d1a0-5491-7000-8000-0000000ac7ed"
	// unreadableLiveStranger is a session no proved write ties to anybody; unreadableLiveSweep is
	// the session of the sweep fixture, whose credential names the private project alone and acts
	// for its owner. No caller is a party to either one's conversation.
	unreadableLiveStranger     = "0195d1a0-5491-7000-8000-0000005e55e0"
	unreadableLiveFileComment  = "0195d1a0-5491-7000-8000-00000000c0de"
	unreadableLiveFileAsk      = "0195d1a0-5491-7000-8000-000000000a5c"
	unreadableLiveSweep        = "0195d1a0-5491-7000-8000-000000005eef"
	unreadableLiveSweepComment = "0195d1a0-5491-7000-8000-00000005c0de"
	unreadableLiveSweepAsk     = "0195d1a0-5491-7000-8000-00000005a5c0"
	// The sessions the owner's direct messages go to before noPartyRows restates their parties.
	unreadableLivePeopleSeed    = "0195d1a0-5491-7000-8000-0000000be0e1"
	unreadableLivePartylessSeed = "0195d1a0-5491-7000-8000-00000000a0a0"
	unreadableLiveSpec          = "# Spec\n\n:::requirement{#kept}\nThe row is kept.\n:::\n"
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

// unreadableLiveConversationKinds are the kinds of row that a conversation of no project holds.
var unreadableLiveConversationKinds = []unreadableLiveKind{unreadableLiveMessage, unreadableLiveComment, unreadableLiveAsk}

// The rows of no project that no session is a party to, by their index in noParty: the thread
// between two people, which access's conversation rule admits a full member to and refuses a
// restricted one, and the message whose parties are absent, which the head's rule judges as it
// stands (partylessRefused).
const (
	unreadableLivePeopleThread = iota
	unreadableLivePartylessMessage
)

// unreadableLiveRoute is one request the check sends, its path naming the row at {id}, with body,
// the body a caller that may write the row sends, and refused, one the route's decoder refuses.
// person is a /api/v1 route whose row declares the person scope, which no project-scoped token
// holds: a broker token naming one project carries no scope (brokerTokenActor). acting is a route
// that takes the writer of a credential proving no session from its body's actor, which a personal
// token must name there. answer is a route that answers an ask, the two an approve-only token may
// call.
type unreadableLiveRoute struct {
	label, method, path     string
	kind                    unreadableLiveKind
	body, refused           string
	ifMatch, person, acting bool
	answer                  bool
}

func (r unreadableLiveRoute) version() string {
	if strings.HasPrefix(r.path, "/api/v1/") {
		return "/api/v1"
	}
	return "/api/v2"
}

// bodyFor is the route's body as caller sends it: a caller that is acting names the session it acts
// as where the route takes one.
func (r unreadableLiveRoute) bodyFor(caller unreadableLiveCaller) string {
	if !r.acting || !caller.acting {
		return r.body
	}
	actor := `"actor":{"kind":"session","id":"` + unreadableLiveActing + `"}`
	if r.body == "" {
		return "{" + actor + "}"
	}
	return "{" + actor + "," + strings.TrimPrefix(r.body, "{")
}

// unreadableLiveRoutes are the write routes whose worker /api/v1 and /api/v2 share and hides a
// row of a project the caller may not read, on both versions: each comment state, each ask arm and
// each kind of ask a route treats apart is a request of its own.
func unreadableLiveRoutes() []unreadableLiveRoute {
	const (
		body   = `{"body":"Edited by the unreadable rows check."}`
		reason = `"reason":"Closed by the unreadable rows check."`
		// What the decoders refuse: a member of the wrong JSON type, and on a /api/v2 state route a
		// state it declares no arm for.
		badBody   = `{"body":7}`
		badActor  = `{"actor":7}`
		badReason = `{"reason":7}`
		badState  = `{"state":"unreadable-rows-no-such-state"}`
	)
	routes := []unreadableLiveRoute{
		{method: http.MethodPatch, path: "/api/v1/comments/{id}", kind: unreadableLiveComment, body: body, refused: badBody},
		{method: http.MethodDelete, path: "/api/v1/comments/{id}", kind: unreadableLiveComment, refused: badActor},
		{method: http.MethodPost, path: "/api/v1/comments/{id}/resolve", kind: unreadableLiveComment, refused: badActor, acting: true},
		{method: http.MethodPost, path: "/api/v1/comments/{id}/accept", kind: unreadableLiveComment, refused: badActor},
		{method: http.MethodPost, path: "/api/v1/comments/{id}/reject", kind: unreadableLiveComment, refused: badActor},
		{method: http.MethodPost, path: "/api/v1/comments/{id}/reopen", kind: unreadableLiveComment, refused: badActor},
		{method: http.MethodPatch, path: "/api/v1/messages/{id}", kind: unreadableLiveMessage, body: body, refused: badBody},
		{method: http.MethodDelete, path: "/api/v1/messages/{id}", kind: unreadableLiveMessage, refused: badActor},
		{method: http.MethodPost, path: "/api/v1/results/{id}/retract", kind: unreadableLiveResult, body: "{" + reason + "}", refused: badReason, acting: true},
		{method: http.MethodPatch, path: "/api/v2/comments/{id}", kind: unreadableLiveComment, body: body, refused: badBody},
		{method: http.MethodDelete, path: "/api/v2/comments/{id}", kind: unreadableLiveComment, refused: badActor},
		{method: http.MethodPut, path: "/api/v2/comments/{id}/body", kind: unreadableLiveComment, body: body, refused: badBody, ifMatch: true},
		{method: http.MethodPatch, path: "/api/v2/messages/{id}", kind: unreadableLiveMessage, body: body, refused: badBody},
		{method: http.MethodDelete, path: "/api/v2/messages/{id}", kind: unreadableLiveMessage, refused: badActor},
		{label: "retracted", method: http.MethodPut, path: "/api/v2/results/{id}/state", kind: unreadableLiveResult,
			body: `{"state":"retracted",` + reason + "}", refused: badState, acting: true},
	}
	for _, state := range []string{"resolved", "accepted", "rejected", "open"} {
		routes = append(routes, unreadableLiveRoute{label: state, method: http.MethodPut, path: "/api/v2/comments/{id}/state",
			kind: unreadableLiveComment, body: `{"state":"` + state + `"}`, refused: badState, acting: state == "resolved"})
	}
	for _, kind := range []unreadableLiveKind{unreadableLiveAsk, unreadableLiveApproval} {
		answer := `"text":"An answer of the unreadable rows check.","expected_edited_at":null`
		if kind == unreadableLiveApproval {
			answer = `"selected":["Approve"],"expected_edited_at":null`
		}
		question := `{"question":"Is the row kept, reworded?"}`
		askedOf := `{"asked_of":"` + e2ePerson + `"}`
		routes = append(routes,
			unreadableLiveRoute{method: http.MethodPatch, path: "/api/v1/asks/{id}", kind: kind, body: question, refused: `{"question":7}`, acting: true},
			unreadableLiveRoute{method: http.MethodPost, path: "/api/v1/asks/{id}/resolve", kind: kind,
				body: `{"kind":"resolved",` + reason + "}", refused: `{"kind":7,"reason":7}`, acting: true},
			unreadableLiveRoute{method: http.MethodPost, path: "/api/v1/asks/{id}/answer", kind: kind, body: "{" + answer + "}",
				refused: `{"selected":7,"expected_edited_at":null}`, person: true, answer: true},
			unreadableLiveRoute{method: http.MethodPost, path: "/api/v1/asks/{id}/decline", kind: kind,
				body: `{"note":"Declined by the unreadable rows check."}`, refused: `{"note":7}`, person: true},
			unreadableLiveRoute{method: http.MethodPut, path: "/api/v1/asks/{id}/asked-of", kind: kind, body: askedOf, refused: `{"asked_of":7}`, person: true},
			unreadableLiveRoute{label: "question", method: http.MethodPatch, path: "/api/v2/asks/{id}", kind: kind, body: question,
				refused: `{"question":7}`, acting: true},
			unreadableLiveRoute{label: "asked_of", method: http.MethodPatch, path: "/api/v2/asks/{id}", kind: kind, body: askedOf, refused: `{"asked_of":7}`},
			unreadableLiveRoute{label: "answered", method: http.MethodPut, path: "/api/v2/asks/{id}/state", kind: kind,
				body: `{"state":"answered",` + answer + "}", refused: badState, answer: true},
			unreadableLiveRoute{label: "resolved", method: http.MethodPut, path: "/api/v2/asks/{id}/state", kind: kind,
				body: `{"state":"resolved",` + reason + "}", refused: badState, acting: true},
			unreadableLiveRoute{label: "retracted", method: http.MethodPut, path: "/api/v2/asks/{id}/state", kind: kind,
				body: `{"state":"retracted",` + reason + "}", refused: badState, acting: true},
			unreadableLiveRoute{label: "declined", method: http.MethodPut, path: "/api/v2/asks/{id}/state", kind: kind,
				body: `{"state":"declined","reason":"Declined by the unreadable rows check."}`, refused: badState},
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

// unreadableLiveCaller is one of the check's callers on one server. scoped is a broker token naming
// one project and delegated the broker's delegation of one: the project gate, or the limited-token
// gate outside it, answers either for a row before any read of the row, so each is also sent a body
// the decoder refuses, and each is refused every row of no project there. acting proves no session
// and is no browser, so it names the session it acts as in an acting route's body. approveOnly is
// sent the answer routes alone, each under an Idempotency-Key, /api/v1's too. restricted is a
// restricted member's credential, which reads no project its member's access list does not name,
// public ones included. reads is a caller of the readable half, whose person reads the public
// project.
type unreadableLiveCaller struct {
	name                                                      string
	credential                                                openAPILiveCredential
	scoped, delegated, acting, approveOnly, restricted, reads bool
}

func (c unreadableLiveCaller) gated() bool { return c.scoped || c.delegated }

func (c unreadableLiveCaller) sends(route unreadableLiveRoute) bool {
	return !c.approveOnly || route.answer
}

// unreadableLiveRow is a row of the check, and what a refusal would name of it if it told a caller
// more than an id no row holds: its author, and an ordinary ask's kind, which the approve-only
// token's refusal of an ask that is no approval request names.
type unreadableLiveRow struct{ name, id, author, askKind string }

// leaks names what answer tells of the row past an id no row holds.
func (r unreadableLiveRow) leaks(answer unreadableLiveAnswer) string {
	var told []string
	if r.author != "" && strings.Contains(answer.body, r.author) {
		told = append(told, "the row's author, "+r.author)
	}
	if r.askKind != "" && strings.Contains(answer.body, "this ask is a "+r.askKind) {
		told = append(told, "the ask's kind, "+r.askKind)
	}
	if len(told) == 0 {
		return ""
	}
	return "; it names " + strings.Join(told, " and ")
}

// unreadableLiveServer is one server of the check: its callers there, in one order on every
// server; the rows no caller may read, by kind (the private project's, and the conversations' of no
// project, which conversation holds apart); the rows of a public issue, which a restricted member
// may not read; the rows of no project no session is a party to (noParty); and the public issue
// that every fresh row but an approval request is made on. partylessRefused is, at the head, for
// each caller access's conversation rule judges, whether it refuses that caller the message whose
// parties are absent.
type unreadableLiveServer struct {
	name                             string
	server                           *e2eServer
	client                           *http.Client
	callers                          []unreadableLiveCaller
	hidden, restricted, conversation map[unreadableLiveKind][]unreadableLiveRow
	noParty                          [2]unreadableLiveRow
	partylessRefused                 map[string]bool
	readable                         string
}

// admits is whether access's conversation rule admits caller to the row of no party noParty holds
// at which, though it is no party to it. The project gate refuses a credential naming a project,
// and its delegation, every row of no project first.
func (l *unreadableLiveServer) admits(caller unreadableLiveCaller, which int) bool {
	switch {
	case caller.gated():
		return false
	case which == unreadableLivePeopleThread:
		return !caller.restricted
	}
	return !l.partylessRefused[caller.name]
}

// hiddenFor are the rows of kind that caller may not read.
func (l *unreadableLiveServer) hiddenFor(caller unreadableLiveCaller, kind unreadableLiveKind) []unreadableLiveRow {
	rows := append([]unreadableLiveRow{}, l.hidden[kind]...)
	if caller.restricted {
		rows = append(rows, l.restricted[kind]...)
	}
	if kind == unreadableLiveMessage {
		for which, row := range l.noParty {
			if !l.admits(caller, which) {
				rows = append(rows, row)
			}
		}
	}
	return rows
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

// unreadableLiveMergeBaseBinEnv names the envoy-dispatch built at the head's merge base with main,
// whose GET /api/v1 v1-index holds the head's to.
const unreadableLiveMergeBaseBinEnv = "SERVED_ADDRESSES_E2E_MERGE_BASE_BIN"

// TestUnreadableRowsLive holds real head and base processes to this: a caller who may not read a
// row, one of a project its credential does not read or one of no project whose conversation rule
// refuses it, gets from each write route whose worker /api/v1 and /api/v2 share the answer of an id
// no row holds, with the body the route takes and, for a credential that names a project or is its
// delegation, with one its decoder refuses; a caller the conversation rule admits to a row of no
// project it is no party to, and a caller who may read the row, gets the base's answer; and GET
// /api/v1 is the bytes a server built at the head's merge base with main answers. The conversation
// rule is asked first, through the head's capability route, whether it refuses each caller it
// judges every conversation row the pairs name. A missing input fails the proof rather than
// skipping a subtest.
func TestUnreadableRowsLive(t *testing.T) {
	if strings.TrimSpace(os.Getenv(storetest.DatabaseURLEnv)) == "" {
		t.Fatalf("%s is required", storetest.DatabaseURLEnv)
	}
	head := openAPILiveBinary(t, e2eDispatchBinEnv)
	base := openAPILiveBinary(t, e2eBaseBinEnv)
	mergeBase := openAPILiveBinary(t, unreadableLiveMergeBaseBinEnv)
	t.Setenv(e2eIssuerBinEnv, openAPILiveBinary(t, e2eIssuerBinEnv))
	t.Setenv(e2eDispatchBinEnv, head)
	dispatchSlots.reserve(t, 3)
	rig := newE2ERig(t)
	settings := rig.settings(rig.atCanonical)
	client := openAPILiveClient(t, "127.0.0.1")
	// Each other build migrates a database of its own: one the head's migrations made can record a
	// migration's text that an older build refuses to start on.
	servers := [2]*unreadableLiveServer{
		unreadableLiveFixtures(t, rig, client, "head", rig.start(t, head, settings)),
		unreadableLiveFixtures(t, rig, client, "base", rig.startOn(t, base, storetest.Empty(t), settings)),
	}
	routes := unreadableLiveRoutes()

	if !t.Run("conversation-rule", func(t *testing.T) { proveConversationRule(t, servers[0]) }) {
		t.FailNow()
	}
	t.Run("hidden-rows", func(t *testing.T) {
		for _, route := range routes {
			t.Run(route.label, func(t *testing.T) { proveUnreadableRows(t, servers[0], servers[1], route) })
		}
	})
	t.Run("admitted-rows", func(t *testing.T) {
		for _, route := range routes {
			if route.kind == unreadableLiveMessage {
				t.Run(route.label, func(t *testing.T) { proveAdmittedRows(t, servers, route) })
			}
		}
	})
	t.Run("readable-rows", func(t *testing.T) {
		for _, route := range routes {
			t.Run(route.label, func(t *testing.T) { proveReadableRows(t, servers, route) })
		}
	})
	// GET /api/v1 is the whole route index, whose words main changes after the base commit, so it
	// is held to the head's merge base with main rather than to the base.
	t.Run("v1-index", func(t *testing.T) {
		var bodies [2][]byte
		for i, server := range []*e2eServer{servers[0].server, rig.startOn(t, mergeBase, storetest.Empty(t), settings)} {
			answer := readOpenAPILive(t, client, http.MethodGet, server.process.url("/api/v1"), e2eCanonicalHost, nil, "")
			answer.require(t, http.StatusOK, "")
			bodies[i] = answer.body
		}
		t.Logf("GET /api/v1: head %d bytes, merge base %d bytes", len(bodies[0]), len(bodies[1]))
		openAPILiveBodies(t, "head and merge base GET /api/v1", bodies[0], bodies[1])
		if !bytes.Equal(bodies[0], bodies[1]) {
			unreadableLiveIndexChanges(t, bodies[0], bodies[1])
		}
	})
}

// unreadableLiveIndexChanges names each route whose entry of GET /api/v1 the head and the merge
// base answer apart, or that one of them alone lists.
func unreadableLiveIndexChanges(t *testing.T, head, mergeBase []byte) {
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
	headEntries, mergeBaseEntries := entries(head), entries(mergeBase)
	for route, entry := range headEntries {
		mergeBaseEntry, found := mergeBaseEntries[route]
		if !found {
			t.Errorf("GET /api/v1: the head lists %s and the merge base does not", route)
			continue
		}
		if mergeBaseEntry == entry {
			continue
		}
		at := 0
		for at < len(entry) && at < len(mergeBaseEntry) && entry[at] == mergeBaseEntry[at] {
			at++
		}
		from := max(at-80, 0)
		t.Errorf("GET /api/v1: the entry of %s differs from byte %d: head %q; merge base %q",
			route, at, entry[from:min(at+200, len(entry))], mergeBaseEntry[from:min(at+200, len(mergeBaseEntry))])
	}
	for route := range mergeBaseEntries {
		if _, found := headEntries[route]; !found {
			t.Errorf("GET /api/v1: the merge base lists %s and the head does not", route)
		}
	}
}

// proveConversationRule asks the head's capability route, which writes nothing, how access's
// conversation rule judges each caller it decides for, before any pair is sent: the edit of each
// conversation row must be judged as the edit of an id no row holds, at-call TARGET_NOT_READABLE,
// the judgement of a target its caller may not read (readStepTargets reads the rule the write's
// read check reads, rowOfNoProjectReadable); and it records how the rule judges the message whose
// parties are absent. A credential that names a project, or its delegation, is refused every row
// of no project at the project gate. The approve-only token reads as its person, as the browser
// does, and no command the capability route judges answers an ask.
func proveConversationRule(t *testing.T, head *unreadableLiveServer) {
	for _, caller := range head.callers {
		if caller.gated() || caller.approveOnly {
			continue
		}
		for _, kind := range unreadableLiveConversationKinds {
			if refused, said := head.readRefused(t, caller, kind, unreadableLiveMissing); !refused {
				t.Errorf("the capability route judges the %s's edit of a %s no row holds %s, want at-call TARGET_NOT_READABLE", caller.name, kind, said)
			}
			for _, row := range head.conversation[kind] {
				refused, said := head.readRefused(t, caller, kind, row.id)
				t.Logf("%s, %s: %s", caller.name, row.name, said)
				if !refused {
					t.Errorf("the head's conversation rule admits the %s to %s: the capability route judges its edit %s, want at-call TARGET_NOT_READABLE",
						caller.name, row.name, said)
				}
			}
		}
		row := head.noParty[unreadableLivePartylessMessage]
		refused, said := head.readRefused(t, caller, unreadableLiveMessage, row.id)
		t.Logf("%s, %s: %s", caller.name, row.name, said)
		head.partylessRefused[caller.name] = refused
	}
}

// readRefused asks the capability route whether caller may edit the row of kind that id names,
// and answers true where it judges the edit at-call TARGET_NOT_READABLE, with what it said.
func (l *unreadableLiveServer) readRefused(t *testing.T, caller unreadableLiveCaller, kind unreadableLiveKind, id string) (bool, string) {
	t.Helper()
	command, target, policy := "dispatch_edit_ask", "ask", map[string]any{"question": "Is the row kept, reworded?"}
	switch kind {
	case unreadableLiveMessage:
		command, target, policy = "dispatch_edit_message", "message", map[string]any{"body": "Edited by the unreadable rows check."}
	case unreadableLiveComment:
		command, target, policy = "dispatch_edit_comment", "comment", map[string]any{"body": "Edited by the unreadable rows check."}
	}
	if caller.acting {
		policy["actor"] = map[string]string{"kind": "session", "id": unreadableLiveActing}
	}
	check := capabilityLiveSend(t, l.client, l.server.process, caller.credential, http.MethodPost, capabilityChecksPath, "",
		capabilityLiveJSON(t, map[string]any{"command": command, "targets": map[string]string{target: id}, "policy": policy}))
	check.require(t, http.StatusOK, "")
	answer := openAPILiveJSON[capabilityLiveAnswer](t, check)
	if len(answer.Steps) != 1 {
		t.Fatalf("%s as the %s answered %d steps, want one: %.1024s", check.request, caller.name, len(answer.Steps), check.body)
	}
	step := answer.Steps[0]
	return step.Verdict == "at-call" && step.Reason == "TARGET_NOT_READABLE",
		fmt.Sprintf("%s %q (reason %q)", step.Verdict, step.Code, step.Reason)
}

// send sends route as caller with body, naming the row id, under an Idempotency-Key of its own on
// /api/v2, and on /api/v1 too for an approve-only token.
func (l *unreadableLiveServer) send(t *testing.T, caller unreadableLiveCaller, route unreadableLiveRoute, id, body string) unreadableLiveAnswer {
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
	if route.version() == "/api/v2" || caller.approveOnly {
		key = "unreadable-rows-" + e2eRandom(t)
	}
	reply := capabilityLiveSend(t, l.client, l.server.process, credential, route.method, strings.Replace(route.path, "{id}", id, 1), key, body)
	answer := unreadableLiveAnswer{status: reply.status, body: strings.ReplaceAll(string(reply.body), id, "{id}")}
	if reply.status >= http.StatusBadRequest {
		answer.code = errorCodeOf(answer.body)
	}
	return answer
}

// unreadableLiveWant is the answer an id no row holds must get: the version's own missing-row
// answer; for a project-scoped token the project gate's 403 PROJECT_SCOPE, but on a /api/v1 route
// that declares the person scope, which refuses such a token 403 OAUTH_SCOPE_REQUIRED before the
// project gate (gateRouteScopes), whatever its id names; and for the delegation the 403
// DELEGATION_ONLY_TOKEN of the limited-token gate, or of the project gate on a route the
// delegation admits.
func unreadableLiveWant(route unreadableLiveRoute, caller unreadableLiveCaller) (status int, code string) {
	v1 := route.version() == "/api/v1"
	switch {
	case caller.delegated:
		return http.StatusForbidden, "DELEGATION_ONLY_TOKEN"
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
// row of its kind that the caller may not read (hiddenFor), and holds each pair to one status, code
// and body; a credential that names a project, and the delegation, send each pair a second time
// with a body the decoder refuses. On /api/v1 the answer for the id no row holds is also the base's.
func proveUnreadableRows(t *testing.T, head, base *unreadableLiveServer, route unreadableLiveRoute) {
	for i, caller := range head.callers {
		if !caller.sends(route) {
			continue
		}
		status, code := unreadableLiveWant(route, caller)
		bodies := []struct{ what, body string }{{"", route.bodyFor(caller)}}
		if caller.gated() {
			bodies = append(bodies, struct{ what, body string }{" with a body the decoder refuses", route.refused})
		}
		for j, sent := range bodies {
			missing := head.send(t, caller, route, unreadableLiveMissing, sent.body)
			t.Logf("%s%s, an id no row holds: %s", caller.name, sent.what, missing)
			if missing.status != status || missing.code != code {
				t.Errorf("%s on %s as the %s%s: an id no row holds answered %s, want %d %s",
					route.label, route.version(), caller.name, sent.what, missing, status, code)
			}
			if j == 0 && route.version() == "/api/v1" {
				before := base.send(t, base.callers[i], route, unreadableLiveMissing, sent.body)
				if before != missing {
					t.Errorf("%s on %s as the %s: an id no row holds answered %s at the head and %s at the base, want the base's",
						route.label, route.version(), caller.name, missing, before)
				}
			}
			for _, row := range head.hiddenFor(caller, route.kind) {
				hidden := head.send(t, caller, route, row.id, sent.body)
				t.Logf("%s%s, %s: %s", caller.name, sent.what, row.name, hidden)
				if hidden != missing {
					t.Errorf("%s on %s as the %s%s: %s answered %s, and an id no row holds %s, want the same status, code and body%s",
						route.label, route.version(), caller.name, sent.what, row.name, hidden, missing, row.leaks(hidden))
				}
			}
		}
	}
}

// proveAdmittedRows sends route, as each caller access's conversation rule admits to a row of no
// project it is no party to, to that row at the head and at the base, the same row on each in the
// same order, and holds the head to the base's answer (requireBaseAnswer): today's answer,
// NOT_AUTHOR among them.
func proveAdmittedRows(t *testing.T, servers [2]*unreadableLiveServer, route unreadableLiveRoute) {
	head, base := servers[0], servers[1]
	for i, caller := range head.callers {
		if !caller.sends(route) {
			continue
		}
		for which, row := range head.noParty {
			if !head.admits(caller, which) {
				continue
			}
			body := route.bodyFor(caller)
			requireBaseAnswer(t, route, caller, row.name,
				head.send(t, caller, route, row.id, body), base.send(t, base.callers[i], route, base.noParty[which].id, body))
		}
	}
}

// proveReadableRows sends route, as each caller whose person reads the public project, to the head
// and to the base, each time for a public row made for that request alone on each server, so no
// request meets a row an earlier one changed, and holds the head to the base's answer
// (requireBaseAnswer).
func proveReadableRows(t *testing.T, servers [2]*unreadableLiveServer, route unreadableLiveRoute) {
	for i, caller := range servers[0].callers {
		if !caller.reads || !caller.sends(route) {
			continue
		}
		var answers [2]unreadableLiveAnswer
		for j, live := range servers {
			answers[j] = live.send(t, live.callers[i], route, live.fresh(t, route.kind), route.bodyFor(caller))
		}
		requireBaseAnswer(t, route, caller, "a row the caller reads", answers[0], answers[1])
	}
}

// requireBaseAnswer holds the head's answer to the base's status, a refusal's code and, on /api/v1,
// a refusal's body.
func requireBaseAnswer(t *testing.T, route unreadableLiveRoute, caller unreadableLiveCaller, what string, head, base unreadableLiveAnswer) {
	t.Helper()
	t.Logf("%s, %s: head %s; base %s", caller.name, what, head, base)
	refused := head.status >= http.StatusBadRequest
	if head.status != base.status || (refused && head.code != base.code) || (refused && route.version() == "/api/v1" && head.body != base.body) {
		t.Errorf("%s on %s as the %s, %s: the head answered %s and the base %s, want the base's",
			route.label, route.version(), caller.name, what, head, base)
	}
}

// unreadableLiveFixtures signs e2ePerson in at server, takes the callers' credentials there and
// makes the check's rows. Every server makes the same rows in the same order, so an issue takes the
// same key on each. The private project's rows are made while it is still public, by the agent
// session, which reads only public projects once it is private.
func unreadableLiveFixtures(t *testing.T, rig *e2eRig, client *http.Client, name string, server *e2eServer) *unreadableLiveServer {
	t.Helper()
	signIn := server.signIn(t, e2eCanonicalHost)
	if signIn.cookie == nil {
		t.Fatalf("%s: the issuer sign-in set no session cookie: %s; %s; %s", name, signIn.started, signIn.authorized, signIn.called)
	}
	live := &unreadableLiveServer{name: name, server: server, client: client,
		callers: unreadableLiveCallers(t, rig, openAPILiveCredentials(t, rig, server, client, signIn.cookie)),
		hidden:  map[unreadableLiveKind][]unreadableLiveRow{}, restricted: map[unreadableLiveKind][]unreadableLiveRow{},
		conversation: map[unreadableLiveKind][]unreadableLiveRow{}, partylessRefused: map[string]bool{}}
	server.seed(t)
	server.exec(t, "the restricted member's people row",
		`insert into people (email, member_kind) values ($1, 'restricted') on conflict (email) do update set member_kind = 'restricted'`,
		unreadableLiveRestricted)
	live.write(t, "project "+unreadableLivePublic, "/api/v1/projects",
		map[string]any{"key": unreadableLivePublic, "name": "Readable rows", "default_assignee": e2ePerson}, nil)
	private, spec := live.issue(t, capabilityLiveProject, "The rows a caller may not read", "", true)
	live.issueRows(t, live.hidden, private, spec)
	child, _ := live.issue(t, unreadableLivePublic, "A child whose check is its private parent's", private, false)
	own, _ := live.result(t, private)
	second, checkIssue := live.result(t, child)
	if checkIssue != private {
		t.Fatalf("%s: the result recorded on %s names the check of %s, want %s's", name, child, checkIssue, private)
	}
	live.hidden[unreadableLiveResult] = []unreadableLiveRow{
		{name: "the result recorded on " + private, id: own, author: e2eSession},
		{name: "the result recorded on " + child + " against " + private + "'s check", id: second, author: e2eSession},
	}
	public, publicSpec := live.issue(t, unreadableLivePublic, "The rows a restricted member may not read", "", true)
	live.issueRows(t, live.restricted, public, publicSpec)
	publicResult, _ := live.result(t, public)
	live.restricted[unreadableLiveResult] = []unreadableLiveRow{{name: "the result recorded on " + public, id: publicResult, author: e2eSession}}
	for kind, rows := range live.conversationRows(t, rig) {
		live.conversation[kind] = rows
		live.hidden[kind] = append(live.hidden[kind], rows...)
	}
	live.noParty = live.noPartyRows(t, rig)
	server.exec(t, "project "+capabilityLiveProject+" made private",
		`update projects set visibility = 'private', owner = $2 where key = $1`, capabilityLiveProject, unreadableLiveOwner)
	live.readable, _ = live.issue(t, unreadableLivePublic, "The rows every caller reads", "", true)
	return live
}

// unreadableLiveCallers are the check's callers on one server: e2ePerson's browser sign-in,
// personal token, broker token naming the private project, the broker's delegation of that project
// and approve-only token; and the restricted member's broker token naming the public project and
// broker token naming none.
func unreadableLiveCallers(t *testing.T, rig *e2eRig, credentials []openAPILiveCredential) []unreadableLiveCaller {
	t.Helper()
	return []unreadableLiveCaller{
		{name: "browser", credential: capabilityLiveCredential(t, credentials, "browser"), reads: true},
		{name: "personal token", credential: capabilityLiveCredential(t, credentials, "writing-personal"), acting: true, reads: true},
		{name: "project-scoped token", credential: capabilityLiveProjectScoped(rig), scoped: true, reads: true},
		{name: "restricted member's project-scoped token", scoped: true, restricted: true, credential: unreadableLiveBroker(rig,
			"unreadable-rows-restricted-scoped", "unreadable-rows-restricted-scoped-session", unreadableLiveRestricted,
			ciphertoken.ProjectScopeNamed, unreadableLivePublic)},
		{name: "delegated token", credential: capabilityLiveDelegated(rig), delegated: true},
		{name: "approve-only token", credential: capabilityLiveCredential(t, credentials, "approve-only"), approveOnly: true, reads: true},
		{name: "restricted member's token", restricted: true, credential: unreadableLiveBroker(rig,
			"unreadable-rows-restricted", "unreadable-rows-restricted-session", unreadableLiveRestricted, ciphertoken.ProjectScopePerson, "")},
	}
}

// unreadableLiveBroker is the broker token named token of person's session, under projectScope
// and, for a named token, the one project project, bound to the agent's key.
func unreadableLiveBroker(rig *e2eRig, token, session, person, projectScope, project string) openAPILiveCredential {
	answer := ciphertoken.Introspection{
		Active: true, Session: session, Person: person, ProjectScope: projectScope, Scope: "dispatch.write",
		ExpiresAt: time.Now().Add(time.Hour).Unix(), ClientID: ciphertoken.ExchangeClientID, Thumbprint: rig.agent.JKT(),
	}
	if project != "" {
		answer.Projects = []string{project}
	}
	rig.broker.Says(token, answer)
	return openAPILiveCredential{name: token, headers: func(t *testing.T, method, path string) http.Header {
		return openAPILiveProof(t, rig.agent, method, e2eCanonical+path, token)
	}}
}

// unreadableLiveOwnerToken is the owner's broker token, scoped to its person, a person no caller
// acts for.
func unreadableLiveOwnerToken(rig *e2eRig) openAPILiveCredential {
	return unreadableLiveBroker(rig, "unreadable-rows-owner", "unreadable-rows-owner-session", unreadableLiveOwner, ciphertoken.ProjectScopePerson, "")
}

// issueRows makes, as the agent session, a comment, a message, a question and the approval
// request of its spec on issue, into rows by kind.
func (l *unreadableLiveServer) issueRows(t *testing.T, rows map[unreadableLiveKind][]unreadableLiveRow, issue, spec string) {
	t.Helper()
	for _, kind := range []unreadableLiveKind{unreadableLiveComment, unreadableLiveMessage, unreadableLiveAsk, unreadableLiveApproval} {
		row := unreadableLiveRow{name: "the " + string(kind) + " of " + issue, id: l.row(t, kind, issue, spec), author: e2eSession}
		if kind == unreadableLiveAsk {
			row.askKind = "question"
		}
		rows[kind] = []unreadableLiveRow{row}
	}
}

// conversationRows makes the rows of two conversations of no project, each of a session no caller
// is a party to: a direct message the private project's owner sends the session, and a comment
// and a question of the session on a file of its own conversation. One session is
// unreadableLiveStranger, whose file the agent session uploads as it, so no proved write ties it to
// anybody. The other is the sweep fixture's, unreadableLiveSweep, which uploads its file on its own
// credential, which names the private project and acts for its owner, who sends it the message.
// No route writes a comment or an ask on a conversation's file (ARTIFACT_AGENT_OWNED); a row an
// older build left is what the write routes are held to, so the two are stored as it left them.
func (l *unreadableLiveServer) conversationRows(t *testing.T, rig *e2eRig) map[unreadableLiveKind][]unreadableLiveRow {
	t.Helper()
	agent := openAPILiveCredential{name: "shared agent", headers: func(*testing.T, string, string) http.Header {
		return http.Header{"Authorization": {"Bearer " + dispatchTestAgentToken}}
	}}
	sweep := unreadableLiveBroker(rig, "unreadable-rows-sweep", unreadableLiveSweep, unreadableLiveOwner, ciphertoken.ProjectScopeNamed, capabilityLiveProject)
	rows := map[unreadableLiveKind][]unreadableLiveRow{}
	for _, conversation := range []struct {
		session, comment, ask, what string
		uploader                    openAPILiveCredential
		namesActor                  bool
	}{
		{unreadableLiveStranger, unreadableLiveFileComment, unreadableLiveFileAsk, "session " + unreadableLiveStranger, agent, true},
		{unreadableLiveSweep, unreadableLiveSweepComment, unreadableLiveSweepAsk,
			"session " + unreadableLiveSweep + ", whose credential names " + capabilityLiveProject + ",", sweep, false},
	} {
		message := l.direct(t, rig, conversation.session)
		file := l.conversationFile(t, conversation.session, conversation.uploader, conversation.namesActor)
		author := `{"kind":"session","id":"` + conversation.session + `"}`
		l.server.exec(t, "a comment on "+file, `insert into comments (id, artifact_id, author, body) values ($1, $2, $3, $4)`,
			conversation.comment, file, author, "A comment on a conversation file of the unreadable rows check.")
		l.server.exec(t, "a question on "+file, `insert into asks (id, artifact_id, author, question) values ($1, $2, $3, $4)`,
			conversation.ask, file, author, "Is the conversation file kept?")
		files := conversation.what + "'s conversation file"
		rows[unreadableLiveMessage] = append(rows[unreadableLiveMessage], unreadableLiveRow{
			name: "the direct message from " + unreadableLiveOwner + " to " + conversation.what, id: message, author: unreadableLiveOwner})
		rows[unreadableLiveComment] = append(rows[unreadableLiveComment], unreadableLiveRow{
			name: "the comment on " + files, id: conversation.comment, author: conversation.session})
		rows[unreadableLiveAsk] = append(rows[unreadableLiveAsk], unreadableLiveRow{
			name: "the question on " + files, id: conversation.ask, author: conversation.session, askKind: "question"})
	}
	return rows
}

// noPartyRows makes the two rows of no project that no session is a party to, by their index: a
// thread between the owner and unreadableLiveOther, and a message whose parties are absent, which
// passes no viewer but the server's while a project is private (access.PartyClause). No route
// writes a message between two people, nor one whose node names no party, so each is a direct
// message the owner sends whose target and node parties are then restated as an older build left
// them.
func (l *unreadableLiveServer) noPartyRows(t *testing.T, rig *e2eRig) [2]unreadableLiveRow {
	t.Helper()
	people := l.direct(t, rig, unreadableLivePeopleSeed)
	unreadableLiveChange(t, l.server, "the target of the thread between two people", `update messages set target = $2 where id = $1`,
		people, "person:"+unreadableLiveOther)
	unreadableLiveChange(t, l.server, "the parties of the thread between two people",
		`update graph_nodes set parties = $2 where kind = 'message' and id = $1`,
		people, []string{"person:" + unreadableLiveOwner, "person:" + unreadableLiveOther})
	partyless := l.direct(t, rig, unreadableLivePartylessSeed)
	unreadableLiveChange(t, l.server, "the parties of the message whose parties are absent",
		`update graph_nodes set parties = null where kind = 'message' and id = $1`, partyless)
	var rows [2]unreadableLiveRow
	rows[unreadableLivePeopleThread] = unreadableLiveRow{
		name: "the thread between " + unreadableLiveOwner + " and " + unreadableLiveOther, id: people, author: unreadableLiveOwner}
	rows[unreadableLivePartylessMessage] = unreadableLiveRow{
		name: "the message from " + unreadableLiveOwner + " whose parties are absent", id: partyless, author: unreadableLiveOwner}
	return rows
}

// direct sends a direct message from the owner to session's conversation and answers its id.
func (l *unreadableLiveServer) direct(t *testing.T, rig *e2eRig, session string) string {
	t.Helper()
	sent := capabilityLiveSend(t, l.client, l.server.process, unreadableLiveOwnerToken(rig), http.MethodPost, "/api/v1/agents/"+session+"/messages", "",
		`{"body":"A direct message of the unreadable rows check.","delivery":"steer"}`)
	sent.require(t, http.StatusCreated, "")
	message := openAPILiveJSON[struct{ ID string }](t, sent)
	if message.ID == "" {
		t.Fatalf("%s: the direct message to session %s was answered with no id", l.name, session)
	}
	return message.ID
}

// conversationFile uploads a text file to session's conversation as uploader, a multipart upload,
// since a conversation takes no document, and answers the file's id. An uploader that proves no
// session names session as its actor.
func (l *unreadableLiveServer) conversationFile(t *testing.T, session string, uploader openAPILiveCredential, namesActor bool) string {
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
	if err == nil && namesActor {
		err = writer.WriteField("actor", `{"kind":"session","id":"`+session+`"}`)
	}
	if err == nil {
		err = writer.Close()
	}
	if err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/agents/" + session + "/artifacts"
	header := uploader.headers(t, http.MethodPost, path)
	header.Set("Content-Type", writer.FormDataContentType())
	answer := l.server.send(t, l.server.caller, http.MethodPost, e2eCanonical+path, header, form.String())
	var uploaded struct {
		Artifact struct{ ID string } `json:"artifact"`
	}
	if answer.status != http.StatusCreated || json.Unmarshal(answer.body, &uploaded) != nil || uploaded.Artifact.ID == "" {
		t.Fatalf("%s: upload a file to session %s's conversation as the %s: %s", l.name, session, uploader.name, answer)
	}
	return uploaded.Artifact.ID
}

// unreadableLiveChange runs statement with args on server's database and fails unless it changed
// exactly one row: a row the server wrote, restated as no route writes it.
func unreadableLiveChange(t *testing.T, server *e2eServer, what, statement string, args ...any) {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), server.process.databaseURL)
	if err != nil {
		t.Fatalf("connect to the process's database to store %s: %v", what, err)
	}
	defer conn.Close(context.Background())
	changed, err := conn.Exec(t.Context(), statement, args...)
	if err != nil {
		t.Fatalf("store %s: %v", what, err)
	}
	if changed.RowsAffected() != 1 {
		t.Fatalf("store %s: %d rows changed, want 1", what, changed.RowsAffected())
	}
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
