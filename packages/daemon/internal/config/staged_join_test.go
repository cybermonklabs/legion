package config

import "testing"

func TestAJoinedDefaultStepsEntryIsAccepted(t *testing.T) {
	for _, joined := range []string{"tester+reviewer", "reviewer+tester"} {
		t.Run(joined, func(t *testing.T) {
			cfg, err := Load(writeConfigFile(t, defaultStepsFile("{default_steps: [implementer, "+joined+", acceptance:owner]}")), noEnv)
			if err != nil {
				t.Fatalf("joined default_steps refused: %v", err)
			}
			steps := cfg.Projects["ACME"].RunsByDefault()
			if len(steps) != 4 || steps[1].Together || !steps[2].Together {
				t.Fatalf("joined default_steps = %+v, want steps 2 and 3 joined", steps)
			}
		})
	}
}
