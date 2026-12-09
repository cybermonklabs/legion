package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
)

// indexRequestCost watches the wire across the request's listener connections. The connection
// inbox prefix identifies API/data requests without counting the observer or fixture writes.
// A marker on every participating connection and the observer's handler barrier end a reading.
type indexRequestCost struct {
	mu          sync.Mutex
	requests    map[string]int
	data        map[string]int
	trace       []string
	observer    *nats.Conn
	connections []*nats.Conn
	prefix      string
}

func watchIndexRequestCost(t *testing.T, rig *crashRig, prefix string, connections ...*nats.Conn) *indexRequestCost {
	t.Helper()
	cost := &indexRequestCost{requests: map[string]int{}, data: map[string]int{}, observer: rig.lane, prefix: prefix + ".", connections: connections}
	sub, err := rig.lane.Subscribe(">", func(msg *nats.Msg) {
		if !strings.HasPrefix(msg.Reply, cost.prefix) && !(msg.Reply == "" && strings.HasPrefix(msg.Subject, "notifications.")) {
			return
		}
		cost.mu.Lock()
		defer cost.mu.Unlock()
		kind := msg.Subject
		if strings.HasPrefix(kind, "$JS.API.") {
			var request struct {
				Filter string `json:"subjects_filter"`
				Next   string `json:"next_by_subj"`
				Last   string `json:"last_by_subj"`
			}
			_ = json.Unmarshal(msg.Data, &request)
			if filter := request.Filter + request.Next + request.Last; filter != "" {
				kind += " filter=" + filter
			}
			cost.requests[kind]++
		} else {
			cost.data[kind]++
		}
		cost.trace = append(cost.trace, kind)
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := rig.lane.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	return cost
}

func (c *indexRequestCost) counts(t *testing.T) (map[string]int, map[string]int) {
	t.Helper()
	for _, conn := range c.connections {
		marker := "cost.marker." + id.New()
		sub, err := c.observer.SubscribeSync(marker)
		if err != nil {
			t.Fatal(err)
		}
		if err := c.observer.FlushWithContext(testwait.Context(t)); err != nil {
			t.Fatal(err)
		}
		if err := conn.Publish(marker, nil); err != nil {
			t.Fatal(err)
		}
		if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
			t.Fatal(err)
		}
		if _, err := sub.NextMsgWithContext(testwait.Context(t)); err != nil {
			t.Fatal(err)
		}
		_ = sub.Unsubscribe()
	}
	barrier := make(chan struct{})
	if err := c.observer.Barrier(func() { close(barrier) }); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "every measured connection's request handlers", barrier)
	c.mu.Lock()
	defer c.mu.Unlock()
	t.Logf("all-connection API requests: %v; data publishes: %v; causal trace: %v", c.requests, c.data, c.trace)
	return maps.Clone(c.requests), maps.Clone(c.data)
}

func TestPromptRoleDuplicateWithdrawalLookupHasConstantCost(t *testing.T) {
	t.Run("present cross-role, recovery and stored eligibility", func(t *testing.T) {
		for _, length := range []int{0, 60, 600} {
			t.Run(fmt.Sprintf("lane length %d", length), func(t *testing.T) {
				for _, state := range []string{"cross-role", "recovery", "KeptAt", "legacy late"} {
					t.Run(state, func(t *testing.T) {
						rig := newCrashRig(t)
						const role, holder = "index-special-cost", "ses_index_special_cost"
						rig.gone(holder)
						rig.claim(rig.away, holder, role)
						item, original := indexOriginal(t, rig.harness.client, holder, role)
						for i := range length {
							copy := newEnvelope("agent", contracts.RoleTopicPrefix+role, fmt.Sprintf("fixture %d", i))
							if err := rig.harness.client.PublishStoredAs(testwait.Context(t), bus.KeptRoleSubject(role), copy, bus.KeptMsgID(copy.DedupeKey, role)); err != nil {
								t.Fatal(err)
							}
						}
						at := original.Time
						if state == "KeptAt" {
							kept := contracts.NowMillis()
							item.KeptAt = &kept
						} else if state == "legacy late" {
							item.IssuedAt -= lateFrameAge.Milliseconds()
						}
						if state == "KeptAt" || state == "legacy late" {
							item.DedupeKey += "-eligibility"
							ack, err := rig.harness.client.PublishStoredAck(testwait.Context(t), original.Subject, item, bus.ForwardMsgID(item.DedupeKey, original.Subject))
							if err != nil {
								t.Fatal(err)
							}
							original, err = readStoredAt(testwait.Context(t), rig.harness.client, original.Subject, ack.Sequence)
							if err != nil {
								t.Fatal(err)
							}
							at = original.Time
						}
						if state != "KeptAt" && state != "legacy late" {
							indexFixture(t, rig.harness.client, rig.cfg().takeoverFaults, original, nil)
						}
						prefix := "_INBOX.indexspecial" + id.New()
						client, err := bus.Connect([]string{rig.url}, heldClient(t, bus.WithInboxPrefix(prefix))...)
						if err != nil {
							t.Fatal(err)
						}
						defer client.Close()
						cfg := rig.cfg()
						cfg.client = client
						cfg.keepPublish = client.PublishStoredAck
						cfg.forwardRole = startRoleForward(client, cfg.clk())
						watch := watchIndexRequestCost(t, rig, prefix, client.Connection())
						requestedRole := role
						if state == "cross-role" {
							requestedRole = "another-role"
						}
						withdrawn, err := roleFrameWithdrawn(testwait.Context(t), cfg, item, original.Sequence, at, requestedRole)
						if state == "cross-role" {
							if !errors.Is(err, errLateFrameKeyConflict) {
								t.Fatalf("present cross-role fact lost the original 409 conflict: %v", err)
							}
						} else if err != nil {
							t.Fatal(err)
						}
						if state == "recovery" {
							if !withdrawn {
								t.Fatal("matching prompt fact was ignored")
							}
							if err := forwardPastLateFrame(testwait.Context(t), cfg, role, original.Subject, item, bus.ForwardMsgID(item.DedupeKey, original.Subject), original.Sequence); err != nil {
								t.Fatal(err)
							}
						}
						requests, publishes := watch.counts(t)
						indexRequests, lanePublishes := 0, publishes[bus.KeptRoleSubject(role)]
						for kind, count := range requests {
							if strings.Contains(kind, withdrawalIndexPrefix) {
								indexRequests += count
							}
						}
						switch state {
						case "cross-role":
							if indexRequests != 2 || len(publishes) != 0 {
								t.Fatalf("present cross-role lookup: requests=%v publishes=%v, want INFO+GET and no recovery", requests, publishes)
							}
						case "recovery":
							// One classification here, then one in the real forward-past path.
							if indexRequests != 4 || publishes[original.Subject] != 1 || lanePublishes != 0 {
								t.Fatalf("recovery causal chain grew with lane length: requests=%v publishes=%v", requests, publishes)
							}
						case "KeptAt":
							if indexRequests != 0 || len(publishes) != 0 {
								t.Fatalf("KeptAt forward acquired a prompt lookup or write: %v %v", requests, publishes)
							}
						case "legacy late":
							if indexRequests != 0 {
								t.Fatalf("legacy late arbitration acquired a prompt lookup: %v", requests)
							}
						}
					})
				}
			})
		}
	})
	for _, entry := range []string{"confirmed", "cold"} {
		t.Run(entry, func(t *testing.T) {
			var unrelatedBaseline map[string]int
			for _, length := range []int{0, 60, 600} {
				t.Run(fmt.Sprintf("lane length %d", length), func(t *testing.T) {
					rig := newCrashRig(t)
					const holder, role = "ses_index_cost", "index-cost"
					rig.gone(holder)
					rig.claim(rig.away, holder, role)
					body := keyedRoleMessage(t, role, crashSender, "the measured prompt frame")
					first := requireAnswered(t, "first publish", rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", body), holder)
					// Keep lane population out of the production write measurement. Its copies
					// cannot drain while these rows hold the guard.
					rig.idle(rig.cfg(), role)
					release, held := rig.cfg().roleKeepDrains.hold(testwait.Context(t), role)
					if !held {
						t.Fatal("hold cost fixture's lane")
					}
					defer release()
					for i := range length {
						item := newEnvelope("agent", contracts.RoleTopicPrefix+role, fmt.Sprintf("fixture copy %d", i))
						if err := rig.harness.client.PublishStoredAs(testwait.Context(t), bus.KeptRoleSubject(role), item, bus.KeptMsgID(item.DedupeKey, role)); err != nil {
							t.Fatal(err)
						}
					}
					prefix := "_INBOX.indexcost" + id.New()
					client, err := bus.Connect([]string{rig.url}, heldClient(t, bus.WithInboxPrefix(prefix))...)
					if err != nil {
						t.Fatal(err)
					}
					defer client.Close()
					harness := newListenerDeliveryHarnessOn(t, client, session.WithSessionClock(rig.harness.sessionClock.Now))
					cfg := harness.config
					cfg.now = rig.clock.Now
					cfg = wireTestRoleForwarder(t, cfg)
					deps := &listenerDeps{client: client, registry: harness.registry, sessions: harness.sessions, delivery: &cfg, confirmed: newConfirmedRecord(t)}
					mux := http.NewServeMux()
					registerV1Routes(mux, deps, "cost-machine", cfg.logger)
					if entry == "confirmed" {
						requireAnswered(t, "prime confirmed entry", rig.send(mux, http.MethodPost, "/v1/messages/publish", body), holder)
					}
					for _, phase := range []time.Duration{0, 59 * time.Minute, 2 * time.Minute} {
						rig.clock.advance(phase)
						t.Logf("entry=%s lane_length=%d phase_advance=%s", entry, length, phase)
						if entry == "cold" {
							deps.confirmed = newConfirmedRecord(t)
						}
						watch := watchIndexRequestCost(t, rig, prefix, client.Connection())
						response := requireAnswered(t, "measured repeat", rig.send(mux, http.MethodPost, "/v1/messages/publish", body), holder)
						requests, publishes := watch.counts(t)
						if response.EventID != first.EventID {
							t.Fatal("prompt duplicate changed the original event identity")
						}
						frameReads, indexRequests := 0, 0
						unrelated := map[string]int{}
						for kind, n := range requests {
							switch {
							case strings.Contains(kind, withdrawalIndexPrefix):
								if strings.ContainsAny(kind, "*>") {
									t.Fatalf("prompt duplicate scanned the index subtree: %s", kind)
								}
								indexRequests += n
							case strings.Contains(kind, "filter="+contracts.LegacyAgentSubject(holder)):
								frameReads += n
							case strings.Contains(kind, bus.KeptRoleSubject(role)):
								t.Fatalf("prompt duplicate scanned the kept lane: %v", requests)
							default:
								unrelated[kind] = n
							}
						}
						wantPublishes := 0
						if entry == "cold" {
							wantPublishes = 1
						}
						if frameReads != 1 || indexRequests > 2 || publishes[contracts.LegacyAgentSubject(holder)] != wantPublishes {
							t.Fatalf("constant-cost duplicate: frame reads=%d index requests=%d data=%v; want 1, <=2, %d ordinary attempts", frameReads, indexRequests, publishes, wantPublishes)
						}
						for subject, n := range publishes {
							if subject != contracts.LegacyAgentSubject(holder) && n != 0 {
								t.Fatalf("duplicate added a data publish: %s=%d", subject, n)
							}
						}
						if unrelatedBaseline == nil {
							unrelatedBaseline = unrelated
						} else if !reflect.DeepEqual(unrelatedBaseline, unrelated) {
							t.Fatalf("unrelated bookkeeping grew with lane length or phase: base=%v got=%v", unrelatedBaseline, unrelated)
						}
						if got := len(rig.stored(contracts.LegacyAgentSubject(holder))); got != 1 {
							t.Fatalf("ordinary duplicate stored %d frames, want 1", got)
						}
					}
				})
			}
		})
	}
}
