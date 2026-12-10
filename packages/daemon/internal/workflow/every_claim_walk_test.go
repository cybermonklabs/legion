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
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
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
		{"capAgents prompts the second claim of a role once across its task's steps", capPromptReachesSecondClaim},
		{"wakeOnSettlement wakes the second claim of a role that works its own task's step", settlementWakeReachesSecondClaim},
		{"claimTargets names the second claim that works a role's step before any claim of it is stored", claimTargetsFallbackReachesSecondClaim},
	} {
		t.Run(tc.name, func(t *testing.T) { tc.reach(t) })
	}
}

// capPromptReachesSecondClaim gives the task two stored implementer claims and prompts each
// step's own worker, from an open or ended run where recorded and otherwise from its planned
// claim. Repeated steps of one agent still prompt that claim only once.
func capPromptReachesSecondClaim(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"recorded open run", "recorded ended runs", "no recorded runs"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := stepEngine(nil)
			root := stepRoot(t, pool, phase.Admitted)
			second := seedTwoImplementerClaims(t, pool, engine, root)
			plannedSecond := claim.Agent("implementer-2")
			if state != "no recorded runs" {
				// Recorded workers must override the plan's different pre-run claim.
				plannedSecond = "implementer"
			}
			seedPlanSteps(t, pool, root.Key, root.Generation, []record.PlanStep{
				{Issue: root.Key, Generation: root.Generation, Task: "a", Position: 1, Role: "implementer", Type: plan.TypeImplementation, AgentKey: "first", Agent: "implementer"},
				{Issue: root.Key, Generation: root.Generation, Task: "a", Position: 2, Role: "implementer", Type: plan.TypeImplementation, AgentKey: "second", Agent: plannedSecond},
				{Issue: root.Key, Generation: root.Generation, Task: "a", Position: 3, Role: "implementer", Type: plan.TypeImplementation, AgentKey: "second", Agent: plannedSecond},
				{Issue: root.Key, Generation: root.Generation, Task: "a", Position: 4, Role: "tester", Type: plan.TypeTesting, Agent: "tester"},
				{Issue: root.Key, Generation: root.Generation, Task: "a", Position: 5, Role: "reviewer", Type: plan.TypeReview, Agent: "reviewer"},
			})
			own := claim.Token(treeRoleToken(t, root.Key, claim.RoleImplementer))
			if state != "no recorded runs" {
				for i, token := range []claim.Token{own, second, second} {
					seedRunAt(t, pool, root.Key, root.Generation, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: i + 1},
						token, record.RunEntry{Entry: int64(i + 1)}, stepClock.Add(time.Duration(i)*time.Minute), state == "recorded open run" && i == 2)
				}
			}
			seedRecord(t, pool, func(tx pgx.Tx) error {
				runs, err := engine.store.Runs(t.Context(), tx, []string{root.Key})
				if err != nil {
					return err
				}
				if state == "no recorded runs" {
					if len(runs) != 0 {
						t.Fatalf("the pre-run fixture holds runs %+v, want none", runs)
					}
					return nil
				}
				if len(runs) != 3 {
					t.Fatalf("the recorded fixture holds runs %+v, want all three implementer steps", runs)
				}
				for i, token := range []claim.Token{own, second, second} {
					place := record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: i + 1}
					found := false
					for _, run := range runs {
						if run.Ref.Place() != place {
							continue
						}
						found = true
						wantMark := record.RunEnded
						if state == "recorded open run" && i == 2 {
							wantMark = record.RunOpen
						}
						if run.Ref.Generation() != root.Generation || run.Claim != token || run.Mark != wantMark {
							t.Fatalf("run of %+v = %+v, want generation %d, claim %s, mark %s", place, run, root.Generation, token, wantMark)
						}
					}
					if !found {
						t.Fatalf("the fixture holds no run of %+v", place)
					}
				}
				return nil
			})
			w := readOnlyWalk(t, pool, engine, root.Key)
			for range 3 {
				seedRecord(t, pool, func(tx pgx.Tx) error {
					return engine.recordRound(t.Context(), tx, root, w, nil, nil)
				})
			}
			topics := capTopicOf(t, root.Key, claim.RoleImplementer) + ", the implementer-2 at `" + notify.RoleTopicPrefix + string(second) + "`, " +
				capTopicOf(t, root.Key, claim.RoleTester) + " and " + capTopicOf(t, root.Key, claim.RoleReviewer)
			body := capPromptWords(root.Key, "a", topics, "the implementer or the implementer-2")
			assertCapPrompts(t, pool, root.Key, []record.CapPrompt{
				{Role: claim.RoleImplementer, Claim: own, Body: body},
				{Role: claim.RoleImplementer, Claim: second, Body: body},
				{Role: claim.RoleTester, Claim: claim.Token(treeRoleToken(t, root.Key, claim.RoleTester)), Body: body},
				{Role: claim.RoleReviewer, Claim: claim.Token(treeRoleToken(t, root.Key, claim.RoleReviewer)), Body: body},
			})
		})
	}
}

// walkSecondAgent is the token of a numbered agent of role on issue, the role's numbered name
// (claim.NumberedAgentName): a second claim of the role beside its own token (record.Run.Claim).
func walkSecondAgent(t *testing.T, issue string, role claim.Role) claim.Token {
	t.Helper()
	token, err := claim.AgentToken("legion", issue, claim.NumberedAgentName(role, claim.FirstAgentNumber))
	if err != nil {
		t.Fatalf("second-agent token of %s %s: %v", issue, role, err)
	}
	return token
}

// rowNamesClaim is whether a supervise row of op queued for issue names want, the claim it acts on
// (record.SuperviseRequest.ClaimOf, as the executor reads it).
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

// suspendReachesSecondClaim seeds an issue whose implementer role holds two stored claims — the
// role's own and a numbered agent's — and checks that Engine.suspend enqueues a suspend row naming the
// second claim (claimTargets reaches every stored claim of the role). A suspend narrowed to the
// role's own token would name it in no row, and the second claim would run on.
func suspendReachesSecondClaim(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := migratedPool(t)
	engine := New(record.NewStore(), Config{Project: "LEGION"}, nil)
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

// retireTaskReachesSecondClaim seeds a root in implementing with an open Dispatch child, whose
// implementer step's open run a numbered agent works, and checks that the
// admission pass's stop (StopForChildren) enqueues a retire_task row naming that claim. A read
// narrowed to the role's own token would name it in no row, and the numbered agent would run on.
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

// queuedReadmissionReachesSecondClaim seeds a root in implementing whose implementer step a
// numbered agent works (its open run names the implementer-2 claim), with that claim's start of
// implementing queued under a person's re-admission and naming its own claim, as started and
// StartPromotedWorker queue it, and an open Dispatch child. The admission pass's stop
// (StopForChildren) holds the start, and the hold keeps its re-admission (queuedReadmission) for
// the return's start. A read of the queued start by the role's own token matches no row of the
// second claim, so the hold would keep no re-admission, and the return's start of the numbered
// agent would wait out the hour of its failed launches.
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

// stepStopReachesSecondClaim stops a task at testing whose tester step a numbered agent works, and
// checks that stopTask's step_stop names that claim. A read narrowed to the role's own token would
// name it in no row, and the numbered agent's process would run on.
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

// lookLifeSecondAgent seeds a merging child (LEGION-209) whose ended tester run names its numbered
// agent, then applies its merge and close to open a production check. The look's start, retirement
// and check close must each reach that ended run's claim, not the tester's own token. The numbered
// run is the latest run of the tester's place: it starts after the runs the merging seed wrote
// (recordtest.SeedAt starts them minutes before now), as a later start of a place always does.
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

// lookStartReachesSecondClaim checks that the production check's look start (lookStart) names the
// second claim that worked the checking role's ended run. Replacing lookStart's checkWorkerNamed
// call with workerNamed is the negative control: an open-run reader misses the ended tester run.
func lookStartReachesSecondClaim(t *testing.T) {
	t.Parallel()
	rig, want := lookLifeSecondAgent(t)
	if !rowNamesClaim(t, rig.pool, "LEGION-209", "start", want) {
		t.Fatalf("no start row of LEGION-209 names the second claim %s: lookStart must name the claim that works the check's step", want)
	}
}

// lookRetirementReachesSecondClaim checks that the look's retirement (retireLook, driven by the
// check's pass) names the second claim that worked the checking role's ended run. The pass
// retires the look twice, and both retire_look rows come out of retireLook's one enqueue: the
// report's names the claim the report carries (checkReported's reported token), and the check's
// close names the claim of the checking run at the check's generation (markCheckClosed,
// checkWorkerNamed). A control that narrowed checkWorkerNamed alone would leave the report's row
// naming the second claim, so the negative control narrows that enqueue to the role's own token
// (the retire_look row names no claim: Claim "" in place of named): no retire_look row then
// names the numbered claim, and the look's task would stay on it.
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

// checkCloseReachesSecondClaim checks that the check's close (closeCheck's issue_close, driven by
// the pass) names the second claim that works the checking role's step, and no other row does
// before it: the issue's close at the merge spares that claim (leave's spare of the checking role's
// step worker), so the issue_close that names it is closeCheck's alone. Replacing checkClosed's
// checkWorkerNamed call with workerNamed is the negative control: it names the role's own token.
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
// Replacing any path's checkWorkerNamed call with workerNamed is its negative control; ignoring
// checkGeneration also fails the recorded-generation cases because generation 8 ran on its own claim.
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

// retroEndSparesSecondClaim opens the retro after the issue's close on the second claim that works
// the checking role's step of its open production check, as the retro's agent
// (record.RunRetro.Agent), and checks that the retro's end at its report (finishRetroAfterClose's
// stopIssueAfterRetro) queues no issue_close of that claim: the check's close stops it
// (closeCheck), and the check's looks run on it until then. A read narrowed to the role's own token
// would find the retro's agent working no open check, and the retro's end would close the claim by
// its slot (`tester-2`).
func retroEndSparesSecondClaim(t *testing.T) {
	t.Parallel()
	rig, want := lookLifeSecondAgent(t)
	child := storedIssue(t, rig.pool, "LEGION-209")
	if check := productionCheck(t, rig.pool, child.Key); child.Phase != phase.Done || check == nil || !check.Open() {
		t.Fatalf("%s stands in %s with its check %+v, want it closed with its check open: the case's premise", child.Key, child.Phase, check)
	}
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		// A run the record holds no row of gets its start at the retro's first, on the line of the
		// release before, as the workflow's markRunStartedAtRetro writes it; a row it holds keeps it.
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
		PlanRating: record.PlanRating{Rating: 4, Reason: "The plan put the tests first."}}); res.Refusal != nil {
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

// seedTwoImplementerClaims stores issue and two claims of its implementer role — the role's own
// token and a numbered agent's — both suspended, and answers the numbered agent's token: the state a
// walk's row seeds to check a request reaches the second claim.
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
		return engine.store.PutIssue(ctx, tx, issue)
	}); err != nil {
		t.Fatalf("write the issue: %v", err)
	}
	return second
}

// stopLeftTreeReachesSecondClaim seeds a child carried into another tree, still holding two claims
// of its implementer role in the old tree, and checks that StopLeftTree's old-tree suspend names the
// second claim. A read narrowed to the role's own token would name it in no suspend row, and the
// numbered agent's claim would run on in the old tree.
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

// leaveReachesSecondClaim seeds a child that leaves the workflow blocked, holding two claims of its
// implementer role, and checks that its leave's close (leave's everyClaim) names the second claim in
// a suspend row. A read narrowed to the role's own token would name it in no suspend row.
func leaveReachesSecondClaim(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := migratedPool(t)
	engine := returnEngine()
	root := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Title: "root", Tree: "LEGION-208", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 1}
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		return engine.store.PutIssue(ctx, tx, root)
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

// lingeringTreeOfTwoClaims seeds a root in merging and its member LEGION-209 in implementing,
// holding two claims of its implementer role (seedTwoImplementerClaims), and begins the root's
// linger as the root's close does (beginLinger): the state both walks of the linger read, the
// suspend of the member's claims and, at the linger's expiry, the tree's close (closeTreeRows). It
// answers the pool, the engine, the root, the member and the numbered agent's token.
func lingeringTreeOfTwoClaims(t *testing.T) (*pgxpool.Pool, *Engine, record.Issue, record.Issue, claim.Token) {
	t.Helper()
	ctx := context.Background()
	pool := migratedPool(t)
	engine := returnEngine()
	root := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Title: "root", Tree: "LEGION-208", Phase: phase.Merging, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 1}
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		return engine.store.PutIssue(ctx, tx, root)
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

// beginLingerReachesSecondClaim seeds a root whose tree begins lingering with a member holding two
// claims of its implementer role, and checks that beginLinger's suspend of the member's claims names
// the second claim. A read narrowed to the role's own token would name it in no suspend row.
func beginLingerReachesSecondClaim(t *testing.T) {
	t.Parallel()
	pool, _, _, member, second := lingeringTreeOfTwoClaims(t)
	if !rowNamesClaim(t, pool, member.Key, "suspend", second) {
		t.Fatalf("no suspend row of %s names the second claim %s: beginLinger must reach every claim of the role", member.Key, second)
	}
}

// lingerCloseReachesSecondClaim applies the expiry of the linger lingeringTreeOfTwoClaims begins
// (intake.LingerExpired, under the event id the outbox's linger_close row applies it by) and
// checks that the tree's close (lingerExpired's closeTreeRows) queues, for the root generation
// whose linger it closes, a tree_close of the member's second claim beside the one of the role's
// own claim: the close writes one row for each stored claim of the member (claimTargets), naming
// the claim where it is not its role's own token. A close whose rows named the role's own token
// for every target would close the own claim twice and leave the numbered agent's claim running
// in the tree the close deletes.
func lingerCloseReachesSecondClaim(t *testing.T) {
	t.Parallel()
	pool, engine, root, member, second := lingeringTreeOfTwoClaims(t)
	if _, err := intake.ApplyFact(context.Background(), pool, "outbox", LingerEventID(root.Key, root.Generation),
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

// suspendedOwnerReachesSecondClaim seeds LEGION-208 whose one running step a numbered agent of its
// role works — the step's open run is that agent's claim — beside the role's own claim, which
// works no step, both stored suspended, and applies each fact that starts the suspended owners of
// the project's unfinished phases in running trees (suspendedPhaseOwners, whose read of the stored
// suspended claims by token is suspendedRuns'): the boot's resume by rule of a claim the daemon
// suspended (booted), at an implementer's step, and the cutover's repair of a merger the idle
// release left released (cutoverMergerRepair), at the merge. The two share that read and the
// start they build (startSuspendedOwner), and each picks its owners by terms of its own. Each must
// queue one rule resume naming the second claim and no start of the role's own claim. A read of
// the suspended claims narrowed to the role's own token answers no suspended owner of the step, so
// neither fact starts the numbered agent, which stays suspended with its step's work undone.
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
			if _, err := intake.ApplyFact(t.Context(), pool, "daemon", id, fact, engine, admissionStub{}); err != nil {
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

// seedBootsSuspendedStep is the boot's case of suspendedOwnerReachesSecondClaim, as
// TestTheBootResumesEachTasksSuspendedClaimOfOneRole seeds its tasks: LEGION-208 holding a slot in
// implementing, its one task a at the implementer's step, which the plan gives the numbered agent
// implementer-2 and whose open run is that agent's claim, raised at entry 1, and the role's own
// claim beside it, each suspended by the daemon's rule (seedSuspendedAgent). It answers the engine
// and the boot's fact under its event id.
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

// seedCutoversReleasedMerge is the cutover's case of suspendedOwnerReachesSecondClaim:
// LEGION-208 in merging on its one-task plan `implementer reviewer`, its pull request #42 open,
// the merge's open run on the numbered merger merger-2, as
// TestEnteringMergingUsesTheMergersOwnClaimInsteadOfAStaleRun seeds one, started after the runs
// the merging seed wrote, the merger's row of the merge holding a READY head, and the merger's own
// claim and merger-2's both left released by the idle release (seedReleasedAgent) with no backstop
// armed: the merger the `awaiting_merge` cutover left stopped. The repair reads the backstops from
// the pod records (Config.Pods). It answers the engine and the repair's fact under its event id.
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

// seedReleasedAgent records the claim of agent on key, a root, as a claim of role the idle release
// left suspended as `released`, the one suspension the cutover's repair of a stopped merger acts on
// (cutoverMergerRepair), as seedSuspendedAgent records one the daemon's rule suspended, and
// answers its token (agentClaim).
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

// settlementWakeReachesSecondClaim seeds the wake rig's LEGION-208 on a plan of two tasks, a and b,
// each running at its implementer's step: a's agent the role's own name, whose open run is the
// role's own claim, and b's the numbered agent implementer-2, whose open run is that agent's claim,
// each claim left `released` by the pod's release and serving the issue's run. A CI settlement of
// the issue's pull request, whose branch no one task holds, wakes the worker of each step that
// takes work (wakeOnSettlement, settlementWakeRoles): the implementer's step of each task, whose
// worker is the claim of that task's own stored run (mergeForwardAskedWorker). So it wakes both
// claims, each once, and queues a wake's start naming implementer-2's claim. A read of each task's
// worker narrowed to the role's own token wakes the own claim once, for both tasks, and leaves
// implementer-2's claim released with its step's settlement untold.
func settlementWakeReachesSecondClaim(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	agent := claim.NumberedAgentName(claim.RoleImplementer, claim.FirstAgentNumber)
	rig := newWakeRigOn(t, func(pool *pgxpool.Pool) {
		seedTasks(t, pool, key, wakeIssueGeneration,
			planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{claim.Agent(claim.RoleImplementer)}, state: record.TaskRunning, place: stepPlace(1)},
			planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{agent}, state: record.TaskRunning, place: stepPlace(1)})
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

// claimTargetsFallbackReachesSecondClaim seeds LEGION-208 in implementing whose implementer's step
// the numbered agent implementer-2 works (the step's open run is that agent's claim, seedStepRun)
// while the role's own claim is the role's one stored claim: a start already past its fences brings
// the agent's claim up after a walk reads the stored claims. claimTargets gives each stored claim a
// target and, in its second loop, each role whose step's worker (RoleWorker) is none of the stored
// claims a target by that worker, named. So Engine.suspend of the implementer queues a suspend row
// of the role's own stored claim and one naming implementer-2's claim. A worker read narrowed to the
// role's own token finds the own claim already reached and queues no row of implementer-2's, which
// runs on once it comes up.
func claimTargetsFallbackReachesSecondClaim(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := migratedPool(t)
	engine := New(record.NewStore(), Config{Project: "LEGION"}, nil)
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Title: "Workflow", Tree: "LEGION-208", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 1}
	own := claim.Token(treeRoleToken(t, issue.Key, claim.RoleImplementer))
	second := walkSecondAgent(t, issue.Key, claim.RoleImplementer)
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		return engine.store.PutIssue(ctx, tx, issue)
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
