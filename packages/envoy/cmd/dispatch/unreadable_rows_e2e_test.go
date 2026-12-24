//go:build e2e

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"mime/multipart"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	unreadableLivePublic        = "PUB"
	unreadableLiveOwner         = "grace@example.test"
	unreadableLiveRestricted    = "heidi@example.test"
	unreadableLiveOther         = "ivan@example.test"
	unreadableLiveMissing       = "0195d1a0-5491-7000-8000-0000000dead0"
	unreadableLiveCommit        = "0123456789abcdef0123456789abcdef01234567"
	unreadableLiveActing        = "0195d1a0-5491-7000-8000-0000000ac7ed"
	unreadableLiveStranger      = "0195d1a0-5491-7000-8000-0000005e55e0"
	unreadableLiveFileComment   = "0195d1a0-5491-7000-8000-00000000c0de"
	unreadableLiveFileAsk       = "0195d1a0-5491-7000-8000-000000000a5c"
	unreadableLiveSweep         = "0195d1a0-5491-7000-8000-000000005eef"
	unreadableLiveSweepComment  = "0195d1a0-5491-7000-8000-00000005c0de"
	unreadableLiveSweepAsk      = "0195d1a0-5491-7000-8000-00000005a5c0"
	unreadableLivePeopleSeed    = "0195d1a0-5491-7000-8000-0000000be0e1"
	unreadableLivePartylessSeed = "0195d1a0-5491-7000-8000-00000000a0a0"
	unreadableLiveSpec          = "# Spec\n\n:::requirement{#kept}\nThe row is kept.\n:::\n"
	unreadableLiveVerification  = ":::check{#c1 negative_control=\"A row that is not kept.\"}\nThe row is kept.\n:::\n"
	unreadableLiveETag          = `"unreadable-rows"`
)

type unreadableLiveKind string

const (
	unreadableLiveComment  unreadableLiveKind = "comment"
	unreadableLiveMessage  unreadableLiveKind = "message"
	unreadableLiveResult   unreadableLiveKind = "result"
	unreadableLiveAsk      unreadableLiveKind = "ask"
	unreadableLiveApproval unreadableLiveKind = "approval request"
)

var unreadableLiveConversationKinds = []unreadableLiveKind{unreadableLiveMessage, unreadableLiveComment, unreadableLiveAsk}

const (
	unreadableLivePeopleThread = iota
	unreadableLivePartylessMessage
)

type unreadableLiveRoute struct {
	label, method, path     string
	kind                    unreadableLiveKind
	body, refused           string
	ifMatch, person, acting bool
	answer, handsOn         bool
}

func (r unreadableLiveRoute) version() string {
	if strings.HasPrefix(r.path, "/api/v1/") {
		return "/api/v1"
	}
	return "/api/v2"
}

func (r unreadableLiveRoute) bodyFor(caller unreadableLiveCaller) string {
	if r.handsOn && caller.restricted && !caller.gated() {
		return `{"asked_of":"` + unreadableLiveRestricted + `"}`
	}
	if !r.acting || !caller.acting {
		return r.body
	}
	actor := `"actor":{"kind":"session","id":"` + unreadableLiveActing + `"}`
	if r.body == "" {
		return "{" + actor + "}"
	}
	return "{" + actor + "," + strings.TrimPrefix(r.body, "{")
}

func unreadableLiveRoutes() []unreadableLiveRoute {
	const (
		body      = `{"body":"Edited by the unreadable rows check."}`
		reason    = `"reason":"Closed by the unreadable rows check."`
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
			unreadableLiveRoute{method: http.MethodPut, path: "/api/v1/asks/{id}/asked-of", kind: kind, body: askedOf, refused: `{"asked_of":7}`, person: true,
				handsOn: true},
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

type unreadableLiveCaller struct {
	name                                                      string
	credential                                                openAPILiveCredential
	scoped, delegated, acting, approveOnly, restricted, reads bool
}

func (c unreadableLiveCaller) gated() bool { return c.scoped || c.delegated }

func (c unreadableLiveCaller) sends(route unreadableLiveRoute) bool {
	return !c.approveOnly || route.answer
}

type unreadableLiveRow struct{ name, id, author, askKind string }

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

type unreadableLiveServer struct {
	name                             string
	server                           *e2eServer
	hooks                            *dispatchProcess
	client                           *http.Client
	callers                          []unreadableLiveCaller
	hidden, restricted, conversation map[unreadableLiveKind][]unreadableLiveRow
	noParty                          [2]unreadableLiveRow
	partylessRefused                 map[string]bool
	readable                         string
}

func (l *unreadableLiveServer) admits(caller unreadableLiveCaller, which int) bool {
	if which == unreadableLivePartylessMessage {
		return !l.partylessRefused[caller.name]
	}
	return !caller.gated() && !caller.restricted
}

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

type unreadableLiveAnswer struct {
	status     int
	code, body string
}

func (a unreadableLiveAnswer) String() string {
	return fmt.Sprintf("%d %q %.600s", a.status, a.code, strings.TrimSpace(a.body))
}

const unreadableLiveMergeBaseBinEnv = "SERVED_ADDRESSES_E2E_MERGE_BASE_BIN"

func TestUnreadableRowsLive(t *testing.T) {
	if strings.TrimSpace(os.Getenv(storetest.DatabaseURLEnv)) == "" {
		t.Fatalf("%s is required", storetest.DatabaseURLEnv)
	}
	head := openAPILiveBinary(t, e2eDispatchBinEnv)
	mergeBase := openAPILiveBinary(t, unreadableLiveMergeBaseBinEnv)
	t.Setenv(e2eIssuerBinEnv, openAPILiveBinary(t, e2eIssuerBinEnv))
	t.Setenv(e2eDispatchBinEnv, head)
	dispatchSlots.reserve(t, 3)
	rig := newE2ERig(t)
	settings := rig.settings(rig.atCanonical)
	settings["DISPATCH_SIGNING_KEY"] = e2eRandom(t)
	client := openAPILiveClient(t, "127.0.0.1")
	servers := [2]*unreadableLiveServer{
		unreadableLiveFixtures(t, rig, client, "head", unreadableStart(t, rig, head, storetest.Open(t).Pool.Config().ConnString(), settings, false)),
		unreadableLiveFixtures(t, rig, client, "merge base", unreadableStart(t, rig, mergeBase, storetest.Empty(t), settings, false)),
	}
	servers[0].hooks = unreadableStart(t, rig, head, servers[0].server.process.databaseURL, settings, true).process
	unreadableLiveSameCredentials(t, servers[0].server.process, servers[0].hooks)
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
	t.Run("v1-index", func(t *testing.T) {
		var bodies [2][]byte
		for i, live := range servers {
			server := live.server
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

var unreadableLiveProcessOwn = []string{"HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "DISPATCH_PORT", "DISPATCH_LISTEN_FD", "DISPATCH_WEB_DIST"}

func unreadableLiveSameCredentials(t *testing.T, served, hooked *dispatchProcess) {
	t.Helper()
	environment := func(process *dispatchProcess) map[string]string {
		held := map[string]string{}
		for _, entry := range process.Cmd.Env {
			name, value, _ := strings.Cut(entry, "=")
			held[name] = value
		}
		return held
	}
	digest := func(process *dispatchProcess) string {
		content, err := os.ReadFile(process.Cmd.Path)
		if err != nil {
			t.Fatalf("read the binary %s: %v", process.Cmd.Path, err)
		}
		sum := sha256.Sum256(content)
		return hex.EncodeToString(sum[:])
	}
	servedSum, hookedSum := digest(served), digest(hooked)
	t.Logf("the pair-serving head: pid %d, binary %s, sha256 %s, port %d, database %s",
		served.Cmd.Process.Pid, served.Cmd.Path, servedSum, served.port, served.database)
	t.Logf("the read-check process: pid %d, binary %s, sha256 %s, port %d, database %s",
		hooked.Cmd.Process.Pid, hooked.Cmd.Path, hookedSum, hooked.port, hooked.database)
	if servedSum != hookedSum {
		t.Errorf("the read-check process runs a binary of sha256 %s, and the pair-serving head one of %s, want one binary", hookedSum, servedSum)
	}
	servedEnv, hookedEnv := environment(served), environment(hooked)
	names := map[string]bool{}
	for name := range servedEnv {
		names[name] = true
	}
	for name := range hookedEnv {
		names[name] = true
	}
	shown := func(held map[string]string, name string) string {
		if value, set := held[name]; set {
			return strconv.Quote(value)
		}
		return "unset"
	}
	var same []string
	for _, name := range slices.Sorted(maps.Keys(names)) {
		servedValue, servedSet := servedEnv[name]
		hookedValue, hookedSet := hookedEnv[name]
		switch {
		case servedSet == hookedSet && servedValue == hookedValue:
			same = append(same, name)
		case name == "DISPATCH_TEST_HOOKS" || slices.Contains(unreadableLiveProcessOwn, name):
			t.Logf("the environments differ in %s: the pair-serving head %s, the read-check process %s", name, shown(servedEnv, name), shown(hookedEnv, name))
		default:
			t.Errorf("the environments differ in %s, which only DISPATCH_TEST_HOOKS and each process's own %v may: the pair-serving head %s, the read-check process %s",
				name, unreadableLiveProcessOwn, shown(servedEnv, name), shown(hookedEnv, name))
		}
	}
	if _, set := servedEnv["DISPATCH_TEST_HOOKS"]; set || hookedEnv["DISPATCH_TEST_HOOKS"] != "1" {
		t.Errorf("DISPATCH_TEST_HOOKS is %s at the pair-serving head and %s at the read-check process, want unset and \"1\"",
			shown(servedEnv, "DISPATCH_TEST_HOOKS"), shown(hookedEnv, "DISPATCH_TEST_HOOKS"))
	}
	t.Logf("the environments hold the same value of %s", strings.Join(same, ", "))
}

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

func proveConversationRule(t *testing.T, head *unreadableLiveServer) {
	readable := map[unreadableLiveKind]string{}
	for _, kind := range unreadableLiveConversationKinds {
		readable[kind] = head.fresh(t, kind)
	}
	for _, caller := range head.callers {
		for _, kind := range unreadableLiveConversationKinds {
			if admitted := head.readCheck(t, caller, kind, readable[kind]); admitted != caller.reads {
				t.Errorf("the head's read check admits the %s to a %s of %s: %t, want %t, as the test sends it a readable-row pair",
					caller.name, kind, head.readable, admitted, caller.reads)
			}
			for _, row := range head.conversation[kind] {
				admitted := head.readCheck(t, caller, kind, row.id)
				t.Logf("%s, %s: the head's read check admits it: %t", caller.name, row.name, admitted)
				if admitted {
					t.Errorf("the head's conversation rule admits the %s to %s, want it refused", caller.name, row.name)
				}
			}
		}
		row := head.noParty[unreadableLivePartylessMessage]
		admitted := head.readCheck(t, caller, unreadableLiveMessage, row.id)
		t.Logf("%s, %s: the head's read check admits it: %t", caller.name, row.name, admitted)
		head.partylessRefused[caller.name] = !admitted
	}
}

var unreadableLiveReadCheckKinds = map[unreadableLiveKind]string{
	unreadableLiveMessage: "message", unreadableLiveComment: "comment", unreadableLiveAsk: "ask",
	unreadableLiveApproval: "ask", unreadableLiveResult: "result",
}

func (l *unreadableLiveServer) readCheck(t *testing.T, caller unreadableLiveCaller, kind unreadableLiveKind, id string) bool {
	t.Helper()
	path := "/api/v2/_test/read-check/" + unreadableLiveReadCheckKinds[kind] + "/" + id
	answer := capabilityLiveSend(t, l.client, l.hooks, caller.credential, http.MethodGet, path, "", "")
	answer.require(t, http.StatusOK, "")
	read := openAPILiveJSON[struct {
		Admitted *bool `json:"admitted"`
	}](t, answer)
	if read.Admitted == nil {
		t.Fatalf("%s as the %s answered no admitted: %.512s", answer.request, caller.name, answer.body)
	}
	return *read.Admitted
}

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

func proveReadableRows(t *testing.T, servers [2]*unreadableLiveServer, route unreadableLiveRoute) {
	head, base := servers[0], servers[1]
	for i, caller := range head.callers {
		if !caller.sends(route) {
			continue
		}
		id := head.fresh(t, route.kind)
		admitted := head.readCheck(t, caller, route.kind, id)
		t.Logf("%s, a row the head's read check is asked about: admitted %t", caller.name, admitted)
		if admitted != caller.reads {
			t.Errorf("%s on %s: the head's read check admits the %s to a %s of the readable rows: %t, and the test sends it a readable-row pair: %t",
				route.label, route.version(), caller.name, route.kind, admitted, caller.reads)
		}
		if !caller.reads {
			continue
		}
		body := route.bodyFor(caller)
		requireBaseAnswer(t, route, caller, "a row the caller reads",
			head.send(t, caller, route, id, body), base.send(t, base.callers[i], route, base.fresh(t, route.kind), body))
	}
}

func requireBaseAnswer(t *testing.T, route unreadableLiveRoute, caller unreadableLiveCaller, what string, head, base unreadableLiveAnswer) {
	t.Helper()
	t.Logf("%s, %s: head %s; base %s", caller.name, what, head, base)
	refused := head.status >= http.StatusBadRequest
	if head.status != base.status || (refused && head.code != base.code) || (refused && route.version() == "/api/v1" && head.body != base.body) {
		t.Errorf("%s on %s as the %s, %s: the head answered %s and the base %s, want the base's",
			route.label, route.version(), caller.name, what, head, base)
	}
}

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

func unreadableLiveCallers(t *testing.T, rig *e2eRig, credentials []openAPILiveCredential) []unreadableLiveCaller {
	t.Helper()
	return []unreadableLiveCaller{
		{name: "browser", credential: capabilityLiveCredential(t, credentials, "browser"), reads: true},
		{name: "personal token", credential: capabilityLiveCredential(t, credentials, "writing-personal"), acting: true, reads: true},
		{name: "project-scoped token", credential: capabilityLiveProjectScoped(rig), scoped: true, reads: true},
		{name: "restricted member's project-scoped token", scoped: true, restricted: true, credential: unreadableLiveBroker(rig,
			"unreadable-rows-restricted-scoped", "unreadable-rows-restricted-scoped-session", unreadableLiveRestricted,
			ciphertoken.ProjectScopeNamed, unreadableLivePublic)},
		{name: "delegated token", credential: capabilityLiveDelegated(rig), delegated: true, reads: true},
		{name: "approve-only token", credential: capabilityLiveCredential(t, credentials, "approve-only"), approveOnly: true, reads: true},
		{name: "restricted member's token", restricted: true, credential: unreadableLiveBroker(rig,
			"unreadable-rows-restricted", "unreadable-rows-restricted-session", unreadableLiveRestricted, ciphertoken.ProjectScopePerson, "")},
	}
}

func unreadableLiveBroker(rig *e2eRig, token, session, person, projectScope, project string) openAPILiveCredential {
	answer := ciphertoken.Introspection{
		Active: true, Session: session, Person: person, ProjectScope: projectScope, Scope: "dispatch.write",
		ExpiresAt: time.Now().Add(time.Hour).Unix(), ValidFor: new(int64(8)), ClientID: ciphertoken.ExchangeClientID, Thumbprint: rig.agent.JKT(),
	}
	if project != "" {
		answer.Projects = []string{project}
	}
	rig.broker.Says(token, answer)
	return openAPILiveCredential{name: token, headers: func(t *testing.T, method, path string) http.Header {
		return openAPILiveProof(t, rig.agent, method, e2eCanonical+path, token)
	}}
}

func unreadableLiveOwnerToken(rig *e2eRig) openAPILiveCredential {
	return unreadableLiveBroker(rig, "unreadable-rows-owner", "unreadable-rows-owner-session", unreadableLiveOwner, ciphertoken.ProjectScopePerson, "")
}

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

func (l *unreadableLiveServer) fresh(t *testing.T, kind unreadableLiveKind) string {
	t.Helper()
	if kind == unreadableLiveApproval {
		key, spec := l.issue(t, unreadableLivePublic, "An approval request every caller reads", "", false)
		return l.row(t, kind, key, spec)
	}
	return l.row(t, kind, l.readable, "")
}
