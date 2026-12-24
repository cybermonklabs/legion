package workflow

import (
	"cmp"
	"encoding/json"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func seedPhaseWorker(t *testing.T, pool *pgxpool.Pool, issue string, role claim.Role, pending string) claim.Token {
	t.Helper()
	project, err := claim.ProjectToken("LEGION")
	if err != nil {
		t.Fatal(err)
	}
	token, err := claim.NewToken(project, issue, role)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, $2, $3, $4, $5, 2, 'ses', '/sessions/ses.jsonl', 'ready', 0, 0, 0, 0)
		on conflict (token) do update set project = excluded.project, generation = excluded.generation, session = excluded.session,
		session_file = excluded.session_file, state = excluded.state`,
		string(token), project, issue, issue, string(role)); err != nil {
		t.Fatalf("seed the %s %s: %v", issue, role, err)
	}
	if pending != "" {
		if _, err := pool.Exec(t.Context(), `insert into pending_task_deliveries (claim_token, delivery_id, task, phase,
			generation, queued_at) values ($1, 'd-1', $2, 'testing', 1, now())`, string(token), pending); err != nil {
			t.Fatalf("seed the %s %s's task: %v", issue, role, err)
		}
	}
	return token
}

func loggingEngine() (*Engine, *testlog.Buffer) {
	logged := &testlog.Buffer{}
	return testEngine(config.DesignGateRootIssues, slog.New(slog.NewJSONHandler(logged, nil))), logged
}

func noTaskReasons(t *testing.T, logged *testlog.Buffer) []string {
	t.Helper()
	reasons := []string{}
	for line := range strings.SplitSeq(logged.String(), "\n") {
		if line == "" {
			continue
		}
		var entry struct{ Msg, Reason string }
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("decode the log line %s: %v", line, err)
		}
		if entry.Msg == ReadyNoTaskLine {
			reasons = append(reasons, entry.Reason)
		}
	}
	return reasons
}

func TestAReadyWorkerHoldingItsPhaseWithNothingPendingIsGivenItsPhaseTask(t *testing.T) {
	t.Parallel()
	for name, pending := range map[string]string{
		"with nothing pending": "",
		"holding its task":     "test the branch",
	} {
		t.Run(name, func(t *testing.T) {
			pool := migratedPool(t)
			seedAt(t, pool, record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Tree: "LEGION-209", Project: "LEGION", Title: "a child", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U", HandedOver: true}, phase.Testing)
			seedSlot(t, pool, record.Slot{Issue: "LEGION-209", Index: 0})
			seedPhaseWorker(t, pool, "LEGION-209", claim.RoleTester, pending)
			engine, logged := loggingEngine()

			if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "supervise", "supervise:tester:2:ready",
				intake.ClaimReady{Issue: "LEGION-209", Role: claim.RoleTester, Launch: 2}, engine, admissionStub{}); err != nil {
				t.Fatalf("apply the ready: %v", err)
			}

			want, reasons := map[string]int{"LEGION-209/tester": 1}, []string{}
			if pending != "" {
				want, reasons = map[string]int{}, []string{ReadyNoTaskHoldsWork}
			}
			if got := superviseRequests(t, pool, "start"); !sameCounts(got, want) {
				t.Fatalf("the ready queued starts %v, want %v", got, want)
			}
			if got := noTaskReasons(t, logged); !slices.Equal(got, reasons) {
				t.Fatalf("the ready logged no task for %q, want %q", got, reasons)
			}
		})
	}
}

func TestAReadyIsAnsweredFromTheRunOfTheClaimThatWorksTheStep(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		worker, own string
		want        map[string]int
	}{
		{name: "the step's worker holds nothing", own: "test the branch", want: map[string]int{"LEGION-209/tester": 1}},
		{name: "the step's worker holds its task", worker: "test the branch", want: map[string]int{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedIssue(t, pool, record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Tree: "LEGION-209", Project: "LEGION", Title: "a child", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U", HandedOver: true})
			seedSlot(t, pool, record.Slot{Issue: "LEGION-209", Index: 0})
			agent := seedPhaseWorker(t, pool, "LEGION-209", claim.RoleReviewer, tc.worker)
			seedPhaseWorker(t, pool, "LEGION-209", claim.RoleTester, tc.own)
			seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-209", Role: claim.RoleTester, Claim: agent, StepTask: "a", StepPlace: 2})
			seedStepRun(t, pool, "LEGION-209", 1, []claim.Role{claim.RoleImplementer, claim.RoleTester}, 2, agent)
			standAsRows(t, pool, "LEGION-209")

			if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "supervise", "supervise:tester:2:ready",
				intake.ClaimReady{Issue: "LEGION-209", Role: claim.RoleTester, Claim: agent, Launch: 2},
				testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
				t.Fatalf("apply the ready: %v", err)
			}

			if got := superviseRequests(t, pool, "start"); !sameCounts(got, tc.want) {
				t.Fatalf("the ready queued starts %v, want %v", got, tc.want)
			}
		})
	}
}

func TestAReadyWorkersResumeStartNamesTheClaimThatWorksTheStep(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		agent claim.Role
		keyed bool
	}{
		{name: "the reviewer's claim on the tester's step", agent: claim.RoleReviewer, keyed: true},
		{name: "the tester's own claim", agent: claim.RoleTester},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedIssue(t, pool, record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Tree: "LEGION-209", Project: "LEGION", Title: "a child", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U", HandedOver: true})
			seedSlot(t, pool, record.Slot{Issue: "LEGION-209", Index: 0})
			agent := seedPhaseWorker(t, pool, "LEGION-209", tc.agent, "")
			seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-209", Role: claim.RoleTester, Claim: agent, StepTask: "a", StepPlace: 2})
			seedStepRun(t, pool, "LEGION-209", 1, []claim.Role{claim.RoleImplementer, claim.RoleTester}, 2, agent)
			standAsRows(t, pool, "LEGION-209")
			ready := intake.ClaimReady{Issue: "LEGION-209", Role: claim.RoleTester, Launch: 2}
			var want claim.Token
			if tc.keyed {
				ready.Claim, want = agent, agent
			}

			if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "supervise", "supervise:tester:2:ready", ready,
				testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
				t.Fatalf("apply the ready: %v", err)
			}

			starts := superviseRowsOf(t, pool, "LEGION-209", "start")
			if len(starts) != 1 || !starts[0].ResumeTask || starts[0].Role != claim.RoleTester || starts[0].Claim != want {
				t.Fatalf("the ready queued starts %+v, want one resume start of the tester naming %q", starts, want)
			}
		})
	}
}

func TestAQueuedStartOfThePhaseCoversASecondReadyOfItsWorker(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAt(t, pool, record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: "LEGION-209", Project: "LEGION", Title: "a child", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U", HandedOver: true}, phase.Testing)
	seedSlot(t, pool, record.Slot{Issue: "LEGION-209", Index: 0})
	seedPhaseWorker(t, pool, "LEGION-209", claim.RoleTester, "")
	engine, logged := loggingEngine()

	for _, id := range []string{"supervise:tester:2:ready", "supervise:tester:2:ready-again"} {
		if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "supervise", id,
			intake.ClaimReady{Issue: "LEGION-209", Role: claim.RoleTester, Launch: 2}, engine, admissionStub{}); err != nil {
			t.Fatalf("apply %s: %v", id, err)
		}
	}

	if got := superviseRequests(t, pool, "start"); !sameCounts(got, map[string]int{"LEGION-209/tester": 1}) {
		t.Fatalf("two readies queued starts %v, want the first one's start alone: the start it queued for testing has not run, so it covers the second", got)
	}
	if got, want := noTaskReasons(t, logged), []string{ReadyNoTaskQueuedRow}; !slices.Equal(got, want) {
		t.Fatalf("the readies logged no task for %q, want %q: the second names the start the first queued", got, want)
	}
}

func TestAQueuedStartForAnotherRoleDoesNotCoverAReadyWorker(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	const issue = "LEGION-209"
	seedAt(t, pool, record.Issue{Key: issue, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: issue, Project: "LEGION", Title: "a child", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U", HandedOver: true}, phase.Testing)
	seedSlot(t, pool, record.Slot{Issue: issue, Index: 0})
	token := seedPhaseWorker(t, pool, issue, claim.RoleTester, "")
	seedOutboxRow(t, pool, issue, record.SuperviseRequest{Op: "start", Tree: issue, Role: claim.RoleReviewer,
		Claim: token, Generation: 1, Phase: phase.Testing, Task: "review the branch"})
	engine, logged := loggingEngine()
	ready := func(id string) {
		t.Helper()
		if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "supervise", id,
			intake.ClaimReady{Issue: issue, Role: claim.RoleTester, Launch: 2}, engine, admissionStub{}); err != nil {
			t.Fatalf("apply %s: %v", id, err)
		}
	}
	want := map[string]int{issue + "/reviewer": 1, issue + "/tester": 1}

	ready("supervise:tester:2:ready")
	if got := superviseRequests(t, pool, "start"); !sameCounts(got, want) {
		t.Fatalf("starts after the tester's ready = %v (no-task reasons %q), want %v: the reviewer start cannot bring the tester's task",
			got, noTaskReasons(t, logged), want)
	}
	starts := superviseRowsOf(t, pool, issue, "start")
	if len(starts) != 2 || starts[0].Claim != token || starts[0].Task != "review the branch" ||
		!starts[1].ResumeTask || starts[1].Task != phaseResumeTask(t, pool, engine, issue) {
		t.Fatalf("starts %+v, want the original named reviewer start and the tester's resume task", starts)
	}
	ready("supervise:tester:2:ready-again")
	if got, reasons := superviseRequests(t, pool, "start"), noTaskReasons(t, logged); !sameCounts(got, want) ||
		!slices.Equal(reasons, []string{ReadyNoTaskQueuedRow}) {
		t.Fatalf("a second ready gave starts %v and no-task reasons %q, want only the original starts and one queued-row reason", got, reasons)
	}
}

func TestAReadyWorkerHoldingOnlyARelaunchDeliveryIsGivenItsPhaseTask(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAt(t, pool, record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: "LEGION-209", Project: "LEGION", Title: "a child", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U", HandedOver: true}, phase.Testing)
	seedSlot(t, pool, record.Slot{Issue: "LEGION-209", Index: 0})
	token := seedPhaseWorker(t, pool, "LEGION-209", claim.RoleTester, "")
	relaunch := supervise.Delivery{ID: "relaunch:WORD", Task: "Your previous process ended because its pod was replaced."}
	if !relaunch.Relaunch() {
		t.Fatalf("%s reads as no relaunch delivery", relaunch.ID)
	}
	if _, err := pool.Exec(t.Context(), `insert into pending_task_deliveries (claim_token, delivery_id, task, queued_at)
		values ($1, $2, $3, now())`, string(token), relaunch.ID, relaunch.Task); err != nil {
		t.Fatalf("seed the tester's delivery of the relaunch's record: %v", err)
	}

	if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "supervise", "supervise:tester:2:ready",
		intake.ClaimReady{Issue: "LEGION-209", Role: claim.RoleTester, Launch: 2},
		testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
		t.Fatalf("apply the ready: %v", err)
	}

	if got, want := superviseRequests(t, pool, "start"), map[string]int{"LEGION-209/tester": 1}; !sameCounts(got, want) {
		t.Fatalf("the ready queued starts %v, want %v: the delivery of the relaunch's record is no task", got, want)
	}
}

func TestAReadyWorkerWithOnlyANewsOnlyStartQueuedIsGivenItsPhaseTask(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	issue := record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: "LEGION-209", Project: "LEGION", Title: "a child", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U", HandedOver: true}
	seedAt(t, pool, issue, phase.Testing)
	seedSlot(t, pool, record.Slot{Issue: "LEGION-209", Index: 0})
	seedPhaseWorker(t, pool, "LEGION-209", claim.RoleTester, "")
	seedOutboxRow(t, pool, "LEGION-209", record.SuperviseRequest{Op: "start", Tree: "LEGION-209", Role: claim.RoleTester,
		Generation: 1, Phase: phase.Testing, News: true})

	engine := testEngine(config.DesignGateRootIssues, nil)
	if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "supervise", "supervise:tester:2:ready",
		intake.ClaimReady{Issue: "LEGION-209", Role: claim.RoleTester, Launch: 2},
		engine, admissionStub{}); err != nil {
		t.Fatalf("apply the ready: %v", err)
	}

	starts := superviseRowsOf(t, pool, "LEGION-209", "start")
	if len(starts) != 2 || !starts[0].News || starts[1].News || !starts[1].ResumeTask || starts[1].Task != phaseResumeTask(t, pool, engine, issue.Key) {
		t.Fatalf("the starts after the ready = %+v, want the news-only start and, beside it, the phase's resume task: a start of news alone carries no task of the phase", starts)
	}
}

func TestAReadyWorkerHoldingOnlyANewsTaskIsGivenItsPhaseTask(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAt(t, pool, record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: "LEGION-209", Project: "LEGION", Title: "a child", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U", HandedOver: true}, phase.Testing)
	seedSlot(t, pool, record.Slot{Issue: "LEGION-209", Index: 0})
	token := seedPhaseWorker(t, pool, "LEGION-209", claim.RoleTester, "")
	if _, err := pool.Exec(t.Context(), `insert into pending_task_deliveries (claim_token, delivery_id, task, phase, generation,
		queued_at, design_news, news_only) values ($1, 'outbox:7', 'The approved design changed.', 'testing', 1, now(),
		'{"task":"","items":[{"issue":"LEGION-209","audience":"holder","step":"spec","artifact":"artifact-spec","from":3,"to":4}]}', true)`,
		string(token)); err != nil {
		t.Fatalf("seed the tester's news task: %v", err)
	}

	if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "supervise", "supervise:tester:2:ready",
		intake.ClaimReady{Issue: "LEGION-209", Role: claim.RoleTester, Launch: 2},
		testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
		t.Fatalf("apply the ready: %v", err)
	}

	if got, want := superviseRequests(t, pool, "start"), map[string]int{"LEGION-209/tester": 1}; !sameCounts(got, want) {
		t.Fatalf("the ready queued starts %v, want %v: a task of news alone is no task of the phase", got, want)
	}
}

func TestAReadyWorkerThatDoesNotHoldTheIssuesPhaseIsGivenNothing(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAt(t, pool, record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: "LEGION-209", Project: "LEGION", Title: "a child", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U", HandedOver: true}, phase.Testing)
	seedSlot(t, pool, record.Slot{Issue: "LEGION-209", Index: 0})
	seedPhaseWorker(t, pool, "LEGION-209", claim.RoleImplementer, "")
	engine, logged := loggingEngine()

	if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "supervise", "supervise:implementer:2:ready",
		intake.ClaimReady{Issue: "LEGION-209", Role: claim.RoleImplementer, Launch: 2}, engine, admissionStub{}); err != nil {
		t.Fatalf("apply the ready: %v", err)
	}

	if got := superviseRequests(t, pool, "start"); !sameCounts(got, map[string]int{}) {
		t.Fatalf("the ready queued starts %v, want none: the implementer works no phase of this issue", got)
	}
	if got, want := noTaskReasons(t, logged), []string{ReadyNoTaskNoStep}; !slices.Equal(got, want) {
		t.Fatalf("the ready logged no task for %q, want %q", got, want)
	}
}

func TestAReadyThatGivesAWorkerNoTaskNamesTheRule(t *testing.T) {
	t.Parallel()
	tester := record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: "LEGION-209", Project: "LEGION", Title: "a child", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U", HandedOver: true}
	lingering := tester
	lingering.LingerUntil = new(time.Date(2026, 9, 24, 0, 0, 0, 0, time.UTC))
	other := tester
	other.Status = "backlog"
	orphan := tester
	orphan.Tree = "LEGION-100"
	merging := tester
	merging.Phase, merging.Status = phase.Merging, "merging"
	for _, tc := range []struct {
		name    string
		issue   record.Issue
		role    claim.Role
		claimed bool
		named   claim.Role
		seed    func(t *testing.T, pool *pgxpool.Pool)
		want    string
	}{
		{name: "an issue nobody records", claimed: true, want: ReadyNoTaskUnrecorded},
		{name: "a claim that does not work the role's step", issue: tester, claimed: true, named: claim.RoleReviewer, want: ReadyNoTaskNotWorker},
		{name: "a tree root nobody records", issue: orphan, claimed: true, want: ReadyNoTaskNoRoot},
		{name: "a tree that lingers", issue: lingering, claimed: true, want: ReadyNoTaskLingers},
		{name: "an issue out of the workflow", issue: other, claimed: true, want: ReadyNoTaskOutOfWorkflow},
		{name: "a merging phase its merge finished", issue: merging, role: claim.RoleMerger, claimed: true, want: ReadyNoTaskPhaseFinished,
			seed: func(t *testing.T, pool *pgxpool.Pool) {
				seedPR(t, pool, record.PullRequest{Issue: "LEGION-209", Repo: "acme/widgets", Number: 42, Branch: claim.IssueBranch("LEGION-209"),
					State: record.PullRequestMerged})
			}},
		{name: "a worker with no claim row", issue: tester, want: ReadyNoTaskNoClaim},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			role := cmp.Or(tc.role, claim.RoleTester)
			if tc.issue.Key != "" {
				seedAt(t, pool, tc.issue, tc.issue.Phase)
				seedSlot(t, pool, record.Slot{Issue: tc.issue.Key, Index: 0})
			}
			if tc.claimed {
				seedPhaseWorker(t, pool, "LEGION-209", role, "")
			}
			ready := intake.ClaimReady{Issue: "LEGION-209", Role: role, Launch: 2}
			if tc.named != "" {
				ready.Claim = seedPhaseWorker(t, pool, "LEGION-209", tc.named, "")
			}
			if tc.seed != nil {
				tc.seed(t, pool)
			}
			engine, logged := loggingEngine()

			if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "supervise", "supervise:ready", ready, engine, admissionStub{}); err != nil {
				t.Fatalf("apply the ready: %v", err)
			}

			if got := superviseRequests(t, pool, "start"); !sameCounts(got, map[string]int{}) {
				t.Fatalf("the ready queued starts %v, want none", got)
			}
			if got, want := noTaskReasons(t, logged), []string{tc.want}; !slices.Equal(got, want) {
				t.Fatalf("the ready logged no task for %q, want %q", got, want)
			}
		})
	}
}

func TestArchitectUnchangedByAReadyWorkerOfAnIssueAtAdmitted(t *testing.T) {
	t.Parallel()
	for _, role := range []claim.Role{claim.RolePlanner, claim.RoleImplementer} {
		t.Run(string(role), func(t *testing.T) {
			pool := migratedPool(t)
			seedIssue(t, pool, record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Tree: "LEGION-209", Project: "LEGION", Title: "a root writing its design", Phase: phase.Admitted, Generation: 1,
				Status: "in_progress", Rank: "U", HandedOver: true})
			seedSlot(t, pool, record.Slot{Issue: "LEGION-209", Index: 0})
			seedPhaseWorker(t, pool, "LEGION-209", role, "")

			if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "supervise", "supervise:"+string(role)+":2:ready",
				intake.ClaimReady{Issue: "LEGION-209", Role: role, Launch: 2},
				testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
				t.Fatalf("apply the ready: %v", err)
			}

			if got := superviseRequests(t, pool, "start"); !sameCounts(got, map[string]int{}) {
				t.Fatalf("the ready queued starts %v, want none: no phase worker works admitted", got)
			}
		})
	}
}

func TestAFailedClaimsNoticesNameTheDeathAndTheFailedStart(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: "LEGION-208", Project: "LEGION", Title: "a root", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U", HandedOver: true}, phase.Testing)
	seedSlot(t, pool, record.Slot{Issue: "LEGION-208", Index: 0})

	if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "supervise", "supervise:tester:3:failed", intake.ClaimFailed{
		Issue: "LEGION-208", Role: claim.RoleTester, Reason: "deaths with work outstanding ran out",
		Cause:        supervise.CauseDied,
		Budgets:      supervise.Budgets{Deaths: 3},
		Limits:       supervise.Limits{LaunchFailures: 3, PromptFailures: 5, PromptRetires: 2},
		Death:        "gone: pod legion-legion-208 (uid 8a1f) ended: OOMKilled",
		StartFailure: "launch legion-LEGION-208-tester: its init container cloned no workspace",
	}, testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
		t.Fatalf("apply the failure: %v", err)
	}

	failures := noticeKindFailures(t, pool, "LEGION-208")
	if _, held := failures["held"]; held {
		t.Fatalf("a phase worker's failure wrote a held notice; notices: %+v", failures)
	}
	for _, kind := range []string{"worker-died"} {
		failure, told := failures[kind]
		if !told || failure == nil {
			t.Fatalf("the %s notice carries no failure record; notices: %+v", kind, failures)
		}
		if failure.Death != "gone: pod legion-legion-208 (uid 8a1f) ended: OOMKilled" {
			t.Errorf("the %s notice's death reads %q, want the runtime's own account of it", kind, failure.Death)
		}
		if failure.StartFailure != "launch legion-LEGION-208-tester: its init container cloned no workspace" {
			t.Errorf("the %s notice's start failure reads %q, want the launcher's own", kind, failure.StartFailure)
		}
		if failure.Detail != "deaths with work outstanding ran out" {
			t.Errorf("the %s notice's detail reads %q, want the sentence the failure wrote", kind, failure.Detail)
		}
	}
}

func noticeKindFailures(t *testing.T, pool *pgxpool.Pool, issue string) map[string]*record.NoticeFailure {
	t.Helper()
	failures := map[string]*record.NoticeFailure{}
	for _, payload := range noticeRows(t, pool) {
		notice, isNotice := payload.(record.Notice)
		if !isNotice {
			continue
		}
		failures[string(notice.Kind)] = notice.Failure
	}
	return failures
}

func noticeKindReasons(t *testing.T, pool *pgxpool.Pool, issue string) map[string]string {
	t.Helper()
	rows, err := pool.Query(t.Context(), "select payload->>'kind', coalesce(payload->>'reason', '') from outbox where kind = 'notice' and issue = $1", issue)
	if err != nil {
		t.Fatalf("read the notices of %s: %v", issue, err)
	}
	defer rows.Close()
	reasons := map[string]string{}
	for rows.Next() {
		var kind, reason string
		if err := rows.Scan(&kind, &reason); err != nil {
			t.Fatalf("scan a notice of %s: %v", issue, err)
		}
		reasons[kind] = reason
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate the notices of %s: %v", issue, err)
	}
	return reasons
}

func seedAgentWorker(t *testing.T, pool *pgxpool.Pool, issue string, role claim.Role, agent claim.Agent) claim.Token {
	t.Helper()
	token := agentClaim(t, issue, agent)
	session := "ses-" + string(agent)
	if _, err := pool.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, 'legion', $2, $2, $3, 2, $4, $5, 'ready', 0, 0, 0, 0)`,
		string(token), issue, string(role), session, "/sessions/"+session+".jsonl"); err != nil {
		t.Fatalf("seed the claim of %s on %s: %v", agent, issue, err)
	}
	return token
}

var readyTaskPulls = map[string]struct {
	number       int
	branch, head string
	other        string
}{
	"a": {number: 42, branch: claim.IssueBranch("LEGION-208"), head: ownTaskHeadA, other: "b"},
	"b": {number: 45, branch: "legion/LEGION-208.b", head: ownTaskHeadB, other: "a"},
}

func seedReadyTasks(t *testing.T, pool *pgxpool.Pool, root record.Issue, place record.TaskPlace) {
	t.Helper()
	seedRecord(t, pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		for _, task := range []string{"a", "b"} {
			id := storedTaskID(t, tx, records, root.Key, root.Generation, task)
			if _, err := records.AssignTaskBranch(t.Context(), tx, id); err != nil {
				return err
			}
			if err := records.MoveTask(t.Context(), tx, id, place, record.TaskRunning); err != nil {
				return err
			}
		}
		return nil
	})
}

func seedReadyAsks(t *testing.T, pool *pgxpool.Pool, key string, ask record.MergeForward) {
	t.Helper()
	for _, pull := range readyTaskPulls {
		asked := ask
		asked.Head = pull.head
		seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: "sjawhar/legion", Number: pull.number, Branch: pull.branch,
			Base: "main", HeadSHA: pull.head, ConflictingHead: pull.head, Failing: []string{}, MergeForward: &asked})
	}
}

type otherTask struct {
	task  string
	agent claim.Agent
	claim []string
	runs  []runRow
	pr    record.PullRequest
}

func otherTaskOf(t *testing.T, pool *pgxpool.Pool, task string, agent claim.Agent) otherTask {
	t.Helper()
	of := otherTask{task: task, agent: agent, pr: ownTaskPullRequest(t, pool, task),
		claim: outboxStrings(t, pool, "select to_jsonb(c)::text from claims c where token = $1", string(agentClaim(t, "LEGION-208", agent)))}
	for _, run := range runRows(t, pool, "LEGION-208") {
		if run.task == task {
			of.runs = append(of.runs, run)
		}
	}
	return of
}

func assertOtherTaskAsItStood(t *testing.T, pool *pgxpool.Pool, agent claim.Agent, before otherTask, ask record.MergeForward) {
	t.Helper()
	after := otherTaskOf(t, pool, before.task, before.agent)
	if !reflect.DeepEqual(after, before) {
		t.Errorf("after the ready of %s task %s stands as %+v, want it as it stood, %+v", agent, before.task, after, before)
	}
	pull := readyTaskPulls[before.task]
	ask.Head = pull.head
	want, err := json.Marshal(ask)
	if err != nil {
		t.Errorf("encode task %s's ask: %v", before.task, err)
		return
	}
	if after.pr.Number != pull.number || after.pr.MergeForward == nil {
		t.Errorf("after the ready of %s task %s's pull request is #%d holding the ask %+v, want #%d holding %s as seeded",
			agent, before.task, after.pr.Number, after.pr.MergeForward, pull.number, want)
		return
	}
	if got, err := json.Marshal(*after.pr.MergeForward); err != nil || string(got) != string(want) {
		t.Errorf("after the ready of %s task %s's #%d holds the ask %s (%v), want %s as seeded", agent, before.task, pull.number, got, err, want)
	}
}

func TestEachTasksAgentsReadyIsReadAgainstItsOwnTasksClaim(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		agent  claim.Agent
		task   string
		entry  int64
		queued bool
		stop   record.SuperviseOp
	}{
		{name: "the ready of a's agent, whose task did not complete last", agent: "implementer", task: "a"},
		{name: "the ready of b's agent, whose completion the row names", agent: "implementer-2", task: "b"},
		{name: "the ready of a's agent, behind an entry raised for b's step", agent: "implementer", task: "a", entry: 3},
		{name: "the ready of a's agent, beside a queued start of b's agent", agent: "implementer", task: "a", queued: true},
		{name: "the ready of a's agent, beside a queued step stop of b's agent", agent: "implementer", task: "a", stop: "step_stop"},
		{name: "the ready of a's agent, beside a queued suspend of b's agent", agent: "implementer", task: "a", stop: "suspend"},
		{name: "the ready of a's agent, beside a queued release of b's agent", agent: "implementer", task: "a", stop: "release"},
		{name: "the ready of a's agent, beside a queued issue close of b's agent", agent: "implementer", task: "a", stop: "issue_close"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Implementing)
			seedTasks(t, pool, root.Key, root.Generation,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: record.TaskWaiting},
				planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-2"}, state: record.TaskWaiting},
				planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"tester"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
			seedReadyTasks(t, pool, root, stepPlace(1))
			a := seedAgentWorker(t, pool, root.Key, claim.RoleImplementer, "implementer")
			b := seedAgentWorker(t, pool, root.Key, claim.RoleImplementer, "implementer-2")
			aEntry := int64(1)
			bEntry := max(int64(2), tc.entry)
			seedRunAt(t, pool, root.Key, root.Generation, stepPlace(1).StepPlace("a"),
				a, record.RunEntry{Entry: aEntry, Task: "Do a."}, stepClock, true)
			seedRunAt(t, pool, root.Key, root.Generation, stepPlace(1).StepPlace("b"),
				b, record.RunEntry{Entry: bEntry, Task: "Do b."}, stepClock, true)
			seedGivenEntry(t, pool, a, aEntry)
			seedGivenEntry(t, pool, b, bEntry)
			ask := ownTaskAsk(phase.Implementing)
			seedReadyAsks(t, pool, root.Key, ask)
			standAsRows(t, pool, root.Key)
			if tc.queued {
				seedOutboxRow(t, pool, root.Key, record.SuperviseRequest{Op: "start", Tree: root.Key, Role: claim.RoleImplementer,
					Claim: b, PlanTask: "b", Generation: root.Generation, Phase: phase.Implementing, Task: "Do b."})
			}
			if tc.stop != "" {
				seedOutboxRow(t, pool, root.Key, record.SuperviseRequest{Op: tc.stop, Tree: root.Key, Role: claim.RoleImplementer,
					Claim: b, Generation: root.Generation, Reason: "b's agent is stopped"})
			}
			named, err := record.SuperviseClaimNamed("legion", root.Key, claim.RoleImplementer, agentClaim(t, root.Key, tc.agent))
			if err != nil {
				t.Fatalf("the claim of %s as a ready names it: %v", tc.agent, err)
			}
			pull := readyTaskPulls[tc.task]
			before := otherTaskOf(t, pool, pull.other, map[string]claim.Agent{"a": "implementer", "b": "implementer-2"}[pull.other])
			mark := lastOutboxID(t, pool)

			mustTake(t, "the ready of "+string(tc.agent), applyFacts(t, pool, engine)("ready-"+string(tc.agent),
				intake.ClaimReady{Issue: root.Key, Role: claim.RoleImplementer, Claim: named, Launch: 2}))

			want := []record.MergeForwardMessage{sentAgain(record.MergeForwardMessage{Role: claim.RoleImplementer, Claim: named, Step: record.MergeForwardAsk,
				Head: pull.head, Base: "main", Phase: phase.Implementing, PullRequest: pull.number, Why: record.ConflictCheckNotGreen}, 2)}
			if got, repo := mergeForwardMessages(t, pool), storedIssue(t, pool, "LEGION-208").GitHubRepo; !reflect.DeepEqual(effectiveRepos(got, repo), effectiveRepos(want, repo)) {
				t.Errorf("after the ready of %s the merge-forward messages are %+v, want %+v: the merge owed to it on task %s's #%d asked again at launch 2, and no hold",
					tc.agent, got, want, tc.task, pull.number)
			}
			assertOtherTaskAsItStood(t, pool, tc.agent, before, ask)
			starts := startsSince(t, pool, root.Key, mark)
			wantEntry := aEntry
			if tc.task == "b" {
				wantEntry = bEntry
			}
			if len(starts) != 1 || starts[0].Role != claim.RoleImplementer || starts[0].PlanTask != tc.task || !starts[0].ResumeTask ||
				!starts[0].ResendEntry || starts[0].Entry != wantEntry || startClaim(t, root.Key, starts[0]) != agentClaim(t, root.Key, tc.agent) {
				t.Fatalf("the ready of %s queued the starts %+v, want one resume start of task %s's step under %s's claim, at queued entry %d, resent (ResendEntry true)",
					tc.agent, starts, tc.task, tc.agent, wantEntry)
			}
		})
	}
	for _, tc := range []struct {
		name string
		task string
	}{
		{name: "the ready of b's tester, whose task's run does not hold the role's highest entry", task: "b"},
		{name: "the ready of a's tester, whose task's run holds the role's highest entry", task: "a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Testing)
			agents := map[string][]claim.Agent{"a": {"impl-a", "test-a"}, "b": {"impl-b", "test-b"}}
			entries := map[string]int64{"a": 2, "b": 1}
			seedTasks(t, pool, root.Key, root.Generation,
				planTask{id: "a", steps: []string{"implementer", "tester"}, agents: agents["a"], state: record.TaskWaiting},
				planTask{id: "b", steps: []string{"implementer", "tester"}, agents: agents["b"], state: record.TaskWaiting},
				planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"tester"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
			seedReadyTasks(t, pool, root, stepPlace(2))
			for i := range 2 {
				seedRunAt(t, pool, root.Key, root.Generation, stepPlace(i+1).StepPlace("b"), agentClaim(t, root.Key, agents["b"][i]),
					record.RunEntry{Entry: entries["b"]}, stepClock.Add(time.Duration(2*i)*time.Second), i == 1)
				seedRunAt(t, pool, root.Key, root.Generation, stepPlace(i+1).StepPlace("a"), agentClaim(t, root.Key, agents["a"][i]),
					record.RunEntry{Entry: entries["a"]}, stepClock.Add(time.Duration(2*i+1)*time.Second), i == 1)
			}
			seedGivenEntry(t, pool, seedAgentWorker(t, pool, root.Key, claim.RoleTester, "test-a"), entries["a"])
			seedGivenEntry(t, pool, seedAgentWorker(t, pool, root.Key, claim.RoleTester, "test-b"), entries["b"])
			ask := ownTaskAsk(phase.Testing)
			seedReadyAsks(t, pool, root.Key, ask)
			standAsRows(t, pool, root.Key)
			agent := agents[tc.task][1]
			named, err := record.SuperviseClaimNamed("legion", root.Key, claim.RoleTester, agentClaim(t, root.Key, agent))
			if err != nil {
				t.Fatalf("the claim of %s as a ready names it: %v", agent, err)
			}
			pull := readyTaskPulls[tc.task]
			before := otherTaskOf(t, pool, pull.other, agents[pull.other][1])
			mark := lastOutboxID(t, pool)

			mustTake(t, "the ready of "+string(agent), applyFacts(t, pool, engine)("ready-"+string(agent),
				intake.ClaimReady{Issue: root.Key, Role: claim.RoleTester, Claim: named, Launch: 2}))

			want := []record.MergeForwardMessage{{Role: claim.RoleTester, Claim: named, Step: record.MergeForwardHold, Head: pull.head, Base: "main",
				Phase: phase.Testing, PullRequest: pull.number, Why: record.ConflictCheckNotGreen}}
			if got, repo := mergeForwardMessages(t, pool), storedIssue(t, pool, "LEGION-208").GitHubRepo; !reflect.DeepEqual(effectiveRepos(got, repo), effectiveRepos(want, repo)) {
				t.Errorf("after the ready of %s the merge-forward messages are %+v, want %+v: its hold for the implementer's ask on task %s's #%d, and no ask",
					agent, got, want, tc.task, pull.number)
			}
			assertOtherTaskAsItStood(t, pool, agent, before, ask)
			starts := startsSince(t, pool, root.Key, mark)
			if len(starts) != 1 || starts[0].Role != claim.RoleTester || starts[0].PlanTask != tc.task || !starts[0].ResumeTask ||
				!starts[0].ResendEntry || starts[0].Entry != entries[tc.task] || startClaim(t, root.Key, starts[0]) != agentClaim(t, root.Key, agent) {
				t.Errorf("the ready of %s queued the starts %+v, want one resume start of task %s's tester step under %s's claim, at queued entry %d, resent (ResendEntry true)",
					agent, starts, tc.task, agent, entries[tc.task])
			}
		})
	}
}
