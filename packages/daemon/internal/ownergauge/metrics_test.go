package ownergauge

import (
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestTheGaugesAreSilentOutsideTheActorsRuntime(t *testing.T) {
	g := New(false, "test", "test-daemon")
	if g != nil {
		t.Fatal("non-actor runtime enabled owner metrics")
	}
	RanResume()
	r := httptest.NewRecorder()
	g.ServeHTTP(r, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if r.Code != http.StatusNotFound || strings.Contains(r.Body.String(), "owner_") {
		t.Fatalf("non-actor scrape: HTTP %d, %q", r.Code, r.Body.String())
	}
}

// samples keys each scraped sample by its name and its labels in name order, so an assertion
// holds whatever order the handler writes them in.
func samples(t *testing.T, body string) map[string]float64 {
	t.Helper()
	read := map[string]float64{}
	for line := range strings.Lines(body) {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		head, number, split := strings.Cut(line, " ")
		name, labelled, braced := strings.Cut(head, "{")
		if !split || !braced || !strings.HasSuffix(labelled, "}") {
			t.Fatalf("unreadable sample %q in %q", line, body)
		}
		labels := map[string]string{}
		for _, pair := range strings.Split(strings.TrimSuffix(labelled, "}"), ",") {
			label, quoted, named := strings.Cut(pair, "=")
			value, err := strconv.Unquote(quoted)
			if !named || err != nil {
				t.Fatalf("unreadable label %q in %q", pair, line)
			}
			labels[label] = value
		}
		pairs := make([]string, 0, len(labels))
		for _, label := range slices.Sorted(maps.Keys(labels)) {
			pairs = append(pairs, label+"="+strconv.Quote(labels[label]))
		}
		value, err := strconv.ParseFloat(number, 64)
		if err != nil {
			t.Fatalf("unreadable value in %q: %v", line, err)
		}
		key := name + "{" + strings.Join(pairs, ",") + "}"
		if _, repeated := read[key]; repeated {
			t.Fatalf("the scrape carries %s twice: %s", key, body)
		}
		read[key] = value
	}
	return read
}

// The sample names and label values are the external contract, so the test writes them out rather
// than reading the constants the handler prints.
func loopSample(loop string) string {
	return `owner_loop_last_run_timestamp_seconds{deployment="test-daemon",loop="` + loop + `",owner="legion-test"}`
}

const (
	failuresSample = `legion_outbox_overdue_age_read_failures_total{deployment="test-daemon",owner="legion-test"}`
	ageSample      = `owner_outbox_oldest_overdue_seconds{deployment="test-daemon",owner="legion-test"}`
)

func TestTheListenerServesOnlyMetrics(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	g := New(true, "test", "test-daemon")
	loopClock := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	g.clock = func() time.Time { return loopClock }
	t.Cleanup(g.Serve(listener, slog.New(slog.DiscardHandler)))
	client := &http.Client{Timeout: time.Second}
	scrape := func(path string, code int) map[string]float64 {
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
		if code != http.StatusOK {
			return nil
		}
		return samples(t, string(body))
	}
	assertSamples := func(what string, scraped map[string]float64, want map[string]float64) {
		t.Helper()
		if got := slices.Sorted(maps.Keys(scraped)); !slices.Equal(got, slices.Sorted(maps.Keys(want))) {
			t.Fatalf("%s carries %v, want %v", what, got, slices.Sorted(maps.Keys(want)))
		}
		for key, value := range want {
			if scraped[key] != value {
				t.Errorf("%s reports %s = %g, want %g", what, key, scraped[key], value)
			}
		}
	}

	assertSamples("a scrape before any pass", scrape("/metrics", http.StatusOK), map[string]float64{failuresSample: 0})

	RanResume()
	RanTimer()
	assertSamples("a scrape before the first sweep", scrape("/metrics", http.StatusOK), map[string]float64{
		failuresSample:       0,
		loopSample("resume"): float64(loopClock.Unix()),
		loopSample("timer"):  float64(loopClock.Unix()),
	})

	swept := loopClock.Add(time.Minute)
	g.OutboxRan(swept, 240)
	assertSamples("a scrape after the first sweep", scrape("/metrics", http.StatusOK), map[string]float64{
		failuresSample:       0,
		ageSample:            240,
		loopSample("resume"): float64(loopClock.Unix()),
		loopSample("timer"):  float64(loopClock.Unix()),
		loopSample("outbox"): float64(swept.Unix()),
	})

	loopClock = loopClock.Add(2 * time.Minute)
	RanResume()
	RanTimer()
	assertSamples("a scrape after a second pass of each loop", scrape("/metrics", http.StatusOK), map[string]float64{
		failuresSample:       0,
		ageSample:            240,
		loopSample("resume"): float64(loopClock.Unix()),
		loopSample("timer"):  float64(loopClock.Unix()),
		loopSample("outbox"): float64(swept.Unix()),
	})

	g.OutboxAgeReadFailed()
	assertSamples("a scrape after a failed age read", scrape("/metrics", http.StatusOK), map[string]float64{
		failuresSample:       1,
		ageSample:            240,
		loopSample("resume"): float64(loopClock.Unix()),
		loopSample("timer"):  float64(loopClock.Unix()),
		loopSample("outbox"): float64(swept.Unix()),
	})

	scrape("/healthz", http.StatusNotFound)
	scrape("/metrics/", http.StatusNotFound)
}
