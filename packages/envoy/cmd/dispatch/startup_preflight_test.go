package main

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/processor"
)

func TestTheServersFirstLogLineNamesItsProcessor(t *testing.T) {
	t.Parallel()
	const noDatabase = ""
	code, output := runDispatchCommand(t, cmdtest.Build(t, "envoy-dispatch", serverTag), noDatabase)
	if code == 0 {
		t.Fatalf("a server with no database exited 0, want its start refused:\n%s", output)
	}
	first, _, _ := strings.Cut(output, "\n")
	_, name, found := strings.Cut(first, `msg="dispatch: starting" processor=`)
	if got := strings.Trim(name, `"`); !found || got != processor.Name() {
		t.Errorf("the server's first log line is %q, want it to name the processor %q:\n%s", first, processor.Name(), output)
	}
}
