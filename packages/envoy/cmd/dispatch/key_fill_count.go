package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	keyCountPoll   = 15 * time.Second
	keyCountLimit  = 15 * time.Minute
	keyCountRounds = 3
	keyFillLock    = 2 * time.Second

	keyFillNotYet     = 4
	keyFillNotLasting = 5
)

// requestsCarryTheirViewer says whether a request of this build writes with its viewer. The stamp of an agent's words reads
// the agent's project there where the use of its session could not be recorded in time. Without it a server can store such a
// row after the count has passed.
const requestsCarryTheirViewer = false

type notYet struct{ error }

func (refusal notYet) Unwrap() error { return refusal.error }

func keyFillRefusalCode(err error) int {
	if errors.As(err, new(notYet)) || errors.As(err, new(*store.ServersInTheWay)) || errors.Is(err, store.ErrKeyFillRuns) || store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
		return keyFillNotYet
	}
	return 1
}

func connectForKeyFill(ctx context.Context, databaseURL, word string, lock time.Duration, settings string) (*pgx.Conn, error) {
	if strings.TrimSpace(databaseURL) == "" {
		return nil, errors.New("DATABASE_URL is required")
	}
	check, err := store.CheckVersions(ctx, databaseURL)
	if err != nil {
		return nil, fmt.Errorf("read which migrations the database has still to apply: %w", err)
	}
	if len(check.Refusals) != 0 {
		return nil, fmt.Errorf("the migrations that the database records are not those of this build: %w", errors.Join(check.Refusals...))
	}
	if len(check.Pending) != 0 {
		return nil, notYet{fmt.Errorf("the database has still to apply %d migrations of this build, and this command applies none", len(check.Pending))}
	}
	conn, err := store.Connect(ctx, databaseURL, "envoy-dispatch key-fill "+word)
	if err != nil {
		return nil, err
	}
	if _, err := conn.Exec(ctx, fmt.Sprintf(`set lock_timeout = %d; `, lock.Milliseconds())+settings); err != nil {
		return nil, errors.Join(fmt.Errorf("prepare the session: %w", err), conn.Close(context.WithoutCancel(ctx)))
	}
	return conn, nil
}

func beginKeyFillAgain(ctx context.Context, databaseURL, build string, stdout, stderr io.Writer) int {
	refused := func(err error) int {
		fmt.Fprintf(stderr, "key-fill begin-again: nothing begins again: %v\n", err)
		return keyFillRefusalCode(err)
	}
	conn, err := connectForKeyFill(ctx, databaseURL, "begin-again", keyFillLock, "")
	if err != nil {
		return refused(err)
	}
	defer conn.Close(context.WithoutCancel(ctx))
	var steps []string
	if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		if err := store.RequireOneBuild(ctx, tx, build); err != nil {
			return err
		}
		steps, err = store.BeginKeyFillsAgain(ctx, tx)
		return err
	}); err != nil {
		return refused(err)
	}
	fmt.Fprintf(stdout, "key-fill begin-again: %d steps begin again: %s\n", len(steps), strings.Join(steps, ", "))
	if !requestsCarryTheirViewer {
		fmt.Fprintln(stdout, "key-fill begin-again: a server of this release can store such a row again, so run this and the count again once every server runs a release that closes this gap (requestsCarryTheirViewer in key_fill_count.go)")
	}
	return 0
}

type keyCounting struct {
	clock             clock.Clock
	poll, limit, lock time.Duration
	build             string
	duty              float64
	lasts             bool
	only              []string
}

func connectToCount(ctx context.Context, databaseURL string, lock time.Duration) (*pgx.Conn, error) {
	return connectForKeyFill(ctx, databaseURL, "count", lock, `set default_transaction_read_only = on; set row_security = off`)
}

func (counting keyCounting) runOnly(ctx context.Context, names []string, databaseURL string, stdout, stderr io.Writer) int {
	judged := store.KeyCountTables()
	for _, name := range names {
		if !slices.Contains(judged, name) {
			fmt.Fprintf(stderr, "key-fill count: this release judges no keys of a table %q\n", name)
			return 2
		}
	}
	counting.only = slices.Compact(slices.Sorted(slices.Values(names)))
	fmt.Fprintln(stdout, "key-fill count: only the named tables are counted now. Count every table once the fill has ended")
	return counting.run(ctx, databaseURL, stdout, stderr)
}

func (counting keyCounting) run(ctx context.Context, databaseURL string, stdout, stderr io.Writer) int {
	failed := func(err error) int {
		fmt.Fprintf(stderr, "key-fill count: the count is not complete: %v\n", err)
		return keyFillRefusalCode(err)
	}
	conn, err := connectToCount(ctx, databaseURL, counting.lock)
	if err != nil {
		return failed(err)
	}
	defer conn.Close(context.WithoutCancel(ctx))
	if err := counting.awaitReplay(ctx, conn); err != nil {
		return failed(err)
	}
	if err := store.RequireOneBuild(ctx, conn, counting.build); err != nil {
		return failed(err)
	}
	if err := counting.requireEndedFill(ctx, conn); err != nil {
		return failed(err)
	}
	state, err := store.ReplicaState(ctx, conn)
	if err != nil {
		return failed(err)
	}
	if state != "" {
		fmt.Fprintf(stdout, "key-fill count: this is %s\n", state)
	}
	log := slog.New(slog.NewTextHandler(stderr, nil))
	for round := 1; ; round++ {
		counts, gone, err := counting.tables(ctx, conn, log, stdout)
		if err == nil {
			err = counting.requireSameServers(ctx, conn)
		}
		if err == nil {
			err = store.RequireKeyTablesGone(ctx, conn, gone)
		}
		var uncounted []string
		if err == nil && counting.only == nil {
			uncounted, err = store.KeyTablesNotCounted(ctx, conn)
		}
		if err == nil {
			return reportKeyCounts(counts, uncounted, counting.lasts, stdout)
		}
		var servers *store.ServersInTheWay
		if !errors.As(err, &servers) || round == keyCountRounds {
			return failed(err)
		}
		fmt.Fprintf(stdout, "key-fill count: count %d of at most %d ends, because %v. Every table is counted again once it has gone\n", round, keyCountRounds, servers)
		if err := counting.awaitNewServers(ctx, conn); err != nil {
			return failed(err)
		}
	}
}

func (counting keyCounting) awaitReplay(ctx context.Context, conn *pgx.Conn) error {
	return store.AwaitReplay(ctx, conn, counting.clock, counting.limit)
}

func (counting keyCounting) requireEndedFill(ctx context.Context, conn *pgx.Conn) error {
	left, err := store.KeyFillsLeft(ctx, conn)
	if counting.only != nil {
		left, err = store.KeyFillsLeftOf(ctx, conn, counting.only)
	}
	if err == nil && len(left) != 0 {
		err = notYet{errors.New(strings.Join(left, "; "))}
	}
	return err
}

func (counting keyCounting) requireSameServers(ctx context.Context, conn *pgx.Conn) error {
	if err := counting.awaitReplay(ctx, conn); err != nil {
		return err
	}
	if err := store.RequireOneBuild(ctx, conn, counting.build); err != nil {
		return err
	}
	return counting.requireEndedFill(ctx, conn)
}

func (counting keyCounting) awaitNewServers(ctx context.Context, conn *pgx.Conn) error {
	for began := counting.clock.Now(); ; {
		err := counting.requireSameServers(ctx, conn)
		if !errors.As(err, new(*store.ServersInTheWay)) || counting.clock.Now().Sub(began) >= counting.limit {
			return err
		}
		if err := counting.clock.Sleep(ctx, counting.poll); err != nil {
			return err
		}
	}
}

func (counting keyCounting) tables(ctx context.Context, conn *pgx.Conn, log *slog.Logger, stdout io.Writer) (counts []store.KeyCount, gone []string, err error) {
	names, counter := store.KeyCountTables(), store.NewKeyCounter(counting.clock, log, counting.duty)
	if counting.only != nil {
		names = counting.only
	}
	counter.Look = func(ctx context.Context) error { return store.RequireOneBuild(ctx, conn, counting.build) }
	counts = make([]store.KeyCount, 0, len(names))
	for index, name := range names {
		count, err := counter.Count(ctx, conn, name)
		if errors.Is(err, store.ErrKeyTableGone) {
			fmt.Fprintf(stdout, "key-fill count: table %d of %d, %s: passed over, because the database no longer has it\n", index+1, len(names), name)
			gone = append(gone, name)
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		fmt.Fprintf(stdout, "key-fill count: table %d of %d, %s: %d rows read, %s, %s, in %s, %d statements cancelled and sent again\n",
			index+1, len(names), name, count.Rows, expectedRows(count), count.Found(), count.Took.Round(time.Millisecond), count.Repeated)
		counts = append(counts, count)
	}
	return counts, gone, nil
}

func expectedRows(count store.KeyCount) string {
	switch {
	case count.Expected < 0:
		return "PostgreSQL has no estimate"
	case count.TooFew():
		return fmt.Sprintf("WARNING: PostgreSQL expects about %d, so its estimate is old or the count has missed rows", count.Expected)
	}
	return fmt.Sprintf("PostgreSQL expects about %d", count.Expected)
}

func reportKeyCounts(counts []store.KeyCount, uncounted []string, lasts bool, stdout io.Writer) int {
	var rows int64
	var wrong, behind, few []string
	for _, count := range counts {
		rows += count.Rows
		if count.Unfinished != 0 {
			fmt.Fprintf(stdout, "key-fill count: left unfinished by the fill: %d in table %s\n", count.Unfinished, count.Table)
		}
		if count.Unjudged != 0 {
			fmt.Fprintf(stdout, "key-fill count: nobody knows who wrote it, so it stands in no project: %d in table %s\n", count.Unjudged, count.Table)
		}
		for _, kind := range []struct {
			rows int64
			says string
		}{
			{count.Astray, "in another project, or with another owner or reader, than the row that it was made from"},
			{count.Open, "without a second project or owner of the row that it was made from, so more people read it"},
			{count.Strict, "with a second project too many, or without a reader of the row that it was made from, so fewer people read it, and that is not wrong"},
			{count.Follows, "made from an older version of a file in an agent's conversation, and in the project that the file had then, which is right"},
		} {
			if kind.rows != 0 {
				fmt.Fprintf(stdout, "key-fill count: %s: %d in table %s\n", kind.says, kind.rows, count.Table)
			}
		}
		if len(count.Some) != 0 {
			fmt.Fprintf(stdout, "key-fill count: some of those rows of %s that are wrong: %s\n", count.Table, strings.Join(count.Some, "; "))
		}
		if count.Wrong() {
			wrong = append(wrong, count.Table)
		}
		if count.Behind != 0 {
			behind = append(behind, count.Table)
		}
		if count.TooFew() {
			few = append(few, count.Table)
		}
	}
	fmt.Fprintf(stdout, "key-fill count: %d of %d tables read, %d rows\n", len(counts), len(counts)+len(uncounted), rows)
	if len(behind) != 0 {
		fmt.Fprintf(stdout, "key-fill count: a server of an older release wrote behind the fill in %s: run `envoy-dispatch key-fill begin-again`, and count again once its steps have ended\n", strings.Join(behind, ", "))
	}
	if len(wrong) != 0 {
		fmt.Fprintf(stdout, "key-fill count: wrong or unfinished keys in %d of %d tables, %s: somebody has to look at them\n", len(wrong), len(counts), strings.Join(wrong, ", "))
	}
	if len(uncounted) != 0 {
		fmt.Fprintf(stdout, "key-fill count: the count is not complete: %d tables have key columns, and no part of this program judges them yet: %s\n", len(uncounted), strings.Join(uncounted, ", "))
	}
	if len(few) != 0 {
		fmt.Fprintf(stdout, "key-fill count: the count is not complete: it read less than half of the rows that PostgreSQL expects in %s. Either it has missed rows, or the estimate is old: count again once PostgreSQL has analyzed them\n", strings.Join(few, ", "))
	}
	if len(wrong)+len(uncounted)+len(few) != 0 {
		return 1
	}
	if !lasts {
		fmt.Fprintf(stdout, "key-fill count: no wrong key in %d tables now, but this count allows nothing: a server of this release can still store an agent's answer to a definition without the agent's project, where it cannot record the use of the agent's session in time. Once every server runs a release that closes this gap (requestsCarryTheirViewer in key_fill_count.go), run `envoy-dispatch key-fill begin-again` and count again\n", len(counts))
		return keyFillNotLasting
	}
	fmt.Fprintf(stdout, "key-fill count: no wrong key in %d tables\n", len(counts))
	return 0
}
