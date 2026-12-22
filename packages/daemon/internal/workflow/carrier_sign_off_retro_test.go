package workflow

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestTheRetroBesideAMergeHeldByBootNamesItsMerger(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	r := newRetroRig(t)
	r.engine.AwaitBoot("daemon", "initial-links")
	r.root(t, phase.Admitted)
	r.runTo(t, key, phase.Accepting)
	mustSpend(t, "the own merge before sign-off", r.apply("merged-42", intake.PullRequestMerged{
		Repo: "sjawhar/legion", Number: 42, HeadSHA: headOne, MergeSHA: "merge-42",
	}))
	if got := recordedPR(t, r.pool, key); got.Number != 42 || got.State != record.PullRequestMerged || got.MergedIntoIssueBase {
		t.Fatalf("the pull request before sign-off = %+v, want #42 merged to the project's base", got)
	}
	issueStandsIn(t, r.pool, key, phase.Accepting)

	mark := lastOutboxID(t, r.pool)
	r.walkTo(t, key, phase.Merging)
	starts := supervisesSince(t, r.pool, key, mark)
	if mergers := phaseStartsOf(starts, phase.Merging); len(mergers) != 1 || mergers[0].Role != claim.RoleMerger {
		t.Fatalf("starts of the merge held by the boot = %+v, want the merger's one", mergers)
	}
	if retros := retroStartsOf(starts); len(retros) != 1 {
		t.Fatalf("starts of the retro beside the boot-held merge = %+v, want one", retros)
	} else if task := retros[0].Task; !strings.Contains(task, "the merger merges its pull request beside this retro") || strings.Contains(task, "no merger runs") {
		t.Fatalf("the retro's task beside the boot-held merge = %q, want it to say the merger runs beside it", task)
	}
}
