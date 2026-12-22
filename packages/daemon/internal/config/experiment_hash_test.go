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

func TestHashExperimentValidatesOptionalEnd(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, field, refusal string
		want                 time.Time
	}{
		{name: "absent"},
		{name: "unquoted", field: "ends_at: 2026-09-22T13:00:00Z, ", want: time.Date(2026, 9, 22, 13, 0, 0, 0, time.UTC)},
		{name: "quoted", field: `ends_at: "2026-09-22T13:00:00Z", `, want: time.Date(2026, 9, 22, 13, 0, 0, 0, time.UTC)},
		{name: "equal to start", field: "ends_at: 2026-09-22T12:00:00Z, ", refusal: "ends_at must be after starts_at"},
		{name: "before start", field: "ends_at: 2026-09-22T11:59:59Z, ", refusal: "ends_at must be after starts_at"},
		{name: "date only", field: "ends_at: 2026-09-23, ", refusal: "ends_at must be a UTC RFC 3339 timestamp"},
		{name: "impossible day", field: "ends_at: 2026-09-31T13:00:00Z, ", refusal: "ends_at must be a UTC RFC 3339 timestamp"},
		{name: "one-digit hour", field: "ends_at: 2026-09-23T2:00:00Z, ", refusal: "ends_at must be a UTC RFC 3339 timestamp"},
		{name: "fractional seconds", field: "ends_at: 2026-09-22T13:00:00.001Z, ", refusal: "ends_at must be a UTC RFC 3339 timestamp"},
		{name: "numeric offset", field: "ends_at: 2026-09-22T13:00:00+00:00, ", refusal: "ends_at must be a UTC RFC 3339 timestamp"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			block := "{live-v1: {mode: hash, unit: issue, starts_at: 2026-09-22T12:00:00Z, " + tc.field + "variants: [{name: current}, {name: rewrite}]}}"
			cfg, err := Load(writeConfigFile(t, experimentsFile(block, "")), noEnv)
			if tc.refusal != "" {
				if err == nil || !strings.Contains(err.Error(), tc.refusal) {
					t.Fatalf("config check = %v; want a refusal containing %q", err, tc.refusal)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := cfg.Projects["DEMO"].Experiments[0].EndsAt; !got.Equal(tc.want) {
				t.Fatalf("ends_at = %s; want %s", got, tc.want)
			}
		})
	}
}

func TestIndependentHashExperimentsCanOverlap(t *testing.T) {
	t.Parallel()
	block := `{
		live-v1: {mode: hash, unit: issue, starts_at: 2026-09-22T12:00:00Z, ends_at: 2026-09-22T14:00:00Z, variants: [{name: current}, {name: rewrite}]},
		independent: {mode: hash, unit: issue, starts_at: 2026-09-22T13:00:00Z, variants: [{name: a}, {name: b}]}
	}`
	cfg, err := Load(writeConfigFile(t, experimentsFile(block, "")), noEnv)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Projects["DEMO"].Experiments; len(got) != 2 || got[0].Name != "live-v1" || got[1].Name != "independent" {
		t.Fatalf("experiments = %+v; want both declarations", got)
	}
}

func TestHashExperimentRefusesWeightsOutsideBothClientsRange(t *testing.T) {
	block := "{live-v1: {mode: hash, unit: issue, starts_at: 2026-09-22T12:00:00Z, variants: [{name: current, weight: 4503599627370496}, {name: rewrite, weight: 4503599627370496}]}}"
	_, err := Load(writeConfigFile(t, experimentsFile(block, "")), noEnv)
	if err == nil || !strings.Contains(err.Error(), "hash weights must total at most 9007199254740991") {
		t.Fatalf("config check = %v; want refusal of weights outside the shared range", err)
	}
}

func TestTimeScopedOnAcceptsOneShippedVariant(t *testing.T) {
	t.Parallel()
	cfg, err := Load(writeConfigFile(t, experimentsFile(`{
		shipment: {mode: on, unit: issue, starts_at: 2026-09-22T14:00:00Z,
			on_variant: shipped, variants: [{name: shipped}]}
	}`, "")), noEnv)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Projects["DEMO"].Experiments; len(got) != 1 || got[0].OnVariant != "shipped" ||
		got[0].StartsAt != time.Date(2026, 9, 22, 14, 0, 0, 0, time.UTC) {
		t.Fatalf("experiments = %+v; want only the scheduled shipped variant", got)
	}
}
