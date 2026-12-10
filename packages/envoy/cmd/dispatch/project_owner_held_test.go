package main

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// heldSessionsStatement is the session-level statement `envoy-dispatch project-owner` waits on,
// outside its transaction, for the sessions of the person it takes a project from (the
// store.SessionOwnerLock of that login). The tests write it out rather than reading the store's
// key, so each runs as it stands against a build that waits for that lock inside the transaction.
const heldSessionsStatement = `select pg_advisory_lock(hashtext('dispatch-session-owner'), hashtext($1::text))`

// heldOlgasSessions is olga@example.com's sessions' lock as another session's transaction holds it:
// a tie of one of her sessions (access.TieSession), or another change that takes a project from
// her.
var heldOlgasSessions = storetest.HeldWaitLock{
	Take: func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtext('dispatch-session-owner'), hashtext($1::text))`, "olga@example.com")
		return err
	},
	Statement: heldSessionsStatement,
}

// commandAnswer is what one run of a subcommand answered: its exit code and what it wrote.
type commandAnswer struct {
	code int
	out  string
}

// projectTakenFromOlga seeds the private project WID, which olga@example.com owns and one of her
// sessions reached, and full member carol@example.com, and answers a run of
// `envoy-dispatch project-owner WID carol@example.com` on it under ctx: the transfer takes WID from
// olga, who then no longer sees it, so the command takes her sessions' lock and records WID as a
// project her session reached.
func projectTakenFromOlga(t *testing.T) (*store.Store, func(ctx context.Context) commandAnswer) {
	t.Helper()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(context.Background(), `
		insert into people (email, member_kind) values ('olga@example.com', 'full'), ('carol@example.com', 'full');
		insert into projects (key, name, default_assignee, visibility) values ('WID', 'Widgets', 'olga@example.com', 'private');
		insert into session_owners (session_id, login) values ('ses_olga', 'olga@example.com');
	`); err != nil {
		t.Fatalf("seed people, a project and a session: %v", err)
	}
	env := envGetter(map[string]string{"DATABASE_URL": database.Pool.Config().ConnString()})
	return database, func(ctx context.Context) commandAnswer {
		var stdout, stderr bytes.Buffer
		code := runSubcommand(ctx, []string{"project-owner", "WID", "carol@example.com"}, env, &stdout, &stderr)
		return commandAnswer{code, stdout.String() + stderr.String()}
	}
}

// requireTransferred fails the test unless the run exited 0, carol owns WID, and olga's session
// keeps WID as a project it reached.
func requireTransferred(t *testing.T, database *store.Store, got commandAnswer) {
	t.Helper()
	if got.code != 0 {
		t.Fatalf("project-owner WID carol: exit %d, want 0:\n%s", got.code, got.out)
	}
	var owner string
	var reached int
	if err := database.Pool.QueryRow(context.Background(), `
		select (select owner from projects where key = 'WID'),
		       (select count(*) from session_reached_projects where session_id = 'ses_olga' and project_key = 'WID')
	`).Scan(&owner, &reached); err != nil {
		t.Fatalf("read WID's owner and olga's session's reach: %v", err)
	}
	if owner != "carol@example.com" || reached != 1 {
		t.Fatalf("after the command WID is owned by %q and olga's session reached it %d times, want carol and once", owner, reached)
	}
}

// TestProjectOwnerWaitsForTheSessionsItTakesTheProjectFromOutsideItsTransaction runs
// `envoy-dispatch project-owner` while another session holds the sessions' lock of the person it
// takes the project from for storetest.HeldWaitSpan. Its transaction finds that lock held without
// waiting, rolls back, and waits for it with no transaction open: every sample of the waiting
// backend shows no transaction older than storetest.HeldWaitTransactionBound and a wait on the
// session-level lock alone. Once the holder ends, the command runs its transaction again and
// commits the transfer and the session's reach.
func TestProjectOwnerWaitsForTheSessionsItTakesTheProjectFromOutsideItsTransaction(t *testing.T) {
	// Not parallel: it installs pmdoc's process-wide block schema (the command's openMigrated), and
	// checks the 2.25 s HeldWaitTransactionBound over a 5.5 s hold, a wall-clock bound.
	database, run := projectTakenFromOlga(t)
	got, samples := storetest.HoldPastTries(t, database, 0, heldOlgasSessions.Writing("session_reached_projects"), func() commandAnswer {
		return run(context.Background())
	})
	samples.RequireOutside(t, heldSessionsStatement)
	requireTransferred(t, database, got)
}

// TestProjectOwnerThatWaitedForTheSessionsWritesInAnotherTransaction runs `envoy-dispatch
// project-owner` while another session holds the sessions' lock of the person it takes the project
// from, and releases it the moment a sample of pg_locks sees the command wait
// (storetest.ContendedWrite): the command commits, and its wait and its write of
// session_reached_projects, which follows that lock, ran in different virtualtransactions.
func TestProjectOwnerThatWaitedForTheSessionsWritesInAnotherTransaction(t *testing.T) {
	// Not parallel: it installs pmdoc's process-wide block schema (the command's openMigrated), and
	// reads pg_locks every 20 ms through a wait and a write it holds back.
	database, run := projectTakenFromOlga(t)
	got, witnessed := storetest.ContendedWrite(t, database, heldOlgasSessions.Writing("session_reached_projects"), func() commandAnswer {
		return run(context.Background())
	})
	witnessed.RequireSeparate(t)
	requireTransferred(t, database, got)
}

// heldWidgets is WID's owner lock as another writer of the project holds it (store.LockOwner), the
// first lock the transfer takes (access.SetOwner).
var heldWidgets = storetest.HeldOwner(store.ProjectOwner("WID"), store.OwnerHoldStatement)

// TestProjectOwnerWaitsForTheProjectOutsideItsTransaction runs `envoy-dispatch project-owner` while
// another writer of WID holds its owner lock for storetest.HeldWaitSpan. The command waits for that
// lock before its transaction begins (access.TransferProject): every sample of the waiting backend
// shows no transaction older than storetest.HeldWaitTransactionBound and a wait on the owner's
// session-level hold alone, and once the holder ends, its write under WID's owner lock runs in
// another virtualtransaction than the wait and it commits the transfer and the session's reach.
func TestProjectOwnerWaitsForTheProjectOutsideItsTransaction(t *testing.T) {
	// Not parallel: it installs pmdoc's process-wide block schema (the command's openMigrated), and
	// checks the 2.25 s HeldWaitTransactionBound over a 5.5 s hold, a wall-clock bound.
	database, run := projectTakenFromOlga(t)
	got, samples := storetest.HoldPastTries(t, database, 0, heldWidgets, func() commandAnswer {
		return run(context.Background())
	})
	samples.RequireOutside(t, store.OwnerHoldStatement)
	requireTransferred(t, database, got)
}

// TestProjectOwnerThatWaitedForTheProjectWritesInAnotherTransaction runs `envoy-dispatch
// project-owner` while another writer of WID holds its owner lock, and releases it the moment a
// sample of pg_locks sees the command wait (storetest.ContendedWrite): the command commits, and its
// wait and its first write under WID's owner lock ran in different virtualtransactions.
func TestProjectOwnerThatWaitedForTheProjectWritesInAnotherTransaction(t *testing.T) {
	// Not parallel: it installs pmdoc's process-wide block schema (the command's openMigrated), and
	// reads pg_locks every 20 ms through a wait and a write it holds back.
	database, run := projectTakenFromOlga(t)
	got, witnessed := storetest.ContendedWrite(t, database, heldWidgets, func() commandAnswer {
		return run(context.Background())
	})
	witnessed.RequireSeparate(t)
	requireTransferred(t, database, got)
}

// heldProjectRowStatement is the row wait `envoy-dispatch project-owner` waits in outside its
// transaction beside a build before owner locks, whose writers hold an owner's row rather than its
// lock: WID's row, `for no key update`, as every owner lock beside such a build takes it
// (store.WaitForOwnerRows). The test writes it out for the same reason as heldSessionsStatement.
const heldProjectRowStatement = `select key from projects where key = any($1::text[]) order by key collate "C" for no key update`

// earlierBuildLive registers a live process of a build before owner locks in database's registry of
// server processes (no owner_lock_protocol), so every owner lock beside it takes the owner's row
// too, until t ends.
func earlierBuildLive(t *testing.T, database *store.Store) {
	t.Helper()
	var instance string
	if err := database.Pool.QueryRow(context.Background(), `
		insert into server_processes (instance, signing_keys, heartbeat_at)
		values (gen_random_uuid(), '{fingerprint}', now()) returning instance::text
	`).Scan(&instance); err != nil {
		t.Fatalf("register a live process of an earlier build: %v", err)
	}
	t.Cleanup(func() {
		_, _ = database.Pool.Exec(context.Background(), `delete from server_processes where instance = $1::uuid`, instance)
	})
}

// TestProjectOwnerBesideAnEarlierBuildWaitsForTheProjectsRowOutsideItsTransaction runs
// `envoy-dispatch project-owner` beside a live process of a build before owner locks while a writer
// of that build holds WID's row for storetest.HeldWaitSpan. The command holds WID's owner lock
// before its transaction begins; its owner call only tries the row there, finds it held, and the
// command rolls back, waits for the row with no transaction open (store.RetryHeld) and runs its
// whole transaction again: every sample of the waiting backend shows no transaction older than
// storetest.HeldWaitTransactionBound and a wait on the row alone, and once the writer ends the
// command's write of WID, under WID's owner lock, runs in another virtualtransaction than the wait.
func TestProjectOwnerBesideAnEarlierBuildWaitsForTheProjectsRowOutsideItsTransaction(t *testing.T) {
	// Not parallel: it installs pmdoc's process-wide block schema (the command's openMigrated), and
	// checks the 2.25 s HeldWaitTransactionBound over a 5.5 s hold, a wall-clock bound.
	database, run := projectTakenFromOlga(t)
	earlierBuildLive(t, database)
	held := storetest.HeldOwnerRow(t, database, store.ProjectOwner("WID"), heldProjectRowStatement).Writing("projects")
	got, samples := storetest.HoldPastTries(t, database, 0, held, func() commandAnswer {
		return run(context.Background())
	})
	samples.RequireOutside(t, heldProjectRowStatement)
	requireTransferred(t, database, got)
}

// TestProjectOwnerBesideAnEarlierBuildThatWaitedForTheProjectsRowWritesInAnotherTransaction runs
// `envoy-dispatch project-owner` beside a live process of a build before owner locks while a writer
// of that build holds WID's row, and releases it the moment a sample of pg_locks sees the command
// wait for the row (storetest.ContendedWrite): the command commits, and its wait for the row and its
// write of WID under WID's owner lock ran in different virtualtransactions. A build whose command
// waits for the row inside its transaction shows one for both.
func TestProjectOwnerBesideAnEarlierBuildThatWaitedForTheProjectsRowWritesInAnotherTransaction(t *testing.T) {
	// Not parallel: it installs pmdoc's process-wide block schema (the command's openMigrated), and
	// reads pg_locks every 20 ms through a wait and a write it holds back.
	database, run := projectTakenFromOlga(t)
	earlierBuildLive(t, database)
	held := storetest.HeldOwnerRow(t, database, store.ProjectOwner("WID"), heldProjectRowStatement).Writing("projects")
	got, witnessed := storetest.ContendedWrite(t, database, held, func() commandAnswer {
		return run(context.Background())
	})
	witnessed.RequireSeparate(t)
	requireTransferred(t, database, got)
}

// TestProjectOwnerCancelledWhileItWaitsLeavesNothing cancels `envoy-dispatch project-owner` while
// it waits, outside its transaction, for each lock another session holds: the sessions' lock of the
// person it takes the project from, WID's owner lock, and, beside a live process of a build before
// owner locks, WID's row as that build's writer holds it. It exits 1, WID keeps its owner, no
// session but the holder's holds or waits for an advisory lock or waits for any lock, and once the
// holder ends the command transfers the project.
func TestProjectOwnerCancelledWhileItWaitsLeavesNothing(t *testing.T) {
	// Not parallel: it installs pmdoc's process-wide block schema (the command's openMigrated).
	for _, row := range []struct {
		name string
		held func(*testing.T, *store.Store) storetest.HeldWaitLock
	}{
		{"the sessions' lock", func(*testing.T, *store.Store) storetest.HeldWaitLock { return heldOlgasSessions }},
		{"the project's owner lock", func(*testing.T, *store.Store) storetest.HeldWaitLock { return heldWidgets }},
		{"the project's row beside an earlier build", func(t *testing.T, database *store.Store) storetest.HeldWaitLock {
			earlierBuildLive(t, database)
			return storetest.HeldOwnerRow(t, database, store.ProjectOwner("WID"), heldProjectRowStatement)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := context.Background()
			database, run := projectTakenFromOlga(t)
			held := row.held(t, database)
			holder, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the holder: %v", err)
			}
			t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
			if err := held.Take(ctx, holder); err != nil {
				t.Fatalf("hold %s: %v", row.name, err)
			}
			var holderPID uint32
			if err := holder.QueryRow(ctx, `select pg_backend_pid()`).Scan(&holderPID); err != nil {
				t.Fatal(err)
			}
			waiting, cancel := context.WithCancel(ctx)
			defer cancel()
			ended := make(chan commandAnswer, 1)
			go func() { ended <- run(waiting) }()
			storetest.WaitForLockWaiters(t, holder, 1)
			cancel()
			got := testwait.Receive(t, "the cancelled command to exit", ended)
			if got.code != 1 || !strings.Contains(got.out, "context canceled") {
				t.Fatalf("the cancelled command exited %d:\n%s\nwant 1 naming its cancellation", got.code, got.out)
			}
			var owner string
			if err := database.Pool.QueryRow(ctx, `select owner from projects where key = 'WID'`).Scan(&owner); err != nil || owner != "olga@example.com" {
				t.Fatalf("WID's owner after the cancelled command = %q (%v), want olga@example.com", owner, err)
			}
			testwait.Until(t, "no session but the holder to hold or wait for an advisory lock, or wait for any lock (the sessions last read)", func() (int, bool) {
				var others int
				if err := database.Pool.QueryRow(ctx, `
					select count(*) from pg_locks
					where (locktype = 'advisory' or not granted) and pid <> $1 and pid <> pg_backend_pid()
					  and (database = (select oid from pg_database where datname = current_database()) or locktype = 'transactionid')
				`, holderPID).Scan(&others); err != nil {
					t.Fatal(err)
				}
				return others, others == 0
			})
			if err := holder.Rollback(ctx); err != nil {
				t.Fatalf("end the holder: %v", err)
			}
			requireTransferred(t, database, run(ctx))
		})
	}
}
