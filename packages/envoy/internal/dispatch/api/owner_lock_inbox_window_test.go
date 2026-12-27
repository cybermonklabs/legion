package api

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type inboxOwnerWindow struct {
	handler      http.Handler
	database     *store.Store
	deps         Deps
	threads      []string
	issues       []string
	agent, reply string
	through      string
}

func newInboxOwnerWindow(t *testing.T, mixed bool) inboxOwnerWindow {
	t.Helper()
	listener := itemRowSessionListener(t, "btw")
	handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL, inboxStatementBound: pastTheRun})
	fixture := inboxOwnerWindow{handler: handler, database: database, deps: deps}
	for _, project := range []string{"LEFT", "RIGHT"} {
		issue := createInteractionIssue(t, handler, project, "Owner-first Inbox", "A spec")
		fixture.issues = append(fixture.issues, issue.Key)
		fixture.threads = append(fixture.threads, seedUnreadThread(t, handler, "/api/v1/issues/"+issue.Key+"/comments", project+" reply"))
	}
	if mixed {
		root, reply := agentThread(t, handler, "btw", "Owner-first Agent", "Ready.")
		fixture.agent, fixture.reply = root.ID, reply.ID
	}
	awaitSettledDocuments(t, database)
	fixture.through = databaseNow(t, database.Pool).UTC().Format(time.RFC3339Nano)
	return fixture
}

func (fixture inboxOwnerWindow) request(t *testing.T, family string, restore bool) (string, string, map[string]any) {
	t.Helper()
	dismiss := strings.HasSuffix(family, "-dismiss")
	family = strings.TrimSuffix(family, "-dismiss")
	rows := dismissRowIDs(fixture.threads)
	if fixture.agent != "" {
		rows = append(rows, inboxDismissAgentPrefix+fixture.agent)
	}
	switch family {
	case "read":
		return http.MethodPost, "/api/v1/me/inbox/read", map[string]any{"read_through": fixture.through}
	case "dismiss":
		body := map[string]any{"threads": rows, "restore": restore}
		if !restore {
			body = dismissBody(t, fixture.database, "alice", rows)
		}
		return http.MethodPost, "/api/v1/me/inbox/dismiss", body
	case "named", "items":
		items := []map[string]any{}
		for _, thread := range fixture.threads {
			item := map[string]any{"kind": "thread", "id": thread, "read_through": fixture.through}
			if restore {
				delete(item, "read_through")
				item["dismissed"] = false
			}
			if dismiss {
				delete(item, "read_through")
				item["dismissed"] = true
				item["version"] = threadRowWrites(t, fixture.database, "alice", thread).version
			}
			items = append(items, item)
		}
		if family == "named" {
			delete(items[0], "kind")
			delete(items[0], "id")
			return http.MethodPatch, "/api/v2/me/marks/thread/" + fixture.threads[0], items[0]
		}
		if fixture.agent != "" {
			item := map[string]any{"kind": "message", "id": fixture.agent, "dismissed": !restore}
			if !restore {
				seen := seenRepliesOf(t, fixture.database, "alice", []string{inboxDismissAgentPrefix + fixture.agent})
				for key, value := range seen[inboxDismissAgentPrefix+fixture.agent].(map[string]any) {
					item[key] = value
				}
			}
			items = append(items, item)
		}
		return http.MethodPatch, "/api/v2/me/marks", map[string]any{"items": items}
	}
	t.Fatalf("unknown Inbox window family %q", family)
	return "", "", nil
}

func inboxOwnerEvents(t *testing.T, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select type || ' ' || coalesce(project_key, '') || ' ' || coalesce(payload->>'session_id', '') || ' ' ||
		       coalesce(payload->>'thread_id', '')
		from events where type in ('user_thread_state.updated', 'user_agent_state.updated')
		order by id`)
	if err != nil {
		t.Fatal(err)
	}
	events, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return events
}

func requireInboxOwnerEvents(t *testing.T, fixture inboxOwnerWindow, baseline []string, projects []string, agent bool, named bool) {
	t.Helper()
	got := inboxOwnerEvents(t, fixture.database)
	if len(got) < len(baseline) || !slices.Equal(got[:len(baseline)], baseline) {
		t.Fatalf("event baseline changed: before=%v after=%v", baseline, got)
	}
	got = got[len(baseline):]
	want := []string{}
	for _, project := range projects {
		thread := ""
		if named {
			for index, key := range []string{"LEFT", "RIGHT"} {
				if project == key {
					thread = fixture.threads[index]
				}
			}
		}
		want = append(want, "user_thread_state.updated "+project+"  "+thread)
	}
	if agent {
		want = append(want, "user_agent_state.updated  s1 ")
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("new events=%v, want each exactly once: %v", got, want)
	}
}

func requireInboxOwnerWait(t *testing.T, holder pgx.Tx, pid uint32, answered <-chan *httptest.ResponseRecorder) {
	t.Helper()
	if early, returned := storetest.WaitForQueuedBehind(t, holder, pid, answered); returned {
		t.Fatalf("operation backend %d answered %d %s before its project-owner window", pid, early.Code, early.Body.String())
	}
	if holdsTransactionID(t, holder, pid) {
		t.Fatalf("operation backend %d holds a granted permanent transactionid while waiting for its project owner", pid)
	}
	var xid *string
	if err := holder.QueryRow(context.Background(), `select backend_xid::text from pg_stat_activity where pid = $1 and datname = current_database()`, pid).Scan(&xid); err != nil {
		t.Fatal(err)
	}
	if xid != nil {
		t.Fatalf("operation backend %d has backend_xid=%s while waiting for its project owner", pid, *xid)
	}
	var owners int
	if err := holder.QueryRow(context.Background(), `select count(*) from pg_locks where pid = pg_backend_pid() and locktype = 'advisory' and granted and database = (select oid from pg_database where datname = current_database())`+advisorystore.WithoutRequestKeyHolder).Scan(&owners); err != nil {
		t.Fatal(err)
	}
	if owners != 1 {
		t.Fatalf("holder owns %d advisory locks, want only the target project owner", owners)
	}
}

func runInboxProjectWindow(t *testing.T, family string, restore, mixed bool, project string) {
	t.Helper()
	fixture := newInboxOwnerWindow(t, mixed)
	if restore {
		rows := dismissRowIDs(fixture.threads)
		if mixed {
			rows = append(rows, inboxDismissAgentPrefix+fixture.agent)
		}
		dismissRows(t, fixture.handler, fixture.database, "alice", rows...)
	}
	method, target, body := fixture.request(t, family, restore)
	dismiss := strings.HasSuffix(family, "-dismiss")
	family = strings.TrimSuffix(family, "-dismiss")
	baseline := inboxOwnerEvents(t, fixture.database)
	handler, pid := oneConnectionHandler(t, fixture.deps)
	holder := beginGateHold(t, fixture.database, "only project "+project)
	if err := store.LockOwner(context.Background(), holder.tx, store.ProjectOwner(project)); err != nil {
		t.Fatal(err)
	}
	answered := serveRequest(t, handler, method, target, body, "alice")
	requireInboxOwnerWait(t, holder.tx, pid, answered)
	holder.commit(t)
	response := awaitResponse(t, answered)
	if response.Code != http.StatusOK {
		t.Fatalf("operation answered %d %s", response.Code, response.Body.String())
	}
	projects := []string{"LEFT", "RIGHT"}
	if family == "named" {
		projects = projects[:1]
	}
	changed := len(projects)
	if mixed && family != "named" {
		changed++
	}
	var actual int
	switch family {
	case "read":
		actual = markedBy(t, response)
	case "dismiss":
		actual = dismissedBy(t, response)
	case "named":
		actual = 1
	default:
		actual = decodeBody[markUpdatesV2](t, response).Updated
	}
	if actual != changed {
		t.Fatalf("operation changed %d rows, want %d", actual, changed)
	}
	for index := range projects {
		state := threadStates(t, fixture.database, "alice", []string{fixture.threads[index]})[fixture.threads[index]]
		if (family == "dismiss" || dismiss) && !restore && state.dismissedAt == nil || restore && state.dismissedAt != nil || !restore && state.unread {
			t.Errorf("thread %s state=%+v after operation", fixture.threads[index], state)
		}
	}
	if mixed && family != "named" {
		if family != "read" {
			mark := agentThreadDismissal(t, fixture.database, "alice", fixture.agent)
			if (mark == nil) != restore {
				t.Errorf("Agent dismissal=%v, restore=%v", mark, restore)
			}
		}
		if !restore && countRows(t, fixture.database, `select count(*) from user_agent_reply_read where login = 'alice' and reply_id = $1`, fixture.reply) != 1 {
			t.Error("the captured Agent reply was not marked exactly once")
		}
	}
	requireInboxOwnerEvents(t, fixture, baseline, projects, mixed && family != "named", !restore && !dismiss && (family == "named" || family == "items"))
}

func TestMarkInboxReadWaitsForProjectsWithoutXID(t *testing.T) {
	t.Parallel()
	for _, project := range []string{"LEFT", "RIGHT"} {
		t.Run(project, func(t *testing.T) { runInboxProjectWindow(t, "read", false, true, project) })
	}
}

func TestDismissInboxThreadsWaitsForProjectsWithoutXID(t *testing.T) {
	t.Parallel()
	for _, restore := range []bool{false, true} {
		for _, mixed := range []bool{false, true} {
			for _, project := range []string{"LEFT", "RIGHT"} {
				t.Run(fmt.Sprintf("restore=%v/mixed=%v/%s", restore, mixed, project), func(t *testing.T) { runInboxProjectWindow(t, "dismiss", restore, mixed, project) })
			}
		}
	}
}

func TestV2NamedMarkWaitsForProjectsWithoutXID(t *testing.T) {
	t.Parallel()
	for _, restore := range []bool{false, true} {
		t.Run(fmt.Sprintf("restore=%v", restore), func(t *testing.T) { runInboxProjectWindow(t, "named", restore, false, "LEFT") })
		if !restore {
			t.Run("dismiss", func(t *testing.T) { runInboxProjectWindow(t, "named-dismiss", false, false, "LEFT") })
		}
	}
}

func TestV2ItemsMarksWaitForProjectsWithoutXID(t *testing.T) {
	t.Parallel()
	for _, restore := range []bool{false, true} {
		for _, project := range []string{"LEFT", "RIGHT"} {
			t.Run(fmt.Sprintf("restore=%v/%s", restore, project), func(t *testing.T) { runInboxProjectWindow(t, "items", restore, true, project) })
			if !restore {
				t.Run("dismiss/"+project, func(t *testing.T) { runInboxProjectWindow(t, "items-dismiss", false, true, project) })
			}
		}
	}
}

func runInboxLateProject(t *testing.T, family string, restore, replacement bool) {
	t.Helper()
	baseFamily := strings.TrimSuffix(family, "-dismiss")
	fixture := newInboxOwnerWindow(t, baseFamily == "dismiss" || baseFamily == "items")
	ctx := context.Background()
	if restore {
		rows := dismissRowIDs(fixture.threads)
		if fixture.agent != "" {
			rows = append(rows, inboxDismissAgentPrefix+fixture.agent)
		}
		dismissRows(t, fixture.handler, fixture.database, "alice", rows...)
		fixture.through = databaseNow(t, fixture.database.Pool).UTC().Format(time.RFC3339Nano)
	}
	var rightJSON []byte
	if err := fixture.database.Pool.QueryRow(ctx, `select row_to_json(t) from user_threads t where login = 'alice' and thread_id = $1`, fixture.threads[1]).Scan(&rightJSON); err != nil {
		t.Fatal(err)
	}
	method, target, body := fixture.request(t, family, restore)
	dismiss := strings.HasSuffix(family, "-dismiss")
	family = baseFamily
	if _, err := fixture.database.Pool.Exec(ctx, `delete from user_threads where login = 'alice' and thread_id = $1`, fixture.threads[1]); err != nil {
		t.Fatal(err)
	}
	if family == "read" || family == "dismiss" {
		body = map[string]any{"read_through": fixture.through}
		if family == "dismiss" {
			body = map[string]any{"dismiss_through": fixture.through, "restore": restore}
		}
	}
	baseline := inboxOwnerEvents(t, fixture.database)
	handler, pid := oneConnectionHandler(t, fixture.deps)
	left := beginGateHold(t, fixture.database, "only captured LEFT project")
	if err := store.LockOwner(ctx, left.tx, store.ProjectOwner("LEFT")); err != nil {
		t.Fatal(err)
	}
	answered := serveRequest(t, handler, method, target, body, "alice")
	requireInboxOwnerWait(t, left.tx, pid, answered)
	changedThread := fixture.threads[1]
	if replacement || family == "named" {
		changedThread = fixture.threads[0]
		if family == "named" && !replacement {
			if _, err := fixture.database.Pool.Exec(ctx, `delete from user_threads where login = 'alice' and thread_id = $1`, changedThread); err != nil {
				t.Fatal(err)
			}
			if _, err := fixture.database.Pool.Exec(ctx, `
				insert into user_threads (login, thread_id, kind, project_key, issue_key, artifact_id, read_through, replied_at, last_reply_id, dismissed_at, version)
				select login, $2::uuid, kind, project_key, issue_key, artifact_id, read_through, replied_at, last_reply_id, dismissed_at, version
				from json_populate_record(null::user_threads, $1::json)`, rightJSON, changedThread); err != nil {
				t.Fatal(err)
			}
		} else {
			if _, err := fixture.database.Pool.Exec(ctx, `update user_threads set project_key = 'RIGHT', issue_key = $2 where login = 'alice' and thread_id = $1`, changedThread, fixture.issues[1]); err != nil {
				t.Fatal(err)
			}
		}
	} else {
		if _, err := fixture.database.Pool.Exec(ctx, `
			insert into user_threads (login, thread_id, kind, project_key, issue_key, artifact_id, read_through, replied_at, last_reply_id, dismissed_at, version)
			select login, thread_id, kind, project_key, issue_key, artifact_id, read_through, replied_at, last_reply_id, dismissed_at, version
			from json_populate_record(null::user_threads, $1::json)`, rightJSON); err != nil {
			t.Fatal(err)
		}
	}
	before := threadStates(t, fixture.database, "alice", []string{changedThread})
	right := beginGateHold(t, fixture.database, "only uncaptured RIGHT project")
	if err := store.LockOwner(ctx, right.tx, store.ProjectOwner("RIGHT")); err != nil {
		t.Fatal(err)
	}
	rowHolder := beginGateHold(t, fixture.database, "the uncaptured RIGHT caller row")
	if _, err := rowHolder.tx.Exec(ctx, `select 1 from user_threads where login = 'alice' and thread_id = $1 for no key update`, changedThread); err != nil {
		t.Fatal(err)
	}
	left.commit(t)
	type completion struct {
		response     *httptest.ResponseRecorder
		row, project bool
	}
	finished := testwait.Until(t, "the operation to answer without locking the uncaptured RIGHT row or project", func() (completion, bool) {
		select {
		case response := <-answered:
			return completion{response: response}, true
		default:
		}
		row, err := storetest.QueuedBehind(ctx, rowHolder.tx, pid)
		if err != nil {
			t.Fatal(err)
		}
		project, err := storetest.QueuedBehind(ctx, right.tx, pid)
		if err != nil {
			t.Fatal(err)
		}
		return completion{row: row, project: project}, row || project
	})
	if finished.response == nil {
		t.Fatalf("backend %d waited on uncaptured RIGHT: caller row=%v project owner=%v", pid, finished.row, finished.project)
	}
	response := finished.response
	if response.Code != http.StatusOK {
		t.Fatalf("operation answered %d %s while RIGHT stayed held", response.Code, response.Body.String())
	}
	rowHolder.release()
	after := threadStates(t, fixture.database, "alice", []string{changedThread})
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("uncaptured RIGHT row changed: before=%+v after=%+v", before, after)
	}
	projects := []string{"LEFT"}
	if replacement || family == "named" {
		projects = nil
	}
	requireInboxOwnerEvents(t, fixture, baseline, projects, fixture.agent != "", !restore && !dismiss && (family == "named" || family == "items"))
	want := len(projects)
	if fixture.agent != "" {
		want++
	}
	if family != "named" {
		var changed int
		switch family {
		case "read":
			changed = markedBy(t, response)
		case "dismiss":
			changed = dismissedBy(t, response)
		default:
			changed = decodeBody[markUpdatesV2](t, response).Updated
		}
		if changed != want {
			t.Fatalf("captured operation changed %d marks, want %d", changed, want)
		}
	}
	if len(projects) > 0 {
		state := threadStates(t, fixture.database, "alice", []string{fixture.threads[0]})[fixture.threads[0]]
		if restore && state.dismissedAt != nil || (family == "dismiss" || dismiss) && !restore && state.dismissedAt == nil || !restore && state.unread {
			t.Errorf("captured LEFT row has wrong state: %+v", state)
		}
	}
}

func TestMarkInboxReadLeavesLateOtherProjectRowsUnchanged(t *testing.T) {
	t.Parallel()
	for _, replacement := range []bool{false, true} {
		t.Run(fmt.Sprintf("replacement=%v", replacement), func(t *testing.T) { runInboxLateProject(t, "read", false, replacement) })
	}
}

func TestDismissInboxThreadsLeavesLateOtherProjectRowsUnchanged(t *testing.T) {
	t.Parallel()
	for _, restore := range []bool{false, true} {
		for _, replacement := range []bool{false, true} {
			t.Run(fmt.Sprintf("restore=%v/replacement=%v", restore, replacement), func(t *testing.T) { runInboxLateProject(t, "dismiss", restore, replacement) })
		}
	}
}

func TestV2NamedMarkLeavesLateOtherProjectRowsUnchanged(t *testing.T) {
	t.Parallel()
	for _, restore := range []bool{false, true} {
		for _, replacement := range []bool{false, true} {
			t.Run(fmt.Sprintf("restore=%v/replacement=%v", restore, replacement), func(t *testing.T) { runInboxLateProject(t, "named", restore, replacement) })
			if !restore {
				t.Run(fmt.Sprintf("dismiss/replacement=%v", replacement), func(t *testing.T) { runInboxLateProject(t, "named-dismiss", false, replacement) })
			}
		}
	}
}

func TestV2ItemsMarksLeaveLateOtherProjectRowsUnchanged(t *testing.T) {
	t.Parallel()
	for _, restore := range []bool{false, true} {
		for _, replacement := range []bool{false, true} {
			t.Run(fmt.Sprintf("restore=%v/replacement=%v", restore, replacement), func(t *testing.T) { runInboxLateProject(t, "items", restore, replacement) })
			if !restore {
				t.Run(fmt.Sprintf("dismiss/replacement=%v", replacement), func(t *testing.T) { runInboxLateProject(t, "items-dismiss", false, replacement) })
			}
		}
	}
}

const inboxRollPrecedingCommit = "5d31354332e46caf706d01c6787d93132781d175"
const inboxRollPrecedingRelease = "legion-envoy-v45.0.3"
const inboxRollPreFixCommit = "e69a507f7053bbce2291d1360eba99829a97312d"

type r6PreviousMarkHeld map[string]struct{}
type r6PreviousMarkStep func(context.Context, pgx.Tx, r6PreviousMarkHeld) (int, []model.Event, error)

const r6PreviousInboxReadLockThreads = `
	select 1 from user_threads
	where login = $1 and thread_id = any($2::uuid[])
	order by thread_id
	for no key update`

const r6PreviousInboxReadMarkThreads = `
	update user_threads set read_through = least($2::text::timestamptz, now())
	where login = $1 and thread_id = any($3::uuid[])
	  and read_through < least($2::text::timestamptz, now())
	returning project_key`

const r6PreviousInboxDismissNamedThreads = `
	select t.thread_id::text, t.issue_key, t.artifact_id::text, t.version
	from user_threads t
	where t.login = $1 and t.thread_id = any($2::uuid[])
	order by t.thread_id`

const r6PreviousInboxDismissMarkThreads = `
	update user_threads t
	set dismissed_at = least($2::text::timestamptz, now()),
	    read_through = greatest(t.read_through, least($2::text::timestamptz, now()))
	from unnest($3::uuid[], $4::bigint[]) as seen(thread_id, version)
	where t.login = $1 and t.thread_id = seen.thread_id and t.dismissed_at is null
	  and t.version = seen.version
	returning t.project_key`

const r6PreviousInboxRestoreThreads = `
	update user_threads set dismissed_at = null
	where login = $1 and thread_id = any($2::uuid[]) and dismissed_at is not null
	returning project_key`

const r6PreviousMarkProjects = `
	select project_key from (
		select project_key from issues where key = any($1::text[])
		union
		select coalesce(i.project_key, ar.project_key)
		from asks a
		left join issues i on i.key = a.issue_key
		left join artifacts ar on ar.id = a.artifact_id
		where a.id = any($2::uuid[])
		union
		select project_key from user_threads where login = $3 and thread_id = any($4::uuid[])
	) named
	where project_key is not null`

var r6PreviousInboxReadReplyThreads = r6PreviousInboxReplyMatchQuery(inboxsql.MyRepliesUnread, "replied_at")
var r6PreviousInboxDismissReplyThreads = r6PreviousInboxReplyMatchQuery(inboxsql.MyRepliesInbox, "replied_at")
var r6PreviousInboxRestoreReplyThreads = r6PreviousInboxReplyMatchQuery(inboxsql.MyRepliesDismissed, "dismissed_at")

func r6PreviousInboxReplyMatchQuery(source, mark string) string {
	return `
	with recursive reply_visibility as materialized (select ` + access.ResolveArgumentSQL("$9") + ` as arg),
	matched as materialized (
		select u.thread_id, u.` + mark + `
		` + source + `
	), owned as materialized (
		select m.thread_id, owner.issue_key, owner.artifact_id, owner.version
		from matched m
		join lateral (
			select u.kind, u.issue_key, u.artifact_id, u.project_key, u.version
			from user_threads u
			where u.login = $1 and u.thread_id = m.thread_id
			offset 0
		) owner on true
		where m.` + mark + ` <= least($4::text::timestamptz, now())
		  and ` + inboxsql.ThreadVisible("owner.project_key", "(select arg from reply_visibility)") + `
		  and ($7::text[] is null or owner.project_key = any($7::text[]))
		  and ($8::text[] is null or case owner.kind
			when 'ask' then (select ` + inboxsql.AskThreadTypeOf("a") + ` from asks a where a.id = m.thread_id)
			else owner.kind end = any($8::text[]))
	), subjects as (
		select distinct o.issue_key as key
		from owned o
		where $5::int[] is not null and o.issue_key is not null
	), ` + refs.IssuePriorityTerms + `
	select o.thread_id::text, o.issue_key, o.artifact_id::text, o.version
	from owned o
	` + refs.IssuePriorityJoinOn("o.issue_key") + `
	where $5::int[] is null or ` + refs.IssuePriorityResolved + ` = any($5::int[])
	   or ($6::boolean and ` + refs.IssuePriorityResolved + ` is null)
	order by o.thread_id`
}

func r6PreviousLockInboxThreads(ctx context.Context, tx pgx.Tx, login string, threads []string) error {
	if err := store.ExecLockWait(ctx, tx, r6PreviousInboxReadLockThreads, login, threads); err != nil {
		return fmt.Errorf("lock the caller's threads: %w", err)
	}
	return nil
}

func (s *server) r6PreviousMarkInboxReadThreads(
	r *http.Request, actor model.Actor, readThrough string, scope inboxReadScope,
) (int, []model.Event, error) {
	ctx := r.Context()
	if scope.wantsReplyThreads() {
		credential, err := s.requestCredentialArgument(r)
		if err != nil {
			return 0, nil, err
		}
		scope.replyCredential = credential
	}
	login := model.CanonicalLogin(actor.ID)
	tx, err := s.begin(ctx)
	if err != nil {
		return 0, nil, err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, s.boundInboxStatements()); err != nil {
		return 0, nil, fmt.Errorf("bound the mark-all's statements: %w", err)
	}
	if err := lockPersonMarks(ctx, tx, login, marksBesideTheInbox); err != nil {
		return 0, nil, err
	}
	read, err := r6PreviousReadInboxReadThreads(ctx, tx, actor, login,
		r6PreviousInboxReadReplyThreads, inboxReadAgentThreads, readThrough, scope)
	if err != nil {
		return 0, nil, err
	}
	if err := lockInboxReadOwners(ctx, tx, read, store.LockOwnersShared); err != nil {
		return 0, nil, err
	}

	events := []model.Event{}
	marked := 0
	if len(read.threads) > 0 {
		projects, err := r6PreviousWriteInboxThreadMarks(ctx, tx, login, read.threads, r6PreviousInboxReadMarkThreads, []any{readThrough})
		if err != nil {
			return 0, nil, fmt.Errorf("mark the inbox's threads read: %w", err)
		}
		marked += projects.marked
		for _, project := range projects.keys {
			events = append(events, projectOwner(project).event(
				"user_thread_state.updated", actor, model.UserThreadStateEventPayload{Login: login},
			))
		}
	}
	if len(read.replies) > 0 {
		sessions, roots, err := s.markInboxReadAgentReplies(ctx, tx, login, read)
		if err != nil {
			return 0, nil, err
		}
		marked += roots
		for _, session := range sessions {
			events = append(events, userAgentStateEvent(actor, session))
		}
	}
	return s.r6PreviousCommitInboxMarks(ctx, tx, marked, events)
}

func (s *server) r6PreviousCommitInboxMarks(
	ctx context.Context, tx pgx.Tx, changed int, events []model.Event,
) (int, []model.Event, error) {
	if len(events) == 0 {
		return 0, nil, tx.Rollback(ctx)
	}
	if err := s.deps.Events.LockOwners(ctx, tx, events...); err != nil {
		return 0, nil, fmt.Errorf("lock the changed threads' projects: %w", err)
	}
	appended := make([]model.Event, 0, len(events))
	for _, event := range events {
		written, err := s.appendEvent(ctx, tx, event)
		if err != nil {
			return 0, nil, err
		}
		appended = append(appended, written)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, nil, err
	}
	return changed, appended, nil
}

func r6PreviousReadInboxReadThreads(
	ctx context.Context, tx pgx.Tx, actor model.Actor, login string,
	replyThreads, agentThreads string, mark any, scope inboxReadScope,
) (inboxReadThreads, error) {
	read := newInboxReadThreads()
	if scope.wantsReplyThreads() {
		if err := r6PreviousReadInboxReplyRows(ctx, tx, &read, replyThreads,
			login, scope.issue, scope.artifact, mark,
			scope.priorities, scope.priorityNone, scope.projects, scope.types, scope.replyCredential); err != nil {
			return read, err
		}
	}
	if scope.wantsAgentThreads() {
		args := append(unreadDirectRepliesArgs(actor.ID, nil), mark)
		if err := readInboxAgentRows(ctx, tx, &read, agentThreads, args); err != nil {
			return read, err
		}
	}
	return read, nil
}

func r6PreviousReadInboxReplyRows(
	ctx context.Context, tx pgx.Tx, read *inboxReadThreads, query string, args ...any,
) error {
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("read the inbox's threads: %w", err)
	}
	defer rows.Close()
	documents, issues := map[string]struct{}{}, map[string]struct{}{}
	var thread string
	var issueKey, artifactID *string
	var version int64
	for rows.Next() {
		if err := rows.Scan(&thread, &issueKey, &artifactID, &version); err != nil {
			return fmt.Errorf("scan one of the inbox's threads: %w", err)
		}
		read.threads = append(read.threads, thread)
		read.replyVersions[thread] = version
		if issueKey != nil {
			issues[*issueKey] = struct{}{}
		} else if artifactID != nil {
			documents[*artifactID] = struct{}{}
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the inbox's threads: %w", err)
	}
	read.documents = slices.Sorted(maps.Keys(documents))
	read.issues = slices.Sorted(maps.Keys(issues))
	return nil
}

func r6PreviousWriteInboxThreadMarks(
	ctx context.Context, tx pgx.Tx, login string, threads []string, query string, mark []any, seen ...any,
) (inboxReadMarked, error) {
	moved := inboxReadMarked{}
	if err := r6PreviousLockInboxThreads(ctx, tx, login, threads); err != nil {
		return moved, err
	}
	rows, err := tx.Query(ctx, query, inboxMarkArgs(login, mark, threads, seen...)...)
	if err != nil {
		return moved, err
	}
	defer rows.Close()
	projects := map[string]struct{}{}
	for rows.Next() {
		var project string
		if err := rows.Scan(&project); err != nil {
			return moved, err
		}
		moved.marked++
		projects[project] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return moved, err
	}
	moved.keys = slices.Sorted(maps.Keys(projects))
	return moved, nil
}

func r6PreviousInboxDismissPlanOf(input inboxDismissRequest) inboxDismissPlan {
	plan := inboxDismissPlan{
		replyThreads:     r6PreviousInboxDismissReplyThreads,
		agentThreads:     inboxDismissAgentThreads,
		agentByID:        inboxDismissAgentByID,
		markThreads:      r6PreviousInboxDismissMarkThreads,
		markAgentThreads: inboxDismissMarkAgentThreads,
		through:          input.DismissThrough,
	}
	if input.Restore {
		plan.replyThreads = r6PreviousInboxRestoreReplyThreads
		plan.agentThreads = inboxRestoreAgentThreads
		plan.agentByID = inboxRestoreAgentThreadsByID
		plan.markThreads = r6PreviousInboxRestoreThreads
		plan.markAgentThreads = inboxRestoreAgentThreadRows
		plan.restore = true
	}
	return plan
}

func (s *server) r6PreviousDismissInboxThreads(
	r *http.Request, actor model.Actor, plan inboxDismissPlan, rows inboxDismissRows, scope inboxReadScope,
) (int, []model.Event, error) {
	ctx := r.Context()
	if !rows.named() && scope.wantsReplyThreads() {
		credential, err := s.requestCredentialArgument(r)
		if err != nil {
			return 0, nil, err
		}
		scope.replyCredential = credential
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return 0, nil, err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, s.boundInboxStatements()); err != nil {
		return 0, nil, fmt.Errorf("bound the dismissal's statements: %w", err)
	}
	if err := lockPersonMarks(ctx, tx, model.CanonicalLogin(actor.ID), marksBesideTheInbox); err != nil {
		return 0, nil, err
	}
	changed, dismissed, events, err := s.r6PreviousDismissInboxThreadsIn(ctx, tx, actor, plan, rows, scope)
	if err != nil {
		return 0, nil, err
	}
	answered, appended, err := s.r6PreviousCommitInboxMarks(ctx, tx, changed, events)
	if err != nil {
		return 0, nil, err
	}
	accesslog.NoteInboxDismissed(ctx, dismissed)
	return answered, appended, nil
}

func (s *server) r6PreviousDismissInboxThreadsIn(
	ctx context.Context, tx pgx.Tx, actor model.Actor, plan inboxDismissPlan, rows inboxDismissRows, scope inboxReadScope,
) (int, int, []model.Event, error) {
	login := model.CanonicalLogin(actor.ID)
	read, err := r6PreviousReadInboxDismissThreads(ctx, tx, actor, login, plan, rows, scope)
	if err != nil {
		return 0, 0, nil, err
	}
	if err := lockInboxReadOwners(ctx, tx, read, store.LockOwnersShared); err != nil {
		return 0, 0, nil, err
	}
	if !plan.restore && len(read.agentRoots) > 0 {
		if err := lockInboxAgentRoots(ctx, tx, read.agentRoots); err != nil {
			return 0, 0, nil, err
		}
		if err := checkInboxDismissAgentRoots(ctx, tx, actor, &read); err != nil {
			return 0, 0, nil, err
		}
	}

	events := []model.Event{}
	changed, dismissed := 0, 0
	if len(read.threads) > 0 {
		moved, err := r6PreviousWriteInboxThreadMarks(
			ctx, tx, login, read.threads, plan.markThreads, plan.writeMark(), plan.seenReplies(read)...)
		if err != nil {
			return 0, 0, nil, fmt.Errorf("dismiss the inbox's threads: %w", err)
		}
		changed += moved.marked
		if !plan.restore {
			dismissed += moved.marked
		}
		for _, project := range moved.keys {
			events = append(events, projectOwner(project).event(
				"user_thread_state.updated", actor, model.UserThreadStateEventPayload{Login: login},
			))
		}
	}
	if len(read.agentRoots) > 0 {
		sessions, roots, inserted, err := s.dismissInboxAgentThreads(ctx, tx, login, plan, read)
		if err != nil {
			return 0, 0, nil, err
		}
		changed += roots
		dismissed += inserted
		for _, session := range sessions {
			events = append(events, userAgentStateEvent(actor, session))
		}
	}
	return changed, dismissed, events, nil
}

func r6PreviousReadInboxDismissThreads(
	ctx context.Context, tx pgx.Tx, actor model.Actor, login string,
	plan inboxDismissPlan, rows inboxDismissRows, scope inboxReadScope,
) (inboxReadThreads, error) {
	if !rows.named() {
		read, err := r6PreviousReadInboxReadThreads(ctx, tx, actor, login,
			plan.replyThreads, plan.agentThreads, plan.through, scope)
		read.drawnUnread = read.replies
		return read, err
	}
	read := newInboxReadThreads()
	if threads := slices.DeleteFunc(slices.Clone(rows.threads), func(id string) bool { return hidesID(ctx, id) }); len(threads) > 0 {
		if err := r6PreviousReadInboxReplyRows(ctx, tx, &read, r6PreviousInboxDismissNamedThreads,
			login, threads); err != nil {
			return read, err
		}
	}
	if len(rows.roots) > 0 {
		args := append(unreadDirectRepliesArgs(actor.ID, nil), rows.roots)
		if err := readInboxAgentRows(ctx, tx, &read, plan.agentByID, args); err != nil {
			return read, err
		}
	}
	maps.Copy(read.replyVersions, rows.seenVersions)
	maps.Copy(read.rootVersions, rows.seenNewest)
	read.drawnUnread = rows.seenUnread
	return read, nil
}

func (s *server) r6PreviousWriteMarksIn(ctx context.Context, actor model.Actor, steps []r6PreviousMarkStep, dismissals markDismissals) (int, []model.Event, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return 0, nil, err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, s.boundInboxStatements()); err != nil {
		return 0, nil, fmt.Errorf("bound the marks' statements: %w", err)
	}
	login := model.CanonicalLogin(actor.ID)
	if err := lockPersonMarks(ctx, tx, login, marksAlone); err != nil {
		return 0, nil, err
	}
	for _, rows := range []*inboxDismissRows{&dismissals.dismiss, &dismissals.restore} {
		slices.Sort(rows.threads)
		slices.Sort(rows.roots)
		slices.Sort(rows.seenUnread)
		rows.seenUnread = slices.Compact(rows.seenUnread)
	}
	asked := dismissals.dismiss.named() || dismissals.restore.named()
	threads := slices.Concat(dismissals.read, dismissals.dismiss.threads, dismissals.restore.threads)
	slices.Sort(threads)
	threads = slices.Compact(threads)
	owners := store.LockOwnersShared
	if len(dismissals.read) > 0 {
		owners = store.LockOwners
	}
	held, roots, err := r6PreviousLockMarkThreads(ctx, tx, actor, login, threads, dismissals.dismiss.roots, owners)
	if err != nil {
		return 0, nil, err
	}
	for _, rows := range []*inboxDismissRows{&dismissals.dismiss, &dismissals.restore} {
		rows.threads = slices.DeleteFunc(rows.threads, func(thread string) bool {
			_, taken := held[thread]
			return !taken
		})
	}
	dismissals.dismiss.roots = roots
	updated := 0
	dismissed := 0
	var events []model.Event
	for _, pass := range []struct {
		rows    inboxDismissRows
		restore bool
	}{{dismissals.dismiss, false}, {dismissals.restore, true}} {
		if !pass.rows.named() {
			continue
		}
		changed, newlyDismissed, announced, err := s.r6PreviousDismissInboxThreadsIn(ctx, tx, actor,
			r6PreviousInboxDismissPlanOf(inboxDismissRequest{Restore: pass.restore}), pass.rows, namedRowsScope)
		if err != nil {
			return 0, nil, err
		}
		dismissed += newlyDismissed
		updated += changed
		events = append(events, announced...)
	}
	if err := r6PreviousLockMarkProjects(ctx, tx, login, dismissals.issues, dismissals.asks, threads); err != nil {
		return 0, nil, err
	}
	for _, step := range steps {
		changed, announced, err := step(ctx, tx, held)
		if err != nil {
			return 0, nil, err
		}
		updated += changed
		events = append(events, announced...)
	}
	appended := make([]model.Event, 0, len(events))
	if len(events) > 0 {
		if err := s.deps.Events.LockOwners(ctx, tx, events...); err != nil {
			return 0, nil, fmt.Errorf("lock the changed marks' projects: %w", err)
		}
		for _, event := range events {
			written, err := s.appendEvent(ctx, tx, event)
			if err != nil {
				return 0, nil, err
			}
			appended = append(appended, written)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, nil, err
	}
	if asked {
		accesslog.NoteInboxDismissed(ctx, dismissed)
	}
	return updated, appended, nil
}

func r6PreviousLockMarkThreads(
	ctx context.Context, tx pgx.Tx, actor model.Actor, login string, threads, roots []string,
	owners func(context.Context, store.OwnerLocker, ...store.Owner) error,
) (r6PreviousMarkHeld, []string, error) {
	read := newInboxReadThreads()
	if len(threads) > 0 {
		if err := r6PreviousReadInboxReplyRows(ctx, tx, &read, r6PreviousInboxDismissNamedThreads, login, threads); err != nil {
			return nil, nil, err
		}
	}
	if len(roots) > 0 {
		if err := readInboxAgentRows(ctx, tx, &read, inboxDismissAgentByID, append(unreadDirectRepliesArgs(actor.ID, nil), roots)); err != nil {
			return nil, nil, err
		}
	}
	if err := lockInboxReadOwners(ctx, tx, read, owners); err != nil {
		return nil, nil, err
	}
	if len(read.agentRoots) > 0 {
		if err := lockInboxAgentRoots(ctx, tx, read.agentRoots); err != nil {
			return nil, nil, err
		}
	}
	var held r6PreviousMarkHeld
	if len(read.threads) > 0 {
		if err := r6PreviousLockInboxThreads(ctx, tx, login, read.threads); err != nil {
			return nil, nil, err
		}
		held = make(r6PreviousMarkHeld, len(read.threads))
		for _, thread := range read.threads {
			held[thread] = struct{}{}
		}
	}
	return held, read.agentRoots, nil
}

func r6PreviousLockMarkProjects(ctx context.Context, tx pgx.Tx, login string, issues, asks, threads []string) error {
	if len(issues) == 0 && len(asks) == 0 && len(threads) == 0 {
		return nil
	}
	rows, err := tx.Query(ctx, r6PreviousMarkProjects, issues, asks, login, threads)
	if err != nil {
		return fmt.Errorf("read the marks' projects: %w", err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("read the marks' projects: %w", err)
	}
	projects := make([]store.Owner, 0, len(keys))
	for _, key := range keys {
		projects = append(projects, store.ProjectOwner(key))
	}
	if err := store.LockOwners(ctx, tx, projects...); err != nil {
		return fmt.Errorf("lock the marks' projects: %w", err)
	}
	return nil
}

func (s *server) r6PreviousMoveThreadReadIn(ctx context.Context, tx pgx.Tx, actor model.Actor, threadID, readThrough string) (*model.Event, error) {
	if hidesID(ctx, threadID) {
		return nil, nil
	}
	login := model.CanonicalLogin(actor.ID)
	var project string
	var issueKey, artifactID *string
	err := tx.QueryRow(ctx, `
		select project_key, issue_key, artifact_id::text from user_threads where login = $1 and thread_id = $2
	`, login, threadID).Scan(&project, &issueKey, &artifactID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	owner := store.OwnerOf(issueKey, artifactID)
	if owner == nil {
		return nil, fmt.Errorf("the caller's user_threads row of thread %s names no issue and no document", threadID)
	}
	var moves bool
	if err := store.LockOwnerAndRead(ctx, tx, *owner,
		`select exists (select 1 from user_threads where `+threadReadMoves+`)`,
		[]any{login, threadID, readThrough}, &moves); err != nil {
		return nil, err
	}
	if !moves {
		return nil, nil
	}
	if err := store.LockOwner(ctx, tx, store.ProjectOwner(project)); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `
		update user_threads set read_through = least($3::text::timestamptz, now())
		where `+threadReadMoves, login, threadID, readThrough); err != nil {
		return nil, err
	}
	event := projectOwner(project).event(
		"user_thread_state.updated", actor, model.UserThreadStateEventPayload{Login: login, ThreadID: threadID},
	)
	return &event, nil
}

func (s *server) r6PreviousPlanThreadMark(w http.ResponseWriter, r *http.Request, actor model.Actor, id string, input threadMarkV2Input, dismissals *markDismissals) (r6PreviousMarkStep, bool) {
	if input.ReadThrough == nil && input.Dismissed == nil {
		writeError(w, r, apicode.InvalidState, "read_through or dismissed is required")
		return nil, false
	}
	if input.ReadThrough != nil {
		if _, err := parseAgentStateCutoff(s.clock().Now(), "read_through", input.ReadThrough); err != nil {
			s.writeHandlerError(w, r, err)
			return nil, false
		}
	}
	switch {
	case input.Dismissed == nil:
	case !*input.Dismissed:
		dismissals.restore.threads = append(dismissals.restore.threads, id)
	case input.Version == nil || *input.Version < 0:
		writeError(w, r, apicode.InvalidState, "dismissed true takes version, the thread's version as GET "+
			"/api/v2/me/threads answered it, a non-negative integer: a dismissal is written only while the thread still holds it")
		return nil, false
	default:
		dismissals.dismiss.threads = append(dismissals.dismiss.threads, id)
		dismissals.dismiss.seenVersions[id] = *input.Version
	}
	if input.ReadThrough == nil {
		return nil, true
	}
	dismissals.read = append(dismissals.read, id)
	return func(ctx context.Context, tx pgx.Tx, held r6PreviousMarkHeld) (int, []model.Event, error) {
		if _, taken := held[id]; !taken {
			return 0, nil, nil
		}
		event, err := s.r6PreviousMoveThreadReadIn(ctx, tx, actor, id, *input.ReadThrough)
		changed, events := markEvents(event)
		return changed, events, err
	}, true
}

type inboxRollTrace struct {
	*storetest.StatementGate
	deadlocked atomic.Bool
}

func (trace *inboxRollTrace) note(err error) {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "40P01" {
		trace.deadlocked.Store(true)
	}
}

func (trace *inboxRollTrace) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	trace.note(data.Err)
	trace.StatementGate.TraceQueryEnd(ctx, conn, data)
}

func (trace *inboxRollTrace) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, queued := range data.Batch.QueuedQueries {
		ctx = trace.StatementGate.TraceQueryStart(ctx, conn, pgx.TraceQueryStartData{SQL: queued.SQL, Args: queued.Arguments})
	}
	return ctx
}

func (trace *inboxRollTrace) TraceBatchQuery(_ context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	trace.note(data.Err)
}

func (trace *inboxRollTrace) TraceBatchEnd(_ context.Context, _ *pgx.Conn, data pgx.TraceBatchEndData) {
	trace.note(data.Err)
}

type inboxRollResult struct {
	changed int
	events  []model.Event
	err     error
}

func TestInboxMarksAcrossSupportedBuildsPreserveTheirOutcome(t *testing.T) {
	t.Parallel()
	t.Logf("preceding release %s at %s; pre-fix baseline %s; successor is the checked-out production source", inboxRollPrecedingRelease, inboxRollPrecedingCommit, inboxRollPreFixCommit)
	for _, family := range []string{"read", "dismiss", "restore", "named", "items"} {
		for _, precedingFirst := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/precedingFirst=%v", family, precedingFirst), func(t *testing.T) {
				t.Parallel()
				inboxRollRace(t, family, precedingFirst)
			})
		}
	}
}

func inboxRollRace(t *testing.T, family string, precedingFirst bool) {
	t.Helper()
	fixture := newInboxOwnerWindow(t, true)
	message := ownDismissMessage(t, fixture.handler, "/api/v1/issues/"+fixture.issues[0]+"/messages", map[string]any{"body": "A disjoint Reply in LEFT"}, "alice")
	ownDismissMessage(t, fixture.handler, "/api/v1/issues/"+fixture.issues[0]+"/messages", map[string]any{"body": "Ready.", "in_reply_to": message.ID}, "bob")
	if _, err := fixture.database.Pool.Exec(t.Context(), `delete from user_threads where login = 'alice' and thread_id = $1`, fixture.threads[1]); err != nil {
		t.Fatal(err)
	}
	fixture.threads[1] = message.ID
	awaitSettledDocuments(t, fixture.database)
	if family == "restore" {
		dismissRows(t, fixture.handler, fixture.database, "alice",
			inboxDismissReplyPrefix+fixture.threads[0], inboxDismissReplyPrefix+fixture.threads[1], inboxDismissAgentPrefix+fixture.agent)
	}
	fixture.through = databaseNow(t, fixture.database.Pool).UTC().Format(time.RFC3339Nano)
	trace := &inboxRollTrace{StatementGate: storetest.NewStatementGate()}
	config := fixture.database.Pool.Config()
	config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer, trace)
	newHandler, newPID := oneConnectionHandlerOn(t, fixture.deps, config)
	oldStore, oldPID := oneConnectionStoreOn(t, fixture.database.Pool.Config())
	oldDeps := fixture.deps
	oldDeps.Store = oldStore
	oldDeps.Notices = nil
	oldMux := http.NewServeMux()
	oldServer := register(oldMux, t.Context(), oldDeps)
	testcleanup.Add(t, oldServer.background().Wait)
	ctx := testwait.Context(t)
	actor := model.Actor{Kind: "user", ID: "alice"}
	oldRequest := newDispatchRequest(t, http.MethodPost, "/api/v1/me/inbox/read-by-type", nil, "alice").WithContext(ctx)
	oldRows := inboxDismissRows{
		threads: []string{fixture.threads[0]}, roots: []string{fixture.agent},
		seenVersions: map[string]int64{fixture.threads[0]: threadRowWrites(t, fixture.database, "alice", fixture.threads[0]).version},
		seenNewest:   map[string]string{fixture.agent: fixture.reply}, seenUnread: []string{fixture.reply},
	}
	oldScope, err := parseInboxTypedScope(inboxTypedThreadFilters{Type: []string{"comment", "agent"}})
	if err != nil {
		t.Fatal(err)
	}
	oldCall := func() inboxRollResult {
		switch family {
		case "read":
			changed, events, err := oldServer.r6PreviousMarkInboxReadThreads(oldRequest, actor, fixture.through, oldScope)
			return inboxRollResult{changed: changed, events: events, err: err}
		case "dismiss", "restore":
			plan := r6PreviousInboxDismissPlanOf(inboxDismissRequest{Restore: family == "restore"})
			changed, events, err := oldServer.r6PreviousDismissInboxThreads(oldRequest, actor, plan, oldRows, namedRowsScope)
			return inboxRollResult{changed: changed, events: events, err: err}
		default:
			dismissals := markDismissals{
				dismiss: inboxDismissRows{seenVersions: map[string]int64{}, seenNewest: map[string]string{}},
			}
			if family == "items" {
				dismissals.dismiss = inboxDismissRows{
					roots: oldRows.roots, seenNewest: oldRows.seenNewest, seenUnread: oldRows.seenUnread,
				}
			}
			planned := httptest.NewRecorder()
			step, ok := oldServer.r6PreviousPlanThreadMark(planned, oldRequest, actor, fixture.threads[0],
				threadMarkV2Input{ReadThrough: &fixture.through}, &dismissals)
			if !ok {
				return inboxRollResult{err: fmt.Errorf("preceding mark plan answered %d %s", planned.Code, planned.Body.String())}
			}
			changed, events, err := oldServer.r6PreviousWriteMarksIn(ctx, actor, []r6PreviousMarkStep{step}, dismissals)
			return inboxRollResult{changed: changed, events: events, err: err}
		}
	}
	newFixture := fixture
	newFixture.threads = []string{fixture.threads[1]}
	requestFamily := family
	if family == "restore" {
		requestFamily = "dismiss"
	}
	method, target, body := newFixture.request(t, requestFamily, family == "restore")
	switch family {
	case "read":
		target = "/api/v1/me/inbox/read-by-type"
		body["type"] = []string{"message", "agent"}
	case "restore":
		method, target, body = newFixture.request(t, "dismiss", true)
	}
	request := func() *http.Request {
		return newDispatchRequest(t, method, target, body, "alice").WithContext(ctx)
	}
	baseline := inboxOwnerEvents(t, fixture.database)
	hold := beginGateHold(t, fixture.database, "the rolling operations' project")
	if err := store.LockOwner(ctx, hold.tx, store.ProjectOwner("LEFT")); err != nil {
		t.Fatal(err)
	}
	oldAnswered := make(chan inboxRollResult, 1)
	newAnswered := make(chan *httptest.ResponseRecorder, 1)
	startOld := func() { go func() { oldAnswered <- oldCall() }() }
	startNew := func() {
		go func() {
			answer := httptest.NewRecorder()
			newHandler.ServeHTTP(answer, request())
			newAnswered <- answer
		}()
	}
	resume := make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(resume) }) }
	testcleanup.Add(t, release)
	defer release()
	newAtFirstRow := make(chan struct{})
	if precedingFirst {
		startOld()
		if early, returned := storetest.WaitForQueuedBehind(t, hold.tx, oldPID, oldAnswered); returned {
			t.Fatalf("preceding operation returned before overlap: %+v", early)
		}
		startNew()
		if early, returned := storetest.WaitForQueuedBehind(t, hold.tx, newPID, newAnswered); returned {
			t.Fatalf("successor returned before overlap: %d %s", early.Code, early.Body.String())
		}
		hold.commit(t)
	} else {
		trace.Arm(func(data pgx.TraceQueryStartData) bool {
			return data.SQL == inboxReadLockThreads
		}, func(ctx context.Context, _ *pgx.Conn) {
			close(newAtFirstRow)
			select {
			case <-resume:
			case <-ctx.Done():
			}
		})
		startNew()
		if early, returned := storetest.WaitForQueuedBehind(t, hold.tx, newPID, newAnswered); returned {
			t.Fatalf("successor returned before overlap: %d %s", early.Code, early.Body.String())
		}
		hold.commit(t)
		testwait.Receive(t, "the successor to hold project LEFT before caller rows", newAtFirstRow)
		startOld()
		if early, returned := storetest.WaitForQueuedBehindBackend(t, fixture.database, newPID, oldPID, oldAnswered); returned {
			t.Fatalf("preceding operation returned before overlap: %+v", early)
		}
		release()
	}
	old := testwait.Receive(t, "the preceding operation's result", oldAnswered)
	newAnswer := awaitResponse(t, newAnswered)
	beforeRepeatAfterFailure := inboxOwnerEvents(t, fixture.database)
	durable := append([]model.Event{}, old.events...)
	if old.err != nil {
		var pgErr *pgconn.PgError
		if !errors.As(old.err, &pgErr) || pgErr.Code != "40P01" || old.changed != 0 || len(old.events) != 0 {
			t.Fatalf("preceding operation refused without observed 40P01 and principal rollback: %+v", old)
		}
		var rolledBack bool
		if err := oldStore.Pool.QueryRow(ctx, `select pg_current_xact_id_if_assigned() is null`).Scan(&rolledBack); err != nil || !rolledBack {
			t.Fatalf("preceding backend did not leave its failed transaction: rolledBack=%v err=%v", rolledBack, err)
		}
		failedThread := threadStates(t, fixture.database, "alice", []string{fixture.threads[0]})[fixture.threads[0]]
		if family == "restore" && failedThread.dismissedAt == nil || family != "restore" && !failedThread.unread {
			t.Fatalf("preceding refusal committed its principal Reply mark: %+v", failedThread)
		}
		t.Log("preceding request observed SQLSTATE 40P01 and rolled back; its pinned handler maps that error to HTTP 500")
		old = oldCall()
		if old.err != nil {
			t.Fatalf("preceding request repeat: %+v", old)
		}
		durable = append(durable, old.events...)
	}
	if newAnswer.Code != http.StatusOK {
		if newAnswer.Code != http.StatusServiceUnavailable || !trace.deadlocked.Load() || !strings.Contains(newAnswer.Body.String(), "WRITE_CONFLICT") {
			t.Fatalf("successor answer=%d %s, observed40P01=%v", newAnswer.Code, newAnswer.Body.String(), trace.deadlocked.Load())
		}
		failedThread := threadStates(t, fixture.database, "alice", []string{fixture.threads[1]})[fixture.threads[1]]
		if family == "restore" && failedThread.dismissedAt == nil || family != "restore" && !failedThread.unread {
			t.Fatalf("successor refused after committing its principal Reply mark: %+v", failedThread)
		}
		if observed := inboxOwnerEvents(t, fixture.database); len(observed) != len(beforeRepeatAfterFailure) {
			t.Fatalf("successor refusal appended durable events: before=%v after=%v", beforeRepeatAfterFailure, observed)
		}
		t.Log("successor request observed SQLSTATE 40P01, rolled back and answered 503 WRITE_CONFLICT")
		newAnswer = httptest.NewRecorder()
		newHandler.ServeHTTP(newAnswer, request())
		if newAnswer.Code != http.StatusOK {
			t.Fatalf("successor repeat answered %d %s", newAnswer.Code, newAnswer.Body.String())
		}
	}
	after := inboxOwnerEvents(t, fixture.database)
	if len(after) < len(baseline) || !slices.Equal(after[:len(baseline)], baseline) {
		t.Fatal("rolling operations changed the event baseline")
	}
	delta := after[len(baseline):]
	projectEvents, agentEvents := 0, 0
	for _, event := range delta {
		switch {
		case strings.HasPrefix(event, "user_thread_state.updated LEFT "):
			projectEvents++
		case event == "user_agent_state.updated  s1 ":
			agentEvents++
		default:
			t.Errorf("unexpected rolling event %q", event)
		}
	}
	if projectEvents != 2 {
		t.Errorf("rolling project events=%d, want one for each disjoint Reply operation: %v", projectEvents, delta)
	}
	wantAgentEvents := 1
	if family == "dismiss" {
		wantAgentEvents = 2
	}
	if family != "named" && agentEvents != wantAgentEvents {
		t.Errorf("rolling Agent events=%d, want %d actual moved Agent marks: %v", agentEvents, wantAgentEvents, delta)
	}
	if family == "named" && agentEvents != 0 {
		t.Errorf("named Reply-only marks appended %d Agent events", agentEvents)
	}
	if len(durable) == 0 {
		t.Error("preceding operation returned no committed events after its repeat")
	}
	for _, thread := range fixture.threads {
		state := threadStates(t, fixture.database, "alice", []string{thread})[thread]
		if family == "restore" && state.dismissedAt != nil || family == "dismiss" && state.dismissedAt == nil || family != "restore" && state.unread {
			t.Errorf("rolling thread %s has wrong final state: %+v", thread, state)
		}
	}
	if family != "named" {
		if countRows(t, fixture.database, `select count(*) from user_agent_reply_read where login = 'alice' and reply_id = $1`, fixture.reply) != 1 {
			t.Error("shared Agent reply has no unique committed read mark")
		}
		mark := agentThreadDismissal(t, fixture.database, "alice", fixture.agent)
		if (family == "dismiss" || family == "items") && mark == nil || family == "restore" && mark != nil {
			t.Errorf("rolling shared Agent dismissal=%v after %s", mark, family)
		}
	}
	beforeRepeat := inboxOwnerEvents(t, fixture.database)
	oldRepeat := oldCall()
	newRepeat := httptest.NewRecorder()
	newHandler.ServeHTTP(newRepeat, request())
	if oldRepeat.err != nil || newRepeat.Code != http.StatusOK {
		t.Fatalf("existing repeats did not complete: old=%+v new=%d %s", oldRepeat, newRepeat.Code, newRepeat.Body.String())
	}
	if afterRepeat := inboxOwnerEvents(t, fixture.database); !slices.Equal(beforeRepeat, afterRepeat) {
		t.Fatalf("repeats duplicated durable marks: before=%v after=%v", beforeRepeat, afterRepeat)
	}
}
