package core_test

import (
	"encoding/json"
	"strings"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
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

// With no step tag, Cipher's real decisions place every callout kind, the operator in each phase,
// ClickHouse's reader and a session in the account BROKER_NATS_ACCOUNT names, $G here, each
// completing one operation: its first reviewed request succeeds on the stores it names, which a
// test-only admin provides; the probe's own subject comes back to it; the audit reader receives the
// event of a request in that account, and each audit drill's delete is answered; a session receives a
// delivery. The hold census user is placed in $SYS while the row is held, its CONNZ answered, and
// refused released, so its grant never sits in the configured account.
func TestTheDefaultPlacesEveryUserAsOnMain(t *testing.T) {
	t.Parallel()
	h := newRigHub(t, natslayout.StepNone)
	admin := adminIn("")
	s := startRigServer(t, "layout-default", "", withStatic(t, h.text(t, natslayout.Layout{}), admin))
	store := static(t, s.url, admin.name, admin.seed).Conn
	callout := h.startCallout(t, []string{s.url}, "")
	for _, entry := range rigServices {
		if entry.kind == natsgrant.KindOperator {
			continue
		}
		t.Run(entry.kind, func(t *testing.T) {
			c, err := service(t, s.url, entry.kind, "", "")
			require.NoError(t, err)
			require.Equal(t, natslayout.SourceGlobal, s.account(t, c.Conn))
			switch entry.kind {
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
			case natsgrant.KindBrokerWake:
				stream := createIn(t, store, "BROKER_WAKE_FIXTURE", "notifications.envoy.brokerwake.*")
				requireStored(t, c.Conn, stream, "notifications.envoy.brokerwake.s1")
				require.NoError(t, rigJetStream(t, store).DeleteStream(rigContext(t), "BROKER_WAKE_FIXTURE"))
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
// acknowledges; every static user, every other callout kind and ClickHouse's reader, and the
// operator's service user under a released row, is refused each by the server's permissions
// violation, and the stream keeps the operator's two messages alone.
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
		if entry.kind == natsgrant.KindOperator {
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

// At no step, the first hold and the containment cut, the broker's user stores a wake on its own
// lane, hears the stream's answer under its own inbox alone, and the notification stream holds the
// message; from the first hold on it does so from an account of its own with no JetStream, whose one
// import is the lane. The server refuses it every other publish and subscription, and refuses each
// other kind, a session and ClickHouse's reader a publish on the lane.
func TestTheBrokerWakeGrantStoresOnlyItsLaneAtEveryLayoutStep(t *testing.T) {
	t.Parallel()
	const lane = "notifications.envoy.brokerwake.s1"
	for _, row := range []struct {
		name          string
		step          natslayout.Step
		account, held string
	}{
		{"none", natslayout.StepNone, natslayout.SourceGlobal, ""},
		{"first-hold", natslayout.StepFirstHold, "BROKER_WAKE", "JETSTREAM"},
		{"containment", natslayout.StepContainment, "BROKER_WAKE", "JETSTREAM"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newRigHub(t, row.step)
			layout := h.layout(t, nil)
			if row.step != natslayout.StepNone {
				account, ok := layout.Account(row.account)
				require.True(t, ok)
				require.Nil(t, account.JetStream)
				require.Empty(t, account.StreamImports)
				require.Empty(t, account.StreamExports)
				require.Empty(t, account.ServiceExports)
			}
			admin := adminIn(row.held)
			s := startRigServer(t, "layout-broker-wake", "", withStatic(t, h.text(t, layout), admin))
			stream := createIn(t, static(t, s.url, admin.name, admin.seed).Conn, bus.Stream, "notifications.>")
			callout := h.startCallout(t, []string{s.url}, "")
			broker, err := service(t, s.url, natsgrant.KindBrokerWake, "", "")
			require.NoError(t, err)
			require.Equal(t, row.account, s.account(t, broker.Conn))

			t.Run("stored", func(t *testing.T) {
				msg := requireAPIAnswer(t, broker.Conn, lane, []byte("wake"))
				require.True(t, strings.HasPrefix(msg.Subject, "_INBOX_broker_wake."), "the stream answered on %s", msg.Subject)
				var ack pubAck
				require.NoError(t, json.Unmarshal(msg.Data, &ack))
				require.Equal(t, bus.Stream, ack.Stream)
				got, err := stream.GetLastMsgForSubject(rigContext(t), lane)
				require.NoError(t, err)
				require.Equal(t, "wake", string(got.Data))
			})
			if row.step != natslayout.StepNone {
				account, ok := layout.Account(row.account)
				require.True(t, ok)
				require.Equal(t, []natslayout.ServiceImport{{Subject: "notifications.envoy.brokerwake.*", From: "JETSTREAM"}}, account.ServiceImports)
			}
			for _, subject := range []string{
				"notifications.agent.s1", "notifications.envoy.notice._.s1", "notifications.dispatch.agent._.s1",
				"notifications.envoy.brokerwake.s1.extra",
				"$JS.API.INFO", "$JS.API.STREAM.INFO." + bus.Stream, "$JS.API.STREAM.MSG.GET." + bus.Stream,
				"$JS.API.DIRECT.GET." + bus.Stream, "$JS.API.CONSUMER.CREATE." + bus.Stream + ".s1", "$KV.envoy_sessions.s1", "_INBOX.other.reply",
			} {
				t.Run("publish "+subject, func(t *testing.T) {
					requireRefusedPublish(t, broker, subject, "", []byte(`{"seq":1}`))
				})
			}
			for _, subject := range []string{lane, "notifications.envoy.brokerwake.*", "_INBOX.>", "_INBOX_envoy.>"} {
				t.Run("subscribe "+subject, func(t *testing.T) {
					before := broker.LastError()
					_, err := broker.SubscribeSync(subject)
					require.NoError(t, err)
					requireNewViolation(t, broker, before, "Subscription", subject)
				})
			}
			forged := func(connect func(t *testing.T) (*rigClient, error)) func(t *testing.T) {
				return func(t *testing.T) {
					c, err := connect(t)
					require.NoError(t, err)
					requireRefusedPublish(t, c, lane, "", []byte("forged"))
				}
			}
			for _, entry := range rigServices {
				if entry.kind != natsgrant.KindBrokerWake {
					t.Run("forged by "+entry.kind, forged(func(t *testing.T) (*rigClient, error) { return service(t, s.url, entry.kind, "", "") }))
				}
			}
			t.Run("forged by a session", forged(func(t *testing.T) (*rigClient, error) { return callout.sessionClient(t, s.url, "s1") }))
			t.Run("forged by "+natsgrant.KindClickHouse, forged(func(t *testing.T) (*rigClient, error) { return callout.clickHouseClient(t, s.url) }))
			require.EqualValues(t, 1, streamMsgs(t, stream), "a refused publish was stored")
		})
	}
}

// The auth service admits a broker's user only for an account that a broker-wake entry names: with
// no such entry it refuses the broker, and with two it admits both.
func TestTheBrokersUserIsAdmittedOnlyForAnAccountItsEntriesName(t *testing.T) {
	t.Parallel()
	entry := func(name string) rigServiceEntry {
		return rigServiceEntry{name, "broker-wake/-/*", natscred.ServiceUser, bus.BrokerWakeInbox}
	}
	probe := rigServiceEntry{natsgrant.KindProbe, "probe/-/*", natscred.ServiceUser, ""}
	for _, row := range []struct {
		name     string
		services []rigServiceEntry
		admitted bool
	}{
		{"no entry", []rigServiceEntry{probe, {kind: "first-broker"}, {kind: "second-broker"}}, false},
		{"two entries", []rigServiceEntry{probe, entry("first-broker"), entry("second-broker")}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newRigHub(t, natslayout.StepNone)
			s := startRigServer(t, "layout-broker-wake", "", h.text(t, natslayout.Layout{}))
			h.startCallout(t, []string{s.url}, "", row.services...)
			_, err := service(t, s.url, natsgrant.KindProbe, "", "")
			require.NoError(t, err, "the probe beside the brokers")
			for _, broker := range []string{"first-broker", "second-broker"} {
				_, err := rigConnect(t, s.url, broker, natsgo.UserInfo(natscred.ServiceUser, rigTokenOf(broker)), natsgo.CustomInboxPrefix(bus.BrokerWakeInbox))
				if row.admitted {
					require.NoError(t, err, broker)
				} else {
					requireAuthorizationViolation(t, err, broker)
				}
			}
		})
	}
}
