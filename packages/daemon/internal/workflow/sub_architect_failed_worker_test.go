package workflow

import (
	"context"
	"encoding/json"
	"log/slog"
	"reflect"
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
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// failedOwnerWorker is a claim that holds a launch of one of the child's tasks when the child's own architect fails.
type failedOwnerWorker struct {
	role       claim.Role
	state      supervise.ClaimState
	launchOf   int64 // the generation of the claim the launch was made in; the claim is in generation 2
	ended      bool  // the launch ended
	processEnd bool  // the process of the claim's generation ended
	noSession  bool
}

func liveWorker(role claim.Role, state supervise.ClaimState) failedOwnerWorker {
	return failedOwnerWorker{role: role, state: state, launchOf: 2}
}

func TestAFailedSubArchitectTellsTheWorkersOfItsOpenTasksWhoAnswers(t *testing.T) {
	t.Parallel()
	const root, child = "LEGION-208", "LEGION-209"
	const told = "LEGION-209's own architect failed. Until it runs again, send what you would ask it to notifications.role."
	for _, tc := range []struct {
		name    string
		at      phase.Phase
		workers []failedOwnerWorker
		told    []claim.Role
	}{
		{name: "one worker in its turn", workers: []failedOwnerWorker{liveWorker(claim.RoleTester, supervise.StateWorking)}, told: []claim.Role{claim.RoleTester}},
		{name: "two workers, each once", workers: []failedOwnerWorker{liveWorker(claim.RoleImplementer, supervise.StateIdle), liveWorker(claim.RoleTester, supervise.StateReady)},
			told: []claim.Role{claim.RoleImplementer, claim.RoleTester}},
		{name: "one live worker beside a failed one", workers: []failedOwnerWorker{liveWorker(claim.RoleImplementer, supervise.StateFailed), liveWorker(claim.RoleTester, supervise.StateWorking)},
			told: []claim.Role{claim.RoleTester}},
		{name: "no worker"},
		{name: "a worker whose launch ended", workers: []failedOwnerWorker{{role: claim.RoleTester, state: supervise.StateIdle, launchOf: 2, ended: true}}},
		{name: "a failed worker", workers: []failedOwnerWorker{liveWorker(claim.RoleTester, supervise.StateFailed)}},
		{name: "a worker that waits for its start", workers: []failedOwnerWorker{liveWorker(claim.RoleTester, supervise.StateQueued)}},
		{name: "a worker of an older process", workers: []failedOwnerWorker{{role: claim.RoleTester, state: supervise.StateWorking, launchOf: 1}}},
		{name: "a worker whose process ended", workers: []failedOwnerWorker{{role: claim.RoleTester, state: supervise.StateWorking, launchOf: 2, processEnd: true}}},
		{name: "a worker with no session", workers: []failedOwnerWorker{{role: claim.RoleTester, state: supervise.StateWorking, launchOf: 2, noSession: true}}},
		{name: "a live worker at the acceptance, which only the architect is told", at: phase.Accepting,
			workers: []failedOwnerWorker{liveWorker(claim.RoleTester, supervise.StateWorking)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			at, status := tc.at, "needs_review"
			if at == "" {
				at, status = phase.Testing, "testing"
			}
			parent := root
			seedAt(t, pool, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root,
				Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"}, phase.Implementing)
			seedAt(t, pool, record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Parent: &parent,
				Project: "LEGION", Title: "child", Phase: at, Generation: 1, Status: status, Rank: "V"}, at)
			for _, worker := range tc.workers {
				seedFailedOwnerWorker(t, pool, root, child, worker)
			}

			failed := intake.ClaimFailed{Issue: child, Role: claim.RoleArchitect, Reason: "its relaunches ran out", Cause: supervise.CauseDied}
			if _, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "supervise", "sub-architect-failed", failed,
				testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
				t.Fatalf("ApplyFact the child architect's failed claim: %v", err)
			}

			want := map[string]string{}
			for _, role := range tc.told {
				want[string(taskWorkerToken(t, child, role))] = told + string(taskWorkerToken(t, root, claim.RoleArchitect)) + "."
			}
			if got := roleMessagesOn(t, pool, child); !reflect.DeepEqual(got, want) {
				t.Errorf("the messages to roles = %q, want %q", got, want)
			}
			notices := noticesOfKind(t, pool, child, "worker-died")
			switch {
			case len(tc.told) > 0 && len(notices) != 0:
				t.Errorf("the architect above was told %+v too, want nothing: the workers were told who answers", notices)
			case len(tc.told) == 0 && (len(notices) != 1 || notices[0].Role != claim.RoleArchitect || !strings.HasPrefix(notices[0].Reason, child+"'s own architect failed")):
				t.Errorf("the architect above was told %+v, want one worker-died of the child's architect: no live worker would hear of it", notices)
			}
		})
	}
}

func taskWorkerToken(t *testing.T, issue string, role claim.Role) claim.Token {
	t.Helper()
	project, err := claim.ProjectToken("LEGION")
	if err != nil {
		t.Fatalf("project token: %v", err)
	}
	token, err := claim.NewToken(project, issue, role)
	if err != nil {
		t.Fatalf("%s token of %s: %v", role, issue, err)
	}
	return token
}

func seedFailedOwnerWorker(t *testing.T, pool *pgxpool.Pool, tree, issue string, worker failedOwnerWorker) {
	t.Helper()
	token := string(taskWorkerToken(t, issue, worker.role))
	session, processEnd := "session-"+string(worker.role), int64(0)
	if worker.noSession {
		session = ""
	}
	if worker.processEnd {
		processEnd = 2
	}
	var ended *time.Time
	if worker.ended {
		ended = new(time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC))
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
			state, launch_failures, prompt_failures, prompt_retires, uncertain_streak, process_ended_generation)
			values ($1, 'legion', $2, $3, $4, 2, $5, '', $6, 0, 0, 0, 0, $7)`,
			token, tree, issue, string(worker.role), session, string(worker.state), processEnd); err != nil {
			return err
		}
		if _, err := tx.Exec(t.Context(), `insert into task_issue_custody (issue) values ($1) on conflict (issue) do nothing`, issue); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), `insert into task_agent_launches (issue, task_key, attempt, launch, claim_token, team_run, session, process_generation, ended_at)
			select issue, $2, gen_random_uuid(), 1, $3, team_run, $4, $5, $6 from task_issue_custody where issue = $1`,
			issue, "task-of-the-"+string(worker.role), token, session, worker.launchOf, ended)
		return err
	})
}

func roleMessagesOn(t *testing.T, pool *pgxpool.Pool, issue string) map[string]string {
	t.Helper()
	got := map[string]string{}
	for _, payload := range outboxStrings(t, pool, `select payload::text from outbox where kind = 'role_message' and issue = $1 order by id`, issue) {
		var message record.RoleMessage
		if err := json.Unmarshal([]byte(payload), &message); err != nil {
			t.Fatalf("decode the role message %s: %v", payload, err)
		}
		if _, twice := got[message.Role]; twice {
			t.Fatalf("%s is told twice", message.Role)
		}
		got[message.Role] = message.Body
	}
	return got
}

func TestAFailedClaimWithALookThatIsNotCurrentTellsNobody(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-208",
		Project: "LEGION", Title: "root", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U"}, phase.Testing)
	var log strings.Builder
	failed := intake.ClaimFailed{Issue: "LEGION-208", Role: claim.RoleTester, Reason: "the budget ran out", Cause: supervise.CauseDied,
		PendingLook: &supervise.CheckLook{Look: 3, OpenedAt: time.Date(2026, 9, 22, 0, 0, 0, 0, time.UTC)}}
	if _, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "supervise", "stale-look-failed", failed,
		testEngine(config.DesignGateRootIssues, slog.New(slog.NewTextHandler(&log, nil))), admissionStub{}); err != nil {
		t.Fatalf("ApplyFact the failed claim: %v", err)
	}
	if got := noticeRows(t, pool); len(got) != 0 {
		t.Errorf("notice rows = %+v, want none: the failure ends no look and holds no phase", got)
	}
	if at := storedIssue(t, pool, "LEGION-208"); at.Phase != phase.Testing || at.Hold != nil {
		t.Errorf("the issue stands in %s with hold %+v, want testing and no hold", at.Phase, at.Hold)
	}
	for _, want := range []string{"is not a current look it works on", "issue=LEGION-208", "role=tester", "look=3", `reason="the budget ran out"`} {
		if !strings.Contains(log.String(), want) {
			t.Errorf("the log lacks %q:\n%s", want, log.String())
		}
	}
}
