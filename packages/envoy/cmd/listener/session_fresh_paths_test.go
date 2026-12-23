package main

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// freshSessionRecord reads sessionID's selection record through admin, with its revision. The read
// runs under the test's context (testwait.Context): with no deadline, the store bounds it by 5 s on
// the machine's clock (consumernames.KVStore), which a loaded machine can pass.
func freshSessionRecord(t *testing.T, admin *natsgo.Conn, sessionID string) (consumernames.Record, uint64) {
	t.Helper()
	record, revision, err := consumernames.NewKVStore(bus.ConnRequester{Conn: admin}).Read(testwait.Context(t), sessionID)
	if err != nil {
		t.Fatalf("read the selection record of %s: %v", sessionID, err)
	}
	return record, revision
}

// registerFresh registers sessionID on a fresh delivery and answers its record's current.
func registerFresh(t *testing.T, admin *natsgo.Conn, register func(string) (*deliveryRefusal, sessionDeliveryOutcome), sessionID string) string {
	t.Helper()
	if refusal, _ := register(sessionID); refusal != nil {
		t.Fatalf("register %s in the fresh mode: refused %+v", sessionID, refusal)
	}
	record, _ := freshSessionRecord(t, admin, sessionID)
	if record.Current == "" {
		t.Fatalf("the record of %s names no current after its registration", sessionID)
	}
	return record.Current
}

// The relay's last floor is the sequence before the restart's start, so a current the server then
// removes is created again at the first message the session has not acknowledged. Here the
// session acknowledges its first of three messages, the relay's restart keeps the current at the
// second and writes the last floor (sessionRelays.recordLastFloor), the server loses the current,
// and the next registration creates a fresh one whose first delivery is the second message. The
// review's planted fault, StartSeq in place of StartSeq-1, skips it, and before this row left every
// test of the package green: the listener's rigs run the fixed mode, where the last floor is not
// written.
func TestARelayRestartThenARemovedCurrentResumesAtTheFirstUnackedMessage(t *testing.T) {
	t.Parallel()
	uri, admin := selectionHub(t)
	delivery, register := freshDelivery(t, uri)
	ctx := context.Background()
	const sessionID = "ses_fresh_relay_floor"
	subject := contracts.LegacyAgentSubject(sessionID)
	first := registerFresh(t, admin, register, sessionID)
	js, err := jetstream.New(admin, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatal(err)
	}
	var seqs []uint64
	for _, body := range []string{"one", "two", "three"} {
		ack, err := js.Publish(ctx, subject, []byte(body))
		if err != nil {
			t.Fatal(err)
		}
		seqs = append(seqs, ack.Sequence)
	}
	pullCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	pull, err := delivery.consumers.Pull(pullCtx, sessionID, first, nil)
	if err != nil {
		t.Fatal(err)
	}
	msg, err := pull.Next(pullCtx)
	if err != nil || msg.StreamSeq != seqs[0] {
		t.Fatalf("the first delivery = seq %d, %v; want %d", msg.StreamSeq, err, seqs[0])
	}
	if err := msg.Ack(); err != nil {
		t.Fatal(err)
	}
	if _, err := pull.Release(pullCtx, nil); err != nil {
		t.Fatal(err)
	}
	// Ack only publishes; a restart before the server applies it can reset the current to the first message.
	waitFor(t, "the server to apply the first message's ack before the relay restarts", func() bool {
		info, err := delivery.consumers.Info(ctx, sessionID)
		if err != nil {
			t.Fatalf("read the consumer of %s before the relay restarts: %v", sessionID, err)
		}
		t.Logf("before the relay restarts, consumer %s of session %s has ack floor %d; want %d",
			info.Name, sessionID, info.AckFloor.Stream, seqs[0])
		return info.AckFloor.Stream == seqs[0]
	})
	var start bus.SessionConsumerStart
	waitFor(t, "the relay's restart to keep the current at the second message", func() bool {
		start, err = delivery.consumers.RestartAtFloor(ctx, sessionID, []string{subject})
		return err == nil && !start.Created && start.StartSeq == seqs[1]
	})
	// A relay set whose receive term is over writes no floor (sessionRelays.recordLastFloor, held to
	// the term as the restart is): a stale pod's floor would steer the next owner's create.
	if before, _ := freshSessionRecord(t, admin, sessionID); before.LastFloor != nil {
		t.Fatalf("UNKNOWN: the record already holds last floor %+v, so a stale write would not show; this step needs none", before.LastFloor)
	}
	stale := &sessionRelays{delivery: delivery, logger: logging.NewWithWriter("test", io.Discard)}
	stale.recordLastFloor(ctx, sessionID, start)
	if after, _ := freshSessionRecord(t, admin, sessionID); after.LastFloor != nil {
		t.Fatalf("a relay set with no receive term wrote last floor %+v; want none written", after.LastFloor)
	}
	relays := &sessionRelays{delivery: delivery, logger: logging.NewWithWriter("test", io.Discard), term: endlessTerm()}
	relays.recordLastFloor(ctx, sessionID, start)
	if after, _ := freshSessionRecord(t, admin, sessionID); after.LastFloor == nil || after.LastFloor.Name != start.Name {
		t.Fatalf("the relay set serving a term recorded last floor %+v; want one read from %s", after.LastFloor, start.Name)
	}
	if err := js.DeleteConsumer(ctx, bus.Stream, start.Name); err != nil {
		t.Fatal(err)
	}
	again := registerFresh(t, admin, register, sessionID)
	if again == first {
		t.Fatalf("the registration after the loss kept %s, which the server no longer holds", first)
	}
	pull, err = delivery.consumers.Pull(pullCtx, sessionID, again, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer pull.Stop()
	if msg, err := pull.Next(pullCtx); err != nil || msg.StreamSeq != seqs[1] {
		t.Fatalf("the fresh current's first delivery = seq %d, %v; want %d, the first message the session had not acknowledged", msg.StreamSeq, err, seqs[1])
	}
}

// A relay in the fresh mode writes the session's last floor once its restart has kept the
// session's current, and a write whose answer it lost with the session-consumer connection is made
// again once that connection is back (sessionRelays.relayNATS, recordLastFloor), so the session's
// record does not keep the older start a removed current would be created again at. The session
// acknowledges its first message, a second waits, and the relay runs on a clock nothing moves
// (newRelayBounds), so no budget of its own ends a wait the row holds. The hold the
// session-consumer connection reaches the server through withholds the reply to the relay's first
// write to the selection bucket; the restart that keeps the current writes nothing there, so that
// write is the last floor's. The row then cuts that connection and refuses every reconnect, waits
// until the relay says it waits for its connection, and lets the connection back. The withheld
// write may have landed, so the record alone cannot tell a write made again from none: the row
// reads the relay's next read of the selection bucket, which the write made again begins with
// (consumernames.Names.RecordLastFloor), before the relay's frame of the second message, which the
// relay sends only once the last floor's write has returned; then it reads the record's last floor.
// Every wait is the test's deadline's alone.
//
// The controls: relayNATS without its call of recordLastFloor writes nothing and goes on to relay
// the second message, and the row fails at its first wait, which reads that frame;
// recordLastFloor logging a failed write and returning without waiting for the connection says the
// record's start stands, and the row fails at its wait for the relay's line; recordLastFloor
// waiting for the connection and then returning instead of writing again sends the frame with no
// read of the bucket before it, and the row fails at its wait for that read.
func TestARelayInTheFreshModeWritesItsLastFloorAgainOnceALostWritesConnectionIsBack(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_fresh_relay_floor_lost"
	subject := contracts.LegacyAgentSubject(sessionID)
	url := testnats.URL(t)
	admin := testnats.Connect(t, url)
	t.Cleanup(admin.Close)
	if _, err := consumernames.CreateSessionBucket(testwait.Context(t), admin, bus.ConnRequester{Conn: admin}, 1, consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: 1}); err != nil {
		t.Fatal(err)
	}
	client, err := bus.ConnectOwningStream([]string{url}, heldClient(t, bus.WithReplicas(1), bus.WithConsumerNames(consumernames.ModeFresh))...)
	if err != nil {
		t.Fatalf("connect the listener in the fresh mode: %v", err)
	}
	t.Cleanup(client.Close)
	hold := testnats.StartReplyHold(t, url)
	fresh := []bus.ConnectOption{bus.WithConsumerNames(consumernames.ModeFresh)}
	rig := newSessionConsumerRigWithConnections(t, client, url, hold.URL(), fresh, fresh)
	if !rig.deps.consumers.consumers.Fresh() {
		t.Fatal("control: the session-consumer connection did not take the fresh mode")
	}
	relays, err := startSessionRelays(rig.deps.consumers, rig.harness.config)
	if err != nil {
		t.Fatalf("start the session relays: %v", err)
	}
	relays.clock = newRelayBounds()
	// The row's one relay is the run it starts itself (relayNATS, below), and that run acts only
	// within a receive term (termContext): relays with none restart no consumer and write no floor.
	// The term is set on the relay set without following it (setOwned), so the set starts no relay of
	// its own for the session the row registers, which would restart the consumer and write the
	// selection record beside the row's run, as the row's other relay set holds its term (term:).
	relays.eventsMu.Lock()
	relays.term = endlessTerm()
	relays.eventsMu.Unlock()
	t.Cleanup(func() { testwait.Returns(t, "the session relays to stop", func() { relays.stop(testwait.Context(t)) }) })
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	ctx := testwait.Context(t)
	first := rig.store(t, subject)
	current, _ := freshSessionRecord(t, admin, sessionID)
	pull, err := rig.consumers.Pull(ctx, sessionID, current.Current, nil)
	if err != nil {
		t.Fatalf("pull the consumer of %s: %v", sessionID, err)
	}
	msg, err := pull.Next(ctx)
	if err != nil || msg.StreamSeq != first {
		t.Fatalf("the first delivery = seq %d, %v; want %d", msg.StreamSeq, err, first)
	}
	if err := msg.Ack(); err != nil {
		t.Fatal(err)
	}
	if _, err := pull.Release(ctx, nil); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the server to apply the first message's ack before the relay runs", func() (string, bool) {
		info, err := rig.consumers.Info(ctx, sessionID)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("ack floor %d", info.AckFloor.Stream), info.AckFloor.Stream == first
	})
	second := rig.store(t, subject)
	frameSubject := bus.DeliverSubject(sessionID)
	frames, err := admin.SubscribeSync(frameSubject)
	if err != nil {
		t.Fatal(err)
	}
	held := hold.Hold("$KV." + consumernames.SessionBucket + ".")
	relayCtx, stopRelay := context.WithCancel(ctx)
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		relays.relayNATS(relayCtx, &relayRun{sessionID: sessionID, done: make(chan struct{}), resume: make(chan uint64, 1)})
	}()
	defer func() {
		stopRelay()
		testwait.Receive(t, "the relay to return once its context ended", returned)
	}()
	// This wait reads the hold and the frame subscription apart too, but it is safe: while the hold
	// keeps back the write's reply, a correct relay sends no frame, so a frame seen here is only a defect.
	reached := testwait.Until(t, "the relay's first write to the selection bucket to be withheld, or its first frame", func() (string, bool) {
		select {
		case <-held.Withheld():
			return "write", true
		default:
		}
		if frame, err := frames.NextMsg(time.Millisecond); err == nil {
			return "frame of seq " + frame.Header.Get(bus.RelayHeaderStreamSeq), true
		}
		return "", false
	})
	if reached != "write" {
		t.Fatalf("the relay sent a %s before it wrote the session's last floor, want the last floor written first:\n%s", reached, rig.harness.logs.String())
	}
	hold.Cut()
	t.Cleanup(hold.Restore)
	const waits, gaveUp = "session relay waits for its NATS connection to record the consumer's last floor", "session relay could not record the consumer's last floor; its record's start stands"
	line := testwait.Until(t, "the relay to say it waits for its connection to record the last floor, or that it gave the floor up", func() (string, bool) {
		switch text := rig.harness.logs.String(); {
		case strings.Contains(text, gaveUp):
			return gaveUp, true
		case strings.Contains(text, waits):
			return waits, true
		}
		return "", false
	})
	if line != waits {
		t.Fatalf("the relay's last floor write that lost its connection ended with %q, want it to wait for the connection:\n%s", line, rig.harness.logs.String())
	}
	// Both subjects deliver into one channel on one connection, which nats.go fills from its read
	// loop in the order the server sent them (processMsg), so the first value is the first of the
	// two the relay sent. The relay sends them in that order, in one goroutine on one connection: the
	// read of the selection bucket its write begins with (recordLastFloor, session_relay.go:2207),
	// then the frame its pull after that write publishes (publishFrame, session_relay.go:2386). Two
	// subscriptions sampled one after the other cannot see that order: a non-blocking check of the
	// read, then a wait on the frame, reports the frame first whenever both arrive during that
	// wait, which a loaded machine stretches.
	readSubject := "$JS.API.STREAM.MSG.GET.KV_" + consumernames.SessionBucket
	// A small buffer for the few messages the two subjects carry; only the first value is read, and
	// both subscriptions are dropped once it is, so the record polls below cannot fill it.
	ordered := make(chan *natsgo.Msg, 16)
	var orderedSubs []*natsgo.Subscription
	for _, s := range []string{readSubject, frameSubject} {
		sub, err := admin.ChanSubscribe(s, ordered)
		if err != nil {
			t.Fatal(err)
		}
		orderedSubs = append(orderedSubs, sub)
	}
	if err := admin.FlushWithContext(ctx); err != nil {
		t.Fatal(err)
	}
	hold.Restore()
	earliest := testwait.Receive(t, "the relay's read of the selection bucket that its write made again begins with, or its frame of the second message", ordered)
	for _, sub := range orderedSubs {
		_ = sub.Unsubscribe()
	}
	if earliest.Subject != readSubject {
		t.Fatalf("once the connection was back the relay sent a frame of seq %s with no read of the selection bucket before it, want the last floor's write made again first:\n%s",
			earliest.Header.Get(bus.RelayHeaderStreamSeq), rig.harness.logs.String())
	}
	var record consumernames.Record
	testwait.Until(t, "the session's record to hold the relay's last floor once the connection was back", func() (string, bool) {
		record, _ = freshSessionRecord(t, admin, sessionID)
		return fmt.Sprintf("last floor %+v", record.LastFloor), record.LastFloor != nil
	})
	if lf := record.LastFloor; lf.Floor != second-1 || lf.Name != record.Current {
		t.Fatalf("the record's last floor once the connection was back is %+v, want %d of %s", lf, second-1, record.Current)
	}
}

// liveSessions is a sweep's registry over which every session is live and the copy is trusted.
type liveSessions struct{}

func (liveSessions) CacheReady() bool { return true }
func (liveSessions) Servable() error  { return nil }
func (liveSessions) NeedsRead() bool  { return false }
func (liveSessions) Lookup(string) (session.SessionEntry, session.State) {
	return session.SessionEntry{}, session.Live
}

// The fresh sweep deletes a live session's retired names and keeps its current: it asks the
// session's record (bus.SessionConsumers.CleanRetired, which deletes only what the record retired),
// never deletes a session consumer by name. Here a live session holds its current and a retired
// name made after it with the session's own metadata; one pass deletes the retired name, drops it
// from the record, and leaves the current. The review's planted fault, Delete in place of
// CleanRetired, removes the current of every live session, and before this row left every test of
// the package green: all six sweep rows run the fixed mode.
func TestTheFreshSweepDeletesALiveSessionsRetiredNameAndKeepsItsCurrent(t *testing.T) {
	t.Parallel()
	uri, admin := selectionHub(t)
	delivery, register := freshDelivery(t, uri)
	ctx := context.Background()
	const sessionID = "ses_fresh_sweep_live"
	current := registerFresh(t, admin, register, sessionID)
	js, err := jetstream.New(admin, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatal(err)
	}
	consumer, err := js.Consumer(ctx, bus.Stream, current)
	if err != nil {
		t.Fatal(err)
	}
	config := consumer.CachedInfo().Config
	config.Name = consumernames.FreshName(consumernames.SessionPrefix)
	config.Durable = config.Name
	if _, err := js.CreateConsumer(ctx, bus.Stream, config); err != nil {
		t.Fatal(err)
	}
	record, revision := freshSessionRecord(t, admin, sessionID)
	record.Retired = append(record.Retired, config.Name)
	if _, err := consumernames.NewKVStore(bus.ConnRequester{Conn: admin}).Write(testwait.Context(t), sessionID, record, revision); err != nil {
		t.Fatal(err)
	}
	relays := &sessionRelays{term: endlessTerm()}
	relays.owned.Store(true)
	sweep := &sessionConsumerSweep{delivery: delivery, sessions: liveSessions{}, relays: relays, logger: logging.NewWithWriter("test", io.Discard)}
	sweep.pass(ctx)
	if held := consumersOf(t, admin, sessionID); !slices.Equal(held, []string{current}) {
		t.Fatalf("after the sweep's pass the stream holds %v of %s; want its current %s alone", held, sessionID, current)
	}
	if after, _ := freshSessionRecord(t, admin, sessionID); after.Current != current || len(after.Retired) != 0 {
		t.Fatalf("after the sweep's pass the record is %+v; want %s current and no retired name", after, current)
	}
}

func TestTheFreshSweepKeepsReplayAndItsCauseUntilACompleteScan(t *testing.T) {
	t.Parallel()
	for _, missing := range []bool{true, false} {
		t.Run(map[bool]string{true: "answered and missing", false: "answered and offline"}[missing], func(t *testing.T) {
			t.Parallel()
			uri, server := newSweepConsumerListServer(t)
			admin := testnats.Connect(t, uri)
			t.Cleanup(admin.Close)
			ctx := testwait.Context(t)
			store, err := consumernames.CreateSessionBucket(ctx, admin, bus.ConnRequester{Conn: admin}, 1, consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: 1})
			if err != nil {
				t.Fatal(err)
			}
			delivery, register := freshDelivery(t, uri)
			const sessionID = "ses_fresh_sweep_partial"
			current := registerFresh(t, admin, register, sessionID)
			js, err := jetstream.New(admin)
			if err != nil {
				t.Fatal(err)
			}
			consumer, err := js.Consumer(ctx, bus.Stream, current)
			if err != nil {
				t.Fatal(err)
			}
			config := consumer.CachedInfo().Config
			config.Name = consumernames.FreshName(consumernames.SessionPrefix)
			config.Durable = config.Name
			orphan, err := js.CreateConsumer(ctx, bus.Stream, config)
			if err != nil {
				t.Fatal(err)
			}
			bucket, err := js.KeyValue(ctx, consumernames.SessionBucket)
			if err != nil {
				t.Fatal(err)
			}
			sentinel, err := bucket.Get(ctx, consumernames.SentinelKey)
			if err != nil {
				t.Fatal(err)
			}
			state, err := store.State(ctx)
			if err != nil {
				t.Fatal(err)
			}
			state.ReplayFrom, state.Orphans = 4, []string{config.Name}
			if _, err := store.WriteSentinel(ctx, state, sentinel.Revision()); err != nil {
				t.Fatal(err)
			}
			page := &sweepConsumerListPage{
				Total: 2, Consumers: []*jetstream.ConsumerInfo{consumer.CachedInfo(), orphan.CachedInfo()},
			}
			if missing {
				page.Missing = []string{config.Name}
			} else {
				page.Offline = map[string]string{config.Name: "consumer peers offline"}
			}
			server.page.Store(page)
			listed, complete, err := delivery.consumers.ListSessionConsumers(ctx)
			if err != nil || complete || len(listed) != 1 || listed[sessionID] == nil || listed[sessionID].Name != current {
				t.Fatalf("the partial relay list = %v, complete %t, %v; want the usable current %s alone", listed, complete, err, current)
			}
			if _, kept, err := delivery.consumers.KeepListed(ctx, sessionID, []string{contracts.LegacyAgentSubject(sessionID)}, listed[sessionID]); err != nil || !kept {
				t.Fatalf("KeepListed of the partial list's usable current = %t, %v; want it kept", kept, err)
			}
			relays := &sessionRelays{term: endlessTerm()}
			relays.owned.Store(true)
			sweep := newSessionConsumerSweep(nil, delivery, liveSessions{}, nil, relays, logging.NewWithWriter("test", io.Discard))
			sweep.pass(ctx)
			state, err = store.State(ctx)
			if err != nil {
				t.Fatal(err)
			}
			sweep.mu.Lock()
			pending := sweep.pendingLocked()
			sweep.mu.Unlock()
			if state.ReplayFrom != 4 || !slices.Equal(state.Orphans, []string{config.Name}) || !pending {
				t.Fatalf("after the incomplete scan replay_from = %d, orphans = %v, pending cause = %t; want replay and its orphan unchanged and a pending cause", state.ReplayFrom, state.Orphans, pending)
			}
			if _, err := js.Consumer(ctx, bus.Stream, config.Name); err != nil {
				t.Fatalf("the orphan must still exist while its listing is partial: %v", err)
			}

			if err := js.DeleteConsumer(ctx, bus.Stream, config.Name); err != nil {
				t.Fatal(err)
			}
			server.page.Store(&sweepConsumerListPage{Total: 1, Consumers: []*jetstream.ConsumerInfo{consumer.CachedInfo()}})
			sweep.pass(ctx)
			state, err = store.State(ctx)
			if err != nil {
				t.Fatal(err)
			}
			sweep.mu.Lock()
			pending = sweep.pendingLocked()
			sweep.mu.Unlock()
			if state.ReplayFrom != 0 || len(state.Orphans) != 0 || pending {
				t.Fatalf("after the complete scan replay_from = %d, orphans = %v, pending cause = %t; want replay ended and the cause settled", state.ReplayFrom, state.Orphans, pending)
			}
		})
	}
}

// An edge listener's grant writes no sentinel of the selection bucket (natsgrant.Edge), and an edge
// listener runs no sweep pass at all (newSessionConsumerSweep): ending replay mode, which rewrites
// the sentinel, is the shared listeners' sweeps' work. The edge's work at each interval, the retry
// by name, over a bucket in replay mode whose orphans are all gone keeps the sentinel as it was and
// sends no write the server would refuse it. The control is a shared listener's pass over the same
// bucket, which ends replay mode. A shared listener's sweep keeps that work after its first pass
// settled with no cause: its first pass lists an orphan, which keeps replay mode, and its next
// pass, with no cause armed, ends replay mode once that orphan is gone, since in the fresh mode
// every trusted pass lists (sessionConsumerSweep.pass).
func TestAnEdgeListenersSweepLeavesReplayModeToTheSharedListeners(t *testing.T) {
	t.Parallel()
	for _, edge := range []bool{true, false} {
		t.Run(map[bool]string{true: "an edge listener's interval", false: "control: a shared listener's pass"}[edge], func(t *testing.T) {
			_, uri := testnats.Start(t)
			admin := testnats.Connect(t, uri)
			t.Cleanup(admin.Close)
			ctx := context.Background()
			if _, err := consumernames.CreateSessionBucket(testwait.Context(t), admin, bus.ConnRequester{Conn: admin}, 1, consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: 1, ReplayFrom: 4}); err != nil {
				t.Fatal(err)
			}
			delivery, _ := freshDelivery(t, uri)
			relays := &sessionRelays{term: endlessTerm()}
			relays.owned.Store(true)
			var grant *edgeGrant
			if edge {
				grant = &edgeGrant{}
			}
			sweep := newSessionConsumerSweep(grant, delivery, liveSessions{}, nil, relays, logging.NewWithWriter("test", io.Discard))
			if edge {
				if sweep != nil {
					t.Fatal("an edge listener got a sweep; want none, since it runs no pass")
				}
				delivery.retryFailedDeletes(ctx, nil, nil)
			} else {
				sweep.pass(ctx)
			}
			state, err := consumernames.NewKVStore(bus.ConnRequester{Conn: admin}).State(testwait.Context(t))
			if err != nil {
				t.Fatal(err)
			}
			if want := map[bool]uint64{true: 4, false: 0}[edge]; state.ReplayFrom != want {
				t.Fatalf("after the pass the sentinel's replay_from is %d, want %d", state.ReplayFrom, want)
			}
		})
	}
	t.Run("the next pass of a settled shared sweep once its orphan is gone", func(t *testing.T) {
		uri, admin := selectionHub(t)
		delivery, register := freshDelivery(t, uri)
		ctx := context.Background()
		const sessionID = "ses_fresh_sweep_orphan_gone"
		current := registerFresh(t, admin, register, sessionID)
		js, err := jetstream.New(admin, testnats.RequestTimeout(t))
		if err != nil {
			t.Fatal(err)
		}
		// The orphan is a consumer of the session's own make that its record does not select, as a
		// recovery after a lost store lists the consumers no record selects.
		consumer, err := js.Consumer(ctx, bus.Stream, current)
		if err != nil {
			t.Fatal(err)
		}
		config := consumer.CachedInfo().Config
		config.Name = consumernames.FreshName(consumernames.SessionPrefix)
		config.Durable = config.Name
		if _, err := js.CreateConsumer(ctx, bus.Stream, config); err != nil {
			t.Fatal(err)
		}
		bucket, err := js.KeyValue(ctx, consumernames.SessionBucket)
		if err != nil {
			t.Fatal(err)
		}
		sentinel, err := bucket.Get(ctx, consumernames.SentinelKey)
		if err != nil {
			t.Fatal(err)
		}
		store := consumernames.NewKVStore(bus.ConnRequester{Conn: admin})
		state, err := store.State(testwait.Context(t))
		if err != nil {
			t.Fatal(err)
		}
		state.ReplayFrom, state.Orphans = 4, []string{config.Name}
		if _, err := store.WriteSentinel(testwait.Context(t), state, sentinel.Revision()); err != nil {
			t.Fatal(err)
		}
		replayFrom := func() uint64 {
			t.Helper()
			state, err := store.State(testwait.Context(t))
			if err != nil {
				t.Fatal(err)
			}
			return state.ReplayFrom
		}
		relays := &sessionRelays{term: endlessTerm()}
		relays.owned.Store(true)
		sweep := newSessionConsumerSweep(nil, delivery, liveSessions{}, nil, relays, logging.NewWithWriter("test", io.Discard))
		sweep.pass(ctx)
		sweep.mu.Lock()
		pending := sweep.pendingLocked()
		sweep.mu.Unlock()
		if got := replayFrom(); got != 4 || pending {
			t.Fatalf("precondition: after the first pass replay_from is %d and a cause stands: %v; want 4, its orphan listed, and no cause", got, pending)
		}
		if err := js.DeleteConsumer(ctx, bus.Stream, config.Name); err != nil {
			t.Fatal(err)
		}

		sweep.pass(ctx)

		if got := replayFrom(); got != 0 {
			t.Fatalf("after the next pass, with no cause and the orphan gone, the sentinel's replay_from is %d, want 0: every trusted pass of the fresh mode lists", got)
		}
		if held := consumersOf(t, admin, sessionID); !slices.Equal(held, []string{current}) {
			t.Fatalf("after the passes the stream holds %v of %s; want its current %s alone", held, sessionID, current)
		}
	})
}
