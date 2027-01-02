package workflow

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

var deployedAt = time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC)

var deployCommits = map[string]string{"a": strings.Repeat("a", 40), "b": strings.Repeat("b", 40), "c": strings.Repeat("c", 40)}

func deployOf(key, program, commit string, at time.Time) intake.DispatchDeployRecorded {
	return intake.DispatchDeployRecorded{Key: key, Seq: 30, Repo: "sjawhar/legion", Program: program, Commit: deployCommits[commit], DeployedAt: at}
}

func newDeployRig(t *testing.T) checkRig {
	t.Helper()
	rig := newCheckRig(t)
	seedAt(t, rig.pool, lookBootRoot(), phase.Implementing)
	rig.apply("boot", intake.DaemonBooted{Boot: 1})
	return rig
}

func toldDeploys(t *testing.T, pool *pgxpool.Pool, key string) []string {
	t.Helper()
	var told []string
	for _, notice := range noticesOf(t, pool, key, record.DeployRecordedNotice) {
		if notice.Role != claim.RoleArchitect {
			t.Fatalf("the deploy notice %+v goes to %s, want the architect", notice, notice.Role)
		}
		told = append(told, notice.Reason)
	}
	return told
}

func outboxKindsSince(t *testing.T, pool *pgxpool.Pool, after int64) []string {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select kind || coalesce('/' || (payload->>'kind'), '') from outbox where id > $1 order by id`, after)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var kinds []string
	for rows.Next() {
		var kind string
		if err := rows.Scan(&kind); err != nil {
			t.Fatal(err)
		}
		kinds = append(kinds, kind)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return kinds
}

func TestTheFirstRecordedDeployTellsTheArchitectAndStartsNoAgent(t *testing.T) {
	t.Parallel()
	rig := newDeployRig(t)
	before := newestOutboxID(t, rig.pool)
	rig.apply("deploy-a", deployOf("LEGION-208", "dispatch", "a", deployedAt))
	told := toldDeploys(t, rig.pool, "LEGION-208")
	if len(told) != 1 {
		t.Fatalf("the architect of LEGION-208 is told %q, want the one deploy", told)
	}
	for _, named := range []string{"dispatch", "sjawhar/legion", deployCommits["a"], "2027-01-02T10:00:00Z", "starts no tester"} {
		if !strings.Contains(told[0], named) {
			t.Errorf("the notice %q does not name %q", told[0], named)
		}
	}
	if kinds := outboxKindsSince(t, rig.pool, before); !slices.Equal(kinds, []string{"notice/deploy-recorded"}) {
		t.Errorf("the deploy queued %q, want the architect's notice alone: a deploy starts no tester and no other agent", kinds)
	}
}

func TestARecordedDeployIsToldOnce(t *testing.T) {
	t.Parallel()
	rig := newDeployRig(t)
	deploy := deployOf("LEGION-208", "dispatch", "a", deployedAt)
	rig.apply("deploy-a", deploy)
	if again := rig.apply("deploy-a", deploy); !again.Duplicate {
		t.Errorf("the same event delivered again applied as %+v, want a duplicate", again)
	}
	deploy.Seq++
	rig.apply("deploy-a-second-event", deploy)
	if told := toldDeploys(t, rig.pool, "LEGION-208"); len(told) != 1 {
		t.Fatalf("after one deploy, the same event again and a second event of that deploy, the architect is told %q, want one deploy", told)
	}
	deploy.Seq++
	deploy.DeployedAt = deployedAt.Add(time.Hour)
	rig.apply("deploy-a-rolled-out-again", deploy)
	if told := toldDeploys(t, rig.pool, "LEGION-208"); len(told) != 2 || !strings.Contains(told[1], "2027-01-02T11:00:00Z") {
		t.Fatalf("a later deploy of the same commit told the architect %q, want a second notice: it is another deploy", told)
	}
	rig.apply("deploy-b-same-time", deployOf("LEGION-208", "dispatch", "b", deploy.DeployedAt))
	deploy.Seq++
	rig.apply("deploy-a-rolled-out-again-third-event", deploy)
	if told := toldDeploys(t, rig.pool, "LEGION-208"); len(told) != 3 || !strings.Contains(told[2], deployCommits["b"]) {
		t.Fatalf("a deploy of b at the same time as a, then another event of that deploy of a, told the architect %q, want b told and a not told again", told)
	}
}

func TestARecordedDeployOlderThanOneToldIsNotTold(t *testing.T) {
	t.Parallel()
	rig := newDeployRig(t)
	rig.apply("deploy-b", deployOf("LEGION-208", "dispatch", "b", deployedAt))
	rig.apply("deploy-a-late", deployOf("LEGION-208", "dispatch", "a", deployedAt.Add(-time.Hour)))
	if told := toldDeploys(t, rig.pool, "LEGION-208"); len(told) != 1 || !strings.Contains(told[0], deployCommits["b"]) {
		t.Fatalf("after a deploy of b and a late event of an earlier deploy of a, the architect is told %q, want b alone", told)
	}
	rig.apply("deploy-c", deployOf("LEGION-208", "dispatch", "c", deployedAt.Add(time.Hour)))
	rig.apply("deploy-a-broker", deployOf("LEGION-208", "broker", "a", deployedAt.Add(-2*time.Hour)))
	rig.apply("deploy-b-late", deployOf("LEGION-208", "dispatch", "b", deployedAt))
	told := toldDeploys(t, rig.pool, "LEGION-208")
	if len(told) != 3 || !strings.Contains(told[1], deployCommits["c"]) || !strings.Contains(told[2], "broker") {
		t.Fatalf("the architect is told %q, want b, then the later c, then the earlier deploy of another program, and not the deploy of b again after c", told)
	}
	rig.apply("deploy-b-rolled-back", deployOf("LEGION-208", "dispatch", "b", deployedAt.Add(2*time.Hour)))
	if told := toldDeploys(t, rig.pool, "LEGION-208"); len(told) != 4 || !strings.Contains(told[3], deployCommits["b"]) {
		t.Fatalf("a deploy of b later than c told the architect %q, want a fourth notice: a rollback is the live build", told)
	}
	var marks int
	if err := rig.pool.QueryRow(t.Context(), `select count(*) from processed_events where source = $1`, deployToldSource).Scan(&marks); err != nil || marks != 2 {
		t.Fatalf("the engine keeps %d marks of told deploys (%v), want 2: the newest of each program", marks, err)
	}
}

func TestARecordedDeployOfAnIssueTheDaemonDoesNotRunIsNotTold(t *testing.T) {
	t.Parallel()
	rig := newDeployRig(t)
	before := newestOutboxID(t, rig.pool)
	rig.apply("deploy-unrecorded", deployOf("LEGION-999", "dispatch", "a", deployedAt))
	rig.apply("deploy-other-project", deployOf("OTHER-5", "dispatch", "a", deployedAt))
	if kinds := outboxKindsSince(t, rig.pool, before); len(kinds) != 0 {
		t.Fatalf("a deploy of an issue the daemon has no record of, and one of another project, queued %q, want nothing", kinds)
	}
	rig.apply("deploy-own", deployOf("LEGION-208", "dispatch", "a", deployedAt))
	if told := toldDeploys(t, rig.pool, "LEGION-208"); len(told) != 1 {
		t.Fatalf("control: the same deploy on LEGION-208 tells its architect %q, want one deploy", told)
	}
}
