package claudecode

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/agentrun/rows"
)

func TestNoMessageIsShownBeforeItsFileIsOnTheDisk(t *testing.T) {
	t.Parallel()
	const conversation, sent = "3a1b9a52-7a0f-4dd5-9d8b-0f7a4f6d3f0e", "0eb10362-6839-4491-a4af-ee04804b3801"
	directory := t.TempDir()
	path := filepath.Join(directory, "projects", "-work", conversation+".jsonl")
	row := `{"type":"user","message":{"role":"user","content":"Do it."},"uuid":"` + sent + `","timestamp":"2026-12-31T09:15:32.422Z","origin":{"kind":"human"}}` + "\n"
	if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, []byte(row), 0o600)); err != nil {
		t.Fatal(err)
	}
	fails := errors.New("the disk is full")
	claude := &Claude{settings: Settings{ConfigDir: directory}, disk: rows.Disk{Sync: func(string) error { return fails }}}
	if shown, err := claude.Shows(conversation, []string{sent}); shown.ID != "" || !errors.Is(err, fails) {
		t.Errorf("a file that is not on the disk: %+v, %v, want no message and %v", shown, err, fails)
	}
	fails = nil
	if shown, err := claude.Shows(conversation, []string{sent}); shown.ID != sent || err != nil {
		t.Errorf("a file that is on the disk: %+v, %v, want the message", shown, err)
	}
}
