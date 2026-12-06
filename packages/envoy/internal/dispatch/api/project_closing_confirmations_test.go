package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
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
		for _, who := range []string{"alice", personal, "agent-token", "access", stranger, "scheduler", "daemon", "session-watch", "store-fence"} {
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

func TestTheSwitchWaitsForTheScheduler(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"runStopConfirmationAloneDoesNotComplete", "transcriptReaderConfirmationAloneDoesNotComplete", "bothConfirmationsComplete", "earlierClosingsConfirmationNotCounted", "onlyTheNamedSubjectsConfirm", "noSchedulerConfirmerHoldsTheSwitch", "zeroResourceConfirmationsComplete", "zeroResourceProjectWithoutConfirmationsHolds", "confirmationWithNoInventoryCountRefused"} {
		t.Run(name, func(t *testing.T) {
			r := newPrivacyRouteRig(t, func(c *privacyRigConfig) {
				if name == "noSchedulerConfirmerHoldsTheSwitch" {
					delete(c.confirmers, "scheduler")
				}
			})
			since := r.close()
			r.confirmExcept(since, "scheduler", "scheduler-transcripts")
			switch name {
			case "runStopConfirmationAloneDoesNotComplete":
				r.confirm("scheduler", since)
				r.ageFloor()
				r.completeCode("CLOSING_CONFIRMATIONS_MISSING")
			case "transcriptReaderConfirmationAloneDoesNotComplete":
				r.confirm("scheduler-transcripts", since)
				r.ageFloor()
				r.completeCode("CLOSING_CONFIRMATIONS_MISSING")
			case "bothConfirmationsComplete", "zeroResourceConfirmationsComplete":
				r.confirm("scheduler", since)
				r.confirm("scheduler-transcripts", since)
				r.ageFloor()
				r.completeCode("")
			case "earlierClosingsConfirmationNotCounted":
				r.confirm("scheduler", since)
				r.public()
				since = r.close()
				r.confirmExcept(since, "scheduler")
				r.ageFloor()
				r.completeCode("CLOSING_CONFIRMATIONS_MISSING")
			case "onlyTheNamedSubjectsConfirm":
				for _, stopper := range []string{"scheduler", "scheduler-transcripts"} {
					for _, who := range []string{"alice", "session-watch", "store-fence", "access"} {
						r.expect("PUT", "/api/v2/projects/"+r.key+"/privacy/confirmations/"+stopper, who, r.proof(stopper, since), 403, "CLOSING_CONFIRMER_REQUIRED")
					}
				}
			case "noSchedulerConfirmerHoldsTheSwitch":
				r.confirm("scheduler-transcripts", since)
				r.ageFloor()
				r.completeCode("CLOSING_CONFIRMATIONS_MISSING")
			case "zeroResourceProjectWithoutConfirmationsHolds":
				r.ageFloor()
				r.completeCode("CLOSING_CONFIRMATIONS_MISSING")
			case "confirmationWithNoInventoryCountRefused":
				for _, bad := range []any{nil, -1, 0.5, "0", 2147483648} {
					body := map[string]any{"closing_since": since}
					if bad != nil {
						body["resources"] = bad
					}
					r.expect("PUT", "/api/v2/projects/"+r.key+"/privacy/confirmations/scheduler", "scheduler", body, 400, "CLOSING_CONFIRMATION_INPUT")
				}
			}
		})
	}
}

func TestTheSwitchWaitsForEveryDeclaredStopper(t *testing.T) {
	t.Parallel()
	const serviceAccount = "system:serviceaccount:privacy-test:broker-service"
	for _, name := range []string{"ctxPublishHoldsUntilItConfirms", "ctxPublishOfAnEarlierClosingNotCounted", "noCtxPublishConfirmerHoldsTheSwitch", "anotherDeclaredStopperIsNeeded", "onlyTheDeclaredSubjectConfirms", "malformedOrReservedStopperRefusedAtStart", "declaredConfirmationWithoutInventoryCountRefused", "eachLaneWritesStopperConfirmsApart", "untouchedProjectNeedsAnEmptyInventoryConfirmation"} {
		t.Run(name, func(t *testing.T) {
			if name == "malformedOrReservedStopperRefusedAtStart" {
				for _, bad := range []string{"Bad_Name=subject", "daemon=subject", "broker=subject", "writer=", "writer=a,writer=b"} {
					if _, err := ParseClosingConfirmers(bad); err == nil {
						t.Fatalf("accepted %q", bad)
					}
				}
				return
			}
			r := newPrivacyRouteRig(t, func(c *privacyRigConfig) {
				if name == "noCtxPublishConfirmerHoldsTheSwitch" {
					delete(c.confirmers, "ctx-publish")
				}
				if name == "anotherDeclaredStopperIsNeeded" || name == "onlyTheDeclaredSubjectConfirms" || name == "declaredConfirmationWithoutInventoryCountRefused" || name == "untouchedProjectNeedsAnEmptyInventoryConfirmation" {
					c.confirmers["extra-writer"] = "system:serviceaccount:privacy-test:extra"
				}
				if name == "onlyTheDeclaredSubjectConfirms" {
					c.confirmers["extra-writer"] = serviceAccount
					c.brokerOptions = append(c.brokerOptions, ciphertest.WithAdditionalExchangeAccounts(serviceAccount+"===privacy-confirmer-service"))
				}
				if name == "eachLaneWritesStopperConfirmsApart" {
					c.confirmers["lane-writes-a"] = "system:serviceaccount:privacy-test:lane-a"
					c.confirmers["lane-writes-b"] = "system:serviceaccount:privacy-test:lane-b"
				}
			})
			since := r.close()
			switch name {
			case "ctxPublishHoldsUntilItConfirms":
				r.confirmExcept(since, "ctx-publish")
				r.ageFloor()
				r.completeCode("CLOSING_CONFIRMATIONS_MISSING")
				r.confirm("ctx-publish", since)
				r.completeCode("")
			case "ctxPublishOfAnEarlierClosingNotCounted":
				r.confirm("ctx-publish", since)
				r.public()
				since = r.close()
				r.confirmExcept(since, "ctx-publish")
				r.ageFloor()
				r.completeCode("CLOSING_CONFIRMATIONS_MISSING")
			case "noCtxPublishConfirmerHoldsTheSwitch":
				r.confirmExcept(since)
				r.ageFloor()
				r.completeCode("CLOSING_CONFIRMATIONS_MISSING")
			case "anotherDeclaredStopperIsNeeded", "untouchedProjectNeedsAnEmptyInventoryConfirmation":
				r.confirmExcept(since, "extra-writer")
				r.ageFloor()
				r.completeCode("CLOSING_CONFIRMATIONS_MISSING")
				r.confirm("extra-writer", since)
				r.completeCode("")
			case "onlyTheDeclaredSubjectConfirms":
				r.expect("PUT", "/api/v2/projects/"+r.key+"/privacy/confirmations/extra-writer", "session-watch", r.proof("extra-writer", since), 403, "CLOSING_CONFIRMER_REQUIRED")
				// A personless exchange gives the real broker token the declared projected
				// subject as its Service, but its session credential cannot confirm for it.
				token, client, _ := r.exchange(serviceAccount, "privacy-confirmer-service")
				identity := r.broker.Introspect(t, token)
				if !identity.Active || identity.Service != serviceAccount || identity.Session == "" {
					t.Fatalf("real service token introspects as %+v; want an active session of %s", identity, serviceAccount)
				}
				payload, err := json.Marshal(r.proof("extra-writer", since))
				if err != nil {
					t.Fatal(err)
				}
				request, err := http.NewRequestWithContext(t.Context(), http.MethodPut, r.http.URL+"/api/v2/projects/"+r.key+"/privacy/confirmations/extra-writer", bytes.NewReader(payload))
				if err != nil {
					t.Fatal(err)
				}
				request.Header.Set("Authorization", "DPoP "+token)
				request.Header.Set("Content-Type", "application/json")
				response, err := client.Do(request)
				if err != nil {
					t.Fatal(err)
				}
				body, err := io.ReadAll(response.Body)
				response.Body.Close()
				if err != nil {
					t.Fatal(err)
				}
				var refusal struct {
					Code string `json:"code"`
				}
				if err := json.Unmarshal(body, &refusal); err != nil {
					t.Fatal(err)
				}
				if response.StatusCode != http.StatusForbidden || refusal.Code != "CLOSING_CONFIRMER_REQUIRED" {
					t.Fatalf("broker token impersonated its projected service: %d %s", response.StatusCode, body)
				}
				r.confirm("extra-writer", since)
			case "declaredConfirmationWithoutInventoryCountRefused":
				for _, stopper := range []string{"ctx-publish", "extra-writer"} {
					r.expect("PUT", "/api/v2/projects/"+r.key+"/privacy/confirmations/"+stopper, stopper, map[string]any{"closing_since": since}, 400, "CLOSING_CONFIRMATION_INPUT")
				}
			case "eachLaneWritesStopperConfirmsApart":
				r.confirmExcept(since, "lane-writes-b")
				r.ageFloor()
				r.completeCode("CLOSING_CONFIRMATIONS_MISSING")
				r.expect("PUT", "/api/v2/projects/"+r.key+"/privacy/confirmations/lane-writes-b", "lane-writes-a", r.proof("lane-writes-b", since), 403, "CLOSING_CONFIRMER_REQUIRED")
				r.confirm("lane-writes-b", since)
				r.completeCode("")
			}
		})
	}
}

func TestEveryRepositoryStopperNamesItsSet(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"declaredRepositoryStopperClosingConfirmationNamesItsSet", "setChangedVoidsIt", "listedButUndeclaredStopsTheStart"} {
		t.Run(name, func(t *testing.T) {
			if name == "listedButUndeclaredStopsTheStart" {
				for _, bad := range []string{"missing", "ci-exchange", "Bad_Name", "watch,watch"} {
					if _, err := ParseRepositoryStoppers(bad, map[string]string{"watch": "subject"}); err == nil {
						t.Fatalf("accepted %s", bad)
					}
				}
				return
			}
			r := newPrivacyRouteRig(t, func(c *privacyRigConfig) {
				c.confirmers["lane-writes-h"] = "system:serviceaccount:privacy-test:lane"
				c.repositories = []string{"lane-writes-h"}
			})
			r.defaultRepository("example/first")
			since := r.close()
			r.confirm("lane-writes-h", since)
			proof := r.privacy("alice").Confirmations
			if len(proof) != 1 || proof[0].Repositories == nil || !slices.Equal(*proof[0].Repositories, []string{"example/first"}) || proof[0].Resources == nil {
				t.Fatalf("repository/count-bearing proof: %+v", proof)
			}
			if name == "setChangedVoidsIt" {
				r.join("example/second")
				r.confirmExcept(since, "lane-writes-h")
				r.ageFloor()
				r.completeCode("CLOSING_CONFIRMATIONS_MISSING")
				r.confirm("lane-writes-h", since)
				r.completeCode("")
			}
		})
	}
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
