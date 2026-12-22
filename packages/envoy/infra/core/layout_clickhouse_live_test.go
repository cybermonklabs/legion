package core_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/topology"
)

// clickHouseDurables are the durables ClickHouse's reader pulls, each with the stream it reads.
var clickHouseDurables = []struct{ stream, name string }{{bus.Stream, bus.ClickHouseDurable}, {topology.CIEventsStream, topology.ClickHouseCIDurable}}

// dispatchDeliver is the deliver subject of the drive's Dispatch durable: under the reply root that
// JETSTREAM exports to CLIENTS at either step, _INBOX.> at the first hold and _INBOX.notifications.>
// at the containment cut.
const dispatchDeliver = "_INBOX.notifications.layout_dispatch"

// clickHouseDrive is one drive of ClickHouse's reader on a step's render: its rig, the reader's
// connection, and each message the reader's _INBOX.> subscription received, up to the confirmation
// of its last acknowledgement, that is not its own.
type clickHouseDrive struct {
	r       *stepRig
	reader  *rigClient
	foreign []*natsgo.Msg
}

// driveClickHouseReader is TestClickHouseReceivesOnlyItsOwnReplies' drive on step's render. With
// each of ClickHouse's durables holding a message, the reader, subscribed to every reply inbox,
// pulls one message from each while a listener-grant client creates its durable and pulls a
// message and a Dispatch-grant client's push durable delivers a message to its inbox; then it
// acknowledges both, each acknowledgement confirmed on its own inbox, and each durable's
// acknowledgement floor moves. The reader is the user calloutd admits, or the static user seated
// where seated is not nil, connected with clickHouseInbox. A message is the reader's own when it
// answers on clickHouseInbox or is a delivery whose acknowledgement subject names one of its
// durables. The server sends a connection its messages in order, so another client's reply, sent
// before the last confirmation, comes before it.
func driveClickHouseReader(t *testing.T, step natslayout.Step, seated *rigStatic) clickHouseDrive {
	t.Helper()
	sides, added := storeSides(t, natsLayout(t, step), bus.Stream, topology.CIEventsStream)
	if seated != nil {
		added = append(added, seated)
	}
	r := startStepRig(t, step, nil, "", added...)
	side := map[string]*rigClient{}
	for _, d := range clickHouseDurables {
		side[d.stream] = static(t, r.s.url, sides[d.stream].name, sides[d.stream].seed)
	}
	createIn(t, side[bus.Stream].Conn, bus.Stream, bus.StreamCarriedSubjects()...)
	createIn(t, side[topology.CIEventsStream].Conn, topology.CIEventsStream, topology.CIEventsSubjects)
	storeOn(t, side[bus.Stream].Conn, "notifications.agent.p1.s1", "notification")
	storeOn(t, side[topology.CIEventsStream].Conn, instance(topology.CIEventsSubjects), "ci event")
	for _, d := range clickHouseDurables {
		_, err := rigJetStream(t, side[d.stream].Conn).CreateOrUpdateConsumer(rigContext(t), d.stream, jetstream.ConsumerConfig{Durable: d.name, AckPolicy: jetstream.AckExplicitPolicy, AckWait: time.Hour})
		require.NoError(t, err)
	}

	var reader *rigClient
	if seated == nil {
		var err error
		reader, err = r.callout.clickHouseClient(t, r.s.url, natsgo.CustomInboxPrefix(clickHouseInbox))
		require.NoError(t, err)
	} else {
		reader = static(t, r.s.url, seated.name, seated.seed, natsgo.CustomInboxPrefix(clickHouseInbox))
	}
	inboxes, err := reader.SubscribeSync("_INBOX.>")
	require.NoError(t, err)
	require.NoError(t, reader.Flush())
	var pending []jetstream.Msg
	for _, d := range clickHouseDurables {
		consumer, err := rigJetStream(t, reader.Conn).Consumer(rigContext(t), d.stream, d.name)
		require.NoError(t, err, "the reader's info of %s", d.name)
		batch, err := consumer.Fetch(1, jetstream.FetchMaxWait(testwait.UntilGiveUp(t)))
		require.NoError(t, err, "the reader's pull of %s", d.name)
		msg, ok := <-batch.Messages()
		require.True(t, ok, "the reader's pull of %s delivered nothing: %v", d.name, batch.Error())
		pending = append(pending, msg)
	}

	listener := static(t, r.s.url, rigListener, r.hub.seeds[rigListener])
	listenerDurable, err := rigJetStream(t, listener.Conn).CreateOrUpdateConsumer(rigContext(t), bus.Stream, jetstream.ConsumerConfig{Durable: bus.ListenerDurable(rigListener), AckPolicy: jetstream.AckExplicitPolicy})
	require.NoError(t, err, "the listener's durable create")
	batch, err := listenerDurable.Fetch(1, jetstream.FetchMaxWait(testwait.UntilGiveUp(t)))
	require.NoError(t, err)
	_, ok := <-batch.Messages()
	require.True(t, ok, "the listener's pull delivered nothing: %v", batch.Error())

	dispatch := static(t, r.s.url, rigDispatch, r.hub.seeds[rigDispatch])
	deliveries, err := dispatch.SubscribeSync(dispatchDeliver)
	require.NoError(t, err)
	require.NoError(t, dispatch.Flush())
	filter := "notifications.dispatch.acme.issue"
	storeOn(t, side[bus.Stream].Conn, filter, "issue")
	requireAPIAnswer(t, dispatch.Conn, "$JS.API.CONSUMER.CREATE."+bus.Stream+"."+bus.DispatchDeliveryDurable+"."+filter,
		[]byte(`{"stream_name":"`+bus.Stream+`","config":{"durable_name":"`+bus.DispatchDeliveryDurable+`","deliver_subject":"`+dispatchDeliver+`","filter_subject":"`+filter+`","ack_policy":"explicit"}}`))
	delivery, err := deliveries.NextMsg(testwait.UntilGiveUp(t))
	require.NoError(t, err, "Dispatch's durable delivered nothing")
	require.Equal(t, filter, delivery.Subject)

	for _, msg := range pending {
		require.NoError(t, msg.DoubleAck(rigContext(t)), "the reader's acknowledgement")
	}
	for _, d := range clickHouseDurables {
		consumer, err := rigJetStream(t, side[d.stream].Conn).Consumer(rigContext(t), d.stream, d.name)
		require.NoError(t, err)
		info, err := consumer.Info(rigContext(t))
		require.NoError(t, err)
		require.EqualValues(t, 1, info.AckFloor.Consumer, "%s's acknowledgement floor", d.name)
		require.Zero(t, info.NumAckPending, "%s holds an unacknowledged message", d.name)
	}
	var foreign []*natsgo.Msg
	for confirmations := 0; confirmations < len(pending); {
		msg, err := inboxes.NextMsg(testwait.UntilGiveUp(t))
		require.NoError(t, err, "the reader's inbox subscription received no confirmation of its acknowledgements")
		own := strings.HasPrefix(msg.Subject, clickHouseInbox+".") ||
			slices.ContainsFunc(clickHouseDurables, func(d struct{ stream, name string }) bool {
				return strings.HasPrefix(msg.Reply, "$JS.ACK."+d.stream+"."+d.name+".")
			})
		switch {
		case !own:
			foreign = append(foreign, msg)
		case len(msg.Data) == 0 && msg.Header == nil:
			confirmations++
		}
	}
	return clickHouseDrive{r: r, reader: reader, foreign: foreign}
}

// described is each message as its subject and its reply subject, for a failure to name.
func described(msgs []*natsgo.Msg) []string {
	var lines []string
	for _, m := range msgs {
		lines = append(lines, m.Subject+" (reply "+m.Reply+")")
	}
	return lines
}

// ClickHouse's reader receives only its own replies at the containment cut. declared: through the
// drive of TestClickHouseReceivesOnlyItsOwnReplies on the containment render, where CLIENTS imports
// JETSTREAM's reply roots under the notification account's word alone, the reader's inbox
// subscription receives no other client's message; then the reader is found placed in CLICKHOUSE.
// The reply check comes first, so a reader placed in CLIENTS fails on what it received.
// in-clients: the reader's grant (natsgrant.ClickHouse) on a static user seated in CLIENTS, through
// the same drive, receives the message the listener's durable delivered to the listener. calloutd
// places the reader by the step placements it was built with, which no declaration the test renders
// reaches, so the row seats the reader's grant in CLIENTS in place of a mutated declaration.
func TestClickHouseReceivesOnlyItsOwnRepliesAtTheContainmentCut(t *testing.T) {
	t.Parallel()
	t.Run("declared", func(t *testing.T) {
		t.Parallel()
		d := driveClickHouseReader(t, natslayout.StepContainment, nil)
		require.Empty(t, described(d.foreign), "ClickHouse's reader received another client's message")
		require.Equal(t, natslayout.ClickHouseAccount, d.r.s.account(t, d.reader.Conn))
	})
	t.Run("in-clients", func(t *testing.T) {
		t.Parallel()
		seated := &rigStatic{name: "fixture-clickhouse-in-clients", account: natslayout.ClientsAccount, grant: natsgrant.ClickHouse()}
		d := driveClickHouseReader(t, natslayout.StepContainment, seated)
		require.Equal(t, natslayout.ClientsAccount, d.r.s.account(t, d.reader.Conn))
		listenerPull := "$JS.ACK." + bus.Stream + "." + bus.ListenerDurable(rigListener) + "."
		require.True(t, slices.ContainsFunc(d.foreign, func(m *natsgo.Msg) bool { return strings.HasPrefix(m.Reply, listenerPull) }),
			"the reader seated in CLIENTS did not receive the listener's pull; it received %v", described(d.foreign))
	})
}

// inGlobal is text with users added to its authorization block, outside every account, where the
// server holds them in $G. A step's render, whose authorization block holds the callout alone, gets
// a users list there first.
func inGlobal(t *testing.T, text string, users ...*rigStatic) string {
	t.Helper()
	const block, list = "authorization {\n", "authorization {\n  users: [\n"
	if !strings.Contains(text, list) {
		require.Equal(t, 1, strings.Count(text, block), "the render holds no one authorization block")
		text = strings.Replace(text, block, list+"  ]\n", 1)
	}
	return withStatic(t, text, users...)
}

// A user in $G has JetStream only under the default render. The user is a test-only static user
// under the listener's own grant (natsgrant.Listener), written in the authorization block, outside
// every account. default: under the default render, its create of the notification stream and of
// the listener's durable are each answered, and the durable is made. On each step's render, where
// the store side holds the notification stream: global: the same user's create of the durable is
// refused by JetStream's error 10039 (natsserver.JSNotEnabledForAccountErr), and no durable is
// made; clients: the listener's own user, which the render places in CLIENTS, has the same create
// answered, and the durable is made. A render that leaves the listener in $G fails clients on that
// error, and a default render that declares an account fails default on it.
func TestAUserInGHasJetStreamOnlyUnderTheDefaultRender(t *testing.T) {
	t.Parallel()
	durable := bus.ListenerDurable(rigListener)
	create := "$JS.API.CONSUMER.CREATE." + bus.Stream + "." + durable
	body := []byte(`{"stream_name":"` + bus.Stream + `","config":{"durable_name":"` + durable + `","ack_policy":"explicit"}}`)
	inG := func() *rigStatic {
		return &rigStatic{name: "fixture-listener-in-global", grant: natsgrant.Listener(rigListener)}
	}
	t.Run("default", func(t *testing.T) {
		t.Parallel()
		h := newRigHub(t, natslayout.StepNone)
		user, admin := inG(), adminIn("")
		s := startRigServer(t, "layout-default", "", inGlobal(t, h.text(t, natslayout.Layout{}), user, admin))
		c := static(t, s.url, user.name, user.seed)
		require.Equal(t, natslayout.SourceGlobal, s.account(t, c.Conn))
		createIn(t, c.Conn, bus.Stream, bus.StreamCarriedSubjects()...)
		requireAPIAnswer(t, c.Conn, create, body)
		notifications, err := rigJetStream(t, static(t, s.url, admin.name, admin.seed).Conn).Stream(rigContext(t), bus.Stream)
		require.NoError(t, err)
		require.True(t, consumerExists(t, notifications, durable), "the create made no durable")
	})
	for _, step := range layoutSteps {
		t.Run(string(step), func(t *testing.T) {
			t.Parallel()
			h := newRigHub(t, step)
			l := h.layout(t, nil)
			sides, added := storeSides(t, l, bus.Stream)
			user := inG()
			s := startRigServer(t, "layout-"+string(step), "", inGlobal(t, withStatic(t, h.text(t, l), added...), user))
			notifications := createIn(t, static(t, s.url, sides[bus.Stream].name, sides[bus.Stream].seed).Conn, bus.Stream, bus.StreamCarriedSubjects()...)
			t.Run("global", func(t *testing.T) {
				c := static(t, s.url, user.name, user.seed)
				require.Equal(t, natslayout.SourceGlobal, s.account(t, c.Conn))
				requireAPIError(t, c.Conn, create, body, natsserver.JSNotEnabledForAccountErr)
				require.False(t, consumerExists(t, notifications, durable), "the refused create made a durable")
			})
			t.Run("clients", func(t *testing.T) {
				c := static(t, s.url, rigListener, h.seeds[rigListener])
				requireAPIAnswer(t, c.Conn, create, body)
				require.True(t, consumerExists(t, notifications, durable), "the create made no durable")
				require.Equal(t, natslayout.ClientsAccount, s.account(t, c.Conn))
			})
		})
	}
}
