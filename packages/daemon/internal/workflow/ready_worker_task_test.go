package workflow

// A worker that holds its issue's phase always has its task: dispatch://INFRA-714 R7. After a
// restart — the process relaunched, the claim retried, the session resumed — the start row that
// moved the issue into this phase ran long ago, and nothing else sends the worker anything. 48
// waits totalling 301 hours followed a restart after which the daemon sent nothing.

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
)

// seedPhaseWorker is a claim of role on issue in the state the ready fact finds it: ready, with or
// without a task pending, as a worker whose process has just come back up. A claim a fixture
// already recorded for the role (seedRoundOneRows records the reviewer's) takes that state.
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

// loggingEngine is testEngine with its log in a buffer the test reads (noTaskReasons).
func loggingEngine() (*Engine, *testlog.Buffer) {
	logged := &testlog.Buffer{}
	return testEngine(config.DesignGateRootIssues, slog.New(slog.NewJSONHandler(logged, nil))), logged
}

// noTaskReasons is the reason of each ReadyNoTaskLine in logged, in order.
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

// A tester whose claim becomes ready while its issue stands in testing with nothing pending is
// queued its phase's resume task; one that already holds a task is left alone, since a second task
// would be a second prompt for work under way.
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

			if _, err := intake.ApplyFact(t.Context(), countedFixturePool(pool), "supervise", "supervise:tester:2:ready",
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

// A ready of a role is answered from the run of the claim that works the role's step (RoleWorker:
// the claim of the open run of that step). Here the open run of the tester's step names
// `…-reviewer`, beside the tester's own claim: the step's worker is given the phase's resume task
// where it holds nothing, whatever the tester's own claim holds, and nothing where it holds a task,
// though the tester's own claim holds none.
func TestAReadyIsAnsweredFromTheRunOfTheClaimThatWorksTheStep(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// worker and own are the task the step's worker and the tester's own claim hold, "" for none.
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

			if _, err := intake.ApplyFact(t.Context(), countedFixturePool(pool), "supervise", "supervise:tester:2:ready",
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

// The resume task a ready worker level with its row is given (readyWorkerTask's start) names the
// claim of the ready, the claim that works the role's step, where it is not the role's own token:
// here `…-reviewer` on the tester's step. A start naming none reads back as the tester's own token
// (record.SuperviseRequest.ClaimOf), whose claim works no step. The control is the tester's own
// claim on its step, whose start names no claim.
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

			if _, err := intake.ApplyFact(t.Context(), countedFixturePool(pool), "supervise", "supervise:tester:2:ready", ready,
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

// A start of the worker's phase already queued for its claim, and not yet run, covers the claim's
// ready: the outbox will deliver that start's task, so a second ready before it runs queues
// nothing more (queuedRowCovers). Without it a worker whose process comes up twice before its
// start runs would be sent its phase's task twice, one prompt more than the work it has.
func TestAQueuedStartOfThePhaseCoversASecondReadyOfItsWorker(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAt(t, pool, record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: "LEGION-209", Project: "LEGION", Title: "a child", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U", HandedOver: true}, phase.Testing)
	seedSlot(t, pool, record.Slot{Issue: "LEGION-209", Index: 0})
	seedPhaseWorker(t, pool, "LEGION-209", claim.RoleTester, "")
	engine, logged := loggingEngine()

	for _, id := range []string{"supervise:tester:2:ready", "supervise:tester:2:ready-again"} {
		if _, err := intake.ApplyFact(t.Context(), countedFixturePool(pool), "supervise", id,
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

// A tester whose claim becomes ready holding only the daemon's own delivery of a relaunch's record
// (supervise.Delivery.Relaunch) holds no task: that delivery carries no run, phase or entry, only
// the sentence of what the relaunch ended. So it is queued its phase's resume task, as a claim
// holding nothing is, rather than left with nothing to do once it has read that sentence.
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

	if _, err := intake.ApplyFact(t.Context(), countedFixturePool(pool), "supervise", "supervise:tester:2:ready",
		intake.ClaimReady{Issue: "LEGION-209", Role: claim.RoleTester, Launch: 2},
		testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
		t.Fatalf("apply the ready: %v", err)
	}

	if got, want := superviseRequests(t, pool, "start"), map[string]int{"LEGION-209/tester": 1}; !sameCounts(got, want) {
		t.Fatalf("the ready queued starts %v, want %v: the delivery of the relaunch's record is no task", got, want)
	}
}

// A start queued for news of the approved design alone (record.SuperviseRequest.News) names the
// worker's phase, so that it finishes once the issue has left that phase, but it carries no task
// of the phase: its executor hands the worker only the news, and nothing at all where the record
// owes it nothing when it runs. So a tester whose claim becomes ready with only such a start
// queued for it, and nothing pending, is queued its phase's resume task beside that start, as a
// claim with nothing queued is.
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
	if _, err := intake.ApplyFact(t.Context(), countedFixturePool(pool), "supervise", "supervise:tester:2:ready",
		intake.ClaimReady{Issue: "LEGION-209", Role: claim.RoleTester, Launch: 2},
		engine, admissionStub{}); err != nil {
		t.Fatalf("apply the ready: %v", err)
	}

	starts := superviseRowsOf(t, pool, "LEGION-209", "start")
	if len(starts) != 2 || !starts[0].News || starts[1].News || !starts[1].ResumeTask || starts[1].Task != phaseResumeTask(t, pool, engine, issue.Key) {
		t.Fatalf("the starts after the ready = %+v, want the news-only start and, beside it, the phase's resume task: a start of news alone carries no task of the phase", starts)
	}
}

// A tester whose claim becomes ready holding only a task of news of the approved design alone —
// the news-only start's delivery, which the record marks in its own column
// (pending_task_deliveries.news_only) — holds no work of its phase: the task names the phase and
// the run so that it is dropped once the issue leaves the phase, and asks the worker only to read
// what changed. So it is queued its phase's resume task, as a claim holding nothing is, rather than
// left with the news alone.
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

	if _, err := intake.ApplyFact(t.Context(), countedFixturePool(pool), "supervise", "supervise:tester:2:ready",
		intake.ClaimReady{Issue: "LEGION-209", Role: claim.RoleTester, Launch: 2},
		testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
		t.Fatalf("apply the ready: %v", err)
	}

	if got, want := superviseRequests(t, pool, "start"), map[string]int{"LEGION-209/tester": 1}; !sameCounts(got, want) {
		t.Fatalf("the ready queued starts %v, want %v: a task of news alone is no task of the phase", got, want)
	}
}

// A ready merger is given its phase's task while its own task's pull request is open, whatever
// another task that merges by itself holds. Tasks a and b of LEGION-208 need nothing, so each
// merges by itself. a's retro completion moves a into its merge, whose merger runs on a's open #42,
// and that move's start has run; b stands at its retro, where a person merged b's #45, so b, the
// last unfinished task in id order, is the task the issue-wide merge row names. The merger's claim
// comes back ready holding nothing: it is queued its phase's resume task.
//
// The fault it catches is a ready merger's phase judged on the issue-wide merge row (its control:
// readyWorkerTask reading phaseFinishedByRun, under which b's merged #45 leaves a's merger with
// nothing to do while #42 is open).
func TestAReadyMergerOfOneTaskIsGivenItsTaskBesideAnotherTasksMerge(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Retro)
	retro := record.TaskPlace{Kind: record.PlaceRetro}
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: record.TaskRunning, place: retro},
		planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-2"}, state: record.TaskRunning, place: retro})
	seedTaskBranch(t, pool, key, "a", claim.IssueBranch(key))
	seedTaskBranch(t, pool, key, "b", "legion/LEGION-208.b")
	seedPR(t, pool, record.PullRequest{State: record.PullRequestMerged, Issue: key, Repo: "sjawhar/legion", Number: 45,
		Branch: "legion/LEGION-208.b", HeadSHA: "head-b", MergeSHA: "merge-b", MergedAt: stepClock, Failing: []string{}})
	taskMoves(t, pool, engine, key, "a", TriggerRetroCompleted, "")
	if got := superviseRequests(t, pool, "start"); got[key+"/merger"] != 1 {
		t.Fatalf("premise: a's move into its merge queued starts %v, want the merger's", got)
	}
	if _, err := pool.Exec(t.Context(), `delete from outbox where kind = 'supervise' and payload->>'op' = 'start'`); err != nil {
		t.Fatalf("run the merger's start: %v", err)
	}
	token := seedPhaseWorker(t, pool, key, claim.RoleMerger, "")

	mustSpend(t, "the merger's ready", applyFacts(t, pool, engine)("merger-ready",
		intake.ClaimReady{Issue: key, Role: claim.RoleMerger, Claim: token, Launch: 2}))
	if got, want := superviseRequests(t, pool, "start"), map[string]int{key + "/merger": 1}; !sameCounts(got, want) {
		t.Fatalf("the merger's ready queued starts %v, want %v: a's #42 is open, and b's merged #45 is another task's merge", got, want)
	}
}

// A role that does not hold the issue's phase is given nothing: its phase is over, and the phase
// that is running belongs to another claim.
func TestAReadyWorkerThatDoesNotHoldTheIssuesPhaseIsGivenNothing(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAt(t, pool, record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: "LEGION-209", Project: "LEGION", Title: "a child", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U", HandedOver: true}, phase.Testing)
	seedSlot(t, pool, record.Slot{Issue: "LEGION-209", Index: 0})
	seedPhaseWorker(t, pool, "LEGION-209", claim.RoleImplementer, "")
	engine, logged := loggingEngine()

	if _, err := intake.ApplyFact(t.Context(), countedFixturePool(pool), "supervise", "supervise:implementer:2:ready",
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

// Each rule that gives a ready phase worker no task logs which it was (ReadyNoTaskLine), so a
// worker left waiting is read from the log. These are the rules no other test of the ready reaches;
// the rest are asserted where their cases are.
func TestAReadyThatGivesAWorkerNoTaskNamesTheRule(t *testing.T) {
	t.Parallel()
	tester := record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: "LEGION-209", Project: "LEGION", Title: "a child", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U", HandedOver: true}
	left := tester
	left.Tree = "LEGION-50"
	other := tester
	other.Status = "backlog"
	orphan := tester
	orphan.Tree = "LEGION-100"
	merging := tester
	merging.Phase, merging.Status = phase.Merging, "merging"
	for _, tc := range []struct {
		name string
		// issue is the issue the ready is of, recorded standing at its phase (seedAt) unless its key
		// is empty; role is the role whose claim says ready, the tester's where it is empty; claimed
		// is whether the daemon holds that role's own claim row, which works the role's step;
		// named is the role of another claim of the issue the ready names (intake.ClaimReady.Claim),
		// none where it is empty; seed records what else the case needs.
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
		{name: "a tree that left the workflow", issue: left, claimed: true, want: ReadyNoTaskTreeLeft,
			seed: func(t *testing.T, pool *pgxpool.Pool) {
				seedAt(t, pool, record.Issue{Key: "LEGION-50", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
					Tree: "LEGION-50", Project: "LEGION", Title: "a root that left the workflow", Phase: phase.Done, Generation: 1, Status: "done", Rank: "A"}, phase.Done)
			}},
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

			if _, err := intake.ApplyFact(t.Context(), countedFixturePool(pool), "supervise", "supervise:ready", ready, engine, admissionStub{}); err != nil {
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

// R2: a phase worker whose claim becomes ready while its issue stands at admitted is given
// nothing. Admitted is the architect's own phase (its admission; today's line names no step's role
// there, record.Issue.RunWorkerAt), and the architect's ready never reaches this path (claimReady sends it
// the catch-up instead), so a worker's ready there finds a phase no phase worker holds.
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

			if _, err := intake.ApplyFact(t.Context(), countedFixturePool(pool), "supervise", "supervise:"+string(role)+":2:ready",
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

// A failed claim's notices name both of the causes the claim recorded — why its process last died
// and why its last start failed — since the architect reading them has no other way to learn
// either (dispatch://INFRA-714 R6).
func TestAFailedClaimsNoticesNameTheDeathAndTheFailedStart(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: "LEGION-208", Project: "LEGION", Title: "a root", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U", HandedOver: true}, phase.Testing)
	seedSlot(t, pool, record.Slot{Issue: "LEGION-208", Index: 0})

	if _, err := intake.ApplyFact(t.Context(), countedFixturePool(pool), "supervise", "supervise:tester:3:failed", intake.ClaimFailed{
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
	for _, kind := range []string{"held", "worker-died"} {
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

// noticeKindFailures is the failure record of each kind of notice written for issue, by kind.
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

// noticeKindReasons is the reason of each kind of notice the outbox holds for issue.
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

// seedAgentWorker is the claim of agent, an agent of role on issue (agentClaim), in the state the
// ready fact finds it: ready, holding no task, as a worker whose process has just come back up.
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

// readyTaskPulls is, by task, the pull request seedReadyAsks records for each of the issue's two
// running tasks a and b, as ownTaskIssue records them, and the other of the two tasks: a took the
// issue's own branch, whose pull request is #42 at ownTaskHeadA, and b a branch of its own, whose
// pull request is #45 at ownTaskHeadB.
var readyTaskPulls = map[string]struct {
	number       int
	branch, head string
	other        string
}{
	"a": {number: 42, branch: claim.IssueBranch("LEGION-208"), head: ownTaskHeadA, other: "b"},
	"b": {number: 45, branch: "legion/LEGION-208.b", head: ownTaskHeadB, other: "a"},
}

// seedReadyTasks gives the issue's tasks a and b, which seedTasks wrote waiting, their branches
// by their stored identities (record.TaskID), a the issue's own and b one of its own, and then
// moves each to running at place, as twoAgentTasks does. The runs seeded after it run on each
// task's branch, and the pull request seedReadyAsks records on that branch is that task's
// (record.PullRequest.Task).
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

// seedReadyAsks records the pull request of each task of readyTaskPulls on that task's branch:
// open, its head confirmed conflicting with main, and holding ask made of that head, as
// ownTaskIssue records them.
func seedReadyAsks(t *testing.T, pool *pgxpool.Pool, key string, ask record.MergeForward) {
	t.Helper()
	for _, pull := range readyTaskPulls {
		asked := ask
		asked.Head = pull.head
		seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: "sjawhar/legion", Number: pull.number, Branch: pull.branch,
			Base: "main", HeadSHA: pull.head, ConflictingHead: pull.head, Failing: []string{}, MergeForward: &asked})
	}
}

// otherTask is what the ready of one task's agent must leave of the other task of the issue, each
// part read as it stands: the claim of that task's agent of the ready's role, as JSON, as
// memberRows reads the claims a root's next change must leave; each run of the task (runRows); and
// the task's pull request as the record holds it (ownTaskPullRequest), with its merge forward.
type otherTask struct {
	task  string
	agent claim.Agent
	claim []string
	runs  []runRow
	pr    record.PullRequest
}

// otherTaskOf is otherTask of task, whose agent of the ready's role is agent.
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

// assertOtherTaskAsItStood reports a failure, and lets the test go on, unless the other task
// stands after the ready of agent as it stood before it (before): its agent's claim, its runs and
// its pull request, which is still the one seedReadyAsks recorded for the task and still holds ask
// made of its head.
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

// Each ready of a role is read against the claim of the open run of its own task's step, never
// against the claim of the role's run of its highest entry (record.RoleEntryRun), and acts on its
// own task alone. The issue's tasks a and b each run the role's step under an agent of their own,
// and each task's pull request holds the implementer's ask of the merge forward of its own head
// (seedReadyAsks). Each ready resumes its own task, asks again or holds on its own task's pull
// request where its step owes that ask or is held by it, and leaves the other task's agent's claim,
// runs, pull request and ask as they stood (assertOtherTaskAsItStood):
//   - the ready of each implementer, at each task's implementer step, where a's implementer stands
//     on entry 1 and b's implementer-2 raised the role's newest entry: it is asked again, at its
//     launch, the merge owed to the implementer made in implementing (askAgain), and holds nothing,
//     since the asked role is never held (record.MergeForwardHolds). A start or stop queued for
//     b's claim covers none of a's work;
//   - the ready of each tester, at each task's tester step, where b's test-b stands on entry 1 and
//     a's test-a on the role's newest, 2, as twoAgentTasks seeds them: it is held for the
//     implementer's ask made in testing (holdSentWorker), and asked nothing, since that merge is
//     owed to the implementer, whose step another agent works.
//
// The fault it catches is a ready read against the role's newest run (its control: claimReady
// comparing the ready's claim with the claim of record.RoleEntryRun's run in place of the claim of
// the run of the ready's own task). The ready of a's implementer and the ready of b's tester, whose
// tasks' runs do not hold the role's highest entry, are then dropped: that agent is not asked
// again, not held and not resumed, while the readies of b's implementer and a's tester go on.
// Each of those observations reports on its own, so the control shows each omission.
func TestEachTasksAgentsReadyIsReadAgainstItsOwnTasksClaim(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		agent claim.Agent
		task  string
		// entry is b's raised entry, or zero for its ordinary entry 2. Both claims were given
		// their own entries; a's ready must never be judged against b's higher entry.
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
			// b's runs raise each role's entry 1 and a's its entry 2, as twoAgentTasks seeds them:
			// each implementer's run ended and each tester's open, so a's tester run holds the
			// role's highest entry (record.RoleEntryRun) and b's does not.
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
