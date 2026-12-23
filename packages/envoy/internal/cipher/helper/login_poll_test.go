//go:build linux

package helper

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"sync"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/redirects"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestALoginPollSettlesOnTheBrokersRefusal(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		status  int
		outcome string
	}{
		{0, "denied"},
		{0, "expired"},
		{http.StatusForbidden, "expired"},
		{http.StatusUnauthorized, "denied"},
	} {
		t.Run(fmt.Sprintf("%d %s", c.status, c.outcome), func(t *testing.T) {
			r := newPollRigTuned(t, nil, func(f *fakeBroker) {
				f.loginOutcome, f.oauthErrorStatus = c.outcome, c.status
			}, 0)
			r.settles(t, c.outcome)
			waits, _ := r.seen()
			if polls := r.polls(); !slices.Equal(waits, []time.Duration{time.Second}) || polls != 1 {
				t.Fatalf("the login waited %v and polled %d times, want [1s] and 1 poll", waits, polls)
			}
		})
	}
}

func TestALoginPollTheBrokerCouldNotAnswerSettlesNothing(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		status  int
		outcome string
	}{
		{http.StatusServiceUnavailable, "denied"},
		{http.StatusServiceUnavailable, "expired"},
		{http.StatusInternalServerError, "expired"},
		{http.StatusRequestTimeout, "denied"},
		{http.StatusTooManyRequests, "denied"},
	} {
		t.Run(fmt.Sprintf("%d %s", c.status, c.outcome), func(t *testing.T) {
			code := "access_denied"
			if c.outcome == "expired" {
				code = "expired_token"
			}
			r := newPollRigTuned(t, nil, func(f *fakeBroker) {
				f.loginOutcome, f.oauthErrorStatus = c.outcome, 0
			}, 0, answering(c.status, code))
			r.settles(t, c.outcome)
			waits, _ := r.seen()
			if polls := r.polls(); !slices.Equal(waits, []time.Duration{time.Second, 6 * time.Second}) || polls != 2 {
				t.Fatalf("the login waited %v and polled %d times, want [1s 6s] and 2 polls", waits, polls)
			}
		})
	}
}

type pollAnswer func(w http.ResponseWriter)

func answering(status int, code string, header ...string) pollAnswer {
	return func(w http.ResponseWriter) {
		for i := 0; i+1 < len(header); i += 2 {
			w.Header().Set(header[i], header[i+1])
		}
		writeJSON(w, status, map[string]string{"error": code})
	}
}

func hangingUp(w http.ResponseWriter) {
	if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
		conn.Close()
	}
}

func answeringBody(status int, contentType, body string) pollAnswer {
	return func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", contentType)
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

func cutOff(w http.ResponseWriter) {
	conn, sent, err := w.(http.Hijacker).Hijack()
	if err != nil {
		return
	}
	_, _ = sent.WriteString("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 100\r\n\r\n{\"access_token\":")
	_ = sent.Flush()
	conn.Close()
}

type pollRig struct {
	f       *fakeBroker
	b       *Broker
	started time.Time
	mu      sync.Mutex
	waits   []time.Duration
	until   []time.Duration
}

func newPollRig(t *testing.T, lapseAt int, answers ...pollAnswer) *pollRig {
	t.Helper()
	return newPollRigNaming(t, nil, lapseAt, answers...)
}

func newPollRigNaming(t *testing.T, fields map[string]any, lapseAt int, answers ...pollAnswer) *pollRig {
	t.Helper()
	return newPollRigTuned(t, fields, nil, lapseAt, answers...)
}

func newPollRigTuned(t *testing.T, fields map[string]any, tune func(*fakeBroker), lapseAt int, answers ...pollAnswer) *pollRig {
	t.Helper()
	r := &pollRig{f: newFakeBroker(t)}
	r.f.mu.Lock()
	r.f.deviceAuthFields = fields
	r.f.devicePollAnswer = func(poll int, w http.ResponseWriter) bool {
		if poll > len(answers) {
			return false
		}
		answers[poll-1](w)
		return true
	}
	if tune != nil {
		tune(r.f)
	}
	r.f.mu.Unlock()
	r.b = &Broker{URL: cipheraddr.New(r.f.srv.URL), OperatorFile: operatorFile(t, "ada@example.com"), MachineFile: machineFilePath(t), HTTP: r.f.srv.Client(),
		testLoginWait: func(wait time.Duration, da *oauth2.DeviceAuthResponse) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.waits, r.until = append(r.waits, wait), append(r.until, time.Until(da.Expiry))
			if lapseAt < 0 && len(r.waits) == 1 {
				da.Expiry = time.Now().Add(2 * time.Second)
			}
			if len(r.waits) == lapseAt || len(r.waits) == -lapseAt {
				da.Expiry = time.Now().Add(-time.Second)
			}
		}}
	t.Cleanup(r.b.Close)
	r.started = time.Now()
	if _, err := r.b.Login(context.Background(), "host-a"); err != nil {
		t.Fatal(err)
	}
	return r
}

func (r *pollRig) seen() ([]time.Duration, []time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.waits), slices.Clone(r.until)
}

func (r *pollRig) polls() int {
	r.f.mu.Lock()
	defer r.f.mu.Unlock()
	return r.f.devicePolls
}

func (r *pollRig) settles(t *testing.T, want string) {
	t.Helper()
	ls := testwait.Until(t, "the login to settle", func() (loginState, bool) {
		ls := r.b.LoginStatus()
		return ls, ls.State != "pending"
	})
	if ls.State != want {
		t.Fatalf("the login settled %q with reason %q, want %q", ls.State, ls.Reason, want)
	}
}

func TestALoginPollGrowsItsIntervalAsRFC8628Has(t *testing.T) {
	t.Parallel()
	const s = time.Second
	for _, c := range []struct {
		name    string
		answers []pollAnswer
		want    []time.Duration
	}{
		{"no answer, then a 503, then the approval", []pollAnswer{hangingUp, answering(http.StatusServiceUnavailable, "")}, []time.Duration{s, 6 * s, 11 * s}},
		{"a 429 and a 408 naming access_denied, then the approval", []pollAnswer{answering(http.StatusTooManyRequests, "access_denied"), answering(http.StatusRequestTimeout, "access_denied")}, []time.Duration{s, 6 * s, 11 * s}},
		{"a slow_down, a 503, authorization_pending, then the approval", []pollAnswer{answering(http.StatusBadRequest, "slow_down"), answering(http.StatusServiceUnavailable, ""), answering(http.StatusBadRequest, "authorization_pending")}, []time.Duration{s, 6 * s, 11 * s, 11 * s}},
		{"a 503 naming authorization_pending, then the approval", []pollAnswer{answering(http.StatusServiceUnavailable, "authorization_pending")}, []time.Duration{s, 6 * s}},
		{"a 429 naming slow_down, then the approval", []pollAnswer{answering(http.StatusTooManyRequests, "slow_down")}, []time.Duration{s, 6 * s}},
		{"a 200 with no token, then the approval", []pollAnswer{answeringBody(http.StatusOK, "application/json", `{"token_type":"DPoP"}`)}, []time.Duration{s, 6 * s}},
		{"a 200 page, then the approval", []pollAnswer{answeringBody(http.StatusOK, "text/html", "<html>a portal's sign-in page</html>")}, []time.Duration{s, 6 * s}},
		{"a 200 naming slow_down, then the approval", []pollAnswer{answering(http.StatusOK, "slow_down")}, []time.Duration{s, 6 * s}},
		{"a 503, a 401 invalid_client, then the approval", []pollAnswer{answering(http.StatusServiceUnavailable, ""), answering(http.StatusUnauthorized, "invalid_client")}, []time.Duration{s, 6 * s, 6 * s}},
		{"authorization_pending twice, then the approval", []pollAnswer{answering(http.StatusBadRequest, "authorization_pending"), answering(http.StatusBadRequest, "authorization_pending")}, []time.Duration{s, s, s}},
		{"a 200 naming authorization_pending, then the approval", []pollAnswer{answering(http.StatusOK, "authorization_pending")}, []time.Duration{s, s}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newPollRig(t, 0, c.answers...)
			waitFor(t, func() bool { return r.b.LoginStatus().State == "issued" })
			if got, _ := r.seen(); !slices.Equal(got, c.want) {
				t.Fatalf("the polls waited %v, want %v", got, c.want)
			}
		})
	}
}

func TestALoginPollWaitsOutAnOutagesRetryAfter(t *testing.T) {
	t.Parallel()
	t.Run("Retry-After: 30 on a 429", func(t *testing.T) {
		r := newPollRig(t, 0, answering(http.StatusTooManyRequests, "invalid_request", "Retry-After", "30"))
		waitFor(t, func() bool { return r.b.LoginStatus().State == "issued" })
		if got, _ := r.seen(); !slices.Equal(got, []time.Duration{time.Second, 30 * time.Second}) {
			t.Fatalf("the polls waited %v, want [1s 30s]", got)
		}
	})
	t.Run("an HTTP date on a 503", func(t *testing.T) {
		at := time.Now().Add(31 * time.Second).Truncate(time.Second)
		r := newPollRig(t, 0, answering(http.StatusServiceUnavailable, "", "Retry-After", at.UTC().Format(http.TimeFormat)))
		waitFor(t, func() bool { return r.b.LoginStatus().State == "issued" })
		got, _ := r.seen()
		if len(got) != 2 || got[1] > 31*time.Second || got[1] < time.Until(at) {
			t.Fatalf("the polls waited %v, want 1 s and then until %s", got, at)
		}
	})
	t.Run("a Retry-After past the code's lifetime", func(t *testing.T) {
		r := newPollRig(t, 0, answering(http.StatusTooManyRequests, "", "Retry-After", "86400"))
		waitFor(t, func() bool { return r.b.LoginStatus().State == "issued" })
		got, until := r.seen()
		if len(got) != 2 || got[1] > 900*time.Second || got[1] < until[1] {
			t.Fatalf("the polls waited %v with %v of the code left, want 1 s and then the code's lifetime", got, until)
		}
	})
}

func TestALoginThatLapsesAfterUnansweredPollsNamesThem(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		answers []pollAnswer
		reason  string
	}{
		{"a 503, then no answer", []pollAnswer{answering(http.StatusServiceUnavailable, ""), hangingUp}, "the broker was unreachable or busy for the last 2 polls"},
		{"a 503, then authorization_pending", []pollAnswer{answering(http.StatusServiceUnavailable, ""), answering(http.StatusBadRequest, "authorization_pending")}, ""},
		{"a 503, authorization_pending, a 503", []pollAnswer{answering(http.StatusServiceUnavailable, ""), answering(http.StatusBadRequest, "authorization_pending"), answering(http.StatusServiceUnavailable, "")}, "the broker was unreachable or busy for the last poll"},
		{"a refusal, then a 429", []pollAnswer{answering(http.StatusUnauthorized, "invalid_client"), answering(http.StatusTooManyRequests, "")}, "the broker was unreachable or busy for the last poll"},
		{"a 200 with no token, then a 200 whose body does not parse", []pollAnswer{answeringBody(http.StatusOK, "application/json", "{}"), answeringBody(http.StatusOK, "application/json", "{")}, "the broker was unreachable or busy for the last 2 polls"},
		{"a 503, then a refusal", []pollAnswer{answering(http.StatusServiceUnavailable, ""), answering(http.StatusUnauthorized, "invalid_client")}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newPollRig(t, len(c.answers)+1, c.answers...)
			waitFor(t, func() bool { return r.b.LoginStatus().State == "expired" })
			if got := r.b.LoginStatus().Reason; got != c.reason {
				t.Fatalf("the expired login's reason %q, want %q", got, c.reason)
			}
			if got := r.polls(); got != len(c.answers) {
				t.Fatalf("the helper polled %d times, want %d", got, len(c.answers))
			}
		})
	}
}

// TestALoginPollsWaitEndsAtTheCodesLifetime: no wait passes the code's lifetime. With 2 s of it
// left, a 503 that grows the interval to 6 s waits what is left, and a code that lapses in that
// wait is polled no more and records the outage before it.
//
// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // its code lapses 2 s of the wall clock after its first wait, and pollLogin reads the wall clock again before the one poll it makes then, so a stall of the process past 2 s between the two leaves no poll, and the row asserts exactly one; the package's parallel tests beside it make such a stall likelier.
func TestALoginPollsWaitEndsAtTheCodesLifetime(t *testing.T) {
	r := newPollRig(t, -2, answering(http.StatusServiceUnavailable, ""))
	waitFor(t, func() bool { return r.b.LoginStatus().State == "expired" })
	got, _ := r.seen()
	if len(got) != 2 || got[0] != time.Second || got[1] > 2*time.Second {
		t.Fatalf("the polls waited %v, want 1 s and then no more than the 2 s left", got)
	}
	if reason := r.b.LoginStatus().Reason; reason != "the broker was unreachable or busy for the last poll" || r.polls() != 1 {
		t.Fatalf("the lapse recorded %q after %d polls, want the last poll named after 1", reason, r.polls())
	}
}

// TestALoginPollHoldsTheBrokersIntervalAndTheCodesLifetime: the poll starts at the broker's
// interval, 1 s at least and 5 s where it names none, and the code lives at most an hour, so long
// where the broker names no lifetime, as the TypeScript device login holds them. A negative
// interval would poll as fast as the broker answers authorization_pending. A longer interval is
// waited whole, as RFC 8628 section 3.5 has it. x/oauth2 reads an interval or a lifetime of 0 as
// none.
//
// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // its 890 s row asserts two whole waits of 890 s on a code of 900 s, and pollLogin waits min(interval, what is left of the code), so a stall of the process past 10 s before the second wait shortens it; the package's parallel tests beside it make such a stall likelier.
func TestALoginPollHoldsTheBrokersIntervalAndTheCodesLifetime(t *testing.T) {
	const s = time.Second
	for _, c := range []struct {
		name     string
		interval any
		want     time.Duration
	}{
		{"a negative interval", -3, s},
		{"an interval of 90 s", 90, 90 * s},
		{"an interval of 0", 0, 5 * s},
		{"no interval", nil, 5 * s},
		{"an interval of 30 s", 30, 30 * s},
		{"an interval of 890 s", 890, 890 * s},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newPollRigNaming(t, map[string]any{"interval": c.interval}, 0, answering(http.StatusBadRequest, "authorization_pending"))
			waitFor(t, func() bool { return r.b.LoginStatus().State == "issued" })
			if got, _ := r.seen(); !slices.Equal(got, []time.Duration{c.want, c.want}) {
				t.Fatalf("the polls waited %v, want %v twice", got, c.want)
			}
		})
	}
	for _, c := range []struct {
		name      string
		expiresIn any
	}{
		{"a lifetime of two hours", 7200},
		{"no lifetime", nil},
		{"a lifetime of 0", 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newPollRigNaming(t, map[string]any{"expires_in": c.expiresIn}, 0)
			waitFor(t, func() bool { return r.b.LoginStatus().State == "issued" })
			if _, until := r.seen(); len(until) != 1 || until[0] > time.Hour || until[0] < time.Hour-time.Since(r.started) {
				t.Fatalf("the first wait had %v of the code left, want an hour less the time since the login started", until)
			}
		})
	}
}

// TestALoginWhoseCodeLapsesBeforeItsFirstPollIsRefused: a code that lapses no later than its first
// poll, the broker's interval on, could never be polled, so Login refuses it at once, before any
// code is returned, starts no poll and records no login, rather than wait the code out and record
// it expired; one that had already lapsed is refused so too. The line names the interval the
// broker named, or none, with the one used where the bounds set it, and what ends the code
// first: the broker's lifetime, the hour this machine polls a code at most where the broker names
// a longer lifetime or none, or the answer's round trip, which x/oauth2 takes off the lifetime.
// It names what must change at the broker, worded from that cause, not asking again, which would
// meet the same answer, but where the round trip ended the code, which a faster answer cures.
//
// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // its wrapped-lifetime rows read x/oauth2's own wall-clock dating of the device authorization against testLoginNow's readings, inside a window of about 210 ms, which the package's parallel tests can take from it.
func TestALoginWhoseCodeLapsesBeforeItsFirstPollIsRefused(t *testing.T) {
	const lapses = `: the code would lapse before its first poll; no machine login works at that broker until `
	const lapsed = `a device code that had lapsed by the time its answer arrived \(a negative lifetime, or one this machine's OAuth library wraps into the past, as it does one of about 292 to 584 years\), with `
	const unwrapped = `, and this machine's OAuth library does not wrap their lifetime into the past, as it wraps none under about 292 years`
	const outlive = `, and then only once its codes outlive its poll interval by more than its answers take to arrive`
	const longer = `a poll interval of 1 s; no machine login works at that broker until its codes live longer than 1 s, the least poll interval this machine keeps` + unwrapped
	const hour = `, and this machine polls a device code for an hour at most` + lapses + `its poll interval is shorter than an hour`
	for _, c := range []struct {
		name   string
		fields map[string]any
		trip   time.Duration
		answer string
	}{
		{"an interval as long as the code", map[string]any{"interval": 900}, 0, `a device code that lives 900 s, with a poll interval of 900 s` + lapses + `its poll interval is shorter than its codes' lifetime` + outlive},
		{"an interval of a day", map[string]any{"interval": 86400}, 0, `a device code that lives 900 s, with a poll interval of 86400 s, so one of 3600 s` + lapses + `its poll interval is shorter than its codes' lifetime` + outlive},
		{"an interval past what a time.Duration holds", map[string]any{"interval": int64(1e12)}, 0, `a device code that lives 900 s, with a poll interval of 1000000000000 s, so one of 3600 s` + lapses + `its poll interval is shorter than its codes' lifetime` + outlive},
		{"no interval and a code of 5 s", map[string]any{"interval": nil, "expires_in": 5}, 0, `a device code that lives 5 s, with no poll interval or one of 0 s, so one of 5 s` + lapses + `it names a poll interval shorter than its codes' lifetime, or its codes live longer than 5 s` + outlive},
		{"no interval and a code of 1 s", map[string]any{"interval": nil, "expires_in": 1}, 0, `a device code that lives 1 s, with no poll interval or one of 0 s, so one of 5 s` + lapses + `its codes live longer than 5 s, or than both 1 s and a poll interval it names` + outlive},
		{"an interval of 0 and a code of 3 s", map[string]any{"interval": 0, "expires_in": 3}, 0, `a device code that lives 3 s, with no poll interval or one of 0 s, so one of 5 s` + lapses + `it names a poll interval shorter than its codes' lifetime, or its codes live longer than 5 s` + outlive},
		{"a negative interval and a code of 1 s", map[string]any{"interval": -3, "expires_in": 1}, 0, `a device code that lives 1 s, with a poll interval of -3 s, so one of 1 s` + lapses + `its codes live longer than 1 s, the least poll interval this machine keeps` + outlive},
		{"an interval of 1 s and a code of 1 s", map[string]any{"interval": 1, "expires_in": 1}, 0, `a device code that lives 1 s, with a poll interval of 1 s` + lapses + `its codes live longer than 1 s, the least poll interval this machine keeps` + outlive},
		{"a round trip longer than the code", map[string]any{"interval": nil, "expires_in": 1}, 1500 * time.Millisecond, `a device code that lives 1 s, with no poll interval or one of 0 s, so one of 5 s, but its answer took \d+\.\d{3} s to arrive, so the code had lapsed; no machine login works at that broker until its codes live longer than 5 s, or than both 1 s and a poll interval it names` + outlive},
		{"codes that outlive only their answers", map[string]any{"interval": nil, "expires_in": 6}, 1500 * time.Millisecond, `a device code that lives 6 s, with no poll interval or one of 0 s, so one of 5 s, but its answer took \d+\.\d{3} s to arrive, which left \d\.\d{3} s of it: the code would lapse before its first poll; a machine login works at that broker where its answer arrives in less than 1 s, or once its codes outlive its poll interval by more than its answers take to arrive`},
		{"a code of two hours and an interval past the hour", map[string]any{"interval": 5000, "expires_in": 7200}, 0, `a poll interval of 5000 s, so one of 3600 s` + hour},
		{"no lifetime and an interval of an hour", map[string]any{"interval": 3600, "expires_in": nil}, 0, `a poll interval of 3600 s` + hour},
		{"a lifetime of 0 and an interval of an hour", map[string]any{"interval": 3600, "expires_in": 0}, 0, `a poll interval of 3600 s` + hour},
		{"a code that had already lapsed", map[string]any{"expires_in": -5}, 0, lapsed + longer},
		{"a lifetime past what a time.Duration holds", map[string]any{"expires_in": int64(1e10)}, 0, lapsed + longer},
		{"a lifetime x/oauth2 wraps forward under the interval", map[string]any{"interval": 1000, "expires_in": int64(18446744974)}, 0, `a device code that lives 90[01] s, with a poll interval of 1000 s` + lapses + `its poll interval is shorter than its codes' lifetime` + outlive},
		{"a lifetime x/oauth2 wraps forward to under a second", map[string]any{"expires_in": int64(18446744074)}, 0, `a device code that lives [01] s, with a poll interval of 1 s(` + lapses + `its codes live longer than 1 s, the least poll interval this machine keeps` + outlive + `|, but its answer took \d+\.\d{3} s to arrive, so the code had lapsed; no machine login works at that broker until its codes live longer than 1 s, the least poll interval this machine keeps` + outlive + `)`},
		{"a code that had already lapsed and an interval past the hour", map[string]any{"interval": 5000, "expires_in": -5}, 0, lapsed + `a poll interval of 5000 s, so one of 3600 s; no machine login works at that broker until its poll interval is shorter than an hour and its codes live longer than it` + unwrapped},
		{"a round trip under a code past the hour and an interval past it", map[string]any{"interval": 7200, "expires_in": 3601}, 1500 * time.Millisecond, `a poll interval of 7200 s, so one of 3600 s` + hour},
		{"a round trip that takes the code's margin", map[string]any{"interval": 1, "expires_in": 2}, 1500 * time.Millisecond, `a device code that lives 2 s, with a poll interval of 1 s, but its answer took \d+\.\d{3} s to arrive, which left (0\.\d{3} s of it: the code would lapse before its first poll|none of it, so the code had lapsed); a machine login works at that broker where its answer arrives in less than 1 s, or once its codes outlive its poll interval by more than its answers take to arrive`},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFakeBroker(t)
			f.mu.Lock()
			f.deviceAuthFields = c.fields
			f.mu.Unlock()
			b := &Broker{URL: cipheraddr.New(f.srv.URL), OperatorFile: operatorFile(t, "ada@example.com"), MachineFile: machineFilePath(t), HTTP: f.srv.Client()}
			t.Cleanup(b.Close)
			if c.trip > 0 {
				const slack = 250 * time.Millisecond
				var t0 time.Time
				reads := 0
				b.testLoginNow = func() time.Time {
					reads++
					if reads == 1 {
						t0 = time.Now().Add(-slack)
						return t0
					}
					return t0.Add(c.trip)
				}
			}
			code, err := b.Login(context.Background(), "host-a")
			if err == nil {
				t.Fatalf("Login answered the code %q, want a refusal", code)
			}
			if want := regexp.MustCompile(`^the broker answered ` + c.answer + `$`); !want.MatchString(err.Error()) {
				t.Fatalf("Login refused with %q, want it to match %s", err, want)
			}
			if state := b.LoginStatus().State; state != "" {
				t.Fatalf("the refused login recorded the state %q, want none", state)
			}
		})
	}
	t.Run("a lifetime of 0 and an interval of 1 s", func(t *testing.T) {
		f := newFakeBroker(t)
		f.mu.Lock()
		f.deviceAuthFields = map[string]any{"expires_in": 0}
		f.mu.Unlock()
		b := &Broker{URL: cipheraddr.New(f.srv.URL), OperatorFile: operatorFile(t, "ada@example.com"), MachineFile: machineFilePath(t), HTTP: f.srv.Client()}
		t.Cleanup(b.Close)
		b.testLoginWait = func(time.Duration, *oauth2.DeviceAuthResponse) {}
		if code, err := b.Login(context.Background(), "host-a"); err != nil || code == "" {
			t.Fatalf("Login answered %q, %v, want a code and no refusal", code, err)
		}
		testwait.Until(t, "the login to issue or expire", func() (loginState, bool) {
			ls := b.LoginStatus()
			return ls, ls.State == "issued" || ls.State == "expired"
		})
	})
	wrappedBroker := func(t *testing.T, roundTrip time.Duration) *Broker {
		t.Helper()
		f := newFakeBroker(t)
		f.mu.Lock()
		f.deviceAuthFields = map[string]any{"expires_in": int64(18446744075)}
		f.mu.Unlock()
		b := &Broker{URL: cipheraddr.New(f.srv.URL), OperatorFile: operatorFile(t, "ada@example.com"), MachineFile: machineFilePath(t), HTTP: f.srv.Client()}
		t.Cleanup(b.Close)
		var t0 time.Time
		reads := 0
		b.testLoginNow = func() time.Time {
			reads++
			if reads == 1 {
				t0 = time.Now()
				return t0
			}
			return t0.Add(roundTrip)
		}
		return b
	}
	t.Run("a lifetime x/oauth2 wraps forward to over a second, answered slowly", func(t *testing.T) {
		b := wrappedBroker(t, 500*time.Millisecond)
		code, err := b.Login(context.Background(), "host-a")
		if err == nil {
			t.Fatalf("Login answered the code %q, want a refusal", code)
		}
		want := regexp.MustCompile(`^the broker answered a device code that lives 1 s, with a poll interval of 1 s` + lapses + `its codes live longer than 1 s, the least poll interval this machine keeps` + outlive + `$`)
		if !want.MatchString(err.Error()) {
			t.Fatalf("Login refused with %q, want it to match %s", err, want)
		}
	})
	t.Run("a lifetime x/oauth2 wraps forward to over a second, answered at once", func(t *testing.T) {
		b := wrappedBroker(t, 0)
		b.testLoginWait = func(time.Duration, *oauth2.DeviceAuthResponse) {}
		if code, err := b.Login(context.Background(), "host-a"); err != nil || code == "" {
			t.Fatalf("Login answered %q, %v, want a code and no refusal", code, err)
		}
		testwait.Until(t, "the login to issue or expire", func() (loginState, bool) {
			ls := b.LoginStatus()
			return ls, ls.State == "issued" || ls.State == "expired"
		})
	})
}

func TestADevicePollReadsItsAnswerAsXOAuth2Does(t *testing.T) {
	t.Parallel()
	const (
		form     = "application/x-www-form-urlencoded"
		text     = "text/plain; charset=utf-8"
		approval = "access_token=a&token_type=DPoP&refresh_token=r&credential_id=lcred-1"
		approved = `{"access_token":"a","token_type":"DPoP","refresh_token":"r","credential_id":"lcred-1"`
	)
	type read struct {
		token  string
		status int
		code   string
		cut    bool
	}
	for _, c := range []struct {
		name   string
		answer pollAnswer
		want   read
	}{
		{"a 200 JSON approval", answeringBody(http.StatusOK, "application/json", approved+"}"), read{token: "a"}},
		{"a 200 form approval", answeringBody(http.StatusOK, form, approval), read{token: "a"}},
		{"a 200 text approval", answeringBody(http.StatusOK, text, approval), read{token: "a"}},
		{"a 201 JSON approval", answeringBody(http.StatusCreated, "application/json", approved+"}"), read{token: "a"}},
		{"a 200 JSON approval whose expires_in is a fraction", answeringBody(http.StatusOK, "application/json", approved+`,"expires_in":900.5}`), read{token: "a"}},
		{"a 400 form slow_down", answeringBody(http.StatusBadRequest, form, "error=slow_down"), read{status: http.StatusBadRequest, code: "slow_down"}},
		{"a 401 text access_denied", answeringBody(http.StatusUnauthorized, text, "error=access_denied"), read{status: http.StatusUnauthorized, code: "access_denied"}},
		{"a 200 naming slow_down", answering(http.StatusOK, "slow_down"), read{status: http.StatusOK, code: "slow_down"}},
		{"a 200 form naming access_denied beside a token", answeringBody(http.StatusOK, form, "error=access_denied&"+approval), read{status: http.StatusOK, code: "access_denied"}},
		{"a 302", func(w http.ResponseWriter) {
			w.Header().Set("Location", "/elsewhere")
			answeringBody(http.StatusFound, "text/html", "<html>moved</html>")(w)
		}, read{status: http.StatusFound}},
		{"a 503 page", answeringBody(http.StatusServiceUnavailable, "text/html", "<html>down</html>"), read{status: http.StatusServiceUnavailable}},
		{"a 400 whose JSON does not parse", answeringBody(http.StatusBadRequest, "application/json", "{"), read{status: http.StatusBadRequest}},
		{"a 200 with no access_token", answeringBody(http.StatusOK, "application/json", `{"token_type":"DPoP","refresh_token":"r"}`), read{}},
		{"a 200 page", answeringBody(http.StatusOK, "text/html", "<html>a portal's sign-in page</html>"), read{}},
		{"a 200 whose JSON does not parse", answeringBody(http.StatusOK, "application/json", "{"), read{}},
		{"a 200 form that does not parse", answeringBody(http.StatusOK, form, "access_token=%zz"), read{}},
		{"a 200 cut off while it is read", cutOff, read{cut: true}},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { c.answer(w) }))
			t.Cleanup(srv.Close)
			cfg := &oauth2.Config{ClientID: "machine-login", Endpoint: oauth2.Endpoint{TokenURL: srv.URL}}
			tok, err := devicePoll(context.Background(), redirects.Refused(srv.Client()), cfg, &oauth2.DeviceAuthResponse{DeviceCode: "device-1"})
			var got read
			var answered *oauth2.RetrieveError
			switch {
			case err == nil:
				got.token = tok.AccessToken
				if id := tok.Extra("credential_id"); id != "lcred-1" {
					t.Fatalf("the approval's credential_id %v, want lcred-1", id)
				}
			case errors.As(err, &answered):
				got.status, got.code = answered.Response.StatusCode, answered.ErrorCode
			default:
				got.cut = errors.Is(err, io.ErrUnexpectedEOF)
			}
			if got != c.want {
				t.Fatalf("devicePoll read %+v (%v), want %+v", got, err, c.want)
			}
		})
	}
}
