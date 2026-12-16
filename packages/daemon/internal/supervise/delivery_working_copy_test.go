package supervise

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// nextChangeAt is where the role of a next change's task starts the working copy of the
// implementer's issue: the issue's branch, which the merge moved to the head of main, and the final
// head of that merge's pull request.
var nextChangeAt = runtime.StartAt{Bookmark: "legion/LEGION-209", Base: "main", MergedHead: strings.Repeat("0", 39) + "3"}

// startCommand is the command a task of the next change at nextChangeAt opens with.
var startCommand = "`legion working-copy --branch legion/LEGION-209 --base main --merged-head " + nextChangeAt.MergedHead + "`"

// nextChangeTask is a task of a next change written before the generation's start at the branch
// ran, carrying that start.
func nextChangeTask() RequestDeliver {
	return RequestDeliver{Claim: testToken, Task: "implement the next change", Phase: phase.Implementing, Generation: 6,
		StartAt: nextChangeAt}
}

// makeLine is the line every phase task of LEGION-209's own branch opens with, and sentAs is a
// task as its send carries it: that line, then the task.
const makeLine = "Make this task's working copy before you change a file: `legion working-copy --branch legion/LEGION-209`."

func sentAs(task string) string { return makeLine + "\n\n" + task }

// phaseSent is text as deliver's send carries it: behind makeLine for a phase task, and as it is
// for a task of no phase, which carries no working copy line.
func phaseSent(deliver RequestDeliver, text string) string {
	if deliver.Phase == "" {
		return text
	}
	return sentAs(text)
}

// opensWith says whether sent's first line names command.
func opensWith(sent, command string) bool {
	opening, _, _ := strings.Cut(sent, "\n")
	return strings.Contains(opening, command)
}

// A task delivery changes no working copy: the send asks the runtime for nothing, and the prompt
// is the whole send. Every phase task opens with the command its role runs to make or start its
// own working copy, `legion working-copy`, which the delivery itself never runs: the make of the
// copy of the task's branch, the issue's own included, or for a next change the start of the
// copy of the issue's branch, which makes it too.
func TestATaskDeliveryAsksTheRuntimeForNothingButThePrompt(t *testing.T) {
	const task = "implement the change"
	for _, tc := range []struct {
		name    string
		deliver RequestDeliver
		// opens is the command the prompt opens with, "" for none.
		opens string
	}{
		{
			name:    "a phase task of the issue's own branch",
			deliver: RequestDeliver{Claim: testToken, Task: task, Phase: phase.Implementing, Generation: 5},
			opens:   "`legion working-copy --branch legion/LEGION-209`",
		},
		{
			name:    "a phase task of a task's own working copy",
			deliver: RequestDeliver{Claim: testToken, Task: task, Phase: phase.Implementing, Generation: 5, Branch: "legion/LEGION-209.b"},
			opens:   "`legion working-copy --branch legion/LEGION-209.b`",
		},
		{
			name:    "a next change's first task",
			deliver: RequestDeliver{Claim: testToken, Task: task, Phase: phase.Implementing, Generation: 6, StartAt: nextChangeAt},
			opens:   startCommand,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateReady)
			before := len(h.rt.Methods())

			h.must(tc.deliver)

			if asked := h.rt.Methods()[before:]; len(asked) != 0 {
				t.Fatalf("the delivery asked the runtime %v, want nothing: the prompt is the whole send", asked)
			}
			sent := h.wantPrompts(1)[0].Message
			if !strings.HasSuffix(sent, task) {
				t.Fatalf("sent %q, want the task at its end", sent)
			}
			if tc.opens == "" && strings.Contains(sent, "legion working-copy") || tc.opens != "" && !opensWith(sent, tc.opens) {
				t.Fatalf("sent %q, want its first line to name %q", sent, tc.opens)
			}
		})
	}
}

// A phase task sent while its agent is in a turn the daemon has not seen start, such as one an
// Envoy message started, goes to the agent as every task does: the agent answers it busy, the
// claim is recorded working for that turn, and the turn's end sends the task again, whose own turn
// confirms it. No question to the agent comes before the send, since the send changes nothing the
// turn works in.
func TestAPhaseTaskIntoATurnOfItsAgentsOwnIsAnsweredBusyAndSentAtTheTurnsEnd(t *testing.T) {
	h := newHarness(t)
	h.reach(StateReady)
	h.conn.SetStreaming(true)
	h.conn.FailPrompt(busyRefusal())

	h.must(nextChangeTask())

	h.wantState(StateWorking)
	h.wantBudgets(Budgets{})
	if sent := h.wantPrompts(1)[0].Message; !opensWith(sent, startCommand) {
		t.Fatalf("sent %q into the agent's own turn, want the task with its start command, answered busy", sent)
	}
	if p := h.pending(); !p.ConfirmedAt.IsZero() {
		t.Fatalf("pending %+v, want the task unconfirmed: the agent answered it busy", p)
	}

	h.conn.FailPrompt(nil)
	h.conn.SetStreaming(false)
	h.mustQuiet(StreamTurnEnd{Claim: testToken})

	sent := h.wantPrompts(2)[1]
	if sent.DeliveryID != h.pending().ID || !opensWith(sent.Message, startCommand) {
		t.Fatalf("the send at the end of the agent's own turn = %+v, want the task with its start command under its pending id", sent)
	}
	h.must(StreamTurnStart{Claim: testToken})
	if p := h.pending(); p.ConfirmedAt.IsZero() {
		t.Fatalf("pending %+v, want it confirmed by the turn its own send started", p)
	}
}

// restoredStartTask is a daemon restarted over a ready claim that holds a task of a next change
// whose prompt no agent acknowledged (Delivery.DeliveredAt zero). The restart arms its question
// over the task (askFirst), as over every unconfirmed task it restores. The agent is in a turn of
// its own, an Envoy message's, so it answers a prompt busy.
func restoredStartTask(t *testing.T) *harness {
	t.Helper()
	restored := queuedClaim()
	restored.State, restored.Generation = StateReady, 3
	restored.Session, restored.SessionFile = session, sessionFile
	restored.Locator = &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: testToken, Incarnation: "4242:77",
		Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%1"}}
	restored.Pending = &Delivery{ID: "outbox:47", Task: "implement the next change", Phase: phase.Implementing, Generation: 6,
		QueuedAt: epoch, StartAt: StartAt{StartAt: nextChangeAt}}
	h := newBareHarness(t)
	if err := h.store.PutClaim(h.ctx, restored); err != nil {
		t.Fatal(err)
	}
	if err := h.store.PutDelivery(h.ctx, testToken, *restored.Pending); err != nil {
		t.Fatalf("seed the restored delivery: %v", err)
	}
	h.conns.Register(testToken, h.conn)
	h.conn.SetStreaming(true)
	h.conn.FailPrompt(busyRefusal())
	h.start(restored)
	return h
}

// After a restart, a phase task whose prompt no agent acknowledged is never confirmed by a turn the
// agent started by itself: the agent never read it, and its confirmation would retire a task whose
// start command nobody ran. So the question the restart left (askFirst) never takes the agent's
// turn for the task's, at either place it could: the send the ready makes, and a turn's start seen
// before anything was sent. The task stays unconfirmed, and its send at the end of the agent's own
// turn, with the start command, is what its own turn confirms.
func TestARestartNeverConfirmsAPhaseTaskNoPromptCarriedByATurnOfTheAgentsOwn(t *testing.T) {
	for _, tc := range []struct {
		name  string
		first Event
	}{
		{name: "the ready's send finds the agent in a turn of its own", first: RequestReady{Claim: testToken, Generation: 3, Session: session}},
		{name: "a turn of the agent's own starts before anything is sent", first: StreamTurnStart{Claim: testToken}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := restoredStartTask(t)

			h.must(tc.first)

			if stored, ok := h.store.delivery(testToken); !ok || !stored.ConfirmedAt.IsZero() {
				t.Fatalf("stored delivery after %s = %+v (held %t), want outbox:47 unconfirmed: no prompt of it was acknowledged", tc.name, stored, ok)
			}
			h.wantState(StateWorking)

			h.conn.FailPrompt(nil)
			h.conn.SetStreaming(false)
			h.mustQuiet(StreamTurnEnd{Claim: testToken})

			prompts := h.prompts()
			if len(prompts) == 0 {
				t.Fatal("the end of the agent's own turn sent nothing, want the task")
			}
			sent := prompts[len(prompts)-1]
			if sent.DeliveryID != h.pending().ID || !opensWith(sent.Message, startCommand) || !strings.HasSuffix(sent.Message, "implement the next change") {
				t.Fatalf("the send at the end of the agent's own turn = %+v, want the task with its start command under its pending id", sent)
			}
			h.must(StreamTurnStart{Claim: testToken})
			if stored, ok := h.store.delivery(testToken); !ok || stored.ConfirmedAt.IsZero() {
				t.Fatalf("stored delivery after the turn its send started = %+v (held %t), want it confirmed", stored, ok)
			}
		})
	}
}

// Every task of a next change carries the command that starts its role's own working copy at the
// branch, at every send and on every claim of the issue: each agent session works in a copy of its
// own, so a turn of the implementer's task that ran the start moved no copy of the tester's, and a
// copy already at the branch is not moved again (workspace.StartAtBranch). The tester's task, sent
// after the implementer's turn ran to its result, carries the command as the implementer's did.
func TestEveryTaskOfANextChangeCarriesTheStartOnEveryClaim(t *testing.T) {
	implementer := newHarnessOf(t, queuedClaim())
	implementer.restart()
	implementer.reach(StateReady)
	tester := newHarnessOf(t, testerClaim())
	tester.restart()
	tester.reach(StateReady)

	implementer.must(nextChangeTask())
	first := implementer.wantPrompts(1)[0]
	implementer.must(StreamTurnStart{Claim: testToken})
	implementer.must(StreamPromptResult{Claim: testToken, DeliveryID: first.DeliveryID, AgentInvoked: true, Status: "completed"})

	tester.must(RequestDeliver{Claim: testerToken, Task: "test the next change", Phase: phase.Testing, Generation: 6, StartAt: nextChangeAt})
	for name, sent := range map[string]string{"the implementer's": first.Message, "the tester's, after the implementer's turn ran": tester.wantPrompts(1)[0].Message} {
		if !opensWith(sent, startCommand) || strings.Count(sent, "legion working-copy") != 1 {
			t.Fatalf("%s task of the next change was sent %q, want it to open with %s and name no other command", name, sent, startCommand)
		}
	}
}
