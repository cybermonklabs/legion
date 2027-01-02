//go:build linux

package executor

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestReaperRecordKeepsEachGeneration(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "incarnation")
	want := []reaperRecordEntry{
		{Kind: reaperStart, Generation: 1, PID: 123, StartTime: 456, Socket: "/tmp/reaper-1"},
		{Kind: reaperEmpty, Generation: 1},
		{Kind: reaperReported, Generation: 1},
		{Kind: reaperStart, Generation: 2, PID: 124, StartTime: 457, Socket: "/tmp/reaper-2"},
		{Kind: reaperLost, Generation: 2, Reason: "exited"},
	}
	for _, entry := range want {
		if err := appendReaperRecord(path, entry); err != nil {
			t.Fatal(err)
		}
	}
	got, err := readReaperRecord(path)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("records = %+v, %v; want %+v", got, err, want)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("record mode = %v, %v; want 0600", info, err)
	}
}

func TestReaperRecordRefusesTruncatedEntry(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "incarnation")
	if err := appendReaperRecord(path, reaperRecordEntry{Kind: reaperEmpty, Generation: 1}); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"kind":"start"`); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := readReaperRecord(path); err == nil {
		t.Fatal("accepted a truncated reaper record")
	}
}

func TestReaperRecordRefusesUnsafeFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "incarnation")
	entry := reaperRecordEntry{Kind: reaperEmpty, Generation: 1}
	if err := appendReaperRecord(path, entry); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if _, err := readReaperRecord(link); err == nil {
		t.Fatal("read a symlink as a reaper record")
	}
	if err := appendReaperRecord(link, entry); err == nil {
		t.Fatal("appended to a symlink as a reaper record")
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := readReaperRecord(path); err == nil {
		t.Fatal("read a reaper record accessible to other users")
	}
	if err := appendReaperRecord(path, entry); err == nil {
		t.Fatal("appended to a reaper record accessible to other users")
	}
}
