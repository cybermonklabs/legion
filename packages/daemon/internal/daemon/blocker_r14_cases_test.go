package daemon

import (
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
)

// TestR14Cases runs one subtest per row of the blocker-merge case table.
func TestR14Cases(t *testing.T) {
	t.Parallel()
	for _, row := range r14Rows() {
		t.Run(row.id, func(t *testing.T) {
			t.Parallel()
			row.run(t)
		})
	}
}

type r14Row struct {
	id  string
	run func(t *testing.T)
}

type r14Kind string

const (
	r14Own   r14Kind = "own"
	r14Other r14Kind = "other"
	r14Run   r14Kind = "run"
)

const (
	r14Project = "CAPTURE"
	r14S       = "CAPTURE-50"
	r14S2      = "CAPTURE-51"
	r14W2      = "CAPTURE-60"
	r14C       = "CAPTURE-9"
	r14Slots   = 8
)

// r14Blocker is the blocker key of each kind: own (this project, not run), other, run.
func r14Blocker(kind r14Kind) string {
	switch kind {
	case r14Other:
		return "OTHER-7"
	case r14Run:
		return "CAPTURE-8"
	default:
		return "CAPTURE-7"
	}
}

func eachKind(t *testing.T, kinds []r14Kind, body func(t *testing.T, kind r14Kind)) {
	t.Helper()
	for _, kind := range kinds {
		t.Run(string(kind), func(t *testing.T) {
			t.Parallel()
			body(t, kind)
		})
	}
}

func r14Rows() []r14Row {
	return []r14Row{
		// Before the start: W waits on B.
		{"r1", func(t *testing.T) {
			eachKind(t, []r14Kind{r14Own, r14Other, r14Run}, func(t *testing.T, kind r14Kind) {
				r := newR14Rig(t)
				b := r.blocker(r14Blocker(kind), kind)
				r.waiter(r14S, b)
				r.tick()
				r.wantWaits(r14S, b)
			})
		}},
		{"r2", func(t *testing.T) {
			eachKind(t, []r14Kind{r14Own, r14Other, r14Run}, func(t *testing.T, kind r14Kind) {
				r := newR14Rig(t)
				b := r.blocker(r14Blocker(kind), kind)
				r.attribute(b, 4, true)
				r.openPull(4)
				r.waiter(r14S, b)
				r.tick()
				r.wantWaits(r14S, b)
			})
		}},
		{"r3a", func(t *testing.T) {
			r := newR14Rig(t)
			b := r.blocker(r14Blocker(r14Run), r14Run)
			r.waiter(r14S, b)
			r.attribute(b, 4, true)
			r.openPull(4)
			r.tick()
			r.wantWaits(r14S, b)
			r.mergePull(4, r.defaultBranch(4))
			r.wantSlotted(r14S, "at the merge event of the pull request of the blocker the daemon runs")
		}},
		{"r3b", func(t *testing.T) { r14MergeStartsAtTheNextTurn(t, r14Own) }},
		{"r3c", func(t *testing.T) { r14MergeStartsAtTheNextTurn(t, r14Other) }},
		{"r4", func(t *testing.T) {
			eachKind(t, []r14Kind{r14Own, r14Run}, func(t *testing.T, kind r14Kind) {
				r := newR14Rig(t)
				b := r.blocker(r14Blocker(kind), kind)
				r.waiter(r14S, b)
				r.attribute(b, 4, true)
				r.openPull(4)
				r.tick()
				r.mergePull(4, "legion/CAPTURE-77")
				r.tick()
				r.wantWaits(r14S, b)
				r.status(b, "done")
				r.wantSlotted(r14S, "once the blocker is done")
			})
		}},
		{"r5", func(t *testing.T) {
			r := newR14Rig(t)
			b := r.blocker(r14Blocker(r14Own), r14Own)
			r.waiter(r14S, b)
			r.attribute(b, 4, true)
			r.openPull(4)
			r.tick()
			r.closePull(4)
			r.tick()
			r.wantWaits(r14S, b)
			r.status(b, "done")
			r.wantSlotted(r14S, "once the blocker is done")
		}},
		{"r6", func(t *testing.T) {
			r := newR14Rig(t)
			b := r14TwoPulls(r)
			r.wantWaits(r14S, b)
		}},
		{"r6b", func(t *testing.T) {
			r := newR14Rig(t)
			b := r14TwoPulls(r)
			r.wantWaits(r14S, b)
			r.closePull(5)
			r.tick()
			r.wantSlotted(r14S, "at the turn after the second pull request closed unmerged")
		}},
		{"r7", func(t *testing.T) {
			r := newR14Rig(t)
			b := r.blocker(r14Blocker(r14Own), r14Own)
			r.attribute(b, 4, true)
			r.openPull(4)
			r.mergePull(4, r.defaultBranch(4))
			r.failPull(4, http.StatusNotFound)
			r.waiter(r14S, b)
			r.tick()
			r.wantWaits(r14S, b)
		}},
		{"r8", func(t *testing.T) {
			r := newR14Rig(t)
			b := r.blocker(r14Blocker(r14Own), r14Own)
			r.servesNoPulls(b)
			r.waiter(r14S, b)
			r.tick()
			r.wantWaits(r14S, b)
			r.status(b, "done")
			r.wantSlotted(r14S, "once the blocker is done")
		}},
		{"r8b", func(t *testing.T) {
			r := newR14Rig(t)
			b := r.blocker(r14Blocker(r14Own), r14Own)
			r.attribute(b, 4, true)
			r.openPull(4)
			r.attribute(b, 5, true)
			r.openPull(5)
			r.failPull(5, http.StatusNotFound)
			r.waiter(r14S, b)
			r.tick()
			r.wantWaits(r14S, b)
			r.status(b, "done")
			r.wantSlotted(r14S, "once the blocker is done, one pull request open and one unreadable")
		}},
		{"r9", func(t *testing.T) {
			eachKind(t, []r14Kind{r14Own, r14Run}, func(t *testing.T, kind r14Kind) {
				r := newR14Rig(t)
				b := r.blocker(r14Blocker(kind), kind)
				r.attribute(b, 4, true)
				r.openPull(4)
				r.mergePull(4, r.defaultBranch(4))
				r.status(b, "done")
				r.reopen(b)
				r.waiter(r14S, b)
				r.tick()
				r.wantWaits(r14S, b)
			})
		}},
		{"r10", func(t *testing.T) {
			r := newR14Rig(t)
			b := r.blocker(r14Blocker(r14Own), r14Own)
			r.attribute(b, 4, true)
			r.openPull(4)
			r.mergePull(4, r.defaultBranch(4))
			r.attribute(b, 5, true)
			r.openPull(5)
			r.waiter(r14S, b)
			r.tick()
			r.wantWaits(r14S, b)
		}},
		{"r11", func(t *testing.T) {
			r := newR14Rig(t)
			b := r.blocker(r14Blocker(r14Run), r14Run)
			c := r.blocker(r14C, r14Own)
			r.waiter(r14S, b, c)
			r.attribute(b, 4, true)
			r.openPull(4)
			r.tick()
			r.mergePull(4, r.defaultBranch(4))
			r.status(b, "done")
			r.wantWaits(r14S, c)
			// The daemon is down: neither event reaches it.
			r.prepare(b, r.reopenStatus(b))
			r.prepare(c, "done")
			r.restart()
			r.wantWaits(r14S, b)
		}},
		{"r12", func(t *testing.T) {
			r := newR14Rig(t)
			b := r.blocker(r14Blocker(r14Own), r14Own)
			r.waiter(r14S, b)
			r.attribute(b, 4, true)
			r.openPull(4)
			r.tick()
			r.mergePull(4, r.defaultBranch(4))
			// Neither event reaches the daemon before the next turn.
			r.prepare(b, "done")
			r.prepare(b, r.reopenStatus(b))
			r.tick()
			r.wantWaits(r14S, b)
		}},
		{"r13", func(t *testing.T) {
			r := newR14Rig(t)
			b := r.blocker(r14Blocker(r14Own), r14Own)
			r.waiter(r14S, b)
			r.wantWaits(r14S, b)
			r.status(b, "done")
			r.wantSlotted(r14S, "once the blocker is done")
		}},
		{"r28", func(t *testing.T) {
			r := newR14Rig(t)
			b := r.blocker(r14Blocker(r14Run), r14Run)
			r.waiter(r14S, b)
			r.attribute(b, 4, true)
			r.openPull(4)
			r.tick()
			r.comment(b)
			r.tick()
			r.wantWaits(r14S, b)
			r.mergePull(4, r.defaultBranch(4))
			r.wantSlotted(r14S, "at the merge event, though a comment raised the blocker's sequence past its track's before the turn read it")
		}},

		// After the start: S holds a slot.
		{"r14", func(t *testing.T) {
			start := func(t *testing.T) (*r14Rig, string) {
				r := newR14Rig(t)
				b := r.blocker(r14Blocker(r14Own), r14Own)
				r.attribute(b, 4, true)
				r.openPull(4)
				r.waiter(r14S, b)
				r.mergePull(4, r.defaultBranch(4))
				r.tick()
				r.wantSlotted(r14S, "started past the merged blocker")
				return r, b
			}
			t.Run("new-pull-request", func(t *testing.T) {
				t.Parallel()
				r, b := start(t)
				// W2 waits on B and on the open C, so each turn reads B.
				c := r.blocker(r14C, r14Own)
				r.waiter(r14W2, b, c)
				r.attribute(b, 5, true)
				r.openPull(5)
				r.tick()
				r.wantWaits(r14W2, b, c)
				r.wantSlotted(r14S, "after the turn that read the accepted blocker's new pull request open")
			})
			t.Run("reopened", func(t *testing.T) {
				t.Parallel()
				r, b := start(t)
				r.status(b, "done")
				r.reopen(b)
				r.wantSlotted(r14S, "at the accepted blocker's reopen")
				r.tick()
				r.wantSlotted(r14S, "after the turn that read the accepted blocker reopened")
			})
		}},
		{"r15a", func(t *testing.T) { r14ReadAtDoneBeforeTheStart(t, r14Own) }},
		{"r15b", func(t *testing.T) {
			r := newR14Rig(t)
			b := r.blocker(r14Blocker(r14Run), r14Run)
			c := r.blocker(r14C, r14Own)
			r.waiter(r14S, b, c)
			r.attribute(b, 4, true)
			r.openPull(4)
			r.tick()
			r.mergePull(4, r.defaultBranch(4))
			r.status(b, "done")
			r.wantWaits(r14S, c)
			r.status(c, "done")
			r.wantSlotted(r14S, "started past the merged, done blocker whose track is known")
			r.reopen(b)
			r.wantSlotted(r14S, "at the blocker's reopen")
			r.tick()
			r.wantSlotted(r14S, "after the turn")
		}},
		{"r15c", func(t *testing.T) { r14ReadAtDoneBeforeTheStart(t, r14Other) }},
		{"r16a", func(t *testing.T) {
			r := newR14Rig(t)
			b := r14ReadOpenThenDone(r, r14Own)
			r.tick()
			r.reopen(b)
			r.wantSlotted(r14S, "at the reopen of the blocker that merged and closed inside one interval")
			r.tick()
			r.wantSlotted(r14S, "after the turn that saw the reopen")
		}},
		{"r16b", func(t *testing.T) {
			r := newR14Rig(t)
			b := r14ReadOpenThenDone(r, r14Own)
			r.reopen(b)
			r.wantSlotted(r14S, "at the reopen before any turn read the merge")
			r.tick()
			r.wantSlotted(r14S, "after the turn")
		}},
		{"r16c", func(t *testing.T) {
			r := newR14Rig(t)
			b := r14ReadOpenThenDone(r, r14Other)
			r.tick()
			r.reopen(b)
			r.tick()
			r.wantSlotted(r14S, "after the turn that saw the reopen of the blocker of another project")
		}},
		{"r16d", func(t *testing.T) {
			r := newR14Rig(t)
			b := r14ReadOpenThenDone(r, r14Other)
			r.reopen(b)
			r.tick()
			r.wantSlotted(r14S, "after the turn that first saw the reopen")
		}},
		{"r16e", func(t *testing.T) {
			r := newR14Rig(t)
			b := r14MergedDoneUnread(r)
			r.reopen(b)
			r.wantSlotted(r14S, "at the reopen event, before any turn")
			r.tick()
			r.wantSlotted(r14S, "after the turn")
		}},
		{"r16f", func(t *testing.T) {
			r := newR14Rig(t)
			b := r14MergedDoneUnread(r)
			r.tick()
			r.reopen(b)
			r.wantSlotted(r14S, "at the reopen event after a turn read the track")
			r.tick()
			r.wantSlotted(r14S, "after the next turn")
		}},
		{"r17a", func(t *testing.T) { r14UnmergedReopenGivesBack(t, r14Own) }},
		{"r17b", func(t *testing.T) { r14UnmergedReopenGivesBack(t, r14Other) }},
		{"r17c", func(t *testing.T) { r14UnmergedReopenGivesBack(t, r14Run) }},
		{"r18", func(t *testing.T) {
			r := newR14Rig(t)
			b := r.blocker(r14Blocker(r14Own), r14Own)
			r.servesNoPulls(b)
			r.waiter(r14S, b)
			r.status(b, "done")
			r.wantSlotted(r14S, "started past the done blocker")
			r.reopen(b)
			r.wantGivenBack(r14S, "at the reopen of a blocker Dispatch serves no pull requests of")
			if cuts := r.cutsOn(b); len(cuts) != 0 {
				t.Fatalf("the cuts on %s are %+v at its reopen, want none: the read at the reopen decided them", b, cuts)
			}
			r.tick()
			r.wantGivenBack(r14S, "after the turn")
		}},
		{"r19", func(t *testing.T) {
			r := newR14Rig(t)
			b := r14LinkedPastDone(r, true, true)
			r.reopen(b)
			r.tick()
			r.wantSlotted(r14S, "after the reopen of the merged blocker a link added while it was done")
		}},
		{"r19b", func(t *testing.T) {
			r := newR14Rig(t)
			b := r14LinkedPastDone(r, true, false)
			r.reopen(b)
			r.tick()
			r.wantSlotted(r14S, "after the reopen of the merged blocker whose merge no turn read before")
		}},
		{"r20", func(t *testing.T) {
			r := newR14Rig(t)
			b := r14LinkedPastDone(r, false, false)
			r.reopen(b)
			r.tick()
			r.wantGivenBack(r14S, "within one turn of the reopen of a blocker that never merged")
		}},
		{"r21", func(t *testing.T) {
			for _, arm := range []string{"online", "down"} {
				t.Run(arm, func(t *testing.T) {
					t.Parallel()
					r := newR14Rig(t)
					b := r.blocker(r14Blocker(r14Own), r14Own)
					r.waiter(r14S)
					r.toAccepting(r14S, 10)
					r.waiter(r14W2, b)
					r.attribute(b, 4, true)
					r.openPull(4)
					r.link(r14S, b)
					r.wantSlotted(r14S, "in accepting with a live binding, linked to the open blocker")
					r.mergePull(4, r.defaultBranch(4))
					r.tick()
					if arm == "online" {
						r.status(b, "done")
						r.reopen(b)
					} else {
						// The daemon is down: neither event reaches it.
						r.prepare(b, "done")
						r.prepare(b, r.reopenStatus(b))
						r.restart()
					}
					r.sendBack(r14S)
					r.wantSlotted(r14S, "back in implementing after the reopen of the blocker whose merge it saw while it ran")
				})
			}
		}},
		{"r22", func(t *testing.T) {
			r := newR14Rig(t)
			b := r.blocker(r14Blocker(r14Own), r14Own)
			c := r.blocker(r14C, r14Own)
			r.attribute(b, 4, true)
			r.openPull(4)
			r.waiter(r14S, b)
			r.mergePull(4, r.defaultBranch(4))
			r.tick()
			r.wantSlotted(r14S, "started past the merged blocker")
			r.link(r14S, c)
			r.wantGivenBack(r14S, "for the wait on the issue it was linked to")
			r.status(b, "done")
			r.reopen(b)
			r.status(c, "done")
			r.wantSlotted(r14S, "once its other blocker is done")
			if waits := r.waitsOn(r14S); slices.Contains(waits, b) {
				t.Fatalf("%s waits on %v, want nothing from %s, whose merge it accepted", r14S, waits, b)
			}
			r.tick()
			r.wantSlotted(r14S, "after the turn")
		}},
		{"r23", func(t *testing.T) {
			for _, merged := range []bool{true, false} {
				t.Run(map[bool]string{true: "merged", false: "unmerged"}[merged], func(t *testing.T) {
					t.Parallel()
					r := newR14Rig(t)
					b := r.blocker(r14Blocker(r14Own), r14Own)
					c := r.blocker(r14C, r14Own)
					r.attribute(b, 4, true)
					r.openPull(4)
					r.waiter(r14S, b)
					if merged {
						r.mergePull(4, r.defaultBranch(4))
					} else {
						r.closePull(4)
					}
					r.status(b, "done")
					r.wantSlotted(r14S, "started past the done blocker")
					r.link(r14S, c)
					r.wantGivenBack(r14S, "for the wait on the issue it was linked to")
					r.reopen(b)
					r.status(c, "done")
					if merged {
						r.wantSlotted(r14S, "once its other blocker is done: the reopened blocker had merged while it stood past it")
						r.tick()
						r.wantSlotted(r14S, "after the turn, with no flap")
						return
					}
					r.wantWaits(r14S, b)
					r.tick()
					r.wantWaits(r14S, b)
				})
			}
		}},
		{"r24", func(t *testing.T) {
			r := newR14Rig(t)
			b := r.blocker(r14Blocker(r14Own), r14Own)
			r.attribute(b, 4, true)
			r.openPull(4)
			r.waiter(r14S, b)
			r.mergePull(4, r.defaultBranch(4))
			r.tick()
			r.wantSlotted(r14S, "started past the merged blocker")
			r.status(b, "done")
			r.reopen(b)
			r.wantSlotted(r14S, "at the reopen of the blocker its generation accepted")
			// A person closes S, confirms by backlog that its work never merged, and opens it again: its next run is a new generation.
			r.status(r14S, "done")
			r.status(r14S, "backlog")
			r.status(r14S, "todo")
			r.wantWaits(r14S, b)
			r.tick()
			r.wantWaits(r14S, b)
		}},
		{"r25", func(t *testing.T) {
			r := newR14Rig(t)
			b := r.blocker(r14Blocker(r14Other), r14Other)
			r.attribute(b, 4, true)
			r.openPull(4)
			r.mergePull(4, r.defaultBranch(4))
			r.status(b, "done")
			r.waiter(r14S, b)
			r.tick()
			r.wantSlotted(r14S, "started past the done blocker of another project")
			r.tick()
			pulls, history, issues := r.pullReads(4), r.historyReads(b), r.issueReads(b)
			r.tick()
			r.tick()
			if again := r.pullReads(4); again != pulls {
				t.Fatalf("two more turns read %s's pull request %d more times, want none once the started issue accepted its merge", b, again-pulls)
			}
			if again := r.historyReads(b); again != history {
				t.Fatalf("two more turns read %s's event log %d more times, want none once the started issue accepted its merge", b, again-history)
			}
			if again := r.issueReads(b); again != issues {
				t.Fatalf("two more turns read %s %d more times, want none once the started issue accepted its merge", b, again-issues)
			}
			r.reopen(b)
			r.tick()
			r.wantSlotted(r14S, "after the reopen of the blocker whose merge it accepted")
		}},
		{"r25b", func(t *testing.T) {
			r := newR14Rig(t)
			b := r.blocker(r14Blocker(r14Other), r14Other)
			r.status(b, "done")
			r.waiter(r14S, b)
			r.tick()
			r.wantSlotted(r14S, "started past the done blocker of another project")
			r.reopen(b)
			r.tick()
			r.wantGivenBack(r14S, "within one turn of the reopen of a blocker that never merged")
		}},
		{"r26", func(t *testing.T) {
			r := newR14Rig(t)
			b := r14StartedPastDone(r, r14Own, "merged")
			r.timeoutPull(4)
			r.reopen(b)
			r.wantGivenBack(r14S, "at the reopen whose read GitHub did not answer")
			r.healPull(4)
			r.tick()
			r.wantSlotted(r14S, "at the pass after the turn whose read proved the merge")
		}},
		{"r27", func(t *testing.T) {
			for _, arm := range []string{"not-found", "not-installed"} {
				t.Run(arm, func(t *testing.T) {
					t.Parallel()
					r := newR14Rig(t)
					b := r14StartedPastDone(r, r14Own, "merged")
					if arm == "not-found" {
						r.failPull(4, http.StatusNotFound)
					} else {
						r.notInstalled("other")
					}
					pulls, history := r.pullReads(4), r.historyReads(b)
					r.tick()
					r.tick()
					r.tick()
					if read := r.pullReads(4) - pulls; read > 1 {
						t.Fatalf("three turns read %s's pull request %d times while it stayed done at one sequence, want at most one", b, read)
					}
					if read := r.historyReads(b) - history; read != 0 {
						t.Fatalf("three turns read %s's event log %d times while it stayed done, want none", b, read)
					}
				})
			}
		}},
		{"r29", func(t *testing.T) {
			r := newR14Rig(t)
			b := r14StartedPastDone(r, r14Own, "open")
			r.mergePull(4, r.defaultBranch(4))
			r.reopen(b)
			r.wantSlotted(r14S, "at the reopen: the pull request open at its start merged before it")
			r.tick()
			r.wantSlotted(r14S, "after the turn")
		}},
		{"r30", func(t *testing.T) {
			r := newR14Rig(t)
			b := r.blocker(r14Blocker(r14Own), r14Own)
			r.attribute(b, 4, true)
			r.openPull(4)
			r.mergePull(4, r.defaultBranch(4))
			r.status(b, "done")
			r.waiter(r14S, b)
			r.wantSlotted(r14S, "started past the merged, done blocker")
			r.attribute(b, 5, true)
			r.openPull(5)
			r.reopen(b)
			r.wantSlotted(r14S, "at the reopen: a pull request attributed after its start is a later pull request")
			r.tick()
			r.wantSlotted(r14S, "after the turn")
		}},
		{"r31", func(t *testing.T) {
			r := newR14Rig(t)
			b := r14StartedPastDone(r, r14Own, "open")
			r.reopen(b)
			r.tick()
			r.wantGivenBack(r14S, "after the reopen of a blocker whose pull request stayed open")
		}},
		{"r32", func(t *testing.T) {
			r := newR14Rig(t)
			b := r14StartedPastDone(r, r14Own, "open")
			r.mergePull(4, r.defaultBranch(4))
			r.waiter(r14S2, b)
			r.wantSlotted(r14S2, "started past the done blocker after its merge")
			r.reopen(b)
			r.wantSlotted(r14S, "at the reopen: its pull request merged after its start")
			r.wantSlotted(r14S2, "at the reopen")
			r.tick()
			r.wantSlotted(r14S, "after the turn")
			r.wantSlotted(r14S2, "after the turn")
		}},
		{"r33", func(t *testing.T) {
			r := newR14Rig(t)
			b := r.blocker(r14Blocker(r14Own), r14Own)
			r.attribute(b, 4, true)
			r.openPull(4)
			r.mergePull(4, r.defaultBranch(4))
			r.status(b, "done")
			r.reopen(b)
			r.status(b, "done")
			r.waiter(r14S, b)
			r.wantSlotted(r14S, "started past the blocker done again with no new merge")
			r.reopen(b)
			r.tick()
			r.wantGivenBack(r14S, "after the second reopen: its only merge came before the last reopen before its start")
		}},
		{"r34", func(t *testing.T) {
			t.Run("read", func(t *testing.T) {
				t.Parallel()
				r := newR14Rig(t)
				b := r14StartedPastDone(r, r14Own, "merged")
				r.prepare(b, r.reopenStatus(b))
				r.restart()
				r.wantSlotted(r14S, "at the boot that saw the blocker reopened while the daemon was down")
				r.tick()
				r.wantSlotted(r14S, "after the first turn")
			})
			t.Run("cut-off", func(t *testing.T) {
				t.Parallel()
				r := newR14Rig(t)
				b := r14StartedPastDone(r, r14Own, "merged")
				r.timeoutPull(4)
				r.prepare(b, r.reopenStatus(b))
				r.restart()
				r.wantGivenBack(r14S, "at the boot whose read GitHub did not answer")
				r.healPull(4)
				r.tick()
				r.wantSlotted(r14S, "after the first turn's read proved the merge")
			})
		}},
		{"r35", func(t *testing.T) {
			r := newR14Rig(t)
			b := r14StartedPastDone(r, r14Own, "closed")
			r.prepare(b, r.reopenStatus(b))
			r.restart()
			r.wantGivenBack(r14S, "at the boot that saw the never-merged blocker reopened")
			r.tick()
			r.wantGivenBack(r14S, "after the first turn")
		}},
		{"r36", func(t *testing.T) {
			r := newR14Rig(t)
			b := r.blocker(r14Blocker(r14Own), r14Own)
			r.attribute(b, 4, true)
			r.openPull(4)
			r.waiter(r14S, b)
			r.mergePull(4, r.defaultBranch(4))
			r.tick()
			r.wantSlotted(r14S, "started past the merged blocker")
			r.status(b, "done")
			r.prepare(b, r.reopenStatus(b))
			r.restart()
			r.wantSlotted(r14S, "at the boot that saw the accepted blocker reopened")
			r.tick()
			r.wantSlotted(r14S, "after the first turn")
		}},
		{"r37", func(t *testing.T) {
			r := newR14Rig(t)
			b := r.blocker(r14Blocker(r14Own), r14Own)
			r.attribute(b, 4, true)
			r.openPull(4)
			r.waiter(r14S, b)
			r.mergePull(4, r.defaultBranch(4))
			r.tick()
			r.wantSlotted(r14S, "started past the merged blocker")
			r.unlink(r14S, b)
			r.tick()
			r.link(r14S, b)
			r.status(b, "done")
			r.reopen(b)
			r.wantSlotted(r14S, "at the reopen of the blocker linked again in the same generation")
			r.tick()
			r.wantSlotted(r14S, "after the turn")
		}},
		{"r38", func(t *testing.T) {
			r := newR14Rig(t)
			b := r14StartedPastDone(r, r14Own, "open")
			r.together(func() {
				r.mergePull(4, r.defaultBranch(4))
				r.reopen(b)
			})
			r.wantGivenBack(r14S, "at the reopen made at the second of the merge: a merge at the reopen's second is not before it, so the window does not hold it")
			r.tick()
			r.wantSlotted(r14S, "after the turn: the merge at the reopen's second is work merged after the reopen, so the blocker is finished")
		}},
		{"r38b", func(t *testing.T) {
			for _, arm := range []string{"done-at-the-merge", "second-pull-request"} {
				t.Run(arm, func(t *testing.T) {
					t.Parallel()
					r := newR14Rig(t)
					b := r.blocker(r14Blocker(r14Own), r14Own)
					r.waiter(r14S, b)
					r.attribute(b, 4, true)
					r.openPull(4)
					if arm == "done-at-the-merge" {
						r.together(func() {
							r.status(b, "done")
							r.wantSlotted(r14S, "started past the done blocker")
							r.mergePull(4, r.defaultBranch(4))
							r.reopen(b)
						})
					} else {
						r.attribute(b, 5, true)
						r.openPull(5)
						r.mergePull(4, r.defaultBranch(4))
						r.status(b, "done")
						r.wantSlotted(r14S, "started past the done blocker")
						r.together(func() {
							r.mergePull(5, r.defaultBranch(5))
							r.reopen(b)
						})
					}
					r.wantGivenBack(r14S, "at the reopen made at the second of the last merge: a merge at the reopen's second is not before it, so the window does not hold it")
					r.tick()
					r.wantSlotted(r14S, "after the turn: the merge at the reopen's second is work merged after the reopen, so the blocker is finished")
				})
			}
		}},
		{"r39", func(t *testing.T) {
			for _, arm := range []string{"not-found", "not-installed"} {
				t.Run(arm, func(t *testing.T) {
					t.Parallel()
					r := newR14Rig(t)
					b := r14StartedPastDone(r, r14Own, "merged")
					if arm == "not-found" {
						r.failPull(4, http.StatusNotFound)
					} else {
						r.notInstalled("other")
					}
					r.reopen(b)
					r.wantGivenBack(r14S, "at the reopen whose read GitHub answered about the pull request")
					history := r.historyReads(b)
					r.tick()
					r.wantGivenBack(r14S, "after the turn")
					if again := r.historyReads(b); again != history {
						t.Fatalf("the turn after the reopen read %s's event log %d more times, want none: the read at the reopen decided", b, again-history)
					}
				})
			}
		}},
		{"r40", func(t *testing.T) {
			r := newR14Rig(t)
			b := r14StartedPastDone(r, r14Run, "merged")
			reopened := r.prepare(b, r.reopenStatus(b))
			r.apply(reopened)
			r.wantSlotted(r14S, "at the reopen event")
			r.redeliver(reopened)
			r.wantSlotted(r14S, "after the reopen event is delivered again")
			r.tick()
			r.wantSlotted(r14S, "after the turn")
		}},
		{"r41", func(t *testing.T) {
			r := newR14Rig(t)
			b := r14StartedPastDone(r, r14Own, "closed")
			r.timeoutPull(4)
			r.reopen(b)
			r.wantGivenBack(r14S, "at the reopen whose read GitHub did not answer")
			r.healPull(4)
			r.tick()
			r.wantGivenBack(r14S, "after the turn whose read found no merge")
		}},
		{"r48", func(t *testing.T) {
			t.Run("covered", func(t *testing.T) {
				t.Parallel()
				r := newR14Rig(t)
				b := r14StartedPastDone(r, r14Own, "merged")
				reopened := r.prepare(b, r.reopenStatus(b))
				r.waiter(r14S2, b)
				r.wantSlotted(r14S2, "started past the done blocker between the reopen's preparation and its apply")
				r.apply(reopened)
				r.wantSlotted(r14S, "at the reopen's apply")
				r.wantSlotted(r14S2, "at the reopen's apply: the read covers its window too")
			})
			t.Run("unread", func(t *testing.T) {
				t.Parallel()
				r := newR14Rig(t)
				b := r.blocker(r14Blocker(r14Own), r14Own)
				r.attribute(b, 4, true)
				r.openPull(4)
				r.mergePull(4, r.defaultBranch(4))
				r.status(b, "done")
				reopened := r.prepare(b, r.reopenStatus(b))
				r.waiter(r14S2, b)
				r.wantSlotted(r14S2, "started past the done blocker after the reopen's preparation")
				r.apply(reopened)
				r.wantGivenBack(r14S2, "at the reopen's apply: no read covered its window")
				r.tick()
				r.wantSlotted(r14S2, "after the turn's read proved the merge")
			})
		}},
		{"r49", func(t *testing.T) {
			for _, merged := range []bool{true, false} {
				t.Run(map[bool]string{true: "merged", false: "unmerged"}[merged], func(t *testing.T) {
					t.Parallel()
					r := newR14Rig(t)
					pull := map[bool]string{true: "merged", false: "closed"}[merged]
					b := r14StartedPastDone(r, r14Own, pull)
					const tree = "CAPTURE-90"
					r.prepare(b, "todo")
					r.adopt(tree, intake.AdoptedChild{Issue: b, Parent: tree, Status: "todo", Seq: r.seq(b)})
					r.wantGivenBack(r14S, "at the adoption that first showed the blocker out of done")
					r.tick()
					if merged {
						r.wantSlotted(r14S, "after the turn's read proved the merge")
						return
					}
					r.wantGivenBack(r14S, "after the turn's read found no merge")
				})
			}
		}},
		// The wait ends when all of the blocker's planned merges are on its default branch (the
		// owner's answer of 2026-12-19, dispatch://INFRA-3570/ask/745e01da-2430-4169-918f-be2425deaf0c).
		// p1: a blocker of another project whose plan Dispatch serves with two tasks that merge holds
		// its waiter after the first merge and frees it after the second.
		{"p1", func(t *testing.T) {
			r := newR14Rig(t)
			b := r.blocker(r14Blocker(r14Other), r14Other)
			r.plan(b, r14PlannedTask("a", "legion/OTHER-7.a", true), r14PlannedTask("b", "legion/OTHER-7.b", true),
				r14PlannedTask("c", "legion/OTHER-7", false))
			r.waiter(r14S, b)
			r.pullFrom(b, 4, "legion/OTHER-7.a")
			r.pullFrom(b, 5, "legion/OTHER-7.b")
			r.tick()
			r.mergePull(4, r.defaultBranch(4))
			r.tick()
			r.wantWaits(r14S, b)
			r.mergePull(5, r.defaultBranch(5))
			r.tick()
			r.wantSlotted(r14S, "at the turn after the second planned merge")
		}},
		// p2 (control): a blocker of another project whose plan Dispatch does not serve counts as one
		// planned merge, so the turn after its one merge frees its waiter.
		{"p2", func(t *testing.T) {
			r := newR14Rig(t)
			b := r.blocker(r14Blocker(r14Other), r14Other)
			r.waiter(r14S, b)
			r.pullFrom(b, 4, "legion/OTHER-7.a")
			r.tick()
			r.mergePull(4, r.defaultBranch(4))
			r.tick()
			r.wantSlotted(r14S, "at the turn after its one merge, no plan served")
		}},
		// p3: a planned branch with another pull request open is not merged, so it holds the waiter
		// past the merge of its first; its control, an open pull request from a branch no planned merge
		// works on, holds nothing. The second opens before the merge, since the merge event of a
		// blocker the daemon runs judges the waiter at once. The blocker the daemon runs reads its plan
		// from its own record (a started run's plan rows; a blocker with none counts as one planned
		// merge from any branch, p2's rule), one of another project from the plan Dispatch serves.
		{"p3", func(t *testing.T) {
			eachKind(t, []r14Kind{r14Run, r14Other}, func(t *testing.T, kind r14Kind) {
				for _, planned := range []bool{true, false} {
					t.Run(map[bool]string{true: "another-pull-from-the-planned-branch", false: "control-unplanned-branch"}[planned], func(t *testing.T) {
						t.Parallel()
						r := newR14Rig(t)
						b := r.blocker(r14Blocker(kind), kind)
						branch := claim.IssueBranch(b)
						if kind == r14Other {
							r.plan(b, r14PlannedTask("default", branch, true))
						} else {
							r.runPlan(b, branch)
						}
						r.waiter(r14S, b)
						other := "docs-follow-up"
						if planned {
							other = branch
						}
						r.pullFrom(b, 4, branch)
						r.pullFrom(b, 6, other)
						r.tick()
						r.mergePull(4, r.defaultBranch(4))
						r.tick()
						if planned {
							r.wantWaits(r14S, b)
							return
						}
						r.wantSlotted(r14S, "with only a pull request from a branch no planned merge works on open")
					})
				}
			})
		}},
		// p4: a planned merge of a blocker of another project is a pull request in the repository
		// Dispatch resolves the blocker to (dispatch.Issue.ResolvedRepo) from a branch of that
		// repository: a merge from the planned branch's name in another repository holds its waiter,
		// and so does one into the blocker's repository from a fork's branch of that name; its
		// control, the merge from the blocker's own branch, frees it at the next turn.
		{"p4", func(t *testing.T) {
			for _, arm := range []struct {
				name, repo, headRepo string
				frees                bool
			}{
				{name: "another-repository", repo: "acme/widgets"},
				{name: "a-forks-branch", repo: "other/repo", headRepo: "someone/repo"},
				{name: "control-the-blockers-repository", repo: "other/repo", frees: true},
			} {
				t.Run(arm.name, func(t *testing.T) {
					t.Parallel()
					r := newR14Rig(t)
					b := r.blocker(r14Blocker(r14Other), r14Other)
					branch := claim.IssueBranch(b)
					r.plan(b, r14PlannedTask("default", branch, true))
					r.waiter(r14S, b)
					r.pullFromIn(b, 4, arm.repo, arm.headRepo, branch)
					r.tick()
					r.mergePull(4, r.defaultBranch(4))
					r.tick()
					if !arm.frees {
						r.wantWaits(r14S, b)
						return
					}
					r.wantSlotted(r14S, "at the turn after the planned merge in the blocker's repository")
				})
			}
		}},
		// p5: the reopen read that decides whether a started issue keeps its slot follows the same
		// rule. A blocker of another project whose plan Dispatch serves with two tasks that merge is
		// done with the first planned merge merged and no pull request from the second's branch; the
		// waiter starts past it, and the turn that sees its reopen gives the slot back: its work had
		// not merged while the waiter stood past it. Its control, the second planned merge open at
		// the start and merged before the reopen, keeps the slot.
		{"p5", func(t *testing.T) {
			for _, control := range []bool{false, true} {
				t.Run(map[bool]string{false: "second-planned-merge-never-opened", true: "control-second-planned-merge-merged-before-the-reopen"}[control], func(t *testing.T) {
					t.Parallel()
					r := newR14Rig(t)
					b := r.blocker(r14Blocker(r14Other), r14Other)
					r.plan(b, r14PlannedTask("a", "legion/OTHER-7.a", true), r14PlannedTask("b", "legion/OTHER-7.b", true))
					r.waiter(r14S, b)
					r.pullFrom(b, 4, "legion/OTHER-7.a")
					r.mergePull(4, r.defaultBranch(4))
					if control {
						r.pullFrom(b, 5, "legion/OTHER-7.b")
					}
					r.status(b, "done")
					r.tick()
					r.wantSlotted(r14S, "started past the done blocker")
					if control {
						r.mergePull(5, r.defaultBranch(5))
					}
					r.reopen(b)
					r.tick()
					if control {
						r.wantSlotted(r14S, "after the reopen: both planned merges merged while it stood past the blocker")
						return
					}
					r.wantGivenBack(r14S, "at the turn that saw the reopen: the second planned merge never merged")
				})
			}
		}},
	}
}

// r14PlannedTask is a task of a plan Dispatch serves, as its daemon wrote it.
func r14PlannedTask(id, branch string, merges bool) dispatch.IssuePlanTask {
	return dispatch.IssuePlanTask{ID: id, Needs: &[]string{}, Merges: &merges, Branch: &branch}
}

// r14MergeStartsAtTheNextTurn is r3b and r3c.
func r14MergeStartsAtTheNextTurn(t *testing.T, kind r14Kind) {
	r := newR14Rig(t)
	b := r.blocker(r14Blocker(kind), kind)
	r.waiter(r14S, b)
	r.attribute(b, 4, true)
	r.openPull(4)
	r.tick()
	r.mergePull(4, r.defaultBranch(4))
	r.wantWaits(r14S, b)
	r.tick()
	r.wantSlotted(r14S, "at the turn after the merge")
}

// r14TwoPulls is r6: one merged pull request of B and a second open one, after a turn.
func r14TwoPulls(r *r14Rig) string {
	b := r.blocker(r14Blocker(r14Own), r14Own)
	r.attribute(b, 4, true)
	r.attribute(b, 5, true)
	r.openPull(4)
	r.openPull(5)
	r.waiter(r14S, b)
	r.mergePull(4, r.defaultBranch(4))
	r.tick()
	return b
}

// r14ReadAtDoneBeforeTheStart is r15a and r15c: W2 has a turn read B at its done sequence before S starts.
func r14ReadAtDoneBeforeTheStart(t *testing.T, kind r14Kind) {
	r := newR14Rig(t)
	b := r.blocker(r14Blocker(kind), kind)
	c := r.blocker(r14C, r14Own)
	r.waiter(r14W2, b)
	r.waiter(r14S, b, c)
	r.attribute(b, 4, true)
	r.openPull(4)
	r.mergePull(4, r.defaultBranch(4))
	r.status(b, "done")
	r.tick()
	r.wantSlotted(r14W2, "started past the done blocker")
	r.tick()
	r.wantWaits(r14S, c)
	r.status(c, "done")
	r.wantSlotted(r14S, "started past the done blocker a turn read at its done sequence")
	r.reopen(b)
	r.tick()
	r.wantSlotted(r14S, "after the reopen of the blocker whose merge it started past")
}

// r14ReadOpenThenDone is r16a-d up to S's start past B done, a turn having read B open.
func r14ReadOpenThenDone(r *r14Rig, kind r14Kind) string {
	b := r.blocker(r14Blocker(kind), kind)
	r.attribute(b, 4, true)
	r.openPull(4)
	r.waiter(r14S, b)
	r.tick()
	r.wantWaits(r14S, b)
	r.mergePull(4, r.defaultBranch(4))
	r.status(b, "done")
	if kind == r14Other {
		r.tick()
	}
	r.wantSlotted(r14S, "started past the done blocker")
	return b
}

// r14MergedDoneUnread is r16e and r16f up to S's start, with B's attribution unread.
func r14MergedDoneUnread(r *r14Rig) string {
	b := r.blocker(r14Blocker(r14Run), r14Run)
	r.waiter(r14S, b)
	r.attribute(b, 4, true)
	r.openPull(4)
	r.mergePull(4, r.defaultBranch(4))
	r.status(b, "done")
	r.wantSlotted(r14S, "started at the done event")
	return b
}

// r14UnmergedReopenGivesBack is r17a-c.
func r14UnmergedReopenGivesBack(t *testing.T, kind r14Kind) {
	for _, arm := range []string{"closed-unmerged", "no-pull-request"} {
		t.Run(arm, func(t *testing.T) {
			t.Parallel()
			r := newR14Rig(t)
			b := r.blocker(r14Blocker(kind), kind)
			r.waiter(r14S, b)
			if arm == "closed-unmerged" {
				r.attribute(b, 4, true)
				r.openPull(4)
				r.closePull(4)
			}
			r.status(b, "done")
			if kind == r14Other {
				r.tick()
			}
			r.wantSlotted(r14S, "started past the done blocker")
			r.reopen(b)
			if kind == r14Other {
				r.tick()
				r.wantGivenBack(r14S, "at the turn that saw the reopen")
				return
			}
			r.wantGivenBack(r14S, "at the reopen event")
			r.tick()
			r.wantGivenBack(r14S, "after the turn")
		})
	}
}

// r14LinkedPastDone is r19, r19b and r20 up to S, running, taking a link to B done; read has a turn read B's merge first.
func r14LinkedPastDone(r *r14Rig, merged, read bool) string {
	b := r.blocker(r14Blocker(r14Other), r14Other)
	r.waiter(r14W2, b)
	r.waiter(r14S)
	r.wantSlotted(r14S, "started with no blocker")
	if merged {
		r.attribute(b, 4, true)
		r.openPull(4)
		r.mergePull(4, r.defaultBranch(4))
	}
	r.status(b, "done")
	r.tick()
	r.wantSlotted(r14W2, "started past the done blocker")
	if read {
		r.tick()
	}
	r.link(r14S, b)
	r.wantSlotted(r14S, "at the link to the done blocker")
	return b
}

// r14StartedPastDone starts S past B done, B's pull request 4 open, merged into the default branch, or closed.
func r14StartedPastDone(r *r14Rig, kind r14Kind, pull string) string {
	b := r.blocker(r14Blocker(kind), kind)
	r.waiter(r14S, b)
	r.attribute(b, 4, true)
	r.openPull(4)
	switch pull {
	case "merged":
		r.mergePull(4, r.defaultBranch(4))
	case "closed":
		r.closePull(4)
	}
	r.status(b, "done")
	if kind == r14Other {
		r.tick()
	}
	r.wantSlotted(r14S, "started past the done blocker")
	return b
}
