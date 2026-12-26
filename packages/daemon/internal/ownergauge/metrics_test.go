package ownergauge

import (
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestTheGaugesAreSilentOutsideTheActorsRuntime(t *testing.T) {
	g := New(false, "test", "test-daemon")
	if g != nil {
		t.Fatal("non-actor runtime enabled owner metrics")
	}
	Ran("resume")
	r := httptest.NewRecorder()
	g.ServeHTTP(r, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if r.Code != http.StatusNotFound || strings.Contains(r.Body.String(), "owner_") {
		t.Fatalf("non-actor scrape: HTTP %d, %q", r.Code, r.Body.String())
	}
}

func TestTheListenerServesOnlyMetrics(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	g := New(true, "test", "test-daemon")
	t.Cleanup(g.Serve(listener, slog.New(slog.DiscardHandler)))
	client := &http.Client{Timeout: time.Second}
	scrape := func(path string, code int) string {
		t.Helper()
		resp, err := client.Get("http://" + listener.Addr().String() + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != code {
			t.Fatalf("GET %s: HTTP %d, %q, %v", path, resp.StatusCode, body, err)
		}
		return string(body)
	}
	before := scrape("/metrics", http.StatusOK)
	if strings.Contains(before, "owner_loop_last_run_timestamp_seconds{") || strings.Contains(before, "owner_outbox_oldest_overdue_seconds{") {
		t.Fatalf("scrape reported a loop before it ran: %s", before)
	}
	if !strings.Contains(before, "legion_outbox_overdue_age_read_failures_total{owner=\"legion-test\",deployment=\"test-daemon\"} 0\n") {
		t.Fatalf("scrape did not report zero read failures at startup: %s", before)
	}
	Ran("resume")
	Ran("timer")
	Ran("outbox")
	if body := scrape("/metrics", http.StatusOK); strings.Contains(body, `loop="outbox"`) || strings.Contains(body, "owner_outbox_oldest_overdue_seconds{") {
		t.Fatalf("loop timestamp call published an outbox sample before the first successful sweep: %s", body)
	}
	ran := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	g.OutboxRan(ran, 240)
	body := scrape("/metrics", http.StatusOK)
	for _, sample := range []string{
		`owner_loop_last_run_timestamp_seconds{owner="legion-test",loop="resume",deployment="test-daemon"} `,
		`owner_loop_last_run_timestamp_seconds{owner="legion-test",loop="timer",deployment="test-daemon"} `,
		fmt.Sprintf("owner_loop_last_run_timestamp_seconds{owner=%q,loop=%q,deployment=%q} %d\n", "legion-test", "outbox", "test-daemon", ran.Unix()),
		"owner_outbox_oldest_overdue_seconds{owner=\"legion-test\",deployment=\"test-daemon\"} 240\n",
	} {
		if !strings.Contains(body, sample) {
			t.Fatalf("scrape omitted %q: %s", sample, body)
		}
	}
	scrape("/healthz", http.StatusNotFound)
	scrape("/metrics/", http.StatusNotFound)
}
