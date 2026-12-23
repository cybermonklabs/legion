//go:build unix

package memory_test

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
)

// TestMemoryWriteFailureAfterReplacement: a set, delete, restore, tag set or tag removal whose
// directory sync or read of the file back fails after its rename put the new file in place
// answers an error that secretstore.Unknown reads and DefiniteRefusal does not, since the file
// may hold the write, and a fresh reader of the file reads the write's result. Each row makes the
// real call fail: AfterReplace moves the file's directory aside, so the sync's open of it finds
// nothing, or moves the file aside, so the read back finds nothing; the row moves it back after
// the call.
// If this test fails because it is brittle, delete it.
func TestMemoryWriteFailureAfterReplacement(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	id := prefix + "held"
	seeded := map[string]string{"owner": "ada@example.com", "tier": "agent", "judge": "600"}
	heldTags := func(t *testing.T, w *memory.Writer) secretstore.HeldTags {
		t.Helper()
		held, err := w.CurrentTags(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return held
	}
	ops := []struct {
		name string
		// deleted is whether the seeded secret is scheduled for deletion, as a restore needs.
		deleted bool
		write   func(t *testing.T, w *memory.Writer) error
		// value, deletedAfter and tags are what the file holds once the write landed.
		value        string
		deletedAfter bool
		tags         map[string]string
	}{
		{"set", false, func(t *testing.T, w *memory.Writer) error {
			return w.Set(ctx, id, "v2")
		}, "v2", false, seeded},
		{"delete", false, func(t *testing.T, w *memory.Writer) error {
			_, err := w.Delete(ctx, id)
			return err
		}, "v1", true, seeded},
		{"restore", true, func(t *testing.T, w *memory.Writer) error {
			return w.Restore(ctx, id)
		}, "v1", false, seeded},
		{"set tags", false, func(t *testing.T, w *memory.Writer) error {
			return w.SetTags(ctx, id, heldTags(t, w), map[string]string{"tier": "human"}, secretstore.TagCheck{})
		}, "v1", false, map[string]string{"owner": "ada@example.com", "tier": "human", "judge": "600"}},
		{"remove tags", false, func(t *testing.T, w *memory.Writer) error {
			return w.RemoveTags(ctx, id, heldTags(t, w), []string{"judge"}, secretstore.TagCheck{})
		}, "v1", false, map[string]string{"owner": "ada@example.com", "tier": "agent"}},
	}
	faults := []struct {
		name string
		// cause is how the failing call's error begins.
		cause string
		// aside is what AfterReplace moves out of the way, and where to.
		aside func(path string) (from, to string)
	}{
		{"the directory's sync", "sync the directory of ", func(path string) (string, string) {
			dir := filepath.Dir(path)
			return dir, dir + ".aside"
		}},
		{"the read back", "read ", func(path string) (string, string) {
			return path, path + ".aside"
		}},
	}
	for _, op := range ops {
		for _, fault := range faults {
			t.Run(op.name+", "+fault.name+" failing", func(t *testing.T) {
				t.Parallel()
				var path string
				replaced := 0
				w, opened := openWriter(t, memory.Options{AfterReplace: func() {
					replaced++
					from, to := fault.aside(path)
					if err := os.Rename(from, to); err != nil {
						t.Errorf("AfterReplace could not move %s aside: %v", from, err)
					}
				}})
				path = opened
				deletedAt := ""
				if op.deleted {
					deletedAt = `, "deleted_at": "2026-11-28T00:00:00Z"`
				}
				writeFile(t, path, `{"secrets": [{"name": "`+id+`", "value": "v1", "tags": {"owner": "ada@example.com", "tier": "agent", "judge": "600"}`+deletedAt+`}]}`)
				err := op.write(t, w)
				if replaced > 0 {
					from, to := fault.aside(path)
					if err := os.Rename(to, from); err != nil {
						t.Fatalf("moving %s back: %v", from, err)
					}
				}
				if replaced != 1 {
					t.Fatalf("AfterReplace ran %d times; want once, after the write's rename", replaced)
				}
				var unknown secretstore.OutcomeUnknown
				if !secretstore.Unknown(err) || !errors.As(err, &unknown) {
					t.Fatalf("the write answered %v; want an error whose outcome is open (secretstore.Unknown)", err)
				}
				if w.DefiniteRefusal(err) {
					t.Errorf("DefiniteRefusal reads %v as a refusal; the file was replaced", err)
				}
				if !strings.HasPrefix(unknown.Err.Error(), fault.cause) || !errors.Is(unknown.Err, fs.ErrNotExist) {
					t.Errorf("the open outcome holds %v; want the failure of %s beginning %q, on a path not there", unknown.Err, fault.name, fault.cause)
				}
				fresh, err := memory.Open(path)
				if err != nil {
					t.Fatal(err)
				}
				got, ok := fresh.Get(id)
				if !ok {
					t.Fatalf("a fresh reader of the file finds no %s", id)
				}
				if got.Value != op.value {
					t.Errorf("a fresh reader reads the value %q; want %q", got.Value, op.value)
				}
				if (got.DeletedAt != nil) != op.deletedAfter {
					t.Errorf("a fresh reader reads deleted_at %v; want it set: %t", got.DeletedAt, op.deletedAfter)
				}
				if !maps.Equal(got.Tags, op.tags) {
					t.Errorf("a fresh reader reads the tags %v; want %v", got.Tags, op.tags)
				}
			})
		}
	}
}

// TestMemoryWriteFailureBeforeReplacement: a write that fails inside edit before it replaces the
// file, here at the open of its lock (a directory stands at the lock's path, which no open for
// writing takes, root's included), wrote nothing, so its error is a plain one that
// secretstore.Unknown does not read, the file holds the bytes it held, and no rename replaced it:
// AfterReplace never ran and the path names the same file.
func TestMemoryWriteFailureBeforeReplacement(t *testing.T) {
	t.Parallel()
	id := prefix + "held"
	replaced := 0
	w, path := openWriter(t, memory.Options{AfterReplace: func() { replaced++ }})
	writeFile(t, path, `{"secrets": [{"name": "`+id+`", "value": "v1", "tags": {"owner": "ada@example.com", "tier": "agent"}}]}`)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path+".lock", 0o700); err != nil {
		t.Fatal(err)
	}
	err = w.Set(context.Background(), id, "v2")
	if err == nil || !strings.HasPrefix(err.Error(), "lock ") {
		t.Fatalf("a set whose lock cannot be opened answered %v; want the lock's failure", err)
	}
	if secretstore.Unknown(err) {
		t.Errorf("the set answered %v, an open outcome; want a plain error, since nothing was written", err)
	}
	if replaced != 0 {
		t.Errorf("AfterReplace ran %d times; want none, since the write failed before its rename", replaced)
	}
	if after, err := os.ReadFile(path); err != nil || !bytes.Equal(before, after) {
		t.Errorf("the file after the failed set holds %q (%v); want %q", after, err, before)
	}
	if now, err := os.Stat(path); err != nil || !os.SameFile(file, now) {
		t.Errorf("the path names another file after the failed set (%v); want the one it named", err)
	}
}
