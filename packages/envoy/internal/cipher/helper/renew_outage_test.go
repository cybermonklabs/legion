//go:build linux

package helper

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/cipheraddr"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/leasetime"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type outageBroker struct {
	clock            *clocktest.Fake
	start            time.Time
	gapStart, gapEnd time.Duration
	delays           []time.Duration
	timeout          time.Duration
	lease            time.Duration

	mu        sync.Mutex
	attempts  []time.Duration
	renewedOK bool
}

func (b *outageBroker) renewed() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.renewedOK
}

func (b *outageBroker) RoundTrip(*http.Request) (*http.Response, error) {
	at := b.clock.Now().Sub(b.start)
	b.mu.Lock()
	i := len(b.attempts)
	b.attempts = append(b.attempts, at)
	b.mu.Unlock()
	switch {
	case at >= b.gapStart && at < b.gapEnd:
		var delay time.Duration
		if i < len(b.delays) {
			delay = min(max(b.delays[i], 0), b.timeout)
		}
		if delay > 0 {
			b.clock.Advance(delay)
		}
		if delay >= b.timeout {
			return nil, &net.OpError{Op: "read", Net: "tcp", Err: os.ErrDeadlineExceeded}
		}
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}
	case at >= b.lease:
		return reply(http.StatusUnauthorized, map[string]string{"code": "ENROLLMENT_NOT_LIVE", "error": "enrollment is not live"}), nil
	default:
		b.mu.Lock()
		b.renewedOK = true
		b.mu.Unlock()
		return reply(http.StatusOK, map[string]any{"lease_expires_at": b.clock.Now().Add(b.lease)}), nil
	}
}

func reply(status int, body any) *http.Response {
	raw, err := json.Marshal(body)
	if err != nil {
		panic(err)
	}
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(string(raw))),
	}
}

func TestRenewLoopOutlivesAnOutageOnlyAboveTheLeaseBound(t *testing.T) {
	t.Parallel()
	model := leasetime.Production()
	const sweep = 5 * time.Second
	for _, c := range []struct {
		what      string
		lease     time.Duration
		wantLapse bool
	}{
		{"a lease the outage runs out", 45 * time.Second, true},
		{"a lease that outlives it", 180 * time.Second, false},
	} {
		t.Run(c.what, func(t *testing.T) {
			want := model.WorstFor(leasetime.RenewerHelper, c.lease, sweep)
			if want.Survived() == c.wantLapse {
				t.Fatalf("the model renews a lease of %v at %v, which survives %v; this row wants a lapse: %v", c.lease, want.Renewed, want.Survived(), c.wantLapse)
			}
			var delays []time.Duration
			for _, a := range want.Attempts {
				if a.Refused() {
					delays = append(delays, a.Delay())
				}
			}
			sess, err := newSession(os.Getpid(), 0, "runtime-1", "", nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			sess.setEnrolledAt("enrollment-1", sess.identity().Generation)
			fake := clocktest.New(time.Now())
			start := fake.Now()
			broker := &outageBroker{clock: fake, start: start, gapStart: want.GapStart, gapEnd: want.GapEnd, delays: delays, timeout: model.ClientTimeout, lease: c.lease}
			srv := &Server{
				Broker:   &Broker{URL: cipheraddr.New("http://broker.invalid"), HTTP: &http.Client{Transport: broker}},
				Log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
				MinRenew: model.HelperMinRenew,
				Clock:    fake,
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			lapsed := make(chan bool, 1)
			go func() { lapsed <- srv.renewLoop(ctx, sess, start.Add(c.lease), sess.identity().Generation) }()
			ended, got := false, false
			for !ended && !(!c.wantLapse && broker.renewed()) {
				next := testwait.Until(t, "the renew loop to arm its next renewal, end, or renew", func() (time.Time, bool) {
					select {
					case got = <-lapsed:
						ended = true
						return time.Time{}, true
					default:
					}
					armed := fake.Armed()
					if !c.wantLapse && broker.renewed() {
						return time.Time{}, true
					}
					if len(armed) == 0 {
						return time.Time{}, false
					}
					return armed[0], true
				})
				if !next.IsZero() {
					fake.Advance(next.Sub(fake.Now()))
				}
			}
			if c.wantLapse {
				if !got {
					t.Fatal("the renew loop gave up on the session instead of enrolling it again")
				}
			} else {
				if ended {
					if got {
						t.Fatal("the renew loop lapsed the session, want it renewed and held")
					}
					t.Fatal("the renew loop gave up on the session before a renewal got through, want it renewed and held")
				}
				cancel()
				if got := testwait.Receive(t, "the renew loop to return once its context ended", lapsed); got {
					t.Fatal("the renew loop lapsed the session, want it renewed and held")
				}
			}
			broker.mu.Lock()
			defer broker.mu.Unlock()
			if len(broker.attempts) != len(want.Attempts) {
				t.Errorf("the renewer launched %d renewals, at %v; the model walked %d, at %v", len(broker.attempts), broker.attempts, len(want.Attempts), want.Attempts)
			} else {
				for i, at := range broker.attempts {
					if at != want.Attempts[i].At {
						t.Errorf("renewal %d launched at %v; the model launched it at %v", i, at, want.Attempts[i].At)
					}
				}
			}
			if broker.renewedOK == c.wantLapse {
				t.Errorf("a renewal got through: %v; the model's lease ran out first: %v", broker.renewedOK, c.wantLapse)
			}
		})
	}
}
