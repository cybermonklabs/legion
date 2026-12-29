package main

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog/accesslogtest"
)

// TestEachPrioritiesReadIsTimedUnderItsFormAndItsLineNamesTheBuild sends both forms of
// GET /api/v1/priorities to a running server built with a commit of its own: each adds one
// observation to its own series on /metrics, and its request line names that commit.
func TestEachPrioritiesReadIsTimedUnderItsFormAndItsLineNamesTheBuild(t *testing.T) {
	rig := newE2ERig(t)
	rig.binary = stampedDispatchFixture(t)
	server := rig.start(t, rig.settings(rig.atCanonical))
	const metric = accesslog.PrioritiesRequestDurationMetric
	reads := []struct{ target, userAgent, labels string }{
		{"/api/v1/priorities", "priorities-e2e-full", `{api="v1",form="full",code="2xx"}`},
		{"/api/v1/priorities?summary=true", "priorities-e2e-summary", `{api="v1",form="summary",code="2xx"}`},
	}
	before := server.direct(t, http.MethodGet, "/metrics", "", nil, "")
	if before.status != http.StatusOK {
		t.Fatalf("GET /metrics answered %s", before)
	}
	for _, read := range reads {
		header := http.Header{"Authorization": {"Bearer " + dispatchTestAgentToken}, "User-Agent": {read.userAgent}}
		if answer := server.send(t, server.caller, http.MethodGet, e2eCanonical+read.target, header, ""); answer.status != http.StatusOK {
			t.Fatalf("GET %s answered %s, want 200", read.target, answer)
		}
	}
	for _, read := range reads {
		line := server.requestLineOf(t, read.userAgent)
		t.Logf("GET %s: its request line names route %s, status %s and commit %q", read.target, line["route"], line["status"], line["commit"])
		if line["commit"] != fleetBuildC1 {
			t.Errorf("the request line of GET %s names commit %q, want %s, the commit of the build", read.target, line["commit"], fleetBuildC1)
		}
	}
	after := server.direct(t, http.MethodGet, "/metrics", "", nil, "")
	if after.status != http.StatusOK {
		t.Fatalf("GET /metrics answered %s", after)
	}
	for _, read := range reads {
		was, _ := accesslogtest.HistogramSeries(t, string(before.body), metric, read.labels)
		is, _ := accesslogtest.HistogramSeries(t, string(after.body), metric, read.labels)
		t.Logf("GET %s: %s_count%s went from %d to %d", read.target, metric, read.labels, was.Count, is.Count)
		if is.Count-was.Count != 1 {
			t.Errorf("GET %s added %d observations to %s_count%s, want 1", read.target, is.Count-was.Count, metric, read.labels)
		}
	}
}
