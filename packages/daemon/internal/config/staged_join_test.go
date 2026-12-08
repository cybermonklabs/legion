package config

import (
	"strings"
	"testing"
)

func TestAJoinedDefaultStepsEntryIsRefusedUntilJoinsAreEnabled(t *testing.T) {
	for _, joined := range []string{"tester+reviewer", "reviewer+tester"} {
		t.Run(joined, func(t *testing.T) {
			cfg, err := Load(writeConfigFile(t, defaultStepsFile("{default_steps: [implementer, "+joined+", acceptance:owner]}")), noEnv)
			want := "projects.ACME.default_steps: task default runs the steps " + joined + " together, at steps 2 to 3. This release of Legion does not carry it out yet."
			if err == nil || err.Error() != want || !strings.HasSuffix(err.Error(), "This release of Legion does not carry it out yet.") {
				t.Fatalf("joined default_steps loader refusal = %v, want %q; configuration = %+v", err, want, cfg)
			}
		})
	}
}
