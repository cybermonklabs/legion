package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/cipher"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheSwitchWaitsForTheDaemonTheWatchAndTheFence(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"daemon", "sessionWatch", "storeFence", "brokerFence", "completesByItself", "everyConfirmerReadyBeforeTheSettleFloorStillWaits"} {
		t.Run(name, func(t *testing.T) {
			r := newPrivacyRouteRig(t, func(c *privacyRigConfig) { c.daemon = true })
			since := r.close()
			missing := map[string]string{"daemon": "daemon", "sessionWatch": "session-watch", "storeFence": "store-fence"}[name]
			if missing != "" {
				r.confirmExcept(since, missing)
				r.ageFloor()
				r.completeCode("CLOSING_CONFIRMATIONS_MISSING")
				r.confirm(missing, since)
				r.completeCode("")
				return
			}
			r.confirmExcept(since)
			if name == "everyConfirmerReadyBeforeTheSettleFloorStillWaits" {
				if _, err := r.database.Pool.Exec(t.Context(), `update projects set closing_seen_at=statement_timestamp()-interval '10 seconds' where key=$1`, r.key); err != nil {
					t.Fatal(err)
				}
				r.completeCode("OUTSIDE_TOKENS_LIVE")
				r.ageFloor()
				r.completeCode("")
				return
			}
			r.ageFloor()
			if name == "brokerFence" {
				var counts atomic.Int32
				refused := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
					if q.Method == "GET" {
						counts.Add(1)
					}
					w.WriteHeader(503)
				}))
				defer refused.Close()
				original := r.server.deps.AgentSecrets
				r.server.deps.AgentSecrets = cipher.New(refused.URL, accountTokenFile(t, "fixture"))
				r.completeCode("OUTSIDE_TOKENS_UNAVAILABLE")
				if counts.Load() != 0 {
					t.Fatal("count ran before an answered fence")
				}
				r.server.deps.AgentSecrets = original
				r.completeCode("")
				return
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			go r.server.completeClosingSwitchesEvery(ctx)
			testwait.Until(t, "the production completion pass", func() (string, bool) { state := r.privacy("alice").State; return state, state == "private" })
		})
	}
}

func TestAProjectWhoseDaemonTheBrokerListsNoneOfNeedsNoDaemonConfirmation(t *testing.T) {
	t.Parallel()
	r := newPrivacyRouteRig(t)
	since := r.close()
	r.confirmExcept(since)
	r.ageFloor()
	r.completeCode("")
}

func TestOnlyTheDaemonTheWatchAndTheFenceConfirm(t *testing.T) {
	t.Parallel()
	r := newPrivacyRouteRig(t, func(c *privacyRigConfig) { c.daemon = true })
	since := r.close()
	r.confirm("daemon", since)
	r.confirm("session-watch", since)
	r.confirm("store-fence", since)
	personal := mintPersonalToken(t, r.handler, "alice", "privacy-confirmer-acl", nil).Token
	stranger := r.issuer.Mint(t, r.issuer.signing, r.issuer.Claims("system:serviceaccount:privacy-test:stranger", serviceTokenAudience))
	for _, stopper := range []string{"daemon", "session-watch", "store-fence", "broker"} {
		for _, who := range []string{"alice", personal, "agent-token", "access", stranger, "daemon", "session-watch", "store-fence"} {
			if who == stopper {
				continue
			}
			t.Run(stopper+"-"+who[:min(len(who), 12)], func(t *testing.T) {
				r.t = t
				r.expect("PUT", "/api/v2/projects/"+r.key+"/privacy/confirmations/"+stopper, who, r.proof(stopper, since), 403, "CLOSING_CONFIRMER_REQUIRED")
			})
		}
	}
	r.t = t
	requirePrivacyDaemonCredentialRefusals(t, false)
	// A subject which also reads access answers may confirm its own stopper, not another.
	r.server.deps.AccessAccounts = append(r.server.deps.AccessAccounts, r.confirmers["session-watch"])
	r.confirm("session-watch", since)
	r.expect("PUT", "/api/v2/projects/"+r.key+"/privacy/confirmations/store-fence", "session-watch", r.proof("store-fence", since), 403, "CLOSING_CONFIRMER_REQUIRED")
}

func TestAConfirmationCountsOnlyForItsClosingState(t *testing.T) {
	t.Parallel()
	r := newPrivacyRouteRig(t)
	first := r.close()
	r.confirm("session-watch", first)
	r.public()
	second := r.close()
	if first.Equal(second) {
		t.Fatal("new closing reused the generation")
	}
	r.expect("PUT", "/api/v2/projects/"+r.key+"/privacy/confirmations/session-watch", "session-watch", map[string]any{"closing_since": first}, 409, "CLOSING_STATE_CHANGED")
	if len(r.privacy("alice").Confirmations) != 0 {
		t.Fatal("earlier proof survived the new closing")
	}
	r.confirmExcept(second, "session-watch")
	r.ageFloor()
	r.completeCode("CLOSING_CONFIRMATIONS_MISSING")
	r.confirm("session-watch", second)
	r.completeCode("")
	r.expect("PUT", "/api/v2/projects/"+r.key+"/privacy/confirmations/session-watch", "session-watch", map[string]any{"closing_since": second}, 409, "CLOSING_STATE_CHANGED")
	r.public()
	r.expect("PUT", "/api/v2/projects/"+r.key+"/privacy/confirmations/session-watch", "session-watch", map[string]any{"closing_since": second}, 409, "CLOSING_STATE_CHANGED")
}

func TestTheReturnToPublicHandsTheSessionStoreOver(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"daemonConfirmsPrivateStops", "fenceConfirmsPublicLoginsOpen", "onlyThoseTwoConfirm", "earlierPublicStateRefused", "returnConfirmationOfACancelledReturnRefused"} {
		t.Run(name, func(t *testing.T) {
			r := newPrivacyRouteRig(t, func(c *privacyRigConfig) { c.daemon = true })
			r.close()
			r.public()
			since := r.privacy("alice").PublicSince
			path := "/api/v2/projects/" + r.key + "/privacy/return-confirmations/"
			switch name {
			case "daemonConfirmsPrivateStops":
				r.expect("PUT", path+"daemon", "daemon", map[string]any{"public_since": since}, 200, "")
				if len(r.privacy("alice").ReturnConfirmations) != 1 {
					t.Fatal("daemon proof absent")
				}
			case "fenceConfirmsPublicLoginsOpen":
				for _, stopper := range []string{"daemon", "store-fence"} {
					r.expect("PUT", path+stopper, stopper, map[string]any{"public_since": since}, 200, "")
				}
				if len(r.privacy("alice").ReturnConfirmations) != 2 {
					t.Fatal("return proofs absent")
				}
			case "onlyThoseTwoConfirm":
				personal := mintPersonalToken(t, r.handler, "alice", "return-refusals", nil).Token
				requirePrivacyDaemonCredentialRefusals(t, true)
				for _, stopper := range []string{"daemon", "store-fence", "session-watch"} {
					for _, who := range []string{"alice", personal, "agent-token", "access", "session-watch"} {
						r.expect("PUT", path+stopper, who, map[string]any{"public_since": since}, 403, "CLOSING_CONFIRMER_REQUIRED")
					}
				}
			case "earlierPublicStateRefused":
				r.close()
				r.public()
				for _, stopper := range []string{"daemon", "store-fence"} {
					r.expect("PUT", path+stopper, stopper, map[string]any{"public_since": since}, 409, "RETURN_STATE_CHANGED")
				}
			case "returnConfirmationOfACancelledReturnRefused":
				r.close()
				if r.privacy("alice").PublicSince != nil {
					t.Fatal("new closing retained public_since")
				}
				for _, stopper := range []string{"daemon", "store-fence"} {
					r.expect("PUT", path+stopper, stopper, map[string]any{"public_since": since}, 409, "RETURN_STATE_CHANGED")
				}
			}
		})
	}
}

func TestTheSwitchReadsAnAnswerWithNoCountedAsUnanswered(t *testing.T) {
	t.Parallel()
	r := newPrivacyRouteRig(t)
	since := r.close()
	r.confirmExcept(since)
	r.ageFloor()
	broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		if q.Method == "POST" {
			var input struct {
				Project string    `json:"project"`
				Since   time.Time `json:"closing_since"`
			}
			json.NewDecoder(q.Body).Decode(&input)
			WriteJSON(w, 200, map[string]any{"project": input.Project, "closing_since": input.Since, "fenced_at": time.Now(), "daemon_listed": false})
			return
		}
		WriteJSON(w, 200, map[string]any{"project": r.key, "live_tokens": 0, "daemon_listed": false})
	}))
	defer broker.Close()
	r.server.deps.AgentSecrets = cipher.New(broker.URL, accountTokenFile(t, "fixture"))
	r.completeCode("OUTSIDE_TOKENS_UNAVAILABLE")
}
