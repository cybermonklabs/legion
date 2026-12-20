//go:build natslive

package catchup_test

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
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
	if subjects := proxy.TakeSubjects(t); len(subjects) != 0 {
		t.Fatalf("the idle pinned client published on %v, want no stream-subject read", subjects)
	}

	proxy.Cut()
	health := waitPinnedUnavailable(t, service)
	requireHealthAnswers(t, service, health, http.StatusOK, http.StatusServiceUnavailable)
	if _, err := original.StreamStatus(testwait.Context(t), "KV_"+native.ContextRecordsBucket, ""); !errors.Is(err, bus.ErrConnectionEnded) {
		t.Fatalf("the old pinned client after the cut answered %v, want ErrConnectionEnded", err)
	}

	proxy.Restore()
	health = testwait.Until(t, "the replacement pinned connection to restore readiness", func() (listenerwire.Health, bool) {
		health := service.Health()
		return health, health.Status == listenerwire.HealthHealthy
	})
	requireHealthAnswers(t, service, health, http.StatusOK, http.StatusOK)
	replacement, err := catchup.PinnedForTest(service)
	if err != nil || replacement == nil || replacement == original {
		t.Fatalf("replacement pinned client %p, original %p, error %v", replacement, original, err)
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

func waitPinnedUnavailable(t *testing.T, service *catchup.Service) listenerwire.Health {
	t.Helper()
	return testwait.Until(t, "the service to have no standing pinned client and degraded readiness", func() (listenerwire.Health, bool) {
		health := service.Health()
		client, err := catchup.PinnedForTest(service)
		return health, health.Status == listenerwire.HealthDegraded && health.Error == "the pinned connection to NATS is not connected" && client == nil && catchup.PinnedRefusalCodeForTest(err) == listenerwire.CatchupRefusalUnavailable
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
