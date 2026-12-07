package main

import (
	"bytes"
	"context"
	"encoding/json"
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

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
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
	registerProbeRoutes(mux, &deps, start, nil)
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
// own clock (natsStart.clock), counted from its first try. A run of main's step (beginStep) adds
// what the step did as the start failed (exited).
type startOutcome struct {
	client *bus.Client
	err    error
	took   time.Duration
	exited *stepExit
}

// listenerStartRun is a run of the listener's start on a goroutine of its held clock's
// (heldWaits.goStart): connectListenerBus as main's Phase 5 calls it (begin), or that whole step of
// main's, the line and the exit of a start that failed among it (beginStep), so the test drives the
// servers and reads the probe routes meanwhile.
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

// begin starts the run: the listener's start over cfg, reporting to start, on a goroutine of
// held's (goStart), the start's held clock (heldStart).
func (r *listenerStartRun) begin(cfg config.Service, start *natsStart, held *heldWaits) {
	r.begun = true
	held.goStart(func() {
		client, err := connectListenerBus(cfg, listenerTryInstance, start)
		r.outcome <- startOutcome{client: client, err: err, took: start.clock.Now().Sub(start.began)}
	})
}

// beginStep starts the run as main's Phase 5 step (openListenerBus), which takes the exit of a
// start that failed as its argument: here a stepExit, which records each code it is called with and
// the step's log as it stood then, and returns, where main's os.Exit ends the process. The step
// writes its log, main's log package logger, to a logger of the run's own, naming the credential
// environment names, the held start's (heldStart's seed).
func (r *listenerStartRun) beginStep(cfg config.Service, start *natsStart, held *heldWaits, environment func(string) (string, bool)) {
	r.begun = true
	held.goStart(func() {
		exit := &stepExit{}
		client, err := openListenerBus(cfg, listenerTryInstance, start, log.New(&exit.written, "", 0), environment, exit.exit)
		r.outcome <- startOutcome{client: client, err: err, took: start.clock.Now().Sub(start.began), exited: exit}
	})
}

// stepExit is the exit a test hands main's step (openListenerBus) in place of os.Exit: codes are
// the codes the step called it with, and atExit what the step had written to its log (written) when
// it first did. Only the start's goroutine writes them, before it reports its outcome.
type stepExit struct {
	written bytes.Buffer
	codes   []int
	atExit  string
}

func (e *stepExit) exit(code int) {
	if len(e.codes) == 0 {
		e.atExit = e.written.String()
	}
	e.codes = append(e.codes, code)
}

// requireStepExited fails the test unless main's step ended got, a start that failed, as main's
// start ends the process: it called its exit once, with 1; the server's record of the start's tries
// holds tries of them, each closed, so the start left no connection open; and its log held one line
// when it called the exit, the line the process ends with, which names each of wants. It answers
// that line.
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

// heldOrigin is where the clock of every held start begins (heldStart), the reading of the
// start's first try, from which a held test counts each reading.
var heldOrigin = time.Date(2026, 11, 27, 0, 0, 0, 0, time.UTC)

// heldWaits is a held start's clock and the goroutines a test runs the start's connects on. The
// clock is a clocktest.Fake that only the test moves, so a try takes no time on it, and each wait
// the start asks for between its tries is a timer the fake reports armed (Armed), on which the
// start waits until the test moves the fake to its deadline (heldWait.end). A test so reads the
// exact wait the production schedule asks for, and does what one of its offsets calls for, a
// reload of the server, while the start waits across that offset on its clock, with no wait on
// the wall clock. The goroutines are counted (goStart), and once the test has ended its release
// moves the fake past each deadline they arm until every one has returned: a start the test
// stopped following, as a test that failed mid-run does, runs to its end and leaves no goroutine
// waiting on the clock.
type heldWaits struct {
	fake    *clocktest.Fake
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

// armed is the wait between tries the start has asked for and the test has not ended, the earliest
// when it asked for more than one, or nil when it waits on none.
func (h *heldWaits) armed() *heldWait {
	now, waits := h.fake.Now(), h.fake.Armed()
	if len(waits) == 0 {
		return nil
	}
	return h.held(now, waits[0])
}

// held is the deadline armed at now, as a heldWait.
func (h *heldWaits) held(now, deadline time.Time) *heldWait {
	return &heldWait{at: now.Sub(heldOrigin), wait: deadline.Sub(now), fake: h.fake, deadline: deadline}
}

// reading is what a wait on the clock prints of it when it gives up: its reading and the deadlines
// it holds, counted from heldOrigin.
func (h *heldWaits) reading() string {
	now, waits := h.fake.Now(), h.fake.Armed()
	offsets := make([]time.Duration, 0, len(waits))
	for _, deadline := range waits {
		offsets = append(offsets, deadline.Sub(heldOrigin))
	}
	return fmt.Sprintf("the start's clock at %s, waits between tries due at %v", now.Sub(heldOrigin), offsets)
}

// release moves the fake to each deadline the test's goroutines on the start arm, earliest first,
// until every one of them has returned (goStart), through the shared wait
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

// heldWait is a wait the start armed between its tries on its held clock:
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
// fails the test naming what it waited on, and what the clock held, when neither comes.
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

// heldStart is the listener's start as main makes it (newNATSStart, with listenerCredentialWait),
// on a clocktest.Fake (heldWaits) that the start counts its bound by and each of its connects
// waits on (bus.WithStartClock), and whose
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
	clock := &heldWaits{fake: fake}
	t.Cleanup(func() { clock.release(t) })
	start := newNATSStart(wait)
	start.clock = fake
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
		name string
		// refusing and admitting are the server's authorization before and after its reload, for
		// the listener's nkey user public and the server's no_auth_user fallback.
		refusing, admitting func(public, fallback string) string
		// refusal is what the refused tries end on, which /healthz names meanwhile.
		refusal string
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

			run.begin(config.Service{MachineID: "start-credential-wait", NATSURLs: []string{uri}, NATSReplicas: 1}, start, clock)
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
// start whose credential the server never admits ends once the bound has passed, and main's step
// (openListenerBus) then ends the process 1 at its last line, which names the credential's public
// key and the last refusal; a start whose server is not there at all ends after main's ten tries,
// not at the bound; and the production start's bound is 180 s, which main
// passes to the start (newNATSStart), whose options connectListenerBus hands to the owning connect
// and, on an edge listener, to bus.Connect, and startRoleLane and startSessionDelivery hand to the
// role lane's and the session consumers' connects: bus.WithCredentialWait has one call outside
// tests, natsStart.options in cmd/listener, and bus.WithStartClock none, so every start outside a
// test waits on the process's clock. main hands its step the log package's logger and
// os.Exit, so the line the first row reads where its own exit is called is the process's last, and
// the process exits 1 at it. The first two rows run on a held clock (heldStart), each wait the one
// the start asked for.
func TestTheListenerStartEndsAtTheCredentialBound(t *testing.T) {
	t.Parallel()

	t.Run("a credential the server never admits ends the listener at the bound", func(t *testing.T) {
		t.Parallel()
		run := newListenerStartRun(t)
		seed, public := testnats.User(t)
		_, fallback := testnats.User(t)
		server, uri := testnats.StartConfig(t, nkeyAuthorization(fallback), []string{"-js"}, true)
		start, clock := heldStartWaiting(t, seed, shortCredentialWait)
		run.beginStep(config.Service{MachineID: "start-bound", NATSURLs: []string{uri}, NATSReplicas: 1}, start, clock, testnats.SeedOnly(seed))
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
		requireStepExited(t, got, server, 4, public, authorizationViolation)
	})

	t.Run("a port where nothing listens ends the start after main's ten tries", func(t *testing.T) {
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
		// main's one Phase 5 step hands a start that fails to the log package's logger and
		// os.Exit (openListenerBus): the line the first row reads is the process's last, and the
		// process exits 1 at it.
		steps := callsTo(sources, "openListenerBus")
		if len(steps) != 1 || steps[0].in.Name.Name != "main" || !packageCallArgument(steps[0].call, 3, "log", "Default") || !packageArgument(steps[0].call, 5, "os", "Exit") {
			t.Fatalf("calls of openListenerBus outside tests: %s; want main's one, passing log.Default() and os.Exit", describeCalls(steps))
		}
		// The one wait any program of the module passes to a connect is the listener's own, and no
		// program gives a start a clock of its own (bus.WithStartClock, which only tests pass), so
		// every start waits on the process's clock. The walk must have found each option's own
		// declaration in internal/bus, or it read too little to say that no other file calls it.
		root, err := filepath.Abs(filepath.Join("..", ".."))
		if err != nil {
			t.Fatal(err)
		}
		here, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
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

// packageArgument reports whether argument i of call is pkg.name, a package's function as a value.
func packageArgument(call *ast.CallExpr, i int, pkg, name string) bool {
	return len(call.Args) > i && packageSelector(call.Args[i], pkg, name)
}

// packageCallArgument reports whether argument i of call is a call of pkg.name with no arguments.
func packageCallArgument(call *ast.CallExpr, i int, pkg, name string) bool {
	if len(call.Args) <= i {
		return false
	}
	inner, ok := call.Args[i].(*ast.CallExpr)
	return ok && len(inner.Args) == 0 && packageSelector(inner.Fun, pkg, name)
}

// packageSelector reports whether expr is pkg.name.
func packageSelector(expr ast.Expr, pkg, name string) bool {
	selector, ok := expr.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	ident, ok := selector.X.(*ast.Ident)
	return ok && ident.Name == pkg && selector.Sel.Name == name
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
