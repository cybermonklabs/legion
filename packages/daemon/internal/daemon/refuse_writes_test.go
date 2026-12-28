package daemon

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

func refuseWrites(t *testing.T, pool *store.Pool, table, when string) (open func()) {
	t.Helper()
	ctx := context.Background()
	gate, refuse := table+"_gate", "refuse_"+table+"_write"
	for _, statement := range []string{
		`create table ` + gate + ` (opened boolean not null)`,
		`insert into ` + gate + ` (opened) values (false)`,
		`create function ` + refuse + `() returns trigger language plpgsql as $$
			begin
				if not (select opened from ` + gate + `) then
					raise exception 'the test refuses this write of ` + table + `';
				end if;
				return new;
			end $$`,
		`create trigger ` + refuse + ` before update on ` + table + ` for each row when (` + when + `)
			execute function ` + refuse + `()`,
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatalf("make the writes of %s fail: %v", table, err)
		}
	}
	return func() {
		t.Helper()
		if _, err := pool.Exec(ctx, `update `+gate+` set opened = true`); err != nil {
			t.Fatalf("let the writes of %s through: %v", table, err)
		}
	}
}
