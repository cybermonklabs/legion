package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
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
