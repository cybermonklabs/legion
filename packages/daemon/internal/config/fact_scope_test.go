package config

import (
	"strings"
	"testing"
)

func TestFactScopeDefaultsToTreeAndRefusesUnknownValues(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, line, want string }{
		{"default", "", "tree"},
		{"tree", "fact_scope: tree\n", "tree"},
		{"serial", "fact_scope: serial\n", "serial"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := Load(writeConfigFile(t, minimalFile+tc.line), noEnv)
			if err != nil {
				t.Fatal(err)
			}
			if cfg.FactScope != tc.want {
				t.Fatalf("FactScope = %q, want %q", cfg.FactScope, tc.want)
			}
		})
	}
	for _, bad := range []string{"shared", "exclusive", "TREE"} {
		_, err := Load(writeConfigFile(t, minimalFile+"fact_scope: "+bad+"\n"), noEnv)
		if err == nil || !strings.Contains(err.Error(), "fact_scope") {
			t.Errorf("fact_scope %q: %v, want refusal naming the key", bad, err)
		}
	}
}
