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

	// Use the first armed event to select the recompute barrier. Some races also stop at
	// that event, before the deferred recompute takes its key.
	// The recompute's AFTER STATEMENT trigger fires even when it inserts no members.
	if _, err := rig.database.Pool.Exec(t.Context(), fmt.Sprintf(`
		alter table dependency_test_arms add column event_id integer;
		alter table dependency_test_arms add column projection_table text not null default 'priority_members';
		create table dependency_test_members_markers (id integer primary key, marker text);
		create or replace function dependency_test_park() returns trigger language plpgsql as $$
		declare armed_id integer; event_arm integer; projection_table text;
		begin
			select id, event_id, a.projection_table into armed_id, event_arm, projection_table
			from dependency_test_arms a where issue_key = new.issue_key;
			if found and nullif(current_setting('dependency_test.members_arm', true), '') is null then
				perform set_config('dependency_test.members_arm', armed_id::text, true);
				perform set_config('dependency_test.projection_table', projection_table, true);
				if event_arm is not null then
					perform pg_advisory_xact_lock_shared(%[1]d, event_arm);
				end if;
			end if;
			return new;
		end $$;
		create function dependency_test_park_members() returns trigger language plpgsql as $$
		declare armed_id integer := nullif(current_setting('dependency_test.members_arm', true), '')::integer;
		begin
			if armed_id is not null and tg_table_name = coalesce(
				nullif(current_setting('dependency_test.projection_table', true), ''), 'priority_members') then
				insert into dependency_test_members_markers (id, marker)
				values (armed_id, current_setting('dispatch.dependency_locks', true))
				on conflict (id) do nothing;
				perform pg_advisory_xact_lock_shared(%[1]d, armed_id);
			end if;
			return null;
		end $$;
		create trigger dependency_test_park_members after insert on priority_members
		for each statement execute function dependency_test_park_members();
		create trigger dependency_test_park_resolved after insert on issue_resolved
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
	event   dependencyBarrier
	call    *runningDependencyWrite
	key     string
	check   func()
}

func (r *priorityMembersRace) start(write priorityMembersWrite) priorityMembersCall {
	r.t.Helper()
	return r.startArmed(write, armDependencyWrite(r.t, r.ctx, r.rig, write.key))
}

func (r *priorityMembersRace) startAtEvent(write priorityMembersWrite, tree, mode string) priorityMembersCall {
	r.t.Helper()
	barrier := armDependencyWrite(r.t, r.ctx, r.rig, write.key)
	// Allocate a second barrier ID from the same sequence, without arming another issue.
	event := armDependencyWrite(r.t, r.ctx, r.rig, "event:"+write.key)
	execDependencySQL(r.t, r.rig, `update dependency_test_arms set event_id = $1 where id = $2`, event.id, barrier.id)
	call := r.startArmed(write, barrier)
	call.event = event
	pid := r.parkAt(call, event, 0)
	requirePriorityMembersHeldLock(r.t, r.rig, pid)
	if locks := heldLocksAtPark(r.t, r.rig, pid); !slices.Contains(locks, dependencyHeldLock{"tree (" + tree + ")", mode}) {
		r.t.Fatalf("write on %s holds %v at its event; want %s on tree %s", write.key, locks, mode, tree)
	}
	return call
}

func (r *priorityMembersRace) startArmed(write priorityMembersWrite, barrier dependencyBarrier) priorityMembersCall {
	r.t.Helper()
	fields := write.request.body
	_, repo := fields["repo"]
	_, components := fields["components"]
	if write.request.method == http.MethodPost && fields["parent"] == nil && fields["advances"] == nil || repo || components {
		execDependencySQL(r.t, r.rig, `update dependency_test_arms set projection_table = 'issue_resolved' where id = $1`, barrier.id)
	}
	if write.rawParent == "" {
		call := startDependencyWrite(r.t, r.ctx, r.rig, write.request, &r.running)
		return priorityMembersCall{barrier: barrier, call: call, key: write.key, check: func() {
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
	return priorityMembersCall{barrier: barrier, call: call, key: write.key, check: func() {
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
	defer func() { _ = tx.Rollback(context.WithoutCancel(r.ctx)) }()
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
	return r.waitAt(call, call.barrier, behind)
}

func (r *priorityMembersRace) waitAt(call priorityMembersCall, barrier dependencyBarrier, behind int32) dependencyLockWait {
	r.t.Helper()
	wait := awaitDependencyPark(r.t, r.ctx, r.rig, call.call, barrier, behind)
	if wait.pid == 0 {
		call.check()
		r.t.Fatalf("write on %s committed before reaching barrier %d or waiting behind backend %d", call.key, barrier.id, behind)
	}
	return wait
}

func (r *priorityMembersRace) park(call priorityMembersCall, behind int32) int32 {
	r.t.Helper()
	return r.parkAt(call, call.barrier, behind)
}

func (r *priorityMembersRace) parkAt(call priorityMembersCall, barrier dependencyBarrier, behind int32) int32 {
	r.t.Helper()
	wait := r.waitAt(call, barrier, behind)
	if want := []int32{barrier.holder}; !slices.Equal(wait.blockers, want) {
		r.t.Fatalf("write on %s (backend %d) waits on %v; want only barrier %d held by %v", call.key, wait.pid, wait.blockers, barrier.id, want)
	}
	return wait.pid
}

func (r *priorityMembersRace) commit(call priorityMembersCall) {
	r.t.Helper()
	call.barrier.release(r.t, r.ctx)
	testwait.Receive(r.t, "the write on "+call.key+" to commit", call.call.done)
	call.check()
}

func requirePriorityMembersHeldLock(t *testing.T, rig *dependencyRaceRig, pid int32, want ...string) {
	t.Helper()
	var modes []string
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select coalesce(array_agg(mode order by mode), '{}') from pg_locks
		where pid = $1 and granted and locktype = 'advisory' and objid = 0 and objsubid = 2
		  and classid = hashtext('dispatch-priority-members')::oid`, pid).Scan(&modes); err != nil {
		t.Fatalf("read priority members locks held by backend %d: %v", pid, err)
	}
	if !slices.Equal(modes, want) {
		t.Fatalf("backend %d holds priority members lock modes %v; want %v", pid, modes, want)
	}
}

func requirePriorityMembersMarker(t *testing.T, rig *dependencyRaceRig, call priorityMembersCall, want string) {
	t.Helper()
	var marker string
	err := rig.database.Pool.QueryRow(t.Context(), `select coalesce(marker, '')
		from dependency_test_members_markers where id = $1`, call.barrier.id).Scan(&marker)
	if err != nil || marker != want {
		t.Fatalf("recompute on %s recorded dependency lock marker %q; want %q (read error: %v)", call.key, marker, want, err)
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

func requireInheritedPriorityMember(t *testing.T, rig *dependencyRaceRig, priority, issue string) {
	t.Helper()
	var own, inherited bool
	if err := rig.database.Pool.QueryRow(t.Context(), `select own, inherited from priority_members
		where priority_id = $1 and issue_key = $2`, priority, issue).Scan(&own, &inherited); err != nil || own || !inherited {
		t.Fatalf("issue %s in priority %s: own=%t inherited=%t error=%v; want inherited only", issue, priority, own, inherited, err)
	}
}

func TestACreateUnderAParentCommitsWhileAReparentInAnotherTreeIsHeldInItsRecompute(t *testing.T) {
	t.Parallel()
	rig := newPriorityMembersRaceRig(t, testServerOptions{})
	createTestProject(t, rig.handler, "ALPHA", "BETA", "GAMMA")
	priority := createTestPriority(t, rig.handler, map[string]any{"title": "A priority in both trees"}, "alice").ID
	parent := seedPriorityIssue(t, rig.handler, "ALPHA", "Root A", "", "", []string{priority})
	rootB := seedPriorityIssue(t, rig.handler, "BETA", "Root B", "", "", []string{priority})
	x := seedDependencyIssue(t, rig, "BETA", "Parent B", rootB, nil)
	y := seedDependencyIssue(t, rig, "BETA", "Issue that moves", rootB, nil)
	race := newPriorityMembersRace(t, rig)
	move := race.start(priorityMembersPatch(y, map[string]any{"parent": x}))
	movePID := race.park(move, 0)
	requirePriorityMembersHeldLock(t, rig, movePID, "ShareLock")
	withParent := race.start(priorityMembersCreate(t, rig, "ALPHA", map[string]any{"parent": parent}))
	withParentPID := race.park(withParent, movePID)
	requirePriorityMembersHeldLock(t, rig, withParentPID, "ShareLock")
	withoutParent := race.start(priorityMembersCreate(t, rig, "GAMMA", map[string]any{}))
	withoutParentPID := race.park(withoutParent, movePID)
	requirePriorityMembersHeldLock(t, rig, withoutParentPID, "ShareLock")
	race.commit(withParent)
	race.commit(withoutParent)
	race.park(move, 0) // Both creates answered 201 while the third tree's recompute stayed held.
	race.commit(move)
	t.Logf("create backends %d and %d waited only for their own barriers while reparent backend %d stayed parked", withParentPID, withoutParentPID, movePID)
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
		requireInheritedPriorityMember(t, rig, f.priority, f.y)
	})
}

func TestAnAdvancesPatchBesideACreateUnderAParentInItsTreeLeavesThePriorityMembersEqualToTheWalk(t *testing.T) {
	t.Parallel()
	for _, createFirst := range []bool{false, true} {
		t.Run(fmt.Sprintf("create_first=%t", createFirst), func(t *testing.T) { raceAdvancesAndCreate(t, createFirst, false) })
	}
}

func TestEachMarkedWriteHoldsThePriorityMembersKeyShared(t *testing.T) {
	t.Parallel()
	checkPriorityMembersWriteModes(t, false, "ShareLock", "tree")
}

func TestBesideAnEarlierBuildEachWriteTakesThePriorityMembersKeyExclusively(t *testing.T) {
	t.Parallel()
	checkPriorityMembersWriteModes(t, true, "ExclusiveLock", "")
}

func checkPriorityMembersWriteModes(t *testing.T, earlier bool, mode, marker string) {
	t.Helper()
	rig := newPriorityMembersRaceRig(t, testServerOptions{})
	createTestProject(t, rig.handler, "ALPHA")
	root := seedDependencyIssue(t, rig, "ALPHA", "Root", "", nil)
	y := seedDependencyIssue(t, rig, "ALPHA", "Issue that moves", "", nil)
	priority := createTestPriority(t, rig.handler, map[string]any{"title": "A stated priority"}, "alice").ID
	if earlier {
		prepareEarlierDependencyFleet(t, rig, "recent_mark")
	}
	check := func(name string, write func(*testing.T) priorityMembersWrite) {
		t.Run(name, func(t *testing.T) {
			race := newPriorityMembersRace(t, rig)
			call := race.start(write(t))
			requirePriorityMembersHeldLock(t, rig, race.park(call, 0), mode)
			race.commit(call)
			requirePriorityMembersMarker(t, rig, call, marker)
		})
	}
	check("reparent", func(*testing.T) priorityMembersWrite {
		return priorityMembersPatch(y, map[string]any{"parent": root})
	})
	check("advances PATCH", func(*testing.T) priorityMembersWrite {
		return priorityMembersPatch(root, map[string]any{"advances": []string{priority}})
	})
	check("create with parent", func(t *testing.T) priorityMembersWrite {
		return priorityMembersCreate(t, rig, "ALPHA", map[string]any{"parent": root})
	})
	check("create without parent stating advances", func(t *testing.T) priorityMembersWrite {
		return priorityMembersCreate(t, rig, "ALPHA", map[string]any{"advances": []string{priority}})
	})
	check("create without parent or advances", func(t *testing.T) priorityMembersWrite {
		// A plain root queues only issue_resolved's recompute. Its statement barrier
		// observes the projection key even though no priority_members insert runs.
		return priorityMembersCreate(t, rig, "ALPHA", map[string]any{})
	})
	check("repo PATCH", func(*testing.T) priorityMembersWrite {
		return priorityMembersPatch(root, map[string]any{"repo": "example/widget"})
	})
	check("components PATCH", func(*testing.T) priorityMembersWrite {
		return priorityMembersPatch(root, map[string]any{"components": map[string]any{"mode": "none", "reason": "Process work"}})
	})
	requirePriorityMembersCensus(t, rig)
}

// Park the PATCH after it locks the old root but before its deferred recompute.
// Move its ancestor without tree locks, then park the create after it locks the new root.
func startPriorityMembersRaceBesideEarlier(t *testing.T, rig *dependencyRaceRig) (race *priorityMembersRace, patch, create priorityMembersCall, priority string) {
	t.Helper()
	createTestProject(t, rig.handler, "ALPHA", "BETA")
	oldRoot := seedDependencyIssue(t, rig, "ALPHA", "Old root", "", nil)
	ancestor := seedDependencyIssue(t, rig, "ALPHA", "Ancestor that moves", oldRoot, nil)
	issue := seedDependencyIssue(t, rig, "ALPHA", "Issue that states a priority", ancestor, nil)
	child := seedDependencyIssue(t, rig, "ALPHA", "Child of the issue", issue, nil)
	newRoot := seedDependencyIssue(t, rig, "BETA", "New root", "", nil)
	priority = createTestPriority(t, rig.handler, map[string]any{"title": "A priority stated during the move"}, "alice").ID
	prepareEarlierDependencyFleet(t, rig, "recent_mark")

	race = newPriorityMembersRace(t, rig)
	patch = race.startAtEvent(priorityMembersPatch(issue, map[string]any{"advances": []string{priority}}), oldRoot, "ExclusiveLock")
	move := race.start(priorityMembersWrite{key: ancestor, rawParent: newRoot})
	requirePriorityMembersHeldLock(t, rig, race.park(move, 0), "ExclusiveLock")
	race.commit(move)
	requirePriorityMembersMarker(t, rig, move, "")
	create = race.startAtEvent(priorityMembersCreate(t, rig, "BETA", map[string]any{"parent": child}), newRoot, "ShareLock")
	return race, patch, create, priority
}

func TestBesideAnEarlierBuildAnAncestorMovedUnderAnAdvancesPatchLeavesThePriorityMembersEqualToTheWalk(t *testing.T) {
	t.Parallel()
	for _, order := range []string{"patch first", "create first"} {
		t.Run(order, func(t *testing.T) {
			rig := newPriorityMembersRaceRig(t, testServerOptions{})
			race, patch, create, priority := startPriorityMembersRaceBesideEarlier(t, rig)
			first, second := patch, create
			if order == "create first" {
				first, second = create, patch
			}

			first.event.release(t, race.ctx)
			firstPID := race.park(first, 0)
			requirePriorityMembersHeldLock(t, rig, firstPID, "ExclusiveLock")
			second.event.release(t, race.ctx)
			requirePriorityMembersWait(t, race.wait(second, firstPID), priorityMembersWaitKey(t, rig, ""), firstPID, "ExclusiveLock")
			race.commit(first)
			requirePriorityMembersHeldLock(t, rig, race.park(second, 0), "ExclusiveLock")
			race.commit(second)

			requirePriorityMembersCensus(t, rig)
			requireInheritedPriorityMember(t, rig, priority, create.key)
		})
	}
}

func TestTheRigCatchesAMarkerRecordedBesideAnEarlierBuild(t *testing.T) {
	t.Parallel()
	rig := newPriorityMembersRaceRig(t, testServerOptions{dependencyFault: faultMarkBesideEarlier})
	race, patch, create, priority := startPriorityMembersRaceBesideEarlier(t, rig)
	patch.event.release(t, race.ctx)
	patchPID := race.park(patch, 0)
	requirePriorityMembersHeldLock(t, rig, patchPID, "ShareLock")
	create.event.release(t, race.ctx)
	requirePriorityMembersHeldLock(t, rig, race.park(create, patchPID), "ShareLock")
	// Both recomputes have read before either commits: the PATCH misses the new issue,
	// and the create misses the PATCH's priority assertion.
	race.commit(patch)
	race.commit(create)

	report := readPriorityMembersCensus(t, rig)
	want := graphcensus.PriorityMemberDifference{PriorityID: priority, IssueKey: create.key, Inherited: true}
	if !slices.Contains(report.ReportedOnlyInWalk, want) {
		t.Fatalf("fault did not leave the expected difference for %+v:\n%s", want, priorityMembersCensusText(report))
	}
	t.Logf("fault found the expected difference for %s:\n%s", create.key, priorityMembersCensusText(report))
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
		wait := race.wait(b, aPID)
		if moveFirst {
			requirePriorityMembersWait(t, wait, priorityMembersWaitKey(t, rig, ""), aPID, secondMode)
		} else if wait.kind != "transactionid" || !slices.Contains(wait.blockers, aPID) {
			// The marked assert has locked Y FOR SHARE. The raw UPDATE waits on
			// that row before reaching its own exclusive recompute at commit.
			t.Fatalf("raw UPDATE did not wait for the marked recompute's target row: %+v", wait)
		}
		race.commit(a)
		requirePriorityMembersHeldLock(t, rig, race.park(b, 0), secondMode)
		race.commit(b)
		requirePriorityMembersCensus(t, rig)
	})
}

func TestTheRigCatchesAnAdvancesWriteWithNoTreeLock(t *testing.T) {
	t.Parallel()
	for _, createFirst := range []bool{false, true} {
		t.Run(fmt.Sprintf("create_first=%t", createFirst), func(t *testing.T) { raceAdvancesAndCreate(t, createFirst, true) })
	}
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
		requireRawPriorityMembersRaceDifference(t, rig, moveFirst)
	})
}

func requireRawPriorityMembersRaceDifference(t *testing.T, rig *dependencyRaceRig, moveFirst bool) {
	t.Helper()
	f := seedPriorityMembersMove(t, rig, true)
	// Move Y into R1, not out: while that move is uncommitted Y is absent
	// from the assert's target set. Its row lock cannot mask a broken
	// exclusive-key fallback, and the FK's KEY SHARE on X1 is compatible.
	var x1 string
	if err := rig.database.Pool.QueryRow(t.Context(), `select parent_key from issues where key = $1`, f.y).Scan(&x1); err != nil {
		t.Fatal(err)
	}
	execDependencySQL(t, rig, `update issues set parent_key = $1 where key = $2`, f.move.rawParent, f.y)
	f.move.rawParent = x1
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
	if report.Equal() || !slices.Contains(differences, want) {
		t.Fatalf("fault did not leave the expected difference for %+v:\n%s", want, priorityMembersCensusText(report))
	}
	t.Logf("fault found the expected difference for %s:\n%s", f.y, priorityMembersCensusText(report))
}
