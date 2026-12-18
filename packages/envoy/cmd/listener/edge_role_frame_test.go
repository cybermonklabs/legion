package main

import (
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testwait"
)

// edgeRoleFrameDroppedLine is the line an edge relay writes for a role frame it acknowledged with
// no delivery, since another session holds the role, or none does (takeOverFrame).
const edgeRoleFrameDroppedLine = "listener edge session relay acknowledged a role message with no delivery"

// TestAnEdgeRelaySendsARoleFrameOnlyWhileItsSessionHoldsTheRole: an edge listener's relay reads
// the claim of a role frame's role before it sends the frame (takeOverFrame), as a shared relay
// does, so a session that no longer holds the role is handed none of its messages. Its grant
// publishes no kept lane, so it copies nothing: it acknowledges the frame with no delivery and no
// receipt, writes one line, and the kept lane holds nothing of the frame. The controls: a frame of
// the role its session holds is sent; and a frame whose claim read failed is given back to the
// server, neither sent nor acknowledged, so a read failure drops no frame. Each row stores the role
// frame on the holder's agent subject, then a marker, and reads what the holder received up to it.
func TestAnEdgeRelaySendsARoleFrameOnlyWhileItsSessionHoldsTheRole(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		moved bool
		fails bool
	}{
		{name: "case: a frame of a role another session now holds", moved: true},
		{name: "control: a frame of the role its session holds"},
		{name: "control: a frame whose claim read failed", fails: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newEdgeRig(t)
			suffix := id.New()[:8]
			holder, other, role := "ses_edge_frame_holder_"+suffix, "ses_edge_frame_other_"+suffix, "PRIV.edge-frame-"+suffix
			token := rig.personToken(holder, "PRIV")
			standIn := startSessionStandIn(t, rig.url, holder, answerDone)
			requireStatus(t, rig.subscribe(t, token, holder), http.StatusOK, "the holder's registration")
			requireStatus(t, rig.call(t, http.MethodPost, token, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q,"soft":true}`, holder, role)),
				http.StatusOK, "the holder's claim of "+role)
			if row.moved {
				if _, err := rig.deps.registry.SetRole(other, "test-machine", role, false); err != nil {
					t.Fatalf("move %s to %s: %v", role, other, err)
				}
			}
			if row.fails {
				setTakeoverFaults(t, rig.relays.cfg, takeoverFaultSet{relayClaimRead: func(string) error {
					return errors.New("the role's claim could not be read")
				}})
			}
			agent := contracts.LegacyAgentSubject(holder)
			frame := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "edge-role-frame-"+suffix)
			ack, err := rig.harness.client.JS().Publish(agent, marshalListenerEnvelope(t, frame))
			if err != nil {
				t.Fatalf("store the role frame on %s: %v", agent, err)
			}
			marker, markerSeq := rig.storeEvent(t, agent)
			switch {
			case row.moved:
				requireFrames(t, standIn.receive(t, 1), marker)
				awaitAcked(t, rig.consumers, holder, markerSeq)
				if lines := edgeSessionLogLines(rig.harness.logs.String(), "INFO", edgeRoleFrameDroppedLine, holder); len(lines) != 1 {
					t.Fatalf("the edge relay wrote %d lines %q for the frame, want one", len(lines), edgeRoleFrameDroppedLine)
				}
				if copies := copiesOf(storedEnvelopes(t, rig.harness.client, bus.KeptRoleSubject(role)), frame.EventID); copies != 0 {
					t.Fatalf("role %s's kept lane holds %d copies of the frame, want none: an edge copies nothing", role, copies)
				}
			case row.fails:
				requireFrames(t, standIn.receive(t, 1), marker)
				info := testwait.Until(t, "the relay to give the frame back and acknowledge the marker", func() (string, bool) {
					info, err := rig.consumers.Info(testwait.Context(t), holder)
					if err != nil {
						t.Fatalf("read the consumer of %s: %v", holder, err)
					}
					return fmt.Sprintf("ack floor %d, %d pending", info.AckFloor.Stream, info.NumAckPending), info.NumAckPending == 1
				})
				consumer, err := rig.consumers.Info(testwait.Context(t), holder)
				if err != nil || consumer.AckFloor.Stream >= ack.Sequence {
					t.Fatalf("the consumer of %s (%s, %v) acknowledged the frame at %d, want it held for redelivery", holder, info, err, ack.Sequence)
				}
			default:
				requireFrames(t, standIn.receive(t, 2), frame, marker)
				awaitAcked(t, rig.consumers, holder, markerSeq)
			}
		})
	}
}
