package workflow

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// TestEveryWalkOfAnIssuesClaimsReachesASecondClaimOfARole checks that a walk this package owns over
// an issue's claims reaches a second claim of one role, not the role's own token alone: two claims
// of one issue can hold one role (record.Run.Claim), a numbered agent `…-implementer-2` beside the
// role's own claim. Each row stores an issue's role's own claim and a second agent's and asserts the
// walk names the second claim in the row it builds, read back as the executor reads it
// (record.SuperviseRequest.ClaimOf or record.CapPrompt.Claim), or, for a walk that spares the
// claim, that no row it builds names the claim or its slot.
//
// This package's rows are Engine.suspend (a suspend row per claim of the role, claimTargets), the
// admission pass's retire_task (StopForChildren names the step worker's claim) and the
// re-admission its hold keeps (queuedReadmission reads the held start of the step worker's claim),
// step_stop (stopTask names the stopped step's worker), the production check's look start, its
// retirement and the check's close (lookStart, retireLook, closeCheck name the claim that works the
// checking role's step), the end of the retro after the issue's close, which spares that claim
// where it is the retro's agent (stopIssueAfterRetro), and the old tree's suspend of a left issue
// (StopLeftTree), a leaving issue's close (leave), a lingering tree's member suspend
// (beginLinger) and the close of that tree at its linger's expiry (closeTreeRows, through
// lingerExpired), each over everyClaim/claimTargets; the start of each suspended owner of an
// unfinished phase by the boot's resume by rule and by the cutover's repair of a released merger
// (booted, cutoverMergerRepair, over suspendedPhaseOwners' read of the stored suspended claims,
// suspendedRuns); the review cap's prompts to every worker of its task (capAgents); a CI
// settlement's wake of the released worker of each step of the issue's tasks (wakeOnSettlement,
// which reads each task's worker from that task's own stored run, mergeForwardAskedWorker); and
// the target claimTargets gives a role whose step's worker is no stored claim yet (its second
// loop, RoleWorker), driven through Engine.suspend. A row's control narrows that walk's read of the
// claim to the role's own token.
func TestEveryWalkOfAnIssuesClaimsReachesASecondClaimOfARole(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		reach func(t *testing.T)
	}{
		{"Engine.suspend names the second claim of a role in a suspend row", suspendReachesSecondClaim},
		{"the retire_task of the admission pass names the second claim that works the step", retireTaskReachesSecondClaim},
		{"queuedReadmission keeps the re-admission of the second claim's held start", queuedReadmissionReachesSecondClaim},
		{"step_stop names the second claim that works the stopped step", stepStopReachesSecondClaim},
		{"lookStart names the second claim that works the check's step in its start row", lookStartReachesSecondClaim},
		{"retireLook names the second claim that works the check's step in its retire_look row", lookRetirementReachesSecondClaim},
		{"closeCheck names the second claim that works the check's step in its issue_close row", checkCloseReachesSecondClaim},
		{"stopIssueAfterRetro spares the second claim that works an open check's step", retroEndSparesSecondClaim},
		{"StopLeftTree names the second claim of a role left in the old tree in its suspend row", stopLeftTreeReachesSecondClaim},
		{"leave names the second claim of a role of a leaving issue in its suspend row", leaveReachesSecondClaim},
		{"beginLinger names the second claim of a role of a lingering tree's member in its suspend row", beginLingerReachesSecondClaim},
		{"closeTreeRows names the second claim of a role of a lingering tree's member in its tree_close row", lingerCloseReachesSecondClaim},
		{"suspendedPhaseOwners starts the second claim that works a suspended owner's step", suspendedOwnerReachesSecondClaim},
		{"wakeOnSettlement wakes the second claim of a role that works its own task's step", settlementWakeReachesSecondClaim},
		{"claimTargets names the second claim that works a role's step before any claim of it is stored", claimTargetsFallbackReachesSecondClaim},
	} {
		t.Run(tc.name, func(t *testing.T) { tc.reach(t) })
	}
}

func walkSecondAgent(t *testing.T, issue string, role claim.Role) claim.Token {
	t.Helper()
	token, err := claim.AgentToken("legion", issue, claim.NumberedAgentName(role, claim.FirstAgentNumber))
	if err != nil {
		t.Fatalf("second-agent token of %s %s: %v", issue, role, err)
	}
	return token
}

func rowNamesClaim(t *testing.T, pool *pgxpool.Pool, issue, op string, want claim.Token) bool {
	t.Helper()
	for _, req := range superviseRowsOf(t, pool, issue, op) {
		token, err := req.ClaimOf("legion", issue)
		if err == nil && token == want {
			return true
		}
	}
	return false
}

func suspendReachesSecondClaim(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := migratedPool(t)
	engine := New(record.NewStore(), Config{Project: "LEGION"}, nil, testCore)
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Title: "Workflow", Tree: "LEGION-208", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 1}
	second := seedTwoImplementerClaims(t, pool, engine, issue)
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		return engine.suspend(ctx, tx, issue, claim.RoleImplementer, "the issue's pod stops")
	}); err != nil {
		t.Fatalf("suspend the implementer of %s: %v", issue.Key, err)
	}
	if !rowNamesClaim(t, pool, issue.Key, "suspend", second) {
		t.Fatalf("no suspend row of %s names the second claim %s: Engine.suspend must reach every claim of the role", issue.Key, second)
	}
}

func retireTaskReachesSecondClaim(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRootOf(t, pool, "LEGION-208", phase.Implementing)
	second := walkSecondAgent(t, root.Key, claim.RoleImplementer)
	seedStepRun(t, pool, root.Key, root.Generation, []claim.Role{claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer}, 1, second)
	seedEntry(t, pool, root.Key, claim.RoleImplementer, record.RunEntry{Entry: 1}, stepClock)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := engine.store.Issue(ctx, tx, root.Key)
		if err != nil {
			return err
		}
		moved, err := engine.StopForChildren(ctx, tx, *issue, []record.OpenChild{{Key: "LEGION-209", Status: "todo"}}, nil)
		if err == nil && !moved {
			t.Fatalf("the stop left %s in %s, want it moved to awaiting_children", root.Key, issue.Phase)
		}
		return err
	}); err != nil {
		t.Fatalf("the stop of %s for LEGION-209: %v", root.Key, err)
	}
	if !rowNamesClaim(t, pool, root.Key, "retire_task", second) {
		t.Fatalf("no retire_task row of %s names the second claim %s: the stop must name the claim that works the step", root.Key, second)
	}
}

func queuedReadmissionReachesSecondClaim(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRootOf(t, pool, "LEGION-208", phase.Implementing)
	second := walkSecondAgent(t, root.Key, claim.RoleImplementer)
	seedStepRun(t, pool, root.Key, root.Generation, []claim.Role{claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer}, 1, second)
	seedEntry(t, pool, root.Key, claim.RoleImplementer, record.RunEntry{Entry: 1}, stepClock)
	readmission := record.Readmission{Issue: root.Key, Seq: 7}
	seedOutboxRow(t, pool, root.Key, record.SuperviseRequest{Op: "start", Tree: root.Tree, Role: claim.RoleImplementer, Claim: second,
		Generation: root.GenerationOf("start", claim.RoleImplementer), Phase: phase.Implementing, Entry: 1, Task: "implement",
		Readmission: &readmission})
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := engine.store.Issue(ctx, tx, root.Key)
		if err != nil {
			return err
		}
		moved, err := engine.StopForChildren(ctx, tx, *issue, []record.OpenChild{{Key: "LEGION-209", Status: "todo"}}, nil)
		if err == nil && !moved {
			t.Fatalf("the stop left %s in %s, want it moved to awaiting_children", root.Key, issue.Phase)
		}
		return err
	}); err != nil {
		t.Fatalf("the stop of %s for LEGION-209: %v", root.Key, err)
	}
	held := storedIssue(t, pool, root.Key)
	if held.ChildrenWait == nil || held.ChildrenWait.Readmission == nil || *held.ChildrenWait.Readmission != readmission {
		t.Fatalf("%s's hold for its children = %+v, want it keeping the re-admission %+v of the queued start of the second claim %s: "+
			"the stop must read the start of the claim that works the step", root.Key, held.ChildrenWait, readmission, second)
	}
}

func stepStopReachesSecondClaim(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "tester", "reviewer")
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
	second := walkSecondAgent(t, root.Key, claim.RoleTester)
	run := entryOf(t, pool, root.Key, claim.RoleTester)
	seedRunAt(t, pool, root.Key, root.Generation, run.Ref.Place(), second, run.Entry, run.StartedAt, true)
	if result := applyFacts(t, pool, engine)("stop", ownersStop(t, root, "a")); result.Refusal != nil {
		t.Fatalf("the owner's stop was refused: %+v", result.Refusal)
	}
	if !rowNamesClaim(t, pool, root.Key, "step_stop", second) {
		t.Fatalf("no step_stop row of %s names the second claim %s: the stop must name the claim that works the step", root.Key, second)
	}
}

func lookLifeSecondAgent(t *testing.T) (checkRig, claim.Token) {
	t.Helper()
	rig := newCheckRig(t)
	seedMergingChild(t, rig.pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 7, Status: "in_progress", Rank: "U", LastDispatchSeq: 1})
	want := walkSecondAgent(t, "LEGION-209", claim.RoleTester)
	place, placed := record.PlaceOn(phase.Order, phase.Testing)
	if !placed {
		t.Fatal("the default plan has no testing step")
	}
	seedRunAt(t, rig.pool, "LEGION-209", 7, place.StepPlace(plan.DefaultTask), want,
		record.RunEntry{Entry: 2, Task: "Test the change.", Given: "Test the change."}, time.Now().UTC().Truncate(time.Microsecond), false)
	rig.apply("merged", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 43, MergeSHA: "merge-43"})
	rig.closeChild()
	return rig, want
}

func lookStartReachesSecondClaim(t *testing.T) {
	t.Parallel()
	rig, want := lookLifeSecondAgent(t)
	if !rowNamesClaim(t, rig.pool, "LEGION-209", "start", want) {
		t.Fatalf("no start row of LEGION-209 names the second claim %s: lookStart must name the claim that works the check's step", want)
	}
}

func lookRetirementReachesSecondClaim(t *testing.T) {
	t.Parallel()
	rig, want := lookLifeSecondAgent(t)
	if res := rig.apply("pass", intake.CheckReport{Issue: "LEGION-209", Claim: want, Look: 1, Verdict: "pass", Summary: "driven in production"}); res.Refusal != nil {
		t.Fatalf("the pass report = %+v, want it closes the check", res.Refusal)
	}
	if !rowNamesClaim(t, rig.pool, "LEGION-209", "retire_look", want) {
		t.Fatalf("no retire_look row of LEGION-209 names the second claim %s: retireLook must name the claim that works the check's step", want)
	}
}

func checkCloseReachesSecondClaim(t *testing.T) {
	t.Parallel()
	rig, want := lookLifeSecondAgent(t)
	if rowNamesClaim(t, rig.pool, "LEGION-209", "issue_close", want) {
		t.Fatalf("an issue_close row of LEGION-209 names the second claim %s before the pass: the merge's close must spare the claim that works the check's step", want)
	}
	if res := rig.apply("pass", intake.CheckReport{Issue: "LEGION-209", Claim: want, Look: 1, Verdict: "pass", Summary: "driven in production"}); res.Refusal != nil {
		t.Fatalf("the pass report = %+v, want it closes the check", res.Refusal)
	}
	if !rowNamesClaim(t, rig.pool, "LEGION-209", "issue_close", want) {
		t.Fatalf("no issue_close row of LEGION-209 names the second claim %s: closeCheck's issue_close must name the claim that works the check's step", want)
	}
}

// A check's start, retirement and close use its recorded generation, not a newer issue run at
// the same place. Generation takes precedence over OpenedGeneration; legacy checks carrying only
// OpenedGeneration use it. With neither, the existing open-run/own-token rule stays in force.
// Replacing any path's checkWorkerNamed call with the role's open-run worker is its negative control; ignoring
// record.CheckGeneration also fails the recorded-generation cases because generation 8 ran on its own claim.
func TestAChecksClaimFollowsItsRecordedGeneration(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		generation uint64
		opened     uint64
		numbered   bool
	}{
		{"Generation takes precedence over OpenedGeneration", 7, 8, true},
		{"an older check has only OpenedGeneration", 0, 7, true},
		{"a legacy check has neither generation", 0, 0, false},
	} {
		for _, at := range []phase.Phase{phase.Done, phase.Verifying} {
			t.Run(tc.name+"/"+string(at), func(t *testing.T) {
				t.Parallel()
				rig, second := lookLifeSecondAgent(t)
				child := storedIssue(t, rig.pool, "LEGION-209")
				child.Generation++
				seedAt(t, rig.pool, child, phase.Testing)
				seedAt(t, rig.pool, child, at)
				child = storedIssue(t, rig.pool, child.Key)
				check := productionCheck(t, rig.pool, child.Key)
				check.Generation, check.OpenedGeneration = tc.generation, tc.opened
				want := wakeTokenOf(t, child.Key, claim.RoleTester)
				if tc.numbered {
					want = second
				}
				mark := lastOutboxID(t, rig.pool)
				var start record.SuperviseRequest
				factTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
					var err error
					start, err = rig.engine.lookStart(ctx, tx, child, *check, nil, "", "")
					if err != nil {
						return err
					}
					return rig.engine.closeCheck(ctx, tx, check, record.CheckRecorded)
				})
				if got, err := start.ClaimOf("legion", child.Key); err != nil || got != want {
					t.Fatalf("the look start's claim = %q, %v; want %q from the check's generation", got, err, want)
				}
				seen := map[record.SuperviseOp]bool{}
				for _, row := range supervisesSince(t, rig.pool, child.Key, mark) {
					if row.Op != "retire_look" && row.Op != "issue_close" {
						continue
					}
					if got, err := row.ClaimOf("legion", child.Key); err != nil || got != want {
						t.Fatalf("%s's claim = %q, %v; want %q from the check's generation", row.Op, got, err, want)
					}
					seen[row.Op] = true
				}
				if !seen["retire_look"] || !seen["issue_close"] {
					t.Fatalf("the check's retirement and close rows = %v, want both retire_look and issue_close", seen)
				}
			})
		}
	}
}

func retroEndSparesSecondClaim(t *testing.T) {
	t.Parallel()
	rig, want := lookLifeSecondAgent(t)
	child := storedIssue(t, rig.pool, "LEGION-209")
	if check := productionCheck(t, rig.pool, child.Key); child.Phase != phase.Done || check == nil || !check.Open() {
		t.Fatalf("%s stands in %s with its check %+v, want it closed with its check open: the case's premise", child.Key, child.Phase, check)
	}
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		if err := records.MarkRunStarted(t.Context(), tx, child.Key, child.Generation, child.Tree, checkOpened, false); err != nil {
			return err
		}
		if err := records.MarkRetroStarted(t.Context(), tx, child.Key, child.Generation, checkOpened); err != nil {
			return err
		}
		return records.OpenRetroAfterClose(t.Context(), tx, child.Key, child.Generation, child.Tree, checkOpened,
			checkOpened.Add(RetroAfterCloseBound), want, 0)
	})
	mark := lastOutboxID(t, rig.pool)
	if res := rig.apply("retro-report", intake.RetroReport{Issue: child.Key, Claim: want, Generation: child.Generation,
		PlanRating: &record.PlanRating{Rating: 4, Reason: "The plan put the tests first."}}); res.Refusal != nil {
		t.Fatalf("the retro's report = %+v, want it taken", res.Refusal)
	}
	if row, found := runRetroOf(t, rig.pool, child.Key, child.Generation); !found || row.ended == nil || row.endedBy != record.RetroEndReport {
		t.Fatalf("the run_retros row of %s after the report = %+v (found %t), want it ended by the report", child.Key, row, found)
	}
	slot, _ := want.Slot()
	for _, row := range supervisesSince(t, rig.pool, child.Key, mark) {
		if row.Op == "issue_close" && (row.Role == claim.Role(slot) || row.Claim == want) {
			t.Fatalf("the retro's end queued an issue_close of %s (claim %q, %q), the second claim %s: stopIssueAfterRetro must spare the claim that works the open check's step",
				row.Role, row.Claim, row.Reason, want)
		}
	}
}

// TestTheChecksCloseReachesTheRolesOwnClaimThatWorksTheStep covers the check's close where the
// role's own claim works the checking step: its run names that claim, every close row names no
// claim, and the executor reads each as the role's own token (record.SuperviseClaimNamed, ClaimOf).
// The merge's close spares the role's own token and the check's close (closeCheck) reaches it.
func TestTheChecksCloseReachesTheRolesOwnClaimThatWorksTheStep(t *testing.T) {
	t.Parallel()
	rig := newCheckRig(t)
	seedMergingChild(t, rig.pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 7, Status: "in_progress", Rank: "U", LastDispatchSeq: 1})
	own := wakeTokenOf(t, "LEGION-209", claim.RoleTester)
	place, placed := record.PlaceOn(phase.Order, phase.Testing)
	if !placed {
		t.Fatal("the default plan has no testing step")
	}
	seedRunAt(t, rig.pool, "LEGION-209", 7, place.StepPlace(plan.DefaultTask), own,
		record.RunEntry{Entry: 2, Task: "Test the change.", Given: "Test the change."}, time.Now().UTC().Truncate(time.Microsecond), false)
	rig.apply("merged", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 43, MergeSHA: "merge-43"})
	rig.closeChild()
	if rowNamesClaim(t, rig.pool, "LEGION-209", "issue_close", own) {
		t.Fatalf("the merge's close reaches the role's own claim %s before the pass; it must spare the claim the look runs on", own)
	}
	if res := rig.apply("pass", intake.CheckReport{Issue: "LEGION-209", Claim: own, Look: 1, Verdict: "pass", Summary: "driven in production"}); res.Refusal != nil {
		t.Fatalf("the pass report = %+v, want it closes the check", res.Refusal)
	}
	if !rowNamesClaim(t, rig.pool, "LEGION-209", "issue_close", own) {
		t.Fatalf("no issue_close row of LEGION-209 names the role's own claim %s: closeCheck's issue_close must name the claim that works the check's step", own)
	}
}

func seedTwoImplementerClaims(t *testing.T, pool *pgxpool.Pool, engine *Engine, issue record.Issue) claim.Token {
	t.Helper()
	ctx := context.Background()
	own := claim.Token(treeRoleToken(t, issue.Key, claim.RoleImplementer))
	second := walkSecondAgent(t, issue.Key, claim.RoleImplementer)
	for _, token := range []claim.Token{own, second} {
		if _, err := pool.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file,
			state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
			values ($1, 'legion', $2, $3, 'implementer', $4, '', '', 'suspended', 0, 0, 0, 0)`,
			string(token), issue.Tree, issue.Key, int64(issue.Generation)); err != nil {
			t.Fatalf("seed the claim %s: %v", token, err)
		}
	}
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		return recordtest.WriteIssue(ctx, tx, engine.store, issue)
	}); err != nil {
		t.Fatalf("write the issue: %v", err)
	}
	return second
}

func stopLeftTreeReachesSecondClaim(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := migratedPool(t)
	engine := returnEngine()
	left := record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Title: "left", Tree: "LEGION-200", Phase: phase.Implementing, Generation: 2, Status: "in_progress", Rank: "V", LastDispatchSeq: 1}
	second := seedTwoImplementerClaims(t, pool, engine, left)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return engine.StopLeftTree(ctx, tx, left)
	}); err != nil {
		t.Fatalf("stop the left tree of %s: %v", left.Key, err)
	}
	if !rowNamesClaim(t, pool, left.Key, "suspend", second) {
		t.Fatalf("no suspend row of %s names the second claim %s: StopLeftTree must reach every claim of the role", left.Key, second)
	}
}

func leaveReachesSecondClaim(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := migratedPool(t)
	engine := returnEngine()
	root := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Title: "root", Tree: "LEGION-208", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 1}
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		return recordtest.WriteIssue(ctx, tx, engine.store, root)
	}); err != nil {
		t.Fatalf("write the root: %v", err)
	}
	parent := "LEGION-208"
	child := record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Title: "child", Tree: "LEGION-208", Parent: &parent, Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "V", LastDispatchSeq: 1}
	second := seedTwoImplementerClaims(t, pool, engine, child)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return engine.leave(ctx, tx, child, "blocked", "a test")
	}); err != nil {
		t.Fatalf("the leave of %s: %v", child.Key, err)
	}
	if !rowNamesClaim(t, pool, child.Key, "suspend", second) {
		t.Fatalf("no suspend row of %s names the second claim %s: leave must reach every claim of the role", child.Key, second)
	}
}

func lingeringTreeOfTwoClaims(t *testing.T) (*pgxpool.Pool, *Engine, record.Issue, record.Issue, claim.Token) {
	t.Helper()
	ctx := context.Background()
	pool := migratedPool(t)
	engine := returnEngine()
	root := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Title: "root", Tree: "LEGION-208", Phase: phase.Merging, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 1}
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		return recordtest.WriteIssue(ctx, tx, engine.store, root)
	}); err != nil {
		t.Fatalf("write the root: %v", err)
	}
	parent := "LEGION-208"
	member := record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Title: "member", Tree: "LEGION-208", Parent: &parent, Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "V", LastDispatchSeq: 1}
	second := seedTwoImplementerClaims(t, pool, engine, member)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return engine.beginLinger(ctx, tx, root, "done", retroClosePlan{}, "a test")
	}); err != nil {
		t.Fatalf("begin the linger of %s: %v", root.Key, err)
	}
	return pool, engine, root, member, second
}

func beginLingerReachesSecondClaim(t *testing.T) {
	t.Parallel()
	pool, _, _, member, second := lingeringTreeOfTwoClaims(t)
	if !rowNamesClaim(t, pool, member.Key, "suspend", second) {
		t.Fatalf("no suspend row of %s names the second claim %s: beginLinger must reach every claim of the role", member.Key, second)
	}
}

func lingerCloseReachesSecondClaim(t *testing.T) {
	t.Parallel()
	pool, engine, root, member, second := lingeringTreeOfTwoClaims(t)
	if _, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "outbox", LingerEventID(root.Key, root.Generation),
		intake.LingerExpired{Issue: root.Key, Generation: root.Generation}, engine, admissionStub{}); err != nil {
		t.Fatalf("ApplyFact the expiry of the linger of %s: %v", root.Key, err)
	}
	closes := superviseRowsOf(t, pool, member.Key, "tree_close")
	closed := func(want claim.Token) bool {
		for _, row := range closes {
			if token, err := row.ClaimOf("legion", member.Key); err == nil && token == want && row.Linger == root.Generation {
				return true
			}
		}
		return false
	}
	if !closed(second) {
		t.Fatalf("no tree_close row of %s for the linger of generation %d names the second claim %s (rows %+v): closeTreeRows must reach every claim of the role",
			member.Key, root.Generation, second, closes)
	}
	if own := claim.Token(treeRoleToken(t, member.Key, claim.RoleImplementer)); !closed(own) {
		t.Fatalf("no tree_close row of %s for the linger of generation %d names the role's own claim %s beside the second claim %s: the close reaches each claim of the role by a row of its own",
			member.Key, root.Generation, own, second)
	}
}

func suspendedOwnerReachesSecondClaim(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		role claim.Role
		seed func(t *testing.T, pool *pgxpool.Pool) (*Engine, string, intake.Fact)
	}{
		{"the boot's resume by rule", claim.RoleImplementer, seedBootsSuspendedStep},
		{"the cutover's repair of a released merger", claim.RoleMerger, seedCutoversReleasedMerge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const key = "LEGION-208"
			pool := migratedPool(t)
			engine, id, fact := tc.seed(t, pool)
			if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "daemon", id, fact, engine, admissionStub{}); err != nil {
				t.Fatalf("apply %s: %v", id, err)
			}
			second, own := walkSecondAgent(t, key, tc.role), claim.Token(treeRoleToken(t, key, tc.role))
			var named, ownStarts []record.SuperviseRequest
			for _, start := range superviseRowsOf(t, pool, key, "start") {
				token, err := start.ClaimOf("legion", key)
				if err != nil {
					t.Fatalf("read the claim of a start of %s: %v", key, err)
				}
				switch token {
				case second:
					named = append(named, start)
				case own:
					ownStarts = append(ownStarts, start)
				}
			}
			if len(named) != 1 || named[0].Role != tc.role || !named[0].RuleResume {
				t.Fatalf("%s queued the starts %+v naming the second claim %s, want one rule resume of the %s: suspendedPhaseOwners must reach the stored suspended claim that works the step",
					tc.name, named, second, tc.role)
			}
			if len(ownStarts) != 0 {
				t.Fatalf("%s queued the starts %+v of the role's own claim %s, which works no step, want none beside the second claim's", tc.name, ownStarts, own)
			}
		})
	}
}

func seedBootsSuspendedStep(t *testing.T, pool *pgxpool.Pool) (*Engine, string, intake.Fact) {
	t.Helper()
	root := stepRoot(t, pool, phase.Implementing)
	seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
	agent := claim.NumberedAgentName(claim.RoleImplementer, claim.FirstAgentNumber)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{agent}, state: record.TaskRunning, place: stepPlace(1)})
	second := seedSuspendedAgent(t, pool, root.Key, claim.RoleImplementer, agent)
	seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleImplementer, Claim: second,
		StepTask: "a", StepPlace: 1, Entry: 1, EntryTask: "work of a"})
	seedRunAt(t, pool, root.Key, root.Generation, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 1}, second,
		record.RunEntry{Entry: 1, Task: "work of a"}, stepClock, true)
	seedSuspendedAgent(t, pool, root.Key, claim.RoleImplementer, "implementer")
	return testEngine(config.DesignGateRootIssues, nil), "boot:LEGION:1", intake.DaemonBooted{Boot: 1}
}

func seedCutoversReleasedMerge(t *testing.T, pool *pgxpool.Pool) (*Engine, string, intake.Fact) {
	t.Helper()
	root := stepRoot(t, pool, phase.Merging)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "reviewer")
	seedAt(t, pool, root, phase.Merging)
	agent := claim.NumberedAgentName(claim.RoleMerger, claim.FirstAgentNumber)
	second := seedReleasedAgent(t, pool, root.Key, claim.RoleMerger, agent)
	seedReleasedAgent(t, pool, root.Key, claim.RoleMerger, "merger")
	seedRunAt(t, pool, root.Key, root.Generation, record.StepPlace{Task: "a", Kind: record.PlaceMerge}, second,
		record.RunEntry{Entry: 1, Task: "Merge the pull request."}, time.Now().UTC().Truncate(time.Microsecond), true)
	seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleMerger, Claim: second, StepTask: "a", HandoffCommit: "head"})
	engine := testEngine(config.DesignGateRootIssues, nil)
	engine.cfg.Pods = wakePods(t, pool)
	return engine, "cutover-merger-repair:LEGION", intake.CutoverMergerRepair{}
}

func seedReleasedAgent(t *testing.T, pool *pgxpool.Pool, key string, role claim.Role, agent claim.Agent) claim.Token {
	t.Helper()
	token := agentClaim(t, key, agent)
	if _, err := pool.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, launch_failures, prompt_failures, prompt_retires, uncertain_streak, suspended_by)
		values ($1, 'legion', $2, $2, $3, 1, 'ses', '/sessions/ses.jsonl', 'suspended', 0, 0, 0, 0, 'released')`,
		string(token), key, string(role)); err != nil {
		t.Fatalf("seed the released claim of %s on %s: %v", agent, key, err)
	}
	return token
}

func settlementWakeReachesSecondClaim(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	agent := claim.NumberedAgentName(claim.RoleImplementer, claim.FirstAgentNumber)
	rig := newWakeRigOn(t, func(pool *pgxpool.Pool) {
		seedTasks(t, pool, key, wakeIssueGeneration,
			planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{claim.Agent(claim.RoleImplementer)}, state: record.TaskRunning, place: stepPlace(1)},
			planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{agent}, state: record.TaskRunning, place: stepPlace(1)},
			planTask{id: "z", steps: []string{"reviewer"}, agents: []claim.Agent{"reviewer-z"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
	})
	own, second := wakeToken(t, claim.RoleImplementer), agentClaim(t, key, agent)
	for _, run := range []struct {
		task  string
		token claim.Token
	}{{"a", own}, {"b", second}} {
		seedRunAt(t, rig.pool, key, wakeIssueGeneration, record.StepPlace{Task: run.task, Kind: record.PlaceStep, Place: 1}, run.token,
			record.RunEntry{Entry: 1}, stepClock, true)
	}
	if _, err := rig.pool.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation,
		session, session_file, state, suspended_by, serving_generation, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, $2, $3, $3, 'implementer', 1, 'session-implementer-2', '', 'suspended', 'released', $4, 0, 0, 0, 0)`,
		string(second), wakeProjectToken(t), key, wakeIssueGeneration); err != nil {
		t.Fatalf("seed the released claim %s: %v", second, err)
	}
	var woke []claim.Token
	if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		woke, err = rig.engine.wakeOnSettlement(ctx, tx, settlement("head1", "build"))
		return err
	}); err != nil {
		t.Fatalf("wake on the settlement of %s's pull request: %v", key, err)
	}
	if len(woke) != 2 || !slices.Contains(woke, own) || !slices.Contains(woke, second) {
		t.Fatalf("the settlement woke %v, want the role's own claim %s (task a's worker) and the second claim %s (task b's worker), each once",
			woke, own, second)
	}
	if !rowNamesClaim(t, rig.pool, key, "start", second) {
		t.Fatalf("no start row of %s names the second claim %s: the settlement's wake must start the claim that works task b's step", key, second)
	}
}

func claimTargetsFallbackReachesSecondClaim(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := migratedPool(t)
	engine := New(record.NewStore(), Config{Project: "LEGION"}, nil, testCore)
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Title: "Workflow", Tree: "LEGION-208", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 1}
	own := claim.Token(treeRoleToken(t, issue.Key, claim.RoleImplementer))
	second := walkSecondAgent(t, issue.Key, claim.RoleImplementer)
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		return recordtest.WriteIssue(ctx, tx, engine.store, issue)
	}); err != nil {
		t.Fatalf("write the issue: %v", err)
	}
	if _, err := pool.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, 'legion', $2, $3, 'implementer', $4, '', '', 'suspended', 0, 0, 0, 0)`,
		string(own), issue.Tree, issue.Key, int64(issue.Generation)); err != nil {
		t.Fatalf("seed the own claim %s: %v", own, err)
	}
	seedStepRun(t, pool, issue.Key, issue.Generation, []claim.Role{claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer}, 1, second)
	var stored int
	if err := pool.QueryRow(ctx, `select count(*) from claims where token = $1`, string(second)).Scan(&stored); err != nil || stored != 0 {
		t.Fatalf("premise: the second claim %s is stored %d times (%v), want none", second, stored, err)
	}
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		return engine.suspend(ctx, tx, issue, claim.RoleImplementer, "the issue's pod stops")
	}); err != nil {
		t.Fatalf("suspend the implementer of %s: %v", issue.Key, err)
	}
	if !rowNamesClaim(t, pool, issue.Key, "suspend", second) {
		t.Fatalf("no suspend row of %s names the second claim %s, the step's worker no claim of which is stored: claimTargets must reach it by its step",
			issue.Key, second)
	}
	if !rowNamesClaim(t, pool, issue.Key, "suspend", own) {
		t.Fatalf("no suspend row of %s reaches the role's own stored claim %s beside the second claim %s", issue.Key, own, second)
	}
}
