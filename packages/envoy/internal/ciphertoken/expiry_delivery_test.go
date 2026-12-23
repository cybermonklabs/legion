package ciphertoken_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func newExpiryRig(t *testing.T) *rig {
	t.Helper()
	broker := ciphertokentest.NewStubBroker(t)
	tick := &clock{at: time.Now().Truncate(time.Second)}
	verifier, err := ciphertoken.New(ciphertoken.Options{
		BrokerURL: broker.Server.URL,
		Account:   ciphertoken.NewAccountToken("TEST_ACCOUNT_TOKEN", accountTokenFile(t, accountToken)),
		Origins:   []string{dispatchOrigin},
		Replay:    &timingReplay{},
		Address:   sourceAddress,
		HTTP:      &http.Client{},
		WaitArm:   testwait.BoundArm(t),
		Now:       tick.now,
	})
	if err != nil {
		t.Fatal(err)
	}
	return &rig{broker: broker, clock: tick, verifier: verifier}
}

type expiryKeptAnswer struct {
	caller ciphertoken.Caller
	until  time.Time
	err    error
}

func TestKeptUntilChecksExpiryAfterTheBrokerAnswers(t *testing.T) {
	t.Parallel()
	for _, method := range []struct {
		name string
		call func(*ciphertoken.Verifier, context.Context, *http.Request) (ciphertoken.Caller, time.Time, error)
	}{
		{"LiveKeptUntil", (*ciphertoken.Verifier).LiveKeptUntil},
		{"VerifyKeptUntil", (*ciphertoken.Verifier).VerifyKeptUntil},
	} {
		t.Run(method.name, func(t *testing.T) {
			t.Parallel()
			for _, row := range []struct {
				name    string
				elapsed time.Duration
				want    error
			}{
				{"exp after now", time.Second, nil},
				{"exp equals now", 2 * time.Second, ciphertoken.ErrNotActive},
				{"exp before now", 3 * time.Second, ciphertoken.ErrNotActive},
			} {
				t.Run(row.name, func(t *testing.T) {
					t.Parallel()
					rig := newExpiryRig(t)
					caller := newSigner(t)
					const token = "active-answer-held-across-expiry"
					answer := liveToken(caller.jkt, time.Hour)
					expiry := rig.clock.now().Add(2 * time.Second)
					answer.ExpiresAt = expiry.Unix()
					started, release := make(chan struct{}), make(chan struct{})
					letGo := sync.OnceFunc(func() { close(release) })
					t.Cleanup(letGo)
					rig.broker.Answers(token, func(w http.ResponseWriter) {
						close(started)
						<-release
						w.Header().Set("Content-Type", "application/json")
						_ = json.NewEncoder(w).Encode(answer)
					})
					req := caller.at(resourcePath, token)
					if row.want != nil {
						req.Header.Del("DPoP")
					}
					ctx := newFlightContext(t)
					answered := make(chan expiryKeptAnswer, 1)
					go func() {
						got, until, err := method.call(rig.verifier, ctx, req)
						answered <- expiryKeptAnswer{got, until, err}
					}()
					testwait.Receive(t, "the caller to join the introspection", ctx.joined)
					testwait.Receive(t, "the broker to prepare its active answer", started)
					rig.clock.advance(row.elapsed)
					letGo()
					got := testwait.Receive(t, "the held answer to reach the caller", answered)
					if !errors.Is(got.err, row.want) {
						t.Fatalf("%s after %s = %+v, %v, %v; want %v", method.name, row.elapsed, got.caller, got.until, got.err, row.want)
					}
					if row.want != nil {
						if !reflect.DeepEqual(got.caller, ciphertoken.Caller{}) || !got.until.IsZero() {
							t.Fatalf("the expired answer exposed %+v, %v; want no caller or kept end", got.caller, got.until)
						}
					} else if got.caller.Session != answer.Session || got.caller.Person != answer.Person || !got.until.Equal(expiry) {
						t.Fatalf("the still-live answer = %+v, %v; want %s, %s, kept until %v", got.caller, got.until, answer.Session, answer.Person, expiry)
					}
					if asked := rig.broker.Count(); asked != 1 {
						t.Fatalf("the held answer cost %d introspections, want 1", asked)
					}
				})
			}
		})
	}
}

type expiryDeliveryContext struct {
	*flightContext
	release <-chan struct{}
}

func (c *expiryDeliveryContext) Done() <-chan struct{} {
	// DoChan registers this waiter before join evaluates Done, so the gate delays
	// delivery of the shared result without delaying the introspection itself.
	done := c.flightContext.Done()
	<-c.release
	return done
}

func TestEachJoinedKeptUntilWaiterChecksExpiryAtDelivery(t *testing.T) {
	t.Parallel()
	rig := newExpiryRig(t)
	caller := newSigner(t)
	const token = "one-active-answer-delivered-on-both-sides-of-expiry"
	answer := liveToken(caller.jkt, time.Hour)
	expiry := rig.clock.now().Add(2 * time.Second)
	answer.ExpiresAt = expiry.Unix()
	started, brokerRelease, waiterRelease := make(chan struct{}), make(chan struct{}), make(chan struct{})
	answerBroker := sync.OnceFunc(func() { close(brokerRelease) })
	deliverWaiters := sync.OnceFunc(func() { close(waiterRelease) })
	t.Cleanup(answerBroker)
	t.Cleanup(deliverWaiters)
	rig.broker.Answers(token, func(w http.ResponseWriter) {
		close(started)
		<-brokerRelease
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(answer)
	})
	opener := newFlightContext(t)
	opened := make(chan expiryKeptAnswer, 1)
	openerRequest := caller.at(resourcePath, token)
	go func() {
		got, until, err := rig.verifier.LiveKeptUntil(opener, openerRequest)
		opened <- expiryKeptAnswer{got, until, err}
	}()
	testwait.Receive(t, "the opener to join its introspection", opener.joined)
	testwait.Receive(t, "the broker to prepare the shared active answer", started)
	waiters := []struct {
		name string
		call func(context.Context, *http.Request) (ciphertoken.Caller, time.Time, error)
	}{
		{"LiveKeptUntil", rig.verifier.LiveKeptUntil},
		{"VerifyKeptUntil", rig.verifier.VerifyKeptUntil},
	}
	answers := make([]chan expiryKeptAnswer, len(waiters))
	for i, waiter := range waiters {
		ctx := &expiryDeliveryContext{flightContext: newFlightContext(t), release: waiterRelease}
		req := caller.at(resourcePath, token)
		answered := make(chan expiryKeptAnswer, 1)
		answers[i] = answered
		go func() {
			got, until, err := waiter.call(ctx, req)
			answered <- expiryKeptAnswer{got, until, err}
		}()
		testwait.Receive(t, "the delayed waiter to join the shared introspection", ctx.joined)
	}
	answerBroker()
	got := testwait.Receive(t, "the opener to receive the still-live answer", opened)
	if got.err != nil || got.caller.Session != answer.Session || !got.until.Equal(expiry) {
		t.Fatalf("the opener = %+v, %v, %v; want a live caller kept until %v", got.caller, got.until, got.err, expiry)
	}
	rig.clock.advance(2 * time.Second)
	deliverWaiters()
	for i, waiter := range waiters {
		got := testwait.Receive(t, "the delayed waiter to receive the shared answer", answers[i])
		if !errors.Is(got.err, ciphertoken.ErrNotActive) || !reflect.DeepEqual(got.caller, ciphertoken.Caller{}) || !got.until.IsZero() {
			t.Errorf("the delayed %s waiter = %+v, %v, %v; want no caller or kept end and ErrNotActive", waiter.name, got.caller, got.until, got.err)
		}
	}
	if asked := rig.broker.Count(); asked != 1 {
		t.Fatalf("the opener and joined waiters cost %d introspections, want 1", asked)
	}
}

func TestLiveKeptUntilAcceptsALiveAnswerWhenTheCacheIsFull(t *testing.T) {
	t.Parallel()
	rig := newExpiryRig(t)
	answer := liveToken(newSigner(t).jkt, time.Hour)
	answer.ExpiresAt = rig.clock.now().Add(time.Hour).Unix()
	body, err := json.Marshal(answer)
	if err != nil {
		t.Fatal(err)
	}
	var asked atomic.Int64
	ciphertoken.SetIntrospectionTransportForTest(rig.verifier, testRoundTrip(func(r *http.Request) (*http.Response, error) {
		defer r.Body.Close()
		asked.Add(1)
		if err := r.ParseForm(); err != nil || r.Method != http.MethodPost || r.URL.Path != ciphertoken.IntrospectPath ||
			r.PostForm.Get("token") == "" || r.Header.Get("Authorization") != "Bearer "+accountToken {
			t.Errorf("unexpected introspection: %s %s, form %v (parse error: %v)", r.Method, r.URL.Path, r.PostForm, err)
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"application/json"}},
			Body:       io.NopCloser(bytes.NewReader(body)),
			Request:    r,
		}, nil
	}))
	request := func(token string) *http.Request {
		req := httptest.NewRequest(http.MethodGet, dispatchOrigin+resourcePath, nil)
		req.Header.Set("Authorization", "DPoP "+token)
		req.RemoteAddr = callerAddress
		return req
	}
	wantKept := rig.clock.now().Add(ciphertoken.AffirmativeCacheTTL)
	for i := range ciphertoken.AffirmativeCacheSize {
		got, until, err := rig.verifier.LiveKeptUntil(t.Context(), request(fmt.Sprintf("cached-token-%d", i)))
		if err != nil || got.Session != answer.Session || !until.Equal(wantKept) {
			t.Fatalf("cache entry %d = %+v, %v, %v; want a live caller kept until %v", i, got, until, err, wantKept)
		}
	}
	for attempt := range 2 {
		got, until, err := rig.verifier.LiveKeptUntil(t.Context(), request("uncached-live-token"))
		if err != nil || got.Session != answer.Session || got.Person != answer.Person || !until.IsZero() {
			t.Fatalf("uncached attempt %d = %+v, %v, %v; want the live caller and a zero kept end", attempt, got, until, err)
		}
	}
	got, until, err := rig.verifier.LiveKeptUntil(t.Context(), request("cached-token-0"))
	if err != nil || got.Session != answer.Session || !until.Equal(wantKept) {
		t.Fatalf("the original cached token = %+v, %v, %v; want its live caller and original kept end %v", got, until, err, wantKept)
	}
	if want := int64(ciphertoken.AffirmativeCacheSize + 2); asked.Load() != want {
		t.Fatalf("the full cache and two uncached reads cost %d introspections, want %d", asked.Load(), want)
	}
}
