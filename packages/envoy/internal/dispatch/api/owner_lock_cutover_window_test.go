package api

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const ownerCutoverCommit = "6648664866486648664866486648664866486648"

type cutoverOwnerFixture struct {
	database  *store.Store
	deps      Deps
	projects  []model.Project
	revisions map[string]int64
	after     int64
}

func newCutoverOwnerFixture(t *testing.T) cutoverOwnerFixture {
	t.Helper()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(t.Context(), `
		insert into projects (key, name, default_assignee) values
			('ALPHA', 'Alpha project', 'alice'), ('OMEGA', 'Omega project', 'alice');
		insert into project_rank_orders (project_key, rank_order) values
			('ALPHA', 'priority_first'), ('ORPHAN', 'board_rank_alone')`); err != nil {
		t.Fatal(err)
	}
	fixture := cutoverOwnerFixture{
		database: database, deps: Deps{Store: database, Events: events.NewBroker()},
		revisions: map[string]int64{},
	}
	for _, key := range []string{"ALPHA", "OMEGA"} {
		captureCutoverProject(t, &fixture, database.Pool, key)
	}
	if err := database.Pool.QueryRow(t.Context(), `select coalesce(max(id), 0) from events`).Scan(&fixture.after); err != nil {
		t.Fatal(err)
	}
	return fixture
}

func captureCutoverProject(t *testing.T, fixture *cutoverOwnerFixture, q queryer, key string) {
	t.Helper()
	project, err := (&server{}).loadProject(t.Context(), q, key)
	if err != nil {
		t.Fatal(err)
	}
	fixture.projects = append(fixture.projects, project)
	var revision int64
	if err := q.QueryRow(t.Context(), `select coalesce((select revision from delivery_rank_project_revisions where project_key = $1), 0)`, key).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	fixture.revisions[key] = revision
}

func cutoverOwnerTransaction(t *testing.T, fixture cutoverOwnerFixture) (pgx.Tx, uint32) {
	t.Helper()
	caller := storetest.SingleConnection(t, fixture.database)
	conn, err := caller.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	pid := conn.Conn().PgConn().PID()
	conn.Release()
	tx, err := caller.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `select set_config('lock_timeout', '7s', true)`); err != nil {
		_ = tx.Rollback(context.Background())
		t.Fatal(err)
	}
	return tx, pid
}

type cutoverOwnerAnswer struct {
	committed func()
	err       error
}

func startCutoverOwnerCallback(t *testing.T, fixture cutoverOwnerFixture, tx pgx.Tx) (<-chan cutoverOwnerAnswer, func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	answered := make(chan cutoverOwnerAnswer, 1)
	done := make(chan struct{})
	cutover := DeliveryRankCutover(fixture.deps, ownerCutoverCommit)
	go func() {
		defer close(done)
		committed, err := cutover(ctx, tx)
		answered <- cutoverOwnerAnswer{committed: committed, err: err}
	}()
	return answered, func() {
		cancel()
		testwait.Receive(t, "the cutover callback to stop before its transaction rolls back", done)
	}
}

func requireCutoverOwnerWait(t *testing.T, holder pgx.Tx, pid uint32, answered <-chan cutoverOwnerAnswer) {
	t.Helper()
	if answer, early := storetest.WaitForQueuedBehind(t, holder, pid, answered); early {
		t.Fatalf("cutover backend %d answered before queuing for its project owner: %v", pid, answer.err)
	}
	var xid *string
	var permanent, ddl bool
	var held int
	if err := holder.QueryRow(t.Context(), `
		select a.backend_xid::text,
			exists (select from pg_locks l where l.pid = a.pid and l.locktype = 'transactionid' and l.granted),
			exists (select from pg_locks l where l.pid = a.pid and l.locktype = 'relation'
				and l.database = (select oid from pg_database where datname = current_database())
				and l.relation = 'project_rank_orders'::regclass and l.mode = 'AccessExclusiveLock' and l.granted),
			(select count(*) from pg_locks l where l.pid = pg_backend_pid() and l.locktype = 'advisory'
				and l.database = (select oid from pg_database where datname = current_database()) and l.granted`+advisorystore.WithoutRequestKeyHolder+`)
		from pg_stat_activity a where a.pid = $1 and a.datname = current_database()
	`, pid).Scan(&xid, &permanent, &ddl, &held); err != nil {
		t.Fatalf("read exact cutover backend %d in this database: %v", pid, err)
	}
	if xid != nil || permanent || ddl || held != 1 {
		t.Fatalf("cutover backend %d waits with backend_xid=%v, permanent transactionid=%t, rank-table DDL lock=%t; holder advisory locks=%d, want no XID or DDL and only the target owner", pid, xid, permanent, ddl, held)
	}
}

func requireNoCutoverPublication(t *testing.T, published <-chan model.Event) {
	t.Helper()
	select {
	case event := <-published:
		t.Fatalf("cutover published before its owning transaction committed: %+v", event)
	default:
	}
}

func requireCutoverOwnerState(t *testing.T, fixture cutoverOwnerFixture, keys ...string) []int64 {
	t.Helper()
	var defaultValue, rows string
	if err := fixture.database.Pool.QueryRow(t.Context(), `
		select coalesce(pg_get_expr(d.adbin, d.adrelid), ''),
			(select string_agg(project_key || '=' || coalesce(rank_order, 'null'), ',' order by project_key) from project_rank_orders)
		from pg_attribute a left join pg_attrdef d on d.adrelid = a.attrelid and d.adnum = a.attnum
		where a.attrelid = 'project_rank_orders'::regclass and a.attname = 'rank_order'
	`).Scan(&defaultValue, &rows); err != nil {
		t.Fatal(err)
	}
	wantRows := append(slices.Clone(keys), "ORPHAN")
	slices.Sort(wantRows)
	for i := range wantRows {
		wantRows[i] += "=one_board_order"
	}
	if defaultValue != "'one_board_order'::text" || rows != strings.Join(wantRows, ",") {
		t.Fatalf("cutover default=%q rows=%s, want one_board_order and %s", defaultValue, rows, strings.Join(wantRows, ","))
	}
	var count int
	if err := fixture.database.Pool.QueryRow(t.Context(), `select count(*) from events where id > $1`, fixture.after).Scan(&count); err != nil || count != len(keys) {
		t.Fatalf("cutover event increment=%d, error=%v, want exactly %d", count, err, len(keys))
	}
	ids := make([]int64, 0, len(keys))
	for _, key := range keys {
		var project model.Project
		for _, before := range fixture.projects {
			if before.Key == key {
				project = before
				break
			}
		}
		if project.Key == "" {
			t.Fatalf("no captured project payload for %s", key)
		}
		var revision, lastSeq int64
		if err := fixture.database.Pool.QueryRow(t.Context(), `
			select r.revision, p.last_seq from projects p join delivery_rank_project_revisions r on r.project_key = p.key where p.key = $1
		`, key).Scan(&revision, &lastSeq); err != nil || revision != fixture.revisions[key]+1 || lastSeq != 1 {
			t.Fatalf("%s rank revision=%d last_seq=%d, error=%v, want revision %d and one event", key, revision, lastSeq, err, fixture.revisions[key]+1)
		}
		project.RankRevision = &revision
		payload, err := json.Marshal(project)
		if err != nil {
			t.Fatal(err)
		}
		actor, err := json.Marshal(model.DeliveryRankCutoverActor)
		if err != nil {
			t.Fatal(err)
		}
		var id int64
		if err := fixture.database.Pool.QueryRow(t.Context(), `
			select id from events where id > $1 and type = 'project.updated' and project_key = $2
				and issue_key is null and artifact_id is null and seq = 1 and not notify
				and actor = $3::jsonb and payload = $4::jsonb
		`, fixture.after, key, actor, payload).Scan(&id); err != nil {
			t.Fatalf("read the sole exact project.updated of %s: %v", key, err)
		}
		ids = append(ids, id)
	}
	return ids
}

func TestDeliveryRankCutoverWaitsForEveryProjectOwnerWithoutXID(t *testing.T) {
	t.Parallel()
	for _, key := range []string{"ALPHA", "OMEGA"} {
		t.Run(key, func(t *testing.T) {
			fixture := newCutoverOwnerFixture(t)
			holder, err := fixture.database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Rollback(context.Background())
			if err := store.LockOwner(t.Context(), holder, store.ProjectOwner(key)); err != nil {
				t.Fatal(err)
			}
			tx, pid := cutoverOwnerTransaction(t, fixture)
			defer tx.Rollback(context.Background())
			published, unsubscribe := fixture.deps.Events.Subscribe()
			defer unsubscribe()
			answered, stop := startCutoverOwnerCallback(t, fixture, tx)
			defer stop()
			requireCutoverOwnerWait(t, holder, pid, answered)
			requireNoCutoverPublication(t, published)
			if err := holder.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			answer := testwait.Receive(t, "the cutover after its project owner was released", answered)
			if answer.err != nil || answer.committed == nil {
				t.Fatalf("cutover returned error=%v callback=%t, want a successful commit callback", answer.err, answer.committed != nil)
			}
			var restored string
			if err := tx.QueryRow(t.Context(), `select current_setting('lock_timeout')`).Scan(&restored); err != nil || restored != "7s" {
				t.Fatalf("cutover lock_timeout=%q, error=%v, want restored 7s", restored, err)
			}
			requireNoCutoverPublication(t, published)
			if err := tx.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			requireNoCutoverPublication(t, published)
			answer.committed()
			ids := requireCutoverOwnerState(t, fixture, "ALPHA", "OMEGA")
			for index, id := range ids {
				event := testwait.Receive(t, "the committed cutover event", published)
				if event.ID != id || event.Type != "project.updated" || event.Project != []string{"ALPHA", "OMEGA"}[index] {
					t.Fatalf("published event %+v, want project.updated id=%d in project order", event, id)
				}
			}
			requireNoCutoverPublication(t, published)
			repeated, err := fixture.database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer repeated.Rollback(context.Background())
			if callback, err := DeliveryRankCutover(fixture.deps, ownerCutoverCommit)(t.Context(), repeated); err != nil || callback != nil {
				t.Fatalf("repeated cutover returned callback=%t error=%v, want no work", callback != nil, err)
			}
			if err := repeated.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			requireCutoverOwnerState(t, fixture, "ALPHA", "OMEGA")
			requireNoCutoverPublication(t, published)
		})
	}
}

func TestDeliveryRankCutoverRevalidatesProjectsAfterWaiting(t *testing.T) {
	t.Parallel()
	for _, stage := range []string{"owner", "DDL"} {
		t.Run(stage, func(t *testing.T) {
			fixture := newCutoverOwnerFixture(t)
			blocker, err := fixture.database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer blocker.Rollback(context.Background())
			if stage == "owner" {
				err = store.LockOwner(t.Context(), blocker, store.ProjectOwner("ALPHA"))
			} else {
				_, err = blocker.Exec(t.Context(), `lock table project_rank_orders in row exclusive mode`)
			}
			if err != nil {
				t.Fatal(err)
			}
			lateOwner, err := fixture.database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer lateOwner.Rollback(context.Background())
			if err := store.LockOwner(t.Context(), lateOwner, store.ProjectOwner("LATE")); err != nil {
				t.Fatal(err)
			}
			tx, pid := cutoverOwnerTransaction(t, fixture)
			defer tx.Rollback(context.Background())
			published, unsubscribe := fixture.deps.Events.Subscribe()
			defer unsubscribe()
			answered, stop := startCutoverOwnerCallback(t, fixture, tx)
			defer stop()
			if stage == "owner" {
				requireCutoverOwnerWait(t, blocker, pid, answered)
				if _, err := fixture.database.Pool.Exec(t.Context(), `
					insert into projects (key, name, default_assignee) values ('LATE', 'Late project', 'alice');
					insert into project_rank_orders (project_key, rank_order) values ('LATE', 'board_rank_alone')`); err != nil {
					t.Fatal(err)
				}
				captureCutoverProject(t, &fixture, fixture.database.Pool, "LATE")
			} else {
				if answer, early := storetest.WaitForQueuedBehind(t, blocker, pid, answered); early {
					t.Fatalf("cutover returned before DDL serialization: %v", answer.err)
				}
				if _, err := blocker.Exec(t.Context(), `
					insert into projects (key, name, default_assignee) values ('LATE', 'Late project', 'alice');
					insert into project_rank_orders (project_key, rank_order) values ('LATE', 'board_rank_alone')`); err != nil {
					t.Fatal(err)
				}
				captureCutoverProject(t, &fixture, blocker, "LATE")
			}
			if err := blocker.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			answer := testwait.Receive(t, "the changed-set cutover while LATE's owner remains held", answered)
			if answer.err == nil || !strings.Contains(answer.err.Error(), "projects changed") || answer.committed != nil {
				t.Fatalf("changed-set cutover returned callback=%t error=%v, want a refusal before touching LATE", answer.committed != nil, answer.err)
			}
			if err := tx.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			var state string
			var changed bool
			var count int
			if err := fixture.database.Pool.QueryRow(t.Context(), `
				select (select string_agg(project_key || '=' || coalesce(rank_order, 'null'), ',' order by project_key) from project_rank_orders),
					(select exists (select from pg_attrdef d join pg_attribute a on a.attrelid = d.adrelid and a.attnum = d.adnum
						where d.adrelid = 'project_rank_orders'::regclass and a.attname = 'rank_order')),
					(select count(*) from events where id > $1)
			`, fixture.after).Scan(&state, &changed, &count); err != nil || state != "ALPHA=priority_first,LATE=board_rank_alone,ORPHAN=board_rank_alone" || changed || count != 0 {
				t.Fatalf("refused cutover left rows=%s default=%t events=%d error=%v, want only the competing create", state, changed, count, err)
			}
			requireNoCutoverPublication(t, published)
			if err := lateOwner.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			retry, err := fixture.database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer retry.Rollback(context.Background())
			callback, err := DeliveryRankCutover(fixture.deps, ownerCutoverCommit)(t.Context(), retry)
			if err != nil || callback == nil {
				t.Fatalf("next announcing transaction returned callback=%t error=%v", callback != nil, err)
			}
			if err := retry.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			callback()
			ids := requireCutoverOwnerState(t, fixture, "ALPHA", "LATE", "OMEGA")
			for _, id := range ids {
				if event := testwait.Receive(t, fmt.Sprintf("cutover event %d", id), published); event.ID != id {
					t.Fatalf("published id=%d, want %d", event.ID, id)
				}
			}
			requireNoCutoverPublication(t, published)
		})
	}
}
