package slotwait

import (
	"flag"
	"os"
	"testing"
)

var frames = os.Stdout

func ForSlot(t testing.TB, wait func()) {
	if verbosity := flag.Lookup("test.v"); verbosity == nil || verbosity.Value.String() != "test2json" {
		wait()
		return
	}
	name := t.Name()
	_, _ = frames.WriteString("\x16=== WAIT  " + name + "\n")
	defer func() { _, _ = frames.WriteString("\x16=== WAKE  " + name + "\n") }()
	wait()
}
