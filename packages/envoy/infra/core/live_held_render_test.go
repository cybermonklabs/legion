package core_test

import (
	"errors"
	"fmt"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

// The held render's two more static users of no stop path beside the rig's daemon and session
// user, each an explicit permissions user whose grant holds JetStream requests and
// acknowledgements: a daemon configured through explicit permissions and one that publishes >.
const (
	rigExplicitDaemon = "layout-explicit-daemon"
	rigOperator       = "layout-operator"
)

// heldRigHub is the rig's hub at no step with rigExplicitDaemon and rigOperator among its users.
func heldRigHub(t *testing.T) *rigHub {
	t.Helper()
	h := newRigHub(t, natslayout.StepNone)
	for name, grant := range map[string]func() natsgrant.Permissions{rigExplicitDaemon: explicitDaemonGrant, rigOperator: wildcardGrant} {
		user, seed := permissionsUser(t, name, grant())
		h.seeds[name] = seed
		h.auth.Users = append(h.auth.Users, user)
	}
	return h
}

// heldStore is the notification stream on the server of a held render's test, made by the test's
// admin, holding one message, which each consumer it makes delivers.
type heldStore struct {
	js     jetstream.JetStream
	stream jetstream.Stream
}

// newHeldStore makes the notification stream on the admin's connection and stores one message.
func newHeldStore(t *testing.T, admin *rigClient) *heldStore {
	t.Helper()
	js := rigJetStream(t, admin.Conn)
	stream, err := js.CreateStream(rigContext(t), jetstream.StreamConfig{Name: bus.Stream, Subjects: bus.StreamCarriedSubjects(), Storage: jetstream.MemoryStorage})
	require.NoError(t, err)
	_, err = js.Publish(rigContext(t), "notifications.agent.held.s1", []byte("stored"))
	require.NoError(t, err)
	return &heldStore{js: js, stream: stream}
}

// pending makes the durable pull consumer durable of the stream and fetches its one message
// without acknowledging it, returning the consumer and the message's acknowledgement subject.
func (s *heldStore) pending(t *testing.T, durable string) (jetstream.Consumer, string) {
	t.Helper()
	consumer, err := s.js.CreateConsumer(rigContext(t), bus.Stream, jetstream.ConsumerConfig{Durable: durable, AckPolicy: jetstream.AckExplicitPolicy, AckWait: time.Hour})
	require.NoError(t, err)
	batch, err := consumer.Fetch(1, jetstream.FetchMaxWait(testwait.UntilGiveUp(t)-time.Second))
	require.NoError(t, err)
	msg, ok := <-batch.Messages()
	require.True(t, ok, "the consumer %s delivered no message: %v", durable, batch.Error())
	return consumer, msg.Reply()
}

// ackPending is the number of messages consumer holds delivered and not acknowledged.
func ackPending(t *testing.T, consumer jetstream.Consumer) int {
	t.Helper()
	info, err := consumer.Info(rigContext(t))
	require.NoError(t, err)
	return info.NumAckPending
}

// hasConsumer reports whether the stream holds a consumer named name.
func (s *heldStore) hasConsumer(t *testing.T, name string) bool {
	t.Helper()
	_, err := s.stream.Consumer(rigContext(t), name)
	if errors.Is(err, jetstream.ErrConsumerNotFound) {
		return false
	}
	require.NoError(t, err)
	return true
}

// consumerCreate is the body of a request that creates the durable pull consumer durable of the
// notification stream.
func consumerCreate(durable string) []byte {
	return fmt.Appendf(nil, `{"stream_name":%q,"config":{"durable_name":%q,"ack_policy":"explicit"}}`, bus.Stream, durable)
}

// The JetStream requests the held writers make: the daemon's consumer create, the stream's info
// the user publishing > reads, and the consumer delete the explicit daemon's grant adds.
var (
	heldDaemonCreate = "$JS.API.CONSUMER.CREATE." + bus.Stream + ".held-daemon-created"
	heldStreamInfo   = "$JS.API.STREAM.INFO." + bus.Stream
	heldDelete       = "$JS.API.CONSUMER.DELETE." + bus.Stream + "." + explicitDaemonDurable
)

// A server from the held render, with the notification stream holding a message: the held
// daemon's JetStream request (a consumer create) and its acknowledgement, the held session's
// _INBOX.> publish, the explicit permissions daemon's JetStream request (its project's consumer
// delete) and its acknowledgement, and the > user's stream info and acknowledgement (row
// wildcard-allow) are each refused, read from the server's error, and the stored state is
// unchanged: no consumer is made or deleted, no acknowledgement is taken, no inbox receives the
// session's publish. A listener, which has a stop path, keeps its grant: its stream info is
// answered.
func TestTheHeldRenderRefusesEachHeldWritersRequests(t *testing.T) {
	t.Parallel()
	h := heldRigHub(t)
	h.auth.Held = true
	admin := adminIn("")
	s := startRigServer(t, "layout-held", "", withStatic(t, h.text(t, natslayout.Layout{}), admin))
	store := static(t, s.url, admin.name, admin.seed)
	held := newHeldStore(t, store)

	refusedRequest := func(t *testing.T, c *rigClient, subject string, body []byte) {
		t.Helper()
		require.Empty(t, answers(t, c.Conn, subject, body), "the held render answered %s", subject)
		c.errs.requireViolation(t, "Publish", subject)
	}
	refusedAck := func(t *testing.T, c *rigClient, durable string) {
		t.Helper()
		consumer, ack := held.pending(t, durable)
		require.NoError(t, c.Publish(ack, []byte("+ACK")))
		c.errs.requireViolation(t, "Publish", ack)
		require.Equal(t, 1, ackPending(t, consumer), "the held render took an acknowledgement")
	}

	t.Run("daemon", func(t *testing.T) {
		t.Parallel()
		daemon := static(t, s.url, rigDaemon, h.seeds[rigDaemon])
		refusedRequest(t, daemon, heldDaemonCreate, consumerCreate("held-daemon-created"))
		require.False(t, held.hasConsumer(t, "held-daemon-created"), "the held daemon made a consumer")
		refusedAck(t, daemon, "held-daemon")
	})
	t.Run("session", func(t *testing.T) {
		t.Parallel()
		inbox, err := store.SubscribeSync("_INBOX.held-session.>")
		require.NoError(t, err)
		require.NoError(t, store.Flush())
		session := mustConnect(t, s.url, rigSessions)
		require.NoError(t, session.Publish("_INBOX.held-session.reply", []byte("reply")))
		require.NoError(t, session.Flush())
		_, err = inbox.NextMsg(noAnswer)
		require.ErrorIs(t, err, natsgo.ErrTimeout, "the held session's inbox publish was delivered")
		session.errs.requireViolation(t, "Publish", "_INBOX.held-session.reply")
	})
	t.Run("explicit-daemon", func(t *testing.T) {
		t.Parallel()
		held.pending(t, explicitDaemonDurable)
		daemon := static(t, s.url, rigExplicitDaemon, h.seeds[rigExplicitDaemon])
		refusedRequest(t, daemon, heldDelete, nil)
		require.True(t, held.hasConsumer(t, explicitDaemonDurable), "the held explicit daemon deleted a consumer")
		refusedAck(t, daemon, "held-explicit-daemon")
	})
	t.Run("wildcard-allow", func(t *testing.T) {
		t.Parallel()
		operator := static(t, s.url, rigOperator, h.seeds[rigOperator])
		refusedRequest(t, operator, heldStreamInfo, nil)
		refusedAck(t, operator, "held-operator")
	})
	t.Run("listener", func(t *testing.T) {
		t.Parallel()
		requireAnswered(t, static(t, s.url, rigListener, h.seeds[rigListener]).Conn, heldStreamInfo)
	})
}

// The held render applied and then the release render: a server started from the held render,
// where the daemon's request is refused, reloads the release render, and from it each client the
// held render replaced succeeds: the daemon makes its consumer and acknowledges, the session's
// _INBOX.> publish is delivered, the explicit permissions daemon deletes its project's consumer
// and acknowledges, and the > user reads the stream's info and acknowledges.
func TestTheReleaseRenderRestoresEveryHeldGrant(t *testing.T) {
	t.Parallel()
	h := heldRigHub(t)
	admin := adminIn("")
	h.auth.Held = true
	heldText := withStatic(t, h.text(t, natslayout.Layout{}), admin)
	h.auth.Held = false
	releaseText := withStatic(t, h.text(t, natslayout.Layout{}), admin)
	s := startRigServer(t, "layout-release", "", heldText)
	store := static(t, s.url, admin.name, admin.seed)
	released := newHeldStore(t, store)
	daemon := static(t, s.url, rigDaemon, h.seeds[rigDaemon])
	require.Empty(t, answers(t, daemon.Conn, heldStreamInfo, nil), "the held render answered the daemon")
	daemon.errs.requireViolation(t, "Publish", heldStreamInfo)
	s.reload(t, releaseText)

	acked := func(t *testing.T, c *rigClient, durable string) {
		t.Helper()
		consumer, ack := released.pending(t, durable)
		require.NoError(t, c.Publish(ack, []byte("+ACK")))
		testwait.Until(t, "the release render's acknowledgement on "+durable+" to be taken", func() (int, bool) {
			pending := ackPending(t, consumer)
			return pending, pending == 0
		})
	}

	t.Run("daemon", func(t *testing.T) {
		t.Parallel()
		daemon := static(t, s.url, rigDaemon, h.seeds[rigDaemon])
		require.NotEmpty(t, answers(t, daemon.Conn, heldDaemonCreate, consumerCreate("held-daemon-created")), "the release render did not answer the daemon")
		require.True(t, released.hasConsumer(t, "held-daemon-created"), "the daemon's consumer create made no consumer")
		acked(t, daemon, "held-daemon")
	})
	t.Run("session", func(t *testing.T) {
		t.Parallel()
		inbox, err := store.SubscribeSync("_INBOX.held-session.>")
		require.NoError(t, err)
		require.NoError(t, store.Flush())
		session := mustConnect(t, s.url, rigSessions)
		require.NoError(t, session.Publish("_INBOX.held-session.reply", []byte("reply")))
		msg, err := inbox.NextMsg(testwait.UntilGiveUp(t))
		require.NoError(t, err, "the session's inbox publish was not delivered: %s", session.errs)
		require.Equal(t, "reply", string(msg.Data))
	})
	t.Run("explicit-daemon", func(t *testing.T) {
		t.Parallel()
		released.pending(t, explicitDaemonDurable)
		daemon := static(t, s.url, rigExplicitDaemon, h.seeds[rigExplicitDaemon])
		require.NotEmpty(t, answers(t, daemon.Conn, heldDelete, nil), "the release render did not answer the explicit daemon's delete")
		require.False(t, released.hasConsumer(t, explicitDaemonDurable), "the explicit daemon's delete left its consumer")
		acked(t, daemon, "held-explicit-daemon")
	})
	t.Run("wildcard-allow", func(t *testing.T) {
		t.Parallel()
		operator := static(t, s.url, rigOperator, h.seeds[rigOperator])
		requireAnswered(t, operator.Conn, heldStreamInfo)
		acked(t, operator, "held-operator")
	})
}
