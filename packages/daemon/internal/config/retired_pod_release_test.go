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

func TestARetiredPluginsBlockLoadsWithAWarning(t *testing.T) {
	for name, block := range map[string]string{
		"the pair that it took":     "    plugins:\n      pi_legion: 9.7.0\n      pi_envoy: 9.6.1\n",
		"values that it refused":    "    plugins:\n      pi_legion: latest\n      pi_shared: 1.0.0\n",
		"no mapping, so never read": "    plugins: yes\n",
	} {
		t.Run(name, func(t *testing.T) {
			cfg, err := LoadForValidation(writeConfigFile(t, kubernetesFile+block), noEnv)
			if err != nil {
				t.Fatalf("LoadForValidation: %v", err)
			}
			const head = "setting runtime.kubernetes.plugins changes nothing: "
			if len(cfg.Warnings) != 1 || !strings.HasPrefix(cfg.Warnings[0], head) {
				t.Fatalf("Warnings = %q, want one that begins %q", cfg.Warnings, head)
			}
		})
	}
}
