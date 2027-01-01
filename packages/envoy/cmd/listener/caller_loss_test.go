package main

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestALostLateForwardCheckLetsTheKeptRoleGuardGo(t *testing.T) {
	t.Parallel()
	for _, stage := range []string{"stored frame", "takeover copy", "withdrawal mark"} {
		t.Run(stage, func(t *testing.T) {
			rig := newUnsentWriteRig(t, "late-check-loss", func(client *bus.Client, clk *clocktest.Fake) roleForwardStart {
				return startRoleForward(client, clk, servesEachRole)
			})
			ctx := testwait.Context(t)
			subject := contracts.LegacyAgentSubject(rig.holder)
			handed := roleForward{item: rig.kept.item, sessionID: rig.holder}
			frame := handed.forwarded()
			frame.IssuedAt = time.Now().Add(-lateFrameAge).UnixMilli()
			body, err := json.Marshal(frame)
			if err != nil {
				t.Fatal(err)
			}
			msgID := handed.msgID(subject)
			ack, err := rig.client.JS().Publish(subject, body, natsgo.MsgId(msgID), natsgo.Context(ctx))
			if err != nil {
				t.Fatal(err)
			}
			duplicate, err := rig.cfg.forwardAndWait(ctx, subject, handed.forwarded(), msgID, roleForwardBound(), bus.Keep{})
			if err != nil || !duplicate.Duplicate || duplicate.Sequence != ack.Sequence {
				t.Fatalf("the kept copy's forward = %+v, %v; want a duplicate of frame %d", duplicate, err, ack.Sequence)
			}
			if _, err := keepTakenRoleFrame(ctx, rig.cfg, originCopyTakeover, rig.role, frame, ack.Sequence, bus.Keep{}); err != nil {
				t.Fatal(err)
			}
			var cut sync.Once
			cutHere := func(string, uint64) error {
				cut.Do(func() { cutMainConnection(t, rig.hold, rig.client) })
				return nil
			}
			switch stage {
			case "stored frame":
				start := rig.cfg.forwardRole
				rig.cfg.forwardRole = func(ctx context.Context, subject string, item contracts.Envelope, msgID string, timeout time.Duration, keep bus.Keep) (func() (bus.StoredAck, error), error) {
					wait, err := start(ctx, subject, item, msgID, timeout, keep)
					return func() (bus.StoredAck, error) {
						defer func() { _ = cutHere(rig.role, ack.Sequence) }()
						return wait()
					}, err
				}
			case "takeover copy":
				setTakeoverFaults(t, rig.cfg, takeoverFaultSet{lateCopyPublish: cutHere})
			case "withdrawal mark":
				setTakeoverFaults(t, rig.cfg, takeoverFaultSet{lateMarkRead: cutHere})
			}
			guard := heldKeptRoleGuard(t, rig.cfg.roleKeepDrains, rig.role)
			defer guard.letGo()
			handover := keptLaneHandover{cfg: &rig.cfg, guard: guard, lane: keptLane{role: rig.role}}
			checked := make(chan error, 1)
			go func() {
				_, _, _, err := forwardKeptCopy(bus.WithLockHeld(ctx), rig.cfg, rig.role, bus.StoredMessage{Keep: bus.ForwardKeep(frame.Topic, bus.Keep{})}, handed, frame)
				handover.outlasts(ctx, err)
				checked <- err
			}()
			requireGuardLetGoWhileDown(t, rig.cfg.roleKeepDrains, rig.client, rig.role, checked)
			rig.hold.Restore()
			if err := testwait.Receive(t, "the late-forward check to finish after reconnect", checked); !errors.Is(err, bus.ErrRequestLostWithConnection) || !bus.RequestUnsent(err) {
				t.Fatalf("the late-forward check returned %v, want an identifiable unsent connection loss", err)
			}
			guard.letGo()
			if err := drainKeptRole(ctx, rig.cfg, rig.role, time.Now); err != nil {
				t.Fatalf("settle the kept copy after reconnect: %v", err)
			}
			if cursor := rig.cursor(t); cursor.Kept < rig.kept.sequence || cursor.Claiming != 0 {
				t.Fatalf("the kept copy did not settle after reconnect: cursor %+v, copy %d", cursor, rig.kept.sequence)
			}
		})
	}
}

func TestATakeoverWhoseGrantProbeLosesItsConnectionRunsAfterReconnect(t *testing.T) {
	t.Parallel()
	rig := newCrashRig(t)
	const previous, holder, role = "ses_probe_previous", "ses_probe_holder", "probe-loss"
	setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{skipClaimHandover: func(string) bool { return true }})
	rig.gone(previous)
	rig.claim(rig.away, previous, role)
	unread := rig.sendTo(previous, role, 1, "the grant probe's unfinished takeover")
	next := rig.relayed(holder, answerDone)
	heard := hear(t, next)
	rig.claim(rig.mux, holder, role)
	if record := rig.onlyRecord(role, previous); record.Next != 0 || record.Finished {
		t.Fatalf("the takeover was already run: %+v", record)
	}

	hold := testnats.StartReplyHold(t, rig.url)
	delivery, err := connectSessionDelivery([]string{hold.URL()}, 0, rig.cfg().client, rig.cfg().logger, heldClient(t)...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(delivery.close)
	awaitConsumerDeletesAtEnd(t, delivery)
	cfg := rig.cfg()
	probeLost := make(chan struct{})
	noteLoss := sync.OnceFunc(func() { close(probeLost) })
	cfg.consumerGrant = answeredBy(func(ctx context.Context) (bool, error) {
		held, err := delivery.holdsConsumerGrant(ctx)
		if errors.Is(err, bus.ErrRequestLostWithConnection) && bus.RequestUnsent(err) {
			noteLoss()
		}
		return held, err
	})
	if state := readGrantCache(delivery); state != (grantCacheState{}) {
		t.Fatalf("the fresh session delivery already knows the grant: %+v", state)
	}
	hold.Cut()
	t.Cleanup(hold.Restore)
	testwait.Until(t, "the cut session-consumer connection to answer the probe unsent", func() (error, bool) {
		err := delivery.consumers.ProbeConsumerCalls(rig.ctx)
		return err, errors.Is(err, bus.ErrRequestLostWithConnection) && bus.RequestUnsent(err)
	})
	ended := make(chan error, 1)
	go func() { ended <- handOverTakenRole(rig.ctx, cfg, role) }()
	testwait.Receive(t, "the takeover's grant probe to lose the connection", probeLost)
	guardCtx, cancel := context.WithTimeout(rig.ctx, lockLetGoBound)
	release, taken := cfg.roleKeepDrains.hold(guardCtx, role)
	cancel()
	if !taken {
		t.Fatal("the takeover held the guard while its grant probe waited for reconnect")
	}
	release()
	hold.Restore()
	if err := testwait.Receive(t, "the takeover after the grant probe reconnected", ended); err != nil {
		t.Fatal(err)
	}
	if record := rig.onlyRecord(role, previous); record.Next == 0 {
		t.Fatalf("the takeover never ran its unfinished record after reconnect: %+v", record)
	}
	heard.awaitEach(t, "the holder to receive the unfinished takeover's copy", unread...)
}
