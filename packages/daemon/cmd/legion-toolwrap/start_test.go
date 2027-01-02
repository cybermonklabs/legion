package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testbuild"
)

// The tool wrapper starts once for each tool call. It links the process policy alone: the
// Postgres, NATS, Kubernetes and Envoy clients that package fault's other policies import would
// run their package initializers, and load their code, at every call.
func TestTheToolWrapperStartsWithoutTheServiceClients(t *testing.T) {
	t.Parallel()
	bin := os.Getenv("LEGION_TEST_TOOLWRAP")
	if bin == "" {
		t.Skip("LEGION_TEST_TOOLWRAP names no tool wrapper binary")
	}
	if !filepath.IsAbs(bin) {
		path, err := testbuild.Runfile(os.Getenv("TEST_SRCDIR"), bin)
		if err != nil {
			t.Fatal(err)
		}
		bin = path
	}
	cmd := exec.Command(bin)
	cmd.Env = []string{"GODEBUG=inittrace=1"}
	out, _ := cmd.CombinedOutput()
	var inits []string
	for line := range strings.Lines(string(out)) {
		if fields := strings.Fields(line); len(fields) > 1 && fields[0] == "init" {
			inits = append(inits, fields[1])
		}
	}
	if !slices.Contains(inits, "runtime") {
		t.Fatalf("GODEBUG=inittrace=1 traced no runtime initializer, so it would trace no other either:\n%s", out)
	}
	for _, pkg := range inits {
		for _, client := range []string{"github.com/jackc/pgx", "github.com/nats-io/", "k8s.io/", "github.com/sjawhar/envoy/"} {
			if strings.HasPrefix(pkg, client) {
				t.Errorf("the tool wrapper initializes %s at every call", pkg)
			}
		}
	}
}
