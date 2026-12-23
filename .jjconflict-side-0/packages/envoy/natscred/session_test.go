package natscred_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natscred"
)

// stubBroker answers every trade with a fresh DPoP-bound token, tok-1, tok-2 and so on, the first
// living firstLife and each after it 15 minutes.
func stubBroker(t *testing.T, firstLife time.Duration) (url string, trades *atomic.Int64) {
	t.Helper()
	trades = &atomic.Int64{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != cipherclient.TokenPath {
			http.NotFound(w, r)
			return
		}
		trade := trades.Add(1)
		life := 15 * time.Minute
		if trade == 1 {
			life = firstLife
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": fmt.Sprintf("tok-%d", trade), "token_type": "DPoP",
			"issued_token_type": "urn:ietf:params:oauth:token-type:access_token", "expires_in": int(life.Seconds()),
		})
	}))
	t.Cleanup(server.Close)
	return server.URL, trades
}

// halfLeft stands in for cipherclient.Client.RenewalAt on a token built by hand: half of what the
// token has left as of now, the client's rule for an access token, and now for one already lapsed.
func halfLeft(token *cipherclient.Token) time.Time {
	now := time.Now()
	return now.Add(max(token.Expiry.Sub(now), 0) / 2)
}

func connect(t *testing.T, url string, options ...nats.Option) (*nats.Conn, error) {
	t.Helper()
	nc, err := nats.Connect(url, append([]nats.Option{nats.Timeout(10 * time.Second), nats.NoReconnect()}, options...)...)
	if err == nil {
		t.Cleanup(nc.Close)
	}
	return nc, err
}

// The session credential's proof is the one ciphertoken checks: a session trading at its broker
// connects through the auth service and is admitted to its own channel. One token is taken per
// CONNECT, so a token that rotates between the signature and the token handler is not what the
// connection presents: the proof's 'ath' names the token sent, and the connection is admitted.
// The control reads the token again in its token handler, sends the rotated one beside a proof of
// the first, and is refused for the proof's 'ath'.
func TestConnectionProofVerifiesWithBrokertoken(t *testing.T) {
	key, err := proof.NewKey()
	require.NoError(t, err)
	tokens := func(token string) bool {
		return strings.HasPrefix(token, "tok-") || strings.HasPrefix(token, "rotated-") || strings.HasPrefix(token, "control-")
	}
	rig := newRig(t, liveFor(thumbprint(t, key), tokens), nil)

	t.Run("a session trading at its broker", func(t *testing.T) {
		brokerURL, trades := stubBroker(t, 15*time.Minute)
		identity := filepath.Join(t.TempDir(), "token")
		require.NoError(t, os.WriteFile(identity, []byte("pod-token"), 0o600))
		client, err := cipherclient.New(cipherclient.Config{BrokerURL: cipheraddr.New(brokerURL), Key: key, Subject: cipherclient.NewProjectedToken(identity), Session: "ses_a"})
		require.NoError(t, err)
		option, _ := natscred.Session(client)
		nc, err := connect(t, rig.url, option)
		require.NoError(t, err, "the session's credential was refused:\n%s", rig.log.String())
		_, err = nc.SubscribeSync(bus.DeliverSubject("ses_a"))
		require.NoError(t, err)
		require.NoError(t, nc.Flush())
		require.EqualValues(t, 1, trades.Load())
	})

	// rotating answers first, then second for every later read: the rotation lands between the
	// one read a CONNECT makes for its signature and anything read after it.
	rotating := func(first, second string) (func(context.Context) (string, error), *atomic.Int64) {
		reads := &atomic.Int64{}
		return func(context.Context) (string, error) {
			if reads.Add(1) == 1 {
				return first, nil
			}
			return second, nil
		}, reads
	}
	t.Run("a token rotated between the signature and the token", func(t *testing.T) {
		current, reads := rotating("rotated-1", "rotated-2")
		option, _ := natscred.SessionFrom(key, current)
		_, err := connect(t, rig.url, option)
		require.NoError(t, err, "the snapshot's connection was refused:\n%s", rig.log.String())
		require.EqualValues(t, 1, reads.Load(), "the CONNECT read the token more than once")
		rotated, _ := current(t.Context())
		require.Equal(t, "rotated-2", rotated, "the token did rotate after the signature")
	})
	t.Run("control: a token handler that reads the token again", func(t *testing.T) {
		current, _ := rotating("control-1", "control-2")
		_, sign := natscred.SessionFrom(key, current)
		_, err := connect(t, rig.url,
			nats.UserJWT(func() (string, error) { return natscred.PlaceholderJWT, nil }, sign),
			nats.TokenHandler(func() string { token, _ := current(context.Background()); return token }))
		require.ErrorIs(t, err, nats.ErrAuthorization)
		require.Eventually(t, func() bool { return rig.refused(t, "proof_invalid") >= 1 },
			5*time.Second, 50*time.Millisecond, "the service did not refuse the rotated token for its proof:\n%s", rig.log.String())
	})
}

// The renewal loop's first token is no renewal while the presented token outlives its renewal, so
// the reconnect a real server sees is the one on the second.
func TestSessionKeeperReconnectsOnEachTokenAfterTheFirst(t *testing.T) {
	_, url := testnats.Start(t)
	var reconnected atomic.Int64
	firstReconnect, onReconnect := watchReconnects(&reconnected)
	nc, err := nats.Connect(url, nats.Timeout(10*time.Second), nats.ReconnectWait(50*time.Millisecond), onReconnect)
	require.NoError(t, err)
	defer nc.Close()
	reconnecting := nc.StatusChanged(nats.RECONNECTING)
	defer nc.RemoveStatusListener(reconnecting)

	// run lands each token the test sends it, as cipherclient.Client.Run lands each it trades,
	// each living 15 minutes and renewed at its half life, 7.5 minutes on; the token the
	// connection presented lives as long, so it outlives the first token's renewal.
	landed, handled := make(chan string), make(chan struct{})
	run := func(ctx context.Context, onToken func(context.Context, *cipherclient.Token) error) error {
		for {
			select {
			case <-ctx.Done():
				return nil
			case token := <-landed:
				if err := onToken(ctx, &cipherclient.Token{AccessToken: token, Expiry: landedAt.Add(15 * time.Minute)}); err != nil {
					return err
				}
				select {
				case handled <- struct{}{}:
				case <-ctx.Done():
					return nil
				}
			}
		}
	}
	presented := &cipherclient.Token{AccessToken: "presented-not-a-secret", Expiry: landedAt.Add(15 * time.Minute)}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	kept := keepUntilEnded(ctx, natscred.SessionKeeper(run, renewedAt, presented), nc)
	defer func() {
		cancel()
		requireEnded(t, kept, "the test canceled it")
	}()
	land := func(token string) {
		t.Helper()
		select {
		case landed <- token:
		case <-kept:
			t.Fatalf("the keeper stopped before %s landed", token)
		case <-ctx.Done():
			t.Fatalf("wait to land %s: %v", token, ctx.Err())
		}
		select {
		case <-handled:
		case <-kept:
			t.Fatalf("the keeper stopped on %s", token)
		case <-ctx.Done():
			t.Fatalf("wait for the keeper to handle %s: %v", token, ctx.Err())
		}
	}

	land("tok-first")
	select {
	case <-reconnecting:
		t.Fatal("the keeper cut the connection on its first token")
	default:
	}
	land("tok-second")
	awaitReconnect(t, firstReconnect, 5*time.Second, "the keeper's reconnect with the second token")
	require.EqualValues(t, 1, reconnected.Load())
}

// A presented token that lapses before the loop's first token is renewed would be dropped by the
// server at its own expiry before a later token landed, so the keeper reconnects on the first,
// and the reconnect presents the token the loop holds rather than trading again.
func TestSessionKeeperMovesOffAPresentedTokenThatLapsesFirst(t *testing.T) {
	key, err := proof.NewKey()
	require.NoError(t, err)
	rig := newRig(t, liveFor(thumbprint(t, key), func(token string) bool { return strings.HasPrefix(token, "tok-") }), nil)
	identity := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(identity, []byte("pod-token"), 0o600))
	// The presented token lives 7 minutes; the loop's first token lives 15 minutes and is renewed
	// at its half life, 7.5 minutes on (Client.RenewalAt).
	brokerURL, trades := stubBroker(t, 7*time.Minute)
	fake := clocktest.New(time.Now())
	client, err := cipherclient.New(cipherclient.Config{
		BrokerURL: cipheraddr.New(brokerURL), Key: key, Subject: cipherclient.NewProjectedToken(identity), Session: "ses_a",
		Now: fake.Now, After: fake.After,
	})
	require.NoError(t, err)
	option, keeper := natscred.Session(client)
	var reconnected atomic.Int64
	firstReconnect, onReconnect := watchReconnects(&reconnected)
	nc, err := nats.Connect(rig.url, option, nats.Timeout(10*time.Second), nats.ReconnectWait(50*time.Millisecond), onReconnect)
	require.NoError(t, err, "the session's credential was refused:\n%s", rig.log.String())
	defer nc.Close()
	ctx, cancel := context.WithCancel(t.Context())
	kept := keepUntilEnded(ctx, keeper, nc)
	defer func() {
		cancel()
		requireEnded(t, kept, "the test canceled it")
	}()
	awaitReconnect(t, firstReconnect, 5*time.Second, "the keeper's reconnect off the presented token that lapses first")
	require.True(t, nc.IsConnected())
	require.EqualValues(t, 1, reconnected.Load())
	require.EqualValues(t, 2, trades.Load(), "the reconnect traded again rather than presenting the loop's token")
}
