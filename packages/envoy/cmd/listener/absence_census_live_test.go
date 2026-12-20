//go:build natslive

package main

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func censusScrape(t *testing.T, listener *listenerProcess) string {
	t.Helper()
	status, body := callListener(t, listener.port, http.MethodGet, "/metrics", "")
	if status != http.StatusOK {
		t.Fatalf("metrics status %d", status)
	}
	return body
}

func censusMetric(body, name string) (float64, bool) {
	for _, line := range strings.Split(body, "\n") {
		if !strings.HasPrefix(line, name+" ") {
			continue
		}
		value, err := strconv.ParseFloat(strings.TrimPrefix(line, name+" "), 64)
		return value, err == nil
	}
	return 0, false
}

// The actual /metrics of two listener processes reports one owner and one aggregate. The
// surviving process takes over after the owner stops, reads the records through its existing
// known-session watcher and keeps the count; a restarted listener exports no second aggregate.
func TestTwoListenerCensusesExportOneAggregateAcrossAnOwnerRestart(t *testing.T) {
	t.Parallel()
	binary := cmdtest.BuildCommand(t, cmdtest.Command{
		Name:  "envoy-listener",
		Flags: []string{"-ldflags", "-X main.absenceCensusTickBuild=500ms"},
	})
	uri := testnats.URL(t)
	const enabled = "ENVOY_ABSENCE_CENSUS=gke,envoy-hub"
	first := startListenerProcess(t, binary, uri, "gke", enabled)
	second := startListenerProcess(t, binary, uri, "envoy-hub", enabled)
	first.waitHealthy(t)
	second.waitHealthy(t)
	const sessionID = "census_actual_surface"
	postListener(t, first.port, "/v1/interests/subscribe", consumerRegistration(sessionID, "epoch"))
	if status, _ := callListener(t, first.port, http.MethodPost, "/v1/interests/subscribe", `{}`); status != http.StatusBadRequest {
		t.Fatalf("an invalid registration answered %d, want 400", status)
	}
	var owner, other *listenerProcess
	testwait.Until(t, "exactly one actual census owner and aggregate", func() (string, bool) {
		a, b := censusScrape(t, first), censusScrape(t, second)
		aOwner, _ := censusMetric(a, "envoy_absence_census_owner")
		bOwner, _ := censusMetric(b, "envoy_absence_census_owner")
		if aOwner+bOwner > 1 {
			t.Fatal("both listener processes export census ownership")
		}
		if aOwner+bOwner != 1 {
			return "no fresh owner", false
		}
		owner, other = first, second
		owned, silent := a, b
		if bOwner == 1 {
			owner, other, owned, silent = second, first, b, a
		}
		known, present := censusMetric(owned, "envoy_absence_census_known_sessions")
		_, duplicate := censusMetric(silent, "envoy_absence_census_known_sessions")
		if strings.Contains(owned, sessionID) || strings.Contains(silent, sessionID) {
			t.Fatal("a metrics scrape contains a session id")
		}
		return fmt.Sprintf("known %g, aggregate %v, nonowner aggregate %v", known, present, duplicate), present && known == 1 && !duplicate
	})
	owner.Terminate(t)
	owner.WaitExit(t, "SIGTERM")
	testwait.Until(t, "the survivor to take over and read the same known session", func() (string, bool) {
		body := censusScrape(t, other)
		fresh, _ := censusMetric(body, "envoy_absence_census_owner")
		known, present := censusMetric(body, "envoy_absence_census_known_sessions")
		return fmt.Sprintf("owner %g known %g", fresh, known), fresh == 1 && present && known == 1
	})
	machine := "gke"
	if owner == second {
		machine = "envoy-hub"
	}
	restarted := startListenerProcess(t, binary, uri, machine, enabled)
	restarted.waitHealthy(t)
	testwait.Until(t, "the restarted listener to remain a nonowner", func() (string, bool) {
		a, b := censusScrape(t, other), censusScrape(t, restarted)
		aOwner, _ := censusMetric(a, "envoy_absence_census_owner")
		bOwner, _ := censusMetric(b, "envoy_absence_census_owner")
		if aOwner+bOwner > 1 {
			t.Fatal("a restarted listener double-counts the aggregate")
		}
		_, duplicate := censusMetric(b, "envoy_absence_census_known_sessions")
		return fmt.Sprintf("survivor %g restarted %g", aOwner, bOwner), aOwner == 1 && bOwner == 0 && !duplicate
	})
}
