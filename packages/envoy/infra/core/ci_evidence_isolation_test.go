package core_test

import (
	"encoding/json"
	"slices"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
)

// A grant's evidence routes are the ones the CI evidence bucket's grants hold: the webhook
// listener's reads, key writes and ordered watch, Dispatch's reads and key writes, and the topology
// service's create and update of the stream it declares. Every other grant, and each of those for a
// route it lacks, is refused by the server rendered as production renders it.
func TestEvidenceStateIsolationIncludesAccountImports(t *testing.T) {
	t.Parallel()
	t.Log("listenerGrant's STREAM.CREATE and STREAM.UPDATE on ENVOY_NOTIFICATIONS stay open at this head, can source KV_envoy_ci_evidence into a stream a shared user reads, and close only at the stream-grant cut before publishing starts; this test does not claim that route closed")
	grants := isolationGrants(t)
	uri, seeds, admin := isolationServer(t, grants)
	ctx := testnats.Context(t)
	js, err := jetstream.New(admin, testnats.RequestTimeout(t))
	require.NoError(t, err)
	config := cistore.EvidenceBucketConfig()
	config.Replicas, config.MaxBytes = 1, 1<<20
	bucket, err := js.CreateKeyValue(ctx, config)
	require.NoError(t, err)
	const key = "isolation"
	stream := "KV_" + cievidence.EvidenceBucketName
	subject := "$KV." + cievidence.EvidenceBucketName + "." + key
	payload := []byte("evidence-isolation-payload")
	_, err = bucket.Put(ctx, key, payload)
	require.NoError(t, err)
	leaderGet := func(t *testing.T, conn *natsgo.Conn) *natsgo.Msg {
		t.Helper()
		reply, err := conn.RequestWithContext(ctx, "$JS.API.STREAM.MSG.GET."+stream, []byte(`{"last_by_subj":"`+subject+`"}`))
		require.NoError(t, err)
		var response struct {
			Message struct {
				Data []byte `json:"data"`
			} `json:"message"`
		}
		require.NoError(t, json.Unmarshal(reply.Data, &response))
		require.Equal(t, payload, response.Message.Data, "the leader get returns the stored evidence")
		return reply
	}
	direct, err := admin.RequestWithContext(ctx, "$JS.API.DIRECT.GET."+stream+"."+subject, nil)
	require.NoError(t, err)
	require.Equal(t, payload, direct.Data, "control: a direct get reaches the stored evidence")
	leaderGet(t, admin)

	webhook := []string{"STREAM.MSG.GET." + stream, "DIRECT.GET." + stream + "." + subject,
		"CONSUMER.CREATE." + stream + ".probe", "CONSUMER.CREATE." + stream + ".probe." + subject}
	held := map[string][]string{
		"WebhookListener": webhook, "WebhookListenerHost": webhook,
		"Dispatch": {"STREAM.MSG.GET." + stream},
		"Topology": {"STREAM.CREATE." + stream, "STREAM.UPDATE." + stream},
	}
	writers := map[string]bool{"WebhookListener": true, "WebhookListenerHost": true, "Dispatch": true}
	prefixes := map[string][]string{
		natsgrant.ListenerCIEvidenceInbox: {"WebhookListener", "WebhookListenerHost"},
		natsgrant.DispatchCIEvidenceInbox: {"Dispatch"},
	}
	for _, name := range sortedGrantNames(grants) {
		t.Run(name, func(t *testing.T) {
			prefix := map[string]string{"JSRead": natsgrant.JSReadInbox, "Measure": natsgrant.MeasureInbox,
				"Operator/held": natsgrant.OperatorInbox, "Operator/prepare": natsgrant.OperatorInbox,
				"Operator/released": natsgrant.OperatorInbox, "StepDown": natsgrant.StepDownInbox,
				"Topology": natsgrant.TopologyInbox, "ProofFrontier": natsgrant.ProofFrontierInbox}[name]
			conn := isolationConnect(t, uri, seeds[name], prefix)
			isolationRefused(t, conn, true, "$KV."+cievidence.EvidenceBucketName+".>")
			isolationRefused(t, conn, true, subject)
			for inbox, readers := range prefixes {
				if !slices.Contains(readers, name) {
					isolationRefused(t, conn, true, inbox+".>")
				}
			}
			if !writers[name] {
				isolationRefused(t, conn, false, subject)
			}
			for _, api := range []string{
				"CONSUMER.CREATE." + stream, "CONSUMER.CREATE." + stream + ".probe",
				"CONSUMER.CREATE." + stream + ".probe." + subject, "CONSUMER.DURABLE.CREATE." + stream + ".probe",
				"CONSUMER.MSG.NEXT." + stream + ".probe", "STREAM.MSG.GET." + stream,
				"DIRECT.GET." + stream, "DIRECT.GET." + stream + "." + subject,
				"STREAM.SNAPSHOT." + stream, "STREAM.CREATE." + stream, "STREAM.UPDATE." + stream,
			} {
				if !slices.Contains(held[name], api) {
					isolationRefused(t, conn, false, "$JS.API."+api)
				}
			}
			if name == "JSRead" || name == "Measure" {
				monitor, err := jetstream.New(conn, testnats.RequestTimeout(t))
				require.NoError(t, err)
				info, err := monitor.Stream(ctx, stream)
				require.NoError(t, err, "monitoring keeps stream info")
				require.Equal(t, []string{"$KV." + cievidence.EvidenceBucketName + ".>"}, info.CachedInfo().Config.Subjects)
				reply, err := conn.RequestWithContext(ctx, "$JS.API.CONSUMER.NAMES."+stream, []byte(`{}`))
				require.NoError(t, err, "monitoring keeps the consumers' names")
				require.NotContains(t, string(reply.Data), `"error"`, "monitoring keeps the consumers' names")
			}
		})
	}

	// Live subscriptions under each real shared user's grant while an authorized reader reads.
	holders := map[string]*natsgo.Subscription{}
	connections := map[string]*natsgo.Conn{}
	for _, name := range []string{"Host", "Listener", "Daemon"} {
		conn := isolationConnect(t, uri, seeds[name], "")
		sub, err := conn.SubscribeSync("_INBOX.>")
		require.NoError(t, err)
		require.NoError(t, conn.FlushWithContext(ctx))
		require.NoError(t, conn.LastError(), "%s really holds _INBOX.>", name)
		holders[name], connections[name] = sub, conn
	}
	requireNoneReceived := func(t *testing.T) {
		t.Helper()
		for name, sub := range holders {
			require.NoError(t, connections[name].FlushWithContext(ctx))
			pending, _, err := sub.Pending()
			require.NoError(t, err)
			require.Zero(t, pending, "%s's _INBOX.> received an evidence reply", name)
		}
	}
	for _, row := range []struct{ grant, prefix string }{
		{"WebhookListener", natsgrant.ListenerCIEvidenceInbox},
		{"WebhookListenerHost", natsgrant.ListenerCIEvidenceInbox},
		{"Dispatch", natsgrant.DispatchCIEvidenceInbox},
	} {
		t.Run(row.grant+" reads on its own prefix", func(t *testing.T) {
			conn := isolationConnect(t, uri, seeds[row.grant], row.prefix)
			leaderGet(t, conn)
			requireNoneReceived(t)
			if row.grant == "Dispatch" {
				return
			}
			reader, err := jetstream.New(conn, testnats.RequestTimeout(t))
			require.NoError(t, err)
			evidence, err := reader.KeyValue(ctx, cievidence.EvidenceBucketName)
			require.NoError(t, err)
			watch, err := evidence.Watch(ctx, key)
			require.NoError(t, err)
			defer func() { require.NoError(t, watch.Stop()) }()
			entry := <-watch.Updates()
			require.NotNil(t, entry, "the watch delivers the stored evidence")
			require.Equal(t, payload, entry.Value())
			requireNoneReceived(t)
		})
	}
	t.Run("control: a read on the default inbox reaches every holder", func(t *testing.T) {
		reply := leaderGet(t, isolationConnect(t, uri, seeds["WebhookListener"], ""))
		for name, sub := range holders {
			leaked, err := sub.NextMsgWithContext(ctx)
			require.NoError(t, err)
			require.Equal(t, reply.Data, leaked.Data, "%s receives the default-inbox reply", name)
		}
	})
}
