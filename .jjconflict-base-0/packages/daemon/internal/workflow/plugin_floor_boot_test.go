package workflow

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const olderPluginFloor = 41

func olderPluginTaskEngine(floor int) *Engine {
	engine := testEngine(config.DesignGateRootIssues, nil)
	engine.cfg.TaskPluginFloor = floor
	return engine
}

func applyOlderPluginTask(t *testing.T, pool *pgxpool.Pool, engine *Engine, fact intake.OlderPluginTask) {
	t.Helper()
	applyOwned(t, pool, engine, fmt.Sprintf("older-plugin-task:%s:%d:%d", fact.Claim, fact.Run, engine.cfg.TaskPluginFloor), fact)
}

func olderPluginRows(t *testing.T, pool *pgxpool.Pool, key string) []record.SuperviseRequest {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select payload from outbox where kind = 'supervise' and issue = $1 order by id`, key)
	if err != nil {
		t.Fatalf("read the supervise rows of %s: %v", key, err)
	}
	defer rows.Close()
	var read []record.SuperviseRequest
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			t.Fatalf("read a supervise row of %s: %v", key, err)
		}
		var request record.SuperviseRequest
		if err := json.Unmarshal(payload, &request); err != nil {
			t.Fatalf("decode a supervise row of %s: %v", key, err)
		}
		read = append(read, request)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the supervise rows of %s: %v", key, err)
	}
	return read
}

func TestTheBootQueuesAnOlderPluginsLevelWorkerItsResumeTaskWithTheFloor(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedSilence(t, pool, aSilentTester())
	engine := olderPluginTaskEngine(olderPluginFloor)
	tester := silenceToken(t, claim.RoleTester)
	want := phaseWorkerTaskOf(t, pool, engine, tester)
	if want == "" {
		t.Fatal("PhaseWorkerTask answers the level worker nothing; the case needs its resume task")
	}

	applyOlderPluginTask(t, pool, engine, intake.OlderPluginTask{Issue: silenceIssue, Role: claim.RoleTester, Claim: tester, Run: 1})

	got := olderPluginRows(t, pool, silenceIssue)
	if len(got) != 1 || got[0].Op != "start" || got[0].Role != claim.RoleTester || got[0].Task != want ||
		got[0].MinPluginContract != olderPluginFloor || !got[0].ResumeTask || got[0].Entry != silenceEntry || got[0].Phase != phase.Testing {
		t.Fatalf("the boot's step queued %+v; want one start of the tester's resume task %q at entry %d with floor %d",
			got, want, silenceEntry, olderPluginFloor)
	}
}

func TestTheBootsStartOfANextChangesWorkerNamesNoStartAt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		edit func(*silenceRecord)
	}{
		{"a next change whose merged head is not recorded yet", func(r *silenceRecord) { r.nextChangeNoHead = true }},
		{"a next change whose merged head is recorded", func(r *silenceRecord) { r.nextChangeHead = "5b3d9e2c8f1a47d06b2e5c9f3a8d1e4b7c0f6a29" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			rec := aSilentTester()
			tc.edit(&rec)
			seedSilence(t, pool, rec)
			engine := olderPluginTaskEngine(olderPluginFloor)
			tester := silenceToken(t, claim.RoleTester)

			applyOlderPluginTask(t, pool, engine, intake.OlderPluginTask{Issue: silenceIssue, Role: claim.RoleTester, Claim: tester, Run: 1})

			got := olderPluginRows(t, pool, silenceIssue)
			if len(got) != 1 || got[0].Op != "start" || got[0].Role != claim.RoleTester || got[0].Claim != "" || got[0].Task == "" ||
				got[0].MinPluginContract != olderPluginFloor || !got[0].ResumeTask {
				t.Fatalf("the boot's step queued %+v; want one floored resume start of the tester's own claim", got)
			}
			if got[0].StartAt != nil {
				t.Fatalf("the boot's start names the start at %+v, want none", *got[0].StartAt)
			}
		})
	}
}

func TestTheBootQueuesAnOlderPluginTaskDespiteALegacyMergeForwardAsk(t *testing.T) {
	t.Parallel()
	const prHead = "c0ffee1111111111111111111111111111111111"
	for _, tc := range []struct {
		name, asked string
	}{
		{"the ask names the pull request's head", prHead},
		{"the ask names an earlier head", "c0ffee2222222222222222222222222222222222"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			seedSilence(t, pool, aSilentTester())
			seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: silenceIssue, Repo: "sjawhar/legion", Number: 42,
				Branch: claim.IssueBranch(silenceIssue), HeadSHA: prHead, Base: "main", Failing: []string{}})
			seeded, err := pool.Exec(t.Context(), `update pull_requests set merge_forward =
				jsonb_build_object('head', $1::text, 'base', 'main', 'role', 'implementer',
					'phase', 'testing', 'why', 'required-check-not-green', 'askedAt', now())
				where repo = 'sjawhar/legion' and number = 42 and issue = $2 and head_sha = $3`, tc.asked, silenceIssue, prHead)
			if err != nil {
				t.Fatalf("seed the legacy ask: %v", err)
			}
			if seeded.RowsAffected() != 1 {
				t.Fatalf("seeded %d pull requests, want one", seeded.RowsAffected())
			}
			engine := olderPluginTaskEngine(olderPluginFloor)

			applyOlderPluginTask(t, pool, engine, intake.OlderPluginTask{Issue: silenceIssue, Role: claim.RoleTester,
				Claim: silenceToken(t, claim.RoleTester), Run: 1})

			got := olderPluginRows(t, pool, silenceIssue)
			if len(got) != 1 || got[0].Op != "start" || got[0].Role != claim.RoleTester || got[0].MinPluginContract != olderPluginFloor || !got[0].ResumeTask {
				t.Fatalf("the boot's step queued %+v; want one floored resume start of the tester", got)
			}
			var deliveries int
			if err := pool.QueryRow(t.Context(), `select count(*) from outbox where kind = 'merge_forward' and issue = $1`, silenceIssue).Scan(&deliveries); err != nil {
				t.Fatalf("count retired deliveries: %v", err)
			}
			if deliveries != 0 {
				t.Fatalf("the boot's step queued %d retired deliveries; want none", deliveries)
			}
		})
	}
}

func TestTheBootQueuesAnOlderPluginsWorkerTheRulePassesOverNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(*silenceRecord)
		floor  int
	}{
		{"in a turn", func(r *silenceRecord) { r.state = supervise.StateWorking }, olderPluginFloor},
		{"holding a task it still works", func(r *silenceRecord) { r.holdsTask = true }, olderPluginFloor},
		{"with a start queued", func(r *silenceRecord) { r.queuedStart = true }, olderPluginFloor},
		{"behind its entry", func(r *silenceRecord) { r.given = silenceEntry - 1 }, olderPluginFloor},
		{"on an engine with no task floor", func(*silenceRecord) {}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			rec := aSilentTester()
			tc.change(&rec)
			seedSilence(t, pool, rec)
			before := olderPluginRows(t, pool, silenceIssue)

			applyOlderPluginTask(t, pool, olderPluginTaskEngine(tc.floor), intake.OlderPluginTask{Issue: silenceIssue,
				Role: claim.RoleTester, Claim: silenceToken(t, claim.RoleTester), Run: 1})

			if after := olderPluginRows(t, pool, silenceIssue); len(after) != len(before) {
				t.Fatalf("the boot's step queued %+v for a worker %s; want nothing", after[len(before):], tc.name)
			}
		})
	}
}

func TestTheBootQueuesTheStartOfAWorkerOfAnIssueThatRecordedAWait(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	rec := aSilentTester()
	rec.releasedForWait = true
	seedSilence(t, pool, rec)
	engine := olderPluginTaskEngine(olderPluginFloor)
	tester := silenceToken(t, claim.RoleTester)
	want := phaseWorkerTaskOf(t, pool, engine, tester)
	if want == "" {
		t.Fatal("UNKNOWN: PhaseWorkerTask answers the worker of the issue that recorded a wait nothing; the case needs its resume task")
	}

	applyOlderPluginTask(t, pool, engine, intake.OlderPluginTask{Issue: silenceIssue, Role: claim.RoleTester, Claim: tester, Run: 1})

	got := olderPluginRows(t, pool, silenceIssue)
	if len(got) != 1 || got[0].Op != "start" || got[0].Role != claim.RoleTester || got[0].Task != want ||
		got[0].MinPluginContract != olderPluginFloor || !got[0].ResumeTask {
		t.Fatalf("the boot's step queued %+v for a worker of an issue that recorded a wait; want one floored start of its resume task %q", got, want)
	}
	if got[0].NeedsSlot {
		t.Fatalf("the boot's start for a worker of an issue that gave its slot back is marked for a slot: %+v; want none", got[0])
	}
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	if waits, err := engine.store.WaitsForItsSlot(t.Context(), tx, silenceIssue); err != nil || waits {
		t.Fatalf("WaitsForItsSlot(%s) after the boot's start = %t, %v; want the start not held back for a slot", silenceIssue, waits, err)
	}
}

func TestTheBootQueuesAnOlderPluginsOwnerItsAcceptanceStepWithTheFloor(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	root := acceptingRoot(t, pool)
	seedIdleOwner(t, pool, root.Key, root.Key)
	engine := engineAt(stepClock.Add(time.Hour))
	engine.cfg.TaskPluginFloor = olderPluginFloor
	owner := claim.Token(treeRoleToken(t, root.Key, claim.RoleArchitect))
	want := ownersStepTaskOf(t, pool, engine, root.Key, owner)
	if want == "" {
		t.Fatal("OwnersStepTask answers the owner nothing; the case needs its owner step")
	}
	before := olderPluginRows(t, pool, root.Key)

	applyOlderPluginTask(t, pool, engine, intake.OlderPluginTask{Issue: root.Key, Role: claim.RoleArchitect, Claim: owner, Run: root.Generation})

	queued := olderPluginRows(t, pool, root.Key)[len(before):]
	run := record.NoticeStep{Task: "default", Kind: "step", Place: 5, Starts: 1}
	if len(queued) != 1 || queued[0].Op != "start" || queued[0].Role != claim.RoleArchitect || queued[0].Task != want ||
		queued[0].Phase != phase.Accepting || queued[0].MinPluginContract != olderPluginFloor ||
		queued[0].OwnerStep == nil || *queued[0].OwnerStep != run {
		t.Fatalf("the boot's step queued %+v; want one architect start of the owner step %q in %s with floor %d, naming run %+v",
			queued, want, phase.Accepting, olderPluginFloor, run)
	}

	other := claim.Token(treeRoleToken(t, root.Key, claim.RoleTester))
	applyOlderPluginTask(t, pool, engine, intake.OlderPluginTask{Issue: root.Key, Role: claim.RoleArchitect, Claim: other, Run: root.Generation})
	if after := olderPluginRows(t, pool, root.Key); len(after) != len(before)+1 {
		t.Fatalf("the boot's step queued %+v for a claim that is not the owner; want nothing", after[len(before)+1:])
	}
}
