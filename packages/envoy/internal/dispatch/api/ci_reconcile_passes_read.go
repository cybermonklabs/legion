package api

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The rows of ci_reconcile_passes (migration 20261110030133_ci_reconcile_passes) are written only
// by a build that runs the CI reconcile pass, one row per pass, opened when the pass starts and
// closed when it ends. This build runs no such pass, but while a release rolls the build before it
// serves the same database and still writes them, so GET /api/v1/ci-reconcile/passes and GET
// /api/v2/ci-reconcile-passes read the table as that build reads it.
const (
	// ciPassWindow is how far back the routes read where no window is named: the passes of the
	// last day.
	ciPassWindow = 24 * time.Hour
	// ciReconcileLease is the lease a CI reconcile pass holds for the whole of its life
	// (duty.Exclusive). A build that runs the pass takes it by this name, so the name is what
	// tells this build whether such a pass is running.
	ciReconcileLease = "ci-reconcile"
)

// ciPassState is what a pass's row reads as: the outcome its pass recorded, for a row with an end
// time, and one of the two states below, read off the row rather than written to it, for a row
// without one.
type ciPassState string

const (
	// ciPassRunning is a row with no end time whose pass is still running: its process is live,
	// the lease is held and it is the newest row (recentCIPasses says why all three).
	ciPassRunning ciPassState = "running"
	// ciPassAbandoned is a row with no end time whose pass is not running: the process was killed
	// between the pass's start and its end, so nothing ever wrote the end.
	ciPassAbandoned ciPassState = "ended_without_completing"
)

// passRecord is one row of ci_reconcile_passes as both passes routes answer it. Its name and
// passCounts' are the schema names the OpenAPI documents publish them under (openAPISchemaName),
// which the TypeScript consumers import.
type passRecord struct {
	// ID is the row's own identity, which orders two passes that started in the same instant.
	ID int64 `json:"id"`
	// Instance is the server_processes instance id of the process that ran the pass, which may
	// be long gone.
	Instance string `json:"instance"`
	// StartedAt is when the pass started and EndedAt when it ended, null for a pass that is
	// running and for one that died before it could record its end. State tells those apart.
	StartedAt time.Time  `json:"started_at"`
	EndedAt   *time.Time `json:"ended_at"`
	// State is the pass's own outcome once it has ended, and ciPassRunning or ciPassAbandoned for
	// a row with no end time.
	State ciPassState `json:"state"`
	// Counts is what the pass did, null until it ended.
	Counts *passCounts `json:"counts"`
}

// passCounts is what one pass did, four of the numbers its one log line carries.
type passCounts struct {
	// RESTRequests is the REST reads the pass sent GitHub.
	RESTRequests int `json:"rest_requests"`
	// Records is the CI records the pass changed, one per head however many objects it wrote.
	Records int `json:"records"`
	// Heads is the heads the pass read from GitHub whole, and HeadsKnown the open heads it took
	// up.
	Heads      int `json:"heads"`
	HeadsKnown int `json:"heads_known"`
}

// recentCIPassesStatement reads the rows of the last ciPassWindow, newest first, each with whether
// the process that wrote it is still live by the registry's own clock.
const recentCIPassesStatement = `
	select p.id, p.instance::text, p.started_at, p.ended_at, p.outcome,
	       coalesce(p.rest_requests, 0), coalesce(p.records, 0), coalesce(p.heads, 0), coalesce(p.heads_known, 0),
	       coalesce(s.heartbeat_at > now() - make_interval(secs => $1), false)
	from ci_reconcile_passes p
	left join server_processes s on s.instance = p.instance
	where p.started_at > now() - make_interval(secs => $2)
	order by p.started_at desc, p.id desc`

// recentCIPasses is the CI reconcile passes of the last ciPassWindow, newest first, each process
// judged live by liveWindow (server.ciPassLiveWindow).
//
// A row with no end time is read as still running only while all three of these hold, and as
// ciPassAbandoned otherwise:
//
//   - the process that wrote it is live, which is its server_processes heartbeat within
//     liveWindow of the database's now(). A process killed mid-pass leaves both its
//     registry row and this one behind, and only the heartbeat says which of the two kinds of
//     silence this is;
//   - the ciReconcileLease lease is held by some session. A pass runs under that lease for the
//     whole of its life, so a lease nobody holds is a pass nobody is running;
//   - it is the newest row. One process runs one pass at a time, and the lease keeps the
//     processes to one pass between them, so an older row with no end time is a pass that was
//     already over when the row above it began, whatever the lease and the heartbeat say.
//
// No one of the three is enough on its own, which is why all three are read. A killed process's
// registry row stays live for up to liveWindow after its last heartbeat. A lease is a
// session-level advisory lock, and a session the database has not yet reaped still holds it, so
// a held lease is not proof that a pass is running either. And neither would notice a row the
// pass after it has already overtaken. The newest row of a live process under a held lease is the
// one row all three agree about.
//
// The lease is read once for the whole answer rather than per row: it is one fact about the
// database at the moment of the read, and the rows are read in one statement beside it.
func recentCIPasses(ctx context.Context, pool *store.Pool, liveWindow time.Duration) ([]passRecord, error) {
	held, err := duty.LeaseHeld(ctx, pool, ciReconcileLease)
	if err != nil {
		return nil, err
	}
	rows, err := pool.Query(ctx, recentCIPassesStatement, liveWindow.Seconds(), ciPassWindow.Seconds())
	if err != nil {
		return nil, fmt.Errorf("read the CI reconcile passes: %w", err)
	}
	defer rows.Close()
	passes := []passRecord{}
	for rows.Next() {
		pass, live, err := scanCIPass(rows)
		if err != nil {
			return nil, err
		}
		// The rows come newest first, so the first of them is the newest row there is: a row
		// outside this window cannot be newer than one inside it.
		newest := len(passes) == 0
		pass.State = ciPassStateOf(pass, live && held && newest)
		passes = append(passes, pass)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the CI reconcile passes: %w", err)
	}
	return passes, nil
}

// ciPassesWithinStatement reads the rows that started at or after $2, or ciPassWindow ($4) before
// the database's now() where $2 is null, and before $3 where it is not null, newest first: each
// with whether the process that wrote it is still live by the registry's own clock, and whether it
// is the newest row the table holds, inside the window or not.
const ciPassesWithinStatement = `
	select p.id, p.instance::text, p.started_at, p.ended_at, p.outcome,
	       coalesce(p.rest_requests, 0), coalesce(p.records, 0), coalesce(p.heads, 0), coalesce(p.heads_known, 0),
	       coalesce(s.heartbeat_at > now() - make_interval(secs => $1), false),
	       p.id = (select n.id from ci_reconcile_passes n order by n.started_at desc, n.id desc limit 1)
	from ci_reconcile_passes p
	left join server_processes s on s.instance = p.instance
	where p.started_at >= coalesce($2::timestamptz, now() - make_interval(secs => $4))
	  and ($3::timestamptz is null or p.started_at < $3)
	order by p.started_at desc, p.id desc`

// ciPassesWithin is the CI reconcile passes that started within [from, to), newest first, which
// GET /api/v2/ci-reconcile-passes answers: from nil is ciPassWindow before the database's now(),
// and to nil no end at all.
//
// A row with no end time is read as recentCIPasses reads it, running only while its process is
// live by liveWindow, the lease is held and it is the newest row, but the newest row is the
// table's rather than the window's: a window that ends before the newest pass began holds no row
// that pass has not overtaken, so the first row of such a window is no pass still running.
func ciPassesWithin(ctx context.Context, pool *store.Pool, liveWindow time.Duration, from, to *time.Time) ([]passRecord, error) {
	held, err := duty.LeaseHeld(ctx, pool, ciReconcileLease)
	if err != nil {
		return nil, err
	}
	rows, err := pool.Query(ctx, ciPassesWithinStatement, liveWindow.Seconds(), from, to, ciPassWindow.Seconds())
	if err != nil {
		return nil, fmt.Errorf("read the CI reconcile passes: %w", err)
	}
	defer rows.Close()
	passes := []passRecord{}
	for rows.Next() {
		var newest bool
		pass, live, err := scanCIPass(rows, &newest)
		if err != nil {
			return nil, err
		}
		pass.State = ciPassStateOf(pass, live && held && newest)
		passes = append(passes, pass)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the CI reconcile passes: %w", err)
	}
	return passes, nil
}

// ciPassStateOf is the state the routes answer: the outcome the pass recorded, or, for a row with
// no end time, whether the three liveness facts hold (recentCIPasses, ciPassesWithin).
func ciPassStateOf(pass passRecord, running bool) ciPassState {
	switch {
	case pass.EndedAt != nil:
		return pass.State
	case running:
		return ciPassRunning
	default:
		return ciPassAbandoned
	}
}

// scanCIPass reads one row, with whether its process is live, and each column the statement
// selects after those into more. The counts are null exactly while the pass has not ended, which
// the table's own check holds to the end time, so the statement reads each of them through a
// coalesce to its own zero and the outcome, the one column that says which kind of row this is, is
// the one nullable scan: a row with no outcome is a pass that has not ended, whose counts the
// answer leaves null.
func scanCIPass(row pgx.Row, more ...any) (pass passRecord, live bool, err error) {
	var outcome *string
	var counts passCounts
	columns := append([]any{&pass.ID, &pass.Instance, &pass.StartedAt, &pass.EndedAt, &outcome,
		&counts.RESTRequests, &counts.Records, &counts.Heads, &counts.HeadsKnown, &live}, more...)
	if err := row.Scan(columns...); err != nil {
		return passRecord{}, false, fmt.Errorf("read the CI reconcile passes: %w", err)
	}
	if outcome != nil {
		pass.State = ciPassState(*outcome)
		pass.Counts = &counts
	}
	return pass, live, nil
}
