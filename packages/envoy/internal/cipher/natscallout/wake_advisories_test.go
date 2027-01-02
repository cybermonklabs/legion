//go:build unix

package natscallout

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/config"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/boot"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
)

// wakeHubReaders are the wake readers the test hub's auth service enrolls (Settings.WakeReaders), of
// its Legion projects INFRA and ACME (fixtureInventory). legion-go-INFRA-private-wake may be
// enrolled but is not.
var wakeHubReaders = []string{
	"legion-go-INFRA-wake", "legion-go-ACME-private-wake", "legion-go-ACME-wake-project", "legion-go-ACME-wake-project%2", natsgrant.SessionWatchDurable,
}

// On a hub whose auth service enrolls wakeHubReaders, the wake-advisories subscriber signs in with its
// own inbox prefix, makes a consumer of its pool on the consumer's create subject and gets a stored
// wake delivered under that prefix. It hears an enrolled reader's MSG_TERMINATED advisory after a
// real term, its MAX_DELIVERIES advisory after a real nak of its last delivery, and a real
// acknowledgement of theorem-session's watch. The hub refuses its subscriptions to the advisories and
// acknowledgements of every reader it does not enroll, also one the hub's projects would allow, to
// other advisories and to the wake subjects, and each of its other JetStream calls.
func TestTheWakeAdvisoriesSubscriberHearsTheEnrolledReadersAlone(t *testing.T) {
	t.Parallel()
	const (
		account = "system:serviceaccount:example-ns:wake-advisories"
		stream  = bus.Stream
		wake    = bus.LegionWakeTopic
	)
	projects := fixtureInventory(t).Projects()
	require.Subset(t, projects, []string{"INFRA", "ACME"})
	require.NotContains(t, projects, "OTHER")
	enrollable, err := natsgrant.WakeReaders(projects)
	require.NoError(t, err)
	require.Subset(t, enrollable, append(slices.Clone(wakeHubReaders), "legion-go-INFRA-private-wake"))
	listed, err := config.ParseNATSServices("wake-advisories/-/*="+account, boot.Settings{})
	require.NoError(t, err)
	inbox := natslayout.WakeAdvisoriesInbox()
	hub := startJSReadHubWith(t, listed, wakeHubReaders)
	hub.refusesUnlisted(t, "system:serviceaccount:example-ns:unlisted-wake-advisories", inbox)
	client := hub.connectsAs(t, account, inbox, "wake-advisories/"+account)

	terminated := func(consumer string) string {
		return "$JS.EVENT.ADVISORY.CONSUMER.MSG_TERMINATED." + stream + "." + consumer
	}
	exceeded := func(consumer string) string {
		return "$JS.EVENT.ADVISORY.CONSUMER.MAX_DELIVERIES." + stream + "." + consumer
	}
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
		sub, err := hub.js.PullSubscribe(filter, durable, nats.Bind(stream, durable))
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

	t.Run("a pool consumer's create and delivery", func(t *testing.T) {
		consumer := natsgrant.WakeAdvisoriesPool()[0]
		deliver := client.NewInbox()
		deliveries := subscribe(t, deliver)
		request, err := json.Marshal(map[string]any{"stream_name": stream, "action": "create", "config": map[string]any{
			"name": consumer.Name, "deliver_subject": deliver, "filter_subject": consumer.Filter, "deliver_policy": "new", "ack_policy": "none",
			"headers_only": true, "flow_control": true, "idle_heartbeat": int64(5 * time.Second), "inactive_threshold": int64(60 * time.Second),
			"mem_storage": true, "num_replicas": 1,
		}})
		require.NoError(t, err)
		answer, err := client.RequestWithContext(testnats.Context(t), consumer.CreateSubject(), request)
		require.NoError(t, err, "the create of %s got no answer: %s", consumer.Name, client.errs)
		var created struct {
			Name  string
			Error *struct{ Description string }
		}
		require.NoError(t, json.Unmarshal(answer.Data, &created))
		require.Nil(t, created.Error, "the create of %s: %s", consumer.Name, answer.Data)
		require.Equal(t, consumer.Name, created.Name)
		_, err = hub.js.Publish(wake, []byte("a wake to deliver"))
		require.NoError(t, err)
		for {
			msg := heard(t, deliveries)
			if msg.Header.Get("Status") == "" {
				require.Equal(t, wake, msg.Subject)
				break
			}
		}
	})

	t.Run("an enrolled reader's term", func(t *testing.T) {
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

	t.Run("an enrolled reader's last delivery", func(t *testing.T) {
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
		const durable = natsgrant.SessionWatchDurable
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
		terminated("legion-go-INFRA-private-wake"),
		exceeded("legion-go-INFRA-private-wake"),
		acks("legion-go-INFRA-private-wake"),
		terminated("legion-go-INFRA-dispatch"),
		exceeded("legion-go-INFRA-kept"),
		acks("legion-go-INFRA-project"),
		terminated("legion-go-OTHER-wake"),
		exceeded("legion-go-OTHER-wake-project"),
		acks("legion-go-INFRA-wake%2"),
		terminated("clickhouse-notifications"),
		terminated("*"),
		exceeded(">"),
		"$JS.ACK." + stream + ".*.>",
		"$JS.EVENT.ADVISORY.CONSUMER.CREATED." + stream + ".legion-go-INFRA-wake",
		"$JS.EVENT.ADVISORY.CONSUMER.MSG_NAKED." + stream + ".legion-go-INFRA-wake",
		"_INBOX.notifications.Fq3kZ.*",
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
	denied("$JS.API.CONSUMER.INFO."+stream+"."+natsgrant.WakeAdvisoriesPool()[0].Name, "")
	denied("$JS.API.STREAM.MSG.GET."+stream, `{"seq":1}`)
	denied("$JS.API.CONSUMER.MSG.NEXT."+stream+".legion-go-INFRA-wake", `{"batch":1}`)
	denied("$JS.API.CONSUMER.DELETE."+stream+"."+natsgrant.WakeAdvisoriesPool()[0].Name, "")
	denied("$JS.API.CONSUMER.DURABLE.CREATE."+stream+"."+natsgrant.WakeAdvisoriesPool()[0].Name, "{}")
	denied("$JS.API.CONSUMER.CREATE."+stream+".legion-go-INFRA-wake."+wake, "{}")
	denied("$JS.ACK."+stream+".legion-go-INFRA-wake.1.1.1.123.0", "+ACK")
	denied(wake, "a wake")
}

// The auth service builds the wake-advisories grant from the hub's wake readers (Deps.wakeReaders,
// which start sets from Settings.WakeReaders): the grant admits the acknowledgements and advisories
// of those readers and of no other, and readers the grant refuses, one listed twice, refuse the
// login.
func TestTheWakeAdvisoriesEntryTakesTheHubsWakeReaders(t *testing.T) {
	t.Parallel()
	listed, err := config.ParseNATSServices("wake-advisories/-/*=system:serviceaccount:example-ns:wake-advisories", boot.Settings{})
	require.NoError(t, err)
	require.Len(t, listed, 1)
	entry := listed[0]
	subscribes := func(grant natsgrant.Permissions, subject string) bool {
		return slices.ContainsFunc(grant.Subscribe, func(pattern string) bool { return bus.SubjectContains(pattern, subject) })
	}
	admitted := func(readers []string) func(string) bool {
		grant, err := entryGrant(hubDeps(Settings{WakeReaders: readers}, Deps{}), entry, "")
		require.NoError(t, err, "the readers %q", readers)
		return func(reader string) bool {
			ack, advisory := "$JS.ACK."+bus.Stream+"."+reader+".1.1.1.123.0", "$JS.EVENT.ADVISORY.CONSUMER.MSG_TERMINATED."+bus.Stream+"."+reader
			require.Equal(t, subscribes(grant, ack), subscribes(grant, advisory), reader)
			return subscribes(grant, ack)
		}
	}
	one := admitted([]string{"legion-go-INFRA-wake"})
	require.True(t, one("legion-go-INFRA-wake"))
	require.False(t, one("legion-go-ACME-wake"))
	both := admitted([]string{"legion-go-INFRA-wake", "legion-go-ACME-wake"})
	require.True(t, both("legion-go-INFRA-wake"))
	require.True(t, both("legion-go-ACME-wake"))
	none := admitted(nil)
	require.False(t, none("legion-go-INFRA-wake"))

	_, err = entryGrant(hubDeps(Settings{WakeReaders: []string{"legion-go-INFRA-wake", "legion-go-INFRA-wake"}}, Deps{}), entry, "")
	var refused *Refusal
	require.True(t, errors.As(err, &refused), "a reader listed twice was admitted: %v", err)
	require.Equal(t, labelHeldToProjects, refused.Label)
	require.ErrorContains(t, refused.Cause, "twice")
}
