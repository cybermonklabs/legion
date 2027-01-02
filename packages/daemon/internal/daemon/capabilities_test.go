package daemon

import (
	"bytes"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/capabilities"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestDeploymentReadsTheConfigurationAlone(t *testing.T) {
	t.Parallel()
	decided := map[capabilities.Name]string{capabilities.Secrets: "dispatch://LEGION-205 enrolls processes later"}
	actors := config.Config{Runtime: config.Runtime{Name: config.RuntimeActors, Actors: testActorsBlock()}, Capabilities: config.Capabilities{Decided: decided}}
	for _, tc := range []struct {
		name string
		cfg  config.Config
		want capabilities.Deployment
	}{
		{"tmux", config.Config{Runtime: config.Runtime{Name: "tmux"}, Capabilities: config.Capabilities{Decided: decided}},
			capabilities.Deployment{Runtime: "tmux", Decided: decided}},
		{"actors, whose broker is the cipher egress", actors,
			capabilities.Deployment{Runtime: config.RuntimeActors, Decided: decided, AgentSecretsBroker: testActorsBlock().CipherAudience()}},
		{"an actors name with no block", config.Config{Runtime: config.Runtime{Name: config.RuntimeActors}, Capabilities: config.Capabilities{Decided: decided}},
			capabilities.Deployment{Runtime: config.RuntimeActors, Decided: decided}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Deployment(tc.cfg); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("Deployment(cfg) = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestReportCapabilitiesLogsAtBootAndOnChangeAlone(t *testing.T) {
	t.Parallel()
	var logged bytes.Buffer
	s := &supervision{
		cfg:         config.Config{Runtime: config.Runtime{Name: "tmux"}},
		log:         slog.New(slog.NewTextHandler(&logged, nil)),
		refreshGate: supervise.NewRefreshGate(0),
	}
	warnings := func() int { return strings.Count(logged.String(), "level=WARN") }

	if got, want := s.reportCapabilities(), []string{"secrets", "model-fallback", "resource-limits"}; !slices.Equal(got, want) {
		t.Fatalf("reportCapabilities at boot = %v, want %v", got, want)
	}
	if warnings() != 3 {
		t.Fatalf("boot logged %d warnings, want one per open row (3):\n%s", warnings(), logged.String())
	}
	for _, want := range []string{
		`msg="capability secrets is open: the tmux runtime enrolls no process with the secrets broker; to record a decision, add to legion.yaml: capabilities.decided.secrets: \"<reason>\""`,
		`configLine="capabilities.decided.model-fallback: \"<reason>\""`,
	} {
		if !strings.Contains(logged.String(), want) {
			t.Errorf("the boot report lacks %s:\n%s", want, logged.String())
		}
	}

	s.reportCapabilities()
	if warnings() != 3 {
		t.Fatalf("an unchanged set logged again (%d warnings):\n%s", warnings(), logged.String())
	}

	s.imageReport.ModelFallback = "on"
	if got, want := s.reportCapabilities(), []string{"secrets", "resource-limits"}; !slices.Equal(got, want) {
		t.Fatalf("reportCapabilities after the read = %v, want %v", got, want)
	}
	if warnings() != 5 {
		t.Fatalf("the changed set logged %d warnings in all, want 3 then 2 (5):\n%s", warnings(), logged.String())
	}
	if strings.Count(logged.String(), "capability model-fallback is open") != 1 {
		t.Fatalf("model-fallback was logged after it closed:\n%s", logged.String())
	}
}

func states(report []capabilities.State) map[capabilities.Name]capabilities.State {
	m := map[capabilities.Name]capabilities.State{}
	for _, state := range report {
		m[state.Name] = state
	}
	return m
}
