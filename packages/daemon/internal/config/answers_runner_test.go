package config

import "testing"

// TestAnswersRunnerSocket checks how the loader records an absolute or absent socket path.
func TestAnswersRunnerSocket(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, yaml, want string }{
		{"set", "  runner_socket: /run/legion-answers/runner.sock\n", "/run/legion-answers/runner.sock"},
		{"unset", "", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			cfg, err := LoadForValidation(writeAnswersFile(t, minimalFile+answersBlock(anthropicByFile, opusPrice, row.yaml)), noEnv)
			if err != nil || cfg.Answers == nil || cfg.Answers.RunnerSocket != row.want {
				t.Fatalf("answers = %+v, error = %v; want RunnerSocket %q", cfg.Answers, err, row.want)
			}
		})
	}
}
