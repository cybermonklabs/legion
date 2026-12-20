package githubevents

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/config"
	identityboot "github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/testnatscallout"
)

// A hub of several members learns the reader's subscriptions over its routes after the member the
// reader connected to took them, and a message another member takes before it hears is dropped,
// not delayed (testnats.Cluster.WithoutInterest). So a stamp taken once the reader has acted on its
// connect, while the routes are frozen on purpose and member n2 has not heard the subscriptions,
// is not fresh, though run 7's event, published on n2 after the stamp, reached no one. The settle
// ends only when the test moves the reader's clock, after the thaw. The controls: n2 lacks the
// interest when run 7's event is published; run 8's event, published once every member holds the
// interest, reaches the reader; and a stamp taken once the reader settled is fresh.
func TestAStampTheOtherMembersHadNotHeardIsNotFresh(t *testing.T) {
	t.Parallel()
	keys := testnats.NewCalloutKeys(t)
	adminSeed, adminKey := testnats.User(t)
	cluster := testnats.StartClusterWithCallout(t, 3, keys, testnats.StaticUser{NKey: adminKey, Publish: []string{">"}, Subscribe: []string{">"}})
	startClusterAuthService(t, cluster.Servers[0].URL(), keys)
	admin, err := testnats.ConnectSeed(t, cluster.Servers[1].URL(), adminSeed, nats.IgnoreDiscoveredServers())
	require.NoError(t, err)
	t.Cleanup(admin.Close)
	publish := func(e event) {
		t.Helper()
		data, err := json.Marshal(e.item)
		require.NoError(t, err)
		require.NoError(t, admin.Publish(e.subject, data))
		require.NoError(t, admin.Flush())
	}

	thaw := cluster.FreezeRoutes(t)
	t.Cleanup(thaw)
	tokenFile := filepath.Join(t.TempDir(), "token")
	now := time.Now()
	require.NoError(t, os.WriteFile(tokenFile, []byte(testnatscallout.UnsignedToken(cipherAccount, now, now.Add(time.Hour))+"\n"), 0o600))
	credential, keeper := natscred.Service(natscred.ServiceFile(tokenFile, "BROKER_CIPHER_NATS_TOKEN_FILE"))
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	clock := clocktest.New(base.Add(-interestSettle))
	changes := make(chan Object, 16)
	reader, err := Start(ctx, Settings{
		URLs: []string{cluster.Servers[0].URL()}, Credential: credential, Keeper: keeper, Name: "cipher/test",
		Limit: 5 * time.Minute, Clock: clock, Metrics: metrics.New(), Log: slog.New(slog.NewTextHandler(&logtest.Buffer{}, nil)),
	})
	require.NoError(t, err)
	reader.OnChange(func(o Object) { changes <- o })

	subject := contracts.GithubCISubject("acme", "a", contracts.GithubWorkflowRun)
	testwait.Until(t, "the reader to act on its connect, with n1 holding its subscriptions", func() (string, bool) {
		acted := len(clock.Armed()) > 0 || reader.epoch.Load() > 0
		held := !slices.Contains(cluster.WithoutInterest(subject), cluster.Name(0))
		return fmt.Sprintf("acted on the connect %t, n1 holds the interest %t", acted, held), acted && held
	})
	s := reader.Begin(run7)
	require.Contains(t, cluster.WithoutInterest(subject), cluster.Name(1), "control: n2 heard the reader's subscriptions through frozen routes")
	publish(lane(t, contracts.GithubWorkflowRun, runBody("acme/a", 7, 1, "completed", base)))

	thaw()
	testwait.Until(t, "every member to hold the reader's interest", func() ([]string, bool) {
		without := cluster.WithoutInterest(subject)
		return without, len(without) == 0
	})
	clock.Set(base)
	testwait.Until(t, "the settle to commit", func() (uint64, bool) {
		return reader.epoch.Load(), reader.connected.Load()
	})
	publish(lane(t, contracts.GithubWorkflowRun, runBody("acme/a", 8, 1, "requested", base)))
	var seen []Object
	testwait.Until(t, "the control: run 8's event reaches the reader", func() ([]Object, bool) {
		for {
			select {
			case o := <-changes:
				seen = append(seen, o)
			default:
				return seen, len(seen) > 0 && seen[len(seen)-1] == run8
			}
		}
	})
	require.False(t, reader.Fresh(run7, s, s.At.Add(time.Minute)),
		"a stamp of run 7 is fresh though run 7's event, published on n2 after it, reached no one (the reader received %v)", seen)
	settled := reader.Begin(run7)
	require.True(t, reader.Fresh(run7, settled, settled.At.Add(time.Minute)), "control: a stamp taken once the reader settled")
}

// A disconnect during a settle ends it: the disconnect's epoch step comes while the settle still
// waits, which it would not if the settle waited on nats.go's callback goroutine, and when the
// settle's time comes it commits nothing, so the reader stays not connected, the epoch stays, and
// no stamp is fresh. The control is the settle of the reconnect after the cut, which commits.
func TestADisconnectDuringTheSettleCommitsNothing(t *testing.T) {
	t.Parallel()
	r := startRig(t, 5*time.Minute)
	r.cover(t)
	require.NoError(t, r.reader.nc.ForceReconnect())
	settled := r.clock.Now().Add(interestSettle)
	r.clock.AwaitArmedAt(t, "the reconnect's settle", settled)
	cut := r.reader.epoch.Load()

	r.hub.StopServer(t)
	r.awaitEpoch(t, "the cut's epoch step, while the settle waits", cut+1)
	require.True(t, slices.ContainsFunc(r.clock.Armed(), settled.Equal), "the settle no longer waits")
	r.clock.Set(settled)
	testwait.Until(t, "the settle to end", func() (int, bool) {
		n := len(r.lines("overtaken")) + len(r.lines("reconnected"))
		return n, n > 0
	})
	require.Empty(t, r.lines("reconnected"), "a settle the cut ended committed")
	require.False(t, r.reader.connected.Load())
	require.Equal(t, cut+1, r.reader.epoch.Load(), "a settle the cut ended moved the epoch")
	s := r.reader.Begin(run7)
	require.False(t, r.reader.Fresh(run7, s, s.At.Add(time.Minute)), "a stamp taken while the reader is away")

	r.hub.StartServer(t)
	r.awaitConnected(t)
	require.Len(t, r.lines("reconnected"), 1, "control: the next reconnect's settle commits")
	after := r.reader.Begin(run7)
	require.True(t, r.reader.Fresh(run7, after, after.At.Add(time.Minute)), "control: a stamp taken once the reader settled")
}

// A settle of an earlier connection never marks a later one settled: two reconnects half a settle
// apart, and when the first's settle comes due it commits nothing, so the reader stays not
// connected and no stamp is fresh; when the second's comes due, it commits once.
func TestASettleOfAnEarlierConnectionCommitsNothing(t *testing.T) {
	t.Parallel()
	r := startRig(t, 5*time.Minute)
	r.cover(t)
	require.NoError(t, r.reader.nc.ForceReconnect())
	first := r.clock.Now().Add(interestSettle)
	r.clock.AwaitArmedAt(t, "the first reconnect's settle", first)
	r.clock.Advance(interestSettle / 2)
	require.NoError(t, r.reader.nc.ForceReconnect())
	second := r.clock.Now().Add(interestSettle)
	r.clock.AwaitArmedAt(t, "the second reconnect's settle", second)
	epoch := r.reader.epoch.Load()

	r.clock.Set(first)
	testwait.Until(t, "the first settle to end", func() (int, bool) {
		n := len(r.lines("overtaken")) + len(r.lines("reconnected"))
		return n, n > 0
	})
	require.Empty(t, r.lines("reconnected"), "the first reconnect's settle committed for the second")
	require.False(t, r.reader.connected.Load())
	require.Equal(t, epoch, r.reader.epoch.Load())
	s := r.reader.Begin(run7)
	require.False(t, r.reader.Fresh(run7, s, s.At.Add(time.Minute)), "a stamp taken before the second settle commits")

	r.clock.Set(second)
	testwait.Until(t, "the second settle to commit", func() (uint64, bool) {
		return r.reader.epoch.Load(), r.reader.connected.Load()
	})
	require.Len(t, r.lines("reconnected"), 1, "the second reconnect's settle commits once")
	after := r.reader.Begin(run7)
	require.True(t, r.reader.Fresh(run7, after, after.At.Add(time.Minute)), "control: a stamp taken once the reader settled")
}

// startClusterAuthService starts the real auth service on the member at url of a cluster started
// with keys, listing the reader's account as a cipher entry and reading each platform token
// unverified (testnatscallout.ReadUnsignedToken): testnatscallout's hub is one server.
func startClusterAuthService(t *testing.T, url string, keys testnats.CalloutKeys) {
	t.Helper()
	dir := t.TempDir()
	write := func(name, seed string) string {
		path := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(path, []byte(seed), 0o600))
		return path
	}
	listed, err := config.ParseNATSServices("cipher/-/*="+cipherAccount, identityboot.Settings{})
	require.NoError(t, err)
	service, err := natscallout.Start(t.Context(), natscallout.Settings{
		URLs:     []string{url},
		SeedFile: write("service.seed", keys.ServiceSeed), IssuerSeedFile: write("issuer.seed", keys.IssuerSeed),
		XKeySeedFile: write("xkey.seed", keys.XKeySeed), Services: listed,
	}, natscallout.Deps{
		ServiceToken: testnatscallout.ServiceToken(testnatscallout.ReadUnsignedToken),
		Log:          slog.New(slog.NewTextHandler(&logtest.Buffer{}, nil)),
		Metrics:      natscallout.NewMetrics(metrics.New()),
	})
	require.NoError(t, err)
	t.Cleanup(service.Close)
	require.NoError(t, service.Ready(testwait.Context(t)))
}
