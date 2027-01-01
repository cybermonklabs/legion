package core_test

import (
	"encoding/json"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

// With no layout step, and Cipher's real decisions in front of the server, a static user of the
// global account has its JetStream request answered: the listener's own user, in $G, creates the
// notification stream and reads its info.
func TestTheDefaultRenderAnswersAGUsersJetStreamRequest(t *testing.T) {
	t.Parallel()
	h := newRigHub(t, natslayout.StepNone)
	s := startRigServer(t, "layout-default", "", h.text(t, natslayout.Layout{}))
	h.startCallout(t, []string{s.url}, "")
	listener := static(t, s.url, rigListener, h.seeds[rigListener])
	require.Equal(t, natslayout.SourceGlobal, s.account(t, listener.Conn))
	js := rigJetStream(t, listener.Conn)
	_, err := js.CreateStream(rigContext(t), jetstream.StreamConfig{Name: bus.Stream, Subjects: bus.StreamCarriedSubjects(), Storage: jetstream.MemoryStorage})
	require.NoError(t, err)
	stream, err := js.Stream(rigContext(t), bus.Stream)
	require.NoError(t, err, "the listener's stream info was not answered")
	require.Equal(t, bus.Stream, stream.CachedInfo().Config.Name)
}

func completesFirstRequest(t *testing.T, store, conn *natsgo.Conn, kind string) {
	t.Helper()
	first := reviewedRequestsOfKind(t, kind)[0]
	provideReviewedStores(t, store, []apiRequest{first}, 1)
	requireSucceeded(t, conn, first)
}

func handsASendToAListener(t *testing.T, url string, roles *rigClient) {
	t.Helper()
	listener, err := service(t, url, natsgrant.KindListener, "", "")
	require.NoError(t, err)
	_, err = listener.QueueSubscribe(native.RolePassSubject, native.RolePassQueue, func(m *natsgo.Msg) {
		_ = m.Respond([]byte("stored " + string(m.Data)))
	})
	require.NoError(t, err)
	require.NoError(t, listener.Flush())
	answer, err := roles.RequestWithContext(rigContext(t), native.RolePassSubject, []byte("a send"))
	require.NoError(t, err, "no listener answered the role service")
	require.Equal(t, "stored a send", string(answer.Data))
}

func answersFollowers(t *testing.T, url string, fanout *rigClient) {
	t.Helper()
	dispatch, err := service(t, url, natsgrant.KindDispatch, "", "")
	require.NoError(t, err)
	_, err = fanout.Subscribe(natsgrant.FanoutAsk, func(m *natsgo.Msg) { _ = m.Respond([]byte("s1")) })
	require.NoError(t, err)
	require.NoError(t, fanout.Flush())
	reply := natsgrant.FanoutDispatchAnswers + ".question-1"
	answers, err := dispatch.SubscribeSync(reply)
	require.NoError(t, err)
	require.NoError(t, dispatch.PublishRequest(natsgrant.FanoutAsk, reply, []byte("a topic")))
	answer, err := answers.NextMsg(testwait.UntilGiveUp(t))
	require.NoError(t, err, "fan-out's answering login did not answer Dispatch")
	require.Equal(t, "s1", string(answer.Data))
}

func asksADispatchWorker(t *testing.T, url string, operator *rigClient) {
	t.Helper()
	worker, err := service(t, url, natsgrant.KindDispatch, "", "")
	require.NoError(t, err)
	_, err = worker.Subscribe(bus.ControllerProjectionOperatorPrefix+"*", func(m *natsgo.Msg) {
		_ = m.Respond([]byte("answered " + m.Subject))
	})
	require.NoError(t, err)
	require.NoError(t, worker.Flush())
	reply := operator.NewInbox()
	answers, err := operator.SubscribeSync(reply)
	require.NoError(t, err)
	subject := bus.ControllerProjectionOperatorPrefix + "install-projection-" + rigDispatch
	require.NoError(t, operator.PublishRequest(subject, reply, []byte("install")))
	answer, err := answers.NextMsg(testwait.UntilGiveUp(t))
	require.NoError(t, err, "no Dispatch worker answered the cutover operator on %s", reply)
	require.Equal(t, "answered "+subject, string(answer.Data))
}

const auditDrillDelete = "$JS.API.STREAM.DELETE." + natsgrant.AuditDrillStream

func hearsAnAuditEvent(t *testing.T, store, reader *natsgo.Conn) {
	t.Helper()
	events, err := reader.SubscribeSync(natsgrant.AuditSubject)
	require.NoError(t, err)
	require.NoError(t, reader.Flush())
	requireAPIError(t, store, auditDrillDelete, nil, natsserver.JSStreamNotFoundErr)
	msg, err := events.NextMsg(testwait.UntilGiveUp(t))
	require.NoError(t, err, "the audit reader received no event of a request in its account")
	var event struct {
		Subject string `json:"subject"`
	}
	require.NoError(t, json.Unmarshal(msg.Data, &event))
	require.Equal(t, auditDrillDelete, event.Subject)
}

func TestTheDefaultPlacesEveryUserAsOnMain(t *testing.T) {
	t.Parallel()
	h := newRigHub(t, natslayout.StepNone)
	admin, sender := adminIn(""), heartbeatSender(t, "")
	s := startRigServer(t, "layout-default", "", withStatic(t, h.text(t, natslayout.Layout{}), admin, sender))
	store := static(t, s.url, admin.name, admin.seed).Conn
	callout := h.startCallout(t, []string{s.url}, "")
	for _, entry := range rigServices {
		if entry.kind == natsgrant.KindOperator {
			continue
		}
		t.Run(entry.kind, func(t *testing.T) {
			c, err := service(t, s.url, entry.kind, "", "")
			if entry.kind == natsgrant.KindSessionWatch {
				requireAuthorizationViolation(t, err, "the session watch with no step")
				return
			}
			require.NoError(t, err)
			account := natslayout.SourceGlobal
			if entry.kind == natsgrant.KindConnectionCut {
				account = natslayout.SystemAccount
			}
			require.Equal(t, account, s.account(t, c.Conn))
			switch entry.kind {
			case natsgrant.KindCatchupStore:
				storesAPresence(t, store, c.Conn)
			case natsgrant.KindCatchupAnswer:
				answersAHeartbeat(t, static(t, s.url, sender.name, sender.seed).Conn, c)
			case natsgrant.KindProbe:
				subject := natsgrant.HoldProbe().Publish[0]
				sub, err := c.SubscribeSync(subject)
				require.NoError(t, err)
				require.NoError(t, c.Publish(subject, []byte("probe")))
				_, err = sub.NextMsg(testwait.UntilGiveUp(t))
				require.NoError(t, err, "the probe's own subject did not come back")
			case natsgrant.KindAuditRead:
				hearsAnAuditEvent(t, store, c.Conn)
			case natsgrant.KindAuditDrill, natsgrant.KindAuditDrillControl:
				requireAPIError(t, c.Conn, auditDrillDelete, nil, natsserver.JSStreamNotFoundErr)
			case natsgrant.KindConnectionCut:
				answered(t, c.Conn, "$SYS.REQ.SERVER.PING.CONNZ", []byte("{}"))
			case natsgrant.KindRoleService:
				handsASendToAListener(t, s.url, c)
			case natsgrant.KindCutoverOperator:
				asksADispatchWorker(t, s.url, c)
			case natsgrant.KindBrokerWake:
				stream := createIn(t, store, "BROKER_WAKE_FIXTURE", "notifications.envoy.brokerwake.*")
				requireStored(t, c.Conn, stream, "notifications.envoy.brokerwake.s1")
				require.NoError(t, rigJetStream(t, store).DeleteStream(rigContext(t), "BROKER_WAKE_FIXTURE"))
			case natsgrant.KindFanout:
				login, err := c.Request(natsgrant.LoginSubject, nil, testwait.UntilGiveUp(t))
				require.NoError(t, err, "fan-out's question about its login was not answered")
				require.Contains(t, string(login.Data), natsgrant.KindFanout)
			case natsgrant.KindFanoutAnswer:
				answersFollowers(t, s.url, c)
			default:
				completesFirstRequest(t, store, c.Conn, entry.kind)
			}
		})
	}
	t.Run(natsgrant.KindClickHouse, func(t *testing.T) {
		c, err := callout.clickHouseClient(t, s.url)
		require.NoError(t, err)
		require.Equal(t, natslayout.SourceGlobal, s.account(t, c.Conn))
		completesFirstRequest(t, store, c.Conn, natsgrant.KindClickHouse)
	})
	t.Run(natslayout.KindSession, func(t *testing.T) {
		c, err := callout.sessionClient(t, s.url, "s1")
		require.NoError(t, err)
		require.Equal(t, natslayout.SourceGlobal, s.account(t, c.Conn))
		deliver := bus.DeliverSubject("s1")
		sub, err := c.SubscribeSync(deliver)
		require.NoError(t, err)
		require.NoError(t, c.Flush())
		listener := static(t, s.url, rigListener, h.seeds[rigListener])
		require.NoError(t, listener.Publish(deliver, []byte("delivery")))
		_, err = sub.NextMsg(testwait.UntilGiveUp(t))
		require.NoError(t, err, "the session received no delivery")
	})
	callout.stop(t)
	for _, phase := range []string{"released", "prepare", "held"} {
		t.Run("operator-"+phase, func(t *testing.T) {
			callout := h.startCallout(t, []string{s.url}, phase)
			defer callout.stop(t)
			c, err := service(t, s.url, natsgrant.KindOperator, "", "")
			require.NoError(t, err)
			require.Equal(t, natslayout.SourceGlobal, s.account(t, c.Conn))
			completesFirstRequest(t, store, c.Conn, natsgrant.KindOperator)

			census, err := service(t, s.url, natsgrant.KindOperator, natscred.HoldCensusUser, natsgrant.HoldCensusInbox)
			if phase != "held" {
				requireAuthorizationViolation(t, err, "the hold census user "+phase)
				return
			}
			require.NoError(t, err)
			require.Equal(t, natslayout.SystemAccount, s.account(t, census.Conn), "hold-census")
			answered(t, census.Conn, natsgrant.HoldCensusConnz, []byte("{}"))
		})
	}
}

func adminIn(account string) *rigStatic {
	return &rigStatic{name: "layout-admin", account: account, grant: adminGrant}
}

// In a hold, the held operator alone stores a barrier: a fixture stream captures both barriers;
// the operator's service user stores a publish on each under the held row, which the stream
// acknowledges; every static user, every other callout kind that a hold lets in and that a hub with no
// step admits, which is each but the session watch, and ClickHouse's reader, and the operator's service
// user under a released row, is refused each by the server's permissions violation, and the stream
// keeps the operator's two messages alone.
func TestOnlyTheHeldOperatorStoresABarrier(t *testing.T) {
	t.Parallel()
	h := newRigHub(t, natslayout.StepNone)
	admin := adminIn("")
	s := startRigServer(t, "layout-default", "", withStatic(t, h.text(t, natslayout.Layout{}), admin))
	store := static(t, s.url, admin.name, admin.seed)
	barriers := []string{bus.NotificationsHoldBarrier, bus.MailboxHoldBarrier}
	stream, err := rigJetStream(t, store.Conn).CreateStream(rigContext(t), jetstream.StreamConfig{Name: "LAYOUT_BARRIERS", Subjects: barriers, Storage: jetstream.MemoryStorage})
	require.NoError(t, err)

	held := h.startCallout(t, []string{s.url}, "held")
	operator, err := service(t, s.url, natsgrant.KindOperator, "", "")
	require.NoError(t, err)
	for _, barrier := range barriers {
		requireStored(t, operator.Conn, stream, barrier)
	}

	refused := func(t *testing.T, c *rigClient) {
		t.Helper()
		for _, barrier := range barriers {
			before := streamMsgs(t, stream)
			requireRefusedPublish(t, c, barrier, "", []byte("not a barrier"))
			require.Equal(t, before, streamMsgs(t, stream), "a refused publish of %s was stored", barrier)
		}
	}
	for _, name := range []string{rigListener, rigListenerHost, rigWebhook, rigDispatch, rigHost, rigDaemon} {
		t.Run(name, func(t *testing.T) { refused(t, static(t, s.url, name, h.seeds[name])) })
	}
	t.Run(rigSessions, func(t *testing.T) { refused(t, mustConnect(t, s.url, rigSessions)) })
	for _, entry := range rigServices {
		if entry.kind == natsgrant.KindOperator || entry.kind == natsgrant.KindConnectionCut || entry.kind == natsgrant.KindSessionWatch {
			continue
		}
		t.Run(entry.kind, func(t *testing.T) {
			c, err := service(t, s.url, entry.kind, "", "")
			require.NoError(t, err)
			refused(t, c)
		})
	}
	t.Run(natsgrant.KindClickHouse, func(t *testing.T) {
		c, err := held.clickHouseClient(t, s.url)
		require.NoError(t, err)
		refused(t, c)
	})
	held.stop(t)
	t.Run("released-operator", func(t *testing.T) {
		released := h.startCallout(t, []string{s.url}, "released")
		defer released.stop(t)
		c, err := service(t, s.url, natsgrant.KindOperator, "", "")
		require.NoError(t, err)
		refused(t, c)
	})
	require.EqualValues(t, 2, streamMsgs(t, stream), "a barrier publish other than the held operator's was stored")
}

// The held operator reads the last message of a family by its last_by_subj STREAM.MSG.GET of the
// notification stream in a hold, and the same request is refused released by the server's
// permissions violation.
func TestTheHeldOperatorReadsTheLastMessageOfAFamily(t *testing.T) {
	t.Parallel()
	h := newRigHub(t, natslayout.StepNone)
	admin := adminIn("")
	s := startRigServer(t, "layout-default", "", withStatic(t, h.text(t, natslayout.Layout{}), admin))
	js := rigJetStream(t, static(t, s.url, admin.name, admin.seed).Conn)
	_, err := js.CreateStream(rigContext(t), jetstream.StreamConfig{Name: bus.Stream, Subjects: bus.StreamCarriedSubjects(), Storage: jetstream.MemoryStorage})
	require.NoError(t, err)
	const family = "notifications.agent.p1.s1"
	for _, body := range []string{"first", "last"} {
		_, err := js.Publish(rigContext(t), family, []byte(body))
		require.NoError(t, err)
	}
	get := "$JS.API.STREAM.MSG.GET." + bus.Stream
	request := []byte(`{"last_by_subj":"` + family + `"}`)

	held := h.startCallout(t, []string{s.url}, "held")
	operator, err := service(t, s.url, natsgrant.KindOperator, "", "")
	require.NoError(t, err)
	got := requireAPIAnswer(t, operator.Conn, get, request)
	var answer struct {
		Message struct {
			Subject string `json:"subject"`
			Data    []byte `json:"data"`
		} `json:"message"`
	}
	require.NoError(t, json.Unmarshal(got.Data, &answer), "%s", got.Data)
	require.Equal(t, family, answer.Message.Subject)
	require.Equal(t, "last", string(answer.Message.Data))
	held.stop(t)

	released := h.startCallout(t, []string{s.url}, "released")
	defer released.stop(t)
	c, err := service(t, s.url, natsgrant.KindOperator, "", "")
	require.NoError(t, err)
	requireRefusedPublish(t, c, get, c.NewInbox(), request)
}
