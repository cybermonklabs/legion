package workflow

import (
	"slices"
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

func TestAPersonsDoneClosesAndSaysWhatWaited(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, claim.RoleTester)
	rig.seedRoot(phase.Merging, "retro")
	rig.mergeRoot()
	rig.seedCheck(waitRoot, waitGeneration, waitRootMerge, "")
	rig.read(waitRoot, answerOf(waitRoot, nil, noResult("c-after", waitRootMerge)))
	defect := rig.seedDefect(waitRoot, "the retro found the cache key unchecked")

	rig.fact(intake.DispatchIssue{Key: waitRoot, ResolvedRepo: waitRepo, Seq: 2, Type: "issue.closed", Status: "done", Title: "root", Rank: "U"})
	if got := issueAt(t, rig.pool, waitRoot); got != phase.Done {
		t.Fatalf("%s stands at %s after a person's done, want done", waitRoot, got)
	}
	messages := messageBodies(t, rig.pool)
	if len(messages) != 1 || !strings.Contains(messages[0], "c-after") || !strings.Contains(messages[0], "production check") {
		t.Fatalf("messages = %q, want one naming the check and the production check the close waited for", messages)
	}
	var reason string
	if err := rig.pool.QueryRow(t.Context(), "select withdraw_reason from defects where id = $1", defect).Scan(&reason); err != nil || reason != "closed_by_person" {
		t.Fatalf("the defect's withdrawal = %q, %v; want closed_by_person", reason, err)
	}
	if check := productionCheck(t, rig.pool, waitRoot); check == nil || !check.Open() {
		t.Fatalf("the production check = %+v, want it open still", check)
	}
	if rig.issue(waitRoot).ClosedOnChecksAt != nil {
		t.Fatalf("a person's close is marked as a close on the checks")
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

func mergedChildWithTwoArchitects(t *testing.T) *waitRig {
	t.Helper()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Implementing, "in_progress")
	rig.seedChild(waitChild, phase.Merging, "retro")
	seedArchitectClaim(t, rig.pool, waitRoot)
	childArchitect, err := claim.NewToken("legion", waitChild, claim.RoleArchitect)
	if err != nil {
		t.Fatalf("the architect token of %s: %v", waitChild, err)
	}
	if _, err := rig.pool.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, 'LEGION', $2, $3, 'architect', 1, 'session-child-architect', '', 'working', 0, 0, 0, 0)`,
		string(childArchitect), waitRoot, waitChild); err != nil {
		t.Fatalf("seed the architect claim of %s: %v", waitChild, err)
	}
	rig.mergeChild()
	return rig
}

func TestTheChildsOwnArchitectsDoneOnAMergedChildIsSetBack(t *testing.T) {
	t.Parallel()
	rig := mergedChildWithTwoArchitects(t)
	rig.fact(intake.DispatchIssue{Key: waitChild, Seq: 2, Type: "issue.closed", Status: "done", Title: waitChild, Parent: waitRoot, Rank: "V",
		ActorSession: "session-child-architect"})
	rig.stands(waitChild, phase.Verifying, "testing")
	if got := rig.statusWrites(waitChild, "testing"); got != 2 {
		t.Fatalf("the child's testing writes = %d, want the entry's and the set-back's", got)
	}
	onChild, onRoot := noticesOfKind(t, rig.pool, waitChild, "close-waits"), noticesOfKind(t, rig.pool, waitRoot, "close-waits")
	if len(onChild) != 1 || len(onRoot) != 0 {
		t.Fatalf("close-waits notices on %s = %+v and on %s = %+v, want only the set-back on the writer's issue",
			waitChild, onChild, waitRoot, onRoot)
	}
}

func TestTheOwningArchitectsDoneOnAMergedChildClosesIt(t *testing.T) {
	t.Parallel()
	rig := mergedChildWithTwoArchitects(t)
	rig.fact(intake.DispatchIssue{Key: waitChild, Seq: 2, Type: "issue.closed", Status: "done", Title: waitChild, Parent: waitRoot, Rank: "V",
		ActorSession: "session-architect", SessionProven: true})
	if got := rig.issue(waitChild); got.Phase != phase.Done || got.NextChange != 0 {
		t.Fatalf("%s after its owning architect's done stands in %s with change %d, want done", waitChild, got.Phase, got.NextChange)
	}
	if got := rig.statusWrites(waitChild, "testing"); got != 0 {
		t.Fatalf("the child's testing writes = %d, want none: the done drops the entry's write and nothing sets it back", got)
	}
	onChild, onRoot := noticesOfKind(t, rig.pool, waitChild, "close-waits"), noticesOfKind(t, rig.pool, waitRoot, "close-waits")
	if len(onChild) != 0 || len(onRoot) != 0 {
		t.Fatalf("close-waits notices on %s = %+v and on %s = %+v, want none: nothing was set back", waitChild, onChild, waitRoot, onRoot)
	}
	closed := "Session session-architect closed " + waitChild + " before the checks of its goal closed it."
	messages := messageBodies(t, rig.pool)
	if !slices.ContainsFunc(messages, func(body string) bool { return strings.HasPrefix(body, closed) }) ||
		slices.ContainsFunc(messages, func(body string) bool { return strings.Contains(body, "A person closed") }) {
		t.Fatalf("messages = %q, want one that starts %q and none that credits a person", messages, closed)
	}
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

func TestCloseRootRefusesARootWhosePullRequestMerged(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Admitted, "todo")
	if _, err := rig.pool.Exec(t.Context(), `update issues set next_change = generation, next_changes = 1 where key = $1`, waitRoot); err != nil {
		t.Fatalf("open %s's next change: %v", waitRoot, err)
	}
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		_, err := record.NewStore().PutMergeSnapshot(t.Context(), tx, waitRoot, record.Merge{Number: waitRootNumber, Head: headOne, SHA: waitRootMerge,
			Base: "main", Repo: waitRepo, MergedAt: waitMergedAt})
		return err
	})
	result := rig.fact(intake.CloseRoot{Issue: waitRoot, Reason: "moot", Generation: waitGeneration})
	if code := refusalCode(result); code != "CLOSE_AFTER_MERGE" {
		t.Fatalf("close_root's answer = %q, want CLOSE_AFTER_MERGE", code)
	}
	rig.stands(waitRoot, phase.Admitted, "todo")
}

func TestTheStatusRepairWritesTestingForVerifying(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Merging, "retro")
	rig.mergeRoot()
	rig.ranOut(waitRoot, "dispatch_status")
	rig.fact(intake.ControllerTick{})
	if got := rig.statusWrites(waitRoot, "testing"); got != 1 || rig.firstID(waitRoot, "dispatch_status", "observedStatus", "retro") == 0 {
		t.Fatalf("the repair's testing writes = %d, want one over retro", got)
	}
	if got := rig.statusWrites(waitRoot, "done"); got != 0 {
		t.Fatalf("the repair's done writes = %d, want none", got)
	}
}
