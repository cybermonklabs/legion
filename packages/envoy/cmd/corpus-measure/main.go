//go:build testhooks

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime/pprof"
	"strings"
	"syscall"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/pgdsn"
)

func main() {
	if directory := os.Getenv("BUILD_WORKING_DIRECTORY"); directory != "" {
		if err := os.Chdir(directory); err != nil {
			fmt.Fprintf(os.Stderr, "corpus-measure: enter caller's working directory: %v\n", err)
			os.Exit(1)
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	if err != nil && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintf(os.Stderr, "corpus-measure: %v\n", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, out, diagnostics io.Writer) error {
	operation := "search-latency"
	if len(args) > 0 {
		operation, args = args[0], args[1:]
	}
	flags := flag.NewFlagSet(operation, flag.ContinueOnError)
	// The flag package can include a rejected argument in its diagnostic.
	flags.SetOutput(io.Discard)
	flags.Usage = func() {
		fmt.Fprintf(diagnostics, "usage: corpus-measure %s [flags]\n", operation)
		flags.SetOutput(diagnostics)
		flags.PrintDefaults()
		flags.SetOutput(io.Discard)
	}
	switch operation {
	case "search-latency":
		databaseURL := flags.String("database-url", "", "PostgreSQL URL of a restored corpus copy (scripts/corpus-copy.sh)")
		if err := parseFlags(flags, args); err != nil {
			return err
		}
		if *databaseURL == "" {
			return errors.New("search-latency requires --database-url pointing to a restored corpus copy (scripts/corpus-copy.sh)")
		}
		return measureSearchLatency(ctx, out, *databaseURL)
	case "search-split-script":
		directory := flags.String("corpus", "", "directory to write scripts to and read subjects.json from")
		fixtureURL := flags.String("fixture-database-url", "", "PostgreSQL URL of a disposable database for preparing statements")
		databaseURL := flags.String("database-url", "", "optional PostgreSQL URL of the measured seeded database, to compare subjects")
		passOver := flags.String("pass-over", "", "comma-separated words to exclude when selecting subjects")
		runs := flags.Int("runs", 5, "odd number of runs per side, at least 3")
		if err := parseFlags(flags, args); err != nil {
			return err
		}
		if *directory == "" {
			return errors.New("search-split-script requires --corpus naming the split scripts directory")
		}
		return api.WriteSearchSplit(ctx, out, *directory, *fixtureURL, *databaseURL, *passOver, *runs)
	case "search-split-report":
		directory := flags.String("corpus", "", "directory holding split.json and the captured plans")
		if err := parseFlags(flags, args); err != nil {
			return err
		}
		if *directory == "" {
			return errors.New("search-split-report requires --corpus naming the directory holding split.json and plans")
		}
		return api.ReportSearchSplit(ctx, out, *directory)
	case "statement-timings", "related-terms-refresh", "browser-list-corpus", "thread-pages", "legion-live", "as-of-cost", "dismissed-scale":
		var databaseHelp string
		switch operation {
		case "statement-timings", "related-terms-refresh":
			databaseHelp = "disposable PostgreSQL database seeded by dispatch-seed"
		case "browser-list-corpus", "thread-pages":
			databaseHelp = "empty disposable PostgreSQL database to seed"
		case "legion-live", "dismissed-scale":
			databaseHelp = "disposable PostgreSQL server on which the login can create databases"
		case "as-of-cost":
			databaseHelp = "disposable PostgreSQL database holding the copied event log in corpus.events"
		}
		databaseURL := flags.String("database-url", "", databaseHelp)
		if err := parseFlags(flags, args); err != nil {
			return err
		}
		if *databaseURL == "" {
			return fmt.Errorf("%s requires --database-url: %s", operation, databaseHelp)
		}
		switch operation {
		case "statement-timings":
			return api.MeasureStatementTimings(ctx, out, *databaseURL)
		case "related-terms-refresh":
			return api.MeasureRelatedTermsRefresh(ctx, out, *databaseURL)
		case "browser-list-corpus":
			return api.RunBrowserListCorpus(ctx, out, *databaseURL)
		case "thread-pages":
			return api.RunThreadPages(ctx, out, *databaseURL)
		case "legion-live":
			return api.MeasureLegionLive(ctx, out, *databaseURL)
		case "dismissed-scale":
			return api.MeasureDismissedScale(ctx, out, *databaseURL)
		default: // as-of-cost
			return api.MeasureAsOfCost(ctx, out, *databaseURL)
		}
	case "as-of-meaning-cost":
		databaseURL := flags.String("database-url", "", "empty PostgreSQL database on a server with pgvector")
		var options api.AsOfMeaningCostOptions
		flags.Float64Var(&options.Scale, "scale", 1, "synthetic corpus size as a fraction of production")
		flags.StringVar(&options.MaintenanceWorkMem, "maintenance-work-mem", "1GB", "PostgreSQL maintenance memory setting")
		flags.IntVar(&options.Workers, "workers", 2, "parallel maintenance workers")
		flags.StringVar(&options.Query, "query", "", "one search query (default: all)")
		flags.StringVar(&options.Cut, "cut", "", "present, newest, or an RFC 3339 time (default: all)")
		if err := parseFlags(flags, args); err != nil {
			return err
		}
		if *databaseURL == "" {
			return errors.New("as-of-meaning-cost requires --database-url naming an empty PostgreSQL database with pgvector")
		}
		return api.MeasureAsOfMeaningCost(ctx, out, *databaseURL, options)
	case "legion-capture", "related-recall", "related-check-latency", "near-copy-replay":
		databaseURL := flags.String("database-url", "", "PostgreSQL URL of a scratch database on a disposable server")
		corpus := flags.String("corpus", "", "path to the captured state or exported corpus")
		var loadOpen, requireNoLoss bool
		var issue, duplicates string
		switch operation {
		case "related-recall", "related-check-latency":
			flags.BoolVar(&loadOpen, "load-open", false, "load all issues as open, including closed issues")
			if operation == "related-recall" {
				flags.BoolVar(&requireNoLoss, "require-no-loss", false, "fail if the check lists fewer targets than the old query")
			} else {
				flags.StringVar(&issue, "issue", "", "key of the issue in the corpus to time")
			}
		case "near-copy-replay":
			flags.StringVar(&duplicates, "duplicates", "", "comma-separated additional known duplicate issue keys")
		}
		if err := parseFlags(flags, args); err != nil {
			return err
		}
		if *databaseURL == "" || *corpus == "" {
			return fmt.Errorf("%s requires both --database-url and --corpus", operation)
		}
		switch operation {
		case "legion-capture":
			return api.MeasureLegionCapture(ctx, out, *databaseURL, *corpus)
		case "related-recall":
			return api.MeasureRelatedRecall(ctx, out, *databaseURL, *corpus, loadOpen, requireNoLoss)
		case "related-check-latency":
			if issue == "" {
				return errors.New("related-check-latency requires --issue naming a key in the recall corpus")
			}
			return api.MeasureRelatedCheckLatency(ctx, out, *databaseURL, *corpus, issue, loadOpen)
		default: // near-copy-replay
			var marked []string
			if duplicates != "" {
				marked = strings.FieldsFunc(duplicates, func(r rune) bool { return r == ',' })
			}
			return api.MeasureNearCopyReplay(ctx, out, *databaseURL, *corpus, marked)
		}
	case "search-origin-capture":
		databaseURL := flags.String("database-url", "", "PostgreSQL URL on a disposable server; login must be able to create a database")
		corpus := flags.String("corpus", "", "directory holding cases.json and its named fixtures")
		destination := flags.String("output", "", "JSON file to write (use a separate file from the pinned baseline)")
		base := flags.String("base", "", "declared pinned baseline commit")
		if err := parseFlags(flags, args); err != nil {
			return err
		}
		if *databaseURL == "" || *corpus == "" || *destination == "" || *base == "" {
			return errors.New("search-origin-capture requires --database-url, --corpus, --output, and --base")
		}
		return api.CaptureSearchOrigins(ctx, out, *databaseURL, *corpus, *destination, *base)
	case "expert-press":
		databaseURL := flags.String("database-url", "", "PostgreSQL URL of a private expert-press clone")
		scale := flags.String("scale", "", "seed scale: 1 or 0.001")
		responseDir := flags.String("response-dir", "", "private directory to save raw responses (default: disabled)")
		if err := parseFlags(flags, args); err != nil {
			return err
		}
		if *databaseURL == "" || *scale == "" {
			return errors.New("expert-press requires --database-url for a private clone and --scale of 1 or 0.001")
		}
		return api.MeasureExpertPress(ctx, out, *databaseURL, *scale, *responseDir, os.Getenv("PGSERVICE") != "")
	case "inbox-speed":
		databaseURL := flags.String("database-url", "", "PostgreSQL URL of the private dispatch_press_trace clone")
		scale := flags.String("scale", "", "seed scale: 1 or 0.001")
		cpuProfile := flags.String("cpu-profile", "", "new file to write a CPU profile with reads labeled by arm")
		if err := parseFlags(flags, args); err != nil {
			return err
		}
		if *databaseURL == "" || *scale == "" {
			return errors.New("inbox-speed requires --database-url for a private clone and --scale of 1 or 0.001")
		}
		if os.Getenv("PGSERVICE") != "" {
			return errors.New("unset PGSERVICE before timing the private clone")
		}
		if *cpuProfile == "" {
			return api.MeasureMeInboxSpeed(ctx, out, *databaseURL, *scale)
		}
		profile, err := os.OpenFile(*cpuProfile, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return fmt.Errorf("create the CPU profile: %w", err)
		}
		if err := pprof.StartCPUProfile(profile); err != nil {
			return errors.Join(fmt.Errorf("start CPU profiling: %w", err), profile.Close())
		}
		err = api.MeasureMeInboxSpeed(ctx, out, *databaseURL, *scale)
		pprof.StopCPUProfile()
		return errors.Join(err, profile.Close())
	case "--help", "-help", "-h":
		fmt.Fprintln(out, `usage: corpus-measure <operation> [flags]

Operations:
  search-latency            measure search on a restored copy
  search-split-script       write the SQL that explains the parts of search
  search-split-report       read and compare the saved search plans
  statement-timings         compare current statements with frozen baselines
  related-terms-refresh     measure the related-term statistics refresh
  related-recall            compare duplicate recall with the old search
  related-check-latency     measure the related-item check on the recall corpus
  near-copy-replay          replay the near-copy refusal on issue history
  as-of-cost                measure past-time reads on a copy of an event log
  as-of-meaning-cost        measure past-time meaning search on synthetic data
  legion-live               time the live view of an issue's Legion state
  legion-capture            compare issue reads with captured daemon state
  thread-pages              measure the first thread pages on the largest issues
  browser-list-corpus       seed the priority-list corpus for the browser lab
  search-origin-capture     record the inputs and outputs of search snippets
  expert-press              trace routes on a private clone of the expert-press seed
  inbox-speed               compare Inbox read latency and payload size on a private clone
  dismissed-scale           measure Inbox reads on three dismissal corpora

Run corpus-measure <operation> --help for its flags.`)
		return nil
	default:
		return errors.New("unknown operation; run corpus-measure --help")
	}
}

func parseFlags(flags *flag.FlagSet, args []string) error {
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return err
		}
		return errors.New(pgdsn.FlagRefusal(flags.Name(), err))
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("%s: unexpected positional argument; run with --help", flags.Name())
	}
	for _, name := range []string{"database-url", "fixture-database-url"} {
		if option := flags.Lookup(name); option != nil && option.Value.String() != "" {
			if err := pgdsn.CheckFlag("--"+name, option.Value.String()); err != nil {
				return err
			}
		}
	}
	return nil
}
