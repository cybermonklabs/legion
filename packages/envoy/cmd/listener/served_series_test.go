package main

import (
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/metrics/metricstest"
	"github.com/sjawhar/envoy/internal/testnats"
)

var servedSeriesFile = filepath.Join("testdata", "served-series.txt")

// A listener process serves on /metrics exactly the series of its list: each # TYPE line its
// /metrics answers once it holds its binding, and the series of each sample there that carries
// labels, its name and labels without its value, is a line of testdata/served-series.txt, and each
// line of the file is one it answers. A sample with no label is left out: its # TYPE line names
// it, and a counter that serves no sample until counted, as envoy_role_kept_sweep_passes_total,
// gains one whenever its loop first counts, which can fall before the scrape. With -update the
// test writes the file from what it read.
func TestTheListenerServesEverySeriesOfItsList(t *testing.T) {
	t.Parallel()
	started := listenertest.Start(t, listenertest.Options{NATSURL: testnats.URL(t), MachineID: "served-series", Token: listenerTestToken})
	started.WaitForOutput(t, readyLine)
	status, body := callListener(t, started.Port, http.MethodGet, "/metrics", "")
	if status != http.StatusOK {
		t.Fatalf("/metrics answered %d: %s", status, body)
	}
	served, err := metricstest.ServedSeries(body)
	if err != nil {
		t.Fatalf("read /metrics: %v\n%s", err, body)
	}
	if *update {
		if err := os.WriteFile(servedSeriesFile, []byte(strings.Join(served, "\n")+"\n"), 0o644); err != nil {
			t.Fatalf("write %s: %v", servedSeriesFile, err)
		}
		return
	}
	raw, err := os.ReadFile(servedSeriesFile)
	if err != nil {
		t.Fatalf("read %s (go test -run '^TestTheListenerServesEverySeriesOfItsList$' ./cmd/listener/ -update writes it): %v", servedSeriesFile, err)
	}
	var listed []string
	for line := range strings.Lines(string(raw)) {
		if line = strings.TrimSpace(line); line != "" {
			listed = append(listed, line)
		}
	}
	var missing, unlisted []string
	for _, line := range listed {
		if !slices.Contains(served, line) {
			missing = append(missing, line)
		}
	}
	for _, line := range served {
		if !slices.Contains(listed, line) {
			unlisted = append(unlisted, line)
		}
	}
	if len(missing) > 0 || len(unlisted) > 0 {
		t.Fatalf("the listener's /metrics differs from %s (go test -run '^TestTheListenerServesEverySeriesOfItsList$' ./cmd/listener/ -update writes it again):\nlisted and not served:\n%s\nserved and not listed:\n%s",
			servedSeriesFile, strings.Join(missing, "\n"), strings.Join(unlisted, "\n"))
	}
}

// Every envoy_unreadable_subject_total series of a writer the listener's settings open reads 0
// from the counter's registration at the listener's start, before any writer opens, and no other
// series is there; envoy_unreadable_subjects serves each of them at 0 from then too. Managed
// Prometheus drops the first sample it scrapes of each counter series, so a series that first
// appeared when its writer opened could lose that writer's first counts.
func TestTheListenerExportsEachUnreadableSeriesOfItsWritersFromItsStart(t *testing.T) {
	t.Parallel()
	always := []string{
		`stream="ENVOY_NOTIFICATIONS",writer="listener_session"`,
		`stream="ENVOY_NOTIFICATIONS",writer="listener_role"`,
		`stream="ENVOY_NOTIFICATIONS",writer="handover_record"`,
		`stream="ENVOY_NOTIFICATIONS",writer="takeover_record"`,
		`stream="ENVOY_NOTIFICATIONS",writer="kept_role_cursor"`,
		`stream="ENVOY_NOTIFICATIONS",writer="direct_send_receipt"`,
		`stream="KV_envoy_session_consumers",writer="consumer_name"`,
		`stream="KV_envoy_roles",writer="role_claim"`,
		`stream="KV_envoy_interests",writer="interest_record"`,
		`stream="KV_envoy_sessions",writer="session_registration"`,
		`stream="KV_envoy_sessions",writer="session_read"`,
		`stream="KV_legion_agents",writer="legion_agent"`,
		`stream="KV_envoy_known_sessions",writer="known_session_record"`,
		`stream="KV_envoy_known_sessions",writer="known_session_expiry_walk"`,
		`stream="KV_envoy_known_sessions",writer="known_session_read"`,
	}
	github := []string{
		`stream="KV_envoy_ci_state",writer="ci_record"`,
		`stream="KV_envoy_ci_state",writer="ci_read_request"`,
		`stream="KV_envoy_ci_state",writer="ci_pending_jobs"`,
		`stream="KV_envoy_merge_state",writer="merge_state"`,
	}
	lease := []string{`stream="KV_envoy_listener",writer="listener_lease"`}
	for _, row := range []struct {
		name           string
		github, leased bool
		want           []string
	}{
		{"a listener with no GitHub route", false, true, slices.Concat(always, lease)},
		{"a listener with a GitHub route", true, true, slices.Concat(always, github, lease)},
		{"an edge listener, which opens no lease", false, false, always},
	} {
		registry := metrics.New()
		bus.RegisterUnreadableSubjects(registry, listenerUnreadableSeries(row.github, row.leased)...)
		var exported []string
		for line := range strings.Lines(string(registry.Text("envoy_unreadable_subject_total"))) {
			if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
				exported = append(exported, line)
			}
		}
		var missing, unopened []string
		for _, labels := range row.want {
			if line := "envoy_unreadable_subject_total{" + labels + "} 0"; !slices.Contains(exported, line) {
				missing = append(missing, line)
			}
		}
		for _, line := range exported {
			if !slices.ContainsFunc(row.want, func(labels string) bool { return line == "envoy_unreadable_subject_total{"+labels+"} 0" }) {
				unopened = append(unopened, line)
			}
		}
		if len(missing) > 0 || len(unopened) > 0 {
			t.Errorf("%s exports at its start, before any writer opens:\n%s\nmissing, so first exported when its writer opens:\n%s\nexported for no writer its settings open:\n%s",
				row.name, strings.Join(exported, "\n"), strings.Join(missing, "\n"), strings.Join(unopened, "\n"))
		}
		gauge := strings.Split(string(registry.Text("envoy_unreadable_subjects")), "\n")
		for _, labels := range row.want {
			if line := "envoy_unreadable_subjects{" + labels + "} 0"; !slices.Contains(gauge, line) {
				t.Errorf("%s serves at its start no line %s, only:\n%s", row.name, line, strings.Join(gauge, "\n"))
			}
		}
	}
}
