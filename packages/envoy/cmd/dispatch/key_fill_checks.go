package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	keyCheckLock  = 500 * time.Millisecond
	keyCheckPause = 5 * time.Second
	keyCheckLimit = 15 * time.Minute
)

type keyChecking struct {
	counting           keyCounting
	lock, pause, limit time.Duration
}

type incompleteRows struct {
	rows   int64
	stands bool
}

func (found incompleteRows) Error() string {
	check := "it gets no check yet"
	if found.stands {
		check = "its check holds new rows and is not validated"
	}
	return fmt.Sprintf("rows without complete keys: %d, so %s", found.rows, check)
}

func showKeyChecks(ctx context.Context, databaseURL string, stdout, stderr io.Writer) int {
	conn, err := connectForKeyFill(ctx, databaseURL, "checks", keyFillLock, `set default_transaction_read_only = on`)
	if err != nil {
		fmt.Fprintf(stderr, "key-fill checks: %v\n", err)
		return keyFillRefusalCode(err)
	}
	defer conn.Close(context.WithoutCancel(ctx))
	return reportKeyChecks(ctx, conn, true, stdout, stderr)
}

func reportKeyChecks(ctx context.Context, conn *pgx.Conn, each bool, stdout, stderr io.Writer) int {
	failed := func(err error) int {
		fmt.Fprintf(stderr, "key-fill checks: %v\n", err)
		return keyFillRefusalCode(err)
	}
	checks, err := store.KeyChecks(ctx, conn)
	if err != nil {
		return failed(err)
	}
	ruleless, err := store.KeyTablesWithoutRule(ctx, conn)
	if err != nil {
		return failed(err)
	}
	validated, gone := 0, 0
	for _, check := range checks {
		state := "no check yet"
		switch {
		case check.Gone:
			state = "passed over, because the database no longer has it"
			gone++
		case check.Validated:
			state = "check validated"
			validated++
		case check.Stands:
			state = "check holds new rows, not validated"
		case check.OtherRule:
			state = "check of another release, which the next start replaces"
		}
		if each || check.Gone {
			fmt.Fprintf(stdout, "key-fill checks: %s: %s\n", check.Table, state)
		}
	}
	fmt.Fprintf(stdout, "key-fill checks: %d of %d tables have their check validated, %d are gone\n", validated, len(checks), gone)
	sayWithoutRule(ruleless, len(checks), each, stdout)
	open := openTables(checks)
	switch {
	case len(open) != 0:
		fmt.Fprintf(stdout, "key-fill checks: the next start of `envoy-dispatch key-fill add-checks` begins with %s\n", open[0])
		return keyFillNotYet
	case len(ruleless) != 0:
		return 1
	}
	return 0
}

func openTables(checks []store.KeyCheck) []string {
	var open []string
	for _, check := range checks {
		if check.Open() {
			open = append(open, check.Table)
		}
	}
	return open
}

func sayWithoutRule(ruleless []string, ruled int, each bool, stdout io.Writer) {
	if len(ruleless) == 0 {
		return
	}
	names := ", and `envoy-dispatch key-fill checks` names them"
	if each {
		names = ": " + strings.Join(ruleless, ", ")
	}
	fmt.Fprintf(stdout, "key-fill checks: %d of %d tables have no active rule in this release, so they get no check yet%s\n", len(ruleless), len(ruleless)+ruled, names)
}

func (checking keyChecking) connect(ctx context.Context, databaseURL string) (*pgx.Conn, []store.KeyCheck, error) {
	conn, err := connectForKeyFill(ctx, databaseURL, "add-checks", checking.lock, `set statement_timeout = 0; set row_security = off`)
	if err != nil {
		return nil, nil, err
	}
	state, err := store.ReplicaState(ctx, conn)
	if err == nil && state != "" {
		err = fmt.Errorf("this is %s, and a check is added on the primary", state)
	}
	var checks []store.KeyCheck
	if err == nil {
		checks, err = store.KeyChecks(ctx, conn)
	}
	if err != nil {
		return nil, nil, errors.Join(err, conn.Close(context.WithoutCancel(ctx)))
	}
	return conn, checks, nil
}

func (checking keyChecking) run(ctx context.Context, databaseURL string, stdout, stderr io.Writer) int {
	refused := func(err error) int {
		fmt.Fprintf(stderr, "key-fill add-checks: nothing is changed: %v\n", err)
		return keyFillRefusalCode(err)
	}
	if !checking.counting.lasts {
		_ = refused(errors.New("a server of this release can still store a row with a wrong key after the count (requestsCarryTheirViewer in key_fill_count.go)"))
		return keyFillNotLasting
	}
	conn, checks, err := checking.connect(ctx, databaseURL)
	if err != nil {
		return refused(err)
	}
	ruleless, err := store.KeyTablesWithoutRule(ctx, conn)
	counting := checking.counting
	if counting.only = openTables(checks); err == nil && len(counting.only) != 0 {
		err = keyCounting{}.requireEndedFill(ctx, conn)
	}
	if err = errors.Join(err, conn.Close(context.WithoutCancel(ctx))); err != nil {
		return refused(err)
	}
	sayWithoutRule(ruleless, len(checks), false, stdout)
	if len(counting.only) != 0 {
		if code := counting.run(ctx, databaseURL, stdout, stderr); code != 0 {
			fmt.Fprintln(stderr, "key-fill add-checks: nothing is changed, because the count does not end with 0")
			return code
		}
	}
	if conn, checks, err = checking.connect(ctx, databaseURL); err != nil {
		return refused(err)
	}
	defer conn.Close(context.WithoutCancel(ctx))
	for index, check := range checks {
		if !check.Open() || !slices.Contains(counting.only, check.Table) {
			continue
		}
		fmt.Fprintf(stdout, "key-fill add-checks: table %d of %d, %s\n", index+1, len(checks), check.Table)
		began := checking.counting.clock.Now()
		switch err := checking.hold(ctx, conn, check, stdout); {
		case errors.Is(err, store.ErrKeyTableGone):
			fmt.Fprintf(stdout, "key-fill add-checks: %s: passed over, because the database no longer has it\n", check.Table)
		case err != nil:
			fmt.Fprintf(stderr, "key-fill add-checks: ends at %s: %v. What is validated stays\n", check.Table, err)
			if errors.As(err, new(incompleteRows)) {
				fmt.Fprintf(stderr, "key-fill add-checks: find out why a writer left the keys out. Then this gives the rows the keys of their sources, and the next start goes on: %s\n", check.RepairSQL())
			}
			reportKeyChecks(ctx, conn, false, stdout, stderr)
			return keyFillRefusalCode(err)
		default:
			fmt.Fprintf(stdout, "key-fill add-checks: %s: check validated, in %s\n", check.Table, checking.counting.clock.Now().Sub(began).Round(time.Millisecond))
		}
	}
	return reportKeyChecks(ctx, conn, false, stdout, stderr)
}

func (checking keyChecking) hold(ctx context.Context, conn *pgx.Conn, check store.KeyCheck, stdout io.Writer) error {
	counting := checking.counting
	counting.only = []string{check.Table}
	if err := counting.requireSameServers(ctx, conn); err != nil {
		return err
	}
	complete := func(stands bool) error {
		return checking.patiently(ctx, check.Table, func() error {
			rows, err := check.Broken(ctx, conn)
			if err == nil && rows != 0 {
				err = incompleteRows{rows, stands}
			}
			return err
		})
	}
	if err := complete(check.Stands); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "key-fill add-checks: %s: no row without complete keys\n", check.Table)
	if !check.Stands {
		if err := checking.patiently(ctx, check.Table, func() error { return check.Add(ctx, conn, checking.lock) }); err != nil {
			return err
		}
	}
	err := checking.patiently(ctx, check.Table, func() error { return check.Validate(ctx, conn) })
	if store.ReadSQLState(err).Is(pgerrcode.CheckViolation) {
		return errors.Join(complete(true), err)
	}
	return err
}

func (checking keyChecking) patiently(ctx context.Context, table string, send func() error) error {
	clock := checking.counting.clock
	for began := clock.Now(); ; {
		err := send()
		if !store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable, pgerrcode.QueryCanceled) || ctx.Err() != nil {
			return err
		}
		if clock.Now().Sub(began) >= checking.limit {
			return notYet{fmt.Errorf("another transaction holds %s: %w", table, err)}
		}
		if err := clock.Sleep(ctx, checking.pause); err != nil {
			return err
		}
	}
}
