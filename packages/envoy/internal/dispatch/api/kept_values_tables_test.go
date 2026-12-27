package api

import (
	"context"
	"io/fs"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const keptValuesTablesStay = "migrations/20261227162500_kept_values_tables_stay"

type reusedConnection struct {
	rig  *ancestryRig
	conn *pgx.Conn
}

// newReusedConnection holds one connection. With madeBefore it has the tables that the release
// before the migration makes, which a commit empties, and it meets the migration afterwards, as a
// connection that is open during a rollout does.
func newReusedConnection(t *testing.T, madeBefore bool) reusedConnection {
	t.Helper()
	ctx := context.Background()
	rig := newAncestryRig(t)
	if madeBefore {
		migrateKeptValuesTables(t, rig.database, ".down.sql")
	}
	held := freshConnection(t, rig.database)
	reused := reusedConnection{rig: rig, conn: held}
	for _, login := range []string{"carol", "dave", "erin"} {
		reused.write(t, "seed "+login+"'s message", func(tx pgx.Tx) error { return rig.root(ctx, tx, login, login, "s1") })
	}
	reused.write(t, "seed a reply", func(tx pgx.Tx) error { return rig.answer(ctx, tx, "seeded", "carol") })
	if madeBefore {
		migrateKeptValuesTables(t, rig.database, ".up.sql")
	}
	var emptied bool
	if err := held.QueryRow(ctx, `select count(*) = 0 from pg_temp.user_agent_unread_parents`).Scan(&emptied); err != nil {
		t.Fatalf("read the saved old parents after a commit: %v", err)
	}
	if emptied != madeBefore {
		t.Fatalf("a commit emptied the connection's tables: %t, want %t", emptied, madeBefore)
	}
	return reused
}

// freshConnection has no table that a function of an earlier schema made on it, as every connection
// has after the down migration, which runs with every session stopped.
func freshConnection(t *testing.T, database *store.Store) *pgx.Conn {
	t.Helper()
	conn, err := pgx.ConnectConfig(context.Background(), database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("open a connection: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

func migrateKeptValuesTables(t *testing.T, database *store.Store, direction string) {
	t.Helper()
	text, err := fs.ReadFile(store.Migrations(), keptValuesTablesStay+direction)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(context.Background(), string(text)); err != nil {
		t.Fatalf("run %s%s: %v", keptValuesTablesStay, direction, err)
	}
}

func (c reusedConnection) write(t *testing.T, what string, change func(tx pgx.Tx) error) {
	t.Helper()
	if err := pgx.BeginFunc(context.Background(), c.conn, change); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

func TestAReusedConnectionStartsEachTransactionWithoutTheLastOnesDebt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, form := range []struct {
		name       string
		madeBefore bool
	}{{"tables that stay", false}, {"tables the commit empties", true}} {
		for _, row := range []struct {
			name          string
			first, second func(rig *ancestryRig, tx pgx.Tx) error
			rollBackFirst bool
			saved         []string
		}{
			{
				name:   "a reply created, then deleted",
				first:  func(rig *ancestryRig, tx pgx.Tx) error { return rig.answer(ctx, tx, "reply", "carol") },
				second: func(rig *ancestryRig, tx pgx.Tx) error { return rig.exec(ctx, tx, ancestryDelete, "reply") },
				saved:  []string{"reply", "carol"},
			},
			{
				name:   "a reply created, then moved",
				first:  func(rig *ancestryRig, tx pgx.Tx) error { return rig.answer(ctx, tx, "reply", "carol") },
				second: func(rig *ancestryRig, tx pgx.Tx) error { return rig.exec(ctx, tx, ancestryReparent, "reply", "dave") },
				saved:  []string{"reply", "carol"},
			},
			{
				name:   "a reply moved, then moved again",
				first:  func(rig *ancestryRig, tx pgx.Tx) error { return rig.exec(ctx, tx, ancestryReparent, "seeded", "dave") },
				second: func(rig *ancestryRig, tx pgx.Tx) error { return rig.exec(ctx, tx, ancestryReparent, "seeded", "erin") },
				saved:  []string{"seeded", "dave"},
			},
			{
				name:          "a move rolled back, then another move",
				first:         func(rig *ancestryRig, tx pgx.Tx) error { return rig.exec(ctx, tx, ancestryReparent, "seeded", "dave") },
				rollBackFirst: true,
				second:        func(rig *ancestryRig, tx pgx.Tx) error { return rig.exec(ctx, tx, ancestryReparent, "seeded", "erin") },
				saved:         []string{"seeded", "carol"},
			},
		} {
			t.Run(form.name+"/"+row.name, func(t *testing.T) {
				t.Parallel()
				reused := newReusedConnection(t, form.madeBefore)
				first, err := reused.conn.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if err := row.first(reused.rig, first); err != nil {
					t.Fatal(err)
				}
				if row.rollBackFirst {
					err = first.Rollback(ctx)
				} else {
					err = first.Commit(ctx)
				}
				if err != nil {
					t.Fatalf("end the first transaction: %v", err)
				}
				reused.write(t, "the second transaction", func(tx pgx.Tx) error {
					if err := row.second(reused.rig, tx); err != nil {
						return err
					}
					want := []string{reused.rig.id(row.saved[0]) + " " + reused.rig.id(row.saved[1]) + " f"}
					if got := readUnreadDebt(t, tx).parents; !slices.Equal(got, want) {
						t.Errorf("the second transaction saves the old parents %q, want its own alone, %q", got, want)
					}
					return nil
				})
				requireUnreadKept(t, reused.rig.database, row.name)
			})
		}
	}
}

func TestAConnectionsKeptValueTablesStopGrowing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	reused := newReusedConnection(t, false)
	size := func() int {
		t.Helper()
		var bytes int
		if err := reused.conn.QueryRow(ctx, `
			select sum(pg_total_relation_size(c.oid))::int from pg_class c
			 where c.relnamespace = pg_my_temp_schema() and c.relkind = 'r'`).Scan(&bytes); err != nil {
			t.Fatalf("read the size of the connection's tables: %v", err)
		}
		return bytes
	}
	const bound = 1 << 20
	for round := range 2 {
		reused.write(t, "a write that owes 30,000 rows", func(tx pgx.Tx) error {
			if err := reused.rig.answer(ctx, tx, "grown", "carol"); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `
				insert into pg_temp.user_agent_unread_parents (node, parent, inserted)
				select gen_random_uuid(), null, true from generate_series(1, 30000)`)
			return err
		})
		if grown := size(); grown <= bound {
			t.Fatalf("round %d: the large write left %d bytes, want more than %d, or nothing has to shrink", round, grown, bound)
		}
		reused.write(t, "the next write", func(tx pgx.Tx) error { return reused.rig.exec(ctx, tx, ancestryDelete, "grown") })
		if left := size(); left > bound {
			t.Errorf("round %d: the write after the large one left %d bytes in the connection's tables, want at most %d", round, left, bound)
		}
	}
	requireUnreadKept(t, reused.rig.database, "writes beside grown tables")
}

type settledComments struct {
	database *store.Store
	issue    string
	kept     []string
}

func newSettledComments(t *testing.T) *settledComments {
	t.Helper()
	handler, database := newTestHandlerWithStore(t)
	return &settledComments{database: database, issue: createInteractionIssue(t, handler, "KEEPTAB", "Comments on one connection", "A spec.").Key}
}

func (c *settledComments) insert(t *testing.T, tx pgx.Tx) string {
	t.Helper()
	id := uuid.NewString()
	execNamed(t, tx, "insert a comment", `insert into comments (id, issue_key, author, body) values ($1, $2, '{"kind":"user","id":"alice"}', 'A comment.')`, id, c.issue)
	return id
}

func (c *settledComments) require(t *testing.T, what string) {
	t.Helper()
	requireCommentHydrationRowsMatchWalk(t, c.database.Pool, true)
	slices.Sort(c.kept)
	for _, table := range []string{"comment_scope_facts", "comment_list_marks"} {
		var held []string
		if err := c.database.Pool.QueryRow(context.Background(), `
			select coalesce(array_agg(k.comment_id::text order by k.comment_id::text), '{}') from `+table+` k`).Scan(&held); err != nil {
			t.Fatalf("after %s, read %s: %v", what, table, err)
		}
		if !slices.Equal(held, c.kept) {
			t.Errorf("after %s, %s names the comments %q, want every committed one, %q", what, table, held, c.kept)
		}
	}
}

// A transaction that is open while the migration commits runs the functions before it and then the
// ones it makes, over tables whose rows are all its own.
func TestATransactionOpenWhileTheKeptValuesMigrationCommitsKeepsItsDebt(t *testing.T) {
	t.Parallel()
	for _, settlesFirst := range []bool{false, true} {
		t.Run(map[bool]string{false: "owing", true: "settled once"}[settlesFirst], func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			comments := newSettledComments(t)
			migrateKeptValuesTables(t, comments.database, ".down.sql")
			tx, err := freshConnection(t, comments.database).Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			comments.kept = append(comments.kept, comments.insert(t, tx))
			execNamed(t, tx, "save an old parent", `insert into pg_temp.user_agent_unread_parents (node, parent, inserted) values ($1, null, true)`, comments.kept[0])
			if settlesFirst {
				execNamed(t, tx, "settle once", `set constraints all immediate`)
				execNamed(t, tx, "settle the rest at the commit", `set constraints all deferred`)
			}
			migrateKeptValuesTables(t, comments.database, ".up.sql")
			comments.kept = append(comments.kept, comments.insert(t, tx))
			if got, want := readUnreadDebt(t, tx).parents, []string{comments.kept[0] + "  t"}; !slices.Equal(got, want) {
				t.Errorf("after the migration the transaction holds the old parents %q, want the one it saved before, %q", got, want)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatalf("commit across the migration: %v", err)
			}
			comments.require(t, "a transaction open across the migration")
		})
	}
}

func TestTheKeptValueTablesRollBackWithTheSavepointThatReadiedThem(t *testing.T) {
	t.Parallel()
	const save, back, use = "save", "back", "use"
	for _, row := range []struct {
		name  string
		grown bool
		steps []string
	}{
		{name: "the first use rolled back, then used again", steps: []string{save, use, back, use}},
		{name: "used, used under a savepoint, rolled back, used again", steps: []string{use, save, use, back, use}},
		{name: "truncated under a savepoint, rolled back, used again", grown: true, steps: []string{save, use, back, use}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			comments := newSettledComments(t)
			held, err := comments.database.Pool.Acquire(ctx)
			if err != nil {
				t.Fatalf("hold one connection: %v", err)
			}
			t.Cleanup(held.Release)
			if row.grown {
				if err := pgx.BeginFunc(ctx, held, func(tx pgx.Tx) error {
					comments.kept = append(comments.kept, comments.insert(t, tx))
					_, err := tx.Exec(ctx, `
						insert into pg_temp.user_agent_unread_parents (node, parent, inserted)
						select gen_random_uuid(), null, true from generate_series(1, 30000)`)
					return err
				}); err != nil {
					t.Fatalf("grow the connection's tables: %v", err)
				}
			}
			if err := pgx.BeginFunc(ctx, held, func(tx pgx.Tx) error {
				var under []string
				saved := false
				for _, step := range row.steps {
					switch step {
					case save:
						execNamed(t, tx, "save", `savepoint readied`)
						saved = true
					case back:
						execNamed(t, tx, "roll back", `rollback to savepoint readied`)
						saved, under = false, nil
					case use:
						id := comments.insert(t, tx)
						if saved {
							under = append(under, id)
						} else {
							comments.kept = append(comments.kept, id)
						}
					}
				}
				comments.kept = append(comments.kept, under...)
				return nil
			}); err != nil {
				t.Fatalf("commit after the rollback to the savepoint: %v", err)
			}
			var saved int
			if err := held.QueryRow(ctx, `select count(*) from pg_temp.user_agent_unread_parents`).Scan(&saved); err != nil {
				t.Fatalf("count the saved old parents: %v", err)
			}
			if saved != 0 {
				t.Errorf("the connection holds %d old parents of an earlier transaction, want none", saved)
			}
			comments.require(t, row.name)
		})
	}
}

// The readers of events wait for the oldest transaction id. A writer that held one while it waits
// for its owner's lock would hold them back for as long as the writers in front of it take.
func TestAWriteWaitsForItsOwnersLockWithNoTransactionID(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	comments := newSettledComments(t)
	rig := &ancestryRig{database: comments.database, at: databaseNow(t, comments.database.Pool), ids: map[string]string{}}
	owner := store.IssueOwner(comments.issue)
	config := rig.database.Pool.Config()
	config.MaxConns = 1
	single, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	pool := store.NewPool(single)
	t.Cleanup(pool.Close)
	for _, step := range []struct {
		after string
		write func(tx pgx.Tx) error
	}{
		{"on a new connection", func(tx pgx.Tx) error { comments.insert(t, tx); return nil }},
		{"after a comment write", func(tx pgx.Tx) error { return rig.root(ctx, tx, "root", "carol", "s1") }},
		{"after a message write", func(tx pgx.Tx) error { return rig.answer(ctx, tx, "reply", "root") }},
		{"after a reply", func(pgx.Tx) error { return nil }},
	} {
		holder, err := rig.database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.LockOwner(ctx, holder, owner); err != nil {
			t.Fatal(err)
		}
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = holder.Rollback(context.Background())
			_ = tx.Rollback(context.Background())
		})
		pid := tx.Conn().PgConn().PID()
		locked := make(chan error, 1)
		go func() { locked <- store.LockOwner(ctx, tx, owner) }()
		if err, early := storetest.WaitForQueuedBehind(t, holder, pid, locked); early {
			t.Fatalf("the writer %s took the held lock: %v", step.after, err)
		}
		var holdsID bool
		if err := holder.QueryRow(ctx, `select backend_xid is not null from pg_stat_activity where pid = $1`, pid).Scan(&holdsID); err != nil {
			t.Fatal(err)
		}
		if holdsID {
			t.Errorf("the writer %s waits for its owner's lock with a transaction id", step.after)
		}
		if err := holder.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		if err := testwait.Receive(t, "the owner's lock", locked); err != nil {
			t.Fatal(err)
		}
		if err := step.write(tx); err != nil {
			t.Fatalf("write %s: %v", step.after, err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
}

// The warm-up runs before a connection's first write, beside every other writer. A row that it kept
// would be an agent that does not exist, and a lock could close a cycle with a truncate.
func TestWarmingAConnectionLeavesNoLockAndNoRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newAncestryRig(t)
	tx, err := freshConnection(t, rig.database).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `select kept_values_begin(), kept_values_warm()`); err != nil {
		t.Fatal(err)
	}
	var locks []string
	var debts, activity int
	if err := tx.QueryRow(ctx, `
		select (select coalesce(array_agg(coalesce(c.relname || ' ', '') || l.locktype || ' ' || l.mode), '{}')
				from pg_locks l left join pg_class c on c.oid = l.relation
				where l.pid = pg_backend_pid()
					and (l.locktype in ('advisory', 'tuple')
						or l.locktype = 'relation' and l.mode <> 'AccessShareLock' and c.relpersistence <> 't')),
			(select count(*) from pg_temp.comment_hydration_changed) + (select count(*) from pg_temp.comment_hydration_marks)
				+ (select count(*) from pg_temp.comment_hydration_affected) + (select count(*) from pg_temp.comment_hydration_identities),
			(select count(*) from agent_activity)`).Scan(&locks, &debts, &activity); err != nil {
		t.Fatal(err)
	}
	if len(locks) != 0 || debts != 0 || activity != 0 {
		t.Errorf("the warm connection holds the locks %q, %d debts and %d activity rows, want none", locks, debts, activity)
	}
}
