package config

import (
	"strings"
	"testing"
)

func TestHashExperimentRequiresAnIssueUnit(t *testing.T) {
	for _, tc := range []struct {
		name, fields, refusal string
	}{
		{name: "per issue", fields: "unit: issue, "},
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

func TestHashExperimentRefusesWeightsOutsideBothClientsRange(t *testing.T) {
	block := "{live-v1: {mode: hash, unit: issue, variants: [{name: current, weight: 4503599627370496}, {name: rewrite, weight: 4503599627370496}]}}"
	_, err := Load(writeConfigFile(t, experimentsFile(block, "")), noEnv)
	if err == nil || !strings.Contains(err.Error(), "hash weights must total at most 9007199254740991") {
		t.Fatalf("config check = %v; want refusal of weights outside the shared range", err)
	}
}
