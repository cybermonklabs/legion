package main

import (
	"bytes"
	"fmt"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/legion/daemon/internal/programbound"
)

// Bazel links this file only into the test fixture. The real main runs with the test
// deadline, per-wait span and reserve from the file beside the executable. An empty file
// keeps the product's bounds.
func init() {
	self, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, "legion CLI fixture: resolve executable:", err)
		os.Exit(2)
	}
	switch os.Getenv("LEGION_TEST_FIXTURE_SIGTERM_HANDLER") {
	case "notify":
		caught := make(chan os.Signal, 1)
		signal.Notify(caught, syscall.SIGTERM)
		signal.Stop(caught)
	case "ignore":
		signal.Ignore(syscall.SIGTERM)
		signal.Reset(syscall.SIGTERM)
	}
	_, statErr := os.Stat(self + ".exec")
	handOffHeld := statErr == nil
	beforeForwardExec = func() {
		if handler := sigtermHandler(); handler != "" {
			fmt.Fprintf(os.Stderr, "legion CLI fixture: the CLI %s before the hand-off to legiond\n", handler)
			os.Exit(2)
		}
		if handOffHeld {
			_, _ = os.ReadFile(self + ".exec")
		}
	}
	path := self + ".deadline"
	data, err := os.ReadFile(path)
	if err == nil && len(data) != 0 {
		end, rest, _ := strings.Cut(string(data), "\n")
		within, spare, _ := strings.Cut(rest, "\n")
		var deadline time.Time
		deadline, err = time.Parse(time.RFC3339Nano, end)
		if err == nil {
			span, spanErr := time.ParseDuration(within)
			if spanErr != nil || span <= 0 {
				err = fmt.Errorf("the span %q is no positive duration", within)
			} else if reserve, reserveErr := time.ParseDuration(spare); reserveErr != nil || reserve < 0 {
				err = fmt.Errorf("the reserve %q is no nonnegative duration", spare)
			} else {
				programbound.SetDeadline(deadline, span, reserve)
			}
		}
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "legion CLI fixture: read wait bounds %s: %v\n", path, err)
		os.Exit(2)
	}
}

func sigtermHandler() string {
	if signal.Ignored(syscall.SIGTERM) {
		return "ignored SIGTERM"
	}
	for size := 1 << 16; ; size *= 2 {
		stacks := make([]byte, size)
		if n := runtime.Stack(stacks, true); n < size {
			if bytes.Contains(stacks[:n], []byte("\nos/signal.loop(")) {
				return "watched a signal with os/signal"
			}
			return ""
		}
	}
}
