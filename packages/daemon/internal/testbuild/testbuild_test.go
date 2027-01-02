package testbuild

import (
	"os"
	"path/filepath"
	"testing"
)

//nolint:paralleltest // Root discovery uses the process environment and working directory.
func TestEnvoyModuleLayouts(t *testing.T) {
	for _, layout := range []struct {
		name     string
		metadata map[string]string
	}{
		{
			name: "workspace",
			metadata: map[string]string{
				"go.work":                "go 1.27.3\n\nuse (\n\t./packages/daemon\n\t./packages/envoy\n)\n",
				"packages/daemon/go.mod": "module github.com/sjawhar/legion/daemon\n\ngo 1.27.3\n",
				"packages/envoy/go.mod":  "module github.com/sjawhar/envoy\n\ngo 1.27.3\n",
			},
		},
		{
			name: "root module",
			metadata: map[string]string{
				"go.mod": "module github.com/cybermonklabs/legion\n\ngo 1.27.3\n",
			},
		},
	} {
		t.Run(layout.name, func(t *testing.T) {
			for _, explicit := range []bool{false, true} {
				name := "discover from daemon package"
				if explicit {
					name = "explicit checkout"
				}
				t.Run(name, func(t *testing.T) {
					root := t.TempDir()
					for path, body := range layout.metadata {
						writeModuleFixture(t, root, path, body)
					}
					writeModuleFixture(t, root, "packages/envoy/cmd/dispatch/main.go", "package main\n\nfunc main() {}\n")
					writeModuleFixture(t, root, "packages/daemon/internal/example/example.go", "package example\n")
					working := filepath.Join(root, "packages", "daemon", "internal", "example")
					if explicit {
						working = t.TempDir()
					}
					t.Chdir(working)
					t.Setenv("TEST_SRCDIR", "")
					t.Setenv("TEST_WORKSPACE", "")
					t.Setenv(RootEnv, "")
					if explicit {
						t.Setenv(RootEnv, root)
					}

					got, err := envoyModule()
					if err != nil {
						t.Fatal(err)
					}
					if want := filepath.Join(root, "packages", "envoy"); got != want {
						t.Errorf("Envoy source directory = %s, want %s", got, want)
					}
					if cwd, err := os.Getwd(); err != nil || cwd != working {
						t.Errorf("working directory = %s, %v; want %s", cwd, err, working)
					}
				})
			}
		})
	}
}

//nolint:paralleltest // Root discovery uses the process environment and working directory.
func TestEnvoyModuleRejectsUnrelatedCheckout(t *testing.T) {
	unrelated := t.TempDir()
	writeModuleFixture(t, unrelated, "go.mod", "module example.com/unrelated\n\ngo 1.27.3\n")
	writeModuleFixture(t, unrelated, "nested/package/example.go", "package example\n")
	t.Setenv("TEST_SRCDIR", "")
	t.Setenv("TEST_WORKSPACE", "")
	t.Setenv(RootEnv, "")
	t.Chdir(filepath.Join(unrelated, "nested", "package"))

	if got, err := envoyModule(); err == nil {
		t.Fatalf("unrelated checkout resolved to %s", got)
	}
}

func TestBazelBinaryTakesOnlyBazelsOwnTrees(t *testing.T) {
	t.Parallel()
	runfiles, tmp, elsewhere := t.TempDir(), t.TempDir(), t.TempDir()
	writeModuleFixture(t, runfiles, "packages/envoy/cmd/dispatch/dispatch", "#!/bin/sh\n")
	if err := os.Chmod(filepath.Join(runfiles, "packages/envoy/cmd/dispatch/dispatch"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, root string
		taken      bool
	}{
		{"no checkout", "", true},
		{"the runfiles", filepath.Join(runfiles, "_main"), true},
		{"a copy under TEST_TMPDIR", filepath.Join(tmp, "checkout"), true},
		{"a checkout outside both", elsewhere, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			env := map[string]string{
				"LEGION_TEST_BUILD_BAZEL":    "1",
				"TEST_SRCDIR":                runfiles,
				"TEST_TMPDIR":                tmp,
				"LEGION_TEST_BUILD_DISPATCH": "packages/envoy/cmd/dispatch/dispatch",
				RootEnv:                      c.root,
			}
			binary, bazel, err := bazelBinary(dispatchCommand, func(key string) string { return env[key] })
			if !bazel {
				t.Fatal("bazelBinary did not act under LEGION_TEST_BUILD_BAZEL")
			}
			if c.taken && (err != nil || binary != filepath.Join(runfiles, "packages/envoy/cmd/dispatch/dispatch")) {
				t.Fatalf("bazelBinary with %s = %q, %v; want the runfile", RootEnv, binary, err)
			}
			if !c.taken && err == nil {
				t.Fatalf("bazelBinary with %s %s took %s; want a refusal", RootEnv, c.root, binary)
			}
		})
	}
}

func writeModuleFixture(t *testing.T, root, relative, body string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(relative))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}
