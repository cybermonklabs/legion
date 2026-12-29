package main

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func guardFirstEventID(t *testing.T, db *store.Store) int64 {
	t.Helper()
	migrateSQL(t, db, `select setval('public.events_id_seq', 1, false)`)
	floor := migrateRead[int64](t, db, `select (extract(epoch from clock_timestamp()) * 1000)::bigint`)
	migrateSQL(t, db, fmt.Sprintf(`create function guard_first_event_id() returns trigger language plpgsql as $$
		begin if new.id < %d then raise exception 'event id was not raised before the first write'; end if; return new; end $$;
		create trigger guard_first_event_id before insert on events for each row execute function guard_first_event_id()`, floor))
	return floor
}

func TestMigrateRaisesEventIDsBeforeItsFirstEvent(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	env := migrateEnv(t, db.Pool.Config().ConnString())
	migrateSQL(t, db, `insert into people (email, member_kind) values ('operator@example.com', 'full')`)
	migrateSQL(t, db, migrateOwnerless)
	guardFirstEventID(t, db)
	releaseResult(t, env, 0, "completed release build", "migrate")
	if count := migrateRead[int](t, db, `select count(*) from events`); count == 0 {
		t.Fatal("the migrate command wrote no event, so its first append was not checked")
	}
}

func TestServerRaisesEventIDsBeforeItsFirstEvent(t *testing.T) {
	t.Parallel()
	checkServerRaisesEventIDs(t, false)
}

func TestMigrateStepServerRaisesEventIDsBeforeItsFirstEvent(t *testing.T) {
	t.Parallel()
	checkServerRaisesEventIDs(t, true)
}

func checkServerRaisesEventIDs(t *testing.T, step bool) {
	t.Helper()
	db := storetest.Open(t)
	env := stepEnvironment(t, db)
	if step {
		releaseResult(t, env, 0, "completed release build", "migrate")
	} else {
		env["DISPATCH_MIGRATE_STEP"] = "off"
	}
	guardFirstEventID(t, db)
	process := stepProcess(t, db, env)
	process.waitHealthy(t)
	process.createProject(t, "IDS", "Event ids")
	process.call(t, http.MethodGet, "/api/v1/projects", "", http.StatusOK)
	if count := migrateRead[int](t, db, `select count(*) from events`); count == 0 {
		t.Fatal("the server wrote no event, so its first append was not checked")
	}
}

func TestProjectOwnerRaisesEventIDsBeforeItsFirstEvent(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	migrateSQL(t, db, `insert into people (email, member_kind) values ('first@example.com', 'full'), ('next@example.com', 'full');
		insert into projects (key, name, default_assignee) values ('IDS', 'Event ids', 'first@example.com')`)
	guardFirstEventID(t, db)
	releaseResult(t, migrateEnv(t, db.Pool.Config().ConnString()), 0, "is owned by next@example.com", "project-owner", "IDS", "next@example.com")
}

func TestACommandWritesNoEventWhenTheEventIDRaiseFails(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	migrateSQL(t, db, `insert into people (email, member_kind) values ('operator@example.com', 'full'), ('first@example.com', 'full'), ('next@example.com', 'full');
		insert into projects (key, name, default_assignee) values ('IDS', 'Event ids', 'first@example.com');
		alter sequence public.events_id_seq rename to missing_events_id_seq`)
	migrateSQL(t, db, migrateOwnerless)
	env := migrateEnv(t, db.Pool.Config().ConnString())
	releaseResult(t, env, 1, "raise event ids", "migrate")
	releaseResult(t, env, 1, "raise event ids", "project-owner", "IDS", "next@example.com")
	if count := migrateRead[int](t, db, `select count(*) from events`); count != 0 {
		t.Fatalf("commands that could not raise the event ids wrote %d events, want none", count)
	}
}
