package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheRuleHoldsOnlyInTheProjectsItLists(t *testing.T) {
	t.Parallel()
	rig := newListedRuleRig(t)
	for _, writer := range ruleStatusWriters {
		t.Run(writer.name, func(t *testing.T) {
			t.Parallel()
			listedParent := rig.fileIn(t, ruleProject, writer.name+": a listed project's parent", "in_progress", "")
			listedChild := rig.fileIn(t, ruleProject, writer.name+": its open child", "todo", listedParent)
			closing := writer.write(listedParent, "done")
			requireRefusedByTheRule(t, closing, rig.send(t, closing))
			rig.requireIssue(t, listedParent, "in_progress", "")
			rig.requireIssue(t, listedChild, "todo", listedParent)

			unlistedParent := rig.fileIn(t, ruleUnlistedProject, writer.name+": an unlisted project's parent", "in_progress", "")
			unlistedChild := rig.fileIn(t, ruleUnlistedProject, writer.name+": its open child", "todo", unlistedParent)
			closing = writer.write(unlistedParent, "done")
			requireTakenByTheRule(t, closing, rig.send(t, closing))
			rig.requireIssue(t, unlistedParent, "done", "")
			rig.requireIssue(t, unlistedChild, "todo", unlistedParent)
		})
	}
}

func TestAListedParentCannotCloseOverAnOpenUnlistedChild(t *testing.T) {
	t.Parallel()
	rig := newListedRuleRig(t)
	parent := rig.fileIn(t, ruleProject, "Listed parent over an unlisted open child", "in_progress", "")
	child := rig.fileIn(t, ruleUnlistedProject, "Unlisted open child", "todo", parent)
	closing := patchOf(parent, map[string]any{"status": "done"})
	requireRefusedByTheRule(t, closing, rig.send(t, closing))
	rig.requireIssue(t, parent, "in_progress", "")
	rig.requireIssue(t, child, "todo", parent)
}

func TestAnUnlistedChildsReopenMovesItsClosedListedParent(t *testing.T) {
	t.Parallel()
	rig := newListedRuleRig(t)
	parent := rig.fileIn(t, ruleProject, "Closed listed parent", "in_progress", "")
	child := rig.fileIn(t, ruleUnlistedProject, "Closed unlisted child", "done", parent)
	setIssueStatus(t, rig.handler, parent, "done")
	reopen := patchOf(child, map[string]any{"status": "todo"})
	requireTakenByTheRule(t, reopen, rig.send(t, reopen))
	rig.requireIssue(t, child, "todo", parent)
	rig.requireIssue(t, parent, "in_progress", "")
	for key, status := range map[string]string{child: "todo", parent: "in_progress"} {
		var count int
		err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from engine_events
			where issue_key=$1 and owner_event_id is null and type='issue.status_changed'
			and payload->'payload'->>'old_status'='done'
			and payload->'payload'->>'new_status'=$2`, key, status).Scan(&count)
		if err != nil || count != 1 {
			t.Fatalf("%s: %d reopen facts (want one), error %v", key, count, err)
		}
	}
}

func TestCrossProjectReopenWaitsForTheLowerProjectBeforeTakingTheHigher(t *testing.T) {
	t.Parallel()
	rig := newListedRuleRig(t)
	parent := rig.fileIn(t, ruleProject, "Closed parent in the lower project", "in_progress", "")
	child := rig.fileIn(t, ruleUnlistedProject, "Closed child in the higher project", "done", parent)
	setIssueStatus(t, rig.handler, parent, "done")
	ctx := t.Context()
	holder, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	var cursor int64
	if err := holder.QueryRow(ctx, `select last from project_event_seq where project=$1 for update`, ruleProject).Scan(&cursor); err != nil {
		t.Fatal(err)
	}
	reopen := patchOf(child, map[string]any{"status": "todo"})
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- rig.send(t, reopen) }()
	joined := false
	defer func() {
		_ = holder.Rollback(ctx)
		if !joined {
			testwait.Receive(t, "reopen finishes after release of its project counter", done)
		}
	}()
	storetest.WaitForLockWaiters(t, holder, 1)
	if err := holder.QueryRow(ctx, `select last from project_event_seq where project=$1 for update nowait`, ruleUnlistedProject).Scan(&cursor); err != nil {
		t.Fatalf("the reopen took %s before it could take %s: %v", ruleUnlistedProject, ruleProject, err)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	response := testwait.Receive(t, "reopen after both counters are free", done)
	joined = true
	requireTakenByTheRule(t, reopen, response)
	rig.requireIssue(t, parent, "in_progress", "")
}

func TestStatusBoundaryUsesDeploymentLockOnlyForListedCloseOrParentBasis(t *testing.T) {
	t.Parallel()
	rig := newListedRuleRig(t)
	unlistedParent := rig.fileIn(t, ruleUnlistedProject, "Unlisted parent", "todo", "")
	open := rig.fileIn(t, ruleUnlistedProject, "Unlisted open child", "todo", unlistedParent)
	closed := rig.fileIn(t, ruleUnlistedProject, "Unlisted closed child", "done", unlistedParent)
	listed := rig.fileIn(t, ruleProject, "Listed root", "todo", "")
	listedParent := rig.fileIn(t, ruleProject, "Listed parent", "todo", "")
	cross := rig.fileIn(t, ruleUnlistedProject, "Open child of listed parent", "todo", listedParent)
	for _, row := range []struct {
		key, status string
		wait        bool
	}{
		{open, "done", false},
		{closed, "todo", false},
		{listed, "done", true},
		{cross, "done", true},
	} {
		t.Run(row.key, func(t *testing.T) {
			ctx := t.Context()
			gate, err := rig.database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer gate.Rollback(ctx)
			if err := lockDeploymentIssueDependencies(ctx, gate); err != nil {
				t.Fatal(err)
			}
			handler, pid := oneConnectionHandler(t, rig.deps)
			answer := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				answer <- dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+row.key, map[string]string{"status": row.status}, "alice")
			}()
			response, finished := storetest.WaitForQueuedBehind(t, gate, pid, answer)
			if err := gate.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			if !finished {
				response = testwait.Receive(t, "status write after deployment dependency lock release", answer)
			}
			requireTaken(t, "status boundary written", response, http.StatusOK)
			if waited := !finished; waited != row.wait {
				t.Errorf("waited on deployment dependency lock = %t, want %t", waited, row.wait)
			}
		})
	}
}

func TestOpenStatusWriteDoesNotTakeTheDeploymentLock(t *testing.T) {
	t.Parallel()
	rig := newListedRuleRig(t)
	parent := rig.fileIn(t, ruleProject, "Rule parent", "in_progress", "")
	child := rig.fileIn(t, ruleUnlistedProject, "Open child", "todo", parent)
	ctx := t.Context()
	if _, err := rig.database.Pool.Exec(ctx, `insert into issue_engine_state (issue_key, mode) values ($1, 'a2')`, parent); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.database.Pool.Exec(ctx, `insert into work_records(issue_key) values($1)`, parent); err != nil {
		t.Fatal(err)
	}
	gate, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Rollback(ctx)
	if err := lockDeploymentIssueDependencies(ctx, gate); err != nil {
		t.Fatal(err)
	}
	handler, pid := oneConnectionHandler(t, rig.deps)
	answer := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answer <- dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+child, map[string]string{"status": "in_progress"}, "alice")
	}()
	response, finished := storetest.WaitForQueuedBehind(t, gate, pid, answer)
	if !finished {
		if err := gate.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		testwait.Receive(t, "blocked open status write to finish", answer)
		t.Fatal("a write between two open states waited on the deployment dependency lock")
	}
	requireTaken(t, "the open status write did not wait", response, http.StatusOK)
	var facts int
	if err := rig.database.Pool.QueryRow(ctx, `select count(*) from events where issue_key=$1 and type='issue.close_basis'`, parent).Scan(&facts); err != nil || facts != 0 {
		t.Fatalf("open status write appended %d parent basis facts (%v)", facts, err)
	}
}

func TestOpenStatusWriteReplansWhenTheIssueClosesBeforeItsOwnerLock(t *testing.T) {
	t.Parallel()
	rig := newListedRuleRig(t)
	parent := rig.fileIn(t, ruleProject, "Rule parent before close", "in_progress", "")
	child := rig.fileIn(t, ruleUnlistedProject, "Open child before close", "todo", parent)
	ctx := t.Context()
	closing, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer closing.Rollback(ctx)
	if err := store.LockOwners(ctx, closing, store.IssueOwner(parent), store.IssueOwner(child)); err != nil {
		t.Fatal(err)
	}
	handler, pid := oneConnectionHandler(t, rig.deps)
	answer := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answer <- dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+child, map[string]string{"status": "in_progress"}, "alice")
	}()
	if reply, finished := storetest.WaitForQueuedBehind(t, closing, pid, answer); finished {
		t.Fatalf("open status write ignored the owner lock: %d %s", reply.Code, reply.Body)
	}
	if _, err := closing.Exec(ctx, `update issues set status='done',closed_at=now() where key in ($1,$2)`, parent, child); err != nil {
		t.Fatal(err)
	}
	if err := closing.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	requireTaken(t, "replanned status write", testwait.Receive(t, "replanned status write to finish", answer), http.StatusOK)
	rig.requireIssue(t, child, "in_progress", parent)
	rig.requireIssue(t, parent, "in_progress", "")
}

func TestForcedStatusBoundaryRetryHandlesAListedAncestorAttachedAfterPlanning(t *testing.T) {
	t.Parallel()
	rig := newListedRuleRig(t)
	ancestor := rig.fileIn(t, ruleProject, "Listed ancestor", "todo", "")
	parent := rig.fileIn(t, ruleUnlistedProject, "Unlisted parent before move", "todo", "")
	child := rig.fileIn(t, ruleUnlistedProject, "Open child before close", "todo", parent)
	ctx := t.Context()
	closing, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer closing.Rollback(ctx)
	if err := store.LockOwner(ctx, closing, store.IssueOwner(child)); err != nil {
		t.Fatal(err)
	}

	gate := storetest.NewStatementGate()
	config := rig.database.Pool.Config()
	config.ConnConfig.Tracer = gate
	handler, pid := oneConnectionHandlerOn(t, rig.deps, config)
	var reparented *httptest.ResponseRecorder
	gate.Arm(func(query pgx.TraceQueryStartData) bool {
		return query.SQL == fullPatchChainRead && len(query.Args) == 1 && query.Args[0] == child
	}, func(context.Context, *pgx.Conn) {
		reparented = rig.send(t, patchOf(parent, map[string]any{"parent": ancestor}))
	})
	answer := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answer <- dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+child, map[string]string{"status": "in_progress"}, "alice")
	}()
	if reply, finished := storetest.WaitForQueuedBehind(t, closing, pid, answer); finished {
		t.Fatalf("open status write ignored the owner lock: %d %s", reply.Code, reply.Body)
	}
	if _, err := closing.Exec(ctx, `update issues set status='done', closed_at=now() where key=$1`, child); err != nil {
		t.Fatal(err)
	}
	if err := closing.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	reply := testwait.Receive(t, "forced status boundary retry to finish", answer)
	if reparented == nil {
		t.Fatal("the retry did not reach the owner lock plan")
	}
	requireTaken(t, "attach the listed ancestor after boundary planning", reparented, http.StatusOK)
	rig.requireIssue(t, parent, "todo", ancestor)
	switch reply.Code {
	case http.StatusOK:
		rig.requireIssue(t, child, "in_progress", parent)
	case http.StatusConflict:
		refusal := decodeBody[struct {
			Code string `json:"code"`
		}](t, reply)
		if refusal.Code != "PARENT_CONTENDED" {
			t.Fatalf("status write refusal = %s, want PARENT_CONTENDED", reply.Body)
		}
		rig.requireIssue(t, child, "done", parent)
	default:
		t.Fatalf("status write after the listed ancestor moved: %d %s, want 200 or 409 PARENT_CONTENDED", reply.Code, reply.Body)
	}
}

func TestCreateUnderRuleParentDoesNotInvertOutageJoinLocks(t *testing.T) {
	t.Parallel()
	rig := newListedRuleRig(t)
	parent := rig.fileIn(t, ruleProject, "Outage issue", "in_progress", "")
	ctx := t.Context()
	join, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer join.Rollback(ctx)
	if err := store.LockOwner(ctx, join, store.ProjectOwner(ruleProject)); err != nil {
		t.Fatal(err)
	}
	handler, pid := oneConnectionHandler(t, rig.deps)
	answer := make(chan *httptest.ResponseRecorder, 1)
	go func() { answer <- createIssueUnder(t, handler, ruleProject, "New child", parent, nil) }()
	if reply, finished := storetest.WaitForQueuedBehind(t, join, pid, answer); finished {
		t.Fatalf("create did not wait on the project owner: %d %s", reply.Code, reply.Body)
	}
	if _, err := join.Exec(ctx, `set local lock_timeout = '250ms'`); err != nil {
		t.Fatal(err)
	}
	if err := store.LockOwner(ctx, join, store.IssueOwner(parent)); err != nil {
		_ = join.Rollback(ctx)
		testwait.Receive(t, "blocked create to finish", answer)
		t.Fatalf("the create took the outage issue before its project: %v", err)
	}
	if err := join.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	requireTaken(t, "create after outage join's project and owner locks", testwait.Receive(t, "create to finish", answer), http.StatusCreated)
}

func TestACreateUnderAClosedListedParentRefusesAnUnlistedChild(t *testing.T) {
	t.Parallel()
	rig := newListedRuleRig(t)
	parent := rig.fileIn(t, ruleProject, "Closed listed parent of no new child", "done", "")
	write := ruleWrite{http.MethodPost, "/api/v1/issues", map[string]any{"project": ruleUnlistedProject, "title": "Unlisted child filed under it", "parent": parent, "force": true}}
	requireRefusedByTheRule(t, write, rig.send(t, write))
	rig.requireIssue(t, parent, "done", "")
}

func TestAMoveUnderAClosedListedParentRefusesAnOpenUnlistedChild(t *testing.T) {
	t.Parallel()
	rig := newListedRuleRig(t)
	parent := rig.fileIn(t, ruleProject, "Closed listed parent of no moved child", "done", "")
	moved := rig.fileIn(t, ruleUnlistedProject, "Unlisted open issue kept off it", "todo", "")
	write := patchOf(moved, map[string]any{"parent": parent})
	requireRefusedByTheRule(t, write, rig.send(t, write))
	rig.requireIssue(t, moved, "todo", "")
	rig.requireIssue(t, parent, "done", "")
}

func TestAnUnlistedParentCanCloseOverAnOpenListedChild(t *testing.T) {
	t.Parallel()
	rig := newListedRuleRig(t)
	parent := rig.fileIn(t, ruleUnlistedProject, "Unlisted parent over a listed open child", "in_progress", "")
	child := rig.fileIn(t, ruleProject, "Listed open child", "todo", parent)
	closing := patchOf(parent, map[string]any{"status": "done"})
	requireTakenByTheRule(t, closing, rig.send(t, closing))
	rig.requireIssue(t, parent, "done", "")
	rig.requireIssue(t, child, "todo", parent)
}

func TestAListedChildsReopenLeavesItsUnlistedParentClosed(t *testing.T) {
	t.Parallel()
	rig := newListedRuleRig(t)
	parent := rig.fileIn(t, ruleUnlistedProject, "Closed unlisted parent", "in_progress", "")
	child := rig.fileIn(t, ruleProject, "Closed listed child", "done", parent)
	setIssueStatus(t, rig.handler, parent, "done")
	reopen := patchOf(child, map[string]any{"status": "todo"})
	requireTakenByTheRule(t, reopen, rig.send(t, reopen))
	rig.requireIssue(t, child, "todo", parent)
	rig.requireIssue(t, parent, "done", "")
}

func TestACreateUnderAClosedUnlistedParentTakesAListedChild(t *testing.T) {
	t.Parallel()
	rig := newListedRuleRig(t)
	parent := rig.fileIn(t, ruleUnlistedProject, "Closed unlisted parent of a new child", "done", "")
	write := ruleWrite{http.MethodPost, "/api/v1/issues", map[string]any{"project": ruleProject, "title": "Listed child filed under it", "parent": parent, "force": true}}
	requireTakenByTheRule(t, write, rig.send(t, write))
	rig.requireIssue(t, parent, "done", "")
}

func TestAMoveUnderAClosedUnlistedParentTakesAnOpenListedChild(t *testing.T) {
	t.Parallel()
	rig := newListedRuleRig(t)
	parent := rig.fileIn(t, ruleUnlistedProject, "Closed unlisted parent of a moved child", "done", "")
	moved := rig.fileIn(t, ruleProject, "Listed open issue moved under it", "todo", "")
	write := patchOf(moved, map[string]any{"parent": parent})
	requireTakenByTheRule(t, write, rig.send(t, write))
	rig.requireIssue(t, moved, "todo", parent)
	rig.requireIssue(t, parent, "done", "")
}

func TestACreateOrMoveUnderAClosedParentIsRefusedWhileAListedClosedIssueAboveWouldGainAnOpenOne(t *testing.T) {
	t.Parallel()
	rig := newListedRuleRig(t)
	for _, row := range []struct {
		name, project string
		move          bool
	}{
		{"create listed child", ruleProject, false},
		{"create unlisted child", ruleUnlistedProject, false},
		{"move listed child", ruleProject, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			grandparent := rig.fileIn(t, ruleProject, row.name+": listed grandparent", "in_progress", "")
			parent := rig.fileIn(t, ruleUnlistedProject, row.name+": closed unlisted parent", "done", grandparent)
			setIssueStatus(t, rig.handler, grandparent, "done")
			if row.move {
				moved := rig.fileIn(t, row.project, "Listed open issue kept off the closed parent", "todo", "")
				write := patchOf(moved, map[string]any{"parent": parent})
				requireRefusedByTheRule(t, write, rig.send(t, write))
				rig.requireIssue(t, moved, "todo", "")
			} else {
				write := ruleWrite{http.MethodPost, "/api/v1/issues", map[string]any{"project": row.project, "title": row.name, "parent": parent, "force": true}}
				requireRefusedByTheRule(t, write, rig.send(t, write))
			}
			rig.requireIssue(t, grandparent, "done", "")
			rig.requireIssue(t, parent, "done", grandparent)
			var children int
			if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from issues where parent_key = $1`, parent).Scan(&children); err != nil || children != 0 {
				t.Errorf("the refused write left %d issues under %s (%v), want none", children, parent, err)
			}
		})
	}
}

func TestAStatusChangeThatReopensNamesTheClosedIssuesItMoves(t *testing.T) {
	t.Parallel()
	rig := newRuleRig(t, true)
	top := rig.file(t, "Closed top", "in_progress", "")
	upper := rig.file(t, "Closed upper issue", "in_progress", top)
	leaf := rig.file(t, "Closed leaf", "done", upper)
	setIssueStatus(t, rig.handler, upper, "done")
	setIssueStatus(t, rig.handler, top, "done")
	want := []string{leaf + " todo", upper + " in_progress", top + " in_progress"}
	changed := func(t *testing.T, label string, response *httptest.ResponseRecorder) []string {
		t.Helper()
		if response.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%.400s, want 200", label, response.Code, response.Body.String())
		}
		var answer struct {
			Changed []struct{ Key, Status string } `json:"changed"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
			t.Fatalf("%s: decode %s: %v", label, response.Body.String(), err)
		}
		got := make([]string, 0, len(answer.Changed))
		for _, entry := range answer.Changed {
			got = append(got, entry.Key+" "+entry.Status)
		}
		return got
	}
	path := "/api/v1/issues/" + leaf + "/status-change"
	if got := changed(t, "the dry run", dispatchRequest(t, rig.handler, http.MethodPost, path, map[string]any{"status": "todo", "dry_run": true}, "alice")); !slices.Equal(got, want) {
		t.Errorf("the dry run lists %q, want %q", got, want)
	}
	rig.requireIssue(t, top, "done", "")
	const key = "reopen-under-closed-issues"
	first := changed(t, "the call", keyedRequest(t, rig.handler, http.MethodPost, path, map[string]any{"status": "todo"}, "alice", key))
	if !slices.Equal(first, want) {
		t.Errorf("the call's answer lists %q, want %q", first, want)
	}
	rig.requireIssue(t, upper, "in_progress", top)
	rig.requireIssue(t, top, "in_progress", "")
	if again := changed(t, "the repeat", keyedRequest(t, rig.handler, http.MethodPost, path, map[string]any{"status": "todo"}, "alice", key)); !slices.Equal(again, first) {
		t.Errorf("the repeat under the same key lists %q, want the first answer's %q", again, first)
	}
}
