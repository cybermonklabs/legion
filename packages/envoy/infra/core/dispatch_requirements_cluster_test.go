package core_test

import (
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatchneeds"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The live test's one server keeps one copy of each bucket, so the listener's keeper asks it for nothing. This
// runs the bus client's keeper as the listener configures it, on three servers, with the listener's needs as its
// whole grant. The listener itself does not run here. A bucket begins with one copy, so one copy after a refusal
// shows nothing alone: the same client raises envoy_interests, which it may, and logs each refusal.
func TestTheListenersNeedsLetItsKeeperRaiseTheBucketsThatItDoesNotRead(t *testing.T) {
	t.Parallel()
	document, err := dispatchneeds.Of(strings.Repeat("0123456789", 4))
	require.NoError(t, err)
	at := slices.IndexFunc(document.Programs, func(program dispatchneeds.Program) bool { return program.Program == dispatchneeds.Listener })
	needs := document.Programs[at].Needs
	unread := []string{bus.CIStateBucket, bus.MergeStateBucket}
	whole := grantOf(needs, "example-host-a")
	lacking := grantOf(slices.DeleteFunc(slices.Clone(needs), func(need dispatchneeds.Need) bool {
		return slices.ContainsFunc(unread, func(bucket string) bool { return strings.HasSuffix(need.Subject, ".KV_"+bucket) })
	}), "example-host-a")
	require.Len(t, lacking.Publish.Allow, len(whole.Publish.Allow)-2*len(unread))

	wholeSeed, wholeKey := testnats.User(t)
	lackingSeed, lackingKey := testnats.User(t)
	_, adminKey := testnats.User(t)
	everything := core.Rules{Allow: []string{">"}}
	config, err := core.Authorization{Users: []core.User{
		{Name: "example-listener", NKey: wholeKey, Publish: &whole.Publish, Subscribe: &whole.Subscribe, HasSeed: true},
		{Name: "example-lacking", NKey: lackingKey, Publish: &lacking.Publish, Subscribe: &lacking.Subscribe, HasSeed: true},
		{Name: "example-admin", NKey: adminKey, Publish: &everything, Subscribe: &everything},
	}, NoAuthUser: "example-admin"}.Render(nil)
	require.NoError(t, err)
	cluster := testnats.StartClusterConfig(t, 3, config)
	admin := testnats.Connect(t, cluster.URL())
	t.Cleanup(admin.Close)
	js := cluster.JetStream(t)
	for _, bucket := range append([]string{bus.InterestBucket}, unread...) {
		cluster.CreateKeyValue(t, admin, &natsgo.KeyValueConfig{Bucket: bucket, Replicas: 1})
	}

	keep := func(seed string) (*bus.Client, *logtest.Buffer) {
		logs := &logtest.Buffer{}
		client, err := bus.ConnectOwningStream(cluster.URLs(), bus.WithEnvironment(testnats.SeedOnly(seed)), bus.WithReplicas(3),
			bus.WithKeptBuckets(bus.ListenerBuckets()...), bus.WithKeepInterval(100*time.Millisecond),
			bus.WithLogger(slog.New(slog.NewTextHandler(logs, nil))))
		require.NoError(t, err)
		t.Cleanup(client.Close)
		return client, logs
	}

	refused, logs := keep(lackingSeed)
	testnats.AwaitStreamCopies(t, js, "KV_"+bus.InterestBucket, 3)
	for _, bucket := range unread {
		testwait.Until(t, "the keeper to be refused "+bucket, func() (string, bool) {
			log := logs.String()
			return log, slices.ContainsFunc(strings.Split(log, "\n"), func(line string) bool {
				return strings.Contains(line, "may not raise a bucket under its grant") && strings.Contains(line, "bucket="+bucket)
			})
		})
		testnats.AwaitStreamCopies(t, js, "KV_"+bucket, 1)
	}
	refused.Close()

	keep(wholeSeed)
	for _, bucket := range unread {
		testnats.AwaitStreamCopies(t, js, "KV_"+bucket, 3)
	}
}

// grantOf is the grant that allows needs, for the listener of machine machineID, and nothing else.
func grantOf(needs []dispatchneeds.Need, machineID string) core.Permissions {
	var grant core.Permissions
	for _, need := range needs {
		need = onMachine(need, machineID)
		if need.Act == dispatchneeds.Publish {
			grant.Publish.Allow = append(grant.Publish.Allow, need.Subject)
		} else {
			grant.Subscribe.Allow = append(grant.Subscribe.Allow, strings.TrimSpace(need.Subject+" "+need.Queue))
		}
	}
	return grant
}

func onMachine(need dispatchneeds.Need, machineID string) dispatchneeds.Need {
	machine := strings.NewReplacer(dispatchneeds.Machine, bus.ListenerSpelling(machineID))
	need.Subject, need.Queue = machine.Replace(need.Subject), machine.Replace(need.Queue)
	return need
}
