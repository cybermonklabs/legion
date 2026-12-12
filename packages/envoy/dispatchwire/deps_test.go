package dispatchwire_test

import (
	"os/exec"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
)

// dispatchwire imports the standard library alone, so every package of the module, a client as
// well as the server and its migrations' tests, can read the key rule without linking any of
// Dispatch. A listing that names no package, this one included, has read nothing and fails as
// UNKNOWN.
func TestDispatchwireImportsOnlyTheStandardLibrary(t *testing.T) {
	t.Parallel()
	const self = "github.com/sjawhar/envoy/dispatchwire"
	list := exec.Command("go", "list", "-deps", "-f", "{{.ImportPath}} {{.Standard}}", ".")
	list.Dir = testcheckout.Dir(t)
	out, err := list.Output()
	if err != nil {
		t.Fatalf("go list -deps: %v", err)
	}
	listed, found := 0, false
	for line := range strings.Lines(string(out)) {
		path, standard, ok := strings.Cut(strings.TrimSpace(line), " ")
		if !ok {
			t.Fatalf("go list printed %q, want an import path and whether it is standard", line)
		}
		listed++
		switch {
		case path == self:
			found = true
		case standard != "true":
			t.Errorf("dispatchwire imports %s, which is not of the standard library", path)
		}
	}
	if listed == 0 || !found {
		t.Fatalf("UNKNOWN: go list -deps listed %d packages and %s among them: %t", listed, self, found)
	}
}
