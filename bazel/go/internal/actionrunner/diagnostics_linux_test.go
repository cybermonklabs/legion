package main

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestRemainingTreeStopsAtExistingFilesystemBoundary(t *testing.T) {
	parent := diagnosticRoot(t, "/")
	parentMetadata, err := readDiagnosticMetadata(parent)
	if err != nil {
		t.Fatal(err)
	}
	entry, err := openDiagnosticEntry(parent, "proc")
	if err != nil {
		t.Skipf("existing proc mount unavailable: %v", err)
	}
	defer entry.Close()
	metadata, err := readDiagnosticMetadata(entry)
	if err != nil {
		t.Fatal(err)
	}
	if metadata.device == parentMetadata.device || !metadata.mode.IsDir() {
		t.Skip("no separate proc filesystem available")
	}
	var census remainingTree
	census.visit(parent, "proc", parentMetadata.device, 0, 4, time.Now().Add(time.Second), time.Now)
	if census.boundaries != 1 || census.issues&censusFilesystemBoundary == 0 || census.totals[4].entries != 0 {
		t.Fatalf("filesystem boundary traversal = %+v", census)
	}
}

func TestRemainingTreeDoesNotOpenSpecialFileContents(t *testing.T) {
	dir := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(dir, "fifo"), 0o600); err != nil {
		t.Fatal(err)
	}
	root := diagnosticRoot(t, dir)
	census := collectRemainingTree(root, time.Now)
	if census.special != 1 || census.totals[4].files != 0 || census.issues != 0 {
		t.Fatalf("FIFO census = %+v", census)
	}
}

func TestDiagnosticRootRejectsSymlink(t *testing.T) {
	dir := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	root, err := openDiagnosticRoot(link)
	if root != nil {
		root.Close()
	}
	if err == nil {
		t.Fatal("diagnostic root followed a symlink")
	}
}

func TestRemainingTreeAllocatedBytesUseFilesystemAllocation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "src", "file")
	writeDiagnosticFile(t, path, "abc")
	var fileStat, directoryStat syscall.Stat_t
	if err := syscall.Lstat(path, &fileStat); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Lstat(filepath.Dir(path), &directoryStat); err != nil {
		t.Fatal(err)
	}
	root := diagnosticRoot(t, dir)
	census := collectRemainingTree(root, time.Now)
	want := uint64(fileStat.Blocks+directoryStat.Blocks) * 512
	if census.issues != 0 || census.totals[0].allocatedBytes != want || census.totals[0].logicalBytes != 3 {
		t.Fatalf("allocated subtotal = %+v, want %d allocated bytes", census, want)
	}
}

func TestRemainingTreeReportsDirectoryReadFailure(t *testing.T) {
	dir := t.TempDir()
	writeDiagnosticFile(t, filepath.Join(dir, "file"), "abc")
	root := diagnosticRoot(t, dir)
	file, err := openDiagnosticEntry(root, "file")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	metadata, err := readDiagnosticMetadata(root)
	if err != nil {
		t.Fatal(err)
	}
	var census remainingTree
	census.walk(file, metadata.device, 0, 4, time.Now().Add(time.Second), time.Now)
	if census.issues&censusReadError == 0 || census.errors != 1 {
		t.Fatalf("directory read error = %+v", census)
	}
}
