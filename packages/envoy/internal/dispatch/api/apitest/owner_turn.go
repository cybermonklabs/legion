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

const turnTestRelease = 200 * time.Millisecond

// If this test fails because it is brittle, delete it.
func TestAWriterIsNeverRefusedForTheTimeThatItWaits(t *testing.T) {
	t.Parallel()
	for _, hold := range []struct {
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
		for _, test := range []struct {
			name  string
			waits turnWaits
		}{
			{"a comment", commentsThatWait},
			{"an edit with a precondition", conditionalEditsThatWait},
			{"an Inbox mark", marksThatWait},
		} {
			t.Run(test.Name+" "+hold.Name, func(t *testing.T) {
				t.Parallel()
				process := newTurnProcess(t, storetest.Open(t), "turn-one", turnPoolSize)
				process.releaseAfter(turnTestRelease)
				turnProject(t, process.Handler, "TEST")
				issue := turnIssue(t, process.Handler, "TEST", "Busy", turnParagraphs(1))
				wait := test.waits(t, process, issue, 1)[0]
				wait.write.Key = "waits-past-the-release"
				release := hold.hold(t, process, issue.Key)
				waiting := process.send(t, wait.write)
				process.awaitPlaces(t, "the writer to wait", waiting)
				testwait.Span(t, 3*turnTestRelease, "the writer waits past the release of what is free")
				if waiting.answered() {
					t.Fatalf("%s answered %s while its issue was busy", waiting.Name, waiting.Answer())
				}
				release()
				requireTurnsSucceed(t, waiting)
				requireTurnsSucceed(t, process.send(t, wait.write))
				if stored := wait.stored(t); stored != 1 {
					t.Errorf("%s, sent again under its key, is stored %d times, want once", waiting.Name, stored)
				}
			})
		}
	}
}

func TestAWriterInLineForTwoLocksIsNotRefusedForTheTimeOfBoth(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	process := newTurnProcess(t, database, "turn-two", turnPoolSize)
	process.releaseAfter(turnTestRelease)
	turnProject(t, process.Handler, "TEST")
	parent := turnIssue(t, process.Handler, "TEST", "Parent", "alpha\n").Key
	child := turnChildIssue(t, process.Handler, parent, "Child").Key
	holds := []*lockstep.Hold{HoldIssueElsewhere(t, database, parent), HoldIssueElsewhere(t, database, child)}
	write := turnPatch(child, "the status that needs the issue and its parent", map[string]any{"status": "in_progress"})
	write.Key = "waits-for-two"
	before := CountRows(t, database, `select count(*) from events where issue_key = $1`, child)
	waiting := process.send(t, write)
	for len(holds) > 0 {
		at := testwait.Until(t, "the write to stand in line for a lock that is still held", func() (int, bool) {
			at := slices.IndexFunc(holds, func(hold *lockstep.Hold) bool { return lockWaitersOf(t, hold, process) == 1 })
			return at, at >= 0
		})
		testwait.Span(t, 3*turnTestRelease, "the writer waits past the release of what is free, at each lock")
		if waiting.answered() {
			t.Fatalf("%s answered %s with %d of its locks held", write.Name, waiting.Answer(), len(holds))
		}
		holds[at].Release()
		holds = slices.Delete(holds, at, at+1)
	}
	requireTurnsSucceed(t, waiting)
	requireTurnsSucceed(t, process.send(t, write))
	if stored := CountRows(t, database, `select count(*) from events where issue_key = $1`, child) - before; stored != 1 {
		t.Errorf("%s, sent again under its key, wrote %d events of its issue, want one", write.Name, stored)
	}
}

func TestAWriterCountsAtItsBusyIssueAloneOnceItHasWaitedLong(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	process := newTurnProcess(t, database, "turn-counts", turnPoolSize)
	process.releaseAfter(time.Second)
	turnProject(t, process.Handler, "TEST")
	stuck := turnIssue(t, process.Handler, "TEST", "Stuck", "alpha\n").Key
	wanted := turnChildIssue(t, process.Handler, stuck, "Wanted").Key
	next := turnIssue(t, process.Handler, "TEST", "Next", "alpha\n").Key
	requireTurnsSucceed(t, process.send(t, turnPatch(next, "the blocker of the next issue", map[string]any{"blocked_by": []string{wanted}})))

	holdStuck := HoldIssueElsewhere(t, database, stuck)
	closes := turnPatch(wanted, "the close that learns of the next issue late", map[string]any{"status": "done"})
	closes.Key = "learns-late"
	late := process.send(t, closes)
	process.awaitNoneAnswered(t, "the close to wait for the stuck issue", late)
	others := process.sendAll(t, turnRequests(turnQueue-1, func(i int) turnRequest {
		return turnPatch(wanted, fmt.Sprintf("status %d of the wanted issue", i), map[string]any{"status": "in_progress"})
	}))
	process.awaitNoneAnswered(t, "as many writers of the stuck and the wanted issue as may wait", append(others, late)...)
	unmarked := turnOwnerHold(process, wanted)
	unmarked.Name = "a write of the server's own that needs the wanted issue alone"
	process.requireAnswered(t, process.send(t, unmarked), "once each earlier writer has given the wanted issue back")
	testwait.Until(t, "a writer to stand in line for the stuck issue again", func() (int, bool) {
		standing := lockWaitersOf(t, holdStuck, process)
		return standing, standing == 1
	})
	process.requireAnswered(t, process.send(t, unmarked), "once no earlier writer tries for the wanted issue meanwhile")

	holdWanted := HoldIssueElsewhere(t, database, wanted)
	alone := process.send(t, turnComment(wanted, "the comment that needs the wanted issue alone"))
	process.awaitNoneAnswered(t, "the comment to wait for the wanted issue", alone)
	holdWanted.Release()
	process.requireAnswered(t, alone, "while the stuck issue is still busy")
	if stored := CommentsNamed(t, database, wanted, alone.Name); stored != 1 {
		t.Errorf("%s is stored %d times, want once", alone.Name, stored)
	}

	holdNext := HoldIssueElsewhere(t, database, next)
	behindNext := process.sendAll(t, turnRequests(turnQueue, func(i int) turnRequest { return turnComment(next, fmt.Sprintf("comment %d", i)) }))
	process.awaitNoneAnswered(t, "as many writers of the next issue as may wait", behindNext...)
	holdStuck.Release()
	testwait.Receive(t, "the close to be refused at the next issue", late.done)
	process.requireToldToTryAgain(t, late, "issue "+next)
	closed := func() int64 {
		return CountRows(t, database, `select count(*) from issues where key = $1 and status = 'done'`, wanted)
	}
	requireTurnsSucceed(t, others...)
	if closed() != 0 {
		t.Error("the refused close is stored")
	}
	holdNext.Release()
	requireTurnsSucceed(t, behindNext...)
	requireTurnsSucceed(t, process.send(t, closes))
	if closed() != 1 {
		t.Error("the close, sent again under its key, is not stored")
	}
}
