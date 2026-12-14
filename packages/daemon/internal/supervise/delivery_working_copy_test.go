package supervise

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// nextChangeAt is where the role of a next change's task starts the working copy of the
// implementer's issue: the issue's branch, which the merge moved to the head of main, and the final
// head of that merge's pull request.
var nextChangeAt = runtime.StartAt{Bookmark: "legion/LEGION-209", Base: "main", MergedHead: strings.Repeat("0", 39) + "3"}

// startCommand is the command a task of the next change at nextChangeAt opens with where its send
// raises the issue's mark of the generation's start.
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

// branchMark is the issue's mark of the generation whose start at the branch a task's prompt
// carried (Deps.BranchStarted, Deps.MarkBranchStarted), one for every claim of the issue as the
// daemon's store keeps one. writes holds, for each write, how many prompts the writing claim had
// sent by then.
type branchMark struct {
	generation        uint64
	writes            []int
	readErr, writeErr error
}

// markedHarness is a ready machine over the queued claim c whose issue's mark is mark.
func markedHarness(t *testing.T, c Claim, mark *branchMark) *harness {
	t.Helper()
	h := newHarnessOf(t, c)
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
	h.restart()
	h.reach(StateReady)
	return h
}

// markReadFailedLine is the message a send is logged under where the daemon's store could not read
// the issue's mark (runtime.OutcomeBranchStartMarkUnavailable, table.go's refused).
const markReadFailedLine = "supervise: the daemon's store could not read the issue's mark of its start at the branch; " +
	"the prompt was never sent and the delivery waits"

// markWriteFailedLine is the message a send is logged under where its prompt went and the store
// did not take the mark it then raised (startSend).
const markWriteFailedLine = "supervise: the daemon's store did not take the issue's mark of its start at the branch after the prompt; " +
	"a later task of the generation carries the start command again"

// Of the tasks of a next change's generation, only the one whose send raises the issue's mark of
// the generation's start carries the command that starts the working copy at the branch: its role
// runs it, and every later task of the generation, on any claim of the issue, reads the mark
// standing and goes without it. The mark is raised once the prompt that carries the command has
// gone, so a send that failed before its prompt leaves it for the task's next send.
func TestOnlyTheSendThatRaisesTheBranchStartMarkCarriesTheStartCommand(t *testing.T) {
	mark := &branchMark{}
	implementer := markedHarness(t, queuedClaim(), mark)
	tester := markedHarness(t, testerClaim(), mark)
	before := len(implementer.rt.Methods())

	implementer.must(nextChangeTask())

	first := implementer.wantPrompts(1)[0].Message
	if !opensWith(first, startCommand) || !strings.HasSuffix(first, "implement the next change") {
		t.Fatalf("the first task of the generation was sent %q, want it to open with %s", first, startCommand)
	}
	if !slices.Equal(mark.writes, []int{1}) || mark.generation != 6 {
		t.Fatalf("the mark was written with %v prompts sent and stands at generation %d, want one write after the one prompt, at generation 6",
			mark.writes, mark.generation)
	}
	if asked := implementer.rt.Methods()[before:]; len(asked) != 0 {
		t.Fatalf("the send asked the runtime %v, want nothing", asked)
	}

	tester.must(RequestDeliver{Claim: testerToken, Task: "test the next change", Phase: phase.Testing, Generation: 6, StartAt: nextChangeAt})

	if second := tester.wantPrompts(1)[0].Message; second != "test the next change" {
		t.Fatalf("a later task of the generation was sent %q, want the task alone: the mark stands", second)
	}
	if len(mark.writes) != 1 {
		t.Fatalf("the mark was written %d times, want once: a send that carried no command raises nothing", len(mark.writes))
	}
}

// A mark the store did not take after the prompt went fails nothing: the role has the command, and
// the task is the agent's. The failure is logged with the store's words, and a later task of the
// generation, which reads no mark, carries the command again; the command moves nothing in a
// working copy already at the branch.
func TestAMarkTheStoreDidNotTakeAfterThePromptIsLoggedAndTheTaskGoes(t *testing.T) {
	mark := &branchMark{writeErr: errBoom}
	h := markedHarness(t, queuedClaim(), mark)

	h.must(nextChangeTask())

	if sent := h.wantPrompts(1)[0].Message; !opensWith(sent, startCommand) {
		t.Fatalf("sent %q, want the task with its start command", sent)
	}
	h.wantBudgets(Budgets{})
	if p := h.pending(); p.SendFailures != 0 || p.DeliveredAt.IsZero() {
		t.Fatalf("pending %+v, want the task acknowledged with no failed send", p)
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

// The task whose send raised the issue's mark carries the start command at every send of it, not
// only at the one that raised the mark: Oh My Pi can acknowledge a prompt and then run no turn of
// it, and the task goes again, read by nobody until then. The task keeps that its send carried the
// command (StartAt.Carried), so the mark, which stands now, holds back no send of it; another task
// of the generation still goes without the command (TestOnlyTheSendThatRaisesTheBranchStartMarkCarriesTheStartCommand).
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
			h.mustQuiet(StreamTurnEnd{Claim: testToken})
			h.observe(runtime.Alive)

			prompts := h.prompts()
			if len(prompts) < 2 {
				t.Fatalf("prompts %+v, want the task sent again", prompts)
			}
			if again := prompts[len(prompts)-1]; !opensWith(again.Message, startCommand) || !strings.HasSuffix(again.Message, "implement the next change") {
				t.Fatalf("the task was sent again as %q, want it to open with %s", again.Message, startCommand)
			}
			if len(mark.writes) != 1 {
				t.Fatalf("the mark was written %d times, want once: it stands", len(mark.writes))
			}
		})
	}
}

// gatedMarkHarness is markedHarness whose raise of the mark waits for release, so a test can
// decide an event between the acknowledged prompt that carried the start command and the
// acknowledgement's own decision.
func gatedMarkHarness(t *testing.T, mark *branchMark) (*harness, chan string, chan struct{}) {
	t.Helper()
	entered, release := make(chan string, 4), make(chan struct{}, 4)
	h := newHarnessOf(t, queuedClaim())
	h.deps.BranchStarted = func(_ context.Context, _ Claim, d Delivery) (bool, error) {
		return mark.generation >= d.Generation, nil
	}
	h.deps.MarkBranchStarted = func(_ context.Context, _ Claim, d Delivery) error {
		entered <- d.ID
		<-release
		mark.writes = append(mark.writes, len(h.prompts()))
		mark.generation = max(mark.generation, d.Generation)
		return nil
	}
	h.restart()
	h.reach(StateReady)
	return h, entered, release
}

// A relaunch decided between the acknowledged prompt that carried the start command and that
// acknowledgement's decision keeps the task, and the task goes to the new process with the
// command: no agent ran the prompt that carried it, and the mark it raised now stands.
func TestATaskARelaunchKeptStillCarriesTheStartCommand(t *testing.T) {
	mark := &branchMark{}
	h, entered, release := gatedMarkHarness(t, mark)
	if err := h.m.Handle(h.ctx, nextChangeTask()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the mark's raise after the acknowledged prompt", entered)
	if first := h.prompts(); len(first) != 1 || !opensWith(first[0].Message, startCommand) {
		t.Fatalf("the first send was %+v, want the task with its start command", first)
	}
	generation := h.claimOf(h.m).Generation
	if err := h.m.Handle(h.ctx, RequestSuspend{Claim: testToken, By: SuspendedByOperator}); err != nil {
		t.Fatal(err)
	}
	if err := h.m.Handle(h.ctx, RequestResume{Claim: testToken, By: SuspendedByOperator}); err != nil {
		t.Fatal(err)
	}
	release <- struct{}{}
	h.settle(h.m)
	if now := h.claimOf(h.m).Generation; now == generation {
		t.Fatalf("the relaunch left the claim at generation %d, want a new one", now)
	}
	h.reach(StateReady)

	prompts := h.prompts()
	if len(prompts) < 2 {
		t.Fatalf("prompts %+v, want the task sent again to the new process", prompts)
	}
	if again := prompts[len(prompts)-1]; !opensWith(again.Message, startCommand) {
		t.Fatalf("the task went again to the new process as %q, want it to open with %s", again.Message, startCommand)
	}
}
