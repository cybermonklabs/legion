package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

const (
	slbBranch = "LEGION-542"
	slbChild  = "LEGION-543"
)

type slbBoard struct {
	*gcBoard
	log     string
	release chan struct{}
}

func (b slbBoard) EventsAfter(ctx context.Context, key string, after int64) ([]json.RawMessage, error) {
	if key == slbChild {
		switch b.log {
		case "slow":
			select {
			case <-b.release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		case "failing":
			return nil, errors.New("the event log of " + key + " is unreadable")
		}
	}
	return b.gcBoard.EventsAfter(ctx, key, after)
}

// TestASourceStopDoesNotWaitOnHistoryOfAChildUnderALateBranch is review round 4b's blocker 6 (R45): a
// person moves the running gcStopped to backlog, and only after that stop committed are the branch
// slbBranch created beneath it and slbChild beneath slbBranch, each running. Then the move reaches the
// daemon's issue worker. Dispatch reached neither, and the walk rules out slbBranch from its own log,
// so slbChild's log can change nothing: a slow or failing read of it must not hold up the source's
// stop. Within ten seconds of the worker taking the move, gcStopped and the grandchild beneath the
// intermediate end stopped, and slbBranch and slbChild run on untouched. The readable log is the
// control.
func TestASourceStopDoesNotWaitOnHistoryOfAChildUnderALateBranch(t *testing.T) {
	t.Parallel()
	for _, log := range []string{"slow", "failing", "readable"} {
		t.Run(log+" log of the child", func(t *testing.T) {
			t.Parallel()
			r := newGCRig(t, gcLocal, gcShapes[0], gcStopped, "")
			board := slbBoard{gcBoard: r.board, log: log, release: make(chan struct{})}
			t.Cleanup(func() { close(board.release) })
			r.queue.work.dispatch = board
			r.runningRoot(slbBranch, "", "Y3")
			r.runningRoot(slbChild, "", "Y4")
			move := r.localMove(gcLocalBacklog.status, gcLocalBacklog.actor, gcLocalBacklog.statusRole)
			r.createAfterStop(slbBranch, gcStopped, true)
			r.createAfterStop(slbChild, slbBranch, true)
			done := make(chan error, 1)
			if !r.queue.offer(t.Context(), move, func(err error) { done <- err }) {
				t.Fatalf("the issue worker refused the move of %s", gcStopped)
			}
			select {
			case err := <-done:
				if err != nil {
					t.Fatalf("the issue worker's read of the move of %s, with the %s log of %s: %v", gcStopped, log, slbChild, err)
				}
			case <-time.After(10 * time.Second):
				t.Fatalf("the move of %s did not apply within ten seconds while the log of %s, created beneath the late branch %s, was %s",
					gcStopped, slbChild, slbBranch, log)
			}
			r.settle()
			stage := "after the stop, which reached the daemon after " + slbBranch + " and " + slbChild + " were created beneath it"
			gcLocalBacklog.requireSourceMark(r)(stage)
			r.requireGrandchildStopped(stage)
			r.requireJoinedUntouched(stage, slbBranch)
			r.requireJoinedUntouched(stage, slbChild)
		})
	}
}
