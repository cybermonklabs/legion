// brokertoken_address_test.go drives the source address's introspection bucket
// (DefaultAddressLimit) of the broker-token check: that it bounds a flood of tokens the broker
// never issued before the broker, that its refusal is its own outcome, that a burst on one cold
// token takes one request of it, that only the broker's answer that a token is live gives the
// request back, stamped with the verifier's own clock (R11, Verifier.known), and that a caller that
// spends nothing is never answered the refusal of a flight it joined.
package ciphertoken_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/ratelimit"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAFloodOfDistinctUnknownTokensFromOneAddressIsBoundedBeforeTheBroker(t *testing.T) {
	const flood = 40
	spend := func(t *testing.T, rig *rig) int64 {
		caller := newSigner(t)
		for request := range flood {
			token := fmt.Sprintf("a-token-the-broker-never-issued-%d", request)
			if _, err := rig.verifier.Verify(t.Context(), caller.at(resourcePath, token)); err == nil {
				t.Fatalf("request %d was accepted; want a refusal", request)
			}
		}
		return rig.broker.Count()
	}

	bounded := spend(t, newRig(t))
	if bounded >= flood || bounded < int64(ciphertoken.DefaultAddressLimit.Burst) {
		t.Fatalf("%d requests from one address cost %d introspections, want the bucket's burst of %d and fewer than %d",
			flood, bounded, ciphertoken.DefaultAddressLimit.Burst, flood)
	}
	unbounded := spend(t, newRig(t, func(o *ciphertoken.Options) {
		o.AddressLimit = ratelimit.Limit{Every: time.Nanosecond, Burst: flood}
	}))
	if unbounded != flood {
		t.Fatalf("with the bound lifted, %d requests cost %d introspections, want %d", flood, unbounded, flood)
	}
}

func TestARefusedAddressIsNeverTheBrokersVerdict(t *testing.T) {
	rig := newRig(t, func(o *ciphertoken.Options) {
		o.AddressLimit = ratelimit.Limit{Every: time.Minute, Burst: 1}
	})
	caller := newSigner(t)
	rig.broker.Says("the-first-token", ciphertoken.Introspection{Active: false})
	if _, err := rig.verifier.Verify(t.Context(), caller.at(resourcePath, "the-first-token")); !errors.Is(err, ciphertoken.ErrNotActive) {
		t.Fatalf("the request that spends the bucket answered %v, want ErrNotActive", err)
	}

	_, err := rig.verifier.Verify(t.Context(), caller.at(resourcePath, "a-second-token"))
	if !errors.Is(err, ciphertoken.ErrRateLimited) {
		t.Fatalf("the request with no token left in the bucket answered %v, want ErrRateLimited", err)
	}
	if rig.broker.Count() != 1 {
		t.Fatalf("the refused request reached the broker: %d introspections, want 1", rig.broker.Count())
	}
	if rig.verifier.RetryAfter() != time.Minute {
		t.Fatalf("RetryAfter = %v, want the bucket's minute", rig.verifier.RetryAfter())
	}
}

func TestRequestsArrivingAtOnceWithOneTokenCostOneIntrospection(t *testing.T) {
	const requests = 8
	rig := newRig(t, func(o *ciphertoken.Options) {
		o.AddressLimit = ratelimit.Limit{Every: time.Hour, Burst: 1}
		o.WaitArm = testwait.BoundArm(t)
	})
	caller := newSigner(t)
	const token = "a-token-many-requests-arrive-with-at-once"
	release := make(chan struct{})
	letGo := sync.OnceFunc(func() { close(release) })
	t.Cleanup(letGo)
	answer := liveToken(caller.jkt, time.Hour)
	rig.broker.Answers(token, func(w http.ResponseWriter) {
		<-release
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(answer)
	})

	signed := make([]*http.Request, requests)
	for i := range signed {
		signed[i] = caller.at(fmt.Sprintf("%s/%d", resourcePath, i), token)
	}
	waiters := make([]*flightContext, requests)
	answers := make(chan error, requests)
	for i, req := range signed {
		ctx := newFlightContext(t)
		waiters[i] = ctx
		go func() {
			_, err := rig.verifier.Verify(ctx, req)
			answers <- err
		}()
	}
	for _, ctx := range waiters {
		testwait.Receive(t, "a request to wait for its introspection", ctx.joined)
	}
	letGo()
	for range requests {
		if err := testwait.Receive(t, "a request to be verified after the broker replies", answers); err != nil {
			t.Fatalf("a concurrent request was refused: %v", err)
		}
	}
	if rig.broker.Count() != 1 {
		t.Fatalf("%d requests arriving at once cost %d introspections, want 1", requests, rig.broker.Count())
	}
}

func TestOnlyALiveAnswerGivesItsRequestBack(t *testing.T) {
	burst := ciphertoken.DefaultAddressLimit.Burst
	for _, row := range []struct {
		name    string
		answer  func(broker *ciphertokentest.StubBroker, token, jkt string)
		first   error
		refused bool
	}{
		{
			name: "live tokens",
			answer: func(broker *ciphertokentest.StubBroker, token, jkt string) {
				broker.Says(token, liveToken(jkt, time.Hour))
			},
		},
		{
			name: "live tokens that are no session's credential",
			answer: func(broker *ciphertokentest.StubBroker, token, jkt string) {
				broker.Says(token, machineLoginToken(jkt, time.Hour))
			},
			first: ciphertoken.ErrNotASession,
		},
		{
			name: "tokens the broker calls not live",
			answer: func(broker *ciphertokentest.StubBroker, token, _ string) {
				broker.Says(token, ciphertoken.Introspection{Active: false})
			},
			first:   ciphertoken.ErrNotActive,
			refused: true,
		},
		{
			name: "introspections that get no answer",
			answer: func(broker *ciphertokentest.StubBroker, token, _ string) {
				broker.SaysRaw(token, `{"active":true,"session":"ses_a1b2c3"`)
			},
			first:   ciphertoken.ErrBrokerUnreachable,
			refused: true,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newRig(t)
			caller := newSigner(t)
			for i := range 2 * burst {
				token := fmt.Sprintf("a-token-of-%s-%d", strings.ReplaceAll(row.name, " ", "-"), i)
				row.answer(rig.broker, token, caller.jkt)
				want := row.first
				if row.refused && i >= burst {
					want = ciphertoken.ErrRateLimited
				}
				if _, err := rig.verifier.Verify(t.Context(), caller.at(resourcePath, token)); !errors.Is(err, want) {
					t.Fatalf("token %d of %d answered %v, want %v", i+1, 2*burst, err, want)
				}
			}
			introspections := 2 * burst
			if row.refused {
				introspections = burst
			}
			if rig.broker.Count() != int64(introspections) {
				t.Fatalf("%d tokens cost %d introspections, want %d", 2*burst, rig.broker.Count(), introspections)
			}
		})
	}
}

func TestLiveKeptUntilJoinedToARateLimitedFlightGetsTheBrokersAnswer(t *testing.T) {
	const token = "a-token-a-refused-request-and-a-socket-check-share"
	atAddress, letGo := make(chan struct{}, 1), make(chan struct{})
	rig := newRig(t, func(o *ciphertoken.Options) {
		o.AddressLimit = ratelimit.Limit{Every: time.Hour, Burst: 1}
		o.Address = func(r *http.Request) string {
			if presented, _ := ciphertoken.Presented(r); presented == token {
				select {
				case atAddress <- struct{}{}:
				default:
				}
				<-letGo
			}
			return sourceAddress(r)
		}
	})
	release := sync.OnceFunc(func() { close(letGo) })
	t.Cleanup(release)
	caller := newSigner(t)
	if _, err := rig.verifier.Verify(t.Context(), caller.at(resourcePath, "a-token-that-spends-the-bucket")); !errors.Is(err, ciphertoken.ErrNotActive) {
		t.Fatalf("the request that spends the bucket answered %v, want ErrNotActive", err)
	}
	answer := liveToken(caller.jkt, time.Hour)
	rig.broker.Says(token, answer)
	asked := rig.broker.Count()

	verified := make(chan error, 1)
	go func() {
		_, err := rig.verifier.Verify(t.Context(), caller.at(resourcePath, token))
		verified <- err
	}()
	testwait.Receive(t, "the spending request to open the token's flight and reach the bucket", atAddress)
	type kept struct {
		caller ciphertoken.Caller
		until  time.Time
		err    error
	}
	joined := newFlightContext(t)
	checked := make(chan kept, 1)
	go func() {
		live, until, err := rig.verifier.LiveKeptUntil(joined, caller.at(resourcePath, token))
		checked <- kept{live, until, err}
	}()
	testwait.Receive(t, "the LiveKeptUntil caller to join the spending request's flight", joined.joined)
	release()

	if err := testwait.Receive(t, "the spending request to be answered", verified); !errors.Is(err, ciphertoken.ErrRateLimited) {
		t.Fatalf("the spending request from the emptied address answered %v, want ErrRateLimited", err)
	}
	got := testwait.Receive(t, "the LiveKeptUntil caller to be answered", checked)
	if want := rig.clock.now().Add(time.Duration(*answer.ValidFor) * time.Second); got.err != nil || got.caller.Session != "ses_a1b2c3" || !got.until.Equal(want) {
		t.Fatalf("LiveKeptUntil joined to the rate-limited flight = %+v, %v, %v; want the broker's live answer, kept until %v",
			got.caller, got.until, got.err, want)
	}
	if introspections := rig.broker.Count() - asked; introspections != 1 {
		t.Fatalf("the spending request and the LiveKeptUntil caller cost %d introspections, want 1: the LiveKeptUntil caller's own", introspections)
	}
}
