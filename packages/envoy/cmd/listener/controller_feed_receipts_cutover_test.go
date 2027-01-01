package main

import (
	"fmt"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	dispatchstore "github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/topology"
)

func startControllerFeedTakeoverWithoutReceipts(t *testing.T, configureRelay ...func(*sessionRelays)) (*relayRig, *dispatchstore.Store, *events.Broker, *sessionStandIn) {
	t.Helper()
	database := migratedDispatchDatabase(t)
	broker := events.NewBroker()
	rig := newRelayRigPatient(t, configureRelay...)
	previous := startSessionStandIn(t, rig.url, custodyFeedPrevious, nil)
	registerThrough(t, subscribeHandler(rig.deps, "test-machine", logging.New("test")), custodyFeedPrevious, "previous-custody-controller")
	grantRoleClaim(t, roleSetHandler(rig.deps, "test-machine", logging.New("test")), custodyFeedPrevious, custodyFeedRole, "previous-custody-controller", false)
	awaitKeptHandoversIdle(t, rig.deps.delivery, custodyFeedRole)
	outboxRoleIssue(t, database, "TT-1", custodyFeedRole)
	return rig, database, broker, previous
}

func provisionControllerFeedReceipts(t *testing.T, client *bus.Client) {
	t.Helper()
	if _, err := client.JS().AddStream(&natsgo.StreamConfig{
		Name: topology.ControllerFeedReceiptsStream, Subjects: []string{topology.ControllerFeedReceiptSubjects},
		MaxMsgsPerSubject: 1, Storage: natsgo.FileStorage, Replicas: 1,
	}); err != nil {
		t.Fatalf("provision the controller feed receipt stream: %v", err)
	}
}

// TestAControllerFeedTakenBeforeReceiptsExistReachesNoSuccessorAfterThem pins cutover
// properties 1 and 2 from the delivery gate (G1) to the receipt step (G2) through the listener and
// two Dispatch workers. Before G2 the controller's host writes no receipt, so its listener settles
// a feed the host finished with a plain done. Once the receipt stream exists and a successor takes
// the role, that feed must not reach the successor, while a feed the predecessor never finished
// reaches it exactly once, and so does a feed written after G2.
func TestAControllerFeedTakenBeforeReceiptsExistReachesNoSuccessorAfterThem(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	rig, database, broker, previous := startControllerFeedTakeoverWithoutReceipts(t)
	client := rig.harness.client
	stop := runOutboxWithRoleWake(t, rig.harness, database, broker, client, nil, true)
	takenEvent := addControllerFeedForTakeover(t, database, broker, "Taken before receipts")
	taken := controllerTakeoverFrame(t, previous, takenEvent)
	previous.reply(taken, bus.RelayReplyReceived)
	previous.reply(taken, bus.RelayReplyDone)
	unreadEvent := addControllerFeedForTakeover(t, database, broker, "Unread before receipts")
	unread := controllerTakeoverFrame(t, previous, unreadEvent)
	previous.reply(unread, bus.RelayReplyReceived)
	if unread.seq <= taken.seq {
		t.Fatalf("unread feed sequence %d did not follow taken feed sequence %d", unread.seq, taken.seq)
	}
	testwait.Eventually(t, fmt.Sprintf("the predecessor's consumer to settle %d and keep %d pending", taken.seq, unread.seq), func() bool {
		info, err := rig.consumers.Info(ctx, custodyFeedPrevious)
		if err != nil {
			t.Fatalf("read the predecessor's consumer: %v", err)
		}
		return info.Delivered.Stream == unread.seq && info.NumAckPending == 1 && info.AckFloor.Stream >= taken.seq && info.AckFloor.Stream < unread.seq
	})
	testwait.Eventually(t, "the first Dispatch worker to record both publications", func() bool {
		return publishedEventAt(t, database, takenEvent.ID) != nil && publishedEventAt(t, database, unreadEvent.ID) != nil
	})
	stop()

	provisionControllerFeedReceipts(t, client)
	claimControllerFeedSuccessor(t, rig)
	subject := contracts.LegacyAgentSubject(custodyFeedSuccessor)
	testwait.Eventually(t, "the takeover to hand the unread feed to the successor", func() bool {
		return copiesOf(storedEnvelopes(t, client, subject), unread.item.EventID) > 0
	})
	testwait.Eventually(t, "the takeover record to be finished", func() bool {
		records, err := client.TakeoverRecords(ctx, custodyFeedRole)
		if err != nil || len(records) != 1 {
			t.Fatalf("takeover records = %+v (%v), want one", records, err)
		}
		if records[0].Record.Finished {
			return true
		}
		finished := records[0].Record
		finished.Finished = true
		_, err = client.WriteTakeoverRecordAt(ctx, records[0], finished)
		return err == nil
	})
	if _, err := database.Pool.Exec(ctx, `update outbox_controller_feeds set check_at = to_timestamp(1)`); err != nil {
		t.Fatalf("make every feed's custody due for the successor's worker: %v", err)
	}
	runOutbox(t, rig.harness, database, broker)
	marker := addControllerFeedForTakeover(t, database, broker, "Written once receipts exist")
	markerKey := fmt.Sprintf("dispatch-%d", marker.ID)
	testwait.Eventually(t, "the successor's worker to deliver the later feed and check its custody", func() bool {
		if copiesOf(storedEnvelopes(t, client, subject), markerKey) == 0 {
			return false
		}
		var checked bool
		if err := database.Pool.QueryRow(ctx, `select coalesce(bool_or(check_at > now()), false) from outbox_controller_feeds where event_id = $1`, marker.ID).Scan(&checked); err != nil {
			t.Fatalf("read the custody of feed %d: %v", marker.ID, err)
		}
		return checked
	})
	copies := storedEnvelopes(t, client, subject)
	if a, b, c := copiesOf(copies, taken.item.EventID), copiesOf(copies, unread.item.EventID), copiesOf(copies, markerKey); a != 0 || b != 1 || c != 1 {
		t.Fatalf("successor has %d copies of %s (taken before receipts), %d of %s (unread before receipts) and %d of %s (written after), want zero, one and one",
			a, taken.item.EventID, b, unread.item.EventID, c, markerKey)
	}
}

// TestAControllerFeedWhoseReceiptCannotBeStoredIsOfferedAgainUntilItIs pins cutover property 4 on
// the listener: when the controller accepts a feed and the listener cannot store its receipt, as
// before the receipt stream exists, the listener gives the copy back to the consumer rather than
// settling it, and the controller's acceptance of the copy offered again once the stream exists
// stores the receipt and settles the copy, with one stored copy throughout.
func TestAControllerFeedWhoseReceiptCannotBeStoredIsOfferedAgainUntilItIs(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	rig, database, broker, previous := startControllerFeedTakeoverWithoutReceipts(t, func(relays *sessionRelays) {
		relays.nakDelay = 20 * time.Millisecond
	})
	client := rig.harness.client
	stop := runOutboxWithRoleWake(t, rig.harness, database, broker, client, nil, true)
	defer stop()
	event := addControllerFeedForTakeover(t, database, broker, "Accepted before its receipt could be stored")
	first := controllerTakeoverFrame(t, previous, event)
	if got := first.msg.Header.Get(bus.ControllerFeedReceiptHeader); got != "1" {
		t.Fatalf("controller feed at %d advertises receipt version %q, want 1", first.seq, got)
	}
	id, ok := bus.ControllerFeedOf(first.item)
	if !ok {
		t.Fatalf("the relayed frame is no controller feed: %+v", first.item)
	}
	previous.reply(first, bus.RelayReplyReceived)
	previous.reply(first, bus.ControllerFeedAcceptedReply)
	previous.reply(first, bus.RelayReplyDone)
	again := controllerTakeoverFrame(t, previous, event)
	if again.seq != first.seq {
		t.Fatalf("the feed offered again is at %d, want the unsettled copy at %d", again.seq, first.seq)
	}
	info, err := rig.consumers.Info(ctx, custodyFeedPrevious)
	if err != nil || info.AckFloor.Stream >= first.seq {
		t.Fatalf("controller's consumer = %+v (%v), want the copy at %d unsettled while its receipt cannot be stored", info, err, first.seq)
	}

	provisionControllerFeedReceipts(t, client)
	previous.reply(again, bus.RelayReplyReceived)
	previous.reply(again, bus.ControllerFeedAcceptedReply)
	previous.reply(again, bus.RelayReplyDone)
	awaitAcked(t, rig.consumers, custodyFeedPrevious, first.seq)
	receipt, when, err := client.ReadControllerFeedReceipt(ctx, id)
	if err != nil || when.IsZero() || receipt.Recipient != custodyFeedPrevious || receipt.Sequence != first.seq {
		t.Fatalf("receipt of %s = %+v at %s (%v), want %s at %d", first.item.EventID, receipt, when, err, custodyFeedPrevious, first.seq)
	}
	if n := copiesOf(storedEnvelopes(t, client, contracts.LegacyAgentSubject(custodyFeedPrevious)), first.item.EventID); n != 1 {
		t.Fatalf("the controller's subject stores %d copies of %s, want one", n, first.item.EventID)
	}
}
