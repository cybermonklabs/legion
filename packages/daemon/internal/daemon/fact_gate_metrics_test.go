package daemon

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/githubrate"

	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestFactGateMetricsScrapeSeparatesWaitHoldAndRelease(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pool := &store.Pool{}
		listener := &gitHubQuotaListener{}
		listener.observe(githubrate.NewCounter(), pool)
		scrape := func(want ...string) {
			t.Helper()
			response := httptest.NewRecorder()
			listener.server.Handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/metrics", nil))
			if response.Code != http.StatusOK {
				t.Fatalf("metrics returned HTTP %d", response.Code)
			}
			metrics := "\n" + response.Body.String()
			for _, line := range want {
				if !strings.Contains(metrics, "\n"+line+"\n") {
					t.Errorf("metrics missing %q", line)
				}
			}
		}

		release, err := pool.FactGate(store.WithFactGateSource(t.Context(), "github"), true)
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		time.Sleep(time.Second)

		type takeResult struct {
			release func()
			err     error
		}
		acquire := func(ctx context.Context) <-chan takeResult {
			done := make(chan takeResult, 1)
			go func() {
				release, err := pool.FactGate(ctx, false)
				done <- takeResult{release, err}
			}()
			return done
		}
		cancelled, cancel := context.WithCancel(t.Context())
		defer cancel()
		cancelledWaiter := acquire(cancelled)
		queuedWaiter := acquire(store.WithFactGateSource(t.Context(), "wake"))
		synctest.Wait()
		if n := pool.FactGateWaiting(); n != 2 {
			t.Fatalf("queued waiters = %d, want 2", n)
		}
		scrape("legion_fact_gate_waiters 2")

		time.Sleep(2 * time.Second)
		cancel()
		if refused := <-cancelledWaiter; !errors.Is(refused.err, context.Canceled) || refused.release != nil {
			t.Fatalf("queued cancellation returned %+v", refused)
		}
		scrape("legion_fact_gate_waiters 1", `legion_fact_gate_wait_seconds_sum{mode="shared",outcome="cancelled",source="other"} 2`)

		time.Sleep(time.Second)
		release()
		release()
		admitted := <-queuedWaiter
		if admitted.err != nil {
			t.Fatal(admitted.err)
		}
		time.Sleep(5 * time.Second)
		admitted.release()
		scrape(
			"legion_fact_gate_waiters 0",
			`legion_fact_gate_wait_seconds_sum{mode="shared",outcome="admitted",source="wake"} 3`,
			`legion_fact_gate_wait_seconds_count{mode="shared",outcome="cancelled",source="other"} 1`,
			`legion_fact_gate_hold_seconds_sum{mode="exclusive",source="github"} 4`,
			`legion_fact_gate_hold_seconds_sum{mode="shared",source="wake"} 5`,
			`legion_fact_gate_hold_seconds_count{mode="shared",source="wake"} 1`,
			`legion_fact_gate_release_seconds_count{mode="exclusive",source="github"} 1`,
			`legion_fact_gate_release_seconds_count{mode="shared",source="wake"} 1`,
		)
	})
}

func TestFactGateMetricsScrapeRecordsReleaseTime(t *testing.T) {
	pool := &store.Pool{}
	listener := &gitHubQuotaListener{}
	listener.observe(githubrate.NewCounter(), pool)
	server := httptest.NewServer(listener.server.Handler)
	defer server.Close()

	release, err := pool.FactGate(t.Context(), true)
	if err != nil {
		t.Fatal(err)
	}
	release()
	response, err := server.Client().Get(server.URL + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("metrics returned HTTP %d", response.StatusCode)
	}
	const prefix = `legion_fact_gate_release_seconds_sum{mode="exclusive",source="other"} `
	for line := range strings.Lines(string(body)) {
		value, found := strings.CutPrefix(line, prefix)
		if !found {
			continue
		}
		seconds, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
		if err != nil || !(seconds > 0) {
			t.Fatalf("release duration = %q, want positive seconds", value)
		}
		return
	}
	t.Fatal("metrics are missing the release duration sum")
}
