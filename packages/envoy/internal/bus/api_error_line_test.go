package bus

import (
	"bytes"
	"errors"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/eventline"
	"github.com/cybermonklabs/legion/packages/envoy/eventline/eventlinetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

//nolint:paralleltest // eventlinetest.Install replaces the process's Log, and the read with none sets os.Stderr.
func TestAConsumerReadOfAMissingConsumerWritesOneAPIErrorLine(t *testing.T) {
	owner, err := ConnectOwningStream([]string{testnats.URL(t)}, answered(t)...)
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(func() { closeClient(t, owner) })
	ctx := testwait.Context(t)
	read := func(t *testing.T) {
		t.Helper()
		if _, err := owner.consumerInfo(ctx, "missing"); !errors.Is(err, jetstream.ErrConsumerNotFound) {
			t.Fatalf("the read of the consumer missing answered %v, want %v", err, jetstream.ErrConsumerNotFound)
		}
	}

	t.Run("with a Log installed", func(t *testing.T) {
		lines := eventlinetest.Install(t, eventline.Listener, "replica-a", time.Hour)
		read(t)
		want := []eventlinetest.APIError{{Family: "CONSUMER.INFO", Caller: "Client.consumerInfo", Code: 10014}}
		if got := lines.APIErrors(t); !slices.Equal(got, want) {
			t.Fatalf("the read wrote the API error lines %+v, want %+v", got, want)
		}
	})

	t.Run("with no Log installed", func(t *testing.T) {
		stderr, err := os.CreateTemp(t.TempDir(), "stderr")
		if err != nil {
			t.Fatal(err)
		}
		defer stderr.Close()
		saved := os.Stderr
		os.Stderr = stderr
		func() {
			defer func() { os.Stderr = saved }()
			read(t)
		}()
		written, err := os.ReadFile(stderr.Name())
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(written, []byte("envoy.jetstream_api_error")) {
			t.Fatalf("the read with no Log installed wrote %q to standard error; want no line", written)
		}
	})
}

// The reads by number and the read of a stored message by its subject share the decoding of the
// answer, and each error answer names the function that asked, also where the caller takes the answer
// as "none".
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
	info, err := admin.StreamInfo(Stream)
	if err != nil {
		t.Fatalf("read the stream's settings: %v", err)
	}
	info.Config.Retention = nats.InterestPolicy
	if _, err := admin.UpdateStream(&info.Config); err != nil {
		t.Fatalf("give the stream interest retention: %v", err)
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
	expiryStream := func() error {
		_, err := client.ExpiryStream(ctx)
		return err
	}
	for _, row := range []struct {
		name    string
		prepare func() error
		read    func() error
		refused bool
		want    eventlinetest.APIError
	}{
		{
			name: "a message by its number",
			read: func() error { _, err := client.StoredMessageExists(ctx, absent); return err },
			want: eventlinetest.APIError{Family: "STREAM.MSG.GET", Caller: "readStoredAt", Code: 10037},
		},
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
			name: "the retention durable, which does not exist",
			read: expiryStream,
			want: eventlinetest.APIError{Family: "CONSUMER.INFO", Caller: "Client.keptToMaxAge", Code: 10014},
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
		{
			name: "the stream's settings, with the stream deleted", prepare: func() error { return admin.DeleteStream(Stream) },
			read: expiryStream, refused: true,
			want: eventlinetest.APIError{Family: "STREAM.INFO", Caller: "Client.streamInfo", Code: 10059},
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
func TestAReadOfThePrivacyAnswerWritesOneLineForEachErrorAnswer(t *testing.T) {
	const misdirected = "envoy.test.privacy.list"
	url := testnats.URL(t)
	relay := testnats.StartUnansweredRelayOn(t, url, jsAPI("STREAM.INFO", privacyAnswerStream))
	client, err := ConnectOwningStream([]string{relay.URL()}, answered(t, WithKeepClock(clocktest.Held()), WithStreamSubjectsRefresh(time.Hour))...)
	if err != nil {
		t.Fatalf("connect the stream's owner through the relay: %v", err)
	}
	t.Cleanup(func() { closeClient(t, client) })
	admin := testnats.Connect(t, url)
	testnats.RespondOn(t, admin, misdirected, `{"type":"io.nats.jetstream.api.v1.stream_info_response","error":{"code":404,"err_code":10059,"description":"stream not found"}}`)
	adminJS, err := admin.JetStream()
	if err != nil {
		t.Fatalf("open the admin's JetStream: %v", err)
	}
	for _, row := range []struct {
		name    string
		prepare func() error
		refusal error
		want    []eventlinetest.APIError
	}{
		{
			name: "no bucket",
			want: []eventlinetest.APIError{{Family: "STREAM.MSG.GET", Caller: "readPrivacyAnswerOnce", Code: 10059}},
		},
		{
			name: "a bucket without the answer",
			prepare: func() error {
				_, err := adminJS.CreateKeyValue(&nats.KeyValueConfig{Bucket: PrivacyAnswerBucket, Storage: nats.MemoryStorage})
				return err
			},
			want: []eventlinetest.APIError{{Family: "STREAM.MSG.GET", Caller: "readPrivacyAnswerOnce", Code: 10037}},
		},
		{
			name: "a bucket without the answer, whose list is refused",
			prepare: func() error {
				relay.Misdirect(0, 1, misdirected)
				return nil
			},
			refusal: nats.ErrStreamNotFound,
			want: []eventlinetest.APIError{
				{Family: "STREAM.MSG.GET", Caller: "readPrivacyAnswerOnce", Code: 10037},
				{Family: "STREAM.INFO", Caller: "wholeListRequests.RequestWithContext", Code: 10059},
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			if row.prepare != nil {
				if err := row.prepare(); err != nil {
					t.Fatalf("prepare the read: %v", err)
				}
			}
			lines := eventlinetest.Install(t, eventline.Listener, "replica-a", time.Hour)
			entry, err := ReadPrivacyAnswer(testwait.Context(t), client)
			if !errors.Is(err, row.refusal) || entry.Kind != LeaderAbsent || entry.Revision != 0 {
				t.Fatalf("the read answered %+v, %v; want no entry and the error %v", entry, err, row.refusal)
			}
			if got := lines.APIErrors(t); !slices.Equal(got, row.want) {
				t.Fatalf("the read wrote the API error lines %+v, want %+v", got, row.want)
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
