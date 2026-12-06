package supervise

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// adoptsWorkingCopy gives the daemon the role's App identity, so a take of a phase task adopts the
// working copy (adopts).
func adoptsWorkingCopy(d *Deps) { d.Identity = adoptingIdentity }

// movedTaskText is the text of an accepted take of nextChangeTask whose start moved the working
// copy to movedTo: what moved, in front of the task (Delivery.message).
func movedTaskText() string { return startedNote(nextChangeAt, movedTo) + "implement the next change" }

// takeMarkUnavailableLine is the message a take is refused under where the daemon's store could not
// read or write the issue's mark of its start at the branch (refusedAdoption). A take whose start
// or adoption the transport lost is charged nothing and waits as this one does, so the line is
// what tells the two apart.
const takeMarkUnavailableLine = "supervise: the daemon's store could not read or write the issue's mark of its start at the branch; " +
	"the take is refused and the task waits"

// A take of a task of a next change, written before the generation's start at the branch ran,
// starts the working copy at the moved branch as today's send does (startSend), with the
// machine's lock let go (prepareWorkingCopy): it reads the issue's mark of the generation's start
// first, starts the working copy where the mark does not stand, writes the mark next, and only then
// adopts the working copy, before the take is accepted. What the start answered stays with the
// delivery, written to the store, and the accepted take's text begins with what moved.
func TestATakeOfANextChangesTaskStartsTheWorkingCopyAtTheBranchFirst(t *testing.T) {
	t.Run("the start runs before the adoption, and the mark between them", func(t *testing.T) {
		type marking struct {
			issue      string
			generation uint64
			calls      []string
			stored     *Delivery
		}
		var reads [][]string
		var marks []marking
		var h *takeHarness
		h = readyForHold(t, queuedClaim(), adoptsWorkingCopy, func(d *Deps) {
			d.BranchStarted = func(context.Context, Claim, Delivery) (bool, error) {
				reads = append(reads, h.rt.Methods())
				return false, nil
			}
			d.MarkBranchStarted = func(_ context.Context, c Claim, task Delivery) error {
				marks = append(marks, marking{issue: c.Issue, generation: task.Generation, calls: h.rt.Methods(), stored: h.store.load(h.token).Pending})
				return nil
			}
		})
		h.rt.ScriptStartAtBranch(movedTo)
		h.deliver(nextChangeTask())

		text := h.mustTake()

		starts := h.wantCalls("StartAtBranch", 1)
		if got := starts[0]; got.StartAt != nextChangeAt || got.Locator.Claim != testToken || got.Locator.Incarnation != h.locator().Incarnation {
			t.Fatalf("the start was asked as %+v, want %+v at the claim's own process", got, nextChangeAt)
		}
		methods := h.rt.Methods()
		if start, adopt := slices.Index(methods, "StartAtBranch"), slices.Index(methods, "AdoptWorkingCopy"); adopt < 0 || start > adopt {
			t.Fatalf("the runtime was asked %v, want the start before the adoption", methods)
		}
		if len(reads) != 1 || slices.Contains(reads[0], "StartAtBranch") {
			t.Fatalf("the mark was read with the runtime asked %v, want once, before the start", reads)
		}
		if len(marks) != 1 {
			t.Fatalf("the mark was written %d times, want once by the take that ran the start", len(marks))
		}
		mark := marks[0]
		if mark.issue != "LEGION-209" || mark.generation != 6 {
			t.Fatalf("the mark was written for %s at generation %d, want the claim's issue LEGION-209 at the task's generation 6", mark.issue, mark.generation)
		}
		if n := len(mark.calls); n == 0 || mark.calls[n-1] != "StartAtBranch" || slices.Contains(mark.calls, "AdoptWorkingCopy") {
			t.Fatalf("the runtime had been asked %v when the mark was written, want the start last and no adoption yet", mark.calls)
		}
		if mark.stored == nil {
			t.Fatal("the store held no delivery of the task when the mark was written")
		}
		if mark.stored.taken() {
			t.Fatalf("the store held the take accepted at %v when the mark was written, want it untaken: the mark stands before the take is accepted", mark.stored.ConfirmedAt)
		}
		h.wantCalls("AdoptWorkingCopy", 1)
		if text != movedTaskText() {
			t.Fatalf("the take was answered %q, want the task behind what the start did", text)
		}
	})

	t.Run("the start's answer is kept, and the take's text begins with what moved", func(t *testing.T) {
		h := readyForHold(t, queuedClaim(), adoptsWorkingCopy)
		h.rt.ScriptStartAtBranch(movedTo)
		h.deliver(nextChangeTask())

		text := h.mustTake()

		if text != movedTaskText() {
			t.Fatalf("the take was answered %q, want the task behind what the start did", text)
		}
		if kept := h.pending().StartAt.Started; kept == nil || *kept != movedTo {
			t.Fatalf("the delivery keeps the start as %+v, want the shim's answer %+v", kept, movedTo)
		}
		stored := h.store.load(h.token).Pending
		if stored == nil || stored.StartAt.Started == nil || *stored.StartAt.Started != movedTo || stored.TakenText != movedTaskText() {
			t.Fatalf("the store holds the delivery as %+v, want the start's answer written with the accepted take's text", stored)
		}
	})

	// A daemon with no GitHub Apps adopts nothing (adopts), but the branch moved all the same, so
	// the take still starts the working copy before it is accepted.
	t.Run("a daemon that adopts nothing still starts", func(t *testing.T) {
		h := readyForHold(t, queuedClaim())
		h.rt.ScriptStartAtBranch(movedTo)
		h.deliver(nextChangeTask())

		text := h.mustTake()

		h.wantCalls("StartAtBranch", 1)
		h.wantCalls("AdoptWorkingCopy", 0)
		if text != movedTaskText() {
			t.Fatalf("the take was answered %q, want the task behind what the start did", text)
		}
	})

	// The issue's mark holds that the generation's start already ran (Deps.BranchStarted): another
	// task of the generation started the working copy, and a worker may have worked in it since, so
	// the take starts nothing, writes no mark, and its text carries no sentence of a start it did
	// not make.
	t.Run("a mark that stands starts nothing", func(t *testing.T) {
		var reads, marks int
		h := readyForHold(t, queuedClaim(), adoptsWorkingCopy, func(d *Deps) {
			d.BranchStarted = func(context.Context, Claim, Delivery) (bool, error) {
				reads++
				return true, nil
			}
			d.MarkBranchStarted = func(context.Context, Claim, Delivery) error {
				marks++
				return nil
			}
		})
		h.rt.ScriptStartAtBranch(movedTo)
		h.deliver(nextChangeTask())

		text := h.mustTake()

		h.wantCalls("StartAtBranch", 0)
		if reads != 1 || marks != 0 {
			t.Fatalf("the mark was read %d times and written %d times, want one read and no write by a take that started nothing", reads, marks)
		}
		h.wantCalls("AdoptWorkingCopy", 1)
		if text != "implement the next change" {
			t.Fatalf("the take was answered %q, want the task alone, with no sentence of a start this take did not make", text)
		}
	})
}

// A start a take ran is kept on the delivery, so the task's next take, after the first went back
// untaken, moves nothing again: it writes the issue's mark again before its adoption, as a send of
// a start that ran at an earlier send does (startSend), and its text still begins with what moved.
func TestATasksStartIsMadeOnceAcrossItsTakes(t *testing.T) {
	var markedIssues []string
	h := readyForHold(t, queuedClaim(), adoptsWorkingCopy, withWaits, func(d *Deps) {
		d.MarkBranchStarted = func(_ context.Context, c Claim, _ Delivery) error {
			markedIssues = append(markedIssues, c.Issue)
			return nil
		}
	})
	h.rt.ScriptStartAtBranch(movedTo)
	h.deliver(nextChangeTask())
	h.mustTake()
	h.wantCalls("StartAtBranch", 1)

	// No turn starts within the second bound, so the take goes back and the value is written
	// again under the same number (turnStartBoundOver).
	h.advance(turnStartBound)
	if p := h.pending(); p.taken() {
		t.Fatalf("the claim holds %+v after the second bound, want its take back", p)
	}

	text := h.mustTake()

	h.wantCalls("StartAtBranch", 1)
	if len(markedIssues) != 2 {
		t.Fatalf("the mark was written %d times, want once by each take: the second writes it again for the start the first ran", len(markedIssues))
	}
	for i, issue := range markedIssues {
		if issue != "LEGION-209" {
			t.Fatalf("mark %d was written for issue %q, want LEGION-209", i+1, issue)
		}
	}
	h.wantCalls("AdoptWorkingCopy", 2)
	if !strings.HasPrefix(text, startedNote(nextChangeAt, movedTo)) || !strings.HasSuffix(text, "implement the next change") {
		t.Fatalf("the second take was answered %q, want the task behind what the one start did", text)
	}
}

// A turn can begin while the take starts the working copy with the lock let go
// (prepareWorkingCopy). The take is then refused in-turn, but its start's answer must stay on the
// delivery (adoptedTooLate), so the next take neither starts again nor loses what moved.
func TestATakesStartIsKeptWhenItsClaimEntersATurn(t *testing.T) {
	for _, tt := range []struct {
		name     string
		readMark bool
	}{
		{"without the issue's mark", false},
		{"with the issue's mark", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var marked bool
			var h *takeHarness
			h = readyForHold(t, queuedClaim(), adoptsWorkingCopy, func(d *Deps) {
				if tt.readMark {
					d.BranchStarted = func(context.Context, Claim, Delivery) (bool, error) {
						return marked, nil
					}
				}
				d.MarkBranchStarted = func(context.Context, Claim, Delivery) error {
					if !marked {
						marked = true
						return h.m.Handle(h.ctx, StreamTurnStart{Claim: h.token})
					}
					return nil
				}
			})
			h.rt.ScriptStartAtBranch(movedTo)
			h.deliver(nextChangeTask())

			h.wantRefused(HoldInTurn)

			stored := h.store.load(h.token).Pending
			if stored == nil || stored.StartAt.Started == nil || *stored.StartAt.Started != movedTo {
				t.Errorf("the store holds the delivery as %+v, want the refused take's start answer %+v kept", stored, movedTo)
			}
			h.mustQuiet(StreamTurnEnd{Claim: h.token})
			text := h.mustTake()

			h.wantCalls("StartAtBranch", 1)
			if text != movedTaskText() {
				t.Fatalf("the next take was answered %q, want the task behind what the refused take's start did", text)
			}
		})
	}
}

// A start the shim refused refuses the take, charged nothing: what it waits for is a person's or
// the owning architect's act on the branch, a bookmark in conflict above all. The owning architect
// is told once, with the shim's words (Deps.StartAtRefused), whatever number of takes the start
// refuses, and the failure is recorded on the delivery as a failed adoption is. Each take after a
// written value tries the start again, and once it goes through, the take is accepted behind what
// moved.
func TestARefusedStartRefusesTheTakeAndTellsTheArchitectOnce(t *testing.T) {
	type told struct {
		delivery, reason string
	}
	var tellings []told
	h := readyForHold(t, queuedClaim(), adoptsWorkingCopy, func(d *Deps) {
		d.StartAtRefused = func(_ context.Context, _ Claim, task Delivery, reason string) error {
			tellings = append(tellings, told{task.ID, reason})
			return nil
		}
	})
	const conflict = "Bookmark legion/LEGION-209 is conflicted. The working copy did not move."
	h.rt.FailStartAtBranch(startRefusal(conflict))
	h.deliver(nextChangeTask())

	for refusal := 1; refusal <= 2; refusal++ {
		if refusal > 1 {
			h.observe(runtime.Alive)
		}
		if answer := h.take(); answer.Outcome != TakeOutcomeRefused || answer.Hold != HoldAdoption {
			t.Fatalf("take %d = %+v, want refused by %q", refusal, answer, HoldAdoption)
		}
		h.wantCalls("StartAtBranch", refusal)
		h.wantCalls("AdoptWorkingCopy", 0)
		h.wantBudgets(Budgets{})
		h.wantCharges()
		if len(tellings) != 1 || tellings[0].delivery != h.pending().ID || !strings.Contains(tellings[0].reason, conflict) {
			t.Fatalf("told %+v after refusal %d, want the owning architect told once, of this task, with the shim's words", tellings, refusal)
		}
		stored := h.store.load(h.token).Pending
		if stored == nil || !stored.StartAt.Told || stored.StartAt.Started != nil || stored.taken() ||
			stored.SendFailures != refusal || !strings.Contains(stored.LastSendError, conflict) {
			t.Fatalf("the store holds the delivery as %+v after refusal %d, want it untaken, told, with no start and %d failures carrying the shim's words",
				stored, refusal, refusal)
		}
	}

	h.rt.FailStartAtBranch(nil)
	h.rt.ScriptStartAtBranch(movedTo)
	h.observe(runtime.Alive)
	text := h.mustTake()

	h.wantCalls("StartAtBranch", 3)
	h.wantCalls("AdoptWorkingCopy", 1)
	if text != movedTaskText() {
		t.Fatalf("the take was answered %q, want the task behind what the start did once it went through", text)
	}
	if len(tellings) != 1 {
		t.Fatalf("told %+v, want the one telling of the refusal", tellings)
	}
}

// A mark of the start the store did not take refuses the take, charged nothing, and adopts
// nothing, so no worker begins the task's turn before the mark stands. The start's answer is kept
// all the same, since the working copy moved, so the task's next take moves nothing again, writes
// the mark again, and its text begins with what moved. The refusal is logged as the store's
// failure (takeMarkUnavailableLine), not as the transport's loss.
func TestAMarkTheStoreDidNotTakeRefusesTheTake(t *testing.T) {
	for _, tt := range []struct {
		name      string
		adoptions int
	}{
		{"with working copy adoption", 1},
		{"without working copy adoption", 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			failing := true
			var markedIssues []string
			h := readyForHold(t, queuedClaim(), func(d *Deps) {
				if tt.adoptions != 0 {
					adoptsWorkingCopy(d)
				}
				d.BranchStarted = func(context.Context, Claim, Delivery) (bool, error) { return false, nil }
				d.MarkBranchStarted = func(_ context.Context, c Claim, _ Delivery) error {
					markedIssues = append(markedIssues, c.Issue)
					if failing {
						return errBoom
					}
					return nil
				}
			})
			h.rt.ScriptStartAtBranch(movedTo)
			h.deliver(nextChangeTask())

			if answer := h.take(); answer.Outcome != TakeOutcomeRefused || answer.Hold != HoldAdoption {
				t.Fatalf("take = %+v, want refused by %q", answer, HoldAdoption)
			}
			h.wantCalls("StartAtBranch", 1)
			h.wantCalls("AdoptWorkingCopy", 0)
			h.wantBudgets(Budgets{})
			if lines := h.logs.lines("level=WARN", `msg="`+takeMarkUnavailableLine+`"`, errBoom.Error()); len(lines) != 1 {
				t.Fatalf("logged %v, want one warning that the store could not read or write the mark, carrying %q; the warnings logged:\n%s",
					lines, errBoom, strings.Join(h.logs.lines("level=WARN"), "\n"))
			}
			if stored := h.store.load(h.token).Pending; stored == nil || stored.StartAt.Started == nil || *stored.StartAt.Started != movedTo || stored.taken() {
				t.Fatalf("the store holds the delivery as %+v, want it untaken with the start's answer written", stored)
			}

			failing = false
			h.observe(runtime.Alive)
			text := h.mustTake()

			h.wantCalls("StartAtBranch", 1)
			if len(markedIssues) != 2 {
				t.Fatalf("the mark was written %d times, want once by each take", len(markedIssues))
			}
			for i, issue := range markedIssues {
				if issue != "LEGION-209" {
					t.Fatalf("mark %d was written for issue %q, want LEGION-209", i+1, issue)
				}
			}
			h.wantCalls("AdoptWorkingCopy", tt.adoptions)
			if text != movedTaskText() {
				t.Fatalf("the take was answered %q, want the task behind what the one start did", text)
			}
		})
	}
}

// A take cannot start the working copy blind when the store fails to read the issue's mark
// (prepareWorkingCopy): a worker may already have worked on a start another task made. The take
// waits uncharged, and its warning names the store's failure (takeMarkUnavailableLine).
func TestAMarkTheStoreCouldNotReadRefusesTheTake(t *testing.T) {
	h := readyForHold(t, queuedClaim(), adoptsWorkingCopy, func(d *Deps) {
		d.BranchStarted = func(context.Context, Claim, Delivery) (bool, error) { return false, errBoom }
	})
	h.rt.ScriptStartAtBranch(movedTo)
	h.deliver(nextChangeTask())

	h.wantRefused(HoldAdoption)

	h.wantCalls("StartAtBranch", 0)
	h.wantCalls("AdoptWorkingCopy", 0)
	h.wantBudgets(Budgets{})
	h.wantCharges()
	if lines := h.logs.lines("level=WARN", `msg="`+takeMarkUnavailableLine+`"`, errBoom.Error()); len(lines) != 1 {
		t.Fatalf("logged %v, want one warning that the store could not read or write the mark, carrying %q; the warnings logged:\n%s",
			lines, errBoom, strings.Join(h.logs.lines("level=WARN"), "\n"))
	}
}
