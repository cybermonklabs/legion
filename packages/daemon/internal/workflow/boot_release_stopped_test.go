package workflow

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func seedReleaseStopped(t *testing.T, pool *pgxpool.Pool, issue string, role claim.Role, given int64) claim.Token {
	t.Helper()
	project, err := claim.ProjectToken("LEGION")
	if err != nil {
		t.Fatal(err)
	}
	token, tree := claim.ControllerToken(project), ""
	if role != claim.RoleController {
		if token, err = claim.NewToken(project, issue, role); err != nil {
			t.Fatal(err)
		}
		tree = "LEGION-208"
	}
	seedReleaseStoppedToken(t, pool, issue, tree, token, role, given)
	return token
}

func seedReleaseStoppedToken(t *testing.T, pool *pgxpool.Pool, issue, tree string, token claim.Token, role claim.Role, given int64) {
	t.Helper()
	project, err := claim.ProjectToken("LEGION")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, launch_failures, prompt_failures, prompt_retires, uncertain_streak, release_stopped, given_entry)
		values ($1, $2, $3, $4, $5, 1, $6, '/sessions/ses.jsonl', 'queued', 0, 0, 0, 0, true, $7)`,
		string(token), project, tree, issue, string(role), "ses-"+string(token), given); err != nil {
		t.Fatalf("seed the %s %s the project release stopped: %v", issue, role, err)
	}
}

func seedReleaseStoppedRun(t *testing.T, pool *pgxpool.Pool, issue string, role claim.Role, generation uint64, session string) {
	t.Helper()
	seedRunClaim(t, pool, issue, role, generation, "queued", session)
	if _, err := pool.Exec(t.Context(), `update claims set release_stopped = true where token = $1`, treeRoleToken(t, issue, role)); err != nil {
		t.Fatalf("mark the %s claim of %s stopped by the project release: %v", role, issue, err)
	}
}

func deliverRetroAfterClose(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	tag, err := pool.Exec(t.Context(), `delete from outbox where kind = 'supervise' and issue = $1
		and payload->>'op' = 'start' and payload ? 'retroRun'`, key)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("deliver the start of %s's retro after its close: %d rows, %v; want its one queued start", key, tag.RowsAffected(), err)
	}
}

func startRetroFixtureRun(t *testing.T, r *retroRig, key string) {
	t.Helper()
	firstStep(t, r.pool, r.engine, key)
	if issueAt(t, r.pool, key) == phase.Planning {
		move(t, r.pool, r.engine, key, TriggerPlannerCompleted, record.TaskPlace{}, record.PhaseRow{})
	}
	issueStandsIn(t, r.pool, key, phase.Implementing)
}

func TestTheBootStartsOnlyAClaimAProjectReleaseStoppedOnAnIssueOfTheWorkflowWhoseTreeRuns(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	project, err := claim.ProjectToken("LEGION")
	if err != nil {
		t.Fatal(err)
	}
	issue := func(key, tree, status string, at phase.Phase) record.Issue {
		var parent *string
		if key != tree {
			parent = &tree
		}
		return record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: tree, Parent: parent,
			Project: "LEGION", Title: key, Phase: at, Generation: 1, Status: status, Rank: "U", HandedOver: key == tree}
	}
	seedAt(t, pool, issue("LEGION-230", "LEGION-230", "in_progress", phase.Implementing), phase.Implementing)
	seedSlot(t, pool, record.Slot{Issue: "LEGION-230", Index: 0})
	seedIssue(t, pool, issue("LEGION-231", "LEGION-231", "backlog", phase.Implementing))
	seedTreeLifecycle(t, pool, "LEGION-231")
	seedIssue(t, pool, issue("LEGION-232", "LEGION-232", "icebox", phase.Implementing))
	seedTreeLifecycle(t, pool, "LEGION-232")
	seedIssue(t, pool, issue("LEGION-233", "LEGION-230", "done", phase.Done))
	lingering := issue("LEGION-234", "LEGION-234", "done", phase.Done)
	lingerEnds := time.Date(2026, 9, 26, 0, 0, 0, 0, time.UTC)
	lingering.LingerUntil = &lingerEnds
	seedIssue(t, pool, lingering)
	seedTreeLifecycle(t, pool, "LEGION-234")
	seedAt(t, pool, issue("LEGION-235", "LEGION-234", "in_progress", phase.Implementing), phase.Implementing)
	seedAt(t, pool, issue("LEGION-236", "LEGION-230", "in_progress", phase.Implementing), phase.Implementing)

	claims := []struct {
		name, key, tree string
		role            claim.Role
		mark            string
	}{
		{name: "the control, a claim on a running root of the workflow", key: "LEGION-230", tree: "LEGION-230", role: claim.RoleArchitect},
		{name: "a claim on a root in backlog", key: "LEGION-231", tree: "LEGION-231", role: claim.RoleArchitect},
		{name: "a claim on a root in icebox", key: "LEGION-232", tree: "LEGION-232", role: claim.RoleArchitect},
		{name: "a claim on an issue in done", key: "LEGION-233", tree: "LEGION-230", role: claim.RoleImplementer},
		{name: "a claim on an issue of a tree that lingers", key: "LEGION-235", tree: "LEGION-234", role: claim.RoleImplementer},
		{name: "a claim whose stopped-start mark holds", key: "LEGION-236", tree: "LEGION-230", role: claim.RolePlanner,
			mark: `update claims set stopped_start_row = 7, last_start_row = 0 where token = $1`},
		{name: "a failed claim", key: "LEGION-230", tree: "LEGION-230", role: claim.RolePlanner,
			mark: `update claims set state = 'failed' where token = $1`},
	}
	named := make(map[string]string, len(claims))
	for _, c := range claims {
		token, err := claim.NewToken(project, c.key, c.role)
		if err != nil {
			t.Fatal(err)
		}
		seedReleaseStoppedToken(t, pool, c.key, c.tree, token, c.role, 0)
		if c.mark != "" {
			if _, err := pool.Exec(t.Context(), c.mark, string(token)); err != nil {
				t.Fatalf("mark %s: %v", c.name, err)
			}
		}
		named[c.key+"/"+string(c.role)] = c.name
	}

	if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "daemon", "boot:LEGION:1", intake.DaemonBooted{Boot: 1},
		testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
		t.Fatalf("apply the boot: %v", err)
	}

	got := superviseRequests(t, pool, "start")
	for started, n := range got {
		if started != "LEGION-230/architect" {
			t.Errorf("the boot queued %d starts of %s (%s), want none", n, started, named[started])
		}
	}
	starts := roleStartsOf(t, pool, "LEGION-230", claim.RoleArchitect)
	if len(starts) != 1 || starts[0].Task != "" || starts[0].Phase != "" || starts[0].Entry != 0 || !starts[0].RuleResume {
		t.Fatalf("the boot's starts of the control, a claim on a running root of the workflow, = %+v, want one with no task, no phase and no entry, marked ruleResume", starts)
	}
}
