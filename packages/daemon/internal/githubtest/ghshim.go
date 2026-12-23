package githubtest

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/sjawhar/envoy/programfile"
	"github.com/sjawhar/envoy/testgo"
)

// ShimConfig is ghshim.json, which the gh shim (cmd/ghshim) reads beside its own executable.
type ShimConfig struct {
	GH     string `json:"gh"`     // the real gh the shim runs
	Socket string `json:"socket"` // the World's socket, gh's http_unix_socket
}

// GhShimBinary is the gh shim (cmd/ghshim): under Bazel the runfile LEGION_TEST_GHSHIM names, which
// the target that runs it declares; outside Bazel, one this call builds from this checkout.
func GhShimBinary(t testing.TB) string {
	t.Helper()
	if relative := os.Getenv("LEGION_TEST_GHSHIM"); relative != "" {
		root := os.Getenv("TEST_SRCDIR")
		if root == "" {
			t.Fatalf("LEGION_TEST_GHSHIM is %s, a runfile path, and TEST_SRCDIR is unset", relative)
		}
		return filepath.Join(root, filepath.FromSlash(relative))
	}
	if os.Getenv("TEST_SRCDIR") != "" {
		t.Fatal("LEGION_TEST_GHSHIM is unset under Bazel: the target declares //packages/daemon/internal/githubtest/cmd/ghshim and names it")
	}
	binary := filepath.Join(t.TempDir(), "ghshim")
	build := exec.Command("go", "build", "-o", binary, "github.com/sjawhar/legion/daemon/internal/githubtest/cmd/ghshim")
	if _, err := testgo.Output(build); err != nil {
		t.Fatalf("build the gh shim: %v", err)
	}
	return binary
}

// Gh writes, in a directory of its own, the gh a test names as the daemon's gh (LEGION_GH_PATH):
// a copy of the shim binary named gh, with the ghshim.json beside it that sends the real gh to this
// World's socket. It returns that gh's path.
func (w *World) Gh(t testing.TB, shim, gh string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "gh")
	copyExecutable(t, shim, path)
	config, err := json.Marshal(ShimConfig{GH: gh, Socket: w.Socket()})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ghshim.json"), config, 0o644); err != nil {
		t.Fatalf("write ghshim.json: %v", err)
	}
	return path
}

// copyExecutable copies the file from to the executable file to.
func copyExecutable(t testing.TB, from, to string) {
	t.Helper()
	in, err := os.Open(from)
	if err != nil {
		t.Fatalf("open %s: %v", from, err)
	}
	defer in.Close()
	if err := programfile.Write(to, os.O_EXCL, 0o755, in); err != nil {
		t.Fatalf("copy %s to %s: %v", from, to, err)
	}
}
