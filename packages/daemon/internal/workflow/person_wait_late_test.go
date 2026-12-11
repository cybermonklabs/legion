package workflow

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// closesTheQuestionUnseen writes LEGION-208's question closed with the store's own write, past the
// ask mirror (mirrorAsk), as the writes no hook sees end a wait: the boot's gate reset, a
// generation clear, a restart that drops the gated step.
func closesTheQuestionUnseen(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().PutRootAsk(t.Context(), tx, record.RootAsk{Issue: "LEGION-208", Ask: personAsk, Kind: record.AskQuestion,
			Open: false, Seq: 9, WaitingOn: "human", WaitingOnSeq: 3, ByTree: true})
	})
}

// A settlement held during a wait whose end no hook saw is told at the pull request's next
// settlement, before that settlement applies (tellMissedWaitEndAt): a redelivery of the held
// settlement, which applies nothing, tells the implementer the held CI message once and clears
// the mark. The control keeps the wait standing: the redelivery tells nothing and the mark stays.
func TestAHeldSettlementWhoseWaitEndedUnseenIsToldAtTheNextSettlement(t *testing.T) {
	t.Parallel()
	architect := treeRoleToken(t, "LEGION-208", claim.RoleArchitect)
	for _, ends := range []bool{true, false} {
		name := "control: the wait still stands"
		if ends {
			name = "the wait ended unseen"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool := seedConflictIssue(t, phase.Implementing, "in_progress", settledGreen("lint"))
			waitsOnThePerson(t, pool)
			applyRefusingNothing(t, pool, readsAfter(0), redSettlement)
			if ends {
				closesTheQuestionUnseen(t, pool)
			}
			applyRefusingNothing(t, pool, readsAfter(time.Minute), redSettlement)
			want := []string{architect}
			if ends {
				want = []string{architect, implementerToken}
			}
			if got := checksMessages(t, pool); !reflect.DeepEqual(got, want) {
				t.Fatalf("the checks messages went to %v, want %v", got, want)
			}
			if held := recordedPR(t, pool, "LEGION-208").HeldChecks; ends != (held == nil) {
				t.Fatalf("the mark is %+v, want it cleared only where the wait ended", held)
			}
			applyRefusingNothing(t, pool, readsAfter(2*time.Minute), redSettlement)
			if got := checksMessages(t, pool); !reflect.DeepEqual(got, want) {
				t.Fatalf("the checks messages went to %v after a third delivery, want %v: told once", got, want)
			}
		})
	}
}

// With the implementer's pod released, the next settlement after an unseen end wakes it once,
// with the held settlement's task, and the new settlement, whose line differs, reaches it as a CI
// message after the wake, not as a second wake: the late tell runs before the settlement's wake.
func TestTheLateTellWakesAReleasedRoleOnceBeforeTheNewSettlement(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	waitsOnThePerson(t, rig.pool)
	rig.apply("red during the wait", settlement("head1", "build"))
	if starts := wakeStarts(t, rig.pool); len(starts) != 0 {
		t.Fatalf("wake starts %+v while the tree waits on a person, want none", starts)
	}
	closesTheQuestionUnseen(t, rig.pool)
	rig.apply("green after the unseen end", laterSettlement("head1", 2))
	oneWake(t, rig.pool, claim.RoleImplementer, pods.WakeChecks, "head1", "build")
	implementer := string(wakeToken(t, claim.RoleImplementer))
	var told []string
	for _, row := range queuedRows(t, rig.pool) {
		if message, ok := row.payload.(record.RoleMessage); ok && message.Role == implementer && strings.HasPrefix(message.Body, "Pull request ") {
			told = append(told, message.Body)
		}
	}
	if len(told) != 1 || strings.Contains(told[0], "failed") {
		t.Fatalf("CI messages to the woken implementer %q, want the one new settlement, which names no failure", told)
	}
}

// After an unseen end, the next ready of the implementer, which pushes, tells the held CI message
// once and clears the mark; a second ready tells nothing more.
func TestAHeldSettlementWhoseWaitEndedUnseenIsToldAtTheNextReady(t *testing.T) {
	t.Parallel()
	architect := treeRoleToken(t, "LEGION-208", claim.RoleArchitect)
	pool := seedConflictIssue(t, phase.Implementing, "in_progress", settledGreen("lint"))
	seedLaunch(t, pool, 1)
	waitsOnThePerson(t, pool)
	applyRefusingNothing(t, pool, readsAfter(0), redSettlement)
	closesTheQuestionUnseen(t, pool)
	applyRefusingNothing(t, pool, readsAfter(time.Minute), implementerReady(2))
	want := []string{architect, implementerToken}
	if got := checksMessages(t, pool); !reflect.DeepEqual(got, want) {
		t.Fatalf("the checks messages went to %v after the ready, want %v", got, want)
	}
	if held := recordedPR(t, pool, "LEGION-208").HeldChecks; held != nil {
		t.Fatalf("the mark is %+v after the ready told it, want it cleared", held)
	}
	applyRefusingNothing(t, pool, readsAfter(2*time.Minute), implementerReady(3))
	if got := checksMessages(t, pool); !reflect.DeepEqual(got, want) {
		t.Fatalf("the checks messages went to %v after a second ready, want %v", got, want)
	}
}
