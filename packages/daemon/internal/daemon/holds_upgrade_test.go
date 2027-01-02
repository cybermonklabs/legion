package daemon

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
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
			_, err := tx.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, created_at, lease_token, lease_until)
				values ('supervise', $1, $2::jsonb, $3, $4, $5, now(), '', null)`,
				row.Issue, string(row.Payload), row.Attempts, row.NextAt, row.LastError)
			return err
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
		var refusals int
		if err := pool.QueryRow(ctx, `select refusals from outbox where id=$1`, queuedID).Scan(&refusals); err != nil || refusals != 0 {
			t.Fatalf("before boot %d, retained start %d has refusal count %d, error %v; want zero", boot, queuedID, refusals, err)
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

func heldEntryWithPhasesRow(t *testing.T, completed bool) {
	t.Helper()
	const key, task, role = "LEGION-208", "default", claim.RoleImplementer
	const generation, place, entry = 1, 2, 1
	const work = "Implement the revised behavior."
	ctx := t.Context()
	st := openHeldUpgradePredecessor(t)
	pool := st.Pool()
	token := mustClaimToken(t, key, role)
	now := time.Now().UTC()
	version := record.PlanVersion{Issue: key, Generation: generation, Version: 1, Source: record.PlanSourceOwner,
		ArtifactID: "default-plan", GivenBy: mustClaimToken(t, key, claim.RoleArchitect), GivenAt: now}
	branch := claim.IssueBranch(key)
	tasks := []record.PlanTask{{Issue: key, Generation: generation, Task: task, PlanVersion: 1,
		BlockText: work, State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: place}, Branch: branch}}
	steps := []record.PlanStep{
		{Issue: key, Generation: generation, Task: task, Position: 1, Role: "planner", Type: "planning"},
		{Issue: key, Generation: generation, Task: task, Position: place, Role: string(role), Type: "implementation"},
		{Issue: key, Generation: generation, Task: task, Position: 3, Role: "tester", Type: "testing"},
	}
	visits := []legacyStepRun{
		{Step: steps[0], Claim: mustClaimToken(t, key, claim.RolePlanner), Starts: 1, StartedAt: now.Add(-5 * time.Minute), Mark: record.RunEnded},
		{Step: steps[1], Claim: token, Starts: 1, StartedAt: now.Add(-4 * time.Minute), Mark: record.RunEnded},
		{Step: steps[1], Claim: token, Starts: 2, Entry: record.RunEntry{Entry: entry, Task: work, Given: work, From: phase.Planning},
			StartedAt: now, Mark: record.RunOpen},
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := putLegacyPlan(ctx, tx, version, tasks, steps); err != nil {
			return err
		}
		for _, visit := range visits {
			if err := putLegacyStepRun(ctx, tx, version, branch, visit); err != nil {
				return err
			}
		}
		issue := record.Issue{Key: key, Project: "LEGION", Tree: key, Title: task,
			Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Generation: generation,
			Status: "in_progress", HandedOver: true, Phase: phase.Implementing}
		if err := putHeldPredecessorIssue(ctx, tx, issue); err != nil {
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
		if _, err := tx.Exec(ctx, `insert into phases (issue, role, claim, handoff_commit, verdict, step_task, step_place)
			values ($1, $2, $3, '', '', $4, $5)`, key, string(role), string(token), task, place); err != nil {
			return err
		}
		if completed {
			_, err := tx.Exec(ctx, `update phases set completed_at=$5 where (issue, role, step_task, step_place)=($1, $2, $3, $4)`,
				key, string(role), task, place, now.Add(-time.Hour))
			return err
		}
		return nil
	}); err != nil {
		t.Fatalf("load the predecessor's held implementing step: %v", err)
	}
	putFailedClaimAsMain(t, pool, failedClaimAsMain{token: token, key: key, role: role, generation: int64(generation), given: int64(entry)}, now)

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
	held := predecessorEntryRun(t, st, key, role)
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

func stoppedTaskCopy(t *testing.T, heldFrom phase.Phase, reason string, bAtStep bool, want [3]string, wantB string, starts int) {
	t.Helper()
	const key, work = "LEGION-412", "Test task b's revised behavior."
	const generation, entry = 1, 2
	ctx := t.Context()
	st := openHeldUpgradePredecessor(t)
	pool := st.Pool()
	implementer := mustClaimToken(t, key, claim.RoleImplementer)
	tester := mustClaimToken(t, key, claim.RoleTester)
	now := time.Now().UTC()
	version := record.PlanVersion{Issue: key, Generation: generation, Version: 1, Source: record.PlanSourceOwner,
		ArtifactID: "two-task-plan", GivenBy: mustClaimToken(t, key, claim.RoleArchitect), GivenAt: now}
	bPlace, bState := record.TaskPlace{}, record.TaskWaiting
	aBranch, bBranch := claim.IssueBranch(key), ""
	if bAtStep {
		bPlace, bState = record.TaskPlace{Kind: record.PlaceStep, Position: 2}, record.TaskRunning
		aBranch, bBranch = claim.TaskBranch(key, "a"), claim.IssueBranch(key)
	}
	tasks := []record.PlanTask{
		{Issue: key, Generation: generation, Task: "a", PlanVersion: 1, BlockText: "Implement task a.", State: record.TaskRunning,
			Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}, Branch: aBranch},
		{Issue: key, Generation: generation, Task: "b", PlanVersion: 1, BlockText: work, State: bState, Place: bPlace, Branch: bBranch},
		{Issue: key, Generation: generation, Task: "c", PlanVersion: 1, BlockText: "Merge tasks a and b.", Needs: []string{"a", "b"},
			State: record.TaskWaiting},
	}
	steps := []record.PlanStep{
		{Issue: key, Generation: generation, Task: "a", Position: 1, Role: "implementer", Type: "implementation"},
		{Issue: key, Generation: generation, Task: "b", Position: 1, Role: "implementer", Type: "implementation"},
		{Issue: key, Generation: generation, Task: "b", Position: 2, Role: "tester", Type: "testing"},
		{Issue: key, Generation: generation, Task: "c", Position: 1, Role: "implementer", Type: "implementation"},
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := putLegacyPlan(ctx, tx, version, tasks, steps); err != nil {
			return err
		}
		issue := record.Issue{Key: key, Project: "LEGION", Tree: key, Title: "two tasks",
			Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Generation: generation,
			Status: "in_progress", HandedOver: true, Phase: phase.Implementing}
		if err := putHeldPredecessorIssue(ctx, tx, issue); err != nil {
			return err
		}
		if err := putLegacyStepRun(ctx, tx, version, aBranch, legacyStepRun{
			Step: steps[0], Claim: implementer, Starts: 1, StartedAt: now, Mark: record.RunEnded,
		}); err != nil {
			return err
		}
		if bAtStep {
			if err := putLegacyStepRun(ctx, tx, version, bBranch, legacyStepRun{
				Step: steps[2], Claim: tester, Starts: 1, StartedAt: now, Mark: record.RunOpen,
				Entry: record.RunEntry{Entry: entry, Task: work, Given: work, From: phase.Implementing},
			}); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `update plan_tasks set state='stopped', stopped_reason='the owner stopped task a'
			where issue=$1 and generation=$2 and task='a'`, key, generation); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update plan_tasks set state='held', hold_reason=''
			where issue=$1 and generation=$2 and task='b'`, key, generation); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update issues set phase='held', held_from=$2, hold_reason=nullif($3,'')
			where key=$1 and generation=$4`, key, string(heldFrom), reason, generation)
		return err
	}); err != nil {
		t.Fatalf("load the predecessor's stopped and held tasks: %v", err)
	}
	if bAtStep {
		putFailedClaimAsMain(t, pool, failedClaimAsMain{token: tester, key: key, role: claim.RoleTester, generation: int64(generation)}, now)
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

func stoppedTaskAtNoActCopy(t *testing.T, originUnknown bool, want [3]string) {
	t.Helper()
	const key = "LEGION-413"
	const generation = 1
	ctx := t.Context()
	st := openHeldUpgradePredecessor(t)
	pool := st.Pool()
	version := record.PlanVersion{Issue: key, Generation: generation, Version: 1, Source: record.PlanSourceOwner,
		ArtifactID: "two-task-plan", GivenBy: mustClaimToken(t, key, claim.RoleArchitect), GivenAt: time.Now().UTC()}
	tasks := []record.PlanTask{
		{Issue: key, Generation: generation, Task: "a", PlanVersion: 1, BlockText: "Implement task a.", State: record.TaskWaiting},
		{Issue: key, Generation: generation, Task: "b", PlanVersion: 1, BlockText: "Implement task b.", State: record.TaskWaiting},
		{Issue: key, Generation: generation, Task: "c", PlanVersion: 1, BlockText: "Merge tasks a and b.", Needs: []string{"a", "b"},
			State: record.TaskWaiting},
	}
	steps := []record.PlanStep{
		{Issue: key, Generation: generation, Task: "a", Position: 1, Role: "implementer", Type: "implementation"},
		{Issue: key, Generation: generation, Task: "b", Position: 1, Role: "implementer", Type: "implementation"},
		{Issue: key, Generation: generation, Task: "c", Position: 1, Role: "implementer", Type: "implementation"},
	}
	heldFrom := any("admitted")
	if originUnknown {
		heldFrom = nil
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := putLegacyPlan(ctx, tx, version, tasks, steps); err != nil {
			return err
		}
		issue := record.Issue{Key: key, Project: "LEGION", Tree: key, Title: "two tasks",
			Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Generation: generation,
			Status: "in_progress", HandedOver: true, OwnState: record.IssueAdmitted, Phase: phase.Admitted}
		if err := putHeldPredecessorIssue(ctx, tx, issue); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update plan_tasks set state='stopped', stopped_reason='the owner stopped task a', hold_origin_unknown=$3
			where issue=$1 and generation=$2 and task='a'`, key, generation, originUnknown); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update plan_tasks set state='held', hold_reason=''
			where issue=$1 and generation=$2 and task='b'`, key, generation); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update issues set phase='held', held_from=$2, hold_reason=null where key=$1 and generation=$3`,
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

func heldUpgradeStartSnapshot(t *testing.T, pool *store.Pool, id int64) string {
	t.Helper()
	var snapshot string
	if err := pool.QueryRow(t.Context(), `select (jsonb_build_object('refusals', 0, 'send_fault', null, 'first_reading', null, 'task_check_failure', null, 'first_attempt_at', null) ||
		(to_jsonb(o) - 'write_mark'))::text from outbox o where id=$1`, id).Scan(&snapshot); err != nil {
		t.Fatalf("read start %d: %v", id, err)
	}
	return snapshot
}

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

func unenteredHeldStep(t *testing.T, place int, at phase.Phase, role claim.Role) {
	t.Helper()
	const key, task = "LEGION-414", "default"
	const generation = 1
	ctx := t.Context()
	st := openHeldUpgradePredecessor(t)
	pool := st.Pool()
	version := record.PlanVersion{Issue: key, Generation: generation, Version: 1, Source: record.PlanSourceOwner,
		ArtifactID: "one-task-plan", GivenBy: mustClaimToken(t, key, claim.RoleArchitect), GivenAt: time.Now().UTC()}
	tasks := []record.PlanTask{{Issue: key, Generation: generation, Task: task, PlanVersion: 1, BlockText: "Make the change.",
		State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: place}, Branch: claim.IssueBranch(key)}}
	steps := []record.PlanStep{
		{Issue: key, Generation: generation, Task: task, Position: 1, Role: "implementer", Type: "implementation"},
		{Issue: key, Generation: generation, Task: task, Position: 2, Role: "tester", Type: "testing"},
	}
	status := workflow.PhaseStatus(at)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := putLegacyPlan(ctx, tx, version, tasks, steps); err != nil {
			return err
		}
		issue := record.Issue{Key: key, Project: "LEGION", Tree: key, Title: "one task",
			Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Generation: generation,
			Status: status, DispatchStatus: status, HandedOver: true, OwnState: record.IssueAdmitted, Phase: phase.Admitted}
		if err := putHeldPredecessorIssue(ctx, tx, issue); err != nil {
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
		_, err := tx.Exec(ctx, `insert into issue_holds(issue,held_at) values ($1,now() - interval '1 hour')`, key)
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
	standing := func() string {
		t.Helper()
		var row string
		if err := pool.QueryRow(ctx, `select row(t.state, t.running_kind, t.step_wait, t.step_wait_since, t.agent_wait_effect, i.phase)::text
			from plan_tasks t join issues i on (i.key, i.generation) = (t.issue, t.generation)
			where t.issue=$1 and t.task=$2`, key, task).Scan(&row); err != nil {
			t.Fatalf("read where task %s of %s stands: %v", task, key, err)
		}
		return row
	}
	requireStagedTaskImport(t, pool, key)
	migrated := standing()
	bootAndHandOnAgents(t, pool, key, time.Now().UTC())
	if starts := entryStartRows(t, pool, key); len(starts) != 0 {
		t.Fatalf("after the migration, the boot and the hand-on of its free agent, %s has %d ordinary queued starts, the first %+v; want no start of the %s's step %d: Dispatch starts the agents of an issue its import holds",
			key, len(starts), starts[0].request, role, place)
	}
	if got := standing(); got != migrated {
		t.Fatalf("the boot and the hand-on moved task %s of %s from %s to %s; want it where the migration left it", task, key, migrated, got)
	}
}

func TestAHeldAgentWaitAfterACompletedVisitGetsItsHeldStartThroughTheMigration(t *testing.T) {
	t.Parallel()
	const key, task, role = "LEGION-419", "default", claim.RoleTester
	const generation, place = 1, 2
	const work = "Test the change."
	ctx := t.Context()
	st := openHeldUpgradePredecessor(t)
	pool := st.Pool()
	token := mustClaimToken(t, key, role)
	version := record.PlanVersion{Issue: key, Generation: generation, Version: 1, Source: record.PlanSourceOwner,
		ArtifactID: "one-task-plan", GivenBy: mustClaimToken(t, key, claim.RoleArchitect), GivenAt: time.Now().UTC()}
	branch := claim.IssueBranch(key)
	tasks := []record.PlanTask{{Issue: key, Generation: generation, Task: task, PlanVersion: 1, BlockText: "Make the change.",
		State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: place}, Branch: branch}}
	steps := []record.PlanStep{
		{Issue: key, Generation: generation, Task: task, Position: 1, Role: "implementer", Type: "implementation"},
		{Issue: key, Generation: generation, Task: task, Position: place, Role: string(role), Type: "testing"},
	}
	status := workflow.PhaseStatus(phase.Testing)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		issue := record.Issue{Key: key, Project: "LEGION", Tree: key, Title: "a held agent wait",
			Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Generation: generation,
			Status: status, DispatchStatus: status, HandedOver: true, OwnState: record.IssueAdmitted, Phase: phase.Admitted}
		if err := putHeldPredecessorIssue(ctx, tx, issue); err != nil {
			return err
		}
		if err := putLegacyPlan(ctx, tx, version, tasks, steps); err != nil {
			return err
		}
		if err := putLegacyStepRun(ctx, tx, version, branch, legacyStepRun{
			Step: steps[1], Claim: token, Starts: 1, StartedAt: time.Now().UTC(), Mark: record.RunOpen,
			Entry: record.RunEntry{Entry: 1, Task: work, Given: work, From: phase.Implementing},
		}); err != nil {
			return err
		}
		var started time.Time
		if err := tx.QueryRow(ctx, `update step_starts set run = 'ended' where issue = $1 and generation = $2
			and task = $3 and kind = 'step' and place = $4 and role = $5 and run = 'open' returning started_at`,
			key, generation, task, place, role).Scan(&started); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into phases (issue, role, claim, handoff_commit, verdict, step_task, step_place)
			values ($1, $2, $3, '', '', $4, $5)`, key, string(role), string(token), task, place); err != nil {
			return err
		}
		completed, waited := started.Add(time.Second), started.Add(2*time.Second)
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
		_, err := tx.Exec(ctx, `insert into issue_holds(issue,held_at) values ($1,$2)`, key, waited)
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
	if state != "running" || wait != "agent" || effect <= 0 || effect != episode || obligations != 1 || points != 0 {
		t.Fatalf("after the migration, task %s waits for %q with mark %d, start obligation %s at episode %d, %d obligations and %d of its points; want running, waiting for its agent on that obligation, with no point",
			state, wait, effect, subject, episode, obligations, points)
	}
	if starts := entryStartRows(t, pool, key); len(starts) != 0 {
		t.Fatalf("after the migration, %s has %d ordinary queued starts; want none before its agent is handed on", key, len(starts))
	}
	requireImportKeepsAgentWait(t, pool, key, task, subject, episode)
	bootAndHandOnAgents(t, pool, key, time.Now().UTC())
	if starts := entryStartRows(t, pool, key); len(starts) != 0 {
		t.Fatalf("after the boot and the hand-on of its free agent, %s has %d ordinary queued starts, the first %+v; want no start of the %s's step %d: Dispatch starts the agents of an issue its import holds",
			key, len(starts), starts[0].request, role, place)
	}
	if after, afterWait, afterEffect, afterEpisode, _, _ := read(); after != "running" || afterWait != "agent" || afterEffect != effect || afterEpisode != episode {
		t.Fatalf("after the boot and the hand-on, task %s is %s waiting for %q with mark %d on episode %d; want it running on the captured wait for its agent, mark %d on episode %d",
			task, after, afterWait, afterEffect, afterEpisode, effect, episode)
	}
}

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
	want := record.StartAt{Bookmark: claim.IssueBranch(key), Base: base}
	if start.StartAt == nil || *start.StartAt != want {
		t.Fatalf("after the migration, the resend of %s on its next change names the start %+v; want %+v", key, start.StartAt, want)
	}
}

func requireStagedTaskImport(t *testing.T, pool *store.Pool, issue string) {
	t.Helper()
	var staged int
	if err := pool.QueryRow(t.Context(), `select count(*) from task_workflow_imports m
		join issues i on (i.key, i.project) = (m.issue, m.project) where m.issue = $1`, issue).Scan(&staged); err != nil || staged != 1 {
		t.Fatalf("%s has %d task workflow imports in its own project (%v), want the one the upgrade stages", issue, staged, err)
	}
}

func requireImportKeepsAgentWait(t *testing.T, pool *store.Pool, issue, task, subject string, episode int64) {
	t.Helper()
	requireStagedTaskImport(t, pool, issue)
	var keptWait, keptStart bool
	if err := pool.QueryRow(t.Context(), `select
		coalesce(bool_or(m.legacy->'tasks' @> jsonb_build_array(jsonb_build_object('task', $2::text, 'step_wait', 'agent', 'agent_wait_effect', $4::bigint))), false),
		coalesce(bool_or(m.legacy->'live_obligations' @> jsonb_build_array(jsonb_build_object('kind', 'start', 'subject', $3::text, 'episode', $4::bigint))), false)
		from task_workflow_imports m join issues i on (i.key, i.project) = (m.issue, m.project) where m.issue = $1`,
		issue, task, subject, episode).Scan(&keptWait, &keptStart); err != nil || !keptWait || !keptStart {
		t.Fatalf("the import of %s captured %s's agent wait %t and its start %s at episode %d %t (%v), want both", issue, task, keptWait, subject, episode, keptStart, err)
	}
}
