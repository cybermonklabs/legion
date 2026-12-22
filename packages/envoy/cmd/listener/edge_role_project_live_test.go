//go:build natslive

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The role name fixes its project independently of the lane on which it arrives.
const otherProjectRole = "legion-infra-reviewer"

// The machine grant covers project-qualified role lanes. The HTTP listener must check the
// caller's projects; the shared role lane must also refuse a mismatched project and role name.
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

	// Control: INFRA's own lane reaches INFRA's holder.
	if err := rig.dispatch.Publish(edgeRoleEnvelope(contracts.RoleTopicPrefix+otherProjectRole, "on INFRA's own lane")); err != nil {
		t.Fatalf("publish on INFRA's lane: %v", err)
	}
	if envelope, ok := nextRelayFrame(t, frames, 20*time.Second); !ok || envelope.PayloadSummary != "on INFRA's own lane" {
		t.Fatalf("control: the role message on INFRA's own lane did not reach its holder (got %q, %v):\n%s", envelope.PayloadSummary, ok, shared.Output.String())
	}

	listener := rig.startEdge(t)
	listener.waitHealthy(t)
	rig.register(t, listener)
	otherTopic := contracts.RoleTopicPrefix + "INFRA." + otherProjectRole
	status, answer := rig.call(t, listener, http.MethodPost, "/v1/messages/publish",
		fmt.Sprintf(`{"topic":%q,"source":"agent","source_session":%q,"message":"wrong project"}`, otherTopic, edgeLiveSession))
	if status != http.StatusForbidden || !strings.Contains(answer, "topic_not_published") {
		t.Fatalf("edge agent's publish to %s: %d %s, want 403 topic_not_published", otherTopic, status, answer)
	}

	edge := rig.connect(t, "edge")
	// A machine grant still excludes the bare role lane, which has no project token.
	refusedTopic := contracts.RoleTopicPrefix + otherProjectRole
	data, err := json.Marshal(edgeRoleEnvelope(refusedTopic, "on the bare role lane, from the edge"))
	if err != nil {
		t.Fatal(err)
	}
	if err := edge.Publish(refusedTopic, data); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the server to refuse the edge's bare role publish", func() bool {
		for _, violation := range rig.violations(t) {
			if violation[0] == "Publish" && violation[1] == refusedTopic {
				return true
			}
		}
		return false
	})

	// The server takes this project-qualified publish; the shared role lane must reject it.
	topic := contracts.RoleTopicPrefix + edgeProject + "." + otherProjectRole
	item := edgeRoleEnvelope(topic, "on the wrong project lane for this role")
	data, err = json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	if err := edge.Publish(topic, data); err != nil {
		t.Fatal(err)
	}
	if err := edge.Flush(); err != nil {
		t.Fatal(err)
	}
	shared.WaitForOutput(t, fmt.Sprintf(`"topic":%q,"event_id":%q`, topic, item.EventID))
	if envelope, ok := nextRelayFrame(t, frames, 15*time.Second); ok {
		t.Fatalf("the edge's role message on %s reached %s, the holder of INFRA's role %s: %q on %s", topic, holder, otherProjectRole, envelope.PayloadSummary, envelope.Topic)
	}
}
