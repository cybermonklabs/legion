package main

import (
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// edgeRoleFrameDroppedLine is the line an edge relay wrote for a role frame it acknowledged with
// no delivery, before it sent every frame again (takeOverFrame); no row may find it.
const edgeRoleFrameDroppedLine = "listener edge session relay acknowledged a role message with no delivery"

// TestAnEdgeRelaySendsEveryRoleFrameToItsSession: an edge listener's grant publishes no kept role
// lane, so its relay cannot move a role frame to the role's next holder, and nothing else reads
// the frames on its session's own subject: a frame it did not send would be lost. So it sends
// every frame to its session, a role frame of a role another session now holds or none does
// among them, reads no claim for it, and acknowledges it only after the session answered it
// (takeOverFrame). A former holder can so receive a role message, under the message's event id:
// at least once, never lost. The cases are the claim moves that write no takeover record, so no
// takeover pass copied the frame: a claim made through an edge listener (publishTakeover writes
// none for an edge), a release, and a reap of a holder that went silent; and a claim the registry
// wrote directly. The controls: a frame of the role its session holds is sent, and a frame whose
// claim read would fail is sent too, since the edge relay reads no claim. Each row stores the role
// frame on the holder's agent subject, then a marker, and requires the holder to receive both.
func TestAnEdgeRelaySendsEveryRoleFrameToItsSession(t *testing.T) {
	t.Parallel()
	const (
		byEdgeClaim = "a claim through the edge listener"
		byRelease   = "a release"
		byReap      = "a reap of the silent holder"
		byRegistry  = "a claim the registry wrote"
	)
	for _, row := range []struct {
		name  string
		moved string
		fails bool
	}{
		{name: "case: the role moved by " + byEdgeClaim, moved: byEdgeClaim},
		{name: "case: the role ended by " + byRelease, moved: byRelease},
		{name: "case: the role ended by " + byReap, moved: byReap},
		{name: "case: the role moved by " + byRegistry, moved: byRegistry},
		{name: "control: a frame of the role its session holds"},
		{name: "control: a frame whose claim read would fail", fails: true},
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
			switch row.moved {
			case byEdgeClaim:
				otherToken := rig.personToken(other, "PRIV")
				requireStatus(t, rig.subscribe(t, otherToken, other), http.StatusOK, "the other session's registration")
				requireStatus(t, rig.call(t, http.MethodPost, otherToken, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q}`, other, role)),
					http.StatusOK, "the other session's claim of "+role+" through the edge")
			case byRelease:
				if _, err := rig.deps.registry.Remove(testwait.Context(t), holder, []string{contracts.RoleTopicPrefix + role},
					store.RoleReleaseAuthority{Force: true}, nil); err != nil {
					t.Fatalf("release %s from %s: %v", role, holder, err)
				}
			case byReap:
				ageRoleClaim(t, rig.deps, role, 2*rig.deps.sessions.TTL())
				silent := func(string) bool { return false }
				if sweep, err := rig.deps.registry.ReapRoleClaims(testwait.Context(t), silent, rig.deps.sessions.TTL(), rig.deps.sessions.TTL()); err != nil || sweep.Reaped != 1 {
					t.Fatalf("reap the role claims = %+v, %v; want %s's claim of %s ended", sweep, err, holder, role)
				}
			case byRegistry:
				if _, _, err := rig.deps.registry.SetRole(other, "test-machine", role, false); err != nil {
					t.Fatalf("move %s to %s: %v", role, other, err)
				}
			}
			if now, err := rig.deps.registry.RoleHolder(role); err != nil || (row.moved != "" && now == holder) || (row.moved == "" && now != holder) {
				t.Fatalf("after %q role %s's claim names %q (%v)", row.moved, role, now, err)
			}
			if row.fails {
				setTakeoverFaults(t, rig.relays.cfg, takeoverFaultSet{relayClaimRead: func(string) error {
					return errors.New("the role's claim could not be read")
				}})
			}
			agent := contracts.LegacyAgentSubject(holder)
			frame := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "edge-role-frame-"+suffix)
			if _, err := rig.harness.client.JS().Publish(agent, marshalListenerEnvelope(t, frame)); err != nil {
				t.Fatalf("store the role frame on %s: %v", agent, err)
			}
			marker, markerSeq := rig.storeEvent(t, agent)
			requireFrames(t, standIn.receive(t, 2), frame, marker)
			awaitAcked(t, rig.consumers, holder, markerSeq)
			if lines := edgeSessionLogLines(rig.harness.logs.String(), "INFO", edgeRoleFrameDroppedLine, holder); len(lines) != 0 {
				t.Fatalf("the edge relay wrote %d lines %q, want none: it drops no frame", len(lines), edgeRoleFrameDroppedLine)
			}
		})
	}
}
