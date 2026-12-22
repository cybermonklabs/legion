package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planmodel "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func TestHeldEntryRecoveryThroughMigration(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		debt, queued bool
	}{
		{name: "new_start"},
		{name: "matching_start", debt: true, queued: true},
		{name: "bare_obligation", debt: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			heldEntryRecovery(t, tc.debt, tc.queued)
		})
	}
}

func openHeldUpgradePredecessor(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(t.Context(), testdb.Database(t, "legion_held_entry_upgrade"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	at := slices.IndexFunc(all, func(m migrations.Migration) bool {
		return strings.HasSuffix(m.Name, "_obsolete_holds.up.sql")
	})
	if at < 1 {
		t.Fatal("the obsolete-holds migration and its predecessor schema must both be embedded")
	}
	applyMigrationsByHand(t, st, all[:at])
	return st
}

func heldEntryRecovery(t *testing.T, existingDebt, existingStart bool) {
	t.Helper()
	ctx := t.Context()
	st := openHeldUpgradePredecessor(t)

	held := seedHeldEntryForUpgrade(t, st)
	key, generation, task, entry := held.Ref.Issue(), held.Ref.Generation(), held.Ref.Task().String(), held.Entry.Entry
	pool := st.Pool()
	wantSubject := fmt.Sprintf("%s/%s/%d/%s/%d", key, task, held.Ref.Position(), held.Role, entry)
	var queuedID, episode int64
	var queuedSnapshot string
	if existingDebt {
		episode = 17
		seedHeldUpgradeDebt(t, pool, held, wantSubject, episode)
		assertHeldUpgradeEpisode(t, pool, key, generation, wantSubject, episode)
	}
	if existingStart {
		request := record.SuperviseRequest{Op: "start", Tree: key, Role: held.Role, Claim: held.Claim, PlanTask: task,
			Generation: generation, Phase: phase.Testing, Entry: entry, Task: held.Entry.Task, NeedsSlot: true, ResendEntry: true,
			OwedEffect: episode, ObligationGeneration: generation,
			Obligation: &record.ObligationRef{Kind: "step", Subject: wantSubject, Episode: episode}}
		row, err := record.NewOutboxRow(key, request, held.StartedAt)
		if err != nil {
			t.Fatal(err)
		}
		row.Attempts, row.LastError = 2, "retry later"
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			return record.NewStore().EnqueueStart(ctx, tx, row)
		}); err != nil {
			t.Fatalf("queue the predecessor's matching start: %v", err)
		}
		rows := entryStartRows(t, pool, key)
		if len(rows) != 1 {
			t.Fatalf("the predecessor has %d ordinary queued starts; want one", len(rows))
		}
		queuedID = rows[0].row.ID
		queuedSnapshot = heldUpgradeStartSnapshot(t, pool, queuedID)
	}
	for boot := int64(1); boot <= 2; boot++ {
		if _, err := st.Migrate(ctx); err != nil {
			t.Fatalf("migrate before boot %d: %v", boot, err)
		}
		beforeBoot := entryStartRows(t, pool, key)
		if len(beforeBoot) != 1 {
			t.Fatalf("before boot %d, %s has %d ordinary queued starts; want one written by the migration", boot, key, len(beforeBoot))
		}
		if id := beforeBoot[0].row.ID; queuedID != 0 && id != queuedID {
			t.Fatalf("before boot %d, start %d replaced the retained start %d", boot, id, queuedID)
		} else {
			queuedID = id
		}
		if got := heldUpgradeStartSnapshot(t, pool, queuedID); queuedSnapshot != "" && got != queuedSnapshot {
			t.Fatalf("before boot %d, start %d changed: before %s; after %s", boot, queuedID, queuedSnapshot, got)
		} else {
			queuedSnapshot = got
		}
		if err := coreRuntime(t, pool, entryEngine(t)).booted(ctx, boot); err != nil {
			t.Fatalf("apply boot %d: %v", boot, err)
		}
		rows := entryStartRows(t, pool, key)
		if len(rows) != 1 {
			t.Fatalf("after boot %d, %s has %d ordinary queued starts; want 1 for task %s, generation %d, entry %d, claim %s",
				boot, key, len(rows), task, generation, entry, held.Claim)
		}
		start := rows[0].request
		if start.Tree != key || start.Generation != generation || start.PlanTask != task || start.Role != held.Role ||
			start.Entry != entry || start.Claim != held.Claim || start.Phase != phase.Testing ||
			start.Task != held.Entry.Task || !start.ResendEntry || start.ResumeTask {
			t.Fatalf("after boot %d, queued start = %+v; want a resend of testing work for task %s, generation %d, role %s, entry %d, claim %s",
				boot, start, task, generation, held.Role, entry, held.Claim)
		}
		if start.OwedEffect <= 0 || start.ObligationGeneration != generation || start.Obligation == nil ||
			start.Obligation.Kind != "step" || start.Obligation.Subject != wantSubject || start.Obligation.Episode != start.OwedEffect ||
			(episode != 0 && start.OwedEffect != episode) {
			t.Fatalf("after boot %d, queued start has obligation %+v, generation %d, effect %d; want subject %s at generation %d and the same episode (prior episode %d)",
				boot, start.Obligation, start.ObligationGeneration, start.OwedEffect, wantSubject, generation, episode)
		}
		episode = start.OwedEffect
		assertHeldUpgradeEpisode(t, pool, key, generation, wantSubject, episode)
		if id := rows[0].row.ID; id != queuedID {
			t.Fatalf("boot %d replaced start %d with %d", boot, queuedID, id)
		}
		if got := heldUpgradeStartSnapshot(t, pool, queuedID); got != queuedSnapshot {
			t.Fatalf("boot %d changed start %d: before %s; after %s", boot, queuedID, queuedSnapshot, got)
		}
		if issue := readIssue(t, pool, key); issue == nil || issue.Phase != phase.Testing || issue.Generation != generation {
			t.Fatalf("after boot %d, issue = %+v; want %s testing at generation %d", boot, issue, key, generation)
		}
		if run := roleEntryRun(t, pool, key, held.Role); run.Ref != held.Ref || run.Mark != record.RunOpen ||
			run.Claim != held.Claim || run.Entry != held.Entry || run.Branch != held.Branch {
			t.Fatalf("after boot %d, testing run = %+v; want the original open run %v at entry %d for %s", boot, run, held.Ref, entry, held.Claim)
		}
	}
}

// An earlier writer kept a held member's phases row beside its open run. A row not yet completed
// holds completed_at's zero default (0026_phase_completed_at), so only a later time means the
// member is done (hosted run 50861786879: a held implementer at step 2 got no start).
func TestHeldEntryWithPhasesRowThroughMigration(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		completed bool
	}{
		{name: "open_phases_row"},
		{name: "completed_phases_row", completed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			heldEntryWithPhasesRow(t, tc.completed)
		})
	}
}

// heldEntryWithPhasesRow seeds the hosted shape: a failed-claim hold from implementing, the
// implementer's claim given and served entry 1, its open run at step 2 with entry 1 and its task,
// and its phases row at step 2, completed only where completed says. It then migrates once and
// reads the rows before any daemon boots.
func heldEntryWithPhasesRow(t *testing.T, completed bool) {
	t.Helper()
	const key, task, role = "LEGION-208", "default", claim.RoleImplementer
	const generation, place, entry = 1, 2, 1
	const work = "Implement the revised behavior."
	ctx := t.Context()
	st := openHeldUpgradePredecessor(t)
	pool, records := st.Pool(), record.NewStore()
	token := mustClaimToken(t, key, role)
	now := time.Now().UTC()
	version := record.PlanVersion{Issue: key, Generation: generation, Version: 1, Source: record.PlanSourceOwner,
		ArtifactID: "default-plan", GivenBy: mustClaimToken(t, key, claim.RoleArchitect), GivenAt: now}
	tasks := []record.PlanTask{{Issue: key, Generation: generation, Task: task, PlanVersion: 1,
		BlockText: work, State: record.TaskWaiting}}
	steps := []record.PlanStep{
		{Issue: key, Generation: generation, Task: task, Position: 1, Role: "planner", Type: "planning"},
		{Issue: key, Generation: generation, Task: task, Position: place, Role: string(role), Type: "implementation"},
		{Issue: key, Generation: generation, Task: task, Position: 3, Role: "tester", Type: "testing"},
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutPlan(ctx, tx, version, tasks, steps); err != nil {
			return err
		}
		if _, err := seedIssueAt(ctx, tx, records, record.Issue{Key: key, Project: "LEGION", Tree: key, Title: task,
			Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Generation: generation,
			Status: "in_progress", HandedOver: true}, phase.Implementing); err != nil {
			return err
		}
		runs, err := records.OpenRuns(ctx, tx, []string{key})
		if err != nil {
			return err
		}
		at := slices.IndexFunc(runs, func(run record.Run) bool { return run.Role == role && run.Ref.Generation() == generation })
		if at < 0 {
			return errors.New("the seed has no open implementing run")
		}
		if _, err := restartRun(ctx, tx, records, runs[at], token,
			record.RunEntry{Entry: entry, Task: work, Given: work, From: phase.Planning}, now); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update plan_tasks set state='held', hold_reason=''
			where issue=$1 and generation=$2 and task=$3`, key, generation, task); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update issues set phase='held', held_from='implementing', hold_reason=null
			where key=$1 and generation=$2`, key, generation); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into issue_holds(issue,held_at) values ($1,$2)`, key, now); err != nil {
			return err
		}
		// The row leaves completed_at to its column default, as the earlier writer did.
		if _, err := tx.Exec(ctx, `insert into phases (issue, role, claim, handoff_commit, verdict, step_task, step_place)
			values ($1, $2, $3, '', '', $4, $5)`, key, string(role), string(token), task, place); err != nil {
			return err
		}
		if completed {
			_, err = tx.Exec(ctx, `update phases set completed_at=$5 where (issue, role, step_task, step_place)=($1, $2, $3, $4)`,
				key, string(role), task, place, now.Add(-time.Hour))
		}
		return err
	}); err != nil {
		t.Fatalf("load the predecessor's held implementing step: %v", err)
	}
	failed := supervise.Claim{Token: token, Project: "legion", Issue: key, Tree: key, TreeEpoch: 1,
		Role: role, Generation: 1, ServingGeneration: generation, GivenEntry: entry, ServedEntry: entry,
		State: supervise.StateFailed, Failure: "the launch budget ran out", FailureCause: supervise.CauseLaunchRefused,
		FailedAt: now, Budgets: supervise.Budgets{LaunchFailures: 3}}
	if err := st.PutClaim(ctx, failed); err != nil {
		t.Fatalf("record the failed implementing claim: %v", err)
	}

	var state, from, taskState, reason, kind string
	var position, rows int
	var zeroTime bool
	if err := pool.QueryRow(ctx, `select i.phase, i.held_from, t.state, t.hold_reason, t.running_kind, t.position,
		(select count(*) from phases p where (p.issue, p.role, p.step_task, p.step_place)=($1, $4, $3, $5)),
		coalesce((select bool_and(p.completed_at = '0001-01-01 00:00:00+00') from phases p
			where (p.issue, p.role, p.step_task, p.step_place)=($1, $4, $3, $5)), false)
		from issues i join plan_tasks t on t.issue=i.key and t.generation=i.generation
		where i.key=$1 and i.generation=$2 and t.task=$3`, key, generation, task, string(role), place).
		Scan(&state, &from, &taskState, &reason, &kind, &position, &rows, &zeroTime); err != nil {
		t.Fatalf("read the predecessor's held issue, task and phases row: %v", err)
	}
	if state != "held" || from != "implementing" || taskState != "held" || reason != "" || kind != "step" || position != place {
		t.Fatalf("predecessor issue %s from %s, task %s with reason %q at %s %d; want a failed-claim hold from implementing at step %d",
			state, from, taskState, reason, kind, position, place)
	}
	if rows != 1 || zeroTime == completed {
		t.Fatalf("the predecessor has %d implementer phases rows at step %d, completed_at at the zero time %v; want one, at the zero time %v",
			rows, place, zeroTime, !completed)
	}
	held := roleEntryRun(t, pool, key, role)
	if held.Mark != record.RunOpen || held.Ref.Generation() != generation || held.Ref.Task().String() != task ||
		held.Ref.Kind() != record.PlaceStep || held.Ref.Position() != place || held.Entry.Entry != entry ||
		held.Claim != token || held.Entry.Task != work {
		t.Fatalf("the predecessor holds run %+v; want task %s's open step %d at generation %d, entry %d, claim %s",
			held, task, place, generation, entry, token)
	}
	if starts := entryStartRows(t, pool, key); len(starts) != 0 {
		t.Fatalf("the held claim %s starts with %d ordinary queued starts; want none", token, len(starts))
	}

	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if err := pool.QueryRow(ctx, `select state from plan_tasks where issue=$1 and generation=$2 and task=$3`,
		key, generation, task).Scan(&taskState); err != nil {
		t.Fatalf("read task %s after the migration: %v", task, err)
	}
	if taskState != "running" {
		t.Fatalf("after the migration, task %s is %s; want running", task, taskState)
	}
	if issue := readIssue(t, pool, key); issue == nil || issue.Phase != phase.Implementing || issue.Generation != generation {
		t.Fatalf("after the migration, issue = %+v; want %s implementing at generation %d", issue, key, generation)
	}
	starts := entryStartRows(t, pool, key)
	if completed {
		if len(starts) != 0 {
			t.Fatalf("after the migration, %s has %d ordinary queued starts beside the completed phases row; want none", key, len(starts))
		}
		return
	}
	if len(starts) != 1 {
		t.Fatalf("after the migration, %s has %d ordinary queued starts beside the open phases row; want one for task %s, role %s, entry %d, claim %s",
			key, len(starts), task, role, entry, token)
	}
	start := starts[0].request
	slot, _, err := claim.ResolveSlot("legion", key, start.Role, start.Claim)
	if err != nil {
		t.Fatalf("resolve the claim of the queued start %+v: %v", start, err)
	}
	if start.Tree != key || start.Generation != generation || start.PlanTask != task || start.Role != role ||
		start.Entry != entry || slot != token || start.Phase != phase.Implementing ||
		start.Task != work || !start.ResendEntry || start.ResumeTask {
		t.Fatalf("after the migration, queued start = %+v; want a resend of implementing work for task %s, generation %d, role %s, entry %d, claim %s",
			start, task, generation, role, entry, token)
	}
	wantSubject := fmt.Sprintf("%s/%s/%d/%s/%d", key, task, place, role, entry)
	if start.OwedEffect <= 0 || start.ObligationGeneration != generation || start.Obligation == nil ||
		start.Obligation.Kind != "step" || start.Obligation.Subject != wantSubject || start.Obligation.Episode != start.OwedEffect {
		t.Fatalf("after the migration, queued start has obligation %+v, generation %d, effect %d; want subject %s at generation %d",
			start.Obligation, start.ObligationGeneration, start.OwedEffect, wantSubject, generation)
	}
	assertHeldUpgradeEpisode(t, pool, key, generation, wantSubject, start.OwedEffect)
}

// An earlier release stopped task a of an issue for its owner and held its task b for a failed
// claim of b's tester. The issue's copy is held from whichever of the two that release ranked
// first. The migration releases b, so the copy follows b where b runs, whichever hold the copy
// named; where no released task runs, the copy keeps the owner's stop.
func TestStoppedTaskCopyThroughMigration(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		heldFrom phase.Phase
		reason   string
		bAtStep  bool
		want     [3]string
		wantB    string
		starts   int
	}{
		{name: "stopped_copy_released_task_runs", heldFrom: phase.Implementing, reason: "task-stopped", bAtStep: true,
			want: [3]string{"testing", "", ""}, wantB: "running", starts: 1},
		{name: "failed_claim_copy_released_task_runs", heldFrom: phase.Testing, bAtStep: true,
			want: [3]string{"testing", "", ""}, wantB: "running", starts: 1},
		{name: "stopped_copy_no_released_task_runs", heldFrom: phase.Implementing, reason: "task-stopped",
			want: [3]string{"held", "implementing", "task-stopped"}, wantB: "waiting"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stoppedTaskCopy(t, tc.heldFrom, tc.reason, tc.bAtStep, tc.want, tc.wantB, tc.starts)
		})
	}
}

// stoppedTaskCopy seeds an issue of two tasks: a stopped by its owner after its implementer's run
// ended, and b held for a failed claim, at its tester's step 2 with that run open at entry 2 where
// bAtStep, else at no act. The issue's copy is held from heldFrom for reason. It migrates once and
// reads the copy (phase, held_from, hold_reason), b's state and the starts queued.
func stoppedTaskCopy(t *testing.T, heldFrom phase.Phase, reason string, bAtStep bool, want [3]string, wantB string, starts int) {
	t.Helper()
	const key, work = "LEGION-412", "Test task b's revised behavior."
	const generation, entry = 1, 2
	ctx := t.Context()
	st := openHeldUpgradePredecessor(t)
	pool, records := st.Pool(), record.NewStore()
	tester := mustClaimToken(t, key, claim.RoleTester)
	now := time.Now().UTC()
	version := record.PlanVersion{Issue: key, Generation: generation, Version: 1, Source: record.PlanSourceOwner,
		ArtifactID: "two-task-plan", GivenBy: mustClaimToken(t, key, claim.RoleArchitect), GivenAt: now}
	bPlace, bState := record.TaskPlace{}, record.TaskWaiting
	if bAtStep {
		bPlace, bState = record.TaskPlace{Kind: record.PlaceStep, Position: 2}, record.TaskRunning
	}
	tasks := []record.PlanTask{
		{Issue: key, Generation: generation, Task: "a", PlanVersion: 1, BlockText: "Implement task a.", State: record.TaskRunning,
			Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}},
		{Issue: key, Generation: generation, Task: "b", PlanVersion: 1, BlockText: work, State: bState, Place: bPlace},
	}
	steps := []record.PlanStep{
		{Issue: key, Generation: generation, Task: "a", Position: 1, Role: "implementer", Type: "implementation"},
		{Issue: key, Generation: generation, Task: "b", Position: 1, Role: "implementer", Type: "implementation"},
		{Issue: key, Generation: generation, Task: "b", Position: 2, Role: "tester", Type: "testing"},
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutPlan(ctx, tx, version, tasks, steps); err != nil {
			return err
		}
		if _, err := seedIssueAt(ctx, tx, records, record.Issue{Key: key, Project: "LEGION", Tree: key, Title: "two tasks",
			Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Generation: generation,
			Status: "in_progress", HandedOver: true}, phase.Implementing); err != nil {
			return err
		}
		entries := map[string]record.RunEntry{"b": {Entry: entry, Task: work, Given: work, From: phase.Implementing}}
		if err := seedRunningPlan(ctx, tx, records, version, tasks, steps, entries, map[string]claim.Token{"b": tester}); err != nil {
			return err
		}
		runs, err := records.OpenRuns(ctx, tx, []string{key})
		if err != nil {
			return err
		}
		for _, run := range runs {
			if run.Ref.Task().String() == "a" {
				if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
					return err
				}
			}
		}
		a, err := recordtest.TaskOf(ctx, tx, records, key, generation, "a")
		if err != nil {
			return err
		}
		if err := records.StopTask(ctx, tx, a, "the owner stopped task a"); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update plan_tasks set state='held', hold_reason=''
			where issue=$1 and generation=$2 and task='b'`, key, generation); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `update issues set phase='held', held_from=$2, hold_reason=nullif($3,'')
			where key=$1 and generation=$4`, key, string(heldFrom), reason, generation)
		return err
	}); err != nil {
		t.Fatalf("load the predecessor's stopped and held tasks: %v", err)
	}
	if bAtStep {
		failed := supervise.Claim{Token: tester, Project: "legion", Issue: key, Tree: key, TreeEpoch: 1,
			Role: claim.RoleTester, Generation: 1, ServingGeneration: generation, State: supervise.StateFailed,
			Failure: "the launch budget ran out", FailureCause: supervise.CauseLaunchRefused,
			FailedAt: now, Budgets: supervise.Budgets{LaunchFailures: 3}}
		if err := st.PutClaim(ctx, failed); err != nil {
			t.Fatalf("record the failed testing claim: %v", err)
		}
	}
	read := func(when string) ([3]string, string, string) {
		t.Helper()
		var copied [3]string
		var a, b string
		if err := pool.QueryRow(ctx, `select i.phase, coalesce(i.held_from, ''), coalesce(i.hold_reason, ''),
			(select state from plan_tasks where issue=i.key and generation=i.generation and task='a'),
			(select state from plan_tasks where issue=i.key and generation=i.generation and task='b')
			from issues i where i.key=$1`, key).Scan(&copied[0], &copied[1], &copied[2], &a, &b); err != nil {
			t.Fatalf("read %s %s: %v", key, when, err)
		}
		return copied, a, b
	}
	if copied, a, b := read("before the migration"); copied != [3]string{"held", string(heldFrom), reason} || a != "stopped" || b != "held" {
		t.Fatalf("the predecessor holds %s as %v with task a %s and task b %s; want held from %s for %q, a stopped and b held",
			key, copied, a, b, heldFrom, reason)
	}
	if rows := entryStartRows(t, pool, key); len(rows) != 0 {
		t.Fatalf("the predecessor queued %d starts for %s; want none", len(rows), key)
	}

	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	copied, a, b := read("after the migration")
	if a != "stopped" || b != wantB {
		t.Fatalf("after the migration task a is %s and task b %s; want a still stopped and b %s", a, b, wantB)
	}
	rows := entryStartRows(t, pool, key)
	if len(rows) != starts {
		t.Fatalf("after the migration %s has %d ordinary queued starts; want %d", key, len(rows), starts)
	}
	if starts == 1 {
		if start := rows[0].request; start.Role != claim.RoleTester || start.PlanTask != "b" || start.Entry != entry ||
			start.Phase != phase.Testing || start.Task != work {
			t.Fatalf("after the migration the queued start is %+v; want task b's testing work at entry %d", start, entry)
		}
	}
	if copied != want {
		t.Fatalf("after the migration %s stands %q, held from %q for %q, with task b %s; want %v (the copy held from %s for %q before)",
			key, copied[0], copied[1], copied[2], b, want, heldFrom, reason)
	}
}

// An earlier release held task b of an issue for a failed claim before b's first step, ranked it
// first in the issue's copy, and its owner had stopped task a before a's first step. The
// migration releases b to wait at no act, so the copy stands held for a's stop, from the phase
// record.TaskStanding gives a stopped task at no act: admitted where the record knows its hold's
// origin, and no phase where it does not (record.PlanTask.HoldOriginUnknown).
func TestStoppedTaskAtNoActCopyThroughMigration(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		originUnknown bool
		want          [3]string
	}{
		{name: "origin_known", want: [3]string{"held", "admitted", "task-stopped"}},
		{name: "origin_unknown", originUnknown: true, want: [3]string{"held", "", "task-stopped"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stoppedTaskAtNoActCopy(t, tc.originUnknown, tc.want)
		})
	}
}

// stoppedTaskAtNoActCopy seeds an issue of two tasks at no act: a stopped by its owner, its hold's
// origin unknown where originUnknown, and b held for a failed claim, the hold the issue's copy names
// (from admitted, or from no phase where originUnknown, as the step-run upgrade keeps the two
// alike). It migrates once and reads the copy (phase, held_from, hold_reason).
func stoppedTaskAtNoActCopy(t *testing.T, originUnknown bool, want [3]string) {
	t.Helper()
	const key = "LEGION-413"
	const generation = 1
	ctx := t.Context()
	st := openHeldUpgradePredecessor(t)
	pool, records := st.Pool(), record.NewStore()
	version := record.PlanVersion{Issue: key, Generation: generation, Version: 1, Source: record.PlanSourceOwner,
		ArtifactID: "two-task-plan", GivenBy: mustClaimToken(t, key, claim.RoleArchitect), GivenAt: time.Now().UTC()}
	tasks := []record.PlanTask{
		{Issue: key, Generation: generation, Task: "a", PlanVersion: 1, BlockText: "Implement task a.", State: record.TaskWaiting},
		{Issue: key, Generation: generation, Task: "b", PlanVersion: 1, BlockText: "Implement task b.", State: record.TaskWaiting},
	}
	steps := []record.PlanStep{
		{Issue: key, Generation: generation, Task: "a", Position: 1, Role: "implementer", Type: "implementation"},
		{Issue: key, Generation: generation, Task: "b", Position: 1, Role: "implementer", Type: "implementation"},
	}
	heldFrom := any("admitted")
	if originUnknown {
		heldFrom = nil
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutPlan(ctx, tx, version, tasks, steps); err != nil {
			return err
		}
		if _, err := seedIssueAt(ctx, tx, records, record.Issue{Key: key, Project: "LEGION", Tree: key, Title: "two tasks",
			Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Generation: generation,
			Status: "in_progress", HandedOver: true}, phase.Admitted); err != nil {
			return err
		}
		a, err := recordtest.TaskOf(ctx, tx, records, key, generation, "a")
		if err != nil {
			return err
		}
		if err := records.StopTask(ctx, tx, a, "the owner stopped task a"); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update plan_tasks set hold_origin_unknown=$3
			where issue=$1 and generation=$2 and task='a'`, key, generation, originUnknown); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update plan_tasks set state='held', hold_reason=''
			where issue=$1 and generation=$2 and task='b'`, key, generation); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `update issues set phase='held', held_from=$2, hold_reason=null where key=$1 and generation=$3`,
			key, heldFrom, generation)
		return err
	}); err != nil {
		t.Fatalf("load the predecessor's stopped and held tasks at no act: %v", err)
	}
	read := func(when string) ([3]string, string, string) {
		t.Helper()
		var copied [3]string
		var a, b string
		if err := pool.QueryRow(ctx, `select i.phase, coalesce(i.held_from, ''), coalesce(i.hold_reason, ''),
			(select state from plan_tasks where issue=i.key and generation=i.generation and task='a'),
			(select state from plan_tasks where issue=i.key and generation=i.generation and task='b')
			from issues i where i.key=$1`, key).Scan(&copied[0], &copied[1], &copied[2], &a, &b); err != nil {
			t.Fatalf("read %s %s: %v", key, when, err)
		}
		return copied, a, b
	}
	if copied, a, b := read("before the migration"); copied[0] != "held" || copied[1] != want[1] || copied[2] != "" || a != "stopped" || b != "held" {
		t.Fatalf("the predecessor holds %s as %v with task a %s and task b %s; want held from %q for b's failed claim, a stopped and b held",
			key, copied, a, b, want[1])
	}

	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	copied, a, b := read("after the migration")
	if a != "stopped" || b != "waiting" {
		t.Fatalf("after the migration task a is %s and task b %s; want a still stopped and b waiting at no act", a, b)
	}
	if rows := entryStartRows(t, pool, key); len(rows) != 0 {
		t.Fatalf("after the migration %s has %d ordinary queued starts; want none", key, len(rows))
	}
	if copied != want {
		t.Fatalf("after the migration %s stands %q, held from %q for %q; want %v, the standing record.TaskStanding gives task a",
			key, copied[0], copied[1], copied[2], want)
	}
}

func TestHeldReviewHandoffRecoveryThroughMigration(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		state string
	}{
		{name: "undecided"},
		{name: "approved", state: "approved"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			heldReviewHandoffRecovery(t, tc.state)
		})
	}
}

func heldReviewHandoffRecovery(t *testing.T, state string) {
	t.Helper()
	const key, repo, head = "LEGION-208", "acme/widgets", "0123456789abcdef0123456789abcdef01234567"
	const generation, place, entry = 1, 4, 7
	const role, task, work = claim.RoleReviewer, "default", "Review the recorded head and submit its verdict."
	const subject = key + "/default/4/reviewer/7"
	const session = "review-session"
	const reviewApp = "legion-reviewer[bot]"
	ctx := t.Context()
	st := openHeldUpgradePredecessor(t)
	pool, records := st.Pool(), record.NewStore()
	token := mustClaimToken(t, key, role)
	now := time.Now().UTC().Truncate(time.Microsecond)

	putOutboxIssue(t, pool, records, record.Issue{Key: key, Project: "LEGION", Tree: key, Title: "Review",
		Repo: repo, GitHubRepo: repo, DefaultBranch: "main", Phase: phase.Reviewing, Generation: generation,
		Status: "needs_review", DispatchStatus: "needs_review", Rank: "U", HandedOver: true})
	treeStore := outboxTreeStore(t, pool, key)
	holdSlot(t, pool, key)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: repo,
			Number: 42, Base: "main", Branch: claim.IssueBranch(key), HeadSHA: head, CheckedHead: head,
			Failing: []string{}, CheckRuns: []record.AttemptRun{{Name: "ci", ID: 1}},
			Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateClean, StateReadAt: now})
	}); err != nil {
		t.Fatalf("record the review's pull request: %v", err)
	}
	held := seedEntryRun(t, pool, key, role, record.RunEntry{Entry: entry, Task: work, Given: work, From: phase.Testing}, now)
	if held.Mark != record.RunOpen || held.Ref.Generation() != generation || held.Ref.Task().String() != task ||
		held.Ref.Position() != place || held.Claim != token || held.Entry.Entry != entry || !held.PullRequest.Names(repo, 42) {
		t.Fatalf("predecessor review run = %+v; want the open reviewer at default/4, entry 7, on pull request 42", held)
	}
	if err := st.PutClaim(ctx, supervise.Claim{Token: token, Project: "legion", Issue: key, Tree: key, TreeEpoch: 1,
		Role: role, Generation: 1, ServingGeneration: generation, State: supervise.StateFailed,
		Session: session, SessionFile: "/tmp/review-session.jsonl", GivenEntry: entry, ServedEntry: entry,
		Failure: "the launch budget ran out", FailureCause: supervise.CauseLaunchRefused,
		FailedAt: now, Budgets: supervise.Budgets{LaunchFailures: 3}}); err != nil {
		t.Fatalf("record the failed reviewer on its given entry: %v", err)
	}

	// The predecessor can take a technical handoff, hold the failed reviewer's run, then
	// record an approval while held.
	report := record.PhaseRow{Issue: key, Role: role, Claim: token, StepTask: task, StepPlace: place, CompletedAt: now,
		HandoffRecord: "review-1", HandoffVersion: 1, HandoffCommit: head,
		HandoffSession: session, HandoffReport: "Reviewed this head.", Summary: "reviewed"}
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), ReviewAppLogin: reviewApp}, quietLogger(), workflowtest.Core)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutPhase(ctx, tx, report); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update plan_tasks set state='held', hold_reason=''
			where (issue,generation,task)=($1,$2,$3)`, key, generation, task); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update issues set phase='held', held_from='reviewing', hold_reason=null
			where (key,generation)=($1,$2)`, key, generation); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into issue_holds(issue,held_at) values ($1,$2)`, key, now)
		return err
	}); err != nil {
		t.Fatalf("load the held reviewer's predecessor rows: %v", err)
	}
	if state == "approved" {
		approvalAt := time.Now().UTC()
		submitted := record.SubmittedReview{Request: strings.Repeat("a", 64), Issue: key, Repo: repo, Number: 42,
			Head: head, Event: record.ReviewApprove, Claim: token, Session: session, Entry: entry,
			ReviewID: 11, SubmittedAt: approvalAt, RecordedAt: approvalAt}
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			return records.PutSubmittedReview(ctx, tx, submitted)
		}); err != nil {
			t.Fatalf("record the reviewer's submission to GitHub: %v", err)
		}
		applyFact(t, pool, "github", "held-review-approved", intake.PullRequestReview{
			Repo: repo, Number: 42, ID: submitted.ReviewID, State: state, CommitID: head, HeadSHA: head,
			Author: reviewApp, Body: "Approved.", SubmittedAt: approvalAt, Submitted: &submitted,
		}, engine)
	}

	assertHandoff := func() {
		t.Helper()
		var commit, id, body, from, verdict, decisionHead string
		var version int
		var completedAt time.Time
		if err := pool.QueryRow(ctx, `select handoff_commit,handoff_record,handoff_version,handoff_report,handoff_session,completed_at,
			coalesce(decision->>'state',''),coalesce(decision->>'head','') from phases
			where (issue,step_task,step_place,role,claim)=($1,$2,$3,$4,$5)`,
			key, task, place, role, token).Scan(&commit, &id, &version, &body, &from, &completedAt, &verdict, &decisionHead); err != nil {
			t.Fatalf("read the saved technical review handoff: %v", err)
		}
		if commit != head || id != report.HandoffRecord || version != report.HandoffVersion || body != report.HandoffReport ||
			from != session || !completedAt.Equal(now) || verdict != state ||
			(state == "" && decisionHead != "" || state != "" && decisionHead != head) {
			t.Fatalf("review handoff = commit %q, record %q v%d, body %q, session %q, completed %v, decision %q on %q; want the original handoff and decision %q",
				commit, id, version, body, from, completedAt, verdict, decisionHead, state)
		}
	}
	var heldFrom, taskState string
	if err := pool.QueryRow(ctx, `select i.held_from,t.state
		from issues i join plan_tasks t on (t.issue,t.generation)=(i.key,i.generation)
		where (i.key,i.generation,t.task)=($1,$2,$3) and i.phase='held' and t.running_kind='step' and t.position=$4`,
		key, generation, task, place).Scan(&heldFrom, &taskState); err != nil || heldFrom != "reviewing" || taskState != "held" {
		t.Fatalf("predecessor hold = %q / %q (%v); want the current task held from reviewing", heldFrom, taskState, err)
	}
	if got := roleStartRows(t, pool, key, role); len(got) != 0 {
		t.Fatalf("predecessor held reviewer has %d queued starts; want none", len(got))
	}
	before, ok, err := st.ClaimOfProject(ctx, "legion", token)
	if err != nil || !ok || before.State != supervise.StateFailed || before.GivenEntry != entry ||
		before.ServedEntry != entry || before.Pending != nil {
		t.Fatalf("predecessor reviewer claim = %+v (found %t, error %v); want failed with entry 7 given and served, no pending delivery", before, ok, err)
	}
	assertHandoff()

	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate the held review: %v", err)
	}
	if issue := readIssue(t, pool, key); issue == nil || issue.Phase != phase.Reviewing || issue.Generation != generation {
		t.Fatalf("after migration, issue = %+v; want its hold cleared, still reviewing at generation 1", issue)
	}
	assertHandoff()
	if rows := roleStartRows(t, pool, key, role); len(rows) != 0 {
		t.Fatalf("migration queued %d starts before judging the held review; want bare debt only", len(rows))
	}
	var episode int64
	if err := pool.QueryRow(ctx, `select coalesce(min(l.episode),0)
		from core_live_obligations l join core_effects e on (e.core,e.subject,e.id)=(l.core,l.issue,l.episode)
		where l.core='workflow' and l.project='LEGION' and l.issue=$1 and l.generation=$2
			and l.kind='step' and l.subject=$3 and e.kind='owe_entry'
			and e.effect->'Workflow'->'Owe' @> jsonb_build_object('Claim',$4::text,'Task','default','Place',4,'Role','reviewer','Entry',7)`,
		key, generation, subject, token).Scan(&episode); err != nil || episode <= 0 {
		t.Fatalf("migration left no bare debt for the accepted review handoff (verdict %q, episode %d, error %v)", state, episode, err)
	}
	assertHeldUpgradeEpisode(t, pool, key, generation, subject, episode)

	w := coreRuntime(t, pool, engine)
	w.admission = admit.New(records, engine, 1, "LEGION", w.log)
	w.handlers = []intake.Handler{engine, w.admission}
	var queued entryStartRow
	for boot := int64(1); boot <= 2; boot++ {
		if err := w.booted(ctx, boot); err != nil {
			t.Fatalf("apply boot %d for the released review: %v", boot, err)
		}
		w.applyEntrySweep(pg.Worker(ctx, pg.ClassSupervise), time.Now())
		rows := roleStartRows(t, pool, key, role)
		if state == "approved" {
			var open bool
			if err := pool.QueryRow(ctx, `select exists (select 1 from core_live_obligations
				where core='workflow' and project='LEGION' and issue=$1 and generation=$2 and kind='step' and subject=$3)`,
				key, generation, subject).Scan(&open); err != nil || open {
				t.Fatalf("pass %d: live debt after deciding the review = %t (%v); want none", boot, open, err)
			}
			if issue := readIssue(t, pool, key); issue == nil || issue.Phase != phase.Accepting || len(rows) != 0 {
				t.Fatalf("pass %d: decided issue = %+v, reviewer starts = %d; want accepting without a reviewer start", boot, issue, len(rows))
			}
			continue
		}
		if len(rows) != 1 {
			t.Fatalf("pass %d queued %d starts for the held reviewer whose handoff had no verdict; want one for entry %d", boot, len(rows), entry)
		}
		start := rows[0].request
		gotClaim, err := start.ClaimOf("legion", key)
		if err != nil || gotClaim != token || start.Generation != generation || start.PlanTask != task ||
			start.Entry != entry || start.Phase != phase.Reviewing || start.Task == "" || !start.ResendEntry || start.ResumeTask ||
			start.OwedEffect != episode || start.ObligationGeneration != generation || start.Obligation == nil ||
			*start.Obligation != (record.ObligationRef{Kind: "step", Subject: subject, Episode: episode}) {
			t.Fatalf("pass %d queued %+v for %s (%v); want the original reviewer entry and episode %s/%d", boot, start, gotClaim, err, subject, episode)
		}
		if boot > 1 && (rows[0].row.ID != queued.row.ID || string(rows[0].row.Payload) != string(queued.row.Payload)) {
			t.Fatalf("pass %d replaced or changed the reviewer start: before %+v; after %+v", boot, queued, rows[0])
		}
		queued = rows[0]
		assertHandoff()
		if run := roleEntryRun(t, pool, key, role); run.Ref != held.Ref || run.Mark != record.RunOpen || run.Entry != held.Entry || run.Claim != token {
			t.Fatalf("pass %d changed the open review run: before %+v; after %+v", boot, held, run)
		}
	}
	if state == "approved" {
		return
	}

	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.Store = treeStore
	machine, release, _, err := sup.Create(ctx, before, "")
	if err != nil {
		t.Fatalf("restore the failed reviewer's claim for delivery: %v", err)
	}
	defer release()
	out := w.newOutbox(nil, sup, nil, nil, false)
	out.acts = outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
		return workspace.Workspace{Dir: t.TempDir(), Bookmark: claim.IssueBranch(key)}, nil
	}}
	if err := out.execute(ctx, queued.row); err != nil {
		t.Fatalf("deliver the reviewer's ordinary start: %v", err)
	}
	machine.Wait()
	got := machine.Claim()
	if launches := len(rt.CallsOf("Spawn")) + len(rt.CallsOf("Resume")); launches != 1 ||
		got.Pending == nil || got.Pending.Entry != entry || got.Pending.PlanTask != task {
		t.Fatalf("reviewer made %d launches and holds pending work %+v; want one launch carrying original entry %d of %s", launches, got.Pending, entry, task)
	}
	assertHandoff()
}

func heldUpgradeStartSnapshot(t *testing.T, pool *store.Pool, id int64) string {
	t.Helper()
	var snapshot string
	if err := pool.QueryRow(t.Context(), `select to_jsonb(o)::text from outbox o where id=$1`, id).Scan(&snapshot); err != nil {
		t.Fatalf("read start %d: %v", id, err)
	}
	return snapshot
}

func assertHeldUpgradeEpisode(t *testing.T, pool *store.Pool, key string, generation uint64, subject string, episode int64) {
	t.Helper()
	var projected, opened []int64
	if err := pool.QueryRow(t.Context(), `select
		(select array_agg(episode) from core_live_obligations
		 where core='workflow' and project='LEGION' and issue=$1 and generation=$2 and kind='step' and subject=$3),
		(select array_agg((e->'ID'->>'Episode')::bigint) from core_obligation_tables t,
		 jsonb_array_elements(t.state->'Table'->'Entries') e
		 where t.core='workflow' and t.project='LEGION' and e->'ID'->>'Kind'='step' and e->'ID'->>'Subject'=$3)`,
		key, int64(generation), subject).Scan(&projected, &opened); err != nil {
		t.Fatalf("read the open episode for %s: %v", subject, err)
	}
	want := []int64{episode}
	if !slices.Equal(projected, want) || !slices.Equal(opened, want) {
		t.Fatalf("%s has projected episodes %v and open episodes %v; want only episode %d in both", subject, projected, opened, episode)
	}
}

// This is the persisted full-text hold shape the earlier failed-claim writer left.
// The hosted upgrade test runs that writer; this test owns the migration's treatment of its rows.
func seedHeldEntryForUpgrade(t *testing.T, st *store.Store) record.Run {
	t.Helper()
	const key, task, role = "LEGION-208", "verify", claim.RoleTester
	const generation, entry = 2, 7
	const work = "Test the revised behavior."
	ctx, pool, records := t.Context(), st.Pool(), record.NewStore()
	token, err := claim.AgentToken("legion", key, "checks")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	version := record.PlanVersion{Issue: key, Generation: generation, Version: 1, Source: record.PlanSourceOwner,
		ArtifactID: "verify-plan", GivenBy: mustClaimToken(t, key, claim.RoleArchitect), GivenAt: now}
	tasks := []record.PlanTask{{Issue: key, Generation: generation, Task: task, PlanVersion: 1,
		BlockText: work, State: record.TaskWaiting}}
	steps := []record.PlanStep{
		{Issue: key, Generation: generation, Task: task, Position: 1, Role: "implementer", Type: "implementation"},
		{Issue: key, Generation: generation, Task: task, Position: 2, Role: string(role), Type: "testing", AgentKey: "checks", Agent: "checks"},
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutPlan(ctx, tx, version, tasks, steps); err != nil {
			return err
		}
		_, err := seedIssueAt(ctx, tx, records, record.Issue{Key: key, Project: "LEGION", Tree: key, Title: task,
			Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Generation: generation,
			Status: "in_progress", HandedOver: true}, phase.Testing)
		if err != nil {
			return err
		}
		runs, err := records.OpenRuns(ctx, tx, []string{key})
		if err != nil {
			return err
		}
		for _, run := range runs {
			if run.Role == role && run.Ref.Generation() == generation {
				_, err := restartRun(ctx, tx, records, run, token, record.RunEntry{Entry: entry, Task: work, Given: work, From: phase.Implementing}, now)
				if err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `update plan_tasks set state='held', hold_reason=''
					where issue=$1 and generation=$2 and task=$3`, key, generation, task); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `update issues set phase='held', held_from='testing', hold_reason=null
					where key=$1 and generation=$2`, key, generation); err != nil {
					return err
				}
				_, err = tx.Exec(ctx, `insert into issue_holds(issue,held_at) values ($1,$2)`, key, now)
				return err
			}
		}
		return errors.New("the seed has no open testing run")
	}); err != nil {
		t.Fatalf("load the predecessor's held testing step: %v", err)
	}
	failed := supervise.Claim{Token: token, Project: "legion", Issue: key, Tree: key, TreeEpoch: 1,
		Role: role, Generation: 1, ServingGeneration: generation, State: supervise.StateFailed,
		Failure: "the launch budget ran out", FailureCause: supervise.CauseLaunchRefused,
		FailedAt: now, Budgets: supervise.Budgets{LaunchFailures: 3}}
	if err := st.PutClaim(ctx, failed); err != nil {
		t.Fatalf("record the failed testing claim: %v", err)
	}
	var state, from, taskState, reason, kind string
	var place int
	if err := pool.QueryRow(ctx, `select i.phase, i.held_from, t.state, t.hold_reason, t.running_kind, t.position
		from issues i join plan_tasks t on t.issue=i.key and t.generation=i.generation
		where i.key=$1 and i.generation=$2 and t.task=$3`, key, generation, task).
		Scan(&state, &from, &taskState, &reason, &kind, &place); err != nil {
		t.Fatalf("read the predecessor's held issue and task: %v", err)
	}
	if state != "held" || from != "testing" || taskState != "held" || reason != "" || kind != "step" || place != 2 {
		t.Fatalf("predecessor issue %s from %s, task %s with reason %q at %s %d; want a failed-claim hold from testing at step 2",
			state, from, taskState, reason, kind, place)
	}
	held := roleEntryRun(t, pool, key, role)
	if held.Mark != record.RunOpen || held.Ref.Generation() != generation || held.Ref.Task().String() != task ||
		held.Ref.Kind() != record.PlaceStep || held.Ref.Position() != 2 || held.Entry.Entry != entry ||
		held.Claim != token || held.Entry.Task != work {
		t.Fatalf("the predecessor holds run %+v; want task %s's open step 2 at generation %d, entry %d, claim %s",
			held, task, generation, entry, token)
	}
	if rows := entryStartRows(t, pool, key); len(rows) != 0 {
		t.Fatalf("the held claim %s starts with %d ordinary queued starts; want none", token, len(rows))
	}
	return held
}

// Load an ordinary saved owe_entry and its table, projection and points, without a start row.
func seedHeldUpgradeDebt(t *testing.T, pool *store.Pool, run record.Run, subject string, episode int64) {
	t.Helper()
	key, generation, task := run.Ref.Issue(), int64(run.Ref.Generation()), run.Ref.Task().String()
	at := run.StartedAt.UnixMilli()
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into core_obligation_tables(core,project,now,state)
			select 'workflow','LEGION',$3,jsonb_build_object('Issues',null,'Table',jsonb_build_object(
				'Entries',jsonb_build_array(jsonb_build_object('ID',ref,'Created',$3::bigint,'WorkPoint',$3+120000,
					'AlertPoint',$3+2000000,'OutagePoint',$3+2010000,'Deadline',$3+2020000)),
				'Highest',jsonb_build_array(ref),'LastEffect',3))
			from (select jsonb_build_object('Kind','step','Subject',$1::text,'Episode',$2::bigint) as ref) id`,
			subject, episode, at); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into core_subjects(core,subject,now,minted) values ('workflow',$1,$2,$3)`,
			key, at, episode+1); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into core_effects(core,subject,id,kind,effect)
			values ('workflow',$1,$2,'owe_entry',jsonb_build_object('Part','workflow','Issue',$1::text,
				'Workflow',jsonb_build_object('ID',$2::bigint,'Kind','owe_entry','Owe',jsonb_build_object(
					'Task',$3::text,'Claim',$4::text,'Place',2,'Role','tester','Phase','testing','Entry',7))))`,
			key, episode, task, run.Claim); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into core_live_obligations(core,project,issue,generation,kind,subject,episode)
			values ('workflow','LEGION',$1,$2,'step',$3,$4)`, key, generation, subject, episode); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into outbox(kind,issue,payload,attempts,next_at,last_error)
			select 'core_point',$1,jsonb_build_object('core','workflow','project','LEGION','id',p.id,
				'due',$4::bigint+p.delay,'point',p.name,
				'obligation',jsonb_build_object('kind','step','subject',$2::text,'episode',$3::bigint)),
				0,to_timestamp(($4+p.delay)/1000.0),''
			from (values (1,120000,'work'),(2,2000000,'alert'),(3,2010000,'outage')) p(id,delay,name)`,
			key, subject, episode, at)
		return err
	}); err != nil {
		t.Fatalf("load the predecessor's open step obligation %s/%d: %v", subject, episode, err)
	}
}

func TestUpgradeRetiresTheStoppedTaskWithoutStoppingItsWorker(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, dsn := storeBefore(t, migrationsFrom(t, "no_mid_phase_child_stop.up.sql")...)
	cfg := workflowConfigOn(t, workflowNATS(t), liveTreeBoard)
	cfg.PostgresDSN = dsn
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	root, child := cfg.Project+"-310", cfg.Project+"-311"
	token, err := claim.NewToken(project, root, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	const session, bootToken = "ses-upgrade-implementer", "upgrade-implementer-boot"
	rt := fake.NewRuntime()
	loc, err := rt.Spawn(ctx, runtime.SpawnSpec{Claim: token, Role: claim.RoleImplementer, Generation: 1})
	if err != nil {
		t.Fatal(err)
	}
	calls := len(rt.Calls())
	at := time.Now().UTC().Add(-time.Minute)
	wait := record.ChildrenWait{Start: phase.Implementing, Task: "Finish the parent change.", Reason: "a child is still open",
		Since: at, Children: []string{child}}
	seedWorkflowTreeIn(t, st, project, record.Issue{Key: root, Tree: root, Project: cfg.Project, Title: "Parent",
		Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main", Phase: phase.AwaitingChildren,
		Generation: 1, Status: "in_progress", Rank: "U", HandedOver: true, LastDispatchSeq: 1,
		ChildrenWait: &wait, ChildrenWaitedAt: &at},
		supervise.Claim{Token: token, Project: project, Issue: root, Tree: root, Role: claim.RoleImplementer,
			Generation: 1, State: supervise.StateWorking, Session: session, SessionFile: filepath.Join(cfg.StateDir, "implementer.jsonl"),
			Locator: &loc, PluginContract: api.DaemonAPIVersion(), BootTokenHash: supervise.HashBootToken(bootToken),
			ServingGeneration: 1, GivenEntry: 1, LastTurnStart: at,
			Pending: &supervise.Delivery{ID: "stopped-delivery", Task: "Work before the wait.", Phase: phase.Implementing,
				PlanTask: "default", Generation: 1, Entry: 1, QueuedAt: at, DeliveredAt: at, ConfirmedAt: at}})
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := recordtest.SeedEntry(ctx, tx, record.NewStore(), root, claim.RoleImplementer,
			record.RunEntry{Entry: 1, Task: "Work before the wait."}, at)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	setChild := func(status string, seq int64) {
		t.Helper()
		if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			return record.NewStore().PutDispatchIssue(ctx, tx, record.DispatchReading{Key: child, Project: cfg.Project, Seq: seq,
				Status: record.Carry(status), Parent: record.Carry(root)})
		}); err != nil {
			t.Fatal(err)
		}
	}
	setChild("in_progress", 1)
	if _, err := st.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ('supervise', $1, '{"op":"retire_task","role":"implementer","phase":"implementing","entry":1,"generation":1}', 0, now(), '')`, root); err != nil {
		t.Fatal(err)
	}
	recordOutboxWrites(t, st.Pool())
	writePrompt(t, cfg, token)
	hostWorkspace(t, cfg.StateDir, "acme/widgets", root)
	b := &built{}
	o := fakeRuntime(rt, b)
	o.workflowTokens = &workflowTokenRecorder{}
	ticks := make(chan time.Time, 1)
	o.controllerTicks = ticks
	startDaemon(t, cfg, o)

	readClaim := func() supervise.Claim {
		t.Helper()
		c, found, err := st.ReadClaim(ctx, token)
		if err != nil || !found {
			t.Fatalf("read %s: found=%t, err=%v", token, found, err)
		}
		return c
	}
	if c := readClaim(); c.State != supervise.StateWorking || c.Session != session || !reflect.DeepEqual(c.Locator, &loc) || c.Pending != nil {
		t.Fatalf("after boot: %s on %q, locator=%+v, delivery=%+v; want working on %s at %s with the stopped delivery gone",
			c.State, c.Session, c.Locator, c.Pending, session, loc.Incarnation)
	}
	bootScans := rt.CallsOf("ReconcileOrphans")
	if len(bootScans) == 0 || !slices.ContainsFunc(bootScans[0].Known, func(k runtime.Known) bool {
		return k.Claim == token && reflect.DeepEqual(k.Locator, &loc)
	}) {
		t.Fatalf("the boot's orphan scan does not keep the worker at %s: %+v", loc.Incarnation, bootScans)
	}
	wantProcessKept := func() {
		t.Helper()
		for _, call := range rt.Calls()[calls:] {
			switch {
			case (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == token,
				call.Method == "Suspend" && call.Locator.Claim == token,
				call.Method == "Release" && call.Released.Claim == token:
				t.Fatalf("the upgrade or its return replaced the worker: %+v", call)
			}
		}
	}
	wantProcessKept()

	b.mu.Lock()
	address := b.address
	b.mu.Unlock()
	sh := dialShim(t, address, bootToken)
	sh.inTurn.Store(true)
	prompts := make(chan shimwire.Prompt, 8)
	sh.serve(func() {
		for {
			line, err := sh.lines.ReadBytes('\n')
			if err != nil {
				return
			}
			frame, err := shimwire.Decode(line)
			if err != nil {
				t.Error(err)
				return
			}
			switch f := frame.(type) {
			case shimwire.NegotiateProtocol:
				_ = sh.writer.WriteFrame(shimwire.Response{ID: f.ID, Command: shimwire.TypeNegotiateProtocol, Success: true})
			case shimwire.GetState:
				streaming := sh.inTurn.Load()
				data, _ := json.Marshal(shimwire.StateData{IsStreaming: &streaming})
				_ = sh.writer.WriteFrame(shimwire.Response{ID: f.ID, Command: shimwire.TypeGetState, Success: true, Data: data})
			case shimwire.Prompt:
				_ = sh.writer.WriteFrame(shimwire.Response{ID: f.ID, Command: shimwire.TypePrompt, Success: true})
				select {
				case prompts <- f:
				case <-sh.stopping:
					return
				}
			}
		}
	})
	sh.send(shimwire.AgentEnd{})
	testwait.Eventually(t, "the re-adopted worker to finish its old turn", func() bool {
		return readClaim().State == supervise.StateIdle
	})
	parent := recordOf(t, st.Pool(), record.NewStore(), root)
	if parent.Phase != phase.AwaitingChildren || parent.ChildrenWait == nil || len(prompts) != 0 {
		t.Fatalf("the old turn changed the saved wait or prompted the worker: parent=%+v, prompts=%d", parent, len(prompts))
	}
	setChild("done", 2)
	ticks <- time.Now()
	var prompt shimwire.Prompt
	testwait.Eventually(t, "the saved start to prompt the same connection", func() bool {
		select {
		case prompt = <-prompts:
			return true
		default:
			return false
		}
	})
	testwait.Eventually(t, "the saved start's acknowledgement to be recorded", func() bool {
		p := readClaim().Pending
		return p != nil && p.ID == prompt.DeliveryID && !p.DeliveredAt.IsZero()
	})
	var starts int
	var row int64
	if err := st.Pool().QueryRow(ctx, `select count(*), coalesce(min(id), 0) from outbox_written where issue = $1
		and kind = 'supervise' and payload->>'op' = 'start' and payload->>'role' = 'implementer'`, root).Scan(&starts, &row); err != nil {
		t.Fatal(err)
	}
	if starts != 1 || prompt.DeliveryID != fmt.Sprintf("%s%d", outboxDeliveryPrefix, row) || len(prompts) != 0 {
		t.Fatalf("after the child closed: starts=%d, prompt=%s, extra prompts=%d; want only start %d", starts, prompt.DeliveryID, len(prompts), row)
	}
	if c := readClaim(); c.Session != session || c.Generation != 1 || !reflect.DeepEqual(c.Locator, &loc) {
		t.Fatalf("the return did not keep the original worker in %s: %+v", session, c)
	}
	wantProcessKept()
}

func TestLegacyChildWaitDeathStartsNoWorkerUntilTheChildCloses(t *testing.T) {
	t.Parallel()
	const session = "ses-implementer-stopped"
	r := newLeftRig(t)
	r.implementingRecord()
	token := r.launch(leftRoot, leftRoot, claim.RoleImplementer)
	r.bringUp(token, session)
	r.runStarts(leftRoot, claim.RoleImplementer)
	delivered := r.machine(token).Claim().Pending
	if delivered == nil || delivered.Phase != phase.Implementing {
		t.Fatalf("the implementer holds %+v after its start ran, want its implementing task", delivered)
	}
	r.must(token, supervise.StreamTurnStart{Claim: token, DeliveryID: delivered.ID})
	if got := r.machine(token).Claim(); got.State != supervise.StateWorking || got.Pending == nil || got.Pending.ID != delivered.ID {
		t.Fatalf("the implementer is %s holding %+v, want it working on %s", got.State, got.Pending, delivered.ID)
	}

	putLegacyChildWait(t, r)

	calls, sent := len(r.rt.Calls()), len(r.conns[token].Prompts())
	machine := r.machine(token)
	gone := machine.Handle(r.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *machine.Claim().Locator, Kind: runtime.Gone, At: time.Now()}})
	machine.Wait()
	r.settle()
	got := r.machine(token).Claim()
	if launches := launchesSince(r.rt, token, calls); len(launches) != 0 || got.State != supervise.StateSuspended ||
		got.SuspendedBy != supervise.SuspendedByDaemon || got.Session != session {
		t.Fatalf("the earlier release's process of %s was reported gone while %s waits on its open child %s: the claim is %s (suspended by %q) on session %q after %d launches (report answered %v); want it suspended for the daemon on %s with no launch",
			token, leftRoot, leftChild, got.State, got.SuspendedBy, got.Session, len(launches), gone, session)
	}
	if gone != nil {
		t.Fatalf("the report of the dead process answered %v", gone)
	}
	if got.Pending != nil {
		t.Fatalf("the suspended worker still holds %s of %s, want the stopped phase's task gone with the suspension", got.Pending.ID, got.Pending.Phase)
	}

	legacyChildMirror(t, r, "done", 2)
	r.admitPass()
	if parent := r.issue(leftRoot); parent.ChildrenWait != nil {
		t.Fatalf("%s still waits %+v after its child closed", leftRoot, parent.ChildrenWait)
	}
	r.runStarts(leftRoot, claim.RoleImplementer)
	if launches := launchesSince(r.rt, token, calls); len(launches) != 1 {
		t.Fatalf("the return launched %s %d times, want once", token, len(launches))
	}
	r.bringUp(token, session)
	r.settle()
	prompts := r.conns[token].Prompts()[sent:]
	want := fmt.Sprintf("%s%d", outboxDeliveryPrefix, r.ran[leftRoot+"/"+string(claim.RoleImplementer)])
	if len(prompts) != 1 || prompts[0].DeliveryID != want {
		t.Fatalf("after the return %s was sent %+v, want the return's start %s once", token, prompts, want)
	}
}

func TestLegacyChildWaitDoesNotRefreshAWorkerWithNoTask(t *testing.T) {
	t.Parallel()
	const session = "ses-legacy-idle"
	r := newLeftRig(t)
	r.implementingRecord()
	token := r.launch(leftRoot, leftRoot, claim.RoleImplementer)
	r.bringUp(token, session)
	machine := r.machine(token)
	if c := machine.Claim(); c.Pending != nil || c.PluginContract == r.sup.deps.PluginContract {
		t.Fatalf("need a stale worker with no task, got pending=%+v plugin=%d", c.Pending, c.PluginContract)
	}
	putLegacyChildWait(t, r)

	calls := len(r.rt.Calls())
	r.must(token, supervise.StalePlugin{Claim: token, Trigger: "sweep"})
	if c := machine.Claim(); c.State != supervise.StateSuspended || c.SuspendedBy != supervise.SuspendedByDaemon ||
		c.Session != session || c.Pending != nil || c.Locator != nil || len(launchesSince(r.rt, token, calls)) != 0 {
		t.Fatalf("refresh left the waiting role %s by %q on session %q, with task %v and process %v; want daemon suspension with the session and no launch",
			c.State, c.SuspendedBy, c.Session, c.Pending, c.Locator)
	}
	if c, found, err := r.st.ReadClaim(r.ctx, token); err != nil || !found || c.State != supervise.StateSuspended ||
		c.SuspendedBy != supervise.SuspendedByDaemon || c.Session != session || c.Pending != nil {
		t.Fatalf("stored claim after refresh = %+v (found %t, error %v), want the suspended claim without a task", c, found, err)
	}
}

func TestAWorkerWhoseStepStillStandsRelaunchesAfterDeath(t *testing.T) {
	t.Parallel()
	const session = "ses-active-implementer"
	r := newLeftRig(t)
	r.implementingRecord()
	token := r.launch(leftRoot, leftRoot, claim.RoleImplementer)
	r.bringUp(token, session)
	r.runStarts(leftRoot, claim.RoleImplementer)
	machine := r.machine(token)
	task := machine.Claim().Pending
	if task == nil || task.Phase != phase.Implementing {
		t.Fatalf("implementer has %+v, want its implementing delivery", task)
	}
	r.must(token, supervise.StreamTurnStart{Claim: token, DeliveryID: task.ID})

	calls := len(r.rt.Calls())
	r.must(token, supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *machine.Claim().Locator, Kind: runtime.Gone, At: time.Now()}})
	if launched := launchesSince(r.rt, token, calls); len(launched) != 1 || launched[0].Method != "Resume" ||
		launched[0].Spec.ResumeSessionFile != leftSessionFile(session) {
		t.Fatalf("the active implementer launched %+v, want one resume of %s", launched, session)
	}
	if got := machine.Claim().Pending; got == nil || got.ID != task.ID {
		t.Fatalf("the active implementer holds %+v, want its original delivery %s", got, task.ID)
	}
}

func putLegacyChildWait(t *testing.T, r *leftRig) {
	t.Helper()
	legacyChildMirror(t, r, "in_progress", 1)
	waited := time.Now().UTC().Add(-time.Minute)
	r.put(record.Issue{Key: leftRoot, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: leftRoot, Title: "root", Phase: phase.AwaitingChildren, Generation: 1, Status: "in_progress", Rank: "U", HandedOver: true,
		LastDispatchSeq: 5, ChildrenWaitedAt: &waited, ChildrenWait: &record.ChildrenWait{Start: phase.Implementing, Task: leftTask,
			Reason: "The implementing start waits for an open child.", Since: waited, Children: []string{leftChild}}})
}

func legacyChildMirror(t *testing.T, r *leftRig, status string, seq int64) {
	t.Helper()
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: leftChild, Project: "LEGION", Seq: seq,
			Status: record.Carry(status), Parent: record.Carry(leftRoot)})
	}); err != nil {
		t.Fatalf("write Dispatch's %s of %s at %d: %v", status, leftChild, seq, err)
	}
}

// An earlier release held a task before any entry reached its step: held from that step's phase
// for a failed claim, with no run at its place, no phases row and no start saved. The migration
// holds the step's fresh start for its agent, and after the boot, with the obligation points that
// fell due by then delivered as the outbox's first sweep delivers them, the step starts once: the
// start a retry of a step no run entered owes (core/workflow's retryJudge, enterFresh). A task held
// at its first step and one held at a later step are each read.
func TestUnenteredHeldStepStartsOnceAfterTheMigration(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		place int
		at    phase.Phase
		role  claim.Role
	}{
		{name: "first_step", place: 1, at: phase.Implementing, role: claim.RoleImplementer},
		{name: "later_step", place: 2, at: phase.Testing, role: claim.RoleTester},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			unenteredHeldStep(t, tc.place, tc.at, tc.role)
		})
	}
}

// unenteredHeldStep seeds the earlier writer's row: an issue of one task, its owner's steps
// implementer then tester, the task held at place with no run, no phases row and no start saved, the
// issue held from at, its status the one at shows. It migrates, boots, delivers each obligation
// point due by then, and reads the starts queued.
func unenteredHeldStep(t *testing.T, place int, at phase.Phase, role claim.Role) {
	t.Helper()
	const key, task = "LEGION-414", "default"
	const generation = 1
	ctx := t.Context()
	st := openHeldUpgradePredecessor(t)
	pool, records := st.Pool(), record.NewStore()
	version := record.PlanVersion{Issue: key, Generation: generation, Version: 1, Source: record.PlanSourceOwner,
		ArtifactID: "one-task-plan", GivenBy: mustClaimToken(t, key, claim.RoleArchitect), GivenAt: time.Now().UTC()}
	tasks := []record.PlanTask{{Issue: key, Generation: generation, Task: task, PlanVersion: 1, BlockText: "Make the change.",
		State: record.TaskWaiting}}
	steps := []record.PlanStep{
		{Issue: key, Generation: generation, Task: task, Position: 1, Role: "implementer", Type: "implementation"},
		{Issue: key, Generation: generation, Task: task, Position: 2, Role: "tester", Type: "testing"},
	}
	status := workflow.PhaseStatus(at)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutPlan(ctx, tx, version, tasks, steps); err != nil {
			return err
		}
		if _, err := seedIssueAt(ctx, tx, records, record.Issue{Key: key, Project: "LEGION", Tree: key, Title: "one task",
			Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Generation: generation,
			Status: status, DispatchStatus: status, HandedOver: true}, phase.Admitted); err != nil {
			return err
		}
		id, err := recordtest.TaskOf(ctx, tx, records, key, generation, task)
		if err != nil {
			return err
		}
		if err := records.MoveTask(ctx, tx, id, record.TaskPlace{Kind: record.PlaceStep, Position: place}, record.TaskRunning); err != nil {
			return err
		}
		if _, err := records.AssignTaskBranch(ctx, tx, id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update plan_tasks set state='held', hold_reason=''
			where issue=$1 and generation=$2 and task=$3`, key, generation, task); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update issues set phase='held', held_from=$2, hold_reason=null where key=$1 and generation=$3`,
			key, string(at), generation); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `insert into issue_holds(issue,held_at) values ($1,now() - interval '1 hour')`, key)
		return err
	}); err != nil {
		t.Fatalf("load the predecessor's step held before any entry: %v", err)
	}
	var state, kind string
	var position, runs, rows int
	if err := pool.QueryRow(ctx, `select t.state, t.running_kind, t.position,
		(select count(*) from step_starts s where s.issue=t.issue), (select count(*) from phases p where p.issue=t.issue)
		from plan_tasks t where t.issue=$1 and t.generation=$2 and t.task=$3`, key, generation, task).
		Scan(&state, &kind, &position, &runs, &rows); err != nil {
		t.Fatalf("read the predecessor's held task: %v", err)
	}
	if state != "held" || kind != "step" || position != place || runs != 0 || rows != 0 {
		t.Fatalf("the predecessor's task is %s at %s %d with %d runs and %d phases rows; want held at step %d with none",
			state, kind, position, runs, rows, place)
	}

	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if starts := entryStartRows(t, pool, key); len(starts) != 0 {
		t.Fatalf("the migration queued %d starts for %s; want the step's start held for its agent", len(starts), key)
	}
	w := coreRuntime(t, pool, entryEngine(t))
	if err := w.booted(ctx, 1); err != nil {
		t.Fatalf("apply the boot: %v", err)
	}
	points, err := pool.Query(ctx, `select payload from outbox where kind='core_point' and issue=$1 and next_at <= now() order by id`, key)
	if err != nil {
		t.Fatalf("read the points due of %s: %v", key, err)
	}
	var due []record.CorePoint
	for points.Next() {
		var payload []byte
		var p record.CorePoint
		if err := points.Scan(&payload); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(payload, &p); err != nil {
			t.Fatalf("decode a point of %s: %v", key, err)
		}
		due = append(due, p)
	}
	points.Close()
	if err := points.Err(); err != nil {
		t.Fatal(err)
	}
	for _, p := range due {
		if err := w.deliverCorePoint(ctx, key, p); err != nil {
			t.Fatalf("deliver the %s point %d of %s: %v", p.Point, p.ID, key, err)
		}
	}
	starts := entryStartRows(t, pool, key)
	if len(starts) != 1 {
		t.Fatalf("after the migration, the boot and the %d points due by then, %s has %d ordinary queued starts; want one start of the %s's step %d",
			len(due), key, len(starts), role, place)
	}
	if start := starts[0].request; start.Role != role || start.PlanTask != task || start.Phase != at || start.Entry < 1 {
		t.Fatalf("the queued start is %+v; want the %s's fresh start of step %d of task %s at an entry of its own", start, role, place, task)
	}
}

// An earlier release held an issue for its plan's unrecorded needs (record.HoldPlanSinks): its plan
// of two tasks that no task needs, task a at its implementer's step 1 on a run at entry 1 under the
// implementer's failed claim, task b waiting at no act, and the issue's copy held from implementing
// for that reason. The table keeps a task's hold reason to the three this migration releases
// (plan_tasks_hold_reason_check), so that hold is the issue's alone. It is no obsolete hold: the
// migration keeps it and the issue's copy, which the workflow core keeps from then on
// (corerun/workflowcore's load), and writes no start, no obligation and no point for the issue.
//
//   - plan_sinks: task a runs beneath the hold on its open run. The migration changes nothing.
//   - task_held_under_plan_sinks: task a is held for the failed claim beneath the hold on its open
//     run, as a release before the hold of a plan's needs left it and the release that took that
//     hold kept it. The migration releases task a to running. The version that records the needs
//     ends the hold and starts nothing, since a's run stays open: its entry stands under the failed
//     claim, this release's ordinary failed claim, and the operator's retry (`legion claims retry`,
//     intake.RestartPhase) resends that entry once.
//   - task_held_with_its_run_ended_under_plan_sinks and task_escalated_under_plan_sinks: task a is
//     held for the failed claim, or for an escalation, beneath the hold with its run ended. The
//     migration releases task a, and the version that ends the hold starts a's step once
//     (workflow's endSinksHold), where it stands with no open run.
//   - failed_claim, the control: the same plan, run and claim with the issue's copy and task a held
//     for the failed claim (reason ""), as that release's hold of a failed claim wrote both: the
//     migration releases task a and queues the one start of its entry.
//
// Before, the migration took no issue held for its plan's unrecorded needs, so task a stayed held
// beneath it; no version releases a task (record.Store.PutPlan writes no task's state), the
// version's starts pass over a held task, and the store refuses every start of one, so task a
// waited for ever. The version records b's need of a and gives b a tester, since the workflow
// refuses a task no step attests whose needs a version changes; a keeps its text and steps.
func TestAPlanSinksHoldIsKeptThroughTheMigration(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		reason   record.HoldReason
		taskHold string
		taskHeld bool
		ended    bool
	}{
		{name: "plan_sinks", reason: record.HoldPlanSinks},
		{name: "task_held_under_plan_sinks", reason: record.HoldPlanSinks, taskHeld: true},
		{name: "task_held_with_its_run_ended_under_plan_sinks", reason: record.HoldPlanSinks, taskHeld: true, ended: true},
		{name: "task_escalated_under_plan_sinks", reason: record.HoldPlanSinks, taskHold: "escalated", taskHeld: true, ended: true},
		{name: "failed_claim", reason: "", taskHeld: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			planSinksHoldThroughMigration(t, tc.reason, tc.taskHold, tc.taskHeld, tc.ended)
		})
	}
}

// planSinksHoldThroughMigration seeds the plan of two sinks with the issue's copy held for reason,
// task a held for taskHold where taskHeld says so, and a's run ended where ended says so, migrates
// once and reads the rows before any daemon boots. Where the issue keeps its hold and task a was
// held, it then registers the version that records the plan's needs and reads the starts it makes,
// and the operator's retry where a's run stays open.
func planSinksHoldThroughMigration(t *testing.T, reason record.HoldReason, taskHold string, taskHeld, ended bool) {
	t.Helper()
	const key, task, role = "LEGION-415", "a", claim.RoleImplementer
	const generation, place, entry = 1, 1, 1
	const artifact, work, workB = "two-sinks-plan", "Implement task a.", "Implement task b."
	ctx := t.Context()
	st := openHeldUpgradePredecessor(t)
	pool, records := st.Pool(), record.NewStore()
	token, owner := mustClaimToken(t, key, role), mustClaimToken(t, key, claim.RoleArchitect)
	now := time.Now().UTC()
	version := record.PlanVersion{Issue: key, Generation: generation, Version: 1, Source: record.PlanSourceOwner,
		ArtifactID: artifact, GivenBy: owner, GivenAt: now}
	tasks := []record.PlanTask{
		{Issue: key, Generation: generation, Task: task, PlanVersion: 1, BlockText: work, State: record.TaskRunning,
			Place: record.TaskPlace{Kind: record.PlaceStep, Position: place}},
		{Issue: key, Generation: generation, Task: "b", PlanVersion: 1, BlockText: workB, State: record.TaskWaiting},
	}
	steps := []record.PlanStep{
		{Issue: key, Generation: generation, Task: task, Position: place, Role: string(role), Type: "implementation"},
		{Issue: key, Generation: generation, Task: task, Position: 2, Role: "tester", Type: "testing"},
		{Issue: key, Generation: generation, Task: "b", Position: 1, Role: string(role), Type: "implementation"},
	}
	wantTask, wantMark := "running", record.RunOpen
	if taskHeld {
		wantTask = "held"
	}
	if ended {
		wantMark = record.RunEnded
	}
	status := workflow.PhaseStatus(phase.Implementing)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, records, record.Issue{Key: key, Project: "LEGION", Tree: key, Title: "two sinks",
			Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Generation: generation,
			Status: status, DispatchStatus: status, HandedOver: true}, phase.Admitted); err != nil {
			return err
		}
		if err := seedRunningPlan(ctx, tx, records, version, tasks, steps,
			map[string]record.RunEntry{task: {Entry: entry, Task: work, Given: work, From: phase.Admitted}},
			map[string]claim.Token{task: token}); err != nil {
			return err
		}
		if ended {
			runs, err := records.OpenRuns(ctx, tx, []string{key})
			if err != nil {
				return err
			}
			for _, run := range runs {
				if run.Ref.Task().String() != task {
					continue
				}
				if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
					return err
				}
			}
		}
		if _, err := tx.Exec(ctx, `update plan_tasks set state=$4, hold_reason=$5
			where issue=$1 and generation=$2 and task=$3`, key, generation, task, wantTask, taskHold); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update issues set phase='held', held_from='implementing', hold_reason=nullif($3, '')
			where key=$1 and generation=$2`, key, generation, string(reason)); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into issue_holds(issue,held_at) values ($1,$2)`, key, now)
		return err
	}); err != nil {
		t.Fatalf("load the predecessor's held plan of two sinks: %v", err)
	}
	failed := supervise.Claim{Token: token, Project: "legion", Issue: key, Tree: key, TreeEpoch: 1,
		Role: role, Generation: 1, ServingGeneration: generation, GivenEntry: entry, ServedEntry: entry,
		State: supervise.StateFailed, Failure: "the launch budget ran out", FailureCause: supervise.CauseLaunchRefused,
		FailedAt: now, Budgets: supervise.Budgets{LaunchFailures: 3}}
	if err := st.PutClaim(ctx, failed); err != nil {
		t.Fatalf("record the failed implementing claim: %v", err)
	}

	read := func() (issuePhase, from, hold, a, aHold, b string, obligations, points, holds int) {
		t.Helper()
		if err := pool.QueryRow(ctx, `select i.phase, coalesce(i.held_from, ''), coalesce(i.hold_reason, ''),
			(select state from plan_tasks where issue=i.key and generation=i.generation and task=$2),
			(select hold_reason from plan_tasks where issue=i.key and generation=i.generation and task=$2),
			(select state from plan_tasks where issue=i.key and generation=i.generation and task='b'),
			(select count(*) from core_live_obligations where core='workflow' and issue=i.key),
			(select count(*) from outbox where kind='core_point' and issue=i.key),
			(select count(*) from issue_holds where issue=i.key)
			from issues i where i.key=$1`, key, task).
			Scan(&issuePhase, &from, &hold, &a, &aHold, &b, &obligations, &points, &holds); err != nil {
			t.Fatalf("read %s, its tasks, obligations and points: %v", key, err)
		}
		return
	}
	issuePhase, from, hold, a, aHold, b, obligations, points, holds := read()
	if issuePhase != "held" || from != "implementing" || hold != string(reason) || a != wantTask || aHold != taskHold ||
		b != "waiting" || obligations != 0 || points != 0 || holds != 1 {
		t.Fatalf("predecessor issue %s from %s for %q, task a %s for %q, task b %s, %d obligations, %d points, %d hold rows; want held from implementing for %q, task a %s for %q, task b waiting, none and one",
			issuePhase, from, hold, a, aHold, b, obligations, points, holds, reason, wantTask, taskHold)
	}
	held := roleEntryRun(t, pool, key, role)
	if held.Mark != wantMark || held.Ref.Generation() != generation || held.Ref.Task().String() != task ||
		held.Ref.Kind() != record.PlaceStep || held.Ref.Position() != place || held.Entry.Entry != entry ||
		held.Claim != token || held.Entry.Task != work {
		t.Fatalf("the predecessor holds run %+v; want task %s's %s step %d at generation %d, entry %d, claim %s",
			held, task, wantMark, place, generation, entry, token)
	}
	if starts := entryStartRows(t, pool, key); len(starts) != 0 {
		t.Fatalf("the predecessor queued %d starts for %s; want none", len(starts), key)
	}

	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	issuePhase, from, hold, a, aHold, b, obligations, points, holds = read()
	starts := entryStartRows(t, pool, key)
	if reason == record.HoldPlanSinks {
		if len(starts) != 0 || obligations != 0 || points != 0 {
			t.Fatalf("after the migration, %s has %d starts, %d obligations and %d points; want none: a hold for the plan's unrecorded needs is no obsolete hold",
				key, len(starts), obligations, points)
		}
		if issuePhase != "held" || from != "implementing" || hold != string(record.HoldPlanSinks) || a != "running" || aHold != "" ||
			b != "waiting" || holds != 1 {
			t.Fatalf("after the migration, issue %s from %s for %q with %d hold rows, task a %s for %q, task b %s; want the hold for the plan's unrecorded needs kept from implementing, task a released to running and b waiting",
				issuePhase, from, hold, holds, a, aHold, b)
		}
		if run := roleEntryRun(t, pool, key, role); run.Ref != held.Ref || run.Mark != held.Mark || run.Claim != held.Claim ||
			run.Entry != held.Entry || run.Branch != held.Branch {
			t.Fatalf("after the migration, the implementer's run is %+v; want the run %+v as it was", run, held)
		}
		if !taskHeld {
			return
		}
		planSinksVersionAfterMigration(t, pool, key, task, role, token, entry, ended)
		return
	}
	if issuePhase != "implementing" || a != "running" || b != "waiting" {
		t.Fatalf("after the migration, issue %s, task a %s, task b %s; want implementing, task a running and b waiting", issuePhase, a, b)
	}
	if len(starts) != 1 {
		t.Fatalf("after the migration, %s has %d ordinary queued starts; want one for task %s, role %s, entry %d, claim %s",
			key, len(starts), task, role, entry, token)
	}
	start := starts[0].request
	slot, _, err := claim.ResolveSlot("legion", key, start.Role, start.Claim)
	if err != nil {
		t.Fatalf("resolve the claim of the queued start %+v: %v", start, err)
	}
	if start.Tree != key || start.Generation != generation || start.PlanTask != task || start.Role != role ||
		start.Entry != entry || slot != token || start.Phase != phase.Implementing ||
		start.Task != work || !start.ResendEntry || start.ResumeTask {
		t.Fatalf("after the migration, queued start = %+v; want a resend of implementing work for task %s, generation %d, role %s, entry %d, claim %s",
			start, task, generation, role, entry, token)
	}
	wantSubject := fmt.Sprintf("%s/%s/%d/%s/%d", key, task, place, role, entry)
	if start.OwedEffect <= 0 || start.ObligationGeneration != generation || start.Obligation == nil ||
		start.Obligation.Kind != "step" || start.Obligation.Subject != wantSubject || start.Obligation.Episode != start.OwedEffect {
		t.Fatalf("after the migration, queued start has obligation %+v, generation %d, effect %d; want subject %s at generation %d",
			start.Obligation, start.ObligationGeneration, start.OwedEffect, wantSubject, generation)
	}
	assertHeldUpgradeEpisode(t, pool, key, generation, wantSubject, start.OwedEffect)
}

// planSinksVersionAfterMigration registers, after the migration released task a of key beneath its
// issue's hold for the plan's unrecorded needs, the version that records the plan's needs
// (givePlanSinksVersion). Where a's run ended, the version starts a's step once (endSinksHold);
// where it stays open under the failed claim, the version starts nothing, and the operator's retry
// of the implementer resends a's entry once under that claim.
func planSinksVersionAfterMigration(t *testing.T, pool *store.Pool, key, task string, role claim.Role, token claim.Token,
	entry int64, ended bool,
) {
	t.Helper()
	engine := entryEngine(t)
	givePlanSinksVersion(t, pool, engine, key, task, role)
	starts := entryStartRows(t, pool, key)
	if ended {
		if len(starts) != 1 {
			t.Fatalf("after the version that ends the hold, %s has %d ordinary queued starts; want one start of task %s's step", key, len(starts), task)
		}
		if start := starts[0].request; start.PlanTask != task || start.Role != role || start.Phase != phase.Implementing || start.Entry < 1 {
			t.Fatalf("after the version that ends the hold, queued start = %+v; want task %s's %s start at implementing", start, task, role)
		}
		return
	}
	if len(starts) != 0 {
		t.Fatalf("after the version that ends the hold, %s has %d ordinary queued starts; want none while task %s's run stays open", key, len(starts), task)
	}
	applyFact(t, pool, "api", "retry:"+key, intake.RestartPhase{Issue: key, Role: role}, engine)
	starts = entryStartRows(t, pool, key)
	if len(starts) != 1 {
		t.Fatalf("after the operator's retry, %s has %d ordinary queued starts; want one resend of task %s's entry %d", key, len(starts), task, entry)
	}
	start := starts[0].request
	got, err := start.ClaimOf("legion", key)
	if err != nil || got != token || start.PlanTask != task || start.Role != role || start.Entry != entry || start.Phase != phase.Implementing {
		t.Fatalf("after the operator's retry, queued start = %+v for %s (%v); want the %s's entry %d of task %s under %s at implementing",
			start, got, err, role, entry, task, token)
	}
}

// givePlanSinksVersion registers through engine version 2 of the plan of two sinks over key, its
// issue held for the plan's unrecorded needs: b needs task and gets a tester, since the workflow
// refuses a task no step attests whose needs a version changes, and task keeps its text and steps.
// The version ends the hold, so the issue then stands at implementing.
func givePlanSinksVersion(t *testing.T, pool *store.Pool, engine *workflow.Engine, key, task string, role claim.Role) {
	t.Helper()
	implementThenTest := []planmodel.Step{{Role: string(role)}, {Role: string(claim.RoleTester)}}
	applyFact(t, pool, "api", "plan-v2:"+key, intake.PlanGiven{Issue: key, Generation: 1, GivenBy: mustClaimToken(t, key, claim.RoleArchitect),
		Plan: planmodel.Plan{ArtifactID: "two-sinks-plan", Version: 2, Tasks: []planmodel.Task{
			{ID: task, Text: "Implement task a.", Steps: implementThenTest},
			{ID: "b", Text: "Implement task b.", Needs: []string{task}, Steps: implementThenTest},
		}},
		Held: intake.HeldPlan{ArtifactID: "two-sinks-plan", Version: 1}}, engine)
	issue := readIssue(t, pool, key)
	if issue == nil || issue.Phase != phase.Implementing || issue.Hold != nil {
		t.Fatalf("after the version that records the needs, issue = %+v; want %s at implementing with no hold", issue, key)
	}
}

// An earlier release held task a at its merge for its children, with no run of the merge, and the
// release after it held the issue over that for its plan's unrecorded needs (a plan of two tasks
// that no task needs). The migration releases task a to running at its merge and writes the
// ordinary child-input wait of a terminal place that never entered, as for any issue: owner a, the
// start of merging, since the issue's last move (no time of the children's hold is kept beneath the
// issue's), no child and no task named. It keeps the issue's hold and its copy, and writes no
// start, no obligation and no point. The wait is what starts the merge once the children close
// (workflow's ReconcileChildrenWait), and the version that ends the hold leaves it to the wait
// (endSinksHold starts no task whose start the wait holds: standingStep). Before, the migration
// took no issue held for its plan's unrecorded needs, so task a stayed held at its merge for ever.
func TestATaskHeldForItsChildrenUnderAPlanSinksHoldWaitsForThemThroughTheMigration(t *testing.T) {
	t.Parallel()
	const key, task = "LEGION-416", "a"
	const generation = 1
	ctx := t.Context()
	st := openHeldUpgradePredecessor(t)
	pool, records := st.Pool(), record.NewStore()
	now := time.Now().UTC()
	version := record.PlanVersion{Issue: key, Generation: generation, Version: 1, Source: record.PlanSourceOwner,
		ArtifactID: "two-sinks-plan", GivenBy: mustClaimToken(t, key, claim.RoleArchitect), GivenAt: now}
	tasks := []record.PlanTask{
		{Issue: key, Generation: generation, Task: task, PlanVersion: 1, BlockText: "Implement task a.", State: record.TaskWaiting},
		{Issue: key, Generation: generation, Task: "b", PlanVersion: 1, BlockText: "Implement task b.", State: record.TaskWaiting},
	}
	steps := []record.PlanStep{
		{Issue: key, Generation: generation, Task: task, Position: 1, Role: "implementer", Type: "implementation"},
		{Issue: key, Generation: generation, Task: task, Position: 2, Role: "tester", Type: "testing"},
		{Issue: key, Generation: generation, Task: "b", Position: 1, Role: "implementer", Type: "implementation"},
	}
	status := workflow.PhaseStatus(phase.Merging)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, records, record.Issue{Key: key, Project: "LEGION", Tree: key, Title: "two sinks at a merge",
			Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Generation: generation,
			Status: status, DispatchStatus: status, HandedOver: true}, phase.Admitted); err != nil {
			return err
		}
		if err := seedRunningPlan(ctx, tx, records, version, tasks, steps, nil, nil); err != nil {
			return err
		}
		id, err := recordtest.TaskOf(ctx, tx, records, key, generation, task)
		if err != nil {
			return err
		}
		if err := records.MoveTask(ctx, tx, id, record.TaskPlace{Kind: record.PlaceMerge}, record.TaskRunning); err != nil {
			return err
		}
		if _, err := records.AssignTaskBranch(ctx, tx, id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update plan_tasks set state='held', hold_reason='children'
			where issue=$1 and generation=$2 and task=$3`, key, generation, task); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update issues set phase='held', held_from='merging', hold_reason='plan-sinks'
			where key=$1 and generation=$2`, key, generation); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `insert into issue_holds(issue,held_at) values ($1,$2)`, key, now)
		return err
	}); err != nil {
		t.Fatalf("load the predecessor's merge held for its children beneath the hold of the plan's needs: %v", err)
	}
	read := func() (issuePhase, from, hold, a, aHold, kind, waitStart, waitOwner string, sinceMove bool, starts, obligations, points int) {
		t.Helper()
		if err := pool.QueryRow(ctx, `select i.phase, coalesce(i.held_from, ''), coalesce(i.hold_reason, ''), t.state, t.hold_reason,
			t.running_kind, coalesce(i.children_wait_start, ''), coalesce(i.children_wait_owner, ''),
			coalesce(i.children_wait_since is not null and i.children_wait_children = '{}'::text[]
				and i.children_wait_task = '' and i.children_wait_reason = '', false),
			(select count(*) from step_starts s where s.issue=i.key),
			(select count(*) from core_live_obligations where core='workflow' and issue=i.key),
			(select count(*) from outbox where kind='core_point' and issue=i.key)
			from issues i join plan_tasks t on (t.issue, t.generation) = (i.key, i.generation)
			where i.key=$1 and t.task=$2`, key, task).
			Scan(&issuePhase, &from, &hold, &a, &aHold, &kind, &waitStart, &waitOwner, &sinceMove, &starts, &obligations, &points); err != nil {
			t.Fatalf("read %s, task %s and its child-input wait: %v", key, task, err)
		}
		return
	}
	issuePhase, from, hold, a, aHold, kind, waitStart, waitOwner, sinceKept, runs, obligations, points := read()
	if issuePhase != "held" || from != "merging" || hold != string(record.HoldPlanSinks) || a != "held" || aHold != "children" ||
		kind != "merge" || waitStart != "" || runs != 0 || obligations != 0 || points != 0 {
		t.Fatalf("predecessor issue %s from %s for %q, task a %s for %q at %s, wait %q, %d runs, %d obligations, %d points; want held from merging for the plan's needs, task a held for its children at its merge, and none of the rest",
			issuePhase, from, hold, a, aHold, kind, waitStart, runs, obligations, points)
	}

	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	issuePhase, from, hold, a, aHold, kind, waitStart, waitOwner, sinceKept, runs, obligations, points = read()
	if a != "running" || aHold != "" || kind != "merge" {
		t.Fatalf("after the migration, task a is %s for %q at %s; want it released to running at its merge", a, aHold, kind)
	}
	if waitStart != string(phase.Merging) || waitOwner != task || !sinceKept {
		t.Fatalf("after the migration, %s's child-input wait holds %q for %q (dated, no child or task named: %t); want the start of merging for task %s, dated",
			key, waitStart, waitOwner, sinceKept, task)
	}
	if issuePhase != "held" || from != "merging" || hold != string(record.HoldPlanSinks) {
		t.Fatalf("after the migration, issue %s from %s for %q; want the hold for the plan's unrecorded needs kept from merging", issuePhase, from, hold)
	}
	if starts := entryStartRows(t, pool, key); len(starts) != 0 || runs != 0 || obligations != 0 || points != 0 {
		t.Fatalf("after the migration, %s has %d starts, %d runs, %d obligations and %d points; want none beneath the hold", key, len(starts), runs, obligations, points)
	}
}

// An earlier release held task a beneath its issue's hold for its plan's unrecorded needs while a's
// step waited for its agent (plan_tasks.step_wait 'agent'): the plan of two sinks, a at its
// implementer's step 1 with no run there, held for a failed claim, and the issue's copy held from
// implementing for that reason. Migration 20261218200127_legacy_agent_waits gave the core's held
// start only to running tasks, so such a wait can reach this migration with none behind it
// (agent_wait_effect 0), and this migration writes no start, obligation or point beneath that hold.
// The version that records the plan's needs ends the hold, and after the boot, with each point due
// by then delivered, task a has one start of its step.
//
//   - no_held_start: the wait has no held start behind it. The migration releases task a and clears
//     the wait, so the version starts a's step (workflow's endSinksHold), where it stands with no
//     open run.
//   - held_start_behind, the control: the same wait with the core's held start behind it (its mark,
//     the open start obligation <issue>/a/1/implementer/agent-wait and its three points), which the
//     migration keeps: its work point starts a's step.
//
// Before, the migration released task a with no held start behind its kept wait: the workflow
// core's loader builds no waiter for such a row, and the version's starts pass over a task whose
// step waits (startDeferredSteps), so a's step never started.
func TestAHeldAgentWaitUnderAPlanSinksHoldStartsOnceThroughTheMigration(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		heldStart bool
	}{
		{name: "no_held_start"},
		{name: "held_start_behind", heldStart: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			heldAgentWaitUnderPlanSinks(t, tc.heldStart)
		})
	}
}

// heldAgentWaitUnderPlanSinks seeds the plan of two sinks with the issue's copy held from
// implementing for its plan's unrecorded needs and task a held for a failed claim at its
// implementer's step 1, with no run there, while that step waits for its agent, with the core's
// held start behind the wait where heldStart says so. It migrates once, registers the version that
// records the plan's needs, boots, delivers each point due by then, and reads the starts queued.
func heldAgentWaitUnderPlanSinks(t *testing.T, heldStart bool) {
	t.Helper()
	const key, task, role = "LEGION-423", "a", claim.RoleImplementer
	const generation, place = 1, 1
	ctx := t.Context()
	st := openHeldUpgradePredecessor(t)
	pool, records := st.Pool(), record.NewStore()
	owner := mustClaimToken(t, key, claim.RoleArchitect)
	now := time.Now().UTC()
	version := record.PlanVersion{Issue: key, Generation: generation, Version: 1, Source: record.PlanSourceOwner,
		ArtifactID: "two-sinks-plan", GivenBy: owner, GivenAt: now}
	tasks := []record.PlanTask{
		{Issue: key, Generation: generation, Task: task, PlanVersion: 1, BlockText: "Implement task a.", State: record.TaskWaiting},
		{Issue: key, Generation: generation, Task: "b", PlanVersion: 1, BlockText: "Implement task b.", State: record.TaskWaiting},
	}
	steps := []record.PlanStep{
		{Issue: key, Generation: generation, Task: task, Position: place, Role: string(role), Type: "implementation"},
		{Issue: key, Generation: generation, Task: task, Position: 2, Role: "tester", Type: "testing"},
		{Issue: key, Generation: generation, Task: "b", Position: 1, Role: string(role), Type: "implementation"},
	}
	subject := fmt.Sprintf("%s/%s/%d/%s/agent-wait", key, task, place, role)
	var mark int64
	status := workflow.PhaseStatus(phase.Implementing)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, records, record.Issue{Key: key, Project: "LEGION", Tree: key, Title: "two sinks",
			Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Generation: generation,
			Status: status, DispatchStatus: status, HandedOver: true}, phase.Admitted); err != nil {
			return err
		}
		if err := seedRunningPlan(ctx, tx, records, version, tasks, steps, nil, nil); err != nil {
			return err
		}
		id, err := recordtest.TaskOf(ctx, tx, records, key, generation, task)
		if err != nil {
			return err
		}
		if err := records.MoveTask(ctx, tx, id, record.TaskPlace{Kind: record.PlaceStep, Position: place}, record.TaskRunning); err != nil {
			return err
		}
		if _, err := records.AssignTaskBranch(ctx, tx, id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update plan_tasks set state='held', hold_reason='', step_wait='agent', step_wait_since=$4
			where issue=$1 and generation=$2 and task=$3`, key, generation, task, now); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update issues set phase='held', held_from='implementing', hold_reason='plan-sinks'
			where key=$1 and generation=$2`, key, generation); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into issue_holds(issue,held_at) values ($1,$2)`, key, now); err != nil {
			return err
		}
		if !heldStart {
			return nil
		}
		// The core's held start as 20261218200127_legacy_agent_waits writes one: the wait's mark, the
		// open start obligation of that episode, its work point the start bound after the wait, and
		// its three points.
		mark = 1
		at := now.UnixMilli()
		if _, err := tx.Exec(ctx, `insert into core_obligation_tables(core,project,now,state)
			select 'workflow','LEGION',$3,jsonb_build_object('Issues',null,'Table',jsonb_build_object(
				'Entries',jsonb_build_array(jsonb_build_object('ID',ref,'Owner',$4::text,'Created',$3::bigint,
					'WorkPoint',$3+900000,'AlertPoint',$3+2780000,'OutagePoint',$3+2790000,'Deadline',$3+2800000,
					'WorkDue',false,'OwnerTold',false,'Alerted',false,'Outage',0)),
				'Highest',jsonb_build_array(ref),'LastEffect',3))
			from (select jsonb_build_object('Kind','start','Subject',$1::text,'Episode',$2::bigint) as ref) id`,
			subject, mark, at, string(owner)); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into core_subjects(core,subject,now,minted) values ('workflow',$1,$2,$3)`,
			key, at, mark+1); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into core_live_obligations(core,project,issue,generation,kind,subject,episode)
			values ('workflow','LEGION',$1,$2,'start',$3,$4)`, key, generation, subject, mark); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into outbox(kind,issue,payload,attempts,next_at,last_error)
			select 'core_point',$1,jsonb_build_object('core','workflow','project','LEGION','id',p.id,
				'due',$4::bigint+p.delay,'point',p.name,
				'obligation',jsonb_build_object('kind','start','subject',$2::text,'episode',$3::bigint)),
				0,to_timestamp(($4+p.delay)/1000.0),''
			from (values (1,900000,'work'),(2,2780000,'alert'),(3,2790000,'outage')) p(id,delay,name)`,
			key, subject, mark, at); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `update plan_tasks set agent_wait_effect=$4 where issue=$1 and generation=$2 and task=$3`,
			key, generation, task, mark)
		return err
	}); err != nil {
		t.Fatalf("load the predecessor's agent wait beneath the hold of the plan's needs: %v", err)
	}
	wantHeld, wantPoints := 0, 0
	if heldStart {
		wantHeld, wantPoints = 1, 3
	}
	read := func() (issuePhase, from, hold, a, aHold, wait string, effect int64, held, obligations, points, runs int) {
		t.Helper()
		if err := pool.QueryRow(ctx, `select i.phase, coalesce(i.held_from, ''), coalesce(i.hold_reason, ''), t.state, t.hold_reason,
			t.step_wait, t.agent_wait_effect,
			(select count(*) from core_live_obligations l where l.core='workflow' and l.issue=i.key
				and l.kind='start' and l.subject=$3 and l.episode=t.agent_wait_effect),
			(select count(*) from core_live_obligations l where l.core='workflow' and l.issue=i.key),
			(select count(*) from outbox o where o.kind='core_point' and o.issue=i.key),
			(select count(*) from step_starts s where s.issue=i.key)
			from issues i join plan_tasks t on (t.issue, t.generation) = (i.key, i.generation)
			where i.key=$1 and t.task=$2`, key, task, subject).
			Scan(&issuePhase, &from, &hold, &a, &aHold, &wait, &effect, &held, &obligations, &points, &runs); err != nil {
			t.Fatalf("read %s, task %s and its wait: %v", key, task, err)
		}
		return
	}
	issuePhase, from, hold, a, aHold, wait, effect, held, obligations, points, runs := read()
	if issuePhase != "held" || from != "implementing" || hold != string(record.HoldPlanSinks) || a != "held" || aHold != "" ||
		wait != "agent" || effect != mark || held != wantHeld || obligations != wantHeld || points != wantPoints || runs != 0 {
		t.Fatalf("predecessor issue %s from %s for %q, task a %s for %q waiting for %q with mark %d, %d held starts of it, %d obligations, %d points, %d runs; want held from implementing for the plan's needs, task a held for a failed claim waiting for its agent with mark %d, %d held starts, as many obligations, %d points and no run",
			issuePhase, from, hold, a, aHold, wait, effect, held, obligations, points, runs, mark, wantHeld, wantPoints)
	}

	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	issuePhase, from, hold, a, aHold, wait, effect, held, obligations, points, runs = read()
	if issuePhase != "held" || from != "implementing" || hold != string(record.HoldPlanSinks) || a != "running" || aHold != "" {
		t.Fatalf("after the migration, issue %s from %s for %q, task a %s for %q; want the hold for the plan's unrecorded needs kept from implementing and task a released to running",
			issuePhase, from, hold, a, aHold)
	}
	if starts := entryStartRows(t, pool, key); len(starts) != 0 || obligations != wantHeld || points != wantPoints || runs != 0 {
		t.Fatalf("after the migration, %s has %d starts, %d obligations, %d points and %d runs; want no start or run, and %d obligations and %d points as before: none is written beneath the hold",
			key, len(starts), obligations, points, runs, wantHeld, wantPoints)
	}
	if heldStart && (wait != "agent" || effect != mark || held != 1) {
		t.Fatalf("after the migration, task a waits for %q with mark %d and %d held starts of it; want the wait for its agent kept on its held start %d",
			wait, effect, held, mark)
	}

	givePlanSinksVersion(t, pool, entryEngine(t), key, task, role)
	later := time.Now().Add(20 * time.Minute).UTC()
	due := bootAndDeliverPointsDueBy(t, pool, key, later)
	starts := entryStartRows(t, pool, key)
	if len(starts) != 1 {
		t.Fatalf("after the version that ends the hold, the boot and the %d points due by %v, %s has %d ordinary queued starts; want one start of task %s's step %d",
			due, later, key, len(starts), task, place)
	}
	if start := starts[0].request; start.PlanTask != task || start.Role != role || start.Phase != phase.Implementing || start.Entry < 1 {
		t.Fatalf("the queued start is %+v; want task %s's %s start of step %d at implementing", start, task, role, place)
	}
}

// An earlier release held a task for its children at its retro or its merge after a run of that
// place from an earlier visit had ended (a move back out of merging, then the last step passing
// again), and wrote no retro-held-entered mark: releases before that mark held parents with none.
// A task held so has no run of the visit the hold stands for, since the hold took the place of that
// start, and a retro done in this visit moved the task past its retro, so the ended run is an
// earlier visit's. The migration writes the ordinary child-input wait of that terminal place (owner
// the task, the start of retro or merging, since the hold's time, no child, task or reason named),
// and after the boot the task runs at its place, the issue waits on its children, and no start is
// queued.
//
//   - retro_after_an_ended_retro_run: the retro's earlier run ended and its implementer's phases row
//     completed.
//   - merge_after_an_ended_merge_run: the merge's earlier run ended on an open pull request.
//   - marked_retro_after_an_ended_retro_run, the control: the retro case with the hold's mark, newer
//     than the run, which the migration read as a later visit's hold before: the wait is dated at
//     the mark.
//
// Before, where no mark stood, the migration read the earlier visit's ended run as the hold's own:
// the retro's completed phases row, and the merge's ended run, passed over the place, and the task
// was released to running at its retro or merge with no run, no wait and no start.
func TestAChildrenHoldAfterAnEndedRunWaitsForTheChildrenThroughTheMigration(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		kind   string
		marked bool
	}{
		{name: "retro_after_an_ended_retro_run", kind: record.PlaceRetro},
		{name: "merge_after_an_ended_merge_run", kind: record.PlaceMerge},
		{name: "marked_retro_after_an_ended_retro_run", kind: record.PlaceRetro, marked: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			childrenHoldAfterEndedRun(t, tc.kind, tc.marked)
		})
	}
}

// childrenHoldAfterEndedRun seeds an issue of one task at kind, its retro or its merge, whose run
// there started and ended, held for its children with the issue's copy held from that place's
// phase, and the hold's mark where marked says so. It migrates, boots, and reads the task, the
// issue's child-input wait and the starts queued.
func childrenHoldAfterEndedRun(t *testing.T, kind string, marked bool) {
	t.Helper()
	const key, task = "LEGION-417", "default"
	const generation = 1
	ctx := t.Context()
	st := openHeldUpgradePredecessor(t)
	pool, records := st.Pool(), record.NewStore()
	at, role, work := phase.Retro, claim.RoleImplementer, "Write the retro."
	if kind == record.PlaceMerge {
		at, role, work = phase.Merging, claim.RoleMerger, "Merge the change."
	}
	token := mustClaimToken(t, key, role)
	version := record.PlanVersion{Issue: key, Generation: generation, Version: 1, Source: record.PlanSourceOwner,
		ArtifactID: "one-task-plan", GivenBy: mustClaimToken(t, key, claim.RoleArchitect), GivenAt: time.Now().UTC()}
	tasks := []record.PlanTask{{Issue: key, Generation: generation, Task: task, PlanVersion: 1, BlockText: "Make the change.",
		State: record.TaskRunning, Place: record.TaskPlace{Kind: kind}}}
	steps := []record.PlanStep{
		{Issue: key, Generation: generation, Task: task, Position: 1, Role: "implementer", Type: "implementation"},
		{Issue: key, Generation: generation, Task: task, Position: 2, Role: "tester", Type: "testing"},
	}
	status := workflow.PhaseStatus(at)
	var markAt, holdAt time.Time
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, records, record.Issue{Key: key, Project: "LEGION", Tree: key, Title: "a held terminal place",
			Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Generation: generation,
			Status: status, DispatchStatus: status, HandedOver: true}, phase.Admitted); err != nil {
			return err
		}
		if err := seedRunningPlan(ctx, tx, records, version, tasks, steps,
			map[string]record.RunEntry{task: {Entry: 2, Task: work, Given: work, From: phase.Testing}},
			map[string]claim.Token{task: token}); err != nil {
			return err
		}
		runs, err := records.OpenRuns(ctx, tx, []string{key})
		if err != nil {
			return err
		}
		open := slices.IndexFunc(runs, func(run record.Run) bool { return run.Ref.Kind() == kind })
		if open < 0 {
			return fmt.Errorf("the seed has no open %s run", kind)
		}
		run := runs[open]
		if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
			return err
		}
		markAt, holdAt = run.StartedAt.Add(time.Second), run.StartedAt.Add(2*time.Second)
		if kind == record.PlaceMerge {
			if err := records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: "acme/widgets",
				Number: 44, Branch: claim.IssueBranch(key), Base: "main", HeadSHA: "head-44", Failing: []string{}}); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `update step_starts set pr_repo='acme/widgets', pr_number=44
				where issue=$1 and generation=$2 and task=$3 and kind='merge'`, key, generation, task); err != nil {
				return err
			}
		} else {
			if _, err := tx.Exec(ctx, `insert into phases (issue, role, claim, handoff_commit, verdict, step_task, step_place)
				values ($1, $2, $3, '', '', $4, 0)`, key, string(role), string(token), task); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `update phases set completed_at=$4 where (issue, role, step_task, step_place)=($1, $2, $3, 0)`,
				key, string(role), task, markAt); err != nil {
				return err
			}
		}
		if marked {
			if _, err := tx.Exec(ctx, `insert into processed_events (source, event_id, processed_at) values ('retro-held-entered', $1, $2)`,
				fmt.Sprintf("%s:%d:%s:%d", key, generation, task, run.Ref.Starts()), markAt); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `update plan_tasks set state='held', hold_reason='children'
			where issue=$1 and generation=$2 and task=$3`, key, generation, task); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update issues set phase='held', held_from=$3, hold_reason='children'
			where key=$1 and generation=$2`, key, generation, string(at)); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `insert into issue_holds(issue,held_at) values ($1,$2)`, key, holdAt)
		return err
	}); err != nil {
		t.Fatalf("load the predecessor's %s held for its children after an ended run: %v", kind, err)
	}
	wantSince := holdAt
	if marked {
		wantSince = markAt
	}
	read := func() (state, hold, place, issuePhase, waitStart, waitOwner string, since time.Time, bare bool, runs int) {
		t.Helper()
		if err := pool.QueryRow(ctx, `select t.state, t.hold_reason, t.running_kind, i.phase, coalesce(i.children_wait_start, ''),
			coalesce(i.children_wait_owner, ''), coalesce(i.children_wait_since, 'epoch'::timestamptz),
			coalesce(i.children_wait_children = '{}'::text[] and i.children_wait_task = '' and i.children_wait_reason = '', false),
			(select count(*) from step_starts s where s.issue=i.key and s.run='ended' and s.kind=t.running_kind)
			from issues i join plan_tasks t on (t.issue, t.generation) = (i.key, i.generation)
			where i.key=$1 and t.task=$2`, key, task).
			Scan(&state, &hold, &place, &issuePhase, &waitStart, &waitOwner, &since, &bare, &runs); err != nil {
			t.Fatalf("read %s, task %s and its child-input wait: %v", key, task, err)
		}
		return
	}
	state, hold, place, issuePhase, waitStart, _, _, _, runs := read()
	if state != "held" || hold != "children" || place != kind || issuePhase != "held" || waitStart != "" || runs != 1 {
		t.Fatalf("predecessor task %s for %q at %s, issue %s, wait %q, %d ended runs there; want held for its children at %s with its one ended run and the issue held",
			state, hold, place, issuePhase, waitStart, runs, kind)
	}
	if starts := entryStartRows(t, pool, key); len(starts) != 0 {
		t.Fatalf("the predecessor queued %d starts for %s; want none", len(starts), key)
	}

	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if err := coreRuntime(t, pool, entryEngine(t)).booted(ctx, 1); err != nil {
		t.Fatalf("apply the boot: %v", err)
	}
	state, hold, place, issuePhase, waitStart, waitOwner, since, bare, _ := read()
	if state != "running" || hold != "" || place != kind {
		t.Fatalf("after the migration and the boot, task %s is %s for %q at %s; want it released to running at %s", task, state, hold, place, kind)
	}
	if waitStart != string(at) || waitOwner != task || !since.Equal(wantSince) || !bare || issuePhase != string(phase.AwaitingChildren) {
		t.Fatalf("after the migration and the boot, %s stands %s with a child-input wait of %q for %q since %v (no child, task or reason named: %t); want awaiting_children on the start of %s for task %s since %v",
			key, issuePhase, waitStart, waitOwner, since, bare, at, task, wantSince)
	}
	if starts := entryStartRows(t, pool, key); len(starts) != 0 {
		t.Fatalf("after the migration and the boot, %s has %d ordinary queued starts, the first %+v; want none while the wait stands", key, len(starts), starts[0].request)
	}
}

// An earlier release held a step's task for a failed claim while the step waited for its agent at
// a new visit (plan_tasks.step_wait 'agent'), after the visit before had run that step and
// completed it: the tester's run at step 2 ended and its phases row completed. Migration
// 20261218200127_legacy_agent_waits gave the core's held start only to running tasks, so the wait
// reaches this migration with none behind it (agent_wait_effect 0). A step held before its start
// has no run of the visit the wait stands for, so the migration reads neither the earlier run nor
// its completed phases row: it gives the wait the core's held start (agent_wait_effect, the open
// start obligation <issue>/<task>/<place>/<role>/agent-wait and its three points) and queues no
// start. After the boot, at the held start's work point, the free agent's step starts once. Before,
// the earlier visit's completed phases row passed over the place, and the task was released to
// running with a wait for which the workflow core's loader builds no waiter (agent_wait_effect 0).
func TestAHeldAgentWaitAfterACompletedVisitGetsItsHeldStartThroughTheMigration(t *testing.T) {
	t.Parallel()
	const key, task, role = "LEGION-419", "default", claim.RoleTester
	const generation, place = 1, 2
	const work = "Test the change."
	ctx := t.Context()
	st := openHeldUpgradePredecessor(t)
	pool, records := st.Pool(), record.NewStore()
	token := mustClaimToken(t, key, role)
	version := record.PlanVersion{Issue: key, Generation: generation, Version: 1, Source: record.PlanSourceOwner,
		ArtifactID: "one-task-plan", GivenBy: mustClaimToken(t, key, claim.RoleArchitect), GivenAt: time.Now().UTC()}
	tasks := []record.PlanTask{{Issue: key, Generation: generation, Task: task, PlanVersion: 1, BlockText: "Make the change.",
		State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: place}}}
	steps := []record.PlanStep{
		{Issue: key, Generation: generation, Task: task, Position: 1, Role: "implementer", Type: "implementation"},
		{Issue: key, Generation: generation, Task: task, Position: place, Role: string(role), Type: "testing"},
	}
	status := workflow.PhaseStatus(phase.Testing)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, records, record.Issue{Key: key, Project: "LEGION", Tree: key, Title: "a held agent wait",
			Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Generation: generation,
			Status: status, DispatchStatus: status, HandedOver: true}, phase.Admitted); err != nil {
			return err
		}
		if err := seedRunningPlan(ctx, tx, records, version, tasks, steps,
			map[string]record.RunEntry{task: {Entry: 1, Task: work, Given: work, From: phase.Implementing}},
			map[string]claim.Token{task: token}); err != nil {
			return err
		}
		runs, err := records.OpenRuns(ctx, tx, []string{key})
		if err != nil {
			return err
		}
		open := slices.IndexFunc(runs, func(run record.Run) bool { return run.Role == role })
		if open < 0 {
			return errors.New("the seed has no open testing run")
		}
		run := runs[open]
		if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into phases (issue, role, claim, handoff_commit, verdict, step_task, step_place)
			values ($1, $2, $3, '', '', $4, $5)`, key, string(role), string(token), task, place); err != nil {
			return err
		}
		completed, waited := run.StartedAt.Add(time.Second), run.StartedAt.Add(2*time.Second)
		if _, err := tx.Exec(ctx, `update phases set completed_at=$5 where (issue, role, step_task, step_place)=($1, $2, $3, $4)`,
			key, string(role), task, place, completed); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update plan_tasks set state='held', hold_reason='', step_wait='agent', step_wait_since=$4
			where issue=$1 and generation=$2 and task=$3`, key, generation, task, waited); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update issues set phase='held', held_from='testing', hold_reason=null
			where key=$1 and generation=$2`, key, generation); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `insert into issue_holds(issue,held_at) values ($1,$2)`, key, waited)
		return err
	}); err != nil {
		t.Fatalf("load the predecessor's held wait for the tester after a completed visit: %v", err)
	}
	subject := fmt.Sprintf("%s/%s/%d/%s/agent-wait", key, task, place, role)
	read := func() (state, wait string, effect, episode int64, obligations, points int) {
		t.Helper()
		if err := pool.QueryRow(ctx, `select t.state, t.step_wait, t.agent_wait_effect,
			coalesce((select min(l.episode) from core_live_obligations l where l.core='workflow' and l.issue=t.issue
				and l.kind='start' and l.subject=$3), 0),
			(select count(*) from core_live_obligations l where l.core='workflow' and l.issue=t.issue),
			(select count(*) from outbox o where o.kind='core_point' and o.issue=t.issue
				and o.payload->'obligation' @> jsonb_build_object('kind','start','subject',$3::text))
			from plan_tasks t where t.issue=$1 and t.task=$2`, key, task, subject).
			Scan(&state, &wait, &effect, &episode, &obligations, &points); err != nil {
			t.Fatalf("read task %s, its wait and its obligations: %v", task, err)
		}
		return
	}
	state, wait, effect, _, obligations, points := read()
	if state != "held" || wait != "agent" || effect != 0 || obligations != 0 || points != 0 {
		t.Fatalf("predecessor task %s waiting for %q with mark %d, %d obligations and %d points; want held waiting for its agent with mark 0 and none",
			state, wait, effect, obligations, points)
	}

	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	state, wait, effect, episode, obligations, points := read()
	if state != "running" || wait != "agent" || effect <= 0 || effect != episode || obligations != 1 || points != 3 {
		t.Fatalf("after the migration, task %s waits for %q with mark %d, start obligation %s at episode %d, %d obligations and %d of its points; want running, waiting for its agent on that obligation, with its three points",
			state, wait, effect, subject, episode, obligations, points)
	}
	if starts := entryStartRows(t, pool, key); len(starts) != 0 {
		t.Fatalf("after the migration, %s has %d ordinary queued starts; want none before the held start's work point", key, len(starts))
	}
	// The held start's work point is the migration's moment and the start bound; an engine whose
	// clock stands past it delivers it at the boot's first sweep.
	later := time.Now().Add(20 * time.Minute).UTC()
	due := bootAndDeliverPointsDueBy(t, pool, key, later)
	starts := entryStartRows(t, pool, key)
	if len(starts) != 1 {
		t.Fatalf("after the boot and the %d points due by %v, %s has %d ordinary queued starts; want one start of the %s's step %d",
			due, later, key, len(starts), role, place)
	}
	if start := starts[0].request; start.Role != role || start.PlanTask != task || start.Phase != phase.Testing || start.Entry < 1 {
		t.Fatalf("the queued start is %+v; want the %s's start of step %d of task %s", start, role, place, task)
	}
}

// bootAndDeliverPointsDueBy boots the daemon's workflow runtime over pool with an engine whose clock
// stands at later, and delivers each obligation point of key due by then, as the outbox's first
// sweep after that boot delivers them. It answers how many points it delivered.
func bootAndDeliverPointsDueBy(t *testing.T, pool *store.Pool, key string, later time.Time) int {
	t.Helper()
	ctx := t.Context()
	engine := workflow.New(record.NewStore(), workflow.Config{Project: "LEGION", Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), Clock: func() time.Time { return later }}, quietLogger(), workflowtest.Core)
	w := coreRuntime(t, pool, engine)
	if err := w.booted(ctx, 1); err != nil {
		t.Fatalf("apply the boot: %v", err)
	}
	rows, err := pool.Query(ctx, `select payload from outbox where kind='core_point' and issue=$1
		and (payload->>'due')::bigint <= $2 order by id`, key, later.UnixMilli())
	if err != nil {
		t.Fatalf("read the points of %s due by %v: %v", key, later, err)
	}
	var due []record.CorePoint
	for rows.Next() {
		var payload []byte
		var p record.CorePoint
		if err := rows.Scan(&payload); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(payload, &p); err != nil {
			t.Fatalf("decode a point of %s: %v", key, err)
		}
		due = append(due, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for _, p := range due {
		if err := w.deliverCorePoint(ctx, key, p); err != nil {
			t.Fatalf("deliver the %s point %d of %s: %v", p.Point, p.ID, key, err)
		}
	}
	return len(due)
}

// An earlier release left an issue at awaiting_children: task a's start at its implementer's step
// held by the issue's wait on its open children (the wait's owner) and, beside it, task b held for
// its tester's failed claim at step 2 on its open run at entry 3; task z, needing both, waits. The
// migration releases b and resends its entry, so b runs at testing, and the issue's copy stands
// where b runs, as record.TaskStanding computes it with the wait's owner set aside: at testing,
// where admission gives b's start the slot it waits for. The wait on the children stands, a's.
// The control, the_held_owner_alone, is an issue whose one task is the wait's owner, held beside its
// own wait: released, it runs nowhere else, so the copy stays at awaiting_children.
//
// Before, the migration recomputed the copy only of an issue held or at a working phase, so the
// issue stayed at awaiting_children with b's start queued, and admission, which gives an issue
// there no slot, never started b.
func TestAnIssueAtAwaitingChildrenStandsWhereItsReleasedTaskRunsAfterTheMigration(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		beside bool
	}{
		{name: "held_task_beside_the_wait", beside: true},
		{name: "the_held_owner_alone"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			awaitingChildrenBesideHeldTask(t, tc.beside)
		})
	}
}

// awaitingChildrenBesideHeldTask seeds the issue at awaiting_children on a's wait, with b held beside
// it where beside says so and a itself held where it does not, migrates once, and reads the copy,
// the held task, the wait and the starts queued.
func awaitingChildrenBesideHeldTask(t *testing.T, beside bool) {
	t.Helper()
	const key = "LEGION-421"
	const generation, entry = 1, 3
	const work = "Test task b."
	ctx := t.Context()
	st := openHeldUpgradePredecessor(t)
	pool, records := st.Pool(), record.NewStore()
	token := mustClaimToken(t, key, claim.RoleTester)
	now := time.Now().UTC().Truncate(time.Microsecond)
	version := record.PlanVersion{Issue: key, Generation: generation, Version: 1, Source: record.PlanSourceOwner,
		ArtifactID: "awaiting-plan", GivenBy: mustClaimToken(t, key, claim.RoleArchitect), GivenAt: now}
	step := func(task string, position int, role string, typ planmodel.Type) record.PlanStep {
		return record.PlanStep{Issue: key, Generation: generation, Task: task, Position: position, Role: role, Type: typ}
	}
	at := func(position int) record.TaskPlace {
		return record.TaskPlace{Kind: record.PlaceStep, Position: position}
	}
	tasks := []record.PlanTask{{Issue: key, Generation: generation, Task: "a", PlanVersion: 1, BlockText: "Implement task a.",
		State: record.TaskRunning, Place: at(1)}}
	steps := []record.PlanStep{step("a", 1, "implementer", "implementation"), step("a", 2, "tester", "testing")}
	held := "a"
	if beside {
		tasks = append(tasks,
			record.PlanTask{Issue: key, Generation: generation, Task: "b", PlanVersion: 1, BlockText: "Implement task b.",
				State: record.TaskRunning, Place: at(2)},
			record.PlanTask{Issue: key, Generation: generation, Task: "z", PlanVersion: 1, BlockText: "Review a and b.",
				Needs: []string{"a", "b"}, State: record.TaskWaiting})
		steps = append(steps, step("b", 1, "implementer", "implementation"), step("b", 2, "tester", "testing"),
			step("z", 1, "reviewer", "review"))
		held = "b"
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, records, record.Issue{Key: key, Project: "LEGION", Tree: key, Title: "a wait beside a hold",
			Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Generation: generation,
			Status: "in_progress", HandedOver: true}, phase.Admitted); err != nil {
			return err
		}
		if err := seedRunningPlan(ctx, tx, records, version, tasks, steps,
			map[string]record.RunEntry{"b": {Entry: entry, Task: work, Given: work, From: phase.Implementing}},
			map[string]claim.Token{"b": token}); err != nil {
			return err
		}
		// The wait on the children holds a's start, so a's place has no open run.
		runs, err := records.OpenRuns(ctx, tx, []string{key})
		if err != nil {
			return err
		}
		for _, run := range runs {
			if run.Ref.Task().String() != "a" {
				continue
			}
			if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `update plan_tasks set state='held', hold_reason=''
			where issue=$1 and generation=$2 and task=$3`, key, generation, held); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `update issues set phase='awaiting_children', held_from=null, hold_reason=null,
			children_wait_start='implementing', children_wait_owner='a', children_wait_task='Continue task a.',
			children_wait_reason='these Dispatch children of LEGION-421 were open: LEGION-422 (todo)',
			children_wait_since=$3, children_wait_children=array['LEGION-422']
			where key=$1 and generation=$2`, key, generation, now)
		return err
	}); err != nil {
		t.Fatalf("load the predecessor's wait on the children beside a held task: %v", err)
	}
	if beside {
		failed := supervise.Claim{Token: token, Project: "legion", Issue: key, Tree: key, TreeEpoch: 1,
			Role: claim.RoleTester, Generation: 1, ServingGeneration: generation, GivenEntry: entry, ServedEntry: entry,
			State: supervise.StateFailed, Failure: "the launch budget ran out", FailureCause: supervise.CauseLaunchRefused,
			FailedAt: now, Budgets: supervise.Budgets{LaunchFailures: 3}}
		if err := st.PutClaim(ctx, failed); err != nil {
			t.Fatalf("record the failed testing claim: %v", err)
		}
	}
	read := func() (issuePhase, state, waitStart, waitOwner string) {
		t.Helper()
		if err := pool.QueryRow(ctx, `select i.phase,
			(select state from plan_tasks where issue=i.key and generation=i.generation and task=$2),
			coalesce(i.children_wait_start, ''), coalesce(i.children_wait_owner, '')
			from issues i where i.key=$1`, key, held).Scan(&issuePhase, &state, &waitStart, &waitOwner); err != nil {
			t.Fatalf("read %s, task %s and its wait on the children: %v", key, held, err)
		}
		return
	}
	issuePhase, state, waitStart, waitOwner := read()
	if issuePhase != string(phase.AwaitingChildren) || state != "held" || waitStart != string(phase.Implementing) || waitOwner != "a" {
		t.Fatalf("predecessor %s stands %s, task %s %s, wait on the children holding %q for %q; want awaiting_children on a's start of implementing, task %s held",
			key, issuePhase, held, state, waitStart, waitOwner, held)
	}
	if starts := entryStartRows(t, pool, key); len(starts) != 0 {
		t.Fatalf("the predecessor queued %d starts for %s; want none", len(starts), key)
	}

	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	issuePhase, state, waitStart, waitOwner = read()
	starts := entryStartRows(t, pool, key)
	if state != "running" || waitStart != string(phase.Implementing) || waitOwner != "a" {
		t.Fatalf("after the migration, task %s is %s and the wait on the children holds %q for %q; want the task running and a's wait kept",
			held, state, waitStart, waitOwner)
	}
	if !beside {
		if issuePhase != string(phase.AwaitingChildren) || len(starts) != 0 {
			t.Fatalf("after the migration, %s stands %s with %d queued starts; want awaiting_children and none: its one task is the wait's owner",
				key, issuePhase, len(starts))
		}
		return
	}
	if issuePhase != string(phase.Testing) {
		t.Fatalf("after the migration, %s stands %s; want testing, where task b runs beside a's wait, so admission gives b's start its slot", key, issuePhase)
	}
	if len(starts) != 1 {
		t.Fatalf("after the migration, %s has %d ordinary queued starts; want one resend of task b's entry %d", key, len(starts), entry)
	}
	start := starts[0].request
	got, err := start.ClaimOf("legion", key)
	if err != nil || got != token || start.PlanTask != "b" || start.Role != claim.RoleTester || start.Entry != entry ||
		start.Phase != phase.Testing || start.Task != work || !start.ResendEntry {
		t.Fatalf("after the migration, queued start = %+v for %s (%v); want the tester's resend of task b's entry %d under %s",
			start, got, err, entry, token)
	}
}

// The migration's resend of a held entry of an issue on its next change, on the issue's own branch,
// tells the role where its working copy starts (record.StartAt: the issue's branch, and the base
// and final head of the merge the next change starts from), as every phase task of such a next
// change does: no mark of a start at the branch is kept any more (store migration
// 20261222013829_branch_start_mark_removed), so the migration reads none. The control,
// not_a_next_change, is the same held entry of an issue on no next change: its resend names no
// start.
func TestAHeldEntryOfANextChangeIsResentWithItsStartThroughTheMigration(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		next bool
	}{
		{name: "next_change", next: true},
		{name: "not_a_next_change"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			heldEntryOfNextChange(t, tc.next)
		})
	}
}

// heldEntryOfNextChange seeds the held testing entry seedHeldEntryForUpgrade leaves, on its issue's
// next change at the held generation where next says so, migrates once, and reads the start queued.
func heldEntryOfNextChange(t *testing.T, next bool) {
	t.Helper()
	const base, head = "main", "0123456789abcdef0123456789abcdef01234567"
	ctx := t.Context()
	st := openHeldUpgradePredecessor(t)
	pool := st.Pool()
	held := seedHeldEntryForUpgrade(t, st)
	key, generation := held.Ref.Issue(), held.Ref.Generation()
	if next {
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `update issues set next_change=$2, next_change_start_number=41, next_change_start_base=$3,
				next_change_start_head=$4 where key=$1`, key, int64(generation), base, head)
			return err
		}); err != nil {
			t.Fatalf("put %s on its next change at generation %d: %v", key, generation, err)
		}
	}
	if held.Branch != claim.IssueBranch(key) {
		t.Fatalf("the predecessor's held run is on %q; want the issue's own branch %s", held.Branch, claim.IssueBranch(key))
	}

	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	starts := entryStartRows(t, pool, key)
	if len(starts) != 1 {
		t.Fatalf("after the migration, %s has %d ordinary queued starts; want one resend of entry %d", key, len(starts), held.Entry.Entry)
	}
	start := starts[0].request
	if start.Entry != held.Entry.Entry || !start.ResendEntry {
		t.Fatalf("after the migration, queued start = %+v; want the resend of entry %d", start, held.Entry.Entry)
	}
	if !next {
		if start.StartAt != nil {
			t.Fatalf("after the migration, the resend of %s, on no next change, names the start %+v; want none", key, *start.StartAt)
		}
		return
	}
	want := record.StartAt{Bookmark: claim.IssueBranch(key), Base: base, MergedHead: head}
	if start.StartAt == nil || *start.StartAt != want {
		t.Fatalf("after the migration, the resend of %s on its next change names the start %+v; want %+v", key, start.StartAt, want)
	}
}
