package main

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
)

func TestCurrentModuleOrder(t *testing.T) {
	t.Parallel()
	root, err := filepath.Abs("../../../..")
	if err != nil {
		t.Fatal(err)
	}
	if srcdir := os.Getenv("TEST_SRCDIR"); srcdir != "" {
		root = projectOrderInputs(t, filepath.Join(srcdir, os.Getenv("TEST_WORKSPACE")))
	}
	repo, err := findRepository(filepath.Join(root, tables.EnvoyTree))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := checkRepository(repo, false, t.Output()); err != nil {
		t.Fatal(err)
	}
}

func projectOrderInputs(t *testing.T, runfiles string) string {
	t.Helper()
	src := os.DirFS(runfiles)
	root := t.TempDir()
	write := func(name string, data []byte) {
		t.Helper()
		dst := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dst, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	copyFile := func(name string) {
		t.Helper()
		data, err := fs.ReadFile(src, name)
		if err != nil {
			t.Fatal(err)
		}
		write(name, data)
	}
	for _, dir := range []string{tables.ArchitectureDir, tables.EnvoyTree + "/" + lintPackagesDir} {
		if err := fs.WalkDir(src, dir, func(name string, entry fs.DirEntry, err error) error {
			if err == nil && !entry.IsDir() {
				copyFile(name)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"go.mod", baselineFile, lintTemplateFile} {
		copyFile(tables.EnvoyTree + "/" + name)
	}
	if _, err := fs.Stat(src, oldListFile); err == nil {
		copyFile(oldListFile)
	} else if !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	names, err := fs.ReadFile(src, tables.EnvoyTree+"/cmd/dispatch-modules/module_order_sources.txt")
	if err != nil {
		t.Fatal(err)
	}
	if len(names) == 0 {
		t.Fatal("the module order source inventory is empty")
	}
	// Imports of other Envoy packages depend on their existence, not on their contents.
	// If check tries to parse one of those files, an empty stand-in fails the Go parser.
	write(".name-only", nil)
	for name := range strings.SplitSeq(strings.TrimSuffix(string(names), "\n"), "\n") {
		if !fs.ValidPath(name) || !strings.HasPrefix(name, tables.EnvoyTree+"/") {
			t.Fatalf("invalid module order source inventory path %q", name)
		}
		if name == tables.EnvoyTree+"/go.mod" {
			continue
		}
		source := filepath.Join(runfiles, name)
		if _, err := fs.Stat(src, name); errors.Is(err, fs.ErrNotExist) {
			source = filepath.Join(root, ".name-only")
		} else if err != nil {
			t.Fatal(err)
		}
		dst := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(source, dst); err != nil {
			t.Fatal(err)
		}
	}
	return root
}
