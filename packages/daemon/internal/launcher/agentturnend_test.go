package launcher

import (
	"encoding/json"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestTheEndOfATurnCarriesNoToolCallTitles holds the titles of the agent's open tool calls inside the
// pod. A title can be a whole command line, which belongs in no log and in nothing the launcher sends.
func TestTheEndOfATurnCarriesNoToolCallTitles(t *testing.T) {
	t.Parallel()
	const secret = "psql postgres://user:hunter2@db/legion -c 'select * from people'"
	debt := journal.Debt{
		End:   journal.End{Turn: "turn-1", Number: 3, Reason: launcherwire.EndReasonInterrupted, At: time.Unix(1700000000, 0).UTC()},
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
}

func TestALauncherReplaysTheProviderCodeFromTheTurnJournal(t *testing.T) {
	t.Parallel()
	journalDir := t.TempDir()
	at := time.Unix(1700000000, 0).UTC()
	j, err := journal.Open(journalDir, func() time.Time { return at })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = j.Close() })
	if err := j.NewRun("g7"); err != nil {
		t.Fatal(err)
	}
	if err := j.SetConversation(journal.Conversation{ID: "ses-1"}); err != nil {
		t.Fatal(err)
	}
	turn, err := j.BeginTurn(journal.KindWork, "")
	if err != nil {
		t.Fatal(err)
	}
	var outcome journal.Ending
	if err := json.Unmarshal([]byte(`{"reason":"failed","error":{"code":"529","message":"overloaded","provider_code":true}}`), &outcome); err != nil {
		t.Fatal(err)
	}
	if _, err := j.EndTurn(turn.ID, outcome, nil); err != nil {
		t.Fatal(err)
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := journal.Open(journalDir, func() time.Time { return at.Add(time.Minute) })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	ends := reopened.Unconfirmed()
	if len(ends) != 1 {
		t.Fatalf("reopened journal has %d ends, want 1", len(ends))
	}
	frame, err := turnEndedFrame(ends[0])
	if err != nil {
		t.Fatal(err)
	}
	said := &lockedBuffer{}
	if err := shimwire.NewWriter(said).WriteFrame(frame); err != nil {
		t.Fatal(err)
	}
	if frame.Generation != 7 || frame.Session != "ses-1" || !frame.End.At.Equal(at) ||
		!strings.Contains(said.String(), `"code":"529"`) || !strings.Contains(said.String(), `"providerCode":true`) {
		t.Fatalf("replayed end = %s, want the original generation, session, time and provider code 529", said.String())
	}
}

func TestAProviderFailureSendsTheCurrentLauncherStateBeforeItsReceipt(t *testing.T) {
	t.Parallel()
	m := commandManager(t)
	wire, daemon := net.Pipe()
	t.Cleanup(func() { _ = wire.Close(); _ = daemon.Close() })
	if err := daemon.SetDeadline(time.Now().Add(testwait.Remaining(t))); err != nil {
		t.Fatal(err)
	}
	calls := &agentCalls{conn: wire, waits: map[string]chan shimwire.Frame{}}
	m.writer, m.agentRuns, m.agentCalls = shimwire.NewWriter(wire), true, calls
	m.child = &child{generation: 7, pid: 42, agentRun: &shimwire.LauncherAgent{Session: "current", Conversation: "current"}}
	var end journal.End
	if err := json.Unmarshal([]byte(`{"turn":"turn-1","number":1,"run":"g7","conversation":"current","reason":"failed","at":"2026-12-29T07:00:00Z","error":{"code":"429","message":"rate limited","provider_code":true}}`), &end); err != nil {
		t.Fatal(err)
	}

	answered := make(chan error, 1)
	go func() { answered <- (&agentDaemon{m: m}).TurnEnded(t.Context(), end) }()
	reader := shimwire.NewReader(daemon)
	first, err := readFrame(reader)
	state, ok := first.(shimwire.LauncherState)
	if err != nil || !ok || state.Child == nil || state.Child.Generation != 7 || state.Child.Agent == nil || state.Child.Agent.Session != "current" {
		t.Fatalf("daemon first read %#v, %v, want the live generation and conversation", first, err)
	}
	second, err := readFrame(reader)
	receipt, ok := second.(shimwire.LauncherTurnEnded)
	if err != nil || !ok || receipt.End.Turn != "turn-1" {
		t.Fatalf("daemon then read %#v, %v, want the receipt for turn-1", second, err)
	}
	m.agentAnswerFrame(calls)(shimwire.LauncherTurnEndedAnswer{ID: receipt.ID})
	if err := testwait.Receive(t, "the daemon's turn end acknowledgement", answered); err != nil {
		t.Fatal(err)
	}
}
