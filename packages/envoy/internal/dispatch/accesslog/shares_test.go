package accesslog

import (
	"context"
	"encoding/base64"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/credentialform"
	"github.com/cybermonklabs/legion/packages/envoy/internal/credentialform/credentialformtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text/logform"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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
			Refused(w, r, logform.WordsOf(), spendOnly, shares)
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

//nolint:paralleltest // newLedgerRig swaps the default logger.
func TestTheShareLineShowsACallerAsItsRequestLineDoes(t *testing.T) {
	rig := newLedgerRig(t)
	token := credentialformtest.Planteds(t)[0].Text
	hidden := base64.StdEncoding.EncodeToString([]byte(token+"!!")) + "AKIA" + strings.Repeat("Z", 17)
	split := strings.Repeat("s", fieldBytes-20) + " "
	for i, row := range []struct{ id, shown string }{
		{acrossTheCut(t), ClipShown(acrossTheCut(t))},
		{hidden, ""},
		{ClipID(split + token), split + credentialform.Mark},
	} {
		carries(t, spend(t, rig.logged, rig.shares, KindSession, row.id, time.Second), `caller=`+row.shown)
		rig.reach(t, minutesAfter(i+1))
		if !strings.Contains(rig.logged.String(), `caller_kind=session caller="`+row.shown+`" db_ms=1000`) {
			t.Errorf("no share line shows %q as %q, as its request line does:\n%s", row.id, row.shown, rig.logged.String())
		}
	}
}

// TestTheLedgerHoldsItsOwnCopyOfACallersKey: a caller's key that is part of a much longer string,
// as the 256 bytes ClipID keeps of a request's session parameter are, is held by the ledger as a
// copy of its own, so the ledger's two minutes do not keep the whole request string alive.
func TestTheLedgerHoldsItsOwnCopyOfACallersKey(t *testing.T) {
	t.Parallel()
	shares := NewShares(metrics.New(), clocktest.New(testMinute))
	request := strings.Repeat("s", 1<<20)
	key := ClipID(request)
	shares.charge(chargeSession, request, 7*time.Millisecond)
	shares.charge(chargeSession, request, 7*time.Millisecond)
	if len(shares.minutes) != 1 || len(shares.minutes[0].callers) != 1 {
		t.Fatalf("the ledger holds %d minutes, want one with one caller", len(shares.minutes))
	}
	for caller, charged := range shares.minutes[0].callers {
		if caller.key != key || charged.spent != 14*time.Millisecond {
			t.Fatalf("the ledger holds %s %d bytes for %v, want the key's %d bytes for 14ms", caller.kind, len(caller.key), charged.spent, len(key))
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
				NoteBrokerToken(r.Context(), "alice@d.example", proved, proved)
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

// TestTheChargedSessionIsTheOneTheLineNames: the session that a search's record stores is the one
// that the request's access line is charged to, whether or not the request itself names it, cut as
// the line cuts it, and "" where the line is charged to no session.
func TestTheChargedSessionIsTheOneTheLineNames(t *testing.T) {
	t.Parallel()
	const proved, named = "ses_broker_1", "ses_named_1"
	long := strings.Repeat("s", 300)
	for _, tc := range []struct {
		name string
		note func(ctx context.Context)
		want string
	}{
		{"a broker token that names no session", func(ctx context.Context) { NoteBrokerToken(ctx, "alice@d.example", proved, proved) }, proved},
		{"a broker token that names another session", func(ctx context.Context) {
			NoteBrokerToken(ctx, "alice@d.example", proved, proved)
			NoteActingSession(ctx, named)
		}, proved},
		{"a personal token that acts for a session", func(ctx context.Context) {
			NoteToken(ctx, KindToken, "alice@d.example", "tok-1")
			NoteActingSession(ctx, named)
		}, named},
		{"a personal token that acts for none", func(ctx context.Context) { NoteToken(ctx, KindToken, "alice@d.example", "tok-1") }, ""},
		{"the shared token that acts for a session", func(ctx context.Context) {
			Note(ctx, KindSharedToken, "")
			NoteActingSession(ctx, named)
		}, named},
		{"a session", func(ctx context.Context) { Note(ctx, KindSession, named) }, named},
		{"a session of a long id", func(ctx context.Context) { Note(ctx, KindSession, long) }, ClipID(long)},
		{"a person", func(ctx context.Context) { Note(ctx, KindUser, "alice@d.example") }, ""},
		{"no one", func(context.Context) {}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var got string
			handler := Handler("/r", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				tc.note(r.Context())
				got = ChargedSession(r.Context())
			}), nil)
			handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/r", nil))
			if got != tc.want {
				t.Errorf("the request is charged to the session %q, want %q", got, tc.want)
			}
		})
	}
	if got := ChargedSession(context.Background()); got != "" {
		t.Errorf("a context no request made is charged to the session %q, want none", got)
	}
}
