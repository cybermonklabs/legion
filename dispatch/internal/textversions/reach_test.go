package textversions

import (
	"context"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/dispatch/internal/events"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/dispatch/internal/textversions/textversionstest"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

const reachMargin = 50 * time.Millisecond

func TestTheReachStaysBeforeAnOpenTransactionThatWroteAnEvent(t *testing.T) {
	t.Parallel()
	database, broker, fill := reachFixture(t)
	ctx := t.Context()
	a, aStart := textversionstest.BeginTransaction(t, database)
	defer func() { _ = a.Rollback(context.Background()) }()
	begun := beginComment(t, database)
	pastTheMargin(t, database, begun.startedAt)
	aEvent := appendCommentEvent(t, a, broker, "comment.created", uuid.NewString(), "The audit starts on Tuesday.", aStart)
	b := begun.commit(t, broker, otherIssue)
	if _, err := fill.Pass(ctx); err != nil {
		t.Fatalf("a pass of the fill while A is open: %v", err)
	}
	if rows := textversionstest.RowsOf(t, database, aEvent, b.id); rows != 0 {
		t.Fatalf("the fill wrote %d rows of events the horizon had not passed", rows)
	}
	requireReachBefore(t, database, aStart, "while A, which wrote an event, is open")
	if err := a.Commit(ctx); err != nil {
		t.Fatalf("commit A: %v", err)
	}
	requireReachBefore(t, database, aStart, "once A committed, before the fill wrote its event")
	if err := fill.toHorizon(ctx); err != nil {
		t.Fatalf("the fill: %v", err)
	}
	textversionstest.RequireRowsOf(t, database, textversionstest.OneEach(aEvent, b.id))
	awaitReachPast(t, database, aStart, b.startedAt)
}

func TestTheReachStaysBeforeAnOpenTransactionThatHasWrittenNothing(t *testing.T) {
	t.Parallel()
	database, broker, fill := reachFixture(t)
	ctx := t.Context()
	a, aStart := textversionstest.BeginTransaction(t, database)
	defer func() { _ = a.Rollback(context.Background()) }()
	begun := beginComment(t, database)
	pastTheMargin(t, database, begun.startedAt)
	b := begun.commit(t, broker, otherIssue)
	if err := fill.toHorizon(ctx); err != nil {
		t.Fatalf("the fill while A is open: %v", err)
	}
	textversionstest.RequireRowsOf(t, database, textversionstest.OneEach(b.id))
	requireReachBefore(t, database, aStart, "while A, which has written nothing, is open")
	aEvent := appendCommentEvent(t, a, broker, "comment.created", uuid.NewString(), "The audit starts on Tuesday.", aStart)
	if err := a.Commit(ctx); err != nil {
		t.Fatalf("commit A: %v", err)
	}
	requireReachBefore(t, database, aStart, "once A wrote an event and committed, before the fill wrote it")
	if err := fill.toHorizon(ctx); err != nil {
		t.Fatalf("the fill: %v", err)
	}
	textversionstest.RequireRowsOf(t, database, textversionstest.OneEach(aEvent, b.id))
	awaitReachPast(t, database, aStart, b.startedAt)
}

func TestTheReachStaysBeforeACommittedEventTheFillHasNotWritten(t *testing.T) {
	t.Parallel()
	database, broker, fill := reachFixture(t)
	ctx := t.Context()
	a, aStart := textversionstest.BeginTransaction(t, database)
	defer func() { _ = a.Rollback(context.Background()) }()
	begun := beginComment(t, database)
	pastTheMargin(t, database, begun.startedAt)
	b := begun.commit(t, broker, otherIssue)
	safe, err := fill.horizon.Await(ctx)
	if err != nil {
		t.Fatalf("await the horizon: %v", err)
	}
	if safe != b.id {
		t.Fatalf("the horizon is %d; want B's event %d, the newest", safe, b.id)
	}
	_, log := fill.horizon.ProvenLog()
	aEvent := appendCommentEvent(t, a, broker, "comment.created", uuid.NewString(), "The audit starts on Tuesday.", aStart)
	if err := a.Commit(ctx); err != nil {
		t.Fatalf("commit A: %v", err)
	}
	if aEvent <= b.id {
		t.Fatalf("A's event %d does not come after B's %d", aEvent, b.id)
	}
	if _, err := fill.batch(ctx, safe, log); err != nil {
		t.Fatalf("a batch up to the horizon read before A committed: %v", err)
	}
	textversionstest.RequireRowsOf(t, database, textversionstest.OneEach(b.id))
	if rows := textversionstest.RowsOf(t, database, aEvent); rows != 0 {
		t.Fatalf("the batch up to event %d wrote %d rows of A's event %d", safe, rows, aEvent)
	}
	requireReachBefore(t, database, aStart, "after A committed an event the fill has not written")
	if err := fill.toHorizon(ctx); err != nil {
		t.Fatalf("the fill: %v", err)
	}
	textversionstest.RequireRowsOf(t, database, textversionstest.OneEach(aEvent, b.id))
	awaitReachPast(t, database, aStart, b.startedAt)
}

func TestTheReachStaysBeforeANoInheritMembersOpenTransaction(t *testing.T) {
	t.Parallel()
	database, broker, fill := reachFixture(t)
	ctx := t.Context()
	group := createRole(t, database, "writers", "nologin")
	login, password := createLoginRole(t, database, "member", "noinherit")
	for _, statement := range []string{
		`grant insert on events to ` + group,
		`grant ` + group + ` to ` + login,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	var inherits, inserts bool
	if err := database.Pool.QueryRow(ctx, `
		select r.rolinherit, has_table_privilege(r.oid, 'public.events', 'INSERT') from pg_roles r where r.rolname = $1
	`, login).Scan(&inherits, &inserts); err != nil {
		t.Fatalf("read the login's role: %v", err)
	}
	if inherits || inserts {
		t.Fatalf("the login inherits: %t, may insert into events itself: %t; want neither", inherits, inserts)
	}
	member := storeAs(t, database, login, password)
	held, heldStart := textversionstest.BeginTransaction(t, member)
	defer func() { _ = held.Rollback(context.Background()) }()
	begun := beginComment(t, database)
	pastTheMargin(t, database, begun.startedAt)
	b := begun.commit(t, broker, otherIssue)
	if err := fill.toHorizon(ctx); err != nil {
		t.Fatalf("the fill while the member's transaction is open: %v", err)
	}
	textversionstest.RequireRowsOf(t, database, textversionstest.OneEach(b.id))
	requireReachBefore(t, database, heldStart, "while a NOINHERIT member of a role with insert on events holds a transaction open")
	if err := held.Rollback(ctx); err != nil {
		t.Fatalf("end the member's transaction: %v", err)
	}
	awaitReachPast(t, database, heldStart, b.startedAt)
}

func TestTheReachHoldsForATransactionWhoseStartItCannotRead(t *testing.T) {
	t.Parallel()
	f := newHiddenWriter(t)
	ctx := t.Context()
	held, heldStart := textversionstest.BeginTransaction(t, f.asWriter)
	defer func() { _ = held.Rollback(context.Background()) }()
	f.requireHidden(t)
	first := reachAs(t, f.asReader)
	pastTheMargin(t, f.database, heldStart)
	second := reachAs(t, f.asReader)
	if !first.Equal(f.stored) || !second.Equal(f.stored) {
		t.Fatalf("while the writer's transaction is open the reader reads the reach %s, then %s; want the stored %s both times",
			first, second, f.stored)
	}
	if err := held.Rollback(ctx); err != nil {
		t.Fatalf("end the writer's transaction: %v", err)
	}

	f.exec(t, `revoke insert on events from `+f.writer)
	idle, idleStart := textversionstest.BeginTransaction(t, f.asWriter)
	defer func() { _ = idle.Rollback(context.Background()) }()
	pastTheMargin(t, f.database, idleStart)
	if third := reachAs(t, f.asReader); !third.After(second) {
		t.Fatalf("while a role that may not insert into events holds a transaction open the reader reads the reach %s; want it past %s",
			third, second)
	}
}

func TestTheReachStaysBeforeATransactionThatWasJustBeginningAtTheFirstLook(t *testing.T) {
	t.Parallel()
	database, _, _ := reachFixture(t)
	ctx := t.Context()
	held, heldStart := textversionstest.BeginTransaction(t, database)
	defer func() { _ = held.Rollback(context.Background()) }()
	var pid int32
	if err := held.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatalf("read the open transaction's process: %v", err)
	}
	pastTheMargin(t, database, heldStart)
	if _, err := database.Pool.Exec(ctx, fmt.Sprintf(`
		create schema looks;
		create table looks.beginning as select %d as pid;
		create view looks.pg_stat_activity as
			select a.pid, a.datname, a.usesysid, a.application_name, a.backend_type,
			       case when b.pid is null then a.state else 'active' end as state,
			       case when b.pid is null then a.xact_start end as xact_start
			  from pg_catalog.pg_stat_activity a left join looks.beginning b on b.pid = a.pid
	`, pid)); err != nil {
		t.Fatalf("show the open transaction as one that is just beginning: %v", err)
	}
	looks := storetest.NewCommitBetweenReads("pg_stat_activity")
	reader := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["search_path"] = "looks, pg_catalog, public"
		config.ConnConfig.Tracer = looks
	})
	reader.TextVersionsReachMargin = reachMargin
	stored := readCursorRow(t, database).reach
	if reach := reachAs(t, reader); !reach.Equal(*stored) {
		t.Fatalf("while every look shows a transaction with no start the reach read is %s; want the stored %s", reach, stored)
	}
	looks.Arm(func() {
		if _, err := database.Pool.Exec(ctx, `delete from looks.beginning`); err != nil {
			t.Errorf("show the transaction's start after the first look: %v", err)
		}
	})
	reach := reachAs(t, reader)
	if want := heldStart.Add(-time.Microsecond); !looks.Fired() || !reach.Equal(want) {
		t.Fatalf("with a transaction that shows its start %s from the second look on (looked: %t) the reach read is %s; want %s, just before it, and not the stored %s",
			heldStart, looks.Fired(), reach, want, stored)
	}
}

func TestTheReachPassesASessionWhoseHiddenTransactionIsAnotherOneAtTheNextLook(t *testing.T) {
	t.Parallel()
	f := newHiddenWriter(t)
	ctx := t.Context()
	f.exec(t, `grant insert on events to `+f.reader)
	shown, shownStart := textversionstest.BeginTransaction(t, f.asReader)
	defer func() { _ = shown.Rollback(context.Background()) }()
	ending, _ := textversionstest.BeginTransaction(t, f.asWriter)
	defer func() { _ = ending.Rollback(context.Background()) }()
	f.requireHidden(t)
	pastTheMargin(t, f.database, shownStart)
	var nextStart time.Time
	f.looks.Arm(func() {
		for _, tx := range []pgx.Tx{shown, ending} {
			if err := tx.Rollback(ctx); err != nil {
				t.Errorf("end a transaction between two looks: %v", err)
			}
		}
		var next pgx.Tx
		next, nextStart = textversionstest.BeginTransaction(t, f.asWriter)
		t.Cleanup(func() { _ = next.Rollback(context.Background()) })
	})
	reach := reachAs(t, f.asReader)
	if !f.looks.Fired() {
		t.Fatal("the read of the reach never looked at the open transactions")
	}
	if !reach.After(shownStart) || !reach.Before(nextStart) {
		t.Fatalf("the transactions of the first look ended and the writer began another one at %s, and the reader reads the reach %s; want one before that and after %s, where a transaction began that only the first look saw (stored: %s)",
			nextStart, reach, shownStart, f.stored)
	}
}

type hiddenWriter struct {
	database, asWriter, asReader *store.Store
	writer, reader               string
	looks                        *storetest.CommitBetweenReads
	stored                       time.Time
}

func newHiddenWriter(t *testing.T) hiddenWriter {
	t.Helper()
	database, _, _ := reachFixture(t)
	f := hiddenWriter{database: database, looks: storetest.NewCommitBetweenReads("pg_stat_activity")}
	var writerPassword, readerPassword string
	f.writer, writerPassword = createLoginRole(t, database, "writer", "")
	f.reader, readerPassword = createLoginRole(t, database, "reader", "")
	f.exec(t, `grant insert on events to `+f.writer)
	f.exec(t, `grant select on events, search_text_versions_fill to `+f.reader)
	var readsStats, readsWriter bool
	if err := database.Pool.QueryRow(t.Context(), `
		select pg_has_role($1, 'pg_read_all_stats', 'USAGE'), pg_has_role($1, $2, 'USAGE')
	`, f.reader, f.writer).Scan(&readsStats, &readsWriter); err != nil {
		t.Fatalf("read the reader's roles: %v", err)
	}
	if readsStats || readsWriter {
		t.Fatalf("the reader has pg_read_all_stats: %t, has the writer's privileges: %t; want neither", readsStats, readsWriter)
	}
	f.asWriter = storeAs(t, database, f.writer, writerPassword)
	f.asReader = storetest.TracedStore(t, storeAs(t, database, f.reader, readerPassword), f.looks)
	f.asReader.TextVersionsReachMargin = reachMargin
	stored := readCursorRow(t, database).reach
	if stored == nil {
		t.Fatal("the caught-up fill stored no reach")
	}
	f.stored = *stored
	return f
}

func (f hiddenWriter) exec(t *testing.T, statement string) {
	t.Helper()
	if _, err := f.database.Pool.Exec(t.Context(), statement); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

func (f hiddenWriter) requireHidden(t *testing.T) {
	t.Helper()
	var start *time.Time
	if err := f.asReader.Pool.QueryRow(t.Context(), `
		select a.xact_start from pg_stat_activity a join pg_roles r on r.oid = a.usesysid
		 where r.rolname = $1 and a.datname = current_database()
	`, f.writer).Scan(&start); err != nil {
		t.Fatalf("read the writer's backend as the reader: %v", err)
	}
	if start != nil {
		t.Fatalf("the reader reads the writer's transaction start %s; want it hidden", start)
	}
}

func reachFixture(t *testing.T) (*store.Store, *events.Broker, *filler) {
	t.Helper()
	database := storetest.Open(t)
	database.TextVersionsReachMargin = reachMargin
	textversionstest.SeedIssue(t, database)
	seedOtherIssue(t, database)
	broker := events.NewBroker()
	fill := testFiller(database, events.NewHorizon(database.Pool), io.Discard)
	committed := commitComment(t, database, broker, textversionstest.Issue)
	if err := fill.toHorizon(t.Context()); err != nil {
		t.Fatalf("catch the fill up: %v", err)
	}
	pastTheMargin(t, database, committed.startedAt)
	_, log := fill.horizon.ProvenLog()
	if _, err := fill.batch(t.Context(), committed.id, log); err != nil {
		t.Fatalf("a batch of the caught-up fill: %v", err)
	}
	stored := readCursorRow(t, database).reach
	if stored == nil || !stored.After(committed.startedAt) {
		t.Fatalf("past %v after the start %s of the fixture's event, a batch of the fill stored the reach %v; want one after that start, as the fill's margin of %v gives",
			reachMargin*11/10, committed.startedAt, stored, reachMargin)
	}
	if read := reachAs(t, database); !read.After(*stored) {
		t.Fatalf("after the batch stored the reach %s, a read of the reach answers %s; want one after it, which the read computes with the store's margin of %v",
			stored, read, reachMargin)
	}
	return database, broker, fill
}

type openComment struct {
	tx        pgx.Tx
	startedAt time.Time
}

func beginComment(t *testing.T, database *store.Store) openComment {
	t.Helper()
	tx, startedAt := textversionstest.BeginTransaction(t, database)
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return openComment{tx: tx, startedAt: startedAt}
}

func (c openComment) commit(t *testing.T, broker *events.Broker, issue string) committedEvent {
	t.Helper()
	id := appendComment(t, c.tx, broker, issue, c.startedAt)
	if err := c.tx.Commit(t.Context()); err != nil {
		t.Fatalf("commit the comment.created of %s: %v", issue, err)
	}
	return committedEvent{id: id, startedAt: c.startedAt}
}

func pastTheMargin(t *testing.T, database *store.Store, start time.Time) {
	t.Helper()
	past := start.Add(reachMargin * 11 / 10)
	testwait.Until(t, fmt.Sprintf("the database's clock to pass %s, 1.1 × the reach's margin after %s",
		past.Format(time.RFC3339Nano), start.Format(time.RFC3339Nano)), func() (time.Time, bool) {
		var now time.Time
		if err := database.Pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&now); err != nil {
			t.Fatalf("read the database's clock: %v", err)
		}
		return now, now.After(past)
	})
}

func requireReachBefore(t *testing.T, database *store.Store, at time.Time, when string) {
	t.Helper()
	stored := readCursorRow(t, database).reach
	if stored != nil && !stored.Before(at) {
		t.Fatalf("%s the fill stored the reach %s, not before %s", when, stored, at)
	}
	reach, reached, err := database.TextVersionsReach(t.Context())
	if err != nil {
		t.Fatalf("%s read the reach: %v", when, err)
	}
	if !reached || !reach.Before(at) {
		t.Fatalf("%s the reach read is %s (reached: %t); want one before %s", when, reach, reached, at)
	}
}

func awaitReachPast(t *testing.T, database *store.Store, times ...time.Time) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the reach to pass %v", times), func() (string, bool) {
		reach, reached, err := database.TextVersionsReach(t.Context())
		if err != nil {
			t.Fatalf("read the reach: %v", err)
		}
		past := reached
		for _, at := range times {
			past = past && reach.After(at)
		}
		return fmt.Sprintf("%s (reached: %t)", reach, reached), past
	})
}

func reachAs(t *testing.T, database *store.Store) time.Time {
	t.Helper()
	reach, reached, err := database.TextVersionsReach(t.Context())
	if err != nil || !reached {
		t.Fatalf("read the reach: %s, reached: %t, %v", reach, reached, err)
	}
	return reach
}

func createRole(t *testing.T, database *store.Store, kind, options string) string {
	t.Helper()
	name := "keyword_fill_" + kind + "_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	if _, err := database.Pool.Exec(t.Context(), "create role "+name+" "+options); err != nil {
		t.Fatalf("create role %s: the database refused it (%v); this test needs a role that may create roles (CREATEROLE) or a superuser", name, err)
	}
	t.Cleanup(func() {
		ctx := context.Background()
		for _, statement := range []string{
			`revoke all on all tables in schema public from ` + name,
			`drop role ` + name,
		} {
			if _, err := database.Pool.Exec(ctx, statement); err != nil {
				t.Errorf("%s: %v", statement, err)
			}
		}
	})
	return name
}

func createLoginRole(t *testing.T, database *store.Store, kind, options string) (string, string) {
	t.Helper()
	password := strings.ReplaceAll(uuid.NewString(), "-", "")
	return createRole(t, database, kind, "login password '"+password+"' "+options), password
}

func storeAs(t *testing.T, database *store.Store, role, password string) *store.Store {
	t.Helper()
	reopened := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.User, config.ConnConfig.Password = role, password
		config.MinConns, config.MinIdleConns = 0, 0
	})
	reopened.TextVersionsReachMargin = database.TextVersionsReachMargin
	return reopened
}
