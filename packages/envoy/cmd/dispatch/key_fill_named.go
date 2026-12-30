package main

import (
	"context"
	"fmt"
	"io"
	"strings"
)

const keyNamesPage = 2000

// keyFillNamed prints what Store.SearchKeysByNames finds. It answers 0 only when every table was read to its end and no row
// lacks the project of an item that it names.
func keyFillNamed(ctx context.Context, databaseURL string, stdout, stderr io.Writer) int {
	database, ok := openMigratedWithoutBlockSchema(ctx, "key-fill", databaseURL, stderr)
	if !ok {
		return 1
	}
	defer database.Pool.Close()
	left, err := database.KeyFillsLeft(ctx)
	if err != nil {
		fmt.Fprintf(stderr, "key-fill: %v\n", err)
		return 1
	}
	if len(left) != 0 {
		fmt.Fprintf(stderr, "key-fill: nothing was searched, because %s\n", strings.Join(left, "; "))
		return keyFillNotYet
	}
	report, err := database.SearchKeysByNames(ctx, keyNamesPage)
	if err != nil {
		fmt.Fprintf(stderr, "key-fill: %v\n", err)
		return 1
	}
	rows, named, unread, wrong := 0, 0, 0, 0
	for _, table := range report.Tables {
		rows += table.Rows
		named += table.Named
		estimate := "PostgreSQL has not counted the table"
		if table.Estimate >= 0 {
			estimate = fmt.Sprintf("PostgreSQL expects %d", table.Estimate)
		}
		fmt.Fprintf(stdout, "%s: %d rows read (%s), %d name an item of a project, %d of them one of another project than their own\n",
			table.Table, table.Rows, estimate, table.Named, table.Elsewhere)
		for _, place := range table.Wrong {
			wrong++
			fmt.Fprintf(stdout, "WRONG %s %s (%s): %d rows lack the project of what they name there, such as %s, which lacks %s\n",
				table.Table, place.Place, place.Kind, place.Rows, strings.Join(place.Keys, ", "), strings.Join(place.Lacks, ", "))
		}
		if table.Unread != "" {
			unread++
			fmt.Fprintf(stdout, "NOT READ %s: %s\n", table.Table, table.Unread)
		}
	}
	if open := report.Unproven(); len(open) != 0 {
		fmt.Fprintf(stdout, "no row of these tables names an item of another project, so the search says nothing about them: %s\n", strings.Join(open, ", "))
	}
	fmt.Fprintf(stdout, "key-fill: %d rows of %d tables read, %d places with wrong keys, %d tables not read to their end\n", rows, len(report.Tables), wrong, unread)
	if named == 0 {
		fmt.Fprintln(stderr, "key-fill: no row names an item of a project, so nothing is proven")
		return 1
	}
	if !report.Clean() {
		return 1
	}
	return 0
}
