package main

import (
	"bytes"
	"io/fs"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

func releaseGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %s: %v", strings.Join(args, " "), err)
	}
	return strings.TrimSpace(string(out))
}

func archiveRelease(t *testing.T, root, commit, out string) {
	t.Helper()
	archive := exec.Command("git", "-C", root, "archive", commit, "packages/envoy")
	extract := exec.Command("tar", "-x", "-C", out)
	pipe, err := archive.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var problems bytes.Buffer
	archive.Stderr = &problems
	extract.Stdin = pipe
	if err := extract.Start(); err != nil {
		_ = pipe.Close()
		t.Fatal(err)
	}
	if err := archive.Start(); err != nil {
		_ = pipe.Close()
		_ = extract.Wait()
		t.Fatal(err)
	}
	// If tar stops early, close our reader before waiting for git's writer.
	extractErr := extract.Wait()
	_ = pipe.Close()
	archiveErr := archive.Wait()
	if archiveErr != nil || extractErr != nil {
		t.Fatalf("archive %s: git %v, tar %v: %s", commit, archiveErr, extractErr, problems.String())
	}
}

// Match audit-check.sh's source copy: omit only Lean's generated .lake tree, and copy each
// symbolic link as a link, as its tar does. Every Go, module and migration input remains from the
// selected target source.
func copyRuntimeModule(t *testing.T, module, target string) {
	t.Helper()
	if err := os.CopyFS(target, runtimeModuleFS{os.DirFS(module)}); err != nil {
		t.Fatal(err)
	}
}

// runtimeModuleFS is the module's os.DirFS without Lean's .lake tree. It passes ReadLink and Lstat
// through (fs.ReadLinkFS), which the embedded fs.FS alone hides: without them os.CopyFS refuses
// the module's tracked link (internal/dispatch/architecture/notes/testdata/mixed/link.md) as
// "readlink: invalid argument", and every probe build fails before it compiles.
type runtimeModuleFS struct{ fs.FS }

func (source runtimeModuleFS) ReadDir(name string) ([]fs.DirEntry, error) {
	entries, err := fs.ReadDir(source.FS, name)
	if name == "internal/cipher/proxyrules/lean" {
		entries = slices.DeleteFunc(entries, func(entry fs.DirEntry) bool { return entry.Name() == ".lake" })
	}
	return entries, err
}

func (source runtimeModuleFS) ReadLink(name string) (string, error) {
	return fs.ReadLink(source.FS, name)
}

func (source runtimeModuleFS) Lstat(name string) (fs.FileInfo, error) {
	return fs.Lstat(source.FS, name)
}
