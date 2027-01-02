package workflow

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

const cwOtherChild = "LEGION-210"

// cwSeedLocalChild records the child under its parent, as the daemon does for a child it runs.
func cwSeedLocalChild(t *testing.T, pool *pgxpool.Pool, key string, at phase.Phase) {
	t.Helper()
	parent := cwParent
	seedAt(t, pool, record.Issue{Key: key, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: cwParent, Parent: &parent, Project: "LEGION", Title: "child", Phase: at, Generation: 1,
		Status: "in_progress", DispatchStatus: "in_progress", Rank: "V", LastDispatchSeq: 1}, at)
}

// cancelledChildClose is the fact Dispatch sends for a close a managing parent cancelled: done, with
// the sequence of the close event in cancelled_close_seq (intake/decode.go's cancelledCloseSeq).
func cancelledChildClose(seq int64) intake.DispatchIssue {
	return intake.DispatchIssue{Key: cwChild, Seq: seq, Type: "issue.closed", Status: record.DoneStatus,
		Title: "child", Parent: cwParent, Rank: "V", CancelledCloseSeq: seq, StatusChanged: true}
}

func waitingParent(t *testing.T, pool *pgxpool.Pool) record.Issue {
	t.Helper()
	waiting := cwSeedWaiting(t, pool, cwParent, phase.Testing)
	if !waiting.WaitsOnChildren() || waiting.Phase != phase.AwaitingChildren {
		t.Fatalf("the seeded parent = phase %s holding %+v, want it awaiting its children: the case's own premise",
			waiting.Phase, waiting.ChildrenWait)
	}
	return waiting
}

// TestACancelledChildEndsItsParentsWaitOnce drives Dispatch's cancelled close of a managing parent's
// child and reads the parent. The parent's decision has to come from the cancellation itself: no
// timer runs here, no admission pass, and the daemon's close wait that #13824 asked for is deleted.
func TestACancelledChildEndsItsParentsWaitOnce(t *testing.T) {
	t.Parallel()

	t.Run("a cancelled child the daemon holds no row for", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		waitingParent(t, pool)
		seedMirrorChild(t, pool, cwChild, record.DoneStatus, cwParent)
		if recorded := issueRecord(t, pool, cwChild); recorded != nil {
			t.Fatalf("the child is recorded as %+v, want no local row: the case's own premise", recorded)
		}

		apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))
		apply("cancelled-close", cancelledChildClose(2))

		back := storedIssue(t, pool, cwParent)
		if back.Phase == phase.AwaitingChildren || back.ChildrenWait != nil {
			t.Fatalf("the parent of the cancelled child = phase %s holding %+v, want it back at its work with nothing held",
				back.Phase, back.ChildrenWait)
		}
	})

	t.Run("a cancelled child the daemon holds a row for", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		waitingParent(t, pool)
		seedMirrorChild(t, pool, cwChild, record.DoneStatus, cwParent)
		cwSeedLocalChild(t, pool, cwChild, phase.Implementing)

		apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))
		apply("cancelled-close", cancelledChildClose(2))

		child := storedIssue(t, pool, cwChild)
		if record.InWorkflow(child) || child.Status != record.DoneStatus {
			t.Fatalf("the cancelled child = phase %s status %s, want it out of the workflow at done", child.Phase, child.Status)
		}
		back := storedIssue(t, pool, cwParent)
		if back.Phase == phase.AwaitingChildren || back.ChildrenWait != nil {
			t.Fatalf("the parent of the cancelled child = phase %s holding %+v, want it back at its work with nothing held",
				back.Phase, back.ChildrenWait)
		}
	})

	t.Run("the same delivery replayed after a restart moves nothing again", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		waitingParent(t, pool)
		seedMirrorChild(t, pool, cwChild, record.DoneStatus, cwParent)
		cwSeedLocalChild(t, pool, cwChild, phase.Implementing)

		engine := testEngine(config.DesignGateRootIssues, nil)
		applyFacts(t, pool, engine)("cancelled-close", cancelledChildClose(2))
		once := storedIssue(t, pool, cwParent)
		starts, messages := len(superviseRowsOf(t, pool, cwParent, "start")), len(roleMessagesOf(t, pool, cwParent))

		// A restart replays the delivery through a fresh engine, as the daemon's catch-up does.
		applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))("cancelled-close-replayed", cancelledChildClose(2))

		twice := storedIssue(t, pool, cwParent)
		if twice.Phase != once.Phase || twice.ChildrenWait != nil || twice.Generation != once.Generation {
			t.Fatalf("the replay moved the parent from %s to %s, holding %+v; want it left where the first delivery put it",
				once.Phase, twice.Phase, twice.ChildrenWait)
		}
		if got, want := len(superviseRowsOf(t, pool, cwParent, "start")), starts; got != want {
			t.Fatalf("the parent has %d start rows after the replay, want the %d of its one wake", got, want)
		}
		if got, want := len(roleMessagesOf(t, pool, cwParent)), messages; got != want {
			t.Fatalf("the parent has %d role messages after the replay, want the %d of its one wake", got, want)
		}
	})

	t.Run("a parent with another child open keeps waiting", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		waiting := waitingParent(t, pool)
		seedMirrorChild(t, pool, cwChild, record.DoneStatus, cwParent)
		seedMirrorChild(t, pool, cwOtherChild, "in_progress", cwParent)
		cwSeedLocalChild(t, pool, cwChild, phase.Implementing)

		applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))("cancelled-close", cancelledChildClose(2))

		back := storedIssue(t, pool, cwParent)
		if back.Phase != phase.AwaitingChildren || !sameChildrenWait(back.ChildrenWait, waiting.ChildrenWait) {
			t.Fatalf("the parent = phase %s holding %+v, want it still awaiting its open child", back.Phase, back.ChildrenWait)
		}
	})
}

func TestAChildThatItsParentClosesIsNoLongerStoppedForItsPod(t *testing.T) {
	t.Parallel()
	cancelled, folded := cancelledChildClose(2), cancelledChildClose(2)
	folded.CancelledCloseSeq, folded.FoldedCloseSeq = 0, 2
	for name, closed := range map[string]intake.DispatchIssue{"cancelled": cancelled, "folded": folded} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			waitingParent(t, pool)
			seedMirrorChild(t, pool, cwChild, record.DoneStatus, cwParent)
			cwSeedLocalChild(t, pool, cwChild, phase.Implementing)
			stopped := func() (stopped bool) {
				t.Helper()
				if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) (err error) {
					stopped, err = record.PodTriesStopped(ctx, tx, cwChild)
					return err
				}); err != nil {
					t.Fatal(err)
				}
				return stopped
			}
			if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
				return record.StopPodTries(ctx, tx, cwChild, time.Now())
			}); err != nil {
				t.Fatal(err)
			}
			if !stopped() {
				t.Fatal("the seeded stop of the child does not stand")
			}

			applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))("close", closed)

			if child := storedIssue(t, pool, cwChild); record.InWorkflow(child) || stopped() {
				t.Errorf("the closed child stands %s/%s and its pod is still stopped: %t; want it out of the workflow and a start allowed",
					child.Phase, child.Status, stopped())
			}
		})
	}
}
