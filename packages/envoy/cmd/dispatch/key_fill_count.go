package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	keyCountPoll   = 15 * time.Second
	keyCountLimit  = 15 * time.Minute
	keyCountRounds = 3
	keyFillLock    = 2 * time.Second

	// keyFillNotYet is the exit code of a refusal before anything was judged: a roll-out, a held lock, a step to walk first, or a
	// fill that runs.
	keyFillNotYet = 4
)

// notYet is a refusal because of a migration that a roll-out has still to apply, or of a step that has first to be walked.
type notYet struct{ error }

func (refusal notYet) Unwrap() error { return refusal.error }

func keyFillRefusalCode(err error) int {
	if errors.As(err, new(notYet)) || errors.As(err, new(*store.ServersInTheWay)) || store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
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
	if len(check.Pending) != 0 {
		return nil, notYet{fmt.Errorf("the database has still to apply %d migrations of this build, and this command applies none", len(check.Pending))}
	}
	conn, err := store.Connect(ctx, databaseURL, "envoy-dispatch key-fill "+word)
	if err != nil {
		return nil, err
	}
	// The limit is below every statement_timeout here, because the shorter of the two is the reason that PostgreSQL gives.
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
		// Holding the lease until the commit, this transaction finds no pass of the fill, and none can begin beside it.
		var free bool
		if err := tx.QueryRow(ctx, `select pg_try_advisory_xact_lock($1, hashtext($2))`, duty.LeaseNamespace, api.KeyFillLease).Scan(&free); err != nil {
			return fmt.Errorf("take the lease of the key fill: %w", err)
		}
		if !free {
			return notYet{fmt.Errorf("a server makes a pass of the key fill, which holds the lease %s until its last batch and its rests are over", api.KeyFillLease)}
		}
		steps, err = store.BeginKeyFillsAgain(ctx, tx)
		return err
	}); err != nil {
		return refused(err)
	}
	fmt.Fprintf(stdout, "key-fill begin-again: %d steps begin again: %s\n", len(steps), strings.Join(steps, ", "))
	return 0
}

type keyCounting struct {
	clock             clock.Clock
	poll, limit, lock time.Duration
	build             string
	duty              float64
}

// connectToCount opens a session that cannot write. With row_security off PostgreSQL refuses a login that a policy hides rows
// from, where it would otherwise leave them out and the count would find nothing wrong in them.
func connectToCount(ctx context.Context, databaseURL string, lock time.Duration) (*pgx.Conn, error) {
	return connectForKeyFill(ctx, databaseURL, "count", lock, `set default_transaction_read_only = on; set row_security = off`)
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
	if err := requireEndedFill(ctx, conn); err != nil {
		return failed(err)
	}
	uncounted, err := store.KeyTablesNotCounted(ctx, conn)
	if err != nil {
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
		counts, err := counting.tables(ctx, conn, log, stdout)
		if err == nil {
			err = counting.requireSameServers(ctx, conn)
		}
		if err == nil {
			return reportKeyCounts(counts, uncounted, stdout)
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

// awaitReplay waits until a replica that lags behind shows the servers as they stood when it was called.
func (counting keyCounting) awaitReplay(ctx context.Context, conn *pgx.Conn) error {
	return store.AwaitReplay(ctx, conn, counting.clock, counting.limit)
}

// requireEndedFill refuses while the fill has still something to do: what it owes is no fault yet.
func requireEndedFill(ctx context.Context, conn *pgx.Conn) error {
	left, err := store.KeyFillsLeft(ctx, conn)
	if err == nil && len(left) != 0 {
		err = notYet{errors.New(strings.Join(left, "; "))}
	}
	return err
}

// requireSameServers asks for no build, because a release can bring servers of a newer one while the count runs.
func (counting keyCounting) requireSameServers(ctx context.Context, conn *pgx.Conn) error {
	if err := counting.awaitReplay(ctx, conn); err != nil {
		return err
	}
	if err := store.RequireSessionRecords(ctx, conn); err != nil {
		return err
	}
	return requireEndedFill(ctx, conn)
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

func (counting keyCounting) tables(ctx context.Context, conn *pgx.Conn, log *slog.Logger, stdout io.Writer) ([]store.KeyCount, error) {
	names, counter := store.KeyCountTables(), store.NewKeyCounter(counting.clock, log, counting.duty)
	// An older server that comes and goes during the count can write a wrong row anywhere, also into a table already counted.
	counter.Look = func(ctx context.Context) error { return store.RequireSessionRecords(ctx, conn) }
	counts := make([]store.KeyCount, 0, len(names))
	for index, name := range names {
		count, err := counter.Count(ctx, conn, name)
		if err != nil {
			return nil, err
		}
		fmt.Fprintf(stdout, "key-fill count: table %d of %d, %s: %d rows read, %s, %s, in %s, %d statements cancelled and sent again\n",
			index+1, len(names), name, count.Rows, expectedRows(count), wrongKeys(count), count.Took.Round(time.Millisecond), count.Repeated)
		counts = append(counts, count)
	}
	return counts, nil
}

func expectedRows(count store.KeyCount) string {
	switch {
	case count.Expected < 0:
		return "PostgreSQL has no estimate"
	case count.Unlikely():
		return fmt.Sprintf("WARNING: PostgreSQL expects about %d, so its estimate is old or the count has missed rows", count.Expected)
	}
	return fmt.Sprintf("PostgreSQL expects about %d", count.Expected)
}

func wrongKeys(count store.KeyCount) string {
	return fmt.Sprintf("%d that the fill leaves unfinished, %d with other keys than the fill would give, %d in another project than their writer's, %d with a writer that cannot be judged, %d that `key-fill begin-again` would repair, %d that do not say which project is right",
		count.Unfinished, count.Differs, count.Elsewhere, count.Unjudged, count.Behind, count.Unproven)
}

// reportKeyCounts says what counts add up to. uncounted are the tables with a key that no count judges.
func reportKeyCounts(counts []store.KeyCount, uncounted []string, stdout io.Writer) int {
	var rows int64
	var wrong, behind []string
	for _, count := range counts {
		rows += count.Rows
		if count.Unfinished != 0 {
			fmt.Fprintf(stdout, "key-fill count: left unfinished by the fill: %d in table %s\n", count.Unfinished, count.Table)
		}
		if count.Unproven != 0 {
			fmt.Fprintf(stdout, "key-fill count: the row itself does not say which project is right: %d in table %s\n", count.Unproven, count.Table)
		}
		if count.Wrong() {
			wrong = append(wrong, count.Table)
		}
		if count.Behind != 0 {
			behind = append(behind, count.Table)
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
	if len(wrong)+len(uncounted) != 0 {
		return 1
	}
	fmt.Fprintf(stdout, "key-fill count: no wrong key in %d tables\n", len(counts))
	return 0
}
