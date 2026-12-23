package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/pmezard/go-difflib/difflib"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/config"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/openapifiles"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
	"github.com/sjawhar/envoy/poolguard"
)

// subcommand is an argument envoy-dispatch takes in place of serving. run gets the arguments
// after the name and what the settings table read.
type subcommand struct {
	name string
	run  func(ctx context.Context, args []string, env settingValues, stdout, stderr io.Writer) int
}

// subcommands are every argument envoy-dispatch takes in place of serving: runSubcommand both
// dispatches on this table and names it, in this order, when it refuses an argument.
var subcommands = []subcommand{
	{"backfill-block-ids", func(ctx context.Context, _ []string, env settingValues, stdout, _ io.Writer) int {
		origins, err := rebuildRefsOrigins(env, loadServerURL(env))
		if err != nil {
			fmt.Fprintf(stdout, "backfill-block-ids: %v\n", err)
			return 1
		}
		return backfillBlockIDs(ctx, env.get("DATABASE_URL"), specRootsSetting(env), origins, stdout)
	}},
	{"backfill-anchor-blocks", func(ctx context.Context, _ []string, env settingValues, stdout, _ io.Writer) int {
		origins, err := rebuildRefsOrigins(env, loadServerURL(env))
		if err != nil {
			fmt.Fprintf(stdout, "backfill-anchor-blocks: %v\n", err)
			return 1
		}
		return backfillAnchorBlocks(ctx, env.get("DATABASE_URL"), specRootsSetting(env), origins, stdout)
	}},
	{"backfill-graph-store", func(ctx context.Context, _ []string, env settingValues, stdout, _ io.Writer) int {
		return backfillGraphStore(ctx, env.get("DATABASE_URL"), stdout)
	}},
	// kept for one release: decisions-step
	{"restore-answered-asks", func(ctx context.Context, args []string, env settingValues, stdout, stderr io.Writer) int {
		return runDecisionsStep(ctx, "restore-answered-asks", false, args, env, stdout, stderr)
	}},
	// kept for one release: decisions-step
	{"convert-decisions", func(ctx context.Context, args []string, env settingValues, stdout, stderr io.Writer) int {
		return runDecisionsStep(ctx, "convert-decisions", true, args, env, stdout, stderr)
	}},
	{"rebuild-refs", func(ctx context.Context, _ []string, env settingValues, stdout, _ io.Writer) int {
		serverURL := loadServerURL(env)
		origins, err := rebuildRefsOrigins(env, serverURL)
		if err != nil {
			fmt.Fprintf(stdout, "rebuild-refs: %v\n", err)
			return 1
		}
		return rebuildRefs(ctx, env.get("DATABASE_URL"), serverURL, origins, stdout)
	}},
	{"redeliver-webhooks", func(ctx context.Context, args []string, env settingValues, stdout, _ io.Writer) int {
		return redeliverWebhooks(ctx, args, env, stdout)
	}},
	{"census", func(ctx context.Context, args []string, env settingValues, stdout, stderr io.Writer) int {
		return census(ctx, args, env.get("DATABASE_URL"), stdout, stderr)
	}},
	{"versions", func(ctx context.Context, _ []string, env settingValues, stdout, stderr io.Writer) int {
		return versions(ctx, env.get("DATABASE_URL"), stdout, stderr)
	}},
	{"backfill-files", func(ctx context.Context, args []string, env settingValues, stdout, _ io.Writer) int {
		return backfillFiles(ctx, args, env.get("DATABASE_URL"), strings.TrimSpace(env.get("DISPATCH_FILE_STORE_BUCKET")), files.Open, stdout)
	}},
	{"lens-kind-add", func(ctx context.Context, args []string, env settingValues, stdout, stderr io.Writer) int {
		return lensKindAdd(ctx, args, env.get("DATABASE_URL"), stdout, stderr)
	}},
	{"premortem-convert", func(ctx context.Context, args []string, env settingValues, stdout, stderr io.Writer) int {
		return premortemConvert(ctx, args, env.get("DATABASE_URL"), stdout, stderr)
	}},
	{"keyword-versions-restore", func(ctx context.Context, args []string, env settingValues, stdout, _ io.Writer) int {
		return keywordVersionsRestore(ctx, args, env.get("DATABASE_URL"), stdout)
	}},
	{"history-floor-drain", func(ctx context.Context, args []string, env settingValues, stdout, _ io.Writer) int {
		return historyFloorDrain(ctx, args, env.get("DATABASE_URL"), stdout)
	}},
	{"issue-search-widen", func(ctx context.Context, args []string, env settingValues, stdout, _ io.Writer) int {
		return issueSearchWiden(ctx, args, env.get("DATABASE_URL"), stdout)
	}},
	{"document-search-rebuild", func(ctx context.Context, args []string, env settingValues, stdout, _ io.Writer) int {
		return documentSearchRebuild(ctx, args, env.get("DATABASE_URL"), stdout)
	}},
	{"search-items-restore", func(ctx context.Context, args []string, env settingValues, stdout, _ io.Writer) int {
		return searchItemsRestore(ctx, args, env.get("DATABASE_URL"), stdout)
	}},
	{"stored-order", func(ctx context.Context, args []string, env settingValues, stdout, _ io.Writer) int {
		return storedOrder(ctx, args, env.get("DATABASE_URL"), stdout)
	}},
	{"delivery-audit", func(ctx context.Context, args []string, env settingValues, stdout, stderr io.Writer) int {
		return deliveryAudit(ctx, args, env.get("DATABASE_URL"), stdout, stderr)
	}},
	{"project-owner", func(ctx context.Context, args []string, env settingValues, stdout, stderr io.Writer) int {
		return giveProject(ctx, args, env.get("DATABASE_URL"), stdout, stderr)
	}},
	{"issue-records", func(ctx context.Context, args []string, env settingValues, stdout, stderr io.Writer) int {
		return issueRecords(ctx, args, env.get("DATABASE_URL"), stdout, stderr)
	}},
	{"merge-window-tail", mergeWindowTail},
	{"long-transactions", longTransactions},
	{"production-hour", productionHour},
	{"serving-processes", servingProcesses},
	{"cause-paths", causePaths},
	{"settings", func(_ context.Context, _ []string, _ settingValues, stdout, stderr io.Writer) int {
		if err := writeSettings(stdout); err != nil {
			fmt.Fprintf(stderr, "settings: %v\n", err)
			return 1
		}
		return 0
	}},
	{"routes", func(_ context.Context, args []string, _ settingValues, stdout, stderr io.Writer) int {
		return writeRouteIndex(args, stdout, stderr)
	}},
	{"mounted-paths", func(_ context.Context, args []string, _ settingValues, stdout, stderr io.Writer) int {
		return writeMountedPaths(args, stdout, stderr)
	}},
	{"operating-limits", func(_ context.Context, args []string, _ settingValues, stdout, stderr io.Writer) int {
		return writeOperatingLimits(args, stdout, stderr)
	}},
	{"openapi", func(_ context.Context, args []string, _ settingValues, stdout, stderr io.Writer) int {
		return writeOpenAPIDocument(args, stdout, stderr)
	}},
}

func writeRegistry[T any](name, key string, args []string, rows func() []T, stdout, stderr io.Writer) int {
	if len(args) != 0 {
		fmt.Fprintf(stderr, "%s: unexpected argument %q\n", name, args[0])
		return 2
	}
	if err := json.NewEncoder(stdout).Encode(map[string][]T{key: rows()}); err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", name, err)
		return 1
	}
	return 0
}

// runSubcommand runs the subcommand args name and returns its exit code. A name it does not know
// is refused with exit 2 rather than falling through to the server: the server migrates the
// database at boot, so an unknown subcommand, such as one a deployment asks of an image that
// predates it, must get a refusal, never a boot that applies migrations.
func runSubcommand(ctx context.Context, args []string, env settingValues, stdout, stderr io.Writer) int {
	names := make([]string, len(subcommands))
	for i, sub := range subcommands {
		if sub.name == args[0] {
			return sub.run(ctx, args[1:], env, stdout, stderr)
		}
		names[i] = sub.name
	}
	fmt.Fprintf(stderr, "envoy-dispatch: unknown subcommand %q; the subcommands are %s, and envoy-dispatch with no argument serves\n", args[0], strings.Join(names, ", "))
	return 2
}

// writeRouteIndex runs `envoy-dispatch routes`: the body the route index of one version of the API
// answers, read from the table alone. With no flag it is GET /api/v1's; --version 2 is GET
// /api/v2's.
func writeRouteIndex(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("routes", flag.ContinueOnError)
	flags.SetOutput(stderr)
	version := flags.Int("version", 1, "the version of the API whose route index to print: 1 or 2")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() > 0 {
		fmt.Fprintf(stderr, "routes: unexpected argument %q; the one flag is --version\n", flags.Arg(0))
		return 2
	}
	if *version != 1 && *version != 2 {
		fmt.Fprintf(stderr, "routes: --version %d: the API's versions are 1 and 2\n", *version)
		return 2
	}
	if err := api.WriteRouteIndex(stdout, *version); err != nil {
		fmt.Fprintf(stderr, "routes: %v\n", err)
		return 1
	}
	return 0
}

// writeOpenAPIDocument emits each version's committed path/component entries and
// ignored JSON aggregate. --check compares the entries, detecting changed, missing
// and extra files without writing. --version selects one version; --out selects
// a complete document instead of entries (- writes stdout). An explicit --out
// with --check retains the complete-document comparison and unified diff.
func writeOpenAPIDocument(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("openapi", flag.ContinueOnError)
	flags.SetOutput(stderr)
	version := flags.Int("version", 0, "the version of the API whose document alone to write or check: 1 or 2; both where it is left out")
	out := flags.String("out", "", "write the --version document to this path instead of its entries (- for stdout); with --check, compare this file")
	check := flags.Bool("check", false, "compare committed entries with a fresh render, write nothing, and exit 1 on a difference")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	switch {
	case flags.NArg() > 0:
		fmt.Fprintf(stderr, "openapi: unexpected argument %q; the flags are --version, --out and --check\n", flags.Arg(0))
		return 2
	case *version != 0 && *version != 1 && *version != 2:
		fmt.Fprintf(stderr, "openapi: --version %d: the API's versions are 1 and 2\n", *version)
		return 2
	case *out != "" && *version == 0:
		fmt.Fprintln(stderr, "openapi: --out names one file: name the version of its document with --version 1 or 2")
		return 2
	}
	files, err := api.RenderOpenAPI()
	if err != nil {
		fmt.Fprintf(stderr, "openapi: %v\n", err)
		return 1
	}
	stale := false
	for _, file := range files {
		if *version != 0 && file.Version != *version {
			continue
		}
		path, fix := *out, "envoy-dispatch openapi"
		if path == "" {
			found, err := committedOpenAPIPath(file.Path)
			if err != nil {
				fmt.Fprintf(stderr, "openapi: %v\n", err)
				return 1
			}
			path = found
		} else {
			fix = fmt.Sprintf("envoy-dispatch openapi --version %d --out %s", file.Version, path)
		}
		if *out == "" {
			if *check {
				if err := openapifiles.Check(path, file.Bytes); err != nil {
					fmt.Fprintln(stderr, err)
					stale = true
				}
				continue
			}
			if err := openapifiles.Write(path, file.Bytes); err != nil {
				fmt.Fprintf(stderr, "openapi: %v\n", err)
				return 1
			}
		}
		switch {
		case *check:
			committed, err := os.ReadFile(path)
			if err != nil {
				fmt.Fprintf(stderr, "openapi: %v\n", err)
				return 1
			}
			if bytes.Equal(committed, file.Bytes) {
				continue
			}
			diff, err := difflib.GetUnifiedDiffString(difflib.UnifiedDiff{
				A:        difflib.SplitLines(string(committed)),
				B:        difflib.SplitLines(string(file.Bytes)),
				FromFile: path,
				ToFile:   "envoy-dispatch openapi",
				Context:  3,
			})
			if err != nil {
				fmt.Fprintf(stderr, "openapi: diff the committed document: %v\n", err)
				return 1
			}
			fmt.Fprint(stdout, diff)
			fmt.Fprintf(stderr, "%s is stale: run `%s`.\n", path, fix)
			stale = true
		case path == "-":
			if _, err := stdout.Write(file.Bytes); err != nil {
				fmt.Fprintf(stderr, "openapi: %v\n", err)
				return 1
			}
		default:
			if err := os.WriteFile(path, file.Bytes, 0o644); err != nil {
				fmt.Fprintf(stderr, "openapi: %v\n", err)
				return 1
			}
		}
	}
	if stale {
		return 1
	}
	return 0
}

// committedOpenAPIPath locates an aggregate's output path beside its committed
// entry directory by walking up to the repository's schemas directory.
func committedOpenAPIPath(relative string) (string, error) {
	directory, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("read the working directory: %w", err)
	}
	for {
		candidate := filepath.Join(directory, filepath.FromSlash(relative))
		if info, err := os.Stat(filepath.Dir(candidate)); err == nil && info.IsDir() {
			return candidate, nil
		}
		parent := filepath.Dir(directory)
		if parent == directory {
			return "", fmt.Errorf("no %s in any directory above the working directory: run it "+
				"inside the repository, or name the file with --version and --out", filepath.Dir(relative))
		}
		directory = parent
	}
}

// openMigrated opens the database a document subcommand works on, brings it to the current
// schema (openMigratedWithoutBlockSchema) and installs the block schema the store's type nodes
// build (schemanodes.InstallFromStore), as the server's boot does beside its own migration run,
// so a subcommand that parses, renders or writes a document holds it to the store's types rather
// than to the file this binary embeds. It reports each failure on out under the subcommand's
// label. The caller closes the returned store's pool. The install opens one of the pool's
// transactions, so its context is marked for the pool's nested-acquire guard
// (poolguard.WithTransactionTracking), as every entry point of the pool's transactions marks its own.
func openMigrated(ctx context.Context, label, databaseURL string, out io.Writer) (*store.Store, bool) {
	database, ok := openMigratedWithoutBlockSchema(ctx, label, databaseURL, out)
	if !ok {
		return nil, false
	}
	if err := schemanodes.InstallFromStore(poolguard.WithTransactionTracking(ctx), database.Pool); err != nil {
		fmt.Fprintf(out, "%s: install the block schema from the store: %v\n", label, err)
		database.Pool.Close()
		return nil, false
	}
	return database, true
}

// openMigratedWithoutBlockSchema opens the database a DB subcommand works on and brings it to the
// current schema, and installs no block schema. backfill-files and keyword-versions-restore open
// their database here: the one moves file bytes and the other writes keyword versions' vectors,
// and neither parses a document, so the store's types are nothing they read, and a store whose
// types this build cannot install is no reason for them to refuse. It reports each failure on out
// under the subcommand's label. The caller closes the returned store's pool.
//
// The store is the serving process's (store.OpenServer at production's pool sizes): every command
// that opens its database here, or through openMigrated, writes through it, so the transaction
// watch follows each of its transactions and its observer writes the transaction log's lifecycle
// to the default logger, as a server's does. The observer's stop record is written when the caller
// closes the pool, after the command's last transaction; the migration run stays out of the log
// (store.Migrate).
func openMigratedWithoutBlockSchema(ctx context.Context, label, databaseURL string, out io.Writer) (*store.Store, bool) {
	if strings.TrimSpace(databaseURL) == "" {
		fmt.Fprintln(out, label+": DATABASE_URL is required")
		return nil, false
	}
	database, err := store.OpenServer(ctx, databaseURL)
	if err != nil {
		fmt.Fprintf(out, "%s: open database: %v\n", label, err)
		return nil, false
	}
	if err := database.Migrate(ctx); err != nil {
		fmt.Fprintf(out, "%s: migrate database: %v\n", label, err)
		database.Pool.Close()
		return nil, false
	}
	return database, true
}

// openUnmigrated opens the database a dry run works on without writing to it: where this
// binary's migrations are not all applied (store.CheckVersions, which migrates nothing and reads
// in a read-only transaction), it refuses on out under the subcommand's label, since applying
// them is a write; otherwise it opens the store and installs its block schema, as openMigrated
// does after its migration run. The caller closes the returned store's pool. The store is
// store.Open's, which no transaction watch follows and which starts no observer: a dry run writes
// nothing, rolling back each transaction it opens.
//
// kept for one release: decisions-step
func openUnmigrated(ctx context.Context, label, databaseURL string, out io.Writer) (*store.Store, bool) {
	if strings.TrimSpace(databaseURL) == "" {
		fmt.Fprintln(out, label+": DATABASE_URL is required")
		return nil, false
	}
	check, err := store.CheckVersions(ctx, databaseURL)
	if err != nil {
		fmt.Fprintf(out, "%s: read which migrations the database has still to apply: %v\n", label, err)
		return nil, false
	}
	if len(check.Pending) > 0 {
		owed := "every migration of this build"
		if check.Recorded > 0 {
			owed = strings.Join(check.Pending, ", ")
		}
		fmt.Fprintf(out, "%s: --dry-run writes nothing, and the database has %s still to apply; run %s without --dry-run, or boot a server of this build, first\n",
			label, owed, label)
		return nil, false
	}
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		fmt.Fprintf(out, "%s: open database: %v\n", label, err)
		return nil, false
	}
	if err := schemanodes.InstallFromStore(poolguard.WithTransactionTracking(ctx), database.Pool); err != nil {
		fmt.Fprintf(out, "%s: install the block schema from the store: %v\n", label, err)
		database.Pool.Close()
		return nil, false
	}
	return database, true
}

// gatedDocumentService is the document service a maintenance command writes through: a store and a
// broker, the server's origins (rebuildRefsOrigins), and the form gate of The Spec that specRoots
// names (api.NewSpecForm), the same gate the server sets on its own. A settlement the command
// runs, of a document a server left owing one, so carries a person's approval as the server's
// settlement would, and carries none over a text that breaks the form. A value of specRoots that
// is no list of issue keys is reported on out under label, and the service is shut down.
//
// dryRun builds the service with its compaction queue shut (docs.Deps.NoCompactionQueue): no load
// or commit through it schedules a compaction, which would commit on a transaction of its own that
// a dry run's rollback does not reach.
func gatedDocumentService(database *store.Store, specRoots string, origins text.Origins,
	// kept for one release: decisions-step
	dryRun bool,
	label string, out io.Writer) (*docs.Service, bool) {
	service := docs.New(docs.Deps{Store: database, Events: events.NewBroker(), Origins: origins,
		// kept for one release: decisions-step
		NoCompactionQueue: dryRun})
	if _, err := api.NewSpecForm(specRoots, origins, service); err != nil {
		fmt.Fprintf(out, "%s: %v\n", label, err)
		_ = service.Shutdown(context.Background())
		return nil, false
	}
	return service, true
}

// backfillBlockIDs runs `envoy-dispatch backfill-block-ids`: it prints one line for each document
// it read (writeBlockIDBackfillReport), and where it read none, one line saying so (`documents=0`),
// so a run that owed nothing reads apart from one that printed nothing.
func backfillBlockIDs(ctx context.Context, databaseURL, specRoots string, origins text.Origins, out io.Writer) int {
	database, ok := openMigrated(ctx, "backfill-block-ids", databaseURL, out)
	if !ok {
		return 1
	}
	defer database.Pool.Close()
	service, ok := gatedDocumentService(database, specRoots, origins,
		// kept for one release: decisions-step
		false,
		"backfill-block-ids", out)
	if !ok {
		return 1
	}
	defer service.Shutdown(context.Background())
	reports, err := service.BackfillBlockIDs(ctx)
	if err != nil {
		fmt.Fprintf(out, "backfill-block-ids: %v\n", err)
		return 1
	}
	if len(reports) == 0 {
		fmt.Fprintln(out, "backfill-block-ids: documents=0")
	}
	exitCode := 0
	for _, report := range reports {
		if !writeBlockIDBackfillReport(out, report) {
			exitCode = 1
		}
	}
	return exitCode
}

// backfillGraphStore runs `envoy-dispatch backfill-graph-store`: it writes the nodes and
// tuples of every comment, document block and block reference written before the node and
// tuple store existed, the node of every issue, document, ask and message written before its
// kind's writer wrote one, and the project of every comment and block node written before a node
// named its project, in batches, one transaction each (graphcensus.Backfill). It also retracts
// each prevented_by a process of the release before left asserted at a check it dropped or at a
// check of a document it retired, which this build retracts when it drops or retires one, and
// prints how many on its `kind=prevented_by_retracted` line. It appends no event of its own: a
// fact whose row's own event cannot be found carries the store's sentinel as its cause. It is safe
// to run again: a row that already names its node is left alone, and a tuple already retracted is
// read no more, so a run interrupted anywhere carries on from where it stopped.
//
// A block's parent is left to the block index: the run marks each document it touched owed
// one, and `census --store` reads a difference on every backfilled block until that
// reconciliation has drained the mark, since the reconciliation is the one writer of
// document_blocks.parent_block_id.
func backfillGraphStore(ctx context.Context, databaseURL string, out io.Writer) int {
	database, ok := openMigrated(ctx, "backfill-graph-store", databaseURL, out)
	if !ok {
		return 1
	}
	defer database.Pool.Close()
	// Each batch is one of the pool's transactions, marked for its nested-acquire guard as the
	// decisions step marks the same batches under its boot and its tick.
	report, err := graphcensus.Backfill(poolguard.WithTransactionTracking(ctx), database, out)
	if err != nil {
		fmt.Fprintf(out, "backfill-graph-store: %v\n", err)
		return 1
	}
	for _, kind := range report.Kinds {
		if kind.Skipped > 0 || kind.Remaining > 0 {
			return 1
		}
	}
	return 0
}

// runDecisionsStep runs `envoy-dispatch restore-answered-asks --project <KEY> [--dry-run]` (name,
// convert false) and `envoy-dispatch convert-decisions --project <KEY> [--dry-run]` (convert
// true): the decisions step by hand (docs.DecisionStep.RunByHand) over the issues of one project.
// Each migrates the database as every database subcommand does (openMigrated), waits for the
// step's lock, runs the step's first phase - the backfill of the rows the release before wrote -
// and then its second phase for the project, whatever DISPATCH_TEST_HOLD_DECISIONS_STEP says, and
// only on a fleet of this binary's
// own build (buildCommit), as a server's step compares its own commit: the restore of every
// answered ask that left an issue's spec alone, or, for convert-decisions, the rewrite of the
// project's gated steps without `decisions`, that restore, and the conversion of each issue's
// decisions document into the spec, which retires the document once it holds no section. It
// writes the documents through the service the backfill commands write through
// (gatedDocumentService), with the server's origins (rebuildRefsOrigins), as the server's step
// writes them through the server's own.
//
// --dry-run writes nothing: it applies no migration and refuses, with exit 1, a database that
// has one of this build's migrations still to apply (openUnmigrated), refuses one whose rows the
// step's first phase has still to state (docs.ErrDryRunOwesBackfill), runs the second phase with
// the rewrite of the gated steps and each issue's transaction rolled back, and
// writes through a document service that schedules no compaction of the documents the phase reads
// (gatedDocumentService's dryRun).
//
// It prints one line for each issue it touched (writeDecisionIssue), one for each issue it left
// with nothing written because a document of it owes its block index, which the block-index
// reconciliation indexes before a later run takes the issue (`issue=… left: …`), and one for each
// issue whose transaction failed, and where it touched, left and failed none, one line saying so
// (`issues=0`), so a run that owed nothing reads apart from one that printed nothing, and a run
// that still owes an issue never says nothing was owed. It exits 1 on such a left issue, on such a
// failure, on another build live, or on any other error, 2 on a usage error or a --project the
// projects table holds no row of under that exact key, which it refuses before any phase runs, and
// 0 otherwise.
//
// kept for one release: decisions-step
func runDecisionsStep(ctx context.Context, name string, convert bool, args []string, env settingValues, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	flags.SetOutput(stderr)
	project := flags.String("project", "", "the key of the project whose issues the step runs over (required)")
	dryRun := flags.Bool("dry-run", false, "print what the step would do and write nothing; refused while a migration or the step's first phase is owed")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() > 0 || strings.TrimSpace(*project) == "" {
		fmt.Fprintf(stderr, "%s: usage: envoy-dispatch %s --project <KEY> [--dry-run]\n", name, name)
		return 2
	}
	origins, err := rebuildRefsOrigins(env, loadServerURL(env))
	if err != nil {
		fmt.Fprintf(stdout, "%s: %v\n", name, err)
		return 1
	}
	open := openMigrated
	if *dryRun {
		open = openUnmigrated
	}
	database, ok := open(ctx, name, env.get("DATABASE_URL"), stdout)
	if !ok {
		return 1
	}
	defer database.Pool.Close()
	key := strings.TrimSpace(*project)
	var known bool
	if err := database.Pool.QueryRow(ctx, `select exists(select 1 from projects where key = $1)`, key).Scan(&known); err != nil {
		fmt.Fprintf(stdout, "%s: read the project %q: %v\n", name, key, err)
		return 1
	}
	if !known {
		fmt.Fprintf(stderr, "%s: the database holds no project %q; --project takes a project's key as the projects table holds it\n", name, key)
		return 2
	}
	documents, ok := gatedDocumentService(database, specRootsSetting(env), origins,
		// kept for one release: decisions-step
		*dryRun,
		name, stdout)
	if !ok {
		return 1
	}
	defer documents.Shutdown(context.Background())
	step := docs.NewDecisionStep(database, buildCommit, slog.New(slog.NewTextHandler(stderr, nil)))
	step.UseDocuments(documents)
	pass, err := step.RunByHand(ctx, key, convert, *dryRun)
	for _, issue := range pass.Done {
		writeDecisionIssue(stdout, name, issue, *dryRun)
	}
	for _, left := range pass.Left {
		fmt.Fprintf(stdout, "%s: issue=%s left: %v\n", name, left.Issue, left.Reason)
	}
	for _, failure := range pass.Failed {
		fmt.Fprintf(stdout, "%s: issue=%s failed: %v\n", name, failure.Issue, failure.Err)
	}
	if err != nil {
		fmt.Fprintf(stdout, "%s: %v\n", name, err)
		return 1
	}
	if len(pass.Left) > 0 || len(pass.Failed) > 0 {
		return 1
	}
	if len(pass.Done) == 0 {
		fmt.Fprintf(stdout, "%s: issues=0 project=%s dry_run=%t\n", name, key, *dryRun)
	}
	return 0
}

// writeDecisionIssue prints the one line of what the decisions step did to issue: how many
// answered asks it restored, how many of them it moved out of the decisions document and how many
// took a new block id; how many it declined because a person removed their block, from the spec
// or, for an ask it would move, from the decisions document while the step ran, each as
// ask@person@v<version>; what became of the document's sections; whether it retired the
// document; the versions it wrote; what became of the spec's approval; and each approval it
// superseded, with its review's version and carried version (or null), and the asks, as their
// nodes and their blocks, whose restore superseded it.
//
// kept for one release: decisions-step
func writeDecisionIssue(w io.Writer, name string, issue docs.DecisionIssue, dryRun bool) {
	moved, renamed := 0, 0
	for _, ask := range issue.Restored {
		if ask.From != "" {
			moved++
		}
		if ask.NewID {
			renamed++
		}
	}
	declined := make([]string, 0, len(issue.Declined))
	for _, ask := range issue.Declined {
		declined = append(declined, fmt.Sprintf("%s@%s@v%d", ask.Ask, ask.Person, ask.Version))
	}
	superseded := make([]string, 0, len(issue.Superseded))
	for _, approval := range issue.Superseded {
		superseded = append(superseded, fmt.Sprintf("%s/review=%s/approved_version=%d/carries_version=%s/asks=%s/nodes=%s",
			approval.Document, approval.Approval.ReviewID, approval.Approval.ApprovedVersion, approval.CarriesVersionText(),
			strings.Join(approval.Asks, ","), strings.Join(approval.Nodes, ",")))
	}
	approval := issue.SpecApproval
	if approval == "" {
		approval = "none"
	}
	fmt.Fprintf(w, "%s: issue=%s restored=%d moved=%d new_ids=%d declined=%d declined_asks=%s decisions=%d readings=%d dropped=%d removed=%d left=%d retired=%t spec_version=%d decisions_version=%d other_versions=%d spec_approval=%s superseded=%s dry_run=%t\n",
		name, issue.Issue, len(issue.Restored), moved, renamed, len(issue.Declined), strings.Join(declined, ","),
		issue.Decisions, issue.Readings, issue.Dropped, issue.Removed, issue.Left,
		issue.Retired, issue.SpecVersion, issue.DecisionsVersion, issue.OtherVersions, approval, strings.Join(superseded, ";"), dryRun)
}

func backfillAnchorBlocks(ctx context.Context, databaseURL, specRoots string, origins text.Origins, out io.Writer) int {
	database, ok := openMigrated(ctx, "backfill-anchor-blocks", databaseURL, out)
	if !ok {
		return 1
	}
	defer database.Pool.Close()
	service, ok := gatedDocumentService(database, specRoots, origins,
		// kept for one release: decisions-step
		false,
		"backfill-anchor-blocks", out)
	if !ok {
		return 1
	}
	defer service.Shutdown(context.Background())
	reports, err := service.BackfillBlockIDs(ctx)
	if err != nil {
		fmt.Fprintf(out, "backfill-anchor-blocks: stamp document blocks: %v\n", err)
		return 1
	}
	for _, report := range reports {
		if report.Err != nil {
			fmt.Fprintf(out, "backfill-anchor-blocks: stamp document %s: %v\n", report.ArtifactID, report.Err)
			return 1
		}
	}
	result, err := service.BackfillAnchorBlocks(ctx)
	if err != nil {
		fmt.Fprintf(out, "backfill-anchor-blocks: %v\n", err)
		return 1
	}
	writeAnchorBlockBackfillReport(out, result)
	return 0
}

// backfillFiles moves every uploaded file's bytes from Postgres into the bucket
// DISPATCH_FILE_STORE_BUCKET names (files.BackfillRows). The subcommand passes files.Open as
// openStore, so it interprets the setting exactly as the server does. With --verify-only it reads
// back every file already moved and checks its hash against its row, moving nothing
// (files.VerifyRows). With --restore, the rollback, it writes every moved file's bytes back
// into its row from the bucket (files.RestoreRows). Each pass names the rows it could not do and
// goes on past them, exits 1 when any failed, and can be run again at any time. The server serves
// a row from its bytes whenever it holds them. The move refuses, with exit 1 and before it touches
// a row, while a live server process has no bucket (bucketlessProcesses): that process serves a
// file only from its row.
// It reads and writes file versions alone, never a document's, so it installs no block schema
// (openMigratedWithoutBlockSchema).
func backfillFiles(ctx context.Context, args []string, databaseURL, bucket string, openStore func(ctx context.Context, setting string) (files.Store, error), out io.Writer) int {
	flags := flag.NewFlagSet("backfill-files", flag.ContinueOnError)
	flags.SetOutput(out)
	verifyOnly := flags.Bool("verify-only", false, "read back every file already moved and check it against its row's hash, moving nothing")
	restore := flags.Bool("restore", false, "write every moved file's bytes back into its row from the bucket: the rollback")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() > 0 {
		fmt.Fprintf(out, "backfill-files: unexpected argument %q; the flags are --verify-only and --restore\n", flags.Arg(0))
		return 2
	}
	if *verifyOnly && *restore {
		fmt.Fprintln(out, "backfill-files: --verify-only and --restore cannot both be set")
		return 2
	}
	if bucket == "" {
		fmt.Fprintln(out, "backfill-files: DISPATCH_FILE_STORE_BUCKET is required")
		return 1
	}
	database, ok := openMigratedWithoutBlockSchema(ctx, "backfill-files", databaseURL, out)
	if !ok {
		return 1
	}
	defer database.Pool.Close()
	if !*verifyOnly && !*restore {
		bucketless, err := bucketlessProcesses(ctx, database)
		if err != nil {
			fmt.Fprintf(out, "backfill-files: %v\n", err)
			return 1
		}
		if len(bucketless) > 0 {
			fmt.Fprintf(out, "backfill-files: refused: these live server processes have no bucket and serve a file only from its row, "+
				"so no row may lose its bytes: %s. Give each one DISPATCH_FILE_STORE_BUCKET, or stop it, then run backfill-files again\n",
				strings.Join(bucketless, "; "))
			return 1
		}
	}
	fileStore, err := openStore(ctx, bucket)
	if err != nil {
		fmt.Fprintf(out, "backfill-files: %v\n", err)
		return 1
	}
	if err := fileStore.Healthy(ctx); err != nil {
		fmt.Fprintf(out, "backfill-files: the bucket is not reachable: %v\n", err)
		return 1
	}
	pass, verb := files.BackfillRows, "moved"
	switch {
	case *verifyOnly:
		pass, verb = files.VerifyRows, "verified"
	case *restore:
		pass, verb = files.RestoreRows, "restored"
	}
	report, err := pass(ctx, database.Pool, fileStore, out)
	fmt.Fprintf(out, "backfill-files: %s=%d bytes=%d failed=%d\n", verb, report.Done, report.Bytes, len(report.Failed))
	if err != nil {
		fmt.Fprintf(out, "backfill-files: stopped: %v\n", err)
		return 1
	}
	if len(report.Failed) > 0 {
		return 1
	}
	return 0
}

// bucketlessProcesses names each live server process with no bucket (processes.Bucketless): one
// started without DISPATCH_FILE_STORE_BUCKET, or one of a build that predates the fleet columns
// (PredatesFleetColumns), which registers no file_store. Each is named by its instance id, its
// build and when it started.
func bucketlessProcesses(ctx context.Context, database *store.Store) ([]string, error) {
	bucketless, err := processes.Bucketless(ctx, database.Pool)
	if err != nil {
		return nil, err
	}
	var named []string
	for _, process := range bucketless {
		build := process.Build()
		if process.PredatesFleetColumns() {
			build += ", a build that does not register file_store"
		}
		named = append(named, fmt.Sprintf("%s (%s, started %s)", process.ID, build, process.StartedAt.UTC().Format(time.RFC3339)))
	}
	return named, nil
}

// keywordVersionsRestoreUsage is what `envoy-dispatch keyword-versions-restore -h` prints.
const keywordVersionsRestoreUsage = `usage: envoy-dispatch keyword-versions-restore
The rollback of the keyword table's spec vectors (migration 20261202072449): it writes each issue version
that the keyword fill's pass stored with its spec's vector once (marked 'version' in
search_text_versions_spec) whole again, ts_filter(search, '{a}') || setweight(artifact_versions.search, 'C'),
and deletes its mark in the same statement, in batches of at most 200 rows and 2 MB of vectors, each one
transaction that first waits, for 1 s at most, for a batch of the keyword fill or of its pass under way;
then it deletes every 'row' mark. A mark of a table a reset has since emptied, whose token is not the
keyword fill's cursor row's, it deletes and writes no row.
Run it before a rollback to a build before that migration, and roll back only once it exits 0 with failed=0.
It prints the line keyword-versions-restore: written=<n> failed=<n> stale=<n>, stale counting the marks of
a table a reset emptied that it deleted and wrote no row for, with failed_rows= naming the first ten
versions it could not write (whose spec version's vector is gone, or whose rebuilt whole vector's parts
reach the 1,000,000-byte size guard): each keeps its narrowed vector and its mark, and the run exits 1.
Where it refuses or stops, a second line says why, and the run exits 1.
It refuses, with exit 1, while a live server process of this build serves and no process of an earlier
build is in the fleet, since that process's pass would narrow each version again: start a process of the
build you roll back to first, whose row holds that pass, or stop every process, then run it again.
It opens and migrates the database DATABASE_URL names, and can be run again at any time.
`

// keywordVersionsRestore runs `envoy-dispatch keyword-versions-restore`, the rollback of the keyword
// table's spec vectors (textversions.RestoreSpecVectors): it writes each issue version the pass
// narrowed whole again and deletes every mark, so a build that reads no narrowed version reads each
// one whole. It prints a line of the rows it wrote, the rows it could not write with the first of
// them named, and the marks of a table a reset emptied it deleted and wrote no row for, and a
// second line where it refused or stopped, and exits 1
// when any is left, when the run stopped, or when it refused because a live process of this build
// would narrow again (textversions.RestoreRefusedError), which it names. A write to out that fails
// exits 1 too, since what it prints is the run's whole report.
// It writes keyword versions alone, never a document, so it installs no block schema
// (openMigratedWithoutBlockSchema).
func keywordVersionsRestore(ctx context.Context, args []string, databaseURL string, out io.Writer) int {
	flags := flag.NewFlagSet("keyword-versions-restore", flag.ContinueOnError)
	flags.SetOutput(out)
	var usageErr error
	flags.Usage = func() { _, usageErr = fmt.Fprint(out, keywordVersionsRestoreUsage) }
	if err := flags.Parse(args); err != nil {
		if usageErr != nil {
			return 1
		}
		return 2
	}
	if flags.NArg() > 0 {
		if _, err := fmt.Fprintf(out, "keyword-versions-restore: unexpected argument %q; it takes none\n", flags.Arg(0)); err != nil {
			return 1
		}
		return 2
	}
	database, ok := openMigratedWithoutBlockSchema(ctx, "keyword-versions-restore", databaseURL, out)
	if !ok {
		return 1
	}
	defer database.Pool.Close()
	restore, err := textversions.RestoreSpecVectors(ctx, database)
	report := fmt.Sprintf("keyword-versions-restore: written=%d failed=%d stale=%d", restore.Written, restore.Failed, restore.Stale)
	if len(restore.FailedRows) > 0 {
		report += " failed_rows=" + strings.Join(restore.FailedRows, ",")
	}
	code := 0
	var refused *textversions.RestoreRefusedError
	switch {
	case errors.As(err, &refused):
		report += fmt.Sprintf("\nkeyword-versions-restore: refused: %v. Start a process of the build you roll back to, whose row holds "+
			"their pass, or stop each of them, then run keyword-versions-restore again", err)
		code = 1
	case err != nil:
		report += fmt.Sprintf("\nkeyword-versions-restore: stopped: %v", err)
		code = 1
	case restore.Failed > 0:
		code = 1
	}
	if _, err := fmt.Fprintln(out, report); err != nil {
		return 1
	}
	return code
}

// issueSearchWidenUsage is what `envoy-dispatch issue-search-widen -h` prints.
const issueSearchWidenUsage = `usage: envoy-dispatch issue-search-widen
The rollback of the issue spec table (migration 20261221032447), past its cutover or past the narrowing
of an issue whose whole vector passed the single-row bound before it. Run it with every process of a build
that reads the issue spec table stopped: it refuses to step while one serves. It rebuilds each issue's whole
keyword vector online: it adds the column issues.search_whole, which every key and title write and every
owed write of a spec version keeps from then on; fills it in batches bounded as the fill's are, each
trying its issues' owner locks; builds its GIN concurrently; then in one transaction that locks issues for
at most 5 s writes it for each issue still owed a spec version (more owed than one transaction's lexeme
budget first runs batches of the owed writes), swaps it in as issues.search, refuses the cutover and
clears it (issue_spec_search_state.cut_refused_at), so every write stores an issue's vector whole again
and no process narrows one, and clears the term snapshot of each project with an issue spec, so the next
term pass counts the project in full; and last drops the old column. Start a build that reads
issues.search alone only once it exits 0. It prints the line issue-search-widen: rebuilt=<n>
swapped=<true|false>. Where it stops, a second line says why, and the run exits 1; it resumes where its
committed steps end when run again. The cutover stays refused until a release clears cut_refused_at.
It opens and migrates the database DATABASE_URL names, and can be run again at any time.
`

// issueSearchWidenRetry is how long issue-search-widen waits after a step that met a lock another
// transaction held (a writer's, which ends within 5 s), or that left every issue of its batch for
// the writers holding their owners.
const issueSearchWidenRetry = time.Second

// issueSearchWiden runs `envoy-dispatch issue-search-widen`, the rollback of the issue spec table's
// cutover (store.StepIssueSearchWiden, step by step until done), so a build that reads
// issues.search alone finds every issue by its spec again. It prints a line of the issues it
// rebuilt and whether it swapped the rebuilt column in, and a second line where it stopped, and
// exits 1 then. A write to out that fails exits 1 too, since what it prints is the run's whole
// report. It writes keyword vectors alone, never a document, so it installs no block schema
// (openMigratedWithoutBlockSchema).
func issueSearchWiden(ctx context.Context, args []string, databaseURL string, out io.Writer) int {
	flags := flag.NewFlagSet("issue-search-widen", flag.ContinueOnError)
	flags.SetOutput(out)
	var usageErr error
	flags.Usage = func() { _, usageErr = fmt.Fprint(out, issueSearchWidenUsage) }
	if err := flags.Parse(args); err != nil {
		if usageErr != nil {
			return 1
		}
		return 2
	}
	if flags.NArg() > 0 {
		if _, err := fmt.Fprintf(out, "issue-search-widen: unexpected argument %q; it takes none\n", flags.Arg(0)); err != nil {
			return 1
		}
		return 2
	}
	database, ok := openMigratedWithoutBlockSchema(ctx, "issue-search-widen", databaseURL, out)
	if !ok {
		return 1
	}
	defer database.Pool.Close()
	var rebuilt int
	var swapped bool
	var stopped error
	for {
		step, err := database.StepIssueSearchWiden(ctx, processes.IssueSpecSearchInFleet)
		if err != nil && !errors.Is(err, store.ErrIssueSpecSearchBusy) {
			stopped = err
			break
		}
		rebuilt, swapped = rebuilt+step.Rebuilt, swapped || step.Swapped
		if step.Done {
			break
		}
		if err != nil || step.Skipped > 0 && step.Rebuilt == 0 {
			if err := clock.Real().Sleep(ctx, issueSearchWidenRetry); err != nil {
				stopped = err
				break
			}
		}
	}
	report := fmt.Sprintf("issue-search-widen: rebuilt=%d swapped=%t", rebuilt, swapped)
	code := 0
	if stopped != nil {
		report += fmt.Sprintf("\nissue-search-widen: stopped: %v", stopped)
		code = 1
	}
	if _, err := fmt.Fprintln(out, report); err != nil {
		return 1
	}
	return code
}

// documentSearchRebuildUsage is what `envoy-dispatch document-search-rebuild -h` prints.
const documentSearchRebuildUsage = `usage: envoy-dispatch document-search-rebuild
The rollback of a document's search chunks (migration 20261221070000) past their cutover, after which a
version insert writes no document_search row. Before the cutover it refuses the cutover and is done: every
save wrote document_search. After it, it rebuilds document_search online while this build serves: it
refuses the cutover (search_chunk_cutover.cut_refused_at), so no process sets it again, and creates
document_search_rebuild, which every version insert writes from then on; fills it from each document's
newest version in batches of whole documents bounded as the fill's are; builds its GIN and its created_at
index concurrently; then in one transaction that waits 1 ms for its locks and ends at 5 s writes the row of
each owed document still behind, swaps it in as document_search with its indexes, triggers and view, clears
each project's term snapshot so the next term pass counts it in full, and clears the cutover; and last
drops the old table. Start a build that reads document_search alone only once it exits 0. It prints the line
document-search-rebuild: rebuilt=<n> swapped=<true|false>. Where it stops, a second line says why, and the
run exits 1; it resumes where its committed steps end when run again. The cutover stays refused until a
release clears cut_refused_at. It opens and migrates the database DATABASE_URL names, and can be run again
at any time.
`

// documentSearchRebuild runs `envoy-dispatch document-search-rebuild`, the rollback of the document
// search cutover (store.StepDocumentSearchRebuild, step by step until done), so a build that reads
// document_search alone finds every document by its newest version again. It prints a line of the
// documents it rebuilt and whether it swapped the rebuilt table in, and a second line where it
// stopped, and exits 1 then. A write to out that fails exits 1 too, since what it prints is the
// run's whole report. It writes search rows alone, never a document, so it installs no block schema
// (openMigratedWithoutBlockSchema). A step that met a held lock, or that waits for older
// transactions or for the owed builds, is tried again after issueSearchWidenRetry.
func documentSearchRebuild(ctx context.Context, args []string, databaseURL string, out io.Writer) int {
	flags := flag.NewFlagSet("document-search-rebuild", flag.ContinueOnError)
	flags.SetOutput(out)
	var usageErr error
	flags.Usage = func() { _, usageErr = fmt.Fprint(out, documentSearchRebuildUsage) }
	if err := flags.Parse(args); err != nil {
		if usageErr != nil {
			return 1
		}
		return 2
	}
	if flags.NArg() > 0 {
		if _, err := fmt.Fprintf(out, "document-search-rebuild: unexpected argument %q; it takes none\n", flags.Arg(0)); err != nil {
			return 1
		}
		return 2
	}
	database, ok := openMigratedWithoutBlockSchema(ctx, "document-search-rebuild", databaseURL, out)
	if !ok {
		return 1
	}
	defer database.Pool.Close()
	var rebuilt int
	var swapped bool
	var stopped error
	for {
		step, err := database.StepDocumentSearchRebuild(ctx)
		if err != nil && !errors.Is(err, store.ErrSearchChunksBusy) {
			stopped = err
			break
		}
		rebuilt, swapped = rebuilt+step.Rebuilt, swapped || step.Swapped
		if step.Done {
			break
		}
		if err != nil || step.Waiting {
			if err := clock.Real().Sleep(ctx, issueSearchWidenRetry); err != nil {
				stopped = err
				break
			}
		}
	}
	report := fmt.Sprintf("document-search-rebuild: rebuilt=%d swapped=%t", rebuilt, swapped)
	code := 0
	if stopped != nil {
		report += fmt.Sprintf("\ndocument-search-rebuild: stopped: %v", stopped)
		code = 1
	}
	if _, err := fmt.Fprintln(out, report); err != nil {
		return 1
	}
	return code
}

// searchItemsRestoreUsage is what `envoy-dispatch search-items-restore -h` prints.
const searchItemsRestoreUsage = `usage: envoy-dispatch search-items-restore [-final-drain | -roll-forward]
The rollback of search_items' empty-search form to a build that reads every row's vector from the row
through search_items_search: this build writes a document's row, and an item's row over the row bound,
with an empty search, and reads them from their search chunks. Run it while this build serves, before the
earlier build starts. It refuses to begin until the small items' partial GIN is valid and the item fill is
done, so this build's readers read search_items_search no longer. It records the restore begun, from when
no process of this build builds search_items_search; drops search_items_search concurrently under the
search index build's advisory lock; writes each row that holds an empty search whole from its item's
source, in batches bounded as the search items worker's are, each holding the search items lock; builds
search_items_search again concurrently under that advisory lock, which a booting earlier build waits for
(about 98.6 s on production's table on an idle host, 3.6 to 5 times that under load); and records the
restore done. It prints the line search-items-restore: restored=<n> done=<true|false>.
With -final-drain, run once the earlier build serves and no process of this build is left, it writes no
vector: it queues each row that still holds an empty search, which this build wrote during or after the
restore, for the earlier build's worker, which writes it whole. It prints search-items-restore: queued=<n>.
With -roll-forward, run before this build is deployed again after a restore, it clears the restore's
record, so the next rollback's restore runs from its start. It prints search-items-restore: cleared.
Where it stops, a second line says why, and the run exits 1; it resumes where its committed steps end when
run again. It opens and migrates the database DATABASE_URL names, and can be run again at any time.
`

// searchItemsRestore runs `envoy-dispatch search-items-restore`: the restore of search_items'
// vectors (store.StepSearchItemsRestore, step by step until done), its final drain
// (store.StepSearchItemsFinalDrain) with -final-drain, or the roll-forward that clears its record
// (store.ClearSearchItemsRestore) with -roll-forward. It prints a line of what it did, and a second
// line where it stopped, and exits 1 then. A write to out that fails exits 1 too, since what it
// prints is the run's whole report. It writes search rows alone, never a document, so it installs no
// block schema (openMigratedWithoutBlockSchema). A step that met a held lock or another session's
// index build is tried again after issueSearchWidenRetry.
func searchItemsRestore(ctx context.Context, args []string, databaseURL string, out io.Writer) int {
	flags := flag.NewFlagSet("search-items-restore", flag.ContinueOnError)
	flags.SetOutput(out)
	var usageErr error
	flags.Usage = func() { _, usageErr = fmt.Fprint(out, searchItemsRestoreUsage) }
	finalDrain := flags.Bool("final-drain", false, "queue the rows this build left empty for the earlier build's worker")
	rollForward := flags.Bool("roll-forward", false, "clear the restore's record before this build is deployed again")
	if err := flags.Parse(args); err != nil {
		if usageErr != nil {
			return 1
		}
		return 2
	}
	if flags.NArg() > 0 || *finalDrain && *rollForward {
		if _, err := fmt.Fprintln(out, "search-items-restore: it takes no argument and at most one of -final-drain and -roll-forward"); err != nil {
			return 1
		}
		return 2
	}
	database, ok := openMigratedWithoutBlockSchema(ctx, "search-items-restore", databaseURL, out)
	if !ok {
		return 1
	}
	defer database.Pool.Close()
	var report string
	var stopped error
	retry := func(err error) bool {
		if !errors.Is(err, store.ErrSearchChunksBusy) && !errors.Is(err, store.ErrSearchIndexBuildHeld) {
			return false
		}
		if err := clock.Real().Sleep(ctx, issueSearchWidenRetry); err != nil {
			stopped = err
			return false
		}
		return true
	}
	switch {
	case *rollForward:
		for {
			err := database.ClearSearchItemsRestore(ctx)
			if err == nil || !retry(err) {
				stopped = cmp.Or(stopped, err)
				break
			}
		}
		report = "search-items-restore: cleared"
	case *finalDrain:
		queued, cursor := 0, ""
		for {
			step, err := database.StepSearchItemsFinalDrain(ctx, cursor, processes.SearchChunksInFleet)
			if err != nil {
				if !retry(err) {
					stopped = cmp.Or(stopped, err)
					break
				}
				continue
			}
			queued, cursor = queued+step.Queued, step.Cursor
			if step.Done {
				break
			}
		}
		report = fmt.Sprintf("search-items-restore: queued=%d", queued)
	default:
		restored, done := 0, false
		for {
			step, err := database.StepSearchItemsRestore(ctx)
			if err != nil {
				if !retry(err) {
					stopped = cmp.Or(stopped, err)
					break
				}
				continue
			}
			restored, done = restored+step.Restored, step.Done
			if done {
				break
			}
		}
		report = fmt.Sprintf("search-items-restore: restored=%d done=%t", restored, done)
	}
	code := 0
	if stopped != nil {
		report += fmt.Sprintf("\nsearch-items-restore: stopped: %v", stopped)
		code = 1
	}
	if _, err := fmt.Fprintln(out, report); err != nil {
		return 1
	}
	return code
}

// loadServerURL resolves the dashboard origin exactly as the server does, for a subcommand
// that parses reference text.
func loadServerURL(env settingValues) string {
	envoyConfig, err := loadEnvoyConfig(env, config.LoadOptions{})
	if err != nil {
		slog.Error("dispatch: load envoy config", "error", err)
		os.Exit(1)
	}
	if envoyConfig.Dispatch == nil {
		return ""
	}
	return envoyConfig.Dispatch.ServerURL
}

// rebuildRefsOrigins is the server's origins as rebuild-refs reads dashboard links of
// (text.ServerOrigins): serverURL, the canonical origin, then DISPATCH_SERVED_ORIGINS and
// DISPATCH_FORMER_ORIGINS as the server takes them beside it. A link at any of them is a
// reference, so a rebuild that read fewer would drop every link written at the others. A value
// the server would refuse is refused here too (parseAddressLists, proofOriginEntries,
// checkServedOrigins), so rebuild-refs stops before it opens the database. backfill-block-ids
// and backfill-anchor-blocks read their document service's origins here too
// (gatedDocumentService).
func rebuildRefsOrigins(env settingValues, serverURL string) (text.Origins, error) {
	boot := bootConfig{DevSignIn: env.get("DISPATCH_DEV_SIGNIN") == "1"}
	var err error
	if boot.ProofOrigins, err = proofOriginEntries(env.get("DISPATCH_PROOF_ORIGINS")); err != nil {
		return text.Origins{}, err
	}
	if boot.ServedOrigins, boot.FormerOrigins, err = parseAddressLists(env); err != nil {
		return text.Origins{}, err
	}
	if err := checkServedOrigins(boot, serverURL); err != nil {
		return text.Origins{}, err
	}
	return text.ServerOrigins(serverURL, boot.ServedOrigins, boot.FormerOrigins), nil
}

// rebuildRefs reparses every reference source and reconciles the refs index with it, reading a
// dashboard URL of one of origins (rebuildRefsOrigins) as a reference. It refuses an empty server
// URL: text.Extract recognises same-origin dashboard URLs only against the origins it is given, so
// an empty value would delete every URL-form mention.
func rebuildRefs(ctx context.Context, databaseURL, serverURL string, origins text.Origins, out io.Writer) int {
	if strings.TrimSpace(databaseURL) == "" {
		fmt.Fprintln(out, "rebuild-refs: DATABASE_URL is required")
		return 1
	}
	if strings.TrimSpace(serverURL) == "" {
		fmt.Fprintln(out, "rebuild-refs: Set DISPATCH_SERVER_URL, or set dispatch.serverUrl in envoy.json. A rebuild without the server URL would delete references written as dashboard URLs.")
		return 1
	}
	database, ok := openMigrated(ctx, "rebuild-refs", databaseURL, out)
	if !ok {
		return 1
	}
	defer database.Pool.Close()
	// rebuild-refs opens a transaction per source, so it marks its context like the other
	// commands: a read taken inside one is refused rather than left to deadlock the pool.
	report, err := refs.RebuildAll(poolguard.WithTransactionTracking(ctx), database.Pool, origins)
	if err != nil {
		fmt.Fprintf(out, "rebuild-refs: %v\n", err)
		return 1
	}
	writeRebuildRefsReport(out, report)
	return 0
}

func writeRebuildRefsReport(out io.Writer, report refs.Rebuild) {
	fmt.Fprintf(out, "rebuild-refs: documents=%d asks=%d comments=%d messages=%d orphans=%d edges=%d blocks_owed=%d items_owed=%d\n",
		report.Documents, report.Asks, report.Comments, report.Messages, report.Orphans, report.Edges, report.BlocksOwed, report.ItemsOwed)
}

func writeAnchorBlockBackfillReport(out io.Writer, result docs.AnchorBlockBackfill) {
	fmt.Fprintf(out, "backfill-anchor-blocks: asks=%d comments=%d skipped=%d\n", result.Asks, result.Comments, result.Skipped)
}

func writeBlockIDBackfillReport(out io.Writer, report docs.BlockIDBackfill) bool {
	switch {
	case report.Err != nil:
		fmt.Fprintf(out, "%s error (%v)\n", report.ArtifactID, report.Err)
		return false
	case report.Skipped != "":
		fmt.Fprintf(out, "%s skipped (%s)\n", report.ArtifactID, report.Skipped)
		return true
	default:
		fmt.Fprintf(out, "%s stamped=%d\n", report.ArtifactID, report.Stamped)
		return true
	}
}
