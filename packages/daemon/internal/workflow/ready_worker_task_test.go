package workflow

import (
	"encoding/json"
	"log/slog"
	"slices"
	"strings"
	"testing"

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

func TestAReadyIsAnsweredFromTheRunOfTheClaimThatWorksTheStep(t *testing.T) {
	t.Parallel()
	// The row where the step's worker holds nothing is left out: it passes only on the old flow (INFRA-3570).
	for _, tc := range []struct {
		name   string
		worker string
		want   map[string]int
	}{
		{name: "the step's worker holds its task", worker: "test the branch", want: map[string]int{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedIssue(t, pool, record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Tree: "LEGION-209", Project: "LEGION", Title: "a child", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U", HandedOver: true})
			seedSlot(t, pool, record.Slot{Issue: "LEGION-209", Index: 0})
			agent := seedPhaseWorker(t, pool, "LEGION-209", claim.RoleReviewer, tc.worker)
			seedPhaseWorker(t, pool, "LEGION-209", claim.RoleTester, "")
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

func TestAReadyThatGivesAWorkerNoTaskNamesTheRule(t *testing.T) {
	t.Parallel()
	// The rows of an issue the daemon records are left out: they pass only on the old flow (INFRA-3570).
	for _, tc := range []struct {
		name    string
		claimed bool
		want    string
	}{
		{name: "an issue nobody records", claimed: true, want: ReadyNoTaskUnrecorded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			role := claim.RoleTester
			if tc.claimed {
				seedPhaseWorker(t, pool, "LEGION-209", role, "")
			}
			ready := intake.ClaimReady{Issue: "LEGION-209", Role: role, Launch: 2}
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
