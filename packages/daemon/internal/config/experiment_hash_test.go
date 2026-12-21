package config

import (
	"strings"
	"testing"
	"time"
)

func TestHashExperimentRequiresAnIssueUnit(t *testing.T) {
	for _, tc := range []struct {
		name, fields, refusal string
	}{
		{name: "per issue", fields: "unit: issue, starts_at: 2026-09-22T12:00:00Z, "},
		{name: "explicit tree", fields: "unit: tree, ", refusal: "mode hash requires unit: issue"},
		{name: "default tree", refusal: "mode hash requires unit: issue"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			block := "{live-v1: {mode: hash, " + tc.fields + "variants: [{name: current}, {name: rewrite}]}}"
			cfg, err := Load(writeConfigFile(t, experimentsFile(block, "")), noEnv)
			if tc.refusal != "" {
				if err == nil || !strings.Contains(err.Error(), tc.refusal) {
					t.Fatalf("config check = %v; want refusal containing %q", err, tc.refusal)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if exps := cfg.Projects["DEMO"].Experiments; len(exps) != 1 || exps[0].Mode != "hash" || exps[0].Unit != ExperimentIssue {
				t.Fatalf("read experiments = %+v, want one issue hash experiment", exps)
			}
		})
	}
	cfgFile := writeConfigFile(t, projectBodyFile("memory: {mode: hash, config_files: [/etc/legion-operator/overlay.yml]}", ""))
	if _, err := Load(cfgFile, noEnv); err == nil {
		t.Fatal("the legacy memory block accepts mode hash, but it cannot declare unit: issue")
	}
}

func TestHashExperimentRequiresUTCWholeSecondStart(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, field string
		valid       bool
	}{
		{name: "unquoted", field: "starts_at: 2026-09-22T12:00:00Z, ", valid: true},
		{name: "quoted", field: `starts_at: "2026-09-22T12:00:00Z", `, valid: true},
		{name: "absent"},
		{name: "null", field: "starts_at: null, "},
		{name: "date only", field: "starts_at: 2026-09-22, "},
		{name: "impossible day", field: "starts_at: 2026-09-31T12:00:00Z, "},
		{name: "one-digit hour", field: "starts_at: 2026-09-22T2:00:00Z, "},
		{name: "fractional seconds", field: "starts_at: 2026-09-22T12:00:00.000Z, "},
		{name: "non-UTC", field: "starts_at: 2026-09-22T13:00:00+01:00, "},
		{name: "numeric zero offset", field: "starts_at: 2026-09-22T12:00:00+00:00, "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			block := "{live-v1: {mode: hash, unit: issue, " + tc.field + "variants: [{name: current}, {name: rewrite}]}}"
			cfg, err := Load(writeConfigFile(t, experimentsFile(block, "")), noEnv)
			if !tc.valid {
				if err == nil || !strings.Contains(err.Error(), "starts_at") {
					t.Fatalf("config check = %v; want a refusal for starts_at", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			want := time.Date(2026, 9, 22, 12, 0, 0, 0, time.UTC)
			if got := cfg.Projects["DEMO"].Experiments[0].StartsAt; !got.Equal(want) {
				t.Fatalf("starts_at = %s; want %s", got, want)
			}
		})
	}
}

func TestHashExperimentRefusesWeightsOutsideBothClientsRange(t *testing.T) {
	block := "{live-v1: {mode: hash, unit: issue, starts_at: 2026-09-22T12:00:00Z, variants: [{name: current, weight: 4503599627370496}, {name: rewrite, weight: 4503599627370496}]}}"
	_, err := Load(writeConfigFile(t, experimentsFile(block, "")), noEnv)
	if err == nil || !strings.Contains(err.Error(), "hash weights must total at most 9007199254740991") {
		t.Fatalf("config check = %v; want refusal of weights outside the shared range", err)
	}
}
