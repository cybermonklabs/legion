package sandbox

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/metrics"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

func sessionMetric(t *testing.T, r *metrics.Registry, side string, n string) {
	t.Helper()
	w := httptest.NewRecorder()
	r.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	want := `legion_session_connections{project="TEST",side="` + side + `"} ` + n
	if !strings.Contains(w.Body.String(), want) { t.Fatalf("missing %q in scrape:\n%s", want, w.Body.String()) }
}

func TestLauncherStateMetricsReachRegistry(t *testing.T) {
	t.Parallel()
	r := metrics.New("TEST", metrics.BuildInfo{}, metrics.Sets{})
	d := testLaunchers()
	d.setMetrics(r)
	s := d.accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "pod", LauncherID: "one"})
	w, _ := serveLauncherPipe(t, s)
	sendFrame(t, w, shimwire.LauncherState{Sessions: &shimwire.LauncherSessions{Agent: 3, Launcher: 2}})
	<-s.ready
	// An older launcher has no sessions field and adds nothing to the new one's reading.
	old := d.accept(controllerToken, "", time.Time{}, shimwire.LauncherHello{PodUID: "other", LauncherID: "old"})
	oldWriter, _ := serveLauncherPipe(t, old)
	sendFrame(t, oldWriter, shimwire.LauncherState{})
	<-old.ready
	sessionMetric(t, r, "agent", "3")
	sessionMetric(t, r, "launcher", "2")
	second := d.accept("another-token", testTree, time.Time{}, shimwire.LauncherHello{PodUID: "third", LauncherID: "two"})
	secondWriter, _ := serveLauncherPipe(t, second)
	sendFrame(t, secondWriter, shimwire.LauncherState{Sessions: &shimwire.LauncherSessions{Agent: 4, Launcher: 1}})
	<-second.ready
	sessionMetric(t, r, "agent", "7")
	sessionMetric(t, r, "launcher", "3")
	second.close()
	sessionMetric(t, r, "agent", "3")
	sessionMetric(t, r, "launcher", "2")
}

func TestLauncherMetricsSurviveReconnectWithoutDoubleCount(t *testing.T) {
	t.Parallel()
	r := metrics.New("TEST", metrics.BuildInfo{}, metrics.Sets{})
	d := testLaunchers(); d.setMetrics(r)
	old := d.accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "pod", LauncherID: "one"})
	w, _ := serveLauncherPipe(t, old)
	sendFrame(t, w, shimwire.LauncherState{Sessions: &shimwire.LauncherSessions{Agent: 3, Launcher: 2}})
	<-old.ready
	next := d.accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "pod", LauncherID: "one"})
	sessionMetric(t, r, "agent", "3")
	w2, _ := serveLauncherPipe(t, next)
	sendFrame(t, w2, shimwire.LauncherState{Sessions: &shimwire.LauncherSessions{Agent: 3, Launcher: 2}})
	<-next.ready
	sessionMetric(t, r, "agent", "3")
	scrape := httptest.NewRecorder()
	r.Handler().ServeHTTP(scrape, httptest.NewRequest("GET", "/metrics", nil))
	if !strings.Contains(scrape.Body.String(), `legion_worker_stream_reconnects_total{kind="launcher",project="TEST"} 1`) {
		t.Fatalf("same-pod replacement was not counted: %s", scrape.Body.String())
	}
}

func TestLauncherMetricsDisappearWithReplacedPod(t *testing.T) {
	t.Parallel()
	r := metrics.New("TEST", metrics.BuildInfo{}, metrics.Sets{})
	d := testLaunchers(); d.setMetrics(r)
	old := d.accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "old", LauncherID: "one"})
	w, _ := serveLauncherPipe(t, old)
	sendFrame(t, w, shimwire.LauncherState{Sessions: &shimwire.LauncherSessions{Agent: 3, Launcher: 2}})
	<-old.ready
	next := d.accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "new", LauncherID: "two"})
	sessionMetric(t, r, "agent", "0")
	sessionMetric(t, r, "launcher", "0")
	next.close()
}
