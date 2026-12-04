package workflow

// A worker that holds its issue's phase always has its task: dispatch://INFRA-714 R7. After a
// restart — the process relaunched, the claim retried, the session resumed — the start row that
// moved the issue into this phase ran long ago, and nothing else sends the worker anything. 48
// waits totalling 301 hours followed a restart after which the daemon sent nothing.

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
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
			seedIssue(t, pool, record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Tree: "LEGION-209", Project: "LEGION", Title: "a child", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U", HandedOver: true})
			seedSlot(t, pool, record.Slot{Issue: "LEGION-209", Index: 0})
			seedPhaseWorker(t, pool, "LEGION-209", claim.RoleTester, pending)

			if _, err := intake.ApplyFact(t.Context(), pool, "supervise", "supervise:tester:2:ready",
				intake.ClaimReady{Issue: "LEGION-209", Role: claim.RoleTester, Launch: 2},
				testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
				t.Fatalf("apply the ready: %v", err)
			}

			want := map[string]int{"LEGION-209/tester": 1}
			if pending != "" {
				want = map[string]int{}
			}
			if got := superviseRequests(t, pool, "start"); !sameCounts(got, want) {
				t.Fatalf("the ready queued starts %v, want %v", got, want)
			}
		})
	}
}

// A ready of a role is answered from the run of the claim that works the role's step
// (record.WorkerClaim: the claim the step's phases row names). Here the tester's row names
// `…-reviewer` on the tester's step, beside the tester's own claim: the step's worker is given the
// phase's resume task where it holds nothing, whatever the tester's own claim holds, and nothing
// where it holds a task, though the tester's own claim holds none.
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

			if _, err := intake.ApplyFact(t.Context(), pool, "supervise", "supervise:tester:2:ready",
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
			ready := intake.ClaimReady{Issue: "LEGION-209", Role: claim.RoleTester, Launch: 2}
			var want claim.Token
			if tc.keyed {
				ready.Claim, want = agent, agent
			}

			if _, err := intake.ApplyFact(t.Context(), pool, "supervise", "supervise:tester:2:ready", ready,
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
	seedIssue(t, pool, record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: "LEGION-209", Project: "LEGION", Title: "a child", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U", HandedOver: true})
	seedSlot(t, pool, record.Slot{Issue: "LEGION-209", Index: 0})
	seedPhaseWorker(t, pool, "LEGION-209", claim.RoleTester, "")
	engine := testEngine(config.DesignGateRootIssues, nil)

	for _, id := range []string{"supervise:tester:2:ready", "supervise:tester:2:ready-again"} {
		if _, err := intake.ApplyFact(t.Context(), pool, "supervise", id,
			intake.ClaimReady{Issue: "LEGION-209", Role: claim.RoleTester, Launch: 2}, engine, admissionStub{}); err != nil {
			t.Fatalf("apply %s: %v", id, err)
		}
	}

	if got := superviseRequests(t, pool, "start"); !sameCounts(got, map[string]int{"LEGION-209/tester": 1}) {
		t.Fatalf("two readies queued starts %v, want the first one's start alone: the start it queued for testing has not run, so it covers the second", got)
	}
}

// A tester whose claim becomes ready holding only the daemon's own delivery of a relaunch's record
// (supervise.Delivery.Relaunch) holds no task: that delivery carries no run, phase or entry, only
// the sentence of what the relaunch ended. So it is queued its phase's resume task, as a claim
// holding nothing is, rather than left with nothing to do once it has read that sentence.
func TestAReadyWorkerHoldingOnlyARelaunchDeliveryIsGivenItsPhaseTask(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedIssue(t, pool, record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: "LEGION-209", Project: "LEGION", Title: "a child", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U", HandedOver: true})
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

	if _, err := intake.ApplyFact(t.Context(), pool, "supervise", "supervise:tester:2:ready",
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
	seedIssue(t, pool, issue)
	seedSlot(t, pool, record.Slot{Issue: "LEGION-209", Index: 0})
	seedPhaseWorker(t, pool, "LEGION-209", claim.RoleTester, "")
	seedOutboxRow(t, pool, "LEGION-209", record.SuperviseRequest{Op: "start", Tree: "LEGION-209", Role: claim.RoleTester,
		Generation: 1, Phase: phase.Testing, News: true})

	engine := testEngine(config.DesignGateRootIssues, nil)
	if _, err := intake.ApplyFact(t.Context(), pool, "supervise", "supervise:tester:2:ready",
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
	seedIssue(t, pool, record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: "LEGION-209", Project: "LEGION", Title: "a child", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U", HandedOver: true})
	seedSlot(t, pool, record.Slot{Issue: "LEGION-209", Index: 0})
	token := seedPhaseWorker(t, pool, "LEGION-209", claim.RoleTester, "")
	if _, err := pool.Exec(t.Context(), `insert into pending_task_deliveries (claim_token, delivery_id, task, phase, generation,
		queued_at, design_news, news_only) values ($1, 'outbox:7', 'The approved design changed.', 'testing', 1, now(),
		'{"task":"","items":[{"issue":"LEGION-209","audience":"holder","step":"spec","artifact":"artifact-spec","from":3,"to":4}]}', true)`,
		string(token)); err != nil {
		t.Fatalf("seed the tester's news task: %v", err)
	}

	if _, err := intake.ApplyFact(t.Context(), pool, "supervise", "supervise:tester:2:ready",
		intake.ClaimReady{Issue: "LEGION-209", Role: claim.RoleTester, Launch: 2},
		testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
		t.Fatalf("apply the ready: %v", err)
	}

	if got, want := superviseRequests(t, pool, "start"), map[string]int{"LEGION-209/tester": 1}; !sameCounts(got, want) {
		t.Fatalf("the ready queued starts %v, want %v: a task of news alone is no task of the phase", got, want)
	}
}

// A role that does not hold the issue's phase is given nothing: its phase is over, and the phase
// that is running belongs to another claim.
func TestAReadyWorkerThatDoesNotHoldTheIssuesPhaseIsGivenNothing(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedIssue(t, pool, record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: "LEGION-209", Project: "LEGION", Title: "a child", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U", HandedOver: true})
	seedSlot(t, pool, record.Slot{Issue: "LEGION-209", Index: 0})
	seedPhaseWorker(t, pool, "LEGION-209", claim.RoleImplementer, "")

	if _, err := intake.ApplyFact(t.Context(), pool, "supervise", "supervise:implementer:2:ready",
		intake.ClaimReady{Issue: "LEGION-209", Role: claim.RoleImplementer, Launch: 2},
		testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
		t.Fatalf("apply the ready: %v", err)
	}

	if got := superviseRequests(t, pool, "start"); !sameCounts(got, map[string]int{}) {
		t.Fatalf("the ready queued starts %v, want none: the implementer works no phase of this issue", got)
	}
}

// R2: a phase worker whose claim becomes ready while its issue stands at admitted is given
// nothing. Admitted is the architect's own phase (phase.RoleFor), and the architect's ready never
// reaches this path (claimReady sends it the catch-up instead), so a worker's ready there finds a
// phase no phase worker holds.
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

			if _, err := intake.ApplyFact(t.Context(), pool, "supervise", "supervise:"+string(role)+":2:ready",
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
	seedIssue(t, pool, record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: "LEGION-208", Project: "LEGION", Title: "a root", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U", HandedOver: true})
	seedSlot(t, pool, record.Slot{Issue: "LEGION-208", Index: 0})

	if _, err := intake.ApplyFact(t.Context(), pool, "supervise", "supervise:tester:3:failed", intake.ClaimFailed{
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

// The ready of each task's agent is read against the claim of its own task's step: LEGION-208 runs
// task a and task b each at its implementer's step, a's under the agent implementer and b's under
// implementer-2, and c, which needs both, waits. The implementer's phases row runs b's step and
// names implementer-2, whose completion came last; neither claim holds a task. The ready of a's
// agent implementer, whose task did not complete last, is given a's resume task under its own
// claim, and the ready of b's agent implementer-2 is given b's under implementer-2: one start each,
// of its own task's step. More cases give a's agent's ready the same one resume start: where b's
// step's row stands on entry 3, which is no entry owed to a's agent (P5's per-step phaseRowIn);
// where a start of b's step under implementer-2 is still queued, which covers nothing of a's step;
// and where a stop of b's agent implementer-2 is still queued (a step stop, a suspend, a release or
// an issue close), which stops nothing of a's agent (#6843's claim-keyed record.Store.RoleRuns).
//
// The fault it catches is a ready read against the role's whole record rather than its own task's
// (its controls: the base's comparison of the ready's claim with the role's row now,
// stepWorkers.of, in readyWorks and readyStepOf, under which the ready of implementer starts
// nothing and the ready of implementer-2 is given a's step; readyWorkerTask reading the role's row
// now rather than phaseRowIn, under which a's agent is sent b's entry 3; and RoleRuns reading
// queued supervise rows by role alone rather than by claim, under which b's queued start or stop
// covers a's ready and nothing starts).
func TestEachTasksAgentsReadyIsReadAgainstItsOwnTasksClaim(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		agent claim.Agent
		task  string
		// entry is the entry b's implementer row stands on; queued says a start of b's step under
		// implementer-2 is still queued, and stop names the op of a stop of implementer-2 still
		// queued, "" for none.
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
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: record.TaskRunning, place: stepPlace(1)},
				planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-2"}, state: record.TaskRunning, place: stepPlace(1)},
				planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"tester"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
			seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleImplementer, Claim: agentClaim(t, root.Key, "implementer-2"),
				StepTask: "b", StepPlace: 1, Entry: tc.entry, EntryTask: "Do b."})
			seedAgentWorker(t, pool, root.Key, claim.RoleImplementer, "implementer")
			seedAgentWorker(t, pool, root.Key, claim.RoleImplementer, "implementer-2")
			if tc.queued {
				seedOutboxRow(t, pool, root.Key, record.SuperviseRequest{Op: "start", Tree: root.Key, Role: claim.RoleImplementer,
					Claim: agentClaim(t, root.Key, "implementer-2"), PlanTask: "b", Generation: root.Generation, Phase: phase.Implementing, Task: "Do b."})
			}
			if tc.stop != "" {
				seedOutboxRow(t, pool, root.Key, record.SuperviseRequest{Op: tc.stop, Tree: root.Key, Role: claim.RoleImplementer,
					Claim: agentClaim(t, root.Key, "implementer-2"), Generation: root.Generation, Reason: "b's agent is stopped"})
			}
			named, err := record.SuperviseClaimNamed("legion", root.Key, claim.RoleImplementer, agentClaim(t, root.Key, tc.agent))
			if err != nil {
				t.Fatalf("the claim of %s as a ready names it: %v", tc.agent, err)
			}
			mark := lastOutboxID(t, pool)

			mustTake(t, "the ready of "+string(tc.agent), applyFacts(t, pool, engine)("ready-"+string(tc.agent),
				intake.ClaimReady{Issue: root.Key, Role: claim.RoleImplementer, Claim: named, Launch: 2}))

			starts := startsSince(t, pool, root.Key, mark)
			if len(starts) != 1 || starts[0].Role != claim.RoleImplementer || starts[0].PlanTask != tc.task || !starts[0].ResumeTask ||
				starts[0].Entry != 0 || startClaim(t, root.Key, starts[0]) != agentClaim(t, root.Key, tc.agent) {
				t.Fatalf("the ready of %s queued the starts %+v, want one resume start of task %s's step under %s's claim, at no entry",
					tc.agent, starts, tc.task, tc.agent)
			}
		})
	}
}
