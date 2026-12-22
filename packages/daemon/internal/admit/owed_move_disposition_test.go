package admit

import (
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const (
	finalLingerMember = "LEGION-501"
	finalLingerMerger = "LEGION-502"
	finalLingerPR     = 42
)

func finalLingerRoot(t *testing.T, pool *pgxpool.Pool, status string) record.Issue {
	t.Helper()
	root := closedRoot(closedTree, 4)
	root.Status, root.DispatchStatus = status, status
	root.LingerUntil = new(fixedNow.Add(time.Hour))
	putIssue(t, pool, root)
	return root
}

func finalLingerDeadline(t *testing.T, pool *pgxpool.Pool, root record.Issue) {
	t.Helper()
	root.LingerUntil = new(fixedNow.Add(-time.Minute))
	putIssue(t, pool, root)
}

func finalLingerOldRun(t *testing.T, pool *pgxpool.Pool, key string, role claim.Role) record.Run {
	t.Helper()
	runs := openRuns(t, pool, key)
	if len(runs) != 1 || runs[0].Role != role || holdsSlot(t, pool, key) {
		t.Fatalf("premise: %s has runs %+v; want one open %s run and no admission slot", key, runs, role)
	}
	return runs[0]
}

func TestOwedImplementerResumesAfterLingerDeadlineBeforeClose(t *testing.T) {
	t.Parallel()
	const member = finalLingerMember
	pool := migratedPool(t)
	admission := quiet(t, 2)
	seedOpenTree(t, pool, liveTree)
	root := finalLingerRoot(t, pool, record.DoneStatus)
	putIssue(t, pool, mnwIssue(member, closedTree, new(closedTree), phase.Implementing, "in_progress", 2))
	seedOwnersPlan(t, pool, member, closedTree, 2, record.PlanTask{State: record.TaskRunning})
	old := finalLingerOldRun(t, pool, member, claim.RoleImplementer)
	endOpenRuns(t, pool, member)

	oweMoveDuringLinger(t, pool, admission, member)
	if got, open, starts := issue(t, pool, member), openRuns(t, pool, member), startsOf(t, pool, member); got.Phase != phase.Implementing || len(open) != 0 || len(starts) != 0 {
		t.Fatalf("premise: %s at %s has runs %+v and starts %+v; want implementing with its old run ended and no new start", member, got.Phase, open, starts)
	}
	finalLingerDeadline(t, pool, root)
	applyUnsettled(t, pool, "catch-up", "unrelated-after-deadline", intake.CatchUpApplied{Issue: "LEGION-999"}, admission.engine)

	if got := issue(t, pool, member); got.Tree != liveTree || got.Generation != 2 || got.Phase != phase.Implementing {
		t.Fatalf("%s after the unrelated fact = %s at %s generation %d; want implementing in %s at generation 2 before close", member, got.Tree, got.Phase, got.Generation, liveTree)
	}
	before := startsOf(t, pool, member)
	var replacement record.Run
	if len(before) == 0 {
		t.Errorf("%s moved after the deadline but before close with no tasked implementer start", member)
	} else if len(before) != 1 {
		t.Errorf("%s has %d starts before close, want only the implementer's task", member, len(before))
	} else {
		replacement = owedLingerReplacement(t, pool, member, old, phase.Implementing)
	}

	applyFact(t, pool, admission, "close-after-implementer-moved", intake.LingerExpired{Issue: root.Key, Generation: root.Generation})
	if starts := startsOf(t, pool, member); len(starts) != len(before) {
		t.Errorf("source close changed %s's starts from %d to %d; it must not start the moved worker again", member, len(before), len(starts))
	}
	closed := false
	for _, row := range effects(t, pool) {
		if remove, ok := row.payload.(record.WorkspaceRemove); ok && row.issue == root.Key && remove.Tree == root.Key && remove.Linger == root.Generation {
			closed = true
		}
	}
	if !closed {
		t.Fatalf("the source close did not queue cleanup for %s at generation %d", root.Key, root.Generation)
	}
	if len(before) == 1 {
		if joined := joinedNotices(t, pool, member); len(joined) != 1 {
			t.Errorf("%s got placement notices %q, want one move before the source close", member, joined)
		}
		if runs := openRuns(t, pool, member); len(runs) != 1 || runs[0].Ref != replacement.Ref {
			t.Errorf("source close left %s's open runs %+v; want its same destination run %v", member, runs, replacement.Ref)
		}
	}
	finalLingerHandOver(t, pool, root, member, false)
}

// An unrelated fact after the deadline must not move a subtree whose merger
// can still land its open pull request. Only the close may end that old run.
func finalLingerMoveParkedSubtree(t *testing.T, status string) *pgxpool.Pool {
	t.Helper()
	pool := migratedPool(t)
	admission := quiet(t, 3)
	seedOpenTree(t, pool, liveTree)
	root := finalLingerRoot(t, pool, status)
	putIssue(t, pool, mnwIssue(finalLingerMember, closedTree, new(closedTree), phase.Implementing, "in_progress", 2))
	putIssue(t, pool, mnwIssue(finalLingerMerger, closedTree, new(string(finalLingerMember)), phase.Merging, "retro", 3))
	rcPullRequest(t, pool, finalLingerMerger, finalLingerPR)
	old := finalLingerOldRun(t, pool, finalLingerMerger, claim.RoleMerger)
	if !old.PullRequest.Names("acme/widgets", finalLingerPR) {
		t.Fatalf("premise: %s's old merger names %v, want acme/widgets#%d", finalLingerMerger, old.PullRequest, finalLingerPR)
	}
	oweMoveDuringLinger(t, pool, admission, finalLingerMember)

	finalLingerDeadline(t, pool, root)
	applyUnsettled(t, pool, "catch-up", "unrelated-before-close", intake.CatchUpApplied{Issue: "LEGION-999"}, admission.engine)
	if member, merger, open := issue(t, pool, finalLingerMember), issue(t, pool, finalLingerMerger), openRuns(t, pool, finalLingerMerger); member.Tree != closedTree || merger.Tree != closedTree || len(open) != 1 || open[0].Ref != old.Ref {
		t.Fatalf("before actual close, member and merger are in %s and %s with merger runs %+v; want both still in %s with the old merger run", member.Tree, merger.Tree, open, closedTree)
	}
	if starts := startsOf(t, pool, finalLingerMerger); len(starts) != 0 {
		t.Fatalf("before actual close %s got starts %+v; want no replacement for its still-open run", finalLingerMerger, starts)
	}
	applyFact(t, pool, admission, "close-over-parked-subtree", intake.LingerExpired{Issue: root.Key, Generation: root.Generation})
	applyFact(t, pool, admission, "after-parked-transfer", intake.ControllerTick{})
	inTx(t, pool, func(tx pgx.Tx) {
		ended, found, err := record.NewStore().Run(t.Context(), tx, old.Ref)
		if err != nil || !found || ended.Mark != record.RunEnded {
			t.Errorf("the close left old merger run %v with mark %s, found %t, error %v; want it ended", old.Ref, ended.Mark, found, err)
		}
	})

	got := issue(t, pool, finalLingerMember)
	if got.Tree != liveTree || got.Generation != 2 || got.Phase != phase.Implementing || got.Status != status {
		t.Errorf("regular work %s after %s close = %s at %s (%s), generation %d; want paused at implementing (%s) in %s at generation 2", got.Key, status, got.Tree, got.Phase, got.Status, got.Generation, status, liveTree)
	}
	if runs, starts := openRuns(t, pool, got.Key), startsOf(t, pool, got.Key); len(runs) != 0 || len(starts) != 0 {
		t.Errorf("paused implementer %s has open runs %+v and starts %+v after %s close; want neither", got.Key, runs, starts, status)
	}
	if merger := issue(t, pool, finalLingerMerger); merger.Tree != liveTree || merger.Generation != 3 || merger.Phase != phase.Merging || merger.Status != "retro" || intake.ParentKey(merger.Parent) != finalLingerMember {
		t.Fatalf("merger after %s close = %s at %s (%s), generation %d under %s; want active in %s at generation 3 under %s", status, merger.Tree, merger.Phase, merger.Status, merger.Generation, intake.ParentKey(merger.Parent), liveTree, finalLingerMember)
	}
	if run := owedLingerReplacement(t, pool, finalLingerMerger, old, phase.Merging); !run.PullRequest.Names("acme/widgets", finalLingerPR) {
		t.Fatalf("replacement merger names %v, want acme/widgets#%d", run.PullRequest, finalLingerPR)
	}
	if starts := startsOf(t, pool, finalLingerMerger); len(starts) != 1 {
		t.Errorf("%s has %d total starts after close, want only the one replacement merger start", finalLingerMerger, len(starts))
	}
	if joined := joinedNotices(t, pool, finalLingerMember); len(joined) != 1 {
		t.Errorf("%s got placement notices %q, want one subtree move", finalLingerMember, joined)
	}
	finalLingerHandOver(t, pool, root, finalLingerMember, false)
	finalLingerHandOver(t, pool, root, finalLingerMerger, false)
	return pool
}

func TestOwedTriageMoveRestartsOnlyItsMerger(t *testing.T) {
	t.Parallel()
	finalLingerMoveParkedSubtree(t, "triage")
}

func TestOwedParkedMoveNoticeDistinguishesItsMergerFromPausedWork(t *testing.T) {
	t.Parallel()
	pool := finalLingerMoveParkedSubtree(t, "backlog")
	var reasons []string
	for _, row := range controllerNotices(t, pool) {
		notice := row.payload.(record.ControllerNotice)
		if notice.Kind == record.TreeMemberMovedNotice {
			if row.issue != finalLingerMember {
				t.Errorf("parked transfer notice is on %s, want the moving member %s", row.issue, finalLingerMember)
			}
			reasons = append(reasons, notice.Reason)
		}
	}
	if len(reasons) != 1 {
		t.Fatalf("controller got parked transfer notices %q, want one", reasons)
	}
	reason := reasons[0]
	var restarted, paused bool
	for _, sentence := range strings.Split(reason, ". ") {
		text := strings.ToLower(sentence)
		if strings.Contains(sentence, finalLingerMerger) {
			if strings.Contains(text, "merg") && (strings.Contains(text, "restarted") || strings.Contains(text, "resumed") || strings.Contains(text, "started again")) {
				restarted = true
			}
			if strings.Contains(text, "set ") && strings.Contains(text, "to todo") && !strings.Contains(text, "do not") {
				t.Errorf("controller is told to set an already restarted merger to todo: %q", sentence)
			}
		}
		if strings.Contains(text, "any issue to todo") {
			t.Errorf("controller should only consider setting paused issues to todo: %q", sentence)
		}
		paused = paused || strings.Contains(text, "paused")
	}
	if !strings.Contains(reason, closedTree) || !strings.Contains(reason, liveTree) || !restarted || !paused {
		t.Errorf("controller got %q; want both trees named, %s identified as the restarted merger, and other work described as paused", reason, finalLingerMerger)
	}
}

func TestOwedAcceptingMoveGivesItsOwnerAUsableAcceptance(t *testing.T) {
	t.Parallel()
	const member = finalLingerMember
	pool := migratedPool(t)
	admission := quiet(t, 2)
	seedOpenTree(t, pool, liveTree)
	root := finalLingerRoot(t, pool, record.DoneStatus)
	putIssue(t, pool, mnwIssue(member, closedTree, new(closedTree), phase.Accepting, "needs_review", 2))
	rcPullRequest(t, pool, member, finalLingerPR)
	owner := putWorkerClaim(t, pool, closedTree, member, claim.RoleArchitect, 2, supervise.StateSuspended, supervise.SuspendedByDaemon)
	old := finalLingerOldRun(t, pool, member, claim.RoleArchitect)
	oldEntry := openStepOf(t, pool, member)
	if old.Claim != owner || oldEntry.Starts == 0 {
		t.Fatalf("premise: old acceptance has claim %s and entry %+v; want stored owner %s and a real entry", old.Claim, oldEntry, owner)
	}
	oweMoveDuringLinger(t, pool, admission, member)
	expireOwedMoveLinger(t, pool, admission)

	got := issue(t, pool, member)
	if got.Tree != liveTree || got.Generation != 2 || got.Phase != phase.Accepting {
		t.Fatalf("%s after close = %s at %s generation %d; want accepting in %s at generation 2", member, got.Tree, got.Phase, got.Generation, liveTree)
	}
	launch := finalLingerArchitectStart(t, pool, got, owner, phase.Accepting)
	if starts := startsOf(t, pool, member); len(starts) != 1 || starts[0].role != claim.RoleArchitect {
		t.Errorf("accepting %s got starts %+v; want one wake for its owner and no phase worker", member, starts)
	}
	open := openRuns(t, pool, member)
	if len(open) != 1 || open[0].Ref == old.Ref || open[0].Ref.Task() != old.Ref.Task() || open[0].Ref.Place() != old.Ref.Place() || open[0].Claim != owner {
		t.Fatalf("moved acceptance %s has open runs %+v; want a replacement acceptance for the same task under %s", member, open, owner)
	}
	entry := openStepOf(t, pool, member)
	if entry.Place != open[0].Ref.Place() || entry.Starts != open[0].Ref.Starts() {
		t.Fatalf("%s's signing entry = %+v; want the open acceptance %v", member, entry, open[0].Ref)
	}
	if notices := gateNotices(t, pool, member, record.OwnerStepNotice); len(notices) != 0 {
		t.Errorf("%s got owner steps before its architect's ready: %+v", member, notices)
	}
	// The outbox owns launching the claim; this is the observation it returns to workflow.
	ready := intake.ClaimReady{Issue: member, Role: claim.RoleArchitect, Launch: launch}
	pwApplied(t, pool, admission, "supervise", "receiving-architect-ready", ready)
	if result := pwApply(t, pool, admission, "supervise", "receiving-architect-ready", ready); !result.Duplicate {
		t.Errorf("redelivery of the architect's ready was not recognized: %+v", result)
	}
	wantNotice := open[0].Ref.Notice()
	if notices := gateNotices(t, pool, member, record.OwnerStepNotice); len(notices) != 1 || notices[0].OwnerStep == nil || *notices[0].OwnerStep != wantNotice ||
		notices[0].Phase != phase.Accepting || !strings.Contains(notices[0].Reason, member) || !strings.Contains(notices[0].Reason, "acme/widgets#42") {
		t.Errorf("ready of %s's owner got owner steps %+v; want one usable acceptance task for entry %+v and acme/widgets#42", member, notices, wantNotice)
	}
	applyFact(t, pool, admission, "after-accepting-move", intake.ControllerTick{})
	if starts := startsOf(t, pool, member); len(starts) != 1 || starts[0].role != claim.RoleArchitect {
		t.Errorf("accepting %s got starts %+v after ready and redelivery; want only the original owner wake", member, starts)
	}
	inTx(t, pool, func(tx pgx.Tx) {
		fact := intake.SignOff{Issue: member, By: owner, Generation: got.Generation, Entry: entry}
		refusal, _, err := admission.engine.SignOffRefusal(t.Context(), tx, fact)
		if err != nil || refusal != nil {
			t.Errorf("owner cannot sign off %s's new entry %+v: refusal %v, error %v", member, entry, refusal, err)
		}
		fact.Entry = oldEntry
		refusal, _, err = admission.engine.SignOffRefusal(t.Context(), tx, fact)
		if err != nil || refusal == nil || refusal.Code != "SIGNOFF_STALE_ENTRY" {
			t.Errorf("old entry %+v of %s got refusal %v, error %v; want SIGNOFF_STALE_ENTRY", oldEntry, member, refusal, err)
		}
		fact.By, fact.Entry = architectClaim(t, closedTree), entry
		refusal, _, err = admission.engine.SignOffRefusal(t.Context(), tx, fact)
		if err != nil || refusal == nil || refusal.Code != "ISSUE_OUTSIDE_TREE" {
			t.Errorf("source architect signing off %s's destination entry got refusal %v, error %v; want ISSUE_OUTSIDE_TREE", member, refusal, err)
		}
	})
	finalLingerHandOver(t, pool, root, member, false)
}

func TestOwedMergerMoveWakesItsKeptArchitectWithoutGivingItThePhase(t *testing.T) {
	t.Parallel()
	const member = finalLingerMember
	pool := migratedPool(t)
	admission := quiet(t, 2)
	seedOpenTree(t, pool, liveTree)
	root := finalLingerRoot(t, pool, record.DoneStatus)
	putIssue(t, pool, mnwIssue(member, closedTree, new(closedTree), phase.Merging, "retro", 2))
	rcPullRequest(t, pool, member, finalLingerPR)
	owner := putWorkerClaim(t, pool, closedTree, member, claim.RoleArchitect, 2, supervise.StateSuspended, supervise.SuspendedByDaemon)
	old := finalLingerOldRun(t, pool, member, claim.RoleMerger)
	if old.Claim == owner || !old.PullRequest.Names("acme/widgets", finalLingerPR) {
		t.Fatalf("premise: old merger has claim %s and pull request %v; want the worker, not %s, on acme/widgets#%d", old.Claim, old.PullRequest, owner, finalLingerPR)
	}
	oweMoveDuringLinger(t, pool, admission, member)
	expireOwedMoveLinger(t, pool, admission)

	got := issue(t, pool, member)
	if got.Tree != liveTree || got.Generation != 2 || got.Phase != phase.Merging {
		t.Fatalf("%s after close = %s at %s generation %d; want merging in %s at generation 2", member, got.Tree, got.Phase, got.Generation, liveTree)
	}
	replacement := owedLingerReplacement(t, pool, member, old, phase.Merging)
	if replacement.Claim != old.Claim || !replacement.PullRequest.Names("acme/widgets", finalLingerPR) {
		t.Errorf("replacement merge run = %+v; want the same merger %s, not the architect, on acme/widgets#%d", replacement, old.Claim, finalLingerPR)
	}
	finalLingerArchitectStart(t, pool, got, owner, "")
	applyFact(t, pool, admission, "after-merger-move", intake.ControllerTick{})
	if runs := openRuns(t, pool, member); len(runs) != 1 || runs[0].Ref != replacement.Ref {
		t.Errorf("a later tick changed %s's merge run to %+v; want the same destination run %v", member, runs, replacement.Ref)
	}
	if starts := startsOf(t, pool, member); len(starts) != 2 {
		t.Errorf("%s got %d starts; want one merger task and one wake of the kept architect", member, len(starts))
	}
	finalLingerHandOver(t, pool, root, member, false)
}

func finalLingerArchitectStart(t *testing.T, pool *pgxpool.Pool, member record.Issue, owner claim.Token, at phase.Phase) uint64 {
	t.Helper()
	var launch uint64
	inTx(t, pool, func(tx pgx.Tx) {
		run, err := record.NewStore().RoleRun(t.Context(), tx, owner, member, claim.RoleArchitect)
		if err != nil || run.Claim == nil {
			t.Fatalf("read stored architect %s of %s: claim %+v, error %v", owner, member.Key, run.Claim, err)
		}
		if run.Claim.Session == "" {
			t.Fatalf("%s's stored architect %s holds no session to resume", member.Key, owner)
		}
		launch = run.Claim.Launch + 1
		var starts []record.SuperviseRequest
		for _, row := range run.Queued {
			if row.Request.Op == "start" {
				starts = append(starts, row.Request)
			}
		}
		if len(starts) != 1 {
			t.Errorf("%s's kept architect %s got starts %+v in %s; want one start", member.Key, owner, starts, liveTree)
			return
		}
		start := starts[0]
		if start.Tree != liveTree || start.Generation != member.Generation || start.Phase != at || start.News ||
			start.Task != "" || start.Entry != 0 || start.PlanTask != "" {
			t.Errorf("start of kept architect %s = %+v; want a wake in %s at generation %d, not a different phase's work", owner, start, liveTree, member.Generation)
		}
	})
	return launch
}

func finalLingerLink(t *testing.T, pool *pgxpool.Pool, admission *Admission, id, key, parent string) {
	t.Helper()
	stored := issue(t, pool, key)
	fact := intake.DispatchIssue{Key: key, Seq: stored.LastDispatchSeq + 1, Type: "issue.updated", Parent: parent,
		Status: stored.DispatchStatus, Title: stored.Title, Rank: stored.Rank, HandedOver: stored.HandedOver,
		ResolvedRepo: stored.Repo, ParentChanged: true, PersonActor: "operator"}
	if result := pwApply(t, pool, admission, "dispatch", id, fact); result.Refusal != nil || result.Duplicate {
		t.Fatalf("commit %s's link to %q: %+v", key, parent, result)
	}
}

func finalLingerHandOver(t *testing.T, pool *pgxpool.Pool, root record.Issue, key string, want bool) {
	t.Helper()
	var writes []record.StatusWrite
	for _, row := range effects(t, pool) {
		if write, ok := row.payload.(record.StatusWrite); ok && row.issue == key && write.Kind == record.HandOverStatusRow {
			writes = append(writes, write)
		}
	}
	inTx(t, pool, func(tx pgx.Tx) {
		fence, err := record.NewStore().Handover(t.Context(), tx, key)
		if err != nil {
			t.Fatalf("read %s's hand-over fence: %v", key, err)
		}
		if !want {
			if len(writes) != 0 || fence != nil {
				t.Errorf("%s got hand-over writes %+v and fence %+v; want neither", key, writes, fence)
			}
			return
		}
		if len(writes) != 1 || writes[0].Status != "todo" || writes[0].ObservedStatus != "in_progress" ||
			writes[0].HandOverTree != root.Key || writes[0].HandOverLinger != root.Generation ||
			fence == nil || fence.Issue != key || fence.Tree != root.Key || fence.Generation != root.Generation || fence.Cancelled {
			t.Errorf("%s got hand-over writes %+v and fence %+v; want one ordinary todo hand-over fenced on %s generation %d", key, writes, fence, root.Key, root.Generation)
		}
	})
}

func TestOwedMoveDropAfterSourceCloseRestoresHandOver(t *testing.T) {
	t.Parallel()
	const (
		member, descendant, unowed = finalLingerMember, "LEGION-503", "LEGION-504"
		absent, descendantTarget   = "LEGION-510", "LEGION-511"
	)
	for _, tc := range []struct {
		name, parent, tree    string
		handOver, beforeClose bool
	}{
		{name: "unlink", tree: closedTree, handOver: true},
		{name: "return-to-source", parent: closedTree, tree: closedTree, handOver: true},
		{name: "replacement-link", parent: liveTree, tree: liveTree},
		{name: "unlink-before-close", tree: closedTree, handOver: true, beforeClose: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := quiet(t, 3)
			seedOpenTree(t, pool, liveTree)
			root := finalLingerRoot(t, pool, record.DoneStatus)
			putIssue(t, pool, mnwIssue(member, closedTree, new(closedTree), phase.Implementing, "in_progress", 2))
			putIssue(t, pool, treeMember(descendant, closedTree, member, "B1", 3))
			putIssue(t, pool, mnwIssue(unowed, closedTree, new(closedTree), phase.Implementing, "in_progress", 1))
			finalLingerLink(t, pool, admission, "first-link", member, absent)
			finalLingerLink(t, pool, admission, "descendant-link", descendant, descendantTarget)
			for key, parent := range map[string]string{member: absent, descendant: descendantTarget} {
				if got := issue(t, pool, key); got.Tree != closedTree || intake.ParentKey(got.Parent) != parent || maybeIssue(t, pool, parent) != nil {
					t.Fatalf("premise: %s in %s under %s; want it in %s owing a move to absent %s", key, got.Tree, intake.ParentKey(got.Parent), closedTree, parent)
				}
			}
			if tc.beforeClose {
				finalLingerDeadline(t, pool, root)
				finalLingerLink(t, pool, admission, "unlink-before-close", member, "")
				finalLingerHandOver(t, pool, root, member, false)
			}
			expireOwedMoveLinger(t, pool, admission)
			finalLingerHandOver(t, pool, root, unowed, true)
			finalLingerHandOver(t, pool, root, member, tc.beforeClose)
			finalLingerHandOver(t, pool, root, descendant, false)
			if got := issue(t, pool, member); got.Tree != closedTree || len(openRuns(t, pool, member)) != 0 {
				t.Fatalf("source closed without a destination: %s stands in %s; want it still in %s with no open run", member, got.Tree, closedTree)
			}

			if !tc.beforeClose {
				finalLingerLink(t, pool, admission, "replace-first-link", member, tc.parent)
			}
			applyFact(t, pool, admission, "after-link-disposition", intake.ControllerTick{})
			if got := issue(t, pool, member); got.Tree != tc.tree || got.Generation != 2 || intake.ParentKey(got.Parent) != tc.parent {
				t.Errorf("%s after %s = %s under %s at generation %d; want %s under %s at generation 2", member, tc.name, got.Tree, intake.ParentKey(got.Parent), got.Generation, tc.tree, tc.parent)
			}
			finalLingerHandOver(t, pool, root, member, tc.handOver)
			finalLingerHandOver(t, pool, root, descendant, false)
			if got := issue(t, pool, descendant); got.Tree != closedTree || intake.ParentKey(got.Parent) != descendantTarget {
				t.Fatalf("independently owing descendant moved or lost its link after %s: tree %s, parent %s", tc.name, got.Tree, intake.ParentKey(got.Parent))
			}

			// Record the descendant's destination without another event on the descendant.
			// Its later move proves it still owed the original link after the ancestor's change.
			seedOpenTree(t, pool, descendantTarget)
			applyUnsettled(t, pool, "catch-up", "descendant-target-recorded", intake.CatchUpApplied{Issue: descendantTarget}, admission.engine)
			if got := issue(t, pool, descendant); got.Tree != descendantTarget || got.Generation != 3 || intake.ParentKey(got.Parent) != descendantTarget {
				t.Errorf("independently owing descendant %s ended up in %s under %s at generation %d; want %s at generation 3 without a new link event", descendant, got.Tree, intake.ParentKey(got.Parent), got.Generation, descendantTarget)
			}
			finalLingerHandOver(t, pool, root, descendant, false)
		})
	}
}
