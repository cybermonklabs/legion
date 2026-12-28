//go:build natslive

package main

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

const otherProjectRole = "legion-infra-reviewer"

func TestAnEdgeRoleMessageReachesNoHolderOfAnotherProjectsRole(t *testing.T) {
	t.Parallel()
	rig := newEdgeLiveRig(t, edgeLiveGrant(t))
	shared := rig.startShared(t)
	shared.waitHealthy(t)
	shared.WaitForOutput(t, `"msg":"role lane subscribed"`)

	const holder = "ses_infra_holder"
	frames, err := rig.connect(t, "observer").SubscribeSync(bus.DeliverSubject(holder))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := registerConsumerSession(shared.port, holder); err != nil {
		t.Fatal(err)
	}
	postListener(t, shared.port, "/v1/roles/set", `{"session_id":"`+holder+`","role":"`+otherProjectRole+`"}`)

	if err := rig.dispatch.Publish(edgeRoleEnvelope(contracts.RoleTopicPrefix+otherProjectRole, "on INFRA's own lane")); err != nil {
		t.Fatalf("publish on INFRA's lane: %v", err)
	}
	if envelope, ok := nextRelayFrame(t, frames, 20*time.Second); !ok || envelope.PayloadSummary != "on INFRA's own lane" {
		t.Fatalf("control: the role message on INFRA's own lane did not reach its holder (got %q, %v):\n%s", envelope.PayloadSummary, ok, shared.Output.String())
	}

	edge := rig.connect(t, "edge")
	refusedTopic := contracts.RoleTopicPrefix + "INFRA." + otherProjectRole
	data, err := json.Marshal(edgeRoleEnvelope(refusedTopic, "on INFRA's form, from the edge"))
	if err != nil {
		t.Fatal(err)
	}
	if err := edge.Publish(refusedTopic, data); err != nil {
		t.Fatal(err)
	}
	topic := contracts.RoleTopicPrefix + edgeProject + "." + otherProjectRole
	data, err = json.Marshal(edgeRoleEnvelope(topic, "on the edge's project form, naming INFRA's role"))
	if err != nil {
		t.Fatal(err)
	}
	if err := edge.Publish(topic, data); err != nil {
		t.Fatal(err)
	}
	if err := edge.Flush(); err != nil {
		t.Fatal(err)
	}
	if envelope, ok := nextRelayFrame(t, frames, 15*time.Second); ok {
		t.Fatalf("the edge's role message on %s reached %s, the holder of INFRA's role %s: %q on %s", topic, holder, otherProjectRole, envelope.PayloadSummary, envelope.Topic)
	}
}

func legionPlanted508() {
	x := 508
	x = x // planted 508
	_ = x
}
