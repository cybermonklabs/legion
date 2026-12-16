package config

import (
	"strings"
	"testing"
)

// rerun_fresh_after is how many times in a row a step runs again before its start begins a fresh
// session of its claim (design row 4 of dispatch://INFRA-3570). A file that names none runs on 5,
// and a file's own positive number is taken as it is.
func TestRerunFreshAfterDefaultsToFiveAndTakesTheFilesNumber(t *testing.T) {
	for _, tc := range []struct {
		name, extra string
		want        int
	}{
		{"no key", "", 5},
		{"the file's 2", "rerun_fresh_after: 2\n", 2},
		{"the file's 1", "rerun_fresh_after: 1\n", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := Load(writeConfigFile(t, minimalFile+tc.extra), noEnv)
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if cfg.RerunFreshAfter != tc.want {
				t.Errorf("RerunFreshAfter = %d, want %d", cfg.RerunFreshAfter, tc.want)
			}
		})
	}
}

// A value below 1 is refused naming the key, so no file turns the fresh start off (the core reads
// 0 as never, which only its own zero value gives), and neither does a number that is not whole.
func TestRerunFreshAfterRefusesAValueBelowOne(t *testing.T) {
	for _, line := range []string{"rerun_fresh_after: 0", "rerun_fresh_after: -1", "rerun_fresh_after: 2.5"} {
		t.Run(line, func(t *testing.T) {
			_, err := Load(writeConfigFile(t, minimalFile+line+"\n"), noEnv)
			if err == nil {
				t.Fatalf("Load of %q succeeded, want a refusal naming rerun_fresh_after", line)
			}
			if !strings.Contains(err.Error(), "rerun_fresh_after") {
				t.Errorf("Load error = %q, want it to name rerun_fresh_after", err.Error())
			}
		})
	}
}
