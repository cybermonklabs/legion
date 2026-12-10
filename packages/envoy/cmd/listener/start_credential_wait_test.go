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
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testcheckout"
)

// The listener's start on NATS (Phase 5: connectListenerBus, which dials and reconciles the stream)
// waits out a refusal of its credential for up to listenerCredentialWait, so a pod that starts
// before the hub's servers have reloaded its new nkey connects once they have, rather than exiting
// and being restarted.

// listenerTryInstance is the instance the listener's start these tests run names its main client
// after (connectListenerBus), and listenerTryName the name that client gives each connection it
// dials, `envoy-listener <instance>`. A server's connection listing (/connz) tells the start's
// tries apart from the test's own connections by it.
const (
	listenerTryInstance = "start-try"
	listenerTryName     = "envoy-listener " + listenerTryInstance
)

// streamInfoSubject is the request the stream's reconcile sends first, which a grant without it
// refuses.
const streamInfoSubject = "$JS.API.STREAM.INFO." + bus.Stream

// authorizationViolation is the server's refusal of a credential it does not know, as nats-server's
// -ERR words it and as the error nats.go returns for it keeps it ("nats: Authorization Violation",
// which errors.Is matches to nats.ErrAuthorization, itself spelled in lower case).
const authorizationViolation = "Authorization Violation"

// credentialWaitTolerance is how far each of the start rule's own waits between its tries, which
// sleep on the wall clock whatever clock the start counts its bound by (connectListener), may
// stand from the wait the rule is due to make, as the server records it. A credential wait this
// process runs on a held clock (heldStart) is held to the waits it asked for, exactly.
const credentialWaitTolerance = 500 * time.Millisecond

// shortCredentialWait is the credential wait of the rows that run a start to its bound
// (heldStartWaiting) and read each of its waits there: 1 s and 2 s after its first two tries, then
// the 4 s due after its third, cut to 2 s to end at the bound, where its fourth and last try comes.
// Main's start of 180 s makes the same waits up to 3 s, and the same cut at its own bound (the 10 s
// due after 175 s cut to 5 s), in twenty-two tries rather than four.
const shortCredentialWait = 5 * time.Second

// nkeyAuthorization is a server's authorization that admits fallback, as its no_auth_user, and each
// user entry of users, and refuses every other nkey. The server holds an nkey user, so it sends a
// nonce, and a client presenting any other nkey is refused with the server's authorization
// violation rather than with nats.go's "nkeys not supported by the server".
func nkeyAuthorization(fallback string, users ...string) string {
	entries := append([]string{nkeyUser(fallback)}, users...)
	return fmt.Sprintf("authorization {\n  users = [ %s ]\n}\nno_auth_user: %q\n", strings.Join(entries, ", "), fallback)
}

// nkeyUser is the user entry of the nkey user whose public key is public, which may do anything.
func nkeyUser(public string) string { return fmt.Sprintf("{nkey: %q}", public) }

// nkeyUserDenied is the user entry of the nkey user whose public key is public, which may publish
// to anything but subject: a publish to it is the server's permissions violation, as a per-client
// grant that lacks it makes it.
func nkeyUserDenied(public, subject string) string {
	return fmt.Sprintf("{nkey: %q, permissions: {publish: {allow: [\">\"], deny: [%q]}}}", public, subject)
}

// serveStartRoutes serves the listener's probe routes over start (registerProbeRoutes), as main
// serves them from Phase 4 on, with no dependencies set yet, which is the state they are in while
// the start runs. It returns their base URL.
func serveStartRoutes(t *testing.T, start *natsStart) string {
	t.Helper()
	var deps atomic.Pointer[listenerDeps]
	mux := http.NewServeMux()
	registerProbeRoutes(mux, &deps, nil, start, nil)
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen for the probe routes: %v", err)
	}
	server := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	return "http://" + listener.Addr().String()
}

// probe answers GET path at base: its status, and its body's fields (nil for a body that is no JSON
// object, as /livez's empty one is not), on a context of the call's own (callContext).
func probe(t *testing.T, base, path string) (int, map[string]any) {
	t.Helper()
	ctx, cancel := callContext(t)
	defer cancel()
	status, body := do(t, mustRequest(t, http.MethodGet, base+path).WithContext(ctx))
	var fields map[string]any
	_ = json.Unmarshal([]byte(body), &fields)
	return status, fields
}

// startOutcome is what one run of the listener's start returned, and when: took, on the start's
// own clock (natsStart.clock), counted from its first try.
type startOutcome struct {
	client *bus.Client
	err    error
	took   time.Duration
}

// listenerStartRun is a run of the listener's start, so the test drives the servers and reads the
// probe routes meanwhile: connectListenerBus as each try of main's Phase 5 calls it (begin), on a
// goroutine of its held clock's (heldWaits.goStart), or the whole of Phase 5's start rule,
// connectListener (beginStartRule), on a goroutine of its own.
type listenerStartRun struct {
	begun   bool
	outcome chan startOutcome
	settled bool
}

// newListenerStartRun makes a run of t's. It registers its cleanup first, before the test starts a
// server and holds the start's clock (heldStart), so that cleanup runs once the clock's release has
// let every connect of the start return and every server has stopped: it takes the outcome of a run
// the test stopped waiting for, as a test that failed mid-run does, and closes the client that run
// made, if it made one.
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

// begin starts the run: one try of the listener's start over cfg (connectListenerBus), as an edge
// listener of edge's grant when edge is not nil, reporting to start, on a goroutine of held's
// (goStart), the start's held clock (heldStart).
func (r *listenerStartRun) begin(cfg config.Service, edge *edgeGrant, start *natsStart, held *heldWaits) {
	r.begun = true
	held.goStart(func() {
		client, err := connectListenerBus(cfg, edge, listenerTryInstance, start)
		r.outcome <- startOutcome{client: client, err: err, took: start.clock.Now().Sub(start.began)}
	})
}

// beginStartRule starts the run as main's Phase 5 makes it: the start rule's tries of the
// listener's start over cfg (connectListener), as an edge listener of edge's grant when edge is
// not nil, which log on logger and return only once a try connects. A try that ends the start ends
// the test binary, as it ends main's process. The start rule sleeps between its tries on the wall
// clock, whatever clock start counts its bound by, so a held clock (heldStart) holds none of those
// waits, only those of a try's own credential wait.
func (r *listenerStartRun) beginStartRule(cfg config.Service, edge *edgeGrant, start *natsStart, logger *logging.Logger) {
	r.begun = true
	go func() {
		client := connectListener(cfg, edge, listenerTryInstance, logger, start)
		r.outcome <- startOutcome{client: client, took: start.clock.Now().Sub(start.began)}
	}()
}

// settle takes got as the run's outcome. The client it made is closed when the test ends, before
// the test's servers stop, since this cleanup is registered after theirs.
func (r *listenerStartRun) settle(t *testing.T, got startOutcome) {
	t.Helper()
	r.settled = true
	if got.client != nil {
		t.Cleanup(got.client.Close)
	}
}

// next answers the next wait the start asks clock for between its tries, its start's held clock,
// or, when the start returns first, its outcome (heldNext).
func (r *listenerStartRun) next(t *testing.T, clock *heldWaits) (*heldWait, *startOutcome) {
	t.Helper()
	w, got, returned := heldNext(t, clock, r.outcome, "the listener's start")
	if !returned {
		return w, nil
	}
	r.settle(t, got)
	return nil, &got
}

// nextRead answers the deadline of the edge listener's read of the stream once the start has armed
// it on clock (heldWaits.read), through the shared wait (testwait), failing the test when the start
// asks for a wait between its tries or returns first.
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

// waitsUntil lets each wait the start asks clock for end, one at a time, until it asks for one
// that would end past mark on the clock, and answers that wait, still held, and every wait the
// start asked for, that one last. Before it lets a wait end, and before it answers the one it
// holds, it calls each with the wait's place among them, when each is not nil. It fails the test
// when the start returns first: every case holds the start's credential refused until mark.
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

// finish lets each further wait the start asks clock for end at once until the start returns, and
// answers its outcome and those waits. It fails the test when the start's clock would read past by,
// counted from its first try, before the start has returned: a wait that would end past it, or a
// return past it, as a wait the test let end before it called finish can carry the start.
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

// requireStarting fails the test unless /healthz at base answers the listener's 503 "starting",
// which it answers until the pod can serve, naming no refusal (cmd/listener/README.md,
// "Readiness"), so a listener that answers 200 "starting" there fails it.
func requireStarting(t *testing.T, base, what string) {
	t.Helper()
	if status, fields := probe(t, base, "/healthz"); status != http.StatusServiceUnavailable || fields["status"] != "starting" {
		t.Fatalf("/healthz %s = %d %v, want 503 starting", what, status, fields)
	}
}

// heldOrigin is where the clock of every held start begins (heldStart), the reading of the
// start's first try, from which a held test counts each reading.
var heldOrigin = time.Date(2026, 11, 27, 0, 0, 0, 0, time.UTC)

// heldWaits is a held start's clock and the goroutines a test runs the start's connects on. The
// clock is a clocktest.Fake that only the test moves, so a try takes no time on it, and each wait
// the start asks for between its tries is a timer the fake reports armed (Armed), on which the
// start waits until the test moves the fake to its deadline (heldWait.end). An edge listener's
// read of the stream arms its deadline on the same fake, through reads (heldReads), which records
// it while it is armed, so the test tells that deadline from a wait between tries (armed, read),
// though both can be 10 s. A test so reads the exact wait the production schedule asks for, and
// does what one of its offsets calls for, a reload of the server, while the start waits across that
// offset on its clock, with no wait on the wall clock. The goroutines are counted (goStart), and
// once the test has ended its release moves the fake past each deadline they arm until every one
// has returned: a start the test stopped following, as a test that failed mid-run does, runs to its
// end and leaves no goroutine waiting on the clock.
type heldWaits struct {
	fake    *clocktest.Fake
	reads   *heldReads
	running sync.WaitGroup
}

// since is the clock's reading, counted from heldOrigin.
func (h *heldWaits) since() time.Duration { return h.fake.Now().Sub(heldOrigin) }

// goStart runs f, a connect of the held start, on a goroutine of its own, which the release waits
// for once the test has ended.
func (h *heldWaits) goStart(f func()) {
	h.running.Add(1)
	go func() {
		defer h.running.Done()
		f()
	}()
}

// pending is one reading of the clock, made under the hold heldReads arms and cancels the read's
// deadline under: the clock's moment, the waits between tries the start has asked for and the test
// has not ended, and the deadlines of the reads of the stream in flight, each earliest first.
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

// armed is the wait between tries the start has asked for and the test has not ended, the earliest
// when it asked for more than one, or nil when it waits on none: a read's deadline is no such wait.
func (h *heldWaits) armed() *heldWait {
	now, waits, _ := h.pending()
	if len(waits) == 0 {
		return nil
	}
	return h.held(now, waits[0])
}

// read is the deadline of the edge listener's read of the stream in flight, the earliest when more
// than one is, or nil when none is.
func (h *heldWaits) read() *heldWait {
	now, _, reads := h.pending()
	if len(reads) == 0 {
		return nil
	}
	return h.held(now, reads[0])
}

// held is the deadline armed at now, as a heldWait.
func (h *heldWaits) held(now, deadline time.Time) *heldWait {
	return &heldWait{at: now.Sub(heldOrigin), wait: deadline.Sub(now), fake: h.fake, deadline: deadline}
}

// reading is what a wait on the clock prints of it when it gives up: its reading and the deadlines
// it holds, counted from heldOrigin.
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

// release moves the fake to each deadline the test's goroutines on the start arm, waits and reads'
// alike, earliest first, until every one of them has returned (goStart), through the shared wait
// (testwait), which fails the test naming what the clock held when one never does. A start that
// waits out refusals then ends at its bound on the fake, and one whose dials fail otherwise after
// its ten tries, each within milliseconds of the wall clock once nothing holds its waits. heldStart
// registers it after the test's servers, so it runs before they stop.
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

// heldWait is a deadline the start armed on its held clock, a wait between its tries or a read's:
// at, the clock's reading then, counted from heldOrigin, and wait, what the start asked for, which
// ends at deadline on the fake.
type heldWait struct {
	at, wait time.Duration
	fake     *clocktest.Fake
	deadline time.Time
}

// end moves the fake to the wait's deadline, which ends the wait and lets the start go on.
func (w *heldWait) end() { w.fake.Set(w.deadline) }

// endsPast reports whether the wait ends past mark on its clock: whether the moment mark names
// falls inside it, or before it, as a moment the start waits across.
func (w *heldWait) endsPast(mark time.Duration) bool { return w.at+w.wait > mark }

// heldNext answers the next wait the start asks clock for between its tries, or what returned
// receives when the start returns first (returnedFirst), through the shared wait (testwait), which
// fails the test naming what it waited on, and what the clock held, when neither comes. The
// deadline of a read of the stream in flight is no such wait (heldWaits.armed).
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

// heldFinish lets each further wait the start asks clock for end at once until returned receives,
// and answers what it received and those waits. It fails the test, naming what it waited on, when
// the start's clock would read past by, a reading counted from heldOrigin, before returned
// receives: a wait that would end past it, or a return past it, as a wait the test let end before
// it called heldFinish can carry the start.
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

// heldReads is the held fake as the start counts its bound on it and an edge listener's read of the
// stream arms its deadline on it (natsStart.clock, edgeStreamPresent): each deadline WithTimeout
// arms, the read's, is recorded in armed from its arm until its cancel, both under mu, which
// heldWaits.pending holds while it reads the fake. The start's waits between tries are armed on the
// fake itself (bus.WithStartClock), and a connect asks for one only once its read has returned and
// cancelled its deadline, so each deadline the fake holds is told for one or the other, exactly,
// where their lengths would not tell them apart: a wait after a refusal grows to 10 s
// (credentialRetryCap in internal/bus), and the read's deadline is 10 s (edgeStreamRead).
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

// heldStart is the listener's start as main makes it (newNATSStart, with listenerCredentialWait),
// on a clocktest.Fake (heldWaits) that the start counts its bound by, its edge read arms its
// deadline on (heldReads) and each of its connects waits on (bus.WithStartClock), and whose
// connects also read their nkey seed, seed, from an environment of their own (testnats.SeedOnly,
// bus.WithEnvironment) and not from the process's, which only a test that runs alone may change. A
// test of the start so runs beside the others, and none of its waits takes time on the wall clock.
// It registers the release of the clock's waits (heldWaits) as a cleanup, so it runs before the
// cleanups the test registered earlier: its servers' stops.
func heldStart(t *testing.T, seed string) (*natsStart, *heldWaits) {
	t.Helper()
	return heldStartWaiting(t, seed, listenerCredentialWait)
}

// heldStartWaiting is heldStart with a credential wait of wait in place of main's.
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

// awaitClosedTries waits until server has recorded tries of the listener's start, each closed, and
// fails the test when it records more: a start on a held clock that is waiting makes no try, so the
// try before its wait is the last the server takes until the wait ends.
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

// recordAttr is the value of record's attribute key as text, "" when it has none.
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

// listenerTries are the connections of the listener's start that server took, open and closed, in
// the order it took them, as its settled record of them lists them (testnats.Server.Connections):
// the server's record of the start's tries, each of which dials one connection. A start ends right
// after it closes its last try's connection, and one read of the server's listings at that moment
// can find that connection on neither its list of open connections nor its list of closed ones,
// and so leave the last try out.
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

// triesWaits are the waits between the first n of tries, each from the moment the server closed one
// try's connection to the moment it took the next one's: the time the start spent waiting, to which
// a try's own handshake and refusal add nothing.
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

// streamResponder stands in for the JetStream of a server that runs none, on the stream's info
// request (streamInfoSubject), as the server's no_auth_user: it answers each such request with the
// info of a stream of the listener's subjects (bus.StreamSubjects), but for the requests whose
// places among those it took, counted from 1, holdBack names, which it holds back unanswered, so the
// server leaves each unanswered, as a JetStream that never answers it does. An edge listener's
// connect sends two such requests a try, the bus's read of the deployed subjects and then the
// start's read of the stream (edgeStreamPresent), so place 2 is the first try's read of the stream.
type streamResponder struct {
	mu       sync.Mutex
	took     int
	heldBack []int
}

// startStreamResponder starts a streamResponder on the server at uri, holding back the requests at
// the places holdBack names, and returns once the server holds its subscription.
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

// awaitHeldBack waits until the responder has held back n requests, which the server has then
// delivered to it and leaves unanswered.
func (r *streamResponder) awaitHeldBack(t *testing.T, n int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the stand-in for the server's JetStream to hold back %d requests of the stream's info", n), func() (string, bool) {
		r.mu.Lock()
		defer r.mu.Unlock()
		return fmt.Sprintf("took %d requests, held back those at %v", r.took, r.heldBack), len(r.heldBack) >= n
	})
}

// TestTheListenerStartWaitsOutACredentialRefusal (c-start-accept): a start whose credential the
// server refuses at the connect waits out the refusal with waits of 1, 2, 4 and 8 seconds between
// its first five tries, and of the 10 s cap after them, answers /healthz 503 naming the refusal and
// /livez 204 meanwhile, and connects and reconciles the stream once the server reloads an
// authorization that admits it, 30 s after the start's first try, as the hub's reloader does. The
// start then returns no error and /healthz answers 503 starting, as before any refusal. Without the
// wait the start ends with the refusal after main's ten tries, about ten seconds. The start runs
// on a held clock (heldStart): each wait is the one the start asked for, the server records one
// try, closed, before each wait and none during it, and the reload comes while the start waits
// across the 30 s mark on its clock.
//
// A start whose nkey the server admits while its grant lacks the stream's info is refused at the
// reconcile: that is the grant's refusal, which the start rule keeps up and tries again
// (connectListener), each try logging streamRefusedLine at ERROR with the server's violation and
// the wait before the next, 1, 2, 4 and 8 s, with /healthz 503 starting and /livez 204, until the
// reload grants the read. Each try's connect gets in, so the start asks its held clock for no wait:
// the start rule's waits are sleeps on the wall clock, so the server records them between the
// tries, each within credentialWaitTolerance. The reload comes once four tries were refused, and
// the fifth, about 15 s after the first, connects.
func TestTheListenerStartWaitsOutACredentialRefusal(t *testing.T) {
	t.Parallel()
	const (
		reloadAt = 30 * time.Second
		watchdog = 90 * time.Second
	)
	wantWaits := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 10 * time.Second, 10 * time.Second}
	for _, row := range []struct {
		name string
		// refusing and admitting are the server's authorization before and after its reload, for
		// the listener's nkey user public and the server's no_auth_user fallback.
		refusing, admitting func(public, fallback string) string
		// refusal is what the refused tries end on, which /healthz names meanwhile, or, for a
		// refusal of the grant, each try's ERROR line.
		refusal string
		// grant says the refusal is the grant's and not the credential's.
		grant bool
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
			grant:     true,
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
			requireStarting(t, base, "before the start")
			cfg := config.Service{MachineID: "start-credential-wait", NATSURLs: []string{uri}, NATSReplicas: 1}

			if row.grant {
				// It follows the README's start rule (cmd/listener/README.md, "Start"): a grant
				// that refuses the stream's reconcile keeps the pod up and is tried again, named at
				// ERROR at each try, and is not waited out as a refusal of the credential.
				var logs safeLog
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
				if err := server.Reload(t, row.admitting(public, fallback)); err != nil {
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
			requireStarting(t, base, "after the start")
			t.Logf("the start waited %v up to the reload and %v after it, and connected %s after its first try on its clock; the server recorded %d tries", waits, after, got.took, len(listenerTries(t, server)))
			if !slices.Equal(waits, wantWaits) {
				t.Fatalf("the start waited %v between its tries up to the reload at %s, want %v", waits, reloadAt, wantWaits)
			}
		})
	}
}

// safeLog is a log writer the start writes to from its own goroutine while the test reads it.
type safeLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *safeLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *safeLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// edgeStartMachine is the machine id of the edge listener these tests start, one subject token as an
// edge listener's must be.
const edgeStartMachine = "edge-start-wait"

// edgeStartServer is a server for an edge listener's start: its authorization is what the test's
// function made of a fresh nkey user, public, whose seed it holds, and of the server's no_auth_user,
// fallback. The one startEdgeStartServer starts holds the stream, which fallback created, as a
// shared listener or Dispatch creates it for an edge listener that only reads it; the one
// startResponderEdgeServer starts runs no JetStream, and a streamResponder answers in its place.
type edgeStartServer struct {
	server                      *testnats.Server
	uri, seed, public, fallback string
}

// startEdgeStartServer starts an edgeStartServer whose authorization is authorization(public,
// fallback). The stream's creator is named, so the server's record of the start's tries
// (listenerTries) leaves its connection out, and closed before the server stops.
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

// startResponderEdgeServer starts an edgeStartServer that runs no JetStream, whose authorization
// admits public beside fallback (nkeyAuthorization), and a streamResponder on it that holds back
// request 2, the first try's read of the stream (startStreamResponder).
func startResponderEdgeServer(t *testing.T) (edgeStartServer, *streamResponder) {
	t.Helper()
	var rig edgeStartServer
	rig.seed, rig.public = testnats.User(t)
	_, rig.fallback = testnats.User(t)
	rig.server, rig.uri = testnats.StartConfig(t, nkeyAuthorization(rig.fallback, nkeyUser(rig.public)), nil, true)
	return rig, startStreamResponder(t, rig.uri, 2)
}

// edgeStartRun is the configuration and the grant of the edge listener of edgeStartMachine, serving
// edgeProject, on the server at uri, as its start runs them (connectListenerBus).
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
// start then connects and finds the stream (edgeStreamPresent), and /healthz answers 503 starting,
// as before any refusal. Without the wait the start ends with the refusal after the ten tries, a
// second apart, that a start without the wait makes on the wall clock, before it asks the start's
// clock for any wait.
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
	requireStarting(t, base, "after the edge listener's start")
	t.Logf("the start waited %v up to the reload and %v after it, and connected %s after its first try on its clock; the server recorded %d tries", waits, after, got.took, len(listenerTries(t, rig.server)))
	if !slices.Equal(waits, wantWaits) {
		t.Fatalf("the edge listener's start waited %v between its tries up to the reload at %s, want %v", waits, reloadAt, wantWaits)
	}
}

// TestAnEdgeListenerStartWaitsOutARefusedReadOfTheStream: an edge listener's start reads the stream
// (edgeStreamPresent) inside its credential wait (bus.WithStartCheck), so a grant that refuses the
// read, as a server that has yet to reload the edge's grant refuses it, is waited out under the same
// bound as a refusal of the connect, and past that bound the start rule tries it again for as long
// as it lasts (connectListener, waitOutGrantRefusal), since only the grant lifts it. The server
// admits the edge's nkey throughout and refuses its publish to the stream's info request until it
// reloads a grant that holds it. The first case reloads that grant 20 s after the start's first
// try, on the start's clock (heldStart): meanwhile /healthz answers 503 naming the read's refusal,
// and then the start completes. The second holds the refusal past the bound: the start rule
// (beginStartRule), on a held start whose credential wait is shortCredentialWait, waits 1, 2 and 2 s
// between the tries of its first try's credential wait, the last cut to end at the bound, and past
// it stays up and not ready, /livez 204 and /healthz 503 starting, and logs streamRefusedLine at
// ERROR with the read's refusal at each try, rather than exiting 1 at the bound. Only
// then does the server reload a grant that holds the read, which lets the start return. The third
// has the server hold no stream: each try's read ends it at once, before the start asks its clock
// for any wait, and the start rule logs edgeStreamMissingLine at ERROR at each try, 1 s and then 2 s
// apart on the wall clock, with /healthz 503 starting and /livez 204, and completes once a program
// whose grant may create the stream has created it, rather than ending at its first try. The
// fourth drives the read's own deadline (edgeStreamRead), which the start arms on
// its clock: a read the server never answers ends there, 10 s after the first try on the start's
// clock and not before, and the try ends at once on that read's error, which is no refusal, and
// which the start rule tries again as it tries a NATS that did not answer (connectListener,
// natsConnectionError).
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
		requireStarting(t, base, "after the edge listener's start")
		t.Logf("the start waited %v up to the reload and %v after it, and completed %s after its first try on its clock, having tried %d times", waits, after, got.took, len(listenerTries(t, rig.server)))
	})

	t.Run("a read the grant refuses for good keeps the listener up and not ready past the bound", func(t *testing.T) {
		t.Parallel()
		var logs safeLog
		run := newListenerStartRun(t)
		rig := startEdgeStartServer(t, refusingRead)
		cfg, edge := edgeStartRun(t, rig.uri)
		start, clock := heldStartWaiting(t, rig.seed, shortCredentialWait)
		base := serveStartRoutes(t, start)
		began := time.Now()
		run.beginStartRule(cfg, edge, start, logging.NewWithWriter("test", &logs))
		// The first try's credential wait made its tries at 0, 1 and 3 s on its clock, and the wait
		// of 4 s due after the third was cut to end at the bound, where the fourth and last came.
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
		// Past the bound the start rule tries the read again for as long as the grant refuses it,
		// each try asking the start's clock for no wait, since the bound has passed.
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
		// A grant that holds the read lets the start return, so the run ends with the test.
		if err := rig.server.Reload(t, nkeyAuthorization(rig.fallback, nkeyUser(rig.public))); err != nil {
			t.Fatalf("reload the server with a grant that holds the edge listener's read: %v", err)
		}
		got := testwait.Receive(t, "the edge listener's start to complete once the grant holds its read", run.outcome)
		run.settle(t, got)
		if got.client == nil {
			t.Fatalf("the edge listener's start returned no client %s after its first try, once the grant held its read", time.Since(began))
		}
		requireStarting(t, base, "after the edge listener's start")
	})

	// A stream the server does not hold is no refusal of the credential, so the credential wait ends
	// the try at once, asking the start's clock for no wait, and the start rule tries the read again
	// for as long as the stream is missing: an edge listener may not create it, and a shared
	// listener or Dispatch, whose grants may, does.
	t.Run("a stream the server does not hold is read again until a program creates it", func(t *testing.T) {
		t.Parallel()
		var logs safeLog
		run := newListenerStartRun(t)
		seed, public := testnats.User(t)
		_, fallback := testnats.User(t)
		_, uri := testnats.StartConfig(t, nkeyAuthorization(fallback, nkeyUser(public)), []string{"-js"}, true)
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
			// A try that tried again inside its credential wait would have asked its held clock for
			// a wait first, and one that waited its read out would still be waiting on that clock's
			// read deadline.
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
			t.Fatalf("create the %s stream, as a shared listener or Dispatch does: %v", bus.Stream, err)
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

	// The read's deadline is armed on the start's clock: the server runs no JetStream, and the
	// test's responder answers the connect's read of the deployed subjects at once and holds back
	// the start's read of the stream, which the server so leaves unanswered. A nanosecond short of
	// edgeStreamRead the read still waits; at it, the read ends with its context's deadline, no
	// refusal, and the try ends at once rather than waiting it out, the one try closed. The start
	// rule tries such a read again, as it tries a NATS that did not answer, and ends the start on no
	// error but a refusal of the credential (connectListener, startCredentialRefused).
	t.Run("a read the server never answers ends the try at its deadline", func(t *testing.T) {
		t.Parallel()
		run := newListenerStartRun(t)
		rig, responder := startResponderEdgeServer(t)
		cfg, edge := edgeStartRun(t, rig.uri)
		start, clock := heldStart(t, rig.seed)
		run.begin(cfg, edge, start, clock)

		read := run.nextRead(t, clock)
		if read.at != 0 || read.wait != edgeStreamRead {
			t.Fatalf("the edge listener's read of the stream armed a deadline %s ahead at %s on the start's clock, want %s ahead at its first try", read.wait, read.at, edgeStreamRead)
		}
		responder.awaitHeldBack(t, 1)
		clock.fake.Set(read.deadline.Add(-time.Nanosecond))
		if still := clock.read(); still == nil || !still.deadline.Equal(read.deadline) {
			t.Fatalf("the edge listener's read of the stream no longer waited a nanosecond short of its deadline, %s after its first try on the start's clock: %s", edgeStreamRead, clock.reading())
		}
		read.end()

		got, waits := run.finish(t, clock, edgeStreamRead)
		if len(waits) != 0 {
			t.Fatalf("the edge listener's start waited %v between its tries after its read of the stream ran out, want it to end at once: error %v", waits, got.err)
		}
		const readFailed = "edge mode: read the " + bus.Stream + " stream: "
		if got.took != edgeStreamRead || !errors.Is(got.err, context.DeadlineExceeded) || !strings.Contains(fmt.Sprint(got.err), readFailed) {
			t.Fatalf("the edge listener's start ended %s after its first try on its clock with %v, want at the read's deadline, %s, with the read's own end naming %q", got.took, got.err, edgeStreamRead, readFailed)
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

// TestAnEdgeListenerStartWaitsOutAnAuthorizationRefusalItsReadMeetsAsTheConnectionsLastError: a
// refusal can reach an edge listener's read of the stream (edgeStreamPresent) as the connection's
// last error rather than as the read's own: the server takes the edge's user away while the read
// waits for an answer it will never get, so the read ends on a connection the server refused, whose
// last error is the authorization violation. edgeStreamPresent wraps that error, so the start waits
// it out as it waits out a refusal of the connect: it logs the refusal at WARN and asks its clock
// for a wait (heldStart), and /healthz names that error meanwhile. It completes once the server
// admits the user again. With the last error formatted rather than wrapped, the start ended at that
// read.
//
// The silence is the test's: the server runs no JetStream, and the test's responder
// (startResponderEdgeServer) answers the stream's info requests in its place, the connect's read of
// the deployed subjects at once, and holds back the first try's read of the stream. So the read
// waits on the responder's silence, its deadline armed on the start's clock and not reached, the
// server takes the user away, the refusal reaches edgeStreamPresent as the connection's last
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
	// The connect's read of the deployed subjects is answered, so the start's read of the stream is
	// next: it has armed its deadline on the start's clock, and waits on the request the responder
	// holds back.
	run.nextRead(t, clock)
	responder.awaitHeldBack(t, 1)
	if err := rig.server.Reload(t, nkeyAuthorization(rig.fallback)); err != nil {
		t.Fatalf("reload the server without the edge listener's user: %v", err)
	}
	w, got := run.next(t, clock)
	if got != nil {
		t.Fatalf("the edge listener's start returned %v %s after its first try on its clock, want it to wait out the read's refusal", got.err, got.took)
	}
	// The start logs each refusal, with the wait that follows it, before it waits: the line is
	// there once the start has asked for the wait.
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
	requireStarting(t, base, "after the edge listener's start")
}

// rotatingForwarder is the one address the listener is given in
// TestTheListenerStartConnectsOnceTheServersHaveReloaded: it hands each connection it accepts to
// the next of its members in turn, as the hub's Service hands a new connection to one of the
// servers behind it, and relays the two until either ends.
type rotatingForwarder struct {
	listener net.Listener
	members  []string
	// dialing is the test's shared wait's context (testwait.Context), which each dial of a member
	// runs under.
	dialing context.Context

	mu     sync.Mutex
	next   int
	conns  map[net.Conn]struct{}
	closed bool
}

// startRotatingForwarder forwards to the servers memberURLs name, on a loopback address of its own
// (testport.ListenLoopback), until the test ends.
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

// url is the NATS URL of the forwarder.
func (f *rotatingForwarder) url() string { return "nats://" + f.listener.Addr().String() }

// serve hands each connection the forwarder accepts to the next member, until it closes.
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

// join dials member for client and relays the two into each other until either ends, or closes
// client at once when the dial fails, as a connection to a server that is down ends. A member on
// this host either takes the dial or refuses it at once; the dial waits on nothing else, under the
// shared wait's context.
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

// track records conns as relayed and reports true, or closes them and reports false once the
// forwarder has closed.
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

// close stops accepting and closes every connection the forwarder relays.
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

// memberReload is one member's reload of an authorization that admits the listener, at an offset
// from the start's first try on the start's clock (heldStart).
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
		name    string
		reloads []memberReload
		// throughThird is whether the start must connect through the third server within
		// withinFirst of its reload, the first in reloads.
		throughThird bool
		withinFirst  time.Duration
	}{
		{
			name:         "only the third server reloads",
			reloads:      []memberReload{{member: 2, at: 30 * time.Second}},
			throughThird: true,
			// Three waits of at most 10 s, one before each of the three tries the forwarder hands to
			// each server in turn; a try takes no time on the start's clock.
			withinFirst: 30 * time.Second,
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
			// A start that connected before a later reload's offset leaves it to be made now, as the
			// servers reload whatever the start did.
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
// start whose credential the server never admits ends once the bound has passed, and the start
// rule (connectListener) then ends the process 1 at its last line (endStartOnNATS,
// startFailureLine), which names the credential's public key and the last refusal; a start whose
// server is not there at all ends after main's ten tries, not at the bound; and the production
// start's bound is 180 s, which main passes to the start (newNATSStart), whose options
// connectListenerBus hands to the owning connect and, on an edge listener, to bus.Connect, and
// startRoleLane and startSessionDelivery hand to the role lane's and the session consumers'
// connects: bus.WithCredentialWait has one call outside tests, natsStart.options in cmd/listener,
// and bus.WithStartClock none, so every start outside a test waits on the process's clock. The
// first two rows run on a held clock (heldStart), each wait the one the start asked for.
func TestTheListenerStartEndsAtTheCredentialBound(t *testing.T) {
	t.Parallel()

	t.Run("a credential the server never admits ends the listener at the bound", func(t *testing.T) {
		t.Parallel()
		run := newListenerStartRun(t)
		seed, public := testnats.User(t)
		_, fallback := testnats.User(t)
		server, uri := testnats.StartConfig(t, nkeyAuthorization(fallback), []string{"-js"}, true)
		start, clock := heldStartWaiting(t, seed, shortCredentialWait)
		run.begin(config.Service{MachineID: "start-bound", NATSURLs: []string{uri}, NATSReplicas: 1}, nil, start, clock)
		got, waits := run.finish(t, clock, shortCredentialWait)
		if got.err == nil {
			t.Fatalf("the listener's start connected %s after its first try on its clock, though the server never admits its credential", got.took)
		}
		// Its tries came at 0, 1 and 3 s on its clock, and the wait of 4 s due after the third was
		// cut to end at the bound, where the fourth and last came: four tries, and not the ten of a
		// start that waits out nothing.
		if want := []time.Duration{time.Second, 2 * time.Second, 2 * time.Second}; !slices.Equal(waits, want) || got.took != shortCredentialWait {
			t.Fatalf("the listener's start waited %v between its tries and ended %s after its first try on its clock, want waits %v and an end at its bound, %s: error %v", waits, got.took, want, shortCredentialWait, got.err)
		}
		// The start rule ends the start on a refusal of the credential alone (connectListener,
		// startCredentialRefused), with the line the process then exits 1 at (endStartOnNATS),
		// every try closed on the server.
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
		// Ten tries, each followed by main's wait of a second, the tenth too (connectTrying): no
		// fewer, so the start ends no sooner than main's connect, and none after the tenth, so no
		// wait hides past main's end.
		if want := slices.Repeat([]time.Duration{time.Second}, 10); !slices.Equal(waits, want) || got.took != mainsTenTries {
			t.Fatalf("the listener's start waited %v and ended %s after its first try on its clock, want main's ten waits %v, ending at %s: error %v", waits, got.took, want, mainsTenTries, got.err)
		}
		if refusal := start.refusal.Load(); refusal != nil {
			t.Fatalf("the start reported a refused dial as a refusal of its credential: %s", *refusal)
		}
	})

	t.Run("the production start waits 180 s and no other caller waits", func(t *testing.T) {
		t.Parallel()
		if listenerCredentialWait != 180*time.Second {
			t.Fatalf("listenerCredentialWait is %s, want 180s", listenerCredentialWait)
		}
		sources := listenerSources(t)
		// main makes the one start, with the constant.
		starts := callsTo(sources, "newNATSStart")
		if len(starts) != 1 || starts[0].in.Name.Name != "main" || !identArgument(starts[0].call, 0, "listenerCredentialWait") {
			t.Fatalf("calls of newNATSStart outside tests: %s; want main's one, passing listenerCredentialWait", describeCalls(starts))
		}
		// main's one Phase 5 call is the start rule (connectListener), which ends the start on a
		// refusal of the credential with the line the first row reads (endStartOnNATS).
		rules := callsTo(sources, "connectListener")
		if len(rules) != 1 || rules[0].in.Name.Name != "main" {
			t.Fatalf("calls of connectListener outside tests: %s; want main's one", describeCalls(rules))
		}
		// The one wait any program of the module passes to a connect is the listener's own, and no
		// program gives a start a clock of its own (bus.WithStartClock, which only tests pass), so
		// every start waits on the process's clock. The walk must have found each option's own
		// declaration in internal/bus, or it read too little to say that no other file calls it.
		// The walk reads the checkout's tree (testcheckout): under Bazel the working directory is
		// the runfiles tree, which holds only this target's files.
		root := testcheckout.In(t, filepath.Join("..", ".."))
		here := testcheckout.Dir(t)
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
	})
}

// sourceCall is a call in one of cmd/listener's sources and the function it is in.
type sourceCall struct {
	file string
	in   *ast.FuncDecl
	call *ast.CallExpr
}

// listenerSources parses every Go file of cmd/listener that is not a test.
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

// callsTo are the calls of the function name, by its bare name, in sources.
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

// identArgument reports whether argument i of call is the bare identifier name.
func identArgument(call *ast.CallExpr, i int, name string) bool {
	if len(call.Args) <= i {
		return false
	}
	ident, ok := call.Args[i].(*ast.Ident)
	return ok && ident.Name == name
}

// describeCalls names each call by its file and the function it is in, for a failure.
func describeCalls(calls []sourceCall) string {
	described := make([]string, 0, len(calls))
	for _, call := range calls {
		described = append(described, fmt.Sprintf("%s in %s", call.file, call.in.Name.Name))
	}
	return "[" + strings.Join(described, ", ") + "]"
}

// optionCalls are the files under root that call the bus option name (bus.WithCredentialWait,
// bus.WithStartClock), once per call, and the files that declare it, among the Go files that are
// not tests. A file that does not spell the name is not parsed.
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
