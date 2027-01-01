package launcher

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

func TestTheEndOfATurnSaysWhetherItWasACompaction(t *testing.T) {
	t.Parallel()
	for _, compaction := range []bool{false, true} {
		if line := turnEndOf(journal.End{Turn: "turn-1", Compaction: compaction}); line.Compaction != compaction {
			t.Errorf("the end of a turn says compaction %t, want %t", line.Compaction, compaction)
		}
	}
}

// TestTheEndOfATurnCarriesNoToolCallTitles holds the titles of the agent's open tool calls inside the
// pod. A title can be a whole command line, which belongs in no log and in nothing the launcher sends.
func TestTheEndOfATurnCarriesNoToolCallTitles(t *testing.T) {
	t.Parallel()
	const secret = "psql postgres://user:hunter2@db/legion -c 'select * from people'"
	debt := journal.Debt{
		End: journal.End{Turn: "turn-1", Number: 3, Reason: launcherwire.EndReasonInterrupted, At: time.Unix(1700000000, 0).UTC(),
			Overdue: &journal.Overdue{ID: "call-1", Name: "Bash", Title: secret, Since: time.Unix(1699990000, 0).UTC(), Limit: time.Hour}},
		Calls: []journal.Call{{ID: "call-1", Title: secret}},
	}
	line := turnEndOf(debt.End)
	said := &lockedBuffer{}
	if err := shimwire.NewWriter(said).WriteFrame(shimwire.LauncherTurnEnded{ID: "id-1", Generation: 7, Session: "ses-1", End: line}); err != nil {
		t.Fatal(err)
	}
	body := said.String()
	if strings.Contains(string(body), "hunter2") || strings.Contains(string(body), "call-1") {
		t.Fatalf("the end of a turn carries the agent's open tool calls to the daemon: %s", body)
	}
	if line.Turn != "turn-1" || line.Number != 3 || line.Reason != launcherwire.EndReasonInterrupted {
		t.Fatalf("the end of a turn = %#v, want the turn, its number and its reason", line)
	}
	if want := (shimwire.LauncherOverdueCall{Name: "Bash", Since: time.Unix(1699990000, 0).UTC(), LimitSeconds: 3600}); line.Overdue == nil || *line.Overdue != want {
		t.Fatalf("the end of a turn names the call %+v, want %+v", line.Overdue, want)
	}
}
