//go:build natslive

package main

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// otherProjectRole is a Legion role that works for INFRA (contracts.RoleProject), not for the
// edge's project.
const otherProjectRole = "legion-infra-reviewer"

// The edge's grant publishes role subjects only in the form that names its own projects
// (notifications.role.PRIV.>), so that a role message it publishes is one of its projects' and
// never another project's. A role message the edge's own user publishes on notifications.role.PRIV.
// naming a Legion role that works for INFRA must therefore reach no holder of INFRA's role: the
// shared listener that takes it from the role lane may not resolve it to INFRA's holder. Control:
// the same role message on INFRA's own lane, published by Dispatch's user, reaches INFRA's holder,
// which shows the observer sees a delivery to that holder; and the edge's publish on INFRA's own
// form of the lane is refused by the server.
//
// That the edge's message reached no holder is read from a later message: once the edge's flush
// is answered, Dispatch publishes a second message on INFRA's own lane, the marker, and it must be
// the holder's next frame. The server routed the edge's message to the shared listener's role lane
// before the marker, the lane's one subscription hands both to its handler in that order, and the
// handler queues each forward behind its holder's earlier ones, which one worker stores in order on
// the holder's agent subject (roleForwarder); the holder's relay sends its frames in stream order.
// So the edge's message, had it been resolved to INFRA's holder, would be the frame before the
// marker. The row keeps a hub of its own, on which its shared listener's is the one role lane: a
// second lane on the hub could take the marker apart from the edge's message, and this row's lane
// would take the role messages of the rows of the shared hub (edgeLiveSharedRows).
func TestAnEdgeRoleMessageReachesNoHolderOfAnotherProjectsRole(t *testing.T) {
	t.Parallel()
	rig := newEdgeLiveRig(t, edgeLiveGrant(t))
	shared := rig.startShared(t)
	shared.waitHealthy(t)
	shared.WaitForOutput(t, `"msg":"role lane subscribed"`)

	const holder = "ses_infra_holder"
	standIn := rig.observe(t, holder)
	if _, err := registerConsumerSession(testwait.Context(t), shared.port, holder); err != nil {
		t.Fatal(err)
	}
	postListener(t, shared.port, "/v1/roles/set", `{"session_id":"`+holder+`","role":"`+otherProjectRole+`"}`)

	// onINFRAsLane publishes a role message on INFRA's own lane as Dispatch, and requires it to be
	// the holder's next frame: the edge's message, ahead, when the holder was relayed it, is named.
	onINFRAsLane := func(summary string, ahead *contracts.Envelope) {
		t.Helper()
		item := edgeRoleEnvelope(contracts.RoleTopicPrefix+otherProjectRole, summary)
		if err := rig.dispatch.Publish(item); err != nil {
			t.Fatalf("publish on INFRA's lane: %v", err)
		}
		frame := testwait.Receive(t, "the holder's frame of "+summary, standIn.frames)
		if ahead != nil && frame.item.EventID == ahead.EventID {
			t.Fatalf("the edge's role message on %s reached %s, the holder of INFRA's role %s, ahead of %q: %q on %s", ahead.Topic, holder, otherProjectRole, summary, frame.item.PayloadSummary, frame.item.Topic)
		}
		if frame.item.EventID != item.EventID {
			t.Fatalf("the holder's next frame is %q on %s, want %q on INFRA's own lane:\n%s", frame.item.PayloadSummary, frame.item.Topic, summary, shared.Output.String())
		}
	}

	// Control: INFRA's own lane reaches INFRA's holder.
	onINFRAsLane("on INFRA's own lane", nil)

	edge := rig.connect(t, rig.edgeUser)
	// Control: the server refuses the edge INFRA's own form of the lane.
	refusedTopic := contracts.RoleTopicPrefix + "INFRA." + otherProjectRole
	data, err := json.Marshal(edgeRoleEnvelope(refusedTopic, "on INFRA's form, from the edge"))
	if err != nil {
		t.Fatal(err)
	}
	if err := edge.Publish(refusedTopic, data); err != nil {
		t.Fatal(err)
	}
	// The defect's row: the edge's own project's form, naming INFRA's role.
	topic := contracts.RoleTopicPrefix + edgeProject + "." + otherProjectRole
	item := edgeRoleEnvelope(topic, "on the edge's project form, naming INFRA's role")
	data, err = json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	if err := edge.Publish(topic, data); err != nil {
		t.Fatal(err)
	}
	if err := edge.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	onINFRAsLane("on INFRA's own lane, after the edge's", &item)
}
