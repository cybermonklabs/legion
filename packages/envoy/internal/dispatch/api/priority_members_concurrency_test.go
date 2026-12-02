package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/prioritystore/prioritytest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestPriorityMembersStayExactUnderConcurrentWrites holds the first write while the second
// queues, then checks the committed projection against the base tables in every case.
func TestPriorityMembersStayExactUnderConcurrentWrites(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name           string
		writes         func(priorityMembersTree) (priorityMembersWrite, priorityMembersWrite)
		gate           string
		deploymentWait bool
		rootMember     bool
	}{
		{
			name: "reparent-grandparent-and-status-grandchild",
			writes: func(tree priorityMembersTree) (priorityMembersWrite, priorityMembersWrite) {
				return patchPriorityMember(tree.root, "parent", tree.destination), patchPriorityMember(tree.leaf, "status", "in_progress")
			},
			// The refresh must have the leaf's row before it waits on the middle row. A
			// status change writes the leaf and then appends child.status to the middle row.
			gate: "middle row",
		},
		{
			name: "advance-root-and-claim-descendant",
			writes: func(tree priorityMembersTree) (priorityMembersWrite, priorityMembersWrite) {
				return patchPriorityMember(tree.root, "advances", []string{tree.priority}), priorityMembersWrite{
					method: http.MethodPost, path: "/api/v1/issues/" + tree.leaf + "/claim", body: map[string]any{}, status: http.StatusOK,
				}
			},
			// The middle row stalls the refresh after it locks the leaf. The claim must wait
			// on the leaf so it finds the newly inherited row when it writes the claim fact.
			gate: "middle row",
		},
		{
			name: "retract-root-and-comment-on-descendant",
			writes: func(tree priorityMembersTree) (priorityMembersWrite, priorityMembersWrite) {
				return patchPriorityMember(tree.root, "advances", []string{}), priorityMembersWrite{
					method: http.MethodPost, path: "/api/v1/issues/" + tree.leaf + "/comments", body: map[string]any{"body": "Newest event on the leaf."}, status: http.StatusCreated,
				}
			},
			// The same middle-row lock holds the retract while the comment tries to advance
			// last_seq on the leaf. The leaf keeps its own priority after losing the inherited one.
			gate: "middle row", rootMember: true,
		},
		{
			name: "advance-root-and-create-under-descendant",
			writes: func(tree priorityMembersTree) (priorityMembersWrite, priorityMembersWrite) {
				return patchPriorityMember(tree.root, "advances", []string{tree.priority}), priorityMembersWrite{
					method: http.MethodPost, path: "/api/v1/issues", status: http.StatusCreated,
					body: map[string]any{"project": "SIDE", "title": "New descendant", "parent": tree.leaf, "force": true},
				}
			},
			// The advances PATCH must take the dependency locks before it waits for the root
			// owner. The create targets the leaf, not the root, so the owner lock cannot hold it.
			gate: "root owner",
		},
		{
			name: "status-member-and-reparent-its-parent",
			writes: func(tree priorityMembersTree) (priorityMembersWrite, priorityMembersWrite) {
				return patchPriorityMember(tree.middle, "status", "in_progress"), patchPriorityMember(tree.root, "parent", tree.destination)
			},
			// The status change reaches the root row only when it appends child.status. It
			// already holds the changed member's row when the reparent tries to move its parent.
			gate: "root row", rootMember: true,
		},
		{
			name: "legacy-advance-and-reparent-elsewhere",
			writes: func(tree priorityMembersTree) (priorityMembersWrite, priorityMembersWrite) {
				return priorityMembersWrite{legacyIssue: tree.root, legacyPriority: tree.priority}, patchPriorityMember(tree.elsewhere, "parent", tree.destination)
			},
			// The tuple trigger takes the deployment lock before it reaches the middle row.
			// The other write shares no issue owner with that transaction.
			gate: "middle row", deploymentWait: true,
		},
		{
			name: "advances-on-two-roots-of-one-tree",
			writes: func(tree priorityMembersTree) (priorityMembersWrite, priorityMembersWrite) {
				return patchPriorityMember(tree.root, "advances", []string{tree.priority}), patchPriorityMember(tree.middle, "advances", []string{tree.priority})
			},
			// The root and its subtree root belong to different projects. Holding the root's
			// owner leaves the deployment lock as the only lock the two writes share.
			gate: "root owner", deploymentWait: true,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour})
			tree := seedPriorityMembersTree(t, handler)
			first, second := row.writes(tree)
			if row.rootMember {
				write := patchPriorityMember(tree.root, "advances", []string{tree.priority})
				if response := dispatchRequest(t, handler, write.method, write.path, write.body, "alice"); response.Code != write.status {
					t.Fatalf("seed the root's membership: status=%d body=%s", response.Code, response.Body.String())
				}
			}
			runPriorityMembersRace(t, database, deps, tree, row.gate, first, second, row.deploymentWait)
			prioritytest.CheckMembers(t, database.Pool, prioritytest.ExpectedMembers(prioritytest.ReadRawRows(t, database.Pool)))
		})
	}
}

// priorityMembersTree has a three-level branch and, outside it, a branch to reparent into.
// The destination and leaf state a priority of their own, different from what a root can add.
type priorityMembersTree struct {
	root, middle, leaf, destination, elsewhere, priority string
}

// seedPriorityMembersTree writes the relations and parent links through the routes the test races.
func seedPriorityMembersTree(t *testing.T, handler http.Handler) priorityMembersTree {
	t.Helper()
	createTestProject(t, handler, "CORE", "SIDE")
	for _, id := range []string{"change", "retained"} {
		createTestPriority(t, handler, map[string]any{
			"id": id, "title": id, "description": "# Why\n\nTrack the concurrent writes.",
		}, "alice")
	}
	root := seedPriorityIssue(t, handler, "CORE", "Tree root", "todo", "", nil)
	middle := seedPriorityIssue(t, handler, "SIDE", "Tree middle", "todo", root, nil)
	leaf := seedPriorityIssue(t, handler, "SIDE", "Tree leaf", "todo", middle, []string{"retained"})
	destination := seedPriorityIssue(t, handler, "SIDE", "Destination", "todo", "", []string{"retained"})
	elsewhere := seedPriorityIssue(t, handler, "SIDE", "Unrelated root", "todo", "", nil)
	return priorityMembersTree{root: root, middle: middle, leaf: leaf, destination: destination, elsewhere: elsewhere, priority: "change"}
}

// priorityMembersWrite describes a route write, or the legacy tuple insert that bypasses it.
type priorityMembersWrite struct {
	method, path                string
	body                        map[string]any
	status                      int
	legacyIssue, legacyPriority string
}

// patchPriorityMember makes a PATCH that changes exactly one field.
func patchPriorityMember(issue, field string, value any) priorityMembersWrite {
	return priorityMembersWrite{method: http.MethodPatch, path: "/api/v1/issues/" + issue, body: map[string]any{field: value}, status: http.StatusOK}
}

// startPriorityMembersWrite gives the write one backend and reports only after its handler
// answers or its SQL transaction finishes. A successful handler answer comes after commit.
func startPriorityMembersWrite(t *testing.T, ctx context.Context, deps Deps, write priorityMembersWrite) (uint32, <-chan error) {
	t.Helper()
	done := make(chan error, 1)
	if write.legacyIssue != "" {
		database, pid := oneConnectionStore(t, deps)
		go func() { done <- insertLegacyPriorityMember(ctx, database, write) }()
		return pid, done
	}
	handler, pid := oneConnectionHandler(t, deps)
	request := newDispatchRequest(t, write.method, write.path, write.body, "alice").WithContext(ctx)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		var err error
		if response.Code != write.status {
			err = fmt.Errorf("%s %s: status=%d body=%s, want %d", write.method, write.path, response.Code, response.Body.String(), write.status)
		}
		done <- err
	}()
	return pid, done
}

// insertLegacyPriorityMember takes the owner lock and appends the tuple without taking the
// deployment dependency lock first, as the release before the projection does.
func insertLegacyPriorityMember(ctx context.Context, database *store.Store, write priorityMembersWrite) error {
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := store.LockOwner(ctx, tx, store.IssueOwner(write.legacyIssue)); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		insert into priority_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		values ('issue', $1, 'advances', 'priority', $2, now(), $3::jsonb, 0, true)
	`, write.legacyIssue, write.legacyPriority, seededWriter); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// runPriorityMembersRace releases the gate only after reading both writers' waits. It reports
// each outcome separately so the projection check still runs on a base without the relation.
func runPriorityMembersRace(t *testing.T, database *store.Store, deps Deps, tree priorityMembersTree, point string, first, second priorityMembersWrite, deploymentWait bool) {
	t.Helper()
	ctx := testwait.Context(t)
	gate, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Rollback(context.Background())
	switch point {
	case "root owner":
		err = store.LockOwner(ctx, gate, store.IssueOwner(tree.root))
	case "root row":
		err = gate.QueryRow(ctx, `select key from issues where key = $1 for no key update`, tree.root).Scan(new(string))
	case "middle row":
		err = gate.QueryRow(ctx, `select key from issues where key = $1 for no key update`, tree.middle).Scan(new(string))
	}
	if err != nil {
		t.Fatalf("hold %s: %v", point, err)
	}
	firstPID, firstDone := startPriorityMembersWrite(t, ctx, deps, first)
	firstErr, firstEarly := storetest.WaitForQueuedBehind(t, gate, firstPID, firstDone)
	if firstEarly {
		t.Errorf("first write did not wait at the %s gate", point)
	}
	secondPID, secondDone := startPriorityMembersWrite(t, ctx, deps, second)
	secondErr, secondEarly := storetest.WaitForQueuedBehind(t, gate, secondPID, secondDone)
	behindFirst := false
	if !secondEarly {
		var blockers []int32
		var onDeployment bool
		if err := database.Pool.QueryRow(ctx, `
			select pg_blocking_pids(a.pid), exists (
				select from pg_locks
				where database = (select oid from pg_database where datname = current_database())
					and pid = a.pid and locktype = 'advisory' and not granted
					and classid = hashtext('dispatch-issue-dependencies-deployment')::oid and objid = 0 and objsubid = 2
			)
			from pg_stat_activity a where a.datname = current_database() and a.pid = $1
		`, int32(secondPID)).Scan(&blockers, &onDeployment); err != nil {
			t.Fatalf("read the second writer's lock: %v", err)
		}
		behindFirst = slices.Contains(blockers, int32(firstPID))
		if deploymentWait && !onDeployment {
			t.Error("the second write waited, but not on the deployment dependency lock")
		}
	}
	if !behindFirst {
		t.Error("the second write did not wait behind the first write")
	}
	if err := gate.Commit(ctx); err != nil {
		t.Fatalf("release %s: %v", point, err)
	}
	if !firstEarly {
		firstErr = testwait.Receive(t, "first priority write", firstDone)
	}
	if !secondEarly {
		secondErr = testwait.Receive(t, "second priority write", secondDone)
	}
	t.Logf("first committed=%t; second committed=%t; first waited=%t; second waited=%t; second waited behind first=%t", firstErr == nil, secondErr == nil, !firstEarly, !secondEarly, behindFirst)
	if firstErr != nil || secondErr != nil {
		t.Errorf("writes did not both commit: first=%v; second=%v", firstErr, secondErr)
	}
}
