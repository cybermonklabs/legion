package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/listener/parttest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

var heldOrigin = time.Date(2026, 11, 27, 0, 0, 0, 0, time.UTC)

const listenerTryName = "envoy-listener start-try"

type heldWaits struct {
	fake    *clocktest.Fake
	running sync.WaitGroup
}

func (h *heldWaits) armed() *heldWait {
	now, armed := h.fake.Now(), h.fake.Armed()
	if len(armed) == 0 {
		return nil
	}
	return &heldWait{at: now.Sub(heldOrigin), wait: armed[0].Sub(now), fake: h.fake, deadline: armed[0]}
}

func (h *heldWaits) reading() string {
	armed := h.fake.Armed()
	due := make([]time.Duration, 0, len(armed))
	for _, deadline := range armed {
		due = append(due, deadline.Sub(heldOrigin))
	}
	return fmt.Sprintf("the start's clock at %s, waits between tries due at %v", h.since(), due)
}

func (h *heldWaits) since() time.Duration { return h.fake.Now().Sub(heldOrigin) }

func (h *heldWaits) goStart(f func()) {
	h.running.Add(1)
	go func() {
		defer h.running.Done()
		f()
	}()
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

func heldStart(t *testing.T, seed string) (*natsStart, *heldWaits) {
	t.Helper()
	return heldStartWaiting(t, seed, listenerCredentialWait)
}

const authorizationViolation = "Authorization Violation"

const streamInfoSubject = "$JS.API.STREAM.INFO." + bus.Stream

const credentialWaitTolerance = 500 * time.Millisecond

const shortCredentialWait = 5 * time.Second

const mainsTenTries = 10 * time.Second

func nkeyAuthorization(t testing.TB, fallback string, users ...string) string {
	entries := append([]string{nkeyUser(fallback)}, users...)
	return fmt.Sprintf("authorization {\n  timeout: %q\n  users = [ %s ]\n}\nno_auth_user: %q\n", parttest.UntilGiveUp(t), strings.Join(entries, ", "), fallback)
}

func nkeyUser(public string) string { return fmt.Sprintf("{nkey: %q}", public) }

func nkeyUserDenied(public, subject string) string {
	return fmt.Sprintf("{nkey: %q, permissions: {publish: {allow: [\">\"], deny: [%q]}}}", public, subject)
}

func serveStartRoutes(t *testing.T, start *natsStart) string {
	t.Helper()
	var deps atomic.Pointer[listenerDeps]
	mux := http.NewServeMux()
	registerProbeRoutes(mux, &deps, nil, start, nil)
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen for the probe routes: %v", err)
	}
	server := &http.Server{Handler: mux, ReadHeaderTimeout: parttest.UntilGiveUp(t)}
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

func requireStarting(t *testing.T, base, what string) {
	t.Helper()
	if status, fields := probe(t, base, "/healthz"); status != http.StatusServiceUnavailable || fields["status"] != "starting" {
		t.Fatalf("/healthz %s = %d %v, want 503 starting", what, status, fields)
	}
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
				run.beginStartRule(cfg, start, logging.NewWithWriter("test", &logs))
				refusals := testwait.Until(t, fmt.Sprintf("the start to name the grant's refusal at ERROR at its first %d tries", len(grantWaits)), func() ([]map[string]any, bool) {
					if w := clock.armed(); w != nil {
						t.Fatalf("the listener's start asked for a wait of %s at %s on its clock while the grant refused the stream's reconcile, want each try to get in and the start rule to wait", w.wait, w.at)
					}
					refusals := parttest.Lines(logs.String(), streamRefusedLine, map[string]any{"level": "ERROR", "stream": bus.Stream})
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
				tries := listenerTries(t, server)
				waits := triesWaits(t, tries, len(grantWaits)+1)
				t.Logf("the start connected %s after its first try; the server recorded %d tries, waits between the first five: %v", time.Since(began), len(tries), waits)
				for i, want := range grantWaits {
					if waits[i] < want-credentialWaitTolerance {
						t.Fatalf("the server recorded waits %v between the start's first five tries, want each at least as long as in %v, less %s", waits, grantWaits, credentialWaitTolerance)
					}
				}
				return
			}
			run.begin(cfg, start, clock)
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

type rotatingForwarder struct {
	listener net.Listener
	members  []string
	dialing  context.Context

	mu     sync.Mutex
	next   int
	conns  map[net.Conn]struct{}
	closed bool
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

			run.begin(config.Service{MachineID: "start-cluster-reload", NATSURLs: []string{forwarder.url()}, NATSReplicas: 1}, start, clock)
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
		run.begin(config.Service{MachineID: "start-bound", NATSURLs: []string{uri}, NATSReplicas: 1}, start, clock)
		got, waits := run.finish(t, clock, shortCredentialWait)
		if got.err == nil {
			t.Fatalf("the listener's start connected %s after its first try on its clock, though the server never admits its credential", got.took)
		}
		if want := []time.Duration{time.Second, 2 * time.Second, 2 * time.Second}; !slices.Equal(waits, want) || got.took != shortCredentialWait {
			t.Fatalf("the listener's start waited %v between its tries and ended %s after its first try on its clock, want waits %v and an end at its bound, %s: error %v", waits, got.took, want, shortCredentialWait, got.err)
		}
		if !bus.FinalTryRefused(got.err) {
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

	t.Run("a port where nothing listens ends the start after ten tries", func(t *testing.T) {
		t.Parallel()
		run := newListenerStartRun(t)
		seed, _ := testnats.User(t)
		start, clock := heldStart(t, seed)
		cfg := config.Service{MachineID: "start-refused-port", NATSURLs: []string{"nats://" + testport.Refused(t)}, NATSReplicas: 1}
		run.begin(cfg, start, clock)
		got, waits := run.finish(t, clock, mainsTenTries)
		if got.err == nil {
			t.Fatalf("the listener's start connected to a port where nothing listens, %s after its first try on its clock", got.took)
		}
		if want := slices.Repeat([]time.Duration{time.Second}, 10); !slices.Equal(waits, want) || got.took != mainsTenTries {
			t.Fatalf("the listener's start waited %v and ended %s after its first try on its clock, want ten waits %v, ending at %s: error %v", waits, got.took, want, mainsTenTries, got.err)
		}
		if refusal := start.refusal.Load(); refusal != nil {
			t.Fatalf("the start reported a refused dial as a refusal of its credential: %s", *refusal)
		}
	})
}

func TestTheStartsLastLineNamesTheCredentialOnlyAfterARefusal(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	environment := testnats.SeedOnly(seed)
	start := newNATSStart(listenerCredentialWait)
	failed := errors.New("ensure stream ENVOY_NOTIFICATIONS: ENVOY_NATS_REPLICAS=3: replicas > 1 not supported in non-clustered mode")
	line := startFailureLine(failed, start, environment)
	if want := "connect to NATS and reconcile the " + bus.Stream + " stream: " + failed.Error(); !strings.HasPrefix(line, want) {
		t.Fatalf("the start's last line is %q, want it to begin %q", line, want)
	}
	if strings.Contains(line, public) || strings.Contains(line, "credential") {
		t.Fatalf("the start's last line %q names the credential, though nothing refused it", line)
	}

	start.refused(errors.New("nats: Authorization Violation"))
	line = startFailureLine(errors.New("bus: the NATS server still refused the credential when the start's 3m0s wait ran out: nats: Authorization Violation"), start, environment)
	if !strings.Contains(line, "the NATS credential: nkey user "+public) {
		t.Fatalf("the start's last line %q does not name the credential the server refused, nkey user %s", line, public)
	}
}

func heldStartWaiting(t *testing.T, seed string, wait time.Duration) (*natsStart, *heldWaits) {
	t.Helper()
	clock := &heldWaits{fake: clocktest.New(heldOrigin)}
	t.Cleanup(func() { clock.release(t) })
	start := newNATSStart(wait)
	start.clock = clock.fake
	start.extra = append(listenerConnectOptions(config.Service{NATSReplicas: 1}, "start-try"), bus.WithEnvironment(testnats.SeedOnly(seed)), bus.WithStartClock(clock.fake))
	return start, clock
}

func (r *listenerStartRun) begin(cfg config.Service, start *natsStart, held *heldWaits) {
	r.begun = true
	held.goStart(func() {
		client, err := bus.ConnectOwningStream(cfg.NATSURLs, start.options()...)
		r.outcome <- startOutcome{client: client, err: err, took: start.clock.Now().Sub(start.began)}
	})
}

func (r *listenerStartRun) beginStartRule(cfg config.Service, start *natsStart, logger *logging.Logger) {
	r.begun = true
	go func() {
		client := connectListener(cfg, logger, start)
		r.outcome <- startOutcome{client: client, took: start.clock.Now().Sub(start.began)}
	}()
}

func TestAConnectBegunNearTheCredentialBoundKeepsMainsTenTries(t *testing.T) {
	t.Parallel()
	run := newListenerStartRun(t)
	seed, _ := testnats.User(t)
	start, clock := heldStart(t, seed)
	start.once.Do(func() { start.began = clock.fake.Now().Add(-listenerCredentialWait + 500*time.Millisecond) })
	run.begin(config.Service{NATSURLs: []string{"nats://" + testport.Refused(t)}}, start, clock)
	got, waits := heldFinish(t, clock, run.outcome, "the listener's connect", mainsTenTries)
	run.settle(t, got)
	if got.err == nil {
		t.Fatalf("the listener connected to a port where nothing listens, %s after it began on the start's clock", clock.since())
	}
	if want := slices.Repeat([]time.Duration{time.Second}, 10); !slices.Equal(waits, want) || clock.since() != mainsTenTries {
		t.Fatalf("the connect, begun with half a second of the start's bound left, waited %v and ended %s after it began on the start's clock, want ten waits %v, ending at %s: error %v", waits, clock.since(), want, mainsTenTries, got.err)
	}
	if refusal := start.refusal.Load(); refusal != nil {
		t.Fatalf("the start reported a refused dial as a refusal of its credential: %s", *refusal)
	}
}
