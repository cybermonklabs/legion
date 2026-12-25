package main

import (
	"os"
	"testing"
)

func skipOutsideCI(t *testing.T, reason string) {
	t.Helper()
	if os.Getenv("GITHUB_ACTIONS") == "true" {
		t.Fatalf("the CI job runs each row, and this one cannot make its state here: %s", reason)
		return
	}
	t.Skip(reason)
}
