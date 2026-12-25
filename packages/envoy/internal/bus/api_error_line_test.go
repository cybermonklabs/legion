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

// AddConsumer reads the consumer before it creates it, and writes the line of that read's answer
// itself, of family CONSUMER.INFO and caller refusalReads.AddConsumer, whatever code the server
// answers; its caller writes the line of its call as CONSUMER.CREATE, as each caller of AddConsumer
// does. An answer of no such consumer or no such stream goes on to the create, so the caller's
// line holds the create's answer. Any other code, here 10008, ends the call with no create sent,
// and its error, in which errors.As still finds the server's *nats.APIError, writes no line again
// as the caller's: each answer writes one line, of the family of the request it answers. A read
// that finds the consumer hands the call to nats.go's AddConsumer, which reads the consumer again;
// AddConsumer writes the line of that second read too, here 10008, and its caller writes none.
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
	testnats.RespondOn(t, admin, misdirected, testnats.ConsumerReadUnavailable)
	adminJS, err := admin.JetStream()
	if err != nil {
		t.Fatalf("open the admin's JetStream: %v", err)
	}

	const wrapper, caller = "refusalReads.AddConsumer", "bus_test.addConsumer"
	for _, row := range []struct {
		name, stream, durable string
		held, misdirect       bool
		pass                  int
		answer                func(error) bool
		want                  []eventlinetest.APIError
	}{
		{
			name: "no such consumer", stream: Stream, durable: "created",
			answer: func(err error) bool { return err == nil },
			want:   []eventlinetest.APIError{{Family: "CONSUMER.INFO", Caller: wrapper, Code: 10014}},
		},
		{
			name: "no such stream", stream: "ENVOY_ADD_CONSUMER_NO_STREAM", durable: "created",
			answer: func(err error) bool { return errors.Is(err, nats.ErrStreamNotFound) },
			want: []eventlinetest.APIError{
				{Family: "CONSUMER.INFO", Caller: wrapper, Code: 10059},
				{Family: "CONSUMER.CREATE", Caller: caller, Code: 10059},
			},
		},
		{
			name: "a read answered 10008", stream: Stream, durable: unavailable, misdirect: true,
			answer: refused10008,
			want:   []eventlinetest.APIError{{Family: "CONSUMER.INFO", Caller: wrapper, Code: 10008}},
		},
		{
			name: "a held consumer whose second read is answered 10008", stream: Stream, durable: unavailable, held: true, misdirect: true, pass: 1,
			answer: refused10008,
			want:   []eventlinetest.APIError{{Family: "CONSUMER.INFO", Caller: wrapper, Code: 10008}},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			config := nats.ConsumerConfig{Durable: row.durable, AckPolicy: nats.AckExplicitPolicy}
			if row.held {
				if _, err := adminJS.AddConsumer(row.stream, &config); err != nil {
					t.Fatalf("create the consumer %s: %v", row.durable, err)
				}
			}
			lines := eventlinetest.Install(t, eventline.Listener, "replica-a", time.Hour)
			if row.misdirect {
				relay.Misdirect(row.pass, 1, misdirected)
			}
			_, err := client.JS().AddConsumer(row.stream, &config, nats.Context(testwait.Context(t)))
			eventline.APIError(caller, "CONSUMER.CREATE", err)
			if !row.answer(err) {
				t.Fatalf("AddConsumer of %s on %s = %v, want the answer of the row", row.durable, row.stream, err)
			}
			if got := lines.APIErrors(t); !slices.Equal(got, row.want) {
				t.Errorf("AddConsumer and its caller wrote the API error lines %+v, want %+v", got, row.want)
			}
			if !row.misdirect {
				return
			}
			if sends := relay.Sent(); sends != row.pass+1 {
				t.Errorf("reads of %s sent = %d, want %d", row.durable, sends, row.pass+1)
			}
			if row.held {
				return
			}
			if _, err := adminJS.ConsumerInfo(row.stream, row.durable); !errors.Is(err, nats.ErrConsumerNotFound) {
				t.Errorf("the consumer %s after an AddConsumer whose read answered 10008: %v, want %v, since no create was sent", row.durable, err, nats.ErrConsumerNotFound)
			}
		})
	}
}

// An AddConsumer whose read finds the consumer hands the call to nats.go's AddConsumer, which reads
// the consumer again and creates it where that read finds no consumer or no stream, and then
// answers with the create's answer. Here the stream is gone by the second read, so nats.go's read
// and its create are both answered 10059: the read's answer stays inside nats.go, and the one line
// is the caller's, of family CONSUMER.CREATE.
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestAnAddConsumerWhoseSecondReadFindsNoStreamLeavesTheCreateLineToItsCaller(t *testing.T) {
	const stream, durable, found = "ENVOY_ADD_CONSUMER_GONE", "created", "envoy.test.add_consumer.found"
	relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), jsAPI("CONSUMER.INFO", stream, durable))
	client, err := ConnectOwningStream([]string{relay.URL()}, answered(t)...)
	if err != nil {
		t.Fatalf("connect the stream's owner through the relay: %v", err)
	}
	t.Cleanup(func() { closeClient(t, client) })
	testnats.RespondOn(t, testnats.Connect(t, testnats.URL(t)), found, `{"type":"io.nats.jetstream.api.v1.consumer_info_response","stream_name":"`+stream+`","name":"`+durable+`","config":{"durable_name":"`+durable+`","ack_policy":"explicit"}}`)

	const caller = "bus_test.addConsumer"
	lines := eventlinetest.Install(t, eventline.Listener, "replica-a", time.Hour)
	relay.Misdirect(0, 1, found)
	_, err = client.JS().AddConsumer(stream, &nats.ConsumerConfig{Durable: durable, AckPolicy: nats.AckExplicitPolicy}, nats.Context(testwait.Context(t)))
	eventline.APIError(caller, "CONSUMER.CREATE", err)
	if !errors.Is(err, nats.ErrStreamNotFound) {
		t.Fatalf("AddConsumer of %s on %s = %v, want %v", durable, stream, err, nats.ErrStreamNotFound)
	}
	if want, got := []eventlinetest.APIError{{Family: "CONSUMER.CREATE", Caller: caller, Code: 10059}}, lines.APIErrors(t); !slices.Equal(got, want) {
		t.Errorf("AddConsumer and its caller wrote the API error lines %+v, want %+v", got, want)
	}
	if sends := relay.Sent(); sends != 2 {
		t.Errorf("reads of %s sent = %d, want 2", durable, sends)
	}
}

// An AddConsumer whose read finds the consumer, where nats.go's read finds none, gets the answer of
// nats.go's create: here the refusal of a consumer of two replicas, which a server outside a
// cluster cannot place. AddConsumer writes no line of that answer, since its read did not answer
// it, and the one line is the caller's, of family CONSUMER.CREATE. nats.go puts a consumer's one
// filter at the end of the create's subject, so a filter that ends in the read's subject ends the
// create's subject in it too; the create still sends a body, which the read does not.
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestAnAddConsumerWhoseSecondReadFindsNoConsumerLeavesTheCreatesRefusalToItsCaller(t *testing.T) {
	const durable, found = "replicated", "envoy.test.add_consumer.found_replicated"
	relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), jsAPI("CONSUMER.INFO", Stream, durable))
	client, err := ConnectOwningStream([]string{relay.URL()}, answered(t)...)
	if err != nil {
		t.Fatalf("connect the stream's owner through the relay: %v", err)
	}
	t.Cleanup(func() { closeClient(t, client) })
	testnats.RespondOn(t, testnats.Connect(t, testnats.URL(t)), found, `{"type":"io.nats.jetstream.api.v1.consumer_info_response","stream_name":"`+Stream+`","name":"`+durable+`","config":{"durable_name":"`+durable+`","ack_policy":"explicit","num_replicas":2}}`)

	const caller = "bus_test.addConsumer"
	for _, row := range []struct{ name, filter string }{
		{name: "no filter"},
		{name: "a filter that ends in the read's subject", filter: "notifications.github.CONSUMER.INFO." + Stream + "." + durable},
	} {
		t.Run(row.name, func(t *testing.T) {
			lines := eventlinetest.Install(t, eventline.Listener, "replica-a", time.Hour)
			relay.Misdirect(0, 1, found)
			_, err := client.JS().AddConsumer(Stream, &nats.ConsumerConfig{Durable: durable, AckPolicy: nats.AckExplicitPolicy, Replicas: 2, FilterSubject: row.filter}, nats.Context(testwait.Context(t)))
			eventline.APIError(caller, "CONSUMER.CREATE", err)
			var refusal *nats.APIError
			if !errors.As(err, &refusal) || refusal.ErrorCode != 10074 {
				t.Fatalf("AddConsumer of %s with two replicas = %v, want the create's refusal, code 10074", durable, err)
			}
			if want, got := []eventlinetest.APIError{{Family: "CONSUMER.CREATE", Caller: caller, Code: 10074}}, lines.APIErrors(t); !slices.Equal(got, want) {
				t.Errorf("AddConsumer and its caller wrote the API error lines %+v, want %+v", got, want)
			}
			if sends := relay.Sent(); sends != 2 {
				t.Errorf("reads of %s sent = %d, want 2", durable, sends)
			}
		})
	}
}

// An AddConsumer whose read finds the consumer makes the rest of its call on a copy of its
// JetStream context, built again from the options the bus opened the context with and a trace that
// tells the create's answer from the read's. On a context the bus holds no such options for, one
// opened without them or one of nats.go's own, it cannot tell them apart, so the call ends with an
// error.
func TestAnAddConsumerOnAContextTheBusCannotCopyEndsWithAnError(t *testing.T) {
	t.Parallel()
	const durable = "uncopied"
	client, err := ConnectOwningStream([]string{testnats.URL(t)}, answered(t)...)
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(func() { closeClient(t, client) })
	conn := client.Connection()
	own, err := conn.JetStream()
	if err != nil {
		t.Fatalf("open a JetStream context of nats.go's own: %v", err)
	}
	config := nats.ConsumerConfig{Durable: durable, AckPolicy: nats.AckExplicitPolicy}
	if _, err := own.AddConsumer(Stream, &config); err != nil {
		t.Fatalf("create the consumer %s: %v", durable, err)
	}
	t.Cleanup(func() { _ = own.DeleteConsumer(Stream, durable) })

	for _, row := range []struct {
		name string
		js   nats.JetStreamContext
	}{
		{"a context opened without its options", namedJetStream(conn, own)},
		{"a context of nats.go's own", own},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, err := readsRefusals(conn, row.js).AddConsumer(Stream, &config, nats.Context(testwait.Context(t)))
			if !errors.Is(err, errNoTraceOptions) {
				t.Fatalf("AddConsumer of the held %s = %v, want %v", durable, err, errNoTraceOptions)
			}
		})
	}
}

// A context the bus opens keeps the options it was opened with, so a caller that changes the slice
// it handed them in afterwards changes nothing AddConsumer's copy of the context sends. Here the
// change would send that copy's requests under another API prefix, which no server answers.
func TestAnAddConsumerCopiesItsContextWithTheOptionsItWasOpenedWith(t *testing.T) {
	t.Parallel()
	const durable = "reused-options"
	client, err := ConnectOwningStream([]string{testnats.URL(t)}, answered(t)...)
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(func() { closeClient(t, client) })
	conn := client.Connection()
	own, err := conn.JetStream()
	if err != nil {
		t.Fatalf("open a JetStream context of nats.go's own: %v", err)
	}
	config := nats.ConsumerConfig{Durable: durable, AckPolicy: nats.AckExplicitPolicy}
	if _, err := own.AddConsumer(Stream, &config); err != nil {
		t.Fatalf("create the consumer %s: %v", durable, err)
	}
	t.Cleanup(func() { _ = own.DeleteConsumer(Stream, durable) })

	opts := []nats.JSOpt{testnats.MaxWait(t)}
	js, err := JetStreamReadingRefusals(conn, opts...)
	if err != nil {
		t.Fatalf("open the context: %v", err)
	}
	opts[0] = nats.APIPrefix("elsewhere")
	if _, err := js.AddConsumer(Stream, &config, nats.Context(testwait.Context(t))); err != nil {
		t.Fatalf("AddConsumer of the held %s after its caller changed its options slice = %v, want the consumer", durable, err)
	}
}

// A subscribe that binds a durable reads the consumer inside nats.go's Subscribe, which returns the
// read's error, and bind writes that answer's line, of family CONSUMER.INFO and caller bind: 10014
// for a consumer the stream does not hold, and 10008 for the bind's own read of a consumer that a
// read just before it found.
//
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

func refused10008(err error) bool {
	var refusal *nats.APIError
	return errors.As(err, &refusal) && refusal.ErrorCode == 10008
}
