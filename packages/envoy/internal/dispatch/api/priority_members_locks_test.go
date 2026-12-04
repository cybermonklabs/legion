package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/testwait"
)

func newPriorityMembersRaceRig(t *testing.T, options testServerOptions) *dependencyRaceRig {
	t.Helper()
	rig := newDependencyRaceRigOn(t, options)
	var earlier bool
	if err := rig.database.Pool.QueryRow(t.Context(), `select exists (
		select 1 from server_processes where dependency_lock_protocol = 0
	)`).Scan(&earlier); err != nil || earlier {
		t.Fatalf("read the fleet: earlier build present=%t, error=%v; want only this protocol", earlier, err)
	}

	// Reuse the rig's armed issue keys, but save the barrier from the first event instead of
	// taking it there. Take it inside the recompute, after its INSERT reads and writes rows.
	// An AFTER STATEMENT trigger fires even when the recompute found no members to insert.
	if _, err := rig.database.Pool.Exec(t.Context(), fmt.Sprintf(`
		create or replace function dependency_test_park() returns trigger language plpgsql as $$
		declare armed_id integer;
		begin
			select id into armed_id from dependency_test_arms where issue_key = new.issue_key;
			if found and nullif(current_setting('dependency_test.members_arm', true), '') is null then
				perform set_config('dependency_test.members_arm', armed_id::text, true);
			end if;
			return new;
		end $$;
		create function dependency_test_park_members() returns trigger language plpgsql as $$
		declare armed_id integer := nullif(current_setting('dependency_test.members_arm', true), '')::integer;
		begin
			if armed_id is not null then
				perform pg_advisory_xact_lock_shared(%d, armed_id);
			end if;
			return null;
		end $$;
		create trigger dependency_test_park_members after insert on priority_members
		for each statement execute function dependency_test_park_members();
	`, dependencyBarrierNamespace)); err != nil {
		t.Fatalf("install priority members recompute barrier: %v", err)
	}
	return rig
}

type priorityMembersWrite struct {
	key       string
	request   dependencyWriteRequest
	status    int
	rawParent string
}

func priorityMembersPatch(key string, fields map[string]any) priorityMembersWrite {
	return priorityMembersWrite{key: key, request: dependencyPatch("v1", key, fields), status: http.StatusOK}
}

func priorityMembersCreate(t *testing.T, rig *dependencyRaceRig, project string, fields map[string]any) priorityMembersWrite {
	t.Helper()
	key := nextDependencyIssueKey(t, rig, project)
	fields["title"], fields["force"] = "A new priority member", true
	return priorityMembersWrite{key: key, request: dependencyCreate("v1", project, key, fields), status: http.StatusCreated}
}

type priorityMembersRace struct {
	t       *testing.T
	ctx     context.Context
	rig     *dependencyRaceRig
	running sync.WaitGroup
}

func newPriorityMembersRace(t *testing.T, rig *dependencyRaceRig) *priorityMembersRace {
	ctx, cancel := context.WithCancel(testwait.Context(t))
	race := &priorityMembersRace{t: t, ctx: ctx, rig: rig}
	// armDependencyWrite releases its transactions first, even if an assertion fails.
	t.Cleanup(func() {
		cancel()
		race.running.Wait()
	})
	return race
}

type priorityMembersCall struct {
	barrier dependencyBarrier
	call    *runningDependencyWrite
	key     string
	check   func()
}

func (r *priorityMembersRace) start(write priorityMembersWrite) priorityMembersCall {
	r.t.Helper()
	barrier := armDependencyWrite(r.t, r.ctx, r.rig, write.key)
	if write.rawParent == "" {
		call := startDependencyWrite(r.t, r.ctx, r.rig, write.request, &r.running)
		return priorityMembersCall{barrier, call, write.key, func() {
			if call.answer.Code != write.status {
				r.t.Fatalf("%s %s answered %d; want %d: %s", write.request.method, write.request.route, call.answer.Code, write.status, call.answer.Body)
			}
		}}
	}

	call := &runningDependencyWrite{done: make(chan struct{})}
	var err error
	r.running.Go(func() {
		defer close(call.done)
		err = r.rawMove(write, barrier.id)
	})
	return priorityMembersCall{barrier, call, write.key, func() {
		if err != nil {
			r.t.Fatalf("raw move of %s to %s: %v", write.key, write.rawParent, err)
		}
	}}
}

func (r *priorityMembersRace) rawMove(write priorityMembersWrite, arm int32) error {
	tx, err := r.rig.database.Pool.Begin(r.ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.WithoutCancel(r.ctx))
	if _, err := tx.Exec(r.ctx, `select set_config('dependency_test.members_arm', $1::int::text, true)`, arm); err != nil {
		return err
	}
	if _, err := tx.Exec(r.ctx, `update issues set parent_key = $1 where key = $2`, write.rawParent, write.key); err != nil {
		return err
	}
	return tx.Commit(r.ctx)
}

func (r *priorityMembersRace) wait(call priorityMembersCall, behind int32) dependencyLockWait {
	r.t.Helper()
	wait := awaitDependencyPark(r.t, r.ctx, r.rig, call.call, call.barrier, behind)
	if wait.pid == 0 {
		call.check()
		r.t.Fatalf("write on %s committed before reaching its recompute barrier or waiting behind backend %d", call.key, behind)
	}
	return wait
}

func (r *priorityMembersRace) park(call priorityMembersCall, behind int32) int32 {
	r.t.Helper()
	wait := r.wait(call, behind)
	if want := []int32{call.barrier.holder}; !slices.Equal(wait.blockers, want) {
		r.t.Fatalf("write on %s (backend %d) waits on %v; want only its recompute barrier holder %v", call.key, wait.pid, wait.blockers, want)
	}
	return wait.pid
}

func (r *priorityMembersRace) commit(call priorityMembersCall) {
	r.t.Helper()
	call.barrier.release(r.t, r.ctx)
	testwait.Receive(r.t, "the write on "+call.key+" to commit", call.call.done)
	call.check()
}

func requirePriorityMembersHeldLock(t *testing.T, rig *dependencyRaceRig, pid int32, mode string) {
	t.Helper()
	var modes []string
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select coalesce(array_agg(mode order by mode), '{}') from pg_locks
		where pid = $1 and granted and locktype = 'advisory' and objid = 0 and objsubid = 2
		  and classid = hashtext('dispatch-priority-members')::oid`, pid).Scan(&modes); err != nil {
		t.Fatalf("read priority members locks held by backend %d: %v", pid, err)
	}
	if !slices.Equal(modes, []string{mode}) {
		t.Fatalf("backend %d holds priority members lock modes %v; want only %s", pid, modes, mode)
	}
}

func priorityMembersWaitKey(t *testing.T, rig *dependencyRaceRig, tree string) dependencyLockID {
	t.Helper()
	var key dependencyLockID
	sql := `select hashtext('dispatch-priority-members')::oid::bigint, 0, 2`
	var args []any
	if tree != "" {
		sql = `select $1::bigint, hashtext($2)::oid::bigint, 2`
		args = []any{advisorystore.DependencyTreeLockNamespace, tree}
	}
	if err := rig.database.Pool.QueryRow(t.Context(), sql, args...).Scan(&key.classID, &key.objID, &key.objSubID); err != nil {
		t.Fatalf("read expected priority members wait key: %v", err)
	}
	return key
}

func requirePriorityMembersWait(t *testing.T, wait dependencyLockWait, key dependencyLockID, blocker int32, mode string) {
	t.Helper()
	if wait.kind != "advisory" || wait.dependencyLockID != key || wait.mode != mode || !slices.Contains(wait.blockers, blocker) {
		t.Fatalf("backend %d waits on %+v; want advisory key %+v in %s behind backend %d", wait.pid, wait, key, mode, blocker)
	}
}

func readPriorityMembersCensus(t *testing.T, rig *dependencyRaceRig) *graphcensus.PriorityMembersReport {
	t.Helper()
	report, err := graphcensus.CensusPriorityMembers(t.Context(), rig.database)
	if err != nil {
		t.Fatalf("take the priority members census: %v", err)
	}
	return report
}

func priorityMembersCensusText(report *graphcensus.PriorityMembersReport) string {
	var output strings.Builder
	report.Write(&output)
	return output.String()
}

func requirePriorityMembersCensus(t *testing.T, rig *dependencyRaceRig) {
	t.Helper()
	if report := readPriorityMembersCensus(t, rig); !report.Equal() {
		t.Fatalf("priority_members differs from the walk:\n%s", priorityMembersCensusText(report))
	}
}

func TestACreateUnderAParentCommitsWhileAReparentInAnotherTreeIsHeldInItsRecompute(t *testing.T) {
	t.Parallel()
	rig := newPriorityMembersRaceRig(t, testServerOptions{})
	createTestProject(t, rig.handler, "ALPHA", "BETA")
	priority := createTestPriority(t, rig.handler, map[string]any{"title": "A priority in both trees"}, "alice").ID
	parent := seedPriorityIssue(t, rig.handler, "ALPHA", "Root A", "", "", []string{priority})
	rootB := seedPriorityIssue(t, rig.handler, "BETA", "Root B", "", "", []string{priority})
	x := seedDependencyIssue(t, rig, "BETA", "Parent B", rootB, nil)
	y := seedDependencyIssue(t, rig, "BETA", "Issue that moves", rootB, nil)
	race := newPriorityMembersRace(t, rig)
	move := race.start(priorityMembersPatch(y, map[string]any{"parent": x}))
	movePID := race.park(move, 0)
	requirePriorityMembersHeldLock(t, rig, movePID, "ShareLock")
	create := race.start(priorityMembersCreate(t, rig, "ALPHA", map[string]any{"parent": parent}))
	createPID := race.park(create, movePID)
	race.commit(create)
	race.park(move, 0) // The create answered 201 without releasing the reparent's recompute.
	race.commit(move)
	t.Logf("create backend %d waited only for its test barrier and committed while reparent backend %d was still parked", createPID, movePID)
	requirePriorityMembersCensus(t, rig)
}

type priorityMembersMoveCase struct {
	root, y, priority string
	move, assert      priorityMembersWrite
}

func seedPriorityMembersMove(t *testing.T, rig *dependencyRaceRig, raw bool) priorityMembersMoveCase {
	t.Helper()
	createTestProject(t, rig.handler, "ALPHA", "BETA")
	seed := func(project, role, parent string) string {
		t.Helper()
		return seedDependencyIssue(t, rig, project, role, parent, nil)
	}
	root := seed("ALPHA", "Ancestor", "")
	x := seed("ALPHA", "Parent X1", root)
	var y string
	var move priorityMembersWrite
	if raw {
		y = seed("ALPHA", "Issue Y", x)
		root2 := seed("BETA", "Other ancestor", "")
		x2 := seed("BETA", "Parent X2", root2)
		move = priorityMembersWrite{key: y, rawParent: x2}
	} else {
		y = seed("BETA", "Issue Y", "")
		move = priorityMembersPatch(y, map[string]any{"parent": x})
	}
	child := seed("BETA", "Child of Y", y)
	seed("BETA", "Grandchild of Y", child)
	seed("BETA", "Second child of Y", y)
	priority := createTestPriority(t, rig.handler, map[string]any{"id": "ancestor-priority", "title": "Ancestor priority"}, "alice").ID
	return priorityMembersMoveCase{root, y, priority, move, priorityMembersPatch(root, map[string]any{"advances": []string{priority}})}
}

func forEachPriorityMembersMoveOrder(t *testing.T, raw bool, run func(*testing.T, bool)) {
	t.Helper()
	first := "reparent first"
	if raw {
		first = "raw move first"
	}
	t.Run(first, func(t *testing.T) { run(t, true) })
	t.Run("assert first", func(t *testing.T) { run(t, false) })
}

func (f priorityMembersMoveCase) ordered(moveFirst bool) (priorityMembersWrite, priorityMembersWrite) {
	if moveFirst {
		return f.move, f.assert
	}
	return f.assert, f.move
}

func TestAReparentBesideAnAssertOnAnAncestorLeavesThePriorityMembersEqualToTheWalk(t *testing.T) {
	t.Parallel()
	forEachPriorityMembersMoveOrder(t, false, func(t *testing.T, moveFirst bool) {
		rig := newPriorityMembersRaceRig(t, testServerOptions{})
		f := seedPriorityMembersMove(t, rig, false)
		first, second := f.ordered(moveFirst)
		race := newPriorityMembersRace(t, rig)
		a := race.start(first)
		aPID := race.park(a, 0)
		b := race.start(second)
		requirePriorityMembersWait(t, race.wait(b, aPID), priorityMembersWaitKey(t, rig, f.root), aPID, "ExclusiveLock")
		race.commit(a)
		race.park(b, 0)
		race.commit(b)
		requirePriorityMembersCensus(t, rig)
		var own, inherited bool
		if err := rig.database.Pool.QueryRow(t.Context(), `select own, inherited from priority_members
			where priority_id = $1 and issue_key = $2`, f.priority, f.y).Scan(&own, &inherited); err != nil || own || !inherited {
			t.Fatalf("moved issue %s: own=%t inherited=%t error=%v; want inherited only", f.y, own, inherited, err)
		}
	})
}

func TestAnAdvancesPatchBesideACreateUnderAParentInItsTreeLeavesThePriorityMembersEqualToTheWalk(t *testing.T) {
	t.Parallel()
	rig := newPriorityMembersRaceRig(t, testServerOptions{})
	createTestProject(t, rig.handler, "ALPHA")
	parent := seedDependencyIssue(t, rig, "ALPHA", "Parent", "", nil)
	priority := createTestPriority(t, rig.handler, map[string]any{"title": "Parent's priority"}, "alice").ID
	race := newPriorityMembersRace(t, rig)
	assert := race.start(priorityMembersPatch(parent, map[string]any{"advances": []string{priority}}))
	assertPID := race.park(assert, 0)
	create := race.start(priorityMembersCreate(t, rig, "ALPHA", map[string]any{"parent": parent}))
	requirePriorityMembersWait(t, race.wait(create, assertPID), priorityMembersWaitKey(t, rig, parent), assertPID, "ShareLock")
	race.commit(assert)
	race.park(create, 0)
	race.commit(create)
	requirePriorityMembersCensus(t, rig)
}

func TestEachMarkedWriteHoldsThePriorityMembersKeyShared(t *testing.T) {
	t.Parallel()
	rig := newPriorityMembersRaceRig(t, testServerOptions{})
	createTestProject(t, rig.handler, "ALPHA")
	root := seedDependencyIssue(t, rig, "ALPHA", "Root", "", nil)
	y := seedDependencyIssue(t, rig, "ALPHA", "Issue that moves", "", nil)
	priority := createTestPriority(t, rig.handler, map[string]any{"title": "A stated priority"}, "alice").ID
	for _, row := range []struct {
		name  string
		write func(*testing.T) priorityMembersWrite
	}{
		{"reparent", func(*testing.T) priorityMembersWrite { return priorityMembersPatch(y, map[string]any{"parent": root}) }},
		{"advances PATCH", func(*testing.T) priorityMembersWrite {
			return priorityMembersPatch(root, map[string]any{"advances": []string{priority}})
		}},
		{"create with parent", func(t *testing.T) priorityMembersWrite {
			return priorityMembersCreate(t, rig, "ALPHA", map[string]any{"parent": root})
		}},
		{"create without parent stating advances", func(t *testing.T) priorityMembersWrite {
			return priorityMembersCreate(t, rig, "ALPHA", map[string]any{"advances": []string{priority}})
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			race := newPriorityMembersRace(t, rig)
			call := race.start(row.write(t))
			requirePriorityMembersHeldLock(t, rig, race.park(call, 0), "ShareLock")
			race.commit(call)
		})
	}
	requirePriorityMembersCensus(t, rig)
}

func TestAnUnmarkedWriteTakesThePriorityMembersKeyExclusively(t *testing.T) {
	t.Parallel()
	forEachPriorityMembersMoveOrder(t, true, func(t *testing.T, moveFirst bool) {
		rig := newPriorityMembersRaceRig(t, testServerOptions{})
		first, second := seedPriorityMembersMove(t, rig, true).ordered(moveFirst)
		firstMode, secondMode := "ExclusiveLock", "ShareLock"
		if !moveFirst {
			firstMode, secondMode = secondMode, firstMode
		}
		race := newPriorityMembersRace(t, rig)
		a := race.start(first)
		aPID := race.park(a, 0)
		requirePriorityMembersHeldLock(t, rig, aPID, firstMode)
		b := race.start(second)
		requirePriorityMembersWait(t, race.wait(b, aPID), priorityMembersWaitKey(t, rig, ""), aPID, secondMode)
		race.commit(a)
		requirePriorityMembersHeldLock(t, rig, race.park(b, 0), secondMode)
		race.commit(b)
		requirePriorityMembersCensus(t, rig)
	})
}

func TestTheRigCatchesAnAdvancesWriteWithNoTreeLock(t *testing.T) {
	t.Parallel()
	forEachPriorityMembersMoveOrder(t, false, func(t *testing.T, moveFirst bool) {
		rig := newPriorityMembersRaceRig(t, testServerOptions{dependencyFault: faultNoAdvancesTreeLock})
		requirePriorityMembersRaceDifference(t, rig, false, moveFirst)
	})
}

func TestTheRigCatchesAPriorityMembersLockSharedForEveryCaller(t *testing.T) {
	t.Parallel()
	forEachPriorityMembersMoveOrder(t, true, func(t *testing.T, moveFirst bool) {
		rig := newPriorityMembersRaceRig(t, testServerOptions{})
		if _, err := rig.database.Pool.Exec(t.Context(), `
			create or replace function priority_members_lock() returns void language plpgsql as $$
			begin
				perform pg_catalog.pg_advisory_xact_lock_shared(pg_catalog.hashtext('dispatch-priority-members'), 0);
			end $$;
		`); err != nil {
			t.Fatalf("make the priority members lock shared for unmarked callers: %v", err)
		}
		requirePriorityMembersRaceDifference(t, rig, true, moveFirst)
	})
}

func requirePriorityMembersRaceDifference(t *testing.T, rig *dependencyRaceRig, raw, moveFirst bool) {
	t.Helper()
	f := seedPriorityMembersMove(t, rig, raw)
	first, second := f.ordered(moveFirst)
	race := newPriorityMembersRace(t, rig)
	a := race.start(first)
	aPID := race.park(a, 0)
	b := race.start(second)
	race.park(b, aPID)
	// Both recomputes have read and written their membership before either commits. On the way
	// in, neither sees the other's source change; the barriers make this independent of timing.
	race.commit(a)
	race.commit(b)
	report := readPriorityMembersCensus(t, rig)
	want := graphcensus.PriorityMemberDifference{PriorityID: f.priority, IssueKey: f.y, Inherited: true}
	differences := report.ReportedOnlyInWalk // Moving in beside an assert misses the new member.
	if raw {
		differences = report.ReportedOnlyInTable // Moving out beside an assert leaves a stale member.
	}
	if report.Equal() || !slices.Contains(differences, want) {
		t.Fatalf("fault did not leave the expected difference for %+v:\n%s", want, priorityMembersCensusText(report))
	}
	t.Logf("fault found the expected difference for %s:\n%s", f.y, priorityMembersCensusText(report))
}
