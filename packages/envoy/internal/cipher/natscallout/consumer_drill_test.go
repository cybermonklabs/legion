//go:build unix

package natscallout

import (
	"encoding/json"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/config"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/boot"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

func TestConsumerDrillServiceCanRunOnlyItsDrillThroughTheHub(t *testing.T) {
	t.Parallel()
	const (
		account  = "system:serviceaccount:example-ns:consumer-drill"
		inbox    = "_INBOX_envoy._consumer_drill"
		stream   = "ENVOY_NOTIFICATIONS"
		durable  = "clickhouse-drill"
		drill    = stream + "." + durable
		ciStream = "ENVOY_CI_EVENTS"
	)
	listed, err := config.ParseNATSServices("consumer-drill/-/*="+account, boot.Settings{})
	require.NoError(t, err)
	require.Equal(t, inbox, natsgrant.ConsumerDrillInbox)
	hub := startJSReadHub(t, listed)
	hub.refusesUnlisted(t, "system:serviceaccount:example-ns:unlisted-drill", inbox)

	_, err = hub.js.AddStream(&nats.StreamConfig{Name: ciStream, Subjects: []string{"example.ci.>"}, Storage: nats.MemoryStorage})
	require.NoError(t, err)
	foreign := []struct{ stream, durable string }{
		{stream, "clickhouse-drill-2"},
		{stream, "clickhouse-notifications"},
		{ciStream, "clickhouse-ci"},
	}
	for _, d := range foreign {
		_, err := hub.js.AddConsumer(d.stream, &nats.ConsumerConfig{Durable: d.durable, AckPolicy: nats.AckExplicitPolicy})
		require.NoError(t, err)
	}

	client := hub.connectsAs(t, account, inbox, "consumer-drill/"+account)
	request := func(t *testing.T, subject, body string) []byte {
		t.Helper()
		msg, err := client.RequestWithContext(testwait.Context(t), subject, []byte(body))
		require.NoError(t, err, "%s: %s", subject, client.errs)
		return msg.Data
	}
	read := func(t *testing.T, subject, body string, into any) {
		t.Helper()
		data := request(t, subject, body)
		var response struct{ Error *nats.APIError }
		require.NoError(t, json.Unmarshal(data, &response))
		require.Nil(t, response.Error, "%s: %s", subject, data)
		require.NoError(t, json.Unmarshal(data, into))
	}
	createBody := func(stream, durable string) string {
		return `{"stream_name":"` + stream + `","action":"create","config":{"durable_name":"` + durable + `","ack_policy":"explicit"}}`
	}

	t.Run("create and read", func(t *testing.T) {
		var created, info nats.ConsumerInfo
		read(t, "$JS.API.CONSUMER.CREATE."+drill, createBody(stream, durable), &created)
		require.Equal(t, durable, created.Name)
		read(t, "$JS.API.CONSUMER.INFO."+drill, "", &info)
		require.Equal(t, stream, info.Stream)
		require.Equal(t, durable, info.Name)
		require.EqualValues(t, 1, info.NumPending)

		var streamInfo nats.StreamInfo
		read(t, "$JS.API.STREAM.INFO."+stream, "", &streamInfo)
		require.Equal(t, stream, streamInfo.Config.Name)
		require.EqualValues(t, 1, streamInfo.State.Msgs)

		var stored struct {
			Message struct {
				Subject string
				Data    []byte
				Seq     uint64
			}
		}
		read(t, "$JS.API.STREAM.MSG.GET."+stream, `{"seq":1,"next_by_subj":"`+jsreadSubject+`"}`, &stored)
		require.Equal(t, jsreadSubject, stored.Message.Subject)
		require.EqualValues(t, 1, stored.Message.Seq)
		require.Equal(t, []byte("stored"), stored.Message.Data)
	})

	t.Run("create body cannot name another durable", func(t *testing.T) {
		var response struct{ Error *nats.APIError }
		data := request(t, "$JS.API.CONSUMER.CREATE."+drill, createBody(stream, "clickhouse-notifications"))
		require.NoError(t, json.Unmarshal(data, &response))
		require.NotNil(t, response.Error, "%s", data)
		require.Contains(t, response.Error.Description, "consumer name in subject does not match durable name in request")
	})

	denied := func(subject, body string) {
		t.Run(subject, func(t *testing.T) {
			require.NoError(t, client.Publish(subject, []byte(body)))
			require.NoError(t, client.FlushWithContext(testnats.Context(t)))
			want := `Permissions Violation for Publish to "` + subject + `"`
			testwait.Until(t, want, func() (string, bool) { return client.errs.String(), client.errs.seen(want) })
		})
	}
	for _, d := range foreign {
		target := d.stream + "." + d.durable
		denied("$JS.API.CONSUMER.CREATE."+target, createBody(d.stream, d.durable))
		denied("$JS.API.CONSUMER.INFO."+target, "")
		denied("$JS.API.CONSUMER.DELETE."+target, "")
	}
	denied("$JS.API.CONSUMER.CREATE."+stream, createBody(stream, durable))
	denied("$JS.API.CONSUMER.DURABLE.CREATE."+drill, createBody(stream, durable))
	denied("$JS.API.STREAM.INFO."+ciStream, "")
	denied("$JS.API.STREAM.MSG.GET."+ciStream, `{"seq":1}`)
	denied("$JS.API.STREAM.MSG.DELETE."+stream, `{"seq":1}`)
	denied("$JS.API.CONSUMER.MSG.NEXT."+drill, `{"batch":1}`)
	denied("$JS.ACK."+drill+".1.1.1.123.0", "+ACK")
	denied(jsreadSubject, "another message")

	t.Run("other reply inbox is refused", func(t *testing.T) {
		_, err := client.SubscribeSync(natsgrant.ConsumerAgeInbox + ".test")
		require.NoError(t, err)
		require.NoError(t, client.FlushWithContext(testnats.Context(t)))
		want := `Permissions Violation for Subscription to "_INBOX_envoy._consumer_age.test"`
		testwait.Until(t, want, func() (string, bool) { return client.errs.String(), client.errs.seen(want) })
	})

	t.Run("delete leaves the other durables and stored message intact", func(t *testing.T) {
		var deleted struct{ Success bool }
		read(t, "$JS.API.CONSUMER.DELETE."+drill, "", &deleted)
		require.True(t, deleted.Success)
		_, err := hub.js.ConsumerInfo(stream, durable)
		require.ErrorIs(t, err, nats.ErrConsumerNotFound)
		for _, d := range foreign {
			_, err := hub.js.ConsumerInfo(d.stream, d.durable)
			require.NoError(t, err, "%s/%s", d.stream, d.durable)
		}
		info, err := hub.js.StreamInfo(stream)
		require.NoError(t, err)
		require.EqualValues(t, 1, info.State.Msgs)
	})
}
