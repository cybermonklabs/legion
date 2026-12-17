package claudebridge

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
)

// The journal holds a stopped turn's repair durable (JournalRecoveryRepaired), which marks that a
// start wrote its rows once, not that the transcript a later start restores still holds them. Where
// the restored transcript predates the repair, as where the store kept the repair's record but the
// launcher's save after it never reached the store, the start writes the stopped turn again, each
// row once, so Claude Code starts on the turn stopped and the restart takes the Send on its row,
// handing nothing over. Where the restored transcript holds both rows, the start writes nothing and
// records nothing more. A start that skips every attempt with a durable repair leaves the first
// case's Send with no row and no handover: the session loses it.
func TestAStoppedTurnWhoseRepairIsDurableIsPlannedFromTheRestoredTranscript(t *testing.T) {
	_, line := repairSeed(t, true)
	message := frameMessage(t, line)
	frame := legionRow(dispatchUUID, repairParent, "frame", message)
	stopped := legionRow(repairInterrupt, dispatchUUID, "interrupt", json.RawMessage(interrupted))
	for _, row := range []struct {
		name     string
		restored string
		wrote    bool
	}{
		{name: "a transcript from before the repair", restored: claudeRow(repairParent, ""), wrote: true},
		{name: "a transcript that holds the repaired rows", restored: claudeRow(repairParent, "") + frame + stopped},
	} {
		t.Run(row.name, func(t *testing.T) {
			seed, _ := repairSeed(t, true, JournalRecord{Kind: recoveryRepairedKind, ID: "send", UUID: dispatchUUID, Rows: []string{dispatchUUID, repairInterrupt}, Size: 1})
			r := repairRig(t, nil, seed, func(config string) {
				writeRestored(t, restoredTranscript(config), row.restored)
			})
			if got, want := startedOn(r), []string{startedOnParent, startedOnFrame, startedOnInterrupt}; !slices.Equal(got, want) {
				t.Fatalf("Claude Code started on rows %q, want %q: the turn stopped; the bridge logged:\n%s", got, want, r.log)
			}
			stoppedTurnRows(t, rowsAt(t, rigTranscript(r)), 1, message, r.log.String())
			if wrote := strings.Contains(r.log.String(), "the start writes the stopped turn of attempt "+dispatchUUID); wrote != row.wrote {
				t.Fatalf("the start wrote the stopped turn %t, want %t; the bridge logged:\n%s", wrote, row.wrote, r.log)
			}
			if !row.wrote {
				data, err := os.ReadFile(rigTranscript(r))
				if err != nil {
					t.Fatal(err)
				}
				if string(data) != row.restored {
					t.Fatalf("the start changed a transcript that held the repaired rows:\n%s", data)
				}
				if records := r.journalAll(recoveryRepairedKind, dispatchUUID); len(records) != 1 {
					t.Fatalf("the journal holds %d records of the repair, want the durable one alone: %+v", len(records), records)
				}
			}
			r.logged("the restart takes attempt " + dispatchUUID + ": the journal holds a take of it, and the restored transcript holds the stopped turn the start wrote of it")
			inbox := r.dialInbox()
			inbox.writeLine(marked("send", dispatchUUID, sendScript))
			r.takenOnceSynced(inbox, "send")
			r.quiet()
			if n := r.writes(dispatchUUID); n != 0 {
				t.Fatalf("the frame was handed over %d times; the bridge logged:\n%s", n, r.log)
			}
		})
	}
}
