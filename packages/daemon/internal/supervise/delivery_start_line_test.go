package supervise

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// nextChangeAt is where the role of a next change's task starts its working copy of the
// implementer's issue: the issue's branch, which the merge moved to the head of main, and the final
// head of that merge's pull request.
var nextChangeAt = StartAt{Bookmark: "legion/LEGION-209", Base: "main", MergedHead: strings.Repeat("0", 39) + "3"}

// startLine is the line every phase task of the next change at nextChangeAt opens with
// (workingCopyLine), blank line included.
const startLine = "Start your working copy at this change's branch before you change a file: " +
	"`legion working-copy --branch legion/LEGION-209 --base main --merged-head 0000000000000000000000000000000000000003`.\n\n"

// nextChangeTask is a phase task of a next change of the implementer's issue, generation 6, carrying
// the start at the issue's branch.
func nextChangeTask() RequestDeliver {
	return RequestDeliver{Claim: testToken, Task: "implement the next change", Phase: phase.Implementing, Generation: 6,
		StartAt: nextChangeAt}
}

// opensWith says whether sent opens with line.
func opensWith(sent, line string) bool { return strings.HasPrefix(sent, line) }

// Every phase task of a next change's generation opens with the line that starts its role's working
// copy at the issue's branch, at every send and on every claim of the issue: the daemon moves no
// working copy, and it cannot tell which of the generation's tasks a role's copy has seen, so each
// carries the command, and a copy already at the branch is not moved again
// (workspace.StartAtBranch). The implementer's task carries it, so does the tester's task of the
// same generation after the implementer's turn ran, and so does a send of the implementer's task
// again after a busy answer. A task that names no start, and a task of no phase, open with no such
// line: the daemon adds none for them.
func TestEveryTaskOfANextChangesGenerationOpensWithItsStartLine(t *testing.T) {
	implementer, tester := twoClaimsOfOneIssue(t)

	implementer.conn.SetStreaming(true)
	implementer.conn.FailPrompt(busyRefusal())
	implementer.must(nextChangeTask())
	implementer.conn.FailPrompt(nil)
	implementer.conn.SetStreaming(false)
	implementer.mustQuiet(StreamTurnEnd{Claim: testToken})
	sends := implementer.wantPrompts(2)
	implementer.must(StreamTurnStart{Claim: testToken})
	implementer.must(StreamPromptResult{Claim: testToken, DeliveryID: sends[1].DeliveryID, AgentInvoked: true, Status: "completed"})

	tester.must(RequestDeliver{Claim: testerToken, Task: "test the next change", Phase: phase.Testing, Generation: 6, StartAt: nextChangeAt})

	for name, sent := range map[string]string{
		"the implementer's first send":                     sends[0].Message,
		"the implementer's send again after a busy answer": sends[1].Message,
		"the tester's, after the implementer's turn ran":   tester.wantPrompts(1)[0].Message,
	} {
		if !opensWith(sent, startLine) || strings.Count(sent, "legion working-copy") != 1 {
			t.Fatalf("%s task of the next change was sent %q, want it to open with %q and name no other command", name, sent, startLine)
		}
	}

	for _, tc := range []struct {
		name    string
		deliver RequestDeliver
	}{
		{name: "a phase task that names no start", deliver: RequestDeliver{Claim: testToken, Task: "implement the change", Phase: phase.Implementing, Generation: 6}},
		{name: "a task of no phase that names a start", deliver: RequestDeliver{Claim: testToken, Task: "a message", StartAt: nextChangeAt}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.restart()
			h.reach(StateReady)
			h.must(tc.deliver)
			if sent := h.wantPrompts(1)[0]; sent.Message != tc.deliver.Task {
				t.Fatalf("sent %q, want the task as it was queued, %q, with no start line", sent.Message, tc.deliver.Task)
			}
		})
	}
}

// The start line is the only thing a next change's task asks of its working copy, and the role
// runs it: the send itself asks the runtime for nothing.
func TestANextChangesTaskAsksTheRuntimeForNothing(t *testing.T) {
	h := newHarness(t)
	h.restart()
	h.reach(StateReady)
	before := len(h.rt.Methods())

	h.must(nextChangeTask())

	if asked := h.rt.Methods()[before:]; len(asked) != 0 {
		t.Fatalf("the next change's task asked the runtime %v, want nothing: the role starts its copy in its own turn", asked)
	}
	if sent := h.wantPrompts(1)[0]; sent.Message != startLine+"implement the next change" {
		t.Fatalf("sent %q, want the start line and then the task", sent.Message)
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
		QueuedAt: epoch, StartAt: nextChangeAt}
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

// After a restart, a next change's task whose prompt no agent acknowledged is never confirmed by a
// turn the agent started by itself: the agent never read it, and its confirmation would retire a
// task whose start of the working copy nobody ran (unsentStart). So the question the restart left
// (askFirst) never takes the agent's turn for the task's, at either place it could: the send the
// ready makes, and a turn's start seen before anything was sent. The task stays unconfirmed, and
// its send at the end of the agent's own turn, with the start line, is what its own turn confirms.
func TestARestartNeverConfirmsANextChangesTaskNoPromptCarriedByATurnOfTheAgentsOwn(t *testing.T) {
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
			if sent.DeliveryID != h.pending().ID || sent.Message != startLine+"implement the next change" {
				t.Fatalf("the send at the end of the agent's own turn = %+v, want the task behind its start line under its pending id", sent)
			}
			h.must(StreamTurnStart{Claim: testToken})
			if stored, ok := h.store.delivery(testToken); !ok || stored.ConfirmedAt.IsZero() {
				t.Fatalf("stored delivery after the turn its send started = %+v (held %t), want it confirmed", stored, ok)
			}
		})
	}
}
