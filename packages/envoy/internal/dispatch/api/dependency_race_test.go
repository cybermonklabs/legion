package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

const dependencyBarrierNamespace int32 = 0x44524252 // DRBR, a namespace only the test takes.

type dependencyRaceRig struct {
	handler  http.Handler
	database *store.Store
	fixtures int
}

// Each PATCH arms its subject: writeIssue walks blockers, parents, or inherited priorities,
// or checks open foreign children, then makes its row writes and queues the subject's
// issue.updated. The status-change POST arms the child, not the issue in the URL: its unlink
// step calls writeIssue with parent:null on that child before changing the named issue's status.
// Every create, including a GitHub import, arms the key from projects.next_number:
// createIssueFrom checks the parent and depth and walks the dependency graph when it
// names a parent and blockers. It writes the issue and queues issue.created after seeding its spec.
// Docs.Join queues the appends on the same transaction; Ledger.Commit runs them before committing it.
func newDependencyRaceRig(t *testing.T) *dependencyRaceRig {
	t.Helper()
	return newDependencyRaceRigOn(t, testServerOptions{})
}

func newDependencyRaceRigOn(t *testing.T, options testServerOptions) *dependencyRaceRig {
	t.Helper()
	// Keep background document settlement out of the event log. The parent-status rule is off
	// (the zero value of testServerOptions.parentStatusRule), as in production.
	options.settle = time.Hour
	handler, database, _ := newTestServer(t, options)
	if _, err := database.Pool.Exec(t.Context(), fmt.Sprintf(`
		create table dependency_test_arms (
			issue_key text primary key,
			id integer generated always as identity
		);
		create function dependency_test_park() returns trigger language plpgsql as $$
		declare armed_id integer;
		begin
			select id into armed_id from dependency_test_arms where issue_key = new.issue_key;
			if found and current_setting('dependency_test.parked', true) is distinct from 'yes' then
				perform pg_advisory_xact_lock_shared(%d, armed_id);
				-- A write can also emit an event on the other write's key, for example when
				-- a priority change reaches that issue. Park only on the first armed key.
				perform set_config('dependency_test.parked', 'yes', true);
			end if;
			return new;
		end;
		$$;
		create trigger dependency_test_park before insert on events for each row execute function dependency_test_park();
	`, dependencyBarrierNamespace)); err != nil {
		t.Fatalf("install dependency race barrier: %v", err)
	}
	return &dependencyRaceRig{handler: handler, database: database}
}

type dependencyWriteRequest struct {
	method, route string
	body          map[string]any
	armedKey      string
}

func dependencyPatch(version, key string, body map[string]any) dependencyWriteRequest {
	return dependencyWriteRequest{http.MethodPatch, "/api/" + version + "/issues/" + key, body, key}
}

func dependencyCreate(version, project, key string, body map[string]any) dependencyWriteRequest {
	body["project"] = project
	return dependencyWriteRequest{http.MethodPost, "/api/" + version + "/issues", body, key}
}

func nextDependencyIssueKey(t *testing.T, rig *dependencyRaceRig, project string) string {
	t.Helper()
	var number int
	if err := rig.database.Pool.QueryRow(t.Context(), `select next_number from projects where key = $1`, project).Scan(&number); err != nil {
		t.Fatalf("read %s's next issue number: %v", project, err)
	}
	return fmt.Sprintf("%s-%d", project, number)
}

func (write dependencyWriteRequest) send(t *testing.T, rig *dependencyRaceRig) *httptest.ResponseRecorder {
	t.Helper()
	return dispatchRequest(t, rig.handler, write.method, write.route, write.body, "alice")
}

func seedDependencyIssue(t *testing.T, rig *dependencyRaceRig, project, role, parent string, priority *int) string {
	t.Helper()
	return fileNamed(t, rig.handler, issueNames{}, role, project, parent, priority)
}

type dependencyBarrier struct {
	id, holder int32
	tx         pgx.Tx
}

func armDependencyWrite(t *testing.T, ctx context.Context, rig *dependencyRaceRig, key string) dependencyBarrier {
	t.Helper()
	var barrier dependencyBarrier
	if err := rig.database.Pool.QueryRow(ctx, `insert into dependency_test_arms (issue_key) values ($1) returning id`, key).Scan(&barrier.id); err != nil {
		t.Fatalf("arm the event barrier for %s: %v", key, err)
	}
	t.Cleanup(func() {
		if _, err := rig.database.Pool.Exec(context.WithoutCancel(ctx), `delete from dependency_test_arms where issue_key = $1`, key); err != nil {
			t.Errorf("disarm the event barrier for %s: %v", key, err)
		}
	})
	tx, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the barrier holder for %s: %v", key, err)
	}
	barrier.tx = tx
	barrier.holder = int32(tx.Conn().PgConn().PID())
	t.Cleanup(func() { barrier.release(t, context.WithoutCancel(ctx)) })
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock($1, $2)`, dependencyBarrierNamespace, barrier.id); err != nil {
		t.Fatalf("hold the event barrier for %s: %v", key, err)
	}
	return barrier
}

func (barrier dependencyBarrier) release(t *testing.T, ctx context.Context) {
	t.Helper()
	if err := barrier.tx.Rollback(ctx); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
		t.Errorf("release barrier %d held by backend pid %d: %v", barrier.id, barrier.holder, err)
	}
}

type dependencyLockID struct {
	classID, objID, objSubID int64
}

type dependencyLockWait struct {
	dependencyLockID
	pid      int32
	kind     string
	mode     string
	blockers []int32
}

type dependencyHeldLock struct{ name, mode string }

// Unknown namespaces still give the exact classid and objid in the barrier's output.
func dependencyLockNames(t *testing.T, rig *dependencyRaceRig) map[dependencyLockID]string {
	t.Helper()
	rows, err := rig.database.Pool.Query(t.Context(), `
		select hashtext('dispatch-issue-dependencies-deployment'), 0, 2, 'dispatch-issue-dependencies-deployment'
		union all select hashtext('dispatch-issue-dependencies'), hashtext(key), 2, 'dispatch-issue-dependencies (' || key || ')' from projects
		union all select $1::int, hashtext($2 || key), 2, 'owner (' || $2 || key || ')' from projects
		union all select $1::int, hashtext($3 || key), 2, 'owner (' || $3 || key || ')' from issues
		union all select (hashtext('issue-rank:' || key)::bigint >> 32)::int, hashtext('issue-rank:' || key), 1, 'issue-rank (' || key || ')' from projects
		union all select $4::int, hashtext(key), 2, 'tree (' || key || ')' from issues
		union all select $5::int, $6::int, 2, 'dependency gate'
	`, store.OwnerLockNamespace, store.ProjectOwner("").LockKey(), store.IssueOwner("").LockKey(),
		store.DependencyTreeLockNamespace, store.DependencyLockGateNamespace, store.DependencyLockGateKey)
	if err != nil {
		t.Fatalf("read the dependency race's lock names: %v", err)
	}
	defer rows.Close()
	names := map[dependencyLockID]string{}
	for rows.Next() {
		var classID, objID, objSubID int32
		var name string
		if err := rows.Scan(&classID, &objID, &objSubID, &name); err != nil {
			t.Fatalf("read a dependency lock name: %v", err)
		}
		// pg_locks exposes the same bits as unsigned OIDs, even for negative hashtext results.
		id := dependencyLockID{int64(uint32(classID)), int64(uint32(objID)), int64(objSubID)}
		if previous := names[id]; previous != "" {
			name = previous + " / " + name
		}
		names[id] = name
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read dependency lock names: %v", err)
	}
	return names
}

func dependencyLockName(names map[dependencyLockID]string, id dependencyLockID, kind string) string {
	if kind == "advisory" {
		if name := names[id]; name != "" {
			return name
		}
		if id.classID == int64(dependencyBarrierNamespace) && id.objSubID == 2 {
			return fmt.Sprintf("test barrier %d", id.objID)
		}
	}
	return fmt.Sprintf("%s (classid=%d objid=%d objsubid=%d)", kind, id.classID, id.objID, id.objSubID)
}

func heldLocksAtPark(t *testing.T, rig *dependencyRaceRig, pid int32) []dependencyHeldLock {
	t.Helper()
	names := dependencyLockNames(t, rig)
	rows, err := rig.database.Pool.Query(t.Context(), `
		select classid::bigint, objid::bigint, objsubid, mode
		from pg_locks where pid = $1 and granted and locktype = 'advisory'
		and database = (select oid from pg_database where datname = current_database())
		order by classid, objid, objsubid, mode
	`, pid)
	if err != nil {
		t.Fatalf("read the granted advisory locks of backend pid %d: %v", pid, err)
	}
	defer rows.Close()
	var locks []dependencyHeldLock
	for rows.Next() {
		var id dependencyLockID
		var mode string
		if err := rows.Scan(&id.classID, &id.objID, &id.objSubID, &mode); err != nil {
			t.Fatalf("read a granted advisory lock of backend pid %d: %v", pid, err)
		}
		locks = append(locks, dependencyHeldLock{dependencyLockName(names, id, "advisory"), mode})
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read granted advisory locks of backend pid %d: %v", pid, err)
	}
	return locks
}

type runningDependencyWrite struct {
	done   chan struct{}
	answer *httptest.ResponseRecorder
}

func startDependencyWrite(t *testing.T, ctx context.Context, rig *dependencyRaceRig, write dependencyWriteRequest, running *sync.WaitGroup) *runningDependencyWrite {
	t.Helper()
	request := newDispatchRequest(t, write.method, write.route, write.body, "alice").WithContext(ctx)
	call := &runningDependencyWrite{done: make(chan struct{}), answer: httptest.NewRecorder()}
	running.Go(func() {
		defer close(call.done)
		rig.handler.ServeHTTP(call.answer, request)
	})
	return call
}

// An ungranted pg_locks row names the lock, and pg_blocking_pids distinguishes the test's
// barrier from the first write's lock. When a request answers without parking there need not
// be a backend left to observe.
func awaitDependencyPark(t *testing.T, ctx context.Context, rig *dependencyRaceRig, call *runningDependencyWrite, barrier dependencyBarrier, firstPID int32) dependencyLockWait {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("the write armed at barrier %d to park, wait on backend pid %d, or answer", barrier.id, firstPID), func() (dependencyLockWait, bool) {
		select {
		case <-call.done:
			return dependencyLockWait{}, true
		default:
		}
		row := rig.database.Pool.QueryRow(ctx, `
			with waits as materialized (
				select l.pid, l.locktype, l.classid, l.objid, l.objsubid, l.mode, pg_blocking_pids(l.pid) blockers
				from pg_locks l join pg_stat_activity a on a.pid = l.pid
				where not l.granted and a.datname = current_database()
			)
			select pid, locktype, coalesce(classid::bigint, -1), coalesce(objid::bigint, -1), coalesce(objsubid, -1), mode, blockers
			from waits
			where ($1 = any(blockers) and locktype = 'advisory' and classid::bigint = $2 and objid::bigint = $3 and objsubid = 2)
			   or ($4 <> 0 and $4 = any(blockers))
		`, barrier.holder, int64(dependencyBarrierNamespace), int64(barrier.id), firstPID)
		var wait dependencyLockWait
		err := row.Scan(&wait.pid, &wait.kind, &wait.classID, &wait.objID, &wait.objSubID, &wait.mode, &wait.blockers)
		if errors.Is(err, pgx.ErrNoRows) {
			return dependencyLockWait{}, false
		}
		if err != nil {
			t.Fatalf("read lock wait for barrier %d: %v", barrier.id, err)
		}
		return wait, true
	})
}

type dependencyPark struct {
	pid, holder int32
	blockers    []int32
}

type dependencyRaceResult struct {
	answers    [2]*httptest.ResponseRecorder
	parks      [2]dependencyPark
	secondWait *dependencyLockWait
	waitName   string
}

func raceAtBarrier(t *testing.T, rig *dependencyRaceRig, first, second dependencyWriteRequest) dependencyRaceResult {
	t.Helper()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	var running sync.WaitGroup
	// On failure the deferred releases run before we join the writers, so the server never
	// tears down while a request is still parked in its database.
	defer func() {
		cancel()
		running.Wait()
	}()
	firstBarrier := armDependencyWrite(t, ctx, rig, first.armedKey)
	defer firstBarrier.release(t, context.WithoutCancel(ctx))
	secondBarrier := armDependencyWrite(t, ctx, rig, second.armedKey)
	defer secondBarrier.release(t, context.WithoutCancel(ctx))

	a := startDependencyWrite(t, ctx, rig, first, &running)
	firstPark := awaitDependencyPark(t, ctx, rig, a, firstBarrier, 0)
	if firstPark.pid == 0 {
		t.Fatalf("%s %s answered before parking on %s: status=%d body=%s", first.method, first.route, first.armedKey, a.answer.Code, a.answer.Body)
	}
	b := startDependencyWrite(t, ctx, rig, second, &running)
	secondPark := awaitDependencyPark(t, ctx, rig, b, secondBarrier, firstPark.pid)
	result := dependencyRaceResult{answers: [2]*httptest.ResponseRecorder{a.answer, b.answer}}
	result.parks[0] = dependencyPark{firstPark.pid, firstBarrier.holder, firstPark.blockers}
	switch {
	case slices.Contains(secondPark.blockers, firstPark.pid):
		result.secondWait = &secondPark
		result.waitName = dependencyLockName(dependencyLockNames(t, rig), secondPark.dependencyLockID, secondPark.kind)
	case secondPark.pid != 0:
		// Both transactions are still parked. Read both lists before giving back either holder.
		result.parks[1] = dependencyPark{pid: secondPark.pid, holder: secondBarrier.holder}
		if err := rig.database.Pool.QueryRow(ctx, `select pg_blocking_pids($1), pg_blocking_pids($2)`, firstPark.pid, secondPark.pid).
			Scan(&result.parks[0].blockers, &result.parks[1].blockers); err != nil {
			t.Fatalf("read both parked backends' blockers: %v", err)
		}
	}
	firstBarrier.release(t, ctx)
	testwait.Receive(t, "the first dependency write to answer after release", a.done)
	secondBarrier.release(t, ctx)
	testwait.Receive(t, "the second dependency write to answer after release", b.done)
	return result
}

type dependencyAnswer struct {
	status int
	code   string
}

func dependencyAnswerOf(t *testing.T, answer *httptest.ResponseRecorder) dependencyAnswer {
	t.Helper()
	return dependencyAnswer{answer.Code, responseCode(t, answer)}
}

func (answer dependencyAnswer) success() bool { return answer.status >= 200 && answer.status < 300 }

// dependencyRoles maps a fixture's role names to its issue keys, including the next key for
// a write that creates an issue. Each replay and each race use fresh projects on the same server.
type dependencyRoles map[string]string

type dependencyFixture struct {
	rig          *dependencyRaceRig
	projectCount int
	build        func(t *testing.T, rig *dependencyRaceRig, projects []string) dependencyRoles
}

type dependencyWriteOf func(dependencyRoles) dependencyWriteRequest

type dependencyIssueState struct {
	parent, status string
	blockedBy      []string
}

type dependencyOutcome struct {
	answers [2]dependencyAnswer // In the caller's write order, not the order in which they ran.
	graph   map[string]dependencyIssueState
	events  []dependencyIssueEvent
}

type dependencyIssueEvent struct {
	issue, kind, changed, priorityFrom, resolvedPriority string
}

func (fixture dependencyFixture) seed(t *testing.T) ([]string, dependencyRoles) {
	t.Helper()
	fixture.rig.fixtures++
	projects := make([]string, fixture.projectCount)
	for i := range projects {
		projects[i] = fmt.Sprintf("R%d%c", fixture.rig.fixtures, 'A'+i)
	}
	createTestProject(t, fixture.rig.handler, projects...)
	return projects, fixture.build(t, fixture.rig, projects)
}

func dependencyEventMark(t *testing.T, rig *dependencyRaceRig) int64 {
	t.Helper()
	var mark int64
	if err := rig.database.Pool.QueryRow(t.Context(), `select coalesce(max(id), 0) from events`).Scan(&mark); err != nil {
		t.Fatalf("mark the end of the fixture's events: %v", err)
	}
	return mark
}

func readDependencyOutcome(t *testing.T, rig *dependencyRaceRig, projects []string, roles dependencyRoles, mark int64, answers [2]dependencyAnswer) dependencyOutcome {
	t.Helper()
	byKey := make(map[string]string, len(roles))
	for role, key := range roles {
		byKey[key] = role
	}
	roleOf := func(key string) string {
		if key == "" {
			return ""
		}
		if role := byKey[key]; role != "" {
			return role
		}
		t.Fatalf("issue %s in the dependency outcome has no fixture role", key)
		return ""
	}
	outcome := dependencyOutcome{answers: answers, graph: make(map[string]dependencyIssueState, len(roles))}
	rows, err := rig.database.Pool.Query(t.Context(), `
		select i.key, coalesce(i.parent_key, ''), i.status,
		       array(select target_key from issue_links where issue_key = i.key and kind = 'blocked_by')
		from issues i where i.project_key = any($1)
	`, projects)
	if err != nil {
		t.Fatalf("read the final dependency graph: %v", err)
	}
	var key, parent, status string
	var blockers []string
	if _, err := pgx.ForEachRow(rows, []any{&key, &parent, &status, &blockers}, func() error {
		for i, blocker := range blockers {
			blockers[i] = roleOf(blocker)
		}
		slices.Sort(blockers)
		outcome.graph[roleOf(key)] = dependencyIssueState{roleOf(parent), status, blockers}
		return nil
	}); err != nil {
		t.Fatalf("read the final dependency graph: %v", err)
	}
	for _, event := range resolvedLogEventsAfter(t, rig.database, mark) {
		fields := event.payload
		slices.Sort(fields.Changed)
		var priorityFrom, resolvedPriority string
		if fields.PriorityFrom != nil {
			priorityFrom = roleOf(*fields.PriorityFrom)
		}
		if fields.ResolvedPriority != nil {
			resolvedPriority = strconv.Itoa(*fields.ResolvedPriority)
		}
		outcome.events = append(outcome.events, dependencyIssueEvent{
			issue: roleOf(event.key), kind: event.kind, changed: strings.Join(fields.Changed, ","),
			priorityFrom: priorityFrom, resolvedPriority: resolvedPriority,
		})
	}
	return outcome
}

func serialReplay(t *testing.T, fixture dependencyFixture, first, second dependencyWriteOf) [2]dependencyOutcome {
	t.Helper()
	var outcomes [2]dependencyOutcome
	for order := range outcomes {
		projects, roles := fixture.seed(t)
		writes := [2]dependencyWriteRequest{first(roles), second(roles)}
		mark := dependencyEventMark(t, fixture.rig)
		var answers [2]dependencyAnswer
		for _, index := range []int{order, 1 - order} {
			answers[index] = dependencyAnswerOf(t, writes[index].send(t, fixture.rig))
		}
		outcomes[order] = readDependencyOutcome(t, fixture.rig, projects, roles, mark, answers)
	}
	return outcomes
}
