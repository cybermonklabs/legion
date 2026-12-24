package bus

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A JetStream send made while nats.go reconnects the connection fails at once by name, at the one
// place its kind of send names its error: an answer to a pulled message (sessionAck), a session
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// consumer's pull request (SessionPull.pull), a request through the client's JetStream context or
// through a context a caller hands a bucket call (namedRequests), and a call through a bucket's
// handle (watchedOn): its status, its stream's state, the open of its jetstream handle, and a
// watcher's stop, the delete of the consumer nats.go made for the watch, which nats.go sends
// through a context of its own. Each error is ErrReconnecting, reads `bus: NATS is reconnecting`
// and nothing more, so nothing named it twice, and still unwraps to the error nats.go gave. Most
// sends nats.go refuses with "nats: outbound buffer limit exceeded", since the client keeps no
// reconnect buffer. A KV bucket's lookup it refuses before it sends, with "nats: key-value requires
// at least server version 2.6.2", since a reconnecting connection reports no server version; the
// context names that from the connection's state. EnsureKeyValue's create of a bucket's stream
// (createBucket, over createBucketStream) makes nats.go's requests one at a time: its account read
// is a request of the context, and its own check of the server's version refuses as nats.go's
// does, which the step names from the connection's state too.
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// consumer's pull request (SessionPull.pull), and a request through the client's JetStream
// context or through a context a caller hands a bucket call (namedRequests). Each error is
// ErrReconnecting, reads `bus: NATS is reconnecting` and nothing more, so nothing named it twice,
// and still unwraps to the error nats.go gave. Most sends nats.go refuses with "nats: outbound
// buffer limit exceeded", since the client keeps no reconnect buffer. A KV bucket's lookup it
// refuses before it sends, with "nats: key-value requires at least server version 2.6.2", since a
// reconnecting connection reports no server version; the context names that from the
// connection's state. EnsureKeyValue's create of a bucket's stream (createBucket, over
// createBucketStream) makes nats.go's requests one at a time: its account read is a request of
// the context, and its own check of the server's version refuses as nats.go's does, which the
// step names from the connection's state too.
=======
// consumer's pull request (SessionPull.pull), and a request through the client's JetStream
// context or through a context a caller hands a bucket call (namedRequests). Each error is
// ErrReconnecting, reads `bus: NATS is reconnecting` and nothing more, so nothing named it twice,
// and still unwraps to the error nats.go gave. Most sends nats.go refuses with "nats: outbound
// buffer limit exceeded", since the client keeps no reconnect buffer. A KV bucket's lookup it
// refuses before it sends, with "nats: key-value requires at least server version 2.6.2", since a
// reconnecting connection reports no server version; the context names that from the
// connection's state.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
func TestAJetStreamSendWhileNATSReconnectsFailsByName(t *testing.T) {
	t.Parallel()
	const (
		named   = "bus: NATS is reconnecting"
		session = "ses_reconnecting_sends"
		bucket  = "reconnecting-sends"
	)
	srv, uri := testnats.Start(t)
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	owner, err := ConnectOwningStream([]string{uri}, answered(t)...)
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	owner, err := ConnectOwningStream([]string{uri})
=======
	testnats.Provisioned(t, uri, testnats.WithMaxBytesCap(testnats.FixtureMaxBytesCap))
	owner, err := Connect([]string{uri})
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(owner.Close)
	consumers, err := ConnectSessionConsumers([]string{uri}, 0, nil, answered(t)...)
	if err != nil {
		t.Fatalf("connect session consumers: %v", err)
	}
	t.Cleanup(consumers.Close)
	// The rows' sends take no bound: each fails at once while NATS reconnects, which is what the row
	// reads. The ensure before the stop is waited for under the shared wait's context, and made again
	// when it sent nothing because the session consumers' client read its connection down
	// (madeAgainOnceBack).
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
	// A context of the caller's own, as the listener opens its spent-proof bucket through one
	// (cmd/listener/brokerauth.go): nothing names its requests until a bucket call is handed it.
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
		what string
		send func() error
		want string
		// refused is whether nats.go refused the send at its reconnect buffer, rather than
		// answering it with words of its own before it sent anything.
		refused bool
	}{
		{what: "an ack of a pulled message", send: msg.Ack, want: named, refused: true},
		{what: "a progress of a pulled message", send: msg.InProgress, want: named, refused: true},
		{what: "a nak of a pulled message", send: func() error { return msg.NakWithDelay(0) }, want: named, refused: true},
		{what: "a pull request", send: func() error {
			// The pull's request in flight has delivered all it may, so Next sends the next.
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
		{what: "a start's bucket open through a context its caller handed it", send: func() error {
			_, err := OpenKeyValueAtStart(ctx, owner.Conn, handed, bucket)
			return err
		}, want: "KV_" + bucket + " STREAM.INFO: " + named},
		{what: "an account read through the client's context", send: func() error {
			_, err := owner.JS().AccountInfo()
			return err
		}, want: named, refused: true},
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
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
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
		{what: "a bucket's create step through a context its caller handed it", send: func() error {
			return createBucket(ctx, owner.Conn, readsRefusals(owner.Conn, namedJetStream(owner.Conn, handed)),
				&nats.KeyValueConfig{Bucket: bucket + "-created"})
		}, want: named},
=======
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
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

// A bucket call whose caller's ctx had ended before the call started sends nothing. While NATS
// reconnects, its error says why the bus did not answer: ErrReconnecting with ctx's error,
// `bus: NATS is reconnecting: context deadline exceeded`, as for a ctx that ends in the call's
// wait for the connection (Bounded). While the connection is up, the error is ctx's own. The
// listener's routes answer such an error, and its session filter fence logs it
// (cmd/listener/session_filter_fence.go). With ctx's own error, that line would read `context
// deadline exceeded` once in each outage and name no reconnect.
//
// The control: while the connection is up, the same call under a live ctx starts and is answered,
// so a call that started under an ended ctx would be seen.
func TestABucketCallWhoseContextEndedWhileNATSReconnectsFailsByName(t *testing.T) {
	// Not parallel: its connected rows' reads have a wall-clock bound, ConnLockWait.
	srv, uri := testnats.Start(t)
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	client, err := ConnectOwningStream([]string{uri}, answered(t)...)
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	client, err := ConnectOwningStream([]string{uri})
=======
	testnats.Provisioned(t, uri, testnats.WithMaxBytesCap(testnats.FixtureMaxBytesCap))
	client, err := Connect([]string{uri})
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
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
	// bounded makes one bucket call under the ended ctx that ctx returns, and requires that the
	// call never started.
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
			// The control's bound is the shared wait's, not a span of the row's own: a loaded machine
			// only delays a call made while the connection is up.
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

// A JetStream read already waiting for a reply must return when its context ends. nats.go
// needs its connection lock to remove the pending reply, but a reconnect can still hold it.
func TestJetStreamReadsReturnWhenCanceledDuringAHeldHandshake(t *testing.T) {
	t.Parallel()
	client, hold := heldHandshakeClient(t, answered(t, WithPromptReconnect())...)
	conn := client.Connection()
	const prefix = "held-read"
	js, err := JetStreamOn(conn, nats.APIPrefix(prefix))
	if err != nil {
		t.Fatalf("open the JetStream context: %v", err)
	}
	// The client owns conn, so a context JetStreamOn builds ends a read at the drop the hold makes
	// (TestALegacyJetStreamWrapperRequestEndsAtTheDrop), before cancel. The unwatched context, the
	// stream ensure's (unwatchedJetStream), keeps the path this row is for: namedRequests' naming of
	// a read its context ended while nats.go holds the reconnect's handshake.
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
	if err := silent.FlushWithContext(guard); err != nil {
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
