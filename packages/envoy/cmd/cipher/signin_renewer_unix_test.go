//go:build unix

package main

import (
	"context"
	"crypto/ecdsa"
	"encoding/json"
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
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/leasetime"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/testwait"
)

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

func TestARenewerKeepsItsSignInsCredentialLive(t *testing.T) {
	t.Parallel()
	const lease, life = 15 * time.Minute, time.Hour
	for _, row := range []struct {
		name                  string
		trade                 func(n int) error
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
			expires, leaseEnds, trades, refusals := start.Add(life), start.Add(lease), 0, 0
			mux := http.NewServeMux()
			mux.HandleFunc("POST /v1/enrollments/enrollment-1/renew", func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				now := clock.now()
				lapsed := !now.Before(expires) || !now.Before(leaseEnds)
				if lapsed {
					refusals++
				} else {
					leaseEnds = now.Add(lease)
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

func TestARenewerStopsWhenALaterLoginReplacesItsSignIn(t *testing.T) {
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
	renewer.renewal.lineage = first.Binding().Lineage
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
	if code := runSignInRenewer(context.Background(), renewer); code != 1 || !strings.Contains(log.String(), errRenewerSelectionChanged.Error()) {
		t.Fatalf("run = %d, want the selected-sign-in refusal after the record changed", code)
	}
	mu.Lock()
	defer mu.Unlock()
	if renewals["enrollment-2"] != 0 {
		t.Fatalf("the old renewer contacted the broker using the replacement enrollment %d times", renewals["enrollment-2"])
	}
	if renewals["enrollment-1"] != 3 {
		t.Fatalf("the renewer renewed the first sign-in's enrollment %d times; want 3, none after the record named the new sign-in's (log %q)", renewals["enrollment-1"], log.String())
	}
	if tradesFor["enrollment-1"] != 1 {
		t.Fatalf("the first sign-in was traded %d times; want once, the try that found no sign-in client (log %q)", tradesFor["enrollment-1"], log.String())
	}
	if tradesFor["enrollment-2"] != 0 {
		t.Fatalf("the old renewer traded the replacement sign-in %d times", tradesFor["enrollment-2"])
	}
}

//nolint:paralleltest // the fixture changes the sign-in store and renewer launcher for the process.
func TestAnOlderRenewersRefusalLeavesAnotherOwnersPendingRequest(t *testing.T) {
	const requestID = "shared-request"
	for _, status := range []int{http.StatusForbidden, http.StatusNotFound} {
		for _, otherBroker := range []bool{false, true} {
			t.Run(fmt.Sprintf("%d/other-broker=%t", status, otherBroker), func(t *testing.T) {
				clk := &renewerClock{t: t, at: time.Now().Add(time.Hour)}
				inFlight, reply := make(chan string, 1), make(chan struct{})
				releaseReply := sync.OnceFunc(func() { close(reply) })
				defer releaseReply()
				handler := func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/v1/enrollments/enrollment-1/renew":
						if proofEID(r) != "enrollment-1" {
							t.Error("the old renewer did not sign with its original enrollment")
							w.WriteHeader(http.StatusUnauthorized)
							return
						}
						renewsFor(clk, time.Minute)(w, r)
					case "/v1/requests/" + requestID:
						if proofEID(r) == "enrollment-2" {
							writeJSON(w, map[string]string{"state": "pending"})
							return
						}
						inFlight <- proofEID(r)
						<-reply
						w.WriteHeader(status)
						fmt.Fprint(w, `{"error":"fixture request is unknown to this identity"}`)
					case "/v1/enrollments/self":
						writeJSON(w, map[string]any{"grants": []any{}})
					default:
						http.NotFound(w, r)
					}
				}
				first, _ := unitRenewer(t, clk, http.HandlerFunc(handler))
				t.Setenv(cipherclient.SignInDirVar, first.store.Dir)
				record, err := first.store.Choose("")
				if err != nil {
					t.Fatal(err)
				}
				first.renewal = renewalFor(first.store, record, first.broker.baseURL)
				holdLock(t, first)
				t.Cleanup(first.release)
				launch := launchRenewer
				launchRenewer = func(keptSignIn) error { return nil }
				defer func() { launchRenewer = launch }()
				if err := first.renewal.notePending(requestID); err != nil {
					t.Fatal(err)
				}
				second := *first
				ctx := testwait.Context(t)
				done := make(chan int, 1)
				go func() { done <- runSignInRenewer(ctx, first) }()
				if id := testwait.Receive(t, "the first broker's held request lookup", inFlight); id != "enrollment-1" {
					t.Fatalf("first broker received proof for %q, want enrollment-1", id)
				}

				if otherBroker {
					broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						if r.URL.Path != "/v1/requests/"+requestID || proofEID(r) != "enrollment-1" {
							t.Errorf("second broker received an unexpected request")
							http.NotFound(w, r)
							return
						}
						writeJSON(w, map[string]string{"state": "pending"})
					}))
					t.Cleanup(broker.Close)
					second.broker = newClient(cipheraddr.New(broker.URL))
				} else {
					replacement := record
					replacement.EnrollmentID = "enrollment-2"
					replacement.RefreshToken = "different-fixture-login"
					if err := first.store.Write(replacement); err != nil {
						t.Fatal(err)
					}
				}
				current, err := first.store.Choose("")
				if err != nil {
					t.Fatal(err)
				}
				second.renewal = renewalFor(second.store, current, second.broker.baseURL)
				if err := second.renewal.notePending(requestID); err != nil {
					t.Fatal(err)
				}
				if !slices.Contains(second.state().pending, requestID) {
					t.Fatal("the second command did not record the pending request before the refusal")
				}
				releaseReply()
				wantCode := 1
				if otherBroker {
					wantCode = 0
				}
				if code := testwait.Receive(t, "the first renewer to handle the refusal", done); code != wantCode {
					t.Fatalf("old renewer exited %d after the refusal, want %d", code, wantCode)
				}
				if slices.Contains(first.state().pending, requestID) {
					t.Fatal("first renewer did not remove its own refused request")
				}
				kept, err := second.store.Choose(current.Person)
				if err != nil || kept.Binding() != current.Binding() {
					t.Fatal("the sign-in changed after the old renewer's refusal")
				}
				key, err := kept.Key()
				if err != nil {
					t.Fatal(err)
				}
				signer := &fileSigner{key: key, enrollmentID: kept.EnrollmentID}
				if got := second.need(context.Background(), signer, second.state(), time.Minute); got != stillNeeded {
					t.Fatalf("the second renewer lost its pending request after the first broker answered %d", status)
				}
			})
		}
	}
}

func TestADetachedRenewerRefusesALoginReplacedBeforeItsFirstSelection(t *testing.T) {
	// Not parallel: it changes which sign-in and broker the command sees.
	var called atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called.Store(true)
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprint(w, `{"code":"ENROLLMENT_NOT_LIVE","error":"terminal fixture refusal"}`)
	}))
	t.Cleanup(server.Close)
	const person = "ada@example.com"
	t.Setenv(cipherclient.SignInDirVar, t.TempDir())
	t.Setenv(cipherclient.PersonVar, person)
	t.Setenv(brokerURLVar, server.URL)
	t.Setenv(renewerStageVar, "")
	store := cipherclient.SignIns(homeGetenv)
	write := func(id string) {
		t.Helper()
		record := cipherclient.SignInRecord{
			Person: person, EnrollmentID: id, RefreshToken: "synthetic-refresh-" + id,
			BoxKey: string(writeSessionFiles(t, t.TempDir(), id)),
		}
		if err := store.Write(record); err != nil {
			t.Fatal(err)
		}
	}
	write("original")
	prior, err := store.Choose(person)
	if err != nil {
		t.Fatal(err)
	}
	r := renewalFor(store, prior, cipheraddr.New(server.URL))
	if err := r.prepare(); err != nil {
		t.Fatal(err)
	}
	if release, _, err := tryRenewerLock(r.path(renewalLockFile), true); err != nil {
		t.Fatal(err)
	} else {
		release()
	}
	t.Setenv(renewerLineageVar, r.lineage)
	write("replacement")
	var stderr strings.Builder
	if code := cmdRenewSignIn(&stderr); code != 1 || !strings.Contains(stderr.String(), errRenewerSelectionChanged.Error()) || called.Load() {
		t.Fatalf("renew --sign-in exited %d, contacted the broker %v, want refusal before the call", code, called.Load())
	}
}

func renewsFor(clock *renewerClock, lease time.Duration) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"lease_expires_at": clock.now().Add(lease)})
	}
}

func unavailable(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusServiceUnavailable)
	_, _ = w.Write([]byte(`{"code":"UNAVAILABLE","error":"the broker is not serving"}`))
}

func TestARenewerThatCannotRenewStopsAtTheBlindLimit(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name         string
		firstLease   time.Duration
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
	if renewed < 3 || selfReads != renewed {
		t.Fatalf("%d renewals went through, of %d attempts, and the broker answered %d reads of the grants; want a read for each renewal after the first and one to stop, %d (log %q)",
			renewed, attempts, selfReads, renewed, log.String())
	}
}

func TestARenewerStopsByWhatTheBrokerSaysOnceUseIsOld(t *testing.T) {
	t.Parallel()
	const lease = 15 * time.Minute
	rows := []struct {
		name       string
		grantFor   time.Duration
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

func TestARenewerStopsAfterRecentUseDespiteALateRenewalStamp(t *testing.T) {
	t.Parallel()
	const lease = 6 * time.Second
	for _, row := range []struct {
		name       string
		stampDelay time.Duration
		wantExpiry time.Duration
	}{
		{name: "no delay", wantExpiry: 11 * time.Second},
		{name: "a late stamp", stampDelay: 3500 * time.Millisecond, wantExpiry: 14500 * time.Millisecond},
	} {
		t.Run(row.name, func(t *testing.T) {
			clock := &renewerClock{t: t, at: time.Date(2026, 11, 24, 12, 0, 1, 0, time.UTC)}
			used := clock.now().Add(-time.Second)
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			var mu sync.Mutex
			expires, renewals := used.Add(lease), 0
			mux := http.NewServeMux()
			mux.HandleFunc("POST /v1/enrollments/enrollment-1/renew", func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				at := clock.now()
				if !at.Before(used.Add(lease)) {
					t.Errorf("renewal decided at %s, %s after the last use; want none once the %s lease of use is old", at, at.Sub(used), lease)
					cancel()
				}
				renewals++
				if renewals == 3 {
					clock.mu.Lock()
					clock.at = clock.at.Add(row.stampDelay)
					clock.mu.Unlock()
				}
				if !clock.now().Before(expires) {
					t.Errorf("renewal stamped at %s after the prior lease ended at %s; want a still-live enrollment", clock.now(), expires)
					cancel()
					notLive(w, r)
					return
				}
				expires = clock.now().Add(lease)
				writeJSON(w, map[string]any{"lease_expires_at": expires})
			})
			mux.HandleFunc("GET /v1/enrollments/self", func(w http.ResponseWriter, _ *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				writeJSON(w, map[string]any{"enrollment_id": "enrollment-1", "kind": "session", "lease_expires_at": expires, "grants": []map[string]any{}})
			})
			renewer, log := unitRenewer(t, clock, mux)
			renewer.bounds = clocktest.New(clock.now())
			renewer.broker.http.Timeout = 0
			holdLock(t, renewer)
			if err := os.Chtimes(renewer.renewal.path(renewalUsedFile), used, used); err != nil {
				t.Fatal(err)
			}
			if code := runSignInRenewer(ctx, renewer); code != 0 {
				t.Fatalf("run = %d, want 0 (log %q)", code, log.String())
			}
			mu.Lock()
			gotExpiry, gotRenewals := expires, renewals
			mu.Unlock()
			if want := used.Add(row.wantExpiry); !gotExpiry.Equal(want) || gotRenewals != 3 {
				t.Fatalf("%d renewals left the lease ending %s; want three renewals for recent use and a final expiry of %s (log %q)", gotRenewals, gotExpiry, want, log.String())
			}
			if !strings.Contains(log.String(), "stopped: nothing has used it") {
				t.Fatalf("the log %q; want the idle stop", log.String())
			}
		})
	}
}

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
	renewer.broker.http.Timeout = 0
	renewer.bounds = bounds
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan int, 1)
	go func() { done <- runSignInRenewer(ctx, renewer) }()
	for read := 1; read <= 4; read++ {
		testwait.Receive(t, fmt.Sprintf("the renewer's read %d of the grants", read), reads)
		if n := renewed(); n != read {
			t.Fatalf("read %d of the grants came after %d renewals, want %d: one renewal before each read", read, n, read)
		}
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

		later, laterLog := unitRenewer(t, clock, mux)
		later.renewal, later.store = renewer.renewal, renewer.store
		holdLock(t, later)
		if code := runSignInRenewer(context.Background(), later); code != exitRenewRefused || refusals != 1 {
			t.Fatalf("a later renewer: run = %d after %d refusals; want %d with none more (log %q)", code, refusals, exitRenewRefused, laterLog.String())
		}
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

func TestABoundGrantKeepsItsBrokerWhenTheRenewerStarts(t *testing.T) {
	t.Parallel()
	rig := newChainRig(t, chainBinary(t), nil)
	config := filepath.Join(rig.home, ".config", "agent-secrets", "config")
	if err := os.MkdirAll(filepath.Dir(config), 0o700); err != nil {
		t.Fatal(err)
	}
	const person, enrollment = "ada@example.com", "fixture-enrollment"
	store := cipherclient.SignIns(rig.getenv)
	record := cipherclient.SignInRecord{
		Person: person, EnrollmentID: enrollment, RefreshToken: "fixture-refresh-token",
		BoxKey: string(writeSessionFiles(t, t.TempDir(), enrollment)),
	}
	if err := store.Write(record); err != nil {
		t.Fatal(err)
	}
	type signedRequest struct{ broker, enrollment string }
	renewed := make(chan signedRequest, 2)
	granted := make(chan string, 1)
	var swapOnUse atomic.Bool
	server := func(name string) *httptest.Server {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch {
			case name == "original" && r.Method == http.MethodGet && r.URL.Path == "/v1/enrollments/self":
				if swapOnUse.CompareAndSwap(true, false) {
					if err := os.Rename(config+".replacement", config); err != nil {
						t.Errorf("replace the settings before the renewer starts: %v", err)
						w.WriteHeader(http.StatusInternalServerError)
						return
					}
				}
				fmt.Fprint(w, `{}`)
			case r.Method == http.MethodPost && r.URL.Path == "/v1/enrollments/"+enrollment+"/renew":
				w.WriteHeader(http.StatusUnauthorized)
				fmt.Fprint(w, `{"code":"ENROLLMENT_NOT_LIVE","error":"this enrollment is not live"}`)
				renewed <- signedRequest{name, proofEID(r)}
			case r.Method == http.MethodPost && r.URL.Path == "/v1/requests":
				w.WriteHeader(http.StatusForbidden)
				fmt.Fprint(w, `{"error":"the fixture denied the request"}`)
				granted <- name
			default:
				w.WriteHeader(http.StatusNotFound)
				fmt.Fprint(w, `{"error":"the fixture has no such endpoint"}`)
			}
		}))
		t.Cleanup(srv.Close)
		return srv
	}
	a, b := server("original"), server("replacement")
	for path, address := range map[string]string{config: a.URL, config + ".replacement": b.URL} {
		if err := os.WriteFile(path, []byte(brokerURLVar+"="+address+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	code, stdout, stderr := rig.run("identity", "--source", "--binding")
	var selected identityBindingReport
	if code != 0 || json.Unmarshal([]byte(stdout), &selected) != nil || selected.SignIn == nil {
		t.Fatalf("identity --source --binding exited %d: %s", code, stderr)
	}
	binding := strings.Join([]string{selected.Broker, selected.Source, selected.SignIn.Revision}, ":")
	swapOnUse.Store(true)
	if code, stdout, _ := rig.run("TEST_KEY", "--identity-binding", binding, "--", "true"); code == 0 || stdout != "" {
		t.Fatalf("the refused grant exited %d and wrote %d bytes", code, len(stdout))
	}
	if moved, err := os.ReadFile(config); err != nil || string(moved) != brokerURLVar+"="+b.URL+"\n" {
		t.Fatalf("the original broker did not trigger the settings swap: %v", err)
	}
	if broker := testwait.Receive(t, "grant request", granted); broker != "original" {
		t.Errorf("grant was sent to %s, want original", broker)
	}
	if request := testwait.Receive(t, "signed detached renewal", renewed); request != (signedRequest{"original", enrollment}) {
		t.Errorf("detached renewal = %+v, want the original broker and the selected enrollment", request)
	}
}
