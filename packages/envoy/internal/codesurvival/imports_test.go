package codesurvival

import (
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
)

// forbiddenImports is every package the measurement must not reach at any depth: the network, a
// process and a database are the job's, which hands the measurement each patch.
var forbiddenImports = []string{"net", "net/http", "os/exec", "database/sql"}

// go list -deps lists the package's whole import graph, its tests' imports aside. When
// ENVOY_TEST_GO_OVERLAY is set, go list reads the overlay too, so a probe can add an import
// without editing the tree. A listing without this package, or with no package of the standard
// library, read nothing this test can judge (a checkout directory of another package, say), and
// fails as UNKNOWN.
func TestThePackageImportsTheStandardLibraryAloneAndNoNetworkProcessOrStore(t *testing.T) {
	t.Parallel()
	const self = "github.com/sjawhar/envoy/internal/codesurvival"
	args := []string{"list", "-deps", "-f", "{{.ImportPath}} {{.Standard}}"}
	if overlay := os.Getenv("ENVOY_TEST_GO_OVERLAY"); overlay != "" {
		args = append(args, "-overlay", overlay)
	}
	list := exec.Command("go", append(args, ".")...)
	list.Dir = testcheckout.Dir(t)
	out, err := list.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			t.Fatalf("go list -deps: %v: %s", err, exit.Stderr)
		}
		t.Fatalf("go list -deps: %v", err)
	}
	standard := map[string]bool{}
	standards := 0
	for line := range strings.Lines(string(out)) {
		path, isStandard, found := strings.Cut(strings.TrimSpace(line), " ")
		if !found {
			t.Fatalf("go list printed %q, want an import path and whether it is standard", line)
		}
		standard[path] = isStandard == "true"
		if standard[path] {
			standards++
		}
	}
	if _, listed := standard[self]; !listed || standards == 0 {
		t.Fatalf("UNKNOWN: go list -deps in %s listed %d packages, %d of the standard library, and %s among them: %t",
			list.Dir, len(standard), standards, self, listed)
	}
	for path, isStandard := range standard {
		if path != self && !isStandard {
			t.Errorf("the package reaches %s, which is not of Go's standard library", path)
		}
	}
	for _, path := range forbiddenImports {
		if _, reached := standard[path]; reached {
			t.Errorf("the package reaches %s", path)
		}
	}
}
