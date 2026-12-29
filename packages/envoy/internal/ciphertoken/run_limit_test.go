package ciphertoken_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/runlimit"
)

func TestAnIntrospectionOutlivesItsClientOnlyUntilTheOriginalRunLimit(t *testing.T) {
	t.Parallel()
	for _, remaining := range []time.Duration{2 * time.Second, time.Minute} {
		t.Run(remaining.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				runs := clocktest.New(start)
				client, leave := context.WithCancel(t.Context())
				defer leave()
				request, endRequest := (runlimit.Limit{Clock: runs, Until: start.Add(10 * time.Minute)}).End(client)
				defer endRequest()
				runs.Advance(10*time.Minute - remaining)
				verifier, started, _ := heldRunLimitIntrospection(t, runs)
				opener := make(chan error, 1)
				go func() {
					_, err := verifier.VerifyHeld(request, presented("held-token"))
					opener <- err
				}()
				read := <-started
				leave()
				if err := <-opener; !errors.Is(err, ciphertoken.ErrBrokerUnreachable) || !errors.Is(err, context.Canceled) {
					t.Fatalf("the departing opener = %v, want its cancellation and an unreachable broker", err)
				}
				endRequest()
				joined := make(chan error, 1)
				go func() {
					_, _, err := verifier.LiveKeptUntil(t.Context(), presented("held-token"))
					joined <- err
				}()
				synctest.Wait()
				bound := min(remaining, 5*time.Second)
				runs.Advance(bound - time.Nanosecond)
				synctest.Wait()
				if err := read.Err(); err != nil {
					t.Fatalf("the introspection ended before its bound after its client left: %v", err)
				}
				select {
				case err := <-joined:
					t.Fatalf("the joined caller answered before the shared read ended: %v", err)
				default:
				}
				runs.Advance(time.Nanosecond)
				synctest.Wait()
				if err := read.Err(); !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("the introspection at its bound = %v, want deadline exceeded", err)
				}
				if err := <-joined; !errors.Is(err, ciphertoken.ErrBrokerUnreachable) || !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("the joined caller at the shared read's bound = %v, want an unreachable broker and deadline exceeded", err)
				}
			})
		})
	}
}

func TestAnIntrospectionWaitersRunLimitDoesNotEndAnotherCallersFlight(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		runs := clocktest.New(start)
		request, endRequest := (runlimit.Limit{Clock: runs, Until: start.Add(10 * time.Minute)}).End(t.Context())
		defer endRequest()
		runs.Advance(10*time.Minute - 2*time.Second)
		verifier, started, release := heldRunLimitIntrospection(t, runs)
		opener := make(chan error, 1)
		go func() {
			caller, _, err := verifier.LiveKeptUntil(t.Context(), presented("held-token"))
			if err == nil && caller.Session != "ses_a1b2c3" {
				t.Errorf("the flight's caller = %+v, want the broker's session", caller)
			}
			opener <- err
		}()
		read := <-started
		joined := make(chan error, 1)
		go func() {
			_, _, err := verifier.LiveKeptUntil(request, presented("held-token"))
			joined <- err
		}()
		synctest.Wait()
		runs.Advance(2 * time.Second)
		synctest.Wait()
		if err := <-joined; !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, ciphertoken.ErrBrokerUnreachable) {
			t.Fatalf("the limited waiter = %v, want its deadline and an unreachable broker", err)
		}
		if err := read.Err(); err != nil {
			t.Fatalf("the waiter's limit ended the other caller's introspection: %v", err)
		}
		release()
		if err := <-opener; err != nil {
			t.Fatalf("the caller that owns the flight after its waiter ended: %v", err)
		}
	})
}

func heldRunLimitIntrospection(t *testing.T, runs *clocktest.Fake) (*ciphertoken.Verifier, <-chan context.Context, func()) {
	t.Helper()
	body, err := json.Marshal(liveToken("run-limit-key", time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan context.Context, 1)
	released := make(chan struct{})
	release := sync.OnceFunc(func() { close(released) })
	t.Cleanup(release)
	transport := testRoundTrip(func(r *http.Request) (*http.Response, error) {
		defer r.Body.Close()
		if err := r.ParseForm(); err != nil || r.Method != http.MethodPost || r.URL.Path != ciphertoken.IntrospectPath ||
			r.PostForm.Get("token") != "held-token" || r.Header.Get("Authorization") != "Bearer "+accountToken {
			t.Errorf("unexpected introspection: %s %s, form %v, error %v", r.Method, r.URL.Path, r.PostForm, err)
		}
		started <- r.Context()
		select {
		case <-r.Context().Done():
			return nil, r.Context().Err()
		case <-released:
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(body)), Request: r}, nil
		}
	})
	verifier := newIntrospectionTimingVerifier(t, &http.Client{}, runs.WithTimeout, transport)
	return verifier, started, release
}
