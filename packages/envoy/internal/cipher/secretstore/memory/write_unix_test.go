//go:build unix

package memory_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestEveryMemoryWriteWaitingOnTheLockEndsWithTheCallDeadline: set, retag, delete and restore
// each run under the writer's call deadline although the CLI hands them a context with no deadline,
// so while another process holds the memory file's lock each stops waiting when the deadline
// passes, answers before the lock is released that nothing was written, and the file is the same
// after the release. Control: with the lock free, each write changes the file; the control rows
// run under the default deadline, so a loaded machine's slow read of the file cannot make them
// time out, while the held rows' 50ms deadline only has to pass, never to be met.
func TestEveryMemoryWriteWaitingOnTheLockEndsWithTheCallDeadline(t *testing.T) {
	t.Parallel()
	const id = "test/held"
	rows := []struct {
		name    string
		deleted bool
		write   func(w *memory.Writer) error
	}{
		{"set", false, func(w *memory.Writer) error { return w.Set(context.Background(), id, "v2") }},
		{"retag", false, func(w *memory.Writer) error {
			held, err := w.CurrentTags(context.Background(), id)
			if err != nil {
				return err
			}
			return w.SetTags(context.Background(), id, held, map[string]string{"tier": "human"}, secretstore.TagCheck{})
		}},
		{"delete", false, func(w *memory.Writer) error {
			_, err := w.Delete(context.Background(), id)
			return err
		}},
		{"restore", true, func(w *memory.Writer) error { return w.Restore(context.Background(), id) }},
	}
	open := func(t *testing.T, deleted bool, deadline secretstore.CallDeadline) (*memory.Writer, string) {
		t.Helper()
		path := filepath.Join(t.TempDir(), "secrets.json")
		deletedAt := ""
		if deleted {
			deletedAt = `, "deleted_at": "2026-11-28T00:00:00Z"`
		}
		if err := os.WriteFile(path, []byte(`{"secrets": [{"name": "`+id+`", "value": "v1", "tags": {"tier": "agent"}`+deletedAt+`}]}`), 0o600); err != nil {
			t.Fatal(err)
		}
		w, err := memory.Backend{}.OpenWriter(context.Background(), secretstore.Settings{
			Store: memory.Name, Prefix: "test/", Fields: map[string]string{"memory_secrets_file": path},
		}, secretstore.WriterOptions{CallDeadline: deadline})
		if err != nil {
			t.Fatal(err)
		}
		return w.(*memory.Writer), path
	}
	for _, row := range rows {
		t.Run("control: "+row.name+", the lock free", func(t *testing.T) {
			w, path := open(t, row.deleted, 0)
			before, _ := os.ReadFile(path)
			if err := row.write(w); err != nil {
				t.Fatal(err)
			}
			if after, _ := os.ReadFile(path); bytes.Equal(before, after) {
				t.Fatal("the write left the file as it was, so the row cannot see a write")
			}
		})
		t.Run(row.name+", the lock held past the deadline", func(t *testing.T) {
			w, path := open(t, row.deleted, secretstore.CallDeadline(50*time.Millisecond))
			lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
			if err != nil {
				t.Fatal(err)
			}
			defer lock.Close()
			if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
				t.Fatal(err)
			}
			before, _ := os.ReadFile(path)
			done := make(chan error, 1)
			go func() { done <- row.write(w) }()
			// The lock stays held until the row lets it go below, so a write that waited on it past
			// its call deadline would not return: the wait fails naming it, however slow the machine.
			got := testwait.Receive(t, "the write waiting on the lock to end with its 50ms call deadline", done)
			if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_UN); err != nil {
				t.Fatal(err)
			}
			if got == nil || !strings.Contains(got.Error(), "another writer held it until the call's time ran out, so nothing was written") {
				t.Fatalf("the write answered %v, want the refusal that names the held lock", got)
			}
			time.Sleep(20 * time.Millisecond)
			if after, _ := os.ReadFile(path); !bytes.Equal(before, after) {
				t.Errorf("the write answered %v, and the file changed after the lock was released", got)
			}
		})
	}
}

// TestARetagOfASecretWithNoTagsIsConditional: a secret whose tags are empty, which a hand edit of
// the file can leave, is retagged only while its tags are still empty, so another writer's retag
// between this one's read and its write refuses it with ErrTagsChanged rather than being merged.
// Control: with no other write between, the same retag writes.
func TestARetagOfASecretWithNoTagsIsConditional(t *testing.T) {
	for _, tags := range []string{`{}`, `null`} {
		t.Run("tags "+tags, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "secrets.json")
			if err := os.WriteFile(path, []byte(`{"secrets": [{"name": "test/bare", "value": "v1", "tags": `+tags+`}]}`), 0o600); err != nil {
				t.Fatal(err)
			}
			open := func() *memory.Writer {
				w, err := memory.Backend{}.OpenWriter(context.Background(), secretstore.Settings{
					Store: memory.Name, Prefix: "test/", Fields: map[string]string{"memory_secrets_file": path},
				}, secretstore.WriterOptions{})
				if err != nil {
					t.Fatal(err)
				}
				return w.(*memory.Writer)
			}
			ctx := context.Background()
			mine, other := open(), open()
			held, err := mine.CurrentTags(ctx, "test/bare")
			if err != nil {
				t.Fatal(err)
			}
			othersHeld, err := other.CurrentTags(ctx, "test/bare")
			if err != nil {
				t.Fatal(err)
			}
			if err := other.SetTags(ctx, "test/bare", othersHeld, map[string]string{"owner": "someone-else"}, secretstore.TagCheck{}); err != nil {
				t.Fatalf("control: the other writer's retag: %v", err)
			}
			if err := mine.SetTags(ctx, "test/bare", held, map[string]string{"tier": "human"}, secretstore.TagCheck{}); err != secretstore.ErrTagsChanged {
				t.Errorf("a retag of tags another writer changed since they were read answered %v, want ErrTagsChanged", err)
			}
		})
	}
}
