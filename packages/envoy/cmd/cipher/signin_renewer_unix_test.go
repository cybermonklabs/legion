//go:build unix

// packages/envoy/cmd/cipher/signin_renewer_unix_test.go
//
// The sign-in renewer's loop in this process, on a clock of the test's own (signInRenewer's after
// and now) against a broker stand-in: where it stops without a broker answer it can read, how long
// a grant with an end keeps it, a refusal for good, a sign-in leaving the machine, a request the
// broker no longer holds, and the second look at the state that keeps a command's use from being
// lost while the renewer stops. The renewer against the real broker, as the built binary, is
// signin_renewer_linux_test.go's.
package main

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/leasetime"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// renewerClock is a clock that moves only when the renewer sleeps on it: each after(d) moves it on
// by d and fires at once. It fails the test past maxSleeps, so a loop that never stops fails rather
// than spins.
type renewerClock struct {
	t      *testing.T
	mu     sync.Mutex
	at     time.Time
	sleeps int
}

const maxSleeps = 100_000

func (c *renewerClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *renewerClock) after(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	c.at = c.at.Add(d)
	c.sleeps++
	sleeps, at := c.sleeps, c.at
	c.mu.Unlock()
	if sleeps > maxSleeps {
		c.t.Fatalf("the renewer slept %d times, to %s, and never stopped", sleeps, at)
	}
	fired := make(chan time.Time, 1)
	fired <- at
	return fired
}

// unitRenewer is a renewer of ada@example.com's sign-in, whose record names enrollment-1, in a
// store of the test's own, against the broker broker serves, on clk. Its broker reads are bounded
// on the real clock, as a deployed renewer's are, and the test of that bound replaces it. Its
// trade answers a credential that lasts a day, as a machine that trades without fault, and a test
// of the trade replaces it. Its renewal directory is not made, since the renewer makes no
// directory (keptSignIn.prepare is a command's), so a row that does not call holdLock, which
// makes one, begins its log with the line that says it could not record its pid.
func unitRenewer(t *testing.T, clk *renewerClock, broker http.Handler) (*signInRenewer, *strings.Builder) {
	t.Helper()
	server := httptest.NewServer(broker)
	t.Cleanup(server.Close)
	key, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	store := cipherclient.SignInStore{Dir: t.TempDir()}
	const person = "ada@example.com"
	if err := store.Write(cipherclient.SignInRecord{
		Person: person, Issuer: "https://accounts.google.com", ClientID: "device-client", RefreshToken: "not-a-secret-refresh-token",
		BoxKey: string(keyPEM(key)), Thumbprint: thumbprint, EnrollmentID: "enrollment-1", SignedInAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	var log strings.Builder
	return &signInRenewer{
		renewal: keptSignIn{person: person, record: store.Path(person), dir: store.RenewalDir(person)},
		store:   store, broker: newClient(cipheraddr.New(server.URL)), stderr: &log,
		trade: func(context.Context, cipherclient.SignInRecord, *ecdsa.PrivateKey) (time.Time, error) {
			return clk.now().Add(24 * time.Hour), nil
		},
		after: clk.after, now: clk.now, bounds: clock.Real(), release: func() {},
	}, &log
}

// TestARenewerKeepsItsSignInsCredentialLive: the broker renews a sign-in's session only while
// its credential is live, and the credential lasts an hour from each trade. The stand-in broker
// refuses a renewal, 401 ENROLLMENT_NOT_LIVE, once the credential's expiry has passed. Rows:
// every trade goes through, so the renewer keeps the enrollment for the five hours a grant keeps
// it, trading at its start and each time a third of the credential's life has passed; every
// trade after the first fails, as for a person whose Google account was suspended, so the
// credential lapses within its hour after several tries, the broker refuses the renewal, and the
// renewer exits 76; the machine is told of no sign-in client, so it tries once, says so, and the
// enrollment ends at the expiry its registration gave it; and the broker's answer names no expiry,
// or one already past, which no retry mends, so the renewer says so once, trades no more, and
// exits 76 once the credential its one trade moved lapses.
func TestARenewerKeepsItsSignInsCredentialLive(t *testing.T) {
	t.Parallel()
	const lease, life = 15 * time.Minute, time.Hour
	for _, row := range []struct {
		name  string
		trade func(n int) error
		// answered is the expiry a trade that went through names, given the one it moved the
		// credential to; nil names that one.
		answered              func(now, moved time.Time) time.Time
		wantCode              int
		wantLog               string
		ranAtLeast, ranAtMost time.Duration
		tradesAtLeast         int
		tradesAtMost          int
	}{
		{name: "every trade goes through", wantCode: 0, wantLog: "stopped: nothing has used it",
			trade:      func(int) error { return nil },
			ranAtLeast: 5 * time.Hour, ranAtMost: 5*time.Hour + lease, tradesAtLeast: 14, tradesAtMost: 17},
		// The first trade moves the expiry to an hour on; the next is due 20 minutes later, and
		// the rest are retries. A retry once the smaller of a third of the lease and a third of the
		// credential's remaining life has passed makes 17 of them before the credential lapses (18
		// trades in all); one at a third of the lease alone makes 8 (9 in all).
		{name: "every trade after the first fails", wantCode: exitRenewRefused, wantLog: "the trade of the person's identity failed",
			trade: func(n int) error {
				if n == 1 {
					return nil
				}
				return errors.New("renew the sign-in at https://accounts.google.com: invalid_grant")
			},
			ranAtLeast: life, ranAtMost: life + lease/3 + time.Minute, tradesAtLeast: 16, tradesAtMost: 20},
		{name: "no sign-in client", wantCode: exitRenewRefused, wantLog: "this machine cannot trade the person's identity",
			trade: func(int) error {
				return &unrenewableSignIn{reason: "this machine is told of no sign-in client", why: "no sign-in client is set"}
			},
			ranAtLeast: life, ranAtMost: life + lease/3 + time.Minute, tradesAtLeast: 1, tradesAtMost: 1},
		// The broker moves the credential at each trade but its answer names no expiry: the
		// renewer says so once and trades no more, so the credential lapses an hour after that one
		// trade and the broker refuses the next renewal.
		{name: "the answer names no expiry", wantCode: exitRenewRefused, wantLog: "the trade of the person's identity got an answer no retry mends",
			trade:      func(int) error { return nil },
			answered:   func(time.Time, time.Time) time.Time { return time.Time{} },
			ranAtLeast: life, ranAtMost: life + lease/3 + time.Minute, tradesAtLeast: 1, tradesAtMost: 1},
		{name: "the answer names an expiry already past", wantCode: exitRenewRefused, wantLog: "already past",
			trade:      func(int) error { return nil },
			answered:   func(now, _ time.Time) time.Time { return now.Add(-time.Minute) },
			ranAtLeast: life, ranAtMost: life + lease/3 + time.Minute, tradesAtLeast: 1, tradesAtMost: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			clock := &renewerClock{t: t, at: time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)}
			start := clock.now()
			var mu sync.Mutex
			// expires is the credential's expiry at the broker: the registration's, an hour from
			// the start, and moved by each trade that goes through.
			expires, trades, refusals := start.Add(life), 0, 0
			mux := http.NewServeMux()
			mux.HandleFunc("POST /v1/enrollments/enrollment-1/renew", func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				lapsed := !clock.now().Before(expires)
				if lapsed {
					refusals++
				}
				mu.Unlock()
				if lapsed {
					notLive(w, r)
					return
				}
				renewsFor(clock, lease)(w, r)
			})
			mux.HandleFunc("GET /v1/enrollments/self", func(w http.ResponseWriter, _ *http.Request) {
				writeJSON(w, map[string]any{"enrollment_id": "enrollment-1", "kind": "session", "lease_expires_at": clock.now().Add(lease),
					"grants": []map[string]any{{"grant_id": "grant-1", "request_id": "request-1", "expires_at": start.Add(5 * time.Hour)}}})
			})
			renewer, log := unitRenewer(t, clock, mux)
			renewer.trade = func(context.Context, cipherclient.SignInRecord, *ecdsa.PrivateKey) (time.Time, error) {
				mu.Lock()
				defer mu.Unlock()
				trades++
				if err := row.trade(trades); err != nil {
					return time.Time{}, err
				}
				expires = clock.now().Add(life)
				if row.answered != nil {
					return row.answered(clock.now(), expires), nil
				}
				return expires, nil
			}
			holdLock(t, renewer)
			// No command used the sign-in after the start: the grant alone keeps the enrollment.
			if err := os.Chtimes(renewer.renewal.path(renewalUsedFile), start, start); err != nil {
				t.Fatal(err)
			}
			if code := runSignInRenewer(context.Background(), renewer); code != row.wantCode {
				t.Fatalf("run = %d, want %d (log %q)", code, row.wantCode, log.String())
			}
			if ran := clock.now().Sub(start); ran < row.ranAtLeast || ran > row.ranAtMost {
				t.Fatalf("the renewer stopped after %s, want from %s to %s (log %q)", ran, row.ranAtLeast, row.ranAtMost, log.String())
			}
			if trades < row.tradesAtLeast || trades > row.tradesAtMost {
				t.Fatalf("the renewer traded %d times, want from %d to %d (log %q)", trades, row.tradesAtLeast, row.tradesAtMost, log.String())
			}
			if row.wantCode == 0 && refusals != 0 {
				t.Fatalf("the broker refused %d renewals for a lapsed credential; want none while every trade goes through (log %q)", refusals, log.String())
			}
			if !strings.Contains(log.String(), row.wantLog) {
				t.Fatalf("the log %q; want %q", log.String(), row.wantLog)
			}
		})
	}
}

// TestANewSignInIsTradedWhereTheLastOneCouldNotBe: what the renewer knows of a sign-in's
// credential is about one box key. The first sign-in's trade cannot be made (no sign-in client
// for it), so the renewer trades no more for it; the person signs in again, which writes a record
// with a box key and an enrollment of its own, and the renewer, renewing the new enrollment,
// trades the new sign-in: what it learnt of the old box key is not carried to the new one.
func TestANewSignInIsTradedWhereTheLastOneCouldNotBe(t *testing.T) {
	t.Parallel()
	const lease = 15 * time.Minute
	clock := &renewerClock{t: t, at: time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)}
	start := clock.now()
	var mu sync.Mutex
	var renewer *signInRenewer
	renewals := map[string]int{}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/enrollments/{id}/renew", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		renewals[r.PathValue("id")]++
		signInAgain := r.PathValue("id") == "enrollment-1" && renewals["enrollment-1"] == 3
		mu.Unlock()
		if signInAgain {
			key, err := proof.NewKey()
			if err != nil {
				t.Error(err)
			}
			thumbprint, err := proof.Thumbprint(&key.PublicKey)
			if err != nil {
				t.Error(err)
			}
			if err := renewer.store.Write(cipherclient.SignInRecord{
				Person: renewer.renewal.person, Issuer: "https://accounts.google.com", ClientID: "device-client", RefreshToken: "not-a-secret-refresh-token",
				BoxKey: string(keyPEM(key)), Thumbprint: thumbprint, EnrollmentID: "enrollment-2", SignedInAt: clock.now().UTC(),
			}); err != nil {
				t.Error(err)
			}
		}
		renewsFor(clock, lease)(w, r)
	})
	mux.HandleFunc("GET /v1/enrollments/self", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"enrollment_id": "enrollment-1", "kind": "session", "lease_expires_at": clock.now().Add(lease),
			"grants": []map[string]any{{"grant_id": "grant-1", "request_id": "request-1", "expires_at": start.Add(time.Hour)}}})
	})
	renewer, log := unitRenewer(t, clock, mux)
	first, err := renewer.store.Read(renewer.renewal.record)
	if err != nil {
		t.Fatal(err)
	}
	tradesFor := map[string]int{}
	renewer.trade = func(_ context.Context, record cipherclient.SignInRecord, _ *ecdsa.PrivateKey) (time.Time, error) {
		mu.Lock()
		defer mu.Unlock()
		tradesFor[record.EnrollmentID]++
		if record.Thumbprint == first.Thumbprint {
			return time.Time{}, &unrenewableSignIn{reason: "this machine is told of no sign-in client", why: "no sign-in client is set"}
		}
		return clock.now().Add(time.Hour), nil
	}
	holdLock(t, renewer)
	if err := os.Chtimes(renewer.renewal.path(renewalUsedFile), start, start); err != nil {
		t.Fatal(err)
	}
	if code := runSignInRenewer(context.Background(), renewer); code != 0 {
		t.Fatalf("run = %d, want 0 once the grant has ended (log %q)", code, log.String())
	}
	mu.Lock()
	defer mu.Unlock()
	if renewals["enrollment-2"] == 0 {
		t.Fatalf("the renewer never renewed the new sign-in's enrollment (renewals %v, log %q)", renewals, log.String())
	}
	if tradesFor["enrollment-1"] != 1 {
		t.Fatalf("the first sign-in was traded %d times; want once, the try that found no sign-in client (log %q)", tradesFor["enrollment-1"], log.String())
	}
	if tradesFor["enrollment-2"] == 0 {
		t.Fatalf("the new sign-in was never traded: what the renewer learnt of the old box key was carried to the new one (log %q)", log.String())
	}
}

// renewsFor answers a renewal with a lease of lease from clock's now, as the broker does.
func renewsFor(clock *renewerClock, lease time.Duration) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"lease_expires_at": clock.now().Add(lease)})
	}
}

// unavailable answers 503, a failure a retry may cure.
func unavailable(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusServiceUnavailable)
	_, _ = w.Write([]byte(`{"code":"UNAVAILABLE","error":"the broker is not serving"}`))
}

// TestARenewerThatCannotRenewStopsAtTheBlindLimit: a renewer whose renewals fail retries at renew's
// backoff and stops once none got through for the blind limit, rather than retry forever on a
// machine whose broker went away. Rows: every renewal fails, so it stops 30 minutes on; the first
// renewal granted an hour's lease, so it stops two leases after that renewal, not 30 minutes; and a
// command used the sign-in as the limit came, so the stop sees the use and the renewer tries once
// more before it stops.
func TestARenewerThatCannotRenewStopsAtTheBlindLimit(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name         string
		firstLease   time.Duration // the first renewal's lease; 0 where it fails too
		useAtLimit   bool
		wantStop     string
		ranAtLeast   time.Duration
		ranAtMost    time.Duration
		triesAfterUs int
	}{
		{name: "every renewal fails", wantStop: "stopped: no renewal of enrollment enrollment-1 got through for 30m", ranAtLeast: renewerBlindLimit, ranAtMost: renewerBlindLimit + time.Minute},
		{name: "a lease of an hour", firstLease: time.Hour, wantStop: "stopped: no renewal of enrollment enrollment-1 got through for 2h0", ranAtLeast: 2 * time.Hour, ranAtMost: 2*time.Hour + time.Minute},
		{name: "a use as the limit comes", useAtLimit: true, wantStop: "stopped: no renewal of enrollment enrollment-1 got through for 30m", ranAtLeast: renewerBlindLimit, ranAtMost: renewerBlindLimit + time.Minute, triesAfterUs: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			clock := &renewerClock{t: t, at: time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)}
			start := clock.now()
			var renewer *signInRenewer
			tries, triesAfterUse, used := 0, 0, false
			renewer, log := unitRenewer(t, clock, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				tries++
				if used {
					triesAfterUse++
				}
				if tries == 1 && row.firstLease > 0 {
					renewsFor(clock, row.firstLease)(w, r)
					return
				}
				if row.useAtLimit && !used && clock.now().Sub(start) >= renewerBlindLimit {
					used = true
					later := time.Now().Add(time.Minute)
					_ = os.Chtimes(renewer.renewal.path(renewalUsedFile), later, later)
				}
				unavailable(w, r)
			}))
			holdLock(t, renewer)
			if err := os.Chtimes(renewer.renewal.path(renewalUsedFile), time.Unix(0, 0), time.Unix(0, 0)); err != nil {
				t.Fatal(err)
			}
			if code := runSignInRenewer(context.Background(), renewer); code != 1 {
				t.Fatalf("run = %d, want 1 (log %q)", code, log.String())
			}
			if ran := clock.now().Sub(start); ran < row.ranAtLeast || ran > row.ranAtMost {
				t.Fatalf("the renewer stopped after %s, want from %s to %s (log %q)", ran, row.ranAtLeast, row.ranAtMost, log.String())
			}
			if !strings.Contains(log.String(), row.wantStop) {
				t.Fatalf("the log %q; want %q", log.String(), row.wantStop)
			}
			if triesAfterUse != row.triesAfterUs {
				t.Fatalf("the renewer tried %d times after the use; want %d: a stop reads the state again and goes on for a use it did not see (log %q)", triesAfterUse, row.triesAfterUs, log.String())
			}
		})
	}
}

// TestARetriedRenewalAsksTheBrokerNothingElse: whether the machine needs the enrollment is asked
// once a cycle, so a failed renewal is retried at once at renew's backoff, without the broker reads
// first; each of those reads may take a third of the lease. Here each renewal after the first fails
// three times before it goes through, and a grant with an end 25 minutes on keeps the enrollment.
func TestARetriedRenewalAsksTheBrokerNothingElse(t *testing.T) {
	t.Parallel()
	const lease = 15 * time.Minute
	clock := &renewerClock{t: t, at: time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)}
	start := clock.now()
	var mu sync.Mutex
	attempts, renewed, selfReads := 0, 0, 0
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/enrollments/enrollment-1/renew", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		attempts++
		fail := attempts > 1 && attempts%4 != 1
		if !fail {
			renewed++
		}
		mu.Unlock()
		if fail {
			unavailable(w, r)
			return
		}
		renewsFor(clock, lease)(w, r)
	})
	mux.HandleFunc("GET /v1/enrollments/self", func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		selfReads++
		mu.Unlock()
		writeJSON(w, map[string]any{"enrollment_id": "enrollment-1", "kind": "session", "lease_expires_at": clock.now().Add(lease),
			"grants": []map[string]any{{"grant_id": "grant-1", "request_id": "request-1", "expires_at": start.Add(25 * time.Minute)}}})
	})
	renewer, log := unitRenewer(t, clock, mux)
	if code := runSignInRenewer(context.Background(), renewer); code != 0 {
		t.Fatalf("run = %d, want 0 once the grant ended (log %q)", code, log.String())
	}
	// One read for each cycle after the first: each renewal that went through but the first, and
	// the look that stopped the renewer.
	if renewed < 3 || selfReads != renewed {
		t.Fatalf("%d renewals went through, of %d attempts, and the broker answered %d reads of the grants; want a read for each renewal after the first and one to stop, %d (log %q)",
			renewed, attempts, selfReads, renewed, log.String())
	}
}

// TestARenewerStopsByWhatTheBrokerSaysOnceUseIsOld: once no command used the sign-in for a lease,
// the renewer asks the broker. Rows: no grant and no request, so it stops at once; a grant with no
// end, which lasts until its session ends, so it stops at once too; a grant with an end two hours
// on, so it renews until that end and then stops; and a broker whose answer it cannot read, so it
// renews for renewerBlindLimit and then stops.
func TestARenewerStopsByWhatTheBrokerSaysOnceUseIsOld(t *testing.T) {
	t.Parallel()
	const lease = 15 * time.Minute
	rows := []struct {
		name       string
		grantFor   time.Duration // a grant whose end is this far from the start; 0 for none, -1 for one with no end
		selfFails  bool
		wantCode   int
		wantStop   string
		ranAtLeast time.Duration
		ranAtMost  time.Duration
	}{
		{name: "nothing live", wantCode: 0, wantStop: "stopped: nothing has used it for 15m0s", ranAtMost: lease},
		{name: "a grant with no end", grantFor: -1, wantCode: 0, wantStop: "stopped: nothing has used it for 15m0s", ranAtMost: lease},
		{name: "a grant with an end", grantFor: 2 * time.Hour, wantCode: 0, wantStop: "stopped: nothing has used it for 15m0s", ranAtLeast: 2 * time.Hour, ranAtMost: 2*time.Hour + lease},
		{name: "an answer it cannot read", selfFails: true, wantCode: 1, wantStop: "stopped: for 30m0s no answer of the broker said whether anything needs enrollment enrollment-1", ranAtLeast: renewerBlindLimit, ranAtMost: renewerBlindLimit + lease},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			clock := &renewerClock{t: t, at: time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)}
			start := clock.now()
			mux := http.NewServeMux()
			mux.HandleFunc("POST /v1/enrollments/enrollment-1/renew", renewsFor(clock, lease))
			mux.HandleFunc("GET /v1/enrollments/self", func(w http.ResponseWriter, r *http.Request) {
				if row.selfFails {
					unavailable(w, r)
					return
				}
				grants := []map[string]any{}
				switch {
				case row.grantFor < 0:
					grants = append(grants, map[string]any{"grant_id": "grant-1", "request_id": "request-1", "expires_at": nil})
				case row.grantFor > 0:
					grants = append(grants, map[string]any{"grant_id": "grant-1", "request_id": "request-1", "expires_at": start.Add(row.grantFor)})
				}
				writeJSON(w, map[string]any{"enrollment_id": "enrollment-1", "kind": "session", "lease_expires_at": clock.now().Add(lease), "grants": grants})
			})
			renewer, log := unitRenewer(t, clock, mux)
			if code := runSignInRenewer(context.Background(), renewer); code != row.wantCode {
				t.Fatalf("run = %d, want %d (log %q)", code, row.wantCode, log.String())
			}
			if ran := clock.now().Sub(start); ran < row.ranAtLeast || ran > row.ranAtMost {
				t.Fatalf("the renewer stopped after %s, want from %s to %s (log %q)", ran, row.ranAtLeast, row.ranAtMost, log.String())
			}
			if !strings.Contains(log.String(), row.wantStop) {
				t.Fatalf("the log %q; want %q", log.String(), row.wantStop)
			}
		})
	}
}

// TestASlowBrokerReadDoesNotHoldTheRenewal: a broker that holds the renewer's read of its grants
// unanswered costs each renewal a third of the lease at most, so the renewal still goes out before
// the lease lapses, and goes on going out while the read hangs. The reads' bound runs on a clock of
// the test's own (signInRenewer's bounds), and the renewer's sleeps on another (after and now), so
// no step waits in real time. At each of four held reads the renewer has armed exactly one bound,
// a third of the lease on, and sent no renewal since the read went out; once the test moves the
// clock to that bound, the next renewal goes out.
func TestASlowBrokerReadDoesNotHoldTheRenewal(t *testing.T) {
	t.Parallel()
	const lease = 1500 * time.Millisecond
	bound := leasetime.RenewAfter(lease)
	clock := &renewerClock{t: t, at: time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)}
	bounds := clocktest.New(clock.now())
	var mu sync.Mutex
	renewals := 0
	renewed := func() int {
		mu.Lock()
		defer mu.Unlock()
		return renewals
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/enrollments/enrollment-1/renew", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		renewals++
		mu.Unlock()
		renewsFor(clock, lease)(w, r)
	})
	// Each read of the grants tells the test it came, unless its request ends first, and is then
	// held until its request ends: at its bound, or at the renewer's end.
	reads := make(chan struct{})
	mux.HandleFunc("GET /v1/enrollments/self", func(_ http.ResponseWriter, r *http.Request) {
		select {
		case reads <- struct{}{}:
		case <-r.Context().Done():
			return
		}
		<-r.Context().Done()
	})
	renewer, log := unitRenewer(t, clock, mux)
	// With no Timeout of its own, only need()'s bound can end a held read.
	renewer.broker.http.Timeout = 0
	renewer.bounds = bounds
	ctx, cancel := context.WithCancel(context.Background())
	// A row that fails ends the renewer too, so its held read ends and the stand-in can close.
	defer cancel()
	done := make(chan int, 1)
	go func() { done <- runSignInRenewer(ctx, renewer) }()
	// The first cycle renews without a read, since no lease is known yet; each later cycle reads
	// the grants and then renews. So read n comes after renewal n, and renewal n+1 goes out only
	// once read n's bound has passed.
	for read := 1; read <= 4; read++ {
		testwait.Receive(t, fmt.Sprintf("the renewer's read %d of the grants", read), reads)
		if n := renewed(); n != read {
			t.Fatalf("read %d of the grants came after %d renewals, want %d: one renewal before each read", read, n, read)
		}
		// need arms its bound before it sends the read, so the bound is armed now.
		if armed, want := bounds.Armed(), bounds.Now().Add(bound); len(armed) != 1 || !armed[0].Equal(want) {
			t.Fatalf("while the broker holds read %d the renewer has armed %v on its bounds clock, want only %s (a third of the %s lease after %s)", read, armed, want, lease, bounds.Now())
		}
		if n := renewed(); n != read {
			t.Fatalf("renewal %d went out while read %d of the grants was held, before its bound", n, read)
		}
		bounds.Advance(bound)
		if n := testwait.Until(t, fmt.Sprintf("renewal %d once read %d's bound passed", read+1, read), func() (int, bool) {
			n := renewed()
			return n, n > read
		}); n != read+1 {
			t.Fatalf("%d renewals once read %d's bound passed, want %d", n, read, read+1)
		}
	}
	cancel()
	if code := testwait.Receive(t, "the renewer to end once cancelled", done); code != 0 {
		t.Fatalf("run = %d, want 0 once cancelled (log %q)", code, log.String())
	}
}

// TestAStoppingRenewerTakesTheLockBackForWhatItDidNotSee: a renewer that decided to stop lets its
// lock go and reads the state again. A use a command wrote after the renewer read the state, a
// request it recorded, or another enrollment it registered and wrote to the record, makes the
// renewer take the lock back and go on, since that command found the lock held and started no
// renewer. With nothing new, the renewer stops and the lock is free.
func TestAStoppingRenewerTakesTheLockBackForWhatItDidNotSee(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name     string
		write    func(t *testing.T, r *signInRenewer)
		wantGoOn bool
	}{
		{name: "nothing new", write: func(*testing.T, *signInRenewer) {}},
		{name: "a later use", wantGoOn: true, write: func(t *testing.T, r *signInRenewer) {
			later := time.Now().Add(time.Minute)
			if err := os.Chtimes(r.renewal.path(renewalUsedFile), later, later); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "a new pending request", wantGoOn: true, write: func(t *testing.T, r *signInRenewer) {
			if err := os.WriteFile(r.renewal.path(renewalPendingDir)+"/request-2", nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "another enrollment", wantGoOn: true, write: func(t *testing.T, r *signInRenewer) {
			rewriteEnrollment(t, r, "enrollment-2")
		}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			clock := &renewerClock{t: t, at: time.Now()}
			renewer, _ := unitRenewer(t, clock, http.NotFoundHandler())
			holdLock(t, renewer)
			decided := renewer.state()
			row.write(t, renewer)

			goesOn := renewer.stop(decided.movedOn)
			defer renewer.release()
			if goesOn != row.wantGoOn {
				t.Fatalf("stop = go on %v, want %v", goesOn, row.wantGoOn)
			}
			probe, held, err := tryRenewerLock(renewer.renewal.path(renewalLockFile), false)
			if err != nil {
				t.Fatal(err)
			}
			if probe != nil {
				probe()
			}
			if held != row.wantGoOn {
				t.Fatalf("after stop the lock is held %v, want %v: the renewer holds it exactly when it goes on", held, row.wantGoOn)
			}
		})
	}
}

// holdLock makes r's renewal directory as a command does, and has r hold its lock as a renewer
// does.
func holdLock(t *testing.T, r *signInRenewer) {
	t.Helper()
	if err := r.renewal.prepare(); err != nil {
		t.Fatal(err)
	}
	release, held, err := tryRenewerLock(r.renewal.path(renewalLockFile), true)
	if err != nil || held {
		t.Fatalf("take the renewer's lock: held %v, %v", held, err)
	}
	r.release = release
}

// rewriteEnrollment writes r's sign-in record again naming enrollmentID, as a command that
// registered the next enrollment does.
func rewriteEnrollment(t *testing.T, r *signInRenewer, enrollmentID string) {
	t.Helper()
	record, err := r.store.Read(r.renewal.record)
	if err != nil {
		t.Fatal(err)
	}
	record.EnrollmentID = enrollmentID
	if err := r.store.Write(record); err != nil {
		t.Fatal(err)
	}
}

// notLive answers a renewal as the broker answers one of an enrollment it ended: 401
// ENROLLMENT_NOT_LIVE, a refusal for good.
func notLive(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusUnauthorized)
	_, _ = w.Write([]byte(`{"code":"ENROLLMENT_NOT_LIVE","error":"enrollment not live"}`))
}

// TestARenewerRefusedForGoodRenewsThatEnrollmentOnce: the broker refuses enrollment-1 for good,
// as after a person revoked the sign-in. Rows: a command uses the sign-in between the renewer's
// decision and its stop, so the stop sees a later use; the renewer still sends the refused
// enrollment once and exits 76, since that command registers the next enrollment itself. And a
// command registered enrollment-2 meanwhile and wrote it to the record: the renewer renews that
// one. The refused enrollment is recorded in the lock file, so a renewer started later sends it
// no more, and no command starts one for it.
//
//nolint:paralleltest // it replaces the package variable launchRenewer, which the commands of the package's other tests call.
func TestARenewerRefusedForGoodRenewsThatEnrollmentOnce(t *testing.T) {
	t.Run("a use meanwhile", func(t *testing.T) {
		clock := &renewerClock{t: t, at: time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)}
		var renewer *signInRenewer
		var mu sync.Mutex
		refusals := 0
		mux := http.NewServeMux()
		mux.HandleFunc("POST /v1/enrollments/enrollment-1/renew", func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			refusals++
			n := refusals
			mu.Unlock()
			if n <= 3 {
				// A command used the sign-in after the renewer read the state; bounded, so a
				// renewer that goes on for it ends after three rather than spin.
				later := time.Now().Add(time.Duration(n) * time.Minute)
				_ = os.Chtimes(renewer.renewal.path(renewalUsedFile), later, later)
			}
			notLive(w, r)
		})
		renewer, log := unitRenewer(t, clock, mux)
		holdLock(t, renewer)
		if code := runSignInRenewer(context.Background(), renewer); code != exitRenewRefused {
			t.Fatalf("run = %d, want %d (log %q)", code, exitRenewRefused, log.String())
		}
		if refusals != 1 {
			t.Fatalf("the renewer sent the refused enrollment %d times; want once (log %q)", refusals, log.String())
		}
		if got := renewer.renewal.refused(); got != "enrollment-1" {
			t.Fatalf("the lock file records %q as refused; want enrollment-1", got)
		}

		// A renewer started after it sends the refused enrollment nothing.
		later, laterLog := unitRenewer(t, clock, mux)
		later.renewal, later.store = renewer.renewal, renewer.store
		holdLock(t, later)
		if code := runSignInRenewer(context.Background(), later); code != exitRenewRefused || refusals != 1 {
			t.Fatalf("a later renewer: run = %d after %d refusals; want %d with none more (log %q)", code, refusals, exitRenewRefused, laterLog.String())
		}
		// And no command starts one for it; one for the next enrollment, it does.
		launches := 0
		launch := launchRenewer
		launchRenewer = func(keptSignIn) error { launches++; return nil }
		defer func() { launchRenewer = launch }()
		if err := renewer.renewal.ensureRenewer(); err != nil || launches != 0 {
			t.Fatalf("ensureRenewer for the refused enrollment: %v, %d launches; want none", err, launches)
		}
		rewriteEnrollment(t, renewer, "enrollment-2")
		if err := renewer.renewal.ensureRenewer(); err != nil || launches != 1 {
			t.Fatalf("ensureRenewer for the next enrollment: %v, %d launches; want one", err, launches)
		}
	})
	t.Run("the next enrollment meanwhile", func(t *testing.T) {
		start := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
		clock := &renewerClock{t: t, at: start}
		var renewer *signInRenewer
		var mu sync.Mutex
		renewed := map[string]int{}
		mux := http.NewServeMux()
		mux.HandleFunc("POST /v1/enrollments/enrollment-1/renew", func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			renewed["enrollment-1"]++
			mu.Unlock()
			rewriteEnrollment(t, renewer, "enrollment-2")
			notLive(w, r)
		})
		mux.HandleFunc("POST /v1/enrollments/enrollment-2/renew", func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			renewed["enrollment-2"]++
			mu.Unlock()
			renewsFor(clock, 15*time.Minute)(w, r)
		})
		mux.HandleFunc("GET /v1/enrollments/self", func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, map[string]any{"enrollment_id": "enrollment-2", "kind": "session", "lease_expires_at": clock.now().Add(15 * time.Minute), "grants": []any{}})
		})
		renewer, log := unitRenewer(t, clock, mux)
		holdLock(t, renewer)
		// The command's use is at the clock's start, so the renewer stops once a lease of that
		// clock has passed with nothing live.
		if err := os.Chtimes(renewer.renewal.path(renewalUsedFile), start, start); err != nil {
			t.Fatal(err)
		}
		if code := runSignInRenewer(context.Background(), renewer); code != 0 {
			t.Fatalf("run = %d, want 0 once nothing needs enrollment-2 (log %q)", code, log.String())
		}
		if renewed["enrollment-1"] != 1 || renewed["enrollment-2"] < 1 {
			t.Fatalf("renewals %v; want enrollment-1 once and then enrollment-2 (log %q)", renewed, log.String())
		}
	})
}

// TestARenewerStopsWithinItsPollOfTheSignInLeavingTheMachine: a sign-in taken off the machine
// stops its renewer within renewerPoll, not a third of the lease (5 minutes here).
func TestARenewerStopsWithinItsPollOfTheSignInLeavingTheMachine(t *testing.T) {
	t.Parallel()
	clock := &renewerClock{t: t, at: time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)}
	var renewer *signInRenewer
	var removedAt time.Time
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/enrollments/enrollment-1/renew", func(w http.ResponseWriter, r *http.Request) {
		renewsFor(clock, 15*time.Minute)(w, r)
		removedAt = clock.now()
		_ = os.Remove(renewer.renewal.record)
	})
	renewer, log := unitRenewer(t, clock, mux)
	if code := runSignInRenewer(context.Background(), renewer); code != 0 {
		t.Fatalf("run = %d, want 0 (log %q)", code, log.String())
	}
	if took := clock.now().Sub(removedAt); took > renewerPoll {
		t.Fatalf("the renewer stopped %s after the record went; want %s at most (log %q)", took, renewerPoll, log.String())
	}
	if !strings.Contains(log.String(), "stopped: the sign-in is no longer on this machine") {
		t.Fatalf("the log %q; want the line that says the sign-in is gone", log.String())
	}
}

// TestARequestTheBrokerNoLongerHoldsIsForgotten: a recorded request the broker answers 404 (it
// holds none such) or 403 (not this session's), or answers decided, keeps the enrollment no
// longer: its file is removed, and with nothing else live the renewer stops at its first look.
func TestARequestTheBrokerNoLongerHoldsIsForgotten(t *testing.T) {
	t.Parallel()
	const lease = 15 * time.Minute
	for _, row := range []struct {
		name   string
		answer http.HandlerFunc
	}{
		{name: "404", answer: func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":"NOT_FOUND","error":"no such request"}`))
		}},
		{name: "403", answer: func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"code":"FORBIDDEN","error":"not this session's request"}`))
		}},
		{name: "decided", answer: func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, map[string]any{"request_id": "request-1", "state": "denied"})
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			clock := &renewerClock{t: t, at: time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)}
			start := clock.now()
			mux := http.NewServeMux()
			mux.HandleFunc("POST /v1/enrollments/enrollment-1/renew", renewsFor(clock, lease))
			mux.HandleFunc("GET /v1/requests/request-1", row.answer)
			mux.HandleFunc("GET /v1/enrollments/self", func(w http.ResponseWriter, _ *http.Request) {
				writeJSON(w, map[string]any{"enrollment_id": "enrollment-1", "kind": "session", "lease_expires_at": clock.now().Add(lease), "grants": []any{}})
			})
			renewer, log := unitRenewer(t, clock, mux)
			holdLock(t, renewer)
			// No command used the sign-in: only the recorded request could keep it.
			if err := os.Chtimes(renewer.renewal.path(renewalUsedFile), time.Unix(0, 0), time.Unix(0, 0)); err != nil {
				t.Fatal(err)
			}
			pending := filepath.Join(renewer.renewal.path(renewalPendingDir), "request-1")
			if err := os.WriteFile(pending, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if code := runSignInRenewer(context.Background(), renewer); code != 0 {
				t.Fatalf("run = %d, want 0 (log %q)", code, log.String())
			}
			if ran := clock.now().Sub(start); ran > lease {
				t.Fatalf("the renewer stopped after %s, want at its first look, within %s (log %q)", ran, lease, log.String())
			}
			if _, err := os.Stat(pending); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("the request's file: %v; want it removed", err)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
// TestRenewerEnvironmentKeepsOnlyWhatItReads: the renewer keeps each AGENT_SECRETS_ variable and
// the listed ones, the two that say where this machine's own identity is found for the trade
// among them, names the person it renews for, and drops the rest, the stage marker and any other
// person's name among them.
func TestRenewerEnvironmentKeepsOnlyWhatItReads(t *testing.T) {
	t.Parallel()
	got := renewerEnv([]string{
		"HOME=/home/ada",
		"AGENT_SECRETS_URL=https://broker.example",
		"HTTPS_PROXY=http://proxy.example:3128",
		"GOOGLE_APPLICATION_CREDENTIALS=/etc/agent-secrets/credentials.json",
		"GCE_METADATA_HOST=metadata.example",
		"EDITOR=vi",
		cipherclient.PersonVar + "=bob@example.com",
		renewerStageVar + "=" + renewerStageDetach,
	}, "ada@example.com", "")
	want := []string{
		"HOME=/home/ada",
		"AGENT_SECRETS_URL=https://broker.example",
		"HTTPS_PROXY=http://proxy.example:3128",
		"GOOGLE_APPLICATION_CREDENTIALS=/etc/agent-secrets/credentials.json",
		"GCE_METADATA_HOST=metadata.example",
		cipherclient.PersonVar + "=ada@example.com",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("renewerEnv = %q, want %q", got, want)
	}
}

// TestARenewersPathsAreTheCommandsPaths: the renewer runs in /, so each path a kept variable names
// relative to the command's working directory is made absolute against it, an entry of
// SSL_CERT_DIR's list and each AGENT_SECRETS_ variable whose name ends in _FILE, _DIR or _SOCK
// included, while an absolute path, an empty value and a variable that names no path are kept as
// they came.
func TestARenewersPathsAreTheCommandsPaths(t *testing.T) {
	t.Parallel()
	got := renewerEnv([]string{
		"GOOGLE_APPLICATION_CREDENTIALS=credentials.json",
		cipherclient.SignInClientSecretFileVar + "=secrets/client-secret",
		cipherclient.SignInDirVar + "=/var/lib/agent-secrets/signins",
		cipherclient.MachineTokenFileVar + "=",
		"SSL_CERT_DIR=certs:/etc/ssl/certs",
		"AGENT_SECRETS_URL=broker.example",
		"AGENT_SECRETS_MACHINE_FILE=state/machine.json",
		"AGENT_SECRETS_OPERATOR_FILE=state/operator",
		"AGENT_SECRETS_STATE_FILE=state/sessions.json",
		"AGENT_SECRETS_ACCOUNT_TOKEN_FILE=token",
		"AGENT_SECRETS_HELPER_SOCK=run/helper.sock",
		"AGENT_SECRETS_KEY_DIR=keys",
		"AGENT_SECRETS_SESSION=build-7",
		"PATH=bin:/usr/bin",
	}, "ada@example.com", "/home/ada/work")
	want := []string{
		"GOOGLE_APPLICATION_CREDENTIALS=/home/ada/work/credentials.json",
		cipherclient.SignInClientSecretFileVar + "=/home/ada/work/secrets/client-secret",
		cipherclient.SignInDirVar + "=/var/lib/agent-secrets/signins",
		cipherclient.MachineTokenFileVar + "=",
		"SSL_CERT_DIR=/home/ada/work/certs:/etc/ssl/certs",
		"AGENT_SECRETS_URL=broker.example",
		"AGENT_SECRETS_MACHINE_FILE=/home/ada/work/state/machine.json",
		"AGENT_SECRETS_OPERATOR_FILE=/home/ada/work/state/operator",
		"AGENT_SECRETS_STATE_FILE=/home/ada/work/state/sessions.json",
		"AGENT_SECRETS_ACCOUNT_TOKEN_FILE=/home/ada/work/token",
		"AGENT_SECRETS_HELPER_SOCK=/home/ada/work/run/helper.sock",
		"AGENT_SECRETS_KEY_DIR=/home/ada/work/keys",
		"AGENT_SECRETS_SESSION=build-7",
		"PATH=bin:/usr/bin",
		cipherclient.PersonVar + "=ada@example.com",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("renewerEnv = %q, want %q", got, want)
	}
}

// If this test fails because it is brittle, delete it.
// TestTheProcessThatMovesTheRenewerToRootMakesItsPathsAbsolute: a command starts the first stage
// in its own directory, with the paths as the command has them and the stage marker; the first
// stage, run here from a directory of the test's own with that environment, starts the renewer in
// /, with each path made absolute against the directory it runs in, and no stage marker.
func TestTheProcessThatMovesTheRenewerToRootMakesItsPathsAbsolute(t *testing.T) {
	// Not parallel: it calls t.Chdir and t.Setenv.
	environ := []string{"GOOGLE_APPLICATION_CREDENTIALS=credentials.json", "AGENT_SECRETS_URL=https://broker.example"}
	first := firstStageCommand(context.Background(), "/usr/bin/agent-secrets", environ, "ada@example.com")
	if first.Dir != "" || !slices.Equal(first.Env, []string{
		"GOOGLE_APPLICATION_CREDENTIALS=credentials.json", "AGENT_SECRETS_URL=https://broker.example",
		cipherclient.PersonVar + "=ada@example.com", renewerStageVar + "=" + renewerStageDetach,
	}) {
		t.Fatalf("the first stage runs in %q with %q; want the command's own directory and its paths as they came, beside the stage marker", first.Dir, first.Env)
	}

	t.Chdir(t.TempDir())
	work, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for _, variable := range first.Env {
		name, value, _ := strings.Cut(variable, "=")
		t.Setenv(name, value)
	}
	renewer := detachedRenewerCommand("/usr/bin/agent-secrets")
	want := []string{"GOOGLE_APPLICATION_CREDENTIALS=" + filepath.Join(work, "credentials.json"), cipherclient.PersonVar + "=ada@example.com"}
	for _, entry := range want {
		if !slices.Contains(renewer.Env, entry) {
			t.Errorf("the renewer's environment holds no %q: %q", entry, renewer.Env)
		}
	}
	if renewer.Dir != "/" || slices.ContainsFunc(renewer.Env, func(entry string) bool { return strings.HasPrefix(entry, renewerStageVar+"=") }) {
		t.Fatalf("the renewer runs in %q with %q; want / and no stage marker", renewer.Dir, renewer.Env)
	}
}
