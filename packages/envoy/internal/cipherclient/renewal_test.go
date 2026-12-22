// packages/envoy/internal/cipherclient/renewal_test.go
//
// What the renewal loop does when a trade does not land, which is the half of the contract a
// corpus cannot hold: a broker that is down is waited out, because this grant has no rotation
// window to miss and an outage past one token's life is the same event as a short one; a broker
// that refuses the identity stops the loop with a plain error, because no retry cures that; and
// a caller is handed no identity it cannot use, so nothing of its writes lands unauthenticated.
// When it trades again once a trade lands is the other half, held by testdata/renewal.json
// (TestRenewalCorpus, and TestTokenTradesAgainAtTheCorpusMoment through Token itself), which the
// TypeScript client's suite replays too.

package cipherclient

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/api/unreadablekeysettest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestARefusedIdentityStopsTheRenewalLoopWithAPlainError: the broker is told to refuse, and the
// loop ends saying so rather than asking again every quarter minute for ever.
func TestARefusedIdentityStopsTheRenewalLoopWithAPlainError(t *testing.T) {
	t.Parallel()
	broker := newStubBroker(t, func(int, url.Values) (int, map[string]any) {
		return 400, map[string]any{"error": "invalid_grant", "error_description": "no entry lists this account"}
	})
	client := refusalClient(t, broker)
	err := client.Run(context.Background(), func(context.Context, *Token) error {
		t.Error("the loop handed its caller a token the broker refused to mint")
		return nil
	})
	var refused *RefusedError
	if !errors.As(err, &refused) {
		t.Fatalf("Run = %v, want the broker's refusal", err)
	}
	if !strings.Contains(err.Error(), "no entry lists this account") {
		t.Errorf("Run's error is %q, want the broker's own words in it", err)
	}
	if trades := len(broker.Requests()); trades != 1 {
		t.Errorf("the loop made %d trades, want one: a refusal is not retried", trades)
	}
}

// TestABrokerThatIsDownIsWaitedOut: the first trade lands, the broker then answers nothing an
// answer can be read out of, and the loop keeps asking until it is up again — with the caller
// handed the token it already holds while that token is live, and no token at all once it is not.
func TestABrokerThatIsDownIsWaitedOut(t *testing.T) {
	t.Parallel()
	down := true
	broker := newStubBroker(t, func(n int, _ url.Values) (int, map[string]any) {
		if n > 0 && down {
			return 503, map[string]any{"error": "unavailable"}
		}
		return 200, map[string]any{
			"acc" + "ess_token": "dispatch-token", "token_type": "DPoP", "expires_in": 3600,
			"issued_token_type": "urn:ietf:params:oauth:token-type:access_token",
		}
	})
	client, err := New(Config{BrokerURL: broker.Address(), Key: testKey(t), Subject: projectedStub(), HTTP: &http.Client{Transport: ownTransport(t)}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()
	first, err := client.Token(ctx)
	if err != nil {
		t.Fatalf("Token: %v", err)
	}

	// The held token is due for renewal and still live, so the caller keeps writing while the
	// broker is down.
	inHand := client.held.Load()
	inHand.Expiry, inHand.renewsAt = time.Now().Add(30*time.Second), time.Now()
	held, err := client.Token(ctx)
	if err != nil || held.AccessToken != first.AccessToken {
		t.Fatalf("Token while the broker is down = %v, %v; want the token in hand, which is still live", held, err)
	}
	if trades := len(broker.Requests()); trades != 2 {
		t.Fatalf("the broker saw %d trades by Token's renewal, want 2: the first, and the renewal it answered 503", trades)
	}

	// Once it has run out there is no identity to write with, and the client says so rather
	// than handing its caller a token the broker will refuse.
	inHand = client.held.Load()
	inHand.Expiry, inHand.renewsAt = time.Now().Add(-time.Second), time.Now()
	if token, err := client.Token(ctx); err == nil {
		t.Fatalf("Token with nothing live left = %+v, want the failure", token)
	}

	down = false
	after, err := client.Token(ctx)
	if err != nil || after.AccessToken != "dispatch-token" {
		t.Fatalf("Token once the broker is up again = %v, %v; want a fresh trade, with no step by a person", after, err)
	}
}

// TestABusyBrokerIsAskedAgainRatherThanEndingTheLoop: the broker's token endpoint spends a
// bucket per source address, so a 429 is the one refusal a retry cures. A loop that stopped on
// it would enrol nothing from the moment the credential in hand lapsed, with only a restart to
// cure it — the failure a dev stack reproduces in seconds and a deployment meets behind one
// address.
func TestABusyBrokerIsAskedAgainRatherThanEndingTheLoop(t *testing.T) {
	t.Parallel()
	// The first trade lands; the three after it find the bucket empty; then it has refilled.
	const refusals = 3
	broker := newStubBroker(t, func(n int, _ url.Values) (int, map[string]any) {
		if n > 0 && n <= refusals {
			return 429, map[string]any{"error": "invalid_request", "error_description": "too many token requests; try again later"}
		}
		return 200, map[string]any{"access_token": "token-" + strconv.Itoa(n), "token_type": "DPoP", "expires_in": 3600}
	})
	client, err := New(Config{BrokerURL: broker.Address(), Key: testKey(t), Subject: projectedStub(), HTTP: &http.Client{Transport: ownTransport(t)}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()
	first, err := client.Token(ctx)
	if err != nil {
		t.Fatalf("Token: %v", err)
	}

	// A 429 while the token in hand is due for renewal and still live is no reason to stop
	// writing with it.
	inHand := client.held.Load()
	inHand.Expiry, inHand.renewsAt = time.Now().Add(30*time.Second), time.Now()
	held, err := client.Token(ctx)
	if err != nil || held.AccessToken != first.AccessToken {
		t.Fatalf("Token while the broker is busy = %v, %v; want the token in hand, which is still live", held, err)
	}
	if trades := len(broker.Requests()); trades != 2 {
		t.Fatalf("the broker saw %d trades by Token's renewal, want 2: the first, and the renewal it refused 429", trades)
	}

	// And the renewal loop waits the bucket out rather than ending: every wait fires at once,
	// so the two refusals left and the trade that follows them run at the test's speed.
	client.after = func(time.Duration) <-chan time.Time {
		fired := make(chan time.Time, 1)
		fired <- time.Now()
		return fired
	}
	loop, cancel := context.WithCancel(ctx)
	defer cancel()
	var landed atomic.Int64
	err = client.Run(loop, func(context.Context, *Token) error {
		landed.Add(1)
		cancel()
		return nil
	})
	if err != nil {
		t.Fatalf("Run = %v; want the 429s waited out, not the end of the loop", err)
	}
	if landed.Load() != 1 {
		t.Fatalf("the loop handed its caller %d tokens; want the one after the 429s", landed.Load())
	}
	if trades := len(broker.Requests()); trades != refusals+2 {
		t.Fatalf("the broker saw %d trades, want %d: Token's first and its refused renewal, the loop's %d refused, and the one that landed",
			trades, refusals+2, refusals-1)
	}
}

// renewalCorpusPath is the file both clients' suites replay their renewal rule against; the
// TypeScript suite reads it by relative path.
const renewalCorpusPath = "testdata/renewal.json"

// renewalCorpus is testdata/renewal.json: each row a token's life when it lands and how long after
// it lands the rule trades again, both in seconds.
type renewalCorpus struct {
	Version int `json:"version"`
	Rows    []struct {
		Name               string  `json:"name"`
		LifeSeconds        float64 `json:"life_seconds"`
		RenewsAfterSeconds float64 `json:"renews_after_seconds"`
	} `json:"rows"`
}

// TestRenewalCorpus replays every row of testdata/renewal.json through renewalAt: a token is
// traded again once half of what it had left when it landed has passed, and at once where it has
// already lapsed, the moment the TypeScript client, which replays the same file, trades it again.
func TestRenewalCorpus(t *testing.T) {
	t.Parallel()
	corpus := readRenewalCorpus(t)
	now := time.Now()
	for _, row := range corpus.Rows {
		t.Run(row.Name, func(t *testing.T) {
			client, err := New(Config{BrokerURL: cipheraddr.New("https://secrets.example"), Key: testKey(t), Subject: projectedStub(),
				Now: func() time.Time { return now }})
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			token := &Token{Expiry: now.Add(corpusSeconds(row.LifeSeconds))}
			if got, want := client.renewalAt(token, now).Sub(now), corpusSeconds(row.RenewsAfterSeconds); got != want {
				t.Errorf("a token of %v s renews %s after it lands, want %s", row.LifeSeconds, got, want)
			}
		})
	}
}

// TestALaunchersCredentialThatLapsesFirstDecidesTheRenewal: a token that names its launcher
// credential's expiry is traded again by that too, where it comes first: CredentialRenewBefore
// ahead of the credential's expiry, or at the credential's half life where that is later. Rows: an
// hour's token and an hour's credential, which the token's half life decides, 30 minutes on, with
// 30 minutes of the credential left; a credential of 40 minutes, due 25 minutes on, before the
// token's half life; a credential of 20 minutes, shorter than two of its windows, at its own half
// life; a credential that outlives the token, which the token decides; one already past as the
// token lands, which the token decides too, so a clock far off the broker's cannot make the client
// trade without pause; and a token that names none, the corpus's rule.
func TestALaunchersCredentialThatLapsesFirstDecidesTheRenewal(t *testing.T) {
	t.Parallel()
	now := time.Now()
	client, err := New(Config{BrokerURL: cipheraddr.New("https://secrets.example"), Key: testKey(t), Subject: projectedStub(),
		Now: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	for _, row := range []struct {
		name              string
		token, credential time.Duration // 0: the answer names no credential expiry
		want              time.Duration
	}{
		{name: "an hour's token and an hour's credential", token: time.Hour, credential: time.Hour, want: 30 * time.Minute},
		{name: "a credential due before the token's half life", token: time.Hour, credential: 40 * time.Minute, want: 25 * time.Minute},
		{name: "a credential shorter than two of its windows", token: time.Hour, credential: 20 * time.Minute, want: 10 * time.Minute},
		{name: "a credential that outlives the token", token: 15 * time.Minute, credential: time.Hour, want: 7*time.Minute + 30*time.Second},
		{name: "a credential already past", token: 15 * time.Minute, credential: -time.Minute, want: 7*time.Minute + 30*time.Second},
		{name: "no credential named", token: time.Hour, want: 30 * time.Minute},
	} {
		t.Run(row.name, func(t *testing.T) {
			token := &Token{Expiry: now.Add(row.token)}
			if row.credential != 0 {
				token.CredentialExpiresAt = now.Add(row.credential)
			}
			if got := client.renewalAt(token, now).Sub(now); got != row.want {
				t.Errorf("a token of %s naming a credential of %s renews %s after it lands, want %s", row.token, row.credential, got, row.want)
			}
		})
	}
}

// TestTokenTradesAgainAtTheCorpusMoment drives Token with a stepped clock across each row of
// testdata/renewal.json a token can land by: Token trades as the token lands, answers that token
// at every call a step apart before the corpus's renewal moment, and trades again at exactly that
// moment, which is when Run renews it and when the TypeScript client trades again. A Token that
// traded sooner would spend the broker's per-address bucket on tokens still good for half their
// life.
func TestTokenTradesAgainAtTheCorpusMoment(t *testing.T) {
	t.Parallel()
	const step = 500 * time.Millisecond
	ran := 0
	for _, row := range readRenewalCorpus(t).Rows {
		// The broker writes a token's life in whole seconds, and read refuses an answer with none
		// left, so only a row of a whole, positive life can land through Token: the rows of a life
		// of 0 s and -1 s cannot, and are left out.
		if row.LifeSeconds <= 0 || row.LifeSeconds != math.Trunc(row.LifeSeconds) {
			continue
		}
		ran++
		t.Run(row.Name, func(t *testing.T) {
			broker := newStubBroker(t, func(n int, _ url.Values) (int, map[string]any) {
				return 200, map[string]any{"access_token": "token-" + strconv.Itoa(n), "token_type": "DPoP", "expires_in": int64(row.LifeSeconds)}
			})
			landed := time.Now()
			clock := landed
			client, err := New(Config{BrokerURL: broker.Address(), Key: testKey(t), Subject: projectedStub(),
				Now: func() time.Time { return clock }, HTTP: &http.Client{Transport: ownTransport(t)}})
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			ctx := context.Background()
			if token, err := client.Token(ctx); err != nil || token.AccessToken != "token-0" {
				t.Fatalf("the first Token = %+v, %v; want the trade that lands the token", token, err)
			}
			renews := corpusSeconds(row.RenewsAfterSeconds)
			for elapsed := time.Duration(0); elapsed < renews; elapsed += step {
				clock = landed.Add(elapsed)
				token, err := client.Token(ctx)
				if trades := len(broker.Requests()); trades != 1 {
					t.Fatalf("Token %s after a token of %v s landed made %d trades; want the one it landed by, and none before the corpus's moment, %s after it landed",
						elapsed, row.LifeSeconds, trades, renews)
				}
				if err != nil || token.AccessToken != "token-0" {
					t.Fatalf("Token %s after a token of %v s landed = %+v, %v; want the token in hand", elapsed, row.LifeSeconds, token, err)
				}
			}
			clock = landed.Add(renews)
			token, err := client.Token(ctx)
			if trades := len(broker.Requests()); trades != 2 {
				t.Fatalf("Token at the corpus's moment, %s after a token of %v s landed, made %d trades in all; want two, the one it landed by and one at that moment",
					renews, row.LifeSeconds, trades)
			}
			if err != nil || token.AccessToken != "token-1" {
				t.Fatalf("Token at the corpus's moment, %s after a token of %v s landed = %+v, %v; want the fresh trade", renews, row.LifeSeconds, token, err)
			}
		})
	}
	if ran == 0 {
		t.Fatalf("%s holds no row of a whole, positive life", renewalCorpusPath)
	}
}

// TestRunRenewsAtTheMomentWorkedOutAsTheTokenLanded: Run trades again at the renewal moment it
// stored as the token landed, however long onToken took, and RenewalAt answers that same moment
// inside onToken, where natscred's keeper reads it. A token of 400 s renews at its half life, 200 s
// after it lands. An onToken that takes 40 s leaves it 360 s, whose half, worked out again then, is
// 220 s after the landing: a loop that worked the moment out after onToken renewed 20 s late, half
// of what onToken took.
func TestRunRenewsAtTheMomentWorkedOutAsTheTokenLanded(t *testing.T) {
	t.Parallel()
	const (
		life = 400 * time.Second
		took = 40 * time.Second
		// renews is half of life.
		renews = 200 * time.Second
	)
	broker := newStubBroker(t, func(n int, _ url.Values) (int, map[string]any) {
		return 200, map[string]any{"access_token": "token-" + strconv.Itoa(n), "token_type": "DPoP", "expires_in": int64(life / time.Second)}
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	landed := time.Date(2026, 11, 22, 4, 0, 0, 0, time.UTC)
	clock := &waitingClock{now: landed, stop: ctx}
	client, err := New(Config{BrokerURL: broker.Address(), Key: testKey(t), Subject: projectedStub(), Now: clock.Now, After: clock.After, HTTP: &http.Client{Transport: ownTransport(t)}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	// arrivals is the loop's clock as each token reached onToken.
	var arrivals []time.Time
	err = client.Run(ctx, func(_ context.Context, token *Token) error {
		arrivals = append(arrivals, clock.now)
		if len(arrivals) == 2 {
			cancel()
			return nil
		}
		clock.now = clock.now.Add(took)
		if got := client.RenewalAt(token); !got.Equal(landed.Add(renews)) {
			t.Errorf("RenewalAt %s after the token landed answers %s after the landing, want %s: the moment worked out as it landed", took, got.Sub(landed), renews)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("Run = %v, want it to end with its context", err)
	}
	if len(arrivals) != 2 {
		t.Fatalf("the loop handed its caller %d tokens, want the first and its renewal", len(arrivals))
	}
	if got := arrivals[1].Sub(landed); got != renews {
		t.Errorf("the renewal landed %s after the token it renews, want %s: the moment worked out as that token landed, whatever the %s onToken took", got, renews, took)
	}
	if trades := len(broker.Requests()); trades != 2 {
		t.Errorf("the broker saw %d trades, want two: the first and its renewal", trades)
	}
}

// TestRunTradesAgainThroughTheSecondHalfOfTheTokenInHand: while the token in hand is still live,
// Run waits no longer than half of what is left of it between two trades, nor less than a second,
// and the wait a 503 asked for still wins where it is longer. A token of 120 s lands and every
// trade after it is answered 503: the loop sleeps to its renewal, 60 s on, and then, where its
// doubling steps are 15 s, 30 s, 60 s and on, waits 15 s, 22.5 s and 11.25 s, halving what is left
// down to 1 s, which it waits twice, and once the token has lapsed takes its doubling step again,
// by then 5 minutes. The doubling steps alone would trade at 75 s, 105 s and 165 s, leaving the
// last 15 s of the token with no trade, where a stall that ended would still lapse it. A 503 asking
// for 45 s is waited out in full both times, though half of what is left of the token is 30 s and
// then 7.5 s. The control is a loop that never lands a token: with nothing live in hand its waits
// are the doubling steps alone, 15 s to a cap of 5 minutes.
func TestRunTradesAgainThroughTheSecondHalfOfTheTokenInHand(t *testing.T) {
	t.Parallel()
	const life = 120 * time.Second
	outage := keySetOutage(t)
	for _, row := range []struct {
		name string
		// lands is whether the first trade lands a token of life; every other trade is answered
		// answer, and the trade after the last of want ends the loop.
		lands  bool
		answer unreadablekeysettest.Answer
		want   []time.Duration
	}{
		{"a live token, and a broker answering 503 with no wait", true, outage.Asking(""), []time.Duration{
			60 * time.Second, 15 * time.Second, 22500 * time.Millisecond, 11250 * time.Millisecond, 5625 * time.Millisecond,
			2812500 * time.Microsecond, 1406250 * time.Microsecond, time.Second, time.Second, 5 * time.Minute,
		}},
		{"a live token, and a 503 asking for longer than half of what is left of it", true, outage.Asking("45"), []time.Duration{
			60 * time.Second, 45 * time.Second, 45 * time.Second,
		}},
		{"control: no token in hand", false, outage.Asking(""), []time.Duration{
			15 * time.Second, 30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute, 5 * time.Minute, 5 * time.Minute,
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			clock := &waitingClock{now: outageStart, stop: ctx}
			broker := newOutageBroker(t, clock, func(n int) *unreadablekeysettest.Answer {
				switch {
				case n == 0 && row.lands:
					return nil
				case n == len(row.want):
					cancel()
				}
				return &row.answer
			}, func(int) map[string]any {
				return map[string]any{"access_token": "access-token-0", "token_type": "DPoP", "expires_in": int64(life / time.Second)}
			})
			landed := 0
			err := outageClient(t, broker, clock, nil).Run(ctx, func(context.Context, *Token) error { landed++; return nil })
			if err != nil {
				t.Fatalf("Run = %v; want no error once its context ends: an outage is no refusal", err)
			}
			want := 0
			if row.lands {
				want = 1
			}
			if landed != want {
				t.Fatalf("the loop handed its caller %d tokens, want %d", landed, want)
			}
			if waits := clock.Waits(); !slices.Equal(waits, row.want) {
				t.Errorf("the loop waited %v between its trades (at %v after the start), want %v", waits, sinceStart(broker.Arrivals()), row.want)
			}
		})
	}
}

// TestTokenReusesAShortTokenUntilHalfwayThroughItsLife: Token reuses a short token, such as the
// 270 seconds the broker gives a restricted member's machine login, until halfway through what was
// left of its life when it landed, as Run renews one (renewalAt), rather than trading again at
// every call, which empties the broker's bucket.
func TestTokenReusesAShortTokenUntilHalfwayThroughItsLife(t *testing.T) {
	t.Parallel()
	broker := newStubBroker(t, func(n int, _ url.Values) (int, map[string]any) {
		return 200, map[string]any{"access_token": "token-" + strconv.Itoa(n), "token_type": "DPoP", "expires_in": 300}
	})
	now := time.Now()
	client, err := New(Config{BrokerURL: broker.Address(), Key: testKey(t), Subject: projectedStub(), Now: func() time.Time { return now }, HTTP: &http.Client{Transport: ownTransport(t)}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()
	first, err := client.Token(ctx)
	if err != nil {
		t.Fatalf("Token: %v", err)
	}
	now = now.Add(100 * time.Second)
	if again, err := client.Token(ctx); err != nil || again.AccessToken != first.AccessToken {
		t.Fatalf("Token 100 s into a token of 300 s = %v, %v; want the token in hand", again, err)
	}
	if trades := len(broker.Requests()); trades != 1 {
		t.Fatalf("the broker saw %d trades by 100 s into a token of 300 s, want 1", trades)
	}
	now = now.Add(60 * time.Second)
	if renewed, err := client.Token(ctx); err != nil || renewed.AccessToken == first.AccessToken {
		t.Fatalf("Token 160 s into a token of 300 s = %v, %v; want a fresh token past the halfway mark", renewed, err)
	}
	if trades := len(broker.Requests()); trades != 2 {
		t.Fatalf("the broker saw %d trades by 160 s into a token of 300 s, want 2", trades)
	}
}

// readRenewalCorpus is testdata/renewal.json, refused where it is not version 2 with rows.
func readRenewalCorpus(t *testing.T) renewalCorpus {
	t.Helper()
	data, err := os.ReadFile(renewalCorpusPath)
	if err != nil {
		t.Fatalf("read %s: %v", renewalCorpusPath, err)
	}
	var corpus renewalCorpus
	if err := json.Unmarshal(data, &corpus); err != nil {
		t.Fatalf("parse %s: %v", renewalCorpusPath, err)
	}
	if corpus.Version != 2 || len(corpus.Rows) == 0 {
		t.Fatalf("%s is version %d with %d rows, want version 2 with rows", renewalCorpusPath, corpus.Version, len(corpus.Rows))
	}
	return corpus
}

// corpusSeconds is one of the corpus's times, written in seconds, as a duration.
func corpusSeconds(s float64) time.Duration { return time.Duration(s * float64(time.Second)) }

// TestADPoPRefusalKeepsTheRenewalLoopTrading: a proof the broker refuses for its own clock, or
// for a nonce it wanted, is nothing a restart cures and everything the next trade may. A helper
// started at boot, before NTP has corrected the host's clock, is refused `invalid_dpop_proof`
// by a broker whose skew window is 60 s; stopping there would leave it holding no launcher
// credential, answering NO_CREDENTIAL to every register and sign, until somebody restarted it.
// Each retry row proves the loop still waiting to trade again by its reaching the retry wait after
// the refused trade, which this test's wait hook records and ends with no error, while the control
// — a refusal that is the broker's final word — returns that refusal before any wait, so its hook
// never runs. A loop that retries without waiting through Client.after fails its row by name at
// its second trade, which the stub broker reports and ends the loop at, rather than spin against
// the stub; one that neither waits nor trades again fails its row by name when the loop's context
// gives up at testwait's moment, rather than hang to go test's alarm.
func TestADPoPRefusalKeepsTheRenewalLoopTrading(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		code  string
		stops bool
	}{
		{"invalid_dpop_proof", false},
		{"use_dpop_nonce", false},
		{"invalid_grant", true},
	} {
		t.Run(tc.code, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			var waited atomic.Bool
			broker := newStubBroker(t, func(n int, _ url.Values) (int, map[string]any) {
				if n > 0 {
					t.Errorf("Run on %s traded again without its retry wait (Client.after)", tc.code)
					cancel()
				}
				return 400, map[string]any{"error": tc.code, "error_description": "the proof was refused"}
			})
			client := refusalClient(t, broker)
			client.after = func(time.Duration) <-chan time.Time {
				waited.Store(true)
				cancel()
				return nil
			}
			err := client.Run(ctx, func(context.Context, *Token) error {
				t.Error("the loop handed its caller a token the broker refused to mint")
				return nil
			})
			var refused *RefusedError
			switch stopped := errors.As(err, &refused); {
			case tc.stops && !stopped:
				t.Fatalf("Run on %s = %v, want it to stop with the broker's refusal", tc.code, err)
			case !tc.stops && stopped:
				t.Fatalf("Run on %s stopped with %v, want it still waiting to trade again: the next trade can succeed", tc.code, err)
			case !tc.stops && err != nil:
				t.Fatalf("Run on %s = %v, want no error when its context ends", tc.code, err)
			}
			switch ran := waited.Load(); {
			case !tc.stops && !ran:
				t.Fatalf("Run on %s never reached its retry wait (Client.after)", tc.code)
			case tc.stops && ran:
				t.Fatalf("Run on %s reached a retry wait (Client.after), want the broker's final refusal returned before any wait", tc.code)
			}
		})
	}
}

const (
	retriedRefusalLine  = "the secrets broker refused a trade, which a later trade may cure"
	retriedNoAnswerLine = "a trade got no usable answer from the secrets broker"
)

func TestARetriedTradeIsLoggedAsWhatHappened(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		status   int
		body     map[string]any
		noAnswer bool
		code     string
	}{
		{name: "a person Dispatch holds", status: 400, code: "membership_held",
			body: map[string]any{"error": "membership_held", "error_description": heldDescription}},
		{name: "an empty bucket", status: 429, code: "invalid_request",
			body: map[string]any{"error": "invalid_request", "error_description": "too many token requests; try again later"}},
		{name: "a proof outside the skew window", status: 400, code: "invalid_dpop_proof",
			body: map[string]any{"error": "invalid_dpop_proof", "error_description": "the proof's iat is outside the broker's skew window"}},
		{name: "a proof with no nonce", status: 400, code: "use_dpop_nonce",
			body: map[string]any{"error": "use_dpop_nonce", "error_description": "the broker wants a nonce in the proof"}},
		{name: "a broker answering 503", status: 503, body: map[string]any{"error": "unavailable"}},
		// The broker's answer to a machine login's trade while Dispatch cannot be asked what kind
		// of member the login's approver is, as through a restart of Dispatch: no person acts, and
		// the loop trades again on its schedule until Dispatch answers.
		{name: "a broker that cannot ask Dispatch a member kind", status: 503, body: map[string]any{"error": "temporarily_unavailable",
			"error_description": "Dispatch could not be asked what kind of member the machine login's approver is, so this broker cannot tell whether the token is held to one project; try again."}},
		{name: "a broker answering nothing", noAnswer: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			broker := newStubBroker(t, func(n int, _ url.Values) (int, map[string]any) {
				if n == 0 {
					return 200, mintedToken(1)
				}
				if tc.noAnswer {
					// The stub reads the request before calling this function. End it without
					// a response instead of racing a new connection against listener shutdown.
					panic(http.ErrAbortHandler)
				}
				return tc.status, tc.body
			})
			logged := &logtest.Recorder{}
			client, err := New(Config{BrokerURL: cipheraddr.New(broker.URL()), Key: testKey(t), Subject: projectedStub(), Log: slog.New(logged), HTTP: broker.server.Client()})
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			ctx := context.Background()
			if _, err := client.Token(ctx); err != nil {
				t.Fatalf("the first trade: %v", err)
			}

			inHand := client.held.Load()
			inHand.Expiry, inHand.renewsAt = time.Now().Add(30*time.Second), time.Now()
			if held, err := client.Token(ctx); err != nil || held.AccessToken != mintedToken(1)["access_token"] {
				t.Fatalf("Token = %+v, %v; want the token in hand, which is still live", held, err)
			}
			if n := len(broker.Requests()); n != 2 {
				t.Fatalf("the broker saw %d trades; want two, the first and Token's renewal", n)
			}
			loop, cancel := context.WithCancel(ctx)
			client.after = func(time.Duration) <-chan time.Time {
				cancel()
				return nil
			}
			if err := client.Run(loop, func(context.Context, *Token) error {
				t.Error("the loop handed its caller a token from a trade that failed")
				return nil
			}); err != nil {
				t.Fatalf("Run = %v; want it waiting to ask again", err)
			}

			client.mu.Lock()
			_, tradeErr := client.trade(ctx)
			client.mu.Unlock()
			if tradeErr == nil {
				t.Fatal("a trade after the loop succeeded; want it failing as every trade after the first does")
			}

			want := retriedRefusalLine
			if tc.code == "" {
				want = retriedNoAnswerLine
			}
			for _, suffix := range []string{"; the token in hand is still live", "; asking again"} {
				var lines []map[string]string
				for _, record := range logged.Records() {
					if strings.Contains(record.Message, "did not answer") {
						t.Errorf("the client logged %q: the broker answered, or the line names what it did", record.Message)
					}
					if record.Message == want+suffix {
						lines = append(lines, attrsOf(t, record))
					}
				}
				if len(lines) != 1 {
					t.Fatalf("the client logged %d lines %q; want one (log: %v)", len(lines), want+suffix, messagesOf(logged.Records()))
				}
				line := lines[0]
				if line["code"] != tc.code {
					t.Errorf("the line %q names the code %q; want %q", want+suffix, line["code"], tc.code)
				}
				if line["error"] != tradeErr.Error() {
					t.Errorf("the line %q carries the error %q; want the trade's error whole, %q", want+suffix, line["error"], tradeErr.Error())
				}
				if tc.code != "" {
					if line["status"] != strconv.Itoa(tc.status) {
						t.Errorf("the line %q names the status %q; want %d", want+suffix, line["status"], tc.status)
					}
					if description := tc.body["error_description"].(string); !strings.Contains(line["error"], description) {
						t.Errorf("the line %q carries the error %q; want the broker's words %q", want+suffix, line["error"], description)
					}
				} else if _, named := line["status"]; named {
					t.Errorf("the line %q names a status %q; a trade with no usable answer has none", want+suffix, line["status"])
				}
			}
		})
	}
}

func attrsOf(t *testing.T, record slog.Record) map[string]string {
	t.Helper()
	attrs := map[string]string{}
	record.Attrs(func(attr slog.Attr) bool {
		if _, twice := attrs[attr.Key]; twice {
			t.Errorf("the line %q carries the key %q twice", record.Message, attr.Key)
		}
		attrs[attr.Key] = attr.Value.String()
		return true
	})
	return attrs
}

func messagesOf(records []slog.Record) []string {
	messages := make([]string, 0, len(records))
	for _, record := range records {
		messages = append(messages, record.Message)
	}
	return messages
}

func refusalClient(t *testing.T, broker *stubBroker) *Client {
	t.Helper()
	client, err := New(Config{BrokerURL: broker.Address(), Key: testKey(t), Subject: projectedStub(), HTTP: &http.Client{Transport: ownTransport(t)}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return client
}

func projectedStub() Source {
	return &scriptedSource{
		token:     "projected.service.account.token",
		tokenType: "urn:envoy:params:oauth:token-type:kubernetes-service-account",
		describe:  "a pod's projected service-account token",
	}
}
