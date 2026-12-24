package main

import (
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/programbound"
)

// Bazel links this file only into the test fixture. The real main runs with the test
// deadline and per-wait span from the file beside the executable. An empty file keeps the
// product's bounds.
func init() {
	self, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, "legion CLI fixture: resolve executable:", err)
		os.Exit(2)
	}
	if _, err := os.Stat(self + ".exec"); err == nil {
		beforeForwardExec = func() { _, _ = os.ReadFile(self + ".exec") }
	}
	path := self + ".deadline"
	data, err := os.ReadFile(path)
	if err == nil && len(data) != 0 {
		end, within, _ := strings.Cut(string(data), "\n")
		var deadline time.Time
		deadline, err = time.Parse(time.RFC3339Nano, end)
		if err == nil {
			span, spanErr := time.ParseDuration(within)
			if spanErr != nil || span <= 0 {
				err = fmt.Errorf("the span %q is no positive duration", within)
			} else {
				programbound.SetDeadline(deadline, span)
			}
		}
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "legion CLI fixture: read wait bounds %s: %v\n", path, err)
		os.Exit(2)
	}
}
