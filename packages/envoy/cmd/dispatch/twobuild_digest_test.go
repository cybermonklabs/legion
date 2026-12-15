//go:build twobuild

package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestTwoBuildDigestDoesNotReuseAReplacedPath(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "component")
	if err := os.WriteFile(path, []byte("first"), 0o600); err != nil {
		t.Fatal(err)
	}
	var cache twoBuildDigestCache
	t.Cleanup(func() {
		for _, file := range cache.files {
			_ = file.file.Close()
		}
	})
	first, err := cache.open(path)
	if err != nil {
		t.Fatal(err)
	}
	replacement := filepath.Join(filepath.Dir(path), "replacement")
	if err := os.WriteFile(replacement, []byte("other"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(replacement, first.info.ModTime(), first.info.ModTime()); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, path); err != nil {
		t.Fatal(err)
	}
	second, err := cache.open(path)
	if err != nil {
		t.Fatal(err)
	}
	if second == first || second.sha256 == first.sha256 {
		t.Fatal("reused a digest after same-size, same-time replacement of its path")
	}
	again, err := cache.open(path)
	if err != nil || again != second {
		t.Fatalf("unchanged file did not reuse its measured identity: %v", err)
	}
}
