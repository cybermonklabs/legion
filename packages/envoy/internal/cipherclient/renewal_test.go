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

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/api/unreadablekeysettest"
	"github.com/sjawhar/envoy/internal/testwait"
)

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

	inHand := client.held.Load()
	inHand.Expiry, inHand.renewsAt = time.Now().Add(30*time.Second), time.Now()
	held, err := client.Token(ctx)
	if err != nil || held.AccessToken != first.AccessToken {
		t.Fatalf("Token while the broker is down = %v, %v; want the token in hand, which is still live", held, err)
	}
	if trades := len(broker.Requests()); trades != 2 {
		t.Fatalf("the broker saw %d trades by Token's renewal, want 2: the first, and the renewal it answered 503", trades)
	}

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

func TestABusyBrokerIsAskedAgainRatherThanEndingTheLoop(t *testing.T) {
	t.Parallel()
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

	inHand := client.held.Load()
	inHand.Expiry, inHand.renewsAt = time.Now().Add(30*time.Second), time.Now()
	held, err := client.Token(ctx)
	if err != nil || held.AccessToken != first.AccessToken {
		t.Fatalf("Token while the broker is busy = %v, %v; want the token in hand, which is still live", held, err)
	}
	if trades := len(broker.Requests()); trades != 2 {
		t.Fatalf("the broker saw %d trades by Token's renewal, want 2: the first, and the renewal it refused 429", trades)
	}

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

const renewalCorpusPath = "testdata/renewal.json"

type renewalCorpus struct {
	Version int `json:"version"`
	Rows    []struct {
		Name               string  `json:"name"`
		LifeSeconds        float64 `json:"life_seconds"`
		RenewsAfterSeconds float64 `json:"renews_after_seconds"`
	} `json:"rows"`
}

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
		token, credential time.Duration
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

func TestTokenTradesAgainAtTheCorpusMoment(t *testing.T) {
	t.Parallel()
	const step = 500 * time.Millisecond
	ran := 0
	for _, row := range readRenewalCorpus(t).Rows {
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
				Now: func() time.Time { return clock }, Random: func() float64 { return 1 }, HTTP: &http.Client{Transport: ownTransport(t)}})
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

func TestATokenIsRenewedAtADrawnTime(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		number float64
		want   time.Duration
	}{
		{"the lowest number", 0, 216 * time.Second},
		{"a quarter", 0.25, 229500 * time.Millisecond},
		{"the highest number", 1, 270 * time.Second},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			broker := newStubBroker(t, func(n int, _ url.Values) (int, map[string]any) {
				return 200, pathAnswer(n, map[string]any{"envoy_path": "native", "expires_in": 540})
			})
			now := outageStart
			client := pathClient(t, broker, func(cfg *Config) {
				cfg.Now, cfg.Random = func() time.Time { return now }, inTurn(row.number, 0.5)
			})
			first, err := client.Token(t.Context())
			require.NoError(t, err)
			for _, passed := range []time.Duration{0, time.Minute, row.want - 1} {
				now = outageStart.Add(passed)
				require.Equal(t, row.want, client.RenewalAt(first).Sub(outageStart), "the renewal as the client tells it %s after the token landed", passed)
				held, err := client.Token(t.Context())
				require.NoError(t, err)
				require.Equal(t, "token-0", held.AccessToken, "%s after the token landed", passed)
			}
			now = outageStart.Add(row.want)
			renewed, err := client.Token(t.Context())
			require.NoError(t, err)
			require.Equal(t, "token-1", renewed.AccessToken)
		})
	}
}

func TestRunRenewsAtTheMomentWorkedOutAsTheTokenLanded(t *testing.T) {
	t.Parallel()
	const (
		life   = 400 * time.Second
		took   = 40 * time.Second
		renews = 200 * time.Second
	)
	broker := newStubBroker(t, func(n int, _ url.Values) (int, map[string]any) {
		return 200, map[string]any{"access_token": "token-" + strconv.Itoa(n), "token_type": "DPoP", "expires_in": int64(life / time.Second)}
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	landed := time.Date(2026, 11, 22, 4, 0, 0, 0, time.UTC)
	clock := &waitingClock{now: landed, stop: ctx}
	client, err := New(Config{BrokerURL: broker.Address(), Key: testKey(t), Subject: projectedStub(), Now: clock.Now, After: clock.After, Random: func() float64 { return 1 }, HTTP: &http.Client{Transport: ownTransport(t)}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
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

func TestRunTradesAgainThroughTheSecondHalfOfTheTokenInHand(t *testing.T) {
	t.Parallel()
	const life = 120 * time.Second
	outage := keySetOutage(t)
	for _, row := range []struct {
		name   string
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

func corpusSeconds(s float64) time.Duration { return time.Duration(s * float64(time.Second)) }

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
