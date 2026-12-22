package workflow

import (
	"slices"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// closedBefore is a root that an earlier release closed at its merge: done, with no mark of a close
// on its checks (issues.closed_on_checks_at).
const closedBefore = "LEGION-210"

func TestAFailAfterACloseOnChecksOpensOneAsk(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, claim.RoleTester)
	seedAt(t, rig.pool, record.Issue{Key: closedBefore, Repo: waitRepo, DefaultBranch: "main", GitHubRepo: waitRepo, Tree: closedBefore,
		Project: "LEGION", Title: "closed before", Phase: phase.Done, Generation: 1, Status: "done", DispatchStatus: "done", Rank: "W", LastDispatchSeq: 1}, phase.Done)
	rig.seedRoot(phase.Merging, "retro")
	rig.mergeRoot()
	rig.seedCheck(waitRoot, waitGeneration, waitRootMerge, record.CheckRecorded)
	rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
	closedOnChecks(t, rig, waitRoot)

	queued := issueOutboxKinds(t, rig, waitRoot)
	rig.fact(intake.DispatchResultChanged{Key: waitRoot, Seq: 20, ResultID: "result-9", Check: "c-after", Verdict: "fail"})
	rig.fact(intake.DispatchResultChanged{Key: waitRoot, Seq: 21, ResultID: "result-10", Check: "c-after", Verdict: "pass"})
	told := closedCheckFailedReasons(t, rig, waitRoot)
	if len(told) != 1 {
		t.Fatalf("closed-check-failed notices of %s = %q, want one for the fail after its close on its checks", waitRoot, told)
	}
	for _, name := range []string{waitRoot, "c-after", "result-9"} {
		if !strings.Contains(told[0], name) {
			t.Fatalf("the notice %q does not name %s", told[0], name)
		}
	}
	rig.stands(waitRoot, phase.Done, "done")
	if got, want := issueOutboxKinds(t, rig, waitRoot), append(slices.Clone(queued), "controller_notice", "person_ask"); !slices.Equal(got, want) {
		t.Fatalf("%s's outbox after the fail = %v, want %v: the controller notice and the person ask", waitRoot, got, want)
	}
	questions := outboxStrings(t, rig.pool, `select payload->>'question' from outbox
		where issue = $1 and kind = 'person_ask' and payload->>'episode' = 'closed-check-failed:result-9'
		and payload->'options' = '["Fix it in a new issue","Not a defect"]'::jsonb`, waitRoot)
	if len(questions) != 1 || !strings.Contains(questions[0], "result-9") || !strings.Contains(questions[0], "c-after") {
		t.Fatalf("person asks = %q, want one naming the failed check and result with both options", questions)
	}
	rig.ranOut(waitRoot, "person_ask")
	rig.fact(intake.DispatchResultChanged{Key: waitRoot, Seq: 22, ResultID: "result-9", Check: "c-after", Verdict: "fail"})
	if got := rig.rows(waitRoot, "person_ask"); got != 0 {
		t.Fatalf("the same result queued %d more asks after the first was sent", got)
	}
	rig.fact(intake.DispatchResultChanged{Key: waitRoot, Seq: 23, ResultID: "result-12", Check: strings.Repeat("界😀", 600), Verdict: "fail"})
	questions = outboxStrings(t, rig.pool, `select payload->>'question' from outbox where issue = $1 and kind = 'person_ask'`, waitRoot)
	if len(questions) != 1 {
		t.Fatalf("another failed result queued asks %q, want one", questions)
	}
	if units := len(utf16.Encode([]rune(questions[0]))); units > 1000 || !strings.HasSuffix(questions[0], "Is this a defect to fix?") {
		t.Fatalf("another failed result queued a %d-unit question without a bounded check name: %q", units, questions[0])
	}

	queued = issueOutboxKinds(t, rig, closedBefore)
	rig.fact(intake.DispatchResultChanged{Key: closedBefore, Seq: 5, ResultID: "result-11", Check: "c-after", Verdict: "fail"})
	if told := closedCheckFailedReasons(t, rig, closedBefore); len(told) != 0 {
		t.Fatalf("closed-check-failed notices of %s = %q, want none: an earlier release closed it, not its checks", closedBefore, told)
	}
	rig.stands(closedBefore, phase.Done, "done")
	if got := issueOutboxKinds(t, rig, closedBefore); !slices.Equal(got, queued) {
		t.Fatalf("%s's outbox after the fail = %v, want it as it stood, %v", closedBefore, got, queued)
	}
}

// issueOutboxKinds is the kind of each outbox row of issue, in the order queued.
func issueOutboxKinds(t *testing.T, rig *waitRig, issue string) []string {
	t.Helper()
	return outboxStrings(t, rig.pool, "select kind from outbox where issue = $1 order by id", issue)
}

// closedCheckFailedReasons is the reason of each closed-check-failed controller notice of issue.
func closedCheckFailedReasons(t *testing.T, rig *waitRig, issue string) []string {
	t.Helper()
	return outboxStrings(t, rig.pool, "select payload->>'reason' from outbox where kind = 'controller_notice' and payload->>'kind' = '"+
		string(record.ClosedCheckFailedNotice)+"' and issue = $1 order by id", issue)
}
