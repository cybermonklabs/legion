package accesslog

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

var testMinute = time.Date(2026, time.December, 2, 10, 0, 0, 0, time.UTC)

func minutesAfter(n int) time.Time { return testMinute.Add(time.Duration(n) * time.Minute) }

type ledgerRig struct {
	shares   *Shares
	registry *metrics.Registry
	clock    *clocktest.Fake
	logged   *lockedBuffer
	stop     func()
}

func newLedgerRig(t *testing.T) *ledgerRig {
	t.Helper()
	logged := capture(t)
	logtest.SetDefault(t, slog.NewTextHandler(logged, nil))
	fake := clocktest.New(testMinute.Add(30 * time.Second))
	registry := metrics.New()
	shares := NewShares(registry, fake)
	ctx, cancel := context.WithCancel(context.Background())
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		shares.Run(ctx)
	}()
	rig := &ledgerRig{shares: shares, registry: registry, clock: fake, logged: logged}
	var stopOnce sync.Once
	rig.stop = func() {
		stopOnce.Do(func() {
			cancel()
			testwait.Receive(t, "the share loop to return once its context ended", returned)
		})
	}
	t.Cleanup(rig.stop)
	fake.AwaitArmedAt(t, "the share loop's first minute boundary", minutesAfter(1))
	return rig
}

func (rig *ledgerRig) reach(t *testing.T, at time.Time) {
	t.Helper()
	rig.clock.Set(at)
	rig.clock.AwaitArmedAt(t, "the share loop's next minute boundary, armed once its report is out", at.Truncate(time.Minute).Add(time.Minute))
}

func spend(t *testing.T, logged *lockedBuffer, shares *Shares, kind, id string, spent time.Duration) string {
	t.Helper()
	before := len(accesslogtest.Lines(logged.String()))
	Handler("/r", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if kind != "" {
			Note(r.Context(), kind, id)
		}
		TimingOf(r.Context()).AddDatabase(spent, 1)
	}), shares).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/r", nil))
	lines := accesslogtest.Lines(logged.String())
	if len(lines) != before+1 {
		t.Fatalf("one request wrote %d access-log lines", len(lines)-before)
	}
	return lines[len(lines)-1]
}

// The share lines' reader, accesslogtest.ShareLines, holds its own copy of ShareMessage, since it
// cannot import this package: the two are one text.
func TestTheShareLinesReaderMatchesTheShareMessage(t *testing.T) {
	t.Parallel()
	if accesslogtest.ShareMessage != ShareMessage {
		t.Fatalf("accesslogtest.ShareMessage = %q, want accesslog.ShareMessage %q", accesslogtest.ShareMessage, ShareMessage)
	}
}

func requireShareLines(t *testing.T, logged *lockedBuffer, want ...string) {
	t.Helper()
	got := accesslogtest.ShareLines(logged.String())
	matches := len(got) == len(want)
	for i := 0; matches && i < len(want); i++ {
		matches = strings.HasSuffix(got[i], want[i])
	}
	if !matches {
		t.Fatalf("the share lines are\n%s\nwant lines ending\n%s\nthe whole log:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"), logged.String())
	}
}

func heldMinutes(s *Shares) []time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	starts := make([]time.Time, 0, len(s.minutes))
	for _, held := range s.minutes {
		starts = append(starts, held.start)
	}
	return starts
}

func counterSample(kind, seconds string) string {
	return CallerDatabaseSeconds + `{caller_kind="` + kind + `"} ` + seconds + "\n"
}

// Every function that writes the access line charges the request's database time to its caller,
// so no line is written uncharged: Handler, HandlerOn, HandlerFunc and HandlerFuncOn charge the
// person their handler noted, and Refused, whose request names no caller, the connection's
// address its line names. Each charge is the request's database time, which the counter of its
// kind carries, and which the share line of the minute names once the minute has ended.
//
//nolint:paralleltest // it swaps the default logger in each subtest (newLedgerRig's capture, logtest.SetDefault) and reads the access and share lines written there.
func TestEveryEntryPointThatWritesTheLineChargesItsCaller(t *testing.T) {
	const spent = 1500 * time.Millisecond
	noteAndSpend := func(_ http.ResponseWriter, r *http.Request) {
		Note(r.Context(), KindUser, "alice")
		TimingOf(r.Context()).AddDatabase(spent, 3)
	}
	spendOnly := func(_ http.ResponseWriter, r *http.Request) {
		TimingOf(r.Context()).AddDatabase(spent, 3)
	}
	for _, row := range []struct {
		name        string
		serve       func(shares *Shares, clk clock.Clock, w http.ResponseWriter, r *http.Request)
		kind, key   string
		lineCarries []string
	}{
		{"Handler", func(shares *Shares, _ clock.Clock, w http.ResponseWriter, r *http.Request) {
			Handler("/r", http.HandlerFunc(noteAndSpend), shares).ServeHTTP(w, r)
		}, "person", "alice", []string{"caller_kind=user", "caller=alice"}},
		{"HandlerOn", func(shares *Shares, clk clock.Clock, w http.ResponseWriter, r *http.Request) {
			HandlerOn("/r", http.HandlerFunc(noteAndSpend), clk, nil, shares).ServeHTTP(w, r)
		}, "person", "alice", []string{"caller_kind=user", "caller=alice"}},
		{"HandlerFunc", func(shares *Shares, _ clock.Clock, w http.ResponseWriter, r *http.Request) {
			HandlerFunc("/r", noteAndSpend, shares)(w, r)
		}, "person", "alice", []string{"caller_kind=user", "caller=alice"}},
		{"HandlerFuncOn", func(shares *Shares, clk clock.Clock, w http.ResponseWriter, r *http.Request) {
			HandlerFuncOn("/r", noteAndSpend, clk, nil, shares)(w, r)
		}, "person", "alice", []string{"caller_kind=user", "caller=alice"}},
		{"Refused", func(shares *Shares, _ clock.Clock, w http.ResponseWriter, r *http.Request) {
			Refused(w, r, spendOnly, shares)
		}, "address", "192.0.2.1", []string{"route=" + RefusedRoute}},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newLedgerRig(t)
			row.serve(rig.shares, rig.clock, httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/r", nil))
			got := line(t, rig.logged)
			carries(t, got, append(row.lineCarries, "address=192.0.2.1")...)
			if read := accesslogtest.Timings(t, got); read[0] != spent.Milliseconds() {
				t.Fatalf("the line's db_ms = %d, want %d", read[0], spent.Milliseconds())
			}
			if text := string(rig.registry.Text(CallerDatabaseSeconds)); !strings.Contains(text, counterSample(row.kind, "1.500")) {
				t.Errorf("the counter reads\n%s\nwant its %s series at 1.500", text, row.kind)
			}
			rig.reach(t, minutesAfter(1))
			requireShareLines(t, rig.logged, accesslogtest.ShareLine(testMinute, row.kind, row.key, 1500, "1.000", 1500))
		})
	}
}

// The ledger's minutes: a share line names each caller above a tenth of the minute that ended,
// strictly, largest first; a request is charged to the minute its line is written in; only the
// current minute and the one before are held; a jump of the clock reports each held minute that
// ended once; a loop whose context ended logs nothing more while the counter keeps the time; and
// a caller whose requests each spend under a millisecond is charged their sum.
//
//nolint:paralleltest // it swaps the default logger in each subtest (newLedgerRig's capture, logtest.SetDefault) and reads the access and share lines written there.
func TestCallerShares(t *testing.T) {
	t.Run("1: a caller above a tenth is logged and one below is not", func(t *testing.T) {
		rig := newLedgerRig(t)
		spend(t, rig.logged, rig.shares, KindUser, "a@d.example", 600*time.Millisecond)
		spend(t, rig.logged, rig.shares, KindUser, "b@d.example", 50*time.Millisecond)
		for i := range 5 {
			spend(t, rig.logged, rig.shares, KindSession, fmt.Sprintf("session-%016d", i), 70*time.Millisecond)
		}
		rig.reach(t, minutesAfter(1))
		requireShareLines(t, rig.logged, accesslogtest.ShareLine(testMinute, "person", "a@d.example", 600, "0.600", 1000))
	})

	t.Run("2: a caller at exactly a tenth is not logged", func(t *testing.T) {
		rig := newLedgerRig(t)
		for i := range 10 {
			spend(t, rig.logged, rig.shares, KindUser, fmt.Sprintf("p%d@d.example", i), 100*time.Millisecond)
		}
		rig.reach(t, minutesAfter(1))
		requireShareLines(t, rig.logged)
	})

	t.Run("a caller just above a tenth is logged beside callers at exactly a tenth", func(t *testing.T) {
		rig := newLedgerRig(t)
		spend(t, rig.logged, rig.shares, KindUser, "a@d.example", 101*time.Millisecond)
		spend(t, rig.logged, rig.shares, KindUser, "b@d.example", 99*time.Millisecond)
		for i := range 8 {
			spend(t, rig.logged, rig.shares, KindUser, fmt.Sprintf("p%d@d.example", i), 100*time.Millisecond)
		}
		rig.reach(t, minutesAfter(1))
		requireShareLines(t, rig.logged, accesslogtest.ShareLine(testMinute, "person", "a@d.example", 101, "0.101", 1000))
	})

	t.Run("3: a minute with no charge logs nothing", func(t *testing.T) {
		rig := newLedgerRig(t)
		rig.reach(t, minutesAfter(1))
		requireShareLines(t, rig.logged)
	})

	t.Run("4: a request whose line is written after the boundary is charged to the next minute", func(t *testing.T) {
		rig := newLedgerRig(t)
		Handler("/r", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			Note(r.Context(), KindUser, "a@d.example")
			TimingOf(r.Context()).AddDatabase(300*time.Millisecond, 1)
			rig.reach(t, minutesAfter(1))
		}), rig.shares).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/r", nil))
		requireShareLines(t, rig.logged)
		rig.reach(t, minutesAfter(2))
		requireShareLines(t, rig.logged, accesslogtest.ShareLine(minutesAfter(1), "person", "a@d.example", 300, "1.000", 300))
	})

	t.Run("5: a charge at the boundary itself is in the minute the boundary starts", func(t *testing.T) {
		rig := newLedgerRig(t)
		spend(t, rig.logged, rig.shares, KindUser, "a@d.example", 600*time.Millisecond)
		rig.clock.Set(minutesAfter(1))
		spend(t, rig.logged, rig.shares, KindUser, "a@d.example", 400*time.Millisecond)
		rig.clock.AwaitArmedAt(t, "the share loop's next minute boundary, armed once its report is out", minutesAfter(2))
		requireShareLines(t, rig.logged, accesslogtest.ShareLine(testMinute, "person", "a@d.example", 600, "1.000", 600))
		rig.reach(t, minutesAfter(2))
		requireShareLines(t, rig.logged,
			accesslogtest.ShareLine(testMinute, "person", "a@d.example", 600, "1.000", 600),
			accesslogtest.ShareLine(minutesAfter(1), "person", "a@d.example", 400, "1.000", 400))
	})

	t.Run("6: the minute reported is dropped at the next boundary, and two are held at most", func(t *testing.T) {
		rig := newLedgerRig(t)
		spend(t, rig.logged, rig.shares, KindUser, "a@d.example", 500*time.Millisecond)
		rig.reach(t, minutesAfter(1))
		requireShareLines(t, rig.logged, accesslogtest.ShareLine(testMinute, "person", "a@d.example", 500, "1.000", 500))
		spend(t, rig.logged, rig.shares, KindUser, "b@d.example", 200*time.Millisecond)
		if held, want := heldMinutes(rig.shares), []time.Time{testMinute, minutesAfter(1)}; !slices.Equal(held, want) {
			t.Fatalf("the ledger holds the minutes %v at %v, want %v", held, minutesAfter(1), want)
		}
		rig.reach(t, minutesAfter(2))
		spend(t, rig.logged, rig.shares, KindUser, "c@d.example", 100*time.Millisecond)
		if held, want := heldMinutes(rig.shares), []time.Time{minutesAfter(1), minutesAfter(2)}; !slices.Equal(held, want) {
			t.Fatalf("the ledger holds the minutes %v at %v, want %v", held, minutesAfter(2), want)
		}
		requireShareLines(t, rig.logged,
			accesslogtest.ShareLine(testMinute, "person", "a@d.example", 500, "1.000", 500),
			accesslogtest.ShareLine(minutesAfter(1), "person", "b@d.example", 200, "1.000", 200))
	})

	t.Run("7: a jump past several boundaries logs the minute held once and drops it", func(t *testing.T) {
		rig := newLedgerRig(t)
		spend(t, rig.logged, rig.shares, KindUser, "a@d.example", 500*time.Millisecond)
		rig.reach(t, minutesAfter(3))
		requireShareLines(t, rig.logged, accesslogtest.ShareLine(testMinute, "person", "a@d.example", 500, "1.000", 500))
		if held := heldMinutes(rig.shares); len(held) != 0 {
			t.Fatalf("the ledger still holds the minutes %v after reporting them", held)
		}
		rig.reach(t, minutesAfter(4))
		requireShareLines(t, rig.logged, accesslogtest.ShareLine(testMinute, "person", "a@d.example", 500, "1.000", 500))
	})

	t.Run("8: a loop whose context ended logs nothing more, and the counter keeps the time", func(t *testing.T) {
		rig := newLedgerRig(t)
		spend(t, rig.logged, rig.shares, KindUser, "a@d.example", 500*time.Millisecond)
		rig.stop()
		if armed := rig.clock.Armed(); len(armed) != 0 {
			t.Fatalf("the share loop left the boundaries %v armed once it returned", armed)
		}
		rig.clock.Set(minutesAfter(1))
		requireShareLines(t, rig.logged)
		if text := string(rig.registry.Text(CallerDatabaseSeconds)); !strings.Contains(text, counterSample("person", "0.500")) {
			t.Errorf("the counter reads\n%s\nwant its person series at 0.500", text)
		}
	})

	t.Run("callers above a tenth are logged largest first", func(t *testing.T) {
		rig := newLedgerRig(t)
		spend(t, rig.logged, rig.shares, KindUser, "a@d.example", 200*time.Millisecond)
		spend(t, rig.logged, rig.shares, KindUser, "b@d.example", 500*time.Millisecond)
		spend(t, rig.logged, rig.shares, KindSession, "session-0123456789abcdef", 300*time.Millisecond)
		rig.reach(t, minutesAfter(1))
		requireShareLines(t, rig.logged,
			accesslogtest.ShareLine(testMinute, "person", "b@d.example", 500, "0.500", 1000),
			accesslogtest.ShareLine(testMinute, "session", "session-0123456789abcdef", 300, "0.300", 1000),
			accesslogtest.ShareLine(testMinute, "person", "a@d.example", 200, "0.200", 1000))
	})

	t.Run("a caller whose requests each spend under 1 ms is charged their sum", func(t *testing.T) {
		rig := newLedgerRig(t)
		for range 3 {
			spend(t, rig.logged, rig.shares, KindUser, "a@d.example", 400*time.Microsecond)
		}
		spend(t, rig.logged, rig.shares, KindSession, "session-0123456789abcdef", 10*time.Microsecond)
		if text := string(rig.registry.Text(CallerDatabaseSeconds)); !strings.Contains(text, counterSample("person", "0.001")) {
			t.Errorf("the counter reads\n%s\nwant its person series at 0.001, the 1.2 ms of three requests cut to the millisecond", text)
		}
		rig.reach(t, minutesAfter(1))
		requireShareLines(t, rig.logged, accesslogtest.ShareLine(testMinute, "person", "a@d.example", 1, "0.992", 1))
	})
}

// The counter carries a series for each of the four caller kinds from the first scrape on, at 0
// before any charge; each series rises by the time charged to its kind and no other; and no
// series carries a label but caller_kind, so no caller's key reaches /metrics.
func TestTheCounterOfEachKindRisesByTheTimeChargedToIt(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	shares := NewShares(registry, clocktest.New(testMinute))
	const header = "# HELP " + CallerDatabaseSeconds + " " + callerDatabaseSecondsHelp + "\n# TYPE " + CallerDatabaseSeconds + " counter\n"
	if text, want := string(registry.Text(CallerDatabaseSeconds)), header+
		counterSample("address", "0.000")+counterSample("person", "0.000")+
		counterSample("session", "0.000")+counterSample("token", "0.000"); text != want {
		t.Fatalf("before any charge the counter reads\n%s\nwant\n%s", text, want)
	}
	shares.charge(chargePerson, "a@d.example", 1500*time.Millisecond)
	shares.charge(chargePerson, "b@d.example", 250*time.Millisecond)
	shares.charge(chargeSession, "session-0123456789abcdef", 40*time.Millisecond)
	shares.charge(chargeToken, "token-1", 7*time.Millisecond)
	shares.charge(chargeAddress, "203.0.113.9", 3001*time.Millisecond)
	shares.charge(chargeAddress, "203.0.113.10", 0)
	if text, want := string(registry.Text(CallerDatabaseSeconds)), header+
		counterSample("address", "3.001")+counterSample("person", "1.750")+
		counterSample("session", "0.040")+counterSample("token", "0.007"); text != want {
		t.Fatalf("after the charges the counter reads\n%s\nwant\n%s", text, want)
	}
}

// Each request's time is charged to its caller in order: a signed-in person by the login, a
// session by its id whichever credential named or proved it, a personal or Kubernetes
// service-account token by its own id (never its owner or subject, so two tokens of one owner or
// one service account take two keys), and a request whose credential names no caller or no token
// id - the shared token alone, no credential, a broker token proving no session, or a token with
// an empty id - by the address the line writes, which behind a trusted proxy is the client its
// X-Forwarded-For names, never the proxy. A request the server makes for a caller it already
// resolved (WithCaller) is charged to that caller.
//
//nolint:paralleltest // it swaps the default logger in each subtest (capture, logtest.SetDefault) and reads the access lines written there.
func TestTheChargeKeysEachCredentialByItsCaller(t *testing.T) {
	trusted := []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}
	direct := func(*testing.T) *http.Request { return httptest.NewRequest(http.MethodGet, "/r", nil) }
	const serviceSubject = "system:serviceaccount:example-ns:example-worker"
	for _, row := range []struct {
		name        string
		request     func(t *testing.T) *http.Request
		note        func(ctx context.Context)
		kind, key   string
		lineCarries []string
		lineForbids []string
		wantCaller  [2]string
	}{
		{
			name:        "a person, by the login",
			request:     direct,
			note:        func(ctx context.Context) { Note(ctx, KindUser, "sami@d.example") },
			kind:        "person",
			key:         "sami@d.example",
			lineCarries: []string{"caller_kind=user", "caller=sami@d.example"},
		},
		{
			name:    "a session noted after a personal token, by the session",
			request: direct,
			note: func(ctx context.Context) {
				NoteToken(ctx, KindToken, "owner@d.example", "tok-1")
				Note(ctx, KindSession, "session-0123456789abcdef")
			},
			kind:        "session",
			key:         "session-0123456789abcdef",
			lineCarries: []string{"caller_kind=session", "caller=session-0123456789abcdef", "credential=token:owner@d.example"},
		},
		{
			name:    "a session a personal token's request names, by the session",
			request: direct,
			note: func(ctx context.Context) {
				NoteToken(ctx, KindToken, "owner@d.example", "tok-1")
				NoteActingSession(ctx, "session-acting-0123456789")
			},
			kind:        "session",
			key:         "session-acting-0123456789",
			lineCarries: []string{"caller_kind=session", "caller=session-acting-0123456789", "credential=token:owner@d.example"},
			wantCaller:  [2]string{KindToken, "owner@d.example"},
		},
		{
			name:    "a session a service-account token's request names, by the session",
			request: direct,
			note: func(ctx context.Context) {
				NoteToken(ctx, KindService, serviceSubject, "44444444-5555-4666-8777-888888888888")
				NoteActingSession(ctx, "session-acting-of-a-workload")
			},
			kind:        "session",
			key:         "session-acting-of-a-workload",
			lineCarries: []string{"caller_kind=session", "caller=session-acting-of-a-workload", "credential=service:" + serviceSubject},
			wantCaller:  [2]string{KindService, serviceSubject},
		},
		{
			name: "a session named on a request made for a person, by the person",
			request: func(t *testing.T) *http.Request {
				request, err := http.NewRequestWithContext(WithCaller(t.Context(), KindUser, "alice"), http.MethodGet, "https://dispatch.example/r", nil)
				if err != nil {
					t.Fatalf("build the request: %v", err)
				}
				return request
			},
			note:        func(ctx context.Context) { NoteActingSession(ctx, "session-of-no-token") },
			kind:        "person",
			key:         "alice",
			lineCarries: []string{"caller_kind=user", "caller=alice"},
			lineForbids: []string{"credential", "session-of-no-token"},
			wantCaller:  [2]string{KindUser, "alice"},
		},
		{
			name:    "a session noted after the shared token, by the session",
			request: direct,
			note: func(ctx context.Context) {
				Note(ctx, KindSharedToken, "")
				Note(ctx, KindSession, "session-fedcba9876543210")
			},
			kind:        "session",
			key:         "session-fedcba9876543210",
			lineCarries: []string{"caller_kind=session", "caller=session-fedcba9876543210", "credential=shared-token"},
		},
		{
			name:    "a session the server accepts for the shared token, by the session",
			request: direct,
			note: func(ctx context.Context) {
				Note(ctx, KindSharedToken, "")
				NoteActingSession(ctx, "session-accepted-for-the-shared-token")
			},
			kind:        "session",
			key:         "session-accepted-for-the-shared-token",
			lineCarries: []string{"caller_kind=session", "caller=session-accepted-for-the-shared-token", "credential=shared-token"},
		},
		{
			name:        "a personal token, by its id",
			request:     direct,
			note:        func(ctx context.Context) { NoteToken(ctx, KindToken, "owner@d.example", "tok-personal-1") },
			kind:        "token",
			key:         "tok-personal-1",
			lineCarries: []string{"caller_kind=token", "caller=owner@d.example"},
		},
		{
			name:        "a second personal token of the same owner, by its own id",
			request:     direct,
			note:        func(ctx context.Context) { NoteToken(ctx, KindToken, "owner@d.example", "tok-personal-2") },
			kind:        "token",
			key:         "tok-personal-2",
			lineCarries: []string{"caller_kind=token", "caller=owner@d.example"},
		},
		{
			name:    "a service-account token, by its jti",
			request: direct,
			note: func(ctx context.Context) {
				NoteToken(ctx, KindService, serviceSubject, "11111111-2222-4333-8444-555555555555")
			},
			kind:        "token",
			key:         "11111111-2222-4333-8444-555555555555",
			lineCarries: []string{"caller_kind=service", "caller=" + serviceSubject},
		},
		{
			name:    "a service-account token with no jti, by its pod uid",
			request: direct,
			note: func(ctx context.Context) {
				NoteToken(ctx, KindService, serviceSubject, "33333333-4444-4555-8666-777777777777")
			},
			kind:        "token",
			key:         "33333333-4444-4555-8666-777777777777",
			lineCarries: []string{"caller_kind=service", "caller=" + serviceSubject},
		},
		{
			name:        "a service-account token with neither jti nor pod uid, by the address",
			request:     direct,
			note:        func(ctx context.Context) { NoteToken(ctx, KindService, serviceSubject, "") },
			kind:        "address",
			key:         "192.0.2.1",
			lineCarries: []string{"caller_kind=service", "caller=" + serviceSubject, "address=192.0.2.1"},
		},
		{
			name:        "a broker token that names no actor, by its session",
			request:     direct,
			note:        func(ctx context.Context) { NoteBrokerToken(ctx, "alice@d.example", "ses_broker_1") },
			kind:        "session",
			key:         "ses_broker_1",
			lineCarries: []string{"caller_kind=session", "caller=ses_broker_1", "credential=broker-token:alice@d.example"},
			wantCaller:  [2]string{KindBrokerToken, "alice@d.example"},
		},
		{
			name:        "a broker token that proves no session, by the address",
			request:     direct,
			note:        func(ctx context.Context) { NoteBrokerToken(ctx, "alice@d.example", "") },
			kind:        "address",
			key:         "192.0.2.1",
			lineCarries: []string{"caller_kind=broker-token", "caller=alice@d.example", "address=192.0.2.1"},
			lineForbids: []string{"credential"},
			wantCaller:  [2]string{KindBrokerToken, "alice@d.example"},
		},
		{
			name:    "a broker token then its session",
			request: direct,
			note: func(ctx context.Context) {
				NoteBrokerToken(ctx, "alice@d.example", "ses_broker_2")
				Note(ctx, KindSession, "ses_broker_2")
			},
			kind:        "session",
			key:         "ses_broker_2",
			lineCarries: []string{"caller_kind=session", "caller=ses_broker_2", "credential=broker-token:alice@d.example"},
			wantCaller:  [2]string{KindSession, "ses_broker_2"},
		},
		{
			name:        "the shared token alone, by the address",
			request:     direct,
			note:        func(ctx context.Context) { Note(ctx, KindSharedToken, "") },
			kind:        "address",
			key:         "192.0.2.1",
			lineCarries: []string{"caller_kind=shared-token", "caller=", "host=example.com", "address=192.0.2.1"},
		},
		{
			name:        "no credential, by the address",
			request:     direct,
			kind:        "address",
			key:         "192.0.2.1",
			lineCarries: []string{"caller_kind=anonymous", "caller=", "host=example.com", "address=192.0.2.1"},
		},
		{
			name:        "a personal token whose id is empty, by the address",
			request:     direct,
			note:        func(ctx context.Context) { NoteToken(ctx, KindToken, "owner@d.example", "") },
			kind:        "address",
			key:         "192.0.2.1",
			lineCarries: []string{"caller_kind=token", "caller=owner@d.example", "address=192.0.2.1"},
		},
		{
			name: "a request through a trusted proxy, by the client its X-Forwarded-For names",
			request: func(t *testing.T) *http.Request {
				request := httptest.NewRequest(http.MethodGet, "/r", nil)
				request.RemoteAddr = "10.0.0.5:40000"
				request.Header.Set("X-Forwarded-For", "198.51.100.8, 203.0.113.1")
				address, err := auth.ResolveForwardedAddress(request, trusted)
				if err != nil {
					t.Fatalf("resolve the address behind the trusted proxy: %v", err)
				}
				return request.WithContext(auth.WithForwardedAddress(request.Context(), address))
			},
			kind:        "address",
			key:         "198.51.100.8",
			lineCarries: []string{"address=198.51.100.8", "peer=10.0.0.5"},
		},
		{
			name: "a request made for a caller it resolved (WithCaller)",
			request: func(t *testing.T) *http.Request {
				request, err := http.NewRequestWithContext(WithCaller(t.Context(), KindUser, "alice"), http.MethodGet, "https://dispatch.example/r", nil)
				if err != nil {
					t.Fatalf("build the request: %v", err)
				}
				return request
			},
			kind:        "person",
			key:         "alice",
			lineCarries: []string{"caller_kind=user", "caller=alice"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			logged := capture(t)
			shares := NewShares(metrics.New(), clocktest.New(testMinute))
			var charges []accesslogtest.Charge
			shares.OnChargeForTest(func(kind, key string, spent time.Duration) {
				charges = append(charges, accesslogtest.Charge{Kind: kind, Key: key, Spent: spent})
			})
			Handler("/r", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				if row.note != nil {
					row.note(r.Context())
				}
				if row.wantCaller[0] != "" {
					gotKind, gotID := Caller(r.Context())
					if [2]string{gotKind, gotID} != row.wantCaller {
						t.Errorf("Caller(ctx) = (%q, %q), want %q", gotKind, gotID, row.wantCaller)
					}
				}
				TimingOf(r.Context()).AddDatabase(7*time.Millisecond, 1)
			}), shares).ServeHTTP(httptest.NewRecorder(), row.request(t))
			got := line(t, logged)
			carries(t, got, row.lineCarries...)
			for _, forbid := range row.lineForbids {
				if strings.Contains(got, forbid) {
					t.Errorf("access-log line %q carries forbidden %q", got, forbid)
				}
			}
			want := []accesslogtest.Charge{{Kind: row.kind, Key: row.key, Spent: 7 * time.Millisecond}}
			if !slices.Equal(charges, want) || accesslogtest.Timings(t, got)[0] != 7 {
				t.Fatalf("the request's charges are %+v, want %+v, the 7 ms its handler spent, which its line writes as db_ms; its line: %s", charges, want, got)
			}
		})
	}

	for _, pair := range []struct {
		name, kind, owner, idA, idB string
	}{
		{"two tokens of one owner, two keys", KindToken, "owner@d.example", "tok-alpha", "tok-beta"},
		{"two tokens of one service account, two keys", KindService, serviceSubject, "jti-alpha", "jti-beta"},
	} {
		t.Run(pair.name, func(t *testing.T) {
			_ = capture(t)
			shares := NewShares(metrics.New(), clocktest.New(testMinute))
			var charges []accesslogtest.Charge
			shares.OnChargeForTest(func(kind, key string, spent time.Duration) {
				charges = append(charges, accesslogtest.Charge{Kind: kind, Key: key, Spent: spent})
			})
			for _, id := range []string{pair.idA, pair.idB} {
				Handler("/r", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
					NoteToken(r.Context(), pair.kind, pair.owner, id)
					TimingOf(r.Context()).AddDatabase(7*time.Millisecond, 1)
				}), shares).ServeHTTP(httptest.NewRecorder(), direct(t))
			}
			want := []accesslogtest.Charge{{Kind: "token", Key: pair.idA, Spent: 7 * time.Millisecond}, {Kind: "token", Key: pair.idB, Spent: 7 * time.Millisecond}}
			if !slices.Equal(charges, want) {
				t.Fatalf("charges = %+v, want %+v", charges, want)
			}
		})
	}
}

// TestTheLedgerHoldsItsOwnCopyOfACallersKey: a caller's key that is part of a much longer string,
// as the 256 bytes Clip keeps of a request's session parameter are, is held by the ledger as a
// copy of its own, so the ledger's two minutes do not keep the whole request string alive.
func TestTheLedgerHoldsItsOwnCopyOfACallersKey(t *testing.T) {
	t.Parallel()
	shares := NewShares(metrics.New(), clocktest.New(testMinute))
	request := strings.Repeat("s", 1<<20)
	key := Clip(request)
	shares.charge(chargeSession, key, 7*time.Millisecond)
	shares.charge(chargeSession, key, 7*time.Millisecond)
	if len(shares.minutes) != 1 || len(shares.minutes[0].callers) != 1 {
		t.Fatalf("the ledger holds %d minutes, want one with one caller", len(shares.minutes))
	}
	for caller, charged := range shares.minutes[0].callers {
		if caller.key != key || *charged != 14*time.Millisecond {
			t.Fatalf("the ledger holds %s %d bytes for %v, want the key's %d bytes for 14ms", caller.kind, len(caller.key), *charged, len(key))
		}
		if start, end := uintptr(unsafe.Pointer(unsafe.StringData(request))), uintptr(unsafe.Pointer(unsafe.StringData(caller.key))); end >= start && end < start+uintptr(len(request)) {
			t.Errorf("the ledger's key points into the %d-byte request string, which it then keeps alive for the minutes it holds", len(request))
		}
	}
}

func TestASessionABrokerTokenProvedIsStoredWithAKeyOnlyWhereTheRequestNamesIt(t *testing.T) {
	t.Parallel()
	const proved, other = "ses_broker_1", "ses_broker_2"
	for _, tc := range []struct {
		name string
		note func(ctx context.Context)
		want string
	}{
		{"a request that names no session", func(context.Context) {}, ""},
		{"a request that names it", func(ctx context.Context) { NoteActingSession(ctx, proved) }, proved},
		{"a request that names another session", func(ctx context.Context) { NoteActingSession(ctx, other) }, ""},
		{"a write recorded as the session, naming none", func(ctx context.Context) { Note(ctx, KindSession, proved) }, ""},
		{"a write recorded as the session it then names", func(ctx context.Context) {
			Note(ctx, KindSession, proved)
			NoteActingSession(ctx, proved)
		}, proved},
		{"a write that names it and is then recorded as it", func(ctx context.Context) {
			NoteActingSession(ctx, proved)
			Note(ctx, KindSession, proved)
		}, proved},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var got string
			handler := Handler("/r", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				NoteBrokerToken(r.Context(), "alice@d.example", proved)
				tc.note(r.Context())
				got = ActingSession(r.Context())
			}), nil)
			handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/r", nil))
			if got != tc.want {
				t.Errorf("the session a key stores is %q, want %q", got, tc.want)
			}
		})
	}
}
