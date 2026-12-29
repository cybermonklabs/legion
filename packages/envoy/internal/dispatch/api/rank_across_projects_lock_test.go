package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/boardrank"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestCreateWaitsForRankWithoutHoldingOwnersOrAnXID(t *testing.T) {
	t.Parallel()
	r := newCrossRankRig(t, nil)
	r.issue("QQ", "M", 1)
	rankHolder := r.holdRankKey("QQ")
	ctx, cancel := crossRankContext(t)
	defer cancel()
	create := r.send(ctx, "create", http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "QQ", "title": "New ranked issue", "spec": "# Specification\n\nA paragraph.", "force": true,
	})
	pid := r.rankKeyWaiter("QQ", "create", create)
	var observed []int32
	var assigned []int32
	if err := r.db.Pool.QueryRow(ctx, `select coalesce(array_agg(pid order by pid), '{}'),
		coalesce(array_agg(pid order by pid) filter (where backend_xid is not null), '{}')
		from pg_stat_activity where pid = any($1::int[])`, r.trace.backends("create")).Scan(&observed, &assigned); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(observed, int32(pid)) || len(assigned) != 0 {
		t.Fatalf("create waited on %d with observed request backends %v and assigned xids on %v", pid, observed, assigned)
	}
	projectOwner, err := store.TryLockOwners(ctx, r.db.Pool, store.ProjectOwner("QQ"))
	if err != nil || len(projectOwner) != 1 {
		t.Fatalf("a separate backend could not take the create's project owner: %v, %v", projectOwner, err)
	}
	if err := rankHolder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	createdIssue(t, "create", requireCrossRank(t, "create", create, http.StatusCreated))
	statements := r.trace.of("create")
	rankAt, numberAt := -1, -1
	for i, statement := range statements {
		if strings.Contains(statement.SQL, "pg_try_advisory_xact_lock") {
			rankAt = i
		}
		if strings.Contains(statement.SQL, "set next_number = next_number + 1") {
			numberAt = i
			break
		}
	}
	if rankAt < 0 || numberAt <= rankAt {
		t.Fatalf("rank statement index %d, next_number statement index %d", rankAt, numberAt)
	}
	if rankAt+1 != numberAt {
		t.Errorf("SQL between taking the rank lock and writing next_number: %v", statements[rankAt+1:numberAt])
	}
	t.Logf("create waited on backend %d with no XID on its observed backends %v, and a separate backend took the project owner; rank SQL %d, number SQL %d",
		pid, observed, rankAt, numberAt)
}

func TestIssueCreateMarkdownRankBoundary(t *testing.T) {
	for _, tc := range []struct {
		name   string
		outage bool
	}{
		{"ordinary", false},
		{"first-outage", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			trace := newCrossRankTrace(func(statement crossRankStatement) bool {
				switch {
				case strings.Contains(statement.SQL, "pg_try_advisory_xact_lock") &&
					strings.Contains(statement.SQL, "issue-rank:"):
					t.Log("rank-phase try")
				case strings.Contains(statement.SQL, "set next_number = next_number + 1"):
					t.Log("rank-phase number")
				case strings.TrimSpace(statement.SQL) == "commit":
					t.Log("rank-phase commit")
				}
				return false
			})
			project := brokerTestProject
			broker := newBrokerTokenRigOn(t, testServerOptions{
				tracer: trace, outageIssueProjects: []string{project},
			})
			r := &crossRankRig{t: t, h: broker.handler, db: broker.database, trace: trace, projects: map[string]bool{}}
			target := r.issue(project, "M", 1)
			issue := project + "-2"
			rank := r.holdRankKey(project)
			ctx, cancel := crossRankContext(t)
			defer cancel()
			body := map[string]any{"project": project, "title": "Rank boundary witness", "force": true,
				"spec": "# Rank scope specimen\n\nSee " + target + " in the specification."}
			request := newDispatchRequest(t, http.MethodPost, "/api/v1/issues", body, "alice")
			wantStatus := http.StatusCreated
			if tc.outage {
				caller := newBrokerCaller(t)
				broker.broker.Says("daemon", liveDaemonToken(caller.jkt))
				request = caller.presenting(t, http.MethodPost, "/api/v2/projects/"+project+"/legion-outages", "daemon",
					outageJoin(1, 1, "step", "rank comment specimen: "+target+" and "+issue))
				request.Header.Set(contracts.IdempotencyKeyHeader, "rank-markdown-first-outage")
				wantStatus = http.StatusOK
			}
			answer := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				response := httptest.NewRecorder()
				r.h.ServeHTTP(response, request.WithContext(crossRankMark(ctx, tc.name)))
				answer <- response
			}()
			pid := r.rankKeyWaiter(project, tc.name, answer)
			var hasXID bool
			if err := r.db.Pool.QueryRow(ctx, `select backend_xid is not null from pg_stat_activity where pid = $1`, pid).
				Scan(&hasXID); err != nil || hasXID {
				t.Fatalf("rank waiter PID %d has transaction ID = %t (%v)", pid, hasXID, err)
			}
			t.Logf("rank-phase waiting PID %d has no transaction ID", pid)
			if err := rank.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			response := requireCrossRank(t, tc.name, answer, wantStatus)
			if tc.outage {
				if got := decodeBody[legionOutageRecord](t, response).Issue; got != issue {
					t.Fatalf("outage issue %q, want %q", got, issue)
				}
				var comment, excerpt string
				if err := r.db.Pool.QueryRow(ctx, `select c.id::text, b.excerpt
					from comments c join comment_blocks b on b.comment_id = c.id and b.position = 1
					where c.issue_key = $1`, issue).Scan(&comment, &excerpt); err != nil {
					t.Fatal(err)
				}
				if excerpt != "Last start error: rank comment specimen: "+target+" and "+issue {
					t.Fatalf("stored second comment block excerpt %q", excerpt)
				}
				requireIndexedMentions(t, r.h, "first outage comment", "dispatch://"+issue+"/comment/"+comment,
					"dispatch://"+target, "dispatch://"+issue)
				if count := countRows(t, r.db, `select count(*) from core_outage_items i join core_outage_effects e
					using (project, item) where i.dispatch_issue = $1 and e.operation = 'join'`, issue); count != 1 {
					t.Fatalf("outage issue %s has %d matching join effects, want one", issue, count)
				}
			} else if got := createdIssue(t, tc.name, response).Key; got != issue {
				t.Fatalf("created issue %q, want %q", got, issue)
			}
			var eventTypes []string
			if err := r.db.Pool.QueryRow(ctx, `select array_agg(type order by id) from events
				where issue_key = $1 and type in ('issue.created', 'comment.created')`, issue).Scan(&eventTypes); err != nil {
				t.Fatal(err)
			}
			wantEvents := []string{"issue.created"}
			if tc.outage {
				wantEvents = append(wantEvents, "comment.created")
			}
			if !slices.Equal(eventTypes, wantEvents) {
				t.Fatalf("events for %s = %v; want %v", issue, eventTypes, wantEvents)
			}
			t.Logf("rank-phase ordered events for %s: %v", issue, eventTypes)
		})
	}
}

func TestConcurrentCreatesPublishOneIssueAndEventForEachNumber(t *testing.T) {
	t.Parallel()
	trace := newCrossRankTrace(func(statement crossRankStatement) bool {
		return statement.Request == "first create" && strings.Contains(statement.SQL, "set next_number = next_number + 1")
	})
	defer trace.Release()
	r := newCrossRankRig(t, trace)
	r.issue("QQ", "M", 1)
	before := r.snapshot()
	ctx, cancel := crossRankContext(t)
	defer cancel()
	create := func(name string) <-chan *httptest.ResponseRecorder {
		return r.send(ctx, name, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": "QQ", "title": name, "force": true,
		})
	}
	first := create("first create")
	number := testwait.Receive(t, "the first create to take its number", trace.arrived)
	second := create("second create")
	r.awaitBackendBehind(number.PID, "second create", second)
	trace.Release()
	firstIssue := createdIssue(t, "first create", requireCrossRank(t, "first create", first, http.StatusCreated))
	secondIssue := createdIssue(t, "second create", requireCrossRank(t, "second create", second, http.StatusCreated))
	var issueEvents int
	if err := r.db.Pool.QueryRow(ctx, `select count(*) from events where id > $1
		and type = 'issue.created' and issue_key = any($2)`, before.cursor, []string{firstIssue.Key, secondIssue.Key}).Scan(&issueEvents); err != nil {
		t.Fatal(err)
	}
	if firstIssue.Key != "QQ-2" || secondIssue.Key != "QQ-3" || len(r.snapshot().cards) != len(before.cards)+2 || issueEvents != 2 {
		t.Fatalf("concurrent creates: issue keys %s and %s, %d create events; want QQ-2 and QQ-3 with one row and event each",
			firstIssue.Key, secondIssue.Key, issueEvents)
	}
	r.between(secondIssue.Key, firstIssue.Key, "", true)
	t.Logf("both creates answered 201, two issue rows and two issue.created events")
}

func TestBoardWaiterDoesNotCountTheHoldersPreviouslyTracedBackend(t *testing.T) {
	t.Parallel()
	r := newCrossRankRig(t, nil)
	key := r.issue("QQ", "M", 1)
	earlierKey := r.issue("QQ", "N", 2)
	holder := r.holdOwners(key)
	pid := holder.Conn().PgConn().PID()
	const request = "previous request on a reused backend"
	if _, err := holder.Exec(crossRankMark(t.Context(), request), `select 1`); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(r.trace.backends(request), int32(pid)) {
		t.Fatalf("the request trace missed the fixture holder PID %d", pid)
	}
	if got := r.backendBehind(pid, request); got != 0 {
		t.Fatalf("backend %d has an unrelated historical trace but no blocker; probe reported waiter %d", pid, got)
	}
	requireReadOnlyIssueHold(t, holder, key)

	ctx, cancel := crossRankContext(t)
	defer cancel()
	other, err := r.db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { _ = other.Rollback(context.Background()) })
	waiter := other.Conn().PgConn().PID()
	lock := func(name, issue string) <-chan error {
		done := make(chan error, 1)
		returned := make(chan struct{})
		go func() {
			defer close(returned)
			done <- store.LockOwners(crossRankMark(ctx, name), other, store.IssueOwner(issue))
		}()
		testcleanup.Add(t, func() {
			cancel()
			<-returned
		})
		return done
	}
	earlierHolder := r.holdOwners(earlierKey)
	earlier := lock(request, earlierKey)
	if answer, early := storetest.WaitForQueuedBehind(t, earlierHolder, waiter, earlier); early {
		t.Fatalf("the previous request answered before its execution could be read: %v", answer)
	}
	active := r.trace.activeStatements(request)
	if got := r.backendBehindDuring(earlierHolder.Conn().PgConn().PID(), active); got != waiter {
		t.Fatalf("the previous request's running statement was not detected on backend %d: got %d", waiter, got)
	}
	if err := earlierHolder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the previous owner lock to finish", earlier); err != nil {
		t.Fatal(err)
	}
	const current = "current request on the reused backend"
	done := lock(current, key)
	if answer, early := storetest.WaitForQueuedBehind(t, holder, waiter, done); early {
		t.Fatalf("backend %d answered before it waited behind backend %d: %v", waiter, pid, answer)
	}
	if got := r.backendBehind(pid, request); got != 0 {
		t.Errorf("the previous request has finished on backend %d, but the probe reported waiter %d", waiter, got)
	}
	if got := r.backendBehindDuring(pid, active); got != 0 {
		t.Errorf("the previous statement ended before the database observation, but the probe reported its backend %d", got)
	}
	if got := r.backendBehind(pid, current); got != waiter {
		t.Errorf("the current request waits on backend %d, but the probe reported %d", waiter, got)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the current owner lock to finish", done); err != nil {
		t.Fatal(err)
	}
}

func TestCreateReleasesAnOwnerAliasedByARankFirstMove(t *testing.T) {
	t.Parallel()
	r := newCrossRankRig(t, nil)
	moved := r.issue("QQ", "M", 1)
	r.issue("PP", "A", 2)
	ctx, cancel := crossRankContext(t)
	defer cancel()
	var fresh string
	if err := r.db.Pool.QueryRow(ctx, `select 'QQ-' || n from (
		select n from generate_series(2, 500000) n
		where hashtext('issue:QQ-' || n) in (
			select hashtext('issue:PP-' || j) from generate_series(2, 500000) j
		)
		order by n limit 1
	) pair`).Scan(&fresh); err != nil {
		t.Fatalf("find two physical issue-owner aliases: %v", err)
	}
	var collided string
	if err := r.db.Pool.QueryRow(ctx, `select 'PP-' || n from generate_series(2, 500000) n
		where hashtext('issue:PP-' || n) = hashtext('issue:' || $1) order by n limit 1`, fresh).Scan(&collided); err != nil {
		t.Fatal(err)
	}
	seedExec(t, r.db, "number the new issue under the colliding owner", `
		update projects set next_number = split_part($1, '-', 2)::int where key = 'QQ'`, fresh)
	seedExec(t, r.db, "number the old move's neighbour under its alias", `
		update projects set next_number = split_part($1, '-', 2)::int where key = 'PP'`, collided)
	if neighbour := r.issue("PP", "P", 3); neighbour != collided {
		t.Fatalf("old move's neighbour = %s, want %s", neighbour, collided)
	}
	t.Logf("%s and %s share an issue owner lock", fresh, collided)
	// The fixture takes the two advisory locks used by the old move, in the old order.
	// A blocking create that keeps its fresh owner's lock would make that order cycle.
	old := r.holdRankKey("QQ")
	control, err := r.db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { _ = control.Rollback(context.Background()) })
	if err := store.LockOwners(ctx, control, store.IssueOwner(fresh)); err != nil {
		t.Fatal(err)
	}
	oldPID, controlPID := old.Conn().PgConn().PID(), control.Conn().PgConn().PID()
	waiting := make(chan error, 1)
	go func() {
		err := boardrank.Lock(ctx, control, "QQ")
		_ = control.Rollback(context.Background())
		waiting <- err
	}()
	testwait.Until(t, "the blocking create control to wait for the old move", func() (bool, bool) {
		var blocked bool
		if err := r.db.Pool.QueryRow(ctx, `select $1::int = any(pg_blocking_pids($2::int))`,
			oldPID, controlPID).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		return blocked, blocked
	})
	oldErr := store.LockOwners(ctx, old, store.IssueOwner(moved), store.IssueOwner(collided))
	_ = old.Rollback(ctx)
	newErr := testwait.Receive(t, "the blocking create control", waiting)
	if !store.ReadSQLState(errors.Join(oldErr, newErr)).Is(pgerrcode.DeadlockDetected) {
		t.Fatalf("reversed-owner control: old move %v, blocking create %v, want SQLSTATE 40P01", oldErr, newErr)
	}
	t.Logf("reversed-owner control found SQLSTATE 40P01: old move error=%v, blocking create error=%v", oldErr, newErr)

	old = r.holdRankKey("QQ")
	before := r.snapshot()
	create := r.send(ctx, "aliased create", http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "QQ", "title": "Create with a colliding owner", "force": true,
	})
	pid := r.rankKeyWaiter("QQ", "aliased create", create)
	var hasXID bool
	var owners int
	if err := r.db.Pool.QueryRow(ctx, `select backend_xid is not null, (
		select count(*) from pg_locks where pid = $1 and locktype = 'advisory' and granted
			and objsubid = 2 and classid = $2::int::oid)
		from pg_stat_activity where pid = $1`, pid, store.OwnerLockNamespace).Scan(&hasXID, &owners); err != nil {
		t.Fatal(err)
	}
	if hasXID || owners != 0 {
		t.Fatalf("create’s isolated wait held %d owners and xid=%v", owners, hasXID)
	}
	taken, err := store.TryLockOwners(ctx, old, store.IssueOwner(moved), store.IssueOwner(collided))
	if err != nil || len(taken) != 2 {
		t.Fatalf("the rank-first move could not take its issue owners: %v, %v", taken, err)
	}
	if err := old.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	created := createdIssue(t, "aliased create", requireCrossRank(t, "aliased create", create, http.StatusCreated))
	after := r.snapshot()
	var events int
	if err := r.db.Pool.QueryRow(ctx, `select count(*) from events
		where issue_key = $1 and type = 'issue.created' and id > $2`, fresh, before.cursor).Scan(&events); err != nil {
		t.Fatal(err)
	}
	if created.Key != fresh || len(after.cards) != len(before.cards)+1 || events != 1 {
		t.Fatalf("created %s, %d new issue rows, %d create events, want %s and one of each",
			created.Key, len(after.cards)-len(before.cards), events, fresh)
	}
	t.Logf("rank-first fixture committed, create answered 201 for %s, one issue row and one create event", fresh)
}

func TestCloseHoldsEligibilityRecipientBeforeProjectOwner(t *testing.T) {
	t.Parallel()
	r := newCrossRankRig(t, nil)
	blocker := r.issue("CORE", "M", 1)
	dependent := r.issue("CORE", "N", 2)
	patchRankOrderIssue(t, r.h, dependent, map[string]any{"needs_add": []string{blocker}})
	holder := r.holdOwners(dependent)
	ctx, cancel := crossRankContext(t)
	defer cancel()
	closed := r.send(ctx, "close", http.MethodPatch, "/api/v1/issues/"+blocker, map[string]any{"status": "done"})
	pid := r.awaitBehind(holder, "close", closed)
	var hasXID, holdsProject bool
	if err := r.db.Pool.QueryRow(ctx, `select backend_xid is not null, exists (
		select from pg_locks where pid = $1 and locktype = 'advisory' and granted
			and objsubid = 2 and classid = $2::int::oid and objid = hashtext('project:CORE')::oid)
		from pg_stat_activity where pid = $1`, pid, store.OwnerLockNamespace).Scan(&hasXID, &holdsProject); err != nil {
		t.Fatal(err)
	}
	if hasXID || holdsProject {
		t.Errorf("close backend %d waiting for the dependent owner: has xid = %v, holds project owner = %v, want false, false", pid, hasXID, holdsProject)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	requireCrossRank(t, "close", closed, http.StatusOK)
	var count int
	if err := r.db.Pool.QueryRow(ctx, `select count(*) from events where issue_key = $1 and type = $2`,
		dependent, model.IssueEligibilityChangedEventType).Scan(&count); err != nil || count != 1 {
		t.Fatalf("eligibility events for %s: %d, %v; want 1", dependent, count, err)
	}
	t.Logf("close backend %d held project owner=%v and xid=%v while waiting for %s; %d eligibility event", pid, holdsProject, hasXID, dependent, count)
}

func TestAPatchedCloseLocksTheIssuesThatWaitForItBeforeTheProject(t *testing.T) {
	t.Parallel()
	for _, move := range []struct {
		name, status string
		waitingOn    int
	}{
		{"a close", "done", 2},
		{"a reopen that changes its own eligibility", "todo", 2},
		{"a reopen that reopens its parent", "todo", 1},
		{"a reopen that reopens its grandparent", "todo", 0},
	} {
		t.Run(move.name, func(t *testing.T) {
			rig := newRuleRig(t, true)
			root := rig.file(t, "Root", "in_progress", "")
			parent := rig.file(t, "Parent", "in_progress", root)
			blocker := rig.file(t, "Blocker", "in_progress", parent)
			chain := []string{root, parent, blocker}
			waiting := rig.file(t, "Waits for "+chain[move.waitingOn], "todo", "")
			writeStatus := func(key, status string) *httptest.ResponseRecorder {
				return dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v1/issues/"+key,
					map[string]any{"status": status}, "alice")
			}
			requireTaken(t, "link "+waiting, dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v1/issues/"+waiting,
				map[string]any{"blocked_by": []string{chain[move.waitingOn]}}, "alice"), http.StatusOK)
			if move.status == "todo" {
				for i := len(chain) - 1; i >= 0; i-- {
					requireTaken(t, "close "+chain[i], writeStatus(chain[i], "done"), http.StatusOK)
				}
			}
			var previous int64
			if err := rig.database.Pool.QueryRow(t.Context(), `select coalesce(max(id), 0) from events`).Scan(&previous); err != nil {
				t.Fatal(err)
			}
			held, err := rig.database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			testcleanup.Add(t, func() { _ = held.Rollback(context.Background()) })
			if err := store.LockOwners(t.Context(), held, store.IssueOwner(waiting)); err != nil {
				t.Fatal(err)
			}
			handler, pid := oneConnectionHandler(t, rig.deps)
			request := newDispatchRequest(t, http.MethodPatch, "/api/v1/issues/"+blocker,
				map[string]any{"status": move.status}, "alice")
			answered := startResultRequest(handler, request)
			if response, early := storetest.WaitForQueuedBehind(t, held, pid, answered); early {
				t.Fatalf("%s answered %d %s before backend %d queued on the held owner of %s",
					move.name, response.Code, response.Body, pid, waiting)
			}
			var exactOwner bool
			if err := rig.database.Pool.QueryRow(t.Context(), `select exists (
				select from pg_locks lock
				where lock.pid = $1 and lock.locktype = 'advisory' and lock.objsubid = 2 and not lock.granted
					and lock.classid = $2::int::oid and lock.objid = hashtext('issue:' || $3)::oid
			)`, pid, store.OwnerLockNamespace, waiting).Scan(&exactOwner); err != nil || !exactOwner {
				t.Fatalf("backend %d did not wait for the exact issue owner of %s: %v", pid, waiting, err)
			}
			if _, err := held.Exec(t.Context(), `set local lock_timeout = '2s'`); err != nil {
				t.Fatal(err)
			}
			if err := store.LockOwners(t.Context(), held, store.ProjectOwner(ruleProject)); err != nil {
				t.Errorf("%s holds the project while it waits for %s: %v", move.name, waiting, err)
			}
			if err := held.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			requireTaken(t, move.name, awaitAnswer(t, answered, move.name), http.StatusOK)
			var count int
			if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from events
				where id > $1 and issue_key = $2 and type = $3`, previous, waiting,
				model.IssueEligibilityChangedEventType).Scan(&count); err != nil || count != 1 {
				t.Fatalf("eligibility events after %s by alice: %d, %v, want exactly one for %s", move.name, count, err, waiting)
			}
			if move.status == "todo" {
				rig.requireIssue(t, root, "in_progress", "")
				rig.requireIssue(t, parent, "in_progress", root)
			}
			rig.requireIssue(t, blocker, move.status, parent)
			t.Logf("alice changed %s to %s, with one eligibility event for %s", blocker, move.status, waiting)
		})
	}
}

func TestAnUnauthorizedPatchCannotCloseABlockerOrPublishEligibility(t *testing.T) {
	t.Parallel()
	rig := childStatusRig(t)
	tree := rig.managedTree(t, workingChild)
	waiting := rig.issue(t, nil, "", "todo")
	requireTaken(t, "link the waiting issue", rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+waiting,
		map[string]any{"blocked_by": []string{tree.child}}), http.StatusOK)
	keys := []string{tree.root, tree.child, waiting}
	before := childStatusSnapshotOf(t, rig, keys...)
	architect := rig.provenSession(t, childStatusArchitect)
	reply := architect.send(t, http.MethodPatch, "/api/v2/issues/"+tree.child, map[string]any{"status": "done"})
	requireChildStatusRefusal(t, reply, "STATUS_WRITE_NOT_PERMITTED", "only a person or the project's controller")
	requireChildStatusUnchanged(t, rig, before, keys...)
	t.Logf("proven managing architect %s received %d STATUS_WRITE_NOT_PERMITTED on %s; zero issue or event changes on %v",
		childStatusArchitect, reply.Code, tree.child, keys)
}

func TestRestoringRankRetriesWithoutHoldingItsOwners(t *testing.T) {
	t.Parallel()
	r := newCrossRankRig(t, nil)
	key := r.issue("QQ", "M", 1)
	holder := r.holdRankKey("QQ")
	ctx, cancel := crossRankContext(t)
	defer cancel()
	var sequence int
	if err := r.db.Pool.QueryRow(ctx, `select last_seq from issues where key = $1`, key).Scan(&sequence); err != nil {
		t.Fatal(err)
	}
	restore := context.WithValue(ctx, goingMutationKey{}, &goingRouteMutation{
		item: key, rank: new("N"), sequence: &sequence,
		keep: func(context.Context, pgx.Tx, *goingplan.Effect, int) error { return nil },
	})
	answer := r.send(restore, "restore", http.MethodPatch, "/api/v1/issues/"+key, map[string]any{})
	r.rankKeyWaiter("QQ", "restore", answer)
	if !slices.ContainsFunc(r.trace.of("restore"), func(s crossRankStatement) bool {
		return strings.Contains(s.SQL, "pg_try_advisory_xact_lock")
	}) {
		t.Error("the restored rank waited without first trying the lock in its write transaction")
	}
	owners := []store.Owner{store.IssueOwner(key), store.ProjectOwner("QQ")}
	if got, err := store.TryLockOwners(ctx, r.db.Pool, owners...); err != nil || len(got) != len(owners) {
		t.Fatalf("owner locks during the separate rank wait: got %v, %v, want both available", got, err)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	requireCrossRank(t, "restore", answer, http.StatusOK)
	var rank string
	var events int
	if err := r.db.Pool.QueryRow(ctx, `select rank, (select count(*) from events where issue_key = $1
		and type = 'issue.updated' and seq > $2) from issues where key = $1`, key, sequence).Scan(&rank, &events); err != nil || rank != "N" || events != 1 {
		t.Fatalf("restored issue %s: rank=%q, events=%d, error=%v, want N and one event", key, rank, events, err)
	}
}

func testCrossRankRestarts(t *testing.T) {
	t.Run("two-runs", func(t *testing.T) {
		r := newCrossRankRig(t, nil)
		a := r.issue("AA", "M", 1)
		x, y := r.issue("PP", "M", 2), r.issue("QQ", "M", 3)
		z := r.issue("RR", "M", 4)
		holder := r.holdOwners(a, x, y, z)
		ctx, cancel := crossRankContext(t)
		defer cancel()
		moveX := r.send(ctx, "equal X", http.MethodPatch, "/api/v1/issues/"+x, crossRankPlace(a, y))
		moveY := r.send(ctx, "equal Y", http.MethodPatch, "/api/v1/issues/"+y, crossRankPlace(a, x))
		r.awaitBehind(holder, "equal X", moveX)
		r.awaitBehind(holder, "equal Y", moveY)
		if err := holder.Commit(context.Background()); err != nil {
			t.Fatal(err)
		}
		answers := []*httptest.ResponseRecorder{testwait.Receive(t, "equal X", moveX), testwait.Receive(t, "equal Y", moveY)}
		for _, answer := range answers {
			if answer.Code != http.StatusOK {
				t.Fatalf("a move of the two runs: %d %s", answer.Code, answer.Body)
			}
		}
		keys := crossRankKeys(r.snapshot().cards)
		if slices.Index(keys, a) != 0 || slices.Index(keys, z) != 3 {
			t.Fatalf("the two runs' order: %v; want %s first and %s last", keys, a, z)
		}
	})
	t.Run("new-run-member", func(t *testing.T) {
		r := newCrossRankRig(t, nil)
		a, b := r.issue("AA", "M", 1), r.issue("BB", "M", 2)
		c := r.issue("CC", "M", 4)
		moved := r.issue("PP", "z", 5)
		holder := r.holdOwners(c)
		ctx, cancel := crossRankContext(t)
		defer cancel()
		answer := r.send(ctx, "joining run", http.MethodPatch, "/api/v1/issues/"+moved, crossRankPlace(a, b))
		r.awaitBehind(holder, "joining run", answer)
		joined := r.issue("DD", "M", 3)
		before := r.snapshot()
		joinedOwner := r.holdOwners(joined)
		if err := holder.Commit(context.Background()); err != nil {
			t.Fatal(err)
		}
		r.awaitBehind(joinedOwner, "joining run", answer)
		rowWrite := testwait.Context(t)
		if _, err := joinedOwner.Exec(rowWrite, `update issues set title = title where key = $1`, joined); err != nil {
			t.Fatalf("a write of %s under its owner lock: %v; the move wrote its row without that lock", joined, err)
		}
		if err := joinedOwner.Commit(context.Background()); err != nil {
			t.Fatal(err)
		}
		requireCrossRank(t, "joining run", answer, http.StatusOK)
		r.between(moved, a, b, true)
		r.keepsOthers(before, moved)
		r.between(joined, b, c, true)
	})
}

func testCrossRankWaitsForCreate(t *testing.T) {
	trace := newCrossRankTrace(func(s crossRankStatement) bool {
		return s.Request == "Q create" && strings.Contains(s.SQL, "order by rank desc limit 1")
	})
	defer trace.Release()
	r := newCrossRankRig(t, trace)
	a, q1, moved := r.issue("AA", "M", 1), r.issue("QQ", "M", 2), r.issue("PP", "z", 3)
	ctx, cancel := crossRankContext(t)
	defer cancel()
	create := r.send(ctx, "Q create", http.MethodPost, "/api/v1/issues", map[string]any{"project": "QQ", "title": "New in Q", "force": true})
	testwait.Receive(t, "the create to read Q's last rank", trace.arrived)
	move := r.send(ctx, "equal move", http.MethodPatch, "/api/v1/issues/"+moved, crossRankPlace(a, q1))
	r.awaitBackendBehind(trace.txBackend("Q create"), "equal move", move)
	trace.Release()
	created := createdIssue(t, "Q create", requireCrossRank(t, "Q create", create, http.StatusCreated))
	requireCrossRank(t, "equal move", move, http.StatusOK)
	r.between(moved, a, q1, true)
	var shared int
	var last string
	if err := r.db.Pool.QueryRow(context.Background(), `select count(*) - count(distinct rank),
		(select key from issues where project_key = 'QQ' order by rank desc limit 1) from issues where project_key = 'QQ'`).Scan(&shared, &last); err != nil {
		t.Fatal(err)
	}
	if shared != 0 || last != created.Key {
		t.Fatalf("Q holds %d shared ranks and %s last, want none and %s", shared, last, created.Key)
	}
}

func testCrossRankCollidingKeys(t *testing.T) {
	r := newCrossRankRig(t, nil)
	var pair []string
	if err := r.db.Pool.QueryRow(context.Background(), `select array_agg(p order by p collate "C") from (
		select p from (select 'K' || n as p from generate_series(1, 400000) as n) names
		where hashtext('issue-rank:' || p) = (
			select hashtext('issue-rank:' || ('K' || n)) from generate_series(1, 400000) as n
			group by 1 having count(*) > 1 limit 1)
		limit 2) found`).Scan(&pair); err != nil || len(pair) != 2 {
		t.Fatalf("find two project names of one rank key: %v %v", pair, err)
	}
	p, tt := pair[0], pair[1]
	if r.rankKey(p) != r.rankKey(tt) {
		t.Fatalf("%s and %s give keys %d and %d", p, tt, r.rankKey(p), r.rankKey(tt))
	}
	var rr string
	if err := r.db.Pool.QueryRow(context.Background(), `select p from (select 'K' || n as p from generate_series(1, 400000) as n) names
		where p collate "C" > $1::text collate "C" and p collate "C" < $2::text collate "C"
			and hashtext('issue-rank:' || p) <> hashtext('issue-rank:' || $1::text)
		order by p collate "C" limit 1`, p, tt).Scan(&rr); err != nil {
		t.Fatalf("find a project name between %s and %s: %v", p, tt, err)
	}
	if !(p < rr && rr < tt) || r.rankKey(rr) == r.rankKey(p) {
		t.Fatalf("R %s is not between %s and %s by name with a key of its own", rr, p, tt)
	}
	a, r1 := r.issue("AA", "M", 1), r.issue(rr, "M", 2)
	c, r2 := r.issue("BB", "N", 3), r.issue(rr, "N", 4)
	movedP, movedT := r.issue(p, "y", 5), r.issue(tt, "z", 6)
	ctx, cancel := crossRankContext(t)
	defer cancel()
	holder := r.holdOwners(a, c)
	first := r.send(ctx, "keys P R", http.MethodPatch, "/api/v1/issues/"+movedP, crossRankPlace(a, r1))
	second := r.send(ctx, "keys R T", http.MethodPatch, "/api/v1/issues/"+movedT, crossRankPlace(c, r2))
	r.awaitBehind(holder, "keys P R", first)
	r.awaitBehind(holder, "keys R T", second)
	if err := holder.Commit(context.Background()); err != nil {
		t.Fatal(err)
	}
	requireCrossRank(t, "keys P R", first, http.StatusOK)
	requireCrossRank(t, "keys R T", second, http.StatusOK)
	r.between(movedP, a, r1, true)
	r.between(movedT, c, r2, true)
}

func testCrossRankContention(t *testing.T) {
	t.Run("four-collisions", func(t *testing.T) {
		r := newCrossRankRig(t, nil)
		a, b, moved := r.issue("AA", "M", 1), r.issue("BB", "M", 2), r.issue("PP", "z", 3)
		r.issue("TAIL", "zz", 4)
		before := r.snapshot()
		holder := r.holdRankKey("BB")
		ctx, cancel := crossRankContext(t)
		defer cancel()
		answer := r.send(ctx, "four collisions", http.MethodPatch, "/api/v1/issues/"+moved, crossRankPlace(a, b))
		for collision := 1; collision <= 4; collision++ {
			r.rankKeyWaiter("BB", "four collisions", answer)
			owners, err := r.db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			testcleanup.Add(t, func() { _ = owners.Rollback(context.Background()) })
			if err := store.LockOwners(ctx, owners, store.IssueOwner(a), store.IssueOwner(b), store.IssueOwner(moved)); err != nil {
				t.Fatalf("collision %d: the owners stay held during the rank wait: %v", collision, err)
			}
			_ = owners.Rollback(context.Background())
			if collision == 4 {
				break
			}
			next, err := r.db.Pool.Begin(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			testcleanup.Add(t, func() { _ = next.Rollback(context.Background()) })
			queued := make(chan error, 1)
			go func() {
				_, err := next.Exec(context.Background(), `select pg_advisory_xact_lock(hashtext('issue-rank:' || $1))`, "BB")
				queued <- err
			}()
			nextPID := next.Conn().PgConn().PID()
			testwait.Eventually(t, "the next blocker to queue behind the held key", func() bool {
				queued, err := storetest.QueuedBehind(context.Background(), holder, nextPID)
				if err != nil {
					t.Fatal(err)
				}
				return queued
			})
			if err := holder.Commit(context.Background()); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the next blocker to take the key", queued); err != nil {
				t.Fatal(err)
			}
			holder = next
		}
		if err := holder.Commit(context.Background()); err != nil {
			t.Fatal(err)
		}
		requireCrossRank(t, "four collisions", answer, http.StatusOK)
		r.between(moved, a, b, true)
		r.keepsOthers(before, moved)
		r.events(before, moved)
	})
	t.Run("cancel-separate-wait", func(t *testing.T) {
		r := newCrossRankRig(t, nil)
		a, b, moved := r.issue("AA", "M", 1), r.issue("BB", "M", 2), r.issue("PP", "z", 3)
		untouched := r.written()
		r.holdRankKey("BB")
		ctx, cancel := context.WithCancel(testwait.Context(t))
		answer := r.send(ctx, "cancelled wait", http.MethodPatch, "/api/v1/issues/"+moved, crossRankPlace(a, b))
		waiter := r.rankKeyWaiter("BB", "cancelled wait", answer)
		cancel()
		testwait.Receive(t, "the cancelled move to return", answer)
		testwait.Eventually(t, "the cancelled wait's backend to hold and wait for no lock", func() bool {
			var locks int
			err := r.db.Pool.QueryRow(context.Background(), `select count(*) from pg_locks where pid = $1 and locktype = 'advisory'`, waiter).Scan(&locks)
			return err == nil && locks == 0
		})
		if now := r.written(); now != untouched {
			t.Fatal("the cancelled move changed issues or events")
		}
	})
}

func testCrossRankEqualVersusOrdinary(t *testing.T) {
	trace := newCrossRankTrace(func(s crossRankStatement) bool {
		return s.Request == "same-project move" && strings.Contains(s.SQL, "pg_try_advisory_xact_lock")
	})
	defer trace.Release()
	r := newCrossRankRig(t, trace)
	a, q1 := r.issue("AA", "M", 1), r.issue("QQ", "M", 2)
	q2, q3 := r.issue("QQ", "R", 3), r.issue("QQ", "W", 4)
	moved := r.issue("PP", "z", 5)
	ctx, cancel := crossRankContext(t)
	defer cancel()
	ordinary := r.send(ctx, "same-project move", http.MethodPatch, "/api/v1/issues/"+q3, crossRankPlace(q1, q2))
	testwait.Receive(t, "the same-project move to take Q's rank lock", trace.arrived)
	equal := r.send(ctx, "equal move", http.MethodPatch, "/api/v1/issues/"+moved, crossRankPlace(a, q1))
	r.awaitBackendBehind(trace.txBackend("same-project move"), "equal move", equal)
	trace.Release()
	requireCrossRank(t, "same-project move", ordinary, http.StatusOK)
	requireCrossRank(t, "equal move", equal, http.StatusOK)
	r.between(moved, a, q1, true)
	r.between(q3, q1, q2, false)
}

func testCrossRankLoneNeighbourVersusEqualRun(t *testing.T) {
	trace := newCrossRankTrace(func(s crossRankStatement) bool {
		return s.Request == "equal move" && strings.Contains(s.SQL, "as w(key, rank)")
	})
	defer trace.Release()
	r := newCrossRankRig(t, trace)
	a, b := r.issue("AA", "M", 1), r.issue("BB", "M", 2)
	c, d := r.issue("CC", "M", 3), r.issue("DD", "N", 5)
	equalMoved, loneMoved := r.issue("PP", "z", 6), r.issue("RR", "y", 7)
	ctx, cancel := crossRankContext(t)
	defer cancel()
	equal := r.send(ctx, "equal move", http.MethodPatch, "/api/v1/issues/"+equalMoved, crossRankPlace(a, b))
	testwait.Receive(t, "the equal move to write its run", trace.arrived)
	holder := trace.txBackend("equal move")
	lone := r.send(ctx, "lone move", http.MethodPatch, "/api/v1/issues/"+loneMoved, crossRankPlace("", d))
	testwait.Until(t, "the move before "+d+" to wait for the equal move", func() (uint32, bool) {
		select {
		case early := <-lone:
			t.Fatalf("the move before %s answered %d %s while the equal move held %s, the issue on its neighbour's other side", d, early.Code, early.Body, c)
		default:
		}
		pid := trace.txBackend("lone move")
		var blocked bool
		if err := r.db.Pool.QueryRow(context.Background(), `select $1::int = any(pg_blocking_pids($2::int))`, holder, pid).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		return pid, pid != 0 && blocked
	})
	trace.Release()
	requireCrossRank(t, "equal move", equal, http.StatusOK)
	requireCrossRank(t, "lone move", lone, http.StatusOK)
	r.between(equalMoved, a, b, true)
	r.between(loneMoved, c, d, true)
}

func testCrossRankEqualVersusDependencyWrite(t *testing.T, field string) {
	trace := newCrossRankTrace(func(s crossRankStatement) bool {
		return s.Request == "create under a parent" && strings.Contains(s.SQL, "hashtext('dispatch-issue-dependencies'), hashtext($1)")
	})
	defer trace.Release()
	r := newCrossRankRig(t, trace)
	a, b := r.issue("AA", "M", 1), r.issue("BB", "M", 2)
	moved := r.issue("PP", "z", 4)
	ctx, cancel := crossRankContext(t)
	defer cancel()
	create := r.send(ctx, "create under a parent", http.MethodPost, "/api/v1/issues", map[string]any{"project": "PP", "title": "Child of the moved issue", "parent": moved, "force": true})
	testwait.Receive(t, "the create to take PP's dependency lock", trace.arrived)
	body := crossRankPlace(a, b)
	if field == "parent" {
		body["parent"] = a
	} else {
		body["priority"] = 2
	}
	move := r.send(ctx, "combined move", http.MethodPatch, "/api/v1/issues/"+moved, body)
	testwait.Eventually(t, "the combined move to wait for PP's dependency lock", func() bool {
		select {
		case early := <-move:
			t.Fatalf("the combined move answered %d %s before it waited for PP's dependency lock", early.Code, early.Body)
		default:
		}
		pid := r.trace.txBackend("combined move")
		var waiting bool
		if err := r.db.Pool.QueryRow(context.Background(), `select exists (select from pg_locks where not granted and pid = $1
			and locktype = 'advisory' and objsubid = 2
			and database = (select oid from pg_database where datname = current_database())
			and classid = hashtext('dispatch-issue-dependencies')::oid and objid = hashtext('PP')::oid)`, pid).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return pid != 0 && waiting
	})
	trace.Release()
	child := createdIssue(t, "create under a parent", requireCrossRank(t, "create under a parent", create, http.StatusCreated))
	response := requireCrossRank(t, "combined move", move, http.StatusOK)
	r.between(moved, a, b, true)
	if child.Parent == nil || *child.Parent != moved {
		t.Fatalf("the create's parent: %v, want %s", child.Parent, moved)
	}
	issue := decodeBody[model.Issue](t, response)
	if field == "parent" && (issue.Parent == nil || *issue.Parent != a) {
		t.Fatalf("the combined move's parent: %v, want %s", issue.Parent, a)
	}
	if field == "priority" && (issue.Priority == nil || *issue.Priority != 2) {
		t.Fatalf("the combined move's priority: %v, want 2", issue.Priority)
	}
}
