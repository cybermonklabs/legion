//go:build testhooks

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/refusal"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	natsgo "github.com/nats-io/nats.go"
)

const rowReadForTheRefusedTopics = 2

func TestARefusedRegistrationOverAMissingRowAnswersTheForbidden(t *testing.T) {
	t.Parallel()
	const sessionID = privIntruder
	stored := "notifications.dispatch.issue.PRIV.PRIV-1.comment.created"
	public := "notifications.dispatch.issue.PUB.PUB-1.comment.created"
	refusedTopic := "notifications.dispatch.issue.PRIV.PRIV-2.comment.created"
	registeredUnder := func(t *testing.T, consumer bool, projects []string, topics ...string) (rig *privateRig, token string, logs *logtest.Buffer) {
		t.Helper()
		rig = newPrivateRig(t)
		rig.relays.clearOwned(nil)
		logs = &logtest.Buffer{}
		rig.harness.config.logger = logging.NewWithWriter("test", logs)
		rig.rebuildRoutes()
		checked := time.Now().UnixMilli()
		token = rig.namedTokenAt(sessionID, checked, "INFRA")
		registering := token
		if projects != nil {
			registering = mailTokenAt(rig, sessionID, checked, projects...)
		}
		requireStatus(t, rig.call(t, http.MethodPost, registering, "/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-1", topics...)), http.StatusOK, "the registration while PRIV is public")
		if !consumer {
			entry, err := rig.deps.sessions.Get(sessionID)
			if err != nil {
				t.Fatalf("read %s's entry: %v", sessionID, err)
			}
			entry.Delivery = ""
			if err := rig.deps.sessions.Put(sessionID, entry); err != nil {
				t.Fatalf("write %s's entry naming no delivery: %v", sessionID, err)
			}
			testwait.Until(t, "the session cache to read "+sessionID+"'s entry naming no delivery", func() (string, bool) {
				entry, err := rig.deps.sessions.Get(sessionID)
				return entry.Delivery, err == nil && entry.Delivery == ""
			})
		}
		rig.makePrivate(t, "PRIV")
		return rig, token, logs
	}
	registered := func(t *testing.T, consumer bool, topics ...string) (rig *privateRig, token string, logs *logtest.Buffer) {
		t.Helper()
		return registeredUnder(t, consumer, nil, topics...)
	}
	refuse := func(t *testing.T, rig *privateRig, token string) *httptest.ResponseRecorder {
		t.Helper()
		return rig.call(t, http.MethodPost, token, "/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-1", refusedTopic))
	}
	filters := func(t *testing.T, rig *privateRig) []string {
		t.Helper()
		info, err := rig.deps.consumers.consumers.Info(testwait.Context(t), sessionID)
		if err != nil {
			t.Fatalf("read the consumer of %s: %v", sessionID, err)
		}
		return slices.Sorted(slices.Values(append(slices.Clone(info.Config.FilterSubjects), info.Config.FilterSubject)))
	}
	recorded := func(t *testing.T, rig *privateRig) []string {
		t.Helper()
		record, found, err := rig.deps.known.Read(testwait.Context(t), sessionID)
		if err != nil || !found {
			t.Fatalf("read %s's known-session record: found %v, %v", sessionID, found, err)
		}
		return slices.Sorted(slices.Values(record.Topics))
	}
	deleteRow := func(t *testing.T, rig *privateRig) {
		t.Helper()
		kv, err := rig.harness.client.JS().KeyValue(bus.InterestBucket)
		if err != nil {
			t.Fatal(err)
		}
		if err := kv.Delete(sessionID); err != nil {
			t.Fatalf("delete %s's interest row: %v", sessionID, err)
		}
	}
	retryable := func(t *testing.T, refused *httptest.ResponseRecorder, logs *logtest.Buffer, step string) {
		t.Helper()
		requireStatus(t, refused, http.StatusServiceUnavailable, "the refused registration whose repair failed at "+step)
		if !strings.Contains(refused.Body.String(), refusal.RegistrationRepairFailed.String()) {
			t.Errorf("the refusal answered %s, want %s", refused.Body.String(), refusal.RegistrationRepairFailed.String())
		}
		if step != "" && !strings.Contains(logs.String(), `"step":"`+step+`"`) {
			t.Errorf("the listener's log %q names no failure at step %q; the 503 is not that step's", logs.String(), step)
		}
	}
	for _, stage := range []string{"first_pass", "corrective_pass", "postwrite"} {
		for _, consumer := range []bool{false, true} {
			delivery := "bare"
			if consumer {
				delivery = "consumer"
			}
			t.Run("strict_judgement_"+stage+"_"+delivery, func(t *testing.T) {
				t.Parallel()
				rig, token, _ := registeredUnder(t, true, []string{"INFRA", "PRIV"}, stored, public)
				counted, held := heldMetrics(t, rig.sessionConsumerRig)
				beforeFilter, beforeTopics := filters(t, rig), recorded(t, rig)
				known, err := rig.harness.client.JS().KeyValue(bus.KnownSessionBucket)
				if err != nil {
					t.Fatal(err)
				}
				beforeRecord, err := known.Get(sessionID)
				if err != nil {
					t.Fatal(err)
				}
				kv, err := rig.harness.client.JS().KeyValue(bus.InterestBucket)
				if err != nil {
					t.Fatal(err)
				}
				stale, err := kv.Get(sessionID)
				if err != nil {
					t.Fatal(err)
				}
				var transitioned atomic.Bool
				transition := func() {
					if !transitioned.CompareAndSwap(false, true) {
						t.Fatal("the delivery transition ran more than once")
					}
					if !consumer {
						if err := rig.harness.client.JS().PurgeStream("KV_"+bus.SessionBucket, &natsgo.StreamPurgeRequest{Subject: testnats.KVSubject(bus.SessionBucket, sessionID)}); err != nil {
							t.Fatal(err)
						}
						_, _, registration, err := rig.deps.sessions.PutClearingGap(testwait.Context(t), sessionID, "test-machine", true)
						if err != nil {
							t.Fatal(err)
						}
						if _, err := rig.deps.sessions.ClaimCredentialWithin(testwait.Context(t), sessionID, registration, session.TokenProjects{Named: []string{"INFRA", "PRIV"}, CheckedAt: time.Now().UnixMilli()}, true); err != nil {
							t.Fatal(err)
						}
					}
					entry := leaderEntry(t, rig, sessionID)
					if !notGone(rig.deps.sessions.EntryState(entry)) || (entry.Delivery == session.DeliveryConsumer) != consumer {
						t.Fatalf("the judgement's entry is %+v, want not gone and consumer delivery %t", entry, consumer)
					}
					deleteRow(t, rig)
					generation := rig.deps.consumers.registrations.begin(sessionID)
					rig.deps.consumers.registrations.finish(sessionID, generation, &keptRegistration{})
				}
				gets := holdInterestCopyBy(t, rig.harness.registry, sessionID, func(n int32) (natsgo.KeyValueEntry, error) {
					switch stage {
					case "first_pass":
						if n == 1 {
							transition()
							return nil, natsgo.ErrKeyNotFound
						}
					case "corrective_pass":
						switch n {
						case 1:
							return stale, nil
						case 2:
							cleaned, err := kv.Get(sessionID)
							if err != nil {
								t.Fatal(err)
							}
							if cleaned.Revision() <= stale.Revision() {
								t.Fatal("the fence read no newer row to require a corrective pass")
							}
							transition()
							return cleaned, nil
						case 3:
							return nil, natsgo.ErrKeyNotFound
						}
					case "postwrite":
						if n == 1 {
							return nil, nil
						}
						if n == 2 {
							return nil, natsgo.ErrKeyNotFound
						}
					}
					return stale, nil
				})
				if stage == "postwrite" {
					rig.deps.consumers.afterFilterUpdate = transition
					defer func() { rig.deps.consumers.afterFilterUpdate = nil }()
				}
				requireStatus(t, refuse(t, rig, token), http.StatusForbidden, "the refusal whose strict judgement sees "+delivery+" delivery")
				if !transitioned.Load() {
					t.Fatal("the strict judgement never reached the delivery transition")
				}
				wantGets := map[string]int32{"first_pass": 1, "corrective_pass": 3, "postwrite": 2}[stage]
				if got := gets.Load(); got != wantGets {
					t.Errorf("the refusal read the row %d times, want %d with no reads after its terminal judgement", got, wantGets)
				}
				afterRecord, err := known.Get(sessionID)
				if err != nil {
					t.Fatal(err)
				}
				if afterRecord.Revision() != beforeRecord.Revision() || !slices.Equal(recorded(t, rig), beforeTopics) {
					t.Errorf("the terminal judgement changed record revision %d to %d, want topics %v unchanged", beforeRecord.Revision(), afterRecord.Revision(), beforeTopics)
				}
				if stage != "postwrite" {
					if got := filters(t, rig); !slices.Equal(got, beforeFilter) {
						t.Errorf("the terminal judgement changed the filter to %v, want %v", got, beforeFilter)
					}
				}
				wantProjects := []string{"INFRA", "PRIV"}
				if consumer {
					wantProjects = []string{"INFRA"}
				}
				if got := leaderEntry(t, rig, sessionID).Projects; !slices.Equal(got, wantProjects) {
					t.Errorf("the terminal judgement left projects %v, want %v: the refused token's, or those of the claim that wrote the bare entry since", got, wantProjects)
				}
				wantEffects := int64(0)
				if consumer {
					wantEffects = 1
				}
				if got := counted(filterAfterUnsubscribe, rowAbsent); got != wantEffects {
					t.Errorf("the %s judgement counted %d consumer holds, want %d", delivery, got, wantEffects)
				}
				if got := held(); got != wantEffects {
					t.Errorf("the %s judgement serves %d held sessions, want %d", delivery, got, wantEffects)
				}
				if _, found := rig.deps.consumers.rowsHeld.held(sessionID); found != consumer {
					t.Errorf("the %s judgement added held state %t, want %t", delivery, found, consumer)
				}
				if consumer {
					requireHeldLine(t, rig.sessionConsumerRig, sessionID, filterAfterUnsubscribe, rowAbsent)
				} else if lines := heldLines(t, rig.sessionConsumerRig, sessionID); len(lines) != 0 {
					t.Errorf("the bare judgement logged consumer hold errors: %v", lines)
				}
				if kept, _ := rig.deps.consumers.registrations.get(sessionID); (kept == nil) != consumer {
					t.Errorf("the %s judgement requested the full registration path %t, want %t", delivery, kept == nil, consumer)
				}
			})
		}
	}
	t.Run("held", func(t *testing.T) {
		t.Parallel()
		rig, token, _ := registered(t, true, stored, public)
		_, held := heldMetrics(t, rig.sessionConsumerRig)
		before := filters(t, rig)
		if !slices.Contains(before, stored) || !slices.Contains(before, public) {
			t.Fatalf("the consumer filters %v; the row needs both topics' subjects in it", before)
		}
		deleteRow(t, rig)
		requireStatus(t, refuse(t, rig, token), http.StatusForbidden, "the registration refused over the missing row")
		if got := filters(t, rig); !slices.Equal(got, before) {
			t.Errorf("after the refusal over the missing row the consumer filters %v, want the %v it had", got, before)
		}
		if got := held(); got != 1 {
			t.Errorf("after the refusal over the missing row the listener serves %d sessions held, want 1", got)
		}
		requireStatus(t, rig.call(t, http.MethodPost, token, "/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-1", public)), http.StatusOK, "the registration without the refused topic")
		row, _, err := rig.deps.registry.FromLeader(testwait.Context(t), sessionID)
		if err != nil || !slices.Contains(row.Topics, public) || slices.Contains(row.Topics, stored) {
			t.Fatalf("after the registration without the refused topic the leader's row holds %v (%v), want %s and not %s", row.Topics, err, public, stored)
		}
		recheckHeld(t, rig.sessionConsumerRig)
		if got := held(); got != 0 {
			t.Errorf("after the registration stored the row and the re-check ran the listener serves %d sessions held, want 0", got)
		}
	})
	t.Run("no_consumer", func(t *testing.T) {
		t.Parallel()
		rig, token, _ := registered(t, false, stored, public)
		_, held := heldMetrics(t, rig.sessionConsumerRig)
		before := recorded(t, rig)
		if !slices.Contains(before, stored) || !slices.Contains(before, public) {
			t.Fatalf("the known-session record names %v; the row needs both topics in it", before)
		}
		deleteRow(t, rig)
		requireStatus(t, refuse(t, rig, token), http.StatusForbidden, "the registration of a session with no consumer, refused over the missing row")
		if got := recorded(t, rig); !slices.Equal(got, before) {
			t.Errorf("after the refusal over the missing row the known-session record names %v, want the %v it had: a missing row writes no record", got, before)
		}
		if got := held(); got != 0 {
			t.Errorf("after the refusal of a session with no consumer the listener serves %d sessions held, want 0", got)
		}
	})
	for _, name := range []string{"session_cache_misses_consumer", "session_cache_misses_no_consumer"} {
		consumer := name != "session_cache_misses_no_consumer"
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			topics := []string{stored, public}
			rig, token, _ := registeredUnder(t, consumer, []string{"INFRA"}, topics...)
			counted, held := heldMetrics(t, rig.sessionConsumerRig)
			beforeFilter, beforeTopics := filters(t, rig), recorded(t, rig)
			known, err := rig.harness.client.JS().KeyValue(bus.KnownSessionBucket)
			if err != nil {
				t.Fatal(err)
			}
			beforeRecord, err := known.Get(sessionID)
			if err != nil {
				t.Fatal(err)
			}
			sessions, err := rig.harness.client.JS().KeyValue(bus.SessionBucket)
			if err != nil {
				t.Fatal(err)
			}
			saved, err := sessions.Get(sessionID)
			if err != nil {
				t.Fatal(err)
			}
			if err := sessions.Delete(sessionID); err != nil {
				t.Fatal(err)
			}
			testwait.Eventually(t, "the refusing listener's session cache to miss the session", func() bool {
				_, err := rig.deps.sessions.Get(sessionID)
				return errors.Is(err, natsgo.ErrKeyNotFound)
			})
			rig.deps.sessions.StopWatch()
			if _, err := sessions.Put(sessionID, saved.Value()); err != nil {
				t.Fatal(err)
			}
			if _, err := rig.deps.sessions.Get(sessionID); !errors.Is(err, natsgo.ErrKeyNotFound) {
				t.Fatalf("UNKNOWN: the refusing listener's cache no longer misses the session: %v", err)
			}
			entry := leaderEntry(t, rig, sessionID)
			if !notGone(rig.deps.sessions.EntryState(entry)) || (entry.Delivery == session.DeliveryConsumer) != consumer {
				t.Fatalf("UNKNOWN: the leader holds entry %+v, want a session that is not gone, consumer %t", entry, consumer)
			}
			deleteRow(t, rig)
			requireCacheMiss := func(when string) {
				if _, err := rig.deps.sessions.Get(sessionID); !errors.Is(err, natsgo.ErrKeyNotFound) {
					t.Errorf("the session cache holds the session %s: %v", when, err)
				}
			}
			runAfterLeaderRead(t, rig.harness.registry, sessionID, rowReadForTheRefusedTopics, func() {
				requireCacheMiss("when the refusal judges its interest row")
				generation := rig.deps.consumers.registrations.begin(sessionID)
				rig.deps.consumers.registrations.finish(sessionID, generation, &keptRegistration{})
			})
			requireStatus(t, refuse(t, rig, token), http.StatusForbidden, "the registration refused while its listener's session cache misses")
			if got := filters(t, rig); !slices.Equal(got, beforeFilter) {
				t.Errorf("the refusal changed the filter to %v, want %v", got, beforeFilter)
			}
			afterRecord, err := known.Get(sessionID)
			if err != nil {
				t.Fatal(err)
			}
			if afterRecord.Revision() != beforeRecord.Revision() || !slices.Equal(recorded(t, rig), beforeTopics) {
				t.Errorf("the refusal rewrote the known-session record from revision %d to %d; want topics %v unchanged", beforeRecord.Revision(), afterRecord.Revision(), beforeTopics)
			}
			want := int64(0)
			if consumer {
				want = 1
			}
			if got := counted(filterAfterUnsubscribe, rowAbsent); got != want {
				t.Errorf("the refusal counted %d held rebuilds, want %d", got, want)
			}
			if got := held(); got != want {
				t.Errorf("the refusal serves %d held sessions, want %d", got, want)
			}
			if _, found := rig.deps.consumers.rowsHeld.held(sessionID); found != consumer {
				t.Errorf("the held set contains the session %t, want %t", found, consumer)
			}
			if got := leaderEntry(t, rig, sessionID).Projects; !slices.Equal(got, []string{"INFRA"}) {
				t.Errorf("the refusal left projects %v, want [INFRA]", got)
			}
			if consumer {
				requireHeldLine(t, rig.sessionConsumerRig, sessionID, filterAfterUnsubscribe, rowAbsent)
				if kept, _ := rig.deps.consumers.registrations.get(sessionID); kept != nil {
					t.Error("the consumer hold left the cached registration reusable instead of requiring the full path")
				}
			}
		})
	}
	for _, consumer := range []bool{true, false} {
		for _, state := range []string{"absent", "undecodable", "unopened", "control_present"} {
			t.Run(fmt.Sprintf("late_missing_row/consumer_%t/%s", consumer, state), func(t *testing.T) {
				t.Parallel()
				a := newPrivateRig(t)
				var standIn *sessionStandIn
				if consumer {
					standIn = startSessionStandIn(t, a.url, sessionID, answerDone)
				} else {
					a.relays.clearOwned(nil)
				}
				a.makePrivate(t, "PRIV")
				requireStatus(t, a.subscribe(t, a.personToken(sessionID, "INFRA", "PRIV"), sessionID, public), http.StatusOK, "the broad registration")
				if !consumer {
					entry := leaderEntry(t, a, sessionID)
					entry.Delivery = ""
					if err := a.deps.sessions.Put(sessionID, entry); err != nil {
						t.Fatal(err)
					}
				}
				b := newCauseRig(t, a.url, false, causeRigConfig{})
				b.deps.privateProjects = a.private
				onStillClock(b.deps, a.harness.sessionClock)
				counted, held := heldMetrics(t, b.sessionConsumerRig)
				beforeFilter := filters(t, a)
				beforeEntry := leaderEntry(t, a, sessionID)
				known := openKnownBucket(t, a.url)
				beforeRecord, err := known.Get(sessionID)
				if err != nil {
					t.Fatal(err)
				}
				sessions, err := a.harness.client.JS().KeyValue(bus.SessionBucket)
				if err != nil {
					t.Fatal(err)
				}
				saved, err := sessions.Get(sessionID)
				if err != nil {
					t.Fatal(err)
				}
				relays := &outcomeRig{relayRig: a.relayRig}
				if consumer {
					relays.awaitStarted(t, sessionID)
				}
				if err := sessions.Delete(sessionID); err != nil {
					t.Fatal(err)
				}
				if consumer {
					testwait.Eventually(t, "the relay that the deletion stopped to end", func() bool { return len(relays.relayIDs(sessionID)) == 0 })
				}
				testwait.Eventually(t, "the refusing listener's cache to miss the live session", func() bool {
					_, err := b.deps.sessions.Get(sessionID)
					return errors.Is(err, natsgo.ErrKeyNotFound)
				})
				b.deps.sessions.StopWatch()
				if _, err := sessions.Put(sessionID, saved.Value()); err != nil {
					t.Fatal(err)
				}
				testwait.Eventually(t, "the relaying listener to regain the broad live entry", func() bool {
					entry, err := a.deps.sessions.Get(sessionID)
					return err == nil && slices.Equal(entry.Projects, []string{"INFRA", "PRIV"}) && (entry.Delivery == session.DeliveryConsumer) == consumer
				})
				if _, err := b.deps.sessions.Get(sessionID); !errors.Is(err, natsgo.ErrKeyNotFound) {
					t.Fatalf("the refusing listener no longer misses the entry: %v", err)
				}
				publishPrivate := func(mark string) contracts.Envelope {
					item := listenerTestEnvelope(stored, "late-row-"+state+"-"+mark)
					if _, err := a.harness.client.JS().Publish(contracts.LegacyAgentSubject(sessionID), marshalListenerEnvelope(t, item)); err != nil {
						t.Fatal(err)
					}
					return item
				}
				if consumer {
					before := publishPrivate("before")
					requireFrames(t, standIn.receive(t, 1), before)
					marker, _ := a.storeEvent(t, public)
					requireFrames(t, standIn.receive(t, 1), marker)
				}
				switch state {
				case "absent":
					if err := known.Delete(sessionID); err != nil {
						t.Fatal(err)
					}
				case "undecodable":
					if _, err := known.Put(sessionID, []byte("not a known-session record")); err != nil {
						t.Fatal(err)
					}
				case "unopened":
					seed, key := testnats.User(t)
					denied := testnats.StartNkeyGranted(t, key, "nothing.this.store.uses")
					conn, err := testnats.ConnectSeed(t, denied.URL, seed)
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(conn.Close)
					b.deps.known.StopWatch()
					b.deps.known, err = session.OpenKnownSessions(testwait.Context(t), conn,
						session.WithKnownSessionReplicas(1), session.WithKnownSessionOpenWait(time.Second),
						session.WithKnownSessionTimers(clocktest.Held()))
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(b.deps.known.StopWatch)
					if b.deps.known.Opened() {
						t.Fatal("the denied known-session store opened")
					}
				}
				interests := openInterestBucket(t, a.url)
				var lost atomic.Bool
				runAfterLeaderRead(t, b.harness.registry, sessionID, rowReadForTheRefusedTopics, func() {
					generation := b.deps.consumers.registrations.begin(sessionID)
					b.deps.consumers.registrations.finish(sessionID, generation, &keptRegistration{})
					if err := interests.Delete(sessionID); err != nil {
						t.Fatal(err)
					}
					lost.Store(true)
				})
				handler := apiAuth(listenerAPIAuth{brokers: a.brokers, logger: b.harness.config.logger}, b.mux)
				request := brokerTokenRequest(t, a.caller, http.MethodPost, subscribeRoute, a.namedToken(sessionID, "INFRA"), consumerRegistration(sessionID, "epoch-1", refusedTopic))
				answer := httptest.NewRecorder()
				handler.ServeHTTP(answer, request)
				requireStatus(t, answer, http.StatusForbidden, "the refused registration after the late row loss")
				if state == "unopened" {
					if lost.Load() {
						t.Error("the refusal whose key no known-session store judged read the interest row from its leader")
					}
					if got := held(); got != 0 {
						t.Errorf("the unjudged refusal left %d held consumers, want 0", got)
					}
					if got := counted(filterAfterUnsubscribe, rowAbsent); got != 0 {
						t.Errorf("the unjudged refusal counted %d missing-row holds, want 0", got)
					}
					if _, found := b.deps.consumers.rowsHeld.held(sessionID); found {
						t.Error("the unjudged refusal put the session in the held set")
					}
					if got := filters(t, a); !slices.Equal(got, beforeFilter) {
						t.Errorf("the unjudged refusal changed the filter from %v to %v", beforeFilter, got)
					}
					if after := leaderEntry(t, a, sessionID); !slices.Equal(after.Projects, []string{"INFRA", "PRIV"}) || after.CredentialAt != beforeEntry.CredentialAt {
						t.Errorf("the unjudged refusal left projects %v (credential at %d), want [INFRA PRIV] (credential at %d): an unjudged key changes nothing", after.Projects, after.CredentialAt, beforeEntry.CredentialAt)
					}
					if _, err := interests.Get(sessionID); err != nil {
						t.Errorf("the unjudged refusal lost the interest row: %v", err)
					}
					if head, err := known.Get(sessionID); err != nil || head.Revision() != beforeRecord.Revision() {
						t.Errorf("the unjudged refusal changed known revision %d: %v", beforeRecord.Revision(), err)
					}
					return
				}
				if !lost.Load() {
					t.Fatal("the ordered deletion never followed the initial leader read")
				}
				wantHeld := int64(0)
				if consumer {
					wantHeld = 1
				}
				if got := held(); got != wantHeld {
					t.Errorf("the 403 left %d held consumers, want %d", got, wantHeld)
				}
				if got := counted(filterAfterUnsubscribe, rowAbsent); got != wantHeld {
					t.Errorf("the refusal counted %d missing-row holds, want %d", got, wantHeld)
				}
				if _, found := b.deps.consumers.rowsHeld.held(sessionID); found != consumer {
					t.Errorf("the held set contains the session %t, want %t", found, consumer)
				}
				if consumer {
					requireHeldLine(t, b.sessionConsumerRig, sessionID, filterAfterUnsubscribe, rowAbsent)
					if kept, _ := b.deps.consumers.registrations.get(sessionID); kept != nil {
						t.Error("the hold left the cached registration reusable")
					}
				}
				if got := filters(t, a); !slices.Equal(got, beforeFilter) {
					t.Errorf("the held filter changed from %v to %v", beforeFilter, got)
				}
				after := leaderEntry(t, a, sessionID)
				if !slices.Equal(after.Projects, []string{"INFRA"}) || !after.CredentialRecorded() {
					t.Errorf("the 403 left projects %v, recorded %t; want [INFRA], recorded", after.Projects, after.CredentialRecorded())
				}
				if after.MachineID != beforeEntry.MachineID || after.Delivery != beforeEntry.Delivery || after.Epoch != beforeEntry.Epoch || after.ConsumerStart != beforeEntry.ConsumerStart || after.UpdatedAt != beforeEntry.UpdatedAt || after.AdmissionToken != beforeEntry.AdmissionToken || after.BrokerToken != beforeEntry.BrokerToken {
					t.Errorf("the refusal changed the live entry's machine or delivery: %+v", after)
				}
				head, err := known.Get(sessionID)
				switch state {
				case "absent":
					if !errors.Is(err, natsgo.ErrKeyNotFound) && !errors.Is(err, natsgo.ErrKeyDeleted) {
						t.Errorf("the refusal recreated the absent known record: %v", err)
					}
				case "undecodable":
					if err != nil || string(head.Value()) != "not a known-session record" {
						t.Errorf("the refusal replaced the undecodable record: %v", err)
					}
				default:
					if err != nil || head.Revision() != beforeRecord.Revision() {
						t.Errorf("the refusal changed known revision %d: %v", beforeRecord.Revision(), err)
					}
				}
				if _, err := interests.Get(sessionID); !errors.Is(err, natsgo.ErrKeyNotFound) && !errors.Is(err, natsgo.ErrKeyDeleted) {
					t.Errorf("the lost interest row was recreated: %v", err)
				}
				testwait.Eventually(t, "the independent relay cache to observe the answered credential", func() bool {
					entry, err := a.deps.sessions.Get(sessionID)
					return err == nil && slices.Equal(entry.Projects, after.Projects)
				})
				if got := a.relays.privateWithholds(sessionID, bus.SessionMessage{Subject: stored}); got.action != frameDrop {
					t.Errorf("the independent relay answers %v for PRIV, want drop", got.action)
				}
				if consumer {
					publishPrivate("after")
					marker, _ := a.storeEvent(t, public)
					standIn.noneBefore(t, marker)
				}
			})
		}
	}
	for _, staleCopy := range []bool{false, true} {
		name := "lost_after_the_filter_write"
		if staleCopy {
			name = "lost_after_the_filter_write_with_stale_copy"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig, token, _ := registeredUnder(t, true, []string{"INFRA", "PRIV"}, stored, public)
			counted, held := heldMetrics(t, rig.sessionConsumerRig)
			before := recorded(t, rig)
			known, err := rig.harness.client.JS().KeyValue(bus.KnownSessionBucket)
			if err != nil {
				t.Fatal(err)
			}
			beforeRecord, err := known.Get(sessionID)
			if err != nil {
				t.Fatal(err)
			}
			if staleCopy {
				kv, err := rig.harness.client.JS().KeyValue(bus.InterestBucket)
				if err != nil {
					t.Fatal(err)
				}
				stale, err := kv.Get(sessionID)
				if err != nil {
					t.Fatal(err)
				}
				holdInterestCopyBy(t, rig.harness.registry, sessionID, func(n int32) (natsgo.KeyValueEntry, error) {
					switch n {
					case 1:
						return nil, nil
					case 2:
						return nil, natsgo.ErrKeyNotFound
					default:
						return stale, nil
					}
				})
			}
			var lost atomic.Bool
			rig.deps.consumers.afterFilterUpdate = func() {
				if lost.CompareAndSwap(false, true) {
					deleteRow(t, rig)
				}
			}
			refused := refuse(t, rig, token)
			rig.deps.consumers.afterFilterUpdate = nil
			if !lost.Load() {
				t.Fatalf("UNKNOWN: the refusal's filter repair made no filter update, so the row was never lost after one")
			}
			requireStatus(t, refused, http.StatusForbidden, "the registration refused whose row was lost after its filter repair")
			if got := filters(t, rig); slices.Contains(got, stored) || !slices.Contains(got, public) {
				t.Errorf("after the refusal the consumer filters %v, want %s gone and %s kept", got, stored, public)
			}
			afterRecord, err := known.Get(sessionID)
			if err != nil {
				t.Fatal(err)
			}
			if afterRecord.Revision() != beforeRecord.Revision() || !slices.Equal(recorded(t, rig), before) {
				t.Errorf("the held repair allowed record revision %d to become %d, want topics %v unchanged", beforeRecord.Revision(), afterRecord.Revision(), before)
			}
			if got := leaderEntry(t, rig, sessionID).Projects; !slices.Equal(got, []string{"INFRA"}) {
				t.Errorf("the held repair left projects %v, want [INFRA]", got)
			}
			if got := counted(filterAfterUnsubscribe, rowAbsent); got != 1 {
				t.Errorf("the repair counted %d holds, want 1", got)
			}
			if got := held(); got != 1 {
				t.Errorf("the listener serves %d held sessions, want 1", got)
			}
			requireHeldLine(t, rig.sessionConsumerRig, sessionID, filterAfterUnsubscribe, rowAbsent)
		})
	}
	t.Run("judgement_unread", func(t *testing.T) {
		t.Parallel()
		rig, token, logs := registered(t, true, stored, public)
		_, held := heldMetrics(t, rig.sessionConsumerRig)
		before := filters(t, rig)
		deleteRow(t, rig)
		reads := failLeaderReadsAfter(t, rig.harness.registry, sessionID, rowReadForTheRefusedTopics)
		retryable(t, refuse(t, rig, token), logs, "judge the missing interest row")
		if got := reads.Load(); got <= rowReadForTheRefusedTopics {
			t.Fatalf("UNKNOWN: the refusal made %d leader reads of the row, so the judgement's read never failed and the case tests nothing", got)
		}
		if got := filters(t, rig); !slices.Equal(got, before) {
			t.Errorf("after the refusal whose judgement could not read the row the consumer filters %v, want the %v it had", got, before)
		}
		if got := held(); got != 0 {
			t.Errorf("after the refusal whose judgement could not read the row the listener serves %d sessions held, want 0", got)
		}
	})
	t.Run("judgement_unread_no_consumer", func(t *testing.T) {
		t.Parallel()
		rig, token, logs := registered(t, false, stored, public)
		before := recorded(t, rig)
		deleteRow(t, rig)
		reads := failLeaderReadsAfter(t, rig.harness.registry, sessionID, rowReadForTheRefusedTopics)
		retryable(t, refuse(t, rig, token), logs, "judge the missing interest row")
		if got := reads.Load(); got <= rowReadForTheRefusedTopics {
			t.Fatalf("UNKNOWN: the refusal made %d leader reads of the row, so the judgement's read never failed and the case tests nothing", got)
		}
		if got := recorded(t, rig); !slices.Equal(got, before) {
			t.Errorf("after the refusal whose judgement could not read the row the known-session record names %v, want the %v it had", got, before)
		}
	})
	t.Run("record_read_unanswered_consumer", func(t *testing.T) {
		t.Parallel()
		rig, token, logs := registered(t, true, public)
		var reads *atomic.Int32
		rig.deps.consumers.afterFilterUpdate = func() {
			if reads == nil {
				reads = failLeaderReadsAfter(t, rig.harness.registry, sessionID, 0)
			}
		}
		refused := refuse(t, rig, token)
		rig.deps.consumers.afterFilterUpdate = nil
		retryable(t, refused, logs, "write the known-session record's topics")
		if reads == nil || reads.Load() < 1 {
			t.Fatalf("UNKNOWN: the record write's leader read of the row never failed, so the case tests nothing")
		}
	})
	t.Run("record_read_unanswered_no_consumer", func(t *testing.T) {
		t.Parallel()
		rig, token, logs := registered(t, false, public)
		reads := failLeaderReadsAfter(t, rig.harness.registry, sessionID, rowReadForTheRefusedTopics)
		retryable(t, refuse(t, rig, token), logs, "write the known-session record's topics")
		if reads.Load() <= rowReadForTheRefusedTopics {
			t.Fatalf("UNKNOWN: the record write made no leader read of the row after the refusal's own, so the case tests nothing")
		}
	})
	copyMisses := func(t *testing.T, consumer bool) {
		t.Helper()
		rig, token, _ := registeredUnder(t, consumer, []string{"INFRA", "PRIV"}, stored, public)
		_, held := heldMetrics(t, rig.sessionConsumerRig)
		misses, reads := func(int32) (natsgo.KeyValueEntry, error) { return nil, natsgo.ErrKeyNotFound }, int32(1)
		var gets *atomic.Int32
		if consumer {
			misses, reads = func(n int32) (natsgo.KeyValueEntry, error) {
				if n == 1 {
					return nil, nil
				}
				return nil, natsgo.ErrKeyNotFound
			}, 2
			rig.deps.consumers.afterFilterUpdate = func() {
				if gets == nil {
					gets = holdInterestCopyBy(t, rig.harness.registry, sessionID, misses)
				}
			}
		} else {
			gets = holdInterestCopyBy(t, rig.harness.registry, sessionID, misses)
		}
		refused := refuse(t, rig, token)
		rig.deps.consumers.afterFilterUpdate = nil
		requireStatus(t, refused, http.StatusForbidden, "the registration refused while a copy misses the row the leader holds")
		if gets != nil && gets.Load() >= reads {
			t.Errorf("the record write read the row from the copy that misses it (%d direct reads); want it read from the bucket's leader alone", gets.Load())
		}
		if got := recorded(t, rig); slices.Contains(got, stored) || !slices.Contains(got, public) {
			t.Errorf("after the refusal while a copy missed the row the known-session record names %v, want %s gone and %s kept, as the leader's row holds them", got, stored, public)
		}
		if consumer {
			if got := filters(t, rig); slices.Contains(got, stored) || !slices.Contains(got, public) {
				t.Errorf("after the refusal the consumer filters %v, want %s gone and %s kept", got, stored, public)
			}
		}
		if got := held(); got != 0 {
			t.Errorf("after the refusal while only a copy missed the row the listener serves %d sessions held, want 0", got)
		}
		if got := leaderEntry(t, rig, sessionID).Projects; !slices.Equal(got, []string{"INFRA"}) {
			t.Errorf("after the refusal while only a copy missed the row %s's entry names %v, want the refused token's [INFRA]", sessionID, got)
		}
	}
	t.Run("copy_misses_the_row_consumer", func(t *testing.T) {
		t.Parallel()
		copyMisses(t, true)
	})
	t.Run("copy_misses_the_row_no_consumer", func(t *testing.T) {
		t.Parallel()
		copyMisses(t, false)
	})
	t.Run("copy_holds_the_row_the_leader_lost", func(t *testing.T) {
		t.Parallel()
		rig, token, _ := registeredUnder(t, true, []string{"INFRA", "PRIV"}, stored, public)
		counted, held := heldMetrics(t, rig.sessionConsumerRig)
		beforeFilter, beforeTopics := filters(t, rig), recorded(t, rig)
		known, err := rig.harness.client.JS().KeyValue(bus.KnownSessionBucket)
		if err != nil {
			t.Fatal(err)
		}
		beforeRecord, err := known.Get(sessionID)
		if err != nil {
			t.Fatal(err)
		}
		kv, err := rig.harness.client.JS().KeyValue(bus.InterestBucket)
		if err != nil {
			t.Fatal(err)
		}
		read, err := kv.Get(sessionID)
		if err != nil {
			t.Fatalf("read %s's row: %v", sessionID, err)
		}
		var fields map[string]any
		if err := json.Unmarshal(read.Value(), &fields); err != nil {
			t.Fatal(err)
		}
		fields["topics"] = []string{contracts.LegacyAgentSubject(sessionID), public}
		rawPut(t, rig, bus.InterestBucket, sessionID, fields)
		stale, err := kv.Get(sessionID)
		if err != nil {
			t.Fatal(err)
		}
		deleteRow(t, rig)
		holdInterestCopyAt(t, rig.harness.registry, stale)
		runAfterLeaderRead(t, rig.harness.registry, sessionID, rowReadForTheRefusedTopics, func() {
			generation := rig.deps.consumers.registrations.begin(sessionID)
			rig.deps.consumers.registrations.finish(sessionID, generation, &keptRegistration{})
		})
		var writes atomic.Int32
		rig.deps.consumers.consumers.SetUpdateFault(func(string) error {
			writes.Add(1)
			return nil
		})
		defer rig.deps.consumers.consumers.SetUpdateFault(nil)
		requireStatus(t, refuse(t, rig, token), http.StatusForbidden, "the registration refused while a copy holds the row the leader lost")
		if got := writes.Load(); got != 0 {
			t.Errorf("the refusal sent %d filter writes after the leader found the row missing, want none", got)
		}
		if got := filters(t, rig); !slices.Equal(got, beforeFilter) {
			t.Errorf("after the refusal over the missing row the consumer filters %v, want the %v it had", got, beforeFilter)
		}
		afterRecord, err := known.Get(sessionID)
		if err != nil {
			t.Fatal(err)
		}
		if afterRecord.Revision() != beforeRecord.Revision() || !slices.Equal(recorded(t, rig), beforeTopics) {
			t.Errorf("the refusal rewrote the known-session record from revision %d to %d; its topics must stay %v", beforeRecord.Revision(), afterRecord.Revision(), beforeTopics)
		}
		if got := counted(filterAfterUnsubscribe, rowAbsent); got != 1 {
			t.Errorf("the refusal counted %d held unsubscribe rebuilds, want 1", got)
		}
		if got := held(); got != 1 {
			t.Errorf("the refusal serves %d held sessions, want 1", got)
		}
		requireHeldLine(t, rig.sessionConsumerRig, sessionID, filterAfterUnsubscribe, rowAbsent)
		if kept, _ := rig.deps.consumers.registrations.get(sessionID); kept != nil {
			t.Error("the hold kept the registration cached during its leader read; filterUnconfirmed must force the full registration path")
		}
		if got := leaderEntry(t, rig, sessionID).Projects; !slices.Equal(got, []string{"INFRA"}) {
			t.Errorf("after the refusal over the row the leader lost %s's entry names %v, want [INFRA]", sessionID, got)
		}
	})
	t.Run("row_lost_after_the_read_for_its_topics", func(t *testing.T) {
		t.Parallel()
		rig, token, _ := registeredUnder(t, true, []string{"INFRA", "PRIV"}, stored, public)
		counted, held := heldMetrics(t, rig.sessionConsumerRig)
		beforeFilter, beforeTopics := filters(t, rig), recorded(t, rig)
		known, err := rig.harness.client.JS().KeyValue(bus.KnownSessionBucket)
		if err != nil {
			t.Fatal(err)
		}
		beforeRecord, err := known.Get(sessionID)
		if err != nil {
			t.Fatal(err)
		}
		kv, err := rig.harness.client.JS().KeyValue(bus.InterestBucket)
		if err != nil {
			t.Fatal(err)
		}
		read, err := kv.Get(sessionID)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]any
		if err := json.Unmarshal(read.Value(), &fields); err != nil {
			t.Fatal(err)
		}
		fields["topics"] = []string{contracts.LegacyAgentSubject(sessionID), public}
		rawPut(t, rig, bus.InterestBucket, sessionID, fields)
		stale, err := kv.Get(sessionID)
		if err != nil {
			t.Fatal(err)
		}
		gets := holdInterestCopyBy(t, rig.harness.registry, sessionID, func(n int32) (natsgo.KeyValueEntry, error) {
			if n == 1 {
				return nil, natsgo.ErrKeyNotFound
			}
			return stale, nil
		})
		var lost atomic.Bool
		runAfterLeaderRead(t, rig.harness.registry, sessionID, rowReadForTheRefusedTopics, func() {
			deleteRow(t, rig)
			lost.Store(true)
		})
		requireStatus(t, refuse(t, rig, token), http.StatusForbidden, "the refusal whose filter repair found the row lost")
		if !lost.Load() || gets.Load() == 0 {
			t.Fatal("UNKNOWN: the row was not lost after the read for its topics and read missing by the repair")
		}
		if got := gets.Load(); got != 1 {
			t.Errorf("the refusal made %d direct gets, want only the repair's miss: a held repair must skip the record write", got)
		}
		afterRecord, err := known.Get(sessionID)
		if err != nil {
			t.Fatal(err)
		}
		if afterRecord.Revision() != beforeRecord.Revision() || !slices.Equal(recorded(t, rig), beforeTopics) {
			t.Errorf("the held repair allowed the known-session record to move from revision %d to %d, topics %v; want its original topics %v", beforeRecord.Revision(), afterRecord.Revision(), recorded(t, rig), beforeTopics)
		}
		if got := filters(t, rig); !slices.Equal(got, beforeFilter) {
			t.Errorf("the held repair changed the filter to %v, want %v", got, beforeFilter)
		}
		if got := counted(filterAfterUnsubscribe, rowAbsent); got != 1 {
			t.Errorf("the repair counted %d held unsubscribe rebuilds, want 1", got)
		}
		if got := held(); got != 1 {
			t.Errorf("the repair serves %d held sessions, want 1", got)
		}
		requireHeldLine(t, rig.sessionConsumerRig, sessionID, filterAfterUnsubscribe, rowAbsent)
		if got := leaderEntry(t, rig, sessionID).Projects; !slices.Equal(got, []string{"INFRA"}) {
			t.Errorf("the held repair left %s's entry naming %v, want [INFRA]", sessionID, got)
		}
	})
	t.Run("row_restored_after_the_read_for_its_topics_missed", func(t *testing.T) {
		t.Parallel()
		rig, token, _ := registeredUnder(t, true, []string{"INFRA", "PRIV"}, stored, public)
		counted, held := heldMetrics(t, rig.sessionConsumerRig)
		kv, err := rig.harness.client.JS().KeyValue(bus.InterestBucket)
		if err != nil {
			t.Fatal(err)
		}
		saved, err := kv.Get(sessionID)
		if err != nil {
			t.Fatal(err)
		}
		deleteRow(t, rig)
		var restored atomic.Bool
		runAfterLeaderRead(t, rig.harness.registry, sessionID, rowReadForTheRefusedTopics, func() {
			if _, err := kv.Put(sessionID, saved.Value()); err != nil {
				t.Errorf("restore %s's row after the read for its topics: %v", sessionID, err)
				return
			}
			restored.Store(true)
		})
		requireStatus(t, refuse(t, rig, token), http.StatusForbidden, "the refusal whose missing row returned before its judgement")
		if !restored.Load() {
			t.Fatal("UNKNOWN: no row returned after the read for its topics missed")
		}
		row, _, err := rig.deps.registry.FromLeader(testwait.Context(t), sessionID)
		if err != nil || slices.Contains(row.Topics, stored) || !slices.Contains(row.Topics, public) {
			t.Errorf("the restored row holds %v (%v), want the refused topic removed and the public topic kept", row.Topics, err)
		}
		if got := filters(t, rig); slices.Contains(got, stored) || !slices.Contains(got, public) {
			t.Errorf("the restored row's filter is %v, want the refused topic removed and the public topic kept", got)
		}
		if got := recorded(t, rig); slices.Contains(got, stored) || !slices.Contains(got, public) {
			t.Errorf("the restored row's known-session topics are %v, want the refused topic removed and the public topic kept", got)
		}
		if got := leaderEntry(t, rig, sessionID).Projects; !slices.Equal(got, []string{"INFRA"}) {
			t.Errorf("after the refusal over the restored row the entry names %v, want the refused token's [INFRA]", got)
		}
		if got := counted(filterAfterUnsubscribe, rowAbsent); got != 0 {
			t.Errorf("the restored row counted %d held rebuilds, want 0", got)
		}
		if got := held(); got != 0 {
			t.Errorf("the restored row left %d held sessions, want 0", got)
		}
	})
	for _, name := range []string{"lost_reply_then_held", "lost_reply_then_postwrite_hold", "lost_reply_without_hold_retries"} {
		holdAfterLoss := name != "lost_reply_without_hold_retries"
		postwriteHold := name == "lost_reply_then_postwrite_hold"
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			client, replyHold := heldListenerClient(t)
			lostReply := listenerLossAnswered(t, replyHold, client, "the request whose reply is lost", "$JS.API.INFO", false, func() error {
				_, err := client.APIRequester().RequestWithContext(testwait.Context(t), "$JS.API.INFO", nil)
				return err
			})
			if !errors.Is(lostReply, bus.ErrRequestLostWithConnection) || bus.RequestUnsent(lostReply) || !bus.Reconnected(testwait.Context(t), lostReply) {
				t.Fatalf("UNKNOWN: the lost reply is %v, want a sent request lost with a now-reconnected client", lostReply)
			}
			rig, token, _ := registeredUnder(t, true, []string{"INFRA", "PRIV"}, stored, public)
			counted, held := heldMetrics(t, rig.sessionConsumerRig)
			beforeFilter, beforeTopics := filters(t, rig), recorded(t, rig)
			known, err := rig.harness.client.JS().KeyValue(bus.KnownSessionBucket)
			if err != nil {
				t.Fatal(err)
			}
			beforeRecord, err := known.Get(sessionID)
			if err != nil {
				t.Fatal(err)
			}
			kv, err := rig.harness.client.JS().KeyValue(bus.InterestBucket)
			if err != nil {
				t.Fatal(err)
			}
			stale, err := kv.Get(sessionID)
			if err != nil {
				t.Fatal(err)
			}
			var cleaned natsgo.KeyValueEntry
			gets := holdInterestCopyBy(t, rig.harness.registry, sessionID, func(n int32) (natsgo.KeyValueEntry, error) {
				if postwriteHold {
					switch n {
					case 1:
						return kv.Get(sessionID)
					case 2:
						return nil, natsgo.ErrKeyNotFound
					default:
						return stale, nil
					}
				}
				switch n {
				case 1:
					return stale, nil
				case 2:
					var err error
					cleaned, err = kv.Get(sessionID)
					if err != nil {
						return nil, err
					}
					if cleaned.Revision() <= stale.Revision() {
						t.Errorf("UNKNOWN: the refusal did not advance the row beyond revision %d", stale.Revision())
					}
					if holdAfterLoss {
						deleteRow(t, rig)
					}
					return cleaned, nil
				case 3:
					if holdAfterLoss {
						return nil, natsgo.ErrKeyNotFound
					}
				}
				return cleaned, nil
			})
			var infos, writes atomic.Int32
			rig.deps.consumers.consumers.SetInfoFault(func(string) error {
				if infos.Add(1) == 1 && !postwriteHold {
					return lostReply
				}
				return nil
			})
			defer rig.deps.consumers.consumers.SetInfoFault(nil)
			rig.deps.consumers.consumers.SetUpdateFault(func(string) error {
				if writes.Add(1) == 1 && postwriteHold {
					return lostReply
				}
				return nil
			})
			defer rig.deps.consumers.consumers.SetUpdateFault(nil)
			if postwriteHold {
				rig.deps.consumers.afterFilterUpdate = func() { deleteRow(t, rig) }
				defer func() { rig.deps.consumers.afterFilterUpdate = nil }()
			}
			requireStatus(t, refuse(t, rig, token), http.StatusForbidden, "the registration whose first filter call lost its reply")
			if holdAfterLoss {
				if got := infos.Load(); got != 1 {
					t.Errorf("the held repair made %d consumer reads, want only the call whose reply was lost", got)
				}
				wantWrites, wantGets := int32(0), int32(3)
				if postwriteHold {
					wantWrites, wantGets = 1, 2
				}
				if got := writes.Load(); got != wantWrites {
					t.Errorf("the held repair made %d filter update attempts, want %d before the hold and none after it", got, wantWrites)
				}
				if got := gets.Load(); got != wantGets {
					t.Errorf("the held repair made %d direct gets, want %d before the confirmed hold and none after it", got, wantGets)
				}
				afterRecord, err := known.Get(sessionID)
				if err != nil {
					t.Fatal(err)
				}
				if afterRecord.Revision() != beforeRecord.Revision() || !slices.Equal(recorded(t, rig), beforeTopics) {
					t.Errorf("the held repair allowed record revision %d to become %d, want topics %v unchanged", beforeRecord.Revision(), afterRecord.Revision(), beforeTopics)
				}
				if got := filters(t, rig); !slices.Equal(got, beforeFilter) {
					t.Errorf("the held repair changed the filter to %v, want %v", got, beforeFilter)
				}
				if got := leaderEntry(t, rig, sessionID).Projects; !slices.Equal(got, []string{"INFRA"}) {
					t.Errorf("the held repair left projects %v, want [INFRA]", got)
				}
				if got := counted(filterAfterUnsubscribe, rowAbsent); got != 1 {
					t.Errorf("the repair counted %d holds, want 1", got)
				}
				if got := held(); got != 1 {
					t.Errorf("the listener serves %d held sessions, want 1", got)
				}
				requireHeldLine(t, rig.sessionConsumerRig, sessionID, filterAfterUnsubscribe, rowAbsent)
			} else {
				if got := infos.Load(); got != 3 {
					t.Errorf("the repair made %d consumer reads, want the lost call, corrective call and reconnect retry", got)
				}
				if got := writes.Load(); got != 1 {
					t.Errorf("the repair made %d filter writes, want one successful correction", got)
				}
				if got := filters(t, rig); slices.Contains(got, stored) || !slices.Contains(got, public) {
					t.Errorf("the repaired filter is %v, want the refused topic gone and the public topic kept", got)
				}
				if got := recorded(t, rig); slices.Contains(got, stored) || !slices.Contains(got, public) {
					t.Errorf("the repaired record names %v, want the refused topic gone and the public topic kept", got)
				}
				if got := leaderEntry(t, rig, sessionID).Projects; !slices.Equal(got, []string{"INFRA"}) {
					t.Errorf("after the repaired refusal the entry names %v, want the refused token's [INFRA]", got)
				}
				if got := counted(filterAfterUnsubscribe, rowAbsent); got != 0 {
					t.Errorf("the successful repair counted %d holds, want 0", got)
				}
				if got := held(); got != 0 {
					t.Errorf("the listener serves %d held sessions, want 0", got)
				}
			}
		})
	}
	t.Run("gone", func(t *testing.T) {
		t.Parallel()
		rig, token, _ := registeredUnder(t, false, []string{"INFRA", "PRIV"}, stored, public)
		before := recorded(t, rig)
		deleteRow(t, rig)
		rig.harness.sessionClock.Advance(session.LiveWindow + session.GoneHorizon + time.Minute)
		requireStatus(t, refuse(t, rig, token), http.StatusForbidden, "the registration of a gone session refused over its missing row")
		if got := leaderEntry(t, rig, sessionID).Projects; !slices.Equal(got, []string{"INFRA"}) {
			t.Errorf("after the refusal of the gone session its entry names %v, want the refused token's [INFRA]", got)
		}
		if got := recorded(t, rig); !slices.Equal(got, before) {
			t.Errorf("after the refusal of the gone session its known-session record names %v, want the %v it had", got, before)
		}
	})
}

func TestARefusedPrivateRegistrationCompletesAnUnknownRemovalBeforeIts503(t *testing.T) {
	t.Parallel()
	const target = "ses_private_removal_unknown"
	const privateTopic = "notifications.dispatch.issue.PRIV.PRIV-1.comment.created"
	const publicTopic = "notifications.dispatch.issue.PUB.PUB-1.comment.created"
	a := newPrivateRig(t)
	a.relays.clearOwned(nil)
	a.makePrivate(t, "PRIV")
	requireStatus(t, a.subscribe(t, a.personToken(target, "INFRA", "PRIV"), target, privateTopic, publicTopic), http.StatusOK, "the broad registration")
	rows := &rowReads{}
	var armed, committed, attempted atomic.Bool
	interests := &bucketWriteProbe{answer: func(w observedBucketWrite) error {
		if w.key == target && w.kind != "Delete" && armed.CompareAndSwap(true, false) {
			committed.Store(w.revision != 0)
			rows.arm(target, func(context.Context) { attempted.Store(true) }, nil, nil)
			return natsgo.ErrTimeout
		}
		return nil
	}}
	b := newCauseRig(t, a.url, false, causeRigConfig{storeOptions: []store.OpenOption{
		store.WithBucketWrap(func(kv bus.KeyValue) bus.KeyValue { return rows.wrap(interests.wrap(kv)) }),
	}})
	b.deps.privateProjects = a.private
	armed.Store(true)
	handler := apiAuth(listenerAPIAuth{brokers: a.brokers, logger: b.harness.config.logger}, b.mux)
	request := brokerTokenRequest(t, a.caller, http.MethodPost, subscribeRoute, a.namedToken(target, "INFRA"), consumerRegistration(target, "epoch-1", privateTopic))
	answer := httptest.NewRecorder()
	handler.ServeHTTP(answer, request)
	requireStatus(t, answer, http.StatusServiceUnavailable, "the private registration whose cleanup row answer was lost")
	if answer.Header().Get("Retry-After") != "1" || !strings.Contains(answer.Body.String(), refusal.RegistrationRepairFailed.String()) {
		t.Errorf("the unknown cleanup answer lost its retryable repair-failed contract: %s, Retry-After %q", answer.Body.String(), answer.Header().Get("Retry-After"))
	}
	if !committed.Load() || !attempted.Load() {
		t.Errorf("before 503 the refusal's row mutation committed %t, required reconciliation attempted %t", committed.Load(), attempted.Load())
	}
	interest, _, err := a.deps.registry.RefreshAtLeader(testwait.Context(t), target)
	if err != nil {
		t.Fatal(err)
	}
	record, found, err := a.deps.known.Read(testwait.Context(t), target)
	if err != nil || !found || slices.Contains(interest.Topics, privateTopic) || slices.Contains(record.Topics, privateTopic) || !slices.Contains(record.Topics, publicTopic) {
		t.Errorf("the failed refusal left row %v and known topics %v, found %t, error %v", interest.Topics, record.Topics, found, err)
	}
}

func TestAPrivateCleanupFailureStillHoldsALostRowAndWithholdsPrivateFrames(t *testing.T) {
	t.Parallel()
	const (
		target       = "ses_private_cleanup_held"
		privateTopic = "notifications.dispatch.issue.PRIV.PRIV-1.comment.created"
		publicTopic  = "notifications.dispatch.issue.PUB.PUB-1.comment.created"
		refusedTopic = "notifications.dispatch.issue.PRIV.PRIV-2.comment.created"
	)
	for _, failure := range []string{"unknown_removal", "failed_filter"} {
		for _, lateLoss := range []bool{true, false} {
			name := "late_actual_row_loss"
			if !lateLoss {
				name = "control_same_failure_without_row_loss"
			}
			t.Run(failure+"/"+name, func(t *testing.T) {
				a := newPrivateRig(t)
				standIn := startSessionStandIn(t, a.url, target, answerDone)
				a.makePrivate(t, "PRIV")
				requireStatus(t, a.subscribe(t, a.personToken(target, "INFRA", "PRIV"), target, privateTopic, publicTopic), http.StatusOK, "the broad registration")
				beforeEntry := leaderEntry(t, a, target)
				if beforeEntry.Delivery != session.DeliveryConsumer || !beforeEntry.CredentialRecorded() || !slices.Equal(beforeEntry.Projects, []string{"INFRA", "PRIV"}) || !notGone(a.deps.sessions.EntryState(beforeEntry)) {
					t.Fatalf("the fixture has no live consumer with a broad credential: %+v", beforeEntry)
				}
				interests := openInterestBucket(t, a.url)
				known := openKnownBucket(t, a.url)
				beforeRecord, err := known.Get(target)
				if err != nil {
					t.Fatal(err)
				}
				rows := &rowReads{}
				var armed, committed, lostAnswer, filterFailed, completionRead, deleted atomic.Bool
				var b *causeRig
				kept := &keptRegistration{}
				armCompletion := func() {
					rows.arm(target, func(context.Context) {
						generation := b.deps.consumers.registrations.begin(target)
						b.deps.consumers.registrations.finish(target, generation, kept)
						if lateLoss {
							if err := interests.Delete(target); err != nil {
								t.Fatal(err)
							}
							deleted.Store(true)
						}
						completionRead.Store(true)
					}, nil, nil)
				}
				writes := &bucketWriteProbe{answer: func(w observedBucketWrite) error {
					if w.key != target || w.kind == "Delete" || !armed.CompareAndSwap(true, false) {
						return nil
					}
					var row store.Interest
					if err := json.Unmarshal(w.value, &row); err != nil || w.revision == 0 || row.SessionID != target || !sameManifestTopics(row.Topics, []string{publicTopic, contracts.LegacyAgentSubject(target)}) {
						t.Fatalf("the cleanup did not commit its narrowed row: revision %d, row %+v, error %v", w.revision, row, err)
					}
					committed.Store(true)
					if failure == "unknown_removal" {
						armCompletion()
						lostAnswer.Store(true)
						return natsgo.ErrTimeout
					}
					return nil
				}}
				b = newCauseRig(t, a.url, false, causeRigConfig{storeOptions: []store.OpenOption{
					store.WithBucketWrap(func(kv bus.KeyValue) bus.KeyValue { return rows.wrap(writes.wrap(kv)) }),
				}})
				b.deps.privateProjects = a.private
				onStillClock(b.deps, a.harness.sessionClock)
				if failure == "failed_filter" {
					testwait.Eventually(t, "the cleanup listener to cache the live consumer entry", func() bool {
						entry, err := b.deps.sessions.Get(target)
						return err == nil && entry.Delivery == session.DeliveryConsumer
					})
					consumerName, ok := bus.SessionConsumerName(target)
					if !ok {
						t.Fatal("the fixture session names no consumer")
					}
					b.deps.consumers.consumers.SetUpdateFault(func(consumer string) error {
						if consumer != consumerName {
							return nil
						}
						if !committed.Load() {
							t.Fatal("the filter update preceded the cleanup's committed row")
						}
						if !filterFailed.CompareAndSwap(false, true) {
							t.Fatal("the denied filter update was retried instead of completing the failed cleanup")
						}
						armCompletion()
						return fmt.Errorf("%w: %w", bus.ErrConsumerNotGranted, bus.ErrPublishDenied)
					})
					t.Cleanup(func() { b.deps.consumers.consumers.SetUpdateFault(nil) })
				}
				counted, held := heldMetrics(t, b.sessionConsumerRig)
				filters := func() []string {
					t.Helper()
					info, err := b.deps.consumers.consumers.Info(testwait.Context(t), target)
					if err != nil {
						t.Fatal(err)
					}
					return slices.Sorted(slices.Values(append(slices.Clone(info.Config.FilterSubjects), info.Config.FilterSubject)))
				}
				beforeFilter := filters()
				if !slices.Contains(beforeFilter, privateTopic) || !slices.Contains(beforeFilter, publicTopic) {
					t.Fatalf("the real consumer does not match both fixture topics: %v", beforeFilter)
				}
				publishPrivate := func(mark string) contracts.Envelope {
					item := listenerTestEnvelope(privateTopic, "private-cleanup-"+failure+"-"+mark)
					if _, err := a.harness.client.JS().Publish(contracts.LegacyAgentSubject(target), marshalListenerEnvelope(t, item)); err != nil {
						t.Fatal(err)
					}
					return item
				}
				testwait.Eventually(t, "the independent relay to cache the broad credential", func() bool {
					entry, err := a.deps.sessions.Get(target)
					return err == nil && slices.Equal(entry.Projects, []string{"INFRA", "PRIV"}) && entry.CredentialRecorded()
				})
				beforeFrame := publishPrivate("before")
				requireFrames(t, standIn.receive(t, 1), beforeFrame)
				marker, _ := a.storeEvent(t, publicTopic)
				requireFrames(t, standIn.receive(t, 1), marker)
				armed.Store(true)
				handler := apiAuth(listenerAPIAuth{brokers: a.brokers, logger: b.harness.config.logger}, b.mux)
				request := brokerTokenRequest(t, a.caller, http.MethodPost, subscribeRoute, a.namedToken(target, "INFRA"), consumerRegistration(target, "epoch-1", refusedTopic))
				answer := httptest.NewRecorder()
				handler.ServeHTTP(answer, request)
				if !committed.Load() || lostAnswer.Load() != (failure == "unknown_removal") || filterFailed.Load() != (failure == "failed_filter") || !completionRead.Load() || rows.leader.Load() != 1 || deleted.Load() != lateLoss {
					t.Fatalf("the ordered failure did not reach completion: committed %t, lost answer %t, failed filter %t, completion read %t, armed reads %d, deleted %t", committed.Load(), lostAnswer.Load(), filterFailed.Load(), completionRead.Load(), rows.leader.Load(), deleted.Load())
				}
				requireStatus(t, answer, http.StatusServiceUnavailable, "the original cleanup failure")
				if answer.Header().Get("Retry-After") != "1" || !strings.Contains(answer.Body.String(), refusal.RegistrationRepairFailed.String()) {
					t.Errorf("completion lost the original retryable failure: %s, Retry-After %q", answer.Body.String(), answer.Header().Get("Retry-After"))
				}
				step := "remove the stored topics of a private project"
				if failure == "failed_filter" {
					step = "set the consumer filter"
				}
				if !strings.Contains(b.harness.logs.String(), `"step":"`+step+`"`) {
					t.Errorf("the original %s failure was not logged: %s", step, b.harness.logs.String())
				}
				if after := filters(); !slices.Equal(after, beforeFilter) {
					t.Errorf("the failed cleanup changed the consumer filter: %v -> %v", beforeFilter, after)
				}
				after := leaderEntry(t, a, target)
				wantProjects, wantHeld := []string{"INFRA"}, int64(0)
				if lateLoss {
					wantHeld = 1
					if _, _, err := a.deps.registry.RefreshAtLeader(testwait.Context(t), target); !errors.Is(err, natsgo.ErrKeyNotFound) {
						t.Fatalf("the leader no longer confirms the interest row absent: %v", err)
					}
					if !notGone(a.deps.sessions.EntryState(after)) || after.Delivery != session.DeliveryConsumer {
						t.Fatalf("the missing row belongs to no live consumer: %+v", after)
					}
					if got := counted(filterAfterUnsubscribe, rowAbsent); got != 1 {
						t.Errorf("completion counted %d missing-row holds, want 1", got)
					}
					requireHeldLine(t, b.sessionConsumerRig, target, filterAfterUnsubscribe, rowAbsent)
					if cached, _ := b.deps.consumers.registrations.get(target); cached != nil {
						t.Error("the confirmed hold left the late-seeded cache sentinel intact")
					}
					stored, err := known.Get(target)
					if err != nil || stored.Revision() != beforeRecord.Revision() || !bytes.Equal(stored.Value(), beforeRecord.Value()) {
						t.Errorf("held completion changed the known record at revision %d: %v", beforeRecord.Revision(), err)
					}
				} else {
					row, _, err := a.deps.registry.RefreshAtLeader(testwait.Context(t), target)
					if err != nil || !sameManifestTopics(row.Topics, []string{publicTopic, contracts.LegacyAgentSubject(target)}) {
						t.Errorf("control: completion lost the narrowed interest row: %+v, %v", row, err)
					}
					record, found, err := b.deps.known.Read(testwait.Context(t), target)
					if err != nil || !found || !sameManifestTopics(record.Topics, []string{publicTopic, contracts.LegacyAgentSubject(target)}) {
						t.Errorf("control: completion did not reconcile the known topics: %+v, found %t, %v", record, found, err)
					}
					if cached, _ := b.deps.consumers.registrations.get(target); cached != kept {
						t.Error("control: completion invalidated the late-seeded sentinel without a hold")
					}
					if got := counted(filterAfterUnsubscribe, rowAbsent); got != 0 {
						t.Errorf("control: completion counted %d missing-row holds, want 0", got)
					}
					if lines := heldLines(t, b.sessionConsumerRig, target); len(lines) != 0 {
						t.Errorf("control: completion logged unexpected hold errors: %v", lines)
					}
				}
				if got := held(); got != wantHeld {
					t.Errorf("completion serves %d held consumers, want %d", got, wantHeld)
				}
				if _, found := b.deps.consumers.rowsHeld.held(target); found != lateLoss {
					t.Errorf("the held set contains the consumer %t, want %t", found, lateLoss)
				}
				if !slices.Equal(after.Projects, wantProjects) || !after.CredentialRecorded() {
					t.Errorf("completion left projects %v, recorded %t, want %v recorded", after.Projects, after.CredentialRecorded(), wantProjects)
				}
				if after.MachineID != beforeEntry.MachineID || after.Delivery != beforeEntry.Delivery || after.Epoch != beforeEntry.Epoch || after.ConsumerStart != beforeEntry.ConsumerStart || after.UpdatedAt != beforeEntry.UpdatedAt || after.AdmissionToken != beforeEntry.AdmissionToken || after.BrokerToken != beforeEntry.BrokerToken {
					t.Errorf("completion changed the live entry's ownership or delivery: before %+v, after %+v", beforeEntry, after)
				}
				testwait.Eventually(t, "the independent relay cache to observe the answered credential", func() bool {
					entry, err := a.deps.sessions.Get(target)
					return err == nil && slices.Equal(entry.Projects, after.Projects) && entry.CredentialRecorded() == after.CredentialRecorded()
				})
				if got := a.relays.privateWithholds(target, bus.SessionMessage{Subject: privateTopic}); got.action != frameDrop {
					t.Errorf("the independent relay judges PRIV as %v (%q), want drop: the refusal narrowed the session to the refused token's projects", got.action, got.reason)
				}
				if got := a.relays.privateWithholds(target, bus.SessionMessage{Subject: publicTopic}); got.action != framePass {
					t.Errorf("the independent relay judges PUB as %v (%q), want pass", got.action, got.reason)
				}
				publishPrivate("after")
				marker, _ = a.storeEvent(t, publicTopic)
				standIn.noneBefore(t, marker)
			})
		}
	}
}
