package config

import (
	"strings"
	"testing"
	"time"
)

func TestLegacyIdleMinutesWarnAndLeaveBackstopUnchanged(t *testing.T) {
	baseline, err := LoadForValidation(writeConfigFile(t, kubernetesFile), noEnv)
	if err != nil {
		t.Fatalf("LoadForValidation without idle_minutes: %v", err)
	}
	if len(baseline.Warnings) != 0 {
		t.Fatalf("Warnings without idle_minutes = %v, want none", baseline.Warnings)
	}
	for _, value := range []string{"25", "0", "-1", "35792", "153722867280912930", "[10]", "null"} {
		t.Run(value, func(t *testing.T) {
			cfg, err := LoadForValidation(writeConfigFile(t, kubernetesFile+"    idle_release: {idle_minutes: "+value+"}\n"), noEnv)
			if err != nil {
				t.Fatalf("LoadForValidation with obsolete idle_minutes: %v", err)
			}
			if len(cfg.Warnings) != 1 || !strings.HasPrefix(cfg.Warnings[0], "setting runtime.kubernetes.idle_release.idle_minutes changes nothing: ") {
				t.Fatalf("Warnings = %v, want one warn-and-ignore line naming idle_minutes", cfg.Warnings)
			}
			if got := cfg.Runtime.Kubernetes.IdleRelease; got != baseline.Runtime.Kubernetes.IdleRelease {
				t.Fatalf("obsolete idle_minutes changes the executable configuration: got %+v, want %+v", got, baseline.Runtime.Kubernetes.IdleRelease)
			}
		})
	}
}

func TestBackstopMinutesRemainIndependentOfLegacyIdleMinutes(t *testing.T) {
	for _, tc := range []struct {
		name, block string
		want        time.Duration
	}{
		{"default", "", time.Hour},
		{"configured", "    idle_release: {backstop_minutes: 180}\n", 3 * time.Hour},
		{"below former idle default", "    idle_release: {backstop_minutes: 5}\n", 5 * time.Minute},
		{"below ignored idle value", "    idle_release: {idle_minutes: 30, backstop_minutes: 5}\n", 5 * time.Minute},
		{"positive ignored idle", "    idle_release: {idle_minutes: 25, backstop_minutes: 120}\n", 2 * time.Hour},
		{"zero ignored idle", "    idle_release: {idle_minutes: 0, backstop_minutes: 120}\n", 2 * time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := LoadForValidation(writeConfigFile(t, kubernetesFile+tc.block), noEnv)
			if err != nil {
				t.Fatalf("LoadForValidation: %v", err)
			}
			if got := cfg.Runtime.Kubernetes.IdleRelease.Backstop(); got != tc.want {
				t.Fatalf("Backstop() = %s, want %s", got, tc.want)
			}
		})
	}
}

func TestIdleReleaseRefusals(t *testing.T) {
	for _, tc := range []struct {
		name, block, want string
	}{
		{
			"a zero backstop", "    idle_release: {backstop_minutes: 0}\n",
			"runtime.kubernetes.idle_release.backstop_minutes must be a positive integer",
		},
		{
			"a backstop past the timer bound", "    idle_release: {backstop_minutes: 35792}\n",
			"runtime.kubernetes.idle_release.backstop_minutes must be at most 35791",
		},
		{
			"an unknown member", "    idle_release: {idle_seconds: 600}\n",
			"unknown key runtime.kubernetes.idle_release.idle_seconds",
		},
		{
			"not a mapping", "    idle_release: 10\n",
			"runtime.kubernetes.idle_release must be a mapping",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := LoadForValidation(writeConfigFile(t, kubernetesFile+tc.block), noEnv)
			if err == nil {
				t.Fatalf("LoadForValidation accepted %q", tc.block)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("LoadForValidation = %q, want it to name %q", err, tc.want)
			}
		})
	}
}
