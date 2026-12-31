package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
)

func TestARefusedDurableSubscriptionIsNotActive(t *testing.T) {
	t.Parallel()
	const subject = "_INBOX.refused"
	seed, public := testnats.User(t)
	uri := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
		Publish:   testnats.GrantRules{Allow: []string{">"}},
		Subscribe: testnats.GrantRules{Allow: []string{"_INBOX.>", "$KV.>", contracts.RoleTopicPrefix + ">"}, Deny: []string{subject}},
	}}).URL()
	timing := testReceiveTiming()
	timing.alarmAfter = 200 * time.Millisecond
	rig := newReceiverRigAs(t, uri, uri, seed, "box-refused-subscription", "refused-pod", func(_ context.Context, _ *natsgo.Msg) {
		t.Error("a subscription refused by the server handled a durable message")
	}, timing, patientLeaseTiming())
	rig.lease.now = clocktest.New(time.Now()).Now
	if _, err := rig.client.JS().AddConsumer(bus.Stream, &natsgo.ConsumerConfig{
		Durable: rig.consumer, DeliverSubject: subject, FilterSubject: consumerFilterAll,
		AckPolicy: natsgo.AckExplicitPolicy, AckWait: consumerAckWait, MaxAckPending: consumerMaxAckPending,
		MaxDeliver: -1, InactiveThreshold: consumerInactiveThreshold,
	}); err != nil {
		t.Fatalf("make the durable whose delivery subject is outside the grant: %v", err)
	}
	get := healthzFor(t, rig.client, rig.receiver)
	rig.lease.Start(t.Context(), rig.receiver.receiveUp)
	rig.receiver.Start(nil)
	refusals := func() int {
		count := 0
		for line := range strings.SplitSeq(rig.logs.String(), "\n") {
			var record map[string]any
			if json.Unmarshal([]byte(line), &record) == nil && record["msg"] == durableGrantRefusedLine && record["level"] == "ERROR" && record["subject"] == subject {
				count++
			}
		}
		return count
	}
	waitFor(t, "the first refused subscription to be reported", func() bool { return refusals() > 0 })
	if code, body := get(); code != http.StatusServiceUnavailable || body["status"] != "unhealthy" {
		t.Fatalf("/healthz after the first refused subscription = %d %v, want 503 unhealthy", code, body)
	}
	waitFor(t, "the refused subscription to be retried at ERROR after its alarm bound", func() bool { return refusals() >= 4 })
	report := rig.receiver.report()
	if report.State == receiveActive || !report.Refused || !rig.lease.Holding() {
		t.Fatalf("a refused subscription became active or gave its lease up: %+v", report)
	}
	if info, err := rig.client.JS().ConsumerInfo(bus.Stream, rig.consumer); err != nil || info.PushBound {
		t.Fatalf("the refused subscription is push-bound, or the consumer read failed: %+v %v", info, err)
	}
	if report.Lease.Term != 1 {
		t.Fatalf("the refusal handed the lease off instead of keeping it: term %d", report.Lease.Term)
	}
}
