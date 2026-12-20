package supervise

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

// nextChangeAt is where a task of a next change of the implementer's issue, written before the
// generation's start at the branch ran, starts the working copy: the issue's branch, which the
// daemon moved to the head of main, and the final head of the merge the change starts from, which
// the shim's frame requires (shimwire.StartAtBranch).
var nextChangeAt = runtime.StartAt{Bookmark: "legion/LEGION-209", Base: "main", MergedHead: strings.Repeat("0", 39) + "3"}

// movedTo is what the shim answers a start that moved the working copy from the merged head O to
// main's head M.
var movedTo = runtime.StartedAt{Moved: true, From: strings.Repeat("0", 39) + "1", At: strings.Repeat("0", 39) + "2"}

// nextChangeTask is a task of a next change written before the generation's start at the branch
// ran, carrying its start at the branch.
func nextChangeTask() RequestDeliver {
	return RequestDeliver{Claim: testToken, Task: "implement the next change", Phase: phase.Implementing, Generation: 6,
		StartAt: nextChangeAt}
}

// startRefusal is the shim refusing the start `ok: false`, as that answer reaches the machine from
// the stream: an error that is runtime.ErrStartAtRefused and carries the shim's own words.
func startRefusal(reason string) error {
	return fmt.Errorf("worker-stream: %s refused start-at-branch: %s: %w", testToken, reason, runtime.ErrStartAtRefused)
}

// markUnavailableLine is the message a failed send is logged under where its error is classed
// runtime.OutcomeBranchStartMarkUnavailable (sendOutcome, table.go's refused): the daemon's store
// could not read or write the issue's mark of its start at the branch. A send failed by the
// transport (runtime.OutcomeTransportLost) is charged nothing and sent again as this one is, so
// the line is what tells the two apart.
const markUnavailableLine = "supervise: the daemon's store could not read or write the issue's mark of its start at the branch; " +
	"the prompt was never sent and the delivery waits"

// wantMarkUnavailable fails the test unless the send h made failed once, logged at warning level
// under markUnavailableLine with the store's own error (errBoom) in the line.
func (h *harness) wantMarkUnavailable() {
	h.t.Helper()
	if lines := h.logs.lines("level=WARN", `msg="`+markUnavailableLine+`"`, errBoom.Error()); len(lines) != 1 {
		h.t.Fatalf("logged %v, want one warning that the store could not read or write the mark, carrying %q; the warnings logged:\n%s",
			lines, errBoom, strings.Join(h.logs.lines("level=WARN"), "\n"))
	}
}

// restoredOwedStart is a daemon restarted over a ready claim that holds a task of a next change,
// written before the generation's start at the branch ran, whose start of the working copy at the
// branch no earlier daemon answered (Delivery.StartAt, Started nil). It carries no news. The
// restart arms its question over the task (askFirst), as over every unconfirmed task it restores.
// The agent's connection is registered, and the agent is in a turn of its own, an Envoy message's,
// so it answers a prompt busy.
func restoredOwedStart(t *testing.T) *harness {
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
	h.rt.ScriptStartAtBranch(movedTo)
	h.start(restored)
	return h
}

// After a restart, a task of a next change, written before the generation's start at the branch
// ran, whose working copy no start has moved is never confirmed by a turn the agent started by
// itself. Here no earlier daemon's send of it got past its start, so the agent never read it, and
// its confirmation would retire a task nobody sent over a working copy still at the previous
// change. So the question the restart left (askFirst) never takes the agent's turn for the
// task's, at either place it could: the send the ready makes, where the agent says it is in a
// turn, and a turn's start seen before anything was sent. Nor does the start run under that turn,
// which it would change the files of. The task stays unconfirmed and unstarted, and the end of the
// agent's own turn starts the working copy and sends the task behind what moved, and that send's
// own turn confirms it.
func TestARestartNeverConfirmsAFirstTaskWhoseStartIsOwedByATurnOfTheAgentsOwn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		first Event
	}{
		{name: "the ready's send finds the agent in a turn of its own", first: RequestReady{Claim: testToken, Generation: 3, Session: session}},
		{name: "a turn of the agent's own starts before anything is sent", first: StreamTurnStart{Claim: testToken}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := restoredOwedStart(t)

			h.must(tc.first)

			if stored, ok := h.store.delivery(testToken); !ok || !stored.ConfirmedAt.IsZero() {
				t.Fatalf("stored delivery after %s = %+v (held %t), want outbox:47 unconfirmed: no start and no prompt of it ran", tc.name, stored, ok)
			}
			h.wantCalls("StartAtBranch", 0)
			h.wantPrompts(0)
			h.wantState(StateWorking)

			h.conn.FailPrompt(nil)
			h.conn.SetStreaming(false)
			h.mustQuiet(StreamTurnEnd{Claim: testToken})

			h.wantCalls("StartAtBranch", 1)
			sent := h.wantPrompts(1)[0]
			if want := startedNote(nextChangeAt, movedTo) + "implement the next change"; sent.DeliveryID != h.pending().ID || sent.Message != want {
				t.Fatalf("the send at the end of the agent's own turn = %+v, want %q under its pending id", sent, want)
			}
			h.must(StreamTurnStart{Claim: testToken})
			if stored, ok := h.store.delivery(testToken); !ok || stored.ConfirmedAt.IsZero() {
				t.Fatalf("stored delivery after the turn its send started = %+v (held %t), want it confirmed", stored, ok)
			}
		})
	}
}

// identityHarness is a ready implementer's claim whose daemon mints the role's App identity, so a
// phase task adopts the working copy, with deps changed by more before the machine is built.
func identityHarness(t *testing.T, more func(*Deps)) *harness {
	t.Helper()
	h := newHarness(t)
	h.deps.Identity = func(context.Context, claim.Role, string) (runtime.GitIdentity, error) {
		return runtime.GitIdentity{Name: "legion-implementer[bot]", Email: "7+legion-implementer[bot]@users.noreply.github.com"}, nil
	}
	if more != nil {
		more(&h.deps)
	}
	h.restart()
	h.reach(StateReady)
	return h
}

// A task of a next change written before the generation's start at the branch ran starts the
// working copy at the moved branch before anything else of its send: before the adoption, and
// before the prompt, which goes out behind what the start did. The start's answer stays with the
// delivery, written to the store, so a later send of the task moves nothing again and still says
// what moved. A refusal holds the task, charged nothing, tells the owning architect once with the
// shim's words, and is tried again at the next sweep. A delivery with no start makes no such call.
func TestANextChangesFirstTaskStartsTheWorkingCopyAtTheBranchFirst(t *testing.T) {
	t.Parallel()
	t.Run("a start the shim answers", func(t *testing.T) {
		h := identityHarness(t, nil)
		h.rt.ScriptStartAtBranch(movedTo)

		h.must(nextChangeTask())

		starts := h.wantCalls("StartAtBranch", 1)
		if got := starts[0].Locator; starts[0].StartAt != nextChangeAt || got.Claim != testToken || got.Incarnation != h.locator().Incarnation {
			t.Fatalf("the start was asked as %+v, want %+v at the claim's own process", starts[0], nextChangeAt)
		}
		methods := h.rt.Methods()
		if start, adopt := slices.Index(methods, "StartAtBranch"), slices.Index(methods, "AdoptWorkingCopy"); adopt < 0 || start > adopt {
			t.Fatalf("the runtime was asked %v, want the start before the adoption", methods)
		}
		if sent := h.wantPrompts(1)[0]; sent.Message != startedNote(nextChangeAt, movedTo)+"implement the next change" {
			t.Fatalf("sent %q, want the task behind what the start did", sent.Message)
		}
		kept := h.pending().StartAt
		if kept.Started == nil || *kept.Started != movedTo {
			t.Fatalf("the delivery keeps the start as %+v, want the shim's answer %+v", kept, movedTo)
		}
		if stored := h.store.load(h.token).Pending; stored == nil || stored.StartAt.Started == nil || *stored.StartAt.Started != movedTo {
			t.Fatalf("the store holds the delivery as %+v, want the start's answer written with it", stored)
		}
	})

	t.Run("a start the shim refuses", func(t *testing.T) {
		type told struct {
			delivery, reason string
		}
		var tellings []told
		h := identityHarness(t, func(deps *Deps) {
			deps.StartAtRefused = func(_ context.Context, _ Claim, d Delivery, reason string) error {
				tellings = append(tellings, told{d.ID, reason})
				return nil
			}
		})
		const conflict = "Bookmark legion/LEGION-209 is conflicted. The working copy did not move."
		h.rt.FailStartAtBranch(startRefusal(conflict))

		h.must(nextChangeTask())
		h.observe(runtime.Alive)

		h.wantCalls("StartAtBranch", 2)
		h.wantCalls("AdoptWorkingCopy", 0)
		h.wantPrompts(0)
		h.wantBudgets(Budgets{})
		if len(tellings) != 1 || tellings[0].delivery != h.pending().ID || !strings.Contains(tellings[0].reason, conflict) {
			t.Fatalf("told %+v, want the owning architect told once, of this task, with the shim's words", tellings)
		}
		if stored := h.store.load(h.token).Pending; stored == nil || !stored.StartAt.Told || stored.StartAt.Started != nil {
			t.Fatalf("the store holds the delivery as %+v, want its telling written and no start", stored)
		}

		h.rt.FailStartAtBranch(nil)
		h.rt.ScriptStartAtBranch(movedTo)
		h.observe(runtime.Alive)
		h.wantCalls("StartAtBranch", 3)
		if sent := h.wantPrompts(1)[0]; sent.Message != startedNote(nextChangeAt, movedTo)+"implement the next change" {
			t.Fatalf("sent %q, want the task behind what the start did once it went through", sent.Message)
		}
		if len(tellings) != 1 {
			t.Fatalf("told %+v, want the one telling of the refusal", tellings)
		}
	})

	t.Run("a delivery with no start", func(t *testing.T) {
		h := identityHarness(t, nil)
		h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", Phase: phase.Implementing, Generation: 5})
		h.wantPrompts(1)
		h.wantCalls("AdoptWorkingCopy", 1)
		h.wantCalls("StartAtBranch", 0)
	})
}

// The told mark of a refused start (StartAt.Told) stands only on a notice the daemon has made
// durable: the hook answers whether its enqueue committed. A telling that failed leaves the mark
// unset in the store, so the next refusal of the same task tells again, and once a telling commits
// no later refusal tells a second time. Without that, a lost enqueue would leave the task waiting
// for ever with nobody told.
func TestARefusedStartIsToldUntilItsNoticeIsDurable(t *testing.T) {
	t.Parallel()
	var tellings int
	failing := true
	h := identityHarness(t, func(deps *Deps) {
		deps.StartAtRefused = func(context.Context, Claim, Delivery, string) error {
			tellings++
			if failing {
				return errBoom
			}
			return nil
		}
	})
	h.rt.FailStartAtBranch(startRefusal("Bookmark legion/LEGION-209 is conflicted. The working copy did not move."))

	h.must(nextChangeTask())
	if stored := h.store.load(h.token).Pending; stored == nil || stored.StartAt.Told {
		t.Fatalf("the store holds the delivery as %+v after a telling whose enqueue failed, want it not marked told", stored)
	}

	failing = false
	h.observe(runtime.Alive)
	if tellings != 2 {
		t.Fatalf("told %d times after the second refusal, want the failed telling made again", tellings)
	}
	if stored := h.store.load(h.token).Pending; stored == nil || !stored.StartAt.Told {
		t.Fatalf("the store holds the delivery as %+v after a telling that committed, want it marked told", stored)
	}

	h.observe(runtime.Alive)
	if tellings != 2 {
		t.Fatalf("told %d times after the third refusal, want no second telling of a durable notice", tellings)
	}
}

// A start the shim answered is kept, so the task's next send, after a prompt the transport lost,
// moves nothing again and still begins with what moved.
func TestStartAtBranchIsMadeOnceForATaskSentAgain(t *testing.T) {
	t.Parallel()
	h := identityHarness(t, nil)
	h.rt.ScriptStartAtBranch(movedTo)
	h.conn.FailPrompt(errBoom)
	h.must(nextChangeTask())
	h.wantCalls("StartAtBranch", 1)
	h.wantPrompts(1)

	h.conn.FailPrompt(nil)
	h.observe(runtime.Alive)
	h.wantCalls("StartAtBranch", 1)
	prompts := h.wantPrompts(2)
	if prompts[1].Message != startedNote(nextChangeAt, movedTo)+"implement the next change" {
		t.Fatalf("sent %q again, want the task behind what the start did, with no second start", prompts[1].Message)
	}
}

// Roles that share a working copy cannot start its branch while another claim has a turn in it.
// The tester's turn holds the implementer's next-change task until that turn ends.
func TestStartAtBranchWaitsForAnotherClaimsTurn(t *testing.T) {
	t.Parallel()
	testerInTurn := true
	h := identityHarness(t, func(deps *Deps) {
		deps.IssueInTurn = func(adoption AdoptionCopy) (claim.Token, bool) {
			if adoption.Claim != testToken || !testerInTurn {
				return "", false
			}
			return testerToken, true
		}
	})
	h.rt.ScriptStartAtBranch(movedTo)

	h.must(nextChangeTask())
	h.wantCalls("StartAtBranch", 0)
	h.wantPrompts(0)

	testerInTurn = false
	h.must(IssueTurnEnded{Claim: testToken})
	h.wantCalls("StartAtBranch", 1)
	h.wantPrompts(1)

	h.must(IssueTurnEnded{Claim: testToken})
	h.observe(runtime.Alive)
	h.wantCalls("StartAtBranch", 1)
	h.wantPrompts(1)
}

// A daemon with no GitHub Apps adopts nothing (adopts), but the branch moved all the same, so the
// start is still made before the send, and the task goes behind it.
func TestStartAtBranchRunsWhereNoAppAdopts(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.rt.ScriptStartAtBranch(movedTo)

	h.must(nextChangeTask())

	h.wantCalls("StartAtBranch", 1)
	h.wantCalls("AdoptWorkingCopy", 0)
	if sent := h.wantPrompts(1)[0]; sent.Message != startedNote(nextChangeAt, movedTo)+"implement the next change" {
		t.Fatalf("sent %q, want the task behind what the start did", sent.Message)
	}
}

// The issue's mark that its generation's start at the branch ran (Deps.MarkBranchStarted) is
// durable before the task that ran the start reaches the agent: the send writes it after the start
// and before the adoption and the prompt. So no worker of the generation begins the turn of its
// task while the mark is still unwritten, and a start of another task of the generation, which
// reads the mark first (Deps.BranchStarted), never moves the working copy that worker works in.
func TestTheBranchStartIsMarkedAfterTheStartAndBeforeThePrompt(t *testing.T) {
	t.Parallel()
	type marking struct {
		issue      string
		generation uint64
		calls      []string
		prompts    int
	}
	var marks []marking
	var h *harness
	h = identityHarness(t, func(deps *Deps) {
		deps.BranchStarted = func(context.Context, Claim, Delivery) (bool, error) { return false, nil }
		deps.MarkBranchStarted = func(_ context.Context, c Claim, d Delivery) error {
			marks = append(marks, marking{issue: c.Issue, generation: d.Generation, calls: h.rt.Methods(), prompts: len(h.prompts())})
			return nil
		}
	})
	h.rt.ScriptStartAtBranch(movedTo)

	h.must(nextChangeTask())

	h.wantCalls("StartAtBranch", 1)
	if len(marks) != 1 {
		t.Fatalf("the mark was written %d times, want once by the send that ran the start", len(marks))
	}
	mark := marks[0]
	if mark.issue != "LEGION-209" || mark.generation != 6 {
		t.Fatalf("the mark was written for %s at generation %d, want the claim's issue LEGION-209 at the task's generation 6", mark.issue, mark.generation)
	}
	if n := len(mark.calls); n == 0 || mark.calls[n-1] != "StartAtBranch" || slices.Contains(mark.calls, "AdoptWorkingCopy") {
		t.Fatalf("the runtime had been asked %v when the mark was written, want the start last and no adoption yet", mark.calls)
	}
	if mark.prompts != 0 {
		t.Fatalf("%d prompts had gone when the mark was written, want none: the mark stands before the task reaches the agent", mark.prompts)
	}
	h.wantCalls("AdoptWorkingCopy", 1)
	if sent := h.wantPrompts(1)[0]; sent.Message != startedNote(nextChangeAt, movedTo)+"implement the next change" {
		t.Fatalf("sent %q, want the task behind what the start did", sent.Message)
	}
}

// A mark the store did not take is the send's failure: no adoption and no prompt go, so no worker
// begins the task's turn before the mark stands. The start's answer is kept all the same, since the
// working copy moved, so the task's next send moves nothing again, writes the mark again before
// its own prompt, and still begins with what moved. Nothing is charged: the far side refused
// nothing. The failed send is logged as the store's failure (markUnavailableLine), not as the
// transport's loss, which is charged nothing either.
func TestAMarkTheStoreDidNotTakeSendsNoPrompt(t *testing.T) {
	t.Parallel()
	failing := true
	var reads int
	var promptsAtMark []int
	var h *harness
	h = identityHarness(t, func(deps *Deps) {
		deps.BranchStarted = func(context.Context, Claim, Delivery) (bool, error) {
			reads++
			return false, nil
		}
		deps.MarkBranchStarted = func(context.Context, Claim, Delivery) error {
			promptsAtMark = append(promptsAtMark, len(h.prompts()))
			if failing {
				return errBoom
			}
			return nil
		}
	})
	h.rt.ScriptStartAtBranch(movedTo)

	h.must(nextChangeTask())

	h.wantCalls("StartAtBranch", 1)
	h.wantCalls("AdoptWorkingCopy", 0)
	h.wantPrompts(0)
	h.wantBudgets(Budgets{})
	h.wantMarkUnavailable()
	if kept := h.pending().StartAt.Started; kept == nil || *kept != movedTo {
		t.Fatalf("the delivery keeps the start as %+v after the mark failed, want the shim's answer %+v", kept, movedTo)
	}
	if stored := h.store.load(h.token).Pending; stored == nil || stored.StartAt.Started == nil || *stored.StartAt.Started != movedTo {
		t.Fatalf("the store holds the delivery as %+v, want the start's answer written with the failed send", stored)
	}

	failing = false
	h.observe(runtime.Alive)

	h.wantCalls("StartAtBranch", 1)
	if sent := h.wantPrompts(1)[0]; sent.Message != startedNote(nextChangeAt, movedTo)+"implement the next change" {
		t.Fatalf("sent %q, want the task behind what the one start did", sent.Message)
	}
	if !slices.Equal(promptsAtMark, []int{0, 0}) {
		t.Fatalf("the mark was written with %v prompts gone, want it written by each send before its prompt", promptsAtMark)
	}
	if reads != 1 {
		t.Fatalf("the mark was read %d times, want once: before the one start, which the next send no longer owes", reads)
	}
}

// A start the issue's mark holds already ran for the generation (Deps.BranchStarted): another task
// of the generation started the working copy at the branch, and a worker may have worked in it
// since, so the send starts nothing, writes no mark, and its task goes without the sentences of a
// start it did not make. A mark that cannot be read starts nothing and sends nothing either: a start
// made blind could move that worker's work. That failed send is logged as the store's failure
// (markUnavailableLine), not as the transport's loss.
func TestAStartTheIssuesMarkHoldsIsNotMadeAgain(t *testing.T) {
	t.Parallel()
	t.Run("the mark stands at the task's generation", func(t *testing.T) {
		var asked []Delivery
		var marks int
		h := identityHarness(t, func(deps *Deps) {
			deps.BranchStarted = func(_ context.Context, _ Claim, d Delivery) (bool, error) {
				asked = append(asked, d)
				return true, nil
			}
			deps.MarkBranchStarted = func(context.Context, Claim, Delivery) error {
				marks++
				return nil
			}
		})
		h.rt.ScriptStartAtBranch(movedTo)

		h.must(nextChangeTask())

		h.wantCalls("StartAtBranch", 0)
		if len(asked) != 1 || asked[0].Generation != 6 || asked[0].StartAt.StartAt != nextChangeAt {
			t.Fatalf("the mark was asked of %+v, want once, of the task at generation 6 and its branch", asked)
		}
		if marks != 0 {
			t.Fatalf("the mark was written %d times, want none by a send that started nothing", marks)
		}
		h.wantCalls("AdoptWorkingCopy", 1)
		sent := h.wantPrompts(1)[0]
		if sent.Message != "implement the next change" || strings.Contains(sent.Message, "Legion moved your working copy") {
			t.Fatalf("sent %q, want the task alone, with no sentence of a start this send did not make", sent.Message)
		}
	})

	t.Run("the mark cannot be read", func(t *testing.T) {
		h := identityHarness(t, func(deps *Deps) {
			deps.BranchStarted = func(context.Context, Claim, Delivery) (bool, error) { return false, errBoom }
		})
		h.rt.ScriptStartAtBranch(movedTo)

		h.must(nextChangeTask())

		h.wantCalls("StartAtBranch", 0)
		h.wantCalls("AdoptWorkingCopy", 0)
		h.wantPrompts(0)
		h.wantBudgets(Budgets{})
		h.wantMarkUnavailable()
		if kept := h.pending().StartAt; kept.Started != nil {
			t.Fatalf("the delivery keeps the start as %+v, want it still owed", kept)
		}
	})
}

// gatedStart holds StartAtBranch until the test lets it through, as the shim's start holds the
// send for as long as its jj commands run.
type gatedStart struct {
	*fake.Runtime
	entered chan struct{}
	release chan struct{}
}

func (g *gatedStart) StartAtBranch(ctx context.Context, loc runtime.Locator, at runtime.StartAt) (runtime.StartedAt, error) {
	g.entered <- struct{}{}
	<-g.release
	return g.Runtime.StartAtBranch(ctx, loc, at)
}

// A start of the working copy at the branch that runs out of the shim's budget is a refusal
// (runtime.ErrStartAtRefused): the task waits, charged nothing. A turn of the agent's own can
// start while that start runs, as a planner's turn of an Envoy order did 17 s before its start's
// 120 s timeout came back. With the send in flight that turn is taken for the task's
// (turnAnswers), so the refusal takes the confirmation back and leaves the claim working for the
// agent's turn: the start is not made under it, and a sweep meanwhile starts nothing. The task is
// not lost: the end of that turn makes the start again (afterTurn, sendPending) and sends the
// task behind what it moved.
func TestAStartRefusedUnderAnAgentsTurnIsMadeAgainWhenThatTurnEnds(t *testing.T) {
	t.Parallel()
	gate := &gatedStart{entered: make(chan struct{}, 1), release: make(chan struct{}, 2)}
	h := identityHarness(t, func(deps *Deps) {
		gate.Runtime = deps.Runtime.(*fake.Runtime)
		deps.Runtime = gate
		deps.StartAtRefused = func(context.Context, Claim, Delivery, string) error { return nil }
	})
	h.rt.FailStartAtBranch(startRefusal(`Command timed out after 120 s (ran 120.0 s): jj git fetch --remote origin --branch exact:"legion/LEGION-209" --branch exact:"main" -R /legion/workspaces/widgets/legion-209`))

	if err := h.m.Handle(h.ctx, nextChangeTask()); err != nil {
		t.Fatalf("queue the task: %v", err)
	}
	select {
	case <-gate.entered:
	case <-time.After(helperWait(t)):
		t.Fatal("the task's send made no start at the branch")
	}
	if err := h.m.Handle(h.ctx, StreamTurnStart{Claim: h.token}); err != nil {
		t.Fatalf("the agent's own turn's start: %v", err)
	}
	gate.release <- struct{}{}
	h.settle(h.m)

	h.wantState(StateWorking)
	h.wantCalls("StartAtBranch", 1)
	h.wantPrompts(0)
	if p := h.pending(); !p.ConfirmedAt.IsZero() || p.SendFailures != 1 {
		t.Fatalf("the delivery after the refused start = %+v, want it unconfirmed with one failed send", p)
	}
	h.observe(runtime.Alive)
	h.wantCalls("StartAtBranch", 1)

	h.rt.FailStartAtBranch(nil)
	h.rt.ScriptStartAtBranch(movedTo)
	gate.release <- struct{}{}
	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	h.wantCalls("StartAtBranch", 2)
	if sent := h.wantPrompts(1)[0]; sent.Message != startedNote(nextChangeAt, movedTo)+"implement the next change" {
		t.Fatalf("sent %q at the end of the agent's turn, want the task behind what the start moved", sent.Message)
	}
}
