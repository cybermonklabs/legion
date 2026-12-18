package claudebridge

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// The report a restart makes of a take with its turn incomplete (reportIncomplete) is what that
// take's cannot-tell answer and line carry (takenOf), whatever the journal holds of it: its tool
// names deduplicated in their order, empty names dropped, each cut to Dispatch's bound of 200
// bytes at a character's start, and the list cut to Dispatch's bound of 64. A bridge that keeps
// the names as given sends a report Dispatch refuses; one that reads only the journal tells the
// client row_unsaved or nothing for a turn it found incomplete.
func TestAReportOfATakeWithItsTurnIncompleteIsWhatItsCannotTellAnswerCarries(t *testing.T) {
	long := strings.Repeat("a", takenToolNameMaxBytes-1) + "é"
	names := []string{"Bash", "", "Read", "Bash", long}
	for i := range takenToolNamesMax {
		names = append(names, fmt.Sprintf("mcp__tool_%d", i))
	}
	b := &bridge{}
	a := JournalAttempt{ID: "send", UUID: dispatchUUID}
	if got := b.takenOf(a); got != nil {
		t.Fatalf("takenOf a take nothing reported is %+v, want none", got)
	}
	b.reportIncomplete(a, takenReport{Reason: takenTurnIncomplete, Tools: names, ToolRecord: takenToolsNamed, TurnEnded: true, HistoryLost: true})
	kept := append([]string{"Bash", "Read", long[:takenToolNameMaxBytes-1]}, names[5:5+takenToolNamesMax-3]...)
	want := takenReport{Reason: takenTurnIncomplete, Tools: kept, ToolRecord: takenToolsNamed, TurnEnded: true, HistoryLost: true}
	got := b.takenOf(a)
	if got == nil || !reflect.DeepEqual(*got, want) {
		t.Fatalf("takenOf the reported take is %+v, want %+v", got, want)
	}
	if other := b.takenOf(JournalAttempt{ID: "send", UUID: otherUUID}); other != nil {
		t.Fatalf("takenOf another attempt of the message is %+v, want none", other)
	}
}

// A take that its echo or a result proves, with no report of a restart, carries row_unsaved on its
// cannot-tell answer and line; a newer take of the attempt by its row carries nothing, and once the
// attempt's settled line is acknowledged its take carries nothing, nor does a restart's report of
// it. A bridge that reads an older take record, or keeps a settled one, tells the client the take
// is unsaved after a sync covered its row.
func TestTheReportOfATakeFollowsItsNewestTakeRecordUntilItsSettledLineIsAcknowledged(t *testing.T) {
	b := &bridge{}
	echoed, restarted := JournalAttempt{ID: "send", UUID: dispatchUUID}, JournalAttempt{ID: "other", UUID: otherUUID}
	take := func(a JournalAttempt, evidence string) JournalRecord {
		return JournalRecord{Kind: JournalTake, ID: a.ID, UUID: a.UUID, Evidence: evidence}
	}
	settled := func(a JournalAttempt) JournalRecord {
		return JournalRecord{Kind: JournalAck, ID: a.ID, UUID: a.UUID, Of: JournalAckSettled}
	}
	unsaved := &takenReport{Reason: takenRowUnsaved}
	b.reportIncomplete(restarted, takenReport{Reason: takenTurnIncomplete, ToolRecord: takenToolsUnknown})
	for _, step := range []struct {
		name    string
		records []JournalRecord
		want    *takenReport
	}{
		{name: "a take by its echo", records: []JournalRecord{take(echoed, JournalEvidenceEcho)}, want: unsaved},
		{name: "a newer take by its row", records: []JournalRecord{take(echoed, JournalEvidenceRow)}},
		{name: "a newer take by a result", records: []JournalRecord{take(echoed, JournalEvidenceResult)}, want: unsaved},
		{name: "its settled line acknowledged", records: []JournalRecord{settled(echoed), settled(restarted)}},
	} {
		b.indexTakes(step.records)
		if got := b.takenOf(echoed); !reflect.DeepEqual(got, step.want) {
			t.Fatalf("after %s, takenOf the take is %+v, want %+v", step.name, got, step.want)
		}
	}
	if got := b.takenOf(restarted); got != nil {
		t.Fatalf("takenOf a reported take whose settled line is acknowledged is %+v, want none", got)
	}
}
