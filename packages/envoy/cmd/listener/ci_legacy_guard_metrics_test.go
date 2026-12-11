package main

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

var legacyGuardMetricNames = []string{
	"envoy_ci_legacy_guard_heads",
	"envoy_ci_legacy_guard_oldest_age_seconds",
	"envoy_ci_legacy_guard_unreadable_heads",
}

func TestLegacyGuardMetricsAreAbsentBeforeTheLoopRuns(t *testing.T) {
	met := metrics.New()
	var loop atomic.Pointer[cistore.RevisionLoop]
	registerCILegacyGuardGauges(met, &loop)
	mux := http.NewServeMux()
	mux.Handle("/metrics", met.Handler())
	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	for _, name := range legacyGuardMetricNames {
		if got := counterValue(t, recorder.Body.String(), name); got != -1 {
			t.Fatalf("%s before the loop runs = %d, want no sample", name, got)
		}
	}
}

// The running listener scrapes its revision watcher, not the writer's memory: a legacy head moves
// from actionable to unreadable and then leaves both classes when a qualifying read clears it.
func TestTheListenerServesLegacyGuardMetrics(t *testing.T) {
	t.Parallel()
	client := setupTestNATS(t)
	head := cievidence.Head{Owner: "acme", Repo: "widgets", SHA: strings.Repeat("d", 40)}
	seedDueCIRecord(t, client, head.Owner, head.Repo, "7", head.SHA)
	provisionCIEvidence(t, client.Conn)
	listener := startListenerProcess(t, promptListenerBinary(t), client.Conn.ConnectedUrl(), "legacy-guard-metrics", githubWebhookEnv...)
	listener.waitHealthy(t)
	url := "http://127.0.0.1:" + strconv.Itoa(listener.port) + "/metrics"
	read := func() [3]int64 {
		_, body := do(t, mustRequest(t, http.MethodGet, url))
		var got [3]int64
		for i, name := range legacyGuardMetricNames {
			got[i] = counterValue(t, body, name)
		}
		return got
	}
	testwait.Until(t, "the actionable guard and its increasing whole-second age on /metrics", func() ([3]int64, bool) {
		got := read()
		return got, got[0] == 1 && got[1] >= 1 && got[2] == 0
	})

	bucket, err := cistore.OpenEvidenceBucket(testwait.Context(t), client.Conn, client.JS())
	if err != nil {
		t.Fatal(err)
	}
	logger := logging.New("guard-metrics-test")
	requests := cistore.NewVerifyWatch(logger)
	t.Cleanup(func() { requests.End(testwait.Context(t)) })
	writer, err := cistore.OpenWriter(client.Conn, client.JS(), logger, requests, cistore.WithWriterEvidenceBucket(bucket))
	if err != nil {
		t.Fatal(err)
	}
	boundary, err := writer.EvidenceSeq(testwait.Context(t), head)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writer.RecordUnreadable(testwait.Context(t), head, boundary, "head no longer readable"); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the head to move to the unreadable gauge", func() ([3]int64, bool) {
		got := read()
		return got, got == [3]int64{0, 0, 1}
	})
	boundary, err = writer.EvidenceSeq(testwait.Context(t), head)
	if err != nil {
		t.Fatal(err)
	}
	answer := cievidence.ReadAnswer{
		Head: head, Read: cievidence.ReadPoint{Boundary: boundary, ReadAt: time.Now().UTC()},
		CheckRuns: []cievidence.CheckRun{{ID: 42, AppID: 1, Name: "build", Status: "completed", Conclusion: cievidence.ConclusionSuccess}},
	}
	if _, _, err := writer.RecordAnswer(testwait.Context(t), answer); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "servable zero guard gauges after the read clears the guard", func() ([3]int64, bool) {
		got := read()
		return got, got == [3]int64{}
	})
}
