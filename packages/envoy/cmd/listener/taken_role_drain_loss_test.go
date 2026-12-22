package main

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The claim route's handover (runTakenRoleDrain) reads the role's takeover records
// (bus.Client.TakeoverRecords) under the role's keep guard. A read whose STREAM.INFO reached the
// hub and whose reply the drop of the main connection lost lets the guard go while the handover
// waits for the connection (keptRoleGuard.awaitReconnect): another handover of the role takes the
// guard while the connection is still down. Once the connection is back the handover takes the
// guard again, reads the records again, runs the record's pass, which copies the previous holder's
// message onto the role's kept lane, and hands that copy and the copy kept before it to the role's
// holder. The hold withholds the read's reply, which the guard holds (the control), then cuts the
// connection and refuses every reconnect. The handover's bounds, its window among them, run on a
// clock nothing moves (newHeldBounds), so nothing but the handover lets the guard go.
//
// The negative control waits for the connection (bus.Reconnected) in keptRoleGuard.awaitReconnect
// before it lets the guard go: the row fails at its take of the guard, at the test's give-up.
func TestATakenRoleDrainWhoseTakeoverRecordsReadTheDropLostLetsTheGuardGo(t *testing.T) {
	t.Parallel()
	const (
		role     = "guard-loss-records-read"
		holder   = "ses_guard_loss_records_holder"
		previous = "ses_guard_loss_records_previous"
	)
	hold := testnats.StartReplyHold(t, testnats.URL(t))
	t.Cleanup(hold.Restore)
	client := setupPublishTestClientOn(t, hold.URL())
	harness, _ := heldSessionHarness(t, client)
	claimRoleWith(t, harness, holder, role, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true})
	ctx := testwait.Context(t)
	kept := listenerTestEnvelope(contracts.RoleTopicPrefix+role, role+"-kept")
	if _, err := keepRoleMessage(harness.config, role, kept, bus.Keep{}); err != nil {
		t.Fatalf("keep the copy; the listener log says why:\n%s", harness.logs.String())
	}
	taken := listenerTestEnvelope(contracts.RoleTopicPrefix+role, role+"-taken")
	ack, err := client.PublishStoredAck(ctx, contracts.LegacyAgentSubject(previous), taken, "")
	if err != nil {
		t.Fatalf("store the previous holder's message: %v", err)
	}
	record := bus.TakeoverRecord{Role: role, Previous: previous, ClaimedAt: time.Now().UnixMilli(), Next: ack.Sequence}
	if err := client.WriteTakeoverRecord(ctx, bus.TakeoverSubject(role, previous, id.New()), record); err != nil {
		t.Fatalf("write the takeover record: %v", err)
	}

	cfg := harness.config
	cfg.clock = newHeldBounds()
	var (
		mu     sync.Mutex
		handed []string
	)
	cfg.forwardRole = inlineForward(func(_ string, forwarded contracts.Envelope, _ string, _ time.Duration) error {
		mu.Lock()
		defer mu.Unlock()
		handed = append(handed, forwarded.DedupeKey)
		return nil
	})
	// The hold is armed from the consumer-grant answer, which the handover asks right before its
	// read of the records (passRecords), so no STREAM.INFO the main client's keeper or subject
	// refresh sent earlier is the one held.
	held := make(chan *testnats.HeldReplies, 1)
	arm := sync.OnceFunc(func() { held <- hold.Hold("$JS.API.STREAM.INFO." + bus.Stream) })
	granted := cfg.consumerGrant
	cfg.consumerGrant = answeredBy(func(ctx context.Context) (bool, error) {
		holds, err := granted.holds(ctx)
		arm()
		return holds, err
	})

	ended := make(chan struct{})
	go func() {
		defer close(ended)
		runTakenRoleDrain(ctx, cfg, role)
	}()
	replies := testwait.Receive(t, "the handover to ask the consumer-grant answer before its read of the takeover records", held)
	testwait.Receive(t, "the hold to withhold the reply to the handover's read of the takeover records", replies.Withheld())
	if release, free := cfg.roleKeepDrains.tryHold(role); free {
		release()
		t.Fatal("control: the role's guard was free while the handover read the takeover records under it")
	}
	hold.Cut()
	requireGuardLetGoWhileDown(t, cfg.roleKeepDrains, client, role, ended)
	hold.Restore()
	testwait.Receive(t, "the handover to return once the connection was back", ended)
	mu.Lock()
	defer mu.Unlock()
	for _, key := range []string{kept.DedupeKey, takenFrameDedupeKey(taken.DedupeKey, ack.Sequence)} {
		if forwarded := roleForwardDedupePrefix + key; !slices.Contains(handed, forwarded) {
			t.Fatalf("the handover forwarded %v once the connection was back, want %s among them: the records read again and the lane handed over", handed, forwarded)
		}
	}
}
