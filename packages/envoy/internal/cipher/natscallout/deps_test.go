//go:build unix

package natscallout

import (
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/testcheckout"
	"github.com/cybermonklabs/legion/packages/envoy/testgo"
)

// The grant packages, the layout's declaration and its reviewed data, this auth service and its
// configuration link no nats-server: the broker, Dispatch, the listener and dispatch-grant import
// them, so the server's package would ride into each of those binaries. Only the layout's verifier,
// which none of them imports, links the server's subject helpers. It reads go list's dependencies
// of each of the five packages, from this package's directory of the checkout; a listing that
// names one of them not at all has read nothing of it, and fails as UNKNOWN.
func TestTheGrantPackagesLinkNoNatsServer(t *testing.T) {
	t.Parallel()
	const server = "github.com/nats-io/nats-server/v2/server"
	roots := map[string]string{
		"../../../natsgrant":           "github.com/cybermonklabs/legion/packages/envoy/natsgrant",
		"../../../natslayout":          "github.com/cybermonklabs/legion/packages/envoy/natslayout",
		"../../../natslayout/reviewed": "github.com/cybermonklabs/legion/packages/envoy/natslayout/reviewed",
		".":                            "github.com/cybermonklabs/legion/packages/envoy/internal/cipher/natscallout",
		"../config":                    "github.com/cybermonklabs/legion/packages/envoy/internal/cipher/config",
	}
	dirs := make([]string, 0, len(roots))
	for dir := range roots {
		dirs = append(dirs, dir)
	}
	slices.Sort(dirs)
	list := exec.Command("go", append([]string{"list", "-f", "{{.ImportPath}}{{range .Deps}} {{.}}{{end}}"}, dirs...)...)
	list.Dir = testcheckout.Dir(t)
	out, err := testgo.Output(list)
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	deps := map[string][]string{}
	for line := range strings.Lines(string(out)) {
		fields := strings.Fields(line)
		if len(fields) > 0 {
			deps[fields[0]] = fields[1:]
		}
	}
	for _, dir := range dirs {
		path := roots[dir]
		listed, found := deps[path]
		if !found {
			t.Fatalf("UNKNOWN: go list named %d packages and not %s", len(deps), path)
		}
		if slices.Contains(listed, server) {
			t.Errorf("%s links %s", path, server)
		}
	}
}
