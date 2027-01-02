package core_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

// wakeAdvisoriesRig is a hub that holds ENVOY_NOTIFICATIONS, with a side in the account that holds it,
// the wake-advisories subscriber signed in through the auth service with its own inbox prefix, and a
// sender of a reader's acknowledgements in the subscriber's account, as a daemon there sends them.
type wakeAdvisoriesRig struct {
	side, subscriber, sender *rigClient
	stream                   jetstream.Stream
}

// startWakeAdvisoriesRig starts the hub at step: with no step, as today's hubs run, every client and
// the stream sit in $G; at a layout step the stream sits in JETSTREAM and the subscriber and the
// sender in CLIENTS. At native the subscriber has an account of its own, and the sender stands where a
// daemon does.
func startWakeAdvisoriesRig(t *testing.T, step natslayout.Step) wakeAdvisoriesRig {
	t.Helper()
	if step == natslayout.StepNative {
		return startNativeWakeAdvisoriesRig(t)
	}
	sender := &rigStatic{name: "fixture-wake-ack-sender", grant: natsgrant.Permissions{
		Publish: []string{"$JS.ACK." + bus.Stream + ".>"}, Subscribe: []string{"_INBOX_wake_ack_sender.>"},
	}}
	var s *rigServer
	var admin *rigStatic
	holder, clients := natslayout.SourceGlobal, natslayout.SourceGlobal
	if step == natslayout.StepNone {
		h := newRigHub(t, natslayout.StepNone)
		admin = adminIn("")
		s = startRigServer(t, "layout-default", "", withStatic(t, h.text(t, natslayout.Layout{}), admin, sender))
		h.startCallout(t, []string{s.url}, "")
	} else {
		sides, added := storeSides(t, natsLayout(t, step), bus.Stream)
		admin = sides[bus.Stream]
		sender.account = natslayout.ClientsAccount
		s = startStepRig(t, step, nil, "", append(added, sender)...).s
		holder, clients = natslayout.JetStreamAccount, natslayout.ClientsAccount
	}
	side := static(t, s.url, admin.name, admin.seed)
	require.Equal(t, holder, s.account(t, side.Conn), "the account that holds %s", bus.Stream)
	subscriber, err := service(t, s.url, natsgrant.KindWakeAdvisories, "", "")
	require.NoError(t, err, "the auth service refused wake-advisories")
	require.Equal(t, clients, s.account(t, subscriber.Conn), "the wake-advisories subscriber's account")
	acks := connectStatic(t, s.url, sender)
	require.Equal(t, clients, s.account(t, acks.Conn), "the acknowledgement sender's account")
	return wakeAdvisoriesRig{side: side, subscriber: subscriber, sender: acks, stream: wakeStream(t, side)}
}

func wakeStream(t *testing.T, side *rigClient) jetstream.Stream {
	t.Helper()
	var filters []string
	for _, consumer := range natsgrant.WakeAdvisoriesPool() {
		if !slices.Contains(filters, consumer.Filter) {
			filters = append(filters, consumer.Filter)
		}
	}
	return createIn(t, side.Conn, bus.Stream, filters...)
}

func startNativeWakeAdvisoriesRig(t *testing.T) wakeAdvisoriesRig {
	t.Helper()
	h := newNativeHub(t)
	l := h.layout(t, nil)
	admin := everythingIn(natslayout.JetStreamAccount)
	reader := nativeWakeAdvisories(t, l)
	daemon := nativeLogin(l, natsgrant.KindDaemon, natscred.ServiceUser, natslayout.AtNative(natsgrant.KindDaemon, natsgrant.Daemon()))
	s := startRigServer(t, "layout-native", "", withStatic(t, h.text(t, l), admin, reader, daemon))
	side := static(t, s.url, admin.name, admin.seed)
	return wakeAdvisoriesRig{side: side, subscriber: reader.connect(t, s.url), sender: daemon.connect(t, s.url), stream: wakeStream(t, side)}
}

func nativeWakeAdvisories(t *testing.T, l natslayout.Layout) *rigStatic {
	t.Helper()
	grant, err := natsgrant.WakeAdvisories(natslayout.AccountWord(natslayout.JetStreamAccount), rigWakeReaders)
	require.NoError(t, err)
	return nativeLogin(l, natsgrant.KindWakeAdvisories, natscred.ServiceUser, grant)
}

// wakeCreate is the request by which the agent-infra subscriber makes consumer, delivering to
// deliver: a new push consumer of headers alone, with no acknowledgement, flow control, a
// heartbeat of 5 s, removed 60 s after its subscriber goes, kept in memory, with no durable name.
func wakeCreate(t *testing.T, consumer natsgrant.WakeAdvisoriesConsumer, deliver string) []byte {
	t.Helper()
	body, err := json.Marshal(map[string]any{"stream_name": bus.Stream, "action": "create", "config": map[string]any{
		"name": consumer.Name, "deliver_subject": deliver, "filter_subject": consumer.Filter, "deliver_policy": "new", "ack_policy": "none",
		"headers_only": true, "flow_control": true, "idle_heartbeat": int64(5 * time.Second), "inactive_threshold": int64(60 * time.Second),
		"mem_storage": true, "num_replicas": 1,
	}})
	require.NoError(t, err)
	return body
}

// With no layout step, as today's hubs run, and at each layout step, the wake-advisories subscriber
// makes each consumer of its pool on the consumer's create subject, delivering to a fresh subject
// under its own inbox prefix, and each consumer delivers the wakes of its form that are stored
// after. A second create of a name still in use, delivering elsewhere, is refused; the same create
// again answers the same consumer. The subscriber hears the MSG_TERMINATED and MAX_DELIVERIES
// advisories of legion-go-P1-wake, a reader the rig enrolls, when the reader terms a wake and when
// its one delivery is spent, and an acknowledgement of that reader that a client of its account
// sends. The hub refuses it consumer info, a stored message, the durable create of a name of its
// pool, the create of a name of its pool on a filter that is not the wake filter of that name's
// form, the create that names legion-go-P1-wake on its filter (an update of a reader it enrolls),
// and the create of wake-advisories-4-all, a name past its pool of twelve, on the shared wake
// filter. The hub refuses it the subscription to the advisories and to the acknowledgements of a
// reader it does not enroll, and another client's inbox.
func TestTheWakeAdvisoriesSubscriberReadsWakesAndHearsItsReaders(t *testing.T) {
	t.Parallel()
	const (
		reader = "legion-go-P1-wake"
		other  = "legion-go-P1-dispatch"
		acked  = "$JS.ACK." + bus.Stream + "." + reader + ".1.9.9.1700000000000000000.0"
	)
	require.Contains(t, rigWakeReaders, reader)
	require.NotContains(t, rigWakeReaders, other)
	terminated := "$JS.EVENT.ADVISORY.CONSUMER.MSG_TERMINATED." + bus.Stream + "."
	exceeded := "$JS.EVENT.ADVISORY.CONSUMER.MAX_DELIVERIES." + bus.Stream + "."
	wakeOf := map[string]string{natsgrant.WakeFormAll: bus.LegionWakeTopic}
	for form, private := range map[string]bool{natsgrant.WakeFormProject: false, natsgrant.WakeFormPrivate: true} {
		subject, err := listenerwire.ProjectWakeSubject("P1", private)
		require.NoError(t, err)
		wakeOf[form] = subject
	}
	pool := natsgrant.WakeAdvisoriesPool()
	filterOf := map[string]string{}
	for _, consumer := range pool {
		filterOf[consumer.Form] = consumer.Filter
	}
	shared := pool[0]
	require.Equal(t, natsgrant.WakeFormAll, shared.Form, "the pool's first consumer")
	thirteenth := natsgrant.WakeAdvisoriesConsumer{Generation: 4, Form: natsgrant.WakeFormAll, Name: natsgrant.KindWakeAdvisories + "-4-" + natsgrant.WakeFormAll, Filter: bus.LegionWakeTopic}
	for _, step := range append([]natslayout.Step{natslayout.StepNone, natslayout.StepNative}, layoutSteps...) {
		name := string(step)
		if step == natslayout.StepNone {
			name = "default"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := startWakeAdvisoriesRig(t, step)
			wakes := r.subscriber
			subscribe := func(subject string) *natsgo.Subscription {
				sub, err := wakes.SubscribeSync(subject)
				require.NoError(t, err)
				require.NoError(t, wakes.FlushWithContext(rigContext(t)))
				require.NoError(t, wakes.LastError(), "the subscription to %s", subject)
				return sub
			}

			deliveries := map[string]*natsgo.Subscription{}
			for _, consumer := range natsgrant.WakeAdvisoriesPool() {
				deliver := wakes.NewInbox()
				require.True(t, bus.SubjectContains(natslayout.WakeAdvisoriesInbox()+".>", deliver), "the subscriber's inbox %s", deliver)
				deliveries[consumer.Name] = subscribe(deliver)
				answer := requireAPIAnswer(t, wakes.Conn, consumer.CreateSubject(), wakeCreate(t, consumer, deliver))
				var created struct{ Name string }
				require.NoError(t, json.Unmarshal(answer.Data, &created))
				require.Equal(t, consumer.Name, created.Name, "the answer to the create of %s: %s", consumer.Name, answer.Data)
				requireAPIAnswer(t, wakes.Conn, consumer.CreateSubject(), wakeCreate(t, consumer, deliver))
				requireAPIError(t, wakes.Conn, consumer.CreateSubject(), wakeCreate(t, consumer, wakes.NewInbox()), natsserver.JSConsumerAlreadyExists)
			}
			for _, form := range []string{natsgrant.WakeFormAll, natsgrant.WakeFormProject, natsgrant.WakeFormPrivate} {
				storeOn(t, r.side.Conn, wakeOf[form], "a wake of the form "+form)
			}
			for _, consumer := range natsgrant.WakeAdvisoriesPool() {
				for {
					msg, err := deliveries[consumer.Name].NextMsgWithContext(rigContext(t))
					require.NoError(t, err, "%s delivered no wake", consumer.Name)
					if msg.Header.Get("Status") != "" {
						continue
					}
					require.Equal(t, wakeOf[consumer.Form], msg.Subject, "the wake %s delivered", consumer.Name)
					require.Empty(t, msg.Data, "%s delivers headers alone", consumer.Name)
					break
				}
			}

			terms, spent, acknowledged := subscribe(terminated+reader), subscribe(exceeded+reader), subscribe("$JS.ACK."+bus.Stream+"."+reader+".>")
			for _, refused := range []string{terminated + other, "$JS.ACK." + bus.Stream + "." + other + ".>", "_INBOX.notifications.Fq3kZ.*"} {
				before := wakes.LastError()
				_, err := wakes.SubscribeSync(refused)
				require.NoError(t, err)
				requireNewViolation(t, wakes, before, "Subscription", refused)
			}
			refusedCall := func(subject string, body []byte) {
				t.Helper()
				answer, err := jsRequest(t, wakes.Conn, subject, body)
				var data []byte
				if answer != nil {
					data = answer.Data
				}
				v, ok := violationOf(err)
				require.True(t, ok && v == violation{operation: "Publish", subject: subject}, "%s was not refused: %v %s", subject, err, data)
			}
			refusedCall("$JS.API.CONSUMER.INFO."+bus.Stream+"."+reader, nil)
			refusedCall("$JS.API.STREAM.MSG.GET."+bus.Stream, []byte(`{"last_by_subj":"`+bus.LegionWakeTopic+`"}`))
			durable, err := json.Marshal(map[string]any{"stream_name": bus.Stream, "config": map[string]any{
				"durable_name": shared.Name, "deliver_subject": wakes.NewInbox(), "filter_subject": shared.Filter, "ack_policy": "none",
			}})
			require.NoError(t, err)
			refusedCall("$JS.API.CONSUMER.DURABLE.CREATE."+bus.Stream+"."+shared.Name, durable)
			for _, filter := range []string{"notifications.agent.>", filterOf[natsgrant.WakeFormProject], filterOf[natsgrant.WakeFormPrivate]} {
				elsewhere := shared
				elsewhere.Filter = filter
				refusedCall(elsewhere.CreateSubject(), wakeCreate(t, elsewhere, wakes.NewInbox()))
			}
			refusedCall(thirteenth.CreateSubject(), wakeCreate(t, thirteenth, wakes.NewInbox()))

			consumer, err := rigJetStream(t, r.side.Conn).CreateOrUpdateConsumer(rigContext(t), bus.Stream, jetstream.ConsumerConfig{
				Durable: reader, FilterSubject: bus.LegionWakeTopic, AckPolicy: jetstream.AckExplicitPolicy, MaxDeliver: 1, DeliverPolicy: jetstream.DeliverNewPolicy,
			})
			require.NoError(t, err)
			update, err := json.Marshal(map[string]any{"stream_name": bus.Stream, "action": "update", "config": map[string]any{
				"durable_name": reader, "name": reader, "filter_subject": bus.LegionWakeTopic, "ack_policy": "explicit", "max_deliver": 2, "deliver_policy": "new",
			}})
			require.NoError(t, err)
			refusedCall("$JS.API.CONSUMER.CREATE."+bus.Stream+"."+reader+"."+bus.LegionWakeTopic, update)
			fetch := func(wait time.Duration) []jetstream.Msg {
				batch, err := consumer.Fetch(1, jetstream.FetchMaxWait(wait))
				require.NoError(t, err)
				var msgs []jetstream.Msg
				for msg := range batch.Messages() {
					msgs = append(msgs, msg)
				}
				return msgs
			}
			advisoryOf := func(sub *natsgo.Subscription) (kind, consumer string) {
				msg, err := sub.NextMsgWithContext(rigContext(t))
				require.NoError(t, err, "nothing reached %s", sub.Subject)
				var got struct{ Type, Stream, Consumer string }
				require.NoError(t, json.Unmarshal(msg.Data, &got))
				require.Equal(t, bus.Stream, got.Stream)
				return got.Type, got.Consumer
			}

			storeOn(t, r.side.Conn, bus.LegionWakeTopic, "a wake to terminate")
			msgs := fetch(10 * time.Second)
			require.Len(t, msgs, 1)
			require.NoError(t, msgs[0].Term())
			kind, named := advisoryOf(terms)
			require.Equal(t, "io.nats.jetstream.advisory.v1.terminated", kind)
			require.Equal(t, reader, named)

			storeOn(t, r.side.Conn, bus.LegionWakeTopic, "a wake to give up")
			msgs = fetch(10 * time.Second)
			require.Len(t, msgs, 1)
			require.NoError(t, msgs[0].Nak())
			require.Empty(t, fetch(500*time.Millisecond), "the reader was handed its wake past MaxDeliver 1")
			kind, named = advisoryOf(spent)
			require.Equal(t, "io.nats.jetstream.advisory.v1.max_deliver", kind)
			require.Equal(t, reader, named)

			require.NoError(t, r.sender.Publish(acked, []byte("+ACK")))
			require.NoError(t, r.sender.FlushWithContext(rigContext(t)))
			arrives, stop := context.WithTimeout(rigContext(t), ackArrives)
			defer stop()
			var own []string
			for {
				msg, err := acknowledged.NextMsgWithContext(arrives)
				require.NoError(t, err, "the sender's acknowledgement did not reach the subscriber; it heard %q", own)
				if msg.Subject == acked {
					require.Equal(t, "+ACK", string(msg.Data))
					break
				}
				own = append(own, string(msg.Data))
			}
			if step == natslayout.StepNone {
				require.Equal(t, []string{"+TERM", "-NAK"}, own, "in $G the subscriber hears the reader's own acknowledgements")
			}
			if step == natslayout.StepNative {
				require.Empty(t, own, "the account that holds the log passes on no acknowledgement of its own")
			}
		})
	}
}

const ackArrives = 10 * time.Second

func TestTheWakeAdvisoriesSubscriberHearsEachAcknowledgementOnceAtNative(t *testing.T) {
	t.Parallel()
	h := newNativeHub(t)
	l := h.layout(t, nil)
	wakes, log := nativeWakeAdvisories(t, l), everythingIn(natslayout.JetStreamAccount)
	log.grant.Subscribe = []string{">"}
	daemon := nativeLogin(l, natsgrant.KindDaemon, natscred.ServiceUser, natslayout.AtNative(natsgrant.KindDaemon, natsgrant.Daemon()))
	watch := nativeLogin(l, natsgrant.KindSessionWatch, natscred.ServiceUser, natsgrant.SessionWatch())
	c := startRigCluster(t, withStatic(t, h.text(t, l), wakes, log, daemon, watch))
	for _, row := range []struct {
		name, reader string
		sender       *rigStatic
	}{
		{"a-daemon", "legion-go-P1-wake", daemon},
		{"the-session-watch", natsgrant.SessionWatchDurable, watch},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			require.Contains(t, rigWakeReaders, row.reader)
			acks := "$JS.ACK." + bus.Stream + "." + row.reader + "."
			listen := func(login *rigStatic, s *rigServer) *natsgo.Subscription {
				conn := static(t, s.url, login.name, login.seed)
				sub, err := conn.SubscribeSync(acks + ">")
				require.NoError(t, err)
				require.NoError(t, conn.FlushWithContext(rigContext(t)))
				require.NoError(t, conn.LastError(), "%s subscribes to %s>", login.name, acks)
				return sub
			}
			listeners := map[string]*natsgo.Subscription{wakes.name: listen(wakes, c.servers[0]), log.name: listen(log, c.servers[2])}
			senders := map[string]*rigClient{}
			for i, s := range c.servers {
				senders[fmt.Sprintf("%s1.%d.1.1700000000000000000.0", acks, i+1)] = static(t, s.url, row.sender.name, row.sender.seed)
			}
			send := func(subject string) {
				require.NoError(t, senders[subject].Publish(subject, []byte("+ACK")))
				require.NoError(t, senders[subject].FlushWithContext(rigContext(t)))
			}
			next := func(sub *natsgo.Subscription, wait time.Duration) (string, bool) {
				msg, err := sub.NextMsg(wait)
				if err != nil {
					require.ErrorIs(t, err, natsgo.ErrTimeout)
					return "", false
				}
				return msg.Subject, true
			}
			drain := func(sub *natsgo.Subscription) []string {
				var heard []string
				for got, more := next(sub, time.Millisecond); more; got, more = next(sub, time.Millisecond) {
					heard = append(heard, got)
				}
				return heard
			}
			hears := func(sub *natsgo.Subscription, subject string) bool {
				arrives, stop := context.WithTimeout(rigContext(t), ackArrives)
				defer stop()
				for arrives.Err() == nil {
					send(subject)
					for got, more := next(sub, 50*time.Millisecond); more; got, more = next(sub, 50*time.Millisecond) {
						if got == subject {
							return true
						}
					}
				}
				return false
			}
			for subject, sender := range senders {
				for listener, sub := range listeners {
					require.True(t, hears(sub, subject), "%s never heard %s, sent on %s", listener, subject, sender.ConnectedServerName())
				}
			}
			testwait.Span(t, noAnswer, "the repeated acknowledgements have all arrived before each is sent once")
			for _, sub := range listeners {
				drain(sub)
			}
			for subject := range senders {
				send(subject)
			}
			testwait.Span(t, noAnswer, "a second copy takes another way through the servers, and comes as fast as the first")
			for listener, sub := range listeners {
				require.ElementsMatch(t, slices.Collect(maps.Keys(senders)), drain(sub), "%s hears each acknowledgement once", listener)
			}
			for subject, sender := range senders {
				require.Empty(t, sender.errs.String(), "the server refused the sender of %s", subject)
			}
		})
	}
}

// hearsAWakeReadersTerm has a reader's term of a stored message make the MSG_TERMINATED advisory of
// legion-go-P1-wake, a wake reader of the rig's project P1, reach the wake-advisories subscriber on
// conn. store holds ENVOY_NOTIFICATIONS, or makes it as provideReviewedStores does; the reader and
// the message are removed after, so the stores stay as the other kinds' cases expect them.
func hearsAWakeReadersTerm(t *testing.T, store, conn *natsgo.Conn) {
	t.Helper()
	const reader, subject = "legion-go-P1-wake", "notifications.agent.p1.s1"
	advisories, err := conn.SubscribeSync("$JS.EVENT.ADVISORY.CONSUMER.MSG_TERMINATED.ENVOY_NOTIFICATIONS." + reader)
	require.NoError(t, err)
	require.NoError(t, conn.FlushWithContext(rigContext(t)))
	require.NoError(t, conn.LastError())
	stream, err := rigJetStream(t, store).CreateStream(rigContext(t), jetstream.StreamConfig{Name: bus.Stream, Subjects: bus.StreamCarriedSubjects(), Storage: jetstream.MemoryStorage})
	require.NoError(t, err)
	seq := storeOn(t, store, subject, "a wake to terminate")
	consumer, err := stream.CreateConsumer(rigContext(t), jetstream.ConsumerConfig{
		Durable: reader, FilterSubject: subject, AckPolicy: jetstream.AckExplicitPolicy, DeliverPolicy: jetstream.DeliverByStartSequencePolicy, OptStartSeq: seq,
	})
	require.NoError(t, err)
	batch, err := consumer.Fetch(1, jetstream.FetchMaxWait(10*time.Second))
	require.NoError(t, err)
	msg, ok := <-batch.Messages()
	require.True(t, ok, "the reader was handed no message: %v", batch.Error())
	require.NoError(t, msg.Term())
	heard, err := advisories.NextMsgWithContext(rigContext(t))
	require.NoError(t, err, "the term's advisory did not reach the wake-advisories subscriber")
	var advisory struct{ Type, Stream, Consumer string }
	require.NoError(t, json.Unmarshal(heard.Data, &advisory))
	require.Equal(t, struct{ Type, Stream, Consumer string }{"io.nats.jetstream.advisory.v1.terminated", bus.Stream, reader}, advisory)
	require.NoError(t, stream.DeleteConsumer(rigContext(t), reader))
	require.NoError(t, stream.DeleteMsg(rigContext(t), seq))
}
