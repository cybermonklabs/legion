package bus

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/eventline/eventlinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Each error answer names the function that asked, also where the caller takes the answer as "none".
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestEachReadOfAStreamNamesItselfInItsAPIErrorLine(t *testing.T) {
	url := testnats.URL(t)
	client, err := ConnectOwningStream([]string{url}, answered(t, WithKeepClock(clocktest.Held()), WithStreamSubjectsRefresh(time.Hour))...)
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(func() { closeClient(t, client) })
	ctx := testwait.Context(t)
	conn := testnats.Connect(t, url)
	admin, err := conn.JetStream(nats.Context(ctx))
	if err != nil {
		t.Fatalf("open the admin's JetStream: %v", err)
	}
	const bucket = "api_error_lines"
	counted, err := EnsureKeyValue(ctx, conn, admin, &nats.KeyValueConfig{Bucket: bucket, History: 3, Storage: nats.MemoryStorage})
	if err != nil {
		t.Fatalf("create the bucket: %v", err)
	}
	const absent = 4242
	kv, err := EnsureKeyValue(ctx, client.Conn, client.JS(), &nats.KeyValueConfig{Bucket: "api_error_line", Storage: nats.MemoryStorage})
	if err != nil {
		t.Fatalf("open the bucket: %v", err)
	}
	for _, row := range []struct {
		name    string
		prepare func() error
		read    func() error
		refused bool
		want    eventlinetest.APIError
	}{
		{
			name: "a message by its subject",
			read: func() error {
				_, err := client.storedMessage(ctx, lastStoredMessageRequest{LastFor: "notifications.agent.ses_absent"}, leaderReadTry)
				return err
			},
			refused: true,
			want:    eventlinetest.APIError{Family: "STREAM.MSG.GET", Caller: "requestStoredMessage", Code: 10037},
		},
		{
			name:    "a revision of a bucket",
			read:    func() error { _, err := kv.GetRevisionFromLeader(ctx, "absent", absent); return err },
			refused: true,
			want:    eventlinetest.APIError{Family: "STREAM.MSG.GET", Caller: "KeyValue.GetRevisionFromLeader", Code: 10037},
		},
		{
			name:    "the newest message of a key",
			read:    func() error { _, err := kv.NewestFromLeader(ctx, "absent"); return err },
			refused: true,
			want:    eventlinetest.APIError{Family: "STREAM.MSG.GET", Caller: "KeyValue.NewestFromLeader", Code: 10037},
		},
		{
			name: "the last revision under some keys",
			read: func() error { _, err := kv.LastRevisionFromLeader(ctx, "absent.*"); return err },
			want: eventlinetest.APIError{Family: "STREAM.MSG.GET", Caller: "KeyValue.LastRevisionFromLeader", Code: 10037},
		},
		{
			name: "the epoch of a stream that does not exist",
			read: func() error { _, _, err := StreamEpochFromLeader(ctx, conn, "ENVOY_ABSENT"); return err },
			want: eventlinetest.APIError{Family: "STREAM.INFO", Caller: "StreamEpochFromLeader", Code: 10059},
		},
		{
			name: "the list of the records of moves, whose bucket does not exist",
			read: func() error {
				_, err := ListSubjects(ctx, TransferReads(client), "KV_"+native.TransfersBucket, "$KV."+native.TransfersBucket+".>")
				return err
			},
			refused: true,
			want:    eventlinetest.APIError{Family: "STREAM.INFO", Caller: "wholeListRequests.RequestWithContext", Code: 10059},
		},
		{
			name:    "the newest value of a key that has none",
			read:    func() error { _, err := counted.valueFromLeader(ctx, "absent", 0); return err },
			refused: true,
			want:    eventlinetest.APIError{Family: "STREAM.MSG.GET", Caller: "KeyValue.askLeader", Code: 10037},
		},
		{
			name: "the count of a key's values, with the bucket deleted", prepare: func() error { return admin.DeleteStream("KV_" + bucket) },
			read: func() error {
				var asks LeaderAsks
				asks.unanswered.Store(true)
				_, _, err := counted.valuesListed(asks.Share(ctx), "absent")
				return err
			},
			refused: true,
			want:    eventlinetest.APIError{Family: "STREAM.INFO", Caller: "KeyValue.subjectsPageAt", Code: 10059},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			if row.prepare != nil {
				if err := row.prepare(); err != nil {
					t.Fatalf("prepare the read: %v", err)
				}
			}
			lines := eventlinetest.Install(t, eventline.Listener, "replica-a", time.Hour)
			if err := row.read(); (err != nil) != row.refused {
				t.Fatalf("the read answered %v, want an error: %t", err, row.refused)
			}
			if got, want := lines.APIErrors(t), []eventlinetest.APIError{row.want}; !slices.Equal(got, want) {
				t.Fatalf("the read wrote the API error lines %+v, want %+v", got, want)
			}
		})
	}
}

//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestABindWritesOneLineForTheAnswerOfItsOwnConsumerRead(t *testing.T) {
	const durable, misdirected = "bound", "envoy.test.bind.read"
	relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), jsAPI("CONSUMER.INFO", Stream, durable))
	client, err := ConnectOwningStream([]string{relay.URL()}, answered(t)...)
	if err != nil {
		t.Fatalf("connect the stream's owner through the relay: %v", err)
	}
	t.Cleanup(func() { closeClient(t, client) })
	admin := testnats.Connect(t, testnats.URL(t))
	testnats.RespondOn(t, admin, misdirected, testnats.ConsumerReadUnavailable)
	adminJS, err := admin.JetStream()
	if err != nil {
		t.Fatalf("open the admin's JetStream: %v", err)
	}

	for _, row := range []struct {
		name   string
		held   bool
		answer func(error) bool
		want   []eventlinetest.APIError
	}{
		{
			name:   "no such consumer",
			answer: func(err error) bool { return errors.Is(err, nats.ErrConsumerNotFound) },
			want:   []eventlinetest.APIError{{Family: "CONSUMER.INFO", Caller: "deliveryAddress", Code: 10014}},
		},
		{
			name: "a held consumer whose bind read is answered 10008", held: true,
			answer: refused10008,
			want:   []eventlinetest.APIError{{Family: "CONSUMER.INFO", Caller: "deliveryAddress", Code: 10008}},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			if row.held {
				if _, err := adminJS.AddConsumer(Stream, &nats.ConsumerConfig{Durable: durable, DeliverSubject: admin.NewInbox(), AckPolicy: nats.AckExplicitPolicy}); err != nil {
					t.Fatalf("create the consumer %s: %v", durable, err)
				}
			}
			lines := eventlinetest.Install(t, eventline.Listener, "replica-a", time.Hour)
			if row.held {
				relay.Misdirect(1, 1, misdirected)
				if _, err := client.JS().ConsumerInfo(Stream, durable, nats.Context(testwait.Context(t))); err != nil {
					t.Fatalf("the read of %s before the bind: %v", durable, err)
				}
			}
			_, err := client.Subscribe(PushConsumer{Stream: Stream, Name: durable}, func(*nats.Msg) {})
			if !row.answer(err) {
				t.Fatalf("the bind of %s = %v, want the answer of the row", durable, err)
			}
			if got := lines.APIErrors(t); !slices.Equal(got, row.want) {
				t.Errorf("the bind wrote the API error lines %+v, want %+v", got, row.want)
			}
			if sends := relay.Sent(); row.held && sends != 2 {
				t.Errorf("reads of %s sent = %d, want 2", durable, sends)
			}
		})
	}
}
