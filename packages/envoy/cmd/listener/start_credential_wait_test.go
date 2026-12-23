package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/config"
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

const shortCredentialWait = 5 * time.Second

func nkeyAuthorization(fallback string, users ...string) string {
	entries := append([]string{nkeyUser(fallback)}, users...)
	return fmt.Sprintf("authorization {\n  users = [ %s ]\n}\nno_auth_user: %q\n", strings.Join(entries, ", "), fallback)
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
	server := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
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
	exited *stepExit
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

func (r *listenerStartRun) beginStep(cfg config.Service, edge *edgeGrant, start *natsStart, held *heldWaits, environment func(string) (string, bool)) {
	r.begun = true
	held.goStart(func() {
		exit := &stepExit{}
		client, err := openListenerBus(cfg, edge, listenerTryInstance, start, log.New(&exit.written, "", 0), environment, exit.exit)
		r.outcome <- startOutcome{client: client, err: err, took: start.clock.Now().Sub(start.began), exited: exit}
	})
}

type stepExit struct {
	written logtest.Buffer
	codes   []int
	atExit  string
}

func (e *stepExit) exit(code int) {
	if len(e.codes) == 0 {
		e.atExit = e.written.String()
	}
	e.codes = append(e.codes, code)
}

func requireStepExited(t *testing.T, got startOutcome, server *testnats.Server, tries int, wants ...string) string {
	t.Helper()
	if got.exited == nil {
		t.Fatalf("the run is the listener's connect, not main's step (beginStep): error %v", got.err)
	}
	if !slices.Equal(got.exited.codes, []int{1}) {
		t.Fatalf("main's step called its exit with %v after the start failed with %v, want once, with 1: main ends the process there", got.exited.codes, got.err)
	}
	awaitClosedTries(t, server, tries)
	line := got.exited.atExit
	if strings.Count(line, "\n") != 1 || !strings.HasSuffix(line, "\n") {
		t.Fatalf("main's step had written %q when it called its exit, want one line, the process's last", line)
	}
	for _, want := range wants {
		if !strings.Contains(line, want) {
			t.Fatalf("the line main's step ends the process with, %q, does not name %q", line, want)
		}
	}
	return line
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

// WithTimeout is the fake's deadline context d from its present, recorded until its cancel runs.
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
	}{"io.nats.jetstream.api.v1.stream_info_response", &nats.StreamInfo{Config: nats.StreamConfig{Name: bus.Stream, Subjects: bus.StreamSubjects()}}})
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
	ctx, cancel := clock.WithShownDeadline(testwait.Context(t))
	defer cancel()
	if err := conn.FlushWithContext(ctx); err != nil {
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

// TestTheListenerStartWaitsOutACredentialRefusal (c-start-accept): a start whose credential the
// server refuses, at the connect or at the stream's reconcile, waits out the refusal with waits of
// 1, 2, 4 and 8 seconds between its first five tries, and of the 10 s cap after them, answers
// /healthz 503 naming the refusal and /livez 204 meanwhile, and connects and reconciles the stream
// once the server reloads an authorization that admits it, 30 s after the start's first try, as the
// hub's reloader does. The start then returns no error and /healthz answers as on main. Without the
// wait the start ends with the refusal: after main's ten tries, about ten seconds, at the connect,
// and at once at the reconcile.
//
// The start runs on a held clock (heldStart): each wait is the one the start asked for, the server
// records one try, closed, before each wait and none during it, and the reload comes while the
// start waits across the 30 s mark on its clock.
func TestTheListenerStartWaitsOutACredentialRefusal(t *testing.T) {
	t.Parallel()
	const (
		reloadAt = 30 * time.Second
		watchdog = 90 * time.Second
	)
	wantWaits := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 10 * time.Second, 10 * time.Second}
	for _, row := range []struct {
		name                string
		refusing, admitting func(public, fallback string) string
		refusal             string
	}{
		{
			name:      "the server does not know the nkey",
			refusing:  func(_, fallback string) string { return nkeyAuthorization(fallback) },
			admitting: func(public, fallback string) string { return nkeyAuthorization(fallback, nkeyUser(public)) },
			refusal:   authorizationViolation,
		},
		{
			name: "the nkey's grant lacks the stream's info",
			refusing: func(public, fallback string) string {
				return nkeyAuthorization(fallback, nkeyUserDenied(public, streamInfoSubject))
			},
			admitting: func(public, fallback string) string { return nkeyAuthorization(fallback, nkeyUser(public)) },
			refusal:   `Permissions Violation for Publish to "` + streamInfoSubject + `"`,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			run := newListenerStartRun(t)
			seed, public := testnats.User(t)
			_, fallback := testnats.User(t)
			server, uri := testnats.StartConfig(t, row.refusing(public, fallback), []string{"-js"}, true)
			start, clock := heldStart(t, seed)
			base := serveStartRoutes(t, start)
			if status, fields := probe(t, base, "/healthz"); status != http.StatusOK || fields["status"] != "starting" {
				t.Fatalf("/healthz before the start = %d %v, want main's 200 starting", status, fields)
			}

			run.begin(config.Service{MachineID: "start-credential-wait", NATSURLs: []string{uri}, NATSReplicas: 1}, nil, start, clock)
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
			if err := server.Reload(t, row.admitting(public, fallback)); err != nil {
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
			if status, fields := probe(t, base, "/healthz"); status != http.StatusOK || fields["status"] != "starting" {
				t.Fatalf("/healthz after the start = %d %v, want main's 200 starting", status, fields)
			}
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

func startEdgeStartServer(t *testing.T, authorization func(public, fallback string) string) edgeStartServer {
	t.Helper()
	var rig edgeStartServer
	rig.seed, rig.public = testnats.User(t)
	_, rig.fallback = testnats.User(t)
	rig.server, rig.uri = testnats.StartConfig(t, authorization(rig.public, rig.fallback), []string{"-js"}, true)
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
	rig.server, rig.uri = testnats.StartConfig(t, nkeyAuthorization(rig.fallback, nkeyUser(rig.public)), nil, true)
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

// TestAnEdgeListenerStartWaitsOutACredentialRefusal: an edge listener (ENVOY_EDGE_PROJECTS) is
// cmd/listener too, so its start waits out a refusal of its nkey as every listener's does
// (connectListenerBus). While the server refuses the nkey, /healthz answers 503 naming the refusal
// and /livez 204, and the start waits 1, 2, 4 and 8 s between its first five tries, and the 10 s
// cap after them, the server recording one try, closed, before each wait. The server reloads an
// authorization that admits the nkey 20 s after the first try on the start's clock (heldStart); the
// start then connects and finds the stream (streamReader.present), and /healthz answers as on main.
// Without the wait the start ends with the refusal after the ten tries, a second apart, that a
// start without the wait makes on the wall clock, before it asks the start's clock for any wait,
// and /healthz answers 200 "starting" throughout.
func TestAnEdgeListenerStartWaitsOutACredentialRefusal(t *testing.T) {
	t.Parallel()
	const (
		reloadAt = 20 * time.Second
		watchdog = 60 * time.Second
	)
	wantWaits := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 10 * time.Second}
	run := newListenerStartRun(t)
	rig := startEdgeStartServer(t, func(_, fallback string) string { return nkeyAuthorization(fallback) })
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
	if err := rig.server.Reload(t, nkeyAuthorization(rig.fallback, nkeyUser(rig.public))); err != nil {
		t.Fatalf("reload the server with an authorization that admits the edge listener: %v", err)
	}
	held.end()

	got, after := run.finish(t, clock, watchdog)
	if got.err != nil {
		t.Fatalf("the edge listener's start returned %v %s after its first try on its clock, want it to connect once the server admits it", got.err, got.took)
	}
	if status, fields := probe(t, base, "/healthz"); status != http.StatusOK || fields["status"] != "starting" {
		t.Fatalf("/healthz after the edge listener's start = %d %v, want main's 200 starting", status, fields)
	}
	t.Logf("the start waited %v up to the reload and %v after it, and connected %s after its first try on its clock; the server recorded %d tries", waits, after, got.took, len(listenerTries(t, rig.server)))
	if !slices.Equal(waits, wantWaits) {
		t.Fatalf("the edge listener's start waited %v between its tries up to the reload at %s, want %v", waits, reloadAt, wantWaits)
	}
}

// TestAnEdgeListenerStartWaitsOutARefusedReadOfTheStream: an edge listener's start reads the stream
// (streamReader.present) inside its credential wait (bus.WithStartCheck), so a grant that refuses the
// read, as a server that has yet to reload the edge's grant refuses it, is waited out under the same
// bound as a refusal of the connect. The server admits the edge's nkey throughout and refuses its
// publish to the stream's info request until it reloads a grant that holds it. The first case
// reloads that grant 20 s after the start's first try, on the start's clock (heldStart): meanwhile
// /healthz answers 503 naming the read's refusal, and then the start completes. The second, its
// control, never grants the read: main's step (openListenerBus), on a held start whose credential
// wait is shortCredentialWait, waits 1, 2 and 2 s between its tries, the last cut to end at the
// bound, ends the start there, and calls its exit once, with 1, its one line naming the nkey's public
// key and the read's refusal, every try closed on the server. Without the wait over the read, the
// start ends at the first refusal, before any wait. The third case holds the wait to refusals: a
// stream the server does not hold ends the start at its first try, before any wait. The fourth
// drives the read's own deadline (streamRead), which the start arms on its clock: a read the
// server never answers ends there, 10 s after the first try on the start's clock and not before,
// and the start ends at once on that read's error, which is no refusal, as main's start ends on
// it: main's step exits 1 at a line naming the read and no credential.
// TestAnEdgeListenerStartWaitsOutAnAuthorizationRefusalItsReadMeetsAsTheConnectionsLastError has
// the refusal reach the read as the connection's last error, and waits it out too.
func TestAnEdgeListenerStartWaitsOutARefusedReadOfTheStream(t *testing.T) {
	t.Parallel()
	const watchdog = 60 * time.Second
	readRefusal := `Permissions Violation for Publish to "` + streamInfoSubject + `"`
	refusingRead := func(public, fallback string) string {
		return nkeyAuthorization(fallback, nkeyUserDenied(public, streamInfoSubject))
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
		if err := rig.server.Reload(t, nkeyAuthorization(rig.fallback, nkeyUser(rig.public))); err != nil {
			t.Fatalf("reload the server with a grant that holds the edge listener's read: %v", err)
		}
		held.end()

		got, after := run.finish(t, clock, watchdog)
		if got.err != nil {
			t.Fatalf("the edge listener's start returned %v %s after its first try on its clock, want it to complete once the grant holds its read", got.err, got.took)
		}
		if status, fields := probe(t, base, "/healthz"); status != http.StatusOK || fields["status"] != "starting" {
			t.Fatalf("/healthz after the edge listener's start = %d %v, want main's 200 starting", status, fields)
		}
		t.Logf("the start waited %v up to the reload and %v after it, and completed %s after its first try on its clock, having tried %d times", waits, after, got.took, len(listenerTries(t, rig.server)))
	})

	t.Run("control: a read the grant refuses for good ends the listener at the bound", func(t *testing.T) {
		t.Parallel()
		run := newListenerStartRun(t)
		rig := startEdgeStartServer(t, refusingRead)
		cfg, edge := edgeStartRun(t, rig.uri)
		start, clock := heldStartWaiting(t, rig.seed, shortCredentialWait)
		run.beginStep(cfg, edge, start, clock, testnats.SeedOnly(rig.seed))
		got, waits := run.finish(t, clock, shortCredentialWait)
		if got.err == nil {
			t.Fatalf("the edge listener's start completed %s after its first try on its clock, though the grant refuses its read for good", got.took)
		}
		if want := []time.Duration{time.Second, 2 * time.Second, 2 * time.Second}; !slices.Equal(waits, want) || got.took != shortCredentialWait {
			t.Fatalf("the edge listener's start waited %v between its tries and ended %s after its first try on its clock, want waits %v and an end at its bound, %s: error %v", waits, got.took, want, shortCredentialWait, got.err)
		}
		requireStepExited(t, got, rig.server, 4, rig.public, readRefusal)
	})

	t.Run("a stream the server does not hold ends the start at once", func(t *testing.T) {
		t.Parallel()
		run := newListenerStartRun(t)
		seed, public := testnats.User(t)
		_, fallback := testnats.User(t)
		_, uri := testnats.StartConfig(t, nkeyAuthorization(fallback, nkeyUser(public)), []string{"-js"}, true)
		cfg, edge := edgeStartRun(t, uri)
		start, clock := heldStart(t, seed)
		run.begin(cfg, edge, start, clock)
		w, got := run.next(t, clock)
		if w != nil {
			t.Fatalf("the edge listener's start on a server with no stream asked for a wait of %s at %s on its clock, want it to end at its first try", w.wait, w.at)
		}
		const want = "the server holds no " + bus.Stream + " stream"
		if got.err == nil || !strings.Contains(got.err.Error(), want) {
			t.Fatalf("the edge listener's start on a server with no stream returned %v %s after its first try on its clock, want an error naming %q", got.err, got.took, want)
		}
	})

	t.Run("a read the server never answers ends the start at its deadline", func(t *testing.T) {
		t.Parallel()
		run := newListenerStartRun(t)
		rig, responder := startResponderEdgeServer(t)
		cfg, edge := edgeStartRun(t, rig.uri)
		start, clock := heldStart(t, rig.seed)
		run.beginStep(cfg, edge, start, clock, testnats.SeedOnly(rig.seed))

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
		line := requireStepExited(t, got, rig.server, 1, "connect to NATS and reconcile the "+bus.Stream+" stream: "+readFailed)
		if strings.Contains(line, rig.public) || strings.Contains(line, "credential") {
			t.Fatalf("the line main's step ends the process with, %q, names the credential, though nothing refused it", line)
		}
	})
}

// TestAnEdgeListenerStartWaitsOutAnAuthorizationRefusalItsReadMeetsAsTheConnectionsLastError: a
// refusal can reach an edge listener's read of the stream (streamReader.present) as the connection's
// last error rather than as the read's own: the server takes the edge's user away while the read
// waits for an answer it will never get, so the read ends on a connection the server refused, whose
// last error is the authorization violation. streamReader.present wraps that error, so the start waits
// it out as it waits out a refusal of the connect: it logs the refusal at WARN and asks its clock
// for a wait (heldStart), and /healthz names that error meanwhile. It completes once the server
// admits the user again. With the last error formatted rather than wrapped, the start ended at that
// read.
//
// The silence is the test's: the server runs no JetStream, and the test's responder
// (startResponderEdgeServer) answers the stream's info requests in its place, the connect's read of
// the deployed subjects at once, and holds back the first try's read of the stream. So the read
// waits on the responder's silence, its deadline armed on the start's clock and not reached, the
// server takes the user away, the refusal reaches streamReader.present as the connection's last
// error, and the start waits it out. The start's connects log through the logger the test hands
// them (bus.WithLogger), so the row reads their WARN without swapping the process's default
// logger, and redial at once (bus.WithPromptReconnect), so the second refusal, which closes the
// connection and so ends the read, comes without nats.go's second of waiting before its redial.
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
	run.nextRead(t, clock)
	responder.awaitHeldBack(t, 1)
	if err := rig.server.Reload(t, nkeyAuthorization(rig.fallback)); err != nil {
		t.Fatalf("reload the server without the edge listener's user: %v", err)
	}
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
	if err := rig.server.Reload(t, nkeyAuthorization(rig.fallback, nkeyUser(rig.public))); err != nil {
		t.Fatalf("reload the server with the edge listener's user: %v", err)
	}
	w.end()

	outcome, _ := run.finish(t, clock, watchdog)
	if outcome.err != nil {
		t.Fatalf("the edge listener's start returned %v %s after its first try on its clock, want it to complete once the server admits it again", outcome.err, outcome.took)
	}
	if status, fields := probe(t, base, "/healthz"); status != http.StatusOK || fields["status"] != "starting" {
		t.Fatalf("/healthz after the edge listener's start = %d %v, want main's 200 starting", status, fields)
	}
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

// TestTheListenerStartConnectsOnceTheServersHaveReloaded (c-start-cluster): three servers in a
// cluster that advertises no client address (no_advertise), as the hub runs, all refuse the
// listener's nkey, and the listener reaches them through one address that hands each new connection
// to the next of them, as the hub's Service does. The start connects through a server once that
// server has reloaded an authorization that admits the nkey, however many of the others still
// refuse it: with only the third (nats-2, as on 2026-11-22) reloading, through it, within three
// rotations of the forwarder after its reload. Without the wait the start ends after main's ten
// tries, before any server reloads. The start runs on a held clock (heldStart), and each server
// reloads while the start waits across that server's offset on it.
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
			cluster := testnats.StartClusterConfig(t, 3, nkeyAuthorization(fallback))
			forwarder := startRotatingForwarder(t, cluster.URLs())
			start, clock := heldStart(t, seed)
			reload := func(reload memberReload) {
				if err := cluster.ReloadMember(t, reload.member, nkeyAuthorization(fallback, nkeyUser(public))); err != nil {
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

// TestTheListenerStartEndsAtTheCredentialBound (c-start-never): the start's wait has a bound. A
// start whose credential the server never admits ends once the bound has passed, and main's step
// (openListenerBus) then ends the process 1 at its last line, which names the credential's public
// key and the last refusal; and a start whose server is not there at all ends after main's ten
// tries, not at the bound. Both rows run on a held clock (heldStart), each wait the one the start
// asked for. TestTheProductionStartWaitsTheBoundAndNoOtherCallerWaits holds the production bound.
func TestTheListenerStartEndsAtTheCredentialBound(t *testing.T) {
	t.Parallel()

	t.Run("a credential the server never admits ends the listener at the bound", func(t *testing.T) {
		t.Parallel()
		run := newListenerStartRun(t)
		seed, public := testnats.User(t)
		_, fallback := testnats.User(t)
		server, uri := testnats.StartConfig(t, nkeyAuthorization(fallback), []string{"-js"}, true)
		start, clock := heldStartWaiting(t, seed, shortCredentialWait)
		run.beginStep(config.Service{MachineID: "start-bound", NATSURLs: []string{uri}, NATSReplicas: 1}, nil, start, clock, testnats.SeedOnly(seed))
		got, waits := run.finish(t, clock, shortCredentialWait)
		if got.err == nil {
			t.Fatalf("the listener's start connected %s after its first try on its clock, though the server never admits its credential", got.took)
		}
		if want := []time.Duration{time.Second, 2 * time.Second, 2 * time.Second}; !slices.Equal(waits, want) || got.took != shortCredentialWait {
			t.Fatalf("the listener's start waited %v between its tries and ended %s after its first try on its clock, want waits %v and an end at its bound, %s: error %v", waits, got.took, want, shortCredentialWait, got.err)
		}
		requireStepExited(t, got, server, 4, public, authorizationViolation)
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

// TestTheProductionStartWaitsTheBoundAndNoOtherCallerWaits (c-start-never): the production start's
// bound is 180 s, which main passes to the start (newNATSStart), whose options connectListenerBus
// hands to the owning connect and, on an edge listener, to bus.Connect, and startRoleLane and
// startSessionDelivery hand to the role lane's and the session consumers' connects:
// bus.WithCredentialWait has one call outside tests, natsStart.options in cmd/listener, and
// bus.WithStartClock none, so every start outside a test waits on the process's clock. main hands
// its step the log package's logger and os.Exit, so the line the first row of
// TestTheListenerStartEndsAtTheCredentialBound reads where its own exit is called is the process's
// last, and the process exits 1 at it. It walks every Go file of packages/envoy, so it runs in a
// target of its own (listener_walk_test), the one that holds them.
func TestTheProductionStartWaitsTheBoundAndNoOtherCallerWaits(t *testing.T) {
	t.Parallel()
	if listenerCredentialWait != 180*time.Second {
		t.Fatalf("listenerCredentialWait is %s, want 180s", listenerCredentialWait)
	}
	sources := listenerSources(t)
	starts := callsTo(sources, "newNATSStart")
	if len(starts) != 1 || starts[0].in.Name.Name != "main" || !identArgument(starts[0].call, 0, "listenerCredentialWait") {
		t.Fatalf("calls of newNATSStart outside tests: %s; want main's one, passing listenerCredentialWait", describeCalls(starts))
	}
	steps := callsTo(sources, "openListenerBus")
	if len(steps) != 1 || steps[0].in.Name.Name != "main" || !packageCallArgument(steps[0].call, 4, "log", "Default") || !packageArgument(steps[0].call, 6, "os", "Exit") {
		t.Fatalf("calls of openListenerBus outside tests: %s; want main's one, passing log.Default() and os.Exit", describeCalls(steps))
	}
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	here := filepath.Join(root, "cmd", "listener")
	busDir := filepath.Join(root, "internal", "bus")
	calls, declared := optionCalls(t, root, "WithCredentialWait")
	if len(declared) != 1 || filepath.Dir(declared[0]) != busDir {
		t.Fatalf("the walk of %s found bus.WithCredentialWait declared in %q, want once, in %s", root, declared, busDir)
	}
	if len(calls) != 1 || filepath.Dir(calls[0]) != here {
		t.Fatalf("calls of bus.WithCredentialWait outside tests: %q; want one, in %s", calls, here)
	}
	calls, declared = optionCalls(t, root, "WithStartClock")
	if len(declared) != 1 || filepath.Dir(declared[0]) != busDir {
		t.Fatalf("the walk of %s found bus.WithStartClock declared in %q, want once, in %s", root, declared, busDir)
	}
	if len(calls) != 0 {
		t.Fatalf("calls of bus.WithStartClock outside tests: %q; want none", calls)
	}
}

type sourceCall struct {
	file string
	in   *ast.FuncDecl
	call *ast.CallExpr
}

func listenerSources(t *testing.T) map[string]*ast.File {
	t.Helper()
	names, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	sources := map[string]*ast.File{}
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		sources[name] = file
	}
	return sources
}

func callsTo(sources map[string]*ast.File, name string) []sourceCall {
	var calls []sourceCall
	for file, source := range sources {
		for _, decl := range source.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				if call, ok := node.(*ast.CallExpr); ok {
					if ident, ok := call.Fun.(*ast.Ident); ok && ident.Name == name {
						calls = append(calls, sourceCall{file: file, in: fn, call: call})
					}
				}
				return true
			})
		}
	}
	return calls
}

func identArgument(call *ast.CallExpr, i int, name string) bool {
	if len(call.Args) <= i {
		return false
	}
	ident, ok := call.Args[i].(*ast.Ident)
	return ok && ident.Name == name
}

func packageArgument(call *ast.CallExpr, i int, pkg, name string) bool {
	return len(call.Args) > i && packageSelector(call.Args[i], pkg, name)
}

func packageCallArgument(call *ast.CallExpr, i int, pkg, name string) bool {
	if len(call.Args) <= i {
		return false
	}
	inner, ok := call.Args[i].(*ast.CallExpr)
	return ok && len(inner.Args) == 0 && packageSelector(inner.Fun, pkg, name)
}

func packageSelector(expr ast.Expr, pkg, name string) bool {
	selector, ok := expr.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	ident, ok := selector.X.(*ast.Ident)
	return ok && ident.Name == pkg && selector.Sel.Name == name
}

func describeCalls(calls []sourceCall) string {
	described := make([]string, 0, len(calls))
	for _, call := range calls {
		described = append(described, fmt.Sprintf("%s in %s", call.file, call.in.Name.Name))
	}
	return "[" + strings.Join(described, ", ") + "]"
}

func optionCalls(t *testing.T, root, name string) (calls, declared []string) {
	t.Helper()
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if name := entry.Name(); path != root && (strings.HasPrefix(name, ".") || name == "testdata" || name == "node_modules" || name == "vendor") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		source, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if !bytes.Contains(source, []byte(name)) {
			return nil
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, source, 0)
		if err != nil {
			return fmt.Errorf("parse %s: %w", path, err)
		}
		ast.Inspect(file, func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.FuncDecl:
				if node.Recv == nil && node.Name.Name == name {
					declared = append(declared, path)
				}
			case *ast.CallExpr:
				switch fun := node.Fun.(type) {
				case *ast.SelectorExpr:
					if fun.Sel.Name == name {
						calls = append(calls, path)
					}
				case *ast.Ident:
					if fun.Name == name {
						calls = append(calls, path)
					}
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	return calls, declared
}
