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
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/githubapptest"
	"github.com/sjawhar/envoy/internal/dispatch/redeliver"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/testnatsstream"
)

// replicasTestClientID is the GitHub App the tests' webhook sweeper signs as.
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
	// The earlier sweep's own start creates the bucket, through a context bounded by the ten
	// seconds every production caller opens its own with (bus.RequestTimeout,
	// cmd/listener/brokerauth.go:149). That bound is a per-send hang guard and not a budget for
	// one request: a create or a lookup the server leaves unanswered is sent again rather than
	// waited out (bus.EnsureKeyValue), so a clustered create that is merely slow is answered on
	// the send it is answered on, and what a step that draws no answer at all costs is counted in
	// that function's doc rather than here. The command below connects for itself and looks the
	// bucket up on whichever member answers it, so every member answers for the bucket first.
	//
	// The create is the step a slow or unsettled cluster fails this row at, and its error alone
	// says nothing of why: `open envoy_webhook_redelivery KV bucket: context deadline exceeded`
	// in a CI log names neither how long the call waited nor what the members were doing while
	// it did. So the failure prints the wall time of this one call, which tells a refusal the
	// server answered at once from a wait that ran out, and every member's captured server log,
	// where a meta leader election or a member that never came up is written down. A CI log is
	// read from its last line backwards, so the short line that says what failed belongs at the
	// end, and three logs of hundreds of lines each belong in blocks a reader can tell apart
	// rather than inside that one line. A passing run prints none of it.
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
	key, pemText := githubapptest.Key(t)
	github := githubapptest.NewWebhook(t, &key.PublicKey, replicasTestClientID, nil)
	// redeliver-webhooks opens the database that holds the GitHub rate limits every process obeys.
	database := storetest.Open(t)
	// The command raises the bucket to three copies, which the member leading the JetStream meta
	// group when the raise lands places only on members whose JetStream statistics it holds. When
	// StartCluster returned, its leader held every member's, while another member could still hold
	// none of a peer's; a leader without a member's refused the raise in envoy-go job 141082697743,
	// "no suitable peers for placement, peer offline". So the command runs once every member holds
	// every member's (testnats.Cluster.AwaitStatistics), whichever of them leads.
	cluster.AwaitStatistics(t)

	var stdout logtest.Buffer
	var stderr bytes.Buffer
	code := runSubcommand(context.Background(), newProcessIdentity(), []string{"redeliver-webhooks", "--since", "1h", "--dry-run"}, envGetter(map[string]string{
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
