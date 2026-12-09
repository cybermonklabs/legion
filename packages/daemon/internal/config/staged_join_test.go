package config

import (
	"strings"
	"testing"
)

func TestAJoinedDefaultStepsEntryIsRefusedUntilJoinsAreEnabled(t *testing.T) {
	for _, joined := range []string{"tester+reviewer", "reviewer+tester"} {
		t.Run(joined, func(t *testing.T) {
			cfg, err := Load(writeConfigFile(t, defaultStepsFile("{default_steps: [implementer, "+joined+", acceptance:owner]}")), noEnv)
			if err == nil || !strings.HasPrefix(err.Error(), "projects.ACME.default_steps: ") ||
				!strings.HasSuffix(err.Error(), "This release of Legion does not carry it out yet.") {
				t.Fatalf("joined default_steps loader refusal = %v, want projects.ACME.default_steps and a reason ending with %q; configuration = %+v", err, "This release of Legion does not carry it out yet.", cfg)
			}
		})
	}
}
