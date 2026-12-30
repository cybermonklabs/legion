package main

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/processor"
)

func TestTheServersFirstLogLineNamesItsProcessor(t *testing.T) {
	t.Parallel()
	noDatabase := map[string]string{"DATABASE_URL": ""}
	code, _, logged := runReleaseCommand(t, noDatabase)
	if code == 0 {
		t.Fatalf("a server with no database exited 0, want its start refused:\n%s", logged)
	}
	first, _, _ := strings.Cut(logged, "\n")
	_, name, found := strings.Cut(first, `msg="dispatch: starting" processor=`)
	if got := strings.Trim(name, `"`); !found || got != processor.Name() {
		t.Errorf("the server's first log line is %q, want it to name the processor %q:\n%s", first, processor.Name(), logged)
	}
}
