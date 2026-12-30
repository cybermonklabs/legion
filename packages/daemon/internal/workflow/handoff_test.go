package workflow

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func TestTheHandoffWriterOfEachPhaseIsTheRoleTheWorkflowStartsOnIt(t *testing.T) {
	t.Parallel()
	handoffs := 0
	for _, p := range phase.All {
		word, writer, ok := phase.Handoff(p)
		if !ok {
			continue
		}
		handoffs++
		if writer != recordtest.LineRole(p) || handoffWord(writer) != word {
			t.Errorf("phase %s: phase.Handoff names %q written by %q; recordtest.LineRole names %q, and handoffWord(%q) is %q", p, word, writer, recordtest.LineRole(p), writer, handoffWord(writer))
		}
	}
	if handoffs != 4 {
		t.Errorf("phase.Handoff names %d phases with a handoff, want planning, implementing, testing and reviewing", handoffs)
	}
}

func TestIgnoredCompletionsAreRefused(t *testing.T) {
	t.Parallel()
	implementer, tester := wakeTokenOf(t, "LEGION-208", claim.RoleImplementer), wakeTokenOf(t, "LEGION-208", claim.RoleTester)
	for _, tc := range []struct {
		name    string
		current phase.Phase
		fact    intake.HandoffComplete
		status  int
		code    string
		unspent bool
	}{
		{
			name: "role no longer owns the phase", current: phase.Testing,
			fact:   intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: implementer, Commit: "late", HandoffRecord: "implement-late", HandoffVersion: 3},
			status: 409, code: "HANDOFF_NOT_CURRENT_PHASE",
		},
		{
			name: "tester carrying no report", current: phase.Testing,
			fact:   intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleTester, Claim: tester, Verdict: "pass"},
			status: 400, code: "HANDOFF_REPORT_REQUIRED", unspent: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: tc.current, Generation: 1, Status: PhaseStatus(tc.current), Rank: "U"}, tc.current)
			seedGate(t, pool, record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact", LatestVersion: 1, ApprovedVersion: new(1)})
			engine := testEngine(config.DesignGateRootIssues, nil)
			result, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "api", tc.name, tc.fact, completion(pool, engine, tc.name), engine, admissionStub{})
			if err != nil {
				t.Fatalf("ApplyFact: %v", err)
			}
			if result.Refusal == nil || result.Refusal.Status != tc.status || result.Refusal.Code != tc.code || result.Unspent != tc.unspent {
				t.Fatalf("refusal = %+v, unspent %t; want %d %s, unspent %t", result.Refusal, result.Unspent, tc.status, tc.code, tc.unspent)
			}
			assertPhase(t, pool, tc.current)
			assertOutboxKinds(t, pool, []string{})
			var rows int
			if err := pool.QueryRow(t.Context(), "select count(*) from phases where issue = 'LEGION-208' and (handoff_commit <> '' or handoff_record <> '')").Scan(&rows); err != nil {
				t.Fatalf("count recorded handoffs: %v", err)
			}
			if rows != 0 {
				t.Fatalf("a refused completion recorded %d handoff rows", rows)
			}
		})
	}
}

func TestArchitectUnchangedByAWorkersCompletionAtAdmitted(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		at       phase.Phase
		recorded bool
	}{
		{name: "the issue stands at admitted", at: phase.Admitted},
		{name: "the control, the issue has moved on to implementing", at: phase.Implementing, recorded: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
				Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: tc.at, Generation: 1, Status: "in_progress", Rank: "U"}, tc.at)
			seedGate(t, pool, record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact", LatestVersion: 1, ApprovedVersion: new(1)})
			token := seedPhaseWorker(t, pool, "LEGION-208", claim.RolePlanner, "")
			if tc.at == phase.Admitted {
				seedDefaultPlan(t, pool, "LEGION-208", 1)
			}
			seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RolePlanner, Claim: token})
			seedRunAt(t, pool, "LEGION-208", 1, record.StepPlace{Task: defaultTask, Kind: record.PlaceStep, Place: 1}, token,
				record.RunEntry{Entry: 1, Task: "plan this change"}, stepClock, false)

			engine := testEngine(config.DesignGateRootIssues, nil)
			result, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "api", "planner-late", intake.HandoffComplete{Generation: 1, Issue: "LEGION-208",
				Role: claim.RolePlanner, Claim: token, Commit: "late", HandoffRecord: "plan", HandoffVersion: 2},
				completion(pool, engine, "planner-late"), engine, admissionStub{})
			if err != nil {
				t.Fatalf("ApplyFact: %v", err)
			}
			assertPhase(t, pool, tc.at)
			var rows int
			if err := pool.QueryRow(t.Context(), "select count(*) from phases where issue = 'LEGION-208' and role = 'planner' and handoff_record <> ''").Scan(&rows); err != nil {
				t.Fatalf("count the planner's recorded handoff: %v", err)
			}
			if !tc.recorded {
				if result.Refusal == nil || result.Refusal.Code != "HANDOFF_NOT_CURRENT_PHASE" {
					t.Fatalf("refusal = %+v, want 409 HANDOFF_NOT_CURRENT_PHASE", result.Refusal)
				}
				if rows != 0 {
					t.Fatalf("the refused completion recorded the planner's handoff on %d rows", rows)
				}
				return
			}
			if result.Refusal != nil || rows != 1 {
				t.Fatalf("refusal = %+v and %d planner rows hold the handoff, want the completion recorded on the planner's row", result.Refusal, rows)
			}
		})
	}
}

func assertPhase(t *testing.T, pool *pgxpool.Pool, want phase.Phase) {
	t.Helper()
	var got string
	if err := pool.QueryRow(t.Context(), "select phase from issues where key = 'LEGION-208'").Scan(&got); err != nil {
		t.Fatalf("read phase: %v", err)
	}
	if got != string(want) {
		t.Fatalf("phase = %q, want %q", got, want)
	}
}

func phaseRowOf(t *testing.T, pool *pgxpool.Pool, role claim.Role) record.PhaseRow {
	t.Helper()
	var row record.PhaseRow
	seedRecord(t, pool, func(tx pgx.Tx) error {
		rows, err := record.NewStore().Phases(t.Context(), tx, "LEGION-208")
		for _, r := range rows {
			if r.Role == role {
				row = r
			}
		}
		return err
	})
	return row
}

func TestARerunTesterIsNotCompletedByItsLastRunsRecord(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root",
		Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U"}, phase.Testing)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", HeadSHA: "head"})
	implementer, tester := wakeTokenOf(t, "LEGION-208", claim.RoleImplementer), wakeTokenOf(t, "LEGION-208", claim.RoleTester)
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: implementer, HandoffRecord: "implement-1", HandoffVersion: 1})
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleTester, Claim: tester})
	engine := testEngine(config.DesignGateRootIssues, nil)
	applyRefusingNothing(t, pool, engine,
		intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleTester, Claim: tester, Summary: "two scenarios fail", Verdict: "fail", HandoffRecord: "test-1", HandoffVersion: 1})
	assertPhase(t, pool, phase.Implementing)
	applyRefusingNothing(t, pool, engine,
		intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: implementer, Summary: "fixed", Commit: "head", HandoffRecord: "implement-2", HandoffVersion: 2})
	assertPhase(t, pool, phase.Testing)
	if tester := phaseRowOf(t, pool, claim.RoleTester); tester.Completed() || tester.HandoffReport != "" {
		t.Fatalf("the re-run tester's row = %+v, want no handoff", tester)
	}
}

func TestAnImplementerHandoffOnAPullRequestClosedWithoutMergingLeavesTheIssueInImplementing(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	ctx := context.Background()
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"}, phase.Implementing)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestClosed, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", HeadSHA: "handoff-0", Failing: []string{}})
	engine := testEngine(config.DesignGateRootIssues, nil)
	result, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "api", "implement-0", intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: wakeTokenOf(t, "LEGION-208", claim.RoleImplementer), Commit: "handoff-0", HandoffRecord: "implement-record-0", HandoffVersion: 1}, completion(pool, engine, "implement-0"), engine, admissionStub{})
	if err != nil {
		t.Fatalf("ApplyFact handoff: %v", err)
	}
	if result.Refusal == nil || result.Refusal.Status != 409 || result.Refusal.Code != "HANDOFF_NO_PULL_REQUEST" ||
		!strings.Contains(result.Refusal.Message, "sjawhar/legion#42") || !strings.Contains(result.Refusal.Message, "is closed without merging") {
		t.Fatalf("handoff answered %+v, want 409 HANDOFF_NO_PULL_REQUEST naming sjawhar/legion#42 closed without merging", result.Refusal)
	}
	assertPhase(t, pool, phase.Implementing)
	assertOutboxKinds(t, pool, []string{})
	var recorded int
	if err := pool.QueryRow(ctx, "select count(*) from phases where issue = 'LEGION-208' and role = 'implementer' and handoff_commit <> ''").Scan(&recorded); err != nil {
		t.Fatalf("read the implementer's handoff: %v", err)
	}
	if recorded != 0 {
		t.Fatalf("implementer rows with a handoff commit = %d, want none: the refusal records nothing", recorded)
	}
}

func TestAnImplementerHandoffAtAnotherHeadThanTheMergedOneLeavesTheIssueInImplementing(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	ctx := context.Background()
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"}, phase.Implementing)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestMerged, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", HeadSHA: "merged-0", Failing: []string{}})
	engine := testEngine(config.DesignGateRootIssues, nil)
	result, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "api", "implement-0", intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: wakeTokenOf(t, "LEGION-208", claim.RoleImplementer), Commit: "handoff-0", HandoffRecord: "implement-record-0", HandoffVersion: 1}, completion(pool, engine, "implement-0"), engine, admissionStub{})
	if err != nil {
		t.Fatalf("ApplyFact handoff: %v", err)
	}
	if result.Refusal == nil || result.Refusal.Status != 409 || result.Refusal.Code != "HANDOFF_NO_PULL_REQUEST" ||
		!strings.Contains(result.Refusal.Message, "is merged at head merged-0, not at this completion's commit handoff-0") {
		t.Fatalf("handoff answered %+v, want 409 HANDOFF_NO_PULL_REQUEST naming the merged head merged-0", result.Refusal)
	}
	assertPhase(t, pool, phase.Implementing)
	assertOutboxKinds(t, pool, []string{})
}

func TestAnImplementerHandoffAfterAMergeInImplementingMovesTheIssueToTesting(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	ctx := context.Background()
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"}, phase.Implementing)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", HeadSHA: headOne, Failing: []string{}})
	engine := testEngine(config.DesignGateRootIssues, nil)
	if _, err := pool.Exec(ctx, `update pull_requests set state = 'merged', merge_sha = 'merge' where repo = 'sjawhar/legion' and number = 42`); err != nil {
		t.Fatalf("record the merge of #42: %v", err)
	}
	settleOnce(t, pool, engine, "LEGION-208")
	assertPhase(t, pool, phase.Implementing)

	result, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "api", "implement-0", intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: wakeTokenOf(t, "LEGION-208", claim.RoleImplementer), Commit: headOne, HandoffRecord: "implement-record-0", HandoffVersion: 1}, completion(pool, engine, "implement-0"), engine, admissionStub{})
	if err != nil {
		t.Fatalf("ApplyFact handoff: %v", err)
	}
	if result.Refusal != nil {
		t.Fatalf("handoff refused: %+v", *result.Refusal)
	}
	assertPhase(t, pool, phase.Testing)
}

func TestACompletionFromAClaimThatDoesNotWorkTheStepIsRefused(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := migratedPool(t)
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208",
		Project: "LEGION", Title: "root", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U"}, phase.Testing)
	const keyed, own = claim.Token("legion-legion-legion-208-implementer"), claim.Token("legion-legion-legion-208-tester")
	run := seedEntry(t, pool, "LEGION-208", claim.RoleTester, record.RunEntry{Entry: 1}, stepClock)
	nameClaimOnRoleRuns(t, pool, "LEGION-208", claim.RoleTester, string(keyed))
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleTester, Claim: keyed,
		StepTask: run.Ref.Task().String(), StepPlace: run.Ref.Position()})
	engine := testEngine(config.DesignGateRootIssues, nil)
	report := func(token claim.Token) intake.HandoffComplete {
		return intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleTester, Claim: token, Summary: "tested", Verdict: "pass",
			HandoffRecord: "test-1", HandoffVersion: 1}
	}

	result, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "api", "own", report(own), completion(pool, engine, "own"), engine, admissionStub{})
	if err != nil || result.Refusal == nil || result.Refusal.Code != "HANDOFF_NOT_THE_STEPS_WORKER" || !result.Unspent {
		t.Fatalf("the tester's own completion = %+v (unspent %t), %v; want HANDOFF_NOT_THE_STEPS_WORKER, unspent", result.Refusal, result.Unspent, err)
	}
	assertPhase(t, pool, phase.Testing)
	if row := phaseRowOf(t, pool, claim.RoleTester); row.Claim != keyed || row.Completed() {
		t.Fatalf("the tester's row = %+v, want it naming %s, unreported", row, keyed)
	}

	result, err = intake.ApplyFact(ctx, testpg.ForProject(pool), "api", "keyed", report(keyed), completion(pool, engine, "keyed"), engine, admissionStub{})
	if err != nil || result.Refusal != nil && result.Refusal.Code == "HANDOFF_NOT_THE_STEPS_WORKER" {
		t.Fatalf("key a's agent's completion = %+v, %v; want it not refused as another claim's", result.Refusal, err)
	}
}

func testerCompletes(t *testing.T, row record.PhaseRow, token claim.Token) intake.Result {
	t.Helper()
	pool := migratedPool(t)
	issue := record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208",
		Project: "LEGION", Title: "root", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U"}
	seedAt(t, pool, issue, phase.Testing)
	if row.StepTask != "" {
		run := seedEntry(t, pool, issue.Key, claim.RoleTester, record.RunEntry{Entry: row.Entry}, stepClock)
		worker := row.Claim
		if worker == "" {
			worker = token
		}
		nameClaimOnRoleRuns(t, pool, issue.Key, claim.RoleTester, string(worker))
		row.StepTask, row.StepPlace, row.Entry = run.Ref.Task().String(), run.Ref.Position(), 0
	}
	seedPhase(t, pool, row)
	assertPhase(t, pool, phase.Testing)
	engine := testEngine(config.DesignGateRootIssues, nil)
	result, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "api", "tester", intake.HandoffComplete{Generation: 1, Issue: "LEGION-208",
		Role: claim.RoleTester, Claim: token, Summary: "tested", Verdict: "pass", HandoffRecord: "test-1", HandoffVersion: 1},
		completion(pool, engine, "tester"), engine, admissionStub{})
	if err != nil {
		t.Fatalf("apply the tester's completion: %v", err)
	}
	return result
}

func TestACompletionOnARowThatNamesNoClaimIsJudgedByItsRole(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]record.PhaseRow{
		"a step row that names no claim": {Issue: "LEGION-208", Role: claim.RoleTester, StepTask: "a", StepPlace: 2, Entry: 1},
		"a row that runs no step":        {Issue: "LEGION-208", Role: claim.RoleTester, Claim: "legion-legion-legion-208-implementer"},
	} {
		if result := testerCompletes(t, row, "legion-legion-legion-208-tester"); result.Refusal != nil {
			t.Fatalf("%s: the tester's completion = %+v, want it taken by its role", name, result.Refusal)
		}
	}
}

func TestTheRolesOwnClaimTheRowNamesCompletesItsStep(t *testing.T) {
	t.Parallel()
	const own = claim.Token("legion-legion-legion-208-tester")
	row := record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleTester, Claim: own, StepTask: "a", StepPlace: 2, Entry: 1}
	if result := testerCompletes(t, row, own); result.Refusal != nil {
		t.Fatalf("the tester's own claim's completion of the step its row names it on = %+v, want it taken", result.Refusal)
	}
}

func TestAHandoffCompletionsResultNamesTheStartItQueued(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		at        phase.Phase
		role      claim.Role
		want      []claim.Role
		child     bool
		busy      bool
		openChild bool
		merged    bool
	}{
		{name: "the planner queues the implementer", at: phase.Planning, role: claim.RolePlanner, want: []claim.Role{claim.RoleImplementer}},
		{name: "the implementer queues the tester", at: phase.Implementing, role: claim.RoleImplementer, want: []claim.Role{claim.RoleTester}},
		{name: "the tester queues the reviewer", at: phase.Testing, role: claim.RoleTester, want: []claim.Role{claim.RoleReviewer}},
		{name: "a review round still waits", at: phase.Reviewing, role: claim.RoleReviewer},
		{name: "a review leaves the child architect's queued retry in place", at: phase.Reviewing, role: claim.RoleReviewer, child: true},
		{name: "the next step waits for its busy agent", at: phase.Planning, role: claim.RolePlanner, busy: true},
		{name: "a parent with an open child starts its retro", at: phase.Testing, role: claim.RoleTester, want: []claim.Role{claim.RoleImplementer}, openChild: true},
		{name: "a merged pull request skips the merger", at: phase.Retro, role: claim.RoleImplementer, merged: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			key := reviveRoot
			if tc.child {
				key = reviveChild
				seedReviveTree(t, pool, phase.Implementing)
				seedIssuesArchitect(t, pool, key, "failed")
			}
			token := wakeTokenOf(t, key, tc.role)
			if tc.openChild || tc.busy {
				stepRoot(t, pool, tc.at)
			} else {
				seedAt(t, pool, reviveIssue(key, tc.at, PhaseStatus(tc.at)), tc.at)
			}
			if tc.openChild {
				seedAt(t, pool, reviveIssue(reviveChild, phase.Implementing, "in_progress"), phase.Implementing)
				seedKeyed(t, pool, key, 1,
					keyedTask{id: "a", steps: []string{"implementer", "tester"}, state: record.TaskRunning, place: stepPlace(2)})
				seedRunAt(t, pool, key, 1, stepPlace(2).StepPlace("a"), token,
					record.RunEntry{Entry: 1}, stepClock, true)
			}
			if tc.busy {
				seedKeyed(t, pool, key, 1,
					keyedTask{id: "x", steps: []string{"implementer:k"}, state: record.TaskRunning, place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}},
					keyedTask{id: "y", steps: []string{"planner", "implementer:k"}, state: record.TaskRunning, place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}},
					keyedTask{id: "z", steps: []string{"implementer"}, needs: []string{"x", "y"}, state: record.TaskWaiting})
				seedRunAt(t, pool, key, 1, stepPlace(1).StepPlace("y"), token,
					record.RunEntry{Entry: 1}, stepClock, true)
			}
			run := claimRunOf(t, pool, key, 1, token)
			pr := record.PullRequest{Issue: key, Repo: "sjawhar/legion", Number: 42, Branch: run.Branch, State: record.PullRequestOpen, HeadSHA: headOne}
			if tc.merged {
				pr.State, pr.MergeSHA = record.PullRequestMerged, "merged"
			}
			seedPR(t, pool, pr)
			row := record.PhaseRow{Issue: key, Role: tc.role, Claim: run.Claim,
				StepTask: run.Ref.Task().String(), StepPlace: run.Ref.Position()}
			if tc.child {
				row.Decision = &record.ReviewDecision{State: "approved", Head: pr.HeadSHA}
			}
			seedPhase(t, pool, row)
			engine := testEngine(config.DesignGateRootIssues, nil)
			var retry []record.SuperviseRequest
			if tc.child {
				recordChildArchitectFailure(t, pool, engine, key)
				retry = []record.SuperviseRequest{childArchitectRetry(1, 1)}
				if starts := superviseRowsOf(t, pool, key, "start"); !reflect.DeepEqual(starts, retry) {
					t.Fatalf("starts after the architect failed = %+v, want its retry %+v", starts, retry)
				}
			}
			got := complete(t, pool, engine, "completed", intake.HandoffComplete{
				Generation: run.Ref.Generation(), Issue: key, Task: run.Ref.Task().String(), Role: tc.role, Claim: run.Claim, Entry: run.Entry.Entry,
				Commit: pr.HeadSHA, Verdict: "pass", HandoffRecord: "handoff", HandoffVersion: 1,
			})
			if got.Refusal != nil {
				t.Fatalf("completion refused: %+v", got.Refusal)
			}
			if !slices.Equal(got.Started, tc.want) {
				t.Errorf("completion started = %v, want %v", got.Started, tc.want)
			}
			starts := superviseRowsOf(t, pool, key, "start")
			if len(tc.want) != 0 {
				if len(starts) != 1 || starts[0].Role != tc.want[0] || starts[0].Task == "" {
					t.Fatalf("queued starts = %+v, want the next worker %s's task", starts, tc.want)
				}
			} else if !reflect.DeepEqual(starts, retry) {
				t.Fatalf("starts after completion = %+v, want the starts already queued %+v", starts, retry)
			}
			if tc.busy {
				if got := tasksOf(t, pool, engine, key)["y"]; got.StepWait != record.StepWaitAgent {
					t.Fatalf("next step = %+v, want it waiting for its busy agent", got)
				}
			}
			if tc.openChild && issueAt(t, pool, key) != phase.Retro {
				t.Fatalf("parent stands in %s, want its retro: an open child holds no retro", issueAt(t, pool, key))
			}
			if tc.merged && issueAt(t, pool, key) != phase.Verifying {
				t.Fatalf("merged issue stands in %s, want verifying with no merger start", issueAt(t, pool, key))
			}
		})
	}
}
