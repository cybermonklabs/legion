package bus

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	capturedServerVersion = "2.15.1"
	capturedServer        = "nats-server v" + capturedServerVersion
)

const bindingFixtureFile = "binding-consumer-info-v" + capturedServerVersion + ".json"

const (
	replyBeforeFirstDelivery = "session consumer before its first delivery"
	replyAfterDelivery       = "session consumer after its first delivery"
	replyBeforeRecreation    = "session consumer before its recreation"
	replyPushBound           = "push durable while a subscription is bound"
	replyDeletedDurable      = "push durable once deleted"
	replyStreamAfterDelete   = "stream info after the durable's delete"
)

type capturedReply struct {
	Name    string          `json:"name"`
	Subject string          `json:"subject"`
	Reply   json.RawMessage `json:"reply"`
}

type bindingFixture struct {
	Capture string          `json:"capture"`
	Server  string          `json:"server"`
	Replies []capturedReply `json:"replies"`
}

type bindingReplies struct {
	conn    *nats.Conn
	replies []capturedReply
}

func (b *bindingReplies) take(t *testing.T, name, subject string) json.RawMessage {
	t.Helper()
	if !*captureFixtures {
		return nil
	}
	reply, err := b.conn.RequestWithContext(rowWait(t), subject, nil)
	if err != nil {
		t.Fatalf("capture %s from %s: %v", name, subject, err)
	}
	answer := json.RawMessage(append([]byte(nil), reply.Data...))
	b.replies = append(b.replies, capturedReply{Name: name, Subject: subject, Reply: answer})
	return answer
}

func (b *bindingReplies) write(t *testing.T) {
	t.Helper()
	if !*captureFixtures {
		return
	}
	writeFixture(t, b.conn, bindingFixtureFile, bindingFixture{
		Capture: "go test -count=1 -run '^TestEveryStartReportsTheStreamsLastSequenceAndTheConsumersPriorDelivery$' ./internal/bus/ -capture",
		Server:  capturedServer,
		Replies: b.replies,
	})
}

func writeFixture(t *testing.T, conn *nats.Conn, name string, fixture any) {
	t.Helper()
	if version := conn.ConnectedServerVersion(); version != capturedServerVersion {
		t.Fatalf("the server answering is nats-server %q, want %s, the version %s names", version, capturedServerVersion, name)
	}
	data, err := json.MarshalIndent(fixture, "", "  ")
	if err != nil {
		t.Fatalf("encode %s: %v", name, err)
	}
	if err := os.WriteFile(filepath.Join("testdata", name), append(data, '\n'), 0o644); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
	t.Logf("wrote testdata/%s", name)
}

func lastSeqRead(t *testing.T, owner *Client) uint64 {
	t.Helper()
	info, err := owner.JS().StreamInfo(Stream, nats.Context(rowWait(t)))
	if err != nil {
		t.Fatalf("read the stream's info: %v", err)
	}
	return info.State.LastSeq
}

func streamReadsUnder(t *testing.T, consumers *SessionConsumers, uri, prefix string) func() int {
	t.Helper()
	watcher, err := nats.Connect(uri, nats.Name("stream-read-watcher"))
	if err != nil {
		t.Fatalf("connect the watcher: %v", err)
	}
	t.Cleanup(watcher.Close)
	reads, err := watcher.SubscribeSync(streamInfoSubject)
	if err != nil {
		t.Fatalf("subscribe to %s: %v", streamInfoSubject, err)
	}
	marker := nats.NewInbox()
	markers := make(chan *nats.Msg, 1)
	if _, err := watcher.ChanSubscribe(marker, markers); err != nil {
		t.Fatalf("subscribe to the count's marker %s: %v", marker, err)
	}
	if err := watcher.Flush(); err != nil {
		t.Fatalf("flush the watcher's subscriptions: %v", err)
	}
	return func() int {
		t.Helper()
		conn := consumers.client.ConnectedConn()
		if conn == nil {
			t.Fatal("the session consumers hold no connection to send the count's marker on")
		}
		if err := conn.Publish(marker, nil); err != nil {
			t.Fatalf("send the count's marker on the session consumers' connection: %v", err)
		}
		testwait.Receive(t, "the count's marker, sent on the session consumers' connection, at the watcher", markers)
		pending, _, err := reads.Pending()
		if err != nil {
			t.Fatalf("count the reads: %v", err)
		}
		counted := 0
		for range pending {
			read, err := reads.NextMsg(time.Second)
			if err != nil {
				t.Fatalf("take a counted read: %v", err)
			}
			if strings.HasPrefix(read.Reply, prefix+".") {
				counted++
			}
		}
		return counted
	}
}

func differ[T SessionConsumerStart | SessionConsumerDelete](got, want T) bool {
	for _, answer := range []*T{&got, &want} {
		reflect.ValueOf(answer).Elem().FieldByName("Steps").SetZero()
	}
	return !reflect.DeepEqual(got, want)
}

func requirePrior(t *testing.T, start SessionConsumerStart, before *jetstream.ConsumerInfo, delivered, sent uint64) {
	t.Helper()
	if before.Delivered.Stream != delivered || before.Delivered.Consumer != sent || before.Created.IsZero() {
		t.Fatalf("the consumer before the call reports delivery up to %d, %d deliveries and creation at %s; want %d and %d, its case's own, and a creation time",
			before.Delivered.Stream, before.Delivered.Consumer, before.Created, delivered, sent)
	}
	if start.PriorDelivered != before.Delivered.Stream || !start.PriorCreated.Equal(before.Created) || start.PriorSent != before.Delivered.Consumer {
		t.Errorf("the start reports the prior consumer as delivered to %d, created at %s and %d deliveries; want %d, %s and %d, the consumer's info before the call",
			start.PriorDelivered, start.PriorCreated, start.PriorSent, before.Delivered.Stream, before.Created, before.Delivered.Consumer)
	}
	if at := start.Position; !at.Created.Equal(before.Created) || at.StreamID != start.StreamID || at.Start != before.Config.OptStartSeq || at.Stream != delivered || at.Consumer != sent || at.At.Before(before.TimeStamp) {
		t.Errorf("the start's position is %+v, want the prior consumer's: begun at %d, delivered to %d by %d deliveries, at a time from %s on", at, before.Config.OptStartSeq, delivered, sent, before.TimeStamp)
	}
}

func withoutPosition(start SessionConsumerStart) SessionConsumerStart {
	start.Position, start.readFloor = SessionPosition{}, 0
	return start
}

func requireNoPrior(t *testing.T, start SessionConsumerStart) {
	t.Helper()
	if start.PriorDelivered != 0 || !start.PriorCreated.IsZero() || start.PriorSent != 0 {
		t.Errorf("the start of a consumer the call found missing reports the prior consumer as delivered to %d, created at %s and %d deliveries; want zero in each",
			start.PriorDelivered, start.PriorCreated, start.PriorSent)
	}
}

func requireConsumerCreated(t *testing.T, consumers *SessionConsumers, session string, start SessionConsumerStart, found bool) {
	t.Helper()
	after := consumerInfo(t, consumers, session)
	if after.Created.IsZero() || !start.CreatedAt.Equal(after.Created) {
		t.Errorf("the start names the consumer it left standing as created at %s, want %s, as the consumer's info after the call reports it",
			start.CreatedAt, after.Created)
	}
	if same := start.CreatedAt.Equal(start.PriorCreated); same != found {
		t.Errorf("the start names the consumer it left standing as created at %s and its prior consumer at %s; want them the same consumer %t",
			start.CreatedAt, start.PriorCreated, found)
	}
}

// Every path that starts a session's consumer reports the stream's last sequence as the read that
// settled the start read it (LastSeq), the consumer it found, as that consumer's info reported
// it before the call, or, where the call had messages put back, as its last update answered
// (PriorDelivered, PriorCreated, PriorSent),
// and the consumer it left standing (CreatedAt), as that consumer's info reports it after
// the call: the one it found where it kept or updated it, and a consumer created at another time
// where it created one again.
// The paths are a restart that recreates a consumer with a delivery awaiting an ack
// (RestartAtFloor's create after its delete), a restart that keeps it (keepAtFloor), the relay's
// keep of a listed consumer (KeepListed), an Ensure that creates a missing consumer and a restart
// that creates one at the start a failed restart left pending (create, with no consumer before
// it), and an Ensure that updates the consumer it finds (ensure).
//
// Each start a relay runs from checks LastSeq against a stream info the stream's owner reads
// itself, after the call and with nothing stored between. The prior fields come from the info
// the case reads just before the call, which nothing changes before the call reads its own: every
// pull has stopped, every delivery the case makes is in it, and the consumers' ack wait is past
// the test binary's deadline (pastTheDeadline), so nothing is delivered again. Each case also
// requires the delivery counts its own deliveries give. A call that found no consumer reports zero
// in every prior field. The Ensure that updates a consumer in place reads no stream: it reports a
// LastSeq of 0, and a watcher of the stream's info subject counts no stream read from its
// connection during the call (streamReadsUnder).
//
// With -capture the recreation case also writes bindingFixtureFile: the recreated consumer's
// CONSUMER.INFO answers before its first delivery, after it and just before the restart, then,
// on a push durable of the stream created as the listener creates its own (DeliverSubject an
// inbox, deliver policy new, explicit acks), its answer while a subscription holds its deliver
// subject, its answer once it is deleted, which carries no "ts", and the stream's info read after.
func TestEveryStartReportsTheStreamsLastSequenceAndTheConsumersPriorDelivery(t *testing.T) {
	t.Parallel()

	t.Run("a restart that recreates the consumer", func(t *testing.T) {
		t.Parallel()
		owner, consumers := sessionConsumersOnStream(t)
		ctx := context.Background()
		const session = "ses_start_recreated"
		agent := contracts.LegacyAgentSubject(session)
		name, _ := SessionConsumerName(session)
		capture := &bindingReplies{conn: owner.Connection()}
		publishStored(t, owner, contracts.LegacyAgentSubject("ses_start_recreated_bystander"), "before the consumer")
		if _, err := consumers.Ensure(ctx, session, []string{agent}, 0); err != nil {
			t.Fatalf("ensure: %v", err)
		}
		capture.take(t, replyBeforeFirstDelivery, consumerAPI("INFO", name))
		held := publishStored(t, owner, agent, "held")
		pull := pullSession(t, consumers, session, PullRequeued(2))
		if msg := next(t, pull); msg.StreamSeq != held {
			t.Fatalf("first message = %d, want %d", msg.StreamSeq, held)
		}
		waitForAckPending(t, consumers, session, 1)
		capture.take(t, replyAfterDelivery, consumerAPI("INFO", name))
		waitForStoredState(t, owner, session)
		before := consumerInfo(t, consumers, session)
		capture.take(t, replyBeforeRecreation, consumerAPI("INFO", name))

		start, err := consumers.RestartAtFloor(ctx, session, []string{agent})
		if err != nil {
			t.Fatalf("restart at floor: %v", err)
		}
		if !start.Created || !start.Redeliver || start.StartSeq != held {
			t.Fatalf("RestartAtFloor with a delivery awaiting an ack while a pull request waits = %+v, want the consumer created again at %d to deliver it again", start, held)
		}
		if read := lastSeqRead(t, owner) - 1; start.LastSeq != read {
			t.Errorf("the recreated consumer's start reports the stream's last sequence as %d, want %d, the one before the resume record that the restart put back", start.LastSeq, read)
		}
		requirePrior(t, start, before, held, 1)
		if after := consumerInfo(t, consumers, session); after.Created.Equal(start.PriorCreated) {
			t.Errorf("the consumer after the restart was created at %s, the prior consumer's time: the restart did not create it again", after.Created)
		}
		requireConsumerCreated(t, consumers, session, start, false)

		if *captureFixtures {
			captureDurableBinding(t, owner, capture)
			capture.write(t)
		}
	})

	t.Run("a restart that keeps the consumer", func(t *testing.T) {
		t.Parallel()
		owner, consumers := sessionConsumersOnStream(t)
		ctx := context.Background()
		const session = "ses_start_kept"
		agent := contracts.LegacyAgentSubject(session)
		if _, err := consumers.Ensure(ctx, session, []string{agent}, 0); err != nil {
			t.Fatalf("ensure: %v", err)
		}
		written := publishStored(t, owner, agent, "written")
		pull := pullSession(t, consumers, session)
		if msg := next(t, pull); msg.StreamSeq != written {
			t.Fatalf("first message = %d, want %d", msg.StreamSeq, written)
		} else if err := msg.Ack(); err != nil {
			t.Fatalf("ack: %v", err)
		}
		pull.Stop()
		waitForAckFloor(t, consumers, session, written)
		before := consumerInfo(t, consumers, session)

		start, err := consumers.RestartAtFloor(ctx, session, []string{agent})
		if err != nil {
			t.Fatalf("restart at floor: %v", err)
		}
		if start.Created || start.StartSeq != written+1 {
			t.Fatalf("RestartAtFloor with nothing awaiting an ack = %+v, want the consumer kept at %d", start, written+1)
		}
		if last := lastSeqRead(t, owner); start.LastSeq != last {
			t.Errorf("the kept consumer's start reports the stream's last sequence as %d, want %d, the stream's own", start.LastSeq, last)
		}
		requirePrior(t, start, before, written, 1)
		requireConsumerCreated(t, consumers, session, start, true)
	})

	t.Run("the relay's keep of a listed consumer", func(t *testing.T) {
		t.Parallel()
		owner, consumers := sessionConsumersOnStream(t)
		ctx := context.Background()
		const session = "ses_start_listed"
		agent := contracts.LegacyAgentSubject(session)
		if _, err := consumers.Ensure(ctx, session, []string{agent}, 0); err != nil {
			t.Fatalf("ensure: %v", err)
		}
		written := publishStored(t, owner, agent, "written")
		pull := pullSession(t, consumers, session)
		if msg := next(t, pull); msg.StreamSeq != written {
			t.Fatalf("first message = %d, want %d", msg.StreamSeq, written)
		} else if err := msg.Ack(); err != nil {
			t.Fatalf("ack: %v", err)
		}
		pull.Stop()
		waitForAckFloor(t, consumers, session, written)
		publishStored(t, owner, contracts.LegacyAgentSubject("ses_start_listed_other"), "another session's")
		listed, complete, err := consumers.ListSessionConsumers(ctx)
		if err != nil || !complete {
			t.Fatalf("list: complete=%t, err=%v", complete, err)
		}
		if listed[session] == nil {
			t.Fatalf("the list holds no consumer for %s", session)
		}

		start, kept, err := consumers.KeepListed(ctx, session, []string{agent}, listed[session])
		if err != nil || !kept {
			t.Fatalf("KeepListed of an acked consumer = %+v, %t, %v; want it kept", start, kept, err)
		}
		last := lastSeqRead(t, owner)
		if start.LastSeq != last {
			t.Errorf("the listed consumer's start reports the stream's last sequence as %d, want %d, the stream's own", start.LastSeq, last)
		}
		if last == written {
			t.Fatalf("the stream's last sequence is the listed consumer's last delivery %d: the other session's message was not stored after it", written)
		}
		requirePrior(t, start, listed[session], written, 1)
		requireConsumerCreated(t, consumers, session, start, true)
	})

	t.Run("an Ensure that creates a missing consumer", func(t *testing.T) {
		t.Parallel()
		owner, consumers := sessionConsumersOnStream(t)
		const session = "ses_start_missing"
		for range 2 {
			publishStored(t, owner, contracts.LegacyAgentSubject("ses_start_missing_bystander"), "before the consumer")
		}
		start, err := consumers.Ensure(context.Background(), session, []string{contracts.LegacyAgentSubject(session)}, 0)
		if err != nil {
			t.Fatalf("ensure: %v", err)
		}
		last := lastSeqRead(t, owner)
		if !start.Created || start.StartSeq != last+1 {
			t.Fatalf("Ensure of a missing consumer = %+v, want it created at %d, the sequence after the stream's last", start, last+1)
		}
		if start.LastSeq != last {
			t.Errorf("the created consumer's start reports the stream's last sequence as %d, want %d, the stream's own", start.LastSeq, last)
		}
		requireNoPrior(t, start)
		requireConsumerCreated(t, consumers, session, start, false)
	})

	t.Run("a restart that creates the consumer at its pending start", func(t *testing.T) {
		t.Parallel()
		owner, consumers := sessionConsumersOnStream(t)
		ctx := context.Background()
		const session = "ses_start_pending"
		agent := contracts.LegacyAgentSubject(session)
		if _, err := consumers.Ensure(ctx, session, []string{agent}, 0); err != nil {
			t.Fatalf("ensure: %v", err)
		}
		held := publishStored(t, owner, agent, "held")
		pull := pullSession(t, consumers, session, PullRequeued(2))
		if msg := next(t, pull); msg.StreamSeq != held {
			t.Fatalf("first message = %d, want %d", msg.StreamSeq, held)
		}
		waitForAckPending(t, consumers, session, 1)
		waitForStoredState(t, owner, session)
		consumers.SetCreateFault(func(string) error { return errors.New("the create faulted") })
		_, err := consumers.RestartAtFloor(ctx, session, []string{agent})
		consumers.SetCreateFault(nil)
		if err == nil {
			t.Fatal("RestartAtFloor whose create faulted reported no error")
		}
		if _, err := consumers.Info(ctx, session); !errors.Is(err, ErrSessionConsumerNotFound) {
			t.Fatalf("the consumer's info after the faulted restart = %v, want it deleted", err)
		}
		publishStored(t, owner, contracts.LegacyAgentSubject("ses_start_pending_other"), "stored while it was missing")

		start, err := consumers.RestartAtFloor(ctx, session, []string{agent})
		if err != nil {
			t.Fatalf("restart at the pending start: %v", err)
		}
		if !start.Created || start.StartSeq != held || start.Redeliver {
			t.Fatalf("RestartAtFloor of a consumer missing at a pending start = %+v, want it created at %d, reporting no recreation", start, held)
		}
		if read := lastSeqRead(t, owner) - 1; start.LastSeq != read {
			t.Errorf("the consumer created at its pending start reports the stream's last sequence as %d, want %d, the one before the resume record that the restart put back", start.LastSeq, read)
		}
		requireNoPrior(t, start)
		requireConsumerCreated(t, consumers, session, start, false)
	})

	t.Run("an Ensure that updates the consumer it finds", func(t *testing.T) {
		t.Parallel()
		uri := testnats.URL(t)
		owner, err := ConnectOwningStream([]string{uri}, answered(t)...)
		if err != nil {
			t.Fatalf("connect the stream's owner: %v", err)
		}
		t.Cleanup(func() { closeClient(t, owner) })
		const prefix = "_INBOX_START_UPDATED"
		consumers, err := ConnectSessionConsumers([]string{uri}, 0, nil, answered(t, WithInboxPrefix(prefix))...)
		if err != nil {
			t.Fatalf("connect session consumers: %v", err)
		}
		t.Cleanup(consumers.Close)
		consumers.ackWait = pastTheDeadline(t)
		ctx := context.Background()
		const session = "ses_start_updated"
		agent := contracts.LegacyAgentSubject(session)
		if _, err := consumers.Ensure(ctx, session, []string{agent}, 0); err != nil {
			t.Fatalf("ensure: %v", err)
		}
		written := publishStored(t, owner, agent, "written")
		pull := pullSession(t, consumers, session)
		if msg := next(t, pull); msg.StreamSeq != written {
			t.Fatalf("first message = %d, want %d", msg.StreamSeq, written)
		} else if err := msg.Ack(); err != nil {
			t.Fatalf("ack: %v", err)
		}
		pull.Stop()
		waitForAckFloor(t, consumers, session, written)
		before := consumerInfo(t, consumers, session)
		reads := streamReadsUnder(t, consumers, uri, prefix)
		reads()

		start, err := consumers.Ensure(ctx, session, []string{agent, "notifications.github.o.r.>"}, 0)
		if err != nil {
			t.Fatalf("ensure with a new filter: %v", err)
		}
		if start.Created || !start.Updated {
			t.Fatalf("Ensure with a new filter of the consumer it finds = %+v, want it updated in place", start)
		}
		if start.LastSeq != 0 {
			t.Errorf("the updated consumer's start reports the stream's last sequence as %d, want 0: the update reads no stream", start.LastSeq)
		}
		if sent := reads(); sent != 0 {
			t.Errorf("the Ensure that updated the consumer sent %d stream reads, want none", sent)
		}
		requirePrior(t, start, before, written, 1)
		requireConsumerCreated(t, consumers, session, start, true)
	})
}

func captureDurableBinding(t *testing.T, owner *Client, capture *bindingReplies) {
	t.Helper()
	conn := owner.Connection()
	durable := ListenerDurable("capture")
	deliver := conn.NewInbox()
	if _, err := owner.JS().AddConsumer(Stream, &nats.ConsumerConfig{
		Durable:        durable,
		DeliverSubject: deliver,
		DeliverPolicy:  nats.DeliverNewPolicy,
		AckPolicy:      nats.AckExplicitPolicy,
	}, nats.Context(rowWait(t))); err != nil {
		t.Fatalf("create the push durable %s: %v", durable, err)
	}
	sub, err := conn.SubscribeSync(deliver)
	if err != nil {
		t.Fatalf("subscribe the deliver subject of %s: %v", durable, err)
	}
	if err := conn.FlushWithContext(rowWait(t)); err != nil {
		t.Fatalf("flush the subscription of %s: %v", durable, err)
	}
	taken := len(capture.replies)
	testwait.Until(t, "the push durable "+durable+" reported bound to its subscription", func() (string, bool) {
		capture.replies = capture.replies[:taken]
		var bound struct {
			PushBound bool `json:"push_bound"`
		}
		answer := capture.take(t, replyPushBound, consumerAPI("INFO", durable))
		if err := json.Unmarshal(answer, &bound); err != nil {
			t.Fatalf("decode the push durable's info %s: %v", answer, err)
		}
		return string(answer), bound.PushBound
	})
	if err := sub.Unsubscribe(); err != nil {
		t.Fatalf("unsubscribe the deliver subject of %s: %v", durable, err)
	}
	if err := owner.JS().DeleteConsumer(Stream, durable, nats.Context(rowWait(t))); err != nil {
		t.Fatalf("delete the push durable %s: %v", durable, err)
	}
	capture.take(t, replyDeletedDurable, consumerAPI("INFO", durable))
	capture.take(t, replyStreamAfterDelete, streamInfoSubject)
}
