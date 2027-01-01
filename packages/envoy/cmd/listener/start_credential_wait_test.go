package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	listenerTryInstance = "start-try"
	listenerTryName     = "envoy-listener " + listenerTryInstance
)

const streamInfoSubject = "$JS.API.STREAM.INFO." + bus.Stream

const authorizationViolation = "Authorization Violation"

const credentialWaitTolerance = 500 * time.Millisecond

const shortCredentialWait = 5 * time.Second

func nkeyAuthorization(t testing.TB, fallback string, users ...string) string {
	entries := append([]string{nkeyUser(fallback)}, users...)
	return fmt.Sprintf("authorization {\n  timeout: %q\n  users = [ %s ]\n}\nno_auth_user: %q\n", untilGiveUp(t), strings.Join(entries, ", "), fallback)
}

func nkeyUser(public string) string { return fmt.Sprintf("{nkey: %q}", public) }

func nkeyUserDenied(public, subject string) string {
	return fmt.Sprintf("{nkey: %q, permissions: {publish: {allow: [\">\"], deny: [%q]}}}", public, subject)
}

func serveStartRoutes(t *testing.T, start *natsStart) string {
	t.Helper()
	var deps atomic.Pointer[listenerDeps]
	mux := http.NewServeMux()
	registerProbeRoutes(mux, &deps, nil, nil, start, nil)
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen for the probe routes: %v", err)
	}
	server := &http.Server{Handler: mux, ReadHeaderTimeout: untilGiveUp(t)}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	return "http://" + listener.Addr().String()
}

func probe(t *testing.T, base, path string) (int, map[string]any) {
	t.Helper()
	ctx, cancel := callContext(t)
	defer cancel()
	status, body := do(t, mustRequest(t, http.MethodGet, base+path).WithContext(ctx))
	var fields map[string]any
	_ = json.Unmarshal([]byte(body), &fields)
	return status, fields
}

type startOutcome struct {
	client *bus.Client
	err    error
	took   time.Duration
}

type listenerStartRun struct {
	begun   bool
	outcome chan startOutcome
	settled bool
}

func newListenerStartRun(t *testing.T) *listenerStartRun {
	t.Helper()
	run := &listenerStartRun{outcome: make(chan startOutcome, 1)}
	t.Cleanup(func() {
		if !run.begun || run.settled {
			return
		}
		if got := testwait.Receive(t, "the listener's start the test stopped following to return", run.outcome); got.client != nil {
			got.client.Close()
		}
	})
	return run
}

func (r *listenerStartRun) begin(cfg config.Service, edge *edgeGrant, start *natsStart, held *heldWaits) {
	r.begun = true
	held.goStart(func() {
		client, err := connectListenerBus(cfg, edge, listenerTryInstance, start)
		r.outcome <- startOutcome{client: client, err: err, took: start.clock.Now().Sub(start.began)}
	})
}

func (r *listenerStartRun) beginStartRule(cfg config.Service, edge *edgeGrant, start *natsStart, logger *logging.Logger) {
	r.begun = true
	go func() {
		client := connectListener(cfg, edge, listenerTryInstance, logger, start)
		r.outcome <- startOutcome{client: client, took: start.clock.Now().Sub(start.began)}
	}()
}

func (r *listenerStartRun) settle(t *testing.T, got startOutcome) {
	t.Helper()
	r.settled = true
	if got.client != nil {
		t.Cleanup(got.client.Close)
	}
}

func (r *listenerStartRun) next(t *testing.T, clock *heldWaits) (*heldWait, *startOutcome) {
	t.Helper()
	w, got, returned := heldNext(t, clock, r.outcome, "the listener's start")
	if !returned {
		return w, nil
	}
	r.settle(t, got)
	return nil, &got
}

func (r *listenerStartRun) nextRead(t *testing.T, clock *heldWaits) *heldWait {
	t.Helper()
	var read *heldWait
	testwait.Until(t, "the edge listener's read of the stream to arm its deadline on the start's clock", func() (string, bool) {
		if read = clock.read(); read != nil {
			return "", true
		}
		if w := clock.armed(); w != nil {
			t.Fatalf("the listener's start asked for a wait of %s at %s on its clock, before its read of the stream armed a deadline there", w.wait, w.at)
		}
		select {
		case got := <-r.outcome:
			r.settle(t, got)
			t.Fatalf("the listener's start returned %s after its first try on its clock, before its read of the stream armed a deadline there: error %v", got.took, got.err)
		default:
		}
		return clock.reading(), false
	})
	return read
}

func (r *listenerStartRun) waitsUntil(t *testing.T, clock *heldWaits, mark time.Duration, each func(i int, w *heldWait)) (*heldWait, []time.Duration) {
	t.Helper()
	var waits []time.Duration
	for {
		w, got := r.next(t, clock)
		if got != nil {
			t.Fatalf("the listener's start returned %s after its first try on its clock, having waited %v, before the %s its credential was refused for: error %v", got.took, waits, mark, got.err)
		}
		waits = append(waits, w.wait)
		if each != nil {
			each(len(waits)-1, w)
		}
		if w.endsPast(mark) {
			return w, waits
		}
		w.end()
	}
}

func (r *listenerStartRun) finish(t *testing.T, clock *heldWaits, by time.Duration) (startOutcome, []time.Duration) {
	t.Helper()
	var waits []time.Duration
	for {
		w, got := r.next(t, clock)
		if got != nil {
			if got.took > by {
				t.Fatalf("the listener's start returned %s after its first try on its clock, past %s, having waited %v since the test let it go on: error %v", got.took, by, waits, got.err)
			}
			return *got, waits
		}
		waits = append(waits, w.wait)
		if w.endsPast(by) {
			t.Fatalf("the listener's start had not returned %s after its first try on its clock, having waited %v since the test let it go on", by, waits)
		}
		w.end()
	}
}

func requireStarting(t *testing.T, base, what string) {
	t.Helper()
	if status, fields := probe(t, base, "/healthz"); status != http.StatusServiceUnavailable || fields["status"] != "starting" {
		t.Fatalf("/healthz %s = %d %v, want 503 starting", what, status, fields)
	}
}

var heldOrigin = time.Date(2026, 11, 27, 0, 0, 0, 0, time.UTC)

type heldWaits struct {
	fake    *clocktest.Fake
	reads   *heldReads
	running sync.WaitGroup
}

func (h *heldWaits) since() time.Duration { return h.fake.Now().Sub(heldOrigin) }

func (h *heldWaits) goStart(f func()) {
	h.running.Add(1)
	go func() {
		defer h.running.Done()
		f()
	}()
}

func (h *heldWaits) pending() (now time.Time, waits, reads []time.Time) {
	h.reads.mu.Lock()
	defer h.reads.mu.Unlock()
	now, armed := h.fake.Now(), h.fake.Armed()
	inFlight := slices.Clone(h.reads.armed)
	for _, deadline := range armed {
		if i := slices.IndexFunc(inFlight, deadline.Equal); i >= 0 {
			inFlight = slices.Delete(inFlight, i, i+1)
			reads = append(reads, deadline)
			continue
		}
		waits = append(waits, deadline)
	}
	return now, waits, reads
}

func (h *heldWaits) armed() *heldWait {
	now, waits, _ := h.pending()
	if len(waits) == 0 {
		return nil
	}
	return h.held(now, waits[0])
}

func (h *heldWaits) read() *heldWait {
	now, _, reads := h.pending()
	if len(reads) == 0 {
		return nil
	}
	return h.held(now, reads[0])
}

func (h *heldWaits) held(now, deadline time.Time) *heldWait {
	return &heldWait{at: now.Sub(heldOrigin), wait: deadline.Sub(now), fake: h.fake, deadline: deadline}
}

func (h *heldWaits) reading() string {
	now, waits, reads := h.pending()
	offsets := func(deadlines []time.Time) []time.Duration {
		counted := make([]time.Duration, 0, len(deadlines))
		for _, deadline := range deadlines {
			counted = append(counted, deadline.Sub(heldOrigin))
		}
		return counted
	}
	return fmt.Sprintf("the start's clock at %s, waits between tries due at %v, reads of the stream in flight due at %v", now.Sub(heldOrigin), offsets(waits), offsets(reads))
}

func (h *heldWaits) release(t *testing.T) {
	returned := make(chan struct{})
	go func() {
		h.running.Wait()
		close(returned)
	}()
	testwait.Until(t, "every connect of the held start to return once the test ended", func() (string, bool) {
		select {
		case <-returned:
			return "", true
		default:
		}
		h.fake.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
			if len(armed) == 0 {
				return now, false
			}
			return armed[0], true
		})
		return h.reading(), false
	})
}

type heldWait struct {
	at, wait time.Duration
	fake     *clocktest.Fake
	deadline time.Time
}

func (w *heldWait) end() { w.fake.Set(w.deadline) }

func (w *heldWait) endsPast(mark time.Duration) bool { return w.at+w.wait > mark }

func heldNext[T any](t *testing.T, clock *heldWaits, returned <-chan T, what string) (w *heldWait, got T, returnedFirst bool) {
	t.Helper()
	testwait.Until(t, what+" to ask its clock for a wait between its tries or to return", func() (string, bool) {
		if w = clock.armed(); w != nil {
			return "", true
		}
		select {
		case got = <-returned:
			returnedFirst = true
			return "", true
		default:
			return clock.reading(), false
		}
	})
	return w, got, returnedFirst
}

func heldFinish[T any](t *testing.T, clock *heldWaits, returned <-chan T, what string, by time.Duration) (T, []time.Duration) {
	t.Helper()
	var waits []time.Duration
	for {
		w, got, done := heldNext(t, clock, returned, what)
		if done {
			if at := clock.since(); at > by {
				t.Fatalf("%s returned at %s on its clock, past %s, having waited %v since the test let it go on", what, at, by, waits)
			}
			return got, waits
		}
		waits = append(waits, w.wait)
		if w.endsPast(by) {
			t.Fatalf("%s had not returned by %s on its clock, having waited %v since the test let it go on", what, by, waits)
		}
		w.end()
	}
}

type heldReads struct {
	*clocktest.Fake
	mu    sync.Mutex
	armed []time.Time
}

func (c *heldReads) WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	c.mu.Lock()
	defer c.mu.Unlock()
	deadline := c.Fake.Now().Add(d)
	read, cancel := c.Fake.WithDeadline(ctx, deadline)
	c.armed = append(c.armed, deadline)
	forget := sync.OnceFunc(func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if i := slices.IndexFunc(c.armed, deadline.Equal); i >= 0 {
			c.armed = slices.Delete(c.armed, i, i+1)
		}
	})
	return read, func() {
		cancel()
		forget()
	}
}

func heldStart(t *testing.T, seed string) (*natsStart, *heldWaits) {
	t.Helper()
	return heldStartWaiting(t, seed, listenerCredentialWait)
}

func heldStartWaiting(t *testing.T, seed string, wait time.Duration) (*natsStart, *heldWaits) {
	t.Helper()
	fake := clocktest.New(heldOrigin)
	clock := &heldWaits{fake: fake, reads: &heldReads{Fake: fake}}
	t.Cleanup(func() { clock.release(t) })
	start := newNATSStart(wait)
	start.clock = clock.reads
	start.extra = append(start.extra, bus.WithEnvironment(testnats.SeedOnly(seed)), bus.WithStartClock(fake))
	return start, clock
}

func awaitClosedTries(t *testing.T, server *testnats.Server, tries int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the server to record %d tries of the listener's start, each closed", tries), func() (string, bool) {
		got := listenerTries(t, server)
		if len(got) > tries {
			t.Fatalf("the server recorded %d tries of the listener's start while it waited after its try %d: %+v", len(got), tries, got)
		}
		closed := 0
		for _, try := range got {
			if try.Stop != nil {
				closed++
			}
		}
		return fmt.Sprintf("%d tries, %d closed", len(got), closed), closed == tries
	})
}

func recordAttr(record slog.Record, key string) string {
	var value string
	record.Attrs(func(attr slog.Attr) bool {
		if attr.Key == key {
			value = attr.Value.String()
			return false
		}
		return true
	})
	return value
}

func listenerTries(t *testing.T, server *testnats.Server) []*natsserver.ConnInfo {
	t.Helper()
	var tries []*natsserver.ConnInfo
	for _, connection := range server.Connections(t) {
		if connection.Name == listenerTryName {
			tries = append(tries, connection)
		}
	}
	return tries
}

// startTries splits the listener's connections that the server recorded into the start's tries, in the
// order they opened, and, for each try, the count of connections that opened while it was open. A try
// whose read of the stream the grant refuses holds one: the refusal on the try's connection leaves the
// read uncertain, and the bus sends the read again on a connection of its own for the definite answer,
// dialed with the client's settings and so under the try's name.
func startTries(connections []*natsserver.ConnInfo) (tries []*natsserver.ConnInfo, within []int) {
	ordered := slices.SortedFunc(slices.Values(connections), func(a, b *natsserver.ConnInfo) int { return a.Start.Compare(b.Start) })
	for _, connection := range ordered {
		if last := len(tries) - 1; last >= 0 && (tries[last].Stop == nil || connection.Start.Before(*tries[last].Stop)) {
			within[last]++
			continue
		}
		tries = append(tries, connection)
		within = append(within, 0)
	}
	return tries, within
}

func triesWaits(t *testing.T, tries []*natsserver.ConnInfo, n int) []time.Duration {
	t.Helper()
	if len(tries) < n {
		t.Fatalf("the server recorded %d tries of the listener's start, want at least %d: %+v", len(tries), n, tries)
	}
	waits := make([]time.Duration, 0, n-1)
	for i := 1; i < n; i++ {
		if tries[i-1].Stop == nil {
			t.Fatalf("try %d of the listener's start is still open on the server, but a later one came: %+v", i, tries)
		}
		waits = append(waits, tries[i].Start.Sub(*tries[i-1].Stop))
	}
	return waits
}

type streamResponder struct {
	mu       sync.Mutex
	took     int
	heldBack []int
}

func startStreamResponder(t *testing.T, uri string, holdBack ...int) *streamResponder {
	t.Helper()
	conn, err := nats.Connect(uri, nats.Name("stream-responder"))
	if err != nil {
		t.Fatalf("connect the stand-in for the server's JetStream as its no_auth_user: %v", err)
	}
	t.Cleanup(conn.Close)
	answer, err := json.Marshal(struct {
		Type string `json:"type"`
		*nats.StreamInfo
	}{"io.nats.jetstream.api.v1.stream_info_response", &nats.StreamInfo{Config: nats.StreamConfig{Name: bus.Stream, Subjects: bus.StreamCarriedSubjects()}}})
	if err != nil {
		t.Fatal(err)
	}
	responder := &streamResponder{}
	if _, err := conn.Subscribe(streamInfoSubject, func(request *nats.Msg) {
		responder.mu.Lock()
		responder.took++
		held := slices.Contains(holdBack, responder.took)
		if held {
			responder.heldBack = append(responder.heldBack, responder.took)
		}
		responder.mu.Unlock()
		if !held {
			_ = request.Respond(answer)
		}
	}); err != nil {
		t.Fatalf("subscribe the stand-in for the server's JetStream to %s: %v", streamInfoSubject, err)
	}
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the stand-in's subscription to %s: %v", streamInfoSubject, err)
	}
	return responder
}

func (r *streamResponder) awaitHeldBack(t *testing.T, n int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the stand-in for the server's JetStream to hold back %d requests of the stream's info", n), func() (string, bool) {
		r.mu.Lock()
		defer r.mu.Unlock()
		return fmt.Sprintf("took %d requests, held back those at %v", r.took, r.heldBack), len(r.heldBack) >= n
	})
}

func TestTheListenerStartWaitsOutACredentialRefusal(t *testing.T) {
	t.Parallel()
	const (
		reloadAt = 30 * time.Second
		watchdog = 90 * time.Second
	)
	wantWaits := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 10 * time.Second, 10 * time.Second}
	for _, row := range []struct {
		name                string
		refusing, admitting func(t *testing.T, public, fallback string) string
		refusal             string
		grant               bool
	}{
		{
			name:     "the server does not know the nkey",
			refusing: func(t *testing.T, _, fallback string) string { return nkeyAuthorization(t, fallback) },
			admitting: func(t *testing.T, public, fallback string) string {
				return nkeyAuthorization(t, fallback, nkeyUser(public))
			},
			refusal: authorizationViolation,
		},
		{
			name: "the nkey's grant lacks the stream's info",
			refusing: func(t *testing.T, public, fallback string) string {
				return nkeyAuthorization(t, fallback, nkeyUserDenied(public, streamInfoSubject))
			},
			admitting: func(t *testing.T, public, fallback string) string {
				return nkeyAuthorization(t, fallback, nkeyUser(public))
			},
			refusal: `Permissions Violation for Publish to "` + streamInfoSubject + `"`,
			grant:   true,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			run := newListenerStartRun(t)
			seed, public := testnats.User(t)
			_, fallback := testnats.User(t)
			server, uri := testnats.StartConfig(t, row.refusing(t, public, fallback), []string{"-js"}, true)
			start, clock := heldStart(t, seed)
			base := serveStartRoutes(t, start)
			requireStarting(t, base, "before the start")
			cfg := config.Service{MachineID: "start-credential-wait", NATSURLs: []string{uri}, NATSReplicas: 1}

			if row.grant {
				var logs logtest.Buffer
				grantWaits := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second}
				began := time.Now()
				run.beginStartRule(cfg, nil, start, logging.NewWithWriter("test", &logs))
				refusals := testwait.Until(t, fmt.Sprintf("the start to name the grant's refusal at ERROR at its first %d tries", len(grantWaits)), func() ([]map[string]any, bool) {
					if w := clock.armed(); w != nil {
						t.Fatalf("the listener's start asked for a wait of %s at %s on its clock while the grant refused the stream's reconcile, want each try to get in and the start rule to wait", w.wait, w.at)
					}
					refusals := linesIn(logs.String(), streamRefusedLine, map[string]any{"level": "ERROR", "stream": bus.Stream})
					return refusals, len(refusals) >= len(grantWaits)
				})
				text, _ := refusals[0]["error"].(string)
				logged := strings.Contains(text, row.refusal)
				for i, want := range grantWaits {
					logged = logged && refusals[i]["retry_in"] == want.String()
				}
				if !logged {
					t.Fatalf("the start's first refusals = %v, want the server's %q, retry_in %v", refusals[:len(grantWaits)], row.refusal, grantWaits)
				}
				requireStarting(t, base, "while the grant refused the stream's reconcile")
				if status, _ := probe(t, base, "/livez"); status != http.StatusNoContent {
					t.Fatalf("/livez answered %d while the grant refused the stream's reconcile, want 204", status)
				}
				if err := server.Reload(t, row.admitting(t, public, fallback)); err != nil {
					t.Fatalf("reload the server with an authorization that admits the listener: %v", err)
				}
				got := testwait.Receive(t, "the listener's start to connect once the server granted the stream's info", run.outcome)
				run.settle(t, got)
				if got.client == nil {
					t.Fatalf("the listener's start returned no client %s after its first try, once the server granted the stream's info", time.Since(began))
				}
				if _, err := got.client.JS().StreamInfo(bus.Stream); err != nil {
					t.Fatalf("read the %s stream the start reconciled: %v", bus.Stream, err)
				}
				requireStarting(t, base, "after the start")
				tries, repeats := startTries(listenerTries(t, server))
				waits := triesWaits(t, tries, len(grantWaits)+1)
				t.Logf("the start connected %s after its first try; the server recorded %d tries, connections within each %v, waits between the first five: %v", time.Since(began), len(tries), repeats, waits)
				for i, want := range grantWaits {
					if repeats[i] != 1 {
						t.Fatalf("the server recorded connections %v within the start's tries, want one within each of the first %d, the refused read's definite repeat", repeats, len(grantWaits))
					}
					if gap := waits[i] - want; gap > credentialWaitTolerance || gap < -credentialWaitTolerance {
						t.Fatalf("the server recorded waits %v between the start's first five tries, want %v, each within %s", waits, grantWaits, credentialWaitTolerance)
					}
				}
				return
			}
			run.begin(cfg, nil, start, clock)
			held, waits := run.waitsUntil(t, clock, reloadAt, func(i int, _ *heldWait) {
				awaitClosedTries(t, server, i+1)
				if i > 0 {
					return
				}
				if status, fields := probe(t, base, "/healthz"); status != http.StatusServiceUnavailable || !strings.Contains(fmt.Sprint(fields["error"]), row.refusal) {
					t.Fatalf("/healthz answered %d %v while the server refused the start's credential, want 503 naming %q", status, fields, row.refusal)
				}
				if status, _ := probe(t, base, "/livez"); status != http.StatusNoContent {
					t.Fatalf("/livez answered %d while the server refused the start's credential, want 204", status)
				}
			})
			if err := server.Reload(t, row.admitting(t, public, fallback)); err != nil {
				t.Fatalf("reload the server with an authorization that admits the listener: %v", err)
			}
			held.end()

			got, after := run.finish(t, clock, watchdog)
			if got.err != nil {
				t.Fatalf("the listener's start returned %v %s after its first try on its clock, want it to connect once the server admits it", got.err, got.took)
			}
			if _, err := got.client.JS().StreamInfo(bus.Stream); err != nil {
				t.Fatalf("read the %s stream the start reconciled: %v", bus.Stream, err)
			}
			requireStarting(t, base, "after the start")
			t.Logf("the start waited %v up to the reload and %v after it, and connected %s after its first try on its clock; the server recorded %d tries", waits, after, got.took, len(listenerTries(t, server)))
			if !slices.Equal(waits, wantWaits) {
				t.Fatalf("the start waited %v between its tries up to the reload at %s, want %v", waits, reloadAt, wantWaits)
			}
		})
	}
}

const edgeStartMachine = "edge-start-wait"

type edgeStartServer struct {
	server                      *testnats.Server
	uri, seed, public, fallback string
}

func startEdgeStartServer(t *testing.T, authorization func(t *testing.T, public, fallback string) string) edgeStartServer {
	t.Helper()
	var rig edgeStartServer
	rig.seed, rig.public = testnats.User(t)
	_, rig.fallback = testnats.User(t)
	rig.server, rig.uri = testnats.StartConfig(t, authorization(t, rig.public, rig.fallback), []string{"-js"}, true)
	owner, err := bus.ConnectOwningStream([]string{rig.uri}, bus.WithName("stream-owner"))
	if err != nil {
		t.Fatalf("create the %s stream as the server's no_auth_user: %v", bus.Stream, err)
	}
	t.Cleanup(owner.Close)
	return rig
}

func startResponderEdgeServer(t *testing.T) (edgeStartServer, *streamResponder) {
	t.Helper()
	var rig edgeStartServer
	rig.seed, rig.public = testnats.User(t)
	_, rig.fallback = testnats.User(t)
	rig.server, rig.uri = testnats.StartConfig(t, nkeyAuthorization(t, rig.fallback, nkeyUser(rig.public)), nil, true)
	return rig, startStreamResponder(t, rig.uri, 2)
}

func edgeStartRun(t *testing.T, uri string) (config.Service, *edgeGrant) {
	t.Helper()
	edge, err := newEdgeGrant(edgeStartMachine, []string{edgeProject}, metrics.New())
	if err != nil {
		t.Fatalf("the edge listener's grant: %v", err)
	}
	return config.Service{MachineID: edgeStartMachine, NATSURLs: []string{uri}, NATSReplicas: 1, EdgeProjects: []string{edgeProject}}, edge
}

func TestAnEdgeListenerStartWaitsOutACredentialRefusal(t *testing.T) {
	t.Parallel()
	const (
		reloadAt = 20 * time.Second
		watchdog = 60 * time.Second
	)
	wantWaits := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 10 * time.Second}
	run := newListenerStartRun(t)
	rig := startEdgeStartServer(t, func(t *testing.T, _, fallback string) string { return nkeyAuthorization(t, fallback) })
	cfg, edge := edgeStartRun(t, rig.uri)
	start, clock := heldStart(t, rig.seed)
	base := serveStartRoutes(t, start)

	run.begin(cfg, edge, start, clock)
	held, waits := run.waitsUntil(t, clock, reloadAt, func(i int, _ *heldWait) {
		awaitClosedTries(t, rig.server, i+1)
		if i > 0 {
			return
		}
		if status, fields := probe(t, base, "/healthz"); status != http.StatusServiceUnavailable || !strings.Contains(fmt.Sprint(fields["error"]), authorizationViolation) {
			t.Fatalf("/healthz answered %d %v while the server refused the edge listener's nkey, want 503 naming %q", status, fields, authorizationViolation)
		}
		if status, _ := probe(t, base, "/livez"); status != http.StatusNoContent {
			t.Fatalf("/livez answered %d while the server refused the edge listener's nkey, want 204", status)
		}
	})
	if err := rig.server.Reload(t, nkeyAuthorization(t, rig.fallback, nkeyUser(rig.public))); err != nil {
		t.Fatalf("reload the server with an authorization that admits the edge listener: %v", err)
	}
	held.end()

	got, after := run.finish(t, clock, watchdog)
	if got.err != nil {
		t.Fatalf("the edge listener's start returned %v %s after its first try on its clock, want it to connect once the server admits it", got.err, got.took)
	}
	requireStarting(t, base, "after the edge listener's start")
	t.Logf("the start waited %v up to the reload and %v after it, and connected %s after its first try on its clock; the server recorded %d tries", waits, after, got.took, len(listenerTries(t, rig.server)))
	if !slices.Equal(waits, wantWaits) {
		t.Fatalf("the edge listener's start waited %v between its tries up to the reload at %s, want %v", waits, reloadAt, wantWaits)
	}
}

func TestAnEdgeListenerStartWaitsOutARefusedReadOfTheStream(t *testing.T) {
	t.Parallel()
	const watchdog = 60 * time.Second
	readRefusal := `Permissions Violation for Publish to "` + streamInfoSubject + `"`
	refusingRead := func(t *testing.T, public, fallback string) string {
		return nkeyAuthorization(t, fallback, nkeyUserDenied(public, streamInfoSubject))
	}

	t.Run("a read the grant refuses and then holds is waited out", func(t *testing.T) {
		t.Parallel()
		const reloadAt = 20 * time.Second
		run := newListenerStartRun(t)
		rig := startEdgeStartServer(t, refusingRead)
		cfg, edge := edgeStartRun(t, rig.uri)
		start, clock := heldStart(t, rig.seed)
		base := serveStartRoutes(t, start)

		run.begin(cfg, edge, start, clock)
		held, waits := run.waitsUntil(t, clock, reloadAt, func(i int, _ *heldWait) {
			if i > 0 {
				return
			}
			if status, fields := probe(t, base, "/healthz"); status != http.StatusServiceUnavailable || !strings.Contains(fmt.Sprint(fields["error"]), readRefusal) {
				t.Fatalf("/healthz answered %d %v while the grant refused the edge listener's read of the stream, want 503 naming %q", status, fields, readRefusal)
			}
		})
		if err := rig.server.Reload(t, nkeyAuthorization(t, rig.fallback, nkeyUser(rig.public))); err != nil {
			t.Fatalf("reload the server with a grant that holds the edge listener's read: %v", err)
		}
		held.end()

		got, after := run.finish(t, clock, watchdog)
		if got.err != nil {
			t.Fatalf("the edge listener's start returned %v %s after its first try on its clock, want it to complete once the grant holds its read", got.err, got.took)
		}
		requireStarting(t, base, "after the edge listener's start")
		t.Logf("the start waited %v up to the reload and %v after it, and completed %s after its first try on its clock, having tried %d times", waits, after, got.took, len(listenerTries(t, rig.server)))
	})

	t.Run("a read the grant refuses for good keeps the listener up and not ready past the bound", func(t *testing.T) {
		t.Parallel()
		var logs logtest.Buffer
		run := newListenerStartRun(t)
		rig := startEdgeStartServer(t, refusingRead)
		cfg, edge := edgeStartRun(t, rig.uri)
		start, clock := heldStartWaiting(t, rig.seed, shortCredentialWait)
		base := serveStartRoutes(t, start)
		began := time.Now()
		run.beginStartRule(cfg, edge, start, logging.NewWithWriter("test", &logs))
		var waits []time.Duration
		for len(waits) < 3 {
			w, got := run.next(t, clock)
			if got != nil {
				t.Fatalf("the edge listener's start returned %s after its first try on its clock, having waited %v, though the grant refuses its read: error %v", got.took, waits, got.err)
			}
			waits = append(waits, w.wait)
			w.end()
		}
		if want := []time.Duration{time.Second, 2 * time.Second, 2 * time.Second}; !slices.Equal(waits, want) {
			t.Fatalf("the edge listener's start waited %v between the tries of its first try, want %v, the last cut to end at its bound, %s", waits, want, shortCredentialWait)
		}
		refusals := testwait.Until(t, fmt.Sprintf("the edge listener's start to log %q at two tries past the bound", streamRefusedLine), func() ([]map[string]any, bool) {
			select {
			case got := <-run.outcome:
				run.settle(t, got)
				t.Fatalf("the edge listener's start returned while the grant refused its read of the stream, want it to go on trying:\n%s", logs.String())
			default:
			}
			if w := clock.armed(); w != nil {
				t.Fatalf("the edge listener's start asked for a wait of %s at %s on its clock past its bound, want the start rule to wait", w.wait, w.at)
			}
			refusals := linesIn(logs.String(), streamRefusedLine, map[string]any{"level": "ERROR", "stream": bus.Stream, "grant": edgeListenerGrant})
			return refusals, len(refusals) >= 2
		})
		for _, refusal := range refusals {
			if text, _ := refusal["error"].(string); !strings.Contains(text, readRefusal) || refusal["subject"] != streamInfoSubject || refusal["retry_in"] == nil {
				t.Fatalf("the edge listener's refusal line %v, want the read's refusal %q, the subject %q and retry_in", refusal, readRefusal, streamInfoSubject)
			}
		}
		requireStarting(t, base, "while the grant refused the edge listener's read of the stream past the credential wait")
		if status, _ := probe(t, base, "/livez"); status != http.StatusNoContent {
			t.Fatalf("/livez answered %d while the grant refused the edge listener's read of the stream past the credential wait, want 204", status)
		}
		t.Logf("the edge listener's start still ran %s after its first try, past its bound, having logged %d refusals of its read", time.Since(began), len(refusals))
		if err := rig.server.Reload(t, nkeyAuthorization(t, rig.fallback, nkeyUser(rig.public))); err != nil {
			t.Fatalf("reload the server with a grant that holds the edge listener's read: %v", err)
		}
		got := testwait.Receive(t, "the edge listener's start to complete once the grant holds its read", run.outcome)
		run.settle(t, got)
		if got.client == nil {
			t.Fatalf("the edge listener's start returned no client %s after its first try, once the grant held its read", time.Since(began))
		}
		requireStarting(t, base, "after the edge listener's start")
	})

	t.Run("a stream the server does not hold is read again until a program creates it", func(t *testing.T) {
		t.Parallel()
		var logs logtest.Buffer
		run := newListenerStartRun(t)
		seed, public := testnats.User(t)
		_, fallback := testnats.User(t)
		_, uri := testnats.StartConfig(t, nkeyAuthorization(t, fallback, nkeyUser(public)), []string{"-js"}, true)
		cfg, edge := edgeStartRun(t, uri)
		start, clock := heldStart(t, seed)
		base := serveStartRoutes(t, start)
		missing := func() []map[string]any {
			return linesIn(logs.String(), edgeStreamMissingLine, map[string]any{"level": "ERROR", "stream": bus.Stream})
		}

		began := time.Now()
		run.beginStartRule(cfg, edge, start, logging.NewWithWriter("test", &logs))
		lines := testwait.Until(t, fmt.Sprintf("the edge listener's start to log %q at two tries", edgeStreamMissingLine), func() ([]map[string]any, bool) {
			select {
			case got := <-run.outcome:
				run.settle(t, got)
				t.Fatalf("the edge listener's start on a server with no stream returned %s after its first try, want it to go on reading the stream:\n%s", time.Since(began), logs.String())
			default:
			}
			if w := clock.armed(); w != nil {
				t.Fatalf("the edge listener's start on a server with no stream asked for a wait of %s at %s on its clock, want each try to end at its read and the start rule to wait", w.wait, w.at)
			}
			lines := missing()
			return lines, len(lines) >= 2
		})
		const want = "the server holds no " + bus.Stream + " stream"
		if lines[0]["retry_in"] != "1s" || lines[1]["retry_in"] != "2s" || !strings.Contains(fmt.Sprint(lines[0]["error"]), want) {
			t.Fatalf("the edge listener's first lines for the missing stream = %v, want the read's error naming %q, retry_in 1s then 2s", lines[:2], want)
		}
		requireStarting(t, base, "while the server held no stream")
		if status, _ := probe(t, base, "/livez"); status != http.StatusNoContent {
			t.Fatalf("/livez answered %d while the server held no stream, want 204", status)
		}

		owner, err := bus.ConnectOwningStream([]string{uri}, bus.WithName("stream-owner"))
		if err != nil {
			t.Fatalf("create the %s stream, as a shared listener does: %v", bus.Stream, err)
		}
		t.Cleanup(owner.Close)
		got := testwait.Receive(t, "the edge listener's start to complete once the stream was created", run.outcome)
		run.settle(t, got)
		if got.client == nil {
			t.Fatalf("the edge listener's start returned no client %s after its first try, once the stream was created", time.Since(began))
		}
		requireStarting(t, base, "after the edge listener's start")
		t.Logf("the start completed %s after its first try, having logged %d lines for the missing stream", time.Since(began), len(missing()))
	})

	t.Run("a read the server never answers ends the try at its deadline", func(t *testing.T) {
		t.Parallel()
		run := newListenerStartRun(t)
		rig, responder := startResponderEdgeServer(t)
		cfg, edge := edgeStartRun(t, rig.uri)
		start, clock := heldStart(t, rig.seed)
		run.begin(cfg, edge, start, clock)

		read := run.nextRead(t, clock)
		if read.at != 0 || read.wait != streamRead {
			t.Fatalf("the edge listener's read of the stream armed a deadline %s ahead at %s on the start's clock, want %s ahead at its first try", read.wait, read.at, streamRead)
		}
		responder.awaitHeldBack(t, 1)
		clock.fake.Set(read.deadline.Add(-time.Nanosecond))
		if still := clock.read(); still == nil || !still.deadline.Equal(read.deadline) {
			t.Fatalf("the edge listener's read of the stream no longer waited a nanosecond short of its deadline, %s after its first try on the start's clock: %s", streamRead, clock.reading())
		}
		read.end()

		got, waits := run.finish(t, clock, streamRead)
		if len(waits) != 0 {
			t.Fatalf("the edge listener's start waited %v between its tries after its read of the stream ran out, want it to end at once: error %v", waits, got.err)
		}
		const readFailed = "edge mode: read the " + bus.Stream + " stream: "
		if got.took != streamRead || !errors.Is(got.err, context.DeadlineExceeded) || !strings.Contains(fmt.Sprint(got.err), readFailed) {
			t.Fatalf("the edge listener's start ended %s after its first try on its clock with %v, want at the read's deadline, %s, with the read's own end naming %q", got.took, got.err, streamRead, readFailed)
		}
		if refusal := start.refusal.Load(); refusal != nil {
			t.Fatalf("the start reported the end of its read of the stream as a refusal of its credential: %s", *refusal)
		}
		if startCredentialRefused(got.err) || !natsConnectionError(bus.LastTryError(got.err)) {
			t.Fatalf("the start rule would end the start on the read that ran out, %v, want it to try the read again as it tries a NATS that did not answer", got.err)
		}
		awaitClosedTries(t, rig.server, 1)
	})
}

func TestAnEdgeListenerStartWaitsOutAnAuthorizationRefusalItsReadMeetsAsTheConnectionsLastError(t *testing.T) {
	t.Parallel()
	const watchdog = 60 * time.Second
	var records logtest.Recorder
	run := newListenerStartRun(t)
	rig, responder := startResponderEdgeServer(t)
	cfg, edge := edgeStartRun(t, rig.uri)
	start, clock := heldStart(t, rig.seed)
	start.extra = append(start.extra, bus.WithLogger(slog.New(&records)), bus.WithPromptReconnect())
	base := serveStartRoutes(t, start)

	run.begin(cfg, edge, start, clock)
	read := run.nextRead(t, clock)
	responder.awaitHeldBack(t, 1)
	if err := rig.server.Reload(t, nkeyAuthorization(t, rig.fallback)); err != nil {
		t.Fatalf("reload the server without the edge listener's user: %v", err)
	}
	testwait.Eventually(t, "the edge listener's connection to log that the server refused its next try", func() bool {
		return slices.ContainsFunc(records.Records(), func(record slog.Record) bool {
			return record.Message == "envoy nats reconnect attempt failed" && strings.Contains(strings.ToLower(recordAttr(record, "error")), "authorization violation")
		})
	})
	read.end()
	w, got := run.next(t, clock)
	if got != nil {
		t.Fatalf("the edge listener's start returned %v %s after its first try on its clock, want it to wait out the read's refusal", got.err, got.took)
	}
	const lastError = "the connection's last error: nats: authorization violation"
	refusal, logged := slog.Record{}, false
	for _, record := range records.Records() {
		if record.Message == "envoy nats credential refused at start; trying again" && strings.Contains(strings.ToLower(recordAttr(record, "error")), lastError) {
			refusal, logged = record, true
			break
		}
	}
	if !logged {
		t.Fatalf("the start asked for a wait of %s at %s on its clock, but no WARN line says it waits out a refusal naming %q", w.wait, w.at, lastError)
	}
	t.Logf("the start waits out: %s", recordAttr(refusal, "error"))
	if status, fields := probe(t, base, "/healthz"); status != http.StatusServiceUnavailable || !strings.Contains(strings.ToLower(fmt.Sprint(fields["error"])), lastError) {
		t.Fatalf("/healthz answered %d %v while the start waited out a refusal, want 503 naming %q", status, fields, lastError)
	}
	if err := rig.server.Reload(t, nkeyAuthorization(t, rig.fallback, nkeyUser(rig.public))); err != nil {
		t.Fatalf("reload the server with the edge listener's user: %v", err)
	}
	w.end()

	outcome, _ := run.finish(t, clock, watchdog)
	if outcome.err != nil {
		t.Fatalf("the edge listener's start returned %v %s after its first try on its clock, want it to complete once the server admits it again", outcome.err, outcome.took)
	}
	requireStarting(t, base, "after the edge listener's start")
}

type rotatingForwarder struct {
	listener net.Listener
	members  []string
	dialing  context.Context

	mu     sync.Mutex
	next   int
	conns  map[net.Conn]struct{}
	closed bool
}

func startRotatingForwarder(t *testing.T, memberURLs []string) *rotatingForwarder {
	t.Helper()
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen for the forwarder: %v", err)
	}
	forwarder := &rotatingForwarder{listener: listener, conns: map[net.Conn]struct{}{}, dialing: testwait.Context(t)}
	for _, member := range memberURLs {
		parsed, err := url.Parse(member)
		if err != nil {
			t.Fatalf("read the member URL %q: %v", member, err)
		}
		forwarder.members = append(forwarder.members, parsed.Host)
	}
	go forwarder.serve()
	t.Cleanup(forwarder.close)
	return forwarder
}

func (f *rotatingForwarder) url() string { return "nats://" + f.listener.Addr().String() }

func (f *rotatingForwarder) serve() {
	for {
		client, err := f.listener.Accept()
		if err != nil {
			return
		}
		f.mu.Lock()
		member := f.members[f.next%len(f.members)]
		f.next++
		f.mu.Unlock()
		go f.join(client, member)
	}
}

func (f *rotatingForwarder) join(client net.Conn, member string) {
	upstream, err := (&net.Dialer{}).DialContext(f.dialing, "tcp", member)
	if err != nil {
		_ = client.Close()
		return
	}
	if !f.track(client, upstream) {
		return
	}
	copied := make(chan struct{})
	go func() {
		_, _ = io.Copy(upstream, client)
		_ = upstream.Close()
		_ = client.Close()
		close(copied)
	}()
	_, _ = io.Copy(client, upstream)
	_ = upstream.Close()
	_ = client.Close()
	<-copied
	f.mu.Lock()
	delete(f.conns, client)
	delete(f.conns, upstream)
	f.mu.Unlock()
}

func (f *rotatingForwarder) track(conns ...net.Conn) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		for _, conn := range conns {
			_ = conn.Close()
		}
		return false
	}
	for _, conn := range conns {
		f.conns[conn] = struct{}{}
	}
	return true
}

func (f *rotatingForwarder) close() {
	f.mu.Lock()
	f.closed = true
	conns := make([]net.Conn, 0, len(f.conns))
	for conn := range f.conns {
		conns = append(conns, conn)
	}
	f.mu.Unlock()
	_ = f.listener.Close()
	for _, conn := range conns {
		_ = conn.Close()
	}
}

type memberReload struct {
	member int
	at     time.Duration
}

func TestTheListenerStartConnectsOnceTheServersHaveReloaded(t *testing.T) {
	t.Parallel()
	const watchdog = 120 * time.Second
	for _, row := range []struct {
		name         string
		reloads      []memberReload
		throughThird bool
		withinFirst  time.Duration
	}{
		{
			name:         "only the third server reloads",
			reloads:      []memberReload{{member: 2, at: 30 * time.Second}},
			throughThird: true,
			withinFirst:  30 * time.Second,
		},
		{
			name:    "the third, the first and the second server reload in turn",
			reloads: []memberReload{{member: 2, at: 30 * time.Second}, {member: 0, at: 50 * time.Second}, {member: 1, at: 70 * time.Second}},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			run := newListenerStartRun(t)
			seed, public := testnats.User(t)
			_, fallback := testnats.User(t)
			cluster := testnats.StartClusterConfig(t, 3, nkeyAuthorization(t, fallback))
			forwarder := startRotatingForwarder(t, cluster.URLs())
			start, clock := heldStart(t, seed)
			reload := func(reload memberReload) {
				if err := cluster.ReloadMember(t, reload.member, nkeyAuthorization(t, fallback, nkeyUser(public))); err != nil {
					t.Fatalf("reload server %s with an authorization that admits the listener: %v", cluster.Name(reload.member), err)
				}
			}

			run.begin(config.Service{MachineID: "start-cluster-reload", NATSURLs: []string{forwarder.url()}, NATSReplicas: 1}, nil, start, clock)
			pending := row.reloads
			var got *startOutcome
			var waits []time.Duration
			for got == nil {
				var w *heldWait
				if w, got = run.next(t, clock); got != nil {
					break
				}
				waits = append(waits, w.wait)
				for len(pending) > 0 && w.endsPast(pending[0].at) {
					reload(pending[0])
					pending = pending[1:]
				}
				if w.endsPast(watchdog) {
					t.Fatalf("watchdog: the listener's start had not returned %s after its first try on its clock, having waited %v", watchdog, waits)
				}
				w.end()
			}
			if len(pending) == len(row.reloads) {
				t.Fatalf("the listener's start returned %s after its first try on its clock, before the %s its credential was refused for: error %v", got.took, pending[0].at, got.err)
			}
			for _, later := range pending {
				reload(later)
			}
			if got.err != nil {
				t.Fatalf("the listener's start returned %v %s after its first try on its clock, want it to connect once a server admits it", got.err, got.took)
			}
			if _, err := got.client.JS().StreamInfo(bus.Stream); err != nil {
				t.Fatalf("read the %s stream the start reconciled: %v", bus.Stream, err)
			}
			server, after := got.client.Conn.ConnectedServerName(), got.took-row.reloads[0].at
			t.Logf("the start connected through %s, %s after the first reload and %s after its first try on its clock, having waited %v", server, after, got.took, waits)
			if row.throughThird {
				if want := cluster.Name(2); server != want {
					t.Fatalf("the start connected through %s, want %s, the one server that admits it", server, want)
				}
				if after > row.withinFirst {
					t.Fatalf("the start connected %s after the third server reloaded on its clock, want within %s", after, row.withinFirst)
				}
			}
		})
	}
}

func TestTheListenerStartEndsAtTheCredentialBound(t *testing.T) {
	t.Parallel()

	t.Run("a credential the server never admits ends the listener at the bound", func(t *testing.T) {
		t.Parallel()
		run := newListenerStartRun(t)
		seed, public := testnats.User(t)
		_, fallback := testnats.User(t)
		server, uri := testnats.StartConfig(t, nkeyAuthorization(t, fallback), []string{"-js"}, true)
		start, clock := heldStartWaiting(t, seed, shortCredentialWait)
		run.begin(config.Service{MachineID: "start-bound", NATSURLs: []string{uri}, NATSReplicas: 1}, nil, start, clock)
		got, waits := run.finish(t, clock, shortCredentialWait)
		if got.err == nil {
			t.Fatalf("the listener's start connected %s after its first try on its clock, though the server never admits its credential", got.took)
		}
		if want := []time.Duration{time.Second, 2 * time.Second, 2 * time.Second}; !slices.Equal(waits, want) || got.took != shortCredentialWait {
			t.Fatalf("the listener's start waited %v between its tries and ended %s after its first try on its clock, want waits %v and an end at its bound, %s: error %v", waits, got.took, want, shortCredentialWait, got.err)
		}
		if !startCredentialRefused(got.err) {
			t.Fatalf("the start rule would try the start again after it ended at its bound with %v, want it to end the start there", got.err)
		}
		awaitClosedTries(t, server, 4)
		line := startFailureLine(got.err, start, testnats.SeedOnly(seed))
		for _, want := range []string{public, authorizationViolation} {
			if !strings.Contains(line, want) {
				t.Fatalf("the line the start ends the process with, %q, does not name %q", line, want)
			}
		}
	})

	t.Run("a port where nothing listens ends the start after main's ten tries", func(t *testing.T) {
		t.Parallel()
		run := newListenerStartRun(t)
		seed, _ := testnats.User(t)
		start, clock := heldStart(t, seed)
		cfg := config.Service{MachineID: "start-refused-port", NATSURLs: []string{"nats://" + testport.Refused(t)}, NATSReplicas: 1}
		run.begin(cfg, nil, start, clock)
		got, waits := run.finish(t, clock, mainsTenTries)
		if got.err == nil {
			t.Fatalf("the listener's start connected to a port where nothing listens, %s after its first try on its clock", got.took)
		}
		if want := slices.Repeat([]time.Duration{time.Second}, 10); !slices.Equal(waits, want) || got.took != mainsTenTries {
			t.Fatalf("the listener's start waited %v and ended %s after its first try on its clock, want main's ten waits %v, ending at %s: error %v", waits, got.took, want, mainsTenTries, got.err)
		}
		if refusal := start.refusal.Load(); refusal != nil {
			t.Fatalf("the start reported a refused dial as a refusal of its credential: %s", *refusal)
		}
	})
}
