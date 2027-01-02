package main

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/ends"
	"github.com/sjawhar/envoy/internal/cipher/natslogin"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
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

func (c *endedRightsCopy) takeNotes(t *testing.T) []string {
	t.Helper()
	rows, err := c.ends.Pool.Query(t.Context(), `delete from nats_cut_looks returning part`)
	if err != nil {
		t.Fatal(err)
	}
	parts, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return parts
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
		if err := c.copyEnds(t.Context()); (err != nil) != step.fails {
			t.Errorf("%s the copying ends with %v, want an error: %t", step.when, err, step.fails)
		}
		if parts := c.takeNotes(t); slices.Equal(parts, []string{"copy"}) == step.fails {
			t.Errorf("%s the parts %q of the cut are told as done, want the copying: %t", step.when, parts, !step.fails)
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

// TestALookGoesOnWithoutTheNames has no server at the hub's address: a look is done once it has asked what it can.
func TestALookGoesOnWithoutTheNames(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	login, err := natslogin.Open(t.Context(), natslogin.Options{
		NATS:     config.NATSCallout{URLs: []string{"nats://127.0.0.1:1"}, ServerNames: []string{"n1"}, PathPoolSize: 1, ServiceTokenFile: writeTempFile(t, "nats-token", nil)},
		Fallback: st, Registry: metrics.New(), Log: slog.Default(),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(login.Close)
	if err := login.Database.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	c, err := openEndedRightsCopy(login, oauthstore.New(st.Pool))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.close)
	cut, err := natslogin.NewCut(natslogin.CutOptions{Login: login})
	if err != nil {
		t.Fatal(err)
	}
	c.exec(t, `alter table access_losses rename to away`)
	c.exec(t, `insert into nats_cuts (kind, record, cause) values ('path', 'stands', 'a test')`)
	if c.copyEnds(t.Context()) == nil {
		t.Error("a copying that cannot read the names ends without an error")
	}
	ctx, stop := context.WithCancel(t.Context())
	var running sync.WaitGroup
	t.Cleanup(running.Wait)
	t.Cleanup(stop)
	running.Go(func() { cut.Run(ctx) })
	running.Go(func() { c.run(ctx, login.Database.Ready()) })
	done := func(what, condition string) {
		t.Helper()
		testwait.Until(t, what, func() (done, holds bool) {
			if err := c.ends.Pool.QueryRow(t.Context(), `select exists (select from nats_cut_looks, nats_cuts where `+condition+`)`).Scan(&done); err != nil {
				t.Fatal(err)
			}
			return done, done
		})
	}
	done("a look to be done with the end that stood while the names cannot be read", `part = 'hub' and done_at > found_at`)
	if parts := c.takeNotes(t); !slices.Equal(parts, []string{"hub"}) {
		t.Errorf("while the names cannot be read the parts %q of the cut are told as done, want the look alone", parts)
	}
	c.exec(t, `alter table away rename to access_losses`)
	done("the copying to be done once the names can be read", `part = 'copy'`)
}

type countedTries struct {
	clock.Clock
	begun atomic.Int64
}

func (c *countedTries) WithTimeout(ctx context.Context, limit time.Duration) (context.Context, context.CancelFunc) {
	c.begun.Add(1)
	return c.Clock.WithTimeout(ctx, limit)
}

//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
func TestACopyingThatHangsIsGivenUpAndSaysSoOnce(t *testing.T) {
	for _, table := range []string{"access_losses", "ended_rights"} {
		t.Run(table, func(t *testing.T) {
			c, tries := newCopyForTest(t), &countedTries{Clock: clock.Real()}
			c.clock = tries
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
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			ready, ended := make(chan struct{}), make(chan struct{})
			close(ready)
			go func() {
				defer close(ended)
				c.run(ctx, ready)
			}()
			testwait.Until(t, "a third copying after two that hung", func() (int64, bool) {
				begun := tries.begun.Load()
				return begun, begun >= 3
			})
			if err := hanging.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			testwait.Until(t, "the copying to go on", func() (string, bool) {
				lines := logged.String()
				return lines, strings.Contains(lines, "are cut again")
			})
			stop()
			testwait.Receive(t, "the copying to end", ended)
			if written, want := c.takeRows(t), []string{"token one access_lost"}; !slices.Equal(written, want) {
				t.Errorf("once %s can be read the rows %q are written, want %q", table, written, want)
			}
			if failed, again := strings.Count(logged.String(), "could not be read or written down"), strings.Count(logged.String(), "are cut again"); failed != 1 || again != 1 {
				t.Errorf("the log says %d times that the names cannot be read and %d times that they can again, want one time each:\n%s", failed, again, logged.String())
			}
		})
	}
}
