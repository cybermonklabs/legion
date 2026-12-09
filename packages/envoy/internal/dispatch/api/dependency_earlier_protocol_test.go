package api

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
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
	priority := createTestPriority(t, rig.handler, map[string]any{"title": "Keep earlier builds working"}, "alice").ID
	check := func(t *testing.T, row unrelatedDependencyKind, fleet string, earlier bool) {
		t.Helper()
		execDependencySQL(t, rig, `delete from server_processes; delete from dependency_lock_earlier_mark; delete from dashboard_builds`)
		tree := seedUnrelatedDependencyTree(t, rig, "ALPHA", priority)
		prepareEarlierDependencyFleet(t, rig, fleet)
		write := row.write(tree)
		if fleet == "live_earlier_process" && !earlier {
			checkProjectionBesideEarlierDependencyWrite(t, rig, write, tree)
			return
		}
		checkEarlierDependencyWrite(t, rig, write, earlier, tree.project)
	}
	for _, row := range earlierDependencyRows() {
		t.Run(row.name+"/live_earlier_process", func(t *testing.T) {
			earlierLocks := !strings.HasPrefix(row.name, "advances_") &&
				!strings.HasPrefix(row.name, "repo_") && !strings.HasPrefix(row.name, "issue_components_")
			check(t, row, "live_earlier_process", earlierLocks)
		})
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
	t.Run("advances_and_parent/live_earlier_process", func(t *testing.T) {
		check(t, unrelatedDependencyKind{"advances_and_parent", func(tree unrelatedDependencyTree) dependencyWriteRequest {
			return dependencyPatch("v1", tree.grandchild, map[string]any{"advances": []string{tree.priority}, "parent": tree.root})
		}}, "live_earlier_process", true)
	})
	for _, field := range []string{"repo", "components"} {
		t.Run(field+"_and_parent/live_earlier_process", func(t *testing.T) {
			check(t, unrelatedDependencyKind{field + "_and_parent", func(tree unrelatedDependencyTree) dependencyWriteRequest {
				var value any = "example/widget"
				if field == "components" {
					value = map[string]any{"mode": "none", "reason": "Process work"}
				}
				return dependencyPatch("v1", tree.grandchild, map[string]any{field: value, "parent": tree.root})
			}}, "live_earlier_process", true)
		})
	}
}

func checkProjectionBesideEarlierDependencyWrite(t *testing.T, rig *dependencyRaceRig, write dependencyWriteRequest, tree unrelatedDependencyTree) {
	t.Helper()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	var running sync.WaitGroup
	defer func() { cancel(); running.Wait() }()
	earlier := beginDependencyTestTx(t, ctx, rig)
	if err := lockEarlierProtocolDependencies(ctx, earlier, tree.project, nil); err != nil {
		t.Fatal(err)
	}
	barrier := armDependencyWrite(t, ctx, rig, write.armedKey)
	defer barrier.release(t, context.WithoutCancel(ctx))
	call := startDependencyWrite(t, ctx, rig, write, &running)
	holderPID := int32(earlier.Conn().PgConn().PID())
	wait := awaitDependencyPark(t, ctx, rig, call, barrier, holderPID)
	if wait.pid == 0 {
		t.Fatalf("%s answered before reaching the barrier: %d %s", write.route, call.answer.Code, call.answer.Body)
	}
	if slices.Contains(wait.blockers, holderPID) {
		t.Fatalf("%s waited on the earlier build's lock: %s (%s)", write.route,
			dependencyLockName(dependencyLockNames(t, rig), wait.dependencyLockID, wait.kind), wait.mode)
	}
	want := dependencyHeldLock{"tree (" + tree.root + ")", "ExclusiveLock"}
	if held := heldLocksAtPark(t, rig, wait.pid); !slices.Contains(held, want) {
		t.Fatalf("%s holds %v; want %v", write.route, held, want)
	}
	barrier.release(t, ctx)
	testwait.Receive(t, "the projection write to commit while the earlier locks are held", call.done)
	requireTaken(t, "the projection write", call.answer, http.StatusOK)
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
			pid, advisorystore.DependencyLockGateNamespace, advisorystore.DependencyLockGateKey, park.pid).Scan(&waiting); err != nil {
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
	checkEarlierDependencyWrite(t, rig, dependencyPatch("v1", keys[2], map[string]any{"blocked_by": []string{keys[1]}}), true, "ALPHA")
}

func checkEarlierDependencyWrite(t *testing.T, rig *dependencyRaceRig, write dependencyWriteRequest, earlier bool, project string) {
	t.Helper()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	var running sync.WaitGroup
	defer func() { cancel(); running.Wait() }()
	gate := beginDependencyTestTx(t, ctx, rig)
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
		want := dependencyHeldLock{"dispatch-issue-dependencies (" + project + ")", "ExclusiveLock"}
		if held := heldLocksAtPark(t, rig, wait.pid); !slices.Contains(held, want) {
			t.Errorf("write holds %v while waiting for the deployment lock; want %v", held, want)
		}
		var holdsTree bool
		if err := gate.QueryRow(ctx, `select exists (select from pg_locks where pid = $1
			and locktype = 'advisory' and granted and classid = $2::int::oid and objsubid = 2)`,
			wait.pid, advisorystore.DependencyTreeLockNamespace).Scan(&holdsTree); err != nil {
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
		execDependencySQL(t, rig, `insert into server_processes (instance, signing_keys, owner_lock_protocol, dependency_lock_protocol, heartbeat_at)
			values (gen_random_uuid(), '{fingerprint}', 1, $1, now() - make_interval(secs => $2))`, protocol, age.Seconds())
		// Isolate the heartbeat from the mark stamped by a protocol-0 insert.
		execDependencySQL(t, rig, `delete from dependency_lock_earlier_mark`)
	case "recent_mark", "expired_mark":
		execDependencySQL(t, rig, earlierDependencyDashboard)
		if fleet == "expired_mark" {
			execDependencySQL(t, rig, `update dependency_lock_earlier_mark set seen_at = now() - interval '2 hours'`)
		}
	case "arrival_holds_gate":
		arrival := beginDependencyTestTx(t, ctx, rig)
		if _, err := arrival.Exec(ctx, earlierDependencyDashboard); err != nil {
			t.Fatal(err)
		}
	case "arrival_queued_for_gate":
		holder := beginDependencyTestTx(t, ctx, rig)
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
		execDependencySQL(t, rig, `update server_processes set dependency_lock_protocol = 0 where instance = $1`, reg.ID)
		if err := reg.Deregister(ctx); err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatalf("unknown fleet state %q", fleet)
	}
}

func execDependencySQL(t *testing.T, rig *dependencyRaceRig, sql string, args ...any) {
	t.Helper()
	if _, err := rig.database.Pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func beginDependencyTestTx(t *testing.T, ctx context.Context, rig *dependencyRaceRig) pgx.Tx {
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
