package bus

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func readBindingFixture(t *testing.T) map[string]capturedReply {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", bindingFixtureFile))
	if err != nil {
		t.Fatalf("read the fixture: %v", err)
	}
	var fixture bindingFixture
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatalf("decode the fixture: %v", err)
	}
	replies := map[string]capturedReply{}
	for _, reply := range fixture.Replies {
		replies[reply.Name] = reply
	}
	for _, name := range []string{replyBeforeFirstDelivery, replyAfterDelivery, replyBeforeRecreation, replyPushBound, replyDeletedDurable, replyStreamAfterDelete} {
		if _, ok := replies[name]; !ok {
			t.Fatalf("the fixture holds no reply %q", name)
		}
	}
	return replies
}

func consumerOf(subject string) string {
	return subject[strings.LastIndexByte(subject, '.')+1:]
}

func stampOf(t *testing.T, answer json.RawMessage) (time.Time, bool) {
	t.Helper()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(answer, &fields); err != nil {
		t.Fatalf("decode the answer %s: %v", answer, err)
	}
	raw, ok := fields["ts"]
	if !ok {
		return time.Time{}, false
	}
	var stamp time.Time
	if err := json.Unmarshal(raw, &stamp); err != nil {
		t.Fatalf("decode the time %s of the answer: %v", raw, err)
	}
	return stamp, true
}

// The reads a durable's judgment takes its server time from answer the time of their own answer,
// on the answers nats-server v2.15.1 gave (bindingFixtureFile): ConsumerInfoWithTime answers the
// consumer's info with the "ts" of that CONSUMER.INFO answer, for a session consumer before its
// first delivery, after it and before its recreation, and for a push durable while a subscription
// is bound to it, each with the fields the judgment reads (created, delivered.consumer_seq,
// push_bound, config.deliver_subject); that time is its own, not the one of the stream info read
// after it (StreamInfoTime), which the capture took later and which differs. The answer for the
// deleted durable carries no "ts": ConsumerInfoWithTime answers nats.ErrConsumerNotFound with no
// time, and the stream info that follows supplies one.
//
// The answers are served by a responder of the test's own on a server with no JetStream, so
// nothing but the responder answers the API's subjects, and the client reads them as it reads a
// server's.
func TestTheDurableJudgmentUsesTheReplyTimestamp(t *testing.T) {
	t.Parallel()
	replies := readBindingFixture(t)
	stream := replies[replyStreamAfterDelete]
	streamStamp, ok := stampOf(t, stream.Reply)
	if !ok || streamStamp.IsZero() {
		t.Fatalf("the fixture's stream info answer carries no time: %s", stream.Reply)
	}

	_, uri := testnats.StartConfig(t, "", nil, true)
	responder, err := nats.Connect(uri, nats.Name("captured-replies"))
	if err != nil {
		t.Fatalf("connect the responder: %v", err)
	}
	t.Cleanup(responder.Close)
	var consumerAnswer atomic.Pointer[json.RawMessage]
	if _, err := responder.Subscribe("$JS.API.CONSUMER.INFO."+Stream+".>", func(msg *nats.Msg) {
		if answer := consumerAnswer.Load(); answer != nil {
			_ = msg.Respond(*answer)
		}
	}); err != nil {
		t.Fatalf("subscribe the consumer info subject: %v", err)
	}
	if _, err := responder.Subscribe(streamInfoSubject, func(msg *nats.Msg) { _ = msg.Respond(stream.Reply) }); err != nil {
		t.Fatalf("subscribe the stream info subject: %v", err)
	}
	if err := responder.FlushWithContext(rowWait(t)); err != nil {
		t.Fatalf("flush the responder's subscriptions: %v", err)
	}
	client, err := Connect([]string{uri}, answered(t)...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)

	for _, tc := range []struct {
		name      string
		sent      uint64
		pushBound bool
	}{
		{replyBeforeFirstDelivery, 0, false},
		{replyAfterDelivery, 1, false},
		{replyBeforeRecreation, 1, false},
		{replyPushBound, 0, true},
	} {
		reply := replies[tc.name]
		var want struct {
			Created   time.Time `json:"created"`
			Delivered struct {
				Consumer uint64 `json:"consumer_seq"`
			} `json:"delivered"`
			PushBound bool `json:"push_bound"`
			Config    struct {
				DeliverSubject string `json:"deliver_subject"`
			} `json:"config"`
		}
		if err := json.Unmarshal(reply.Reply, &want); err != nil {
			t.Fatalf("decode the reply %q: %v", tc.name, err)
		}
		stamp, ok := stampOf(t, reply.Reply)
		if !ok || !stamp.Before(streamStamp) || want.Created.IsZero() || want.Delivered.Consumer != tc.sent || want.PushBound != tc.pushBound || (want.Config.DeliverSubject != "") != tc.pushBound {
			t.Fatalf("the fixture's reply %q = %s; want a time before the stream info's %s, a creation time, %d deliveries, push_bound %t and a deliver subject only when bound",
				tc.name, reply.Reply, streamStamp, tc.sent, tc.pushBound)
		}
		answer := append(json.RawMessage(nil), reply.Reply...)
		consumerAnswer.Store(&answer)

		info, at, err := client.ConsumerInfoWithTime(Stream, consumerOf(reply.Subject))
		if err != nil {
			t.Errorf("ConsumerInfoWithTime of the reply %q: %v", tc.name, err)
			continue
		}
		if !at.Equal(stamp) {
			t.Errorf("ConsumerInfoWithTime of the reply %q answered the time %s, want %s, the reply's own", tc.name, at, stamp)
		}
		if !info.Created.Equal(want.Created) || info.Delivered.Consumer != want.Delivered.Consumer || info.PushBound != want.PushBound || info.Config.DeliverSubject != want.Config.DeliverSubject {
			t.Errorf("ConsumerInfoWithTime of the reply %q answered created %s, %d deliveries, push_bound %t and deliver subject %q; want %s, %d, %t and %q",
				tc.name, info.Created, info.Delivered.Consumer, info.PushBound, info.Config.DeliverSubject, want.Created, want.Delivered.Consumer, want.PushBound, want.Config.DeliverSubject)
		}
		streamAt, err := client.StreamInfoTime(Stream)
		if err != nil || !streamAt.Equal(streamStamp) {
			t.Errorf("StreamInfoTime after the reply %q = %s, %v; want %s, the stream info answer's", tc.name, streamAt, err, streamStamp)
		}
		if at.Equal(streamAt) {
			t.Errorf("the reply %q answered the time %s of the stream info read after it, want its own %s", tc.name, at, stamp)
		}
	}

	deleted := replies[replyDeletedDurable]
	if _, ok := stampOf(t, deleted.Reply); ok {
		t.Fatalf("the fixture's reply for the deleted durable carries a time: %s", deleted.Reply)
	}
	answer := append(json.RawMessage(nil), deleted.Reply...)
	consumerAnswer.Store(&answer)
	info, at, err := client.ConsumerInfoWithTime(Stream, consumerOf(deleted.Subject))
	if !errors.Is(err, nats.ErrConsumerNotFound) || info != nil || !at.IsZero() {
		t.Errorf("ConsumerInfoWithTime of the deleted durable = %+v, %s, %v; want no info, no time and nats.ErrConsumerNotFound", info, at, err)
	}
	if streamAt, err := client.StreamInfoTime(Stream); err != nil || !streamAt.Equal(streamStamp) {
		t.Errorf("StreamInfoTime after the deleted durable's read = %s, %v; want %s, the stream info answer's", streamAt, err, streamStamp)
	}
}

// A timestamped durable read the connection's grant refuses ends at once with the server's
// refusal (ErrPublishDenied), as the client's own durable read does (refusalReads): its context
// has a day to its deadline, so a read that waited for an answer the refused request never gets
// would still be waiting when the shared wait gives up, which fails the row naming the read.
func TestATimestampedDurableReadTheGrantRefusesEndsAtOnce(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	uri := testnats.StartNkeyGranted(t, public, "$JS.API.INFO", "$JS.API.STREAM.>", "_INBOX.>").URL
	client, err := Connect([]string{uri}, answered(t, WithEnvironment(testnats.SeedOnly(seed)))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	day, cancel := context.WithTimeout(context.Background(), 24*time.Hour)
	defer cancel()
	testwait.Returns(t, "ConsumerInfoWithTime without the consumer info grant to return the server's refusal", func() {
		_, _, err = client.ConsumerInfoWithTime(Stream, ListenerDurable("refused"), nats.Context(day))
	})
	if !errors.Is(err, ErrPublishDenied) {
		t.Fatalf("ConsumerInfoWithTime without the consumer info grant = %v, want ErrPublishDenied", err)
	}
}

func TestAStampedReadTakesItsTimeFromTheAnswerItReturns(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	client, err := ConnectOwningStream([]string{uri})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	own := testnats.Connect(t, uri)
	var later time.Time
	_, extra, err := stampedRead(client, func(js nats.JetStreamContext) (*nats.StreamInfo, error) {
		again, err := jetStreamLike(js, own)
		if err != nil {
			return nil, err
		}
		info, err := again.StreamInfo(Stream)
		if err != nil {
			return nil, err
		}
		later = time.Now()
		if _, err := js.StreamInfo(Stream); err != nil {
			return nil, err
		}
		return info, nil
	})
	if err != nil {
		t.Fatalf("the stamped read of %s: %v", Stream, err)
	}
	if extra.TimeStamp.IsZero() || !extra.TimeStamp.Before(later) {
		t.Fatalf("the stamped read returned the info that its repeat read, with the time %s; want the time on the repeat's answer, before the read on the client's connection that answered after it at %s", extra.TimeStamp, later)
	}
}
