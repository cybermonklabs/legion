package e2e

import (
	"context"
	"math"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const deniedRead = "legion_test: read of denied session "

func ownedRigDatabase(t *testing.T, ctx context.Context) string {
	t.Helper()
	var dropRole func()
	// Register first: the role cannot be dropped while it still owns the database.
	t.Cleanup(func() {
		if dropRole != nil {
			dropRole()
		}
	})
	dsn := testdb.PlainDatabase(t, "harness_e2e")
	adminDSN, err := testdb.DatabaseURL(dsn, "postgres")
	if err != nil {
		t.Fatal(err)
	}
	admin, err := pgxConnect(ctx, adminDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(context.WithoutCancel(ctx))
	var bypass bool
	if err := admin.QueryRow(ctx, `select rolsuper or rolbypassrls from pg_roles where rolname = current_user`).Scan(&bypass); err != nil {
		t.Fatal(err)
	}
	if !bypass {
		return dsn
	}
	name, err := testdb.RandomName("harness_owner")
	if err != nil {
		t.Fatal(err)
	}
	role := pgx.Identifier{name}.Sanitize()
	password := uuid.NewString()
	if _, err := admin.Exec(ctx, `create role `+role+` login nosuperuser nobypassrls createrole password '`+password+`'`); err != nil {
		t.Fatalf("create harness database owner: %v", err)
	}
	dropRole = func() {
		ctx, cancel := testwait.TeardownContext(t)
		defer cancel()
		conn, err := pgxConnect(ctx, adminDSN)
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close(ctx)
		if _, err := conn.Exec(ctx, `drop role `+role); err != nil {
			t.Errorf("drop harness database owner: %v", err)
		}
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(ctx, `alter database `+pgx.Identifier{cfg.Database}.Sanitize()+` owner to `+role); err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword(name, password)
	q := u.Query()
	q.Del("user")
	q.Del("password")
	u.RawQuery = q.Encode()
	return u.String()
}

func (r *rig) denyReads(sessions ...uuid.UUID) func() {
	r.t.Helper()
	conn, err := pgxConnect(r.ctx, r.dsn)
	if err != nil {
		r.t.Fatal(err)
	}
	defer conn.Close(context.WithoutCancel(r.ctx))
	if !r.denyReadSetup {
		_, err := conn.Exec(r.ctx, `
create table legion_test_denied (session_id uuid primary key);
create function legion_test_readable(sid uuid) returns boolean language plpgsql stable cost 10000 as $$
begin
    if exists (select 1 from legion_test_denied where session_id = sid) then
        raise exception 'legion_test: read of denied session %', sid;
    end if;
    return true;
end
$$;
create policy legion_test_all on events using (true) with check (true);
create policy legion_test_deny on events as restrictive for select using (legion_test_readable(session_id));
alter table events enable row level security;
alter table events force row level security;
create policy legion_test_all on checkpoint_index using (true) with check (true);
create policy legion_test_deny on checkpoint_index as restrictive for select using (legion_test_readable(session_id));
alter table checkpoint_index enable row level security;
alter table checkpoint_index force row level security;
`)
		if err != nil {
			r.t.Fatal(err)
		}
		r.denyReadSetup = true
	}
	if _, err := conn.Exec(r.ctx, `insert into legion_test_denied select unnest($1::uuid[])`, sessions); err != nil {
		r.t.Fatal(err)
	}
	return sync.OnceFunc(func() {
		ctx, cancel := testwait.TeardownContext(r.t)
		defer cancel()
		conn, err := pgxConnect(ctx, r.dsn)
		if err != nil {
			r.t.Error(err)
			return
		}
		defer conn.Close(ctx)
		if _, err := conn.Exec(ctx, `delete from legion_test_denied where session_id = any($1::uuid[])`, sessions); err != nil {
			r.t.Error(err)
		}
	})
}

func TestDenyReads(t *testing.T) {
	forEachMode(t, func(t *testing.T, m mode) {
		r := newConfiguredRig(t, m, rigOptions{untilTeardown: true, restrictReads: true})
		conn, err := pgxConnect(r.ctx, r.dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close(context.WithoutCancel(r.ctx))
		var login string
		var bypass bool
		if err := conn.QueryRow(r.ctx, `select rolname, rolsuper or rolbypassrls from pg_roles where rolname = current_user`).Scan(&login, &bypass); err != nil {
			t.Fatal(err)
		}
		if bypass {
			t.Fatalf("harness login %q bypasses row security", login)
		}
		r.startAll()
		c := r.dial()
		s, other := r.session(c), r.session(c)
		for _, sid := range []uuid.UUID{s, other} {
			c.prompt(sid, "denial control", "").wait(t, forkTestBound)
		}
		release := r.denyReads(s)
		defer release()
		rows, err := r.log.Range(r.ctx, s, 1, math.MaxInt64)
		if err == nil || !strings.Contains(err.Error(), deniedRead+s.String()) {
			t.Fatalf("denied Range returned %d events and %v; want a read error naming %s", len(rows), err, s)
		}
		if _, err := r.log.Line(r.ctx, s, math.MaxInt64); err == nil || !strings.Contains(err.Error(), deniedRead+s.String()) {
			t.Errorf("denied checkpoint index read returned %v; want a read error naming %s", err, s)
		}
		if evs := r.events(other); len(ofKind(evs, event.KindTurnEnded)) != 1 {
			t.Fatalf("Range of other session showed no completed turn: %v", evs)
		}
		release()
		if evs := r.events(s); len(ofKind(evs, event.KindTurnEnded)) != 1 {
			t.Fatalf("Range of released session showed no completed turn: %v", evs)
		}
	})
}
