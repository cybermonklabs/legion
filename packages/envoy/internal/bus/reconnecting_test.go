package bus

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// If this test fails because it is brittle, delete it.
func TestAJetStreamSendWhileNATSReconnectsFailsByName(t *testing.T) {
	t.Parallel()
	const (
		named   = "bus: NATS is reconnecting"
		session = "ses_reconnecting_sends"
		bucket  = "reconnecting-sends"
	)
	srv, uri := testnats.Start(t)
	owner, err := ConnectOwningStream([]string{uri}, answered(t)...)
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(owner.Close)
	consumers, err := ConnectSessionConsumers([]string{uri}, 0, nil, answered(t)...)
	if err != nil {
		t.Fatalf("connect session consumers: %v", err)
	}
	t.Cleanup(consumers.Close)
	ctx := context.Background()
	agent := contracts.LegacyAgentSubject(session)
	ensured := testwait.Context(t)
	if err := madeAgainOnceBack(ensured, func() error {
		_, err := consumers.Ensure(ensured, session, []string{agent}, 0)
		return err
	}); err != nil {
		t.Fatalf("ensure the session's consumer: %v", err)
	}
	publishStored(t, owner, agent, "held")
	pull := pullSession(t, consumers, session)
	msg := next(t, pull)
	handed, err := owner.Conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open a JetStream context of the test's own: %v", err)
	}
	created, err := handed.CreateKeyValue(&nats.KeyValueConfig{Bucket: bucket})
	if err != nil {
		t.Fatalf("create the bucket: %v", err)
	}
	kv, err := OpenKeyValue(ensured, owner.Conn, owner.JS(), bucket)
	if err != nil {
		t.Fatalf("open the bucket through the client: %v", err)
	}
	watchCtx, endWatch := context.WithCancel(ctx)
	t.Cleanup(endWatch)
	watcher, err := kv.WatchKeys(watchCtx, jetstream.AllKeys)
	if err != nil {
		t.Fatalf("watch the bucket's keys: %v", err)
	}
	t.Cleanup(func() { go DrainWatcher(watcher) })
	for entry := range watcher.Updates() {
		if entry == nil {
			break
		}
	}

	srv.Stop(t)
	testwait.Until(t, "both connections to start reconnecting (the last read is the owner's status, then the session consumers')", func() ([2]nats.Status, bool) {
		read := [2]nats.Status{owner.Conn.Status(), consumers.client.Connection().Status()}
		return read, read[0] == nats.RECONNECTING && read[1] == nats.RECONNECTING
	})

	for _, row := range []struct {
		what    string
		send    func() error
		want    string
		refused bool
	}{
		{what: "an ack of a pulled message", send: msg.Ack, want: named, refused: true},
		{what: "a progress of a pulled message", send: msg.InProgress, want: named, refused: true},
		{what: "a nak of a pulled message", send: func() error { return msg.NakWithDelay(0) }, want: named, refused: true},
		{what: "a pull request", send: func() error {
			pull.remaining = 0
			_, err := pull.Next(ctx)
			return err
		}, want: named, refused: true},
		{what: "a stream read through the client's context", send: func() error {
			_, err := owner.JS().StreamInfo(Stream)
			return err
		}, want: named, refused: true},
		{what: "a consumer create through the client's context", send: func() error {
			_, err := owner.JS().AddConsumer(Stream, &nats.ConsumerConfig{Durable: "reconnecting-sends", AckPolicy: nats.AckExplicitPolicy})
			return err
		}, want: named, refused: true},
		{what: "a bucket lookup through the client's context", send: func() error {
			_, err := owner.JS().KeyValue(bucket)
			return err
		}, want: named},
		{what: "a bucket open through a context its caller handed it", send: func() error {
			_, err := OpenKeyValue(ctx, owner.Conn, handed, bucket)
			return err
		}, want: named},
		{what: "a bucket's ensure through a context its caller handed it", send: func() error {
			_, err := EnsureKeyValue(ctx, owner.Conn, handed, &nats.KeyValueConfig{Bucket: bucket})
			return err
		}, want: "KV_" + bucket + " STREAM.INFO: " + named},
		{what: "a bucket's age set through a context its caller handed it", send: func() error {
			_, err := SetKeyValueMaxAge(ctx, owner.Conn, handed, bucket, time.Hour)
			return err
		}, want: "set KV_" + bucket + " max age: KV_" + bucket + " STREAM.INFO: " + named, refused: true},
		{what: "an account read through the client's context", send: func() error {
			_, err := owner.JS().AccountInfo()
			return err
		}, want: named, refused: true},
		{what: "a bucket's create step through a context its caller handed it", send: func() error {
			sent, err := createBucket(ctx, owner.Conn, readsRefusals(owner.Conn, namedJetStream(owner.Conn, handed)),
				&nats.KeyValueConfig{Bucket: bucket + "-created"})
			if sent || !errors.Is(err, ErrNoServerVersion) {
				t.Errorf("the create step sent = %t, error = %v, want no send and ErrNoServerVersion", sent, err)
			}
			return err
		}, want: named},
		{what: "a watcher's stop, the delete of the consumer nats.go made for its watch", send: watcher.Stop, want: named, refused: true},
		{what: "a bucket's status through its handle", send: func() error {
			_, err := kv.Status()
			return err
		}, want: named, refused: true},
		{what: "a bucket's stream state through its handle", send: func() error {
			_, err := kv.ReadStreamState(ctx)
			return err
		}, want: named, refused: true},
		{what: "a bucket handle's wrap on the client's connection", send: func() error {
			_, err := WrapKeyValue(owner.Conn, created)
			return err
		}, want: "open the jetstream handle of KV bucket " + bucket + ": " + named, refused: true},
	} {
		t.Run(row.what, func(t *testing.T) {
			err := row.send()
			if err == nil {
				t.Fatal("the send reported success while NATS reconnects")
			}
			var send reconnectingSend
			if !errors.Is(err, ErrReconnecting) || err.Error() != row.want || !errors.As(err, &send) || send.refusal == nil {
				t.Fatalf("the send while NATS reconnects failed with %q (ErrReconnecting %t), want %q, ErrReconnecting carrying the error nats.go gave",
					err, errors.Is(err, ErrReconnecting), row.want)
			}
			refused := errors.Is(err, nats.ErrReconnectBufExceeded) || errors.Is(err, nats.ErrConnectionReconnecting)
			if row.refused && !refused {
				t.Errorf("the send while NATS reconnects failed with %q, which no longer carries nats.go's refusal: %v", err, send.refusal)
			}
			t.Logf("nats.go's own error: %v", send.refusal)
		})
	}
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // its connected rows' reads have a wall-clock bound, ConnLockWait.
func TestABucketCallWhoseContextEndedWhileNATSReconnectsFailsByName(t *testing.T) {
	srv, uri := testnats.Start(t)
	client, err := ConnectOwningStream([]string{uri}, answered(t)...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	conn := client.Connection()
	ends := []struct {
		what string
		ctx  func() (context.Context, context.CancelFunc)
		err  error
		want string
	}{
		{what: "a deadline that has passed", ctx: func() (context.Context, context.CancelFunc) {
			return context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
		}, err: context.DeadlineExceeded, want: "bus: NATS is reconnecting: context deadline exceeded"},
		{what: "a cancel", ctx: func() (context.Context, context.CancelFunc) {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			return ctx, cancel
		}, err: context.Canceled, want: "bus: NATS is reconnecting: context canceled"},
	}
	bounded := func(t *testing.T, ctx func() (context.Context, context.CancelFunc)) error {
		t.Helper()
		ended, cancel := ctx()
		defer cancel()
		started := false
		_, answered, err := Bounded(ended, conn, func() (struct{}, error) {
			started = true
			return struct{}{}, nil
		})
		if started || answered {
			t.Fatalf("the call started (%t) or was answered (%t) under a ctx that had ended", started, answered)
		}
		return err
	}

	for _, end := range ends {
		t.Run("connected, "+end.what, func(t *testing.T) {
			live := testwait.Context(t)
			started := false
			_, answered, err := Bounded(live, conn, func() (struct{}, error) {
				started = true
				return struct{}{}, nil
			})
			if !started || !answered || err != nil {
				t.Fatalf("control: the call under a live ctx started (%t) and was answered (%t) with %v, want it started and answered nil", started, answered, err)
			}
			if err := bounded(t, end.ctx); err != end.err {
				t.Fatalf("the call while connected failed with %q (ErrReconnecting %t), want ctx's own error %q", err, errors.Is(err, ErrReconnecting), end.err)
			}
		})
	}

	srv.Stop(t)
	testwait.Until(t, "the connection to start reconnecting (the last read is its status)",
		func() (nats.Status, bool) { status := conn.Status(); return status, status == nats.RECONNECTING })

	for _, end := range ends {
		t.Run("reconnecting, "+end.what, func(t *testing.T) {
			err := bounded(t, end.ctx)
			if !errors.Is(err, ErrReconnecting) || !errors.Is(err, end.err) || err.Error() != end.want {
				t.Fatalf("the call while NATS reconnects failed with %q (ErrReconnecting %t, %v %t), want %q",
					err, errors.Is(err, ErrReconnecting), end.err, errors.Is(err, end.err), end.want)
			}
		})
	}
}

func TestJetStreamReadsReturnWhenCanceledDuringAHeldHandshake(t *testing.T) {
	t.Parallel()
	client, hold := heldHandshakeClient(t, answered(t, WithPromptReconnect())...)
	conn := client.Connection()
	const prefix = "held-read"
	js, err := jetStreamOn(conn, 0, nats.APIPrefix(prefix))
	if err != nil {
		t.Fatalf("open the JetStream context: %v", err)
	}
	js = unwatchedJetStream(js)

	guard, release := clock.WithShownDeadline(testwait.Context(t))
	t.Cleanup(release)
	ctx, cancel := context.WithCancel(guard)
	t.Cleanup(cancel)
	opt := nats.Context(ctx)
	rows := []struct {
		name    string
		subject string
		read    func() error
	}{
		{"StreamInfo", "STREAM.INFO." + Stream, func() error { _, err := js.StreamInfo(Stream, opt); return err }},
		{"AccountInfo", "INFO", func() error { _, err := js.AccountInfo(opt); return err }},
		{"GetLastMsg", "STREAM.MSG.GET." + Stream, func() error { _, err := js.GetLastMsg(Stream, "test", opt); return err }},
		{"GetMsg", "STREAM.MSG.GET." + Stream, func() error { _, err := js.GetMsg(Stream, 1, opt); return err }},
		{"ConsumerInfo", "CONSUMER.INFO." + Stream + ".test", func() error { _, err := js.ConsumerInfo(Stream, "test", opt); return err }},
	}
	requests := make(chan string, len(rows))
	silent := testnats.Connect(t, testnats.URL(t))
	if _, err := silent.Subscribe(prefix+".>", func(m *nats.Msg) {
		select {
		case requests <- m.Subject:
		case <-ctx.Done():
		}
	}); err != nil {
		t.Fatalf("subscribe without answering the JetStream requests: %v", err)
	}
	if err := silent.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the silent subscription: %v", err)
	}

	rowAnswers := make([]<-chan error, 0, len(rows))
	for _, row := range rows {
		answer := make(chan error, 1)
		go func() { answer <- row.read() }()
		want := prefix + "." + row.subject
		if got := testwait.Receive(t, "the silent subscriber to receive "+row.name+" on "+want, requests); got != want {
			t.Fatalf("%s: the silent subscriber received %q, want %q", row.name, got, want)
		}
		rowAnswers = append(rowAnswers, answer)
	}

	hold.HoldReconnectUntilEnded(t, conn)
	cancel()
	for i, answer := range rowAnswers {
		what := rows[i].name + " to answer after cancellation during the held handshake"
		if err := testwait.Receive(t, what, answer); !errors.Is(err, context.Canceled) || !errors.Is(err, ErrReconnecting) {
			t.Errorf("%s answered %v, want ErrReconnecting wrapping %v", rows[i].name, err, context.Canceled)
		}
	}
	testnats.RequireLockHeld(t, conn)
}

// If this test fails because it is brittle, delete it.
func TestAVersionRefusalOnAConnectionThatReconnectedSinceIsReadAsUnsent(t *testing.T) {
	conn := testnats.Connect(t, testnats.URL(t))
	closed := testnats.Connect(t, testnats.URL(t))
	closed.Close()
	for _, row := range []struct {
		name   string
		conn   *nats.Conn
		err    error
		unsent bool
	}{
		{"no server version on a connection connected again", conn, ErrNoServerVersion, true},
		{"control: no server version on a closed connection", closed, ErrNoServerVersion, false},
		{"control: another refusal on a connected connection", conn, errors.New("refused"), false},
	} {
		t.Run(row.name, func(t *testing.T) {
			named := namedOn(t.Context(), row.conn, row.err)
			if got := refusedUnsent(named); got != row.unsent || errors.Is(named, ErrReconnecting) != row.unsent {
				t.Fatalf("namedOn(%v) = %v, read as refused before its send: %t, want %t", row.err, named, got, row.unsent)
			}
			if !errors.Is(named, row.err) {
				t.Fatalf("namedOn(%v) = %v, which no longer holds the refusal", row.err, named)
			}
		})
	}
}

func TestARequestThatMayHaveGoneOutIsNamedAsLostAndNotAsUnsentWhileNatsReconnects(t *testing.T) {
	t.Parallel()
	client, hold := heldClient(t)
	t.Cleanup(hold.Restore)
	conn := client.Connection()
	const subject = "reconnecting.may-have-gone-out"
	cancelled := maybeSent{context.Canceled}
	if got := namedOn(testwait.Context(t), conn, cancelled); got != error(cancelled) {
		t.Errorf("control: namedOn(%v) = %v on a connected client, want the error as it is", cancelled, got)
	}
	late := client.confirmFlushed(testwait.Context(t), client.ownFlushClock(), conn, subject, connState{}, time.Now().Add(-time.Second))
	reconnecting := conn.StatusChanged(nats.RECONNECTING)
	hold.Cut()
	testwait.Receive(t, "the client's RECONNECTING once the hold cut its connection", reconnecting)
	for _, row := range []struct {
		name string
		err  error
		want error
	}{
		{name: "a publish left waiting for nats.go's lock", err: flushFailed{subject: subject, err: context.Canceled}, want: ErrRequestLostWithConnection},
		{name: "a publish across a reconnect", err: confirmedAcross(subject, connState{connected: true}, connState{}), want: ErrRequestLostWithConnection},
		{name: "a window that ended after the publish", err: late, want: ErrRequestLostWithConnection},
		{name: "a wait for the answer", err: maybeSent{context.DeadlineExceeded}, want: ErrRequestLostWithConnection},
		{name: "a wait for the answer that its caller cancels", err: cancelled, want: ErrRequestLostWithConnection},
		{name: "control: a window that ended before the publish", err: windowEndedBeforePublish{context.DeadlineExceeded}, want: ErrReconnecting},
		{name: "control: the server's answer that nobody listens", err: nats.ErrNoResponders, want: ErrReconnecting},
	} {
		t.Run(row.name, func(t *testing.T) {
			got := namedOn(t.Context(), conn, row.err)
			lost := row.want == ErrRequestLostWithConnection
			if errors.Is(got, ErrRequestLostWithConnection) != lost || errors.Is(got, ErrReconnecting) == lost || RequestUnsent(got) || !errors.Is(got, row.err) {
				t.Errorf("namedOn(%v) = %v (unsent: %t), want it named %q alone, with the error kept", row.err, got, RequestUnsent(got), row.want)
			}
		})
	}
	lost := namedOn(testwait.Context(t), conn, cancelled)
	hold.Restore()
	if !Reconnected(testwait.Context(t), lost) {
		t.Errorf("Reconnected(%v) = false once the client's connection was back, want true: a caller goes on with its work then", lost)
	}
}

func TestAFaultThatIsNoMissingMessageStillEndsAStoredRead(t *testing.T) {
	t.Parallel()
	defer func() {
		if failure := recover(); failure == nil {
			t.Error("a read that broke on an index gave an ordinary error")
		}
	}()
	var none []*nats.RawStreamMsg
	_, err := messageOrError(func() (*nats.RawStreamMsg, error) { return none[len(none)], nil })
	t.Errorf("the read went on with %v", err)
}

func TestAStoredReadWhoseAnswerHoldsNoMessageIsAnError(t *testing.T) {
	t.Parallel()
	conn := testnats.Connect(t, testnats.URL(t))
	const prefix = "no-message"
	testnats.RespondOn(t, conn, prefix+".STREAM.MSG.GET."+Stream, `{"stream":"KV_OTHER","seq":77}`)
	js, err := JetStreamOn(conn, nats.APIPrefix(prefix))
	if err != nil {
		t.Fatal(err)
	}
	for name, read := range map[string]func() (*nats.RawStreamMsg, error){
		"GetMsg":     func() (*nats.RawStreamMsg, error) { return js.GetMsg(Stream, 1, nats.Context(testwait.Context(t))) },
		"GetLastMsg": func() (*nats.RawStreamMsg, error) { return js.GetLastMsg(Stream, "test") },
	} {
		if message, err := read(); message != nil || !errors.Is(err, jetstream.ErrInvalidJetStreamResponse) {
			t.Errorf("%s got the answer to a write and gave %+v, %v; want ErrInvalidJetStreamResponse", name, message, err)
		}
	}
}
