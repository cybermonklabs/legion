package filetool

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPublishReportsOnlyPathsActuallyChanged(t *testing.T) {
	dir := t.TempDir()
	first, second := filepath.Join(dir, "first"), filepath.Join(dir, "second")
	targets, unlock, err := lockTargets(map[string]bool{first: true, second: true})
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	firstTarget, secondTarget := targets[first], targets[second]
	changes := []fileChange{{target: firstTarget, text: "first\n"}, {target: secondTarget, text: "second\n"}}
	// Our plan had two absent paths. An external writer (which doesn't hold
	// the tool lock) creates the second before publication.
	if err := os.WriteFile(second, []byte("external\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	err = testRevision(t, 2).publishChanges(changes)
	if err == nil {
		t.Fatal("publication overwrote a file created by another writer")
	}
	_, changed, ok := strings.Cut(err.Error(), "files already changed: ")
	if !ok || changed != `"`+firstTarget.name+`")` {
		t.Fatalf("wrong partial-commit report: %v", err)
	}
	for path, want := range map[string]string{first: "first\n", second: "external\n"} {
		got, err := os.ReadFile(path)
		if err != nil || string(got) != want {
			t.Errorf("%s: %q, %v; want %q", path, got, err, want)
		}
	}
}

func testRevision(t *testing.T, reply int64) revisions {
	t.Helper()
	dir := t.TempDir()
	for _, name := range []string{"cache", "receipts"} {
		if err := os.Mkdir(filepath.Join(dir, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	stages, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stages.Close() })
	rev, err := newRevisions(root, stages, digestName("test-call"), reply)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rev.cache.Close() })
	return rev
}

func TestOnlyTrackedStagingFilesAreRemovedAcrossSessions(t *testing.T) {
	first := testRevision(t, 2)
	second := testRevision(t, 4)
	second.stages = first.stages
	dir := t.TempDir()
	final := filepath.Join(dir, "final")
	targets, unlock, err := lockTargets(map[string]bool{final: true})
	if err != nil {
		t.Fatal(err)
	}
	abandoned := fileChange{target: targets[final], text: "partial payload"}
	err = abandoned.stage(first.stages)
	// The first tool died, which released its lock, and its session's read
	// records were reclaimed.
	unlock()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(first.root.Name()); err != nil {
		t.Fatal(err)
	}
	unrelated := filepath.Join(dir, ".legion-file-user")
	if err := os.WriteFile(unrelated, []byte("keep me"), 0o600); err != nil {
		t.Fatal(err)
	}
	targets, unlock, err = second.lockChanges(map[string]bool{final: true})
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	if err := second.publishChanges([]fileChange{{target: targets[final], text: "published\n"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(dir, filepath.Base(abandoned.temp))); !os.IsNotExist(err) {
		t.Fatalf("tracked staging file survived: %v", err)
	}
	if got, err := os.ReadFile(unrelated); err != nil || string(got) != "keep me" {
		t.Fatalf("untracked file was touched: %q %v", got, err)
	}
}

func TestFileResultMustPrecedeCurrentReply(t *testing.T) {
	rev := testRevision(t, 10)
	const path = "file"
	state := fileState{info: testFileInfo(t)}
	prior := rev
	prior.reply = 2
	if err := prior.save(path, state.sum, changedWhole); err != nil {
		t.Fatal(err)
	}
	receipt := "receipts/" + digestName("test-call")
	for _, tc := range []struct {
		resultSeq string
		allowed   bool
	}{{"11", false}, {"10", false}, {"9", true}} {
		if err := rev.root.WriteFile(receipt, []byte(tc.resultSeq), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := rev.check(target{name: path}, state, true); (err == nil) != tc.allowed {
			t.Errorf("result seq %s before reply %d: %v, want allowed=%v", tc.resultSeq, rev.reply, err, tc.allowed)
		}
	}
}

func testFileInfo(t *testing.T) os.FileInfo {
	t.Helper()
	info, err := os.Stat(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return info
}
