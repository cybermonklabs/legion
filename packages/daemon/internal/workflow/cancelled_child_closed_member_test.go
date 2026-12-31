package workflow

import (
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

const (
	ccmClosed = "LEGION-211"
	ccmOpen   = "LEGION-212"
)

func ccmSeed(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	waitingParent(t, pool)
	seedMirrorChild(t, pool, cwChild, record.DoneStatus, cwParent)
	cwSeedLocalChild(t, pool, cwChild, phase.Implementing)
	cwSeedLocalChild(t, pool, cwOtherChild, phase.Implementing)
	child, closed := cwChild, ccmClosed
	seedMirrorChild(t, pool, ccmClosed, record.DoneStatus, cwChild)
	seedAt(t, pool, record.Issue{Key: ccmClosed, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: cwParent, Parent: &child, Project: "LEGION", Title: "closed member", Phase: phase.Done, Generation: 1,
		Status: record.DoneStatus, DispatchStatus: record.DoneStatus, Rank: "W", LastDispatchSeq: 1}, phase.Done)
	seedMirrorChild(t, pool, ccmOpen, "in_progress", ccmClosed)
	seedAt(t, pool, record.Issue{Key: ccmOpen, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: cwParent, Parent: &closed, Project: "LEGION", Title: "open member", Phase: phase.Implementing, Generation: 1,
		Status: "in_progress", DispatchStatus: "in_progress", Rank: "X", LastDispatchSeq: 1}, phase.Implementing)
	for _, key := range []string{cwChild, ccmClosed, ccmOpen, cwOtherChild} {
		seedWorkingClaim(t, pool, key, cwParent)
	}
	if before := ccClaimEnds(t, pool, []string{cwParent, cwChild, cwOtherChild, ccmClosed, ccmOpen}); len(before) != 0 {
		t.Fatalf("premise: requests that end work %v before the cancellation, want none", before)
	}
}

func ccmEnds(t *testing.T, pool *pgxpool.Pool, key string) map[string][]string {
	t.Helper()
	of := map[string][]string{}
	for at, ops := range ccClaimEnds(t, pool, []string{key}) {
		of[strings.TrimPrefix(at, key+"/")] = ops
	}
	return of
}

func ccmStopNotice(t *testing.T, apply func(string, intake.Fact) intake.Result, id string) {
	t.Helper()
	fact, _, err := intake.DecodeDispatchEvent("LEGION", ccmOpen, ccStopEvent(t, 700, ccmOpen, 2))
	if err != nil {
		t.Fatalf("decode the stop notice of %s: %v", ccmOpen, err)
	}
	if _, ok := fact.(intake.StopReached); !ok {
		t.Fatalf("the stop notice of %s decoded as %#v, want intake.StopReached", ccmOpen, fact)
	}
	apply(id, fact)
}

func requireNoStopWritten(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	for _, key := range []string{cwChild, ccmClosed, ccmOpen} {
		if got := issueRecord(t, pool, key); got.StoppedBy != "" {
			t.Errorf("%s is stopped by %q after the cancellation, want no stop written", key, got.StoppedBy)
		}
		if seen := ccStopsSeen(t, pool, key); len(seen) != 0 {
			t.Errorf("%s has stop receipts %v after the cancellation, want none", key, seen)
		}
	}
}

func requireClosedMemberUncut(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	if ends := ccmEnds(t, pool, ccmClosed); len(ends) != 0 {
		t.Errorf("the closed %s beneath the cancelled %s has requests that end its claims %v, want none", ccmClosed, cwChild, ends)
	}
	if got := issueRecord(t, pool, ccmClosed); got.Phase != phase.Done || got.Status != record.DoneStatus || got.StoppedBy != "" {
		t.Errorf("the closed %s stands %s/%s stopped by %q, want it left done", ccmClosed, got.Phase, got.Status, got.StoppedBy)
	}
}

func requireOpenMemberCutOnce(t *testing.T, pool *pgxpool.Pool, want ...string) {
	t.Helper()
	ends := ccmEnds(t, pool, ccmOpen)
	if len(ends) == 0 {
		t.Fatalf("the open %s beneath the closed %s has no request that ends its claims, want each cut", ccmOpen, ccmClosed)
	}
	for at, ops := range ends {
		if !slices.Equal(ops, want) {
			t.Errorf("the claim target %s of %s has requests %v that end its work, want %v", at, ccmOpen, ops, want)
		}
	}
}

// TestACancelledChildsCutPassesThroughAClosedMemberToTheOpenOneBeneath is Main's 8b ruling on
// leaveCancelledChild: the child's own cleanup stays, a member Dispatch shows done keeps its claims,
// the open member beneath it is cut once whether the cancellation or its own stop notice comes
// first, and the cancellation writes no stop.
func TestACancelledChildsCutPassesThroughAClosedMemberToTheOpenOneBeneath(t *testing.T) {
	t.Parallel()

	t.Run("the cancellation alone", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		ccmSeed(t, pool)
		apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))
		apply("cancelled-close", cancelledChildClose(2))
		cut := superviseRequests(t, pool, "issue_close")
		t.Logf("issue_close requests after the cancelled close: %v", cut)

		t.Run("the child's own cleanup", func(t *testing.T) {
			child := issueRecord(t, pool, cwChild)
			if record.InWorkflow(*child) || child.Status != record.DoneStatus || child.Phase != phase.Done {
				t.Errorf("the cancelled %s stands %s/%s, want it out of the workflow at done", cwChild, child.Phase, child.Status)
			}
			ends := ccmEnds(t, pool, cwChild)
			if len(ends) == 0 || cut[cwChild+"/implementer"] != 1 {
				t.Errorf("the cancelled %s's claims have requests %v (issue_close %v), want each closed once", cwChild, ends, cut)
			}
			for at, ops := range ends {
				if !slices.Equal(ops, []string{"issue_close"}) {
					t.Errorf("the claim target %s of the cancelled %s has %v, want one issue_close", at, cwChild, ops)
				}
			}
		})
		t.Run("the sibling not beneath the child", func(t *testing.T) {
			if ends := ccmEnds(t, pool, cwOtherChild); len(ends) != 0 {
				t.Errorf("the sibling %s, not beneath the child, has requests %v, want none", cwOtherChild, ends)
			}
		})
		t.Run("the closed member keeps its claims", func(t *testing.T) { requireClosedMemberUncut(t, pool) })
		t.Run("the open member beneath the closed one is cut once", func(t *testing.T) {
			requireOpenMemberCutOnce(t, pool, "issue_close")
		})
		t.Run("no stop is written", func(t *testing.T) { requireNoStopWritten(t, pool) })
	})

	t.Run("TREE's probe, with no Dispatch copy of the members beneath the child", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		waitingParent(t, pool)
		seedMirrorChild(t, pool, cwChild, record.DoneStatus, cwParent)
		cwSeedLocalChild(t, pool, cwChild, phase.Implementing)
		cwSeedLocalChild(t, pool, cwOtherChild, phase.Implementing)
		child, closed := cwChild, ccmClosed
		seedAt(t, pool, record.Issue{Key: ccmClosed, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
			Tree: cwParent, Parent: &child, Project: "LEGION", Title: "closed member", Phase: phase.Done, Generation: 1,
			Status: record.DoneStatus, DispatchStatus: record.DoneStatus, Rank: "W", LastDispatchSeq: 1}, phase.Done)
		seedAt(t, pool, record.Issue{Key: ccmOpen, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
			Tree: cwParent, Parent: &closed, Project: "LEGION", Title: "open member", Phase: phase.Implementing, Generation: 1,
			Status: "in_progress", DispatchStatus: "in_progress", Rank: "X", LastDispatchSeq: 1}, phase.Implementing)
		for _, key := range []string{cwChild, ccmClosed, ccmOpen, cwOtherChild} {
			seedWorkingClaim(t, pool, key, cwParent)
		}
		if before := superviseRequests(t, pool, "issue_close"); len(before) != 0 {
			t.Fatalf("premise: issue_close requests %v before the cancellation, want none", before)
		}

		apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))
		apply("cancelled-close", cancelledChildClose(2))

		cut := superviseRequests(t, pool, "issue_close")
		t.Logf("issue_close requests after the cancelled close: %v", cut)
		if cut[cwChild+"/implementer"] == 0 {
			t.Errorf("control: the cancelled child %s's implementer was not cut: %v", cwChild, cut)
		}
		if cut[cwOtherChild+"/implementer"] != 0 {
			t.Errorf("control: the sibling %s, not beneath the child, was cut: %v", cwOtherChild, cut)
		}
		if cut[ccmClosed+"/implementer"] != 0 {
			t.Errorf("the closed member %s beneath the cancelled child had its implementer cut: %v", ccmClosed, cut)
		}
		if got := cut[ccmOpen+"/implementer"]; got != 1 {
			t.Errorf("the open member %s beneath the closed one had its implementer cut %d times, want once: %v", ccmOpen, got, cut)
		}
		requireNoStopWritten(t, pool)
	})

	t.Run("the cancellation, then the open member's own stop notice", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		ccmSeed(t, pool)
		apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))
		apply("cancelled-close", cancelledChildClose(2))
		requireNoStopWritten(t, pool)
		ccmStopNotice(t, apply, "stop-"+ccmOpen)
		ccmStopNotice(t, apply, "stop-"+ccmOpen+"-replayed")

		requireClosedMemberUncut(t, pool)
		requireOpenMemberCutOnce(t, pool, "issue_close", "end_session")
		if got := issueRecord(t, pool, ccmOpen); got.StoppedBy != cwChild || record.InWorkflow(*got) {
			t.Errorf("%s stands %s/%s stopped by %q after its notice, want its notice's stop", ccmOpen, got.Phase, got.Status, got.StoppedBy)
		}
	})

	t.Run("the open member's own stop notice, then the cancellation", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		ccmSeed(t, pool)
		apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))
		ccmStopNotice(t, apply, "stop-"+ccmOpen)
		noticed := ccmEnds(t, pool, ccmOpen)
		apply("cancelled-close", cancelledChildClose(2))

		requireClosedMemberUncut(t, pool)
		requireOpenMemberCutOnce(t, pool, "end_session")
		t.Logf("requests that end the work of %s: after its notice %v, after the cancellation %v", ccmOpen, noticed, ccmEnds(t, pool, ccmOpen))
		for _, key := range []string{cwChild, ccmClosed} {
			if got := issueRecord(t, pool, key); got.StoppedBy != "" {
				t.Errorf("%s is stopped by %q, want no stop written", key, got.StoppedBy)
			}
		}
	})
}
