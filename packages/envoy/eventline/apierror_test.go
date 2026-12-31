package eventline_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/eventline"
	"github.com/cybermonklabs/legion/packages/envoy/eventline/eventlinetest"
)

func natsServer(t *testing.T, jetStream bool) *server.Server {
	t.Helper()
	options := &server.Options{JetStream: jetStream, DontListen: true, NoLog: true, NoSigs: true}
	if jetStream {
		options.StoreDir = t.TempDir()
	}
	srv, err := server.NewServer(options)
	if err != nil {
		t.Fatalf("create the NATS server: %v", err)
	}
	srv.Start()
	t.Cleanup(func() {
		srv.Shutdown()
		srv.WaitForShutdown()
	})
	if !srv.ReadyForConnections(10 * time.Second) {
		t.Fatal("the NATS server did not become ready")
	}
	return srv
}

func connect(t *testing.T, srv *server.Server) *nats.Conn {
	t.Helper()
	conn, err := nats.Connect("", nats.InProcessServer(srv), nats.Name(t.Name()))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(conn.Close)
	return conn
}

// The helper writes a line for each answer that carries a JetStream API error code from the
// server, through either of nats.go's clients and wrapped or not: a consumer info of no such
// consumer (10014), a stream message get of no such message (10037), a 10076 in the form either
// client returns a server's answer in, and a key-value bucket created again with another
// configuration, whose 10058 nats.go joins behind an error that carries no code. It writes none
// for a direct get of no such message, whose code nats.go makes itself from the server's 404
// status; for a request no server answered, whether on a closed connection or with no responders,
// which nats.go answers with its ErrJetStreamNotEnabled value, carrying a 10076 no server sent,
// wrapped once or among two errors; for an answer its caller marked as one whose line it wrote
// (Written), alone or wrapped, through which errors.Is and errors.As still reach the server's
// error; or for no error. A code a raw request decoded writes its line, and 0, no error, writes
// none.
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestTheAPIErrorHelperWritesALineOnlyForAnAnswerCarryingAJetStreamAPIErrorCode(t *testing.T) {
	srv := natsServer(t, true)
	conn := connect(t, srv)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	direct, err := js.CreateStream(ctx, jetstream.StreamConfig{Name: "DIRECT", Subjects: []string{"direct.>"}, AllowDirect: true})
	if err != nil {
		t.Fatalf("create the stream DIRECT: %v", err)
	}
	plain, err := js.CreateStream(ctx, jetstream.StreamConfig{Name: "PLAIN", Subjects: []string{"plain.>"}})
	if err != nil {
		t.Fatalf("create the stream PLAIN: %v", err)
	}
	if _, err := js.CreateKeyValue(ctx, jetstream.KeyValueConfig{Bucket: "HELD"}); err != nil {
		t.Fatalf("create the bucket HELD: %v", err)
	}
	legacy, err := conn.JetStream()
	if err != nil {
		t.Fatalf("open nats.go's JetStream context: %v", err)
	}
	closed := connect(t, srv)
	closed.Close()
	closedJS, err := jetstream.New(closed)
	if err != nil {
		t.Fatalf("open JetStream on the closed connection: %v", err)
	}
	withoutJetStream := connect(t, natsServer(t, false))
	legacyWithoutJetStream, err := withoutJetStream.JetStream()
	if err != nil {
		t.Fatalf("open nats.go's JetStream context on the server without JetStream: %v", err)
	}
	jsWithoutJetStream, err := jetstream.New(withoutJetStream)
	if err != nil {
		t.Fatalf("open JetStream on the server without JetStream: %v", err)
	}

	lines := eventlinetest.Install(t, eventline.Listener, "replica-a", time.Hour)
	for _, row := range []struct {
		name   string
		answer func() error
		is     error
		family string
		code   float64
	}{
		{
			name:   "no such consumer, through jetstream",
			answer: func() error { _, err := js.Consumer(ctx, "PLAIN", "missing"); return err },
			is:     jetstream.ErrConsumerNotFound,
			family: "CONSUMER.INFO",
			code:   10014,
		},
		{
			name: "no such consumer, through jetstream, wrapped",
			answer: func() error {
				_, err := js.Consumer(ctx, "PLAIN", "missing")
				return fmt.Errorf("read the consumer missing: %w", err)
			},
			is:     jetstream.ErrConsumerNotFound,
			family: "CONSUMER.INFO",
			code:   10014,
		},
		{
			name:   "no such consumer, through nats.go's JetStream context",
			answer: func() error { _, err := legacy.ConsumerInfo("PLAIN", "missing"); return err },
			is:     nats.ErrConsumerNotFound,
			family: "CONSUMER.INFO",
			code:   10014,
		},
		{
			name:   "no such message, through a stream message get",
			answer: func() error { _, err := plain.GetMsg(ctx, 99); return err },
			is:     jetstream.ErrMsgNotFound,
			family: "STREAM.MSG.GET",
			code:   10037,
		},
		{
			name:   "no such message, through jetstream's direct get",
			answer: func() error { _, err := direct.GetMsg(ctx, 99); return err },
			is:     jetstream.ErrMsgNotFound,
			family: "DIRECT.GET",
		},
		{
			name:   "no such message, through nats.go's JetStream context's direct get",
			answer: func() error { _, err := legacy.GetMsg("DIRECT", 99, nats.DirectGet()); return err },
			is:     nats.ErrMsgNotFound,
			family: "DIRECT.GET",
		},
		{
			name:   "a request on a closed connection",
			answer: func() error { _, err := closedJS.Consumer(ctx, "PLAIN", "missing"); return err },
			is:     nats.ErrConnectionClosed,
			family: "CONSUMER.INFO",
		},
		{
			name: "a bucket that exists with another configuration, through jetstream",
			answer: func() error {
				_, err := js.CreateKeyValue(ctx, jetstream.KeyValueConfig{Bucket: "HELD", History: 5})
				return err
			},
			is:     jetstream.ErrBucketExists,
			family: "STREAM.CREATE",
			code:   10058,
		},
		{
			name: "a consumer info no server answered, through nats.go's JetStream context, wrapped",
			answer: func() error {
				_, err := legacyWithoutJetStream.ConsumerInfo("PLAIN", "missing")
				return fmt.Errorf("read the consumer missing: %w", err)
			},
			is:     nats.ErrJetStreamNotEnabled,
			family: "CONSUMER.INFO",
		},
		{
			name: "an account info no server answered, through jetstream, wrapped",
			answer: func() error {
				_, err := jsWithoutJetStream.AccountInfo(ctx)
				return fmt.Errorf("read the account: %w", err)
			},
			is:     jetstream.ErrJetStreamNotEnabled,
			family: "INFO",
		},
		{
			name: "an account info no server answered, through jetstream, among two errors",
			answer: func() error {
				_, err := jsWithoutJetStream.AccountInfo(ctx)
				return fmt.Errorf("read the account: %w; close: %w", errors.New("already closed"), err)
			},
			is:     jetstream.ErrJetStreamNotEnabled,
			family: "INFO",
		},
		{
			name: "a 10076 a server sent, as nats.go's JetStream context returns it, wrapped",
			answer: func() error {
				answer := &nats.APIError{Code: 503, ErrorCode: nats.JSErrCodeJetStreamNotEnabled, Description: "jetstream not enabled"}
				return fmt.Errorf("read the consumer missing: %w", answer)
			},
			is:     nats.ErrJetStreamNotEnabled,
			family: "CONSUMER.INFO",
			code:   10076,
		},
		{
			name: "a 10076 a server sent, as jetstream returns it, wrapped",
			answer: func() error {
				answer := &jetstream.APIError{Code: 503, ErrorCode: jetstream.JSErrCodeJetStreamNotEnabled, Description: "jetstream not enabled"}
				return fmt.Errorf("read the consumer missing: %w", answer)
			},
			is:     jetstream.ErrJetStreamNotEnabled,
			family: "CONSUMER.INFO",
			code:   10076,
		},
		{
			name: "no such consumer, through nats.go's JetStream context, its line written",
			answer: func() error {
				_, err := legacy.ConsumerInfo("PLAIN", "missing")
				return eventline.Written(err)
			},
			is:     nats.ErrConsumerNotFound,
			family: "CONSUMER.CREATE",
		},
		{
			name: "no such consumer, through jetstream, its line written, wrapped",
			answer: func() error {
				_, err := js.Consumer(ctx, "PLAIN", "missing")
				return fmt.Errorf("add the consumer missing: %w", eventline.Written(err))
			},
			is:     jetstream.ErrConsumerNotFound,
			family: "CONSUMER.CREATE",
		},
		{
			name:   "no error",
			answer: func() error { return nil },
			family: "CONSUMER.INFO",
		},
	} {
		answer := row.answer()
		if !errors.Is(answer, row.is) {
			t.Fatalf("%s: the answer is %v, want %v", row.name, answer, row.is)
		}
		before := len(lines.Entries(t))
		eventline.APIError("eventline_test.answer", row.family, answer)
		written := lines.Entries(t)[before:]
		switch {
		case row.code == 0 && len(written) != 0:
			t.Errorf("%s: the helper wrote %v; want no line", row.name, written)
		case row.code != 0 && len(written) != 1:
			t.Errorf("%s: the helper wrote %v; want one line", row.name, written)
		case row.code != 0 && (written[0]["event"] != "envoy.jetstream_api_error" || written[0]["family"] != row.family ||
			written[0]["code"] != row.code || written[0]["caller"] != "eventline_test.answer"):
			t.Errorf("%s: the helper wrote %v; want family %s, code %v, caller eventline_test.answer", row.name, written[0], row.family, row.code)
		}
	}

	var refusal *jetstream.APIError
	if written := eventline.Written(fmt.Errorf("read the consumer missing: %w", &jetstream.APIError{Code: 503, ErrorCode: 10008, Description: "JetStream system temporarily unavailable"})); !errors.As(written, &refusal) || refusal.ErrorCode != 10008 {
		t.Errorf("errors.As of a 10008 its caller marked written found %v, want the server's *jetstream.APIError", refusal)
	}
	if written := eventline.Written(nil); written != nil {
		t.Errorf("no error marked written = %v, want nil", written)
	}

	before := len(lines.Entries(t))
	eventline.APIErrorCode("eventline_test.raw", "CONSUMER.NAMES", 0)
	eventline.APIErrorCode("eventline_test.raw", "CONSUMER.NAMES", 10014)
	written := lines.Entries(t)[before:]
	if len(written) != 1 || written[0]["family"] != "CONSUMER.NAMES" || written[0]["code"] != 10014.0 || written[0]["caller"] != "eventline_test.raw" {
		t.Errorf("the raw codes 0 and 10014 wrote %v; want the one line of 10014", written)
	}
}
