package admit

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func pauseTestProject(t *testing.T, pool *pgxpool.Pool, at time.Time) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(context.Background(), `insert into project_pauses (project, began_at, by_kind, reason)
		values ($1, $2, 'operator', 'the model provider is down') returning id`, testProject, at).Scan(&id); err != nil {
		t.Fatalf("pause %s: %v", testProject, err)
	}
	return id
}

func endTestPause(t *testing.T, pool *pgxpool.Pool, id int64, at time.Time) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `update project_pauses
		set ended_at = $2, ended_by_kind = 'operator', ended_by_session = '' where id = $1`, id, at); err != nil {
		t.Fatalf("resume %s: %v", testProject, err)
	}
}

func slottedKeys(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	var keys []string
	for _, slot := range slots(t, pool) {
		keys = append(keys, slot.Issue)
	}
	return keys
}

func TestAPausedProjectPromotesNothingUntilItsPauseEnds(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	behind, taken := seedConvergeRows(t, pool, convergeRows()[:1])
	seedWaiting(t, pool, "LEGION-99999033", "B")
	registerController(t, pool)
	admission := quiet(t, taken+1)
	held := slottedKeys(t, pool)

	pause := pauseTestProject(t, pool, fixedNow)
	tick(t, pool, admission, "paused-tick")
	applySweep(t, pool, admission, "paused-sweep")
	apply(t, pool, admission, "paused-fact", intake.DispatchIssue{Key: "LEGION-99999033", ResolvedRepo: "acme/widgets", Seq: 2,
		Type: "issue.updated", Status: "todo", Title: "LEGION-99999033", Rank: "B", HandedOver: handed}, engineStub{})

	if got := slottedKeys(t, pool); !slices.Equal(got, held) {
		t.Fatalf("slots while paused = %v, want %v alone: a paused project promotes nothing", got, held)
	}
	if got := issue(t, pool, "LEGION-99999033"); got.Status != "todo" {
		t.Fatalf("LEGION-99999033 stands %q while paused, want todo: it was promoted", got.Status)
	}
	for _, c := range behind {
		if starts := convergeStarts(t, pool, c.key); len(starts) != 0 {
			t.Fatalf("start rows of %s while paused = %+v, want none: a paused project sends no owed entry", c.key, starts)
		}
	}
	tickNoticeOf(t, pool, testProject)

	endTestPause(t, pool, pause, fixedNow)
	tick(t, pool, admission, "resumed-tick")
	if got := slottedKeys(t, pool); !slices.Equal(got, append(held, "LEGION-99999033")) {
		t.Fatalf("slots once the pause ended = %v, want %v and LEGION-99999033", got, held)
	}
	assertConverged(t, pool, behind)
}

func TestTheResumesPassPromotesAndQueuesNoTickNotice(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedWaiting(t, pool, "LEGION-99999033", "B")
	registerController(t, pool)
	admission := quiet(t, 1)
	pause := pauseTestProject(t, pool, fixedNow)
	apply(t, pool, admission, "paused-fact", intake.DispatchIssue{Key: "LEGION-99999033", ResolvedRepo: "acme/widgets", Seq: 2,
		Type: "issue.updated", Status: "todo", Title: "LEGION-99999033", Rank: "B", HandedOver: handed}, engineStub{})
	if got := slottedKeys(t, pool); len(got) != 0 {
		t.Fatalf("slots while paused = %v, want none", got)
	}

	endTestPause(t, pool, pause, fixedNow)
	if _, err := applyRankedFact(t, context.Background(), pool, "pause", "project-resumed", intake.ProjectResumed{},
		engineStub{}, admission); err != nil {
		t.Fatalf("apply the resume's pass: %v", err)
	}

	if got := slottedKeys(t, pool); !slices.Equal(got, []string{"LEGION-99999033"}) {
		t.Fatalf("slots after the resume's pass = %v, want LEGION-99999033: the pass promotes", got)
	}
	var ticks int
	if err := pool.QueryRow(context.Background(), `select count(*) from outbox
		where kind = 'controller_notice' and payload->>'kind' = 'tick'`).Scan(&ticks); err != nil {
		t.Fatalf("read the tick notices: %v", err)
	}
	if ticks != 0 {
		t.Fatalf("tick notices after the resume's pass = %d, want none: the resume wakes nobody by itself", ticks)
	}
}

func TestTheArchitectStalledArmsCountNoTimeAPauseHeldTheProject(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := migratedPool(t)
	registerController(t, pool)
	admission := quiet(t, 4)
	now := fixedNow
	admission.now = func() time.Time { return now }
	began, ended := fixedNow.Add(-2*time.Hour), fixedNow
	before := began.Add(-time.Minute)
	const unsent, unclaimed, failed = "LEGION-861", "LEGION-862", "LEGION-863"
	roots := []string{unsent, unclaimed, failed}

	fixture := architectWakeRoot(unsent)
	fixture.state, fixture.confirmed = supervise.StateSuspended, false
	fixture.admittedAt, fixture.raisedAt, fixture.queuedAt = before, before, before
	seedArchitectWakeRoot(t, pool, fixture)
	if _, err := pool.Exec(ctx, `update claims set suspended_by = $2 where token = $1`,
		string(architectToken(t, unsent)), string(supervise.SuspendedByReleased)); err != nil {
		t.Fatalf("record the architect of %s as stopped by the pause: %v", unsent, err)
	}
	admission.HoldForCatchUp(unsent)

	fixture = architectWakeRoot(unclaimed)
	fixture.claimed, fixture.task = false, false
	fixture.admittedAt, fixture.raisedAt = before, before
	seedArchitectWakeRoot(t, pool, fixture)

	fixture = architectWakeRoot(failed)
	fixture.state, fixture.task = supervise.StateFailed, false
	fixture.admittedAt, fixture.raisedAt = before, before
	seedArchitectWakeRoot(t, pool, fixture)
	inTx(t, pool, func(tx pgx.Tx) {
		row, err := record.NewOutboxRow(failed, record.SuperviseRequest{Op: "start", Tree: failed, Role: claim.RoleArchitect,
			Generation: architectWakeGeneration, Task: seededArchitectTask(failed), Entry: seededEntry}, before)
		if err != nil {
			t.Fatalf("build the architect start of %s: %v", failed, err)
		}
		if err := record.NewStore().Enqueue(ctx, tx, row); err != nil {
			t.Fatalf("queue the architect start of %s: %v", failed, err)
		}
	})
	dateStarts := func(root string, age time.Duration) {
		t.Helper()
		if _, err := pool.Exec(ctx, `update outbox set created_at = now() - make_interval(secs => $1) where issue = $2 and kind = 'supervise'`,
			age.Seconds(), root); err != nil {
			t.Fatalf("date the architect starts of %s %s before now: %v", root, age, err)
		}
	}
	dateStarts(failed, fixedNow.Sub(before))

	pause := pauseTestProject(t, pool, began)
	now = ended.Add(-time.Minute)
	for _, root := range roots {
		if arms := architectStallArmsOf(t, pool, admission, root); len(arms) != 0 {
			t.Errorf("the state's reading of %s while the project is paused names %v, want no arm: the pause stopped its architect", root, arms)
		}
	}

	endTestPause(t, pool, pause, ended)
	now = ended
	if _, err := applyRankedFact(t, ctx, pool, "pause", "project-resumed", intake.ProjectResumed{}, engineStub{}, admission); err != nil {
		t.Fatalf("apply the resume's pass: %v", err)
	}
	for _, root := range roots {
		if reasons := architectWakes(t, pool, root); len(reasons) != 0 {
			t.Fatalf("the architect wakes of %s after the resume's pass = %q, want none: the pause held the project for that time", root, reasons)
		}
	}

	assertArm := func(root string, want record.ArchitectStallArm) {
		t.Helper()
		if arms := architectStallArmsOf(t, pool, admission, root); !slices.Equal(arms, []record.ArchitectStallArm{want}) {
			t.Errorf("stall arms for %s = %v, want %s after the pause bound", root, arms, want)
		}
		assertNoArchitectWakes(t, pool, root)
	}

	now = ended.Add(pastTheHandshake)
	dateStarts(unclaimed, pastTheHandshake)
	applySweep(t, pool, admission, "after-the-pause-1")
	assertArm(unsent, record.ArchitectTookNothing)
	assertArm(unclaimed, record.ArchitectClaimUnreachable)
	assertArm(failed, record.ArchitectClaimUnreachable)
}

func TestTheTookNothingArmCountsNoTimeBeforeTheArchitectsLetOut(t *testing.T) {
	t.Parallel()
	began, ended := fixedNow.Add(-2*time.Hour), fixedNow
	before := began.Add(-time.Minute)
	now := ended.Add(10*time.Minute + 30*time.Second)
	for _, tc := range []struct {
		name                        string
		admitted, queued, lastReady time.Time
		state                       supervise.ClaimState
		want                        []record.ArchitectStallArm
		why                         string
	}{
		{
			name: "a launching claim whose task was queued before the pause", admitted: before, queued: before,
			state: supervise.StateLaunching, lastReady: began.Add(-5 * time.Minute),
			why: "the pacing has not let the architect's launch out, so no agent is up to take the task",
		},
		{
			name: "a launching claim whose task the resume's pass queued", admitted: ended, queued: ended.Add(5 * time.Second),
			state: supervise.StateLaunching,
			why:   "the start the resume's pass wrote queued the task while the launch waits in the pacing, so no agent is up to take it",
		},
		{
			name: "a ready claim whose agent was ready inside the bound", admitted: before, queued: before,
			state: supervise.StateReady, lastReady: now.Add(-9 * time.Minute),
			why: "the agent has been able to take the task for less than the bound",
		},
		{
			name: "a ready claim whose agent was ready past the bound", admitted: before, queued: before,
			state: supervise.StateReady, lastReady: now.Add(-11 * time.Minute), want: []record.ArchitectStallArm{record.ArchitectTookNothing},
			why: "the agent has been able to take the task for more than the bound and no turn confirmed it",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			registerController(t, pool)
			admission := quiet(t, 1)
			admission.now = func() time.Time { return now }
			endTestPause(t, pool, pauseTestProject(t, pool, began), ended)
			const root = "LEGION-880"
			fixture := architectWakeRoot(root)
			fixture.state, fixture.lastReady = tc.state, tc.lastReady
			fixture.admittedAt, fixture.raisedAt, fixture.queuedAt, fixture.confirmed = tc.admitted, tc.admitted, tc.queued, false
			seedArchitectWakeRoot(t, pool, fixture)

			if arms := architectStallArmsOf(t, pool, admission, root); !slices.Equal(arms, tc.want) {
				t.Fatalf("the state's reading of %s at the pause's end + 10m30s names the arms %v, want %v: %s", root, arms, tc.want, tc.why)
			}
			applySweep(t, pool, admission, "let-out-1")
			applySweep(t, pool, admission, "let-out-2")
			assertNoArchitectWakes(t, pool, root)
		})
	}
}

func TestTheEntrySweepsGateOwesNothingWhileTheProjectIsPaused(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 1)
	const root = "LEGION-870"
	seedArchitectSweepRoot(t, pool, architectSweepRoot(root))
	if !entrySweepGateOpens(t, pool, admission) {
		t.Fatalf("the gate over %s, whose architect is owed its entry, answers no while the project runs", root)
	}

	pause := pauseTestProject(t, pool, fixedNow)
	if entrySweepGateOpens(t, pool, admission) {
		t.Fatalf("the gate over %s answers yes while the project is paused: the sweep would apply a fact a minute that the "+
			"pass drops at once", root)
	}

	endTestPause(t, pool, pause, fixedNow.Add(time.Minute))
	if !entrySweepGateOpens(t, pool, admission) {
		t.Fatalf("the gate over %s answers no once the pause has ended: its architect is still owed its entry", root)
	}
}

func TestTheStalledTreeNoticeCountsNoTimeAPauseHeldTheProject(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 1)
	admission.UseStalledTreeNotice(6 * time.Hour)
	registerController(t, pool)
	const root = "LEGION-880"
	seedQuietRoot(t, pool, root, "Q", phase.Implementing)
	seedClaim(t, claimStore(t, pool), root, root, claim.RoleImplementer, supervise.StateIdle)
	settled := settleMovements(t, pool, root)

	pause := pauseTestProject(t, pool, settled.Add(30*time.Minute))
	admission.now = func() time.Time { return settled.Add(7 * time.Hour) }
	tick(t, pool, admission, "while-paused")
	if got := stalledNotices(t, pool); len(got) != 0 {
		t.Fatalf("the controller was told %#v while the project is paused, want nothing: the pause stopped every role of the tree", got)
	}
	resumed := settled.Add(7*time.Hour + time.Minute)
	endTestPause(t, pool, pause, resumed)

	admission.now = func() time.Time { return resumed.Add(time.Minute) }
	tick(t, pool, admission, "after-the-resume")
	if got := stalledNotices(t, pool); len(got) != 0 {
		t.Fatalf("the controller was told %#v at the first pass after the resume, want nothing: the pause held the project "+
			"for most of the tree's quiet time", got)
	}

	admission.now = func() time.Time { return resumed.Add(6*time.Hour + time.Minute) }
	tick(t, pool, admission, "past-the-bound-since-the-resume")
	got := stalledNotices(t, pool)
	if len(got) != 1 || got[0].issue != root || !strings.Contains(got[0].reason, "The tree has been quiet for 13.0 hours.") {
		t.Fatalf("the controller was told %#v once the bound had passed since the pause ended, want one notice of %s that "+
			"says how long the tree has been quiet", got, root)
	}
}
