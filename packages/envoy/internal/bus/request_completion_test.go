package bus

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestARequestWatchJoinsItsChildWhileTransportStaysHeld(t *testing.T) {
	client, hold := heldHandshakeClient(t)
	conn := client.Connection()
	watch := client.watchConnection()
	thaw := hold.HoldWriteLock(t, conn)
	defer thaw()
	ctx, cancel := context.WithCancel(context.Background())
	bounded, stop := watch.bound(ctx)
	client.mu.Lock()
	defer client.mu.Unlock()
	client.connectionChangedLocked()
	cancel()
	done := make(chan struct{})
	go func() {
		stop()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(heldBound + heldMargin):
		t.Fatal("request cancellation did not join its connection-watch child")
	}
	if !errors.Is(bounded.Err(), context.Canceled) {
		t.Fatalf("watch cancellation: %v", bounded.Err())
	}
	testnats.RequireLockHeld(t, conn)
}

func TestAMetadataReadFinishesWithoutAChildAfterItsGrace(t *testing.T) {
	client, hold := heldHandshakeClient(t)
	conn := client.Connection()
	thaw := hold.HoldWriteLock(t, conn)
	defer thaw()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	start := time.Now()
	_, answered := readWithin(ctx, conn.ConnectionStateWithContext)
	if answered {
		t.Fatal("a transport-held read reported an observation")
	}
	if time.Since(start) < time.Duration(readFloor.Load()) {
		t.Fatal("the context-end connection-read grace was lost")
	}
	testnats.RequireLockHeld(t, conn)
	thaw()
	state, err := conn.ConnectionStateWithContext(context.Background())
	if err != nil || state.Status != nats.CONNECTED {
		t.Fatalf("fresh observation after cancellation: %+v, %v", state, err)
	}
}

func TestARefusedWatchOwnsItsLateConstructionThroughRetirement(t *testing.T) {
	const key = "held"
	subject := watchRefusalCreate("named", "$KV."+watchRefusalBucket+"."+key)
	client, held, answers := startHeldWatchWith(t, subject, func(ctx context.Context, kv KeyValue) (jetstream.KeyWatcher, error) {
		return kv.WatchKeys(ctx, key)
	})
	refuse(t, client, subject)
	got := testwait.Receive(t, "the held watch's refusal", answers)
	if !errors.Is(got.err, ErrPublishDenied) || got.watcher != nil {
		t.Fatalf("held watch: %v, %v", got.watcher, got.err)
	}
	life := lifeOf(client.Connection())
	life.mu.Lock()
	retiring, owned := life.retiring, life.work != nil
	life.mu.Unlock()
	if retiring == 0 || !owned {
		t.Fatal("the refused watch dropped its still-running construction owner")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if work, err := life.beginWork(ctx); work != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled admission during retirement: %v, %v", work, err)
	}
	held.release()
	built := testwait.Receive(t, "the late real watch construction", held.built)
	if built.err != nil || built.watcher == nil {
		t.Fatalf("late construction: %v, %v", built.watcher, built.err)
	}
	if !watcherEnds(t, built.watcher) {
		t.Fatal("the late watcher did not lose local delivery interest")
	}
	testwait.Until(t, "the construction, stop, delete and drain owners to finish", func() (string, bool) {
		life.mu.Lock()
		defer life.mu.Unlock()
		return "retirement still owns work", life.work == nil && life.retiring == 0
	})
	kv, err := OpenKeyValue(testwait.Context(t), client.Connection(), client.JS(), watchRefusalBucket)
	if err != nil {
		t.Fatal(err)
	}
	watcher, err := kv.WatchKeys(testwait.Context(t), "fresh")
	if err != nil {
		t.Fatal(err)
	}
	stopWatch(watcher)
}

func TestAConnectionLifeStopsWithoutAnotherClockTick(t *testing.T) {
	client, _ := heldHandshakeClient(t, WithClock(clocktest.Held()))
	life := lifeOf(client.Connection())
	client.Connection().Close()
	testwait.Receive(t, "the connection-life check to finish without a clock tick", life.watched)
	testwait.Until(t, "the completed connection life to leave its registry", func() (string, bool) {
		connLives.mu.Lock()
		defer connLives.mu.Unlock()
		return "the closed life is still registered", connLives.of[life.conn] != life
	})
	late := lifeOf(life.conn)
	testwait.Receive(t, "a life registered after close to stop without a clock tick", late.watched)
	work := life.retiringWork()
	connLives.mu.Lock()
	registered := connLives.of[life.conn] == work.life
	connLives.mu.Unlock()
	if !registered {
		t.Fatal("a retirement racing closed-life removal lost its connection owner")
	}
	work.finish()
}

func TestARequestWatchCancelJoinsItsExistingChild(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client := &Client{Conn: &nats.Conn{}}
		entered, release := make(chan struct{}), make(chan struct{})
		client.watchWentOn = func() {
			close(entered)
			<-release
		}
		watch := client.watchConnection()
		_, stop := watch.bound(context.Background())
		client.mu.Lock()
		client.connectionChangedLocked()
		client.mu.Unlock()
		<-entered
		done := make(chan struct{})
		go func() {
			stop()
			close(done)
		}()
		synctest.Wait()
		select {
		case <-done:
			t.Error("cancel returned while its existing child still owned the observation")
		default:
		}
		close(release)
		<-done
	})
}

func TestAReplySetupCanceledBehindTransportRetainsNoInbox(t *testing.T) {
	client, hold := heldHandshakeClient(t)
	conn := client.Connection()
	before := conn.NumSubscriptions()
	thaw := hold.HoldWriteLock(t, conn)
	defer thaw()
	for _, bounded := range []bool{false, true} {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		answered := make(chan error, 1)
		go func() {
			replies, err := subscribeReplies(ctx, conn, conn.NewInbox(), bounded)
			if replies.subscription != nil {
				endReplies(replies.subscription)
			}
			answered <- err
		}()
		select {
		case err := <-answered:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("canceled setup (bounded %t): %v", bounded, err)
			}
		case <-time.After(heldBound + heldMargin):
			t.Fatal("reply setup survived its canceled acquisition")
		}
	}
	testnats.RequireLockHeld(t, conn)
	thaw()
	if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	if got := conn.NumSubscriptions(); got != before {
		t.Fatalf("canceled reply setup left %d late inboxes", got-before)
	}
}

func TestAConfirmedSendCanceledDuringAcquisitionPublishesNothing(t *testing.T) {
	client, hold := heldHandshakeClient(t)
	conn := client.Connection()
	before := conn.Stats().OutMsgs
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	var thaw func()
	err := client.publishConfirmed(ctx, conn, &nats.Msg{Subject: "ownership.unsent"}, func(msg *nats.Msg) error {
		thaw = hold.HoldWriteLock(t, conn)
		defer thaw()
		cancel()
		err := conn.PublishMsgWithContext(ctx, msg)
		testnats.RequireLockHeld(t, conn)
		return err
	})
	if !errors.Is(err, ErrWindowEndedBeforePublish) || !errors.Is(err, context.Canceled) ||
		errors.Is(err, ErrPublishUnconfirmed) {
		t.Fatalf("canceled unsent publication: %v", err)
	}
	if thaw == nil {
		t.Fatal("the publication did not reach the acquisition control")
	}
	if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	if sent := conn.Stats().OutMsgs - before; sent != 0 {
		t.Fatalf("the canceled acquisition published %d late messages", sent)
	}
}

type heldCompletionStop struct {
	jetstream.KeyWatcher
	entered chan struct{}
	release <-chan struct{}
}

func (w heldCompletionStop) Stop() error {
	err := w.KeyWatcher.Stop()
	close(w.entered)
	<-w.release
	return err
}

func TestAWatchRetirementOwnsStopAfterItsUpdatesClose(t *testing.T) {
	client, _ := heldHandshakeClient(t)
	conn := client.Connection()
	ctx := testwait.Context(t)
	kv, err := EnsureKeyValue(ctx, conn, client.JS(), &nats.KeyValueConfig{
		Bucket: "request_completion_retirement", Storage: nats.MemoryStorage,
	})
	if err != nil {
		t.Fatal(err)
	}
	watcher, err := kv.WatchKeys(ctx, "held")
	if err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	defer close(release)
	entered := make(chan struct{})
	stopped, finished := kv.retireReadAside(heldCompletionStop{
		KeyWatcher: watcher, entered: entered, release: release,
	}, watcher.Updates())
	testwait.Receive(t, "the actual watch stop before its held completion", entered)
	if !watcherEnds(t, watcher) {
		t.Fatal("the stopped watch kept its updates open")
	}
	select {
	case <-stopped:
		t.Fatal("the stop completed before its existing owner returned")
	case <-finished:
		t.Fatal("closed updates released an unfinished stop owner")
	default:
	}
	before := conn.NumSubscriptions()
	waiting, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
	defer cancel()
	starting := make(chan struct{}, 1)
	next, err := kv.watchRefused(waiting, kv.watchCreate([]string{"next"}), func(ctx context.Context) (jetstream.KeyWatcher, error) {
		starting <- struct{}{}
		return kv.watch.Watch(ctx, "next")
	})
	if next != nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a new watch passed unfinished retirement: %v, %v", next, err)
	}
	select {
	case <-starting:
		t.Fatal("unfinished retirement allowed another real watch construction")
	default:
	}
	if got := conn.NumSubscriptions(); got != before {
		t.Fatalf("waiting for retirement added %d subscriptions", got-before)
	}
	release <- struct{}{}
	testwait.Receive(t, "the whole watch retirement to finish", finished)
	next, err = kv.WatchKeys(ctx, "next")
	if err != nil {
		t.Fatal(err)
	}
	go DrainWatcher(next)
	if err := next.Stop(); err != nil {
		t.Fatal(err)
	}
}

func TestAMetadataReadKeepsAReadyAnswerAfterCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	state, answered := readWithin(ctx, (&nats.Conn{}).ConnectionStateWithContext)
	if !answered || state.Status != nats.DISCONNECTED {
		t.Fatalf("an ended context lost its ready metadata answer: %+v, %t", state, answered)
	}
}

func TestABoundedBesideJoinsItsWatchAcquisition(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		entered, canceled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
		done := make(chan struct{})
		var value int
		var answered bool
		var err error
		go func() {
			defer close(done)
			value, answered, err = boundedBeside(context.Background(), func(ctx context.Context) connWatch {
				close(entered)
				<-ctx.Done()
				close(canceled)
				<-release
				return connWatch{}
			}, func() (int, error) {
				<-entered
				return 7, nil
			})
		}()
		<-canceled
		synctest.Wait()
		select {
		case <-done:
			t.Error("the ready call left its watch acquisition running")
		default:
		}
		close(release)
		<-done
		if value != 7 || !answered || err != nil {
			t.Fatalf("the ready call: %d, %t, %v", value, answered, err)
		}
	})
}

func TestAConfirmedSendKeepsANativeContextErrorAmbiguous(t *testing.T) {
	client, _ := heldHandshakeClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	err := client.publishConfirmed(ctx, client.Connection(), &nats.Msg{Subject: "ownership.ambiguous"}, func(*nats.Msg) error {
		cancel()
		return context.Canceled
	})
	if !errors.Is(err, context.Canceled) || errors.Is(err, ErrWindowEndedBeforePublish) {
		t.Fatalf("a native write's context error was relabeled unsent: %v", err)
	}
}

func TestAWindowRequestReturnsBeforeItsOwnedFlushCompletes(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{}, 1)
	defer close(release)
	client, _ := heldHandshakeClient(t, WithBeforeRequestFlush(func() {
		close(entered)
		<-release
	}))
	conn := client.Connection()
	before := conn.NumSubscriptions()
	subject := contracts.LegacyAgentSubject("ses_completion")
	w := client.WindowUntil(nil).(*window)
	wait, err := w.request(subject, contracts.Envelope{EventID: "completion", Topic: subject},
		RequestOptions{MsgID: "completion-flush", Timeout: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- wait() }()
	testwait.Receive(t, "the existing request flush to enter", entered)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(heldBound + heldMargin):
		t.Fatal("the acknowledged request waited for its unfinished flush child")
	}
	if conn.NumSubscriptions() != before {
		t.Fatal("the acknowledged request retained its local reply inbox")
	}
	life := lifeOf(conn)
	life.mu.Lock()
	owned := life.work != nil && life.retiring != 0
	life.mu.Unlock()
	if !owned {
		t.Fatal("the outward answer lost its unfinished connection-owned flush")
	}
	release <- struct{}{}
	testwait.Returns(t, "the connection's flush owner to finish", life.joinWork)
}
