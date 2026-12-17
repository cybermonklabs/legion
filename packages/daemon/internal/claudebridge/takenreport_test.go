package claudebridge

import (
	"fmt"
	"reflect"
	"testing"
)

// The report a restart makes of a take with its turn incomplete (reportIncomplete) is what that
// take's cannot-tell answer and line carry (takenOf), whatever the journal holds of it: its tool
// names deduplicated in their order, empty names dropped, and cut to Dispatch's bound of 64. A
// bridge that keeps the names as given sends a report Dispatch refuses; one that reads only the
// journal tells the client row_unsaved or nothing for a turn it found incomplete.
func TestAReportOfATakeWithItsTurnIncompleteIsWhatItsCannotTellAnswerCarries(t *testing.T) {
	names := []string{"Bash", "", "Read", "Bash"}
	for i := range takenToolNamesMax {
		names = append(names, fmt.Sprintf("mcp__tool_%d", i))
	}
	b := &bridge{}
	a := JournalAttempt{ID: "send", UUID: dispatchUUID}
	if got := b.takenOf(a); got != nil {
		t.Fatalf("takenOf a take nothing reported is %+v, want none", got)
	}
	b.reportIncomplete(a, takenReport{Reason: takenTurnIncomplete, Tools: names, ToolRecord: takenToolsNamed, TurnEnded: true, HistoryLost: true})
	want := takenReport{Reason: takenTurnIncomplete, Tools: append([]string{"Bash", "Read"}, names[4:4+takenToolNamesMax-2]...), ToolRecord: takenToolsNamed, TurnEnded: true, HistoryLost: true}
	got := b.takenOf(a)
	if got == nil || !reflect.DeepEqual(*got, want) {
		t.Fatalf("takenOf the reported take is %+v, want %+v", got, want)
	}
	if other := b.takenOf(JournalAttempt{ID: "send", UUID: otherUUID}); other != nil {
		t.Fatalf("takenOf another attempt of the message is %+v, want none", other)
	}
}
