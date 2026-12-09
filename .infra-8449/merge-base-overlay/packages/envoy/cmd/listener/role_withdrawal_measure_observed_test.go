package main

// Merge-base measurement of the duplicate prompt request vectors. It is overlaid on a checkout of
// the merge base together with the head's byte-identical observer files
// (internal/testnats/proxy.go and cmd/listener/role_withdrawal_observer_test.go). It runs the
// same fixture and operation as the head's runIndexCost for every state the base can run; no
// product file is replaced.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMeasureObservedDuplicateRequestsAtTheMergeBase(t *testing.T) {
	t.Parallel()
	for _, entry := range []string{"confirmed", "cold"} {
		t.Run(entry, func(t *testing.T) {
			for _, length := range []int{0, 60, 600} {
				t.Run(fmt.Sprintf("lane length %d", length), func(t *testing.T) {
					for _, age := range []time.Duration{0, 59 * time.Minute, 61 * time.Minute} {
						t.Run(fmt.Sprintf("ordinary age %dm", int(age/time.Minute)), func(t *testing.T) { measureObservedBase(t, entry, "ordinary", length, age) })
					}
					for _, state := range []string{"KeptAt", "legacy late"} {
						t.Run(state, func(t *testing.T) { measureObservedBase(t, entry, state, length, 0) })
					}
				})
			}
		})
	}
}

func measureObservedBase(t *testing.T, entry, state string, length int, age time.Duration) {
	t.Helper()
	rig := newCrashRig(t)
	const holder, role = "ses_index_cost", "index-cost"
	rig.gone(holder)
	rig.claim(rig.away, holder, role)
	body := keyedRoleMessage(t, role, crashSender, "the measured prompt frame")
	var request struct {
		IdempotencyKey string `json:"idempotency_key"`
	}
	if err := json.Unmarshal([]byte(body), &request); err != nil {
		t.Fatal(err)
	}
	if state == "KeptAt" || state == "legacy late" {
		item := contracts.MessageEnvelope(contracts.Message{SourceSession: crashSender, Text: "the measured prompt frame"}, contracts.RoleTopicPrefix+role, bus.PublishDedupePrefix+request.IdempotencyKey)
		if state == "KeptAt" {
			at := contracts.NowMillis()
			item.KeptAt = &at
		} else {
			item.IssuedAt -= lateFrameAge.Milliseconds()
		}
		forward := roleForward{item: item, sessionID: holder}
		subject := contracts.LegacyAgentSubject(holder)
		if _, err := rig.cfg().client.PublishStoredAck(testwait.Context(t), subject, forward.forwarded(), forward.msgID(subject)); err != nil {
			t.Fatal(err)
		}
	} else {
		requireAnswered(t, "first publish", rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", body), holder)
	}
	rig.idle(rig.cfg(), role)
	release, held := rig.cfg().roleKeepDrains.hold(testwait.Context(t), role)
	if !held {
		t.Fatal("hold cost fixture lane")
	}
	defer release()
	for i := range length {
		item := newEnvelope("agent", contracts.RoleTopicPrefix+role, fmt.Sprintf("fixture copy %d", i))
		if err := rig.cfg().client.PublishStoredAs(testwait.Context(t), bus.KeptRoleSubject(role), item, bus.KeptMsgID(item.DedupeKey, role)); err != nil {
			t.Fatal(err)
		}
	}
	prefix := "_INBOX.indexcost" + id.New()
	proxy, watch := watchIndexRequestCost(t, rig.url)
	client, err := bus.Connect([]string{proxy.URL()}, heldClient(t, bus.WithInboxPrefix(prefix))...)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	harness := newListenerDeliveryHarnessOn(t, client, session.WithSessionClock(rig.harness.sessionClock.Now))
	cfg := harness.config
	cfg.now = rig.clock.Now
	cfg = wireTestRoleForwarder(t, cfg)
	releaseMeasured, held := cfg.roleKeepDrains.hold(testwait.Context(t), role)
	if !held {
		t.Fatal("hold measured listener's late-copy handover")
	}
	defer releaseMeasured()
	deps := &listenerDeps{client: client, registry: harness.registry, sessions: harness.sessions, delivery: &cfg, confirmed: newConfirmedRecord(t)}
	mux := http.NewServeMux()
	registerV1Routes(mux, deps, "cost-machine", cfg.logger)
	if entry == "confirmed" || state == "KeptAt" || state == "legacy late" {
		requireAnswered(t, "prime stored original", rig.send(mux, http.MethodPost, "/v1/messages/publish", body), holder)
	}
	if entry == "cold" {
		deps.confirmed = newConfirmedRecord(t)
	}
	rig.clock.advance(age)
	watch.start(t, client.Connection())
	response := rig.send(mux, http.MethodPost, "/v1/messages/publish", body)
	requests, data := watch.counts(t)
	if response.Code != http.StatusOK {
		t.Fatalf("measured HTTP operation: %d %s", response.Code, response.Body.String())
	}
	t.Logf("MEASURED_OBSERVED_BASE entry=%s state=%s length=%d age=%s requests=%#v data=%#v", entry, state, length, age, requests, data)
}
