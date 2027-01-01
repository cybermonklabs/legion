package rows

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestDiskSyncsAFileOnceForAllMessagesInIt(t *testing.T) {
	t.Parallel()
	var fails error
	synced := 0
	disk := Disk{Sync: func(string) error { synced++; return fails }}
	keep := func(when, message string, want int, there ...string) {
		t.Helper()
		if err := disk.Keep("conversation.jsonl", message, slices.Values(there)); !errors.Is(err, fails) || synced != want {
			t.Errorf("%s: %v after %d syncs, want %v after %d", when, err, synced, fails, want)
		}
	}
	fails = errors.New("the disk is full")
	keep("a disk that refuses", "m-1", 1, "m-1", "m-2")
	fails = nil
	keep("the next look", "m-1", 2, "m-1", "m-2")
	keep("the same message again", "m-1", 2, "m-1", "m-2")
	keep("another message of that look", "m-2", 2, "m-1", "m-2")
	keep("a message that came later", "m-3", 3, "m-1", "m-2", "m-3")
}

func TestSyncSaysWhenThereIsNoFile(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "conversation.jsonl")
	if err := Sync(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("without a file: %v, want that it does not exist", err)
	}
	if err := os.WriteFile(path, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Sync(path); err != nil {
		t.Errorf("a file: %v", err)
	}
}
