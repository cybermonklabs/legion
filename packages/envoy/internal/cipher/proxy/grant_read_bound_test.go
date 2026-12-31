package proxy

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/accesscount"
	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/hold"
	"github.com/sjawhar/envoy/internal/cipher/placeholder"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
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

func (*stalledKeeper) KeepPersonAnswer(context.Context, string, string, time.Time, *bool, time.Time, *time.Time, int64) (bool, error) {
	return false, nil
}

func (*stalledKeeper) ForgetMemberKind(context.Context, string, int64) error {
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

// rigCarriedCall is the connection and the pair of a call the proxy carries for the rig's grant.
func rigCarriedCall(grant requests.AirlockConnection) (connInfo, pair) {
	return connInfo{password: workerPlaceholder, grant: grant}, pair{name: workerName, slot: requests.SlotValue}
}

// checkInBackground runs one watch read of the rig's grant for a call it carries, and that call's
// check against the reading, on a goroutine of its own, as a grant's watch does (watchGrant), and
// answers the channel the check's answer arrives on. watch is the context of the grant's watch,
// which the end of the grant's last call ends.
func checkInBackground(s *Server, watch context.Context, grant requests.AirlockConnection) <-chan *cutCall {
	done := make(chan *cutCall, 1)
	info, chosen := rigCarriedCall(grant)
	go func() {
		reading := s.readCarried(watch, info.password, grant.Operator, true)
		done <- s.carryRefusal(s.clock.Now(), info, chosen, reading, reading)
	}()
	return done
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
	done := checkInBackground(s, watch, testConnection())
	testwait.Receive(t, "the check's connection read to start", grants.stalled)
	end()
	if cut := testwait.Receive(t, "the check to return", done); cut != nil {
		t.Fatalf("the check whose call ended cut it with %+v; want nothing", cut)
	}
	wantOneLine(t, lineOf(t, logs, grantReadCallerEnded, grantReadFailed), grantReadCallerEnded, slog.LevelInfo, context.Canceled, "read", "connection")
	noErrorLine(t, logs)
}

// TestACarriedCallsCheckPastItsBoundWritesItsError: a watch read for a carried call whose
// connection read outlasts the read's own bound returns, though the watch goes on, ends nothing,
// and writes the read's ERROR line, naming the read and the bound's end, and no caller-ended line.
//
// The control: readCarried reading on the watch's own context, with no bound; the read never
// returns, and the row fails at the shared wait.
// If this test fails because it is brittle, delete it.
func TestACarriedCallsCheckPastItsBoundWritesItsError(t *testing.T) {
	t.Parallel()
	grants := newStalledGrants(0)
	logs := newLogCapture()
	s := New(Options{Grants: grants, Log: slog.New(logs)})
	s.grantReadBound = shortBound
	if cut := testwait.Receive(t, "the check to return at its bound", checkInBackground(s, t.Context(), testConnection())); cut != nil {
		t.Fatalf("the check whose read outlasted its bound cut the call with %+v; want nothing", cut)
	}
	wantOneLine(t, lineOf(t, logs, grantReadCallerEnded, grantReadFailed), grantReadFailed, slog.LevelError, context.DeadlineExceeded, "read", "connection")
}

func TestACarriedCallCutsAHeldPersonBeforeSlowGrantReads(t *testing.T) {
	t.Parallel()
	t.Run("held before the wake", heldBeforeGrantReads)
	t.Run("another call is already reading values", heldDuringAnotherValuesRead)
}

func heldBeforeGrantReads(t *testing.T) {
	refresh := time.Now()
	asked := refresh.Add(15*time.Second - time.Millisecond)
	expires := asked.Add(projectaccess.CacheTTL)
	deadline := expires.Add(watchInterval)
	clk := clocktest.New(asked)
	dispatch := projectaccesstest.NewServer(t, nil, map[string]string{holdPerson: projectaccess.MemberFull})
	askedAgain, releaseAnswer := make(chan struct{}), make(chan struct{})
	httpClient := &http.Client{Transport: conditionalRoundTrip(func(r *http.Request) (*http.Response, error) {
		if !clk.Now().Before(expires) {
			close(askedAgain)
			select {
			case <-releaseAnswer:
			case <-r.Context().Done():
				return nil, r.Context().Err()
			}
		}
		return http.DefaultTransport.RoundTrip(r)
	})}
	client := projectaccess.New(dispatch.URL, dispatch.Account, httpClient)
	client.UseClock(clk.Now)
	gate := hold.New(hold.Config{Access: client, Now: clk.Now, Clock: clk})
	if got := gate.Decide(t.Context(), holdPerson); got.Kind != hold.Served {
		t.Fatalf("before the hold: verdict = %v, want served", got.Kind)
	}
	clk.Set(expires)
	grants := newStalledGrants(0)
	s := New(Options{Grants: grants, Hold: gate, Clock: clk})
	grant := heldConnection()
	info, chosen := rigCarriedCall(grant)
	cuts := make(chan *cutCall, 1)
	call := s.watchCarried(grant, info, httptest.NewRequest(http.MethodGet, "https://"+boundHost, nil), chosen, "test", cutMessage, func(cut *cutCall) {
		cuts <- cut
	})
	defer s.leaveCarried(call)
	wake := clk.AwaitArmed(t, "the first watch after the cached answer expires", 1)[0]
	if wake.After(deadline) {
		t.Fatalf("the watch first wakes at R+%s, past the cut's deadline", wake.Sub(refresh))
	}
	dispatch.SetHeld(holdPerson, true)
	clk.Set(wake)
	select {
	case <-grants.stalled:
		t.Fatal("the wake started a 25-second grant read before cutting the held call at R+60")
	case <-askedAgain:
	case <-testwait.Context(t).Done():
		t.Fatal("the wake did not ask whether the person was held")
	}
	clk.Set(wake.Add(hold.AskTimeout - time.Millisecond))
	close(releaseAnswer)
	select {
	case <-grants.stalled:
		t.Fatal("the wake started a grant read even though Dispatch answered held")
	case cut := <-cuts:
		if cut.status != http.StatusForbidden || cut.code != hold.CodeHeld || clk.Now().After(deadline) {
			t.Fatalf("cut at R+%s: %+v; want 403 %s by R+60s", clk.Now().Sub(refresh), cut, hold.CodeHeld)
		}
	case <-testwait.Context(t).Done():
		t.Fatal("the held call was not cut after the hold answer")
	}
}

type stalledValueGrants struct {
	*fakeGrants
	reading chan struct{}
	watcher chan struct{}
	checks  atomic.Int32
	once    sync.Once
}

func (g *stalledValueGrants) PolicyVersion() string {
	if g.checks.Add(1) == 2 {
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
	deadline := expires.Add(watchInterval)
	clk := clocktest.New(asked)
	dispatch := projectaccesstest.NewServer(t, nil, map[string]string{holdPerson: projectaccess.MemberFull})
	client := projectaccess.New(dispatch.URL, dispatch.Account, nil)
	client.UseClock(clk.Now)
	gate := hold.New(hold.Config{Access: client, Now: clk.Now, Clock: clk})
	if got := gate.Decide(t.Context(), holdPerson); got.Kind != hold.Served {
		t.Fatalf("before the hold: verdict = %v, want served", got.Kind)
	}

	grants := &stalledValueGrants{fakeGrants: newFakeGrants(), reading: make(chan struct{}), watcher: make(chan struct{})}
	grant := heldConnection()
	grants.setConnection(workerPlaceholder, grant)
	s := New(Options{Grants: grants, Hold: gate, Clock: clk})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = s.valuesFor(ctx, grant)
	}()
	defer func() { cancel(); <-done }()
	testwait.Receive(t, "a request's value refresh to stall while it holds the lock", (<-chan struct{})(grants.reading))

	interval := watchInterval - hold.DecisionBudget
	firstWake := expires.Add(-time.Millisecond)
	clk.Set(firstWake.Add(-interval))
	info, chosen := rigCarriedCall(grant)
	cuts := make(chan *cutCall, 1)
	call := s.watchCarried(grant, info, httptest.NewRequest(http.MethodGet, "https://"+boundHost, nil), chosen, "test", cutMessage, func(cut *cutCall) {
		cuts <- cut
	})
	defer s.leaveCarried(call)
	clk.AwaitArmedAt(t, "the watch just before the not-held answer expires", firstWake)
	clk.Set(firstWake)
	testwait.Receive(t, "the first watch to reach the busy value refresh", (<-chan struct{})(grants.watcher))

	dispatch.SetHeld(holdPerson, true)
	clk.Set(firstWake.Add(interval))
	select {
	case cut := <-cuts:
		if cut.status != http.StatusForbidden || cut.code != hold.CodeHeld || clk.Now().After(deadline) {
			t.Fatalf("cut %v at %s after cache expiry; want 403 %s within %s", cut, clk.Now().Sub(expires), hold.CodeHeld, watchInterval)
		}
	case <-testwait.Context(t).Done():
		t.Fatal("another call's value refresh blocked the next hold check past the cut deadline")
	}
}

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

func TestACarriedCallsOwnValueReadDoesNotDelayTheHoldCut(t *testing.T) {
	for _, row := range []struct {
		name     string
		detached bool
	}{
		{"read honours deadline", false},
		{"read ignores deadline", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			asked := time.Now()
			expires := asked.Add(projectaccess.CacheTTL)
			deadline := expires.Add(watchInterval)
			clk := clocktest.New(asked)
			dispatch := projectaccesstest.NewServer(t, nil, map[string]string{holdPerson: projectaccess.MemberFull})
			client := projectaccess.New(dispatch.URL, dispatch.Account, nil)
			client.UseClock(clk.Now)
			gate := hold.New(hold.Config{Access: client, Now: clk.Now, Clock: clk})
			if got := gate.Decide(t.Context(), holdPerson); got.Kind != hold.Served {
				t.Fatalf("before the hold: verdict = %v, want served", got.Kind)
			}
			grants := &watchValueGrants{fakeGrants: newFakeGrants(), detached: row.detached, started: make(chan struct{}), release: make(chan struct{})}
			release := sync.OnceFunc(func() { close(grants.release) })
			defer release()
			grant := heldConnection()
			grants.setConnection(workerPlaceholder, grant)
			s := New(Options{Grants: grants, Hold: gate, Clock: clk})
			interval := watchInterval - hold.DecisionBudget
			lastServedWake := expires.Add(-time.Millisecond)
			clk.Set(lastServedWake.Add(-interval))
			info, chosen := rigCarriedCall(grant)
			type decision struct {
				cut *cutCall
				at  time.Time
			}
			cuts := make(chan decision, 1)
			call := s.watchCarried(grant, info, httptest.NewRequest(http.MethodGet, "https://"+boundHost, nil), chosen, "test", cutMessage, func(cut *cutCall) {
				cuts <- decision{cut, clk.Now()}
			})
			defer s.leaveCarried(call)
			clk.AwaitArmedAt(t, "the last wake before the not-held answer expires", lastServedWake)
			clk.Set(lastServedWake)
			testwait.Receive(t, "the watch's own grant value read to start", (<-chan struct{})(grants.started))
			dispatch.SetHeld(holdPerson, true)
			clk.Set(lastServedWake.Add(interval))
			select {
			case got := <-cuts:
				if got.cut.code != hold.CodeHeld || got.at.After(deadline) || grants.reads.Load() != 1 {
					t.Fatalf("cut %+v at expires+%s after %d value reads, want one read and %s by expires+%s",
						got.cut, got.at.Sub(expires), grants.reads.Load(), hold.CodeHeld, watchInterval)
				}
				t.Logf("cut %s at expires+%s", got.cut.code, got.at.Sub(expires))
			case <-time.After(2 * time.Second):
				clk.Set(lastServedWake.Add(25 * time.Second))
				release()
				got := testwait.Receive(t, "the cut after releasing the read", (<-chan decision)(cuts))
				t.Fatalf("no cut while the value read was in progress; got %s at expires+%s, want by expires+%s",
					got.cut.code, got.at.Sub(expires), watchInterval)
			}
		})
	}
}

func TestACarriedCallCutsForATimelyReplyToAnOlderAsk(t *testing.T) {
	t.Run("timely held reply", func(t *testing.T) { carriedCallWithOlderAsk(t, hold.AskTimeout-100*time.Millisecond) })
	t.Run("no reply at the original ask deadline", func(t *testing.T) { carriedCallWithOlderAsk(t, 0) })
	t.Run("a late held reply is saved for the next check", func(t *testing.T) { carriedCallWithOlderAsk(t, hold.AskTimeout+time.Second) })
}

func carriedCallWithOlderAsk(t *testing.T, replyAfter time.Duration) {
	t.Helper()
	refresh := time.Now()
	start := refresh.Add(54*time.Second + 300*time.Millisecond)
	wake := refresh.Add(56*time.Second + 490*time.Millisecond)
	reply := start.Add(replyAfter)
	askDeadline := start.Add(hold.AskTimeout)
	nextWake := wake.Add(watchInterval - hold.DecisionBudget)
	clk := clocktest.New(refresh.Add(15*time.Second - time.Millisecond))

	dispatch := projectaccesstest.NewServer(t, nil, map[string]string{holdPerson: projectaccess.MemberFull})
	asked, release := make(chan struct{}), make(chan struct{})
	answer := sync.OnceFunc(func() { close(release) })
	defer answer()
	var asks atomic.Int32
	httpClient := &http.Client{Transport: conditionalRoundTrip(func(r *http.Request) (*http.Response, error) {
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
	})}
	client := projectaccess.New(dispatch.URL, dispatch.Account, httpClient)
	client.UseClock(clk.Now)
	st := storetest.Open(t)
	client.Keep(st, slog.New(slog.DiscardHandler), nil)
	gate := hold.New(hold.Config{Access: client, Now: clk.Now, Clock: clk})
	if got := gate.Decide(t.Context(), holdPerson); got.Kind != hold.Served {
		t.Fatalf("the last saved answer before the watch: %+v, want served", got)
	}
	if kept, found, err := client.KeptHold(t.Context(), holdPerson); err != nil || !found || kept.Held {
		t.Fatalf("saved fallback = %+v, found %t, error %v; want not held", kept, found, err)
	}

	clk.Set(wake.Add(-(watchInterval - hold.DecisionBudget)))
	grants := newStalledGrants(0)
	s := New(Options{Grants: grants, Hold: gate, Clock: clk})
	grant := heldConnection()
	info, chosen := rigCarriedCall(grant)
	type decision struct {
		code string
		at   time.Time
	}
	cuts := make(chan decision, 1)
	call := s.watchCarried(grant, info, httptest.NewRequest(http.MethodGet, "https://"+boundHost, nil), chosen, "test", cutMessage, func(cut *cutCall) {
		cuts <- decision{cut.code, clk.Now()}
	})
	defer s.leaveCarried(call)
	clk.AwaitArmedAt(t, "the airlock's wake at R+56.49s", wake)
	clk.Set(start)
	first := make(chan hold.Verdict, 1)
	go func() { first <- gate.Decide(t.Context(), holdPerson) }()
	testwait.Receive(t, "the older ask to reach Dispatch at R+54.3s", (<-chan struct{})(asked))

	clk.Set(wake)
	timers := clk.AwaitArmedWhere(t, "the watch to join the original ask or fall back and start a grant read", func(armed []time.Time) bool {
		return deadlinesAt(armed, askDeadline) >= 2 || deadlinesAt(armed, nextWake) >= 2
	})
	fellBack := deadlinesAt(timers, nextWake) >= 2
	if replyAfter == 0 || reply.After(askDeadline) {
		if fellBack {
			t.Fatal("the watch fell back before the original ask deadline")
		}
		clk.Set(askDeadline)
		testwait.Receive(t, "the grant read when the original ask's deadline ends", (<-chan struct{})(grants.stalled))
		if got := testwait.Receive(t, "the original ask to return on its saved answer", (<-chan hold.Verdict)(first)); got.Kind != hold.Served || asks.Load() != 2 {
			t.Fatalf("the unanswered flight gave %+v after %d asks, want the saved not-held answer and one fresh ask", got, asks.Load())
		}
		t.Logf("the unanswered flight stopped delaying the watch at R+%s", clk.Now().Sub(refresh))
		if replyAfter == 0 {
			return
		}
		select {
		case got := <-cuts:
			t.Fatalf("the watch cut on an unanswered question: %+v", got)
		default:
		}
		clk.Set(reply)
		dispatch.SetHeld(holdPerson, true)
		answer()
		testwait.Until(t, "the late held reply to be saved", func() (struct{}, bool) {
			kept, found, err := st.PersonStanding(t.Context(), holdPerson)
			if err != nil {
				t.Fatal(err)
			}
			return struct{}{}, found && kept.Held
		})
		clk.Set(nextWake)
		got := testwait.Receive(t, "the next watch to cut on the saved late reply", (<-chan decision)(cuts))
		if got.code != hold.CodeHeld || !got.at.Equal(nextWake) || asks.Load() != 2 {
			t.Fatalf("the next watch cut with %s at R+%s after %d asks; want %s at R+%s with only the warm ask and the original question",
				got.code, got.at.Sub(refresh), asks.Load(), hold.CodeHeld, nextWake.Sub(refresh))
		}
		t.Logf("saved the held reply at ask+%s; the next watch cut with %s after %d asks (warm and original)", replyAfter, got.code, asks.Load())
		return
	}
	if fellBack {
		testwait.Receive(t, "the grant read after falling back to the saved answer", (<-chan struct{})(grants.stalled))
	}
	clk.Set(reply)
	dispatch.SetHeld(holdPerson, true)
	answer()
	if got := testwait.Receive(t, "the original ask's held reply", (<-chan hold.Verdict)(first)); got.Kind != hold.Held {
		t.Fatalf("the original ask got %+v at R+%s, want held before its ask deadline", got, clk.Now().Sub(refresh))
	}
	if fellBack {
		clk.Set(nextWake)
	}
	got := testwait.Receive(t, "the carried call's cut", (<-chan decision)(cuts))
	if got.code != hold.CodeHeld || got.at.After(refresh.Add(60*time.Second)) || asks.Load() != 2 {
		t.Fatalf("the watch cut with %s at R+%s after %d asks; want %s by R+60s using the one fresh ask",
			got.code, got.at.Sub(refresh), asks.Load(), hold.CodeHeld)
	}
	t.Logf("the watch cut with %s at R+%s", got.code, got.at.Sub(refresh))
}

func deadlinesAt(armed []time.Time, at time.Time) int {
	count := 0
	for _, deadline := range armed {
		if deadline.Equal(at) {
			count++
		}
	}
	return count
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
	go func() { done <- s.carryHold(watch, holdPerson) }()
	testwait.Receive(t, "the hold check to start", keeper.stalled)
	end()
	if cut := testwait.Receive(t, "the hold check to return", done); cut != nil {
		t.Fatalf("the hold check whose call ended cut it with %+v; want nothing", cut)
	}
	wantOneLine(t, lineOf(t, logs, holdCallerEnded, holdUnreadable), holdCallerEnded, slog.LevelInfo, context.Canceled, "person", holdPerson)
	noErrorLine(t, logs)
}

// TestACarriedCallsHoldCheckPastItsBoundWritesItsError: a watch's hold check for a carried call
// (watchHold) that outlasts its own bound, hold.DecisionBudget, returns, leaves the call to the
// checks after it, which carry it, and writes holdUnreadable at ERROR, naming the person and the
// bound's end, and no caller-ended line.
//
// The control: watchHold asking the hold on the watch's own context, with no bound; no bound is
// armed, and the row fails at the shared wait.
// If this test fails because it is brittle, delete it.
func TestACarriedCallsHoldCheckPastItsBoundWritesItsError(t *testing.T) {
	t.Parallel()
	gate, keeper := stalledHold(t)
	logs := newLogCapture()
	clk := clocktest.New(time.Now())
	s := New(Options{Hold: gate, Log: slog.New(logs), Clock: clk})
	done := make(chan *cutCall, 1)
	go func() { done <- s.watchHold(t.Context(), holdPerson) }()
	clk.AwaitArmedAt(t, "the bound of the hold check", clk.Now().Add(hold.DecisionBudget))
	testwait.Receive(t, "the hold check to reach the kept answer", (<-chan struct{})(keeper.stalled))
	clk.Advance(hold.DecisionBudget)
	if cut := testwait.Receive(t, "the hold check to return at its bound", (<-chan *cutCall)(done)); cut != nil {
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

// TestAHoldCutEndsTheLookupsItsCallWaitsOn: a call the proxy carries joins the watch before the
// proxy asks anything for it, so a hold the watch reads ends what the call waits on as well as the
// call: GitHub's owner lookup of the repository id a bound App's call names (bindGitHubAccount),
// and the exchange of the grant's federated token for the access token of a placeholder this pod
// holds no token of (azureAccess). In each row the stand-in endpoint holds the proxy's request open
// until that request's context ends; Dispatch then holds ada, and the gate's clock moves past its
// cache. The endpoint's side of the request ends within cutWait, the watch interval being
// watchFast; the watch logs one cut of the call, 403 in the gate's words; and the command is
// answered 403 MEMBERSHIP_HELD.
//
// The call is a GET on an HTTP/2 stream in both runs of the suite. On HTTP/1.1 the cut's read
// deadline in the past (commandSide.stop) ends net/http's background read of the connection, which
// a request with no body starts before its handler, and that end cancels the request's own
// context: a question asked on that context ends with the cut all the same, and the row cannot
// tell the two contexts apart. On an HTTP/2 stream the deadline ends that stream's body alone, and
// the request's own context lasts until the handler returns or the command ends the stream.
//
// The control: serveBound asking either question on the request's own context (r.Context()) and
// not on the call's (carried); the endpoint's side outlives the cut, and that row fails naming it.
// If this test fails because it is brittle, delete it.
func TestAHoldCutEndsTheLookupsItsCallWaitsOn(t *testing.T) {
	// heldOpen answers path at r's stand-in endpoint by holding the proxy's request open until its
	// context ends, and every other path by otherwise. reached receives once that request has
	// arrived, and ended its context's error once that context has ended. When the row ends, a
	// request still held is let go, answered 503, so the proxy's handler returns before the rig
	// shuts down.
	heldOpen := func(t *testing.T, r *rig, path string, otherwise proxyrulestest.Answer) (reached <-chan struct{}, ended <-chan error) {
		arrived, gone, release := make(chan struct{}, 1), make(chan error, 1), make(chan struct{})
		t.Cleanup(func() { close(release) })
		r.answerWith(func(w http.ResponseWriter, request *http.Request, seen proxyrulestest.Request) bool {
			if seen.Path != path {
				return otherwise(w, request, seen)
			}
			select {
			case arrived <- struct{}{}:
			default:
			}
			select {
			case <-request.Context().Done():
				select {
				case gone <- request.Context().Err():
				default:
				}
			case <-release:
				w.WriteHeader(http.StatusServiceUnavailable)
			}
			return true
		})
		return arrived, gone
	}
	for _, row := range []struct {
		name string
		// start builds the row's rig on o, its grant acting for holdPerson and its client speaking
		// HTTP/2, and starts the call that waits on the question: reached and ended are heldOpen's
		// for the question's endpoint, and done is the call's outcome.
		start func(t *testing.T, o Options) (r *rig, reached <-chan struct{}, ended <-chan error, done <-chan called)
	}{
		{"the GitHub owner lookup", func(t *testing.T, o Options) (*rig, <-chan struct{}, <-chan error, <-chan called) {
			rr := newRoutedRigWith(t, newFakeGrants(), o, routedStand(), appGrant(routedApp, "acme"))
			rr.protocol = protocolH2
			conn := rr.grants.connections[rr.password]
			conn.Operator = holdPerson
			rr.grants.setConnection(rr.password, conn)
			// The call names acme/a by its id, 101, alone, so the proxy asks GitHub whose it is.
			reached, ended := heldOpen(t, rr.rig, "/repositories/101", rr.stand.Answer)
			done := rr.callInBackground(rr.client(rr.password), http.MethodGet, "https://"+boundHost+"/repositories/101/issues", "",
				"Authorization", "token "+rr.holder(routedApp, "acme"))
			return rr.rig, reached, ended, done
		}},
		{"the Azure token exchange", func(t *testing.T, o Options) (*rig, <-chan struct{}, <-chan error, <-chan called) {
			r, stand := newAzureRig(t, o)
			r.protocol = protocolH2
			// The placeholder of an access slot whose token this pod holds none of, as a second
			// pod's: the pod exchanges the federated token for it at the slot's endpoint.
			slot := azureAccessSlot(azureExchange{Endpoint: "https://" + boundHost + azureTokenPath, Scope: azureScope, ClientID: azureClientID})
			access := placeholder.Prefix + "azureAccessazureAccessazureAcc01"
			conn := r.grants.connections[azureFederatedPlaceholder]
			conn.Operator = holdPerson
			conn.Names[azureName].Slots[slot] = access
			r.grants.setConnection(azureFederatedPlaceholder, conn)
			reached, ended := heldOpen(t, r, azureTokenPath, stand.Answer)
			done := r.callInBackground(r.client(azureFederatedPlaceholder), http.MethodGet, "https://"+boundHost+"/v1/subscriptions", "",
				"Authorization", "Bearer "+access)
			return r, reached, ended, done
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			clock := &testClock{now: time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)}
			dispatch := projectaccesstest.NewServer(t, nil, map[string]string{holdPerson: projectaccess.MemberFull})
			client := projectaccess.New(dispatch.URL, dispatch.Account, nil)
			client.UseClock(clock.read)
			gate := hold.New(hold.Config{Access: client, Log: slog.New(slog.DiscardHandler), Now: clock.read})
			r, reached, ended, done := row.start(t, Options{Hold: gate, Watch: watchFast})
			cutsOfTheCall := func() []logLine {
				var naming []logLine
				for _, line := range r.logs.cuts() {
					if line.fields["grant"] == testGrantID {
						naming = append(naming, line)
					}
				}
				return naming
			}

			testwait.Receive(t, row.name+" to reach its endpoint", reached)
			select {
			case err := <-ended:
				t.Fatalf("%s ended at its endpoint before ada was held (%v); want it held open", row.name, err)
			default:
			}
			dispatch.SetHeld(holdPerson, true)
			clock.set(clock.read().Add(projectaccess.CacheTTL + time.Second))
			if _, gone := testwait.Within(ended, cutWait); !gone {
				if len(cutsOfTheCall()) == 0 {
					t.Fatalf("the watch did not cut ada's call within %v of her hold, the watch interval being %v, and %s is still open at its endpoint", cutWait, watchFast, row.name)
				}
				t.Fatalf("the watch cut ada's call, and %s was still open at its endpoint %v after her hold, the watch interval being %v: it is not asked on the call's context, which the cut ends", row.name, cutWait, watchFast)
			}

			cuts := testwait.Until(t, "the watch's line of the cut of ada's call", func() ([]logLine, bool) {
				lines := cutsOfTheCall()
				return lines, len(lines) > 0
			})
			if len(cuts) != 1 || cuts[0].fields["status"] != int64(http.StatusForbidden) || cuts[0].fields["reason"] != adaHeld {
				t.Fatalf("the watch logged the cuts %s of ada's call; want one, 403 in the gate's words", describe(cuts))
			}
			got := testwait.Receive(t, "the command's answer to its cut call", done)
			if got.err != nil {
				t.Fatalf("the cut call: %v; want its refusal", got.err)
			}
			answered := answeredBy(got.answer, got.body)
			if want := "airlock: " + adaHeld + " (answer " + answered.id() + ")\n"; answered.status != http.StatusForbidden || answered.header.Get(codeHeader) != hold.CodeHeld || answered.body != want {
				t.Fatalf("the cut call was answered %d %s %q; want 403 %s %q", answered.status, answered.header.Get(codeHeader), answered.body, hold.CodeHeld, want)
			}
			if records := linesNaming(r.logs.refusals(), answered.id()); len(records) != 1 || records[0].fields["code"] != hold.CodeHeld {
				t.Fatalf("the cut call wrote the refusal records %s; want one coded %s", describe(records), hold.CodeHeld)
			}
		})
	}
}
