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
	"github.com/sjawhar/envoy/internal/dispatch/app"
)

func TestOpenAPICommand(t *testing.T) {
	t.Parallel()
	binary := cmdtest.Build(t, "envoy-dispatch")

	for _, want := range publicDispatchOpenAPI(t) {
		t.Run(want.Name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "openapi.json")
			run := func(status int, args ...string) (string, string) {
				t.Helper()
				return runOpenAPICommand(t, binary, dir, status, append([]string{"--document", want.Name}, args...)...)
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
				t.Fatalf("file output differs from the in-memory %s document: %d vs %d bytes (read error: %v)", want.Name, len(got), len(want.Bytes), err)
			}
			checkOpenAPICommandOutput(t, binary, want, path)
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
		{"unknown document", []string{"--document", "v3", "--out", "-"}, "--document"},
		{"version and document", []string{"--version", "1", "--document", api.OpenAPIV1Document, "--out", "-"}, "--document"},
		{"check stdout", []string{"--version", "1", "--out", "-", "--check"}, "--check"},
		{"against and document", []string{"--against", "base.json", "--document", api.OpenAPIV2Document}, "--against"},
	} {
		t.Run(row.name, func(t *testing.T) {
			stdout, stderr := runOpenAPICommand(t, binary, t.TempDir(), 2, row.args...)
			if stdout != "" || !strings.Contains(stderr, row.flag) {
				t.Fatalf("expected an error naming %s with no output; got %d stdout bytes and %q", row.flag, len(stdout), stderr)
			}
		})
	}

	t.Run("test hooks in the public build", func(t *testing.T) {
		stdout, stderr := runOpenAPICommand(t, binary, t.TempDir(), 1, "--document", api.OpenAPITestHooksDocument, "--out", "-")
		if stdout != "" || !strings.Contains(stderr, "renders no "+api.OpenAPITestHooksDocument+" document") {
			t.Fatalf("expected the public build to refuse the test hooks' document with no output; got %d stdout bytes and %q", len(stdout), stderr)
		}
	})

	if os.Getenv("TEST_SRCDIR") != "" {
		for _, want := range publicDispatchOpenAPI(t) {
			path := filepath.Join("..", "..", "..", "..", "packages", "contracts", "generated", "dispatch-api-"+want.Name, "openapi.json")
			checkOpenAPICommandOutput(t, binary, want, path)
		}
	}
}

func checkOpenAPICommandOutput(t *testing.T, binary string, want api.OpenAPIFile, path string) {
	t.Helper()
	path, err := filepath.Abs(path)
	if err != nil {
		t.Fatal(err)
	}
	built, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(built) == 0 {
		t.Fatalf("%s is empty", path)
	}
	selectors := [][]string{{"--document", want.Name}}
	if want.Name == fmt.Sprintf("v%d", want.Version) {
		selectors = append(selectors, []string{"--version", fmt.Sprint(want.Version)})
	}
	dir := t.TempDir()
	for _, selector := range selectors {
		got, _ := runOpenAPICommand(t, binary, dir, 0, append(selector, "--out", "-")...)
		if got != string(built) {
			t.Fatalf("openapi %v: stdout differs from %s: %d vs %d bytes", selector, path, len(got), len(built))
		}
		stdout, stderr := runOpenAPICommand(t, binary, dir, 0, append(selector, "--out", path, "--check")...)
		if stdout != "" || stderr != "" {
			t.Fatalf("openapi %v --check reported a difference for %s: %d stdout bytes, stderr: %q", selector, path, len(stdout), stderr)
		}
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

var renderedDispatchOpenAPI = sync.OnceValues(app.RenderOpenAPI)

func renderDispatchOpenAPI(t testing.TB) []api.OpenAPIFile {
	t.Helper()
	files, err := renderedDispatchOpenAPI()
	if err != nil {
		t.Fatalf("render Dispatch OpenAPI: %v", err)
	}
	return files
}

func publicDispatchOpenAPI(t testing.TB) []api.OpenAPIFile {
	t.Helper()
	var public []api.OpenAPIFile
	for _, file := range renderDispatchOpenAPI(t) {
		if file.Name != api.OpenAPITestHooksDocument {
			public = append(public, file)
		}
	}
	names := make([]string, len(public))
	for index, file := range public {
		names[index] = file.Name
	}
	if want := []string{api.OpenAPIV1Document, api.OpenAPIV2Document, api.OpenAPIInternalDocument}; strings.Join(names, " ") != strings.Join(want, " ") {
		t.Fatalf("the public build renders the documents %v, want %v", names, want)
	}
	return public
}

func renderedOpenAPI(t testing.TB, name string) []byte {
	t.Helper()
	for _, file := range renderDispatchOpenAPI(t) {
		if file.Name == name {
			return file.Bytes
		}
	}
	t.Fatalf("this build renders no %s document", name)
	return nil
}
