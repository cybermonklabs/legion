package main

import (
	"errors"
	"fmt"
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
	srcdir := os.Getenv("TEST_SRCDIR")
	if srcdir != "" {
		root = t.TempDir()
		if err := runfilesRepository(root, filepath.Join(srcdir, os.Getenv("TEST_WORKSPACE")), os.Getenv("MODULE_ORDER_SKELETON")); err != nil {
			t.Fatal(err)
		}
	}
	repo, err := findRepository(filepath.Join(root, tables.EnvoyTree))
	if err != nil {
		t.Fatal(err)
	}
	if srcdir != "" {
		if err := checkWithOmittedEntries(repo, os.Getenv("MODULE_ORDER_SKIPPED_ALIASES"), t.Output()); err != nil {
			t.Fatal(err)
		}
		return
	}
	if _, err := checkRepository(repo, false, t.Output()); err != nil {
		t.Fatal(err)
	}
}

func runfilesRepository(root, runfiles, skeleton string) error {
	sourceFiles := 0
	lay := func(dir, skip string, countSources bool) error {
		return filepath.WalkDir(dir, func(name string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(dir, name)
			switch {
			case err != nil:
				return err
			case rel == ".":
				return nil
			case rel == skip && entry.IsDir():
				return fs.SkipDir
			case rel == skip:
				return nil
			case entry.IsDir():
				return os.MkdirAll(filepath.Join(root, rel), 0o755)
			}
			if countSources && strings.HasPrefix(filepath.ToSlash(rel), tables.EnvoyTree+"/") && tables.IsNonTestGo(rel) {
				sourceFiles++
			}
			data, err := os.ReadFile(name)
			if err != nil {
				return err
			}
			out, err := os.OpenFile(filepath.Join(root, rel), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
			if err != nil {
				return err
			}
			_, err = out.Write(data)
			return errors.Join(err, out.Close())
		})
	}
	tree, err := filepath.EvalSymlinks(filepath.Join(runfiles, skeleton))
	if err != nil {
		return err
	}
	if err := lay(tree, "", true); err != nil {
		return err
	}
	if sourceFiles == 0 {
		return fmt.Errorf("the import skeleton holds no non-test Go source under %s", tables.EnvoyTree)
	}
	return lay(runfiles, filepath.FromSlash(skeleton), false)
}

func TestModuleOrderInputsRequireSource(t *testing.T) {
	t.Parallel()
	for _, source := range []bool{false, true} {
		t.Run(fmt.Sprintf("source=%t", source), func(t *testing.T) {
			t.Parallel()
			runfiles := t.TempDir()
			const skeleton = "bazel/go/workspace_import_skeleton"
			base := filepath.Join(runfiles, skeleton, tables.EnvoyTree)
			if err := os.MkdirAll(base, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(base, "go.mod"), []byte("module example.com/fixture\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if source {
				if err := os.WriteFile(filepath.Join(base, "app.go"), []byte("package app\n\nimport \"fmt\"\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			root := t.TempDir()
			err := runfilesRepository(root, runfiles, skeleton)
			if !source {
				if err == nil || !strings.Contains(err.Error(), "no non-test Go source") {
					t.Fatalf("materializing a module-only skeleton returned %v; want missing source", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			imports, err := fileImports(os.DirFS(root), tables.EnvoyTree+"/app.go")
			if err != nil || len(imports) != 1 || imports[0].path != "fmt" {
				t.Fatalf("materialized imports = %v, %v; want fmt", imports, err)
			}
		})
	}
}
