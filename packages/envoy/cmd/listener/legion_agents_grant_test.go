package main

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

// grantedUser is one user of a server's authorization: the nkey user whose public key is public,
// held to grant as the deployment renders it, its allow lists and its deny lists both
// (grantPermissions).
func grantedUser(public string, grant natsgrant.Permissions) string {
	return fmt.Sprintf("{ nkey: %q, permissions: %s }", public, grantPermissions(grant))
}

// startGrantedServer starts a NATS server with JetStream whose users are users (grantedUser), and
// returns its URL. It admits no connection that names no user.
func startGrantedServer(t *testing.T, users ...string) string {
	t.Helper()
	config := fmt.Sprintf("jetstream {}\nauthorization {\n  users = [\n    %s\n  ]\n}\n", strings.Join(users, "\n    "))
	_, url := testnats.StartConfig(t, config, []string{"-js"}, false)
	return url
}

// grantedClient is a bus client of the server at url as the user whose seed is seed, read from a
// lookup of the test's own rather than the process environment, with options after; its bus lines
// go to the log it returns, which the test prints when it fails.
func grantedClient(t *testing.T, url, who, seed string, options ...bus.ConnectOption) (*bus.Client, *cmdtest.LockedBuffer) {
	t.Helper()
	logs := &cmdtest.LockedBuffer{}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the bus log of the %s's connection:\n%s", who, logs.String())
		}
	})
	options = append([]bus.ConnectOption{bus.WithEnvironment(testnats.SeedOnly(seed)), bus.WithLogger(slog.New(slog.NewJSONHandler(logs, nil)))}, options...)
	return bustest.HeldClient(t, url, options...), logs
}

// permissionViolations is the subject of each permission violation the server reported to a
// connection whose bus lines are logs.
func permissionViolations(logs string) []string {
	var subjects []string
	for _, record := range linesIn(logs, "envoy nats async error", nil) {
		text, _ := record["error"].(string)
		if !strings.HasPrefix(text, natsgo.ErrPermissionViolation.Error()) {
			continue
		}
		_, subject, _ := strings.Cut(text, `"`)
		subject, _, _ = strings.Cut(subject, `"`)
		subjects = append(subjects, subject)
	}
	return subjects
}

// grantedRoute answers request through handler within the test's wait, so a route that never
// answers fails the row naming it.
func grantedRoute(t *testing.T, handler http.Handler, request *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	recorder := httptest.NewRecorder()
	request = request.WithContext(testwait.Context(t))
	testwait.Returns(t, request.Method+" "+request.URL.Path+" to answer", func() { handler.ServeHTTP(recorder, request) })
	return recorder
}

// wantStatus fails the test unless recorder is status (requireStatus), and returns its body.
func wantStatus(t *testing.T, recorder *httptest.ResponseRecorder, status int, asked string) string {
	t.Helper()
	requireStatus(t, recorder, status, asked)
	return recorder.Body.String()
}

// observedRequest is one JetStream request a subscriber saw: its subject, its reply subject and
// its body.
type observedRequest struct {
	subject, reply string
	data           []byte
}

// requestObserver records every request on the subjects it subscribes. Its subscriptions share one
// channel (ChanSubscribe), which nats.go fills from the connection's one read loop, and one
// goroutine records what the channel holds, so the order it records is the order the server
// delivered the requests in across its subscriptions, which a callback subscription's goroutine of
// its own would keep within that subscription alone.
type requestObserver struct {
	mu   sync.Mutex
	seen []observedRequest
}

func (o *requestObserver) record(m *natsgo.Msg) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.seen = append(o.seen, observedRequest{subject: m.Subject, reply: m.Reply, data: slices.Clone(m.Data)})
}

func (o *requestObserver) requests() []observedRequest {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.seen)
}

// The Legion agent registry's calls under a caller's context (bus.KeyValue's GetWithin,
// CreateWithin, UpdateWithin and PutWithin) are made under the listener's own grant, rendered as
// the deployment renders it, its deny lists included, on a server that enforces it. Each row
// connects through a bus client, so its connections are the client's own.
//
// The full listener row's user holds natsgrant.Listener. Through the listener's own routes it
// records an entry (a create), records it again with a new title (an update at the revision it
// read), records the project's answering record and a second entry of the same role token, and
// reads the session, the role token and the issue back. It requires the values, the session key's
// revision moving on the update with recorded_at kept, both index keys holding the session key's
// value, the listings naming both sessions in order, the replacement and the answering flag, and no
// permission violation reported to the listener's connection.
//
// The edge row's user holds natsgrant.Edge, which takes the buckets' creates, updates and direct
// gets out, and connects with the edge listener's own options (edgeGrant.connectOptions: its inbox
// prefix and stream message reads). The bucket it needs is missing at first, and its open is
// refused at the create; a user holding natsgrant.Dispatch then creates it at the same copies, and
// an open asking more copies is refused at the raise. With the bucket made, and an entry and its
// session's registration written by the Dispatch user, the edge reads the session, the role token
// and the issue through its own routes, under a broker token of the entry's project, and answers
// each. A subscriber of every direct get and stream message get, its subscriptions recording in the
// order the server delivered them, sees no direct get from the edge's inboxes, the guard against an
// edge grant that admits direct gets, which natsgrant.Edge does not, and sees the edge's stream
// message gets, read up to a marker the edge sends last;
// no permission violation is reported to the edge's reading connection. Every write of the
// registry through the edge's routes is refused 403 legion_registry_not_written and moves the
// bucket's stream not at all.
func TestRegistryContextualCallsUseTheListenersGrant(t *testing.T) {
	t.Parallel()
	const machineID = "test-machine"
	t.Run("full listener", func(t *testing.T) {
		t.Parallel()
		listenerSeed, listenerKey := testnats.User(t)
		url := startGrantedServer(t, grantedUser(listenerKey, natsgrant.Listener(machineID)))
		client, logs := grantedClient(t, url, "listener", listenerSeed)
		sessions, err := session.OpenSessionRegistry(testwait.Context(t), client.Conn, session.WithSessionReplicas(1))
		if err != nil {
			t.Fatalf("open the session registry under the listener's grant: %v", err)
		}
		if err := sessions.WaitForCacheReady(testwait.Context(t)); err != nil {
			t.Fatalf("warm the session cache: %v", err)
		}
		agents, err := legionagents.Open(testwait.Context(t), client.Conn, legionagents.WithReplicas(1),
			legionagents.WithClock(clocktest.Held()), legionagents.WithScanClock(clocktest.Held()))
		if err != nil {
			t.Fatalf("open the legion agent registry under the listener's grant: %v", err)
		}
		mux := http.NewServeMux()
		registerV1Routes(mux, &listenerDeps{client: client, sessions: sessions, legionAgents: newLegionAgentRegistry(agents), clock: clocktest.Held()},
			machineID, logging.New("test"))
		js, err := client.Conn.JetStream()
		if err != nil {
			t.Fatalf("open JetStream on the listener's connection: %v", err)
		}
		raw, err := js.KeyValue(bus.LegionAgentBucket)
		if err != nil {
			t.Fatalf("open the legion agent bucket: %v", err)
		}
		stored := func(key string) natsgo.KeyValueEntry {
			t.Helper()
			entry, err := raw.Get(key)
			if err != nil {
				t.Fatalf("read %s: %v", key, err)
			}
			return entry
		}
		route := func(method, path, body string) string {
			t.Helper()
			asked := method + " " + path
			return wantStatus(t, grantedRoute(t, mux, httptest.NewRequest(method, path, strings.NewReader(body))), http.StatusOK, asked)
		}
		const first, second, issue, roleToken = "ses-grant-first", "ses-grant-second", "ACME-448", "legion-infra-acme-448-tester"

		created := decodeLegion[legionAnswer](t, route(http.MethodPut, "/v1/legion/agents/sessions/"+first, legionEntry(first, issue, "tester", "2026-10-26T03:15:00Z")))
		if created.SessionID != first || created.RoleToken != roleToken || created.RecordedAt == "" {
			t.Fatalf("the create answered %#v", created)
		}
		createdRevision := stored("session." + first).Revision()
		renamed := strings.Replace(legionEntry(first, issue, "tester", "2026-10-26T03:15:00Z"), "Legion tester · "+issue, "renamed under the grant", 1)
		updated := decodeLegion[legionAnswer](t, route(http.MethodPut, "/v1/legion/agents/sessions/"+first, renamed))
		if updated.Title != "renamed under the grant" || updated.RecordedAt != created.RecordedAt {
			t.Fatalf("the update answered %#v, want the new title and the first write's recorded_at %s", updated, created.RecordedAt)
		}
		sessionKey := stored("session." + first)
		if sessionKey.Revision() <= createdRevision {
			t.Fatalf("the update left session.%s at revision %d, want past %d", first, sessionKey.Revision(), createdRevision)
		}
		for _, key := range []string{"role." + roleToken + "." + first, "issue." + issue + "." + first} {
			if value := stored(key).Value(); string(value) != string(sessionKey.Value()) {
				t.Fatalf("%s holds %s, want the session key's %s", key, value, sessionKey.Value())
			}
		}
		route(http.MethodPut, "/v1/legion/projects/infra", `{"answering":true,"updated_at":"2026-10-26T04:00:00Z"}`)
		batch := decodeLegion[struct{ Entries []legionAnswer }](t, route(http.MethodPut, "/v1/legion/agents",
			`{"entries":[`+legionEntry(second, issue, "tester", "2026-10-26T04:15:00Z")+`]}`))
		if len(batch.Entries) != 1 || batch.Entries[0].SessionID != second || batch.Entries[0].RecordedAt == "" {
			t.Fatalf("the batch answered %#v", batch)
		}

		read := decodeLegion[legionAnswer](t, route(http.MethodGet, "/v1/legion/agents/sessions/"+first, ""))
		if read.Title != "renamed under the grant" || deref(read.ReplacedBy) != second || !read.Answering {
			t.Fatalf("the session read answered %#v, want the new title, replaced by %s, answering", read, second)
		}
		roleBody := route(http.MethodGet, "/v1/legion/agents/roles/"+roleToken, "")
		byRole := decodeLegion[struct{ Answering bool }](t, roleBody)
		if ids := legionIDs(t, roleBody); !slices.Equal(ids, []string{second, first}) || !byRole.Answering {
			t.Fatalf("the role read listed %v answering %t, want %v answering", ids, byRole.Answering, []string{second, first})
		}
		if ids := legionIDs(t, route(http.MethodGet, "/v1/legion/agents?issue="+issue, "")); !slices.Equal(ids, []string{second, first}) {
			t.Fatalf("the issue read listed %v, want %v", ids, []string{second, first})
		}
		if refused := permissionViolations(logs.String()); len(refused) != 0 {
			t.Fatalf("the server refused the listener's connection %v under its own grant", refused)
		}
	})

	t.Run("edge", func(t *testing.T) {
		t.Parallel()
		projects := []string{"PRIV"}
		const outside, issue, roleToken = "ses_grant_outside", "PRIV-9", "legion-priv-priv-9-tester"
		edgePermissions, err := natsgrant.Edge(machineID, projects)
		if err != nil {
			t.Fatalf("natsgrant.Edge(%q, %v): %v", machineID, projects, err)
		}
		edgeSeed, edgeKey := testnats.User(t)
		dispatchSeed, dispatchKey := testnats.User(t)
		observerSeed, observerKey := testnats.User(t)
		url := startGrantedServer(t,
			grantedUser(edgeKey, edgePermissions),
			grantedUser(dispatchKey, natsgrant.Dispatch(machineID)),
			grantedUser(observerKey, natsgrant.Permissions{Publish: []string{natsgo.InboxPrefix + ">"}, Subscribe: []string{"$JS.API.DIRECT.GET.>", "$JS.API.STREAM.MSG.GET.>"}}))
		observerConn, err := testnats.ConnectSeed(t, url, observerSeed)
		if err != nil {
			t.Fatalf("connect as the observer: %v", err)
		}
		t.Cleanup(observerConn.Close)
		observer, delivered, stop := &requestObserver{}, make(chan *natsgo.Msg, 1<<16), make(chan struct{})
		for _, subject := range []string{"$JS.API.DIRECT.GET.>", "$JS.API.STREAM.MSG.GET.>"} {
			if _, err := observerConn.ChanSubscribe(subject, delivered); err != nil {
				t.Fatalf("subscribe %s as the observer: %v", subject, err)
			}
		}
		t.Cleanup(func() { close(stop) })
		go func() {
			for {
				select {
				case m := <-delivered:
					observer.record(m)
				case <-stop:
					return
				}
			}
		}()
		if err := observerConn.FlushWithContext(testwait.Context(t)); err != nil {
			t.Fatalf("flush the observer's subscriptions: %v", err)
		}
		grant, err := newEdgeGrant(machineID, projects, metrics.New())
		if err != nil {
			t.Fatalf("the edge's grant: %v", err)
		}

		// The bucket the edge reads is missing, then held at one copy where the edge asks three: the
		// edge, whose grant holds no create or update of it, is refused at each.
		refusedClient, refusedLogs := grantedClient(t, url, "edge's refused opens", edgeSeed, grant.connectOptions()...)
		bucketCall := func(call string) string { return "$JS.API.STREAM." + call + ".KV_" + bus.LegionAgentBucket }
		if _, err := legionagents.Open(testwait.Context(t), refusedClient.Conn, legionagents.WithReplicas(1)); !errors.Is(err, bus.ErrPublishDenied) || !strings.Contains(err.Error(), bucketCall("CREATE")) {
			t.Fatalf("the edge's open of a missing bucket = %v, want the refusal of %s", err, bucketCall("CREATE"))
		}
		dispatch, _ := grantedClient(t, url, "Dispatch user", dispatchSeed)
		dispatchSessions, err := session.OpenSessionRegistry(testwait.Context(t), dispatch.Conn, session.WithSessionReplicas(1))
		if err != nil {
			t.Fatalf("open the session registry as the Dispatch user: %v", err)
		}
		dispatchAgents, err := legionagents.Open(testwait.Context(t), dispatch.Conn, legionagents.WithReplicas(1))
		if err != nil {
			t.Fatalf("create the legion agent registry as the Dispatch user: %v", err)
		}
		if _, err := legionagents.Open(testwait.Context(t), refusedClient.Conn, legionagents.WithReplicas(3)); !errors.Is(err, bus.ErrPublishDenied) || !strings.Contains(err.Error(), bucketCall("UPDATE")) {
			t.Fatalf("the edge's open of a bucket with fewer copies than it asks = %v, want the refusal of %s", err, bucketCall("UPDATE"))
		}
		// The bus writes the line of each refusal from a goroutine of its own: wait for both.
		refused := testwait.Until(t, "the server's refusals of the edge's opens to reach its bus log", func() ([]string, bool) {
			subjects := permissionViolations(refusedLogs.String())
			return subjects, slices.Contains(subjects, bucketCall("CREATE")) && slices.Contains(subjects, bucketCall("UPDATE"))
		})
		for _, subject := range refused {
			if subject != bucketCall("CREATE") && subject != bucketCall("UPDATE") {
				t.Fatalf("the server refused the edge's opens %s, which is neither the bucket's create nor its raise", subject)
			}
		}

		if err := dispatchSessions.PutWithin(testwait.Context(t), outside, session.SessionEntry{MachineID: "shared-listener", SelfSubscribed: true, Title: outside, Projects: projects}); err != nil {
			t.Fatalf("register %s under %v: %v", outside, projects, err)
		}
		entry := legionagents.Entry{SessionID: outside, LegionProject: "priv", Issue: issue, Role: "tester", RoleToken: roleToken,
			Title: "Legion tester · " + issue, Harness: "omp", StartedAt: "2026-11-20T00:00:00Z"}
		if _, err := dispatchAgents.Put(testwait.Context(t), entry); err != nil {
			t.Fatalf("record %s as the Dispatch user: %v", outside, err)
		}

		edge, edgeLogs := grantedClient(t, url, "edge", edgeSeed, grant.connectOptions()...)
		edgeSessions, err := session.OpenSessionRegistry(testwait.Context(t), edge.Conn, session.WithSessionReplicas(1))
		if err != nil {
			t.Fatalf("open the session registry under the edge's grant: %v", err)
		}
		if err := edgeSessions.WaitForCacheReady(testwait.Context(t)); err != nil {
			t.Fatalf("warm the edge's session cache: %v", err)
		}
		testwait.Until(t, "the edge's session cache to hold "+outside, func() (bool, bool) {
			held, _ := edgeSessions.Lookup(outside)
			return held.SessionID == outside, held.SessionID == outside
		})
		edgeAgents, err := legionagents.Open(testwait.Context(t), edge.Conn, legionagents.WithReplicas(1),
			legionagents.WithClock(clocktest.Held()), legionagents.WithScanClock(clocktest.Held()))
		if err != nil {
			t.Fatalf("open the legion agent registry under the edge's grant: %v", err)
		}
		logger := logging.New("test")
		mux := http.NewServeMux()
		registerV1Routes(mux, &listenerDeps{client: edge, sessions: edgeSessions, legionAgents: newLegionAgentRegistry(edgeAgents), clock: clocktest.Held()}, machineID, logger)
		broker := ciphertokentest.NewStubBroker(t)
		caller := ciphertokentest.NewCaller(t)
		token := "access-token-of-" + outside
		answer := sessionAnswer(outside, "outside@example.com", caller.JKT())
		answer.Projects = projects
		broker.Says(token, answer)
		handler := apiAuth(listenerAPIAuth{brokers: listenerBrokerTokens(t, broker), edgeProjects: projects, logger: logger}, mux)
		call := func(method, path, body string) *httptest.ResponseRecorder {
			t.Helper()
			return grantedRoute(t, handler, brokerTokenRequest(t, caller, method, path, token, body))
		}

		djs, err := dispatch.Conn.JetStream()
		if err != nil {
			t.Fatalf("open JetStream as the Dispatch user: %v", err)
		}
		lastSequence := func() uint64 {
			t.Helper()
			info, err := djs.StreamInfo("KV_"+bus.LegionAgentBucket, natsgo.Context(testwait.Context(t)))
			if err != nil {
				t.Fatalf("read the legion agent bucket's stream: %v", err)
			}
			return info.State.LastSeq
		}
		before := lastSequence()
		for _, write := range []struct{ path, body string }{
			{"/v1/legion/agents/sessions/" + outside, legionEntry(outside, issue, "tester", "2026-11-20T00:00:00Z")},
			{"/v1/legion/agents", `{"entries":[]}`},
			{"/v1/legion/projects/priv", `{"answering":true,"updated_at":"2026-11-20T00:00:00Z"}`},
		} {
			requireEdgeRefusal(t, call(http.MethodPut, write.path, write.body), http.StatusForbidden, edgeLegionRegistryNotWritten, "PUT "+write.path+" at the edge")
		}
		if after := lastSequence(); after != before {
			t.Fatalf("the edge's refused writes moved the legion agent bucket's stream from %d to %d", before, after)
		}

		read := decodeLegion[legionAnswer](t, wantStatus(t, call(http.MethodGet, "/v1/legion/agents/sessions/"+outside, ""), http.StatusOK, "GET /v1/legion/agents/sessions/"+outside))
		if read.SessionID != outside || read.Issue != issue || read.Title != entry.Title {
			t.Fatalf("the edge's session read answered %#v, want %s's entry", read, outside)
		}
		for _, path := range []string{"/v1/legion/agents/roles/" + roleToken, "/v1/legion/agents?issue=" + issue} {
			if ids := legionIDs(t, wantStatus(t, call(http.MethodGet, path, ""), http.StatusOK, "GET "+path)); !slices.Equal(ids, []string{outside}) {
				t.Fatalf("the edge's read of %s listed %v, want %v", path, ids, []string{outside})
			}
		}

		// The marker is the edge's last read of the bucket: once the observer has it, it has every
		// request the edge's connection sent before it, in order.
		const marker = "ses-grant-marker"
		if _, err := edgeAgents.Get(testwait.Context(t), marker); !errors.Is(err, legionagents.ErrNotFound) {
			t.Fatalf("the edge's read of %s = %v, want %v", marker, err, legionagents.ErrNotFound)
		}
		edgeReplies := natsgrant.EdgeInboxPrefix(machineID) + "."
		requests := testwait.Until(t, "the observer to see the edge's marker read", func() ([]observedRequest, bool) {
			seen := observer.requests()
			return seen, slices.ContainsFunc(seen, func(r observedRequest) bool {
				return strings.HasPrefix(r.reply, edgeReplies) && strings.Contains(string(r.data), "$KV."+bus.LegionAgentBucket+".session."+marker)
			})
		})
		leaderReads := 0
		for _, request := range requests {
			if !strings.HasPrefix(request.reply, edgeReplies) {
				continue
			}
			if strings.HasPrefix(request.subject, "$JS.API.DIRECT.GET.") {
				t.Fatalf("the edge sent the direct get %s", request.subject)
			}
			if request.subject == "$JS.API.STREAM.MSG.GET.KV_"+bus.LegionAgentBucket && !strings.Contains(string(request.data), marker) {
				leaderReads++
			}
		}
		if leaderReads == 0 {
			t.Fatalf("the observer saw no read of the legion agent bucket from the edge's leader before its marker: %d requests", len(requests))
		}
		if refused := permissionViolations(edgeLogs.String()); len(refused) != 0 {
			t.Fatalf("the server refused the edge's reading connection %v under its own grant", refused)
		}
	})
}
