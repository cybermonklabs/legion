package claudebridge

import (
	"encoding/json"
	"os"
	"strings"
	"syscall"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
)

// saveCovers writes, as the launcher does after a committed save, the saved length beside r's
// transcript: its file and its whole size, once it holds a row of uuid.
func saveCovers(t *testing.T, r *rig, uuid string) {
	t.Helper()
	path := rigTranscript(r)
	r.waitFor("the transcript to hold the Send's row", func() bool {
		data, err := os.ReadFile(path)
		return err == nil && strings.Contains(string(data), `"uuid":"`+uuid+`"`)
	})
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	stat := info.Sys().(*syscall.Stat_t)
	data, err := json.Marshal(claudelaunch.SavedLength{Dev: uint64(stat.Dev), Ino: stat.Ino, Saved: info.Size()})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+claudelaunch.SavedLengthSuffix, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// In a pod whose disk dies with the pod (Config.SaveGate), a person's Send's settled line, after
// which its client posts the written receipt that reads "Delivered", goes out only once the
// launcher's committed save covers the Send's row, not at the bridge's own fsync of it: the take
// is answered take_unrecorded, and no settled line comes while the saved length stops short of
// the row. Once the save covers it, the settled line follows. A crash between the row's fsync and
// that save restarts on the transcript the save held, which lacks the row. The script's turn
// reached its own result before the crash, so the restart's receipts connection gets no settled
// line but the Send's transcript_unread line, with the report of its take, whose row the restart
// found missing, and which says in turn_ended that the turn ended; the Send's line, offered again,
// is answered transcript_unread, so the Send never reads "Delivered". A bridge that counts the row
// at its own fsync sends the settled line before any save, and after such a crash the Send reads
// "Delivered" for a row no transcript holds.
func TestADefaultPodsSettledLineWaitsForTheLaunchersSaveOfItsRow(t *testing.T) {
	for _, saved := range []bool{true, false} {
		t.Run(map[bool]string{true: "the save commits", false: "a crash before the save"}[saved], func(t *testing.T) {
			files := &journalFiles{}
			gate := func(cfg *Config) { cfg.journalFile, cfg.SaveGate = files.open, true }
			r := startRigWith(t, readAhead, nil, gate, "-p", "--resume", sessionID)
			inbox := r.dialInbox()
			inbox.writeLine(marked("send", dispatchUUID, sendScript))
			if got := inbox.answer(); got.ID != "send" || got.OK || got.Code != codeTakeUnrecorded {
				t.Fatalf("send got %+v before any save, want %s; the bridge logged:\n%s", got, codeTakeUnrecorded, r.log)
			}
			receipts := r.receiptsReading("before the save")
			for range 3 {
				receipts.noAnswer()
			}
			if !saved {
				restarted := r.crashed(files, nil, func(cfg *Config) { cfg.SaveGate = true })
				after := restarted.receiptsReading("after the restart")
				restarted.logged("bytes of the native transcript in")
				var line receiptLine
				after.readLine(&line)
				if line.Kind != codeTranscriptUnread || line.ID != "send" || line.Taken == nil || line.Taken.Reason != takenTurnIncomplete || !line.Taken.TurnEnded {
					t.Fatalf("the restart's receipts connection sent %+v with the report %+v, want the Send's %s line with its take's report, %s with turn_ended; the bridge logged:\n%s", line, line.Taken, codeTranscriptUnread, takenTurnIncomplete, restarted.log)
				}
				after.writeLine(map[string]string{"kind": "ack", "id": line.ID, "uuid": line.UUID, "of": line.Kind})
				after.noAnswer()
				again := restarted.dialInbox()
				again.writeLine(marked("send", dispatchUUID, sendScript))
				if got := again.answer(); got.ID != "send" || got.OK || got.Code != codeTranscriptUnread {
					t.Fatalf("the Send's line after the restart got %+v, want %s: no transcript holds its row; the bridge logged:\n%s", got, codeTranscriptUnread, restarted.log)
				}
				after.noAnswer()
				return
			}
			saveCovers(t, r, dispatchUUID)
			if _, err := receipts.readReceipts(JournalAckSettled, []string{"send"}); err != nil {
				t.Fatalf("%v once the save covers the row; the bridge logged:\n%s", err, r.log)
			}
		})
	}
}
