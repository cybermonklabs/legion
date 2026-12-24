package core_test

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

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

// The github_rate subjects the two daemons publish their GitHub API use on, under Daemon()'s
// notifications.envoy.github_rate.>, which the notification stream stores: the static daemon an
// installation's subject, the one in the daemon row of natslayout/reviewed's supported operations,
// and the explicit daemon a subject of a program with no scope.
var (
	heldDaemonRate   = "notifications.envoy.github_rate.acme._"
	heldExplicitRate = "notifications.envoy.github_rate._none.explicit-daemon"
)

// A server from the held render, with the notification stream holding a message: the held
// daemon's JetStream request (a consumer create), its acknowledgement and its github_rate publish,
// the held session's _INBOX.> publish, the explicit permissions daemon's JetStream request (its
// project's consumer delete), its acknowledgement and its github_rate publish, and the > user's
// stream info and acknowledgement (row wildcard-allow) are each refused, read from the server's
// error, and the stored state is unchanged: no consumer is made or deleted, no acknowledgement is
// taken, no github_rate message is stored, no inbox receives the session's publish. A listener,
// which has a stop path, keeps its grant: its stream info is answered.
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
		requireRefusedPublish(t, c, subject, c.NewInbox(), body)
	}
	refusedAck := func(t *testing.T, c *rigClient, durable string) {
		t.Helper()
		consumer, ack := held.pending(t, durable)
		requireRefusedPublish(t, c, ack, "", []byte("+ACK"))
		require.Equal(t, 1, ackPending(t, consumer), "the held render took an acknowledgement")
	}
	refusedRate := func(t *testing.T, c *rigClient, subject string) {
		t.Helper()
		requireRefusedPublish(t, c, subject, c.NewInbox(), []byte("rate"))
		_, err := held.stream.GetLastMsgForSubject(rigContext(t), subject)
		require.ErrorIs(t, err, jetstream.ErrMsgNotFound, "the held render stored %s", subject)
	}

	t.Run("daemon", func(t *testing.T) {
		t.Parallel()
		daemon := static(t, s.url, rigDaemon, h.seeds[rigDaemon])
		refusedRequest(t, daemon, heldDaemonCreate, consumerCreate("held-daemon-created"))
		require.False(t, consumerExists(t, held.stream, "held-daemon-created"), "the held daemon made a consumer")
		refusedAck(t, daemon, "held-daemon")
		refusedRate(t, daemon, heldDaemonRate)
	})
	t.Run("session", func(t *testing.T) {
		t.Parallel()
		inbox, err := store.SubscribeSync("_INBOX.held-session.>")
		require.NoError(t, err)
		require.NoError(t, store.Flush())
		session := mustConnect(t, s.url, rigSessions)
		requireRefusedPublish(t, session, "_INBOX.held-session.reply", "", []byte("reply"))
		require.NoError(t, store.Flush())
		pending, _, err := inbox.Pending()
		require.NoError(t, err)
		require.Zero(t, pending, "the held session's inbox publish was delivered")
	})
	t.Run("explicit-daemon", func(t *testing.T) {
		t.Parallel()
		held.pending(t, explicitDaemonDurable)
		daemon := static(t, s.url, rigExplicitDaemon, h.seeds[rigExplicitDaemon])
		refusedRequest(t, daemon, heldDelete, nil)
		require.True(t, consumerExists(t, held.stream, explicitDaemonDurable), "the held explicit daemon deleted a consumer")
		refusedAck(t, daemon, "held-explicit-daemon")
		refusedRate(t, daemon, heldExplicitRate)
	})
	t.Run("wildcard-allow", func(t *testing.T) {
		t.Parallel()
		operator := static(t, s.url, rigOperator, h.seeds[rigOperator])
		refusedRequest(t, operator, heldStreamInfo, nil)
		refusedAck(t, operator, "held-operator")
	})
	t.Run("listener", func(t *testing.T) {
		t.Parallel()
		answered(t, static(t, s.url, rigListener, h.seeds[rigListener]).Conn, heldStreamInfo, []byte("{}"))
	})
}

// The held render applied and then the release render: a server started from the held render,
// where the daemon's request is refused, reloads the release render, and from it each client the
// held render replaced succeeds: the daemon makes its consumer, acknowledges and has its
// github_rate publish stored, the session's _INBOX.> publish is delivered, the explicit
// permissions daemon deletes its project's consumer, acknowledges and has its github_rate publish
// stored, and the > user reads the stream's info and acknowledges.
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
	requireRefusedPublish(t, daemon, heldStreamInfo, daemon.NewInbox(), nil)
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
	storedRate := func(t *testing.T, c *rigClient, subject string) {
		t.Helper()
		msg := requireAPIAnswer(t, c.Conn, subject, []byte("rate"))
		var ack pubAck
		require.NoError(t, json.Unmarshal(msg.Data, &ack), "%s's answer %q is no PubAck", subject, msg.Data)
		require.Equal(t, released.stream.CachedInfo().Config.Name, ack.Stream, "%s's PubAck", subject)
		stored, err := released.stream.GetLastMsgForSubject(rigContext(t), subject)
		require.NoError(t, err, "the release render stored nothing on %s", subject)
		require.Equal(t, "rate", string(stored.Data))
	}

	t.Run("daemon", func(t *testing.T) {
		t.Parallel()
		daemon := static(t, s.url, rigDaemon, h.seeds[rigDaemon])
		answered(t, daemon.Conn, heldDaemonCreate, consumerCreate("held-daemon-created"))
		require.True(t, consumerExists(t, released.stream, "held-daemon-created"), "the daemon's consumer create made no consumer")
		acked(t, daemon, "held-daemon")
		storedRate(t, daemon, heldDaemonRate)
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
		answered(t, daemon.Conn, heldDelete, nil)
		require.False(t, consumerExists(t, released.stream, explicitDaemonDurable), "the explicit daemon's delete left its consumer")
		acked(t, daemon, "held-explicit-daemon")
		storedRate(t, daemon, heldExplicitRate)
	})
	t.Run("wildcard-allow", func(t *testing.T) {
		t.Parallel()
		operator := static(t, s.url, rigOperator, h.seeds[rigOperator])
		answered(t, operator.Conn, heldStreamInfo, []byte("{}"))
		acked(t, operator, "held-operator")
	})
}
