package main

import (
	"os/exec"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
	"github.com/sjawhar/envoy/testgo"
)

// The listener links no package of Dispatch's store and no PostgreSQL driver: the edge reads a
// broker token's projects as the list the token carries and asks nothing of
// internal/dispatch/access. A listing that names no package, the listener among them, has read
// nothing and fails as UNKNOWN.
func TestEdgeListenerLinksNoDispatchStore(t *testing.T) {
	t.Parallel()
	const self = "github.com/sjawhar/envoy/cmd/listener"
	list := exec.Command("go", "list", "-deps", "-f", "{{.ImportPath}}", ".")
	list.Dir = testcheckout.Dir(t)
	out, err := testgo.Output(list)
	if err != nil {
		t.Fatalf("go list -deps: %v", err)
	}
	listed, found := 0, false
	for line := range strings.Lines(string(out)) {
		path := strings.TrimSpace(line)
		listed++
		switch {
		case path == self:
			found = true
		case path == "github.com/sjawhar/envoy/internal/dispatch/store", strings.HasPrefix(path, "github.com/jackc/pgx"):
			t.Errorf("the listener links %s", path)
		}
	}
	if listed == 0 || !found {
		t.Fatalf("UNKNOWN: go list -deps listed %d packages and %s among them: %t", listed, self, found)
	}
}
