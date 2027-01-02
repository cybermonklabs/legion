package bus

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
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
		{what: "an account read through the client's context", send: func() error {
			_, err := owner.JS().AccountInfo()
			return err
		}, want: named, refused: true},
		{what: "a bucket's create step through a context its caller handed it", send: func() error {
			answer, err := createBucketStream(ctx, owner.Conn, readsRefusals(owner.Conn, namedJetStream(owner.Conn, handed)),
				&nats.KeyValueConfig{Bucket: bucket + "-created"})
			if answer.sent || !errors.Is(err, ErrNoServerVersion) {
				t.Errorf("the create step sent = %t, error = %v, want no send and ErrNoServerVersion", answer.sent, err)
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

type countedStreamWrites struct {
	nats.JetStreamContext
	creates, updates atomic.Int32
}

func (j *countedStreamWrites) AddStream(cfg *nats.StreamConfig, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	j.creates.Add(1)
	return j.JetStreamContext.AddStream(cfg, opts...)
}

func (j *countedStreamWrites) UpdateStream(cfg *nats.StreamConfig, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	j.updates.Add(1)
	return j.JetStreamContext.UpdateStream(cfg, opts...)
}

func TestAStartsStreamReadThatNATSRefusesUntilTheGuardFailsByName(t *testing.T) {
	t.Parallel()
	const bucket = "envoy_refused_until_the_guard"
	for _, row := range []struct {
		name, prefix, refusal string
		refused               func(err error) bool
		call                  func(ctx context.Context, conn *nats.Conn, js nats.JetStreamContext) error
	}{
		{
			name:    "EnsureKeyValue",
			prefix:  "KV_" + bucket + " STREAM.INFO: ",
			refusal: "the bus's refusal of a connection that reports no server version (ErrNoServerVersion)",
			refused: func(err error) bool { return errors.Is(err, ErrNoServerVersion) },
			call: func(ctx context.Context, conn *nats.Conn, js nats.JetStreamContext) error {
				_, err := EnsureKeyValue(ctx, conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
				return err
			},
		},
		{
			name:    "SetKeyValueMaxAge",
			prefix:  "set KV_" + bucket + " max age: KV_" + bucket + " STREAM.INFO: ",
			refusal: "nats.go's refusal (ErrReconnectBufExceeded or ErrConnectionReconnecting)",
			refused: func(err error) bool {
				return errors.Is(err, nats.ErrReconnectBufExceeded) || errors.Is(err, nats.ErrConnectionReconnecting)
			},
			call: func(ctx context.Context, conn *nats.Conn, js nats.JetStreamContext) error {
				_, err := SetKeyValueMaxAge(ctx, conn, js, bucket, time.Hour)
				return err
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			start := time.Now()
			fake := clocktest.New(start)
			client, server := ownServerClient(t, WithClock(fake), WithStartHangGuard(startHangGuard))
			conn := client.Connection()
			handed, err := conn.JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatalf("open a JetStream context of the test's own: %v", err)
			}
			cutUntilDisconnected(t, client, server)
			writes := &countedStreamWrites{JetStreamContext: handed}
			ended := runCall(func() (struct{}, error) { return struct{}{}, row.call(context.Background(), conn, writes) })
			guard := start.Add(startHangGuard)
			testwait.UntilBeforeAnswer(t, fmt.Sprintf("the start's hang guard to be armed for %s on the start's clock", guard), row.name, ended.done, func() ([]time.Time, bool) {
				armed := fake.Armed()
				return armed, slices.ContainsFunc(armed, guard.Equal)
			})
			for wait := start.Add(RequestTimeout); ; wait = wait.Add(RequestTimeout) {
				testwait.UntilBeforeAnswer(t, fmt.Sprintf("the refused read to wait for its connection until %s on the start's clock", wait), row.name, ended.done, func() ([]time.Time, bool) {
					armed := fake.Armed()
					return armed, slices.ContainsFunc(armed, wait.Equal)
				})
				if !wait.Before(guard) {
					break
				}
				fake.Set(wait)
			}
			endsOnlyAt(t, fake, guard, "the start's hang guard", ended.done)
			err = ended.err
			if err == nil || !strings.HasPrefix(err.Error(), row.prefix) || !strings.Contains(err.Error(), "nothing was sent") ||
				!errors.Is(err, errHangGuard) || !errors.Is(err, ErrReconnecting) || !row.refused(err) {
				t.Fatalf("%s while NATS stayed down = %v, want it named %q, saying nothing was sent, and ending at the start's hang guard with ErrReconnecting and %s in its chain",
					row.name, err, row.prefix, row.refusal)
			}
			if creates, updates := writes.creates.Load(), writes.updates.Load(); creates != 0 || updates != 0 {
				t.Fatalf("%s while NATS stayed down sent %d creates and %d updates, want none: its read of the stream was never answered", row.name, creates, updates)
			}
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

func reconnectingConnection(t *testing.T) (*Client, *nats.Conn) {
	t.Helper()
	client, hold, gate := redialGatedClient(t)
	conn := client.Connection()
	testwait.Receive(t, "the drop to leave the connection reconnecting, its redial held at the gate", runHeld(func() error {
		dropAtGate(hold, gate, conn)
		return nil
	}))
	if !connecting(conn) {
		t.Fatalf("control: the connection reads %v after the drop, want it reconnecting", conn.Status())
	}
	return client, conn
}

func lockHeldConnection(t *testing.T) *nats.Conn {
	t.Helper()
	client, hold := heldHandshakeClient(t)
	conn := client.Connection()
	hold.HoldWriteLock(t, conn)
	return conn
}

func TestAnAnswerIsNotNamedReconnectingWhileTheConnectionReconnects(t *testing.T) {
	t.Parallel()
	_, conn := reconnectingConnection(t)
	for _, answer := range []error{notEnabledAnswer, grantRefusalOf(updateSubject("envoy_named"))} {
		ctx, cancel := context.WithTimeout(testwait.Context(t), RequestTimeout)
		named := namedOn(ctx, conn, answer)
		cancel()
		if named != answer {
			t.Errorf("namedOn(%v) while the connection reconnects = %v, want the answer as it is", answer, named)
		}
	}
}

func TestATimeoutWhoseStatusReadDoesNotAnswerSaysTheStateDidNotAnswer(t *testing.T) {
	t.Parallel()
	conn := lockHeldConnection(t)
	ctx, cancel := context.WithTimeout(testwait.Context(t), 50*time.Millisecond)
	defer cancel()
	named := namedOn(ctx, conn, nats.ErrTimeout)
	var labelled reconnectingSend
	if !errors.As(named, &labelled) || labelled.conn != conn || !errors.Is(named, ErrReconnecting) || !errors.Is(named, nats.ErrTimeout) {
		t.Fatalf("a timeout named while the connection's lock is held = %v, want ErrReconnecting on its connection, holding the timeout", named)
	}
	if text := named.Error(); !strings.Contains(text, "did not answer") || strings.Contains(text, ErrReconnecting.Error()) {
		t.Fatalf("a timeout whose status read did not answer reads %q, want it to say the connection's state did not answer, not %q", text, ErrReconnecting)
	}
}

func TestACancelledWaitWhoseStatusReadDoesNotAnswerNamesTheCancelledWait(t *testing.T) {
	t.Parallel()
	conn := lockHeldConnection(t)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	cancel()
	sessions := &streamRead{client: &Client{Conn: conn}, done: make(chan struct{})}
	_, read := sessions.wait(ctx)
	for what, named := range map[string]error{"namedOn": namedOn(ctx, conn, ctx.Err()), "a session stream read's wait": read} {
		if !errors.Is(named, ErrReconnecting) || !errors.Is(named, context.Canceled) {
			t.Errorf("%s of a cancelled wait while the connection's lock is held = %v, want ErrReconnecting holding context.Canceled", what, named)
		}
		if text := named.Error(); !strings.Contains(text, "wait ended") || strings.Contains(text, ErrReconnecting.Error()) {
			t.Errorf("%s of a cancelled wait whose status read did not answer reads %q, want it to name the ended wait, not %q", what, text, ErrReconnecting)
		}
	}
}

type answeringStreamInfo struct {
	nats.JetStreamContext
	answer error
	reads  atomic.Int32
}

func (j *answeringStreamInfo) StreamInfo(stream string, _ ...nats.JSOpt) (*nats.StreamInfo, error) {
	if j.reads.Add(1) == 1 && j.answer != nil {
		return nil, j.answer
	}
	return servingStreamInfo(stream), nil
}

func leaderWaitedNoConnection[T any](t *testing.T, fake *clocktest.Fake, start time.Time, waited *running[T]) {
	t.Helper()
	waitCap := start.Add(RequestTimeout)
	if untilOrEnded(t, "the leader wait to end", waited.ended, func() bool { return slices.ContainsFunc(fake.Armed(), waitCap.Equal) }) {
		t.Fatalf("the leader wait armed its wait for the connection (%s on the start's clock) after a read the server answered, want the next step without that wait", waitCap)
	}
}

func TestAReadTheServerAnsweredWhileNATSReconnectsEndsTheLeaderWait(t *testing.T) {
	t.Parallel()
	_, conn := reconnectingConnection(t)
	reads := &answeringStreamInfo{answer: notEnabledAnswer}
	js := namedRequests{JetStreamContext: reads, conn: conn, unwatched: true}
	start := time.Now()
	fake := clocktest.New(start)
	waited := runCall(func() (struct{}, error) {
		return struct{}{}, awaitStreamLeader(startReads(testwait.Context(t), fake), slog.New(slog.DiscardHandler), js, afterOpen, "KV_envoy_answered_read")
	})
	leaderWaitedNoConnection(t, fake, start, waited)
	if err := waited.err; !errors.Is(err, notEnabledAnswer) || errors.Is(err, ErrReconnecting) || reads.reads.Load() != 1 {
		t.Fatalf("the leader wait whose read the server answered while NATS reconnected = %v after %d reads, want that answer after one read, not ErrReconnecting", err, reads.reads.Load())
	}
}

func TestALimitedReadTheServerAnsweredWhileNATSReconnectsSetsTheLimitBack(t *testing.T) {
	t.Parallel()
	_, conn := reconnectingConnection(t)
	js := namedRequests{JetStreamContext: &answeringStreamInfo{answer: notEnabledAnswer}, conn: conn, unwatched: true}
	limit := &readLimit{first: firstReadLimit, limit: 4 * firstReadLimit, clock: clocktest.New(time.Now())}
	_, _, answered, err := limitedRead(testwait.Context(t), limit, func() (*nats.StreamInfo, error) { return js.StreamInfo("KV_envoy_answered_read") })
	if !answered || !errors.Is(err, notEnabledAnswer) || limit.limit != firstReadLimit {
		t.Fatalf("a read the server answered while NATS reconnected answered %t with %v and left the limit at %s, want the answer and the limit set back to %s", answered, err, limit.limit, firstReadLimit)
	}
}

func TestAStreamReadTheServerAnsweredNotFoundWhileNATSReconnectsReadsAsNoStream(t *testing.T) {
	t.Parallel()
	client, conn := reconnectingConnection(t)
	notFound := &nats.APIError{Code: 404, ErrorCode: nats.JSErrCodeStreamNotFound, Description: "stream not found"}
	client.mu.Lock()
	client.js = namedRequests{JetStreamContext: &answeringStreamInfo{answer: notFound}, conn: conn}
	client.mu.Unlock()
	ctx, cancel := context.WithTimeout(testwait.Context(t), RequestTimeout)
	defer cancel()
	if exists, err := client.StreamExists(ctx); exists || err != nil {
		t.Fatalf("a stream read the server answered not found while NATS reconnected = %t, %v, want false and nil", exists, err)
	}
}

func TestAReadAnsweredNotFoundWhileNATSReconnectsDoesNotWaitForTheConnectionBeforeTheNextRead(t *testing.T) {
	t.Parallel()
	_, conn := reconnectingConnection(t)
	notFound := &nats.APIError{Code: 404, ErrorCode: nats.JSErrCodeStreamNotFound, Description: "stream not found"}
	reads := &answeringStreamInfo{answer: notFound}
	js := namedRequests{JetStreamContext: reads, conn: conn, unwatched: true}
	start := time.Now()
	fake := clocktest.New(start)
	waited := runCall(func() (struct{}, error) {
		return struct{}{}, awaitStreamLeader(startReads(testwait.Context(t), fake), slog.New(slog.DiscardHandler), js, afterCreate, "KV_envoy_not_applied")
	})
	leaderWaitedNoConnection(t, fake, start, waited)
	if err := waited.err; err != nil || reads.reads.Load() != 2 {
		t.Fatalf("the leader wait whose first read the server answered not found while NATS reconnected = %v after %d reads, want nil after two: the member had not applied the create, so the next read waits for no connection", err, reads.reads.Load())
	}
}

func TestARoomSendOnAClosedConnectionSaysTheConnectionIsClosed(t *testing.T) {
	t.Parallel()
	client := testServerClient(t)
	rooms, err := NewRooms(client, [][]byte{make([]byte, 32)})
	if err != nil {
		t.Fatalf("open rooms on the client: %v", err)
	}
	closeClient(t, client)
	err = rooms.Publish(RoomSubjectPrefix+"doc.kind", []byte("sent on a closed connection"))
	if !errors.Is(err, ErrReconnecting) || !errors.Is(err, nats.ErrConnectionClosed) {
		t.Fatalf("a room send on a closed connection = %v, want ErrReconnecting holding %v", err, nats.ErrConnectionClosed)
	}
	if text := err.Error(); !strings.Contains(text, "closed") || strings.Contains(text, ErrReconnecting.Error()) {
		t.Fatalf("a room send on a closed connection reads %q, want it to say the connection is closed, not %q", text, ErrReconnecting)
	}
}
