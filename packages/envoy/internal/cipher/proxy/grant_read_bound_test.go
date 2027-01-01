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

	"github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/accesscount"
	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/hold"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/roundtrip"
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

// stalledKeeper is the store the hold gate's Dispatch client keeps its answers in
// (projectaccess.Keeper) with its read of a person's last hold answer stalled as stalledGrants
// stalls a read, the first such read closing stalled. It keeps nothing else and reads nothing else.
type stalledKeeper struct {
	stalled chan struct{}
	once    sync.Once
}

func (k *stalledKeeper) PersonStanding(ctx context.Context, _ string) (store.Standing, bool, error) {
	k.once.Do(func() { close(k.stalled) })
	<-ctx.Done()
	return store.Standing{}, false, fmt.Errorf("store: read person_standing: %w", ctx.Err())
}

func (*stalledKeeper) KeepPersonAnswer(context.Context, string, string, *bool, time.Time, *time.Time, int64) error {
	return nil
}

func (*stalledKeeper) AccessCounts(context.Context, []accesscount.Name) (accesscount.Counts, error) {
	return accesscount.Counts{}, nil
}

func (*stalledKeeper) KeptMemberKind(context.Context, string) (store.MemberKind, bool, error) {
	return store.MemberKind{}, false, nil
}

func (*stalledKeeper) KeepProjectStanding(context.Context, string, string, store.ProjectStanding, accesscount.Counts) error {
	return nil
}

func (*stalledKeeper) KeptProjectStanding(context.Context, string, string) (store.ProjectStanding, bool, error) {
	return store.ProjectStanding{}, false, nil
}

// stalledHold is a hold gate whose Dispatch cannot be asked, at an address that refuses every
// connection, so each check of a person reads that person's last answer from a stalledKeeper, the
// one it answers.
func stalledHold(t *testing.T) (*hold.Gate, *stalledKeeper) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("take a port for a Dispatch that refuses: %v", err)
	}
	address := listener.Addr().String()
	listener.Close()
	keeper := &stalledKeeper{stalled: make(chan struct{})}
	client := projectaccess.New("http://"+address, projectaccesstest.StaticAccount("broker"), nil)
	client.Keep(keeper, slog.New(slog.DiscardHandler), nil)
	return hold.New(hold.Config{Access: client, Log: slog.New(slog.DiscardHandler)}), keeper
}

// heldConnection is the rig's grant acting for holdPerson, so each request of it asks the hold.
func heldConnection() requests.AirlockConnection {
	conn := testConnection()
	conn.Policy.Head.ProfileGeneration = 1
	conn.Policy.ChecksProjects = true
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
	// The CONNECT's read and its handshake's answer; the request's own is the one that stalls.
	grants := newStalledGrants(2)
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
	grants := newStalledGrants(2)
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
// context ends - Dispatch cannot be asked, and the person's last answer cannot be read - and whose
// command then closes its connection writes the hold's caller-ended line at INFO, naming the
// person, and no ERROR line, and its answer, 503 HOLD_UNCHECKABLE to nobody, is counted cancelled
// and never failed.
//
// The controls: holdRefusal writing holdUnreadable at ERROR whatever ended the check's context,
// and the row fails naming that line; the proxy's count reading no request context, and the row
// fails naming the answer counted failed.
func TestAHoldCheckWhoseCallerWentAwayWritesNoError(t *testing.T) {
	t.Parallel()
	gate, keeper := stalledHold(t)
	registry := metrics.New()
	r := newRig(t, Options{Hold: gate, Answers: answer.NewAnswers(registry)})
	r.grants.setConnection(workerPlaceholder, heldConnection())
	conn := connectHeld(t, r)
	testwait.Receive(t, "the CONNECT's hold check to start", keeper.stalled)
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
	gate, _ := stalledHold(t)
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
		s.readWatched(ctx, ctx, call.presented, s.carried.begin(s.clock.Now()), holdSubjectOf(grant))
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
	if got.cut.status != http.StatusForbidden || got.cut.code != hold.CodeHeld || got.at.After(deadline) {
		t.Fatalf("the call was ended %s after its deadline with %+v; want 403 %s by it", got.at.Sub(deadline), got.cut, hold.CodeHeld)
	}
}

// servedGate is a hold gate on clk over dispatch, asked through transport, which serves holdPerson
// now, and its client.
func servedGate(t *testing.T, clk *clocktest.Fake, dispatch *projectaccesstest.Server, transport http.RoundTripper, keep func(*projectaccess.Client)) *hold.Gate {
	t.Helper()
	client := projectaccess.New(dispatch.URL, dispatch.Account, &http.Client{Transport: transport})
	client.UseClock(clk.Now)
	keep(client)
	gate := hold.New(hold.Config{Access: client, Now: clk.Now, Clock: clk, AskTimeout: holdAsk})
	if got := gate.Decide(t.Context(), holdPerson); got.Kind != hold.Served {
		t.Fatalf("before the hold: verdict = %+v, want served", got)
	}
	return gate
}

// holdAsk is how long a question of these tests on the hold may take.
const holdAsk = 3 * time.Second

func notKept(*projectaccess.Client) {}

// TestACarriedCallCutsAHeldPersonBeforeSlowGrantReads: the watch asks the hold of a carried call's
// person beside its other reads, so a person whom Dispatch holds loses the call one interval and one
// reading after the broker's answer in memory has run out, while the connection read of that reading
// stalls, and while another request holds the lock of the grant's values.
//
// The controls: service-end-watch-hold-after-connection, the hold asked after the connection read,
// and the first row is never asked; service-end-watch-waits-for-values, the values read before the
// reading ends, and the second row's watch makes no second reading.
func TestACarriedCallCutsAHeldPersonBeforeSlowGrantReads(t *testing.T) {
	t.Parallel()
	t.Run("held before the wake", heldBeforeGrantReads)
	t.Run("another call is already reading values", heldDuringAnotherValuesRead)
}

func heldBeforeGrantReads(t *testing.T) {
	asked := time.Now()
	expires := asked.Add(projectaccess.CacheTTL)
	clk := clocktest.New(asked)
	dispatch := projectaccesstest.NewServer(t, nil, map[string]string{holdPerson: projectaccess.MemberFull})
	askedAgain, releaseAnswer := make(chan struct{}), make(chan struct{})
	gate := servedGate(t, clk, dispatch, roundtrip.Func(func(r *http.Request) (*http.Response, error) {
		if !clk.Now().Before(expires) {
			close(askedAgain)
			select {
			case <-releaseAnswer:
			case <-r.Context().Done():
				return nil, r.Context().Err()
			}
		}
		return http.DefaultTransport.RoundTrip(r)
	}), notKept)
	clk.Set(expires)
	s := New(Options{Grants: newStalledGrants(0), Hold: gate, Clock: clk})
	cuts := heldPersonsCall(t, s, clk)
	wake := expires.Add(watchInterval)
	clk.AwaitArmedAt(t, "the first watch after the answer in memory has run out", wake)
	dispatch.SetHeld(holdPerson, true)
	clk.Set(wake)
	testwait.Receive(t, "the watch to ask whether the person is held", askedAgain)
	clk.Set(wake.Add(2 * time.Second))
	close(releaseAnswer)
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
	asked := time.Now()
	expires := asked.Add(projectaccess.CacheTTL)
	clk := clocktest.New(asked)
	dispatch := projectaccesstest.NewServer(t, nil, map[string]string{holdPerson: projectaccess.MemberFull})
	gate := servedGate(t, clk, dispatch, http.DefaultTransport, notKept)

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

	wake := expires.Add(-time.Millisecond)
	clk.Set(wake.Add(-watchInterval))
	cuts := heldPersonsCall(t, s, clk)
	clk.AwaitArmedAt(t, "the watch just before the answer in memory runs out", wake)
	clk.Set(wake)
	testwait.Receive(t, "that watch to reach the busy values", grants.watcher)

	dispatch.SetHeld(holdPerson, true)
	clk.Set(wake.Add(watchInterval))
	heldBy(t, cuts, expires.Add(watchInterval+watchReadBound))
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
			asked := time.Now()
			expires := asked.Add(projectaccess.CacheTTL)
			clk := clocktest.New(asked)
			dispatch := projectaccesstest.NewServer(t, nil, map[string]string{holdPerson: projectaccess.MemberFull})
			gate := servedGate(t, clk, dispatch, http.DefaultTransport, notKept)
			grants := &watchValueGrants{fakeGrants: newFakeGrants(), detached: row.detached, started: make(chan struct{}), release: make(chan struct{})}
			defer close(grants.release)
			grants.setConnection(workerPlaceholder, heldConnection())
			s := New(Options{Grants: grants, Hold: gate, Clock: clk})
			wake := expires.Add(-time.Millisecond)
			clk.Set(wake.Add(-watchInterval))
			cuts := heldPersonsCall(t, s, clk)
			clk.AwaitArmedAt(t, "the last watch before the answer in memory runs out", wake)
			clk.Set(wake)
			testwait.Receive(t, "the watch's own read of the values to start", grants.started)
			dispatch.SetHeld(holdPerson, true)
			clk.Set(wake.Add(watchInterval))
			heldBy(t, cuts, expires.Add(watchInterval+watchReadBound))
			if reads := grants.reads.Load(); reads != 1 {
				t.Fatalf("the watch read the values %d times while the first read ran; want that one alone", reads)
			}
		})
	}
}

type switchHoldAccess struct {
	armed atomic.Bool
	asked chan struct{}
	reply chan struct{}
}

func (h *switchHoldAccess) Person(ctx context.Context, _ string) (projectaccess.PersonAnswer, error) {
	if !h.armed.CompareAndSwap(true, false) {
		return projectaccess.PersonAnswer{}, nil
	}
	close(h.asked)
	select {
	case <-h.reply:
		return projectaccess.PersonAnswer{Held: true}, nil
	case <-ctx.Done():
		return projectaccess.PersonAnswer{}, ctx.Err()
	}
}

func (*switchHoldAccess) KeptHold(context.Context, string) (projectaccess.KeptStanding, bool, error) {
	return projectaccess.KeptStanding{}, false, nil
}

func TestAnOldHoldDoesNotEndACallTheNewPolicyAllows(t *testing.T) {
	watched, options, registry := carriedOptions()
	access := &switchHoldAccess{asked: make(chan struct{}), reply: make(chan struct{})}
	reply := sync.OnceFunc(func() { close(access.reply) })
	t.Cleanup(reply)
	options.Hold = hold.New(hold.Config{Access: access, Clock: watched.clock, Now: watched.clock.Now})
	watched.setConnection(workerPlaceholder, heldConnection())
	r := newServedRig(t, nil, testRules(), options)
	r.grants = watched.fakeGrants
	stand := newSocketStand(r)
	conn, _ := dialSocket(t, r, workerPlaceholder)
	exchange(t, conn, websocket.TextMessage, "before the switch")
	awaitHeldUnder(t, r.proxy, 1, 1)

	fake := r.fake(t)
	r.watchTick(t)
	awaitWatchesArmed(t, r, fake.Now().Add(watchInterval))
	access.armed.Store(true)
	r.watchTick(t)
	testwait.Receive(t, "the old policy's question of the hold", access.asked)
	started := fake.Now()
	// The next policy's check interval equals the old hold reading's deadline.
	fake.Advance(time.Millisecond)
	watched.mu.Lock()
	watched.checksNoProjects = true
	watched.mu.Unlock()
	watched.activate(testRules())
	awaitHeldUnder(t, r.proxy, 2, 1)

	reply()
	testwait.Until(t, "the old policy's hold reading to end", func() (struct{}, bool) {
		return struct{}{}, readingsEnded(r.proxy, started)
	})
	exchange(t, conn, websocket.TextMessage, "after the old held reply")
	awaitCalls(t, registry, 1)
	if read := stand.read(); len(read) != 2 {
		t.Fatalf("the service read %q; want a message on each side of the switch", read)
	}
}

func TestAPolicySwitchRequiresAnAffirmativeHold(t *testing.T) {
	for _, verdict := range []string{"served", "uncheckable", "broker refused", "no operator"} {
		t.Run(verdict, func(t *testing.T) {
			watched, options, registry := carriedOptions()
			fake := watched.clock
			fake.Set(time.Now())
			dispatch := projectaccesstest.NewServer(t, nil, map[string]string{holdPerson: projectaccess.MemberFull})
			account := dispatch.Account
			switch verdict {
			case "served":
				dispatch.SetNotHeldUntil(holdPerson, fake.Now().Add(time.Hour))
			case "broker refused":
				account = "not-the-broker"
			}
			client := projectaccess.New(dispatch.URL, account, nil)
			client.UseClock(fake.Now)
			options.Hold = hold.New(hold.Config{Access: client, Clock: fake, Now: fake.Now, RequireDeadline: true})
			grant := heldConnection()
			if verdict == "no operator" {
				grant.Operator = ""
			}
			watched.checksNoProjects = true
			watched.setConnection(workerPlaceholder, grant)
			r := newServedRig(t, nil, testRules(), options)
			r.grants = watched.fakeGrants
			stand := newSocketStand(r)
			conn, _ := dialSocket(t, r, workerPlaceholder)
			exchange(t, conn, websocket.TextMessage, "before the switch")
			awaitHeldUnder(t, r.proxy, 1, 1)
			awaitCalls(t, registry, 1)
			if dispatch.Calls() != 0 || watched.valueReads(testGrantID) == 0 {
				t.Fatal("the call under the old policy must carry a grant value without asking Dispatch")
			}
			by := fake.Now().Add(decideWithin)
			retry := fake.Now().Add(decideRetry)
			watched.mu.Lock()
			watched.checksNoProjects = false
			watched.mu.Unlock()
			watched.activate(testRules())

			if verdict == "served" || verdict == "no operator" {
				awaitHeldUnder(t, r.proxy, 2, 1)
				asked := dispatch.Calls() != 0
				if asked != (verdict == "served") || watched.checkReads(testGrantID) != 1 {
					t.Fatalf("the switch asked Dispatch = %t and checked releases %d times for %q", asked, watched.checkReads(testGrantID), verdict)
				}
				fake.Set(by)
				exchange(t, conn, websocket.TextMessage, "past the old policy's cutoff")
				return
			}
			moved := testwait.Until(t, "the switch to move the call or arm its retry", func() (bool, bool) {
				w := r.proxy.carried
				w.mu.Lock()
				moved := w.policies[policyKey{generation: 2}] != nil
				w.mu.Unlock()
				return moved, moved || armedAt(fake, retry) > 0
			})
			if moved {
				t.Fatalf("the call left its cutoff without an affirmative hold answer under the new policy after %d release checks", watched.checkReads(testGrantID))
			}
			if dispatch.Calls() == 0 {
				t.Fatal("the new policy never checked the operator's hold")
			}
			fake.Set(by.Add(-time.Millisecond))
			exchange(t, conn, websocket.TextMessage, "while the hold is undecided")
			fake.Set(by)
			socketEnds(t, conn, stand)
			if ended := r.logs.joins(); len(ended) != 1 || ended[0].fields["reason"] != undecidedInTime.why {
				t.Fatalf("the call ended with %v; want one undecided policy disposition", ended)
			}
		})
	}
}

// TestACarriedCallCutsForATimelyReplyToAnOlderAsk: somebody else's question on the person is on its
// way to Dispatch when the watch wakes. The watch goes by the broker's kept answer meanwhile, and ends
// the call at its next reading by the reply, which it finds without a question of its own, also where
// the reply came too late for the one who asked. Without a reply, nothing ends the call.
//
// The control: an interval of thirteen seconds, whose next reading comes after the call's deadline.
func TestACarriedCallCutsForATimelyReplyToAnOlderAsk(t *testing.T) {
	t.Run("timely held reply", func(t *testing.T) { carriedCallWithOlderAsk(t, holdAsk-100*time.Millisecond) })
	t.Run("no reply by the older ask's deadline", func(t *testing.T) { carriedCallWithOlderAsk(t, 0) })
	t.Run("a late held reply is saved for the next check", func(t *testing.T) { carriedCallWithOlderAsk(t, holdAsk+time.Second) })
}

// carriedCallWithOlderAsk is one row: the older question is asked at R+54.3s, the watch wakes at
// R+56.49s, and the reply, where replyAfter is not 0, comes replyAfter after the question.
func carriedCallWithOlderAsk(t *testing.T, replyAfter time.Duration) {
	t.Helper()
	refresh := time.Now()
	start := refresh.Add(54*time.Second + 300*time.Millisecond)
	wake := refresh.Add(56*time.Second + 490*time.Millisecond)
	clk := clocktest.New(refresh.Add(15*time.Second - time.Millisecond))

	dispatch := projectaccesstest.NewServer(t, nil, map[string]string{holdPerson: projectaccess.MemberFull})
	asked, release := make(chan struct{}), make(chan struct{})
	reply := sync.OnceFunc(func() { close(release) })
	defer reply()
	var asks atomic.Int32
	st := storetest.Open(t)
	gate := servedGate(t, clk, dispatch, roundtrip.Func(func(r *http.Request) (*http.Response, error) {
		if asks.Add(1) == 2 {
			close(asked)
			select {
			case <-release:
				if replyAfter == 0 {
					return nil, context.DeadlineExceeded
				}
			case <-r.Context().Done():
				return nil, r.Context().Err()
			}
		}
		return http.DefaultTransport.RoundTrip(r)
	}), func(client *projectaccess.Client) { client.Keep(st, slog.New(slog.DiscardHandler), nil) })
	testwait.Until(t, "the not-held answer to be kept", func() (struct{}, bool) {
		kept, found, err := st.PersonStanding(t.Context(), holdPerson)
		if err != nil {
			t.Fatal(err)
		}
		return struct{}{}, found && !kept.Held
	})

	clk.Set(wake.Add(-watchInterval))
	grants := newFakeGrants()
	grants.setConnection(workerPlaceholder, heldConnection())
	s := New(Options{Grants: grants, Hold: gate, Clock: newGrantWatchClock(clk)})
	cuts := heldPersonsCall(t, s, clk)
	clk.AwaitArmedAt(t, "the watch at R+56.49s", wake)
	clk.Set(start)
	first := make(chan hold.Verdict, 1)
	go func() { first <- gate.Decide(t.Context(), holdPerson) }()
	testwait.Receive(t, "the older question to reach Dispatch", asked)

	clk.Set(wake)
	next := wake.Add(watchInterval)
	clk.AwaitArmedAt(t, "the watch to arm its next reading", next)
	if replyAfter == 0 || replyAfter > holdAsk {
		clk.Set(start.Add(holdAsk))
		if got := testwait.Receive(t, "the older question to fall back to the kept answer", first); got.Kind != hold.Served {
			t.Fatalf("the unanswered question gave %+v; want the kept answer, served", got)
		}
	}
	if replyAfter == 0 {
		clk.Set(next)
		testwait.Until(t, "the readings without a reply to end", func() (struct{}, bool) {
			return struct{}{}, watchHasRead(s, testGrantID, clk)
		})
		select {
		case got := <-cuts:
			t.Fatalf("the watch ended the call on a question without a reply: %+v", got.cut)
		default:
		}
		return
	}
	clk.Set(start.Add(replyAfter))
	dispatch.SetHeld(holdPerson, true)
	reply()
	testwait.Until(t, "the held reply to be kept", func() (struct{}, bool) {
		kept, found, err := st.PersonStanding(t.Context(), holdPerson)
		if err != nil {
			t.Fatal(err)
		}
		return struct{}{}, found && kept.Held
	})
	if replyAfter < holdAsk {
		if got := testwait.Receive(t, "the older question to take its reply", first); got.Kind != hold.Held {
			t.Fatalf("the older question gave %+v; want held, by the reply that came in its time", got)
		}
	}
	clk.Set(next)
	heldBy(t, cuts, refresh.Add(61*time.Second))
	if n := asks.Load(); n != 2 {
		t.Fatalf("Dispatch was asked %d times; want the first question and the older one alone", n)
	}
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
	gate, keeper := stalledHold(t)
	logs := newLogCapture()
	s := New(Options{Grants: newFakeGrants(), Hold: gate, Log: slog.New(logs)})
	watch, end := context.WithCancel(t.Context())
	defer end()
	done := make(chan *cutCall, 1)
	go func() {
		_, cut := s.carryHold(watch, holdPerson)
		done <- cut
	}()
	testwait.Receive(t, "the hold check to start", keeper.stalled)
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
	gate, keeper := stalledHold(t)
	grants := newFakeGrants()
	grants.setConnection(workerPlaceholder, heldConnection())
	logs := newLogCapture()
	fake := fakeClock()
	s := New(Options{Grants: grants, Hold: gate, Clock: fake, Log: slog.New(logs)})
	ctx, pass := watchBound(t, fake)
	done := checkInBackground(t, s, ctx, heldConnection())
	testwait.Receive(t, "the hold check to start", keeper.stalled)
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
