package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
)

func TestOpenAPICommand(t *testing.T) {
	t.Parallel()
	binary := cmdtest.Build(t, "envoy-dispatch")

	for _, want := range renderDispatchOpenAPI(t) {
		t.Run(fmt.Sprintf("v%d", want.Version), func(t *testing.T) {
			version := fmt.Sprint(want.Version)
			dir := t.TempDir()
			path := filepath.Join(dir, "openapi.json")
			run := func(status int, args ...string) (string, string) {
				t.Helper()
				return runOpenAPICommand(t, binary, dir, status, append([]string{"--version", version}, args...)...)
			}
			_, stderr := run(1, "--out", path, "--check")
			if !strings.Contains(stderr, path) {
				t.Fatalf("missing file not named: %s", stderr)
			}
			const stale = "{\"stale\": true}\n"
			if err := os.WriteFile(path, []byte(stale), 0o644); err != nil {
				t.Fatal(err)
			}
			diff, stderr := run(1, "--out", path, "--check")
			if !strings.Contains(diff, "--- "+path+"\n") || !strings.Contains(diff, "-"+stale) ||
				!strings.Contains(diff, `+  "openapi": "3.1.0"`) || !strings.Contains(stderr, path+" is stale") {
				t.Fatalf("stale file did not produce the expected unified diff and error (diff: %d bytes, stderr: %q)", len(diff), stderr)
			}
			if got, err := os.ReadFile(path); err != nil || string(got) != stale {
				t.Fatalf("--check rewrote its input (read error: %v)", err)
			}

			run(0, "--out", path)
			if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, want.Bytes) {
				t.Fatalf("file output differs from the in-memory v%s document: %d vs %d bytes (read error: %v)", version, len(got), len(want.Bytes), err)
			}
			checkOpenAPICommandOutput(t, binary, want.Version, path)
		})
	}

	for _, row := range []struct {
		name string
		args []string
		flag string
	}{
		{"bare command", nil, "--version"},
		{"bare check", []string{"--check"}, "--version"},
		{"no output", []string{"--version", "2"}, "--out"},
		{"no version", []string{"--out", "-"}, "--version"},
		{"invalid version", []string{"--version", "3", "--out", "-"}, "--version"},
		{"check stdout", []string{"--version", "1", "--out", "-", "--check"}, "--check"},
	} {
		t.Run(row.name, func(t *testing.T) {
			stdout, stderr := runOpenAPICommand(t, binary, t.TempDir(), 2, row.args...)
			if stdout != "" || !strings.Contains(stderr, row.flag) {
				t.Fatalf("expected an error naming %s with no output; got %d stdout bytes and %q", row.flag, len(stdout), stderr)
			}
		})
	}

	// Under Bazel both contract files are declared inputs to openapi_check. Native Go tests
	// exercise the command without needing to build the contracts package first.
	if os.Getenv("TEST_SRCDIR") != "" {
		for _, version := range []int{1, 2} {
			path := filepath.Join("..", "..", "..", "..", "packages", "contracts", "generated", fmt.Sprintf("dispatch-api-v%d", version), "openapi.json")
			checkOpenAPICommandOutput(t, binary, version, path)
		}
	}
}

func checkOpenAPICommandOutput(t *testing.T, binary string, version int, path string) {
	t.Helper()
	path, err := filepath.Abs(path)
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(want) == 0 {
		t.Fatalf("%s is empty", path)
	}
	dir := t.TempDir()
	flag := fmt.Sprint(version)
	got, _ := runOpenAPICommand(t, binary, dir, 0, "--version", flag, "--out", "-")
	if got != string(want) {
		t.Fatalf("stdout differs from %s: %d vs %d bytes", path, len(got), len(want))
	}
	stdout, stderr := runOpenAPICommand(t, binary, dir, 0, "--version", flag, "--out", path, "--check")
	if stdout != "" || stderr != "" {
		t.Fatalf("--check reported a difference for %s: %d stdout bytes, stderr: %q", path, len(stdout), stderr)
	}
}

func runOpenAPICommand(t *testing.T, binary, dir string, status int, args ...string) (stdout, stderr string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), binary, append([]string{"openapi"}, args...)...)
	cmd.Dir = dir
	var out, problems strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &problems
	err := cmd.Run()
	if cmd.ProcessState.ExitCode() != status {
		t.Fatalf("openapi %v: want exit %d, got %v (%d stdout bytes, stderr: %q)", args, status, err, out.Len(), problems.String())
	}
	return out.String(), problems.String()
}

var renderedDispatchOpenAPI = sync.OnceValues(api.RenderOpenAPI)

func renderDispatchOpenAPI(t testing.TB) []api.OpenAPIFile {
	t.Helper()
	files, err := renderedDispatchOpenAPI()
	if err != nil {
		t.Fatalf("render Dispatch OpenAPI: %v", err)
	}
	if len(files) != 2 || files[0].Version != 1 || files[1].Version != 2 {
		t.Fatal("expected the version 1 and version 2 OpenAPI documents")
	}
	return files
}
