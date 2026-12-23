package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// relayRouteCount is what one route sent: in its request, counted as the access log counts
// (accesslog.TimingOf), and in the relay's work for the delivery intents the request committed,
// each intent handed to the server's own relay (Background.RelayIntent) as the outbox hands it.
// A round trip is a query, a copy or a whole batch; a statement is each statement of a batch.
// relaySent is the text of every statement the relay sent.
type relayRouteCount struct {
	request, relay writePathCount
	relaySent      []string
}

// TestTheRelayRoutesRoundTripsAndStatements counts each route whose post the delivery relay sends:
// a comment with a mention, an issue's message, a direct message, a broadcast to two sessions and
// a Retry of a mention and of a message, each in another mode than its first attempt. Every route
// runs three times, each on new rows, and the counts are the third run's, with the server's caches
// warm. The rig relays every pending intent itself, on a context of its own, at the point where
// the request waits for the relay's outcome (server.afterDeliveryCommit), so a request that waits
// reads its attempt once, settled, and the receipt its settle appended; a route whose request
// answers without waiting (a comment's create, a broadcast) has its intents relayed once it has
// answered. The relay's count leaves out the outbox's own statements: the read of its batch of
// intents, its claims and the publisher hold's renewal, the same at every build.
//
// Each of the relay's three transactions over an attempt (its claim; a mention's record of its
// resolution or a message's prepare; its settle) holds what it writes through its commit
// (store.Pool.RunHolding): it takes the post's owner, where the post has one, in a try of its
// session lock (one round trip of two statements); takes the owner at transaction level and the
// attempt's row and, for a mention, its list's watermark row NOWAIT in its first round trip; and
// gives the owner's session lock back after its commit (one of each). With no other writer of
// those rows it waits for none: it sends no try transaction of a row wait (store.RowTryBound), and
// none of the waits a refused take would send, for the attempt's row (commentAttemptWait,
// messageAttemptWait) or a list's watermark row (store.CommentWatermarkWait), nor the make of that
// row (store.CommentWatermarkMade). Each of those was three round trips of four statements before
// every transaction when the relay waited before its first attempt: 9 and 12 a transaction for a
// mention, 3 and 4 for a message. A relay whose transactions wait for those locks inside them
// sends, for each transaction, 3 round trips and 6 statements fewer for a mention, 3 and 5 fewer
// for an issue message and 1 and 1 fewer for a direct message or a broadcast copy, and its
// requests send the same.
func TestTheRelayRoutesRoundTripsAndStatements(t *testing.T) {
	t.Parallel()
	want := map[string]relayRouteCount{
		"comment-mention": {request: writePathCount{16, 45}, relay: writePathCount{28, 41}},
		"issue-message":   {request: writePathCount{19, 42}, relay: writePathCount{27, 37}},
		"direct-message":  {request: writePathCount{12, 26}, relay: writePathCount{19, 22}},
		"broadcast":       {request: writePathCount{20, 38}, relay: writePathCount{38, 44}},
		"mention-retry":   {request: writePathCount{23, 26}, relay: writePathCount{28, 41}},
		"message-retry":   {request: writePathCount{20, 23}, relay: writePathCount{27, 37}},
	}
	unwaited := []string{store.RowTryBound, commentAttemptWait, messageAttemptWait, store.CommentWatermarkWait, store.CommentWatermarkMade}
	rig := newRelayRouteRig(t)
	for _, route := range relayRoutes() {
		var got relayRouteCount
		for range 3 {
			got = rig.measure(t, route)
		}
		if got.request != want[route.name].request || got.relay != want[route.name].relay {
			t.Errorf("%s: the request sent %d round trips and %d statements and the relay %d and %d, want %d and %d, %d and %d",
				route.name, got.request.roundTrips, got.request.statements, got.relay.roundTrips, got.relay.statements,
				want[route.name].request.roundTrips, want[route.name].request.statements,
				want[route.name].relay.roundTrips, want[route.name].relay.statements)
		}
		for _, statement := range unwaited {
			if slices.Contains(got.relaySent, statement) {
				t.Errorf("%s: the relay sent %q, a row wait no other writer made it need", route.name, statement)
			}
		}
	}
}

// relayRoute is one route of the table: setup writes, unmeasured, what the route needs (a post
// whose first attempt the relay settled, for a Retry) and answers the measured request's method,
// path and body.
type relayRoute struct {
	name  string
	setup func(t *testing.T, rig *relayRouteRig) (method, path string, body map[string]any)
}

func relayRoutes() []relayRoute {
	return []relayRoute{
		{name: "comment-mention", setup: func(_ *testing.T, rig *relayRouteRig) (string, string, map[string]any) {
			return http.MethodPost, "/api/v1/issues/" + rig.issue + "/comments", mentionToS1()
		}},
		{name: "issue-message", setup: func(_ *testing.T, rig *relayRouteRig) (string, string, map[string]any) {
			return http.MethodPost, "/api/v1/issues/" + rig.issue + "/messages", messageToS1()
		}},
		{name: "direct-message", setup: func(*testing.T, *relayRouteRig) (string, string, map[string]any) {
			return http.MethodPost, "/api/v1/agents/s1/messages", map[string]any{"body": "Is the canary green?", "delivery": "btw"}
		}},
		{name: "broadcast", setup: func(*testing.T, *relayRouteRig) (string, string, map[string]any) {
			return http.MethodPost, "/api/v1/broadcasts", map[string]any{
				"body": "Stand down and report status.", "delivery": "btw", "session_ids": []string{"s1", "s2"},
			}
		}},
		{name: "mention-retry", setup: func(t *testing.T, rig *relayRouteRig) (string, string, map[string]any) {
			comment := decodeBody[model.Comment](t, rig.write(t, http.MethodPost, "/api/v1/issues/"+rig.issue+"/comments", mentionToS1()))
			return http.MethodPost, "/api/v1/comments/" + comment.ID + "/deliveries", map[string]any{"delivery": "steer"}
		}},
		{name: "message-retry", setup: func(t *testing.T, rig *relayRouteRig) (string, string, map[string]any) {
			message := decodeBody[model.Message](t, rig.write(t, http.MethodPost, "/api/v1/issues/"+rig.issue+"/messages", messageToS1()))
			return http.MethodPost, "/api/v1/messages/" + message.ID + "/deliveries", map[string]any{"delivery": "steer"}
		}},
	}
}

func mentionToS1() map[string]any {
	return map[string]any{
		"body": "Can this ship?", "mentions": []map[string]any{{"target": "session:s1"}}, "delivery": "btw",
	}
}

func messageToS1() map[string]any {
	return map[string]any{"body": "Is the build green?", "target": "session:s1", "delivery": "btw"}
}

// relayRouteRig is a server on a database of its own whose pool counts what each measured request
// and each relay of its intents sends (relayRouteTracer), hearing the relay's settle notices on a
// hub of its own, with no outbox: the rig is the relay.
type relayRouteRig struct {
	handler  http.Handler
	database *store.Store
	served   *server
	issue    string
	// relaying is the count the relay's work of the run being measured adds to.
	relaying *relayRouteTrace
}

func newRelayRouteRig(t *testing.T) *relayRouteRig {
	t.Helper()
	database := storetest.Open(t)
	listener, _ := newBroadcastListener(t, agentSessions)
	notices := newNoticeHub(database)
	rig := &relayRouteRig{database: database}
	rig.handler, _, _, rig.served = newRegisteredTestServer(t, testServerOptions{
		store:    database,
		tracer:   relayRouteTracer{},
		envoyURL: listener.URL,
		settle:   xidFixtureSettlesNothing,
		notices:  notices.hub,
	})
	notices.run(t)
	rig.served.afterDeliveryCommit = func(context.Context, deliveryWrite) { rig.relayPending(t) }
	rig.issue = createInteractionIssue(t, rig.handler, "RRT", "Relay round trips", "spec").Key
	return rig
}

// write serves a setup request as alice and relays what it committed, outside any count.
func (rig *relayRouteRig) write(t *testing.T, method, path string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	rig.relaying = &relayRouteTrace{}
	response := rig.serve(t, method, path, body, nil)
	rig.relayPending(t)
	return response
}

// measure runs route once on rows of its own and answers what its request and its relay sent.
func (rig *relayRouteRig) measure(t *testing.T, route relayRoute) relayRouteCount {
	t.Helper()
	method, path, body := route.setup(t, rig)
	awaitQuietDatabase(t, rig.database, false)
	request := &relayRouteTrace{}
	rig.relaying = &relayRouteTrace{}
	rig.serve(t, method, path, body, request)
	rig.relayPending(t)
	awaitQuietDatabase(t, rig.database, false)
	return relayRouteCount{request: request.count(), relay: rig.relaying.count(), relaySent: rig.relaying.statements()}
}

// serve serves one request as alice under a key of its own, counted in trace where it is not nil.
func (rig *relayRouteRig) serve(t *testing.T, method, path string, body map[string]any, trace *relayRouteTrace) *httptest.ResponseRecorder {
	t.Helper()
	request := newDispatchRequest(t, method, path, body, "alice")
	request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
	if trace != nil {
		request = request.WithContext(context.WithValue(t.Context(), relayRouteRequestKey{}, trace))
	}
	response := httptest.NewRecorder()
	rig.handler.ServeHTTP(response, request)
	if response.Code != http.StatusCreated {
		t.Fatalf("%s %s: status=%d, want %d; body=%s", method, path, response.Code, http.StatusCreated, response.Body.String())
	}
	return response
}

// relayPending relays every pending delivery intent through the server's own relay, one at a time,
// until none is left, at most tries passes, so an intent the relay keeps backing off fails the
// test by name rather than looping. Its fence is the one a process that holds the publisher hold
// passes, which answers nothing.
func (rig *relayRouteRig) relayPending(t *testing.T) {
	t.Helper()
	relay := rig.served.background().RelayIntent
	ctx := context.WithValue(context.Background(), relayRouteRelayKey{}, rig.relaying)
	const tries = 8
	for range tries {
		intents, err := readDeliveryIntents(context.Background(), rig.database.Pool, `state = 'pending'`)
		if err != nil {
			t.Fatalf("read the pending delivery intents: %v", err)
		}
		if len(intents) == 0 {
			return
		}
		for _, intent := range intents {
			if _, err := relay(ctx, intent, nil, model.Fence{}); err != nil {
				t.Fatalf("relay the delivery intent %s of %s %s: %v", intent.ID, intent.PostKind, intent.PostID, err)
			}
		}
	}
	t.Fatalf("delivery intents are still pending after %d passes of the relay", tries)
}

type (
	relayRouteRequestKey struct{}
	relayRouteRelayKey   struct{}
)

type relayRouteTrace struct {
	mu      sync.Mutex
	counted writePathCount
	sent    []string
}

func (trace *relayRouteTrace) send(statements ...string) {
	trace.mu.Lock()
	defer trace.mu.Unlock()
	trace.counted.roundTrips++
	trace.counted.statements += len(statements)
	trace.sent = append(trace.sent, statements...)
}

func (trace *relayRouteTrace) count() writePathCount {
	trace.mu.Lock()
	defer trace.mu.Unlock()
	return trace.counted
}

func (trace *relayRouteTrace) statements() []string {
	trace.mu.Lock()
	defer trace.mu.Unlock()
	return slices.Clone(trace.sent)
}

// relayRouteTracer counts a statement sent on a measured request's own context, one that carries
// the request's timing (accesslog.TimingOf), which work the request detaches does not, or on the
// context the rig relays on.
type relayRouteTracer struct{}

func relayRouteTraceOf(ctx context.Context) *relayRouteTrace {
	if trace, _ := ctx.Value(relayRouteRelayKey{}).(*relayRouteTrace); trace != nil {
		return trace
	}
	if trace, _ := ctx.Value(relayRouteRequestKey{}).(*relayRouteTrace); trace != nil && accesslog.TimingOf(ctx) != nil {
		return trace
	}
	return nil
}

func (relayRouteTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if trace := relayRouteTraceOf(ctx); trace != nil {
		trace.send(data.SQL)
	}
	return ctx
}

func (relayRouteTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (relayRouteTracer) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	if trace := relayRouteTraceOf(ctx); trace != nil {
		statements := make([]string, len(data.Batch.QueuedQueries))
		for index, queued := range data.Batch.QueuedQueries {
			statements[index] = queued.SQL
		}
		trace.send(statements...)
	}
	return ctx
}

func (relayRouteTracer) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (relayRouteTracer) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (relayRouteTracer) TraceCopyFromStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceCopyFromStartData) context.Context {
	if trace := relayRouteTraceOf(ctx); trace != nil {
		trace.send("copy " + data.TableName.Sanitize())
	}
	return ctx
}

func (relayRouteTracer) TraceCopyFromEnd(context.Context, *pgx.Conn, pgx.TraceCopyFromEndData) {}
