//go:build unix

package natscallout

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

// On a hub whose Legion projects include INFRA and ACME (fixtureInventory), the auth service admits
// the wake-advisories subscriber, which then hears a wake reader's MSG_TERMINATED advisory after a
// real term, its MAX_DELIVERIES advisory after a real nak of its last delivery, and a real
// acknowledgement of theorem-session's watch, each for a reader named as the spec names it. The hub
// refuses its subscriptions to every other consumer's advisories and acknowledgements, to other
// advisories and to the wake subjects, and each of its JetStream calls.
func TestTheWakeAdvisoriesSubscriberHearsTheWakeReadersAlone(t *testing.T) {
	t.Parallel()
	const (
		account = "system:serviceaccount:example-ns:wake-advisories"
		stream  = "ENVOY_NOTIFICATIONS"
		wake    = "notifications.legion.wake"
	)
	projects := fixtureInventory(t).Projects()
	require.Subset(t, projects, []string{"INFRA", "ACME"})
	require.NotContains(t, projects, "OTHER")
	listed, err := config.ParseNATSServices("wake-advisories/-/*="+account, boot.Settings{})
	require.NoError(t, err)
	hub := startJSReadHub(t, listed)
	hub.refusesUnlisted(t, "system:serviceaccount:example-ns:unlisted-wake-advisories", natsgrant.WakeAdvisoriesInbox)
	client := hub.connectsAs(t, account, "", "wake-advisories/"+account)

	terminated := func(consumer string) string { return "$JS.EVENT.ADVISORY.CONSUMER.MSG_TERMINATED." + stream + "." + consumer }
	exceeded := func(consumer string) string { return "$JS.EVENT.ADVISORY.CONSUMER.MAX_DELIVERIES." + stream + "." + consumer }
	acks := func(consumer string) string { return "$JS.ACK." + stream + "." + consumer + ".>" }
	subscribe := func(t *testing.T, subject string) *nats.Subscription {
		t.Helper()
		sub, err := client.SubscribeSync(subject)
		require.NoError(t, err)
		require.NoError(t, client.FlushWithContext(testnats.Context(t)))
		return sub
	}
	refusedSubscription := func(t *testing.T, subject string) {
		t.Helper()
		subscribe(t, subject)
		want := `Permissions Violation for Subscription to "` + subject + `"`
		testwait.Until(t, want, func() (string, bool) { return client.errs.String(), client.errs.seen(want) })
	}
	type advisory struct {
		Type, Stream, Consumer string
		StreamSeq              uint64 `json:"stream_seq"`
	}
	heard := func(t *testing.T, sub *nats.Subscription) *nats.Msg {
		t.Helper()
		msg, err := sub.NextMsgWithContext(testnats.Context(t))
		require.NoError(t, err, "nothing reached %s: %s", sub.Subject, client.errs)
		return msg
	}
	heardAdvisory := func(t *testing.T, sub *nats.Subscription, kind, consumer string) {
		t.Helper()
		var got advisory
		require.NoError(t, json.Unmarshal(heard(t, sub).Data, &got))
		require.Equal(t, advisory{Type: kind, Stream: stream, Consumer: consumer, StreamSeq: got.StreamSeq}, got)
		require.Positive(t, got.StreamSeq)
	}
	reader := func(t *testing.T, durable, filter string, maxDeliver int) *nats.Subscription {
		t.Helper()
		_, err := hub.js.AddConsumer(stream, &nats.ConsumerConfig{Durable: durable, FilterSubject: filter, AckPolicy: nats.AckExplicitPolicy, MaxDeliver: maxDeliver})
		require.NoError(t, err)
		sub, err := hub.js.PullSubscribe("", durable, nats.Bind(stream, durable))
		require.NoError(t, err)
		return sub
	}
	pull := func(t *testing.T, sub *nats.Subscription) *nats.Msg {
		t.Helper()
		msgs, err := sub.Fetch(1, nats.MaxWait(testwait.UntilGiveUp(t)))
		require.NoError(t, err)
		require.Len(t, msgs, 1)
		return msgs[0]
	}

	t.Run("a wake reader's term", func(t *testing.T) {
		for _, durable := range []string{"legion-go-INFRA-wake", "legion-go-ACME-private-wake"} {
			advisories, acknowledged := subscribe(t, terminated(durable)), subscribe(t, acks(durable))
			sub := reader(t, durable, wake, 0)
			_, err := hub.js.Publish(wake, []byte("a wake to terminate"))
			require.NoError(t, err)
			require.NoError(t, pull(t, sub).Term())
			heardAdvisory(t, advisories, "io.nats.jetstream.advisory.v1.terminated", durable)
			require.Equal(t, "+TERM", string(heard(t, acknowledged).Data))
		}
	})

	t.Run("a wake reader's last delivery", func(t *testing.T) {
		for _, durable := range []string{"legion-go-ACME-wake-project", "legion-go-ACME-wake-project%2"} {
			advisories := subscribe(t, exceeded(durable))
			sub := reader(t, durable, "notifications.legion.acme.wake."+durable, 1)
			_, err := hub.js.Publish("notifications.legion.acme.wake."+durable, []byte("a wake to give up"))
			require.NoError(t, err)
			require.NoError(t, pull(t, sub).Nak())
			_, err = sub.Fetch(1, nats.MaxWait(500*time.Millisecond))
			require.True(t, errors.Is(err, nats.ErrTimeout), "the reader was handed its wake past MaxDeliver 1: %v", err)
			heardAdvisory(t, advisories, "io.nats.jetstream.advisory.v1.max_deliver", durable)
		}
	})

	t.Run("the watch's acknowledgement", func(t *testing.T) {
		const durable = "theorem-session-watch-wake"
		acknowledged := subscribe(t, acks(durable))
		sub := reader(t, durable, wake, 0)
		msg := pull(t, sub)
		require.NoError(t, msg.Ack())
		require.Equal(t, "+ACK", string(heard(t, acknowledged).Data))
		meta, err := msg.Metadata()
		require.NoError(t, err)
		require.Equal(t, durable, meta.Consumer)
	})

	for _, subject := range []string{
		terminated("legion-go-INFRA-dispatch"),
		exceeded("legion-go-INFRA-kept"),
		acks("legion-go-INFRA-project"),
		terminated("legion-go-OTHER-wake"),
		exceeded("legion-go-OTHER-wake-project"),
		terminated("legion-go-INFRA-private-wake%2"),
		acks("legion-go-INFRA-wake%2"),
		terminated("clickhouse-notifications"),
		terminated("*"),
		exceeded(">"),
		"$JS.ACK." + stream + ".*.>",
		"$JS.EVENT.ADVISORY.CONSUMER.CREATED." + stream + ".legion-go-INFRA-wake",
		"$JS.EVENT.ADVISORY.CONSUMER.MSG_NAKED." + stream + ".legion-go-INFRA-wake",
		wake,
		"private.INFRA.notifications.legion.wake",
	} {
		t.Run("subscribe "+subject, func(t *testing.T) { refusedSubscription(t, subject) })
	}

	denied := func(subject, body string) {
		t.Run("publish "+subject, func(t *testing.T) {
			require.NoError(t, client.Publish(subject, []byte(body)))
			require.NoError(t, client.FlushWithContext(testnats.Context(t)))
			want := `Permissions Violation for Publish to "` + subject + `"`
			testwait.Until(t, want, func() (string, bool) { return client.errs.String(), client.errs.seen(want) })
		})
	}
	denied("$JS.API.CONSUMER.INFO."+stream+".legion-go-INFRA-wake", "")
	denied("$JS.API.CONSUMER.INFO."+stream+".theorem-session-watch-wake", "")
	denied("$JS.API.STREAM.MSG.GET."+stream, `{"seq":1}`)
	denied("$JS.API.CONSUMER.MSG.NEXT."+stream+".legion-go-INFRA-wake", `{"batch":1}`)
	denied("$JS.ACK."+stream+".legion-go-INFRA-wake.1.1.1.123.0", "+ACK")
	denied(wake, "a wake")
}
