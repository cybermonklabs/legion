package supervise

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// nextChangeAt is where the role of a next change's task starts the working copy of the
// implementer's issue: the issue's branch, which the merge moved to the head of main, and the final
// head of that merge's pull request.
var nextChangeAt = runtime.StartAt{Bookmark: "legion/LEGION-209", Base: "main", MergedHead: strings.Repeat("0", 39) + "3"}

// startCommand is the command a task of the next change at nextChangeAt opens with where no role of
// the generation has read it yet.
var startCommand = "`legion working-copy --branch legion/LEGION-209 --base main --merged-head " + nextChangeAt.MergedHead + "`"

// nextChangeTask is a task of a next change written before the generation's start at the branch
// ran, carrying that start.
func nextChangeTask() RequestDeliver {
	return RequestDeliver{Claim: testToken, Task: "implement the next change", Phase: phase.Implementing, Generation: 6,
		StartAt: nextChangeAt}
}

// opensWith says whether sent's first line names command.
func opensWith(sent, command string) bool {
	opening, _, _ := strings.Cut(sent, "\n")
	return strings.Contains(opening, command)
}

// A task delivery changes no working copy: the send asks the runtime for nothing, and the prompt
// is the whole send. A task whose working copy its role must make or start at the issue's branch
// opens with the command the role runs for it, `legion working-copy`, which the delivery itself
// never runs.
func TestATaskDeliveryAsksTheRuntimeForNothingButThePrompt(t *testing.T) {
	const task = "implement the change"
	for _, tc := range []struct {
		name    string
		deliver RequestDeliver
		// opens is the command the prompt opens with, "" for none.
		opens string
	}{
		{
			name:    "a phase task of the issue's own working copy",
			deliver: RequestDeliver{Claim: testToken, Task: task, Phase: phase.Implementing, Generation: 5},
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

// branchMark is the issue's mark of the generation in which a turn of a task whose prompt carried
// the start at the branch began (Deps.BranchStarted, Deps.MarkBranchStarted), one for every claim
// of the issue as the daemon's store keeps one. writes holds, for each write, how many prompts the
// writing claim had sent by then.
type branchMark struct {
	generation        uint64
	writes            []int
	readErr, writeErr error
}

// hook gives h's daemon the issue's mark (Deps.BranchStarted, Deps.MarkBranchStarted).
func (mark *branchMark) hook(h *harness) {
	h.deps.BranchStarted = func(_ context.Context, _ Claim, d Delivery) (bool, error) {
		if mark.readErr != nil {
			return false, mark.readErr
		}
		return mark.generation >= d.Generation, nil
	}
	h.deps.MarkBranchStarted = func(_ context.Context, _ Claim, d Delivery) error {
		mark.writes = append(mark.writes, len(h.prompts()))
		if mark.writeErr != nil {
			return mark.writeErr
		}
		mark.generation = max(mark.generation, d.Generation)
		return nil
	}
}

// markedHarness is a ready machine over the queued claim c whose issue's mark is mark.
func markedHarness(t *testing.T, c Claim, mark *branchMark) *harness {
	t.Helper()
	h := newHarnessOf(t, c)
	mark.hook(h)
	h.restart()
	h.reach(StateReady)
	return h
}

// markReadFailedLine is the message a send is logged under where the daemon's store could not read
// the issue's mark (runtime.OutcomeBranchStartMarkUnavailable, table.go's refused).
const markReadFailedLine = "supervise: the daemon's store could not read the issue's mark of its start at the branch; " +
	"the prompt was never sent and the delivery waits"

// markWriteFailedLine is the message the decision that raises the mark is logged under where the
// store did not take it (raiseBranchStart).
const markWriteFailedLine = "supervise: the daemon's store did not take the issue's mark of its start at the branch; " +
	"a later task of the generation carries the start command again"

// Of the tasks of a next change's generation, the first sent carries the command that starts the
// working copy at the branch, and the issue's mark is raised only once nothing can take back that
// a turn of that task ran: Oh My Pi can acknowledge a prompt and run no turn of it, and a turn that
// starts while the prompt waits on its result may be another input's, which a busy answer takes
// back. So the prompt's clean result raises it. From then on every later task of the generation,
// on any claim of the issue, reads the mark standing and goes without the command.
func TestTheBranchStartMarkStandsOnceATurnOfTheTaskThatCarriedTheCommandRan(t *testing.T) {
	mark := &branchMark{}
	implementer := markedHarness(t, queuedClaim(), mark)
	tester := markedHarness(t, testerClaim(), mark)
	before := len(implementer.rt.Methods())

	implementer.must(nextChangeTask())

	first := implementer.wantPrompts(1)[0]
	if !opensWith(first.Message, startCommand) || !strings.HasSuffix(first.Message, "implement the next change") {
		t.Fatalf("the first task of the generation was sent %q, want it to open with %s", first.Message, startCommand)
	}
	if asked := implementer.rt.Methods()[before:]; len(asked) != 0 {
		t.Fatalf("the send asked the runtime %v, want nothing", asked)
	}
	implementer.must(StreamTurnStart{Claim: testToken})
	if len(mark.writes) != 0 {
		t.Fatalf("the mark was written %v at the turn's start, want no write before the prompt's result", mark.writes)
	}

	implementer.must(StreamPromptResult{Claim: testToken, DeliveryID: first.DeliveryID, AgentInvoked: true, Status: "completed"})

	if !slices.Equal(mark.writes, []int{1}) || mark.generation != 6 {
		t.Fatalf("the mark was written with %v prompts sent and stands at generation %d, want one write at the prompt's result, at generation 6",
			mark.writes, mark.generation)
	}

	tester.must(RequestDeliver{Claim: testerToken, Task: "test the next change", Phase: phase.Testing, Generation: 6, StartAt: nextChangeAt})

	if second := tester.wantPrompts(1)[0].Message; second != "test the next change" {
		t.Fatalf("a later task of the generation was sent %q, want the task alone: the mark stands", second)
	}
	if len(mark.writes) != 1 {
		t.Fatalf("the mark was written %d times, want once: a task that carried no command raises nothing", len(mark.writes))
	}
}

// A mark the store did not take at the prompt's result fails nothing: the turn ran. The failure is
// logged with the store's words, and a later task of the generation, which reads no mark, carries
// the command again; the command moves nothing in a working copy already at the branch.
func TestAMarkTheStoreDidNotTakeAtThePromptsResultIsLoggedAndFailsNothing(t *testing.T) {
	mark := &branchMark{writeErr: errBoom}
	h := markedHarness(t, queuedClaim(), mark)

	h.must(nextChangeTask())
	first := h.wantPrompts(1)[0]
	h.must(StreamTurnStart{Claim: testToken})
	h.must(StreamPromptResult{Claim: testToken, DeliveryID: first.DeliveryID, AgentInvoked: true, Status: "completed"})

	if !opensWith(first.Message, startCommand) {
		t.Fatalf("sent %q, want the task with its start command", first.Message)
	}
	h.wantBudgets(Budgets{})
	if len(mark.writes) != 1 {
		t.Fatalf("the mark was written %v, want one attempt at the prompt's result", mark.writes)
	}
	if lines := h.logs.lines("level=WARN", `msg="`+markWriteFailedLine+`"`, errBoom.Error()); len(lines) != 1 {
		t.Fatalf("logged %v, want one warning that the store did not take the mark, carrying %q; the warnings logged:\n%s",
			lines, errBoom, strings.Join(h.logs.lines("level=WARN"), "\n"))
	}
}

// A mark the store cannot read sends nothing: a task sent blind would carry the start command into
// a generation whose working copy another role may have worked in since its start. Nothing is
// charged, since the far side refused nothing, and the failed send is logged as the store's
// failure, not as the transport's loss.
func TestAMarkTheStoreCannotReadSendsNothing(t *testing.T) {
	mark := &branchMark{readErr: errBoom}
	h := markedHarness(t, queuedClaim(), mark)
	before := len(h.rt.Methods())

	h.must(nextChangeTask())

	h.wantPrompts(0)
	h.wantBudgets(Budgets{})
	if asked := h.rt.Methods()[before:]; len(asked) != 0 || len(mark.writes) != 0 {
		t.Fatalf("the send asked the runtime %v and wrote the mark %d times, want neither", asked, len(mark.writes))
	}
	if lines := h.logs.lines("level=WARN", `msg="`+markReadFailedLine+`"`, errBoom.Error()); len(lines) != 1 {
		t.Fatalf("logged %v, want one warning that the store could not read the mark, carrying %q; the warnings logged:\n%s",
			lines, errBoom, strings.Join(h.logs.lines("level=WARN"), "\n"))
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

// A turn that the question a restart left takes for the task's may be another input's, so it
// raises no mark, though an acknowledged prompt of the task carried the command: the doubt the
// question records waits for the task's own result (confirmByQuestion).
func TestATurnTheRestartsQuestionTookRaisesNoMark(t *testing.T) {
	mark := &branchMark{}
	restored := queuedClaim()
	restored.State, restored.Generation = StateReady, 3
	restored.Session, restored.SessionFile = session, sessionFile
	restored.Locator = &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: testToken, Incarnation: "4242:77",
		Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%1"}}
	restored.Pending = &Delivery{ID: "outbox:47", Task: "implement the next change", Phase: phase.Implementing, Generation: 6,
		QueuedAt: epoch, DeliveredAt: epoch, Prompted: true, StartAt: StartAt{StartAt: nextChangeAt, Carried: true}}
	h := newBareHarness(t)
	if err := h.store.PutClaim(h.ctx, restored); err != nil {
		t.Fatal(err)
	}
	if err := h.store.PutDelivery(h.ctx, testToken, *restored.Pending); err != nil {
		t.Fatalf("seed the restored delivery: %v", err)
	}
	mark.hook(h)
	h.conns.Register(testToken, h.conn)
	h.conn.SetStreaming(true)
	h.start(restored)

	h.must(RequestReady{Claim: testToken, Generation: 3, Session: session})

	if p := h.pending(); p.ConfirmedAt.IsZero() {
		t.Fatalf("pending after the restart's question = %+v, want it confirmed by the agent's turn", p)
	}
	if len(mark.writes) != 0 {
		t.Fatalf("the mark was written %v, want no write: the turn the question took may be another input's", mark.writes)
	}
}

// A turn that starts while a send of the carried task is in flight, after an earlier prompt of it
// carried the command, may be another input's too, so it raises no mark until the prompt's result.
func TestATurnDuringTheResendOfACarriedTaskRaisesNoMark(t *testing.T) {
	mark := &branchMark{}
	h := markedHarness(t, queuedClaim(), mark)
	h.must(nextChangeTask())
	first := h.wantPrompts(1)[0]
	h.conn.SetStreaming(true)
	h.must(StreamPromptResult{Claim: testToken, DeliveryID: first.DeliveryID, AgentInvoked: false,
		Code: shimwire.CodeSessionBusy, Outcome: runtime.OutcomeAgentBusy})
	if p := h.pending(); !p.StartAt.Carried || !p.ConfirmedAt.IsZero() {
		t.Fatalf("pending after the busy result = %+v, want the task carried and unconfirmed", p)
	}
	h.conn.SetStreaming(false)
	gated := newGatedConn()
	h.conns.Register(testToken, gated)
	if err := h.m.Handle(h.ctx, StreamTurnEnd{Claim: testToken}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the resend of the carried task", gated.entered)
	if err := h.m.Handle(h.ctx, StreamTurnStart{Claim: testToken}); err != nil {
		t.Fatal(err)
	}
	if p := h.claimOf(h.m).Pending; p == nil || p.ConfirmedAt.IsZero() {
		t.Fatalf("pending after the turn's start = %+v, want it confirmed by the send in flight", p)
	}
	if len(mark.writes) != 0 {
		t.Fatalf("the mark was written %v, want no write: the turn may be another input's", mark.writes)
	}
	gated.release <- struct{}{}
	h.settle(h.m)
}

// The task whose acknowledged prompt carried the start command carries it at every send of it: Oh
// My Pi can acknowledge a prompt and then run no turn of it, and the task goes again, read by
// nobody until then. The task keeps that its send carried the command (StartAt.Carried), so a mark
// that a turn of another task of the generation raised meanwhile holds back no send of it.
func TestEverySendOfTheTaskThatCarriedTheStartCommandCarriesItAgain(t *testing.T) {
	for _, tc := range []struct {
		name string
		// ranNothing is how Oh My Pi ends the acknowledged prompt with no turn of it.
		ranNothing func(id string) Event
	}{
		{name: "a busy result after the acknowledgement", ranNothing: func(id string) Event {
			return StreamPromptResult{Claim: testToken, DeliveryID: id, AgentInvoked: false, Code: shimwire.CodeSessionBusy, Outcome: runtime.OutcomeAgentBusy}
		}},
		{name: "a late busy refusal after the acknowledgement", ranNothing: func(id string) Event {
			return StreamLateRefusal{Claim: testToken, DeliveryID: id, Error: "busy", Outcome: runtime.OutcomeAgentBusy}
		}},
		{name: "a result that ran no turn", ranNothing: func(id string) Event {
			return StreamPromptResult{Claim: testToken, DeliveryID: id, AgentInvoked: false, Outcome: runtime.OutcomeNoTurnRun}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mark := &branchMark{}
			h := markedHarness(t, queuedClaim(), mark)
			h.must(nextChangeTask())
			first := h.wantPrompts(1)[0]
			if !opensWith(first.Message, startCommand) {
				t.Fatalf("the first send was %q, want it to open with %s", first.Message, startCommand)
			}

			h.conn.SetStreaming(true)
			h.must(tc.ranNothing(first.DeliveryID))
			h.conn.SetStreaming(false)
			// A turn of another role's task of the generation, which carried the command too,
			// began meanwhile.
			mark.generation = 6
			h.mustQuiet(StreamTurnEnd{Claim: testToken})
			h.observe(runtime.Alive)

			prompts := h.prompts()
			if len(prompts) < 2 {
				t.Fatalf("prompts %+v, want the task sent again", prompts)
			}
			if again := prompts[len(prompts)-1]; !opensWith(again.Message, startCommand) || !strings.HasSuffix(again.Message, "implement the next change") {
				t.Fatalf("the task was sent again as %q, want it to open with %s", again.Message, startCommand)
			}
			if len(mark.writes) != 0 {
				t.Fatalf("the mark was written %v, want no write: no turn of the task began", mark.writes)
			}
		})
	}
}

// The task whose acknowledged prompt carried the start command keeps carrying it across a relaunch
// (keepCarried): its process dies before any turn of it, a turn of another task of the generation
// raises the issue's mark meanwhile, and the relaunched process is sent the task with the command,
// which no role read.
func TestATaskWhoseAcknowledgedPromptCarriedTheStartCommandCarriesItAcrossARelaunch(t *testing.T) {
	mark := &branchMark{}
	h := markedHarness(t, queuedClaim(), mark)
	h.must(nextChangeTask())
	if first := h.wantPrompts(1)[0]; !opensWith(first.Message, startCommand) {
		t.Fatalf("the first send was %q, want it to open with %s", first.Message, startCommand)
	}
	generation := h.claimOf(h.m).Generation
	mark.generation = 6
	h.dies()
	h.settle(h.m)
	if now := h.claimOf(h.m).Generation; now == generation {
		t.Fatalf("the death left the claim at generation %d, want a relaunch", now)
	}
	h.reach(StateReady)

	prompts := h.wantPrompts(2)
	if again := prompts[1]; !opensWith(again.Message, startCommand) || !strings.HasSuffix(again.Message, "implement the next change") {
		t.Fatalf("the task went to the relaunched process as %q, want it to open with %s", again.Message, startCommand)
	}
	if len(mark.writes) != 0 {
		t.Fatalf("the mark was written %v, want no write: no turn of the task began", mark.writes)
	}
}

// A death decided while the prompt that carried the start command is in flight keeps the task,
// and the prompt's acknowledgement that comes after it still marks the task carried (keepCarried
// runs before the fence), so the relaunched process is sent the task with the command though a
// turn of another task of the generation raised the issue's mark meanwhile.
func TestATaskWhosePromptIsAcknowledgedAfterItsProcessDiedCarriesTheStartCommand(t *testing.T) {
	mark := &branchMark{}
	h := markedHarness(t, queuedClaim(), mark)
	gated := newGatedConn()
	h.conns.Register(testToken, gated)
	if err := h.m.Handle(h.ctx, nextChangeTask()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the prompt that carries the start command", gated.entered)
	generation := h.claimOf(h.m).Generation
	// Handled directly: the harness's dies settles, which waits on the gated send.
	if err := h.m.Handle(h.ctx, RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now()}}); err != nil {
		t.Fatal(err)
	}
	h.conns.Register(testToken, h.conn)
	mark.generation = 6
	gated.release <- struct{}{}
	h.settle(h.m)
	if sent := gated.Prompts(); len(sent) != 1 || !opensWith(sent[0].Message, startCommand) {
		t.Fatalf("the first send was %+v, want the task with its start command", sent)
	}
	if now := h.claimOf(h.m).Generation; now == generation {
		t.Fatalf("the death left the claim at generation %d, want a relaunch", now)
	}
	h.reach(StateReady)

	prompts := h.wantPrompts(1)
	if again := prompts[0]; !opensWith(again.Message, startCommand) || !strings.HasSuffix(again.Message, "implement the next change") {
		t.Fatalf("the task went again to the relaunched process as %q, want it to open with %s", again.Message, startCommand)
	}
	if len(mark.writes) != 0 {
		t.Fatalf("the mark was written %v, want no write: no turn of the task began", mark.writes)
	}
}

// A task that takes the place of the task that carried the start command, before any turn of that
// task began, carries the command itself: no role read it, so the issue's mark does not stand.
func TestATaskInThePlaceOfACarriedTaskNoTurnReadCarriesTheStartCommand(t *testing.T) {
	mark := &branchMark{}
	h := markedHarness(t, queuedClaim(), mark)
	h.must(RequestDeliver{Claim: testToken, Task: "implement plan task a", Phase: phase.Implementing, Generation: 6,
		Entry: 1, PlanTask: "a", StartAt: nextChangeAt})
	first := h.wantPrompts(1)[0]
	if !opensWith(first.Message, startCommand) {
		t.Fatalf("the first send was %q, want it to open with %s", first.Message, startCommand)
	}
	h.conn.SetStreaming(true)
	h.must(StreamPromptResult{Claim: testToken, DeliveryID: first.DeliveryID, AgentInvoked: false,
		Code: shimwire.CodeSessionBusy, Outcome: runtime.OutcomeAgentBusy})
	if p := h.pending(); !p.StartAt.Carried || !p.ConfirmedAt.IsZero() || p.PlanTask != "a" {
		t.Fatalf("pending after the busy result = %+v, want plan task a carried and unconfirmed", p)
	}

	h.must(RequestDeliver{Claim: testToken, Task: "implement plan task b", Phase: phase.Implementing, Generation: 6,
		Entry: 2, PlanTask: "b", StartAt: nextChangeAt})
	if p := h.pending(); p.PlanTask != "b" {
		t.Fatalf("pending after the newer start = %+v, want plan task b in a's place", p)
	}
	h.conn.SetStreaming(false)
	h.mustQuiet(StreamTurnEnd{Claim: testToken})
	h.observe(runtime.Alive)

	prompts := h.prompts()
	last := prompts[len(prompts)-1]
	if !strings.HasSuffix(last.Message, "implement plan task b") || !opensWith(last.Message, startCommand) {
		t.Fatalf("plan task b went as %q, want it to open with %s: no role read the command", last.Message, startCommand)
	}
	if len(mark.writes) != 0 {
		t.Fatalf("the mark was written %v, want no write: no turn of a task that carried the command began", mark.writes)
	}
}

// turnDuringCarryingSend sends plan task a, which carries the start command, holds its prompt at
// the door, and starts a turn while the send is in flight, which the machine takes for a's. Then
// the prompt is acknowledged. It answers the harness and a's delivery id.
func turnDuringCarryingSend(t *testing.T, mark *branchMark) (*harness, string) {
	t.Helper()
	h := markedHarness(t, queuedClaim(), mark)
	gated := newGatedConn()
	h.conns.Register(testToken, gated)
	if err := h.m.Handle(h.ctx, RequestDeliver{Claim: testToken, Task: "implement plan task a", Phase: phase.Implementing, Generation: 6,
		Entry: 1, PlanTask: "a", StartAt: nextChangeAt}); err != nil {
		t.Fatal(err)
	}
	id := waitFor(t, "the send of plan task a", gated.entered)
	if err := h.m.Handle(h.ctx, StreamTurnStart{Claim: testToken}); err != nil {
		t.Fatal(err)
	}
	if p := h.claimOf(h.m).Pending; p == nil || p.ConfirmedAt.IsZero() || p.StartAt.Carried {
		t.Fatalf("pending after the turn's start = %+v, want a confirmed in flight, not yet carried", p)
	}
	h.conns.Register(testToken, h.conn)
	gated.release <- struct{}{}
	h.settle(h.m)
	if sent := gated.Prompts(); len(sent) != 1 || !opensWith(sent[0].Message, startCommand) {
		t.Fatalf("the first send was %+v, want plan task a with its start command", sent)
	}
	if len(mark.writes) != 0 {
		t.Fatalf("the mark was written %v at the acknowledgement, want no write: the turn may be another input's", mark.writes)
	}
	return h, id
}

// A turn that starts while the carrying send is in flight may be another input's: Oh My Pi can
// answer the prompt busy, and that answer takes the confirmation back. Such a turn raises no mark,
// so a task that takes the carrying task's place then carries the command itself.
func TestATurnOfAnotherInputDuringTheCarryingSendRaisesNoMark(t *testing.T) {
	mark := &branchMark{}
	h, id := turnDuringCarryingSend(t, mark)

	h.conn.SetStreaming(true)
	if err := h.m.Handle(h.ctx, StreamPromptResult{Claim: testToken, DeliveryID: id, AgentInvoked: false,
		Code: shimwire.CodeSessionBusy, Outcome: runtime.OutcomeAgentBusy}); err != nil {
		t.Fatal(err)
	}
	h.settle(h.m)
	if p := h.claimOf(h.m).Pending; p == nil || !p.StartAt.Carried || !p.ConfirmedAt.IsZero() || p.PlanTask != "a" {
		t.Fatalf("pending after the busy result = %+v, want plan task a carried and unconfirmed", p)
	}
	h.must(RequestDeliver{Claim: testToken, Task: "implement plan task b", Phase: phase.Implementing, Generation: 6,
		Entry: 2, PlanTask: "b", StartAt: nextChangeAt})
	if p := h.pending(); p.PlanTask != "b" {
		t.Fatalf("pending after the newer start = %+v, want plan task b in a's place", p)
	}
	h.conn.SetStreaming(false)
	h.mustQuiet(StreamTurnEnd{Claim: testToken})
	h.observe(runtime.Alive)

	prompts := h.prompts()
	if len(prompts) == 0 {
		t.Fatal("nothing was sent after the turn's end, want plan task b")
	}
	if last := prompts[len(prompts)-1]; !strings.HasSuffix(last.Message, "implement plan task b") || !opensWith(last.Message, startCommand) {
		t.Fatalf("plan task b went as %q, want it to open with %s: no turn of a ran", last.Message, startCommand)
	}
	if len(mark.writes) != 0 {
		t.Fatalf("the mark was written %v, want no write: no turn of a task that carried the command ran", mark.writes)
	}
}

// A turn that started before the carrying prompt's acknowledgement is the task's once the prompt's
// own result says Oh My Pi ran it, and that result raises the mark.
func TestATurnThatBeganBeforeTheAcknowledgementRaisesTheMarkAtThePromptsResult(t *testing.T) {
	mark := &branchMark{}
	h, id := turnDuringCarryingSend(t, mark)

	h.must(StreamPromptResult{Claim: testToken, DeliveryID: id, AgentInvoked: true, Status: "completed"})

	if !slices.Equal(mark.writes, []int{0}) || mark.generation != 6 {
		t.Fatalf("the mark was written %v and stands at generation %d, want one write at the prompt's result, at generation 6",
			mark.writes, mark.generation)
	}
}

// A clean result of the carrying prompt that reaches the machine before the prompt's
// acknowledgement finds the task not yet carried, so the acknowledgement, which marks it carried,
// raises the mark: the task's turn ran.
func TestAResultBeforeTheAcknowledgementRaisesTheMarkAtTheAcknowledgement(t *testing.T) {
	mark := &branchMark{}
	h := markedHarness(t, queuedClaim(), mark)
	gated := newGatedConn()
	h.conns.Register(testToken, gated)
	if err := h.m.Handle(h.ctx, nextChangeTask()); err != nil {
		t.Fatal(err)
	}
	id := waitFor(t, "the send of the next change's task", gated.entered)
	if err := h.m.Handle(h.ctx, StreamTurnStart{Claim: testToken}); err != nil {
		t.Fatal(err)
	}
	if err := h.m.Handle(h.ctx, StreamPromptResult{Claim: testToken, DeliveryID: id, AgentInvoked: true, Status: "completed"}); err != nil {
		t.Fatal(err)
	}
	if p := h.claimOf(h.m).Pending; p == nil || p.ConfirmedAt.IsZero() || p.StartAt.Carried {
		t.Fatalf("pending after the result = %+v, want the task confirmed and not yet carried", p)
	}
	if len(mark.writes) != 0 {
		t.Fatalf("the mark was written %v before the acknowledgement, want no write: the task is not carried yet", mark.writes)
	}
	h.conns.Register(testToken, h.conn)
	gated.release <- struct{}{}
	h.settle(h.m)

	if sent := gated.Prompts(); len(sent) != 1 || !opensWith(sent[0].Message, startCommand) {
		t.Fatalf("the send was %+v, want the task with its start command", sent)
	}
	if !slices.Equal(mark.writes, []int{0}) || mark.generation != 6 {
		t.Fatalf("the mark was written %v and stands at generation %d, want one write at the acknowledgement, at generation 6",
			mark.writes, mark.generation)
	}
}

// A clean result of the carrying prompt that no turn was matched to confirms the task itself, and
// raises the mark though the store did not take that confirmation's claim write: the turn ran
// whether or not the row says so.
func TestAMarkIsRaisedThoughTheConfirmationsWriteFailed(t *testing.T) {
	mark := &branchMark{}
	h := markedHarness(t, queuedClaim(), mark)
	h.must(nextChangeTask())
	first := h.wantPrompts(1)[0]
	h.store.fail("PutDelivery", brokenConnection())
	if err := h.handle(StreamPromptResult{Claim: testToken, DeliveryID: first.DeliveryID, AgentInvoked: true, Status: "completed"}); err == nil {
		t.Fatal("the confirmation whose write failed returned no error")
	}
	h.store.fail("PutDelivery", nil)
	if !slices.Equal(mark.writes, []int{1}) || mark.generation != 6 {
		t.Fatalf("the mark was written %v and stands at generation %d, want one write at the result's confirmation, at generation 6",
			mark.writes, mark.generation)
	}
}

// A turn that starts after the acknowledgement of the carrying prompt may be another input's: Oh
// My Pi can still answer the prompt busy, and that answer takes the confirmation back. Such a turn
// raises no mark, so a task that takes the carrying task's place then carries the command itself.
func TestATurnAfterTheAcknowledgementThatABusyAnswerTakesBackRaisesNoMark(t *testing.T) {
	for _, tc := range []struct {
		name       string
		ranNothing func(id string) Event
	}{
		{name: "a busy result", ranNothing: func(id string) Event {
			return StreamPromptResult{Claim: testToken, DeliveryID: id, AgentInvoked: false, Code: shimwire.CodeSessionBusy, Outcome: runtime.OutcomeAgentBusy}
		}},
		{name: "a late busy refusal", ranNothing: func(id string) Event {
			return StreamLateRefusal{Claim: testToken, DeliveryID: id, Error: busyWords, Outcome: runtime.OutcomeAgentBusy}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mark := &branchMark{}
			h := markedHarness(t, queuedClaim(), mark)
			h.must(RequestDeliver{Claim: testToken, Task: "implement plan task a", Phase: phase.Implementing, Generation: 6,
				Entry: 1, PlanTask: "a", StartAt: nextChangeAt})
			first := h.wantPrompts(1)[0]
			h.must(StreamTurnStart{Claim: testToken})
			if p := h.pending(); p.ConfirmedAt.IsZero() || !p.StartAt.Carried {
				t.Fatalf("pending after the turn's start = %+v, want plan task a carried and confirmed by its outstanding prompt", p)
			}
			h.conn.SetStreaming(true)
			h.must(tc.ranNothing(first.DeliveryID))
			if p := h.pending(); !p.ConfirmedAt.IsZero() || p.PlanTask != "a" {
				t.Fatalf("pending after the busy answer = %+v, want plan task a unconfirmed", p)
			}
			h.must(RequestDeliver{Claim: testToken, Task: "implement plan task b", Phase: phase.Implementing, Generation: 6,
				Entry: 2, PlanTask: "b", StartAt: nextChangeAt})
			if p := h.pending(); p.PlanTask != "b" {
				t.Fatalf("pending after the newer start = %+v, want plan task b in a's place", p)
			}
			h.conn.SetStreaming(false)
			h.mustQuiet(StreamTurnEnd{Claim: testToken})
			h.observe(runtime.Alive)

			prompts := h.prompts()
			if last := prompts[len(prompts)-1]; !strings.HasSuffix(last.Message, "implement plan task b") || !opensWith(last.Message, startCommand) {
				t.Fatalf("plan task b went as %q, want it to open with %s: no turn of a ran", last.Message, startCommand)
			}
			if len(mark.writes) != 0 {
				t.Fatalf("the mark was written %v, want no write: no turn of a task that carried the command ran", mark.writes)
			}
		})
	}
}

// The two supervisors share the issue's mark and real working copy: both deliveries can precede
// the first turn's result, so each role may run the same command. The second must preserve work.
func TestTwoRoleDeliveriesStartTheSameRealWorkingCopy(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "legion")
	build := exec.Command("go", "build", "-o", binary, "./cmd/legion")
	build.Dir = testcheckout.In(t, filepath.Join("..", ".."))
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build legion: %v\n%s", err, output)
	}
	for _, committed := range []bool{false, true} {
		name := "uncommitted edit"
		if committed {
			name = "committed work"
		}
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			home := filepath.Join(root, "home")
			if err := os.Mkdir(home, 0o700); err != nil {
				t.Fatal(err)
			}
			run := fixturegit.Isolated(t, home)
			origin, seed := filepath.Join(root, "origin.git"), filepath.Join(root, "seed")
			ws := filepath.Join(root, "workspaces", "acme", "widgets", "legion-209")
			if err := os.MkdirAll(filepath.Dir(ws), 0o700); err != nil {
				t.Fatal(err)
			}
			run.Run(root, fixturegit.InitBare(origin, "main")...)
			run.Run(root, fixturegit.InitWorkTree(seed, "main")...)
			run.Run(seed, "git", "commit", "--allow-empty", "-m", "base")
			run.Run(seed, "git", "remote", "add", "origin", origin)
			run.Run(seed, "git", "push", "origin", "main")
			run.Run(seed, "git", "checkout", "-b", "legion/LEGION-209")
			if err := os.WriteFile(filepath.Join(seed, "change"), []byte("merged\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			run.Run(seed, "git", "add", "change")
			run.Run(seed, "git", "commit", "-m", "change")
			head := run.Run(seed, "git", "rev-parse", "HEAD")
			run.Run(seed, "git", "push", "origin", "legion/LEGION-209")
			run.Run(root, "git", "clone", "--branch", "legion/LEGION-209", origin, ws)
			run.Run(ws, fixturegit.JJInit("", true)...)
			run.Run(ws, "jj", "bookmark", "track", "legion/LEGION-209@origin")
			run.Run(seed, "git", "checkout", "main")
			run.Run(seed, "git", "merge", "--squash", "legion/LEGION-209")
			run.Run(seed, "git", "commit", "-m", "merged")
			merged := run.Run(seed, "git", "rev-parse", "HEAD")
			run.Run(seed, "git", "push", "origin", "main")
			run.Run(root, "git", "--git-dir", origin, "update-ref", "refs/heads/legion/LEGION-209", merged)

			beforeParent := strings.TrimSpace(run.Out(ws, "jj", "log", "-r", "@-", "--no-graph", "-T", "commit_id", "--ignore-working-copy"))
			mark := &branchMark{}
			first := markedHarness(t, queuedClaim(), mark)
			second := markedHarness(t, testerClaim(), mark)
			at := runtime.StartAt{Bookmark: "legion/LEGION-209", Base: "main", MergedHead: head}
			first.must(RequestDeliver{Claim: testToken, Task: "implement", Phase: phase.Implementing, Generation: 6, StartAt: at})
			second.must(RequestDeliver{Claim: testerToken, Task: "test", Phase: phase.Testing, Generation: 6, StartAt: at})
			firstPrompt, secondPrompt := first.wantPrompts(1)[0], second.wantPrompts(1)[0]
			prompts := []string{firstPrompt.Message, secondPrompt.Message}
			if len(mark.writes) != 0 {
				t.Fatalf("mark writes before either turn: %v", mark.writes)
			}
			if after := strings.TrimSpace(run.Out(ws, "jj", "log", "-r", "@-", "--no-graph", "-T", "commit_id", "--ignore-working-copy")); after != beforeParent {
				t.Fatalf("delivering tasks changed the working copy's parent from %s to %s", beforeParent, after)
			}
			args := make([][]string, 2)
			for i, prompt := range prompts {
				_, command, found := strings.Cut(prompt, "`")
				if !found {
					t.Fatalf("role %d received no working-copy command: %q", i, prompt)
				}
				command, _, found = strings.Cut(command, "`")
				args[i] = strings.Fields(command)
				if !found || len(args[i]) < 3 || args[i][0] != "legion" || args[i][1] != "working-copy" {
					t.Fatalf("role %d received invalid command %q", i, command)
				}
			}
			first.must(StreamTurnStart{Claim: testToken})
			if len(mark.writes) != 0 {
				t.Fatalf("mark writes while the first turn has no result: %v", mark.writes)
			}
			role := run.With("LEGION_WORKSPACE=" + ws)
			if output, err := role.Try(ws, append([]string{binary}, args[0][1:]...)...); err != nil {
				t.Fatalf("first role's command: %v\n%s", err, output)
			}
			if parent := strings.TrimSpace(run.Out(ws, "jj", "log", "-r", "@-", "--no-graph", "-T", "commit_id")); parent != merged {
				t.Fatalf("first role started at %s, want %s", parent, merged)
			}
			work := filepath.Join(ws, "role-work")
			if err := os.WriteFile(work, []byte("work to preserve\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if committed {
				run.Run(ws, "jj", "commit", "-m", "role work")
			}
			second.must(StreamTurnStart{Claim: testerToken})
			if len(mark.writes) != 0 {
				t.Fatalf("mark writes before either turn's result: %v", mark.writes)
			}
			change := strings.TrimSpace(run.Out(ws, "jj", "log", "-r", "@", "--no-graph", "-T", "change_id", "--ignore-working-copy"))
			parent := strings.TrimSpace(run.Out(ws, "jj", "log", "-r", "@-", "--no-graph", "-T", "commit_id"))
			output, err := role.Try(ws, append([]string{binary}, args[1][1:]...)...)
			if after := strings.TrimSpace(run.Out(ws, "jj", "log", "-r", "@", "--no-graph", "-T", "change_id", "--ignore-working-copy")); after != change {
				t.Errorf("second role changed working-copy change id from %s to %s", change, after)
			}
			if after := strings.TrimSpace(run.Out(ws, "jj", "log", "-r", "@-", "--no-graph", "-T", "commit_id")); after != parent {
				t.Errorf("second role changed parent from %s to %s", parent, after)
			}
			if data, err := os.ReadFile(work); err != nil || string(data) != "work to preserve\n" {
				t.Errorf("second role changed work: %q, %v", data, err)
			}
			if committed {
				if err == nil || !strings.Contains(output, "working copy did not move") ||
					!strings.Contains(output, "owning architect") ||
					!strings.Contains(output, "before moving or retrying") ||
					strings.Contains(output, "then start again") {
					t.Fatalf("second role over committed work: %v\n%s; want refusal requiring coordination before moving or retrying", err, output)
				}
				first.wantState(StateWorking)
				if len(mark.writes) != 0 {
					t.Fatalf("mark raised before the first role's result: %v", mark.writes)
				}
				run.Run(ws, "jj", "bookmark", "create", "saved-role-work", "-r", "@")
				if contents := run.Out(ws, "jj", "file", "show", "-r", "saved-role-work", "role-work"); contents != "work to preserve\n" {
					t.Errorf("the saved bookmark does not hold the first role's work: %q", contents)
				}
				if data, err := os.ReadFile(work); err != nil || string(data) != "work to preserve\n" {
					t.Fatalf("preserving work changed the first role's working directory: %q, %v", data, err)
				}
				if after := strings.TrimSpace(run.Out(ws, "jj", "log", "-r", "@-", "--no-graph", "-T", "commit_id")); after != parent {
					t.Fatalf("preserving work changed the shared working copy's parent from %s to %s", parent, after)
				}
				first.wantState(StateWorking)
				t.Log("the bookmark retains the committed work; the first role's working directory is unchanged while its turn remains active")
			} else if err != nil || !strings.Contains(output, "already on") {
				t.Fatalf("second role over uncommitted work: %v\n%s; want already on branch", err, output)
			}
			first.must(StreamPromptResult{Claim: testToken, DeliveryID: firstPrompt.DeliveryID, AgentInvoked: true, Status: "completed"})
			if mark.generation != 6 {
				t.Fatalf("mark generation after first role's result = %d, want 6", mark.generation)
			}
		})
	}
}

// A result can retire a task before the send's acknowledgement records its carried start.
// The next role must still receive the command whenever that start remains unmarked.
func TestNextRoleRespectsMarkWhenResultRetiresTaskBeforeAcknowledgement(t *testing.T) {
	mark := &branchMark{}
	first := markedHarness(t, queuedClaim(), mark)
	gated := newGatedConn()
	first.conns.Register(testToken, gated)
	if err := first.m.Handle(first.ctx, nextChangeTask()); err != nil {
		t.Fatal(err)
	}
	id := waitFor(t, "the first role's carrying send", gated.entered)
	if err := first.m.Handle(first.ctx, StreamPromptResult{
		Claim: testToken, DeliveryID: id, AgentInvoked: true, Status: "completed",
	}); err != nil {
		t.Fatal(err)
	}
	if pending := first.claimOf(first.m).Pending; pending != nil {
		t.Fatalf("after result without a matched turn, pending = %+v; want retired", pending)
	}
	first.conns.Register(testToken, first.conn)
	gated.release <- struct{}{}
	first.settle(first.m)
	if prompts := gated.Prompts(); len(prompts) != 1 || !opensWith(prompts[0].Message, startCommand) {
		t.Fatalf("first role's prompt = %+v; want one carrying the command", prompts)
	}
	raised := mark.generation >= 6
	second := markedHarness(t, testerClaim(), mark)
	second.must(RequestDeliver{Claim: testerToken, Task: "test the next change",
		Phase: phase.Testing, Generation: 6, StartAt: nextChangeAt})
	if prompt := second.wantPrompts(1)[0].Message; opensWith(prompt, startCommand) == raised {
		t.Fatalf("second role's prompt = %q, mark raised = %t; want command exactly when unmarked", prompt, raised)
	}
}
