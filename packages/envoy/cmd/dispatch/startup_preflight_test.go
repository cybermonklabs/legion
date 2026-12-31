package main

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/processor"
)

func TestTheServersFirstLogLineNamesItsProcessor(t *testing.T) {
	t.Parallel()
	noDatabase := map[string]string{"DATABASE_URL": ""}
	code, _, logged := runReleaseCommand(t, noDatabase)
	if code == 0 {
		t.Fatalf("a server with no database exited 0, want its start refused:\n%s", logged)
	}
	first, _, _ := strings.Cut(logged, "\n")
	if want := logLine("dispatch: starting", "processor", processor.Name()); !want.in(first + "\n") {
		t.Errorf("the server's first log line is %q, want %s:\n%s", first, want, logged)
	}
}
