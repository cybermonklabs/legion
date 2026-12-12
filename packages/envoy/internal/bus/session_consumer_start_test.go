package bus

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// capturedServerVersion is the nats-server the fixtures below were captured from, the module's
// (go.mod), which each fixture's name carries, and capturedServer how each fixture names it.
const (
	capturedServerVersion = "2.15.1"
	capturedServer        = "nats-server v" + capturedServerVersion
)

// bindingFixtureFile holds the CONSUMER.INFO and STREAM.INFO answers a -capture run of
// TestEveryStartReportsTheStreamsLastSequenceAndTheConsumersPriorDelivery writes, which
// TestTheDurableJudgmentUsesTheReplyTimestamp reads.
const bindingFixtureFile = "binding-consumer-info-v" + capturedServerVersion + ".json"

// The names of the answers bindingFixtureFile holds, in the order the capture takes them: the
// recreated session consumer's info before its first delivery, after it, and just before the
// restart that creates it again; a push durable's info while a subscription is bound to its deliver
// subject, and once that durable is deleted, which the server answers not found; and the stream's
// info read after that.
const (
	replyBeforeFirstDelivery = "session consumer before its first delivery"
	replyAfterDelivery       = "session consumer after its first delivery"
	replyBeforeRecreation    = "session consumer before its recreation"
	replyPushBound           = "push durable while a subscription is bound"
	replyDeletedDurable      = "push durable once deleted"
	replyStreamAfterDelete   = "stream info after the durable's delete"
)

// capturedReply is one answer of the server, as a fixture keeps it: what it is, the subject the
// request was sent to, and the answer as the server sent it.
type capturedReply struct {
	Name    string          `json:"name"`
	Subject string          `json:"subject"`
	Reply   json.RawMessage `json:"reply"`
}

// bindingFixture is bindingFixtureFile: the command that captures it and the server it ran
// against, then the answers.
type bindingFixture struct {
	Capture string          `json:"capture"`
	Server  string          `json:"server"`
	Replies []capturedReply `json:"replies"`
}

// bindingReplies takes the answers bindingFixtureFile holds as the run reaches each, over conn,
// a connection of the stream's account, and writes them once the run has taken all of them. Only
// a -capture run sends anything: in any other run take and write do nothing.
type bindingReplies struct {
	conn    *nats.Conn
	replies []capturedReply
}

// take sends one request with no body to subject, as the listener's and the session consumers'
// reads do, and keeps the answer under name. It answers the answer's bytes, nil without -capture.
func (b *bindingReplies) take(t *testing.T, name, subject string) json.RawMessage {
	t.Helper()
	if !*captureFixtures {
		return nil
	}
	reply, err := b.conn.RequestWithContext(forgedWait(t), subject, nil)
	if err != nil {
		t.Fatalf("capture %s from %s: %v", name, subject, err)
	}
	answer := json.RawMessage(append([]byte(nil), reply.Data...))
	b.replies = append(b.replies, capturedReply{Name: name, Subject: subject, Reply: answer})
	return answer
}

// write writes the answers taken, under a header naming the command that takes them and the
// server that gave them, which must be the one the file's name says.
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

// writeFixture writes fixture as indented JSON to testdata/name, once conn's server is
// capturedServerVersion, the version name carries. The lint job holds every JSON file to Biome's
// layout, so a file written here is laid out before it is checked in, from the repository's root:
// bunx biome format --write packages/envoy/internal/bus/testdata/<name>, which changes its
// whitespace and nothing a decode reads.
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

// lastSeqRead is the stream's last sequence from a stream info of the stream's owner, a read of
// its own on another connection: the read a start's LastSeq is held to.
func lastSeqRead(t *testing.T, owner *Client) uint64 {
	t.Helper()
	info, err := owner.JS().StreamInfo(Stream, nats.Context(forgedWait(t)))
	if err != nil {
		t.Fatalf("read the stream's info: %v", err)
	}
	return info.State.LastSeq
}

// streamReadsUnder answers how many stream reads (streamInfoSubject) the connection of consumers
// sent since it last answered, read off a watcher of that subject: the reads whose reply subject
// is under prefix, the inbox prefix consumers was connected with (WithInboxPrefix), so a read the
// stream owner's keeper makes on a connection of its own is not counted. Each count first sends a
// marker on the connection of consumers and waits for it at the watcher, as streamInfoReads does,
// so every read that connection sent before the count is in it.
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

// requirePrior requires start to carry before, the consumer's info as the test read it just before
// the call, as its prior consumer, and that consumer to have made sent deliveries up to stream
// sequence delivered, the numbers the case's own deliveries give.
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
}

// requireNoPrior requires start to report no prior consumer: zero in each prior field.
func requireNoPrior(t *testing.T, start SessionConsumerStart) {
	t.Helper()
	if start.PriorDelivered != 0 || !start.PriorCreated.IsZero() || start.PriorSent != 0 {
		t.Errorf("the start of a consumer the call found missing reports the prior consumer as delivered to %d, created at %s and %d deliveries; want zero in each",
			start.PriorDelivered, start.PriorCreated, start.PriorSent)
	}
}

// requireConsumerCreated requires start to name the consumer the call left standing
// (ConsumerCreated) as that consumer's info, read after the call, reports it, and to tell it from
// its prior consumer (PriorCreated) as the call did: the same consumer where the call kept or
// updated the one it found (found), and another where it created one, again or for the first time.
func requireConsumerCreated(t *testing.T, consumers *SessionConsumers, session string, start SessionConsumerStart, found bool) {
	t.Helper()
	after := consumerInfo(t, consumers, session)
	if after.Created.IsZero() || !start.ConsumerCreated.Equal(after.Created) {
		t.Errorf("the start names the consumer it left standing as created at %s, want %s, as the consumer's info after the call reports it",
			start.ConsumerCreated, after.Created)
	}
	if same := start.ConsumerCreated.Equal(start.PriorCreated); same != found {
		t.Errorf("the start names the consumer it left standing as created at %s and its prior consumer at %s; want them the same consumer %t",
			start.ConsumerCreated, start.PriorCreated, found)
	}
}

// Every path that starts a session's consumer reports the stream's last sequence as the read that
// settled the start read it (LastSeq), the consumer it found, as that consumer's info reported
// it before the call kept, updated or created it again (PriorDelivered, PriorCreated, PriorSent),
// and the consumer it left standing (ConsumerCreated), as that consumer's info reports it after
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
		pull := pullSession(t, consumers, session)
		if msg := next(t, pull); msg.StreamSeq != held {
			t.Fatalf("first message = %d, want %d", msg.StreamSeq, held)
		}
		pull.Stop()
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
			t.Fatalf("RestartAtFloor with a delivery awaiting an ack = %+v, want the consumer created again at %d to deliver it again", start, held)
		}
		if last := lastSeqRead(t, owner); start.LastSeq != last {
			t.Errorf("the recreated consumer's start reports the stream's last sequence as %d, want %d, the stream's own", start.LastSeq, last)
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
		// Another session's message moves the stream's end past the listed consumer's last
		// delivery, so the two numbers the start reports differ.
		publishStored(t, owner, contracts.LegacyAgentSubject("ses_start_listed_other"), "another session's")
		listed, err := consumers.ListSessionConsumers(ctx)
		if err != nil {
			t.Fatalf("list: %v", err)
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
		pull := pullSession(t, consumers, session)
		if msg := next(t, pull); msg.StreamSeq != held {
			t.Fatalf("first message = %d, want %d", msg.StreamSeq, held)
		}
		pull.Stop()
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
		if last := lastSeqRead(t, owner); start.LastSeq != last {
			t.Errorf("the consumer created at its pending start reports the stream's last sequence as %d, want %d, the stream's own", start.LastSeq, last)
		}
		requireNoPrior(t, start)
		requireConsumerCreated(t, consumers, session, start, false)
	})

	t.Run("an Ensure that updates the consumer it finds", func(t *testing.T) {
		t.Parallel()
		// The session consumers of this case name their inboxes under a prefix of their own, so the
		// watcher tells their stream reads from the stream owner's (streamReadsUnder).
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

// captureDurableBinding takes the push durable's answers of bindingFixtureFile into capture, on
// the stream owner's connection: it creates the durable as the listener creates its own
// (cmd/listener startListenerSubscription), subscribes its deliver subject and waits for the
// server to report it bound, then unsubscribes, deletes it and reads its info and the stream's.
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
	}, nats.Context(forgedWait(t))); err != nil {
		t.Fatalf("create the push durable %s: %v", durable, err)
	}
	sub, err := conn.SubscribeSync(deliver)
	if err != nil {
		t.Fatalf("subscribe the deliver subject of %s: %v", durable, err)
	}
	if err := conn.FlushWithContext(forgedWait(t)); err != nil {
		t.Fatalf("flush the subscription of %s: %v", durable, err)
	}
	// The server marks the durable bound once it sees interest on its deliver subject, which it
	// learns after the subscription, so the answer is asked again until it says so; each answer
	// asked is kept, and the answers before the bound one are dropped from the fixture.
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
	if err := owner.JS().DeleteConsumer(Stream, durable, nats.Context(forgedWait(t))); err != nil {
		t.Fatalf("delete the push durable %s: %v", durable, err)
	}
	capture.take(t, replyDeletedDurable, consumerAPI("INFO", durable))
	capture.take(t, replyStreamAfterDelete, streamInfoSubject)
}
