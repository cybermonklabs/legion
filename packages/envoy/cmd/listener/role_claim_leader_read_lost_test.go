package main

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// relayGaveBackLine is the WARN of the session relay that gave a role message back to the server
// because its read of the role's claim did not answer (takeOverFrame).
const relayGaveBackLine = "listener session relay gave a role message back to the server: its role's claim could not be read"

// keptLaneLeftLine is the WARN of a kept-lane handover that leaves the lane to the role's next
// claim (keptLaneHandover.retry).
const keptLaneLeftLine = "listener kept role drain left the lane to the role's next claim"

// A read of a role's claim from the role bucket stream's leader (store.Registry.RoleClaimFromLeader,
// through readRoleClaimHolder) whose request was lost with its connection is made again by each
// caller that reads it to act, once its connection is back. Each subtest loses that read, one
// request held at the hold or the relay in front of the listener's main client, which then cuts or
// drops the connection.
//
// The session relay gives the role message it judged back to the server, neither delivered nor
// acknowledged, logging that its claim could not be read, and once the connection is back the
// server delivers it again, the relay reads the claim again, and the holder receives it
// (takeOverFrame's giveBack). Its control is takeOverFrame leaving a frame whose claim read failed
// to the relay, which sends it: the subtest fails at its check that the holder received nothing
// while the read was lost.
//
// The kept-lane handover whose read of its lane failed reads the role's claim record to decide
// whether to read again; that read lost with its connection lets the role's guard go, waits for
// the connection, takes the guard again and reads the claim again, and the claim naming the
// holder has the handover read again (keptLaneHandover.retry). Its control is retry with no read
// of the claim again after the reconnect: the lost read decides, the handover leaves the lane to
// the role's next claim, and the subtest fails at its check of retry's answer.
func TestARoleClaimReadFromTheLeaderLostWithItsConnectionIsMadeAgainByItsCaller(t *testing.T) {
	t.Parallel()
	t.Run("the session relay", func(t *testing.T) {
		t.Parallel()
		url := testnats.URL(t)
		hold := testnats.StartReplyHold(t, url)
		t.Cleanup(hold.Restore)
		rig := newDelivererRigDialing(t, url, hold.URL(), bus.WithReconnectWait(10*time.Millisecond))
		const (
			holder = "ses_relay_claim_read_lost"
			role   = "relay-claim-read-lost"
		)
		standIn := startSessionStandIn(t, rig.url, holder, answerDone)
		heard := hear(t, standIn)
		rig.subscribe(t, consumerRegistration(holder, "epoch-1"))
		rig.claim(t, holder, role, "")
		// The hold is armed at the relay's first claim read, so the publish route's own read of the
		// claim, made before the route stores the message, is answered.
		armed := make(chan *testnats.HeldReplies, 1)
		var arm sync.Once
		setTakeoverFaults(t, rig.harness.config, takeoverFaultSet{relayClaimRead: func(string) error {
			arm.Do(func() { armed <- hold.Hold("$JS.API.STREAM.MSG.GET.KV_" + bus.RoleClaimBucket) })
			return nil
		}})
		eventID := rig.publishToRole(t, role, "judged while its claim read is lost")
		held := testwait.Receive(t, "the session relay's first read of the role's claim", armed)
		testwait.Receive(t, "the hold to withhold the reply to the relay's read of the role's claim", held.Withheld())
		hold.Cut()
		where := map[string]any{"session_id": holder, "role": role, "level": "WARN"}
		testwait.Until(t, "the relay to give the role message back, or the holder to receive it", func() (string, bool) {
			gaveBack, received := len(linesIn(rig.harness.logs.String(), relayGaveBackLine, where)), heard.count(eventID)
			return "", gaveBack > 0 || received > 0
		})
		requireNoneHeard(t, heard, "the holder "+holder+" while the relay's read of its role's claim was lost", eventID)
		lines := linesIn(rig.harness.logs.String(), relayGaveBackLine, where)
		if len(lines) == 0 {
			t.Fatalf("the relay logged no %q for %s:\n%s", relayGaveBackLine, holder, rig.harness.logs.String())
		}
		if text, _ := lines[0]["error"].(string); !strings.Contains(text, bus.ErrRequestLostWithConnection.Error()) {
			t.Fatalf("the relay gave the role message back over %q, want the loss of its claim read with its connection (%v)", text, bus.ErrRequestLostWithConnection)
		}

		hold.Restore()
		testwait.Until(t, "the listener's main client to reconnect once the hold was restored", func() (string, bool) {
			return rig.harness.client.Conn.Status().String(), rig.harness.client.Conn.IsConnected()
		})
		heard.awaitEach(t, "the holder "+holder+" to receive the role message once the relay could read its role's claim again", eventID)
		rig.awaitAckedThrough(t, holder, rig.lastSeqOf(t, holder, eventID))
	})

	t.Run("the kept-lane handover", func(t *testing.T) {
		t.Parallel()
		rig := newReportRig(t, "kept-claim-read-lost", nil)
		lane := keptLaneHandover{lane: keptLane{role: rig.role}, cfg: &rig.cfg, guard: heldKeptRoleGuard(t, rig.cfg.roleKeepDrains, rig.role)}
		defer lane.guard.letGo()
		rig.relay.arm("PUB $JS.API.STREAM.MSG.GET.KV_"+bus.RoleClaimBucket+" ", 1)
		readsAgain := make(chan bool, 1)
		go func() {
			readsAgain <- lane.retry(testwait.Context(t), laneReadLine, keptLaneHeadReadBound(), bus.ErrRequestLostWithConnection)
		}()
		testwait.Receive(t, "the relay to hold the handover's read of the role's claim record", rig.relay.swallowed)
		rig.relay.drop()
		if !testwait.Receive(t, "the handover to decide whether it reads its lane again", readsAgain) {
			t.Fatalf("the handover whose read of the role's claim the drop lost answered that it reads its lane no more, want a read again: the claim, read again once the connection was back, names the holder. The log is:\n%s", rig.harness.logs.String())
		}
		if lines := linesIn(rig.harness.logs.String(), keptLaneLeftLine, map[string]any{"role": rig.role}); len(lines) != 0 {
			t.Fatalf("the handover logged %v, want no lane left to the role's next claim", lines)
		}
		if !lane.guard.held {
			t.Fatal("the handover holds the role's guard no more after the read it made again")
		}
	})
}
