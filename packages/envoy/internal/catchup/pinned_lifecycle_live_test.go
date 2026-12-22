//go:build natslive

package catchup_test

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
)

func TestTheServiceReplacesOnlyItsEndedPinnedClient(t *testing.T) {
	service, proxy, _ := newPinnedLifecycleService(t)
	startCtx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	if err := service.Start(startCtx); err != nil {
		t.Fatal(err)
	}
	cancel()
	original, err := catchup.PinnedForTest(service)
	if err != nil || original == nil {
		t.Fatalf("the started service has pinned client %p, error %v", original, err)
	}
	if got := proxy.Relayed(); got != 1 {
		t.Fatalf("startup relayed %d pinned connections, want 1", got)
	}
	// The pinned client's one write at the start is its store of served: the guard's read of the
	// bucket's stream, then the create.
	served := []string{"$JS.API.STREAM.INFO." + catchuptest.ContextRecordsStream, servedKeySubject}
	if subjects := proxy.TakeSubjects(t); !slices.Equal(subjects, served) {
		t.Fatalf("the idle pinned client published on %v, want only its store of served %v and no stream-subject read", subjects, served)
	}

	proxy.Cut()
	health := waitPinnedUnavailable(t, service)
	requireHealthAnswers(t, service, health, http.StatusOK, http.StatusOK)
	if _, err := original.StreamStatus(testwait.Context(t), "KV_"+native.ContextRecordsBucket, ""); !errors.Is(err, bus.ErrConnectionEnded) {
		t.Fatalf("the old pinned client after the cut answered %v, want ErrConnectionEnded", err)
	}

	proxy.Restore()
	replacement := testwait.Until(t, "the replacement pinned connection", func() (*bus.Client, bool) {
		client, err := catchup.PinnedForTest(service)
		return client, err == nil && client != original
	})
	requireHealthAnswers(t, service, listenerwire.Health{Status: listenerwire.HealthHealthy}, http.StatusOK, http.StatusOK)
	if replacement == nil || replacement == original {
		t.Fatalf("replacement pinned client %p, original %p", replacement, original)
	}
	if got := proxy.Relayed(); got != 2 {
		t.Fatalf("restoring the pinned link relayed %d connections, want exactly 2", got)
	}
	if _, err := replacement.StreamStatus(testwait.Context(t), "KV_"+native.ContextRecordsBucket, ""); err != nil {
		t.Fatalf("the replacement cannot read as the storage identity: %v", err)
	}
	if original.Connected() {
		t.Fatal("the old pinned client reconnected after restore")
	}
	if _, err := original.StreamStatus(testwait.Context(t), "KV_"+native.ContextRecordsBucket, ""); !errors.Is(err, bus.ErrConnectionEnded) {
		t.Fatalf("the old pinned client after restore answered %v, want ErrConnectionEnded", err)
	}
	if got := proxy.Relayed(); got != 2 {
		t.Fatalf("calling the old client relayed another connection: %d, want 2", got)
	}

	if err := service.Stop(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	requirePinnedWatcherEnded(t, service)
	if replacement.Connected() {
		t.Fatal("Stop left the latest pinned client connected")
	}
	if _, err := replacement.StreamStatus(testwait.Context(t), "KV_"+native.ContextRecordsBucket, ""); !errors.Is(err, bus.ErrConnectionEnded) {
		t.Fatalf("the latest pinned client after Stop answered %v, want ErrConnectionEnded", err)
	}
	proxy.Cut()
	proxy.Restore()
	if got := proxy.Relayed(); got != 2 {
		t.Fatalf("the joined watcher or stopped client dialled after restore: relayed %d, want 2", got)
	}
}

func TestTheServiceStaysStartingUntilItsPinnedConnectionExists(t *testing.T) {
	service, proxy, logs := newPinnedLifecycleService(t)
	proxy.Cut()
	started := make(chan error, 1)
	go func() { started <- service.Start(testwait.Context(t)) }()
	health := testwait.Until(t, "startup to wait for the pinned connection", func() (listenerwire.Health, bool) {
		health := service.Health()
		return health, health.Status != listenerwire.HealthStarting || health.Error == "waiting for the pinned connection to NATS"
	})
	if health.Status != listenerwire.HealthStarting {
		t.Fatalf("startup with the pinned link cut reports %+v, want starting", health)
	}
	requireHealthAnswers(t, service, health, http.StatusOK, http.StatusServiceUnavailable)
	if client, err := catchup.PinnedForTest(service); client != nil || catchup.PinnedRefusalCodeForTest(err) != listenerwire.CatchupRefusalUnavailable {
		t.Fatalf("startup has pinned client %p, error %v, want unavailable", client, err)
	}
	testwait.Until(t, "a foreground pinned dial to fail while startup keeps waiting", func() (int, bool) {
		records := logs.Records()
		for _, record := range records {
			if record.Message == "catch-up waits for the pinned connection to NATS" {
				return len(records), true
			}
		}
		return len(records), false
	})
	proxy.Restore()
	if err := testwait.Receive(t, "startup after the pinned link is restored", started); err != nil {
		t.Fatal(err)
	}
	if got := proxy.Relayed(); got != 1 {
		t.Fatalf("startup relayed %d pinned connections, want 1", got)
	}
	if health := service.Health(); health.Status != listenerwire.HealthHealthy {
		t.Fatalf("startup after restore reports %+v, want healthy", health)
	}
}

func TestStopJoinsThePinnedWatcherWhileItsConnectionIsUnavailable(t *testing.T) {
	service, proxy, _ := newPinnedLifecycleService(t)
	if err := service.Start(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	proxy.Cut()
	waitPinnedUnavailable(t, service)
	if err := service.Stop(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	requirePinnedWatcherEnded(t, service)
	before := proxy.Relayed()
	proxy.Restore()
	if client, err := catchup.PinnedForTest(service); client != nil || catchup.PinnedRefusalCodeForTest(err) != listenerwire.CatchupRefusalUnavailable {
		t.Fatalf("Stop left pinned client %p, error %v, want unavailable", client, err)
	}
	if got := proxy.Relayed(); got != before {
		t.Fatalf("the joined watcher dialled after restore: relayed %d, want %d", got, before)
	}
}

func TestStopBoundsThePinnedWatcherJoinAndClosesALateDial(t *testing.T) {
	service, proxy, _ := newPinnedLifecycleService(t)
	proxy.Freeze()
	defer proxy.Restore()
	started := make(chan error, 1)
	go func() { started <- service.Start(testwait.Context(t)) }()
	testwait.Until(t, "the foreground pinned handshake to reach the frozen proxy", func() (int, bool) {
		relayed := proxy.Relayed()
		return relayed, relayed > 0
	})
	stopCtx, cancel := context.WithCancel(testwait.Context(t))
	cancel()
	if err := service.Stop(stopCtx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Stop with an ended context answered %v, want context.Canceled", err)
	}
	if err := testwait.Receive(t, "Start to end before the frozen dial answers", started); !errors.Is(err, context.Canceled) {
		t.Fatalf("Start after Stop answered %v, want context.Canceled", err)
	}
	proxy.Restore()
	testwait.Receive(t, "the watcher to close the connection dialled after Stop", catchup.PinnedWatcherForTest(service))
	if client := catchup.PinnedClientForTest(service); client != nil {
		t.Fatalf("a dial that finished after Stop installed client %p", client)
	}
}

func newPinnedLifecycleService(t *testing.T) (*catchup.Service, *testnats.Proxy, *logtest.Recorder) {
	t.Helper()
	cluster := testnats.StartCatchupCluster(t, testnats.CatchupClusterConfig{ResponseThreshold: responseThreshold})
	catchuptest.CreateStores(t, cluster)
	proxy := testnats.StartProxy(t, cluster.Servers[0].URL(), testnats.ProxyRecordSubjects())
	logs := &logtest.Recorder{}
	service := catchuptest.NewWith(t, cluster, func(config *catchup.Config) {
		config.Logger = slog.New(logs)
		catchup.SetHooks(config, catchup.Hooks{PinnedURLs: []string{proxy.URL()}})
	})
	return service, proxy, logs
}

// pinnedTokenRig is a started replica whose pinned connection reaches member 0 of cluster through
// proxy, with hooks beside the proxy's, logging to logs.
type pinnedTokenRig struct {
	cluster *testnats.CatchupCluster
	proxy   *testnats.Proxy
	service *catchup.Service
	logs    *logtest.Recorder
}

func startPinnedTokenRig(t *testing.T, config testnats.CatchupClusterConfig, hooks catchup.Hooks) pinnedTokenRig {
	t.Helper()
	config.ResponseThreshold = responseThreshold
	cluster := testnats.StartCatchupCluster(t, config)
	catchuptest.CreateStores(t, cluster)
	proxy := testnats.StartProxy(t, cluster.Servers[0].URL(), testnats.ProxyRecordSubjects())
	hooks.PinnedURLs = []string{proxy.URL()}
	logs := &logtest.Recorder{}
	service := catchuptest.StartWith(t, cluster, func(c *catchup.Config) {
		c.Logger = slog.New(logs)
		catchup.SetHooks(c, hooks)
	})
	return pinnedTokenRig{cluster: cluster, proxy: proxy, service: service, logs: logs}
}

// pinnedName is the start of the name each pinned connection gives the server.
const pinnedName = catchup.ServiceName + "-pinned"

// liveToken is the token the rig's token file holds now.
func (r pinnedTokenRig) liveToken(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(r.cluster.TokenFile())
	if err != nil {
		t.Fatalf("read the cluster's token: %v", err)
	}
	return strings.TrimSpace(string(raw))
}

// firstPinnedClosed is member 0's record of the first pinned connection the replica made, once
// the member holds it closed.
func (r pinnedTokenRig) firstPinnedClosed(t *testing.T) *natsserver.ConnInfo {
	t.Helper()
	return testwait.Until(t, "member 0 to hold the first pinned connection closed", func() (*natsserver.ConnInfo, bool) {
		var first *natsserver.ConnInfo
		for _, conn := range r.cluster.Servers[0].Connections(t) {
			if strings.HasPrefix(conn.Name, pinnedName) && (first == nil || conn.Cid < first.Cid) {
				first = conn
			}
		}
		return first, first != nil && first.Stop != nil
	})
}

// replaced waits for the replica's pinned client to stand on a second relayed connection, and
// returns it.
func (r pinnedTokenRig) replaced(t *testing.T) *bus.Client {
	t.Helper()
	return testwait.Until(t, "a second pinned connection to stand", func() (*bus.Client, bool) {
		client, err := catchup.PinnedForTest(r.service)
		return client, r.proxy.Relayed() >= 2 && err == nil && client.Connected()
	})
}

// pinnedDials yields each request of a pinned dial that the callout reads from now on, until the
// test ends.
func (r pinnedTokenRig) pinnedDials(t *testing.T) <-chan testnats.CatchupCalloutRequest {
	t.Helper()
	requests := r.cluster.Callout().Watch()
	dials := make(chan testnats.CatchupCalloutRequest, 8)
	go func() {
		for {
			select {
			case request := <-requests:
				if strings.HasPrefix(request.Name, pinnedName) {
					select {
					case dials <- request:
					default:
					}
				}
			case <-t.Context().Done():
				return
			}
		}
	}()
	return dials
}

// pinnedEnded waits for client, a pinned client of the replica's, to end.
func pinnedEnded(t *testing.T, client *bus.Client) time.Time {
	t.Helper()
	return testwait.Until(t, "the first pinned connection to end", func() (time.Time, bool) {
		return time.Now(), !client.Connected()
	})
}

// The replica ends its pinned connection natscred.ServiceRenewBefore before the token it
// presented lapses (here Hooks.PinnedRenewBefore, a minute, of a token of three minutes), before
// the server would end it at that expiry, so member 0 records the connection closed by its client
// and not as an authentication expiry. The token file holds a later token by then, as the kubelet
// rewrites a projected token at 80% of its life, so one new pinned dial follows that end.
func TestThePinnedConnectionEndsBeforeItsTokenLapsesThenDialsItsReplacement(t *testing.T) {
	r := startPinnedTokenRig(t, testnats.CatchupClusterConfig{TokenLife: 3 * time.Minute}, catchup.Hooks{PinnedRenewBefore: time.Minute})
	expiry, err := natscred.Expiry(r.liveToken(t))
	if err != nil {
		t.Fatalf("read the cluster's token's expiry: %v", err)
	}
	original, err := catchup.PinnedForTest(r.service)
	if err != nil {
		t.Fatalf("the started replica has no pinned client: %v", err)
	}
	r.cluster.RenewToken(t)
	if endedAt := pinnedEnded(t, original); !endedAt.Before(expiry) {
		t.Fatalf("the first pinned connection ended at %s, not before its token's expiry %s", endedAt.Format(time.RFC3339Nano), expiry.Format(time.RFC3339Nano))
	}
	if closed := r.firstPinnedClosed(t); closed.Reason != natsserver.ClientClosed.String() {
		t.Fatalf("member 0 records the first pinned connection closed for %q, want %q: its replica ended it before its token lapsed", closed.Reason, natsserver.ClientClosed.String())
	}
	if replacement := r.replaced(t); replacement == original || r.proxy.Relayed() != 2 {
		t.Fatalf("after the first pinned connection ended the replica stands on client %p (the first was %p), over %d relayed connections; want one new dial", replacement, original, r.proxy.Relayed())
	}
}

// After the replica ends its pinned connection before the token it presented lapses, it dials no
// replacement while the token file still holds that token, as it does until the kubelet rewrites
// the file: a connection made with that token could not end before the token lapses. The pin
// refuses as unavailable, and readiness is degraded, while the replica waits.
func TestAPinnedConnectionIsNotDialedAgainWithTheTokenItEndedBefore(t *testing.T) {
	r := startPinnedTokenRig(t, testnats.CatchupClusterConfig{TokenLife: 90 * time.Second}, catchup.Hooks{PinnedRenewBefore: time.Minute})
	original, err := catchup.PinnedForTest(r.service)
	if err != nil {
		t.Fatalf("the started replica has no pinned client: %v", err)
	}
	dials := r.pinnedDials(t)
	pinnedEnded(t, original)
	testwait.Quiet(t, "a pinned dial while the token file holds the token the ended connection presented", dials, 3*time.Second,
		"the replica reads the token file again every second (storeRetryWait), and a replica that dials with whatever token the file holds dials at once; nothing records a dial the replica decided against")
	waitPinnedUnavailable(t, r.service)
	if relayed := r.proxy.Relayed(); relayed != 1 {
		t.Fatalf("while the token file holds the ended connection's token the replica made %d pinned connections, want its first alone", relayed)
	}
}

// lateRewriteBound is how soon after the token file takes a later token the replica that waits
// for one dials its pinned connection with it: it reads the file every second (storeRetryWait),
// and the rest of the bound is room for a loaded machine.
const lateRewriteBound = 10 * time.Second

// Where the kubelet rewrites the token file late, after the replica ended its pinned connection
// and read the file holding the ended connection's token, the replica reads the later token
// within lateRewriteBound and dials one replacement with it, and stands on that connection. The
// test rewrites the file once the replica has logged that it waits for a later token, which is
// the replica's own record of that read.
func TestAPinnedConnectionEndedBeforeALateTokenRewriteIsReplacedWithTheLaterToken(t *testing.T) {
	r := startPinnedTokenRig(t, testnats.CatchupClusterConfig{TokenLife: 90 * time.Second}, catchup.Hooks{PinnedRenewBefore: time.Minute})
	original, err := catchup.PinnedForTest(r.service)
	if err != nil {
		t.Fatalf("the started replica has no pinned client: %v", err)
	}
	pinnedEnded(t, original)
	waits := testwait.Until(t, "the replica to log that it waits for a later token, or a second pinned connection", func() (bool, bool) {
		if r.proxy.Relayed() > 1 {
			return false, true
		}
		for _, record := range r.logs.Records() {
			if record.Message != "catch-up waits for the pinned connection to NATS" {
				continue
			}
			found := false
			record.Attrs(func(attr slog.Attr) bool {
				found = attr.Key == "error" && strings.Contains(attr.Value.String(), "later token")
				return !found
			})
			if found {
				return true, true
			}
		}
		return false, false
	})
	if !waits {
		t.Fatalf("after the first pinned connection ended the replica dialed it again over %d relayed connections before the token file took a later token, want it waiting for one", r.proxy.Relayed())
	}
	rewrote := time.Now()
	r.cluster.RenewToken(t)
	later := r.liveToken(t)
	dial := testwait.Until(t, "a pinned dial presenting the later token, or the end of lateRewriteBound", func() (*testnats.CatchupCalloutRequest, bool) {
		for _, request := range r.cluster.Callout().Requests() {
			if strings.HasPrefix(request.Name, pinnedName) && request.Token == later && request.Admitted {
				return &request, true
			}
		}
		return nil, time.Since(rewrote) > lateRewriteBound
	})
	if dial == nil {
		t.Fatalf("no pinned dial presented the token the file took after the first pinned connection ended within %s of the rewrite, want one: the replica reads the file again every second", lateRewriteBound)
	}
	if replacement := r.replaced(t); replacement == original || r.proxy.Relayed() != 2 {
		t.Fatalf("after the late rewrite the replica stands on client %p (the first was %p), over %d relayed connections; want one new dial", replacement, original, r.proxy.Relayed())
	}
}

// The pinned connection runs no token keeper: once the token file holds a later token, the
// storage and the answering connections' keepers present it on reconnects in place, while the
// pinned client stays on the connection it made, and no dial of it presents the later token.
// The token lives five minutes, under natscred.ServiceRenewBefore, so a keeper moves to the
// later token as soon as it can read it; the pinned connection's own lead is a minute, which
// leaves its end four minutes off.
func TestThePinnedConnectionRunsNoTokenKeeper(t *testing.T) {
	r := startPinnedTokenRig(t, testnats.CatchupClusterConfig{TokenLife: 5 * time.Minute}, catchup.Hooks{PinnedRenewBefore: time.Minute})
	original, err := catchup.PinnedForTest(r.service)
	if err != nil {
		t.Fatalf("the started replica has no pinned client: %v", err)
	}
	pinnedDials := r.pinnedDials(t)
	r.cluster.RenewToken(t)
	later := r.liveToken(t)
	testwait.Until(t, "the storage and the answering connections to present the later token", func() ([]string, bool) {
		var kept []string
		for _, request := range r.cluster.Callout().Requests() {
			if request.Token == later && request.Admitted && !slices.Contains(kept, request.User) {
				kept = append(kept, request.User)
			}
		}
		return kept, slices.Contains(kept, natscred.CatchupStoreUser) && slices.Contains(kept, natscred.CatchupAnswerUser)
	})
	testwait.Quiet(t, "a dial of the pinned connection once the token file took a later token", pinnedDials, 3*time.Second,
		"a keeper asks its reader for a later token every second (natscred's servicePoll), so one on the pinned connection would present it within a second of the others; nothing records a keeper that never ran")
	if client, err := catchup.PinnedForTest(r.service); err != nil || client != original || !original.Connected() || r.proxy.Relayed() != 1 {
		t.Errorf("after the token file took a later token the pinned client is %p (%v), the first %p connected %t, over %d relayed connections; want the first, on its one connection", client, err, original, original.Connected(), r.proxy.Relayed())
	}
}

// A hub reload that changes what the auth callout decides on, here one more static user, closes
// every connection the callout admitted on that member, the pinned connection among them: member
// 0 records the first pinned connection closed, and the replica dials one replacement, a client
// of its own and not the first one reconnected in place.
func TestAHubReloadThatClosesThePinnedConnectionDialsOneReplacement(t *testing.T) {
	r := startPinnedTokenRig(t, testnats.CatchupClusterConfig{}, catchup.Hooks{})
	original, err := catchup.PinnedForTest(r.service)
	if err != nil {
		t.Fatalf("the started replica has no pinned client: %v", err)
	}
	if err := r.cluster.ReloadCallout(t, 0); err != nil {
		t.Fatalf("reload member 0 with one more static user: %v", err)
	}
	r.firstPinnedClosed(t)
	if replacement := r.replaced(t); replacement == original || r.proxy.Relayed() != 2 {
		t.Errorf("after the reload closed the first pinned connection the replica stands on client %p (the first was %p), over %d relayed connections; want one new client of its own dial", replacement, original, r.proxy.Relayed())
	}
}

// waitPinnedUnavailable waits until service has no standing pinned client, so a request that needs
// one answers unavailable, and answers its health then: healthy, since a closed pinned connection
// leaves readiness as it leaves the hub check, until its new dial.
func waitPinnedUnavailable(t *testing.T, service *catchup.Service) listenerwire.Health {
	t.Helper()
	return testwait.Until(t, "the service to have no standing pinned client", func() (listenerwire.Health, bool) {
		health := service.Health()
		client, err := catchup.PinnedForTest(service)
		return health, health.Status == listenerwire.HealthHealthy && client == nil && catchup.PinnedRefusalCodeForTest(err) == listenerwire.CatchupRefusalUnavailable
	})
}

func requirePinnedWatcherEnded(t *testing.T, service *catchup.Service) {
	t.Helper()
	select {
	case <-catchup.PinnedWatcherForTest(service):
	default:
		t.Fatal("Stop returned before the pinned watcher ended")
	}
}
