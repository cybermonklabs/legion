//go:build !race

// The guard is static: it reads the module's files, so the race detector adds nothing to it.

package api

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// baseWriteMarkerScanSkipped says which files of the module TestNoProductionFileCarriesTheBaseWriteMarker
// leaves out: tests and their fixtures, which send statements in a base process's place on purpose,
// installed packages, and every file that is not source a statement can be written in, among them
// the test binaries Bazel places in the tree the test reads, which hold the marker's value.
func baseWriteMarkerScanSkipped(path string, entry fs.DirEntry) bool {
	if entry.IsDir() {
		return entry.Name() == "node_modules" || entry.Name() == "testdata"
	}
	if strings.HasSuffix(path, "_test.go") || strings.Contains(entry.Name(), ".test.") {
		return true
	}
	switch filepath.Ext(path) {
	case ".go", ".sql", ".sh", ".py", ".ts", ".js":
		return false
	}
	return true
}

// carriesBaseWriteMarker reports whether text names the marker or holds its value.
func carriesBaseWriteMarker(text string) bool {
	return strings.Contains(text, "baseWriteMarker") || strings.Contains(text, baseWriteMarker)
}

// TestNoProductionFileCarriesTheBaseWriteMarker holds baseWriteMarker to test code:
// TestReleaseOneSendsNoStatementThatNamesAMessageTable leaves out every statement that carries
// it, so a production statement that carried it would name a message table unseen. Every source
// file of the envoy module but its tests and their fixtures is read: Go, SQL and scripts. The
// scan's predicate and skip rule are first held to what they must and must not count.
func TestNoProductionFileCarriesTheBaseWriteMarker(t *testing.T) {
	t.Parallel()
	if !carriesBaseWriteMarker("insert into messages " + baseWriteMarker + " values ($1)") {
		t.Error("the guard does not count a statement that holds the marker's value")
	}
	if !carriesBaseWriteMarker("q := \"update messages\" + baseWriteMarker") {
		t.Error("the guard does not count a file that names the marker")
	}
	if carriesBaseWriteMarker("insert into comments (id, body) values ($1, $2) /* a write */") {
		t.Error("the guard counts a statement that holds no marker")
	}
	if !baseWriteMarkerScanSkipped("post_readers_test.go", fakeFile("post_readers_test.go")) ||
		!baseWriteMarkerScanSkipped("api_norace_test_inner", fakeFile("api_norace_test_inner")) ||
		baseWriteMarkerScanSkipped("comment_create.go", fakeFile("comment_create.go")) ||
		baseWriteMarkerScanSkipped("20261223091005_comments_direct_posts.up.sql", fakeFile("20261223091005_comments_direct_posts.up.sql")) {
		t.Error("the scan reads a test file or a binary, or leaves out a Go source file or a migration")
	}
	if t.Failed() {
		return
	}
	var offences []string
	scanned := 0
	err := filepath.WalkDir(moduleRoot, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if baseWriteMarkerScanSkipped(path, entry) {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.IsDir() {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		scanned++
		if carriesBaseWriteMarker(string(data)) {
			offences = append(offences, moduleRelative(path))
		}
		return nil
	})
	if err != nil {
		t.Fatalf("read the module's files: %v", err)
	}
	if scanned < 1000 {
		t.Fatalf("read %d files of the module, want the whole module: the scan reads the wrong tree", scanned)
	}
	if len(offences) > 0 {
		t.Fatalf("these files outside the tests name baseWriteMarker or hold its value, which the "+
			"release-1 statement guard leaves out of what it reads:\n\t%s", strings.Join(offences, "\n\t"))
	}
}
