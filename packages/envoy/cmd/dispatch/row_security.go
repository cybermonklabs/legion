package main

import (
	"context"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

const rowSecurityUsage = "row-security: turn the row policies on for requests with `envoy-dispatch row-security on`, " +
	"off with `envoy-dispatch row-security off`, and read how they stand with `envoy-dispatch row-security status`"

func rowSecurity(ctx context.Context, args []string, databaseURL, build string, stdout, stderr io.Writer) int {
	if len(args) != 1 || !slices.Contains([]string{"on", "off", "status"}, args[0]) {
		fmt.Fprintln(stderr, rowSecurityUsage)
		return 2
	}
	database, ok := openMigratedWithoutBlockSchema(ctx, "row-security", databaseURL, stderr)
	if !ok {
		return 1
	}
	defer database.Pool.Close()
	ctx = poolguard.WithTransactionTracking(ctx)
	var err error
	var refused bool
	switch args[0] {
	case "on":
		refused, err = turnRowSecurityOn(ctx, database, build, stdout, stderr)
	case "off":
		refused, err = turnRowSecurityOff(ctx, database, stdout, stderr)
	case "status":
		err = rowSecurityStatus(ctx, database, stdout)
	}
	if err != nil {
		fmt.Fprintf(stderr, "row-security: %v\n", err)
	}
	if err != nil || refused {
		return 1
	}
	return 0
}

func turnRowSecurityOn(ctx context.Context, database *store.Store, build string, stdout, stderr io.Writer) (refused bool, err error) {
	if err := store.RequireOneBuild(ctx, database.Pool, build); err != nil {
		return false, fmt.Errorf("row security stays as it is: %w", err)
	}
	since, missing, err := database.TurnRowSecurityOn(ctx)
	if err != nil {
		return false, err
	}
	if len(missing) > 0 {
		printReasons(stderr, "row-security: row security stays off, because", missing)
		return true, nil
	}
	fmt.Fprintf(stdout, "row-security: row security is on since %s\n", since.UTC().Format(time.RFC3339))
	return false, nil
}

func turnRowSecurityOff(ctx context.Context, database *store.Store, stdout, stderr io.Writer) (refused bool, err error) {
	limited, err := database.TurnRowSecurityOff(ctx)
	if err != nil {
		return false, err
	}
	if len(limited) > 0 {
		printReasons(stderr, "row-security: row security stays as it is, because", limited)
		return true, nil
	}
	fmt.Fprintln(stdout, "row-security: row security is off")
	return false, nil
}

var (
	byHandBeforeRowSecurity = []string{
		"each release that protects rows is in production",
		"what \"Row security switch\" in packages/envoy/internal/dispatch/store/README.md asks of the releases that are live",
		"each server that logged at its start that requests run as the tables' owner has started again since, and did not log it",
	}
	byHandBeforeALimitedPerson = []string{
		"with row security on, one complete pass of the check that reads every table with rules as a request reported in production the row that was planted for it, and no other, and the times of one busy hour stood beside those of the same hour before",
		"every pod of Dispatch that ran when row security went on has ended, in each of its deployments",
	}
	byHandBeforeAPrivateProject = []string{
		"the test that reads every route as a person outside a project has passed",
		"no pull request has text that was unread when the preparation began, and the counts of older sessions are 0",
		"the alerts on items that search cannot find are live, and search by meaning reads a private project of any size",
		"no name in the database holds the project's key",
		"the secrets broker's workflow entry of the project names a person who sees it",
		"copies of the event log outside Dispatch show no text and no writer while a project is private",
		"every server runs a release that takes no row which a migration made for a proof that an agent used Dispatch, and no image rollback goes back past it",
		"every message server runs a release that asks Dispatch whether anything is hidden",
		"every server runs a release that notes which projects a run of the command bar read, and keeps back a run without that note",
	}
)

func rowSecurityStatus(ctx context.Context, database *store.Store, stdout io.Writer) error {
	since, gaps, err := database.RowSecurityGaps(ctx)
	if err != nil {
		return err
	}
	if since == nil {
		fmt.Fprintln(stdout, "row-security: row security is off")
	} else {
		fmt.Fprintf(stdout, "row-security: row security is on since %s\n", since.UTC().Format(time.RFC3339))
	}
	if len(gaps) == 0 {
		fmt.Fprintln(stdout, "row-security: Dispatch finds nothing in the way of the first limited person")
	} else {
		printReasons(stdout, "row-security: before the first limited person, Dispatch finds open:", gaps)
	}
	printReasons(stdout, "row-security: Dispatch cannot check this, so a person has to before row security is turned on:", byHandBeforeRowSecurity)
	printReasons(stdout, "row-security: and this before the first limited person:", byHandBeforeALimitedPerson)
	printReasons(stdout, "row-security: and this before the first private project and the first limited person, whether or not row security is on:", byHandBeforeAPrivateProject)
	return nil
}

func printReasons(out io.Writer, head string, reasons []string) {
	fmt.Fprintln(out, head)
	for _, reason := range reasons {
		fmt.Fprintf(out, "  - %s\n", reason)
	}
}
