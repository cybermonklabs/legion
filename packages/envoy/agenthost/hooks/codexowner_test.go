package hooks

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSharedMutationTicketReleaseFailureKeepsTheRecord(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root removes a file from a read-only directory")
	}
	root := t.TempDir()
	gate := filepath.Join(root, "codex-servers", "1", "mutations-1")
	file := filepath.Join(root, "codex-sessions", "1", "thread.json")
	var stderr bytes.Buffer
	run := &Invocation{Process: &Process{Stderr: &stderr, Lookup: os.LookupEnv, Now: time.Now, ProcRoot: "/proc"}}
	t.Cleanup(func() { _ = os.Chmod(gate, 0o700) })
	err := run.withSharedCodexMutation(context.Background(), gate, time.Now().Add(sharedRecordTimeout), func() error {
		source := "startup"
		started := "1"
		if err := writeCodexSessionRecord(file, &codexSessionRecord{SessionID: "thread", TranscriptPath: "/t.jsonl", CodexHome: "/h", Cwd: "/w", Source: &source, CodexStarted: &started}); err != nil {
			return err
		}
		return os.Chmod(gate, 0o500)
	})
	if err != nil {
		t.Fatalf("codex-shared.test.ts:664: the write under the gate failed: %v", err)
	}
	if _, err := os.Stat(file); err != nil {
		t.Fatalf("codex-shared.test.ts:664: the record is missing: %v", err)
	}
	text := stderr.String()
	prefix := "envoy-channel: could not release the shared Codex mutation ticket in " + gate + ": EACCES: permission denied"
	if !strings.HasPrefix(text, prefix) || !strings.HasSuffix(text, ". Retrying release.\n") {
		t.Errorf("codex-shared.test.ts:664: stderr %q", text)
	}
	if strings.Contains(text, "was not recorded") || strings.Contains(text, "could not record the session id") {
		t.Errorf("codex-shared.test.ts:664: a recorded thread is reported unrecorded: %q", text)
	}
	ticket := filepath.Join(gate, "1.json")
	if _, err := os.Stat(ticket); err != nil {
		t.Fatalf("the ticket the release could not remove is gone: %v", err)
	}
	if err := os.Chmod(gate, 0o700); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(ticket); errors.Is(err, fs.ErrNotExist) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the release retry did not remove the ticket within 5 s")
		}
		time.Sleep(20 * time.Millisecond)
	}
}
