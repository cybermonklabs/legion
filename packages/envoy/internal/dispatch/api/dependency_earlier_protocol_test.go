package api

import (
	"context"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const earlierDependencyDashboard = `insert into dashboard_builds (build, entry, owner_lock_protocol, dependency_lock_protocol)
	values ('earlier', '', 1, 0)`

// The same routes must participate in both the unrelated-tree and earlier-protocol tests.
func earlierDependencyRows() []unrelatedDependencyKind { return unrelatedDependencyKinds() }

func TestADependencyWriteBesideAnEarlierProtocolProcessTakesTheEarlierLocksFirst(t *testing.T) {
	t.Parallel()
	rig := newDependencyRaceRig(t)
	createTestProject(t, rig.handler, "ALPHA")
	check := func(t *testing.T, row unrelatedDependencyKind, fleet string, earlier bool) {
		t.Helper()
		execEarlierDependencySQL(t, rig, `delete from server_processes; delete from dependency_lock_earlier_mark; delete from dashboard_builds`)
		root := seedDependencyIssue(t, rig, "ALPHA", "root", "", new(3))
		child := seedDependencyIssue(t, rig, "ALPHA", "child", root, nil)
		grandchild := seedDependencyIssue(t, rig, "ALPHA", "grandchild", child, nil)
		sibling := seedDependencyIssue(t, rig, "ALPHA", "sibling", root, nil)
		tree := unrelatedDependencyTree{"ALPHA", root, child, grandchild, sibling, nextDependencyIssueKey(t, rig, "ALPHA")}
		prepareEarlierDependencyFleet(t, rig, fleet)
		checkEarlierDependencyWrite(t, rig, row.write(tree), earlier)
	}
	for _, row := range earlierDependencyRows() {
		t.Run(row.name+"/live_earlier_process", func(t *testing.T) { check(t, row, "live_earlier_process", true) })
		t.Run(row.name+"/empty_fleet", func(t *testing.T) { check(t, row, "empty_fleet", false) })
		if row.name != "blocked_by_v1" && row.name != "create_under_parent_v1" {
			continue
		}
		for _, fleet := range []struct {
			name    string
			earlier bool
		}{
			{"past_live_window", true}, {"expired_heartbeat", false}, {"current_process", false},
			{"recent_mark", true}, {"expired_mark", false}, {"arrival_holds_gate", true},
			{"arrival_queued_for_gate", true}, {"deregistered_process", false},
		} {
			t.Run(row.name+"/"+fleet.name, func(t *testing.T) { check(t, row, fleet.name, fleet.earlier) })
		}
	}
}

func TestAnEarlierBuildsArrivalWhileADependencyWriteIsInFlightOrdersEveryLaterWrite(t *testing.T) {
	t.Parallel()
	rig := newDependencyRaceRig(t)
	keys := createListedIssues(t, rig.handler, "ALPHA", 3)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	var running sync.WaitGroup
	defer func() { cancel(); running.Wait() }()
	barrier := armDependencyWrite(t, ctx, rig, keys[0])
	defer barrier.release(t, context.WithoutCancel(ctx))
	first := startDependencyWrite(t, ctx, rig, dependencyPatch("v1", keys[0], map[string]any{"blocked_by": []string{keys[1]}}), &running)
	park := awaitDependencyPark(t, ctx, rig, first, barrier, 0)
	if park.pid == 0 {
		t.Fatalf("first write answered before the event barrier: %d %s", first.answer.Code, first.answer.Body)
	}
	if locks := heldLocksAtPark(t, rig, park.pid); !slices.Contains(locks, dependencyHeldLock{"dependency gate", "ShareLock"}) {
		t.Fatalf("parked write holds %v; want the dependency gate shared", locks)
	}
	pid, published := startEarlierDependencyPublish(t, ctx, rig, &running)
	testwait.Until(t, "the dashboard publish to wait on the first write's dependency gate", func() (struct{}, bool) {
		select {
		case err := <-published:
			t.Fatalf("dashboard publish answered before the first write was released: %v", err)
		default:
		}
		var waiting bool
		if err := rig.database.Pool.QueryRow(ctx, `select exists (
			select from pg_locks where pid = $1 and locktype = 'advisory' and not granted
			and classid = $2::int::oid and objid = $3::int::oid and objsubid = 2
			and mode = 'ExclusiveLock' and $4 = any(pg_blocking_pids(pid)))`,
			pid, store.DependencyLockGateNamespace, store.DependencyLockGateKey, park.pid).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return struct{}{}, waiting
	})
	barrier.release(t, ctx)
	testwait.Receive(t, "the first dependency write to commit", first.done)
	requireTaken(t, "the first dependency write", first.answer, http.StatusOK)
	if err := testwait.Receive(t, "the dashboard publish to commit", published); err != nil {
		t.Fatal(err)
	}
	checkEarlierDependencyWrite(t, rig, dependencyPatch("v1", keys[2], map[string]any{"blocked_by": []string{keys[1]}}), true)
}

func checkEarlierDependencyWrite(t *testing.T, rig *dependencyRaceRig, write dependencyWriteRequest, earlier bool) {
	t.Helper()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	var running sync.WaitGroup
	defer func() { cancel(); running.Wait() }()
	gate := beginEarlierDependencyTestTx(t, ctx, rig)
	defer gate.Rollback(context.WithoutCancel(ctx))
	if err := lockDeploymentIssueDependencies(ctx, gate); err != nil {
		t.Fatal(err)
	}
	call := startDependencyWrite(t, ctx, rig, write, &running)
	wait := awaitDependencyPark(t, ctx, rig, call, dependencyBarrier{}, int32(gate.Conn().PgConn().PID()))
	if earlier {
		if wait.pid == 0 {
			t.Fatalf("%s %s answered before the deployment lock was released: %d %s", write.method, write.route, call.answer.Code, call.answer.Body)
		}
		waitForDatabaseLocks(t, gate, 1)
		if got := dependencyLockName(dependencyLockNames(t, rig), wait.dependencyLockID, wait.kind); got != "dispatch-issue-dependencies-deployment" || wait.mode != "ExclusiveLock" {
			t.Fatalf("write waits on %s (%s); want the earlier deployment lock exclusively", got, wait.mode)
		}
		var holdsTree bool
		if err := gate.QueryRow(ctx, `select exists (select from pg_locks where pid = $1
			and locktype = 'advisory' and granted and classid = $2::int::oid and objsubid = 2)`,
			wait.pid, store.DependencyTreeLockNamespace).Scan(&holdsTree); err != nil {
			t.Fatal(err)
		}
		if holdsTree {
			t.Fatalf("backend %d holds a tree lock while waiting for the deployment lock: %v", wait.pid, heldLocksAtPark(t, rig, wait.pid))
		}
		if err := gate.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		testwait.Receive(t, "the write to answer after the deployment lock is released", call.done)
	} else if wait.pid != 0 {
		t.Fatalf("%s %s waited in a fleet without an earlier build: %s (%s)", write.method, write.route,
			dependencyLockName(dependencyLockNames(t, rig), wait.dependencyLockID, wait.kind), wait.mode)
	}
	if !dependencyAnswerOf(t, call.answer).success() {
		t.Fatalf("%s %s answered %d %s; want 2xx", write.method, write.route, call.answer.Code, call.answer.Body)
	}
}

func prepareEarlierDependencyFleet(t *testing.T, rig *dependencyRaceRig, fleet string) {
	t.Helper()
	ctx := testwait.Context(t)
	switch fleet {
	case "empty_fleet":
	case "live_earlier_process", "past_live_window", "expired_heartbeat", "current_process":
		var age time.Duration
		protocol := 0
		switch fleet {
		case "past_live_window":
			age = processes.LiveWindow + time.Minute
		case "expired_heartbeat":
			age = store.DependencyLockRowWindow + time.Minute
		case "current_process":
			protocol = store.DependencyLockProtocol
		}
		execEarlierDependencySQL(t, rig, `insert into server_processes (instance, signing_keys, owner_lock_protocol, dependency_lock_protocol, heartbeat_at)
			values (gen_random_uuid(), '{fingerprint}', 1, $1, now() - make_interval(secs => $2))`, protocol, age.Seconds())
		// Isolate the heartbeat from the mark stamped by a protocol-0 insert.
		execEarlierDependencySQL(t, rig, `delete from dependency_lock_earlier_mark`)
	case "recent_mark", "expired_mark":
		execEarlierDependencySQL(t, rig, earlierDependencyDashboard)
		if fleet == "expired_mark" {
			execEarlierDependencySQL(t, rig, `update dependency_lock_earlier_mark set seen_at = now() - interval '2 hours'`)
		}
	case "arrival_holds_gate":
		arrival := beginEarlierDependencyTestTx(t, ctx, rig)
		if _, err := arrival.Exec(ctx, earlierDependencyDashboard); err != nil {
			t.Fatal(err)
		}
	case "arrival_queued_for_gate":
		holder := beginEarlierDependencyTestTx(t, ctx, rig)
		if earlier, err := store.EarlierDependencyLockFleet(ctx, holder); err != nil || earlier {
			t.Fatalf("hold the dependency gate shared: earlier=%v err=%v", earlier, err)
		}
		arrivalCtx, cancel := context.WithCancel(ctx)
		var running sync.WaitGroup
		t.Cleanup(func() { cancel(); running.Wait() })
		pid, answer := startEarlierDependencyPublish(t, arrivalCtx, rig, &running)
		// The client's cancel can return before Postgres removes the waiter. End the
		// publishing backend while the holder still has the gate, so the publish cannot
		// stamp a mark or remain queued when the next fleet state begins.
		t.Cleanup(func() {
			cleanupCtx := testwait.Context(t)
			if _, err := holder.Exec(cleanupCtx, `select pg_terminate_backend($1)`, pid); err != nil {
				t.Fatalf("terminate queued dashboard publish backend %d: %v", pid, err)
			}
			testwait.Eventually(t, "the queued dashboard publish backend to leave pg_stat_activity", func() bool {
				var gone bool
				if err := rig.database.Pool.QueryRow(cleanupCtx,
					`select not exists (select from pg_stat_activity where pid = $1)`, pid).Scan(&gone); err != nil {
					t.Fatalf("look for terminated dashboard publish backend %d: %v", pid, err)
				}
				return gone
			})
		})
		if err, answered := storetest.WaitForQueuedBehind(t, holder, uint32(pid), answer); answered {
			t.Fatalf("dashboard publish answered without waiting for the dependency gate: %v", err)
		}
	case "deregistered_process":
		reg, err := processes.Register(ctx, rig.database.Pool, processes.Instance{SigningKeys: []string{"fingerprint"}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = reg.Deregister(context.WithoutCancel(ctx)) })
		execEarlierDependencySQL(t, rig, `update server_processes set dependency_lock_protocol = 0 where instance = $1`, reg.ID)
		if err := reg.Deregister(ctx); err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatalf("unknown fleet state %q", fleet)
	}
}

func execEarlierDependencySQL(t *testing.T, rig *dependencyRaceRig, sql string, args ...any) {
	t.Helper()
	if _, err := rig.database.Pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func beginEarlierDependencyTestTx(t *testing.T, ctx context.Context, rig *dependencyRaceRig) pgx.Tx {
	t.Helper()
	tx, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.WithoutCancel(ctx)) })
	return tx
}

func startEarlierDependencyPublish(t *testing.T, ctx context.Context, rig *dependencyRaceRig, running *sync.WaitGroup) (int32, <-chan error) {
	t.Helper()
	conn, err := rig.database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	pid := int32(conn.Conn().PgConn().PID())
	answer := make(chan error, 1)
	running.Go(func() {
		defer conn.Release()
		_, err := conn.Exec(ctx, earlierDependencyDashboard)
		answer <- err
	})
	return pid, answer
}
