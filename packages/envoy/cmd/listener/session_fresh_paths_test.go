package main

import (
	"context"
	"errors"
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
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func freshSessionRecord(t *testing.T, admin *natsgo.Conn, sessionID string) (consumernames.Record, uint64) {
	t.Helper()
	record, revision, err := consumernames.NewKVStore(bus.ConnRequester{Conn: admin}).Read(testwait.Context(t), sessionID)
	if err != nil {
		t.Fatalf("read the selection record of %s: %v", sessionID, err)
	}
	return record, revision
}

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
	relays, err := startSessionRelays(rig.deps.consumers, rig.harness.config, nil)
	if err != nil {
		t.Fatalf("start the session relays: %v", err)
	}
	relays.clock = newRelayBounds()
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
	readSubject := "$JS.API.STREAM.MSG.GET.KV_" + consumernames.SessionBucket
	ordered := make(chan *natsgo.Msg, 16)
	var orderedSubs []*natsgo.Subscription
	for _, s := range []string{readSubject, frameSubject} {
		sub, err := admin.ChanSubscribe(s, ordered)
		if err != nil {
			t.Fatal(err)
		}
		orderedSubs = append(orderedSubs, sub)
	}
	if err := admin.FlushWithContext(testnats.Context(t)); err != nil {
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

type liveSessions struct{}

func (liveSessions) CacheReady() bool { return true }
func (liveSessions) Servable() error  { return nil }
func (liveSessions) NeedsRead() bool  { return false }
func (liveSessions) Lookup(string) (session.SessionEntry, session.State) {
	return session.SessionEntry{}, session.Live
}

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

// The server's performed delete is evidence even when the selection record's later clear
// fails. A retry must not count the same owed messages twice. By contrast, a delete whose
// answer was lost proves no performed deletion, even when this test knows the server applied it.
func TestAConsumerDeleteCountsPerformedExpiryEvenWhenSelectionClearFails(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		clearFails bool
		want       float64
	}{
		{"the selection record refuses its clear", true, 2},
		{"control: the delete answer was lost", false, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			uri, admin := selectionHub(t)
			client, err := bus.ConnectOwningStream([]string{uri}, heldClient(t, bus.WithConsumerNames(consumernames.ModeFresh))...)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(client.Close)
			rig := newSessionConsumerRigOn(t, client, uri)
			met := metrics.New()
			delivery := rig.deps.consumers
			delivery.outcomes = newDeliveryOutcomes(met)
			freezeRegistrationBudgets(rig.deps)
			const sessionID = "ses_delete_clear_error"
			rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
			current, _ := freshSessionRecord(t, admin, sessionID)
			for range 2 {
				publish(t, client, newEnvelope("agent", contracts.LegacyAgentSubject(sessionID), "owed"))
			}
			testwait.Eventually(t, "the fresh consumer to owe both messages", func() bool {
				info, err := delivery.consumers.Info(testwait.Context(t), sessionID)
				return err == nil && info.NumPending == 2
			})
			if err := rig.harness.sessions.Delete(testwait.Context(t), sessionID); err != nil {
				t.Fatal(err)
			}
			js, err := admin.JetStream()
			if err != nil {
				t.Fatal(err)
			}
			selection, err := js.StreamInfo("KV_"+consumernames.SessionBucket, natsgo.Context(testwait.Context(t)))
			if err != nil {
				t.Fatal(err)
			}
			original := selection.Config
			faultReached := false
			delivery.consumers.SetDeleteAnswerFault(func(name string) error {
				if name != current.Current {
					return errors.New("the delete named another consumer")
				}
				faultReached = true
				if !row.clearFails {
					return errors.New("the delete answer was lost")
				}
				selection.Config.MaxMsgSize = 1
				_, err := js.UpdateStream(&selection.Config, natsgo.Context(testwait.Context(t)))
				return err
			})
			t.Cleanup(func() { delivery.consumers.SetDeleteAnswerFault(nil) })
			if gone := delivery.deleteConsumer(testwait.Context(t), rig.deps, sessionID, nil, nil); gone {
				t.Fatal("a delete with an error was reported successful")
			}
			if !faultReached || len(consumersOf(t, admin, sessionID)) != 0 || !strings.Contains(rig.harness.logs.String(), "session consumer delete failed") {
				t.Fatalf("the delete fault was reached %t, remaining consumers %v, logs:\n%s",
					faultReached, consumersOf(t, admin, sessionID), rig.harness.logs.String())
			}
			requireCounts(t, met, outcomeCounts{outcomeSeries(outcomeExpired): row.want, expirySeries(expirySessionGone): row.want})
			delivery.consumers.SetDeleteAnswerFault(nil)
			if row.clearFails {
				if _, err := js.UpdateStream(&original, natsgo.Context(testwait.Context(t))); err != nil {
					t.Fatal(err)
				}
			}
			if !delivery.deleteConsumer(testwait.Context(t), rig.deps, sessionID, nil, nil) {
				t.Fatal("the retry did not clear the selection of the absent consumer")
			}
			requireCounts(t, met, outcomeCounts{outcomeSeries(outcomeExpired): row.want, expirySeries(expirySessionGone): row.want})
		})
	}
}

func TestAFreshRegistrationThatAdoptedAConsumerDidNotMakeIt(t *testing.T) {
	t.Parallel()
	uri, admin := selectionHub(t)
	_, register := freshDelivery(t, uri)
	const own, adopts, candidate = "ses_fresh_made", "ses_fresh_adopts", bus.SessionConsumerNamePrefix + "~MADEBYANOTHERLISTENER"
	if refusal, outcome := register(own); refusal != nil || !outcome.made {
		t.Fatalf("the registration of %s = %+v, made %t; want the consumer that it created counted as made here", own, refusal, outcome.made)
	}

	js, err := admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddConsumer(bus.Stream, &natsgo.ConsumerConfig{
		Durable:        candidate,
		DeliverPolicy:  natsgo.DeliverByStartSequencePolicy,
		OptStartSeq:    1,
		AckPolicy:      natsgo.AckExplicitPolicy,
		FilterSubjects: []string{contracts.LegacyAgentSubject(adopts)},
		Metadata:       map[string]string{consumernames.LogicalMetadataKey: adopts, bus.SessionIDMetadataKey: adopts},
	}); err != nil {
		t.Fatal(err)
	}
	op := &consumernames.Op{Kind: consumernames.OpCreate, Owner: "another process", Candidate: candidate, ReservedAt: time.Now().Add(-time.Minute)}
	if _, err := consumernames.NewKVStore(bus.ConnRequester{Conn: admin}).Write(testwait.Context(t), adopts, consumernames.Record{Start: 1, Op: op}, 0); err != nil {
		t.Fatal(err)
	}
	refusal, outcome := register(adopts)
	if names := consumersOf(t, admin, adopts); refusal != nil || !slices.Equal(names, []string{candidate}) {
		t.Fatalf("the plant did not take: the registration of %s = %+v and left its consumers %q, want %s adopted", adopts, refusal, names, candidate)
	}
	if outcome.made {
		t.Fatalf("the registration that adopted %s counts it as made here: another listener's late update can still change its filter", candidate)
	}
}

func TestARelayWhoseTermEndsAfterItsListLeavesTheListedCurrentsOpenDeleteToTheNextHolder(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		ends func(rig *relayRig, current string, end func())
	}{
		{"before the keep of the listed current", func(rig *relayRig, _ string, end func()) {
			rig.deps.consumers.afterStoredRowRead = end
		}},
		{"inside the keep, at its read of the listed current", func(rig *relayRig, current string, end func()) {
			rig.deps.consumers.afterStoredRowRead = func() {
				rig.deps.consumers.consumers.SetInfoFault(func(consumer string) error {
					if consumer == current {
						end()
					}
					return nil
				})
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			uri, admin := selectionHub(t)
			fresh := []bus.ConnectOption{bus.WithConsumerNames(consumernames.ModeFresh)}
			rig := relayRigOver(t, newSessionConsumerRigWithConnections(t, relayRigClient(t, uri, fresh...), uri, uri, fresh, fresh), uri, relayPauseFirst, relayPauseMax, nil)
			consumers := rig.deps.consumers.consumers
			if !consumers.Fresh() {
				t.Fatal("control: the session-consumer connection did not take the fresh mode")
			}
			const sessionID = "ses_fresh_keep_past_term"
			rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
			current, _ := freshSessionRecord(t, admin, sessionID)
			listedAt := rig.deps.consumers.mark()
			listed, whole := rig.relays.listConsumers()
			if !whole || listed[sessionID] == nil || listed[sessionID].Name != current.Current {
				t.Fatalf("control: the relays' list = %v, whole %t; want %s's current %s", listed, whole, sessionID, current.Current)
			}
			consumers.SetDeleteSendFault(func(string) error { return errors.New("the delete's request was lost") })
			_, err := consumers.Delete(testwait.Context(t), sessionID, nil)
			consumers.SetDeleteSendFault(nil)
			if record, _ := freshSessionRecord(t, admin, sessionID); err == nil || record.Op == nil || record.Op.Kind != consumernames.OpDelete {
				t.Fatalf("control: the Delete whose request was lost = %v and left the record %+v; want an error and the delete of %s open", err, record, current.Current)
			}

			term, end := context.WithCancel(context.Background())
			rig.relays.eventsMu.Lock()
			rig.relays.term = &relayTerm{ctx: term}
			rig.relays.eventsMu.Unlock()
			row.ends(rig, current.Current, end)
			_, pull, outcome := rig.relays.restart(testwait.Context(t), &relayRun{sessionID: sessionID, done: make(chan struct{}), resume: make(chan uint64, 1), listed: listed[sessionID], listedAt: listedAt})
			rig.deps.consumers.afterStoredRowRead = nil
			consumers.SetInfoFault(nil)
			if pull != nil {
				pull.Stop()
			}
			if term.Err() == nil {
				t.Fatal("control: the term did not end inside the restart")
			}
			record, _ := freshSessionRecord(t, admin, sessionID)
			if names := consumersOf(t, admin, sessionID); pull != nil || outcome != relayRetry || !slices.Equal(names, []string{current.Current}) || record.Op == nil || record.Op.Kind != consumernames.OpDelete {
				t.Fatalf("the restart whose term ended %s = pull %t, outcome %d, and left the consumers %v and the record %+v; want no pull, relayRetry (%d), and %s still there with its delete open",
					row.name, pull != nil, outcome, names, record, relayRetry, current.Current)
			}
		})
	}
}
