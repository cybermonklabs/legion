package bus

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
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
		Capture: "go test -tags testhooks -count=1 -run '^TestEveryStartReportsTheStreamsLastSequenceAndTheConsumersPriorDelivery$' ./internal/bus/ -capture",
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
	start.Position = SessionPosition{}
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
