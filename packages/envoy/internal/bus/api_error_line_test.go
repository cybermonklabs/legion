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

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/eventline/eventlinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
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
		if _, err := owner.ConsumerInfo(ctx, "missing"); !errors.Is(err, jetstream.ErrConsumerNotFound) {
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
			want:   []eventlinetest.APIError{{Family: "CONSUMER.INFO", Caller: "bind", Code: 10014}},
		},
		{
			name: "a held consumer whose bind read is answered 10008", held: true,
			answer: refused10008,
			want:   []eventlinetest.APIError{{Family: "CONSUMER.INFO", Caller: "bind", Code: 10008}},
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
			_, err := client.Subscribe("", Stream, durable, func(*nats.Msg) {}, nats.ManualAck())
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
