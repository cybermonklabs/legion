package workflow

// The boot's step for a claim whose session registered a plugin below the floor a phase worker's
// task needs, up between turns and holding no task (intake.OlderPluginTask, olderPluginTask): the
// claim is queued, as a start row carrying the floor, the task the Legion plugin's ask would answer
// it (PhaseWorkerTask, OwnersStepTask), so the restart onto a plugin that asks brings it.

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

// olderPluginFloor is the task floor the engines below are built with (Config.TaskPluginFloor).
const olderPluginFloor = 41

// olderPluginTaskEngine is the test engine built with the task floor floor.
func olderPluginTaskEngine(floor int) *Engine {
	engine := testEngine(config.DesignGateRootIssues, nil)
	engine.cfg.TaskPluginFloor = floor
	return engine
}

// applyOlderPluginTask applies fact through engine as the boot applies it, once for its claim and
// run.
func applyOlderPluginTask(t *testing.T, pool *pgxpool.Pool, engine *Engine, fact intake.OlderPluginTask) {
	t.Helper()
	applyOwned(t, pool, engine, fmt.Sprintf("older-plugin-task:%s:%d:%d", fact.Claim, fact.Run, engine.cfg.TaskPluginFloor), fact)
}

// olderPluginRows is every supervise row key's outbox holds, decoded, oldest first, whatever its
// operation.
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

// A phase worker level with its entry, owing its phase, up between turns and holding no task, on
// an engine with a task floor, is queued exactly one start: the task PhaseWorkerTask answers the
// same record, with the floor, as the phase's resume task at the run's entry.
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

// The boot's start for a level worker of an issue on a next change names no start at
// (record.SuperviseRequest.StartAt), whether or not the record holds the merge's final head yet:
// it is the task the plugin's ask would answer, which carries no `legion working-copy` line, and the
// daemon decides nothing on a branch or a head, so the row waits on no merged head. It still carries
// the floor and the resume mark, and names no claim, as a start of the role's own claim names none.
//
// Its control (prs2-plant-boot-start-at.patch): the start at put back on the boot's start, under
// which the start names the issue's branch.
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

// The boot's start for a level worker whose task's pull request has an open merge forward owed to
// another role (the implementer's, asked at testing) is the one floored resume start and nothing
// else: the boot holds no worker for the merge forward, whether the ask names the pull request's
// head or an earlier one, since a hold is queued on that head comparison and the daemon decides
// nothing on a head. The relaunch's ready holds the worker, as every ready does.
//
// Its control (prs2-plant-boot-merge-hold.patch): the boot's hold put back, under which the case
// whose ask names the pull request's head queues a hold.
func TestTheBootsStartHoldsNoWorkerForAMergeForward(t *testing.T) {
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
				Branch: claim.IssueBranch(silenceIssue), HeadSHA: prHead, Base: "main", Failing: []string{},
				MergeForward: &record.MergeForward{Head: tc.asked, Base: "main", Role: claim.RoleImplementer, Phase: phase.Testing,
					Why: record.ConflictCheckNotGreen, AskedAt: silenceClock()}})
			if mf := recordedPR(t, pool, silenceIssue).MergeForward; mf == nil || mf.Head != tc.asked {
				t.Fatalf("UNKNOWN: the record's merge forward = %+v, want the implementer's ask of %s: the check below would prove nothing", mf, tc.asked)
			}
			engine := olderPluginTaskEngine(olderPluginFloor)

			applyOlderPluginTask(t, pool, engine, intake.OlderPluginTask{Issue: silenceIssue, Role: claim.RoleTester,
				Claim: silenceToken(t, claim.RoleTester), Run: 1})

			got := olderPluginRows(t, pool, silenceIssue)
			if len(got) != 1 || got[0].Op != "start" || got[0].Role != claim.RoleTester || got[0].MinPluginContract != olderPluginFloor || !got[0].ResumeTask {
				t.Fatalf("the boot's step queued %+v; want one floored resume start of the tester", got)
			}
			if holds := mergeForwardMessagesOf(t, pool, record.MergeForwardHold); len(holds) != 0 {
				t.Fatalf("the boot's step queued the merge-forward holds %+v; want none", holds)
			}
		})
	}
}

// A phase worker the rule passes over is queued nothing: one in a turn, one holding a task it still
// works, one a start is already queued for, one behind its entry (admission's owed-entry repair
// sends it that entry's own work), and one level with its entry on an engine built with no task
// floor.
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

// A level worker of an issue that gave its admission slot back to wait
// (record.Issue.ReleasedForWaitAt: another worker of the issue declared one; the release deleted
// the issue's slots row) is queued its floored resume start by the boot's step as any worker is,
// and that start waits for no slot: it is enqueued directly, as the ready's resume of a level
// worker is, with no slot mark, so the outbox does not hold it back (record's startWaitsForSlot)
// while the issue waits on another. A start held back that way would be a queued start for the
// worker, under which neither the plugin's ask (unpromptedPhaseWorker) nor the relaunch's ready
// (queuedRowCovers) gives a task.
//
// Its controls: prs2-plant-boot-released.patch, a released-for-wait check put back on the boot's
// start, under which the boot queues the worker nothing; and prs2-plant-boot-slot.patch, the
// start written through startOrOwe again, under which it is marked for the slot and waits for it.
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

// The issue's own architect, idle, holding no task and owing the owner step of an open
// acceptance, on an engine with a task floor, is queued one start of role architect: the task
// OwnersStepTask answers the same record, in the acceptance's phase, with the floor, naming the
// exact run of that acceptance (record.SuperviseRequest.OwnerStep), on which the outbox fences it.
// Another claim named as the architect is queued nothing.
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
