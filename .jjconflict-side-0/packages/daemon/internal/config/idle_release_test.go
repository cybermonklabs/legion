package config

import (
	"strings"
	"testing"
	"time"
)

func TestIdleReleaseIsOnByDefaultForEveryKubernetesDeployment(t *testing.T) {
	cfg, err := LoadForValidation(writeConfigFile(t, kubernetesFile), noEnv)
	if err != nil {
		t.Fatalf("LoadForValidation: %v", err)
	}
	got := cfg.Runtime.Kubernetes.IdleRelease
	if got != (IdleReleaseConfig{IdleMinutes: 10, BackstopMinutes: 60}) {
		t.Fatalf("idle_release = %#v, want the 10 and 60 defaults", got)
	}
	if got != DefaultIdleRelease() {
		t.Fatalf("idle_release = %#v, want DefaultIdleRelease() %#v", got, DefaultIdleRelease())
	}
	if !got.Releases() || got.Idle() != 10*time.Minute || got.Backstop() != time.Hour {
		t.Fatalf("idle_release = %#v, want release on at 10m with an hour's backstop", got)
	}
}

func TestIdleReleaseSettlesEachMemberTheFileLeavesOut(t *testing.T) {
	for _, tc := range []struct {
		name  string
		block string
		want  IdleReleaseConfig
	}{
		{"idle alone", "    idle_release: {idle_minutes: 25}\n", IdleReleaseConfig{IdleMinutes: 25, BackstopMinutes: 60}},
		{"backstop alone", "    idle_release: {backstop_minutes: 180}\n", IdleReleaseConfig{IdleMinutes: 10, BackstopMinutes: 180}},
		{"both", "    idle_release: {idle_minutes: 30, backstop_minutes: 30}\n", IdleReleaseConfig{IdleMinutes: 30, BackstopMinutes: 30}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := LoadForValidation(writeConfigFile(t, kubernetesFile+tc.block), noEnv)
			if err != nil {
				t.Fatalf("LoadForValidation: %v", err)
			}
			if got := cfg.Runtime.Kubernetes.IdleRelease; got != tc.want {
				t.Fatalf("idle_release = %#v, want %#v", got, tc.want)
			}
		})
	}
}

func TestIdleMinutesZeroTurnsReleaseOff(t *testing.T) {
	cfg, err := LoadForValidation(writeConfigFile(t, kubernetesFile+"    idle_release: {idle_minutes: 0}\n"), noEnv)
	if err != nil {
		t.Fatalf("LoadForValidation: %v", err)
	}
	got := cfg.Runtime.Kubernetes.IdleRelease
	if got.Releases() || got.Idle() != 0 {
		t.Fatalf("idle_release = %#v, want release off", got)
	}
	if got.BackstopMinutes != 60 {
		t.Fatalf("backstop_minutes = %d, want the default kept", got.BackstopMinutes)
	}
}

func TestIdleReleaseRefusals(t *testing.T) {
	for _, tc := range []struct {
		name, block, want string
	}{
		{
			"backstop below idle", "    idle_release: {idle_minutes: 30, backstop_minutes: 29}\n",
			"runtime.kubernetes.idle_release.backstop_minutes (29) is below runtime.kubernetes.idle_release.idle_minutes (30)",
		},
		{
			"backstop below the default idle", "    idle_release: {backstop_minutes: 5}\n",
			"runtime.kubernetes.idle_release.backstop_minutes (5) is below runtime.kubernetes.idle_release.idle_minutes (10)",
		},
		{
			"a negative idle period", "    idle_release: {idle_minutes: -1}\n",
			"runtime.kubernetes.idle_release.idle_minutes must be a positive number of minutes, or 0 to release no pod",
		},
		{
			"a zero backstop", "    idle_release: {backstop_minutes: 0}\n",
			"runtime.kubernetes.idle_release.backstop_minutes must be a positive integer",
		},
		{
			"an idle period past the timer bound", "    idle_release: {idle_minutes: 35792}\n",
			"runtime.kubernetes.idle_release.idle_minutes must be at most 35791",
		},
		{
			"an idle period that would wrap a duration", "    idle_release: {idle_minutes: 153722867280912930}\n",
			"runtime.kubernetes.idle_release.idle_minutes must be at most 35791",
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
