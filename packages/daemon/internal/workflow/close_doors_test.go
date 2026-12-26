package workflow

import (
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestARestartBetweenTheMergeAndTheFirstReadLosesNothing(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Merging, "retro")
	rig.mergeRoot()
	rig.fact(intake.DaemonBooted{Boot: 2})
	rig.stands(waitRoot, phase.Verifying, "testing")
	if got := rig.rows(waitRoot, "close_read"); got != 1 {
		t.Fatalf("close_read rows after the boot = %d, want the one the merge queued", got)
	}
	if got := rig.statusWrites(waitRoot, "done"); got != 0 {
		t.Fatalf("done status writes after the boot = %d, want none", got)
	}
	rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
	closedOnChecks(t, rig, waitRoot)
}

func TestAMergeInAParkedTreeWaitsForItsChecks(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Implementing, "in_progress")
	rig.seedChild(waitChild, phase.Merging, "retro")
	rig.fact(intake.DispatchIssue{Key: waitRoot, Seq: 2, Type: "issue.updated", Status: "backlog", Title: "root", Rank: "U"})
	if !rig.issue(waitRoot).Lingers() {
		t.Fatalf("the parked root does not linger")
	}
	rig.mergeChild()
	rig.stands(waitChild, phase.Verifying, "testing")
	if got := noticesOfKind(t, rig.pool, waitChild, "child-closed"); len(got) != 0 {
		t.Fatalf("child-closed notices = %+v, want none: the member waits for its checks", got)
	}
	if got := rig.rows(waitChild, "close_read"); got != 1 {
		t.Fatalf("close_read rows of the member = %d, want one", got)
	}
}

// A done nobody but the daemon is waiting for closes the issue, says what its close waited for
// and ends what it may end. The close names its own actor now, and the reason it withdraws under
// follows that actor: a person's done withdraws as closed_by_person, and a done Dispatch names
// nobody for withdraws as closed_out_of_workflow, since the daemon cannot call it a person's.
// Everything else the close does is the same for both.
func TestAPersonsDoneClosesAndSaysWhatWaited(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, person, opening, reason string
	}{
		{name: "a person's done", person: "a-person", opening: "A person closed " + waitRoot,
			reason: record.DefectClosedByPerson},
		{name: "a done Dispatch names nobody for", opening: "An actor Dispatch did not name closed " + waitRoot,
			reason: record.DefectClosedOutOfWorkflow},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, claim.RoleTester)
			rig.seedRoot(phase.Merging, "retro")
			rig.mergeRoot()
			rig.seedCheck(waitRoot, waitGeneration, waitRootMerge, "")
			rig.read(waitRoot, answerOf(waitRoot, nil, noResult("c-after", waitRootMerge)))
			defect := rig.seedDefect(waitRoot, "the retro found the cache key unchecked")

			rig.fact(intake.DispatchIssue{Key: waitRoot, ResolvedRepo: waitRepo, Seq: 2, Type: "issue.closed", Status: "done",
				Title: "root", Rank: "U", PersonActor: tc.person})
			if got := issueAt(t, rig.pool, waitRoot); got != phase.Done {
				t.Fatalf("%s stands at %s after %s, want done", waitRoot, got, tc.name)
			}
			messages := messageBodies(t, rig.pool)
			if len(messages) != 1 || !strings.HasPrefix(messages[0], tc.opening) || !strings.Contains(messages[0], "c-after") ||
				!strings.Contains(messages[0], "production check") {
				t.Fatalf("messages = %q, want one opening %q and naming the check and the production check the close waited for",
					messages, tc.opening)
			}
			var reason string
			if err := rig.pool.QueryRow(t.Context(), "select withdraw_reason from defects where id = $1", defect).Scan(&reason); err != nil ||
				reason != tc.reason {
				t.Fatalf("the defect's withdrawal after %s = %q, %v; want %s", tc.name, reason, err, tc.reason)
			}
			if check := productionCheck(t, rig.pool, waitRoot); check == nil || !check.Open() {
				t.Fatalf("the production check = %+v, want it open still", check)
			}
			if rig.issue(waitRoot).ClosedOnChecksAt != nil {
				t.Fatalf("%s is marked as a close on the checks", tc.name)
			}
		})
	}
}

func TestAPersonsDoneOnAMergedChildSuspendsItsPodOnce(t *testing.T) {
	t.Parallel()
	personsDone := func(rig *waitRig) {
		rig.t.Helper()
		rig.fact(intake.DispatchIssue{Key: waitChild, Seq: 2, Type: "issue.closed", Status: "done", Title: waitChild, Parent: waitRoot, Rank: "V"})
		if got := issueAt(rig.t, rig.pool, waitChild); got != phase.Done {
			rig.t.Fatalf("%s stands at %s after a person's done, want done", waitChild, got)
		}
	}
	merged := func(t *testing.T) *waitRig {
		t.Helper()
		rig := newWaitRig(t, claim.RoleTester)
		rig.seedRoot(phase.Implementing, "in_progress")
		rig.seedChild(waitChild, phase.Merging, "retro")
		rig.mergeChild()
		rig.read(waitChild, answerOf(waitChild, nil, noResult("c-after", waitChildMerge)))
		return rig
	}
	t.Run("its check closed in verifying", func(t *testing.T) {
		rig := merged(t)
		rig.report(waitChild, 1, "pass", "the check passed in production", nil)
		if got := issueSuspensions(t, rig.pool, waitChild); len(got) != 0 {
			t.Fatalf("suspensions at the check's close in verifying = %+v, want none", got)
		}
		personsDone(rig)
		if got := issueSuspensions(t, rig.pool, waitChild); len(got) != 1 {
			t.Fatalf("suspensions after the person's done = %+v, want one", got)
		}
	})
	t.Run("its check still open", func(t *testing.T) {
		rig := merged(t)
		personsDone(rig)
		if got := issueSuspensions(t, rig.pool, waitChild); len(got) != 0 {
			t.Fatalf("suspensions after the person's done = %+v, want none while the check runs", got)
		}
		rig.report(waitChild, 1, "pass", "the check passed in production", nil)
		if got := issueSuspensions(t, rig.pool, waitChild); len(got) != 1 {
			t.Fatalf("suspensions after the check's close = %+v, want one", got)
		}
	})
}

func TestAnArchitectsDoneOnAnUnmergedChildDropsIt(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Implementing, "in_progress")
	rig.seedChild(waitChild, phase.Implementing, "in_progress")
	seedArchitectClaim(t, rig.pool, waitRoot)
	rig.fact(intake.DispatchIssue{Key: waitChild, Seq: 2, Type: "issue.closed", Status: "done", Title: waitChild, Parent: waitRoot, Rank: "V",
		ActorSession: "session-architect"})
	if got := rig.issue(waitChild).Phase; got != phase.Done {
		t.Fatalf("the unmerged child stands at %s, want done", got)
	}
}

func TestAnArchitectsDoneOnAChildRunAgainAfterAMergeDropsIt(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Implementing, "in_progress")
	rig.seedChild(waitChild, phase.Implementing, "in_progress")
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		_, err := record.NewStore().PutMergeSnapshot(t.Context(), tx, waitChild, record.Merge{Number: 41, Head: headOne, SHA: waitChildMerge,
			Base: "main", Repo: waitRepo, MergedAt: waitMergedAt.Add(-time.Hour)})
		return err
	})
	seedArchitectClaim(t, rig.pool, waitRoot)
	rig.fact(intake.DispatchIssue{Key: waitChild, Seq: 2, Type: "issue.closed", Status: "done", Title: waitChild, Parent: waitRoot, Rank: "V",
		ActorSession: "session-architect"})
	if got := rig.issue(waitChild).Phase; got != phase.Done {
		t.Fatalf("the child run again stands at %s, want done: its own generation's work has not merged", got)
	}
	if notices := noticesOfKind(t, rig.pool, waitChild, "close-waits"); len(notices) != 0 {
		t.Fatalf("close-waits notices = %+v, want none: nothing of its generation merged", notices)
	}
}

func TestTheCurrentPullRequestsMergeReplacesAnEarlierSnapshotWithNoMergedAt(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Merging, "retro")
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		_, err := record.NewStore().PutMergeSnapshot(t.Context(), tx, waitRoot, record.Merge{Number: 41, Head: headTwo, SHA: waitLaterMerge,
			Base: "main", Repo: waitRepo, MergedAt: waitMergedAt.Add(-24 * time.Hour)})
		return err
	})
	rig.fact(intake.PullRequestMerged{Repo: waitRepo, Number: waitRootNumber, MergeSHA: waitRootMerge, HeadSHA: headOne})
	if merge := rig.issue(waitRoot).Merge; merge.Number != waitRootNumber || merge.SHA != waitRootMerge {
		t.Fatalf("the root's merge snapshot after its pull request merged = %+v, want #%d at %s: the current pull request's merge is the newest",
			merge, waitRootNumber, waitRootMerge)
	}
	rig.stands(waitRoot, phase.Verifying, "testing")
}
