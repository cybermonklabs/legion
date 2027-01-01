package core_test

import (
	"encoding/json"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

// At each step the auth service places the wake-advisories subscriber in CLIENTS. There it hears
// the MSG_TERMINATED and MAX_DELIVERIES advisories of legion-go-P1-wake, a wake reader of the rig's
// project P1, which nats-server publishes in JETSTREAM, the account that holds ENVOY_NOTIFICATIONS,
// when the reader terms a wake and when its one delivery is spent; and it hears an acknowledgement
// of that reader that a client of CLIENTS sends, as a daemon there does. The hub refuses its
// subscription to the advisories of legion-go-P1-dispatch, which is not a wake reader.
func TestTheWakeAdvisoriesSubscriberHearsAWakeReaderInCLIENTS(t *testing.T) {
	t.Parallel()
	const (
		reader = "legion-go-P1-wake"
		other  = "legion-go-P1-dispatch"
		wake   = "notifications.legion.wake"
		acked  = "$JS.ACK.ENVOY_NOTIFICATIONS." + reader + ".1.9.9.1700000000000000000.0"
	)
	terminated := "$JS.EVENT.ADVISORY.CONSUMER.MSG_TERMINATED.ENVOY_NOTIFICATIONS."
	exceeded := "$JS.EVENT.ADVISORY.CONSUMER.MAX_DELIVERIES.ENVOY_NOTIFICATIONS."
	for _, step := range layoutSteps {
		t.Run(string(step), func(t *testing.T) {
			t.Parallel()
			sides, added := storeSides(t, natsLayout(t, step), bus.Stream)
			admin := sides[bus.Stream]
			sender := &rigStatic{name: "fixture-wake-ack-sender", account: natslayout.ClientsAccount, grant: natsgrant.Permissions{
				Publish: []string{"$JS.ACK.ENVOY_NOTIFICATIONS." + reader + ".>"}, Subscribe: []string{"_INBOX_wake_ack_sender.>"},
			}}
			r := startStepRig(t, step, nil, "", append(added, sender)...)
			side := static(t, r.s.url, admin.name, admin.seed)
			require.Equal(t, natslayout.JetStreamAccount, r.s.account(t, side.Conn), "the account that holds %s", bus.Stream)
			wakes, err := service(t, r.s.url, natsgrant.KindWakeAdvisories, "", "")
			require.NoError(t, err, "the auth service refused wake-advisories")
			require.Equal(t, natslayout.ClientsAccount, r.s.account(t, wakes.Conn), "the wake-advisories subscriber's account")
			acks := connectStatic(t, r.s.url, sender)
			require.Equal(t, natslayout.ClientsAccount, r.s.account(t, acks.Conn), "the acknowledgement sender's account")

			subscribe := func(subject string) *natsgo.Subscription {
				sub, err := wakes.SubscribeSync(subject)
				require.NoError(t, err)
				require.NoError(t, wakes.FlushWithContext(rigContext(t)))
				require.NoError(t, wakes.LastError(), "the subscription to %s", subject)
				return sub
			}
			terms, spent, acknowledged := subscribe(terminated+reader), subscribe(exceeded+reader), subscribe("$JS.ACK.ENVOY_NOTIFICATIONS."+reader+".>")
			_, err = wakes.SubscribeSync(terminated + other)
			require.NoError(t, err)
			require.NoError(t, wakes.FlushWithContext(rigContext(t)))
			v, ok := violationOf(wakes.LastError())
			require.True(t, ok && v == (violation{operation: "Subscription", subject: terminated + other}),
				"the subscription to %s was not refused: %v", terminated+other, wakes.LastError())

			createIn(t, side.Conn, bus.Stream, wake)
			consumer, err := rigJetStream(t, side.Conn).CreateOrUpdateConsumer(rigContext(t), bus.Stream, jetstream.ConsumerConfig{
				Durable: reader, FilterSubject: wake, AckPolicy: jetstream.AckExplicitPolicy, MaxDeliver: 1,
			})
			require.NoError(t, err)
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

			storeOn(t, side.Conn, wake, "a wake to terminate")
			msgs := fetch(10 * time.Second)
			require.Len(t, msgs, 1)
			require.NoError(t, msgs[0].Term())
			kind, named := advisoryOf(terms)
			require.Equal(t, "io.nats.jetstream.advisory.v1.terminated", kind)
			require.Equal(t, reader, named)

			storeOn(t, side.Conn, wake, "a wake to give up")
			msgs = fetch(10 * time.Second)
			require.Len(t, msgs, 1)
			require.NoError(t, msgs[0].Nak())
			require.Empty(t, fetch(500*time.Millisecond), "the reader was handed its wake past MaxDeliver 1")
			kind, named = advisoryOf(spent)
			require.Equal(t, "io.nats.jetstream.advisory.v1.max_deliver", kind)
			require.Equal(t, reader, named)

			require.NoError(t, acks.Publish(acked, []byte("+ACK")))
			require.NoError(t, acks.FlushWithContext(rigContext(t)))
			msg, err := acknowledged.NextMsgWithContext(rigContext(t))
			require.NoError(t, err, "the acknowledgement did not reach the subscriber")
			require.Equal(t, acked, msg.Subject)
			require.Equal(t, "+ACK", string(msg.Data))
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
