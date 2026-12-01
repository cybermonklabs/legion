package config

import (
	"strings"
	"testing"
)

// TestAnswersRunnerSocket holds the optional path to the loader's absolute-path contract.
func TestAnswersRunnerSocket(t *testing.T) {
	for _, row := range []struct{ name, yaml, want string }{
		{"set", "  runner_socket: /run/legion-answers/runner.sock\n", "/run/legion-answers/runner.sock"},
		{"unset", "", ""},
		{"relative", "  runner_socket: run/runner.sock\n", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			cfg, err := LoadForValidation(writeAnswersFile(t, minimalFile+answersBlock(anthropicByFile, opusPrice, row.yaml)), noEnv)
			if row.name == "relative" {
				if err == nil || !strings.Contains(err.Error(), "answers.runner_socket must be an absolute path") {
					t.Fatalf("relative runner_socket: %v", err)
				}
				return
			}
			if err != nil || cfg.Answers == nil || cfg.Answers.RunnerSocket != row.want {
				t.Fatalf("answers = %+v, error = %v; want RunnerSocket %q", cfg.Answers, err, row.want)
			}
		})
	}
}
