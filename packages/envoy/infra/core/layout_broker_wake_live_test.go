package core_test

import (
	"encoding/json"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

// At no step and at the session step, the broker's user stores a wake on its own
// lane, hears the stream's answer under the brokers' inbox alone, and the notification stream holds the
// message; once it has changed over it does so from an account of its own with no JetStream, whose one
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
		{"none", natslayout.StepNone, natslayout.GlobalAccount, ""},
		{"session", natslayout.StepSession, "BROKER_WAKE", "$G"},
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
				require.Equal(t, []natslayout.ServiceImport{{Subject: "notifications.envoy.brokerwake.*", From: "$G"}}, account.ServiceImports)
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
				user := entry.user
				if entry.kind == natsgrant.KindJSRead && row.step != natslayout.StepNone {
					user = "jsread-notifications"
				}
				if entry.kind != natsgrant.KindBrokerWake {
					t.Run("forged by "+entry.kind, forged(func(t *testing.T) (*rigClient, error) { return service(t, s.url, entry.kind, user, "") }))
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
