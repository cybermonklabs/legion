package config

import (
	"fmt"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
)

func TestVolumeTrimIsOnByDefaultForEveryKubernetesDeployment(t *testing.T) {
	cfg, err := LoadForValidation(writeConfigFile(t, kubernetesFile), noEnv)
	if err != nil {
		t.Fatalf("LoadForValidation: %v", err)
	}
	got := cfg.Runtime.Kubernetes.VolumeTrim
	want := VolumeTrimConfig{Enabled: true, HighPercent: 85, LowPercent: 70, MinAgeMinutes: 15, IntervalSeconds: 60}
	if got != want {
		t.Fatalf("volume_trim = %#v, want %#v", got, want)
	}
	if got != DefaultVolumeTrim() {
		t.Fatalf("volume_trim = %#v, want DefaultVolumeTrim() %#v", got, DefaultVolumeTrim())
	}
}

func TestVolumeTrimSettlesEachMemberTheFileLeavesOut(t *testing.T) {
	for _, tc := range []struct {
		name  string
		block string
		want  VolumeTrimConfig
	}{
		{"high alone", "    volume_trim: {high_percent: 95}\n", VolumeTrimConfig{Enabled: true, HighPercent: 95, LowPercent: 70, MinAgeMinutes: 15, IntervalSeconds: 60}},
		{"low alone", "    volume_trim: {low_percent: 50}\n", VolumeTrimConfig{Enabled: true, HighPercent: 85, LowPercent: 50, MinAgeMinutes: 15, IntervalSeconds: 60}},
		{"age alone", "    volume_trim: {min_age_minutes: 120}\n", VolumeTrimConfig{Enabled: true, HighPercent: 85, LowPercent: 70, MinAgeMinutes: 120, IntervalSeconds: 60}},
		{"interval alone", "    volume_trim: {interval_seconds: 3600}\n", VolumeTrimConfig{Enabled: true, HighPercent: 85, LowPercent: 70, MinAgeMinutes: 15, IntervalSeconds: 3600}},
		{"a high mark at the maximum", "    volume_trim: {high_percent: 99}\n", VolumeTrimConfig{Enabled: true, HighPercent: 99, LowPercent: 70, MinAgeMinutes: 15, IntervalSeconds: 60}},
		{"a low mark one below the high one", "    volume_trim: {high_percent: 80, low_percent: 79}\n", VolumeTrimConfig{Enabled: true, HighPercent: 80, LowPercent: 79, MinAgeMinutes: 15, IntervalSeconds: 60}},
		{
			"an age at the maximum", fmt.Sprintf("    volume_trim: {min_age_minutes: %d}\n", shimwire.VolumeMinAgeMax),
			VolumeTrimConfig{Enabled: true, HighPercent: 85, LowPercent: 70, MinAgeMinutes: shimwire.VolumeMinAgeMax, IntervalSeconds: 60},
		},
		{
			"every member", "    volume_trim: {enabled: true, high_percent: 90, low_percent: 60, min_age_minutes: 1, interval_seconds: 30}\n",
			VolumeTrimConfig{Enabled: true, HighPercent: 90, LowPercent: 60, MinAgeMinutes: 1, IntervalSeconds: 30},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := LoadForValidation(writeConfigFile(t, kubernetesFile+tc.block), noEnv)
			if err != nil {
				t.Fatalf("LoadForValidation: %v", err)
			}
			if got := cfg.Runtime.Kubernetes.VolumeTrim; got != tc.want {
				t.Fatalf("volume_trim = %#v, want %#v", got, tc.want)
			}
		})
	}
}

func TestVolumeTrimEnabledFalseTurnsTheTrimmerOff(t *testing.T) {
	cfg, err := LoadForValidation(writeConfigFile(t, kubernetesFile+"    volume_trim: {enabled: false}\n"), noEnv)
	if err != nil {
		t.Fatalf("LoadForValidation: %v", err)
	}
	got := cfg.Runtime.Kubernetes.VolumeTrim
	if got.Enabled {
		t.Fatalf("volume_trim = %#v, want the trimmer off", got)
	}
	if want := (VolumeTrimConfig{HighPercent: 85, LowPercent: 70, MinAgeMinutes: 15, IntervalSeconds: 60}); got != want {
		t.Fatalf("volume_trim = %#v, want %#v: the marks keep their defaults", got, want)
	}
}

func TestVolumeTrimRefusals(t *testing.T) {
	for _, tc := range []struct {
		name, block, want string
	}{
		{
			"enabled off", "    volume_trim: {enabled: off}\n",
			"runtime.kubernetes.volume_trim.enabled must be true or false",
		},
		{
			"enabled a word", "    volume_trim: {enabled: sometimes}\n",
			"runtime.kubernetes.volume_trim.enabled must be true or false",
		},
		{
			"a zero high mark", "    volume_trim: {high_percent: 0}\n",
			"runtime.kubernetes.volume_trim.high_percent must be a positive integer",
		},
		{
			"a high mark at a full volume", "    volume_trim: {high_percent: 100}\n",
			"runtime.kubernetes.volume_trim.high_percent must be at most 99",
		},
		{
			"a zero low mark", "    volume_trim: {low_percent: 0}\n",
			"runtime.kubernetes.volume_trim.low_percent must be a positive integer",
		},
		{
			"a low mark at a full volume", "    volume_trim: {low_percent: 100}\n",
			"runtime.kubernetes.volume_trim.low_percent must be at most 99",
		},
		{
			"marks that meet", "    volume_trim: {high_percent: 80, low_percent: 80}\n",
			"runtime.kubernetes.volume_trim.low_percent (80) is not below runtime.kubernetes.volume_trim.high_percent (80)",
		},
		{
			"a low mark above the high one", "    volume_trim: {high_percent: 60, low_percent: 70}\n",
			"runtime.kubernetes.volume_trim.low_percent (70) is not below runtime.kubernetes.volume_trim.high_percent (60)",
		},
		{
			"a low mark above the default high one", "    volume_trim: {low_percent: 90}\n",
			"runtime.kubernetes.volume_trim.low_percent (90) is not below runtime.kubernetes.volume_trim.high_percent (85)",
		},
		{
			"a zero age", "    volume_trim: {min_age_minutes: 0}\n",
			"runtime.kubernetes.volume_trim.min_age_minutes must be a positive integer",
		},
		{
			"an age past the maximum", fmt.Sprintf("    volume_trim: {min_age_minutes: %d}\n", shimwire.VolumeMinAgeMax+1),
			fmt.Sprintf("runtime.kubernetes.volume_trim.min_age_minutes must be at most %d", shimwire.VolumeMinAgeMax),
		},
		{
			"a zero interval", "    volume_trim: {interval_seconds: 0}\n",
			"runtime.kubernetes.volume_trim.interval_seconds must be a positive integer",
		},
		{
			"an interval past an hour", "    volume_trim: {interval_seconds: 3601}\n",
			"runtime.kubernetes.volume_trim.interval_seconds must be at most 3600",
		},
		{
			"an unknown member", "    volume_trim: {high_pct: 85}\n",
			"unknown key runtime.kubernetes.volume_trim.high_pct",
		},
		{
			"not a mapping", "    volume_trim: 85\n",
			"runtime.kubernetes.volume_trim must be a mapping",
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
