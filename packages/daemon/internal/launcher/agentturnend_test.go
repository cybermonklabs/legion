package launcher

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
	"github.com/sjawhar/legion/daemon/internal/claim"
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

func TestTheEvidenceOfAnOverdueCallStandsBesideTheEndAndNotInIt(t *testing.T) {
	t.Parallel()
	began := time.Unix(1699990000, 0).UTC()
	end := journal.End{Run: "g9", Turn: "turn-1", Conversation: "ses-1", Number: 3,
		Ending: journal.Ending{Reason: launcherwire.EndReasonInterrupted},
		Overdue: &journal.Overdue{ID: "call-1", Name: "Bash", Title: "the title", Since: began, Limit: time.Hour, Arguments: `command="make deploy"`,
			Tree: &journal.ProcessTree{More: 2, Unread: "why", Processes: []journal.Process{
				{PID: 41, Parent: 40, Command: "make deploy", Since: began, State: "S", CPU: 30 * time.Millisecond, Call: "toolu_1"}}}}}
	frame, err := turnEndedFrame(end)
	if err != nil {
		t.Fatal(err)
	}
	want := shimwire.LauncherOverdueEvidence{Arguments: `command="make deploy"`, More: 2, Unread: "why", Processes: []shimwire.LauncherProcess{
		{PID: 41, Parent: 40, Command: "make deploy", Since: began, State: "S", CPUMillis: 30, Call: "toolu_1"}}}
	if frame.Evidence == nil || !reflect.DeepEqual(*frame.Evidence, want) {
		t.Errorf("the line has the evidence %+v, want %+v", frame.Evidence, want)
	}
	saved, err := json.Marshal(frame.End)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(saved), "make deploy") {
		t.Errorf("the end that the daemon saves is %s, want no command in it", saved)
	}
	end.Overdue = nil
	if frame, err := turnEndedFrame(end); err != nil || frame.Evidence != nil {
		t.Errorf("the line of a turn without an overdue call has the evidence %+v (%v), want none", frame.Evidence, err)
	}
}

func TestTheEndOfATurnNamesTheLaunchesOfTheTurn(t *testing.T) {
	t.Parallel()
	worked := journal.Launch{Issue: "LEG-7", Task: "build", Attempt: "a1", Number: 1, BindingID: "b1"}
	silent := journal.Launch{Issue: "LEG-9", Task: "test", Attempt: "a2", Number: 2, BindingID: "b2"}
	line := turnEndOf(journal.End{Turn: "turn-1", Ending: journal.Ending{Launches: []journal.Launch{worked}, Silent: &silent}})
	if want := (claim.TaskLaunch{Issue: "LEG-7", Task: "build", Attempt: "a1", Launch: 1}); len(line.Launches) != 1 ||
		line.Launches[0].TaskLaunch != want || line.Launches[0].BindingID != "b1" {
		t.Errorf("the line names the launches %+v, want %+v with the binding b1", line.Launches, want)
	}
	if want := (claim.TaskLaunch{Issue: "LEG-9", Task: "test", Attempt: "a2", Launch: 2}); line.Silent == nil || *line.Silent != want {
		t.Errorf("the line says that the agent is silent about %+v, want %+v", line.Silent, want)
	}
	if line := turnEndOf(journal.End{Turn: "turn-2"}); line.Silent != nil {
		t.Errorf("the line says that the agent is silent about %+v, and its end does not", *line.Silent)
	}
}

// A person's stop is work of the agent, as in the journal, so the end of a stopped turn never says that it asked nothing.
func TestTheEndOfATurnSaysWhetherItAskedTheModel(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		asked  bool
		reason launcherwire.EndReason
		want   bool
	}{
		{asked: true, reason: launcherwire.EndReasonCompleted},
		{asked: true, reason: launcherwire.EndReasonStopped},
		{reason: launcherwire.EndReasonCompleted, want: true},
		{reason: launcherwire.EndReasonStopped},
	} {
		end := journal.End{Turn: "turn-1", Ending: journal.Ending{Reason: tc.reason}, Unasked: !tc.asked}
		if line := turnEndOf(end); line.Unasked != tc.want {
			t.Errorf("the end of a turn that was %s, and that asked the model: %t, says unasked %t, want %t", tc.reason, tc.asked, line.Unasked, tc.want)
		}
	}
}

// TestTheEndOfATurnCarriesNoToolCallTitles holds the titles of the agent's open tool calls inside the
// pod. A title can be a whole command line, which belongs in no log and in nothing the launcher sends. The one exception
// is the evidence beside the end, of which only the notice to the architect tells.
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
