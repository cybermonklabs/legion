package main

import (
	"os"
	"regexp"
	"strconv"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func TestTheREADMEStatesTheServersAbortBound(t *testing.T) {
	t.Parallel()
	readme, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatalf("read the server's README: %v", err)
	}
	pattern := regexp.MustCompile(`within (\d+(?:\.\d+)?) s \(the abort bound\)`)
	match := pattern.FindSubmatch(readme)
	if match == nil {
		t.Fatalf("the server's README states no abort bound")
	}
	seconds, err := strconv.ParseFloat(string(match[1]), 64)
	if err != nil {
		t.Fatalf("read the README's abort bound %q: %v", match[1], err)
	}
	bound := time.Duration(seconds * float64(time.Second))
	if bound != store.AbortedStatementBound {
		t.Errorf("the README's abort bound is %s and AbortedStatementBound is %s, want them equal", bound, store.AbortedStatementBound)
	}
	if bound < 2800*time.Millisecond {
		t.Errorf("the abort bound is %s, below the slowest measured cancel of 2.8 s", bound)
	}
}
