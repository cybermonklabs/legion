package api

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/config"
)

func TestIdleReleaseSettingsServeLegacyZeroOnlyToOlderCallers(t *testing.T) {
	state := State{Settings: SettingsOf(config.Config{Runtime: config.Runtime{
		Name: "kubernetes", Kubernetes: &config.Kubernetes{
			IdleRelease: config.IdleReleaseConfig{BackstopMinutes: 73},
		},
	}})}
	handler := stateServer(t, state, nil)
	entry := entryNumber(idleReleaseSettingRemovalContract)
	for _, contract := range []int{ServingFloor, entry - 1, entry, DaemonAPIVersion(), ServingFloor, entry} {
		var served struct {
			Settings struct {
				Runtime struct {
					Kubernetes struct {
						IdleRelease map[string]json.RawMessage `json:"idle_release"`
					} `json:"kubernetes"`
				} `json:"runtime"`
			} `json:"settings"`
		}
		if err := json.Unmarshal(stateStating(t, handler, "192.0.2.1:41000", contract), &served); err != nil {
			t.Fatal(err)
		}
		block := served.Settings.Runtime.Kubernetes.IdleRelease
		if got := string(block["backstop_minutes"]); got != "73" {
			t.Errorf("contract %d backstop_minutes = %s, want 73", contract, got)
		}
		idle, carried := block["idle_minutes"]
		if contract >= entry {
			if carried {
				t.Errorf("current contract carries obsolete idle_minutes: %s", idle)
			}
		} else if !carried || string(idle) != "0" {
			t.Errorf("contract %d idle_minutes = %s (carried %t), want zero compatibility stand-in", contract, idle, carried)
		}
	}
	t.Run("tmux stays without Kubernetes settings", func(t *testing.T) {
		handler := stateServer(t, State{Settings: SettingsOf(config.Config{Runtime: config.Runtime{Name: "tmux"}})}, nil)
		for _, contract := range []int{ServingFloor, entry} {
			var served struct {
				Settings struct {
					Runtime map[string]json.RawMessage `json:"runtime"`
				} `json:"settings"`
			}
			if err := json.Unmarshal(stateStating(t, handler, "192.0.2.1:41000", contract), &served); err != nil {
				t.Fatal(err)
			}
			if block, carried := served.Settings.Runtime["kubernetes"]; carried {
				t.Errorf("contract %d adds Kubernetes settings to tmux: %s", contract, block)
			}
		}
	})
}
