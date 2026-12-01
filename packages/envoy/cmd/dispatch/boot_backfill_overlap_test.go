package main

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
)

// The issue room step's two lines about its first backfill, written out as
// TestTheBootBackfillHoldsNoPodsReadiness writes them (docs' issueRoomStepBootBackfillLine and
// issueRoomStepBackfillLine), and the line the boot's run logs where it finds an older process
// live beside it (bootBackfillOverlapLine).
const (
	issueRoomStepTakesBootRunMatch = `msg="dispatch: the issue room step takes this boot's run of the backfill as its first"`
	issueRoomStepRunsBackfillMatch = `msg="dispatch: the issue room step runs the backfill"`
	bootBackfillOverlapMatch       = `msg="dispatch: a live server process lists no issue_room beside the boot's run of the backfill, so the issue room step runs a backfill of its own"`
)

// The issue room step takes the boot's run of the backfill as its first only where no live server
// process listed no issue_room as the run's passes began, once its horizon was recorded, or as
// they ended (startBootBackfill). Such a process, of an older build, may write rows with no node
// after the passes read their kinds, and be gone, deregistered or lapsed, by the step's first
// tick, which then sees none of it.
//
// Each case runs startBootBackfill over a database of its own while a transaction of the test's
// holds document_blocks in share update exclusive mode, the lock the passes' first statement, the
// analysis of node_kind (graphcensus.BackfillRun.Passes), waits on, so the test moves an older
// process in or out of the registry between the run's two reads. The older process is a
// server_processes row with no capabilities, as a build before the column registers none, whose
// heartbeat is a day ahead, so it stays live (processes.Live) until the test deletes it, as it
// deregisters. Once the run has answered and no older process is live, the step's first tick
// reads the run's answer:
//   - with no older process, the step takes the run as its first and runs no backfill of its own;
//   - with an older process live as the passes begin that deregisters while they wait, the run
//     names it, and the step runs a backfill of its own and takes no part of the run;
//   - with an older process that registers while the passes wait and deregisters once they have
//     ended, the same.
func TestTheIssueRoomStepTakesNoBootRunAnOlderProcessOverlapped(t *testing.T) {
	// Not parallel: it replaces the process's default logger (logtest.SetDefault).
	for _, c := range []struct {
		name string
		// begins is whether the older process is live as the passes begin, and deregisters while
		// they wait; joins is whether it registers while they wait, and deregisters once they end.
		begins, joins bool
		// read is the read of the run that finds the older process (bootBackfillOverlapped).
		read string
	}{
		{name: "no older process"},
		{name: "an older process gone before the passes end", begins: true, read: "as its passes begin"},
		{name: "an older process that registers during the passes", joins: true, read: "as its passes end"},
	} {
		t.Run(c.name, func(t *testing.T) {
			database := storetest.Open(t)
			logged := new(logtest.Buffer)
			logtest.SetDefault(t, slog.NewTextHandler(logged, nil))
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
			defer cancel()
			older := ""
			if c.begins {
				older = registerOlderProcess(t, database)
			}
			lock, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the test's lock of document_blocks: %v", err)
			}
			defer func() { _ = lock.Rollback(context.Background()) }()
			if _, err := lock.Exec(ctx, `lock table document_blocks in share update exclusive mode`); err != nil {
				t.Fatalf("lock document_blocks: %v", err)
			}
			answer := startBootBackfill(ctx, database, bootConfig{}, false)
			for !bootPassesWait(t, database) {
				select {
				case took := <-answer:
					t.Fatalf("the boot's run of the backfill answered %t before its passes waited on the test's lock of document_blocks:\n%s", took, logged.String())
				case <-ctx.Done():
					t.Fatalf("the boot's run of the backfill never waited on the test's lock of document_blocks:\n%s", logged.String())
				case <-time.After(20 * time.Millisecond):
				}
			}
			if c.begins {
				deregisterOlderProcess(t, database, older)
			}
			if c.joins {
				older = registerOlderProcess(t, database)
			}
			if err := lock.Rollback(ctx); err != nil {
				t.Fatalf("end the test's lock of document_blocks: %v", err)
			}
			var took bool
			select {
			case took = <-answer:
			case <-ctx.Done():
				t.Fatalf("the boot's run of the backfill answered nothing within 2 minutes:\n%s", logged.String())
			}
			if !strings.Contains(logged.String(), bootBackfillDoneMatch) {
				t.Fatalf("the boot's run of the backfill logged no done line:\n%s", logged.String())
			}
			if c.joins {
				deregisterOlderProcess(t, database, older)
			}

			service := docs.New(docs.Deps{Store: database, Events: events.NewBroker()})
			defer func() { _ = service.Shutdown(context.Background()) }()
			handed := make(chan bool, 1)
			handed <- took
			if err := docs.NewIssueRoomStep(service, database, nil, handed).Tick(ctx); err != nil {
				t.Fatalf("the issue room step's first tick: %v", err)
			}
			takes, runs := logged.Lines(issueRoomStepTakesBootRunMatch), logged.Lines(issueRoomStepRunsBackfillMatch)
			overlap := logged.Lines(bootBackfillOverlapMatch)
			if c.read == "" {
				if !took || takes == "" || runs != "" || overlap != "" {
					t.Fatalf("with no older process live, the boot's run answered %t, the issue room step took it %t and ran a backfill of its own %t, want true, true and false:\n%s",
						took, takes != "", runs != "", logged.String())
				}
				return
			}
			if takes != "" || runs == "" {
				t.Fatalf("the issue room step took the boot's run of the backfill as its first %t and ran a backfill of its own %t, want false and true: the older process %s was live beside the run:\n%s",
					takes != "", runs != "", older, logged.String())
			}
			if took || !strings.Contains(overlap, "instance="+older) || !strings.Contains(overlap, `read="`+c.read+`"`) {
				t.Fatalf("the boot's run answered %t, want false, and logged %q, want one line naming the older process %s, read %s", took, overlap, older, c.read)
			}
		})
	}
}

// bootBackfillLiveFailedMatch is the line the boot's run logs where its read of the live server
// processes fails (bootBackfillLiveFailedLine), written out as the lines above are.
const bootBackfillLiveFailedMatch = `msg="dispatch: the boot's run of the backfill failed to read the live server processes, so the issue room step runs a backfill of its own"`

// A read of the live server processes that fails cannot show that no older process was live beside
// the boot's run, so bootBackfillOverlapped counts it as one: it answers true and logs the failed
// read with which read of the run it was. The read here fails on a context cancelled before it.
func TestTheBootRunCountsAFailedReadOfTheLiveProcessesAsAnOverlap(t *testing.T) {
	// Not parallel: it replaces the process's default logger (logtest.SetDefault).
	database := storetest.Open(t)
	logged := new(logtest.Buffer)
	logtest.SetDefault(t, slog.NewTextHandler(logged, nil))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	overlapped := bootBackfillOverlapped(ctx, database, "as its passes end")
	failed := logged.Lines(bootBackfillLiveFailedMatch)
	if !overlapped || !strings.Contains(failed, `read="as its passes end"`) {
		t.Fatalf("over a read of the live server processes that failed, the boot's run answered %t and logged %q, want true and the failed read's line with read=\"as its passes end\":\n%s",
			overlapped, failed, logged.String())
	}
}

// registerOlderProcess adds a live server process that lists no issue_room - a server_processes
// row with no capabilities, as a build before the column registers none - whose heartbeat is a day
// ahead, so it stays live until deregisterOlderProcess deletes it, and answers its instance. It
// registers this build's schema and owner lock protocol, so it moves no other rule the fleet
// decides.
func registerOlderProcess(t *testing.T, database *store.Store) string {
	t.Helper()
	var instance string
	if err := database.Pool.QueryRow(t.Context(), `
		insert into server_processes (instance, commit, signing_keys, schema_version, schema_creatable, heartbeat_at, owner_lock_protocol)
		values (gen_random_uuid(), 'older0commit', '{fingerprint}', $1, $2, now() + interval '1 day', $3) returning instance::text`,
		pmdoc.SchemaVersion(), pmdoc.SchemaCreatable(), store.OwnerLockProtocol).Scan(&instance); err != nil {
		t.Fatalf("add a live server process that lists no issue_room: %v", err)
	}
	return instance
}

// deregisterOlderProcess deletes the row of instance, as a process that deregisters.
func deregisterOlderProcess(t *testing.T, database *store.Store, instance string) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `delete from server_processes where instance = $1::uuid`, instance); err != nil {
		t.Fatalf("deregister the older process %s: %v", instance, err)
	}
}

// bootPassesWait reports whether the boot's passes wait on the test's lock of document_blocks: a
// backend whose analysis waits for a lock of that table.
func bootPassesWait(t *testing.T, database *store.Store) bool {
	t.Helper()
	var waiting bool
	if err := database.Pool.QueryRow(t.Context(), `
		select exists (select 1 from pg_locks l join pg_stat_activity a on a.pid = l.pid
		               where l.relation = 'document_blocks'::regclass and not l.granted and a.query ilike 'analyze%')
	`).Scan(&waiting); err != nil {
		t.Fatalf("read whether the boot's passes wait on the test's lock: %v", err)
	}
	return waiting
}
