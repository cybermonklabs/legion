package admit

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The tests of a reason that a new run left carried (record.CarriedNow), each reached through the
// door of this release that opens a new run of an issue whose change was carrying a reason: an
// architect's rerun_child of a child a person moved to backlog (workflow's countOwnWrite, NewRun).
// Each new run raises the issue's generation past the change that carried the reason, and that
// change never merged it. (Ported from main's re-admission cases: a person's backlog and todo of a
// root, and the hand-over of a child whose tree closed, are no new run on this release: the first
// returns the issue to its phase at the same generation, and there is no hand-over.)

const (
	// rcRoot is the root of each case, and rcChild the child the check's case hands over.
	rcRoot  = "LEGION-880"
	rcChild = "LEGION-881"
	// rcDefect is the defect the implementer reports in the root's retro.
	rcDefect = "The retry never stops past its budget."
	// rcHead is the head of the pull request a role saw the defect at, 40 lowercase hex as the record
	// requires of a reported defect.
	rcHead = "4d2f6a0c8e1b3d5f7a9c0e2b4d6f8a1c3e5b7d90"
)

// rcApply applies fact under id through the workflow's handler and admission's, as the daemon
// does, and answers its result.
func rcApply(t *testing.T, pool *pgxpool.Pool, admission *Admission, id string, fact intake.Fact) intake.Result {
	t.Helper()
	result, err := intake.ApplyFact(context.Background(), pool, "test", id, fact, admission.engine, admission)
	if err != nil {
		t.Fatalf("apply %s: %v", id, err)
	}
	return result
}

// rcMove is Dispatch's move of key to status at seq under parent ("" for a root), carrying the
// label: a person's event where byPerson is set, and the daemon's own write otherwise.
func rcMove(key, parent, status string, seq int64, byPerson bool) intake.DispatchIssue {
	fact := intake.DispatchIssue{Key: key, Seq: seq, Type: "issue.updated", Status: status, Title: key, Parent: parent, Rank: "B",
		HandedOver: true, ResolvedRepo: "acme/widgets"}
	if status == record.DoneStatus {
		fact.Type = "issue.closed"
	}
	if byPerson {
		fact.PersonActor = "a-person"
	} else {
		fact.DaemonActor = true
	}
	return fact
}

// rcMergeOf is the merge commit GitHub names for pull request number.
func rcMergeOf(number int) string { return "merge-" + strconv.Itoa(number) }

// rcPullRequest records key's open pull request number from its branch into main, at head-<number>.
func rcPullRequest(t *testing.T, pool *pgxpool.Pool, key string, number int) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().PutPullRequest(context.Background(), tx, record.PullRequest{State: record.PullRequestOpen, Issue: key,
			Repo: "acme/widgets", Number: number, Branch: claim.IssueBranch(key), Base: "main", HeadSHA: "head-" + strconv.Itoa(number),
			Failing: []string{}}); err != nil {
			t.Fatalf("record the pull request #%d of %s: %v", number, key, err)
		}
	})
}

// rcMerging stands key's record in merging at the generation it holds, on its open pull request
// number: the re-run of a new run reaching its merge, which these tests do not walk step by step.
// A new run that started its first step holds its task there (the default steps' task), so the
// task is put at its merge too, where a run that reached merging stands it and where the merge's
// row reads it (workflow's TableOf).
func rcMerging(t *testing.T, pool *pgxpool.Pool, key string, number int) {
	t.Helper()
	merging := issue(t, pool, key)
	merging.Phase, merging.Status, merging.DispatchStatus = phase.Merging, "retro", "retro"
	putIssue(t, pool, merging)
	inTx(t, pool, func(tx pgx.Tx) {
		ctx := context.Background()
		rows, err := tx.Query(ctx, `select task from plan_tasks where issue = $1 and generation = $2`, key, merging.Generation)
		if err != nil {
			t.Fatalf("read the tasks of %s: %v", key, err)
		}
		tasks, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read the tasks of %s: %v", key, err)
		}
		for _, task := range tasks {
			if err := record.NewStore().MoveTask(ctx, tx, key, merging.Generation, task, record.TaskPlace{Kind: record.PlaceMerge}, record.TaskRunning); err != nil {
				t.Fatalf("stand %s's task %s at its merge: %v", key, task, err)
			}
		}
	})
	rcPullRequest(t, pool, key, number)
}

// rcMerge is GitHub's merge of key's pull request number, which stands key in verifying.
func rcMerge(t *testing.T, pool *pgxpool.Pool, admission *Admission, key string, number int) {
	t.Helper()
	rcApply(t, pool, admission, key+"-merged-"+strconv.Itoa(number), intake.PullRequestMerged{Repo: "acme/widgets", Number: number,
		MergeSHA: rcMergeOf(number), HeadSHA: "head-" + strconv.Itoa(number)})
	if got := issue(t, pool, key); got.Phase != phase.Verifying {
		t.Fatalf("%s after the merge of #%d stands in %s, want verifying", key, number, got.Phase)
	}
}

// rcCheck is check c-after of key's Verification document as the results read answers it at the
// merge of pull request number: passing where result is "", and failing with result as its deciding
// result otherwise.
func rcCheck(key string, number int, result string) dispatch.CheckBlock {
	block := dispatch.CheckBlock{BlockID: "c-after", ArtifactID: "verification-" + key, When: dispatch.CheckAfterMerge,
		ComparedWith: []dispatch.CheckBasis{{Kind: dispatch.CheckBasisBranch, Branch: "main", MergeCommit: rcMergeOf(number)}},
		PassStands:   dispatch.PassStands{Answer: dispatch.PassStandsYes}}
	if result != "" {
		block.PassStands = dispatch.PassStands{Answer: dispatch.PassStandsNo, Reason: dispatch.PassStandsReasonFail, Results: []string{result},
			Commit: rcMergeOf(number)}
	}
	return block
}

// rcRead is the outbox's read of key's checks at generation coming back with check, begun after
// key's newest entry into verifying, which the fixed clock stands at fixedNow: at is how long after.
func rcRead(t *testing.T, pool *pgxpool.Pool, admission *Admission, key string, generation uint64, at time.Duration, check dispatch.CheckBlock) {
	t.Helper()
	answer := record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: key, VerificationArtifactID: check.ArtifactID,
		Checks: []dispatch.CheckBlock{check}}}
	rcApply(t, pool, admission, key+"-read-"+strconv.FormatUint(generation, 10), intake.CloseChecksRead{Issue: key, Generation: generation,
		ReadAt: fixedNow.Add(at), Answer: &answer})
}

// rcReason is one row of defects as these tests read it.
type rcReason struct {
	generation int64
	kind       record.DefectKind
	result     string
	carriedBy  int64
	open       bool
}

// rcReasons is every defect of key, oldest first, whatever its state.
func rcReasons(t *testing.T, pool *pgxpool.Pool, key string) []rcReason {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select generation, kind, result_id, coalesce(carried_by, 0),
		merged_at is null and withdrawn_at is null from defects where issue = $1 order by id`, key)
	if err != nil {
		t.Fatalf("read the defects of %s: %v", key, err)
	}
	defer rows.Close()
	var got []rcReason
	for rows.Next() {
		var row rcReason
		if err := rows.Scan(&row.generation, &row.kind, &row.result, &row.carriedBy, &row.open); err != nil {
			t.Fatalf("scan a defect of %s: %v", key, err)
		}
		got = append(got, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the defects of %s: %v", key, err)
	}
	return got
}

// rcChanged fails the test unless key stands at generation on its open next change, the count-th
// it has started.
func rcChanged(t *testing.T, pool *pgxpool.Pool, key string, generation uint64, count int) {
	t.Helper()
	if got := issue(t, pool, key); got.Generation != generation || got.NextChange != generation || got.NextChanges != count {
		t.Fatalf("%s stands at generation %d with change %d open, %d started; want its next change %d open, %d started", key,
			got.Generation, got.NextChange, got.NextChanges, generation, count)
	}
}

// A defect a new run left carried starts the next change after the re-run's merge. The
// implementer reports a defect in the child's retro, and the retro's return carries it by the
// generation (workflow's carryReturn). A person then moves the child, whose work never merged, to
// backlog, and its architect's rerun_child opens a new run at the next generation with the defect
// still carried by the generation it ended: NewRun writes no defect. The re-run merges, and the
// first read after the merge starts the next change carrying the defect, since a carry of a
// generation that never merged it ends nothing. Read as carried while `carried_by` was set at all,
// the defect was no reason and still held the close as an open defect, so the issue waited in
// verifying with no change started and none to come. A report of the same defect in the re-run's
// merging answers it with that next change (workflow's defectReport).
func TestADefectANewRunLeftCarriedStartsTheNextChange(t *testing.T) {
	pool := migratedPool(t)
	admission := quiet(t, 4)
	seedRunning(t, pool, rcRoot, "")
	child := chainRecord(rcChild, rcRoot, phase.Retro, "retro")
	child.Tree, child.TakenBack, child.LastDispatchSeq = rcRoot, true, 1
	putIssue(t, pool, child)
	rcPullRequest(t, pool, rcChild, 21)
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().PutPhase(context.Background(), tx, record.PhaseRow{Issue: rcChild, Role: claim.RoleImplementer, Claim: "implementer-claim"}); err != nil {
			t.Fatalf("seed the implementer's row of %s: %v", rcChild, err)
		}
	})
	reported := rcApply(t, pool, admission, "rc-report", intake.DefectReport{Issue: rcChild, Role: claim.RoleImplementer, By: "implementer-claim",
		Text: rcDefect, Head: rcHead})
	if reported.Refusal != nil || reported.Defect == nil {
		t.Fatalf("the report in retro = %+v, want it recorded", reported)
	}
	if result := rcApply(t, pool, admission, "rc-return", intake.BackwardMove{Issue: rcChild, Requester: claim.RoleImplementer, To: phase.Implementing,
		Reason: "check c-after has no pass at the head"}); result.Refusal != nil {
		t.Fatalf("the retro's return = %+v, want it taken", result.Refusal)
	}

	apply(t, pool, admission, "rc-backlog", rcMove(rcChild, rcRoot, "backlog", 2, true), admission.engine)
	if got := issue(t, pool, rcChild); record.InLegionsWork(got) || got.Status != "backlog" {
		t.Fatalf("%s after a person's backlog stands in %s with status %s; want it out of Legion's work in backlog", rcChild, got.Phase, got.Status)
	}
	applyAsTheDaemon(t, pool, admission, "api", "rc-rerun", intake.StatusCall{Op: intake.RerunChildCall,
		Architect: architectToken(t, rcRoot), Issues: []intake.StatusCallIssue{{Key: rcChild, Status: "todo"}}}, admission.engine)
	// Under a running root with a slot to spare, rerun_child's new run of a child starts its first
	// step at once: planning on the default steps (generation_plan_test.go,
	// TestEachPathThatOpensAGenerationSaysItsPlan, "a rerun of a child starts planning on the
	// default steps").
	if got := issue(t, pool, rcChild); got.Generation != 2 || got.Phase != phase.Planning || got.NextChange != 0 || got.NextChanges != 0 {
		t.Fatalf("%s after rerun_child = generation %d in %s, change %d of %d; want its new run at generation 2 in planning, no change",
			rcChild, got.Generation, got.Phase, got.NextChange, got.NextChanges)
	}
	if rows := rcReasons(t, pool, rcChild); len(rows) != 1 || rows[0].kind != record.DefectKindDefect || rows[0].generation != 1 ||
		rows[0].carriedBy != 1 || !rows[0].open {
		t.Fatalf("the defects of %s after the new run = %+v, want the reported one open, carried by the generation it ended, 1", rcChild, rows)
	}

	rcMerging(t, pool, rcChild, 22)
	again := rcApply(t, pool, admission, "rc-report-again", intake.DefectReport{Issue: rcChild, Role: claim.RoleMerger, By: "merger-claim",
		Text: rcDefect, Head: rcHead})
	if again.Refusal != nil || again.Defect == nil {
		t.Fatalf("the merger's report of the same defect = %+v, want it answered", again)
	}
	if answer := *again.Defect; answer.State != intake.DefectSame || answer.Defect != reported.Defect.Defect || answer.NextChange != 3 {
		t.Errorf("the merger's report of the same defect = %+v, want defect %d answered the same, carried by the next change 3", answer,
			reported.Defect.Defect)
	}
	rcMerge(t, pool, admission, rcChild, 22)
	rcRead(t, pool, admission, rcChild, 2, time.Second, rcCheck(rcChild, 22, ""))

	rcChanged(t, pool, rcChild, 3, 1)
	if rows := rcReasons(t, pool, rcChild); len(rows) != 1 || rows[0].carriedBy != 3 || !rows[0].open {
		t.Fatalf("the defects of %s = %+v, want the left defect carried by the next change, 3", rcChild, rows)
	}
}

// A check's reason that a new run left carried is no reason again, and a fail of its check after
// the re-run's merge, by a new deciding result, is one new reason. A child merges and its check
// fails, which starts the child's next change carrying that fail. A person then moves the child to
// backlog, and its architect's rerun_child opens a new run at the next generation, the change still
// open. The re-run merges and the check fails again: the fail is recorded once, and the next change
// carries it alone, while the old reason stays with the change that carried it. Read as a reason
// again once its carrying generation was left behind, the old fail stood for the new one
// (recordCheckReasons took the check as already a reason, so nothing was recorded) and the next
// change carried the old fail, whose deciding result decides nothing any more.
func TestACheckReasonANewRunLeftCarriedIsNoReasonAgain(t *testing.T) {
	pool := migratedPool(t)
	admission := quiet(t, 4)
	seedRunning(t, pool, rcRoot, "")
	child := chainRecord(rcChild, rcRoot, phase.Merging, "retro")
	child.Tree, child.TakenBack, child.LastDispatchSeq, child.Rank = rcRoot, true, 1, "B1"
	putIssue(t, pool, child)
	rcPullRequest(t, pool, rcChild, 31)
	rcMerge(t, pool, admission, rcChild, 31)
	rcRead(t, pool, admission, rcChild, 1, time.Second, rcCheck(rcChild, 31, "result-1"))
	rcChanged(t, pool, rcChild, 2, 1)
	if rows := rcReasons(t, pool, rcChild); len(rows) != 1 || rows[0].kind != record.DefectKindCheck || rows[0].result != "result-1" || rows[0].carriedBy != 2 {
		t.Fatalf("the reasons of %s = %+v, want c-after's fail by result-1, carried by its change 2", rcChild, rows)
	}

	apply(t, pool, admission, "rc-child-backlog", rcMove(rcChild, rcRoot, "backlog", 10, true), admission.engine)
	applyAsTheDaemon(t, pool, admission, "api", "rc-rerun", intake.StatusCall{Op: intake.RerunChildCall,
		Architect: architectToken(t, rcRoot), Issues: []intake.StatusCallIssue{{Key: rcChild, Status: "todo"}}}, admission.engine)
	if got := issue(t, pool, rcChild); got.Generation != 3 || got.NextChange != 0 {
		t.Fatalf("%s after rerun_child = generation %d with change %d open; want its new run at generation 3 with no change",
			rcChild, got.Generation, got.NextChange)
	}

	rcMerging(t, pool, rcChild, 32)
	rcMerge(t, pool, admission, rcChild, 32)
	rcRead(t, pool, admission, rcChild, 3, 2*time.Second, rcCheck(rcChild, 32, "result-2"))

	rcChanged(t, pool, rcChild, 4, 2)
	rows := rcReasons(t, pool, rcChild)
	if len(rows) != 2 || rows[0].result != "result-1" || rows[0].carriedBy != 2 || !rows[0].open ||
		rows[1].kind != record.DefectKindCheck || rows[1].generation != 3 || rows[1].result != "result-2" || rows[1].carriedBy != 4 {
		t.Fatalf("the reasons of %s = %+v, want the old fail by result-1 still with change 2 and one new reason, by result-2, carried by the next change 4",
			rcChild, rows)
	}
}
