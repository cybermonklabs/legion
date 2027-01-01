package daemon

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	planmodel "github.com/cybermonklabs/legion/packages/daemon/internal/plan"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
)

func TestAWorkerWhoseStepStillStandsRelaunchesAfterDeath(t *testing.T) {
	t.Parallel()
	const session = "ses-active-implementer"
	r := newLeftRig(t)
	r.implementingRecord()
	const text = "Keep implementing the change."
	token := r.token(leftRoot, claim.RoleImplementer)
	setPhaseTaskDeps(r.st, r.sup)
	task := newPhaseTaskFixture(t, r.st, r.runner, leftRoot, dispatch.WorkflowTask{
		ID: "build", Role: "implementer", Agent: "implementer", Type: "implementation", Repository: "acme/widgets", Text: text})
	r.bringUp(token, session)
	first := task.give(1, session)
	machine := r.machine(token)
	r.must(token, supervise.StreamTurnStart{Claim: token, DeliveryID: first.BindingID})
	if got := machine.Claim(); got.State != supervise.StateWorking {
		t.Fatalf("implementer is %s, want it in the task's turn before its death", got.State)
	}

	calls := len(r.rt.Calls())
	r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
	r.must(token, supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *machine.Claim().Locator, Kind: runtime.Gone, At: time.Now()}})
	if p := machine.Claim().Pending; p == nil || p.ID != first.BindingID || !p.Interrupted {
		t.Fatalf("after death the worker holds %+v, want its interrupted delivery %s until reconciliation", p, first.BindingID)
	}
	task.relaunch(first)
	r.bringUp(token, session)
	notice := task.retireRelaunchNotice()
	second := task.give(2, session)
	task.reconcile()
	if launched := launchesSince(r.rt, token, calls); len(launched) != 1 || launched[0].Method != "Resume" ||
		launched[0].Spec.ResumeSessionID != session || launched[0].Spec.ResumeSessionFile != leftSessionFile(session) {
		t.Fatalf("the active implementer launched %+v, want one resume of %s", launched, session)
	}
	if second.Attempt != first.Attempt || second.Task != first.Task || second.BindingID == first.BindingID {
		t.Fatalf("after death launch %+v replaced %+v, want a new delivery for the same task attempt", second, first)
	}
	wantPhaseTaskPrompts(t, r.conns[token].Conn, text, notice, first, second)
	if rows := startRowsOf(t, r.pool, leftRoot); len(rows) != 0 {
		t.Errorf("the returning implementer's issue has legacy starts: %v", rows)
	}
}

func TestAChildrenHoldAfterAnEndedRunStartsItsPlaceThroughTheMigration(t *testing.T) {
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
	branch := claim.IssueBranch(key)
	version := record.PlanVersion{Issue: key, Generation: generation, Version: 1, Source: record.PlanSourceOwner,
		ArtifactID: "one-task-plan", GivenBy: mustClaimToken(t, key, claim.RoleArchitect), GivenAt: time.Now().UTC().Truncate(time.Microsecond)}
	tasks := []record.PlanTask{{Issue: key, Generation: generation, Task: task, PlanVersion: 1, BlockText: "Make the change.",
		State: record.TaskRunning, Place: record.TaskPlace{Kind: kind}, Branch: branch}}
	steps := []record.PlanStep{
		{Issue: key, Generation: generation, Task: task, Position: 1, Role: "implementer", Type: "implementation"},
		{Issue: key, Generation: generation, Task: task, Position: 2, Role: "tester", Type: "testing"},
	}
	status := workflow.PhaseStatus(at)
	run := legacyStepRun{Kind: kind, Step: record.PlanStep{Task: task}, Claim: token, Starts: 1,
		StartedAt: version.GivenAt, Mark: record.RunEnded, Entry: record.RunEntry{Entry: 2, Task: work, Given: work, From: phase.Testing}}
	if kind == record.PlaceRetro {
		run.Step.Type = steps[0].Type
	}
	markAt, holdAt := run.StartedAt.Add(time.Second), run.StartedAt.Add(2*time.Second)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := seedLegacyBootIssue(ctx, tx, heldPredecessorRecords{records}, record.Issue{Key: key, Project: "LEGION", Tree: key, Title: "a held terminal place",
			Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Generation: generation,
			Status: status, DispatchStatus: status, HandedOver: true, Phase: phase.Admitted}); err != nil {
			return err
		}
		if err := putLegacyPlan(ctx, tx, version, tasks, steps); err != nil {
			return err
		}
		if kind == record.PlaceMerge {
			if err := putLegacyOpenPullRequest(ctx, tx, record.PullRequest{Issue: key, Repo: "acme/widgets",
				Number: 44, Branch: branch, Base: "main", HeadSHA: "head-44", Failing: []string{}}); err != nil {
				return err
			}
			run.PullRequest = &record.RunPullRequest{Repo: "acme/widgets", Number: 44}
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
		if err := putLegacyStepRun(ctx, tx, version, branch, run); err != nil {
			return err
		}
		if marked {
			if _, err := tx.Exec(ctx, `insert into processed_events (source, event_id, processed_at) values ('retro-held-entered', $1, $2)`,
				fmt.Sprintf("%s:%d:%s:%d", key, generation, task, run.Starts), markAt); err != nil {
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
		_, err := tx.Exec(ctx, `insert into issue_holds(issue,held_at) values ($1,$2)`, key, holdAt)
		return err
	}); err != nil {
		t.Fatalf("load the predecessor's %s held for its children after an ended run: %v", kind, err)
	}
	read := func() (state, hold, place, wait, issuePhase, waitStart string, since time.Time, effect int64, runs int) {
		t.Helper()
		if err := pool.QueryRow(ctx, `select t.state, t.hold_reason, t.running_kind, t.step_wait, i.phase,
			coalesce(i.children_wait_start, ''), coalesce(t.step_wait_since, 'epoch'::timestamptz), t.agent_wait_effect,
			(select count(*) from step_starts s where s.issue=i.key and s.run='ended' and s.kind=t.running_kind)
			from issues i join plan_tasks t on (t.issue, t.generation) = (i.key, i.generation)
			where i.key=$1 and t.task=$2`, key, task).
			Scan(&state, &hold, &place, &wait, &issuePhase, &waitStart, &since, &effect, &runs); err != nil {
			t.Fatalf("read %s, task %s, its wait and the issue's wait on its children: %v", key, task, err)
		}
		return
	}
	state, hold, place, wait, issuePhase, waitStart, _, effect, runs := read()
	if state != "held" || hold != "children" || place != kind || wait != "" || effect != 0 || issuePhase != "held" || waitStart != "" || runs != 1 {
		t.Fatalf("predecessor task %s for %q at %s waiting for %q (mark %d), issue %s, wait on the children %q, %d ended runs there; want held for its children at %s with no wait, its one ended run and the issue held",
			state, hold, place, wait, effect, issuePhase, waitStart, runs, kind)
	}
	if starts := entryStartRows(t, pool, key); len(starts) != 0 {
		t.Fatalf("the predecessor queued %d starts for %s; want none", len(starts), key)
	}

	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	state, hold, place, wait, issuePhase, waitStart, since, effect, _ := read()
	if state != "running" || hold != "" || place != kind {
		t.Fatalf("after the migration, task %s is %s for %q at %s; want it released to running at %s", task, state, hold, place, kind)
	}
	if waitStart != "" || issuePhase != string(at) {
		t.Fatalf("after the migration, %s stands %s with a wait on its children holding the start of %q; want %s and no wait on the children",
			key, issuePhase, waitStart, at)
	}
	var obligations, points int
	var subject string
	var episode int64
	if err := pool.QueryRow(ctx, `select count(*), coalesce(min(l.subject) filter (where l.kind='start'), ''),
		coalesce(min(l.episode) filter (where l.kind='start'), 0)
		from core_live_obligations l where l.core='workflow' and l.issue=$1`, key).Scan(&obligations, &subject, &episode); err != nil {
		t.Fatalf("read the obligations of %s: %v", key, err)
	}
	if err := pool.QueryRow(ctx, `select count(*) from outbox where kind='core_point' and issue=$1
		and payload->'obligation' @> jsonb_build_object('kind','start','subject',$2::text,'episode',$3::bigint)`,
		key, subject, episode).Scan(&points); err != nil {
		t.Fatalf("read the points of %s: %v", subject, err)
	}
	if wait != "agent" || !since.Equal(holdAt) || effect <= 0 || effect != episode || obligations != 1 || points != 0 ||
		!strings.HasPrefix(subject, key+"/"+task+"/") || !strings.HasSuffix(subject, "/"+string(role)+"/agent-wait") {
		t.Fatalf("after the migration, task %s waits for %q since %v with mark %d; %s has %d obligations, the start %q at episode %d with %d points; want the %s's start of its %s waiting for its agent since %v on that one start obligation, with no point",
			task, wait, since, effect, key, obligations, subject, episode, points, role, kind, holdAt)
	}
	if starts := entryStartRows(t, pool, key); len(starts) != 0 {
		t.Fatalf("after the migration, %s has %d ordinary queued starts, the first %+v; want none before its agent is handed on", key, len(starts), starts[0].request)
	}
	requireImportKeepsAgentWait(t, pool, key, task, subject, episode)
	bootAndHandOnAgents(t, pool, key, time.Now().UTC())
	if starts := entryStartRows(t, pool, key); len(starts) != 0 {
		t.Fatalf("after the boot and the hand-on of its free agent, %s has %d ordinary queued starts, the first %+v; want none: Dispatch starts the agents of an issue its import holds",
			key, len(starts), starts[0].request)
	}
	_, _, _, wait, issuePhase, _, since, effect, _ = read()
	if wait != "agent" || effect != episode || !since.Equal(holdAt) || issuePhase != string(at) {
		t.Fatalf("after the boot and the hand-on, task %s waits for %q since %v with mark %d and %s stands %s; want the captured wait for its agent since %v at episode %d and %s where it stood",
			task, wait, since, effect, key, issuePhase, holdAt, episode, at)
	}
}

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
	branchA, branchB := claim.IssueBranch(key), claim.TaskBranch(key, "b")
	tasks := []record.PlanTask{{Issue: key, Generation: generation, Task: "a", PlanVersion: 1, BlockText: "Implement task a.",
		State: record.TaskRunning, Place: at(1), Branch: branchA}}
	steps := []record.PlanStep{step("a", 1, "implementer", "implementation"), step("a", 2, "tester", "testing")}
	held := "a"
	if beside {
		tasks = append(tasks,
			record.PlanTask{Issue: key, Generation: generation, Task: "b", PlanVersion: 1, BlockText: "Implement task b.",
				State: record.TaskRunning, Place: at(2), Branch: branchB},
			record.PlanTask{Issue: key, Generation: generation, Task: "z", PlanVersion: 1, BlockText: "Review a and b.",
				Needs: []string{"a", "b"}, State: record.TaskWaiting})
		steps = append(steps, step("b", 1, "implementer", "implementation"), step("b", 2, "tester", "testing"),
			step("z", 1, "implementer", "implementation"), step("z", 2, "reviewer", "review"))
		held = "b"
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := seedLegacyBootIssue(ctx, tx, heldPredecessorRecords{records}, record.Issue{Key: key, Project: "LEGION", Tree: key, Title: "a wait beside a hold",
			Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Generation: generation,
			Status: "in_progress", HandedOver: true, Phase: phase.Admitted}); err != nil {
			return err
		}
		if err := putLegacyPlan(ctx, tx, version, tasks, steps); err != nil {
			return err
		}
		if err := putLegacyStepRun(ctx, tx, version, branchA, legacyStepRun{
			Step: steps[0], Claim: mustClaimToken(t, key, claim.RoleImplementer), Starts: 1, StartedAt: now, Mark: record.RunEnded,
		}); err != nil {
			return err
		}
		if beside {
			if err := putLegacyStepRun(ctx, tx, version, branchB, legacyStepRun{
				Step: steps[3], Claim: token, Starts: 1, StartedAt: now, Mark: record.RunOpen,
				Entry: record.RunEntry{Entry: entry, Task: work, Given: work, From: phase.Implementing},
			}); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `update plan_tasks set state='held', hold_reason=''
			where issue=$1 and generation=$2 and task=$3`, key, generation, held); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update issues set phase='awaiting_children', held_from=null, hold_reason=null,
			children_wait_start='implementing', children_wait_owner='a', children_wait_task='Continue task a.',
			children_wait_reason='these Dispatch children of LEGION-421 were open: LEGION-422 (todo)',
			children_wait_since=$3, children_wait_children=array['LEGION-422']
			where key=$1 and generation=$2`, key, generation, now)
		return err
	}); err != nil {
		t.Fatalf("load the predecessor's wait on the children beside a held task: %v", err)
	}
	if beside {
		putFailedClaimAsMain(t, pool, failedClaimAsMain{token: token, key: key, role: claim.RoleTester, generation: int64(generation),
			given: int64(entry)}, now)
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
