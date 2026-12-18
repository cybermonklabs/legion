//go:build testhooks

package api

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The quiet wait (awaitQuietDatabase) keeps every writer a test server runs past its requests
// from running beside a measurement, and it waits on the work itself rather than on a spell of
// quiet. Each row of its state table that holds a writer holds it on a channel the row owns, after
// the request that started it has answered, runs the wait on a goroutine of its own, and waits for
// the wait to read that writer busy - or, for a writer the wait joins, to begin the join that
// blocks on it. The row then checks that the wait has not returned, releases the writer, waits for
// the wait to return, and checks, at that return, that the writer's write has committed. No row
// holds a span: a busy read and a join are facts the wait reports (awaitQuiet's heard), and the
// return is read after them. A wait that stops - a database no server is registered on, or a read
// that failed - stops its goroutine without failing the row (stoppingTB), and the row reads why.
func TestTheQuietWaitWaitsForEachBackgroundWriter(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		run  func(t *testing.T)
	}{
		{"nothing running", quietWaitNothingRunning},
		{"detached work held", quietWaitDetachedWork},
		{"a keyed run held", quietWaitKeyedRun},
		{"a read worker held", quietWaitReadWorker},
		{"a mention send held", quietWaitMentionSend},
		{"a statistics refresh held", quietWaitStatisticsRefresh},
		{"a room's update held", quietWaitRoomUpdate},
		{"a settlement owed", quietWaitSettlementOwed},
		{"a settlement owed, not asked", quietWaitSettlementNotAsked},
		{"a settlement armed, not asked", quietWaitSettlementArmed},
		{"a settlement due before the deadline, armed earlier", quietWaitSettlementDueBeforeTheDeadline},
		{"a settlement armed past the deadline, not asked", quietWaitSettlementArmedPastTheDeadline},
		{"another backend holding an xid", quietWaitOtherBackend},
		{"a writer that starts after a first idle read", quietWaitLaterWriter},
		{"the repair fixture's server", quietWaitRepairFixture},
		{"a database with no registered server", quietWaitNoServer},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			row.run(t)
		})
	}
}

// quietWaitSettlementOwed: the spec's settlement is held once it holds the issue's owner lock
// (docs.Service.AfterSettleLockForTest); the document service reads it running, and the wait,
// asked to wait for every settlement, waits until it commits. The settlement is the row's own
// (SettleIssueDocuments), and the server's settlements are armed past any test's deadline
// (xidFixtureSettlesNothing), so no timer decides when it runs.
func quietWaitSettlementOwed(t *testing.T) {
	handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{settle: xidFixtureSettlesNothing})
	release, releaseOnce := heldUntilReleased(t)
	holding := make(chan string, 1)
	var held atomic.Bool
	deps.Docs.(*docs.Service).AfterSettleLockForTest(func(room string) {
		if held.CompareAndSwap(false, true) {
			holding <- room
			<-release
		}
	})
	issue := createInteractionIssue(t, handler, "QWT", "A held settlement", "A spec.\n")
	settled := make(chan error, 1)
	go func() { settled <- deps.Docs.(*docs.Service).SettleIssueDocuments(context.Background(), issue.Key) }()
	room := testwait.Receive(t, "the spec's settlement to be held", holding)
	run := startQuietWait(t, database, true, func() error {
		owed, err := settlementOwed(database, room)
		if err != nil {
			return err
		}
		if owed {
			return errors.New("the quiet wait returned while the spec still owed its settlement")
		}
		return nil
	})
	run.hears(t, "the running settlement busy", readBusy("a settlement of document "+room+" is running"))
	run.stillWaiting(t, "the settlement")
	releaseOnce()
	run.returned(t)
	if err := testwait.Receive(t, "the spec's settlement to return", settled); err != nil {
		t.Fatalf("settle the spec: %v", err)
	}
}
