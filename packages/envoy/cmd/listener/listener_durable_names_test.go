package main

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/internal/refusal"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type durableRig struct {
	uri     string
	client  *bus.Client
	conn    *natsgo.Conn
	durable string
}

func newDurableRig(t *testing.T, mode consumernames.Mode, options ...bus.ConnectOption) *durableRig {
	t.Helper()
	_, uri := testnats.Start(t)
	client, err := bus.ConnectOwningStream([]string{uri}, append([]bus.ConnectOption{bus.WithReplicas(1), bus.WithConsumerNames(mode)}, options...)...)
	if err != nil {
		t.Fatalf("connect the listener's client: %v", err)
	}
	t.Cleanup(client.Close)
	conn := testnats.Connect(t, uri)
	if _, err := consumernames.CreateSessionBucket(testwait.Context(t), conn, bus.ConnRequester{Conn: conn}, 1, consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: 1}); err != nil {
		t.Fatal(err)
	}
	return &durableRig{uri: uri, client: client, conn: conn, durable: bus.ListenerDurable("durable-names-" + id.New())}
}

func (r *durableRig) bind(t *testing.T) *natsgo.Subscription {
	t.Helper()
	return r.bindWith(t, func(msg *natsgo.Msg) { _ = msg.Ack() })
}

func (r *durableRig) bindWith(t *testing.T, handler natsgo.MsgHandler) *natsgo.Subscription {
	t.Helper()
	sub, err := startListenerSubscription(testwait.Context(t), r.client, r.durable, handler, nil)
	if err != nil {
		t.Fatalf("bind %s: %v", r.durable, err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	r.awaitBound(t)
	return sub
}

func (r *durableRig) awaitBound(t *testing.T) {
	t.Helper()
	testwait.Until(t, "the server to report "+r.durable+" bound", func() (string, bool) {
		info, err := listenerDurable(context.Background(), r.client, r.durable)
		if err != nil || info == nil {
			return fmt.Sprintf("read %v, %v", info, err), false
		}
		return fmt.Sprintf("%s push-bound %t", info.Name, info.PushBound), info.PushBound
	})
}

func (r *durableRig) removeFromOutside(t *testing.T, name string) {
	t.Helper()
	js, err := r.conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := js.DeleteConsumer(bus.Stream, name); err != nil {
		t.Fatalf("remove %s: %v", name, err)
	}
}

func (r *durableRig) rebuild(t *testing.T) {
	t.Helper()
	if info, err := listenerDurable(context.Background(), r.client, r.durable); err != nil || info != nil {
		t.Fatalf("the probe's read of %s once it was removed = %v, %v; want no durable", r.durable, info, err)
	}
	r.bind(t)
}

func TestListenerDurableKeepsItsFixedNameWithFreshSessions(t *testing.T) {
	t.Parallel()
	r := newDurableRig(t, consumernames.ModeFresh)
	ctx := testwait.Context(t)
	js, err := r.conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	publish := func(body string) uint64 {
		t.Helper()
		ack, err := js.Publish("notifications.team.fixed-durable", []byte(body), natsgo.Context(ctx))
		if err != nil {
			t.Fatal(err)
		}
		return ack.Sequence
	}
	before := publish("before the first create")
	taken := make(chan uint64, 16)
	handler := func(msg *natsgo.Msg) {
		if meta, err := msg.Metadata(); err == nil {
			taken <- meta.Sequence.Stream
		}
		_ = msg.Ack()
	}
	r.bindWith(t, handler)
	created, err := js.ConsumerInfo(bus.Stream, r.durable, natsgo.Context(ctx))
	if err != nil {
		t.Fatalf("read the literal fixed durable %s: %v", r.durable, err)
	}
	if created.Config.DeliverPolicy != natsgo.DeliverNewPolicy {
		t.Fatalf("first create uses %s, want new", deliverPolicyName(created.Config.DeliverPolicy))
	}
	first := publish("before the restart")
	if got := testwait.Receive(t, "the first new message", taken); got != first || got <= before {
		t.Fatalf("first delivery %d, want %d after the pre-create message %d", got, first, before)
	}
	awaitDurableState(t, r.client, r.durable, 0, first)
	r.client.Close()
	testwait.Until(t, "the first listener's binding to end", func() (bool, bool) {
		info, err := js.ConsumerInfo(bus.Stream, r.durable, natsgo.Context(ctx))
		return err == nil && info.PushBound, err == nil && !info.PushBound
	})
	second, third := publish("while stopped, one"), publish("while stopped, two")
	r.client, err = bus.ConnectOwningStream([]string{r.uri}, bus.WithReplicas(1), bus.WithConsumerNames(consumernames.ModeFresh))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.client.Close)
	r.bindWith(t, handler)
	for _, want := range []uint64{second, third} {
		if got := testwait.Receive(t, "the next message after the restart", taken); got != want {
			t.Fatalf("restart delivered %d, want %d", got, want)
		}
	}
	again, err := durableInfo(ctx, r.client, r.durable)
	if err != nil || !again.Created.Equal(created.Created) {
		t.Fatalf("restart consumer %+v (%v), want the same creation at %s", again, err, created.Created)
	}
	if info, err := listenerDurable(ctx, r.client, r.durable); err != nil || info == nil || !info.PushBound {
		t.Fatalf("probe the literal fixed durable: %v", err)
	}
	fresh := []bus.ConnectOption{bus.WithConsumerNames(consumernames.ModeFresh)}
	sessions := newSessionConsumerRigWithConnections(t, r.client, r.uri, r.uri, fresh, fresh)
	const sessionID = "ses_fixed_service_fresh_session"
	sessions.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	sessionConsumer, err := sessions.consumers.Info(ctx, sessionID)
	if err != nil || !strings.HasPrefix(sessionConsumer.Name, "session~") {
		t.Fatalf("registered session consumer %+v (%v), want session~<random>", sessionConsumer, err)
	}
	for name := range js.ConsumerNames(bus.Stream, natsgo.Context(ctx)) {
		if strings.HasPrefix(name, r.durable+"~") {
			t.Fatalf("the listener created a fresh service durable %s", name)
		}
	}
	if _, _, err := r.client.SelectionStore().Read(ctx, "durable."+r.durable); !errors.Is(err, consumernames.ErrNoRecord) {
		t.Fatalf("the listener's selection record read %v, want no record", err)
	}
}

func TestListenerDurableBindsWhileFreshSessionSelectionRefuses(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		marker func(*testing.T, *natsgo.Conn)
	}{
		{"missing sentinel", func(*testing.T, *natsgo.Conn) {}},
		{"malformed sentinel", storeStreamInfoOverTheSentinel},
		{"cutover not done", writeSentinelState(consumernames.SessionFamily, "")},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			client, conn := startingSentinelRig(t, row.marker)
			durable := bus.ListenerDurable("selection-refused-" + id.New())
			sub, err := startListenerSubscription(testwait.Context(t), client, durable, func(msg *natsgo.Msg) { _ = msg.Ack() }, nil)
			if err != nil {
				t.Fatalf("bind the fixed service durable with refusing session selection: %v", err)
			}
			t.Cleanup(func() { _ = sub.Unsubscribe() })
			if info, err := client.JS().ConsumerInfo(bus.Stream, durable); err != nil || info.Name != durable {
				t.Fatalf("service durable %+v (%v), want %s", info, err, durable)
			}
			fresh := []bus.ConnectOption{bus.WithConsumerNames(consumernames.ModeFresh)}
			rig := newSessionConsumerRigWithConnections(t, client, conn.ConnectedUrl(), conn.ConnectedUrl(), fresh, fresh)
			body := consumerRegistration("ses_refused_selection", "epoch-1")
			refused := rig.refusedSubscribe(t, body)
			refused.requireRefused(t, 503, refusal.ConsumerError.String())
			rig.requireNothingWritten(t, "ses_refused_selection")
			healthRig := newHealthzRepairRig(t, "healthz-refused-"+id.New())
			healthRig.deps.consumers = rig.deps.consumers
			answer := reportsOver(healthRig.deps).health(t, "while fresh session selection refuses")
			code, health := answer.code, answer.body
			if code != 503 || health["status"] != "not_ready" || health["consumer_names"] != "fresh" || !strings.Contains(fmt.Sprint(health["error"]), consumernames.SessionBucket) {
				t.Fatalf("bound listener with unadmitted sessions: /healthz = %d %v, want not_ready fresh session selection", code, health)
			}
		})
	}
}

func TestAnAddressOnlyDurableCorrectionKeepsPendingMessages(t *testing.T) {
	t.Parallel()
	r := newDurableRig(t, consumernames.ModeFresh)
	ctx := testwait.Context(t)
	config := listenerDurableConfig(r.client, r.durable)
	config.DeliverPolicy = natsgo.DeliverNewPolicy
	created, err := r.client.JS().AddConsumer(bus.Stream, &config, natsgo.Context(ctx))
	if err != nil {
		t.Fatal(err)
	}
	got := make(chan string, 3)
	sub := r.bindWith(t, func(msg *natsgo.Msg) { got <- string(msg.Data); _ = msg.Ack() })
	ack, err := r.client.JS().Publish("notifications.team.address-correction", []byte("acked"), natsgo.Context(ctx))
	if err != nil {
		t.Fatal(err)
	}
	if body := testwait.Receive(t, "the acknowledged message", got); body != "acked" {
		t.Fatal(body)
	}
	awaitDurableState(t, r.client, r.durable, 0, ack.Sequence)
	if err := sub.Unsubscribe(); err != nil {
		t.Fatal(err)
	}
	awaitPushBound(t, r.client, r.durable, false, "the old address to become unbound")
	for _, body := range []string{"one", "two"} {
		if _, err := r.client.JS().Publish("notifications.team.address-correction", []byte(body), natsgo.Context(ctx)); err != nil {
			t.Fatal(err)
		}
	}
	testwait.Until(t, "both messages to be pending", func() (uint64, bool) {
		info, err := r.client.JS().ConsumerInfo(bus.Stream, r.durable, natsgo.Context(ctx))
		if err != nil {
			return 0, false
		}
		return info.NumPending, info.NumPending == 2
	})
	original := testwait.Until(t, "the pending consumer to answer", func() (*natsgo.ConsumerInfo, bool) {
		info, err := r.client.JS().ConsumerInfo(bus.Stream, r.durable, natsgo.Context(ctx))
		return info, err == nil
	})
	original.Config.DeliverSubject = r.conn.NewInbox()
	updated, err := r.client.JS().UpdateConsumer(bus.Stream, &original.Config, natsgo.Context(ctx))
	if err != nil {
		t.Fatal(err)
	}
	if !updated.Created.Equal(created.Created) || updated.AckFloor.Stream != ack.Sequence || updated.NumPending != 2 {
		t.Fatalf("address update changed cursor or pending work: %+v; want floor %d and two pending", updated, ack.Sequence)
	}
	r.bindWith(t, func(msg *natsgo.Msg) { got <- string(msg.Data); _ = msg.Ack() })
	info, err := r.client.JS().ConsumerInfo(bus.Stream, r.durable, natsgo.Context(ctx))
	if err != nil {
		t.Fatal(err)
	}
	if !info.Created.Equal(created.Created) || info.Config.DeliverSubject != original.Config.DeliverSubject {
		t.Fatalf("corrected durable %+v, want the same creation with address %s", info, original.Config.DeliverSubject)
	}
	for _, want := range []string{"one", "two"} {
		if body := testwait.Receive(t, fmt.Sprintf("pending message %s", want), got); body != want {
			t.Fatalf("got %q, want %q", body, want)
		}
	}
}

func TestServiceSessionReaderFindsTheFreshConsumer(t *testing.T) {
	t.Parallel()
	r := newDurableRig(t, consumernames.ModeFresh)
	ctx := testwait.Context(t)
	consumers, err := bus.ConnectSessionConsumers([]string{r.uri}, 0, nil, bus.WithConsumerNames(consumernames.ModeFresh))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(consumers.Close)
	r.bind(t)
	const sessionID = "ses_service_floor"
	start, err := consumers.Ensure(ctx, sessionID, []string{"notifications.team.reader"}, 1)
	if err != nil {
		t.Fatal(err)
	}
	info, err := consumers.Info(ctx, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(info.Name, "session~") {
		t.Fatalf("session consumer %s is not fresh", info.Name)
	}
	sets, complete, err := consumers.SessionConsumerSets(ctx)
	if err != nil || !complete {
		t.Fatalf("list session consumer sets: complete=%t, err=%v", complete, err)
	}
	for session, set := range sets {
		for _, consumer := range set {
			if consumer.Name == r.durable {
				t.Fatalf("the session listing took the listener's durable %s for session %s", r.durable, session)
			}
		}
	}
	for _, mode := range []consumernames.Mode{consumernames.ModeFresh, consumernames.ModeFixed} {
		t.Run(string(mode), func(t *testing.T) {
			client, err := bus.Connect([]string{r.uri}, bus.WithConsumerNames(mode))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(client.Close)
			floor, known, err := client.SessionReadFloor(ctx, sessionID)
			if err != nil || known != (mode == consumernames.ModeFresh) || known && floor != start.AckFloor {
				t.Fatalf("service reader in %s mode read floor %d, known %t (%v); want known %t", mode, floor, known, err, mode == consumernames.ModeFresh)
			}
		})
	}
}

func TestFixedDurableCanBePreparedWhileTheOldNameIsBound(t *testing.T) {
	t.Parallel()
	r := newDurableRig(t, consumernames.ModeFresh)
	ctx := testwait.Context(t)
	oldName := r.durable + "~previous"
	config := listenerDurableConfig(r.client, oldName)
	config.DeliverPolicy, config.HeadersOnly = natsgo.DeliverNewPolicy, true
	if _, err := r.client.JS().AddConsumer(bus.Stream, &config, natsgo.Context(ctx)); err != nil {
		t.Fatal(err)
	}
	oldMessages := make(chan *natsgo.Msg, 2)
	sub, err := r.conn.Subscribe(config.DeliverSubject, func(msg *natsgo.Msg) { oldMessages <- msg })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := r.conn.Flush(); err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{"acked", "pending"} {
		if _, err := r.client.JS().Publish("notifications.team.prepare-fixed", []byte(body), natsgo.Context(ctx)); err != nil {
			t.Fatal(err)
		}
	}
	first := testwait.Receive(t, "the old durable's first message", oldMessages)
	if err := first.AckSync(natsgo.Context(ctx)); err != nil {
		t.Fatal(err)
	}
	pending := testwait.Receive(t, "the old durable's unacknowledged message", oldMessages)
	meta, err := pending.Metadata()
	if err != nil {
		t.Fatal(err)
	}
	old, err := r.client.JS().ConsumerInfo(bus.Stream, oldName, natsgo.Context(ctx))
	if err != nil {
		t.Fatal(err)
	}
	if !old.PushBound || old.NumAckPending != 1 {
		t.Fatalf("old durable is not bound with pending work: %+v", old)
	}
	prepared, err := r.client.JS().AddConsumer(bus.Stream, &natsgo.ConsumerConfig{Name: r.durable, Durable: r.durable, DeliverSubject: r.conn.NewInbox(),
		AckPolicy: natsgo.AckExplicitPolicy, ReplayPolicy: natsgo.ReplayInstantPolicy,
		DeliverPolicy: natsgo.DeliverByStartSequencePolicy, OptStartSeq: old.AckFloor.Stream + 1}, natsgo.Context(ctx))
	if err != nil {
		t.Fatal(err)
	}
	type delivery struct {
		seq  uint64
		body string
	}
	taken := make(chan delivery, 2)
	startReceiverRigOnHeldLeaseClock(t, r.uri, strings.TrimPrefix(r.durable, bus.ListenerDurable("")), "pod-new", func(_ context.Context, msg *natsgo.Msg) {
		if meta, err := msg.Metadata(); err == nil {
			taken <- delivery{meta.Sequence.Stream, string(msg.Data)}
		}
		_ = msg.Ack()
	}, testReceiveTiming(), patientLeaseTiming(), bus.WithConsumerNames(consumernames.ModeFresh))
	if got, want := testwait.Receive(t, "the prepared fixed durable to resume pending work", taken), (delivery{meta.Sequence.Stream, "pending"}); got != want {
		t.Fatalf("prepared consumer delivered %+v, want %+v", got, want)
	}
	later, err := r.client.JS().Publish("notifications.team.prepare-fixed", []byte("later"), natsgo.Context(ctx))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := testwait.Receive(t, "the prepared fixed durable's next message", taken), (delivery{later.Sequence, "later"}); got != want {
		t.Fatalf("prepared consumer delivered %+v, want %+v", got, want)
	}
	corrected := prepared.Config
	applyListenerConsumerPolicy(&corrected)
	bound, err := durableInfo(ctx, r.client, r.durable)
	if err != nil {
		t.Fatal(err)
	}
	if bound.Config.DeliverSubject == prepared.Config.DeliverSubject {
		t.Fatalf("the prepared consumer is received on %s, the address it was made with, want one of the receiver's own", bound.Config.DeliverSubject)
	}
	corrected.DeliverSubject = bound.Config.DeliverSubject
	if !reflect.DeepEqual(bound.Config, corrected) || !bound.Created.Equal(prepared.Created) {
		t.Fatalf("the received consumer is %+v, want the prepared one, made at %s, with the listener's consumer policy: %+v", bound, prepared.Created, corrected)
	}
	if old, err := r.client.JS().ConsumerInfo(bus.Stream, oldName, natsgo.Context(ctx)); err != nil || !old.PushBound {
		t.Fatalf("old consumer %+v (%v), want it still bound", old, err)
	}
}

func TestEachBindWithFreshSessionsWritesItsFixedDurableJudgment(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"missing", "unbound", "held"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			r := newDurableRig(t, consumernames.ModeFresh)
			var prior *natsgo.ConsumerInfo
			var old *bus.Client
			if state != "missing" {
				var err error
				old, err = bus.ConnectOwningStream([]string{r.uri}, bus.WithReplicas(1), bus.WithConsumerNames(consumernames.ModeFresh))
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(old.Close)
				sub, err := startListenerSubscription(testwait.Context(t), old, r.durable, func(msg *natsgo.Msg) { _ = msg.Ack() }, nil)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = sub.Unsubscribe() })
				if state == "unbound" {
					old.Close()
				}
				prior = awaitDurableInfo(t, r.client, r.durable, state == "held")
			}
			log, lines := newTestRelayLog(t)
			holder := &bindEvidenceHolder{log: log}
			start := serverNow(t, r.client)
			holder.started(start)
			from := serverNow(t, r.client)
			receiver := newDurableReceiver(durableReceiverOptions{
				client: r.client, consumer: r.durable,
				undecided: newUndecidedMessages(&firstReadiness{}),
				handle:    func(_ context.Context, msg *natsgo.Msg) { _ = msg.Ack() },
				refused:   func(err error) { t.Errorf("the receiver refused the fixed durable: %v", err) },
				logger:    listenerRigLogger(t, "fixed bind with fresh sessions"), timing: testReceiveTiming(), bindings: holder,
			})
			receiver.Start(nil)
			t.Cleanup(func() { receiver.Stop(testwait.Context(t)) })
			branch, source := bindBranchNone, bindReadConsumerInfo
			var to time.Time
			if state == "held" {
				testwait.Until(t, "the receiver to wait on the fixed durable's holder", func() (receiveState, bool) {
					state := receiver.report().State
					return state, state == receiveAwaitingBinding
				})
				to = serverNow(t, r.client)
				if binds := relayRecordsIn(lines.String(), relayEventBind, nil); len(binds) != 0 {
					t.Fatalf("waiting on the holder wrote bind records %v", binds)
				}
				branch = bindBranchHolder
				old.Close()
			}
			awaitReceiving(t, receiver, "the receiver to bind the fixed durable")
			if state != "held" {
				to = serverNow(t, r.client)
			}
			if state == "missing" {
				source = bindReadStreamInfo
			}
			binds := awaitRelayRecords(t, lines, relayEventBind, nil, 1)
			if len(binds) != 1 {
				t.Fatalf("bind records %v, want exactly one", binds)
			}
			info := awaitDurableInfo(t, r.client, r.durable, true)
			requireBindRecord(t, log, binds[0], branch, info.Config.DeliverSubject, prior, start, from, to, source)
			if report := receiver.report(); report.Subject != info.Config.DeliverSubject || !report.SubscriptionValid {
				t.Fatalf("receiver %+v does not receive the fixed durable %+v", report, info)
			}
			if evidence := holder.evidence(); evidence == nil || evidence.branch() != branch {
				t.Fatalf("published bind evidence %+v does not match branch %s", evidence, branch)
			}
		})
	}
}
