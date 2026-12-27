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

// TestTheTestHooksAreOnlyInTheTaggedBuild: testhooks.go, which holds StretchTimeoutsForTest, has one
// //go:build line, before its package clause, and it is exactly the tag cipher_test_backoff. So
// only agent-secrets' test-only build has the setter, and no other caller of this package can
// raise its timeouts.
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
	// Exactly the one tag, so no platform's or release's tag, which an ordinary build sets, can
	// satisfy it as an alternative (cipher_test_backoff || linux would hold on every Linux build).
	if tag, ok := expr.(*constraint.TagExpr); !ok || tag.Tag != "cipher_test_backoff" {
		t.Errorf("testhooks.go's %q is not exactly the tag cipher_test_backoff, so a build without that tag could hold the setter", lines[0])
	}
}
