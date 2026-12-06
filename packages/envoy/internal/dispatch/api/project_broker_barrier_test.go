package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/testwait"
)

func outsideTokenRig(t *testing.T) *privacyRouteRig {
	t.Helper()
	return newPrivacyRouteRig(t, func(c *privacyRigConfig) { c.key = ciphertest.ExchangeProject; c.daemon = true })
}

// The same staged-expiry shape oauth/exchange_test.go uses: both the indexed
// expiry and the library's stored session expire. No production lifetime changes.
func expireOutsideToken(t *testing.T, r *privacyRouteRig, token string) {
	t.Helper()
	_, signature, found := strings.Cut(token, ".")
	if !found {
		t.Fatal("real broker token has no signature")
	}
	tag, err := r.broker.Store.Pool.Exec(t.Context(), `update oauth_access_tokens set expires_at=timestamptz '2000-01-01 00:00:00+00',
  request=jsonb_set(request,'{session,expires_at,access_token}',to_jsonb(timestamptz '2000-01-01 00:00:00+00')) where signature=$1`, signature)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("stage actual token expiry: %v, %v", tag, err)
	}
	if r.broker.Introspect(t, token).Active {
		t.Fatal("staged expired token still introspects active")
	}
}

func revokeOutsideToken(t *testing.T, r *privacyRouteRig, token string, client *http.Client) {
	t.Helper()
	form := url.Values{"client_id": {oauthwire.ExchangeClientID}, "token": {token}, "token_type_hint": {"access_token"}}
	request, err := http.NewRequestWithContext(t.Context(), "POST", r.broker.URL+"/v1/oauth/revoke", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != 200 {
		t.Fatalf("real token revocation = %d", response.StatusCode)
	}
	if r.broker.Introspect(t, token).Active {
		t.Fatal("revoked token still introspects active")
	}
}

func TestTheSwitchWaitsForAnOutsideTokenMintedBeforeClosing(t *testing.T) {
	t.Parallel()
	for _, ending := range []string{"revoked", "expired"} {
		t.Run(ending, func(t *testing.T) {
			r := outsideTokenRig(t)
			token, client, _ := r.exchange(ciphertest.ExchangeAccount, "public-pod")
			since := r.close()
			r.confirmExcept(since)
			r.ageFloor()
			r.completeCode("OUTSIDE_TOKENS_LIVE")
			if ending == "revoked" {
				revokeOutsideToken(t, r, token, client)
			} else {
				expireOutsideToken(t, r, token)
			}
			r.completeCode("")
		})
	}
}

func TestTheSwitchWaitsForATokenMintedDuringAnOutage(t *testing.T) {
	t.Parallel()
	r := outsideTokenRig(t)
	first, _, _ := r.exchange(ciphertest.ExchangeAccount, "prime-public")
	expireOutsideToken(t, r, first)
	since := r.close()
	r.accessOff.Store(true)
	token, _, _ := r.exchange(ciphertest.ExchangeAccount, "outage-public-pod")
	r.confirmExcept(since)
	r.ageFloor()
	r.completeCode("OUTSIDE_TOKENS_LIVE")
	expireOutsideToken(t, r, token)
	r.completeCode("")
}

func requireRefusedOutsideTrade(t *testing.T, r *privacyRouteRig, base string) {
	t.Helper()
	status, body, _, _ := r.exchangeRaw(base, ciphertest.ExchangeAccount, "after-fence")
	var refusal struct {
		Error string `json:"error"`
	}
	json.Unmarshal(body, &refusal)
	if status != 400 || refusal.Error != "invalid_target" {
		t.Fatalf("outside trade after durable fence = %d: %s", status, body)
	}
}

func TestTheBrokersFenceHoldsTheSwitch(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"twoReplicasOneStore", "restartAfterTheFence", "mintStartedBeforeTheFence", "publicClosingPublicClosing", "mintAfterFenceAndZeroCount", "brokerReadingNoStateRefusesTheFence"} {
		t.Run(name, func(t *testing.T) {
			if name == "brokerReadingNoStateRefusesTheFence" {
				r := newPrivacyRouteRig(t, func(c *privacyRigConfig) { c.withoutState = true })
				since := r.close()
				r.confirmExcept(since)
				r.ageFloor()
				r.completeCode("BROKER_READS_NO_PROJECT_STATE")
				if proofs := r.privacy("alice").Confirmations; slices.ContainsFunc(proofs, func(c closingConfirmation) bool { return c.Stopper == "broker" }) {
					t.Fatal("refused fence wrote a broker confirmation")
				}
				return
			}
			r := outsideTokenRig(t)
			replica := r.broker.Replica(t)
			status, raw, _, _ := r.exchangeRaw(replica, ciphertest.ExchangeAccount, "prime-replica")
			var prime struct {
				AccessToken string `json:"access_token"`
			}
			if status != 200 || json.Unmarshal(raw, &prime) != nil || prime.AccessToken == "" {
				t.Fatalf("prime public replica = %d: %s", status, raw)
			}
			expireOutsideToken(t, r, prime.AccessToken)
			if name == "mintStartedBeforeTheFence" {
				gate, err := r.broker.Store.Pool.Begin(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				defer gate.Rollback(t.Context())
				if err := oauthstore.LockDeveloperBoxCount(t.Context(), gate, r.key); err != nil {
					t.Fatal(err)
				}
				type tradeAnswer struct {
					status int
					body   []byte
				}
				trade := make(chan tradeAnswer, 1)
				go func() {
					status, body, _, _ := r.exchangeRaw(replica, ciphertest.ExchangeAccount, "before-fence-waiter")
					trade <- tradeAnswer{status, body}
				}()
				waitForBrokerLock(t, r, 1)
				since := r.close()
				r.confirmExcept(since)
				r.ageFloor()
				completed := make(chan error, 1)
				go func() { _, _, err := r.server.completeSwitch(t.Context(), r.key); completed <- err }()
				waitForBrokerLock(t, r, 2)
				if err := gate.Rollback(t.Context()); err != nil {
					t.Fatal(err)
				}
				minted := testwait.Receive(t, "the pre-fence mint to commit", trade)
				if minted.status != 200 {
					t.Fatalf("queued mint was not first: %d %s", minted.status, minted.body)
				}
				var refusal *apiError
				if err := testwait.Receive(t, "the fence and count after the queued mint", completed); !errors.As(err, &refusal) || refusal.code != apicode.OutsideTokensLive {
					t.Fatalf("switch missed queued token: %v", err)
				}
				return
			}
			since := r.close()
			r.confirmExcept(since)
			r.ageFloor()
			r.completeCode("")
			switch name {
			case "twoReplicasOneStore", "mintAfterFenceAndZeroCount":
				requireRefusedOutsideTrade(t, r, replica)
				count, err := r.server.deps.AgentSecrets.OutsideTokens(t.Context(), r.key)
				if err != nil || count.Live != 0 {
					t.Fatalf("count after refused mint = %+v, %v", count, err)
				}
			case "restartAfterTheFence":
				r.accessOff.Store(true)
				restarted := r.broker.Replica(t)
				requireRefusedOutsideTrade(t, r, restarted)
				r.accessOff.Store(false)
				requireRefusedOutsideTrade(t, r, restarted)
			case "publicClosingPublicClosing":
				first := since
				r.public()
				fresh := r.broker.Replica(t)
				status, body, _, _ := r.exchangeRaw(fresh, ciphertest.ExchangeAccount, "new-public-generation")
				var token struct {
					AccessToken string `json:"access_token"`
				}
				if status != 200 || json.Unmarshal(body, &token) != nil || token.AccessToken == "" {
					t.Fatalf("fresh public read after old fence did not mint: %d %s", status, body)
				}
				expireOutsideToken(t, r, token.AccessToken)
				since = r.close()
				if first.Equal(since) {
					t.Fatal("second closing reused first generation")
				}
				r.ageFloor()
				r.completeCode("CLOSING_CONFIRMATIONS_MISSING")
				r.confirmExcept(since)
				r.completeCode("")
				requireRefusedOutsideTrade(t, r, fresh)
				var fences int
				if err := r.broker.Store.Pool.QueryRow(t.Context(), `select count(*) from closing_fences where project=$1`, r.key).Scan(&fences); err != nil || fences != 2 {
					t.Fatalf("closing fences=%d, %v; want both durable generations", fences, err)
				}
			}
		})
	}
}

func waitForBrokerLock(t *testing.T, r *privacyRouteRig, want int) {
	t.Helper()
	testwait.Until(t, "the broker's queued shared/exclusive project locks", func() (int, bool) {
		var waiting int
		if err := r.broker.Store.Pool.QueryRow(t.Context(), `select count(*) from pg_stat_activity where datname=current_database() and wait_event_type='Lock' and query like '%pg_advisory_xact_lock%'`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting, waiting >= want
	})
}
