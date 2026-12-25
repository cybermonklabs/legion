package main

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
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
		root = runfilesRepository(t, filepath.Join(srcdir, os.Getenv("TEST_WORKSPACE")), os.Getenv("MODULE_ORDER_SKELETON"))
	}
	repo, err := findRepository(filepath.Join(root, tables.EnvoyTree))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := checkRepository(repo, false, t.Output()); err != nil {
		t.Fatal(err)
	}
}

func runfilesRepository(t *testing.T, runfiles, skeleton string) string {
	t.Helper()
	root := t.TempDir()
	lay := func(dir, skip string) error {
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
		t.Fatal(err)
	}
	if err := lay(tree, ""); err != nil {
		t.Fatal(err)
	}
	if err := lay(runfiles, filepath.FromSlash(skeleton)); err != nil {
		t.Fatal(err)
	}
	return root
}
