package main

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// keyCensusUsage is what `envoy-dispatch key-census` prints for arguments it cannot take.
const keyCensusUsage = "key-census: read every key fill's table with `envoy-dispatch key-census`, or count rows with `envoy-dispatch key-census --count <table>…`"

// keyCensus runs `envoy-dispatch key-census`: for each table a key fill keys (store.KeyCensus), the
// rows whose key and owner are both null or whose key is not its parent's, and when its fill
// finished. It exits 0 when no table holds such a row and every fill is done, 1 when one does or one
// is not, or when the database cannot be read, and 2 for arguments it cannot take. With `--count
// <table>…` it prints each table's row count instead and exits 0.
//
// It writes nothing: a database whose migrations this build has not all applied is refused, since
// applying them is a write (store.CheckVersions). It reads as the server's login, which owns every
// table and which row security does not hold, so no policy filters what it counts, before or after
// the read login's policies.
func keyCensus(ctx context.Context, args []string, databaseURL string, stdout, stderr io.Writer) int {
	var counted []string
	switch {
	case len(args) == 0:
	case args[0] == "--count" && len(args) > 1:
		counted = args[1:]
	default:
		fmt.Fprintln(stderr, keyCensusUsage)
		return 2
	}
	if strings.TrimSpace(databaseURL) == "" {
		fmt.Fprintln(stderr, "key-census: DATABASE_URL is required")
		return 1
	}
	check, err := store.CheckVersions(ctx, databaseURL)
	if err != nil {
		fmt.Fprintf(stderr, "key-census: read which migrations the database has still to apply: %v\n", err)
		return 1
	}
	if len(check.Pending) > 0 {
		fmt.Fprintf(stderr, "key-census: the database has %s still to apply; boot a server of this build first\n", strings.Join(check.Pending, ", "))
		return 1
	}
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		fmt.Fprintf(stderr, "key-census: open database: %v\n", err)
		return 1
	}
	defer database.Pool.Close()

	if counted != nil {
		counts, err := store.TableRowCounts(ctx, database.Pool, counted)
		if err != nil {
			fmt.Fprintf(stderr, "key-census: %v\n", err)
			return 1
		}
		for _, table := range counted {
			fmt.Fprintf(stdout, "%s\t%d\n", table, counts[table])
		}
		return 0
	}

	census, err := store.KeyCensus(ctx, database.Pool)
	if err != nil {
		fmt.Fprintf(stderr, "key-census: %v\n", err)
		return 1
	}
	status := 0
	fmt.Fprintln(stdout, "table\tunkeyed\tdone_at")
	for _, row := range census {
		unkeyed, doneAt := "-", "not done"
		if row.Checked {
			unkeyed = fmt.Sprint(row.Rows)
			if row.Rows != 0 {
				status = 1
			}
		}
		if row.DoneAt != nil {
			doneAt = row.DoneAt.UTC().Format(time.RFC3339)
		} else {
			status = 1
		}
		fmt.Fprintf(stdout, "%s\t%s\t%s\n", row.Table, unkeyed, doneAt)
	}
	return status
}
