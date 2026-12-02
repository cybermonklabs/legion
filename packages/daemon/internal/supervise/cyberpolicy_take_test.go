package supervise

import (
	"errors"
	"fmt"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

// A turn that was not the take's and that OpenAI refused for cyber policy fails the claim under
// CauseCyberPolicy, whatever status the report carries, and nothing is given to the session again,
// however long the claim waits: not the task the daemon queued while that turn ran, which the
// worker would otherwise take at the turn's end (offerPending), and not a task delivered after it.
// The report is the daemon's one record of such a turn. Without the class on the report, a
// statusless or 503 refusal fails nothing, and the queued task is taken at the turn's end.
func TestAPluginTurnRefusedForCyberPolicyFailsTheClaimAndNothingIsTakenAgain(t *testing.T) {
	for _, status := range []int{0, 400, 503} {
		t.Run(fmt.Sprintf("HTTP %d", status), func(t *testing.T) {
			h := idleTakeClaim(t)
			taken := len(h.prompts())
			// The plugin's own turn starts (a phase reminder), and the daemon queues a task while it
			// runs.
			h.must(StreamTurnStart{Claim: h.token})
			h.must(RequestDeliver{Claim: h.token, Task: providerErrorTaskText, Phase: phase.Implementing, Generation: 7, Entry: 1})

			h.cyberTakePluginTurn(status)
			h.mustQuiet(StreamTurnEnd{Claim: h.token})

			h.wantHeldForCyberPolicy()
			if c := h.claim(); c.Session != session || c.Pending == nil || c.Pending.Task != providerErrorTaskText {
				t.Errorf("the failed claim records session %q and holds %+v, want its session and the queued task kept for its architect",
					c.Session, c.Pending)
			}
			_ = h.handle(RequestDeliver{Claim: h.token, Task: "a later task", Phase: phase.Implementing, Generation: 7, Entry: 2})
			h.advance(2 * promptRetryMax)
			h.wantPrompts(taken)
		})
	}
}

// A take's report refused for cyber policy that the store took while it refused every write after
// it — the take-back and the claim's failure written nowhere — is decided again by a daemon
// restarted over what the store holds, from the class the report's entry in the window keeps
// (TurnOutcome.ProviderErrorCode, Machine.ladderOwed, takeToLadder): the take goes back and the
// claim fails under CauseCyberPolicy, once, and nothing is taken again. The control is the same
// report with no class, whose 503 the restart takes to the ladder.
func TestACyberPolicyReportWhoseTakeBackTheStoreRefusedFailsTheClaimAfterADaemonRestart(t *testing.T) {
	for _, coded := range []bool{true, false} {
		t.Run(map[bool]string{true: "with the class", false: "with no class, the control"}[coded], func(t *testing.T) {
			cut := &cutOffStore{takes: -1}
			h := workingTakeClaim(t, currentPlugin, func(d *Deps) { cut.Store, d.Store = d.Store, cut })
			h.mustQuiet(StreamTurnEnd{Claim: h.token})
			number := h.pending().Number
			h.worker.sequence++
			report := RequestTurnOutcome{Claim: h.token, Generation: h.generation(), Sequence: h.worker.sequence, Refused: true,
				Message: "cyber_policy: synthetic refusal text", Task: number, ProviderError: cyberRefusal(503)}
			if coded {
				report.Code = codeCyberPolicy
			}
			cut.set(1)
			err := h.m.Handle(h.ctx, report)
			h.m.Wait()
			cut.set(-1)
			if !errors.Is(err, errBoom) {
				t.Fatalf("the report whose take-back the store refused = %v, want %v", err, errBoom)
			}
			stored := h.store.load(h.token)
			if kept := stored.TurnOutcomes; len(kept) != 1 || kept[0].Unapplied || kept[0].Task != number ||
				kept[0].ProviderErrorStatus != 503 || kept[0].ProviderErrorCode != report.Code {
				t.Fatalf("the store keeps %+v, want the report of task %d applied with its status and class %q", kept, number, report.Code)
			}
			if p := stored.Pending; p == nil || !p.taken() || stored.State == StateFailed {
				t.Fatalf("the store holds %s and %+v, want the take standing and the claim unfailed", stored.State, p)
			}

			h.restart()
			h.connect()
			h.wantLadderOwedLine(true)
			p := h.claim().Pending
			if !coded {
				if p == nil || p.taken() || p.ProviderErrorRetries != 1 || h.state() == StateFailed {
					t.Fatalf("the restarted claim is %s holding %+v, want the task on the ladder's first step", h.state(), p)
				}
				return
			}
			h.wantHeldForCyberPolicy()
			if p == nil || p.Number != number || p.taken() || p.ProviderErrorRetries != 0 {
				t.Fatalf("the restarted claim holds %+v, want task %d taken back with no ladder step", p, number)
			}
			h.advance(2 * promptRetryMax)
			h.wantPrompts(1)
		})
	}
}

// The plugin's report and the worker stream's turn end come from one agent_end on two channels,
// in no fixed order, and pi-legion's take hears the end before the report goes (its agent_end
// entry). Where the end reaches the daemon first and a task waits, the worker takes that task
// before the report arrives: one take, whose turn ends Oh My Pi's hold. That take is the bound.
// The report of its own turn names its number and cyber_policy, which takes the task back and
// fails the claim under CauseCyberPolicy, and the report of the first turn, arriving after it,
// changes nothing; nothing is taken a second time.
func TestARaceBetweenTheTurnsEndAndItsReportCostsOneTakeAtMost(t *testing.T) {
	h := idleTakeClaim(t)
	taken := len(h.prompts())
	h.must(StreamTurnStart{Claim: h.token})
	h.must(RequestDeliver{Claim: h.token, Task: providerErrorTaskText, Phase: phase.Implementing, Generation: 7, Entry: 1})
	// The plugin's turn is the worker's next to report; its report is sent last, below.
	h.worker.sequence++
	late := h.worker.sequence

	// The stream's end of the refused plugin turn wins the race: the worker takes the queued task.
	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	h.wantPrompts(taken + 1)
	h.must(StreamTurnStart{Claim: h.token})
	// The racing take ended Oh My Pi's hold, and OpenAI refused its turn again.
	if err := h.cyberTakeTurn(503); err != nil {
		t.Fatalf("report the take's turn: %v", err)
	}
	h.wantHeldForCyberPolicy()
	if p := h.claim().Pending; p == nil || p.taken() {
		t.Fatalf("the failed claim holds %+v, want the racing take's task kept with its take given back", p)
	}

	// The plugin's report of the first turn arrives late.
	_ = h.handle(RequestTurnOutcome{Claim: h.token, Generation: h.generation(), Sequence: late, Refused: true,
		Message: "cyber_policy: synthetic refusal text", ProviderError: cyberRefusal(0), Code: codeCyberPolicy})
	h.advance(2 * promptRetryMax)
	h.wantPrompts(taken + 1)
	h.wantHeldForCyberPolicy()
}
