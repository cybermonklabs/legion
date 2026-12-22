package main

import (
	"fmt"
	"os"
	"time"

	"github.com/sjawhar/legion/daemon/internal/programbound"
)

// Bazel links this file only into the test fixture. The real main runs with the test
// deadline from the file beside the executable. An empty file means no deadline.
func init() {
	self, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, "legion CLI fixture: resolve executable:", err)
		os.Exit(2)
	}
	path := self + ".deadline"
	data, err := os.ReadFile(path)
	if err == nil && len(data) != 0 {
		var deadline time.Time
		deadline, err = time.Parse(time.RFC3339Nano, string(data))
		if err == nil {
			programbound.SetDeadline(deadline)
		}
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "legion CLI fixture: read deadline %s: %v\n", path, err)
		os.Exit(2)
	}
}
