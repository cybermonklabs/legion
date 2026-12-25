package workflow

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func TestABacklogOfTheRootStopsTheCheckerOfItsVerifyingChild(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, claim.RoleTester)
	rig.seedRoot(phase.Implementing, "in_progress")
	rig.seedChild(waitChild, phase.Merging, "retro")
	rig.mergeChild()
	rig.read(waitChild, answerOf(waitChild, nil, noResult("c-after", waitChildMerge)))
	if check := rig.check(waitChild); !check.Open() {
		t.Fatalf("the child's check after its first read = %+v, want it open", check)
	}
	if got := rig.issue(waitChild).Phase; got != phase.Verifying {
		t.Fatalf("the child before the stop stands in %s, want verifying: merged, still open", got)
	}
	checker := waitChild + "/" + string(claim.RoleTester)
	if got := superviseRequests(t, rig.pool, "start")[checker]; got == 0 {
		t.Fatalf("start rows of the child's checker before the stop = %d, want its look started", got)
	}
	before := superviseRequests(t, rig.pool, "end_session")[checker]

	rig.fact(intake.DispatchIssue{Key: waitRoot, Seq: 2, Type: "issue.updated", Status: "backlog", Title: "root", Rank: "U"})

	if got := superviseRequests(t, rig.pool, "end_session")[checker]; got <= before {
		t.Fatalf("end_session rows of the verifying child's checker after the root's backlog = %d, want more than %d: a stop reaches every open descendant's local work", got, before)
	}
}

func TestABacklogOfAVerifyingRootStopsItsOwnChecker(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, claim.RoleTester)
	mergedRoot(t, rig)
	rig.read(waitRoot, answerOf(waitRoot, nil, noResult("c-after", waitRootMerge)))
	if check := rig.check(waitRoot); !check.Open() {
		t.Fatalf("the root's check after its first read = %+v, want it open", check)
	}
	if got := rig.issue(waitRoot).Phase; got != phase.Verifying {
		t.Fatalf("the root before the stop stands in %s, want verifying", got)
	}
	checker := waitRoot + "/" + string(claim.RoleTester)
	if got := superviseRequests(t, rig.pool, "start")[checker]; got == 0 {
		t.Fatalf("start rows of the root's checker before the stop = %d, want its look started", got)
	}
	before := superviseRequests(t, rig.pool, "end_session")[checker]

	rig.fact(intake.DispatchIssue{Key: waitRoot, Seq: 2, Type: "issue.updated", Status: "backlog", Title: "root", Rank: "U"})

	if got := superviseRequests(t, rig.pool, "end_session")[checker]; got <= before {
		t.Fatalf("end_session rows of the verifying root's own checker after a person's backlog = %d, want more than %d: a stop reaches the issue's own local work", got, before)
	}
}

func TestABacklogOfTheRootKeepsTheCheckerOfItsClosedChild(t *testing.T) {
	t.Parallel()
	rig := childCheckRig(t)
	if child := storedIssue(t, rig.pool, "LEGION-209"); child.Phase != phase.Done {
		t.Fatalf("the child before the stop stands in %s, want done: closed, its production check open", child.Phase)
	}
	checker := "LEGION-209/" + string(claim.RoleTester)
	if got := superviseRequests(t, rig.pool, "start")[checker]; got == 0 {
		t.Fatalf("start rows of the closed child's checker before the stop = %d, want its look started", got)
	}

	rig.apply("parked", intake.DispatchIssue{Key: "LEGION-208", Seq: 3, Type: "issue.updated", Status: "backlog", Title: "root", Rank: "U"})

	if got := superviseRequests(t, rig.pool, "end_session")[checker]; got != 0 {
		t.Fatalf("end_session rows of the closed child's checker after the root's backlog = %d, want none: a closed child's production check is its own and goes on", got)
	}
	if check := productionCheck(t, rig.pool, "LEGION-209"); check == nil || !check.Open() {
		t.Fatalf("the closed child's check after the root's backlog = %+v, want it still open", check)
	}
}

func TestAStoppedTreeAPersonMovesToDoneQueuesItsCloseAndStopsNoClaimAgain(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	ctx := context.Background()
	now := time.Date(2026, 9, 23, 4, 0, 0, 0, time.UTC)
	parent := "LEGION-208"
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208",
		Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 7, Status: "in_progress", Rank: "U", LastDispatchSeq: 1}, phase.Implementing)
	seedAt(t, pool, record.Issue{Key: "LEGION-209", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208",
		Project: "LEGION", Title: "child", Parent: &parent, Phase: phase.Implementing, Generation: 3, Status: "in_progress", Rank: "V", LastDispatchSeq: 1}, phase.Implementing)
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: "root-implementer"})
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-209", Role: claim.RoleImplementer, Claim: "child-implementer"})
	engine := New(record.NewStore(), Config{Project: "LEGION", Steps: config.DesignGateRootIssues.Steps(), Repositories: testRepositories,
		Clock: func() time.Time { return now }}, nil, testCore)
	move := func(status string, seq int64) {
		t.Helper()
		if _, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "dispatch", "move:"+status, intake.DispatchIssue{Key: "LEGION-208",
			ResolvedRepo: "sjawhar/legion", Seq: seq, Type: "issue.updated", Status: status, Title: "root", Rank: "U", PersonActor: "a-person"},
			engine, admissionStub{}); err != nil {
			t.Fatalf("ApplyFact the person's %s of the root: %v", status, err)
		}
	}
	everyClaim := map[string]int{}
	for _, issue := range []string{"LEGION-208", "LEGION-209"} {
		for _, role := range claim.Roles {
			everyClaim[issue+"/"+string(role)]++
		}
	}

	move("backlog", 2)
	stopped := superviseRequests(t, pool, "end_session")
	if !sameCounts(stopped, everyClaim) {
		t.Fatalf("the person's backlog suspended %v, want each tree claim once: %v", stopped, everyClaim)
	}
	assertOutboxCount(t, pool, "tree_close_due", 0)

	move("done", 3)
	if closes := issueOutboxOf(t, pool, "LEGION-208", "tree_close_due"); len(closes) != 1 || !closes[0].nextAt.Equal(now) {
		t.Fatalf("tree_close_due rows of the stopped root a person moved to done = %+v, want one due now, %s", closes, now)
	}
	if again := superviseRequests(t, pool, "end_session"); !sameCounts(again, stopped) {
		t.Fatalf("the done of a tree that had already left suspended %v, want the backlog's %v and no claim stopped again", again, stopped)
	}
}
