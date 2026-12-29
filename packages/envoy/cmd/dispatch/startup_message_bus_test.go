package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/metrics"
)

// Every envoy_unreadable_subject_total series of a writer Dispatch's settings open reads 0 from the
// counter's registration when Dispatch connects to NATS, before any writer opens, and no other
// series is there; envoy_unreadable_subjects serves each of them at 0 from then too. Managed
// Prometheus drops the first sample it scrapes of each counter series, so a series that first
// appeared when its writer opened could lose that writer's first counts.
func TestDispatchExportsEachUnreadableSeriesOfItsWritersFromItsStart(t *testing.T) {
	t.Parallel()
	client := []string{
		`stream="ENVOY_NOTIFICATIONS",writer="dispatch"`,
		`stream="ENVOY_NOTIFICATIONS",writer="handover_record"`,
		`stream="ENVOY_NOTIFICATIONS",writer="takeover_record"`,
		`stream="ENVOY_NOTIFICATIONS",writer="kept_role_cursor"`,
		`stream="ENVOY_NOTIFICATIONS",writer="direct_send_receipt"`,
		`stream="KV_envoy_session_consumers",writer="consumer_name"`,
	}
	projects := []string{`stream="KV_envoy_private_projects",writer="private_projects"`}
	appKey := []string{
		`stream="KV_envoy_webhook_redelivery",writer="webhook_redelivery"`,
		`stream="KV_envoy_merge_state",writer="merge_state"`,
		`stream="KV_envoy_ci_state",writer="ci_record"`,
		`stream="KV_envoy_ci_state",writer="ci_pending_jobs"`,
	}
	for _, row := range []struct {
		name     string
		app      *auth.AppConfig
		projects bool
		want     []string
	}{
		{"Dispatch with no GitHub App", nil, true, slices.Concat(client, projects)},
		{"Dispatch as a static NATS user, which writes no private project's key", nil, false, client},
		{"Dispatch with a GitHub App and no private key", &auth.AppConfig{ClientID: "Iv1.unreadable"}, true, slices.Concat(client, projects)},
		{"Dispatch with a GitHub App's private key", &auth.AppConfig{ClientID: "Iv1.unreadable", PEM: "a private key"}, true, slices.Concat(client, projects, appKey)},
	} {
		registry := metrics.New()
		bus.RegisterUnreadableSubjects(registry, dispatchUnreadableSeries(row.app, row.projects)...)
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

func TestAPrivateProjectKeyThatNATSCannotReadCountsOnDispatchsOwnCounter(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	state := &startupState{unreadableSubjects: bus.RegisterUnreadableSubjects(registry, dispatchUnreadableSeries(nil, true)...)}
	state.countUnreadablePrivateProjects(2)
	const want = `envoy_unreadable_subject_total{stream="KV_envoy_private_projects",writer="private_projects"} 2`
	if text := string(registry.Text("envoy_unreadable_subject_total")); !slices.Contains(strings.Split(text, "\n"), want) {
		t.Fatalf("after two unreadable keys Dispatch's counter holds no line %s, only:\n%s", want, text)
	}
}
