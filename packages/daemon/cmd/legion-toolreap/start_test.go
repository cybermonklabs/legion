//go:build linux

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

// The executor starts a reaper for each session generation it opens, so every reaper start is on
// a session's first tool call. The reaper links the process policy alone: the Postgres, NATS,
// Kubernetes and Envoy clients that package fault's other policies import would run their package
// initializers, and load their code, at every start.
func TestTheReaperStartsWithoutTheServiceClients(t *testing.T) {
	t.Parallel()
	binary := os.Getenv("LEGION_TEST_TOOLREAP")
	if binary == "" {
		t.Skip("LEGION_TEST_TOOLREAP names no reaper binary")
	}
	if !filepath.IsAbs(binary) {
		path, err := testbuild.Runfile(os.Getenv("TEST_SRCDIR"), binary)
		if err != nil {
			t.Fatal(err)
		}
		binary = path
	}
	cmd := exec.Command(binary)
	cmd.Env = []string{"GODEBUG=inittrace=1"}
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("the reaper started with no socket named:\n%s", out)
	}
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
				t.Errorf("the reaper initializes %s at every start", pkg)
			}
		}
	}
}
