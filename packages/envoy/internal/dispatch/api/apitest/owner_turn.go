//go:build testhooks

package apitest

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
	"github.com/sjawhar/envoy/internal/testwait"
)

func HoldIssueElsewhere(t *testing.T, database *store.Store, keys ...string) *lockstep.Hold {
	t.Helper()
	owners := make([]store.Owner, len(keys))
	for index, key := range keys {
		owners[index] = store.IssueOwner(key)
	}
	return holdElsewhere(t, database, owners...)
}

func holdElsewhere(t *testing.T, database *store.Store, owners ...store.Owner) *lockstep.Hold {
	t.Helper()
	hold := &lockstep.Hold{Name: fmt.Sprintf("the locks of %v in another process", owners), Step: lockstep.StepOwner}
	lockstep.Begin(t, database, hold)
	if err := storetest.LetSitIdle(context.Background(), hold.Tx); err != nil {
		t.Fatal(err)
	}
	if err := store.LockOwners(context.Background(), hold.Tx, owners...); err != nil {
		t.Fatalf("hold %s: %v", hold.Name, err)
	}
	return hold
}

func CommentsNamed(t *testing.T, database *store.Store, issue, body string) int {
	t.Helper()
	var stored int
	if err := database.Pool.QueryRow(testwait.ReadingContext(t),
		`select count(*) from comments where issue_key = $1 and body = $2`, issue, body).Scan(&stored); err != nil {
		t.Fatalf("count the comments of %s: %v", issue, err)
	}
	return stored
}

// If this test fails because it is brittle, delete it.
func TestAWriterIsNeverRefusedForTheTimeThatItWaits(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		hold func(t *testing.T, process *turnProcess, issue string) (release func())
	}{
		{"in memory, behind a writer of its process", func(t *testing.T, process *turnProcess, issue string) func() {
			return process.sendHeld(t, turnComment(issue, "the comment that holds the issue")).Holds.release
		}},
		{"in line, behind another process", func(t *testing.T, process *turnProcess, issue string) func() {
			return HoldIssueElsewhere(t, process.seen, issue).Release
		}},
		{"with no place in line, behind another process", func(t *testing.T, process *turnProcess, issue string) func() {
			keys := make([]string, turnPlaces)
			for index := range keys {
				keys[index] = turnIssue(t, process.Handler, "TEST", fmt.Sprintf("Busy too %d", index), "alpha\n").Key
			}
			other := HoldIssueElsewhere(t, process.seen, append(slices.Clone(keys), issue)...)
			standing := process.sendAll(t, turnRequests(turnPlaces, func(i int) turnRequest { return turnComment(keys[i], fmt.Sprintf("comment %d", i)) }))
			testwait.Until(t, "the writers of the other issues to take each place in line", func() (int, bool) {
				taken := lockWaitersOf(t, other, process)
				return taken, taken == turnPlaces
			})
			return func() {
				other.Release()
				requireTurnsSucceed(t, standing...)
			}
		}},
	} {
		t.Run(test.Name, func(t *testing.T) {
			t.Parallel()
			process := newTurnProcess(t, storetest.Open(t), "turn-one", turnPoolSize)
			limits := process.Store.Pool.TurnLimits()
			limits.Release = 200 * time.Millisecond
			process.Store.Pool.SetTurnLimitsForTest(limits)
			turnProject(t, process.Handler, "TEST")
			issue := turnIssue(t, process.Handler, "TEST", "Busy", "alpha\n").Key
			release := test.hold(t, process, issue)
			waits := turnComment(issue, "the comment that waits")
			waits.Key = "waits-past-the-release"
			waiting := process.send(t, waits)
			process.awaitPlaces(t, "the writer to wait", waiting)
			testwait.Span(t, 3*limits.Release, "the writer waits past the release of what is free")
			if waiting.answered() {
				t.Fatalf("%s answered %s while its issue was busy", waits.Name, waiting.Answer())
			}
			release()
			requireTurnsSucceed(t, waiting)
			requireTurnsSucceed(t, process.send(t, waits))
			if stored := CommentsNamed(t, process.seen, issue, waits.Name); stored != 1 {
				t.Errorf("a comment sent again under its key is stored %d times, want once", stored)
			}
		})
	}
}
