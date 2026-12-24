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

// A read of a consumer the stream does not hold is answered 10014, and the function that handled
// that answer, Client.consumerInfo, writes one line of it in the family CONSUMER.INFO. With no Log
// installed, as before a program's eventline.Start, the same read writes no line to standard
// error, where Start's Log writes.
//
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
		var written []map[string]any
		for _, entry := range lines.Entries(t) {
			if entry["event"] == "envoy.jetstream_api_error" {
				written = append(written, entry)
			}
		}
		if len(written) != 1 || written[0]["family"] != "CONSUMER.INFO" || written[0]["code"] != 10014.0 || written[0]["caller"] != "Client.consumerInfo" {
			t.Fatalf("the read wrote %v; want one line of family CONSUMER.INFO, code 10014, caller Client.consumerInfo", written)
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

// AddConsumer reads the consumer before it creates it, and writes the line of that read's answer
// itself, of family CONSUMER.INFO and caller refusalReads.AddConsumer, whatever code the server
// answers; its caller writes the line of its call as CONSUMER.CREATE, as each caller of AddConsumer
// does. An answer of no such consumer or no such stream goes on to the create, so the caller's
// line holds the create's answer. Any other code, here 10008, ends the call with no create sent,
// and its error, in which errors.As still finds the server's *nats.APIError, writes no line again
// as the caller's: each answer writes one line, of the family of the request it answers.
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestAnAddConsumerWritesOneLineForEachAnswerOfItsReadAndItsCreate(t *testing.T) {
	const unavailable, misdirected = "unavailable", "envoy.test.add_consumer.read"
	relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), jsAPI("CONSUMER.INFO", Stream, unavailable))
	client, err := ConnectOwningStream([]string{relay.URL()}, answered(t)...)
	if err != nil {
		t.Fatalf("connect the stream's owner through the relay: %v", err)
	}
	t.Cleanup(func() { closeClient(t, client) })
	admin := testnats.Connect(t, testnats.URL(t))
	if _, err := admin.Subscribe(misdirected, func(msg *nats.Msg) {
		_ = msg.Respond([]byte(`{"type":"io.nats.jetstream.api.v1.consumer_info_response","error":{"code":503,"err_code":10008,"description":"JetStream system temporarily unavailable"}}`))
	}); err != nil {
		t.Fatalf("answer the misdirected read: %v", err)
	}
	if err := admin.Flush(); err != nil {
		t.Fatalf("flush the answerer's subscription: %v", err)
	}
	adminJS, err := admin.JetStream()
	if err != nil {
		t.Fatalf("open the admin's JetStream: %v", err)
	}

	type line struct {
		family, caller string
		code           float64
	}
	const wrapper, caller = "refusalReads.AddConsumer", "bus_test.addConsumer"
	for _, row := range []struct {
		name, stream, durable string
		misdirect             bool
		answer                func(error) bool
		want                  []line
	}{
		{
			name: "no such consumer", stream: Stream, durable: "created",
			answer: func(err error) bool { return err == nil },
			want:   []line{{"CONSUMER.INFO", wrapper, 10014}},
		},
		{
			name: "no such stream", stream: "ENVOY_ADD_CONSUMER_NO_STREAM", durable: "created",
			answer: func(err error) bool { return errors.Is(err, nats.ErrStreamNotFound) },
			want:   []line{{"CONSUMER.INFO", wrapper, 10059}, {"CONSUMER.CREATE", caller, 10059}},
		},
		{
			name: "a read answered 10008", stream: Stream, durable: unavailable, misdirect: true,
			answer: func(err error) bool {
				var refusal *nats.APIError
				return errors.As(err, &refusal) && refusal.ErrorCode == 10008
			},
			want: []line{{"CONSUMER.INFO", wrapper, 10008}},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			lines := eventlinetest.Install(t, eventline.Listener, "replica-a", time.Hour)
			if row.misdirect {
				relay.Misdirect(0, 1, misdirected)
			}
			_, err := client.JS().AddConsumer(row.stream, &nats.ConsumerConfig{Durable: row.durable, AckPolicy: nats.AckExplicitPolicy}, nats.Context(testwait.Context(t)))
			eventline.APIError(caller, "CONSUMER.CREATE", err)
			if !row.answer(err) {
				t.Fatalf("AddConsumer of %s on %s = %v, want the answer of the row", row.durable, row.stream, err)
			}
			var got []line
			for _, entry := range lines.Entries(t) {
				if entry["event"] == "envoy.jetstream_api_error" {
					code, _ := entry["code"].(float64)
					got = append(got, line{family: entry["family"].(string), caller: entry["caller"].(string), code: code})
				}
			}
			if !slices.Equal(got, row.want) {
				t.Errorf("AddConsumer and its caller wrote the API error lines %+v, want %+v", got, row.want)
			}
			if row.misdirect {
				if sends := relay.Sent(); sends != 1 {
					t.Errorf("reads of %s sent = %d, want 1", row.durable, sends)
				}
				if _, err := adminJS.ConsumerInfo(row.stream, row.durable); !errors.Is(err, nats.ErrConsumerNotFound) {
					t.Errorf("the consumer %s after an AddConsumer whose read answered 10008: %v, want %v, since no create was sent", row.durable, err, nats.ErrConsumerNotFound)
				}
			}
		})
	}
}
