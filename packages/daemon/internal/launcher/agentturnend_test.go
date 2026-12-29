package launcher

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// TestTheEndOfATurnCarriesNoToolCallTitles holds the titles of the agent's open tool calls inside the
// pod. A title can be a whole command line, which belongs in no log and in nothing the launcher sends.
func TestTheEndOfATurnCarriesNoToolCallTitles(t *testing.T) {
	t.Parallel()
	const secret = "psql postgres://user:hunter2@db/legion -c 'select * from people'"
	kept, err := journal.Open(t.TempDir(), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(kept.NewRun("g7"), kept.SetConversation(journal.Conversation{ID: "ses-1", Directory: "/work"})); err != nil {
		t.Fatal(err)
	}
	turn, err := kept.BeginTurn(journal.KindWork, "message-1")
	if err != nil {
		t.Fatal(err)
	}
	end, err := kept.EndTurn(turn.ID, journal.Ending{Reason: launcherwire.EndReasonInterrupted}, nil, journal.Call{ID: "call-1", Title: secret})
	if err != nil {
		t.Fatal(err)
	}
	if debt, owed := kept.Owed(); !owed || len(debt.Calls) != 1 || debt.Calls[0].Title != secret {
		t.Fatalf("the journal owes %+v, want the turn with its open tool call: without it this test shows nothing", debt)
	}
	line := turnEndOf(end)
	said := &lockedBuffer{}
	if err := shimwire.NewWriter(said).WriteFrame(shimwire.LauncherTurnEnded{ID: "id-1", Generation: 7, Session: "ses-1", End: line}); err != nil {
		t.Fatal(err)
	}
	body := said.String()
	if strings.Contains(string(body), "hunter2") || strings.Contains(string(body), "call-1") {
		t.Fatalf("the end of a turn carries the agent's open tool calls to the daemon: %s", body)
	}
	if line.Turn != turn.ID || line.Number != 1 || line.Reason != launcherwire.EndReasonInterrupted {
		t.Fatalf("the end of a turn = %#v, want the turn, its number and its reason", line)
	}
}
