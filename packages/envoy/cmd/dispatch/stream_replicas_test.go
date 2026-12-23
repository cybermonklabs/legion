package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/dispatch/redeliver"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/testnatsstream"
)

const replicasTestClientID = "Iv1.replicas"

// `redeliver-webhooks` with ENVOY_NATS_REPLICAS=3 raises the R1 webhook redelivery bucket an
// earlier sweep at the default created to three copies, as the server's sweeper does.
func TestRedeliverWebhooksRaisesAnR1RedeliveryBucketToTheReplicaSetting(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	client, err := bus.Connect(cluster.URLs(), bus.WithEnvironment(bootEnvironment(nil).lookup))
	if err != nil {
		t.Fatalf("connect for the earlier sweep: %v", err)
	}
	t.Cleanup(client.Close)
	conn := client.Connection()
	buckets, err := conn.JetStream(natsgo.MaxWait(bus.RequestTimeout))
	if err != nil {
		t.Fatalf("open the JetStream context the earlier sweep's start uses: %v", err)
	}
	start := time.Now()
	_, err = redeliver.OpenState(t.Context(), conn, buckets, 1)
	elapsed := time.Since(start)
	if err != nil {
		for i, server := range cluster.Servers {
			t.Logf("member %s logged:\n%s", cluster.Name(i), server.Log())
		}
		t.Fatalf("create the R1 redelivery bucket: %v (the call took %s)", err, elapsed.Round(time.Millisecond))
	}
	cluster.AwaitBucket(t, bus.WebhookRedeliveryBucket)
	js := cluster.JetStream(t)
	stream := "KV_" + bus.WebhookRedeliveryBucket
	if info := testnats.AwaitSettledStream(t, js, stream); testnats.Copies(info.Cluster) != 1 {
		t.Fatalf("the redelivery bucket has %d copies, want 1", testnats.Copies(info.Cluster))
	}
	key, pemText := githubtest.Key(t)
	github := githubtest.NewWebhook(t, &key.PublicKey, replicasTestClientID, nil)
	database := storetest.Open(t)

	var stdout logtest.Buffer
	var stderr bytes.Buffer
	code := runSubcommand(context.Background(), []string{"redeliver-webhooks", "--since", "1h", "--dry-run"}, envGetter(map[string]string{
		"NATS_URLS":                cluster.URL(),
		"DATABASE_URL":             database.Pool.Config().ConnString(),
		"XDG_CONFIG_HOME":          t.TempDir(),
		"DISPATCH_APP_CLIENT_ID":   replicasTestClientID,
		"DISPATCH_APP_PEM_B64":     pemText,
		"DISPATCH_GITHUB_API_BASE": github.URL(),
		"ENVOY_NATS_REPLICAS":      "3",
	}), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("redeliver-webhooks --dry-run: exit %d, stdout %q, stderr %q", code, stdout.String(), stderr.String())
	}
	if info := testnats.AwaitSettledStream(t, js, stream); info.Config.Replicas != 3 || testnats.Copies(info.Cluster) != 3 {
		t.Fatalf("the redelivery bucket has replicas %d with %d copies, want 3", info.Config.Replicas, testnats.Copies(info.Cluster))
	}
}

// The stream is provisioned before the witness starts. Of the server's own writes, only a
// single creation of the redelivery bucket at one replica is allowed.
func TestADefaultDispatchStartCreatesOnlyTheRedeliveryBucket(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	_, url := testnats.Start(t)
	bustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	writes := testnats.WatchStreamWrites(t, url)
	github := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(github.Close)
	p := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{
		NATSURL: url, SkipProvision: true, Env: githubAppEnv(t, github.URL),
	})
	p.waitHealthy(t)
	_, js := streamCheckBus(t, url)
	stream := "KV_" + bus.WebhookRedeliveryBucket
	if info := testnats.AwaitSettledStream(t, js, stream); info.Config.Replicas != 1 {
		t.Fatalf("redelivery bucket has %d replicas, want 1", info.Config.Replicas)
	}
	p.Terminate(t)
	p.WaitExit(t, "opening the redelivery bucket")
	if got, want := writes.Take(t), []string{"$JS.API.STREAM.CREATE." + stream}; !slices.Equal(got, want) {
		t.Fatalf("Dispatch asked NATS to write streams %v, want %v", got, want)
	}
}
