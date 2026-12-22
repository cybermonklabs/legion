package workflow

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// unmergedHeadOf is the head of each reason of issue of kind unmerged_head, oldest first, with the
// generation of the change that carries it (0 for none).
func unmergedHeadOf(t *testing.T, rig *waitRig, issue string) (heads []string, carried []uint64) {
	t.Helper()
	rows, err := rig.pool.Query(t.Context(), `select head, coalesce(carried_by, 0) from defects where issue = $1 and kind = $2 order by id`,
		issue, string(record.DefectKindUnmergedHead))
	if err != nil {
		t.Fatalf("read the unmerged heads of %s: %v", issue, err)
	}
	defer rows.Close()
	for rows.Next() {
		var head string
		var by int64
		if err := rows.Scan(&head, &by); err != nil {
			t.Fatalf("scan an unmerged head of %s: %v", issue, err)
		}
		heads, carried = append(heads, head), append(carried, uint64(by))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the unmerged heads of %s: %v", issue, err)
	}
	return heads, carried
}

// The close never closes over a task's passed head that no merged head holds; the issue moves on
// to a next change whose input is that head, which its architect plans (LEGION 2026-12-18 15:49Z,
// INFRA-3570; Close.Unmerged.unmerged_starts_change). A root that merged reads its checks, every one
// passing, and the read names t passed at h1 unmerged: no done is written, the next change starts,
// carrying one reason of kind unmerged_head at h1, and its notice names t and h1. Its control: the
// same read with every passed head merged closes the root on its checks.
func TestTheJudgeStartsTheNextChangeWithTheUnmergedHead(t *testing.T) {
	t.Parallel()
	read := func(unmerged []record.UnmergedHead) *waitRig {
		rig := newWaitRig(t, "")
		mergedRoot(t, rig)
		answer := answerOf(waitRoot, nil, passing("c-after", waitRootMerge))
		answer.Unmerged = unmerged
		rig.read(waitRoot, answer)
		return rig
	}
	rig := read([]record.UnmergedHead{{Task: "t", Head: "h1"}})
	notClosedByItself(t, rig, waitRoot)
	rig.started(waitRoot, changeGeneration, 1)
	if heads, carried := unmergedHeadOf(t, rig, waitRoot); len(heads) != 1 || heads[0] != "h1" || carried[0] != changeGeneration {
		t.Fatalf("the unmerged-head reasons of %s = %v carried by %v, want h1 carried by change %d", waitRoot, heads, carried, changeGeneration)
	}
	notices := noticesOfKind(t, rig.pool, waitRoot, "next-change")
	if len(notices) != 1 || notices[0].Role != claim.RoleArchitect || !strings.Contains(notices[0].Reason, "task t passed at h1") {
		t.Fatalf("next-change notices = %+v, want one to the architect naming task t at h1", notices)
	}
	t.Run("control: every head merged closes on the checks", func(t *testing.T) {
		closedOnChecks(t, read(nil), waitRoot)
	})
}

func TestTwoTasksAtOneUnmergedHeadCreateOneChangeReason(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	mergedRoot(t, rig)
	answer := answerOf(waitRoot, nil, passing("c-after", waitRootMerge))
	answer.Unmerged = []record.UnmergedHead{{Task: "t", Head: "h1"}, {Task: "u", Head: "h1"}}
	rig.read(waitRoot, answer)

	heads, carried := unmergedHeadOf(t, rig, waitRoot)
	if len(heads) != 1 || heads[0] != "h1" || carried[0] != changeGeneration {
		t.Fatalf("unmerged-head reasons = %v carried by %v; want one reason for h1 carried by change %d", heads, carried, changeGeneration)
	}
}

func TestAWithdrawalCannotDiscardAnUnmergedTaskHead(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	mergedRoot(t, rig)
	answer := answerOf(waitRoot, nil, passing("c-after", waitRootMerge))
	answer.Unmerged = []record.UnmergedHead{{Task: "t", Head: "h1"}}
	rig.read(waitRoot, answer)
	defects := rig.defectRows(waitRoot)
	if len(defects) != 1 {
		t.Fatalf("the unmerged head created %d reasons, want one", len(defects))
	}
	got := rig.fact(intake.DefectWithdrawal{Issue: waitRoot, Defect: defects[0].id, Reason: "Skip the commit", By: rig.rootArchitect()})
	if got.Refusal == nil || got.Refusal.Code != "DEFECT_HEAD_NOT_MERGED" {
		t.Fatalf("withdrawal of task t's unmerged head: %+v, want DEFECT_HEAD_NOT_MERGED", got.Refusal)
	}
	notClosedByItself(t, rig, waitRoot)
}

// The change an unmerged head starts waits for the issue's open runs, as every next change does
// (Close.Unmerged.unmerged_waits_for_runs): LEGION-208 runs to merging and merges, its retro beside
// the merge never reports, and a read past the hour names t passed at h1 unmerged. No change starts
// and nothing closes while the retro's run is open; the retro's report ends it, and the change
// starts then, carrying h1.
func TestTheUnmergedHeadsChangeWaitsForOpenRuns(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	r := newRetroRig(t)
	r.root(t, phase.Admitted)
	seedPR(t, r.pool, record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: "sjawhar/legion", Number: 42,
		Branch: "legion/LEGION-208", Base: "main", HeadSHA: headOne, Failing: []string{}})
	r.runTo(t, key, phase.Merging)
	r.apply("merged-42", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: "merge-42", HeadSHA: headOne, MergedAt: retroOpened})
	issueStandsIn(t, r.pool, key, phase.Verifying)
	if open := openRunsNow(t, r.pool, key); len(open) != 1 {
		t.Fatalf("the open runs of %s after the merge = %+v, want the retro beside the merge alone", key, open)
	}

	r.at(time.Hour + time.Minute)
	answer := answerOf(key, nil, passing("c-after", "merge-42"))
	answer.Unmerged = []record.UnmergedHead{{Task: "t", Head: "h1"}}
	r.apply("read-the-unmerged-head:"+key, intake.CloseChecksRead{Issue: key, Generation: 1, ReadAt: r.clock.now.Add(time.Second), Answer: &answer})
	issueStandsIn(t, r.pool, key, phase.Verifying)
	if root := issueRecord(t, r.pool, key); root.Generation != 1 || root.NextChange != 0 {
		t.Fatalf("%s after the read stands at generation %d with next change %d; want the change held at generation 1 while the retro's run is open",
			key, root.Generation, root.NextChange)
	}

	r.at(time.Hour + 2*time.Minute)
	if result := r.report(t, key, 1); result.Refusal != nil {
		t.Fatalf("the retro beside the merge's report was refused: %+v", result.Refusal)
	}
	if root := issueRecord(t, r.pool, key); root.Generation != 2 || root.NextChange != 2 {
		t.Fatalf("%s after the retro's report stands at generation %d with next change %d; want the change started, generation 2",
			key, root.Generation, root.NextChange)
	}
}
