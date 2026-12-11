// Command dispatch-migration-locks runs each forward migration a change adds to Dispatch's store on
// its merge base's schema while sessions hold the locks the newest release's reads and writes take,
// and judges the migration's locks by four rules:
//
//	dispatch-migration-locks check --database-url <server URL> [--repository <dir>] [--summary <file>]
//	dispatch-migration-locks apply --set <dir> [--database-url <database URL>] [--index-build-timeout <duration>]
//
// check computes the base, the merge base of HEAD and origin/main (on a pull request and in a merge
// group alike), and the forward migrations HEAD adds to packages/envoy/internal/dispatch/store/
// migrations since it, in version order. With none, it says so and passes without opening a
// database. Otherwise it names the newest release (scripts/build-dispatch-build.sh
// --previous-release --resolve), applies every migration file of the base, read from the base
// commit, to an empty PostgreSQL 18 database through store.MigrateSet, as setup whose locks are
// never judged, and judges each added migration in turn, on file copies of that schema with the
// added migrations before it applied:
//
//   - one table: no transaction holds or waits for SHARE or stronger on more than one existing
//     table the release uses, or writes or locks rows of more than one, its fills' and its tables'
//     triggers' rows included; a table the transaction creates does not count;
//   - the tables every page reads: no ACCESS EXCLUSIVE, requested or held, on a relation of
//     every_page_tables.json;
//   - the read bound, in two verdicts: no reader probe waits past its request's lock bound plus
//     500 ms, and no lock that blocks a release's reads or writes is held more than 500 ms from its
//     grant (bracketed between observations every 10 ms) to the end of its transaction;
//   - the write bound: no request that blocks writers runs under an unknown, zero or above-500 ms
//     lock bound, and no writer probe waits past 500 ms.
//
// Relation selection keeps all potential foreign-key dependencies. Static row counting excludes
// only automatic FK paths a plain top-level UPDATE's assigned columns cannot activate. Triggers,
// rules, generated columns, schema changes and unknown operations retain conservative row
// evidence, even where empty tables fire no row trigger. Observed ROW SHARE and ROW EXCLUSIVE
// locks still count. The retry proof prefers a relation named by top-level SQL over an
// inventory-only neighbor, retaining physical sequence blockers and the called-code fallback.
//
// Each existing relation the migration touches and the release's code reaches gets a holder run, a
// READ COMMITTED reader holding ACCESS SHARE and writer holding ROW EXCLUSIVE before the migration
// starts, and an unheld run, each in a fresh apply child. With a session holding a lock through
// every attempt, the check also proves at least three distinct target attempts and every further
// attempt the shared production retry budget allows, through the runner's terminal budget refusal.
// It names each attempt's phase (the runner's first lock, before any migration SQL is sent; the
// migration's SQL; a concurrent build; or a concurrent drop), effective bound, spent and remaining
// budget, elapsed wall time, failed exit, and no partial row, then requires a fresh ordinary process
// to run the migration's SQL and commit it on that same database after holder release.
// It reads nothing of any production deployment: production can lag the base, drift from it or
// serve another build, which stay the rollout's checks.
//
// apply opens the store on the database the URL names (default: $DISPATCH_MIGRATION_LOCKS_DATABASE_URL)
// and calls store.MigrateSet on the set in <dir>/migrations, logging as JSON to standard error. Its
// --index-build-timeout is the concurrent-index retry proof's per-invocation option alone.
// Invalid command words and flag values are never printed because they can contain a database URL.
//
// Exit codes: 0 every added migration passed, or none was added; 1 a rule failed or a migration
// failed for another reason, naming it; 2 the check could not be taken.
package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"regexp"
	"strings"
	"syscall"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

const usage = `usage:
  dispatch-migration-locks check --database-url <server URL> [--repository <dir>] [--summary <file>]
  dispatch-migration-locks apply --set <dir> [--database-url <database URL>] [--index-build-timeout <duration>]`

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	switch args[0] {
	case "check":
		return runCheck(ctx, args[1:], stdout, stderr)
	case "apply":
		return runApply(ctx, args[1:], stderr)
	}
	fmt.Fprintf(stderr, "dispatch-migration-locks: unknown command. Expected check or apply.\n%s\n", usage)
	return 2
}

func runCheck(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("check", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	databaseURL := flags.String("database-url", "", "a PostgreSQL 18 server's URL, on which the check makes and drops databases of its own; unused where the change adds no migration")
	repository := flags.String("repository", ".", "a directory of the checkout to check")
	summary := flags.String("summary", "", "a file the summary is appended to as Markdown, such as $GITHUB_STEP_SUMMARY")
	if err := flags.Parse(args); err != nil {
		if !errors.Is(err, flag.ErrHelp) {
			fmt.Fprintf(stderr, "dispatch-migration-locks: %s. The argument is not printed because it can contain a database URL.\n", flagRefusal(err))
		}
		flags.SetOutput(stderr)
		fmt.Fprintln(stderr, usage)
		flags.PrintDefaults()
		return 2
	}
	if flags.NArg() != 0 {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	list, err := readEveryPageList(everyPageTablesJSON)
	if err != nil {
		fmt.Fprintf(stderr, "dispatch-migration-locks: %v\n", err)
		return 2
	}
	binary, err := os.Executable()
	if err != nil {
		fmt.Fprintf(stderr, "dispatch-migration-locks: find this program to start its apply children: %v\n", err)
		return 2
	}
	var text bytes.Buffer
	c := &checker{repository: *repository, databaseURL: *databaseURL, applyBinary: binary,
		runnerTimeout: pgmigrate.LockTimeout, out: io.MultiWriter(stdout, &text), list: list}
	passed, err := c.check(ctx)
	code := 0
	switch {
	case err != nil:
		c.say("dispatch-migration-locks: the check could not be taken: %v", err)
		code = 2
	case !passed:
		code = 1
	}
	if *summary != "" {
		if err := appendTo(*summary, text.Bytes()); err != nil {
			fmt.Fprintf(stderr, "dispatch-migration-locks: write the summary: %v\n", err)
			if code == 0 {
				code = 2
			}
		}
	}
	return code
}

// flagRefusal follows dispatch-seed's flag diagnostics: name the flag, never its refused value.
// A pasted URL can occupy the flag name too, so only flagNameShape names are printed.
func flagRefusal(err error) string {
	text := err.Error()
	if strings.HasPrefix(text, "invalid value ") || strings.HasPrefix(text, "invalid boolean value ") {
		at := strings.LastIndex(text, " for flag -")
		skip := len(" for flag -")
		if at < 0 {
			at, skip = strings.LastIndex(text, " for -"), len(" for -")
		}
		if at >= 0 {
			name, _, _ := strings.Cut(text[at+skip:], ":")
			if flagNameShape.MatchString(name) {
				return "-" + name + " was given a value it cannot read"
			}
		}
		return "a flag was given a value it cannot read"
	}
	for prefix, why := range map[string]string{
		"flag needs an argument: ":        "needs a value, and none follows it",
		"flag provided but not defined: ": "is no flag dispatch-migration-locks takes",
		"bad flag syntax: ":               "has no flag's syntax",
	} {
		if word, ok := strings.CutPrefix(text, prefix); ok {
			dashes := word[:len(word)-len(strings.TrimLeft(word, "-"))]
			name, _, _ := strings.Cut(strings.TrimLeft(word, "-"), "=")
			if flagNameShape.MatchString(name) {
				return fmt.Sprintf("%q %s", dashes+name, why)
			}
			return "an argument beginning with \"-\" " + why
		}
	}
	return "an argument cannot be read as a flag"
}

// flagNameShape is a letter followed by letters, digits or dashes.
var flagNameShape = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9-]*$`)

// appendTo appends the output to path as one Markdown block under the job's heading.
func appendTo(path string, text []byte) error {
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(file, "## dispatch-migration-locks\n\n```text\n%s```\n", text)
	return errors.Join(err, file.Close())
}

func runApply(ctx context.Context, args []string, stderr io.Writer) int {
	flags := flag.NewFlagSet("apply", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	set := flags.String("set", "", "a directory whose migrations/ holds the set to apply")
	databaseURL := flags.String("database-url", "", "the database's URL (default: $"+childURLVariable+")")
	indexBuildTimeout := flags.Duration("index-build-timeout", 0, "a concurrent index build's or drop's lock bound for this invocation alone; zero keeps production's")
	if err := flags.Parse(args); err != nil {
		if !errors.Is(err, flag.ErrHelp) {
			fmt.Fprintf(stderr, "dispatch-migration-locks: %s. The argument is not printed because it can contain a database URL.\n", flagRefusal(err))
		}
		flags.SetOutput(stderr)
		fmt.Fprintln(stderr, usage)
		flags.PrintDefaults()
		return 2
	}
	if *databaseURL == "" {
		*databaseURL = os.Getenv(childURLVariable)
	}
	if *set == "" || *databaseURL == "" || flags.NArg() != 0 {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	slog.SetDefault(slog.New(slog.NewJSONHandler(stderr, nil)))
	database, err := store.Open(ctx, *databaseURL)
	if err != nil {
		slog.Error(applyFailed, "error", err.Error())
		return 1
	}
	defer database.Pool.Close()
	slog.Info("dispatch-migration-locks: apply", "set", *set, "index_build_timeout", indexBuildTimeout.String())
	if err := database.MigrateSet(ctx, os.DirFS(*set), store.MigrateOptions{IndexBuildTimeout: *indexBuildTimeout}); err != nil {
		slog.Error(applyFailed, "error", err.Error())
		return 1
	}
	slog.Info("dispatch-migration-locks: applied")
	return 0
}
