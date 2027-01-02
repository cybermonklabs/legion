package main

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/listener/parttest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAStopEndsASelfHealthRebuildWhoseReadIsUnanswered(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	proxy := testnats.StartProxy(t, uri)
	client, err := bus.ConnectOwningStream([]string{proxy.URL()}, parttest.ClientOptions(t, bus.WithReplicas(1))...)
	if err != nil {
		t.Fatalf("connect the listener's bus through the proxy: %v", err)
	}
	t.Cleanup(client.Close)
	ci, storeConn := openCIStoreOnItsOwnConnection(t, uri)
	caches := listenerCaches(ci, nil)
	storeConn.Close()
	testwait.Eventually(t, "the CI watcher to end once its connection closed", func() bool { return ci.WatchErr() != nil })
	withheld := proxy.Withhold("$JS.API.STREAM.INFO.KV_"+bus.CIStateBucket, "")

	var logs logtest.Buffer
	logger := logging.NewWithWriter("test", &logs)
	clk := clocktest.New(time.Now())
	monitor, stopMonitor := context.WithCancel(context.Background())
	t.Cleanup(stopMonitor)
	monitorDone := make(chan struct{})
	go func() {
		defer close(monitorDone)
		runSelfHealthMonitor(monitor, clk, logger,
			func() error { return checkSelfHealth(caches, noReread) },
			func(err error) bool { return isUnrecoverableSelfHealthFailure(err, client, caches) },
			client.Connected,
			func() error { return rewatchListenerKVWatchers(monitor, client.Connection(), caches) },
			func() { t.Error("the monitor ended the listener at its first rebuild") },
			monitorTestInterval, 3)
	}()
	clk.Set(clk.AwaitArmed(t, "the monitor to wait for its first tick", 1)[0])
	testwait.Receive(t, "the rebuild's read of the CI bucket to be kept from the server", withheld.Held())

	stopListener(logger, listenerParts{server: &http.Server{}, client: client, caches: caches, stopMonitor: stopMonitor, monitorDone: monitorDone})
	logged := logs.String()
	if !strings.Contains(logged, "self-health probe failed") || !strings.Contains(logged, "envoy-listener shutdown complete") {
		t.Fatalf("the stop during the rebuild did not log the failed probe and its own end:\n%s", logged)
	}
	for _, line := range []string{"self-health monitor still running at shutdown", "self-health rebuild", `"level":"ERROR"`} {
		if strings.Contains(logged, line) {
			t.Fatalf("the stop during the rebuild logged %q:\n%s", line, logged)
		}
	}
}
