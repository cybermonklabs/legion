package cipherclient

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/testwait"
)

const heldDescription = "ada@example.com's credentials are held by Dispatch; they work again when ada@example.com signs in to Dispatch, or when Dispatch can confirm ada@example.com with Google again"

const directoryHeldDescription = "Google's Workspace Directory no longer confirms ada@example.com; their credentials work again once it does"

func TestMembershipHeldIsNotPermanent(t *testing.T) {
	t.Parallel()
	for _, description := range []string{heldDescription, directoryHeldDescription} {
		refused := &RefusedError{Status: 400, Code: "membership_held", Description: description}
		if refused.Permanent() {
			t.Errorf("the client reads membership_held (%q) as permanent; want a refusal it trades again on: Dispatch releases the hold, and the credential in hand is served again then", description)
		}
	}
}

// A client has one trade in flight: the renewal loop that wakes while a Token call trades waits for
// that trade and takes its answer, and trades no second time. Through a hold the loop and the session's
// dials end the same retry wait together.
func TestARenewalThatWakesWhileATokenCallTradesTakesThatTradesAnswer(t *testing.T) {
	t.Parallel()
	arrived := make(chan int, 4)
	release := make(chan struct{})
	broker := newStubBroker(t, func(n int, _ url.Values) (int, map[string]any) {
		arrived <- n
		if n == 1 {
			<-release
		}
		return http.StatusOK, map[string]any{"access_token": fmt.Sprintf("token-%d", n), "token_type": "DPoP", "expires_in": 600}
	})
	var clock atomic.Int64
	clock.Store(time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC).UnixNano())
	var watching atomic.Bool
	looked := make(chan struct{}, 1)
	wakeRun := make(chan time.Time)
	client, err := New(Config{
		BrokerURL: broker.Address(), Key: testKey(t), Subject: projectedStub(),
		HTTP: &http.Client{Transport: ownTransport(t)},
		Now: func() time.Time {
			if watching.CompareAndSwap(true, false) {
				looked <- struct{}{}
			}
			return time.Unix(0, clock.Load()).UTC()
		},
		After: func(time.Duration) <-chan time.Time { return wakeRun },
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx, stop := context.WithCancel(context.Background())
	landed := make(chan string, 4)
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		_ = client.Run(ctx, func(_ context.Context, token *Token) error {
			landed <- token.AccessToken
			return nil
		})
	}()
	t.Cleanup(func() {
		stop()
		<-ended
	})
	testwait.Receive(t, "the renewal loop's first trade at the broker", arrived)
	if got := testwait.Receive(t, "the renewal loop's first token", landed); got != "token-0" {
		t.Fatalf("the renewal loop landed %q first; want token-0", got)
	}

	clock.Add(int64(400 * time.Second))
	answered := make(chan string, 1)
	go func() {
		token, err := client.Token(context.Background())
		if err != nil {
			t.Errorf("Token = %v; want the token of its trade", err)
			answered <- ""
			return
		}
		answered <- token.AccessToken
	}()
	if n := testwait.Receive(t, "the Token call's trade at the broker", arrived); n != 1 {
		t.Fatalf("trade %d reached the broker; want the Token call's, trade 1", n)
	}
	watching.Store(true)
	wakeRun <- time.Time{}
	testwait.Receive(t, "the renewal loop to wake while the Token call's trade is in flight", looked)
	close(release)
	if got := testwait.Receive(t, "the Token call's answer", answered); got != "token-1" {
		t.Fatalf("the Token call answered %q; want token-1", got)
	}
	if got := testwait.Receive(t, "the renewal loop's answer", landed); got != "token-1" {
		t.Fatalf("the renewal loop that woke while the Token call traded landed %q; want token-1, the answer of that trade", got)
	}
	if n := len(broker.Requests()); n != 2 {
		t.Fatalf("%d trades; want 2: one trade in flight, whose answer the waiting renewal loop takes", n)
	}
}

// R4 of the hold (dispatch://INFRA-4143/spec): the Go broker client discards no credential because of
// a hold. natscred drops the token at the hub's second refusal (Drop); through a hold the client
// answers that token until its expiry, which drops it for good, and trades again at most once per
// retry wait.
func TestADroppedTokenIsKeptThroughAHoldAndTradedAtMostOncePerRetryWaitUntilItsExpiry(t *testing.T) {
	t.Parallel()
	var held atomic.Bool
	broker := newStubBroker(t, func(n int, _ url.Values) (int, map[string]any) {
		if held.Load() {
			return http.StatusBadRequest, map[string]any{"error": "membership_held", "error_description": heldDescription}
		}
		return http.StatusOK, map[string]any{"access_token": fmt.Sprintf("token-%d", n), "token_type": "DPoP", "expires_in": 600}
	})
	var clock atomic.Int64
	clock.Store(time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC).UnixNano())
	advance := func(d time.Duration) { clock.Add(int64(d)) }
	client, err := New(Config{
		BrokerURL: broker.Address(), Key: testKey(t), Subject: projectedStub(),
		HTTP: &http.Client{Transport: ownTransport(t)},
		Now:  func() time.Time { return time.Unix(0, clock.Load()).UTC() },
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	answered := func(what string) *Token {
		t.Helper()
		token, err := client.Token(context.Background())
		if err != nil {
			t.Fatalf("%s: Token = %v; want the token in hand", what, err)
		}
		return token
	}
	trades := func() int { return len(broker.Requests()) }

	first := answered("the first trade")
	held.Store(true)
	client.Drop(first)
	if got := answered("the Token after the hub's second refusal during a hold"); got.AccessToken != first.AccessToken {
		t.Fatalf("the Token after the drop answered %q; want the kept %q", got.AccessToken, first.AccessToken)
	}
	if n := trades(); n != 2 {
		t.Fatalf("%d trades after the drop; want 2: the drop makes the kept token due at once", n)
	}
	for _, wait := range []time.Duration{15 * time.Second, 30 * time.Second, time.Minute, time.Minute} {
		before := trades()
		client.Drop(first)
		advance(wait - time.Second)
		answered("a Token inside the retry wait")
		if n := trades(); n != before {
			t.Fatalf("%d trades %s into a retry wait of %s; want none before it ends", n-before, wait-time.Second, wait)
		}
		advance(time.Second)
		if got := answered("the Token at the end of the retry wait"); got.AccessToken != first.AccessToken {
			t.Fatalf("the Token at the end of the retry wait of %s answered %q; want the kept %q", wait, got.AccessToken, first.AccessToken)
		}
		if n := trades(); n != before+1 {
			t.Fatalf("%d trades at the end of the retry wait of %s; want one", n-before, wait)
		}
	}

	clock.Store(first.Expiry.UnixNano())
	if got, err := client.Token(context.Background()); err == nil {
		t.Fatalf("the Token at the kept token's expiry answered %q; want the hold's refusal", got.AccessToken)
	}
	if live := client.held.Load(); live != nil {
		t.Fatalf("the client holds %q after its expiry; want it dropped for good", live.AccessToken)
	}
	if got, err := client.Token(context.Background()); err == nil {
		t.Fatalf("a Token after the kept token's expiry answered %q; want the hold's refusal", got.AccessToken)
	}
	held.Store(false)
	if got := answered("the Token after the release"); got.AccessToken == first.AccessToken {
		t.Fatalf("the Token after the release answered the lapsed %q; want a new token", got.AccessToken)
	}
}

func TestMembershipHeldKeepsTheSignInAuthority(t *testing.T) {
	t.Parallel()
	const person = "ada@example.com"
	var held atomic.Bool
	held.Store(true)
	rig := newSignInRig(t, func(n int, _ url.Values) (int, map[string]any) {
		if held.Load() {
			return 400, map[string]any{"error": "membership_held", "error_description": heldDescription}
		}
		return 200, mintedToken(n + 1)
	})
	rig.signIn(t, person)

	for i := range 2 {
		authority, err := rig.authority.Current(context.Background())
		var refused *RefusedError
		if authority != nil || !errors.As(err, &refused) || refused.Code != "membership_held" {
			t.Fatalf("enrolment %d while %s is held answered %+v, %v; want no authority and the broker's membership_held refusal, so the session neither enrols under this machine nor loses the sign-in", i, person, authority, err)
		}
		if want := "the secrets broker refused " + person + "'s sign-in on this machine: HTTP 400 membership_held"; !strings.Contains(err.Error(), want) {
			t.Fatalf("enrolment %d while %s is held answered %q; want it to name the identity refused, %q", i, person, err, want)
		}
		if n := len(rig.broker.Requests()); n != i+1 {
			t.Fatalf("enrolment %d while %s is held: %d trades; want %d, each enrolment trading again rather than remembering the sign-in as refused", i, person, n, i+1)
		}
	}

	held.Store(false)
	authority, err := rig.authority.Current(context.Background())
	if err != nil {
		t.Fatalf("the first enrolment after the release: %v", err)
	}
	if authority == nil || authority.Operator != person {
		t.Fatalf("the first enrolment after the release answered %+v; want %s's credential, traded under the same sign-in", authority, person)
	}
	if n := len(rig.broker.Requests()); n != 3 {
		t.Fatalf("%d trades; want three: the two refused while held and the one after the release", n)
	}
}

func TestARefusalNamesTheIdentityItRefused(t *testing.T) {
	t.Parallel()
	const tokenFile = "/var/run/secrets/tokens/not-a-secret-path"
	for _, tc := range []struct {
		name   string
		source Source
		names  string
	}{
		{"a pod's projected token", &scriptedSource{token: "projected.service.account.token", tokenType: oauthwire.SubjectTokenTypeKubernetes,
			describe: NewProjectedToken(tokenFile).Describe()}, "this machine's identity"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			broker := newStubBroker(t, func(int, url.Values) (int, map[string]any) {
				return 400, map[string]any{"error": "invalid_grant", "error_description": "no entry lists this identity"}
			})
			client, err := New(Config{BrokerURL: cipheraddr.New(broker.URL()), Key: testKey(t), Subject: tc.source, HTTP: &http.Client{Transport: ownTransport(t)}})
			if err != nil {
				t.Fatal(err)
			}
			_, err = client.Token(context.Background())
			want := "the secrets broker refused " + tc.names + ": HTTP 400 invalid_grant: no entry lists this identity"
			if err == nil || err.Error() != want {
				t.Fatalf("the refusal reads %v; want %q", err, want)
			}
			if strings.Contains(err.Error(), tokenFile) {
				t.Fatalf("the refusal reads %q: it prints the token file's path, a configured value", err)
			}
		})
	}
}
