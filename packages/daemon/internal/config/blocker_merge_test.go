package config

import (
	"strings"
	"testing"
)

func TestProjectBlockerMergeIsOffUnlessEnabled(t *testing.T) {
	for _, tc := range []struct { value string; want bool }{{"", false}, {"false", false}, {"true", true}} {
		t.Run(tc.value, func(t *testing.T) {
			body := minimalFile
			if tc.value != "" { body = strings.Replace(body, "  DEMO: {}\n", "  DEMO: {blocker_merge: "+tc.value+"}\n", 1) }
			cfg, err := LoadForValidation(writeConfigFile(t, body), noEnv)
			if err != nil { t.Fatal(err) }
			if got := cfg.Projects["DEMO"].BlockerMerge; got != tc.want { t.Fatalf("BlockerMerge = %t, want %t", got, tc.want) }
		})
	}
	body := strings.Replace(minimalFile, "  DEMO: {}\n", "  DEMO: {blocker_merge: yes-please}\n", 1)
	if _, err := LoadForValidation(writeConfigFile(t, body), noEnv); err == nil || err.Error() != "projects.DEMO.blocker_merge must be true or false" { t.Fatalf("type refusal = %v", err) }
}
