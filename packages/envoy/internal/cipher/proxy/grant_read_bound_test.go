package proxy

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/hold"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

// shortBound is the bound a row that reads past it gives the proxy in place of
// wire.ReleaseDeadline: long beside the reads that answer, and short beside the shared wait.
const shortBound = 200 * time.Millisecond

// holdPerson is the person the hold rows' grant acts for.
const holdPerson = "ada@example.com"

// stalledGrants is the rig's fake grants with the reads a row stalls: every connection read after
// the first answered, and every read of a leftover placeholder's grant. A stalled read waits until
// its context ends and answers that context's error, wrapped as a store's failed read wraps it,
// and the first one closes stalled.
type stalledGrants struct {
	*fakeGrants
	answered  int32
	connReads atomic.Int32
	stalled   chan struct{}
	once      sync.Once
}

func newStalledGrants(answered int32) *stalledGrants {
	return &stalledGrants{fakeGrants: newFakeGrants(), answered: answered, stalled: make(chan struct{})}
}

func (g *stalledGrants) stall(ctx context.Context) error {
	g.once.Do(func() { close(g.stalled) })
	<-ctx.Done()
	return fmt.Errorf("store: the read did not answer: %w", ctx.Err())
}

func (g *stalledGrants) AirlockConnection(ctx context.Context, placeholder string) (requests.AirlockConnection, error) {
	if g.connReads.Add(1) <= g.answered {
		return g.fakeGrants.AirlockConnection(ctx, placeholder)
	}
	return requests.AirlockConnection{}, g.stall(ctx)
}

func (g *stalledGrants) ProxyPlaceholderGrant(ctx context.Context, _ string) (string, error) {
	return "", g.stall(ctx)
}

func stalledHold() (*hold.Gate, <-chan struct{}) {
	started := make(chan struct{})
	signalStarted := sync.OnceFunc(func() { close(started) })
	gate := hold.New(func(ctx context.Context, person string) hold.Verdict {
		signalStarted()
		<-ctx.Done()
		return hold.Verdict{Kind: hold.Uncheckable, Person: person, Err: ctx.Err()}
	})
	return gate, started
}

// heldConnection is the rig's grant acting for holdPerson, so each request of it asks the hold.
func heldConnection() requests.AirlockConnection {
	conn := testConnection()
	conn.Operator = holdPerson
	return conn
}

// lineOf waits for the proxy's first line under any of messages and answers every line it wrote
// under each of them by then, so a row reads which of the two lines of one read was written.
func lineOf(t *testing.T, logs *logCapture, messages ...string) []logLine {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("the proxy to write one of %q", messages), func() ([]logLine, bool) {
		var lines []logLine
		for _, message := range messages {
			lines = append(lines, logs.lines(message)...)
		}
		return lines, len(lines) > 0
	})
}

// wantOneLine fails t unless lines are one line under message at level whose error names the end
// of the read's context, cause, and whose fields hold named, given as key and value pairs.
func wantOneLine(t *testing.T, lines []logLine, message string, level slog.Level, cause error, named ...string) {
	t.Helper()
	if len(lines) != 1 || lines[0].message != message || lines[0].level != level {
		t.Fatalf("the read wrote %s; want one %q line at %v", describe(lines), message, level)
	}
	for i := 0; i+1 < len(named); i += 2 {
		if got := fmt.Sprint(lines[0].fields[named[i]]); got != named[i+1] {
			t.Fatalf("the %q line names %s=%q; want %q", message, named[i], got, named[i+1])
		}
	}
	if got := fmt.Sprint(lines[0].fields["error"]); !strings.Contains(got, cause.Error()) {
		t.Fatalf("the %q line's error is %q; want it to name %q", message, got, cause)
	}
}

// describe is lines as a failure names them: each one's message, level and fields.
func describe(lines []logLine) string {
	described := make([]string, 0, len(lines))
	for _, line := range lines {
		fields := make([]string, 0, len(line.fields))
		for key, value := range line.fields {
			fields = append(fields, fmt.Sprintf("%s=%q", key, fmt.Sprint(value)))
		}
		slices.Sort(fields)
		described = append(described, fmt.Sprintf("%q at %v %s", line.message, line.level, strings.Join(fields, " ")))
	}
	return "[" + strings.Join(described, "; ") + "]"
}

// noErrorLine fails t when the proxy wrote any line at ERROR.
func noErrorLine(t *testing.T, logs *logCapture) {
	t.Helper()
	for _, record := range logs.Records() {
		if record.Level >= slog.LevelError {
			t.Fatalf("the proxy wrote %q at %v; want no ERROR line", record.Message, record.Level)
		}
	}
}

// airlockAnswers is the labels of broker_answers_total's sample of the proxy port's answers under
// outcome and code.
func airlockAnswers(outcome, code string) string {
	return `outcome="` + outcome + `",code="` + code + `",caller_class="` + answer.CallerAirlock + `"`
}

// countedOnceAs fails t unless registry counts the proxy's one answer under code once, as outcome,
// and never as other. The proxy counts an answer once its handler returns, which is after the line
// a row waits on, so this waits for the first count under either outcome.
func countedOnceAs(t *testing.T, registry *metrics.Registry, code, outcome, other string) {
	t.Helper()
	counts := testwait.Until(t, "the proxy to count its "+code+" answer", func() ([2]int, bool) {
		counts := [2]int{answersCounted(t, registry, airlockAnswers(outcome, code)), answersCounted(t, registry, airlockAnswers(other, code))}
		return counts, counts[0]+counts[1] > 0
	})
	if counts != [2]int{1, 0} {
		t.Fatalf("broker_answers_total counts the %s answer %d times as %s and %d times as %s; want once as %s and never as %s",
			code, counts[0], outcome, counts[1], other, outcome, other)
	}
}

// TestAProxyBuiltAsTheBrokerBuildsItBoundsItsGrantReadsAtTheReleaseDeadline: cmd/cipherd builds
// the proxy with New, which bounds its grant reads at the release route's own bound.
// If this test fails because it is brittle, delete it.
func TestAProxyBuiltAsTheBrokerBuildsItBoundsItsGrantReadsAtTheReleaseDeadline(t *testing.T) {
	t.Parallel()
	if got := New(Options{}).grantReadBound; got != wire.ReleaseDeadline {
		t.Fatalf("New bounds the grant reads at %s; want wire.ReleaseDeadline, %s", got, wire.ReleaseDeadline)
	}
}

// TestAGrantReadWhoseCallerWentAwayWritesNoError: a request on a bound connection whose grant read
// waits until its context ends, and whose command then goes away, writes the caller-ended line at
// INFO, naming the read, and no ERROR line; the command is answered 503 GRANT_UNREADABLE or not at
// all, and that answer is counted cancelled and never failed. The bound is the production one
// (New), which this read never reaches.
//
// The controls: grantRefusal writing its ERROR line whatever ended the read's context, and the
// row fails naming that line; the proxy's count reading no request context, and the row fails
// naming the answer counted failed.
func TestAGrantReadWhoseCallerWentAwayWritesNoError(t *testing.T) {
	t.Parallel()
	grants := newStalledGrants(1)
	registry := metrics.New()
	r := newRig(t, Options{Grants: grants, Answers: answer.NewAnswers(registry)})
	client := r.client(workerPlaceholder)
	ctx, leave := context.WithCancel(testwait.Context(t))
	defer leave()
	request, err := newRequest(ctx, http.MethodGet, "https://"+boundHost+"/v1/things", "", "Authorization", "Bearer "+workerPlaceholder)
	if err != nil {
		t.Fatalf("build the request: %v", err)
	}
	done := make(chan called, 1)
	go func() {
		reply, err := client.Do(request)
		if err != nil {
			done <- called{err: err}
			return
		}
		defer reply.Body.Close()
		body, err := io.ReadAll(reply.Body)
		done <- called{answer: reply, body: string(body), err: err}
	}()
	testwait.Receive(t, "the request's grant read to start", grants.stalled)
	leave()
	got := testwait.Receive(t, "the command's call to end", done)
	if got.err == nil && (got.answer.StatusCode != http.StatusServiceUnavailable || got.answer.Header.Get(codeHeader) != codeGrantUnreadable) {
		t.Fatalf("the command that went away was answered %d %s %q; want 503 %s or no answer", got.answer.StatusCode, got.answer.Header.Get(codeHeader), got.body, codeGrantUnreadable)
	}
	wantOneLine(t, lineOf(t, r.logs, grantReadCallerEnded, grantReadFailed), grantReadCallerEnded, slog.LevelInfo, context.Canceled, "read", "connection")
	noErrorLine(t, r.logs)
	countedOnceAs(t, registry, codeGrantUnreadable, "cancelled", "failed")
}

// TestAGrantReadPastItsBoundWritesItsError: a request on a bound connection whose grant read
// outlasts the bound is answered 503 GRANT_UNREADABLE in the broker's words, counted failed and
// never cancelled, writes the read's ERROR line, naming the read and the bound's end, and no
// caller-ended line, and reaches no service.
//
// The control: serveBound reading its grant on the request's own context, with no bound; the
// read waits until the command gives up, and the row fails naming the command's own timeout.
// If this test fails because it is brittle, delete it.
func TestAGrantReadPastItsBoundWritesItsError(t *testing.T) {
	t.Parallel()
	grants := newStalledGrants(1)
	registry := metrics.New()
	r := newRig(t, Options{Grants: grants, Answers: answer.NewAnswers(registry)})
	r.proxy.grantReadBound = shortBound
	reply, body := r.get(r.client(workerPlaceholder), "https://"+boundHost+"/v1/things", "Authorization", "Bearer "+workerPlaceholder)
	if reply.StatusCode != http.StatusServiceUnavailable || reply.Header.Get(codeHeader) != codeGrantUnreadable || !strings.Contains(body, grantUnreadable) {
		t.Fatalf("the request whose read outlasted its bound was answered %d %s %q; want 503 %s in the words %q", reply.StatusCode, reply.Header.Get(codeHeader), body, codeGrantUnreadable, grantUnreadable)
	}
	wantOneLine(t, lineOf(t, r.logs, grantReadCallerEnded, grantReadFailed), grantReadFailed, slog.LevelError, context.DeadlineExceeded, "read", "connection")
	if seen := r.requests(); len(seen) != 0 {
		t.Fatalf("the bound host was sent %d requests; want none", len(seen))
	}
	countedOnceAs(t, registry, codeGrantUnreadable, "failed", "cancelled")
}

// connectHeld writes one CONNECT to the bound host with the grant's password on a connection of
// its own, with the shared wait's deadline on it, and answers that connection.
func connectHeld(t *testing.T, r *rig) net.Conn {
	t.Helper()
	conn, err := net.Dial("tcp", r.addr)
	if err != nil {
		t.Fatalf("dial the proxy: %v", err)
	}
	t.Cleanup(func() { conn.Close() })
	conn.SetDeadline(readDeadline(t))
	target := net.JoinHostPort(boundHost, "443")
	if _, err := conn.Write([]byte("CONNECT " + target + " HTTP/1.1\r\nHost: " + target + "\r\n" + basic(workerPlaceholder) + "\r\n")); err != nil {
		t.Fatalf("write the CONNECT: %v", err)
	}
	return conn
}

// TestAHoldCheckWhoseCallerWentAwayWritesNoError: a CONNECT whose hold check waits until its
// context ends and whose command then closes its connection writes the hold's caller-ended line
// at INFO, naming the person, and no ERROR line. Its 503 HOLD_UNCHECKABLE is counted cancelled
// and never failed.
//
// The controls: holdRefusal writing holdUnreadable at ERROR whatever ended the check's context,
// and the row fails naming that line; the proxy's count reading no request context, and the row
// fails naming the answer counted failed.
func TestAHoldCheckWhoseCallerWentAwayWritesNoError(t *testing.T) {
	t.Parallel()
	gate, started := stalledHold()
	registry := metrics.New()
	r := newRig(t, Options{Hold: gate, Answers: answer.NewAnswers(registry)})
	r.grants.setConnection(workerPlaceholder, heldConnection())
	conn := connectHeld(t, r)
	testwait.Receive(t, "the CONNECT's hold check to start", started)
	conn.Close()
	wantOneLine(t, lineOf(t, r.logs, holdCallerEnded, holdUnreadable), holdCallerEnded, slog.LevelInfo, context.Canceled, "person", holdPerson)
	noErrorLine(t, r.logs)
	countedOnceAs(t, registry, hold.CodeUncheckable, "cancelled", "failed")
}

// TestAHoldCheckPastItsBoundWritesItsError: a CONNECT whose hold check outlasts the bound is
// answered 503 HOLD_UNCHECKABLE, counted failed and never cancelled, and writes holdUnreadable at
// ERROR, naming the person and the bound's end, and no caller-ended line.
//
// The control: serveProxy asking the hold on the request's own context, with no bound; the check
// waits until the row's own deadline, and the row fails reading no answer.
// If this test fails because it is brittle, delete it.
func TestAHoldCheckPastItsBoundWritesItsError(t *testing.T) {
	t.Parallel()
	gate, _ := stalledHold()
	registry := metrics.New()
	r := newRig(t, Options{Hold: gate, Answers: answer.NewAnswers(registry)})
	r.proxy.grantReadBound = shortBound
	r.grants.setConnection(workerPlaceholder, heldConnection())
	conn := connectHeld(t, r)
	reply, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: http.MethodConnect})
	if err != nil {
		t.Fatalf("read the answer to the CONNECT: %v", err)
	}
	reply.Body.Close()
	if reply.StatusCode != http.StatusServiceUnavailable || reply.Header.Get(codeHeader) != hold.CodeUncheckable {
		t.Fatalf("the CONNECT whose hold check outlasted its bound was answered %d %s; want 503 %s", reply.StatusCode, reply.Header.Get(codeHeader), hold.CodeUncheckable)
	}
	wantOneLine(t, lineOf(t, r.logs, holdCallerEnded, holdUnreadable), holdUnreadable, slog.LevelError, context.DeadlineExceeded, "person", holdPerson)
	countedOnceAs(t, registry, hold.CodeUncheckable, "failed", "cancelled")
}

// checkInBackground makes one reading of grant, the rig's, for a call it carries, as the grant's watch
// makes one (readWatched), on a goroutine of its own, and answers the channel that what the reading
// ended the call with arrives on, nil for nothing. ctx is what its connection read and its question on
// the hold run on.
func checkInBackground(t *testing.T, s *Server, ctx context.Context, grant requests.AirlockConnection) <-chan *cutCall {
	t.Helper()
	call, _, _ := joinedCall(t, s, grant, grant, pair{name: workerName, slot: requests.SlotValue}, workerPlaceholder, "", func(*cutCall) {})
	done := make(chan *cutCall, 1)
	go func() {
		s.readWatched(ctx, ctx, call.presented, s.carried.begin(s.clock.Now()), grant.Operator)
		done <- whyEnded(s, call)
	}()
	return done
}

// watchBound is the bound of one reading of the watch on fake (watchGrant), and the move of fake past
// it.
func watchBound(t *testing.T, fake *clocktest.Fake) (ctx context.Context, pass func()) {
	t.Helper()
	ctx, end := fake.WithTimeout(t.Context(), watchReadBound)
	t.Cleanup(end)
	return ctx, func() { fake.Advance(watchReadBound) }
}

// TestACarriedCallsCheckWhoseCallEndedWritesNoError: a watch read for a carried call whose
// connection read waits until its context ends, and whose last call then ends, cancelling the
// watch, ends nothing and writes the caller-ended line at INFO, naming the read, and no ERROR line.
//
// The control: grantRefusal writing its ERROR line whatever ended the read's context; the row
// fails naming that line.
func TestACarriedCallsCheckWhoseCallEndedWritesNoError(t *testing.T) {
	t.Parallel()
	grants := newStalledGrants(0)
	logs := newLogCapture()
	s := New(Options{Grants: grants, Log: slog.New(logs)})
	watch, end := context.WithCancel(t.Context())
	defer end()
	done := checkInBackground(t, s, watch, testConnection())
	testwait.Receive(t, "the check's connection read to start", grants.stalled)
	end()
	if cut := testwait.Receive(t, "the check to return", done); cut != nil {
		t.Fatalf("the check whose call ended cut it with %+v; want nothing", cut)
	}
	wantOneLine(t, lineOf(t, logs, grantReadCallerEnded, grantReadFailed), grantReadCallerEnded, slog.LevelInfo, context.Canceled, "read", "connection")
	noErrorLine(t, logs)
}

// TestACarriedCallsCheckPastItsBoundWritesItsError: a watch read for a carried call whose
// connection read outlasts watchReadBound on the proxy's clock returns, though the watch goes on,
// ends nothing, and writes the read's ERROR line, naming the read and the bound's end, and no
// caller-ended line.
//
// The control: readWatched reading on the watch's own context, with no bound; the read never
// returns, and the row fails at the shared wait.
// If this test fails because it is brittle, delete it.
func TestACarriedCallsCheckPastItsBoundWritesItsError(t *testing.T) {
	t.Parallel()
	grants := newStalledGrants(0)
	logs := newLogCapture()
	fake := fakeClock()
	s := New(Options{Grants: grants, Clock: fake, Log: slog.New(logs)})
	ctx, pass := watchBound(t, fake)
	done := checkInBackground(t, s, ctx, testConnection())
	testwait.Receive(t, "the check's connection read to start", grants.stalled)
	pass()
	if cut := testwait.Receive(t, "the check to return at its bound", done); cut != nil {
		t.Fatalf("the check whose read outlasted its bound cut the call with %+v; want nothing", cut)
	}
	wantOneLine(t, lineOf(t, logs, grantReadCallerEnded, grantReadFailed), grantReadFailed, slog.LevelError, context.DeadlineExceeded, "read", "connection")
}

// timedCut is what the watch ended a call with, and when by the proxy's clock.
type timedCut struct {
	cut *cutCall
	at  time.Time
}

// heldPersonsCall has a call of holdPerson's grant, heldConnection, join the watch of s now, and
// answers the channel its end arrives on.
func heldPersonsCall(t *testing.T, s *Server, clk *clocktest.Fake) <-chan timedCut {
	t.Helper()
	cuts := make(chan timedCut, 1)
	joinedCall(t, s, heldConnection(), heldConnection(), pair{name: workerName, slot: requests.SlotValue}, workerPlaceholder, "",
		func(cut *cutCall) { cuts <- timedCut{cut, clk.Now()} })
	return cuts
}

// heldBy fails t unless the watch ends the call of cuts for the hold by deadline.
func heldBy(t *testing.T, cuts <-chan timedCut, deadline time.Time) {
	t.Helper()
	got := testwait.Receive(t, "the held person's call to be ended", cuts)
	if got.cut == nil {
		t.Fatal("the watch returned no cut for the held person's call")
	}
	if got.cut.status != http.StatusForbidden || got.cut.code != hold.CodeHeld || got.at.After(deadline) {
		t.Fatalf("the call was ended %s after its deadline with %+v; want 403 %s by it", got.at.Sub(deadline), got.cut, hold.CodeHeld)
	}
}

func watchedHold(t *testing.T) (*projectaccesstest.Server, *hold.Gate, <-chan struct{}) {
	t.Helper()
	source := projectaccesstest.NewServer(t, nil, nil)
	served := make(chan struct{})
	signalServed := sync.OnceFunc(func() { close(served) })
	gate := hold.New(func(ctx context.Context, person string) hold.Verdict {
		verdict := source.HoldSource(ctx, person)
		if person == holdPerson && verdict.Kind == hold.Served {
			signalServed()
		}
		return verdict
	})
	return source, gate, served
}

// TestACarriedCallCutsAHeldPersonBeforeSlowGrantReads keeps the hold check independent of both
// the connection read and another request's lock on the grant's values.
func TestACarriedCallCutsAHeldPersonBeforeSlowGrantReads(t *testing.T) {
	t.Parallel()
	t.Run("held before the wake", heldBeforeGrantReads)
	t.Run("another call is already reading values", heldDuringAnotherValuesRead)
}

func heldBeforeGrantReads(t *testing.T) {
	clk := fakeClock()
	grants := newStalledGrants(0)
	wake := clk.Now().Add(watchInterval)
	checked, answer := make(chan struct{}), make(chan struct{})
	checkedHold := sync.OnceFunc(func() { close(checked) })
	reply := sync.OnceFunc(func() { close(answer) })
	defer reply()
	gate := hold.New(func(ctx context.Context, person string) hold.Verdict {
		if clk.Now().Before(wake) {
			return hold.Verdict{Kind: hold.Served, Person: person}
		}
		checkedHold()
		select {
		case <-answer:
			return hold.Verdict{Kind: hold.Held, Person: person}
		case <-ctx.Done():
			return hold.Verdict{Kind: hold.Uncheckable, Person: person, Err: ctx.Err()}
		}
	})
	if got := gate.Decide(t.Context(), holdPerson); got.Kind != hold.Served {
		t.Fatalf("before the hold: verdict = %+v, want served", got)
	}
	s := New(Options{Grants: grants, Hold: gate, Clock: clk})
	cuts := heldPersonsCall(t, s, clk)
	clk.AwaitArmedAt(t, "the first watch", wake)
	clk.Set(wake)
	testwait.Receive(t, "the connection read to stall", grants.stalled)
	testwait.Receive(t, "the watch to check the hold concurrently", checked)
	clk.Set(wake.Add(2 * time.Second))
	reply()
	heldBy(t, cuts, wake.Add(watchReadBound))
}

// stalledValueGrants is a fake grant source whose values reads wait until their context ends.
// reading closes as the first begins, and watcher at the third look at the policy's version: a
// request's read takes the first two.
type stalledValueGrants struct {
	*fakeGrants
	reading chan struct{}
	watcher chan struct{}
	checks  atomic.Int32
	once    sync.Once
}

func (g *stalledValueGrants) PolicyVersion() string {
	if g.checks.Add(1) == 3 {
		close(g.watcher)
	}
	return g.fakeGrants.PolicyVersion()
}

func (g *stalledValueGrants) AirlockValues(ctx context.Context, _ string) (map[string]requests.AirlockSecret, string, error) {
	g.once.Do(func() { close(g.reading) })
	<-ctx.Done()
	return nil, "", ctx.Err()
}

func heldDuringAnotherValuesRead(t *testing.T) {
	clk := fakeClock()
	source, gate, served := watchedHold(t)

	grants := &stalledValueGrants{fakeGrants: newFakeGrants(), reading: make(chan struct{}), watcher: make(chan struct{})}
	grants.setConnection(workerPlaceholder, heldConnection())
	s := New(Options{Grants: grants, Hold: gate, Clock: clk})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = s.valuesFor(ctx, heldConnection())
	}()
	defer func() { cancel(); <-done }()
	testwait.Receive(t, "a request's read of the values to stall while it holds their lock", grants.reading)

	wake := clk.Now().Add(watchInterval)
	cuts := heldPersonsCall(t, s, clk)
	clk.AwaitArmedAt(t, "the first watch", wake)
	clk.Set(wake)
	testwait.Receive(t, "that watch to reach the busy values", grants.watcher)
	testwait.Receive(t, "the first watch to see the person served", served)
	source.SetHeld(holdPerson, true)
	clk.Set(wake.Add(watchInterval))
	heldBy(t, cuts, wake.Add(watchInterval+watchReadBound))
}

// watchValueGrants is a fake grant source whose values reads wait for release where they are
// detached, whatever becomes of their context, and else until that ends.
type watchValueGrants struct {
	*fakeGrants
	detached bool
	started  chan struct{}
	release  chan struct{}
	reads    atomic.Int32
}

func (g *watchValueGrants) AirlockValues(ctx context.Context, id string) (map[string]requests.AirlockSecret, string, error) {
	if g.reads.Add(1) == 1 {
		close(g.started)
	}
	if g.detached {
		<-g.release
		return g.fakeGrants.AirlockValues(context.WithoutCancel(ctx), id)
	}
	<-ctx.Done()
	return nil, "", ctx.Err()
}

// TestACarriedCallsOwnValueReadDoesNotDelayTheHoldCut: the watch's own read of the values, which can
// outlast every bound, holds up no later question on the hold, and no second read of the values
// starts beside it.
//
// The control: service-end-watch-waits-for-values, whose watch makes no reading while that one runs.
func TestACarriedCallsOwnValueReadDoesNotDelayTheHoldCut(t *testing.T) {
	for _, row := range []struct {
		name     string
		detached bool
	}{
		{"the read honours its deadline", false},
		{"the read ignores its deadline", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			clk := fakeClock()
			source, gate, served := watchedHold(t)
			grants := &watchValueGrants{fakeGrants: newFakeGrants(), detached: row.detached, started: make(chan struct{}), release: make(chan struct{})}
			defer close(grants.release)
			grants.setConnection(workerPlaceholder, heldConnection())
			s := New(Options{Grants: grants, Hold: gate, Clock: clk})
			wake := clk.Now().Add(watchInterval)
			cuts := heldPersonsCall(t, s, clk)
			clk.AwaitArmedAt(t, "the first watch", wake)
			clk.Set(wake)
			testwait.Receive(t, "the watch's own read of the values to start", grants.started)
			testwait.Receive(t, "the first watch to see the person served", served)
			source.SetHeld(holdPerson, true)
			clk.Set(wake.Add(watchInterval))
			heldBy(t, cuts, wake.Add(watchInterval+watchReadBound))
			if reads := grants.reads.Load(); reads != 1 {
				t.Fatalf("the watch read the values %d times while the first read ran; want that one alone", reads)
			}
		})
	}
}

// TestACarriedCallCutsWhileAnEarlierHoldCheckIsStillRunning requires the watch to start a new
// hold check on schedule even when the previous check has stalled past its deadline.
func TestACarriedCallCutsWhileAnEarlierHoldCheckIsStillRunning(t *testing.T) {
	t.Parallel()
	clk := fakeClock()
	grants := newFakeGrants()
	grants.setConnection(workerPlaceholder, heldConnection())
	started, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	var checks atomic.Int32
	gate := hold.New(func(_ context.Context, person string) hold.Verdict {
		if checks.Add(1) == 1 {
			close(started)
			<-release
			return hold.Verdict{Kind: hold.Served, Person: person}
		}
		return hold.Verdict{Kind: hold.Held, Person: person}
	})
	s := New(Options{Grants: grants, Hold: gate, Clock: clk})
	first := clk.Now().Add(watchInterval)
	cuts := heldPersonsCall(t, s, clk)
	clk.AwaitArmedAt(t, "the first watch", first)
	clk.Set(first)
	testwait.Receive(t, "the first hold check to stall", started)

	next := first.Add(watchInterval)
	clk.AwaitArmedAt(t, "the next watch", next)
	clk.Set(next)
	heldBy(t, cuts, next.Add(watchReadBound))
}

// TestACarriedCallsHoldCheckWhoseCallEndedWritesNoError: the hold check of a watch read for
// carried calls (carryHold) that waits until its context ends, whose last call then ends, leaves
// the calls alone and writes the hold's caller-ended line at INFO, naming the person, and no ERROR
// line.
//
// The control: carryHold writing holdUnreadable at ERROR whatever ended the check's context; the
// row fails naming that line.
func TestACarriedCallsHoldCheckWhoseCallEndedWritesNoError(t *testing.T) {
	t.Parallel()
	gate, started := stalledHold()
	logs := newLogCapture()
	s := New(Options{Grants: newFakeGrants(), Hold: gate, Log: slog.New(logs)})
	watch, end := context.WithCancel(t.Context())
	defer end()
	done := make(chan *cutCall, 1)
	go func() { done <- s.carryHold(watch, holdPerson) }()
	testwait.Receive(t, "the hold check to start", started)
	end()
	if cut := testwait.Receive(t, "the hold check to return", done); cut != nil {
		t.Fatalf("the hold check whose call ended cut it with %+v; want nothing", cut)
	}
	wantOneLine(t, lineOf(t, logs, holdCallerEnded, holdUnreadable), holdCallerEnded, slog.LevelInfo, context.Canceled, "person", holdPerson)
	noErrorLine(t, logs)
}

// TestACarriedCallsHoldCheckPastItsBoundWritesItsError: a watch read for a carried call whose hold
// check outlasts watchReadBound on the proxy's clock returns, leaves the call to the other checks,
// which carry it, and writes holdUnreadable at ERROR, naming the person and the bound's end, and no
// caller-ended line.
//
// The control: readWatched asking the hold on the watch's own context, with no bound; the read
// never returns, and the row fails at the shared wait.
// If this test fails because it is brittle, delete it.
func TestACarriedCallsHoldCheckPastItsBoundWritesItsError(t *testing.T) {
	t.Parallel()
	gate, started := stalledHold()
	grants := newFakeGrants()
	grants.setConnection(workerPlaceholder, heldConnection())
	logs := newLogCapture()
	fake := fakeClock()
	s := New(Options{Grants: grants, Hold: gate, Clock: fake, Log: slog.New(logs)})
	ctx, pass := watchBound(t, fake)
	done := checkInBackground(t, s, ctx, heldConnection())
	testwait.Receive(t, "the hold check to start", started)
	pass()
	if cut := testwait.Receive(t, "the check to return at its bound", done); cut != nil {
		t.Fatalf("the check whose hold check outlasted its bound cut the call with %+v; want nothing", cut)
	}
	wantOneLine(t, lineOf(t, logs, holdCallerEnded, holdUnreadable), holdUnreadable, slog.LevelError, context.DeadlineExceeded, "person", holdPerson)
}

// TestAPlaceholderGrantReadThatFailedWritesItsLineByWhatEndedIt: the read of the grant a
// placeholder left after the swap was minted for takes a bound of its own from the request's
// context it is given, names no grant when it fails, and writes its line at INFO when its caller
// went away first (context.Canceled) and at ERROR when its own bound ended it.
//
// The control: placeholderGrant reading on the context it is given, with no bound of its own; the
// read never returns, and the row fails at the shared wait.
// If this test fails because it is brittle, delete it.
func TestAPlaceholderGrantReadThatFailedWritesItsLineByWhatEndedIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		leftEarly bool
		message   string
		level     slog.Level
		cause     error
	}{
		{"the caller went away", true, placeholderGrantCallerEnded, slog.LevelInfo, context.Canceled},
		{"the read outlasted its bound", false, placeholderGrantFailed, slog.LevelError, context.DeadlineExceeded},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			logs := newLogCapture()
			s := New(Options{Grants: newStalledGrants(0), Log: slog.New(logs)})
			s.grantReadBound = shortBound
			request, leave := context.WithCancel(t.Context())
			defer leave()
			if row.leftEarly {
				leave()
			}
			done := make(chan string, 1)
			go func() { done <- s.placeholderGrant(request, workerPlaceholder) }()
			if grant := testwait.Receive(t, "the read of the placeholder's grant to return", done); grant != "" {
				t.Fatalf("placeholderGrant = %q; want none, since the read failed", grant)
			}
			wantOneLine(t, lineOf(t, logs, placeholderGrantCallerEnded, placeholderGrantFailed), row.message, row.level, row.cause)
		})
	}
}
