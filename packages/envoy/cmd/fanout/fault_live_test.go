//go:build natslive

package main

import (
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
)

// TestMain runs the package's tests through cmdtest.Main, which makes the directory the tests
// build envoy-fanout into (cmdtest.Build) and removes it once they end.
func TestMain(m *testing.M) { os.Exit(cmdtest.Main(m)) }

// faultVariable is the omitted-source fault's linker variable (fault_envoyfanoutfault.go), as the
// linker names its symbol.
const faultVariable = "github.com/sjawhar/envoy/internal/fanout/service.omittedSubjects"

// A build of the program with no build tag, as the Envoy image builds it, links no part of the
// omitted-source fault: its symbols hold no fault variable, so no -X flag can arm one. A build
// with the fault's tag, envoyfanoutfault, links it, so the symbol the test looks for is the one
// the fault's build holds.
func TestAReleaseBuildLinksNoOmittedSourceFault(t *testing.T) {
	for _, build := range []struct {
		what, binary string
		linked       bool
	}{
		{"the release build", cmdtest.Build(t, name), false},
		{"the build tagged envoyfanoutfault", cmdtest.Build(t, name+"-omitted-source-fault", "envoyfanoutfault"), true},
	} {
		if linked := symbols(t, build.binary)[faultVariable]; linked != build.linked {
			t.Errorf("%s of %s links %s: %t, want %t", build.what, name, faultVariable, linked, build.linked)
		}
	}
}

// symbols are the names of the symbols binary holds, as go tool nm lists them.
func symbols(t *testing.T, binary string) map[string]bool {
	t.Helper()
	out, err := exec.Command("go", "tool", "nm", binary).Output()
	if err != nil {
		t.Fatalf("go tool nm %s: %v", binary, err)
	}
	names := map[string]bool{}
	for line := range strings.SplitSeq(string(out), "\n") {
		if fields := strings.Fields(line); len(fields) >= 3 {
			names[fields[len(fields)-1]] = true
		}
	}
	return names
}
