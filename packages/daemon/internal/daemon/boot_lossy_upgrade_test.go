package daemon

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func wholeDatabase(t *testing.T, pool *store.Pool) []string {
	t.Helper()
	state := textRows(t, pool, `select 'column ' || table_name || '.' || column_name || ' ' || data_type || ' ' || is_nullable || ' ' ||
			coalesce(column_default, '') from information_schema.columns where table_schema = current_schema()
		union all select 'index ' || indexdef from pg_indexes where schemaname = current_schema()
		union all select 'trigger ' || pg_get_triggerdef(tg.oid) from pg_trigger tg join pg_class c on c.oid = tg.tgrelid
			where c.relnamespace = current_schema()::regnamespace and not tg.tgisinternal
		union all select 'function ' || p.oid::regprocedure::text || ' ' || md5(pg_get_functiondef(p.oid)) from pg_proc p
			where p.pronamespace = current_schema()::regnamespace and p.prokind in ('f', 'p')
		union all select 'sequence ' || sequencename || ' ' || coalesce(last_value::text, '') from pg_sequences where schemaname = current_schema()`)
	tables := textRows(t, pool, `select table_name::text from information_schema.tables
		where table_schema = current_schema() and table_type = 'BASE TABLE' order by 1`)
	if len(tables) == 0 {
		t.Fatal("the database holds no table: the state read nothing")
	}
	for _, table := range tables {
		for _, row := range textRows(t, pool, `select row(t.*)::text from `+pgx.Identifier{table}.Sanitize()+` t`) {
			state = append(state, "row "+table+" "+row)
		}
	}
	slices.Sort(state)
	return state
}

func TestTheCompatibilityImageRefusesAStoreTheReleaseBeforeLeftWithoutWritingIt(t *testing.T) {
	t.Parallel()
	st, dsn := storeWithholding(t, "legion_lossy_boot")
	pool := st.Pool()
	before := wholeDatabase(t, pool)
	cfg := testConfig(t)
	cfg.PostgresDSN = dsn
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	err := run(ctx, cfg, quietLogger(), bootEnviron(cfg, fakeRuntime(fake.NewRuntime(), &built{})))
	var refused *store.LossyUpgradeError
	pending := []int{20261223231252, 20261224031636, 20261224031758, 20261225235258, 20261225235259, 20261225235300, 20261225235301,
		20261225235302, 20261225235303, 20261225235304, 20261225235305, 20261225235306, 20261225235355, 20261225235356}
	if !errors.As(err, &refused) || !slices.Equal(refused.Pending, pending) {
		t.Fatalf("the boot on a store the release before left = %v, want the refusal naming the 14 lossy versions pending %v", err, pending)
	}
	if after := wholeDatabase(t, pool); !slices.Equal(after, before) {
		added := slices.DeleteFunc(slices.Clone(after), func(item string) bool { return slices.Contains(before, item) })
		removed := slices.DeleteFunc(slices.Clone(before), func(item string) bool { return slices.Contains(after, item) })
		t.Fatalf("the refused boot changed the database: it added %q and removed %q", added, removed)
	}

	migrated := testConfig(t)
	d := startDaemon(t, migrated, fakeRuntime(fake.NewRuntime(), &built{}))
	d.stop()
}
