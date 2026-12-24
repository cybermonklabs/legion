package launcher

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The inputs of the real repaired-session row, which TestMain's guard keeps.
const (
	lostWriteConfigEnv  = "LEGION_LOST_WRITE_CONFIG"
	lostWriteSessionEnv = "LEGION_LOST_WRITE_SESSION"
	lostWriteOutEnv     = "LEGION_LOST_WRITE_OUT"
)

func init() {
	guardKeep = append(guardKeep, lostWriteConfigEnv, lostWriteSessionEnv, lostWriteOutEnv)
}

// A real Claude Code session whose transcript the Claude Code bridge repaired at a start after a
// lost write (LEGION_LOST_WRITE_CONFIG, its configuration directory, and LEGION_LOST_WRITE_SESSION,
// its session): its transcript holds the rows the repair wrote, labelled as Legion's, and the
// bridge's journal the records the repair wrote from. A generation saves both through the
// launcher's keeper, the journal as the bridge's store append does; a replacement generation on a
// pod that lost its disk finds both restored before its child starts, byte for byte.
// LEGION_LOST_WRITE_OUT, where set, receives what the replacement found, for a resume of the same
// session from the restored files alone.
func TestTheLaunchersSaveAndRestoreKeepATranscriptTheBridgeRepairedAndItsJournal(t *testing.T) {
	config, session := os.Getenv(lostWriteConfigEnv), os.Getenv(lostWriteSessionEnv)
	if config == "" || session == "" {
		t.Skip(lostWriteConfigEnv + " and " + lostWriteSessionEnv + " name no repaired session")
	}
	found, err := filepath.Glob(filepath.Join(config, "projects", "*", session+".jsonl"))
	if err != nil || len(found) != 1 {
		t.Fatalf("the session's transcript under %s: %v, %v", config, found, err)
	}
	transcript, err := os.ReadFile(found[0])
	if err != nil {
		t.Fatal(err)
	}
	journal, err := os.ReadFile(claudelaunch.JournalPath(config, session))
	if err != nil {
		t.Fatal(err)
	}
	_, dsnFile := testdb.DSNFile(t, "legion_launcher_lost_write_test")
	c := claudeRigOn(t, newSessionRig(t, Config{}), dsnFile)
	journalPath := claudelaunch.JournalPath(c.configDir, claudeSession)
	store, err := ompsessions.OpenJournalStore([]string{ompsessions.StorageVariable + "=" + ompsessions.SQLStorage,
		ompsessions.DSNFileVariable + "=" + c.dsnFile}, journalPath)
	if err != nil || store == nil {
		t.Fatalf("OpenJournalStore = %v, %v", store, err)
	}
	if err := store.Append(context.Background(), journal); err != nil {
		t.Fatal(err)
	}
	c.launch(1, "exec sleep 600", false)
	write(t, c.transcript, string(transcript), time.Now())
	c.awaitRow(c.transcript, string(transcript))
	c.stop(1)
	if err := os.RemoveAll(c.configDir); err != nil {
		t.Fatal(err)
	}
	told := t.TempDir()
	seenTranscript, seenJournal := filepath.Join(told, "transcript"), filepath.Join(told, "journal")
	c.launch(2, fmt.Sprintf(`cat %q > %q.tmp && cat %q > %q.tmp && mv %q.tmp %q && mv %q.tmp %q; exec sleep 600`,
		journalPath, seenJournal, c.transcript, seenTranscript, seenJournal, seenJournal, seenTranscript, seenTranscript), true)
	if got := seen(t, seenTranscript); got != string(transcript) {
		t.Errorf("the replacement's child found a transcript of %d bytes, want the %d the repaired session holds", len(got), len(transcript))
	}
	if got := seen(t, seenJournal); got != string(journal) {
		t.Errorf("the replacement's child found a journal of %d bytes, want the %d the repaired session's bridge wrote", len(got), len(journal))
	}
	if out := os.Getenv(lostWriteOutEnv); out != "" {
		for name, from := range map[string]string{"transcript.jsonl": seenTranscript, "journal.jsonl": seenJournal} {
			data, err := os.ReadFile(from)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(out, name), data, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	c.stop(2)
}

func (c *claudeRig) awaitRow(path, want string) {
	c.t.Helper()
	var got string
	var ok bool
	if !testwait.Holds(waitBound(c.t), 20*time.Millisecond, func() bool {
		got, ok = c.row(path)
		return ok && got == want
	}) {
		c.t.Fatalf("the table holds %q (row %t) at %s, want %q", got, ok, path, want)
	}
}
