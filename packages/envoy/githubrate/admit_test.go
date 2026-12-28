package githubrate

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"
)

// repairCeiling is the used count these tests admit repair requests under: 60% of a limit of 15,000.
func repairCeiling(Window) int { return 9000 }

// repairFresh is how recently an answer must have named the strongest count for Admit to take it
// without a reading, in these tests.
const repairFresh = time.Minute

// coreAnswer is GitHub's answer with status and the REST core counter at used of 15,000 with reset.
func coreAnswer(status, used int, reset time.Time) *http.Response {
	header := http.Header{}
	header.Set("X-RateLimit-Resource", Core)
	header.Set("X-RateLimit-Used", strconv.Itoa(used))
	header.Set("X-RateLimit-Limit", "15000")
	header.Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
	return &http.Response{StatusCode: status, Header: header, Body: io.NopCloser(strings.NewReader(`{}`))}
}

// repairAttempt sends one request signed by token, with ticket on its context, through counter's
// counting transport, as the CI repair's transport does for one wire attempt, and GitHub answers it
// with answer. It returns the transport's error.
func repairAttempt(t *testing.T, ctx context.Context, counter *Counter, token string, ticket *Ticket,
	answer func() (*http.Response, error)) error {
	t.Helper()
	ctx = WithRepairTicket(WithCaller(ctx, "ci_repair"), ticket)
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.github.test/repos/acme/app/check-runs/1", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+token)
	response, err := counter.CountingTransport("https://api.github.test", nativeTransport(func(*http.Request) (*http.Response, error) {
		return answer()
	})).RoundTrip(request)
	if response != nil {
		_ = response.Body.Close()
	}
	return err
}

// repairCounter is a Counter on the clock *now with installation 101's token ghs_r registered and
// its REST core counter named at used with reset.
func repairCounter(t *testing.T, now *time.Time, used int, reset time.Time) *Counter {
	t.Helper()
	counter := NewCounterWithClock(func() time.Time { return *now })
	counter.Register("ghs_r", "101")
	if _, err := counter.Observe("101", Core, Bucket{Used: used, Limit: 15000, Reset: reset}); err != nil {
		t.Fatal(err)
	}
	return counter
}

// A repair request is counted once, never zero times, while the Counter records its answer: the
// Counter records the answer and settles the request's charge in one step under its lock.
// Installation 101's REST core counter is at 8,999 of 15,000, one under the 9,000 ceiling, and the
// repair's request is admitted. GitHub answers it at 9,000. An admission that runs under the
// Counter's lock right after the charge settles is refused at the ceiling; right after the round
// trip, before the attempt's end, the count is 9,000 with no charge; and the next admission is
// refused. The controls: a Counter that settled the charge in its own lock section before it
// recorded the answer admits the request in that gap, at 8,999 with no charge; one that settled it
// at the attempt's end shows 9,000 and a charge after the round trip.
func TestARepairRequestIsCountedOnceWhileItsAnswerIsRecorded(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	reset := now.Add(30 * time.Minute)
	counter := repairCounter(t, &now, 8999, reset)
	ticket, res := counter.Admit("101", Core, repairCeiling, repairFresh, false)
	if res.Verdict != Admitted {
		t.Fatalf("the request at 8,999 of 15,000 was answered %v, want it admitted", res.Verdict)
	}
	var between AdmitResult
	counter.settled = func() { _, between = counter.admitLocked("101", Core, repairCeiling, repairFresh, false) }
	if err := repairAttempt(t, t.Context(), counter, "ghs_r", ticket, func() (*http.Response, error) {
		return coreAnswer(http.StatusOK, 9000, reset), nil
	}); err != nil {
		t.Fatal(err)
	}
	counter.settled = nil
	if between.Verdict != AtCeiling {
		t.Errorf("an admission right after the charge settled was answered %v with %d used and %d charges, want the ceiling",
			between.Verdict, between.Window.Used, between.Charges)
	}
	if w, charges, ok := counter.RepairCount("101", Core); !ok || w.Used != 9000 || charges != 0 {
		t.Errorf("right after the round trip the count is %d used and %d charges (%t), want 9,000 and none", w.Used, charges, ok)
	}
	if _, res := counter.Admit("101", Core, repairCeiling, repairFresh, false); res.Verdict != AtCeiling {
		t.Errorf("the next admission was answered %v, want the ceiling", res.Verdict)
	}
}

// Every repair charge ends paid, pending or released. Installation 101's REST core counter is at
// 8,998 of 15,000 and one request is admitted; then each row's attempt runs, and the attempt ends
// as the transport ends it. An answer the Counter counts settles the charge as it is recorded: one
// whose used count rose above the count its reset held pays, and one that may have been charged
// with no rise of its own leaves it pending: a 304, a 404 or a 200 with no rate headers, a cut
// connection after the write, an answer at the count already held or below it, and an answer of
// another installation. A charge the Counter's count did not settle, as for a context it does not
// count, is pending once the attempt ends sent, and released once it ends unsent; a second end
// changes nothing. The controls: a Counter that settled only an answer with rate headers it took
// leaves the 304's and 404's charges open after the round trip; one that released a charge whose
// cut connection it counted, or an attempt that ended sent with no answer counted, holds no charge
// for it.
func TestEveryRepairTicketIsSettledOrReleased(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	reset := start.Add(30 * time.Minute)
	noHeaders := func(status int) func() (*http.Response, error) {
		return func() (*http.Response, error) {
			return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
		}
	}
	answer := func(status, used int) func() (*http.Response, error) {
		return func() (*http.Response, error) { return coreAnswer(status, used, reset), nil }
	}
	names := map[ticketState]string{ticketOpen: "open", ticketPending: "pending", ticketDone: "done"}
	for _, row := range []struct {
		name    string
		token   string
		ctx     func(context.Context) context.Context
		answer  func() (*http.Response, error)
		counted ticketState
		sent    bool
		charges int64
	}{
		{"a 200 with a rise", "ghs_r", nil, answer(http.StatusOK, 8999), ticketDone, true, 0},
		{"a 304", "ghs_r", nil, answer(http.StatusNotModified, 8999), ticketPending, true, 1},
		{"a 404 with no rate headers", "ghs_r", nil, noHeaders(http.StatusNotFound), ticketPending, true, 1},
		{"a 200 with no rate headers", "ghs_r", nil, noHeaders(http.StatusOK), ticketPending, true, 1},
		{"a connection cut after the write", "ghs_r", nil, func() (*http.Response, error) {
			return nil, errors.New("connection reset by peer")
		}, ticketPending, true, 1},
		{"a context the Counter does not count", "ghs_r", WithoutCounting, answer(http.StatusOK, 8999), ticketOpen, true, 1},
		{"an answer at the count already held", "ghs_r", nil, answer(http.StatusOK, 8998), ticketPending, true, 1},
		{"an answer below the count already held", "ghs_r", nil, answer(http.StatusOK, 8997), ticketPending, true, 1},
		{"an answer of another installation", "ghs_o", nil, answer(http.StatusOK, 9005), ticketPending, true, 1},
		{"an attempt not sent", "", nil, nil, ticketOpen, false, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			now := start
			counter := repairCounter(t, &now, 8998, reset)
			counter.Register("ghs_o", "202")
			ticket, res := counter.Admit("101", Core, repairCeiling, repairFresh, false)
			if res.Verdict != Admitted {
				t.Fatalf("the request at 8,998 of 15,000 was answered %v, want it admitted", res.Verdict)
			}
			if row.answer != nil {
				ctx := t.Context()
				if row.ctx != nil {
					ctx = row.ctx(ctx)
				}
				_ = repairAttempt(t, ctx, counter, row.token, ticket, row.answer)
			}
			counter.mu.Lock()
			counted := ticket.state
			counter.mu.Unlock()
			if counted != row.counted {
				t.Errorf("after %s, before the attempt's end, the charge is %s, want %s", row.name, names[counted], names[row.counted])
			}
			ticket.End(row.sent)
			ticket.End(!row.sent)
			if _, charges, _ := counter.RepairCount("101", Core); charges != row.charges {
				t.Errorf("after %s the repair holds %d charges, want %d", row.name, charges, row.charges)
			}
		})
	}
}

// A charge that may have been spent with no answer to say so counts until an hour after its
// attempt ended, though every counter the process knew when it ended has reset, as GitHub can have
// charged a counter of the installation the process had not seen. Row 1: installation 101's
// counters A, at reset R1 10 minutes off, and B, at R2 40 minutes off, a fresh 8,999 of 15,000; the
// repair's request is admitted and its answer is lost. Past R1, with B named again at 8,999, the
// next request is refused at the ceiling. Row 2: only A is known, at 8,999, when the answer is
// lost; 30 seconds before R1, B first names 8,999 at R2. Past R1 the next request is refused; an
// hour after the lost attempt ended, with a fresh 8,999 at a later reset, it is admitted. The
// controls: a charge that expired at the earliest reset after its attempt ended admits the request
// past R1 in row 1; one that expired at the latest reset known when it ended does so in row 2.
func TestAPendingChargeOutlivesEveryCounterItCouldHaveSpent(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	r1, r2 := start.Add(10*time.Minute), start.Add(40*time.Minute)
	admit := func(counter *Counter) AdmitVerdict {
		_, res := counter.Admit("101", Core, repairCeiling, repairFresh, false)
		return res.Verdict
	}
	t.Run("both counters known when the answer is lost", func(t *testing.T) {
		t.Parallel()
		now := start
		counter := repairCounter(t, &now, 100, r1)
		_, _ = counter.Observe("101", Core, Bucket{Used: 8999, Limit: 15000, Reset: r2})
		ticket, res := counter.Admit("101", Core, repairCeiling, repairFresh, false)
		if res.Verdict != Admitted {
			t.Fatalf("the request at 8,999 was answered %v, want it admitted", res.Verdict)
		}
		ticket.End(true)
		now = r1.Add(time.Minute)
		_, _ = counter.Observe("101", Core, Bucket{Used: 8999, Limit: 15000, Reset: r2})
		if got := admit(counter); got != AtCeiling {
			t.Errorf("past R1, with B named again at 8,999 and the lost request ended at the start, the request was answered %v,"+
				" want the ceiling", got)
		}
	})
	t.Run("the second counter first seen after the answer is lost", func(t *testing.T) {
		t.Parallel()
		now := start
		counter := repairCounter(t, &now, 8999, r1)
		ticket, res := counter.Admit("101", Core, repairCeiling, repairFresh, false)
		if res.Verdict != Admitted {
			t.Fatalf("the request at 8,999 was answered %v, want it admitted", res.Verdict)
		}
		ticket.End(true)
		now = r1.Add(-30 * time.Second)
		_, _ = counter.Observe("101", Core, Bucket{Used: 8999, Limit: 15000, Reset: r2})
		now = r1.Add(time.Second)
		if got := admit(counter); got != AtCeiling {
			t.Errorf("past R1, with B first named at 8,999 after the lost request ended, the request was answered %v, want the ceiling", got)
		}
		now = start.Add(PendingChargeLife + time.Second)
		_, _ = counter.Observe("101", Core, Bucket{Used: 8999, Limit: 15000, Reset: now.Add(30 * time.Minute)})
		if got := admit(counter); got != Admitted {
			t.Errorf("an hour after the lost request ended, with a fresh 8,999, the request was answered %v, want it admitted", got)
		}
	})
}

// A charge whose attempt ended after the reset it was admitted under counts from its end: a
// request admitted at 8,999 of 15,000 with reset R loses its connection a second past R, and GitHub
// then names 8,999 with a reset an hour later. The next request is refused at the ceiling. The
// control: a charge that expired at the reset of its admission admits it.
func TestAPendingChargeOutlivesTheResetBeforeItsAttemptEnded(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	reset := start.Add(10 * time.Minute)
	now := start
	counter := repairCounter(t, &now, 8999, reset)
	ticket, res := counter.Admit("101", Core, repairCeiling, repairFresh, false)
	if res.Verdict != Admitted {
		t.Fatalf("the request at 8,999 was answered %v, want it admitted", res.Verdict)
	}
	now = reset.Add(time.Second)
	_ = repairAttempt(t, t.Context(), counter, "ghs_r", ticket, func() (*http.Response, error) {
		return nil, errors.New("connection reset by peer")
	})
	ticket.End(true)
	_, _ = counter.Observe("101", Core, Bucket{Used: 8999, Limit: 15000, Reset: reset.Add(time.Hour)})
	if _, res := counter.Admit("101", Core, repairCeiling, repairFresh, false); res.Verdict != AtCeiling {
		t.Errorf("with 8,999 named after a request cut a second past its admission's reset, the request was answered %v, want the ceiling",
			res.Verdict)
	}
}

// Windows keeps its contract while Admit guards the strongest live count. Installation 7's window
// is at 8,900 with a reset 20 minutes off, and a minute later an answer names 9,000 with a reset 40
// minutes off. At 30 minutes the window has reset, so Windows reports no row; Admit, with the
// 9,000 named 29 minutes ago, asks for a reading. Once an equal 9,000 answer names that reset
// again, Admit refuses at the ceiling. The controls: a Windows that reported the live 9,000 as a
// window reports a row; an Admit that took the 29-minute-old count as fresh refuses before the
// answer.
func TestAWindowThatResetReportsNoRowWhileAdmitHoldsItsLiveCount(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	now := start
	counter := NewCounterWithClock(func() time.Time { return now })
	if _, err := counter.Observe("7", Core, Bucket{Used: 8900, Limit: 15000, Reset: start.Add(20 * time.Minute)}); err != nil {
		t.Fatal(err)
	}
	now = start.Add(time.Minute)
	_, _ = counter.Observe("7", Core, Bucket{Used: 9000, Limit: 15000, Reset: start.Add(40 * time.Minute)})
	now = start.Add(30 * time.Minute)
	if got := counter.Windows("7"); len(got) != 0 {
		t.Errorf("at T+30m, past the window's reset, the windows are %+v, want none", got)
	}
	if _, res := counter.Admit("7", Core, repairCeiling, repairFresh, false); res.Verdict != NeedProbe {
		t.Errorf("with 9,000 named 29 minutes ago, Admit answered %v, want a reading", res.Verdict)
	}
	_, _ = counter.Observe("7", Core, Bucket{Used: 9000, Limit: 15000, Reset: start.Add(40 * time.Minute)})
	if _, res := counter.Admit("7", Core, repairCeiling, repairFresh, false); res.Verdict != AtCeiling {
		t.Errorf("with 9,000 named again now, Admit answered %v, want the ceiling", res.Verdict)
	}
}
