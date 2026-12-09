package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Observe the PostgreSQL cause, not just a handler's 500. A deadlock control must
// find 40P01, and a passing race must not hide one behind an HTTP error mapping.
// Each recorder belongs to one server and can run beside the other tests.
type projectionSQLTrace struct {
	mu     sync.Mutex
	states []string
}

func (r *projectionSQLTrace) record(err error) {
	var failure *pgconn.PgError
	if errors.As(err, &failure) {
		r.mu.Lock()
		r.states = append(r.states, failure.Code)
		r.mu.Unlock()
	}
}

func (r *projectionSQLTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (r *projectionSQLTrace) TraceQueryEnd(_ context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	r.record(data.Err)
}

func (r *projectionSQLTrace) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (r *projectionSQLTrace) TraceBatchQuery(_ context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	r.record(data.Err)
}

func (r *projectionSQLTrace) TraceBatchEnd(_ context.Context, _ *pgx.Conn, data pgx.TraceBatchEndData) {
	r.record(data.Err)
}

func (r *projectionSQLTrace) requireDeadlock(t *testing.T, want bool) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if got := slices.Contains(r.states, "40P01"); got != want {
		t.Fatalf("PostgreSQL states = %v; want deadlock present=%t", r.states, want)
	}
}

func beginProjectionTx(t *testing.T, database *store.Store) pgx.Tx {
	t.Helper()
	tx, err := database.Pool.Begin(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return tx
}

func projectionExec(t *testing.T, tx pgx.Tx, sql string, args ...any) {
	t.Helper()
	if _, err := tx.Exec(testwait.Context(t), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

// Include the issue, its events and both projections, so a refused request cannot
// pass merely by leaving parent_key alone while committing another part of its write.
func projectionIssueState(t *testing.T, database *store.Store, key string) string {
	t.Helper()
	var state string
	if err := database.Pool.QueryRow(t.Context(), `select jsonb_build_object(
		'issue', to_jsonb(i),
		'events', (select jsonb_agg(to_jsonb(e) order by e.id) from events e where e.issue_key = i.key),
		'members', (select jsonb_agg(to_jsonb(m) order by m.priority_id) from priority_members m where m.issue_key = i.key),
		'resolved', (select to_jsonb(r) from issue_resolved r where r.issue_key = i.key),
		'advances', (select jsonb_agg(to_jsonb(t) order by t.seq) from priority_tuples t where t.from_kind = 'issue' and t.from_id = i.key),
		'components', (select to_jsonb(c) from issue_components c where c.issue_key = i.key)
	)::text from issues i where i.key = $1`, key).Scan(&state); err != nil {
		t.Fatalf("read the committed state of %s: %v", key, err)
	}
	return state
}

func requireProjectionConflict(t *testing.T, response *httptest.ResponseRecorder) {
	t.Helper()
	if got := dependencyAnswerOf(t, response); got != (dependencyAnswer{http.StatusServiceUnavailable, "WRITE_CONFLICT"}) || response.Header().Get("Retry-After") != "1" {
		t.Fatalf("answered %d Retry-After %q %s; want 503 WRITE_CONFLICT, Retry-After 1", response.Code, response.Header().Get("Retry-After"), response.Body)
	}
}

func requireProjectionState(t *testing.T, database *store.Store, key, want string) {
	t.Helper()
	if got := projectionIssueState(t, database, key); got != want {
		t.Fatalf("refused write changed %s:\ngot %s\nwant %s", key, got, want)
	}
}

func TestAMarkedReparentRefusesAnUnmarkedTargetWriterAndCommitsWhenResent(t *testing.T) {
	t.Parallel()
	trace := &projectionSQLTrace{}
	rig := newPriorityMembersRaceRig(t, testServerOptions{tracer: trace})
	createTestProject(t, rig.handler, "ALPHA", "BETA")
	c := seedDependencyIssue(t, rig, "ALPHA", "C", "", nil)
	d := seedDependencyIssue(t, rig, "ALPHA", "D", c, nil)
	q := seedDependencyIssue(t, rig, "BETA", "New parent", "", nil)
	writer := beginProjectionTx(t, rig.database)
	projectionExec(t, writer, `update issues set status = 'in_progress' where key = $1`, d)
	var marker string
	if err := writer.QueryRow(t.Context(), `select coalesce(current_setting('dispatch.dependency_locks', true), '')`).Scan(&marker); err != nil || marker != "" {
		t.Fatalf("outside writer marker=%q, error=%v; want none", marker, err)
	}
	before, beforeQ := projectionIssueState(t, rig.database, c), projectionIssueState(t, rig.database, q)
	write := dependencyPatch("v1", c, map[string]any{"parent": q, "title": "Must roll back too"})
	// Keep the real target-row writer open until the response, not until a timer.
	response := write.send(t, rig)
	requireProjectionConflict(t, response)
	requireProjectionState(t, rig.database, c, before)
	requireProjectionState(t, rig.database, q, beforeQ)
	if err := writer.Commit(t.Context()); err != nil {
		t.Fatalf("commit raw target writer: %v", err)
	}
	if resent := write.send(t, rig); resent.Code != http.StatusOK {
		t.Fatalf("resend after raw writer commits: %d %s", resent.Code, resent.Body)
	}
	requirePriorityMembersCensus(t, rig)
	trace.requireDeadlock(t, false)
}

func requireIssueResolvedCensus(t *testing.T, rig *dependencyRaceRig, differingIssue string) {
	t.Helper()
	report, err := graphcensus.CensusIssueResolved(t.Context(), rig.database)
	if err != nil {
		t.Fatalf("take issue_resolved census: %v", err)
	}
	var output strings.Builder
	report.Write(&output)
	if differingIssue == "" {
		if !report.Equal() {
			t.Fatalf("issue_resolved differs from its walk:\n%s", output.String())
		}
		return
	}
	inTable := slices.ContainsFunc(report.ReportedOnlyInTable, func(row graphcensus.IssueResolvedRow) bool { return row.IssueKey == differingIssue })
	inWalk := slices.ContainsFunc(report.ReportedOnlyInWalk, func(row graphcensus.IssueResolvedRow) bool { return row.IssueKey == differingIssue })
	if report.Equal() || !inTable || !inWalk {
		t.Fatalf("fault did not leave the expected mismatched row of %s on both sides:\n%s", differingIssue, output.String())
	}
	t.Logf("fault left %s unequal to its walk:\n%s", differingIssue, output.String())
}

func raceResolvedSource(t *testing.T, components, sourceFirst, fault bool) {
	t.Helper()
	options := testServerOptions{}
	if fault {
		options.dependencyFault = faultNoRepoTreeLock
		if components {
			options.dependencyFault = faultNoComponentsTreeLock
		}
	}
	trace := &projectionSQLTrace{}
	options.tracer = trace
	rig := newPriorityMembersRaceRig(t, options)
	createTestProject(t, rig.handler, "ALPHA")
	a := seedDependencyIssue(t, rig, "ALPHA", "Ancestor A", "", nil)
	x := seedDependencyIssue(t, rig, "ALPHA", "Child X", a, nil)
	source := priorityMembersPatch(a, map[string]any{"repo": "example/projection"})
	var consumer priorityMembersWrite
	if components {
		y := seedDependencyIssue(t, rig, "ALPHA", "Moving subtree Y", "", nil)
		seedDependencyIssue(t, rig, "ALPHA", "Child of Y", y, nil)
		source = priorityMembersPatch(a, map[string]any{"components": map[string]any{"mode": "none", "reason": "Process work"}})
		consumer = priorityMembersPatch(y, map[string]any{"parent": x})
	} else {
		consumer = priorityMembersCreate(t, rig, "ALPHA", map[string]any{"parent": x})
	}
	first, second := source, consumer
	mode := "ShareLock" // The second write is the create.
	if components || !sourceFirst {
		mode = "ExclusiveLock"
	}
	if !sourceFirst {
		first, second = second, first
	}
	race := newPriorityMembersRace(t, rig)
	one := race.start(first)
	pid := race.park(one, 0)
	two := race.start(second)
	if fault {
		race.park(two, pid) // Both recomputes read before either source change commits.
	} else {
		requirePriorityMembersWait(t, race.wait(two, pid), priorityMembersWaitKey(t, rig, a), pid, mode)
	}
	race.commit(one)
	if !fault {
		race.park(two, 0)
	}
	race.commit(two)
	wantDifference := ""
	if fault {
		wantDifference = consumer.key
	}
	requireIssueResolvedCensus(t, rig, wantDifference)
	trace.requireDeadlock(t, false)
}

func TestRepoAndComponentsWritesBesideSubtreeWritesLeaveIssueResolvedEqualToItsWalk(t *testing.T) {
	t.Parallel()
	for _, components := range []bool{false, true} {
		for _, sourceFirst := range []bool{false, true} {
			t.Run(fmt.Sprintf("components=%t/source_first=%t", components, sourceFirst), func(t *testing.T) {
				raceResolvedSource(t, components, sourceFirst, false)
			})
		}
	}
}

func TestTheResolvedRigCatchesRepoAndComponentsWritesWithNoTreeLock(t *testing.T) {
	t.Parallel()
	for _, components := range []bool{false, true} {
		for _, sourceFirst := range []bool{false, true} {
			t.Run(fmt.Sprintf("components=%t/source_first=%t", components, sourceFirst), func(t *testing.T) {
				raceResolvedSource(t, components, sourceFirst, true)
			})
		}
	}
}

// The row trigger is AFTER UPDATE, not an event-insert barrier: it proves the
// writer already owns D and the status PATCH has not appended child.status on P.
func armProjectionRowWrite(t *testing.T, race *priorityMembersRace, key, column string) dependencyBarrier {
	t.Helper()
	barrier := armDependencyWrite(t, race.ctx, race.rig, "row:"+key)
	execDependencySQL(t, race.rig, fmt.Sprintf(`
		create function projection_test_row_park() returns trigger language plpgsql as $$
		begin
			if new.key = %s then perform pg_advisory_xact_lock_shared(%d, %d); end if;
			return null;
		end $$;
		create trigger projection_test_row_park after update of %s on issues
		for each row execute function projection_test_row_park();
	`, quoteLiteral(key), dependencyBarrierNamespace, barrier.id, column))
	return barrier
}

// Change only the target row-lock clause in the database's real function. The
// surrounding recompute, its target walk and its stored-field copy stay real.
func changeProjectionTargetLock(t *testing.T, rig *dependencyRaceRig, replacement string) {
	t.Helper()
	var definition string
	if err := rig.database.Pool.QueryRow(t.Context(), `select pg_get_functiondef('priority_members_recompute(text[],text,boolean)'::regprocedure)`).Scan(&definition); err != nil {
		t.Fatal(err)
	}
	if strings.Count(definition, "for share nowait") != 1 {
		t.Fatalf("target row-lock clause is not unique in priority_members_recompute")
	}
	execDependencySQL(t, rig, strings.Replace(definition, "for share nowait", replacement, 1))
}

func raceProjectionFields(t *testing.T, event, advances bool, lock string) {
	t.Helper()
	trace := &projectionSQLTrace{}
	rig := newPriorityMembersRaceRig(t, testServerOptions{tracer: trace})
	createTestProject(t, rig.handler, "ALPHA", "BETA")
	g := seedDependencyIssue(t, rig, "ALPHA", "G", "", nil)
	p := seedDependencyIssue(t, rig, "ALPHA", "P", g, nil)
	d := seedDependencyIssue(t, rig, "ALPHA", "D", p, nil)
	if !(g < p && p < d) {
		t.Fatalf("fixture keys must satisfy G < P < D: %s %s %s", g, p, d)
	}
	priority := createTestPriority(t, rig.handler, map[string]any{"title": "Membership added by recompute"}, "alice").ID
	q := seedPriorityIssue(t, rig.handler, "BETA", "New parent", "", "", []string{priority})
	var resolvedBefore string
	if err := rig.database.Pool.QueryRow(t.Context(), `select coalesce(priority::text, 'none') from issue_resolved where issue_key = $1`, g).Scan(&resolvedBefore); err != nil {
		t.Fatal(err)
	}
	marked := priorityMembersPatch(g, map[string]any{"parent": q})
	if advances {
		marked = priorityMembersPatch(g, map[string]any{"advances": []string{priority}})
	}
	// No issue in G's subtree is a member yet. Without the row lock the recompute
	// would insert D with old fields, invisible to the field writer's own trigger.
	var members int
	if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from priority_members where issue_key = $1`, d).Scan(&members); err != nil || members != 0 {
		t.Fatalf("D initially has %d member rows, error=%v; want zero", members, err)
	}
	if lock != "for share nowait" {
		changeProjectionTargetLock(t, rig, lock)
	}
	race := newPriorityMembersRace(t, rig)
	column := "status"
	write := dependencyPatch("v1", d, map[string]any{"status": "in_progress"})
	status := http.StatusOK
	if event {
		column = "last_seq"
		write = dependencyWriteRequest{method: http.MethodPost, route: "/api/v1/issues/" + d + "/comments", body: map[string]any{"body": "An event while recompute reads D"}}
		status = http.StatusCreated
	}
	row := armProjectionRowWrite(t, race, d, column)
	b := startDependencyWrite(t, race.ctx, rig, write, &race.running)
	bPID := race.parkAt(priorityMembersCall{key: d, call: b, check: func() {
		t.Fatalf("D's writer answered before the row barrier: %d %s", b.answer.Code, b.answer.Body)
	}}, row, 0)
	before := projectionIssueState(t, rig.database, g)
	if lock == "for share nowait" {
		marked.status = http.StatusServiceUnavailable
	}
	a := race.start(marked)
	if lock == "for share nowait" {
		wait := awaitDependencyPark(t, race.ctx, rig, a.call, a.barrier, bPID)
		if wait.pid != 0 {
			t.Fatalf("marked recompute waited instead of refusing the target writer: %+v", wait)
		}
		requireProjectionConflict(t, a.call.answer)
		requireProjectionState(t, rig.database, g, before)
	} else if lock == "" {
		requirePriorityMembersHeldLock(t, rig, race.park(a, bPID), "ShareLock")
	} else {
		wait := race.wait(a, bPID)
		if wait.kind != "transactionid" || !slices.Contains(wait.blockers, bPID) {
			t.Fatalf("waiting recompute did not wait for D's writer: %+v", wait)
		}
		// G and P precede D, so the waiting FOR SHARE has already locked P.
		requirePriorityMembersHeldLock(t, rig, wait.pid, "ShareLock")
	}
	row.release(t, race.ctx)
	if lock == "for share" {
		// The status PATCH now appends child.status on P. P is held by A, which
		// waits for D held by B: the actual backend cycle must yield 40P01.
		a.barrier.release(t, race.ctx)
		testwait.Receive(t, "the waiting recompute to end", a.call.done)
		testwait.Receive(t, "the status PATCH in the deadlock control to end", b.done)
		trace.requireDeadlock(t, true)
		return
	}
	testwait.Receive(t, "D's field writer to commit before the marked recompute", b.done)
	if b.answer.Code != status {
		t.Fatalf("D's writer answered %d %s; want %d", b.answer.Code, b.answer.Body, status)
	}
	if lock == "" {
		race.commit(a)
		report := readPriorityMembersCensus(t, rig)
		if !slices.ContainsFunc(report.ReportedFieldsDiffering, func(diff graphcensus.PriorityMemberFieldsDifference) bool {
			return diff.IssueKey == d && diff.PriorityID == priority &&
				(diff.Stored.LastSeq != nil && diff.Issue.LastSeq != nil && *diff.Stored.LastSeq != *diff.Issue.LastSeq ||
					diff.Stored.Status != nil && diff.Issue.Status != nil && *diff.Stored.Status != *diff.Issue.Status)
		}) {
			t.Fatalf("removing the target lock did not leave stale fields on D:\n%s", priorityMembersCensusText(report))
		}
		t.Logf("removed target lock left stale D fields:\n%s", priorityMembersCensusText(report))
	} else {
		a.barrier.release(t, race.ctx)
		if resent := marked.request.send(t, rig); resent.Code != http.StatusOK {
			t.Fatalf("resend after D commits: %d %s", resent.Code, resent.Body)
		}
		requirePriorityMembersCensus(t, rig)
		requireInheritedPriorityMember(t, rig, priority, d)
	}
	var resolvedAfter string
	if err := rig.database.Pool.QueryRow(t.Context(), `select coalesce(priority::text, 'none') from issue_resolved where issue_key = $1`, g).Scan(&resolvedAfter); err != nil || resolvedAfter != resolvedBefore {
		t.Fatalf("marked write changed G's resolved priority from %s to %s (error=%v); this race must not queue inherited-priority events", resolvedBefore, resolvedAfter, err)
	}
	trace.requireDeadlock(t, false)
}

func TestAMarkedRecomputeRefusesAStatusOrEventWriterBeforeCopyingItsFields(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name            string
		event, advances bool
	}{
		{"status beside reparent", false, false},
		{"event beside reparent", true, false},
		{"status beside advances", false, true},
	} {
		t.Run(row.name, func(t *testing.T) { raceProjectionFields(t, row.event, row.advances, "for share nowait") })
	}
}

func TestTheFieldsRigFindsStaleFieldsWhenTheTargetRowLockIsRemoved(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name            string
		event, advances bool
	}{
		{"status beside reparent", false, false},
		{"event beside reparent", true, false},
		{"status beside advances", false, true},
	} {
		t.Run(row.name, func(t *testing.T) { raceProjectionFields(t, row.event, row.advances, "") })
	}
}

func TestTheFieldsRigFindsADeadlockWhenTheTargetRowLockWaits(t *testing.T) {
	t.Parallel()
	for _, advances := range []bool{false, true} {
		t.Run(fmt.Sprintf("advances=%t", advances), func(t *testing.T) { raceProjectionFields(t, false, advances, "for share") })
	}
}

func raceProjectionTitleHolder(t *testing.T, wait bool) {
	t.Helper()
	trace := &projectionSQLTrace{}
	rig := newPriorityMembersRaceRig(t, testServerOptions{tracer: trace})
	createTestProject(t, rig.handler, "ALPHA", "BETA")
	c := seedDependencyIssue(t, rig, "ALPHA", "C", "", nil)
	d := seedDependencyIssue(t, rig, "ALPHA", "D", c, nil)
	e := seedDependencyIssue(t, rig, "ALPHA", "Earlier titled event", "", nil)
	priority := createTestPriority(t, rig.handler, map[string]any{"title": "The title holder's inherited membership"}, "alice").ID
	q := seedPriorityIssue(t, rig.handler, "BETA", "New parent", "", "", []string{priority})
	if wait {
		changeProjectionTargetLock(t, rig, "for share")
	}
	// A's real PATCH appends the titled event on E before it reparents C. Force
	// only its title constraint immediately; all recomputes remain deferred.
	// B's real comment stamps the same session, with its title still deferred.
	execDependencySQL(t, rig, fmt.Sprintf(`
		create function projection_test_comment_title() returns trigger language plpgsql as $$
		begin
			if new.issue_key = %s then
				new.actor := '{"kind":"session","id":"projection-session","origin":{"session_title":"Projection session"}}'::jsonb;
			end if;
			return new;
		end $$;
		create trigger projection_test_comment_title before insert on events
		for each row execute function projection_test_comment_title();
		create function projection_test_title_before_reparent() returns trigger language plpgsql as $$
		begin
			if new.key = %s then
				if current_setting('dispatch.dependency_locks', true) is distinct from 'tree' then
					raise exception 'reparent must be tree-marked';
				end if;
				set constraints events_session_title immediate;
				with appended as (
					insert into events (issue_key, seq, type, actor, payload, notify)
					select key, last_seq + 1, 'comment.created',
					'{"kind":"session","id":"projection-session","origin":{"session_title":"Projection session"}}'::jsonb, '{}'::jsonb, false
					from issues where key = %s returning seq, created_at
				)
				update issues set last_seq = appended.seq, last_event_at = appended.created_at,
					last_event_at_seq = appended.seq from appended where key = %s;
			end if;
			return new;
		end $$;
		create trigger projection_test_title_before_reparent before update of parent_key on issues
		for each row execute function projection_test_title_before_reparent();
	`, quoteLiteral(d), quoteLiteral(c), quoteLiteral(e), quoteLiteral(e)))
	race := newPriorityMembersRace(t, rig)
	row := armProjectionRowWrite(t, race, d, "last_seq")
	b := startDependencyWrite(t, race.ctx, rig, dependencyWriteRequest{
		method: http.MethodPost, route: "/api/v1/issues/" + d + "/comments", body: map[string]any{"body": "The same session comments on D"},
	}, &race.running)
	bPID := race.parkAt(priorityMembersCall{key: d, call: b, check: func() {
		t.Fatalf("D's comment answered before the row barrier: %d %s", b.answer.Code, b.answer.Body)
	}}, row, 0)
	beforeC, beforeE := projectionIssueState(t, rig.database, c), projectionIssueState(t, rig.database, e)
	write := priorityMembersPatch(c, map[string]any{"parent": q})
	a := race.start(write)
	if wait {
		waiting := race.wait(a, bPID)
		if waiting.kind != "transactionid" || !slices.Contains(waiting.blockers, bPID) {
			t.Fatalf("A did not wait for D while holding the session title: %+v", waiting)
		}
		requirePriorityMembersHeldLock(t, rig, waiting.pid, "ShareLock")
	} else {
		if waiting := awaitDependencyPark(t, race.ctx, rig, a.call, a.barrier, bPID); waiting.pid != 0 {
			t.Fatalf("A waited rather than refusing D: %+v", waiting)
		}
		requireProjectionConflict(t, a.call.answer)
		requireProjectionState(t, rig.database, c, beforeC)
		requireProjectionState(t, rig.database, e, beforeE)
	}
	row.release(t, race.ctx)
	a.barrier.release(t, race.ctx)
	testwait.Receive(t, "the same-session comment to answer", b.done)
	if wait {
		testwait.Receive(t, "the title-holder deadlock control to answer", a.call.done)
		trace.requireDeadlock(t, true)
		return
	}
	if b.answer.Code != http.StatusCreated {
		t.Fatalf("same-session comment: %d %s", b.answer.Code, b.answer.Body)
	}
	if resent := write.request.send(t, rig); resent.Code != http.StatusOK {
		t.Fatalf("resend titled reparent: %d %s", resent.Code, resent.Body)
	}
	var title string
	if err := rig.database.Pool.QueryRow(t.Context(), `select title from session_titles where session_id = 'projection-session'`).Scan(&title); err != nil || title != "Projection session" {
		t.Fatalf("session title=%q, error=%v", title, err)
	}
	requirePriorityMembersCensus(t, rig)
	requireInheritedPriorityMember(t, rig, priority, d)
	trace.requireDeadlock(t, false)
}

func TestAMarkedTitleHolderRefusesACommentWriterAndCommitsWhenResent(t *testing.T) {
	t.Parallel()
	raceProjectionTitleHolder(t, false)
}

func TestTheTitleHolderRigFindsADeadlockWhenTheTargetRowLockWaits(t *testing.T) {
	t.Parallel()
	raceProjectionTitleHolder(t, true)
}

// Execute the writers' own SQL, not a second version of it in this fixture.
// Both files are already in api_test's Bazel data (the module's go_tree and README).
func projectionOutsideSQL(t *testing.T, seed bool, key string) string {
	t.Helper()
	path := "../../../cmd/dispatch/README.md"
	if seed {
		path = "../../../cmd/dispatch-seed/write_events.go"
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read outside writer %s: %v", path, err)
	}
	text := string(data)
	if seed {
		_, text, _ = strings.Cut(text, "func (r *seedRun) settleEventCounters(")
		_, text, _ = strings.Cut(text, "`")
		statement, _, found := strings.Cut(text, "`")
		if !found || !strings.HasPrefix(statement, "update issues i set last_seq") {
			t.Fatalf("cannot find settleEventCounters' issue statement in %s", path)
		}
		return statement
	}
	start := strings.Index(text, "do $$\ndeclare\n    member_key constant text := 'EXAMPLE-1';")
	if start < 0 {
		t.Fatalf("cannot find the parent repair SQL in %s", path)
	}
	statement, _, found := strings.Cut(text[start:], "\n$$;")
	if !found {
		t.Fatalf("parent repair SQL in %s has no end", path)
	}
	return strings.Replace(statement+"\n$$;", "'EXAMPLE-1'", quoteLiteral(key), 1)
}

func raceProjectionOutsideWriter(t *testing.T, seed, earlyKey bool) {
	t.Helper()
	trace := &projectionSQLTrace{}
	rig := newPriorityMembersRaceRig(t, testServerOptions{tracer: trace})
	createTestProject(t, rig.handler, "ALPHA")
	var p string
	if !seed {
		p = seedDependencyIssue(t, rig, "ALPHA", "Parent", "", nil)
	}
	i := seedDependencyIssue(t, rig, "ALPHA", "I", p, nil)
	outside := beginProjectionTx(t, rig.database)
	outsidePID := outside.Conn().PgConn().PID()
	race := newPriorityMembersRace(t, rig)
	row := armProjectionRowWrite(t, race, i, "status")
	patch := startDependencyWrite(t, race.ctx, rig, dependencyPatch("v1", i, map[string]any{"status": "in_progress"}), &race.running)
	patchPID := race.parkAt(priorityMembersCall{key: i, call: patch, check: func() {
		t.Fatalf("status PATCH answered before the row barrier: %d %s", patch.answer.Code, patch.answer.Body)
	}}, row, 0)
	if earlyKey {
		projectionExec(t, outside, `select priority_members_lock()`)
		requirePriorityMembersHeldLock(t, rig, int32(outsidePID), "ExclusiveLock")
	}
	statement := projectionOutsideSQL(t, seed, i)
	done := make(chan error, 1)
	race.running.Go(func() {
		if _, err := outside.Exec(race.ctx, statement); err != nil {
			done <- err
			return
		}
		done <- outside.Commit(race.ctx)
	})
	// Watch this outside backend, not a count that background settlement could meet.
	if err, early := storetest.WaitForQueuedBehind(t, row.tx, outsidePID, done); early {
		t.Fatalf("outside backend answered before waiting for PATCH backend %d: %v", patchPID, err)
	}
	var queued bool
	if err := rig.database.Pool.QueryRow(race.ctx, `select $1 = any(pg_blocking_pids($2))`, patchPID, int32(outsidePID)).Scan(&queued); err != nil || !queued {
		t.Fatalf("outside writer does not directly wait for PATCH backend %d: queued=%t error=%v", patchPID, queued, err)
	}
	row.release(t, race.ctx)
	testwait.Receive(t, "the status PATCH beside outside SQL to answer", patch.done)
	outsideErr := testwait.Receive(t, "the outside SQL to commit", done)
	if earlyKey {
		trace.record(outsideErr)
		trace.requireDeadlock(t, true)
		return
	}
	if patch.answer.Code != http.StatusOK || outsideErr != nil {
		t.Fatalf("PATCH=%d %s; outside writer=%v; want both commits", patch.answer.Code, patch.answer.Body, outsideErr)
	}
	var status string
	var parent *string
	if err := rig.database.Pool.QueryRow(t.Context(), `select status, parent_key from issues where key = $1`, i).Scan(&status, &parent); err != nil {
		t.Fatal(err)
	}
	if status != "in_progress" || parent != nil {
		t.Fatalf("outside writer left I at status %q parent %v", status, parent)
	}
	requirePriorityMembersCensus(t, rig)
	requireIssueResolvedCensus(t, rig, "")
	trace.requireDeadlock(t, false)
}

func TestRepairAndSeedWritersWaitForAStatusPatchAndCommitWithoutDeadlock(t *testing.T) {
	t.Parallel()
	for _, seed := range []bool{false, true} {
		t.Run(fmt.Sprintf("seed=%t", seed), func(t *testing.T) { raceProjectionOutsideWriter(t, seed, false) })
	}
}

func TestTheOutsideWriterRigFindsADeadlockIfItTakesTheProjectionKeyBeforeItsRows(t *testing.T) {
	t.Parallel()
	for _, seed := range []bool{false, true} {
		t.Run(fmt.Sprintf("seed=%t", seed), func(t *testing.T) { raceProjectionOutsideWriter(t, seed, true) })
	}
}

func TestAnUnmarkedRecomputeWaitsExclusivelyForAMarkedRecomputeInAnotherTree(t *testing.T) {
	t.Parallel()
	trace := &projectionSQLTrace{}
	rig := newPriorityMembersRaceRig(t, testServerOptions{tracer: trace})
	createTestProject(t, rig.handler, "ALPHA", "BETA")
	a := seedDependencyIssue(t, rig, "ALPHA", "Marked root", "", nil)
	q := seedDependencyIssue(t, rig, "ALPHA", "Marked destination", "", nil)
	b := seedDependencyIssue(t, rig, "BETA", "Unmarked root", "", nil)
	x := seedDependencyIssue(t, rig, "BETA", "Unmarked destination", b, nil)
	y := seedDependencyIssue(t, rig, "BETA", "Unmarked child", b, nil)
	race := newPriorityMembersRace(t, rig)
	marked := race.start(priorityMembersPatch(a, map[string]any{"parent": q}))
	pid := race.park(marked, 0)
	requirePriorityMembersHeldLock(t, rig, pid, "ShareLock")
	raw := race.start(priorityMembersWrite{key: y, rawParent: x})
	requirePriorityMembersWait(t, race.wait(raw, pid), priorityMembersWaitKey(t, rig, ""), pid, "ExclusiveLock")
	race.commit(marked)
	requirePriorityMembersHeldLock(t, rig, race.park(raw, 0), "ExclusiveLock")
	race.commit(raw)
	requirePriorityMembersMarker(t, rig, marked, "tree")
	requirePriorityMembersMarker(t, rig, raw, "")
	requirePriorityMembersCensus(t, rig)
	trace.requireDeadlock(t, false)
}

func raceAdvancesAndCreate(t *testing.T, createFirst, fault bool) {
	t.Helper()
	trace := &projectionSQLTrace{}
	options := testServerOptions{tracer: trace}
	if fault {
		options.dependencyFault = faultNoAdvancesTreeLock
	}
	rig := newPriorityMembersRaceRig(t, options)
	createTestProject(t, rig.handler, "ALPHA", "BETA")
	a := seedDependencyIssue(t, rig, "ALPHA", "Ancestor A", "", nil)
	x := seedDependencyIssue(t, rig, "ALPHA", "Parent X", a, nil)
	priority := createTestPriority(t, rig.handler, map[string]any{"title": "Ancestor's priority"}, "alice").ID
	assert := priorityMembersPatch(a, map[string]any{"advances": []string{priority}})
	create := priorityMembersCreate(t, rig, "BETA", map[string]any{"parent": x})
	first, second := assert, create
	mode := "ShareLock"
	if createFirst {
		first, second, mode = create, assert, "ExclusiveLock"
	}
	race := newPriorityMembersRace(t, rig)
	one := race.start(first)
	pid := race.park(one, 0)
	requirePriorityMembersHeldLock(t, rig, pid, "ShareLock")
	two := race.start(second)
	if fault {
		// Unlike a reparent's child.added append, a create writes no existing
		// parent's row. Only the missing tree lock can order this source change.
		requirePriorityMembersHeldLock(t, rig, race.park(two, pid), "ShareLock")
	} else {
		requirePriorityMembersWait(t, race.wait(two, pid), priorityMembersWaitKey(t, rig, a), pid, mode)
	}
	race.commit(one)
	if !fault {
		requirePriorityMembersHeldLock(t, rig, race.park(two, 0), "ShareLock")
	}
	race.commit(two)
	if fault {
		report := readPriorityMembersCensus(t, rig)
		want := graphcensus.PriorityMemberDifference{PriorityID: priority, IssueKey: create.key, Inherited: true}
		if !slices.Contains(report.ReportedOnlyInWalk, want) {
			t.Fatalf("missing advances tree lock left no missing member %+v:\n%s", want, priorityMembersCensusText(report))
		}
		t.Logf("missing tree lock left the new child absent:\n%s", priorityMembersCensusText(report))
	} else {
		requirePriorityMembersCensus(t, rig)
		requireInheritedPriorityMember(t, rig, priority, create.key)
	}
	trace.requireDeadlock(t, false)
}
