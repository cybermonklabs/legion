package supervise

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

// A turn that was not the take's and that OpenAI refused for cyber policy fails nothing, whatever
// status the report carries, a 400 among them: the plugin has moved the session to the next model
// of its chain. The report counts in the claim's run of provider-error turns, and the task the
// daemon queued while that turn ran is taken in the same session at the turn's end (offer). A
// daemon before this one failed the claim here and gave the session nothing again.
func TestAPluginTurnRefusedForCyberPolicyFailsNothingAndTheQueuedTaskIsTaken(t *testing.T) {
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

			h.wantNoFailure()
			if c := h.claim(); c.Session != session || c.ProviderErrorRun != 1 {
				t.Errorf("the claim records session %q and a run of %d provider-error turns, want %q and 1", c.Session, c.ProviderErrorRun, session)
			}
			if takes := h.wantPrompts(taken + 1); !strings.HasSuffix(takes[taken].Message, providerErrorTaskText) {
				t.Errorf("the turn's end answered the take with %q, want the queued task", takes[taken].Message)
			}
		})
	}
}

// A take's report refused for cyber policy that the store took while it refused every write after
// it — the take-back written nowhere — is decided again by a daemon restarted over what the store
// holds, from the report's entry in the window (TurnOutcome.ProviderErrorCode, Machine.ladderOwed,
// takeToLadder): the take goes back onto the ladder's first step and the claim fails nothing, with
// the class and without it. The class names the refusal: the sentence the task is taken behind
// names cyber_policy for the report that carries the class, and not for the same report with no
// class, the control, whose 503 is a provider error like any other.
func TestACyberPolicyReportWhoseTakeBackTheStoreRefusedGoesOnTheLadderAfterADaemonRestart(t *testing.T) {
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
			if p == nil || p.Number != number || p.taken() || p.ProviderErrorRetries != 1 || h.state() == StateFailed {
				t.Fatalf("the restarted claim is %s holding %+v, want task %d on the ladder's first step", h.state(), p, number)
			}
			if named := strings.Contains(p.ProviderErrorNote, "cyber_policy"); named != coded {
				t.Fatalf("the restarted claim's task goes behind %q, want cyber_policy named: %t", p.ProviderErrorNote, coded)
			}
		})
	}
}

// The plugin's report and the worker stream's turn end come from one agent_end on two channels,
// in no fixed order, and pi-legion's take hears the end before the report goes (its agent_end
// entry). Where the end reaches the daemon first and a task waits, the worker takes that task
// before the report arrives. OpenAI refuses that take's turn for cyber policy too: the report of
// its own turn names its number and cyber_policy, which takes the task back onto the ladder's
// first step and fails nothing. The report of the first turn, arriving after it, changes nothing
// of that ladder: the task is taken again 30 s after the refusal, behind a sentence that names
// cyber_policy and none of the provider's own words. A daemon before this one failed the claim on
// the take's report.
func TestALateCyberPolicyReportLeavesTheLadderOfTheRacingTakeAsItIs(t *testing.T) {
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
	// OpenAI refuses the racing take's turn as well.
	if err := h.cyberTakeTurn(503); err != nil {
		t.Fatalf("report the take's turn: %v", err)
	}
	h.wantNoFailure()
	if p := h.claim().Pending; p == nil || p.taken() || p.ProviderErrorRetries != 1 {
		t.Fatalf("the claim holds %+v, want the racing take's task taken back onto the ladder's first step", p)
	}

	// The plugin's report of the first turn arrives late.
	_ = h.handle(RequestTurnOutcome{Claim: h.token, Generation: h.generation(), Sequence: late, Refused: true,
		Message: "cyber_policy: synthetic refusal text", ProviderError: cyberRefusal(0), Code: codeCyberPolicy})
	h.wantNoFailure()
	if p := h.claim().Pending; p == nil || p.taken() || p.ProviderErrorRetries != 1 {
		t.Fatalf("after the late report the claim holds %+v, want the ladder's first step as the take's report left it", p)
	}
	message := h.climbs(taken+1, 30*time.Second)
	if !strings.Contains(message, "cyber_policy") || !strings.HasSuffix(message, providerErrorTaskText) || strings.Contains(message, "synthetic refusal text") {
		t.Fatalf("the task was taken again as %q, want it behind a sentence naming cyber_policy and none of the provider's own words", message)
	}
}
