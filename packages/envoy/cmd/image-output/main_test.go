package main

import "testing"

func TestImageOutputRejectsIncompleteArguments(t *testing.T) {
	for _, args := range [][]string{
		nil,
		{"load"},
		{"verify"},
		{"verify", "--archive", "archive.tar", "--identity", "identity.json", "extra"},
		{"build", "--archive", "archive.tar", "--identity", "identity.json"},
		{"build", "--archive", "archive.tar", "--identity", "identity.json", "--root", ".bazelrc", "--file", "Dockerfile", "--buildkit-workflow", "workflow.yaml", "--base-archive", "base.tar"},
	} {
		if err := run(args); err == nil {
			t.Errorf("run(%q) accepted incomplete arguments", args)
		}
	}
}
