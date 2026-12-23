package store

import (
	"context"
	"fmt"
	"math"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// staleRefreshHoldsVersion is the version of the migration that adds stale_refresh_holds.
const staleRefreshHoldsVersion = 20261223114501

// heldClaim is the claim whose refresh the tests hold.
const heldClaim claim.Token = "legion-legion-legion-209-implementer"

// heldText is a hold as the tests compare it, each time in UTC to the microsecond the column keeps,
// and "-" for a time that is none.
func heldText(h StaleRefreshHold) string {
	stamp := func(at time.Time) string {
		if at.IsZero() {
			return "-"
		}
		return at.UTC().Format(time.RFC3339Nano)
	}
	return fmt.Sprintf("%s generation %d held since %s told at %s", h.Token, h.Generation, stamp(h.HeldSince), stamp(h.ToldAt))
}

// startHold starts the hold of token's launch generation at the moment given, in a transaction of
// its own, as each teller of the daemon starts it in the transaction it tells in.
func startHold(t *testing.T, st *Store, token claim.Token, generation uint64, at time.Time) StaleRefreshHold {
	t.Helper()
	var hold StaleRefreshHold
	if err := Transact(t.Context(), st.Pool(), func(ctx context.Context, tx pgx.Tx) (err error) {
		hold, err = StartStaleRefreshHold(ctx, tx, token, generation, at)
		return err
	}); err != nil {
		t.Fatalf("start the hold of %s at generation %d: %v", token, generation, err)
	}
	return hold
}

// holdOf reads the hold of token's launch generation, and whether one is kept.
func holdOf(t *testing.T, st *Store, token claim.Token, generation uint64) (StaleRefreshHold, bool) {
	t.Helper()
	var hold StaleRefreshHold
	var kept bool
	if err := Transact(t.Context(), st.Pool(), func(ctx context.Context, tx pgx.Tx) (err error) {
		hold, kept, err = StaleRefreshHoldOf(ctx, tx, token, generation)
		return err
	}); err != nil {
		t.Fatalf("read the hold of %s at generation %d: %v", token, generation, err)
	}
	return hold, kept
}

// markTold marks the hold of token's launch generation told at the moment given.
func markTold(t *testing.T, st *Store, token claim.Token, generation uint64, at time.Time) error {
	t.Helper()
	return Transact(t.Context(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return MarkStaleRefreshHoldTold(ctx, tx, token, generation, at)
	})
}

// The start of a launch's hold is the moment the daemon first saw that launch's refresh deferred,
// and it never moves once written: a later deferral of the same launch — a turn, a change of the
// hold's class, a settled report held again, a sweep after a restart — starts nothing and answers
// the first start, which the read then finds. A start that overwrote the earlier one fails here.
func TestAStaleRefreshHoldKeepsTheStartOfItsFirstDeferral(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	want := "legion-legion-legion-209-implementer generation 3 held since 2026-09-22T18:01:07.123456Z told at -"
	if got := heldText(startHold(t, st, heldClaim, 3, at(1))); got != want {
		t.Fatalf("the first start = %s, want %s", got, want)
	}
	for _, later := range []time.Time{at(30), at(1).Add(5 * time.Hour)} {
		if got := heldText(startHold(t, st, heldClaim, 3, later)); got != want {
			t.Fatalf("a start at %s = %s, want the first start kept: %s", later.Format(time.RFC3339), got, want)
		}
	}
	if got, kept := holdOf(t, st, heldClaim, 3); !kept || heldText(got) != want {
		t.Fatalf("the read of the hold = %s (kept %t), want %s", heldText(got), kept, want)
	}
}

// The told mark is written in the transaction that queues the telling, and it stays: the read
// finds it beside the start, and a start of the same launch after it, as the next sweep makes,
// answers both, so the caller sees the launch was told. A mark of a launch no hold is kept for is
// refused rather than lost, so the telling that would have needed it rolls back with it.
func TestAStaleRefreshHoldsToldMarkStandsBesideItsStart(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	startHold(t, st, heldClaim, 3, at(1))
	if err := markTold(t, st, heldClaim, 3, at(2)); err != nil {
		t.Fatalf("mark the hold told: %v", err)
	}
	want := "legion-legion-legion-209-implementer generation 3 held since 2026-09-22T18:01:07.123456Z told at 2026-09-22T18:02:07.123456Z"
	if got, kept := holdOf(t, st, heldClaim, 3); !kept || heldText(got) != want {
		t.Fatalf("the read after the mark = %s (kept %t), want %s", heldText(got), kept, want)
	}
	if got := heldText(startHold(t, st, heldClaim, 3, at(40))); got != want {
		t.Fatalf("a start after the mark = %s, want %s", got, want)
	}
	if err := markTold(t, st, heldClaim, 9, at(3)); err == nil {
		t.Fatal("a mark of a launch no hold is kept for was taken, want it refused")
	}
	if got, kept := holdOf(t, st, heldClaim, 9); kept {
		t.Fatalf("the refused mark left a hold: %s", heldText(got))
	}
}

// A launch whose refresh was never held has no hold: the read answers none, with no error and the
// zero hold, so the teller starts one rather than reading a start of the zero moment.
func TestAStaleRefreshHoldOfALaunchNeverHeldReadsAbsent(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	startHold(t, st, heldClaim, 3, at(1))
	for _, absent := range []struct {
		token      claim.Token
		generation uint64
	}{{heldClaim, 4}, {"legion-legion-legion-209-tester", 3}} {
		if got, kept := holdOf(t, st, absent.token, absent.generation); kept || got != (StaleRefreshHold{}) {
			t.Fatalf("the read of %s at generation %d = %s (kept %t), want no hold", absent.token, absent.generation, heldText(got), kept)
		}
	}
}

// A relaunch is a new generation, and its hold is one of its own: its own start, not told, while
// the earlier launch's row keeps its start and its mark. A hold keyed by the claim alone, which a
// relaunch would find told already, fails here.
func TestEachLaunchOfAClaimKeepsAStaleRefreshHoldOfItsOwn(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	startHold(t, st, heldClaim, 3, at(1))
	if err := markTold(t, st, heldClaim, 3, at(2)); err != nil {
		t.Fatalf("mark the first launch's hold told: %v", err)
	}
	want := "legion-legion-legion-209-implementer generation 4 held since 2026-09-22T18:10:07.123456Z told at -"
	if got := heldText(startHold(t, st, heldClaim, 4, at(10))); got != want {
		t.Fatalf("the relaunch's start = %s, want %s", got, want)
	}
	earlier := "legion-legion-legion-209-implementer generation 3 held since 2026-09-22T18:01:07.123456Z told at 2026-09-22T18:02:07.123456Z"
	if got, kept := holdOf(t, st, heldClaim, 3); !kept || heldText(got) != earlier {
		t.Fatalf("the earlier launch's hold after the relaunch's start = %s (kept %t), want %s", heldText(got), kept, earlier)
	}
	if err := markTold(t, st, heldClaim, 4, at(11)); err != nil {
		t.Fatalf("mark the relaunch's hold told: %v", err)
	}
	if got, kept := holdOf(t, st, heldClaim, 3); !kept || heldText(got) != earlier {
		t.Fatalf("the earlier launch's hold after the relaunch's mark = %s (kept %t), want %s", heldText(got), kept, earlier)
	}
}

// The machine's teller and the sweep's can start the same launch's hold at once, each in its own
// transaction. The second start waits on the first's row and, once that commits, answers the start
// the first wrote: it neither fails nor writes a start of its own. The second transaction starts
// while the first holds its uncommitted row, and the first commits only once Postgres shows the
// second waiting on it, so the two always meet in this order. A start read in the same statement
// as its insert, whose snapshot predates the first's commit, answers no row and fails here.
func TestAStaleRefreshHoldStartedTwiceAtOnceKeepsTheFirstStart(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := t.Context()
	first, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatalf("begin the first start: %v", err)
	}
	defer func() { _ = first.Rollback(ctx) }()
	var firstPID int
	if err := first.QueryRow(ctx, `select pg_backend_pid()`).Scan(&firstPID); err != nil {
		t.Fatalf("read the first start's backend: %v", err)
	}
	if _, err := StartStaleRefreshHold(ctx, first, heldClaim, 3, at(1)); err != nil {
		t.Fatalf("the first start: %v", err)
	}
	type started struct {
		hold StaleRefreshHold
		err  error
	}
	second := make(chan started, 1)
	go func() {
		var hold StaleRefreshHold
		err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) (err error) {
			hold, err = StartStaleRefreshHold(ctx, tx, heldClaim, 3, at(2))
			return err
		})
		second <- started{hold, err}
	}()
	waitedOn := false
	for deadline := time.Now().Add(30 * time.Second); !waitedOn && time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if err := st.Pool().QueryRow(ctx, `select exists (select 1 from pg_stat_activity where $1::int = any(pg_blocking_pids(pid)))`,
			firstPID).Scan(&waitedOn); err != nil {
			t.Fatalf("read whether the second start waits on the first: %v", err)
		}
	}
	if !waitedOn {
		t.Fatal("the second start never waited on the first's row, so the two did not meet")
	}
	if err := first.Commit(ctx); err != nil {
		t.Fatalf("commit the first start: %v", err)
	}
	got := <-second
	want := "legion-legion-legion-209-implementer generation 3 held since 2026-09-22T18:01:07.123456Z told at -"
	if got.err != nil || heldText(got.hold) != want {
		t.Fatalf("the second start = %s, %v; want %s", heldText(got.hold), got.err, want)
	}
}

// A claim's generation is a bigint in every table that keys a launch, and no claim row holds one
// above it, so a generation past it is no launch: each call refuses it with an error rather than
// keying a row under a generation wrapped to a negative number.
func TestAStaleRefreshHoldRefusesAGenerationNoLaunchHolds(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	const beyond = uint64(math.MaxInt64) + 1
	for name, call := range map[string]func(ctx context.Context, tx pgx.Tx) error{
		"start": func(ctx context.Context, tx pgx.Tx) error {
			_, err := StartStaleRefreshHold(ctx, tx, heldClaim, beyond, at(1))
			return err
		},
		"read": func(ctx context.Context, tx pgx.Tx) error {
			_, _, err := StaleRefreshHoldOf(ctx, tx, heldClaim, beyond)
			return err
		},
		"mark": func(ctx context.Context, tx pgx.Tx) error {
			return MarkStaleRefreshHoldTold(ctx, tx, heldClaim, beyond, at(1))
		},
	} {
		if err := Transact(t.Context(), st.Pool(), call); err == nil {
			t.Errorf("the %s of a hold at generation %d was taken, want it refused", name, beyond)
		}
	}
	if got := rowsAsText(t, st, `select count(*)::text from stale_refresh_holds`); !reflect.DeepEqual(got, []string{"0"}) {
		t.Fatalf("the refused calls left rows: %v", got)
	}
}

// The migration adds stale_refresh_holds, and its release queues refresh-held and
// refresh-held-alert notices, kinds no earlier release decodes. Its way back, the last paragraph
// of the migration's header (migrations.WayBack), deletes the queued rows of both kinds, the
// architect's and the controller's alike, drops the table with the holds in it and deletes the
// migration's version row; every other outbox row stays, a message that names the kind among them.
// It runs a second time with no error and changes nothing more. The roll forward applies this
// migration alone again, and the table comes back empty.
func TestTheStaleRefreshHoldsMigrationAndItsWayBack(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := emptyStore(t)
	migrateThrough(t, st, staleRefreshHoldsVersion-1)
	const table = `select coalesce(to_regclass('stale_refresh_holds')::text, 'none')`
	if got := rowsAsText(t, st, table); !reflect.DeepEqual(got, []string{"none"}) {
		t.Fatalf("the store before the migration holds %v, want no stale_refresh_holds", got)
	}
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the stale refresh holds: %v", err)
	}
	if got := rowsAsText(t, st, table); !reflect.DeepEqual(got, []string{"stale_refresh_holds"}) {
		t.Fatalf("the store after the migration holds %v, want stale_refresh_holds", got)
	}
	startHold(t, st, heldClaim, 3, at(1))
	if err := markTold(t, st, heldClaim, 3, at(2)); err != nil {
		t.Fatalf("mark the hold told: %v", err)
	}
	queue := func(kind, payload string) {
		t.Helper()
		if _, err := st.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ($1, 'LEGION-209', $2::jsonb, 0, now(), '')`, kind, payload); err != nil {
			t.Fatalf("queue a %s row: %v", kind, err)
		}
	}
	queue("notice", `{"kind": "refresh-held", "role": "implementer", "heldSince": "2026-09-22T18:01:07.123456Z"}`)
	queue("controller_notice", `{"kind": "refresh-held", "role": "implementer", "heldSince": "2026-09-22T18:01:07.123456Z"}`)
	queue("controller_notice", `{"kind": "refresh-held-alert", "role": "implementer", "heldSince": "2026-09-22T18:01:07.123456Z"}`)
	queue("notice", `{"kind": "worker-background-stalled", "role": "implementer"}`)
	queue("controller_notice", `{"kind": "tick"}`)
	queue("dispatch_message", `{"kind": "refresh-held", "body": "a message that names the kind"}`)

	back := wayBackOf(t, staleRefreshHoldsVersion, "the release that tells the owner of a held stale-plugin refresh")
	for range 2 {
		execAll(t, st, back)
	}
	if got := rowsAsText(t, st, table); !reflect.DeepEqual(got, []string{"none"}) {
		t.Fatalf("the store after the way back holds %v, want no stale_refresh_holds", got)
	}
	const version = `select count(*)::text from schema_version where version = $1`
	if got := rowsAsText(t, st, version, staleRefreshHoldsVersion); !reflect.DeepEqual(got, []string{"0"}) {
		t.Fatalf("the migration's version rows after the way back = %v, want none", got)
	}
	const queued = `select kind || ' ' || payload::text from outbox order by id`
	if got, want := rowsAsText(t, st, queued), []string{
		`notice {"kind": "worker-background-stalled", "role": "implementer"}`,
		`controller_notice {"kind": "tick"}`,
		`dispatch_message {"body": "a message that names the kind", "kind": "refresh-held"}`,
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the outbox after the way back = %q, want %q: each refresh-held and refresh-held-alert notice gone, every other row kept", got, want)
	}

	if n, err := st.Migrate(ctx); err != nil || n != 1 {
		t.Fatalf("roll forward applied %d migrations, %v; want this migration alone", n, err)
	}
	if got := rowsAsText(t, st, `select count(*)::text from stale_refresh_holds`); !reflect.DeepEqual(got, []string{"0"}) {
		t.Fatalf("the table after the roll forward holds %v rows, want it back empty", got)
	}
}
