package api

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// v1IssueReadHeaders are the names of the headers GET /api/v1/issues/{key} answers, the Link that
// names the route's /api/v2 successor (v1_successor.go) and the Dispatch-Caller of the request's
// resolved credential (caller_header.go) among them: its row names no TaggedAtV1, so the
// conditional-read layer does not wrap its /api/v1 mount (apiRoute.tagsItsAnswers).
var v1IssueReadHeaders = []string{"Content-Type", "Dispatch-Caller", "Link", "Vary", "X-Content-Type-Options"}

// TestAV1ReadAnswersAsItDidBefore holds that a /api/v1 read whose row names no TaggedAtV1 stays
// outside the conditional-read layer: the issue read carries no ETag, no Cache-Control and only
// v1IssueReadHeaders, and a read that names any tag, the /api/v2 read's of the same issue among
// them, is answered the same bytes whole.
func TestAV1ReadAnswersAsItDidBefore(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	key := issueWithComments(t, handler, "VONE", 1)
	// The spec's settlement writes after the create answers, and would move the answer between
	// two reads.
	awaitSettledDocuments(t, database)
	target := "/api/v1/issues/" + key
	first := listRead(t, handler, target, listReadOptions{})
	if first.Code != http.StatusOK {
		t.Fatalf("GET %s answered %d %s, want 200", target, first.Code, first.Body.String())
	}
	for _, name := range []string{"ETag", "Cache-Control"} {
		if got := first.Header().Values(name); len(got) > 0 {
			t.Errorf("GET %s carries %s %q, want none", target, name, got)
		}
	}
	if got := slices.Sorted(maps.Keys(first.Header())); !slices.Equal(got, v1IssueReadHeaders) {
		t.Errorf("GET %s answers the headers %q, want %q as before", target, got, v1IssueReadHeaders)
	}

	v2Tag := listETagOf(t, listRead(t, handler, "/api/v2/issues/"+key, listReadOptions{}), "GET /api/v2/issues/"+key)
	for _, tag := range []string{"*", v2Tag} {
		again := listRead(t, handler, target, listReadOptions{etag: tag})
		if again.Code != http.StatusOK || !bytes.Equal(again.Body.Bytes(), first.Body.Bytes()) {
			t.Errorf("GET %s naming If-None-Match: %s answered %d with %d bytes, want 200 with the %d bytes it answered without",
				target, tag, again.Code, again.Body.Len(), first.Body.Len())
		}
	}
}

// v1TaggedReads are the /api/v1 GET mounts the conditional-read layer serves, sorted. A route
// whose /api/v1 mount comes to be a conditional read joins this list with one entry, and
// TestTheV1ConditionalReadsAnswerAnETagAndA304 reads it in a row of its own.
var v1TaggedReads = []string{}

// AddV1TaggedReads adds entries to v1TaggedReads, each from the module file of its route (addToSlice), and keeps the
// list sorted.
func AddV1TaggedReads(entries []string) struct{} {
	added := addToSlice("v1TaggedReads", &v1TaggedReads, entries, keyedAsItself, servedAsKeyed)
	slices.Sort(v1TaggedReads)
	return added
}

// theTagLayerServesTheseV1Reads is TestTheTagLayerServesTheseV1Reads's walk of table, the composed
// routes with their test hooks in. It holds the /api/v1 mounts the conditional-read layer serves to
// v1TaggedReads, exactly: the /api/v1 GET mounts of the table, test hooks included, that
// apiRoute.tagsItsAnswers names are those and no other. The emitted /api/v1 OpenAPI document
// declares a 304 on each of them, and on no other operation but the reads that answer a 304 of
// their own and declare it in routeShape.Also (answerNotModified), which stay outside the layer.
func theTagLayerServesTheseV1Reads(t *testing.T, table []apiRoute) {
	var tagged []string
	ownNotModified := map[string]bool{}
	for _, route := range servedAt(apiV1, table) {
		name := route.Method + " " + route.Pattern
		if route.Method == http.MethodGet && route.tagsItsAnswers() {
			tagged = append(tagged, name)
		}
		if slices.ContainsFunc(route.Shape.Also, func(also routeAnswer) bool { return also.Status == http.StatusNotModified }) {
			ownNotModified[name] = true
		}
	}
	slices.Sort(tagged)
	if !slices.Equal(tagged, v1TaggedReads) {
		t.Errorf("the conditional-read layer serves the /api/v1 GET mounts %q, want %q", tagged, v1TaggedReads)
	}
	for _, name := range slices.Sorted(maps.Keys(ownNotModified)) {
		if slices.Contains(tagged, name) {
			t.Errorf("%s answers a 304 of its own (routeShape.Also), and the conditional-read layer serves it too, want it outside the layer", name)
		}
	}

	var document struct {
		Paths map[string]map[string]struct {
			Responses map[string]json.RawMessage `json:"responses"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(renderOpenAPI(t, apiV1), &document); err != nil {
		t.Fatalf("read the emitted /api/v1 document: %v", err)
	}
	declared := map[string]bool{}
	for pattern, item := range document.Paths {
		for method, operation := range item {
			if _, answers := operation.Responses[strconv.Itoa(http.StatusNotModified)]; answers {
				declared[strings.ToUpper(method)+" "+pattern] = true
			}
		}
	}
	for _, name := range v1TaggedReads {
		if !declared[name] {
			t.Errorf("the emitted /api/v1 document declares no 304 on %s, which the conditional-read layer serves", name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(declared)) {
		if !slices.Contains(v1TaggedReads, name) && !ownNotModified[name] {
			t.Errorf("the emitted /api/v1 document declares a 304 on %s, which the conditional-read layer does not serve and whose row declares no 304 of its own (routeShape.Also)", name)
		}
	}
	t.Logf("the /api/v1 reads that answer a 304 of their own: %q", slices.Sorted(maps.Keys(ownNotModified)))
}

// v1ConditionalProject is the project of v1ConditionalRig's issue. alice creates both, so the
// project defaults to her and the issue is assigned to her: an ask on it waits on her.
const v1ConditionalProject = "CONDVONE"

// v1ConditionalRig bypasses the stored roster so each listener change is visible on the next
// read. The optional broker lets the same assertions cover configured and unconfigured servers.
type v1ConditionalRig struct {
	handler  http.Handler
	database *store.Store
	listener *fakeListener
	broker   *tourSecretsBroker
	issue    string
}

func newV1ConditionalRig(t *testing.T, withBroker bool) *v1ConditionalRig {
	t.Helper()
	listenerURL, listener := newFakeListener(t, nil, []map[string]any{statesSession("session-condvone-first", statesSeen)})
	rig := &v1ConditionalRig{listener: listener}
	options := testServerOptions{envoyURL: listenerURL, listenerRosterUncached: true}
	if withBroker {
		rig.broker = newTourSecretsBroker(t)
		rig.broker.answer(http.MethodGet, "/v1/pending", http.StatusOK, map[string]any{"pending": []any{}})
		options.agentSecretsURL = rig.broker.server.URL
	}
	handler, database, _, _ := newRegisteredTestServer(t, options)
	rig.handler, rig.database = handler, database
	rig.issue = createTestIssue(t, handler, v1ConditionalProject, "An issue of alice's")
	awaitSettledDocuments(t, database)
	return rig
}

func (rig *v1ConditionalRig) changeSessions(change func([]map[string]any) []map[string]any) {
	rig.listener.mu.Lock()
	defer rig.listener.mu.Unlock()
	rig.listener.sessions = change(rig.listener.sessions)
}

// Settle the ask write before comparing reads, or background work could change their bytes.
func (rig *v1ConditionalRig) openAskForAlice(t *testing.T, question string) {
	t.Helper()
	openAskAs(t, rig.handler, rig.issue, "session-condvone-asker", question)
	awaitSettledDocuments(t, rig.database)
}

func (rig *v1ConditionalRig) putPendingRequest() {
	rig.broker.answer(http.MethodGet, "/v1/pending", http.StatusOK, map[string]any{"pending": []map[string]any{{
		"record_id": "rec-condvone", "kind": "agent_secret", "identifiers": []string{"GITHUB_TOKEN"},
		"requested_at": "2026-12-05T22:00:00Z", "state": "pending", "reason": "a read of the repository",
	}}})
}

type v1ConditionalReadRow struct {
	name     string
	route    string
	target   string
	noBroker bool
	// seed is what the rig holds before the first read; nil for what newV1ConditionalRig holds.
	seed func(t *testing.T, rig *v1ConditionalRig)
	// answers is the body alice's first read answers, its newline trimmed, where the row pins it.
	answers string
	// change is one change alice's answer shows, made once her reads hold their tag; nil for a
	// row whose answer no change reaches.
	change func(t *testing.T, rig *v1ConditionalRig)
	// otherReader is a second person whose answer of target is not alice's; empty for a row
	// alice alone reads.
	otherReader string
}

// theV1ConditionalReadsAnswerAnETagAndA304 is TestTheV1ConditionalReadsAnswerAnETagAndA304's walk,
// with each row's route looked up in routes, the composed routes. It reads each /api/v1 read the
// conditional-read layer serves (v1TaggedReads) in at least one row, each row on a rig of its own
// and each read as alice
// unless it says otherwise. The first reads are the rules of every read the layer serves
// (requireConditionalReads): a 200 carrying a strong ETag, the SHA-256 of its bytes, and
// Cache-Control: private, no-cache, plain and under gzip, and a 304 with no body to a read naming
// that tag. Then, where the row makes a change alice's answer shows, a read naming the old tag
// is answered 200 with the new bytes under another tag; and where the row names a second person
// whose answer differs from alice's, their read naming alice's tag is answered their own bytes
// under their own tag, never a 304.
func theV1ConditionalReadsAnswerAnETagAndA304(t *testing.T, routes []apiRoute) {
	openAnAsk := func(t *testing.T, rig *v1ConditionalRig) { rig.openAskForAlice(t, "Which way first?") }
	openAnotherAsk := func(t *testing.T, rig *v1ConditionalRig) { rig.openAskForAlice(t, "Which way next?") }
	registerSecond := func(_ *testing.T, rig *v1ConditionalRig) {
		rig.changeSessions(sessionsWith(statesSession("session-condvone-second", statesSeen)))
	}
	rows := []v1ConditionalReadRow{{
		name: "agents, a session registers", route: "GET /api/v1/agents", target: "/api/v1/agents",
		change: registerSecond,
	}, {
		name:   "agents/states of two sessions, one goes unresponsive",
		route:  "GET /api/v1/agents/states",
		target: "/api/v1/agents/states?id=session-condvone-first&id=session-condvone-second",
		seed:   registerSecond,
		change: func(_ *testing.T, rig *v1ConditionalRig) {
			rig.changeSessions(sessionSet("session-condvone-first", "state", envoy.StateUnresponsive))
		},
	}, {
		name: "inbox, an ask opens", route: "GET /api/v1/inbox", target: "/api/v1/inbox",
		seed: openAnAsk, change: openAnotherAsk,
	}, {
		name:  "inbox of one project, an ask opens",
		route: "GET /api/v1/inbox", target: "/api/v1/inbox?project=" + v1ConditionalProject,
		seed: openAnAsk, change: openAnotherAsk,
	}, {
		name:  "credential requests with a broker, a request waits",
		route: "GET /api/v1/credential-requests", target: "/api/v1/credential-requests?approver=me",
		change: func(_ *testing.T, rig *v1ConditionalRig) { rig.putPendingRequest() },
	}, {
		name:  "credential requests with no broker",
		route: "GET /api/v1/credential-requests", target: "/api/v1/credential-requests?approver=me",
		noBroker: true, answers: "null",
	}, {
		name:  "inbox of the person an ask waits on, read by another",
		route: "GET /api/v1/inbox", target: "/api/v1/inbox?assignee=me",
		seed: openAnAsk, otherReader: "bob",
	}, {
		name:  "waiting count, an ask opens",
		route: "GET /api/v1/me/asks/waiting-count", target: "/api/v1/me/asks/waiting-count",
		seed: openAnAsk, answers: `{"count":1}`, change: openAnotherAsk,
	}, {
		name:  "waiting count of the person an ask waits on, read by another",
		route: "GET /api/v1/me/asks/waiting-count", target: "/api/v1/me/asks/waiting-count",
		seed: openAnAsk, otherReader: "bob",
	}, {
		name:  "waiting count of one project, an ask opens",
		route: "GET /api/v1/projects/{key}/asks/waiting-count", target: "/api/v1/projects/" + v1ConditionalProject + "/asks/waiting-count",
		seed: openAnAsk, answers: `{"count":1}`, change: openAnotherAsk,
	}, {
		name:  "waiting count of one project, of the person an ask waits on, read by another",
		route: "GET /api/v1/projects/{key}/asks/waiting-count", target: "/api/v1/projects/" + v1ConditionalProject + "/asks/waiting-count",
		seed: openAnAsk, otherReader: "bob",
	}, {
		name:  "counts by session, an ask opens",
		route: "GET /api/v1/me/asks/by-session", target: "/api/v1/me/asks/by-session",
		seed: openAnAsk, change: openAnotherAsk,
	}, {
		name:  "counts by session of the person an ask waits on, read by another",
		route: "GET /api/v1/me/asks/by-session", target: "/api/v1/me/asks/by-session",
		seed: openAnAsk, otherReader: "bob",
	}}
	for _, name := range v1TaggedReads {
		if !slices.ContainsFunc(rows, func(row v1ConditionalReadRow) bool { return row.route == name }) {
			t.Errorf("no row reads %s, a /api/v1 read the conditional-read layer serves (v1TaggedReads)", name)
		}
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newV1ConditionalRig(t, !row.noBroker)
			if row.seed != nil {
				row.seed(t, rig)
			}
			index := slices.IndexFunc(routes, func(route apiRoute) bool { return route.Method+" "+route.Pattern == row.route })
			if index < 0 {
				t.Fatalf("the server mounts no %s", row.route)
			}
			if route := routes[index]; route.Version != apiV1 || !route.tagsItsAnswers() {
				t.Fatalf("%s is no /api/v1 read the conditional-read layer serves, so the row reads no layer", row.route)
			}
			read := func(login string, gzip bool, ifNoneMatch string) *httptest.ResponseRecorder {
				return listRead(t, rig.handler, row.target, listReadOptions{login: login, gzip: gzip, etag: ifNoneMatch})
			}
			if !requireConditionalReads(t, routes[index], func(gzip bool, ifNoneMatch string) *httptest.ResponseRecorder {
				return read("alice", gzip, ifNoneMatch)
			}) {
				t.Fatalf("UNKNOWN: GET %s answered no JSON, so its reads prove nothing of the layer", row.target)
			}
			first := read("alice", false, "")
			tag := listETagOf(t, first, "GET "+row.target)
			if got := strings.TrimSpace(first.Body.String()); row.answers != "" && got != row.answers {
				t.Errorf("GET %s answered %s, want %s", row.target, got, row.answers)
			}

			if row.otherReader != "" {
				theirs := read(row.otherReader, false, "")
				theirTag := listETagOf(t, theirs, "GET "+row.target+" as "+row.otherReader)
				if bytes.Equal(theirs.Body.Bytes(), first.Body.Bytes()) {
					t.Fatalf("UNKNOWN: GET %s answers %s the bytes it answers alice, so the row proves nothing of a tag across readers",
						row.target, row.otherReader)
				}
				crossed := read(row.otherReader, false, tag)
				if crossed.Code != http.StatusOK || crossed.Header().Get("ETag") != theirTag || !bytes.Equal(crossed.Body.Bytes(), theirs.Body.Bytes()) {
					t.Errorf("GET %s as %s naming alice's tag %s answered %d with ETag %q and %d bytes, want 200 with their own %s and their %d bytes",
						row.target, row.otherReader, tag, crossed.Code, crossed.Header().Get("ETag"), crossed.Body.Len(), theirTag, theirs.Body.Len())
				}
			}

			if row.change == nil {
				return
			}
			row.change(t, rig)
			after := read("alice", false, tag)
			if after.Code != http.StatusOK || after.Body.Len() == 0 {
				t.Fatalf("GET %s naming the tag %s it had before the change answered %d %s, want 200 and the new answer",
					row.target, tag, after.Code, after.Body.String())
			}
			if moved := after.Header().Get("ETag"); moved == tag || moved != bodyETag(after.Body.Bytes()) {
				t.Errorf("GET %s after the change carries ETag %q, want %s, the SHA-256 of the %d bytes it sent, and not the %s it had before",
					row.target, moved, bodyETag(after.Body.Bytes()), after.Body.Len(), tag)
			}
			if got := after.Header().Get("Cache-Control"); got != taggedAnswerCacheControl {
				t.Errorf("GET %s after the change carries Cache-Control %q, want %q", row.target, got, taggedAnswerCacheControl)
			}
		})
	}
}
