package githubtest

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/sjawhar/envoy/programfile"
)

type ShimConfig struct {
	GH     string `json:"gh"`
	Socket string `json:"socket"`
}

func GhShimBinary(t testing.TB) string {
	t.Helper()
	if relative := os.Getenv("LEGION_TEST_GHSHIM"); relative != "" {
		if filepath.IsAbs(relative) {
			return relative
		}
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
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build the gh shim: %v\n%s", err, out)
	}
	return binary
}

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
