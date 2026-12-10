package workflow

// Pins of the person's wait at its edges: a tree that lingers, a ready of a role that pushes nothing,
// an issue that left the workflow, a step role of a deployment, and the launch the wait's end asks.

import (
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A deployment's step role (the checker, of type testing) pushes, so a red settlement during the
// wait tells it nothing and its end tells it the held settlement once. The architect is told during
// the wait. The control tells the checker at once.
func TestADeploymentStepRoleIsHeldFromTheCIMessageAndToldOnceAtTheEnd(t *testing.T) {
	t.Parallel()
	for _, waits := range []bool{true, false} {
		name := "control: no question open"
		if waits {
			name = "with the question open"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool := seedConflictIssue(t, phase.Step, "in_progress", settledGreen("lint"))
			seedStepsPlan(t, pool, "LEGION-208", 1, "implementer", "checker")
			seedRecord(t, pool, func(tx pgx.Tx) error {
				return record.NewStore().MoveTask(t.Context(), tx, "LEGION-208", 1, "a", record.TaskPlace{Kind: record.PlaceStep, Position: 2}, record.TaskRunning)
			})
			checker := treeRoleToken(t, "LEGION-208", "checker")
			seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: "checker", Claim: claim.Token(checker), StepTask: "a", StepPlace: 2, Entry: 1})
			if waits {
				waitsOnThePerson(t, pool)
			}
			applyRefusingNothing(t, pool, readsAfter(0), redSettlement)
			told := slices.Contains(checksMessages(t, pool), checker)
			if waits == told {
				t.Fatalf("the CI messages went to %v; want the checker told %t", checksMessages(t, pool), !waits)
			}
			if !waits {
				return
			}
			closesTheQuestion(t, pool, readsAfter(time.Minute))
			got := 0
			for _, to := range checksMessages(t, pool) {
				if to == checker {
					got++
				}
			}
			if got != 1 {
				t.Fatalf("the checker was told %d CI messages once the question closed (all: %v), want one", got, checksMessages(t, pool))
			}
		})
	}
}

// occurrences is how many times want occurs in got.
func occurrences(got []string, want string) int {
	n := 0
	for _, g := range got {
		if g == want {
			n++
		}
	}
	return n
}

// A tree that lingers resumes nothing at the wait's end but the clearing (resumePushes): the
// settlement the wait held from a live implementer is told to nobody, and the mark is cleared. The
// control, the same tree with no linger armed, tells the implementer once.
func TestALingeringTreeIsToldNothingAtTheWaitsEnd(t *testing.T) {
	t.Parallel()
	for _, lingers := range []bool{true, false} {
		name := "control: no linger"
		if lingers {
			name = "the tree lingers"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool := seedConflictIssue(t, phase.Implementing, "in_progress", settledGreen("lint"))
			seedLaunch(t, pool, 1)
			waitsOnThePerson(t, pool)
			applyRefusingNothing(t, pool, readsAfter(0), redSettlement)
			if recordedPR(t, pool, "LEGION-208").HeldChecks == nil {
				t.Fatalf("premise: the red settlement left no mark")
			}
			if lingers {
				if _, err := pool.Exec(t.Context(), `update issues set linger_until = $1 where key = 'LEGION-208'`,
					firstConflictRead.Add(72*time.Hour)); err != nil {
					t.Fatalf("arm the linger: %v", err)
				}
			}
			closesTheQuestion(t, pool, readsAfter(time.Minute))
			want := 1
			if lingers {
				want = 0
			}
			if got := ciMessagesTo(t, pool, implementerToken); len(got) != want {
				t.Fatalf("CI messages to the implementer at the wait's end %q, want %d", got, want)
			}
			if held := recordedPR(t, pool, "LEGION-208").HeldChecks; held != nil {
				t.Fatalf("the mark %+v after the wait's end, want it cleared", held)
			}
		})
	}
}

// After a wait ended where no hook saw it, the ready of the reviewer, which pushes nothing, tells
// no held settlement and leaves the mark for a pushing role's ready or the next settlement
// (tellMissedWaitEndAtReady): the reviewer was told during the wait. The implementer's ready then
// tells it once.
func TestAReviewersReadyTellsNoHeldSettlement(t *testing.T) {
	t.Parallel()
	reviewer := treeRoleToken(t, "LEGION-208", claim.RoleReviewer)
	pool := seedConflictIssue(t, phase.Reviewing, PhaseStatus(phase.Reviewing), settledGreen("lint"))
	seedLaunch(t, pool, 1)
	waitsOnThePerson(t, pool)
	applyRefusingNothing(t, pool, readsAfter(0), redSettlement)
	if got := occurrences(checksMessages(t, pool), reviewer); got != 1 {
		t.Fatalf("CI messages during the wait %v, want the reviewer's one", checksMessages(t, pool))
	}
	closesTheQuestionUnseen(t, pool)
	applyRefusingNothing(t, pool, readsAfter(time.Minute), intake.ClaimReady{Issue: "LEGION-208", Role: claim.RoleReviewer, Launch: 2})
	if got := occurrences(checksMessages(t, pool), reviewer); got != 1 {
		t.Fatalf("CI messages after the reviewer's ready %v, want the reviewer told once, during the wait", checksMessages(t, pool))
	}
	if got := occurrences(checksMessages(t, pool), implementerToken); got != 0 {
		t.Fatalf("CI messages after the reviewer's ready %v, want none to the implementer yet", checksMessages(t, pool))
	}
	if held := recordedPR(t, pool, "LEGION-208").HeldChecks; held == nil {
		t.Fatalf("the reviewer's ready cleared the mark, want it kept for a pushing role")
	}
	applyRefusingNothing(t, pool, readsAfter(2*time.Minute), implementerReady(2))
	if got := occurrences(checksMessages(t, pool), implementerToken); got != 1 {
		t.Fatalf("CI messages after the implementer's ready %v, want the implementer told once", checksMessages(t, pool))
	}
}

// A settlement held while the issue stood in implementing, whose wait then ended where no hook
// saw it after the issue left the workflow, is told to nobody at its next settlement
// (tellMissedWaitEnd: an issue out of the workflow has no phase worker to tell), and the mark is
// cleared. The control, the same unseen end with the issue still in the workflow, tells the
// implementer once.
func TestTheLateTellTellsNobodyOfAnIssueOutOfTheWorkflow(t *testing.T) {
	t.Parallel()
	for _, left := range []bool{true, false} {
		name := "control: still in the workflow"
		if left {
			name = "out of the workflow"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool := seedConflictIssue(t, phase.Implementing, "in_progress", settledGreen("lint"))
			waitsOnThePerson(t, pool)
			applyRefusingNothing(t, pool, readsAfter(0), redSettlement)
			if left {
				if _, err := pool.Exec(t.Context(), `update issues set status = 'backlog' where key = 'LEGION-208'`); err != nil {
					t.Fatalf("move the issue out of the workflow: %v", err)
				}
			}
			closesTheQuestionUnseen(t, pool)
			before := len(ciMessagesTo(t, pool, implementerToken))
			late := redSettlement
			late.Generation, late.Snapshot = 2, "red-again"
			applyRefusingNothing(t, pool, readsAfter(time.Minute), late)
			want := 1
			if left {
				want = 0
			}
			if got := ciMessagesTo(t, pool, implementerToken)[before:]; len(got) != want {
				t.Fatalf("CI messages to the implementer at the next settlement %q, want %d", got, want)
			}
			if held := recordedPR(t, pool, "LEGION-208").HeldChecks; held != nil {
				t.Fatalf("the mark %+v after the next settlement, want it cleared", held)
			}
		})
	}
}

// The wait's end asks the asked role only at a launch later than the one the record's ask was
// told (askAtWaitEnd): an ask delivered to the implementer's launch 1 before the wait, with launch
// 1 still up when the wait ends, is not asked again; the control, launch 2 up, asks it once.
func TestTheWaitsEndAsksNoLaunchTheAskWasToldAlready(t *testing.T) {
	t.Parallel()
	for _, launch := range []uint64{1, 2} {
		name := "the launch told before the wait"
		if launch == 2 {
			name = "control: a later launch"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool := seedConflictIssue(t, phase.Implementing, "in_progress", settledGreen("lint"))
			confirmsConflict(t, pool, &record.BaseRules{Required: []string{"ci"}})
			asksDelivered(t, pool, 1)
			seedLaunch(t, pool, launch)
			waitsOnThePerson(t, pool)
			closesTheQuestion(t, pool, readsAfter(3*conflictConfirmWait))
			got := mergeForwardMessages(t, pool)
			if launch == 1 && len(got) != 0 {
				t.Fatalf("merge-forward messages at the wait's end %+v, want none: launch 1 was told the ask", got)
			}
			if launch == 2 && (len(got) != 1 || got[0].SentLaunch != 2) {
				t.Fatalf("merge-forward messages at the wait's end %+v, want the one ask to launch 2", got)
			}
		})
	}
}
