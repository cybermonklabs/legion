package settingnames

import (
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/testcheckout"
)

// The names live apart from the broker's configuration so that a reader of a name, such as the
// reference generator or another repository's image check, takes no other Envoy package with it.
func TestThePackageReachesNoOtherEnvoyPackage(t *testing.T) {
	t.Parallel()
	const self = "github.com/cybermonklabs/legion/packages/envoy/internal/cipher/settingnames"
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
	reached := map[string]bool{}
	for line := range strings.Lines(string(out)) {
		path, isStandard, found := strings.Cut(strings.TrimSpace(line), " ")
		if !found {
			t.Fatalf("go list printed %q, want an import path and whether it is standard", line)
		}
		reached[path] = isStandard == "true"
	}
	if _, listed := reached[self]; !listed {
		t.Fatalf("UNKNOWN: go list -deps in %s listed %d packages and not %s itself", list.Dir, len(reached), self)
	}
	for path, isStandard := range reached {
		if path != self && !isStandard {
			t.Errorf("the package reaches %s, which is not of Go's standard library", path)
		}
	}
}
