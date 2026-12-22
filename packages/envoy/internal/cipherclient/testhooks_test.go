package cipherclient

import (
	_ "embed"
	"go/build/constraint"
	"strings"
	"testing"
)

// testHooksSource is testhooks.go as the build reads it, so the test below reads the constraint
// that decides which builds hold StretchTimeoutsForTest.
//
//go:embed testhooks.go
var testHooksSource string

// TestTheTestHooksAreOnlyInTheTaggedBuild: testhooks.go, which holds StretchTimeoutsForTest, has
// one //go:build line, before its package clause, that no untagged build satisfies and that the tag
// cipher_test_backoff alone satisfies. So only agent-secrets' test-only build has the setter, and
// no other caller of this package can raise its timeouts.
func TestTheTestHooksAreOnlyInTheTaggedBuild(t *testing.T) {
	var lines []string
	for _, line := range strings.Split(testHooksSource, "\n") {
		if strings.HasPrefix(line, "package ") {
			break
		}
		if constraint.IsGoBuild(line) {
			lines = append(lines, line)
		}
	}
	if len(lines) != 1 {
		t.Fatalf("testhooks.go has %d //go:build lines before its package clause (%q), want one", len(lines), lines)
	}
	expr, err := constraint.Parse(lines[0])
	if err != nil {
		t.Fatalf("testhooks.go's %q does not parse: %v", lines[0], err)
	}
	if expr.Eval(func(string) bool { return false }) {
		t.Errorf("testhooks.go's %q holds in a build with no tags, want it to hold only with cipher_test_backoff", lines[0])
	}
	if !expr.Eval(func(tag string) bool { return tag == "cipher_test_backoff" }) {
		t.Errorf("testhooks.go's %q does not hold with cipher_test_backoff, the tag of agent-secrets' test-only build", lines[0])
	}
}
