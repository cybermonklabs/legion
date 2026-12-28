package workflow

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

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

	mustTake(t, "the merger's completion", r.apply("merger-complete:"+key, intake.HandoffComplete{Issue: key,
		Role: claim.RoleMerger, Claim: claim.Token(treeRoleToken(t, key, claim.RoleMerger)), Generation: 1,
		Summary: "merged", Commit: headOne}))
	r.at(time.Minute)
	answer := answerOf(key, nil, passing("c-after", "merge-42"))
	answer.Unmerged = []record.UnmergedHead{{Task: "t", Head: "h1"}}
	r.apply("read-the-unmerged-head:"+key, intake.CloseChecksRead{Issue: key, Generation: 1, ReadAt: r.clock.now.Add(time.Second), Answer: &answer})
	issueStandsIn(t, r.pool, key, phase.Verifying)
	if root := issueRecord(t, r.pool, key); root.Generation != 1 || root.NextChange != 0 {
		t.Fatalf("%s after the read stands at generation %d with next change %d; want the change held at generation 1 while the retro's run is open",
			key, root.Generation, root.NextChange)
	}

	r.at(2 * time.Minute)
	if result := r.report(t, key, 1); result.Refusal != nil {
		t.Fatalf("the retro beside the merge's report was refused: %+v", result.Refusal)
	}
	if root := issueRecord(t, r.pool, key); root.Generation != 2 || root.NextChange != 2 {
		t.Fatalf("%s after the retro's report stands at generation %d with next change %d; want the change started, generation 2",
			key, root.Generation, root.NextChange)
	}
}

// TestAHeadInFlightIsATermOfTheStandingNoticeAndOfAPersonsClose: when a head an open pull request
// of the issue still holds is all that holds the close, the architect's daily notice and the list
// a person's close names both name it, as close-wait.md and /state do.
func TestAHeadInFlightIsATermOfTheStandingNoticeAndOfAPersonsClose(t *testing.T) {
	t.Parallel()
	since := time.Date(2026, 12, 25, 17, 20, 8, 0, time.UTC)
	head := "8f0ecfb8a1ee42b3e6378561532842befd2946a3"
	stored := record.StoredWait{Entered: since, InFlight: []record.WaitHead{{Task: "default", Head: head, Since: since}}}
	terms := architectStandingTerms(stored)
	if len(terms) != 1 || !strings.Contains(terms[0], head) || !strings.Contains(terms[0], "task default") ||
		!strings.Contains(terms[0], since.Format(time.RFC3339)) {
		t.Fatalf("the standing notice's terms = %q, want one naming head %s of task default since %s", terms, head, since.Format(time.RFC3339))
	}
	encoded, err := json.Marshal(stored)
	if err != nil {
		t.Fatal(err)
	}
	if items := waitedFor(record.Issue{Key: waitRoot, CloseWait: encoded}); len(items) != 1 || !strings.Contains(items[0], head) {
		t.Fatalf("a person's close names %q, want one item naming head %s", items, head)
	}
}

// TestAFailedReadKeepsTheHeadsInFlightOfTheLastCountedRead: a failed read answers nothing, so the
// stored wait keeps what the last counted read found, the heads in flight with the rest. Without
// them close-wait.md would drop the head while the close still waits.
func TestAFailedReadKeepsTheHeadsInFlightOfTheLastCountedRead(t *testing.T) {
	t.Parallel()
	entered := time.Date(2026, 12, 25, 17, 0, 0, 0, time.UTC)
	readAt := entered.Add(time.Hour)
	pending := []record.WaitHead{{Task: "default", Head: "8f0ecfb8a1ee42b3e6378561532842befd2946a3", Since: entered.Add(time.Minute)}}
	old := record.StoredWait{Entered: entered, InFlight: pending,
		Failed: &record.WaitFailed{ReadAt: readAt, Counted: true, InFlight: pending}}
	view := closeView{facts: record.CloseFacts{Entered: entered,
		Read: &record.CheckRead{Issue: waitRoot, ReadAt: readAt, Failure: "Dispatch did not answer the read"}}}
	view.wait = record.CloseWaitOf(view.facts)
	stored := (&Engine{}).waitOf(record.Issue{Key: waitRoot}, view, old, readAt.Add(time.Minute))
	if !reflect.DeepEqual(stored.InFlight, pending) {
		t.Fatalf("after a failed read the stored wait names %+v in flight, want the last counted read's %+v", stored.InFlight, pending)
	}
	if failed := readTermsOf(record.StoredWait{Entered: entered, InFlight: pending}); !reflect.DeepEqual(failed.InFlight, pending) {
		t.Fatalf("the terms a failed read keeps name %+v in flight, want %+v", failed.InFlight, pending)
	}
}

// TestAFailedReadLeavesAnUnmergedHeadReasonToJoinTheOpenChange: a failed read reports no heads, so
// it is no evidence that a head is answered. A live reason the open change does not carry yet joins
// it, as it did before a counted read could leave one out.
func TestAFailedReadLeavesAnUnmergedHeadReasonToJoinTheOpenChange(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	mergedRoot(t, rig)
	answer := answerOf(waitRoot, nil, passing("c-after", waitRootMerge))
	answer.Unmerged = []record.UnmergedHead{{Task: "t", Head: "h1"}}
	rig.read(waitRoot, answer)
	rig.started(waitRoot, changeGeneration, 1)
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		_, err := record.NewStore().PutDefect(t.Context(), tx, record.Defect{Issue: waitRoot, Generation: changeGeneration,
			Kind: record.DefectKindUnmergedHead, Head: "h2", UnmergedTask: "u",
			Text: "task u passed at h2, which no merged head holds", ReportedAt: rig.now})
		return err
	})
	rig.now = rig.now.Add(time.Minute)
	rig.fact(intake.CloseChecksRead{Issue: waitRoot, Generation: changeGeneration, ReadAt: rig.now, Failure: "Dispatch did not answer the read"})
	heads, carried := unmergedHeadOf(t, rig, waitRoot)
	if !reflect.DeepEqual(heads, []string{"h1", "h2"}) || !reflect.DeepEqual(carried, []uint64{changeGeneration, changeGeneration}) {
		t.Fatalf("after the failed read the unmerged-head reasons of %s = %v carried by %v, want h1 and h2 both carried by change %d",
			waitRoot, heads, carried, changeGeneration)
	}
}
