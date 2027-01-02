package supervise

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
)

const toolArgs = `{"command":"echo hi"}`

func toolArgsHash(args string) string {
	if args == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(args))
	return hex.EncodeToString(sum[:8])
}

func (h *harness) stepped(tool, callID string, args string, end bool) {
	h.t.Helper()
	step := StreamToolStep{Claim: h.token, Tool: tool, CallID: callID, End: end, ConnSequence: h.conn.Sequence()}
	if !end {
		step.ArgsBytes, step.ArgsHash = len(args), toolArgsHash(args)
	}
	h.must(step)
}

func TestACallsStartAndEndLeaveTheRecordNamingThatCallWithBothTimes(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateWorking)
	h.advance(time.Second)
	startedAt := h.clock.Now()
	h.stepped("bash", "toolu_turn1_0", toolArgs, false)

	open := h.store.step(h.token)
	if open.Tool != "bash" || open.CallID != "toolu_turn1_0" || open.ArgsBytes != len(toolArgs) || open.ArgsHash == "" {
		t.Fatalf("the record of the open call = %+v, want bash/toolu_turn1_0 with %d bytes measured and hashed", open, len(toolArgs))
	}
	if !open.StartedAt.Equal(startedAt) || !open.EndedAt.IsZero() || !open.At.Equal(startedAt) {
		t.Fatalf("the open call's times = %+v, want it started at %s and still open", open, startedAt)
	}

	h.advance(2 * time.Second)
	endedAt := h.clock.Now()
	h.stepped("bash", "toolu_turn1_0", "", true)

	ended := h.store.step(h.token)
	if ended.Tool != open.Tool || ended.CallID != open.CallID ||
		ended.ArgsBytes != open.ArgsBytes || ended.ArgsHash != open.ArgsHash {
		t.Fatalf("the record at the end = %+v, want the call the start named, with its arguments measured: %+v", ended, open)
	}
	if !ended.StartedAt.Equal(startedAt) || !ended.EndedAt.Equal(endedAt) || !ended.At.Equal(endedAt) {
		t.Fatalf("the ended call's times = %+v, want %s to %s", ended, startedAt, endedAt)
	}
}

func TestTwoConcurrentToolStepsOfOneToolWithIdenticalArgumentsAreToldApart(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateWorking)
	h.advance(time.Second)
	firstStarted := h.clock.Now()
	h.stepped("bash", "toolu_turn1_0", toolArgs, false)
	h.advance(time.Second)
	secondStarted := h.clock.Now()
	h.stepped("bash", "toolu_turn1_1", toolArgs, false)

	h.advance(time.Second)
	h.stepped("bash", "toolu_turn1_1", "", true)
	second := h.store.step(h.token)
	if second.CallID != "toolu_turn1_1" || !second.StartedAt.Equal(secondStarted) || !second.EndedAt.Equal(h.clock.Now()) {
		t.Fatalf("the record after the second call ended = %+v, want toolu_turn1_1 started at %s", second, secondStarted)
	}

	h.advance(time.Second)
	h.stepped("bash", "toolu_turn1_0", "", true)
	first := h.store.step(h.token)
	if first.CallID != "toolu_turn1_0" || !first.StartedAt.Equal(firstStarted) || !first.EndedAt.Equal(h.clock.Now()) {
		t.Fatalf("the record after the first call ended = %+v, want toolu_turn1_0 started at %s, not the other call's start", first, firstStarted)
	}
	if first.ArgsHash != second.ArgsHash || first.ArgsBytes != second.ArgsBytes {
		t.Fatalf("calls with byte-identical arguments measured differently: %+v and %+v", first, second)
	}
}

func TestAFrameOfADeadIncarnationRecordsItsCallAndMovesNoStepTime(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateWorking)
	h.advance(time.Second)
	live := h.clock.Now()
	h.stepped("bash", "toolu_turn1_0", toolArgs, false)
	replaced := h.conn.Sequence()

	h.conns.Register(h.token, fake.NewConn())
	h.advance(time.Second)
	const replayedArgs = `{"path":"README.md"}`
	h.must(StreamToolStep{Claim: h.token, Tool: "read", CallID: "toolu_turn0_9",
		ArgsBytes: len(replayedArgs), ArgsHash: toolArgsHash(replayedArgs), ConnSequence: replaced})

	replayed := h.store.step(h.token)
	if replayed.CallID != "toolu_turn0_9" || replayed.Tool != "read" || replayed.ArgsBytes == 0 {
		t.Fatalf("the record after the replayed frame = %+v, want the call it names recorded", replayed)
	}
	if !replayed.At.Equal(live) {
		t.Fatalf("the claim's last step moved to %s, want it left at %s: the frame is of a connection that is gone", replayed.At, live)
	}

	h.conns.Remove(h.token)
	h.advance(time.Second)
	h.must(StreamToolStep{Claim: h.token, Tool: "write", CallID: "toolu_turn0_10", End: true, ConnSequence: replaced})
	if after := h.store.step(h.token); after.CallID != "toolu_turn0_10" || !after.At.Equal(live) {
		t.Fatalf("the record after a frame of no connection = %+v, want the call recorded and the last step still %s", after, live)
	}
}

func TestATurnWithNoToolStepKeepsItsStartAsTheLastStep(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.advance(time.Second)
	started := h.clock.Now()
	h.must(RequestDeliver{Claim: h.token, Task: "implement the plan"})
	h.must(StreamTurnStart{Claim: h.token})

	step := h.store.step(h.token)
	if !step.TurnStartedAt.Equal(started) {
		t.Fatalf("the turn's start = %s, want %s", step.TurnStartedAt, started)
	}
	if !step.At.IsZero() || step.CallID != "" || step.Tool != "" {
		t.Fatalf("the record of a claim that has stepped none = %+v, want the turn's start and no call", step)
	}
}

// The start of a turn moves the claim's issue. A turn that is no work of the agent, such as a command that Claude Code answers
// itself, moves nothing: a person who looks at an agent does not make its issue look busy.
func TestATurnWithoutWorkLeavesTheStartOfTheLastTurnWithWork(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateWorking)
	worked := h.store.step(h.token)
	if worked.TurnStartedAt.IsZero() {
		t.Fatal("UNKNOWN: the record has no start of the turn with work, so this test sees no change of it")
	}
	h.must(StreamTurnEnd{Claim: h.token})
	h.advance(time.Hour)
	h.must(StreamTurnStart{Claim: h.token, NoWork: true})
	h.wantState(StateWorking)
	if step := h.store.step(h.token); step != worked {
		t.Errorf("the record in a turn without work = %+v, want it as the turn with work left it: %+v", step, worked)
	}
	h.must(StreamTurnEnd{Claim: h.token})
	h.wantState(StateIdle)
	h.advance(time.Hour)
	h.must(StreamTurnStart{Claim: h.token})
	if step := h.store.step(h.token); !step.TurnStartedAt.Equal(h.clock.Now()) {
		t.Errorf("the next turn with work started at %s in the record, want %s", step.TurnStartedAt, h.clock.Now())
	}
}

// A launcher's connection refuses a typed task with an error that is no answer of its agent (taskway.Conns), also while a
// compaction runs there. So the machine takes no turn for it. The busy answer of a shim's agent still dates the turn it is in.
func TestOnlyTheBusyAnswerOfAShimsAgentDatesTheTurnThatRuns(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		launcher bool
		refusal  error
		state    ClaimState
		moves    bool
	}{
		"a launcher runs the agent": {launcher: true, state: StateIdle,
			refusal: errors.New("send a task: its launcher runs the agent's program, and the agent reads its task from Dispatch")},
		"a shim runs the agent": {refusal: promptRefusal("the agent is in a turn"), state: StateWorking, moves: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.reach(StateIdle)
			h.m.deps.AgentRun = func(claim.Token, uint64) bool { return tc.launcher }
			worked := h.store.step(h.token)
			h.advance(time.Hour)
			sent := len(h.prompts())
			h.conn.SetStreaming(true)
			h.conn.FailPrompt(tc.refusal)
			h.must(RequestDeliver{Claim: h.token, Task: "implement the next plan"})
			if got := len(h.prompts()); got != sent+1 {
				t.Fatalf("UNKNOWN: %d prompts went out, want one, so this case sees no refusal", got-sent)
			}
			h.wantState(tc.state)
			if step := h.store.step(h.token); step.TurnStartedAt.Equal(worked.TurnStartedAt) == tc.moves {
				t.Errorf("after the refusal the last turn with work started at %s, before it at %s; want it moved: %t",
					step.TurnStartedAt, worked.TurnStartedAt, tc.moves)
			}
			if !tc.launcher {
				return
			}
			h.must(StreamTurnStart{Claim: h.token, NoWork: true})
			h.wantState(StateWorking)
			if step := h.store.step(h.token); step != worked {
				t.Errorf("in the compaction the record is %+v, want it as the turn with work left it: %+v", step, worked)
			}
		})
	}
}

func TestATurnWithoutWorkIsSavedAsWorkingAndConfirmsItsDelivery(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: h.token, Task: "implement the plan"})
	before, sent := h.store.step(h.token), h.pending().ID
	h.must(StreamTurnStart{Claim: h.token, DeliveryID: sent, NoWork: true})
	saved := h.store.load(h.token)
	if saved.State != StateWorking || saved.LastTurnStart.IsZero() {
		t.Errorf("the saved claim is %s with the turn's start %s, want it working with that start", saved.State, saved.LastTurnStart)
	}
	if p := saved.Pending; p == nil || p.ID != sent || p.ConfirmedAt.IsZero() {
		t.Errorf("the saved delivery is %+v, want %s confirmed by the turn", p, sent)
	}
	if step := h.store.step(h.token); step != before {
		t.Errorf("the record of the work is %+v, want it left as it was: %+v", step, before)
	}
}

func TestATurnWithoutWorkPassesOnTheErrorOfItsWrite(t *testing.T) {
	t.Parallel()
	for _, noWork := range []bool{false, true} {
		h := newHarness(t)
		h.reach(StateIdle)
		h.store.fail("PutClaim", errBoom)
		if err := h.handle(StreamTurnStart{Claim: h.token, NoWork: noWork}); !errors.Is(err, errBoom) {
			t.Errorf("no work %t: the start of a turn whose write failed answered %v, want %v", noWork, err, errBoom)
		}
	}
}

func TestTheTurnsEndLeavesTheCallTheRecordNames(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateWorking)
	h.advance(time.Second)
	h.stepped("bash", "toolu_turn1_0", toolArgs, false)
	open := h.store.step(h.token)

	h.must(StreamTurnEnd{Claim: h.token})
	h.wantState(StateIdle)
	if ended := h.store.step(h.token); ended != open {
		t.Fatalf("the record after the turn ended = %+v, want the open call it named: %+v", ended, open)
	}

	h.advance(time.Second)
	next := h.clock.Now()
	h.must(RequestDeliver{Claim: h.token, Task: "fix the test"})
	h.must(StreamTurnStart{Claim: h.token})
	after := h.store.step(h.token)
	if after.CallID != open.CallID || !after.StartedAt.Equal(open.StartedAt) || !after.EndedAt.IsZero() {
		t.Fatalf("the record after the next turn started = %+v, want the call that was open: %+v", after, open)
	}
	if !after.TurnStartedAt.Equal(next) {
		t.Fatalf("the turn's start = %s, want the new turn's %s", after.TurnStartedAt, next)
	}
}

func TestACredentialInAToolStepsArgumentsIsInNoColumnAndNoLogLine(t *testing.T) {
	t.Parallel()
	const secret = "sk-live-9d41f0c2a7b34e11"
	h := newHarness(t)
	h.reach(StateWorking)
	args := `{"command":"curl -H 'Authorization: Bearer ` + secret + `' https://example.test"}`
	h.stepped("bash", "toolu_turn1_0", args, false)
	h.advance(time.Second)
	h.stepped("bash", "toolu_turn1_0", "", true)

	step := h.store.step(h.token)
	if step.ArgsBytes != len(args) {
		t.Fatalf("the arguments measured = %d bytes, want %d", step.ArgsBytes, len(args))
	}
	for _, column := range []string{step.Tool, step.CallID, step.ArgsHash} {
		if strings.Contains(column, secret) {
			t.Fatalf("the record carries the secret in %q", column)
		}
	}
	for _, c := range h.store.history() {
		if strings.Contains(c.Step.Tool, secret) || strings.Contains(c.Step.ArgsHash, secret) ||
			strings.Contains(c.Failure, secret) {
			t.Fatalf("a claim written to the store carries the secret: %+v", c.Step)
		}
	}
	for _, line := range h.logs.lines() {
		if strings.Contains(line, secret) {
			t.Fatalf("the daemon logged the secret: %s", line)
		}
	}
}

func TestAnUnpairedEndAndACallIdlessStartRecordWhatTheDaemonKnows(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateWorking)
	h.advance(time.Second)
	ended := h.clock.Now()
	h.stepped("bash", "toolu_turn0_4", "", true)

	orphan := h.store.step(h.token)
	if orphan.CallID != "toolu_turn0_4" || orphan.Tool != "bash" || !orphan.EndedAt.Equal(ended) {
		t.Fatalf("the record of an end with no start = %+v, want the call it names, ended at %s", orphan, ended)
	}
	if orphan.ArgsBytes != 0 || orphan.ArgsHash != "" || !orphan.StartedAt.IsZero() {
		t.Fatalf("the record of an end with no start = %+v, want nothing measured of arguments it never carried", orphan)
	}

	h.advance(time.Second)
	stepped := h.clock.Now()
	h.must(StreamToolStep{Claim: h.token, Tool: "bash", ArgsBytes: len(toolArgs),
		ArgsHash: toolArgsHash(toolArgs), ConnSequence: h.conn.Sequence()})
	nameless := h.store.step(h.token)
	if !nameless.At.Equal(stepped) {
		t.Fatalf("the last step = %s, want the frame's own %s: a step with no call id is still a step", nameless.At, stepped)
	}
	if nameless.CallID != orphan.CallID || !nameless.EndedAt.Equal(orphan.EndedAt) {
		t.Fatalf("the record after a frame with no call id = %+v, want the call it named left alone: %+v", nameless, orphan)
	}
}
