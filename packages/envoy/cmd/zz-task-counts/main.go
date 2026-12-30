// Command zz-task-counts writes the count of tasks that the server itself makes of each issue's
// primary document, in one read-only snapshot. It changes nothing and starts no worker.
package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"os"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

func main() {
	dsn := flag.String("dsn", "", "the database")
	out := flag.String("out", "", "a file for key, version, done and total of each issue, by tabs")
	stored := flag.Bool("stored", false, "compare what the database stores with the counts, and fail where one differs")
	flag.Parse()
	if err := run(context.Background(), *dsn, *out, *stored); err != nil {
		fmt.Println("SERVER COUNTS FAIL:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, dsn, out string, stored bool) error {
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(ctx) }()
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var file *os.File
	var lines *bufio.Writer
	if out != "" {
		if file, err = os.Create(out); err != nil {
			return err
		}
		lines = bufio.NewWriter(file)
	}
	var issues, documents, tasks, unread, unlike, drift int
	var longest docs.ZZTaskCount
	var first string
	if err := docs.ZZTaskCounts(ctx, tx, func(one docs.ZZTaskCount) error {
		issues++
		if one.Bytes > 0 {
			documents++
		}
		if one.Total > 0 {
			tasks++
		}
		if one.Unread != nil {
			unread++
		}
		if one.Bytes > longest.Bytes {
			longest = one
		}
		if one.Drift {
			drift++
		}
		same := func(kept *int, want int) bool { return kept != nil && *kept == want }
		if !same(one.StoredVersion, one.Version) || !same(one.StoredDone, one.Done) || !same(one.StoredTotal, one.Total) {
			if unlike++; first == "" {
				first = one.Key
			}
		}
		if lines == nil {
			return nil
		}
		_, err := fmt.Fprintf(lines, "%s\t%d\t%d\t%d\n", one.Key, one.Version, one.Done, one.Total)
		return err
	}); err != nil {
		return err
	}
	if lines != nil {
		if err := lines.Flush(); err != nil {
			return err
		}
		if err := file.Close(); err != nil {
			return err
		}
	}
	fmt.Printf("SERVER COUNTS rule %s | %d issues, %d with a text, %d with a task, %d that the server cannot read | the longest text is of %s: %d bytes, version %d, %d of %d done | stored: %d unlike the server's count, %d that the server would count again\n",
		docs.TaskProgressRule, issues, documents, tasks, unread, longest.Key, longest.Bytes, longest.Version, longest.Done, longest.Total, unlike, drift)
	if stored && (issues > 0 || unlike > 0 || drift > 0) {
		return fmt.Errorf("%d stored counts differ, the first of %s, and the server would count %d again", unlike, first, drift)
	}
	return nil
}
