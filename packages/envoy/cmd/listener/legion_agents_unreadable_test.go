package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// unreadableLegionRecord is bytes no read of the Legion agent registry decodes, as an entry or as
// a project's answering record.
const unreadableLegionRecord = "not a registry record"

// A record the legion_agents bucket holds and the listener cannot decode is answered
// listenerwire.FaultStatus with no Retry-After and the code listenerwire.CodeMalformedRecord,
// naming the record: a session's entry, an issue listing's key and a project's answering record on
// the reads, and a session's stored entry on the two entry writes, which read it before they write,
// the batch answering that it wrote none. The bucket answered, and will answer the same record
// again, so a Retry-After would only send the caller back for it, and the bus-unavailable 503 would
// send an operator after an outage that never happened; the code is what tells a writer this 500
// from any other. The records are left as they were. The control is the same reads once NATS has
// stopped: a read the bucket does not answer is still the 503 with Retry-After: 1, and no code.
func TestALegionRegistryRecordThatDoesNotDecodeIsAServerError(t *testing.T) {
	t.Parallel()
	server, uri := testnats.Start(t)
	client, err := bus.Connect([]string{uri}, heldClient(t, bus.WithReplicas(1))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	l := newLegionListener(t, client)
	kv, err := client.JS().KeyValue(bus.LegionAgentBucket)
	if err != nil {
		t.Fatalf("open the bucket: %v", err)
	}
	keys := []string{"session.ses-bad", "issue.INFRA-448.ses-bad", "project.infra"}
	for _, key := range keys {
		if _, err := kv.Put(key, []byte(unreadableLegionRecord)); err != nil {
			t.Fatalf("store %s: %v", key, err)
		}
	}
	entry := legionEntry("ses-bad", "INFRA-448", "tester", "2026-10-26T03:15:00Z")
	requests := []struct {
		name, method, target, body, names string

		// read marks the requests the control asks again with NATS stopped; batch the one whose
		// answer carries written.
		read, batch bool
	}{
		{name: "a session's entry", method: http.MethodGet, target: "/v1/legion/agents/sessions/ses-bad", names: "legion agent ses-bad", read: true},
		{name: "an issue listing's key", method: http.MethodGet, target: "/v1/legion/agents?issue=INFRA-448", names: "key issue.INFRA-448.ses-bad", read: true},
		{name: "a project's answering record", method: http.MethodGet, target: "/v1/legion/agents/roles/legion-infra-infra-448-tester", names: "legion project infra", read: true},
		{name: "an entry write's stored entry", method: http.MethodPut, target: "/v1/legion/agents/sessions/ses-bad", body: entry, names: "legion agent ses-bad"},
		{name: "a batch write's stored entry", method: http.MethodPut, target: "/v1/legion/agents", body: `{"entries":[` + entry + `]}`, names: "legion agent ses-bad", batch: true},
	}
	const head = "envoy: the legion agent registry holds a record it cannot decode: "
	for _, tc := range requests {
		recorder := l.do(t, tc.method, tc.target, tc.body)
		if recorder.Code != listenerwire.FaultStatus {
			t.Fatalf("%s: %s %s = %d %s, want %d", tc.name, tc.method, tc.target, recorder.Code, recorder.Body.String(), listenerwire.FaultStatus)
		}
		if got := recorder.Header().Get("Retry-After"); got != "" {
			t.Fatalf("%s: Retry-After = %q, want none: a retry reads the same record", tc.name, got)
		}
		failure := decodeLegion[struct {
			Code    string `json:"code"`
			Error   string `json:"error"`
			Written *int   `json:"written"`
		}](t, recorder.Body.String())
		if !strings.HasPrefix(failure.Error, head) || !strings.Contains(failure.Error, tc.names) {
			t.Fatalf("%s: the answer reads %q, want it to begin %q and name %q", tc.name, failure.Error, head, tc.names)
		}
		if failure.Code != listenerwire.CodeMalformedRecord {
			t.Fatalf("%s: the answer's code is %q, want %q: a writer tells this 500 from any other by it", tc.name, failure.Code, listenerwire.CodeMalformedRecord)
		}
		if tc.batch && (failure.Written == nil || *failure.Written != 0) {
			t.Fatalf("%s: the answer is %s, want written 0: the batch read the stored entry before its first write", tc.name, recorder.Body.String())
		}
	}
	for _, key := range keys {
		stored, err := kv.Get(key)
		if err != nil {
			t.Fatalf("read %s after the requests: %v", key, err)
		}
		if !bytes.Equal(stored.Value(), []byte(unreadableLegionRecord)) {
			t.Fatalf("%s after the requests = %q, want %q, untouched", key, stored.Value(), unreadableLegionRecord)
		}
	}

	server.Stop(t)
	// Wait for the transport failure, not the registry handle's request guard: a read sent
	// before this connection sees the stop can otherwise wait on the dead socket. The routes'
	// read bound is held (newLegionListener), so each 503 below is the failed transport's and
	// never that bound's.
	testwait.Until(t, "the client to see the stopped server", func() (string, bool) {
		status := client.Conn.Status()
		return status.String(), status != nats.CONNECTED
	})
	for _, tc := range requests {
		if !tc.read {
			continue
		}
		recorder := l.do(t, tc.method, tc.target, tc.body)
		if recorder.Code != http.StatusServiceUnavailable || recorder.Header().Get("Retry-After") != "1" {
			t.Fatalf("%s with NATS stopped: %d (Retry-After %q) %s, want a 503 to retry", tc.name, recorder.Code, recorder.Header().Get("Retry-After"), recorder.Body.String())
		}
		failure := decodeLegion[listenerwire.APIError](t, recorder.Body.String())
		if !strings.HasPrefix(failure.Error, "envoy: the legion agent registry did not answer: ") {
			t.Fatalf("%s with NATS stopped: the answer reads %q, want the registry that did not answer", tc.name, failure.Error)
		}
		if failure.Code != "" {
			t.Fatalf("%s with NATS stopped: the answer's code is %q, want none: a read the bucket did not answer is retried", tc.name, failure.Code)
		}
	}
}

// A listing the bucket does not answer, a frozen server's on a connection that stays CONNECTED, is
// the 503 to retry at its read bound (legionAgentReadContext): legionagents.ReadTimeout from the
// request's arrival on the listener's clock, a fake here, and the one deadline armed on it. The
// issue listing and the role token's listing each wait on their watch of the bucket, which takes
// the read's context (legionagents.Store.list), until the row moves the fake to that bound. A
// bound armed on the machine's clock arms nothing on the fake, and one of another length is a
// deadline at another moment; either fails the row. A session's entry is not among the reads: its
// key is read through the store's handle, which takes no context and waits the store's own wait
// (legionagents.WithReadWait, the give-up here). The control is the same listings before the
// freeze, each a 200.
func TestALegionListingTheBucketDoesNotAnswerIsA503AtItsReadBound(t *testing.T) {
	t.Parallel()
	server, uri := testnats.Start(t)
	client, err := bus.Connect([]string{uri}, heldClient(t, bus.WithReplicas(1))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	l := newLegionListener(t, client)
	routes := clocktest.New(time.Unix(0, 0))
	l.deps.clock = routes
	l.want(t, http.StatusOK, http.MethodPut, "/v1/legion/agents/sessions/ses-frozen", legionEntry("ses-frozen", "INFRA-448", "tester", "2026-10-26T03:15:00Z"))
	listings := []struct{ name, target string }{
		{"an issue listing", "/v1/legion/agents?issue=INFRA-448"},
		{"a role token's listing", "/v1/legion/agents/roles/legion-infra-infra-448-tester"},
	}
	for _, listing := range listings {
		if ids := legionIDs(t, l.want(t, http.StatusOK, http.MethodGet, listing.target, "")); len(ids) != 1 || ids[0] != "ses-frozen" {
			t.Fatalf("%s with the bucket answering lists %v, want ses-frozen", listing.name, ids)
		}
	}

	// Cleanups run last-in first-out, so the thaw precedes the client's Close.
	t.Cleanup(server.Freeze(t))
	for _, listing := range listings {
		end := routes.Now().Add(legionagents.ReadTimeout)
		answered := routeAnswer(t, l.mux.ServeHTTP, httptest.NewRequest(http.MethodGet, listing.target, nil))
		if armed := routes.AwaitArmedAt(t, listing.name+"'s read bound", end); len(armed) != 1 {
			t.Fatalf("%s with the bucket frozen armed %v on the listener's clock, want its read bound alone, due at its arrival plus %s: %v", listing.name, armed, legionagents.ReadTimeout, end)
		}
		routes.Set(end)
		recorder := testwait.Receive(t, listing.name+" with the bucket frozen to answer at its read bound", answered)
		if recorder.Code != http.StatusServiceUnavailable || recorder.Header().Get("Retry-After") != "1" {
			t.Fatalf("%s with the bucket frozen: %d (Retry-After %q) %s, want a 503 to retry", listing.name, recorder.Code, recorder.Header().Get("Retry-After"), recorder.Body.String())
		}
		failure := decodeLegion[listenerwire.APIError](t, recorder.Body.String())
		if !strings.HasPrefix(failure.Error, "envoy: the legion agent registry did not answer: ") {
			t.Fatalf("%s with the bucket frozen: the answer reads %q, want the registry that did not answer", listing.name, failure.Error)
		}
		if failure.Code != "" {
			t.Fatalf("%s with the bucket frozen: the answer's code is %q, want none: a read the bucket did not answer is retried", listing.name, failure.Code)
		}
	}
}
