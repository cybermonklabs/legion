package main

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/ends"
	"github.com/sjawhar/envoy/internal/cipher/natslogin"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func newCopyForTest(t *testing.T) *endedRightsCopy {
	t.Helper()
	st := storetest.Open(t)
	schema, err := natslogin.MigratedSchema(t.Context(), st)
	if err != nil {
		t.Fatal(err)
	}
	return &endedRightsCopy{rights: oauthstore.New(st.Pool), ends: ends.Store{Pool: st.Pool, Schema: schema}, clock: clock.Real()}
}

func (c *endedRightsCopy) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := c.ends.Pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func (c *endedRightsCopy) lose(t *testing.T, tokens ...string) {
	t.Helper()
	c.exec(t, `insert into access_losses (id, recorded_at, tokens) values (gen_random_uuid(), now(), $1)`, tokens)
}

func (c *endedRightsCopy) revoke(t *testing.T, kind, record, cause string) {
	t.Helper()
	c.exec(t, `insert into ended_rights (kind, record, cause) values ($1, $2, $3)`, kind, record, cause)
}

func (c *endedRightsCopy) unwritten(t *testing.T) (records []string) {
	t.Helper()
	losses, err := c.rights.UnwrittenEnds(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, loss := range losses {
		records = append(records, loss.Tokens...)
	}
	for _, right := range storetest.EndedRights(t, c.ends.Pool) {
		records = append(records, strings.Fields(right)[1])
	}
	slices.Sort(records)
	return records
}

func (c *endedRightsCopy) takeRows(t *testing.T) []string {
	t.Helper()
	rows, err := c.ends.Pool.Query(t.Context(), `delete from nats_cuts returning kind || ' ' || record || ' ' || cause`)
	if err != nil {
		t.Fatal(err)
	}
	written, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(written)
	return written
}

func TestACopyingWritesTheRowsOfAnEndedToken(t *testing.T) {
	t.Parallel()
	c := newCopyForTest(t)
	names := []string{"five", "four", "one", "six", "three", "two"}
	c.lose(t, "one", "two")
	c.lose(t, "three")
	c.revoke(t, "token", "four", "token_revoked")
	c.revoke(t, "credential", "five", "credential_revoked")
	c.revoke(t, "binding", "six", "binding_ended")
	ended := []string{
		"binding six binding_ended", "credential five credential_revoked", "token four token_revoked",
		"token one access_lost", "token three access_lost", "token two access_lost",
	}
	c.exec(t, `create function refuse() returns trigger language plpgsql as 'begin raise exception ''no write now''; end'`)
	for _, step := range []struct {
		when, change string
		fails        bool
		written      []string
		left         []string
	}{
		{"while no row can be written", `create trigger refuse before insert on nats_cuts for each row execute function refuse()`, true, nil, names},
		{"while the names cannot be forgotten", `drop trigger refuse on nats_cuts;
			create trigger refuse before update on access_losses for each row execute function refuse();
			create trigger refuse before delete on ended_rights for each row execute function refuse()`, true, ended, names},
		{"once both can be done", `drop trigger refuse on access_losses; drop trigger refuse on ended_rights`, false, ended, nil},
		{"after that", `select`, false, nil, nil},
	} {
		c.exec(t, step.change)
		if err := c.writeEnded(t.Context()); (err != nil) != step.fails {
			t.Errorf("%s the copying ends with %v, want an error: %t", step.when, err, step.fails)
		}
		if written := c.takeRows(t); !slices.Equal(written, step.written) {
			t.Errorf("%s the rows %q are written, want %q", step.when, written, step.written)
		}
		if left := c.unwritten(t); !slices.Equal(left, step.left) {
			t.Errorf("%s the names %q are left for the next copying, want %q", step.when, left, step.left)
		}
	}
}

func TestABacklogOfRevokedRightsHoldsUpNoEnd(t *testing.T) {
	t.Parallel()
	c := newCopyForTest(t)
	const backlog = 5 * rightsAtOnce / 2
	c.exec(t, `insert into ended_rights (kind, record, cause) select 'token', 'waits-' || place, 'token_revoked' from generate_series(1, $1) as place`, backlog)
	c.exec(t, `insert into nats_cuts (kind, record, cause) values ('pod', 'ended', 'pod_ended')`)
	c.revoke(t, "token", "newest", "token_revoked")
	copies := func(times int) {
		t.Helper()
		for range times {
			if err := c.copyEnds(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
	}
	copies(1)
	open, err := c.ends.Open(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	for _, row := range open {
		found[row.Kind+" "+row.Record] = true
	}
	for _, end := range []string{"pod ended", "token newest"} {
		if !found[end] {
			t.Errorf("behind %d revoked rights the first look finds %d ends and not %q", backlog, len(found), end)
		}
	}
	copies(2)
	var rows, rights int
	if err := c.ends.Pool.QueryRow(t.Context(), `select count(*), count(distinct record) from nats_cuts where kind = 'token' and found_at is not null`).Scan(&rows, &rights); err != nil {
		t.Fatal(err)
	}
	if left := storetest.EndedRights(t, c.ends.Pool); rows != backlog+1 || rights != rows || len(left) != 0 {
		t.Errorf("three copyings wrote %d rows of %d rights and left %d, want one row for each of %d", rows, rights, len(left), backlog+1)
	}
}

//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
func TestACopyingThatHangsLeavesTimeForTheLookAndSaysSoOnce(t *testing.T) {
	for _, table := range []string{"access_losses", "ended_rights"} {
		t.Run(table, func(t *testing.T) {
			c := newCopyForTest(t)
			var logged logtest.Buffer
			logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))
			c.lose(t, "one")
			hanging, err := c.ends.Pool.Begin(testwait.Context(t))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = hanging.Rollback(context.WithoutCancel(t.Context())) }()
			if _, err := hanging.Exec(t.Context(), `lock table `+table+` in access exclusive mode`); err != nil {
				t.Fatal(err)
			}
			inALook := func() (failed error) {
				t.Helper()
				ctx, cancel := c.clock.WithTimeout(t.Context(), natslogin.LookLate)
				defer cancel()
				failed = c.copyEnds(ctx)
				if ctx.Err() != nil {
					t.Errorf("a copying took the whole time of its look: %v", failed)
				}
				return failed
			}
			for range 2 {
				if inALook() == nil {
					t.Errorf("a copying that cannot read %s ends without an error", table)
				}
			}
			if err := hanging.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if err := inALook(); err != nil {
					t.Errorf("once %s can be read a copying ends with %v", table, err)
				}
			}
			if written, want := c.takeRows(t), []string{"token one access_lost"}; !slices.Equal(written, want) {
				t.Errorf("once %s can be read the rows %q are written, want %q", table, written, want)
			}
			if failed, again := strings.Count(logged.String(), "could not be read or written down"), strings.Count(logged.String(), "are cut again"); failed != 1 || again != 1 {
				t.Errorf("the log says %d times that the names cannot be read and %d times that they can again, want one time each:\n%s", failed, again, logged.String())
			}
		})
	}
}
