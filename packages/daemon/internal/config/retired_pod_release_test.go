package config

import (
	"strings"
	"testing"
)

func TestARetiredPodReleaseBlockLoadsWithAWarning(t *testing.T) {
	cfg, err := LoadForValidation(writeConfigFile(t, kubernetesFile+"    idle_release: {idle_minutes: 120, backstop_minutes: 120}\n"), noEnv)
	if err != nil {
		t.Fatalf("LoadForValidation: %v", err)
	}
	const head = "setting runtime.kubernetes.idle_release changes nothing: "
	if len(cfg.Warnings) != 1 || !strings.HasPrefix(cfg.Warnings[0], head) {
		t.Fatalf("Warnings = %q, want one that begins %q", cfg.Warnings, head)
	}
}
