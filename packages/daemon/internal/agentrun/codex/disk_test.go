package codex

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/agentrun/rows"
)

func TestNoMessageIsShownBeforeItsFileIsOnTheDisk(t *testing.T) {
	t.Parallel()
	const conversation, sent = "019b7324-1c3e-7d90-b1b8-1f0c6b3f9a11", "f46f58b9-2f0c-4a35-8f55-0f1f6a3f7d01"
	home := t.TempDir()
	path := filepath.Join(home, "sessions", "2026", "12", "31", "rollout-2026-12-31T09-15-32-"+conversation+".jsonl")
	row := `{"timestamp":"2026-12-31T09:15:32.422Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","id":"item_1","client_id":"` + sent + `","content":[{"type":"text","text":"Do it."}]}}}` + "\n"
	if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, []byte(row), 0o600)); err != nil {
		t.Fatal(err)
	}
	fails := errors.New("the disk is full")
	program := &Codex{settings: Settings{Home: home}, disk: rows.Disk{Sync: func(string) error { return fails }}}
	if shown, err := program.Shows(conversation, []string{sent}); shown.ID != "" || !errors.Is(err, fails) {
		t.Errorf("a file that is not on the disk: %+v, %v, want no message and %v", shown, err, fails)
	}
	fails = nil
	if shown, err := program.Shows(conversation, []string{sent}); shown.ID != sent || err != nil {
		t.Errorf("a file that is on the disk: %+v, %v, want the message", shown, err)
	}
}
