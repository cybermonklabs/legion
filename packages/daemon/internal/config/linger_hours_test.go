package config

import (
	"strings"
	"testing"
)

func TestLingerHoursIsAWarnedKeyThatSetsNothing(t *testing.T) {
	cfg, err := LoadForValidation(writeConfigFile(t, minimalFile+"linger_hours: 72\n"), noEnv)
	if err != nil {
		t.Fatalf("LoadForValidation: %v", err)
	}
	if len(cfg.Warnings) != 1 || !strings.Contains(cfg.Warnings[0], "setting linger_hours changes nothing") ||
		!strings.Contains(cfg.Warnings[0], "remove linger_hours from legion.yaml") {
		t.Fatalf("warnings = %q, want the one linger_hours warning", cfg.Warnings)
	}
}
