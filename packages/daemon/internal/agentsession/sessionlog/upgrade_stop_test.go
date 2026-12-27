package sessionlog

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	core "github.com/sjawhar/legion/daemon/internal/core/agentsession"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestUpgradeTranscodesOldCheckpoint(t *testing.T) {
	// Layout 1: empty strings and slices, turn 7, old session Closed, old
	// end code Closed, no lost lease, and the last model had read seq 11.
	var old []byte
	i64 := func(v uint64) { old = binary.LittleEndian.AppendUint64(old, v) }
	i64(12)              // seq
	old = append(old, 0) // parent
	for _, v := range []uint64{7, 0, 0} {
		i64(v)
	} // turn, phase, code
	old = append(old, 0)             // ended-by
	i64(0)                           // step
	old = append(old, 0)             // calling
	i64(0)                           // cancel
	old = append(old, 0, 0, 0, 0, 0) // started, taken, joined, waiting, calls
	i64(6)                           // floor
	old = append(old, 0, 0)          // compacting, method
	for _, v := range []uint64{6, 4, 8} {
		i64(v)
	} // covers-to, old session, old end code
	old = append(old, 0) // lost
	i64(11)              // shown

	encoded, err := transcodeLegacyCore(1, old)
	if err != nil {
		t.Fatal(err)
	}
	got, err := core.Init(core.StateVersion, encoded)
	if err != nil {
		t.Fatal(err)
	}
	if got.Seq != 12 || got.Turn != 7 || got.Phase != core.Idle || got.Floor != 6 || got.Shown != 11 || len(got.Stops) != 0 {
		t.Fatalf("upgrade altered live checkpoint fields or invented stop state: %+v", got)
	}
	if _, err := transcodeLegacyCore(1, append(old, 0)); err == nil {
		t.Fatal("legacy state with trailing bytes was accepted")
	}
	if _, err := transcodeLegacyCore(2, old); err == nil {
		t.Fatal("non-legacy layout was accepted")
	}
}

func restoreLegacyFixture(t *testing.T, fixture string) (*PG, string) {
	t.Helper()
	ctx := testwait.Context(t)
	dsn := testdb.PlainDatabase(t, "legion_upgrade_stop")
	l, err := Open(ctx, dsn, Config{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(l.Close)
	migrations, err := loadMigrations(migrationFiles)
	if err != nil {
		t.Fatal(err)
	}
	lastCore := slices.IndexFunc(migrations, func(m migration) bool { return m.name == "20261223060122_append_step.up.sql" })
	if lastCore < 0 {
		t.Fatal("fixture schema does not match an embedded migration")
	}
	// The data dump includes the core's schema_version; restore through a
	// different connection so its SET commands do not affect the log pool.
	if _, err := l.migrate(ctx, migrations[:lastCore+1]); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open("testdata/pre-stop/" + fixture)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 4096), 16<<20)
	var sql strings.Builder
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, `\restrict `) || strings.HasPrefix(line, `\unrestrict `) || strings.HasPrefix(line, "INSERT INTO public.schema_version ") {
			continue
		}
		sql.WriteString(line)
		sql.WriteByte('\n')
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	if _, err := conn.Exec(ctx, sql.String(), pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatal(err)
	}
	return l, dsn
}

func TestUnfinishableCloseKeepsTheRefusal(t *testing.T) {
	l, dsn := restoreLegacyFixture(t, "pre-stop-stuck.sql")
	ctx := testwait.Context(t)
	var sid uuid.UUID
	if err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		return tx.QueryRow(ctx, pg.Read(`select id from sessions where create_key = 'i-forever-unfinished-close'`)).Scan(&sid)
	}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		_, err := l.Migrate(ctx)
		if err == nil {
			t.Fatal("the upgrade ran with an unfinished close")
		}
		for _, part := range []string{"unfinished close", "open call", sid.String(), "legacy-split", "#12047"} {
			if !strings.Contains(err.Error(), part) {
				t.Fatalf("upgrade refusal omits %q: %v", part, err)
			}
		}
		conn, err := pgx.Connect(ctx, dsn)
		if err != nil {
			t.Fatal(err)
		}
		_, err = conn.Exec(ctx, `delete from public.executors where id = 'legacy-split'`)
		_ = conn.Close(ctx)
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestUpgradePreservesOldReceiptsAndRewritesTheCheckpoint(t *testing.T) {
	l, _ := restoreLegacyFixture(t, "pre-stop-ready.sql")
	ctx := testwait.Context(t)
	if _, err := l.Migrate(ctx); err != nil {
		t.Fatalf("the upgrade refused a database that holds sessions: %v", err)
	}
	if err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		var j, child uuid.UUID
		if err := tx.QueryRow(ctx, pg.Read(`select p.id,c.id from sessions p join sessions c on c.parent_id=p.id
			where p.create_key='j-two-executors'`)).Scan(&j, &child); err != nil {
			return err
		}
		holds, err := HoldReport(ctx, tx)
		if err != nil {
			return err
		}
		var both bool
		for _, h := range holds {
			if h.Session == j && h.DeliveryID == "j-two-close" {
				both = slices.Equal(h.ExecutorIDs, []string{"legacy-other", "legacy-split"}) && len(h.Directories) == 2 && h.CompleteSeq > 0
			}
		}
		if !both {
			t.Errorf("the migrated parent does not hold both executors and their directories: %+v", holds)
		}
		var childStops, invalidCoreLayouts int
		if err := tx.QueryRow(ctx, pg.Read(`select
			(select count(*) from events where session_id=$1 and kind='stop_requested'),
			(select count(*) from events where kind='checkpoint' and (body ->> 'core_state_version') is distinct from $2::text)`,
			child, core.StateVersion)).Scan(&childStops, &invalidCoreLayouts); err != nil {
			return err
		}
		if childStops != 0 || invalidCoreLayouts != 0 {
			t.Errorf("the auto-ended child got a stop or a checkpoint kept a legacy layout: stop=%d layouts=%d", childStops, invalidCoreLayouts)
		}
		var cut, oldClose int64
		var kept int
		var migrated bool
		if err := tx.QueryRow(ctx, pg.Read(`select (r.body->>'migrated_cut')::bigint, prior.seq, s.kept_inputs,
			(c.body->>'migrated')::boolean from sessions s
			join events r on r.session_id=s.id and r.kind='stop_requested'
			join events prior on prior.session_id=s.id and prior.migrated_from_kind='close_requested'
			join events c on c.session_id=s.id and c.kind='stop_complete'
			where s.create_key='e-unfinished-close'`)).Scan(&cut, &oldClose, &kept, &migrated); err != nil {
			return err
		}
		if cut != oldClose || kept == 0 || !migrated {
			t.Errorf("an input that waited at the old close was not settled: cut=%d old=%d kept=%d migrated=%v", cut, oldClose, kept, migrated)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestUpgradeRefusesActiveHarnessLogin(t *testing.T) {
	l, dsn := restoreLegacyFixture(t, "pre-stop.sql")
	ctx := testwait.Context(t)
	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(context.Background())
	login := "ne4b_gateway_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	const fixturePassword = "fixture-only"
	if _, err := admin.Exec(ctx, "create role "+login+" login password '"+fixturePassword+"' in role agentsession_gateway"); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := admin.Exec(context.Background(), "drop role "+login); err != nil {
			t.Error(err)
		}
	}()
	gateway, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	gateway.Config.User, gateway.Config.Password = login, fixturePassword
	connected, err := pgx.ConnectConfig(ctx, gateway)
	if err != nil {
		t.Fatal(err)
	}
	_, err = l.Migrate(ctx)
	_ = connected.Close(context.Background())
	if err == nil || !strings.Contains(err.Error(), login) {
		t.Fatalf("the upgrade ran while a gateway login was connected or did not name it: %v", err)
	}
	_, err = l.Migrate(ctx)
	if err == nil || strings.Contains(err.Error(), login) || !strings.Contains(err.Error(), "unfinished close") || !strings.Contains(err.Error(), "open call") {
		t.Fatalf("after the gateway disconnected the old close and tool must still refuse the migration: %v", err)
	}
}

func TestMigratedCompletionNeverSettles(t *testing.T) {
	l, dsn := restoreLegacyFixture(t, "pre-stop-ready.sql")
	ctx := testwait.Context(t)
	if _, err := l.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(context.Background())
	var sid uuid.UUID
	if err := admin.QueryRow(ctx, `select id from sessions where create_key='e-unfinished-close'`).Scan(&sid); err != nil {
		t.Fatal(err)
	}
	parsed, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	q := parsed.Query()
	q.Set("options", q.Get("options")+" -c role=agentsession_reader")
	parsed.RawQuery = q.Encode()
	reader, err := Open(ctx, parsed.String(), Config{})
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	settlement, err := reader.StopSettlement(ctx, sid, "e-close")
	if err != nil || !settlement.Complete || !settlement.Migrated || settlement.Settled ||
		!slices.Contains(settlement.Held, "legacy-split") {
		t.Fatalf("the launch was eligible or its migrated hold was missing: %+v, %v", settlement, err)
	}
	pending, stop := context.WithCancel(ctx)
	defer stop()
	done := make(chan error, 1)
	go func() {
		_, err := reader.WaitStopSettled(pending, sid, "e-close")
		done <- err
	}()
	listener := func() int {
		var pid int
		_ = admin.QueryRow(ctx, `select pid from pg_stat_activity where datname=current_database()
			and application_name like 'legion-harness listen stop-settled-%'`, pgx.QueryExecModeSimpleProtocol).Scan(&pid)
		return pid
	}
	var oldPID int
	testwait.Eventually(t, "reader to listen for Stop settlement", func() bool {
		oldPID = listener()
		return oldPID != 0
	})
	if _, err := admin.Exec(ctx, `select pg_notify('agentsession', json_build_object('session',$1::uuid,'seq',1)::text)`, sid); err != nil {
		t.Fatal(err)
	}
	var cut bool
	if err := admin.QueryRow(ctx, `select pg_terminate_backend($1, 5000)`, oldPID).Scan(&cut); err != nil || !cut {
		t.Fatalf("could not drop the fixture reader's listener: %v, %v", cut, err)
	}
	testwait.Eventually(t, "reader to redial", func() bool {
		id := listener()
		return id != 0 && id != oldPID
	})
	select {
	case err := <-done:
		t.Fatalf("the launch was eligible after the migrated completion: %v", err)
	case <-time.After(3 * time.Second):
	}
	stop()
	if err := testwait.Receive(t, "the waiter to leave after cancellation", done); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel waiter: %v", err)
	}
}

func TestLegacyHoldStaysPending(t *testing.T) {
	l, dsn := restoreLegacyFixture(t, "pre-stop-ready.sql")
	ctx := testwait.Context(t)
	if _, err := l.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(context.Background())
	var ids, dirs []string
	if err := admin.QueryRow(ctx, `select h.executor_ids,h.directories from legacy_holds h
		join sessions s on s.id=h.session where s.create_key='j-two-executors' and h.delivery_id='j-two-close'`).
		Scan(&ids, &dirs); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(ids, []string{"legacy-other", "legacy-split"}) || len(dirs) != 2 {
		t.Fatalf("legacy close did not hold both executors and directories: %v, %v", ids, dirs)
	}
	for i, dir := range dirs {
		_, err := l.Create(ctx, event.Person("different@example.com"), SessionSpec{
			Agent: "worker", Workspace: &event.WorkspaceRef{ExecutorID: ids[i], Dir: dir},
		})
		if !errors.Is(err, ErrBusy) {
			t.Fatalf("another owner claimed a held directory or got the wrong refusal (%s): %v", dir, err)
		}
	}
	var writes int
	if err := admin.QueryRow(ctx, `select count(*) from pg_roles r where rolname in
		('agentsession_reader','agentsession_gateway','agentsession_driver','agentsession_executor','agentsession_fencer')
		and (has_table_privilege(r.oid,'public.legacy_holds','UPDATE') or has_table_privilege(r.oid,'public.legacy_holds','DELETE'))`).Scan(&writes); err != nil || writes != 0 {
		t.Fatalf("a harness login can modify old holds: %d, %v", writes, err)
	}
}

func TestUpgradeLocksOutLegacyQueries(t *testing.T) {
	l, dsn := restoreLegacyFixture(t, "pre-stop-ready.sql")
	ctx := testwait.Context(t)
	if _, err := l.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	var sid uuid.UUID
	var executors, incarnations int
	if err := conn.QueryRow(ctx, `select id,(select count(*) from executors),(select count(*) from executor_incarnations)
		from sessions where create_key='f-lost-result'`).Scan(&sid, &executors, &incarnations); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		role, sql, code, failure string
		args                     []any
	}{
		{"agentsession_gateway", `select state, close_pending, child_end_published from sessions where id=$1 for no key update`,
			"42703", "the core gateway's append read was not blocked", []any{sid}},
		{"agentsession_driver", `select detached, state, close_pending, child_end_published from sessions where id=$1`,
			"42703", "the core driver's head read was not blocked", []any{sid}},
		{"agentsession_executor", `insert into executors(id, url, token, incarnation, expires_at)
			values ('old-reconnect','http://127.0.0.1:9','fixture-token',gen_random_uuid(),clock_timestamp() + interval '30 seconds')
			on conflict(id) do update set url=excluded.url,token=excluded.token,incarnation=excluded.incarnation,expires_at=excluded.expires_at`,
			"42501", "the core's executor registered after the upgrade", nil},
		{"agentsession_executor", `select public.agentsession_append_event($1,10000::bigint,'tool_result','executor',0::bigint,
			'{"status":"ok"}'::jsonb,null::bytea,'old-call','agentsession')`,
			"42883", "the core's executor wrote a result after the upgrade", []any{sid}},
		{"agentsession_executor", `update executors set expires_at=clock_timestamp()`, "42501",
			"the old executor could update its lease directly", nil},
		{"agentsession_driver", `delete from executors where expires_at <= clock_timestamp()`, "42501",
			"the old driver could reap leases directly", nil},
	} {
		if _, err := conn.Exec(ctx, "set role "+tc.role); err != nil {
			t.Fatal(err)
		}
		_, err := conn.Exec(ctx, tc.sql, tc.args...)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != tc.code {
			t.Errorf("%s: got %v, want SQLSTATE %s", tc.failure, err, tc.code)
		}
		if _, err := conn.Exec(ctx, "reset role"); err != nil {
			t.Fatal(err)
		}
	}
	var afterExecutors, afterIncarnations int
	if err := conn.QueryRow(ctx, `select (select count(*) from executors),(select count(*) from executor_incarnations)`).
		Scan(&afterExecutors, &afterIncarnations); err != nil || afterExecutors != executors || afterIncarnations != incarnations {
		t.Fatalf("reconnecting old writers changed registrations: %d/%d to %d/%d, %v",
			executors, incarnations, afterExecutors, afterIncarnations, err)
	}
}

// Schema transition only: the old start trigger accepts the real stored
// namespace fields, and the old end trigger creates its own obligation.
// No namespace is started by this test, and neither row proves process exit.
func TestUpgradeQueuesLegacyNamespaceObligations(t *testing.T) {
	ctx := testwait.Context(t)
	dsn := testdb.PlainDatabase(t, "legion_upgrade_namespace")
	l, err := Open(ctx, dsn, Config{})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	// All embedded migrations through this one are byte-identical to the
	// namespace-capable aedef68f4033 tree.
	const lastNamespaceSchema = "20261225142917_active_descendants_with_work.up.sql"
	all, err := loadMigrations(migrationFiles)
	if err != nil {
		t.Fatal(err)
	}
	last := slices.IndexFunc(all, func(m migration) bool { return m.name == lastNamespaceSchema })
	if last < 0 {
		t.Fatal("missing the namespace-capable predecessor schema")
	}
	if _, err := l.migrate(ctx, all[:last+1]); err != nil {
		t.Fatal(err)
	}
	open, ended, inc := uuid.New(), uuid.New(), uuid.New()
	if err := l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		if _, err := tx.Exec(ctx, pg.Write(`insert into executors (id,url,token,incarnation,expires_at)
			values ('d33','http://127.0.0.1:9','fixture-only',$1, clock_timestamp() + interval '1 minute')`, inc)); err != nil {
			return err
		}
		for _, row := range []struct {
			id    uuid.UUID
			state string
		}{{open, "open"}, {ended, "ended"}} {
			if _, err := tx.Exec(ctx, pg.Write(`insert into sessions
				(id,root_id,depth,agent,agent_digest,workspace,owner,ancestors,state,head_seq)
				values ($1,$1,0,'worker','','{"executor_id":"d33","dir":"/d33-fixture"}','person:fixture@example.com','{}',$2,3)`,
				row.id, row.state)); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, pg.Write(`insert into events (session_id,seq,kind,author,epoch,body) values
				($1,1,'tool_planned','driver',1,'{"call_id":"namespace-call","turn":1,"placement":"executor"}'),
				($1,2,'tool_started','executor',1,jsonb_build_object('call_id','namespace-call','executor_id','d33',
					'executor_incarnation',$2::text,'workspace_dir','/d33-fixture','namespace',true)),
				($1,3,'tool_result','executor',1,'{"call_id":"namespace-call","status":"ok"}')`, row.id, inc.String())); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, pg.Write(`insert into events (session_id,seq,kind,author,epoch,body)
			values ($1,4,'session_ended','driver',2,'{"code":"done"}')`, ended)); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, pg.Write(`update sessions set head_seq=4 where id=$1`, ended))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	check := func(wantOpen int) {
		t.Helper()
		err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
			var openStops, endedStops int
			var endedEpoch *int64
			if err := tx.QueryRow(ctx, pg.Read(`select count(*) filter (where session_id=$1), count(*) filter (where session_id=$2),
				max(epoch) filter (where session_id=$2) from executor_stops where executor_id='d33' and call_id='namespace-call'`,
				open, ended)).Scan(&openStops, &endedStops, &endedEpoch); err != nil {
				return err
			}
			if openStops != wantOpen || endedStops != 1 || endedEpoch == nil || *endedEpoch != 2 {
				t.Errorf("namespace calls before/after migration: open=%d ended=%d ended epoch=%v; want open=%d and the original ended obligation",
					openStops, endedStops, endedEpoch, wantOpen)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	check(0)
	if _, err := l.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	check(1)
	if err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		var fabricated int
		if err := tx.QueryRow(ctx, pg.Read(`select count(*) from events where session_id in ($1,$2)
			and kind in ('stop_complete','processes_ended','calls_fenced')`, open, ended)).Scan(&fabricated); err != nil {
			return err
		}
		if fabricated != 0 {
			t.Fatalf("migration turned a namespace obligation into evidence: %d records", fabricated)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
