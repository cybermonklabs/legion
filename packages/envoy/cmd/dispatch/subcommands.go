package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/pmezard/go-difflib/difflib"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	apiMoveDocuments "github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/config"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/openapifiles"
	"github.com/sjawhar/envoy/internal/dispatch/platform/serverlog"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
	"github.com/sjawhar/envoy/poolguard"
)

type subcommand struct {
	name        string
	run         func(ctx context.Context, args []string, env settingValues, stdout, stderr io.Writer) int
	writesLines bool
}

var subcommands = []subcommand{
	{name: "ci-purge", writesLines: true, run: ciPurge},
	{name: "ci-backfill", writesLines: true, run: ciBackfill},
	{name: "ci-lane", writesLines: true, run: ciLane},
	{name: "backfill-block-ids", run: func(ctx context.Context, _ []string, env settingValues, stdout, _ io.Writer) int {
		origins, err := rebuildRefsOrigins(env, loadServerURL(env))
		if err != nil {
			fmt.Fprintf(stdout, "backfill-block-ids: %v\n", err)
			return 1
		}
		broker, err := commandBroker(env)
		if err != nil {
			fmt.Fprintf(stdout, "backfill-block-ids: %v\n", err)
			return 1
		}
		return backfillBlockIDs(ctx, env.get("DATABASE_URL"), specRootsSetting(env), origins, broker, stdout)
	}},
	{name: "backfill-anchor-blocks", run: func(ctx context.Context, _ []string, env settingValues, stdout, _ io.Writer) int {
		origins, err := rebuildRefsOrigins(env, loadServerURL(env))
		if err != nil {
			fmt.Fprintf(stdout, "backfill-anchor-blocks: %v\n", err)
			return 1
		}
		broker, err := commandBroker(env)
		if err != nil {
			fmt.Fprintf(stdout, "backfill-anchor-blocks: %v\n", err)
			return 1
		}
		return backfillAnchorBlocks(ctx, env.get("DATABASE_URL"), specRootsSetting(env), origins, broker, stdout)
	}},
	{name: "backfill-graph-store", run: func(ctx context.Context, _ []string, env settingValues, stdout, _ io.Writer) int {
		return backfillGraphStore(ctx, env.get("DATABASE_URL"), stdout)
	}},
	// kept for one release: decisions-step
	{name: "restore-answered-asks", run: func(ctx context.Context, args []string, env settingValues, stdout, stderr io.Writer) int {
		return runDecisionsStep(ctx, "restore-answered-asks", false, args, env, stdout, stderr)
	}},
	// kept for one release: decisions-step
	{name: "convert-decisions", run: func(ctx context.Context, args []string, env settingValues, stdout, stderr io.Writer) int {
		return runDecisionsStep(ctx, "convert-decisions", true, args, env, stdout, stderr)
	}},
	{name: "rebuild-refs", run: func(ctx context.Context, _ []string, env settingValues, stdout, _ io.Writer) int {
		serverURL := loadServerURL(env)
		origins, err := rebuildRefsOrigins(env, serverURL)
		if err != nil {
			fmt.Fprintf(stdout, "rebuild-refs: %v\n", err)
			return 1
		}
		return rebuildRefs(ctx, env.get("DATABASE_URL"), serverURL, origins, stdout)
	}},
	{name: "redeliver-webhooks", writesLines: true, run: func(ctx context.Context, args []string, env settingValues, stdout, _ io.Writer) int {
		return redeliverWebhooks(ctx, args, env, stdout)
	}},
	{name: "census", run: func(ctx context.Context, args []string, env settingValues, stdout, stderr io.Writer) int {
		return census(ctx, args, env.get("DATABASE_URL"), stdout, stderr)
	}},
	{name: "graph-copies", run: func(ctx context.Context, args []string, env settingValues, stdout, stderr io.Writer) int {
		return graphCopies(ctx, args, env.get("DATABASE_URL"), stdout, stderr)
	}},
	{name: "versions", run: func(ctx context.Context, _ []string, env settingValues, stdout, stderr io.Writer) int {
		return versions(ctx, env.get("DATABASE_URL"), stdout, stderr)
	}},
	{name: "backfill-files", run: func(ctx context.Context, args []string, env settingValues, stdout, _ io.Writer) int {
		return backfillFiles(ctx, args, env.get("DATABASE_URL"), strings.TrimSpace(env.get("DISPATCH_FILE_STORE_BUCKET")), files.Open, stdout)
	}},
	{name: "lens-kind-add", run: func(ctx context.Context, args []string, env settingValues, stdout, stderr io.Writer) int {
		return lensKindAdd(ctx, args, env.get("DATABASE_URL"), stdout, stderr)
	}},
	{name: "premortem-convert", run: func(ctx context.Context, args []string, env settingValues, stdout, stderr io.Writer) int {
		return premortemConvert(ctx, args, env, stdout, stderr)
	}},
	{name: "keyword-versions-restore", run: func(ctx context.Context, args []string, env settingValues, stdout, _ io.Writer) int {
		return keywordVersionsRestore(ctx, args, env.get("DATABASE_URL"), stdout)
	}},
	{name: "refill-issue-list-times", run: func(ctx context.Context, args []string, env settingValues, stdout, _ io.Writer) int {
		return refillIssueListTimes(ctx, args, env.get("DATABASE_URL"), stdout)
	}},
	{name: "stored-order", run: func(ctx context.Context, args []string, env settingValues, stdout, _ io.Writer) int {
		return storedOrder(ctx, args, env.get("DATABASE_URL"), stdout)
	}},
	{name: "load-card-corpus", run: func(ctx context.Context, args []string, env settingValues, stdout, stderr io.Writer) int {
		return loadCardCorpus(ctx, args, env.get("DATABASE_URL"), stdout, stderr)
	}},
	{name: "delivery-audit", run: func(ctx context.Context, args []string, env settingValues, stdout, stderr io.Writer) int {
		return deliveryAudit(ctx, args, env.get("DATABASE_URL"), stdout, stderr)
	}},
	{name: "project-owner", run: func(ctx context.Context, args []string, env settingValues, stdout, stderr io.Writer) int {
		return giveProject(ctx, args, env, stdout, stderr)
	}},
	{name: "key-fill", run: func(ctx context.Context, args []string, env settingValues, stdout, stderr io.Writer) int {
		return keyFill(ctx, args, env.get("DATABASE_URL"), stdout, stderr)
	}},
	{name: "recount-search-words", run: func(ctx context.Context, args []string, env settingValues, stdout, stderr io.Writer) int {
		return recountSearchWords(ctx, args, env.get("DATABASE_URL"), stdout, stderr)
	}},
	{name: "config", run: configCommand},
	{name: "migrate", run: migrateCommand},
	{name: "issue-records", run: func(ctx context.Context, args []string, env settingValues, stdout, stderr io.Writer) int {
		return issueRecords(ctx, args, env.get("DATABASE_URL"), stdout, stderr)
	}},
	{name: "merge-window-tail", run: mergeWindowTail},
	{name: "versions-repack-check", run: versionsRepackCheck},
	{name: "settings", run: func(_ context.Context, _ []string, _ settingValues, stdout, stderr io.Writer) int {
		if err := writeSettings(stdout); err != nil {
			fmt.Fprintf(stderr, "settings: %v\n", err)
			return 1
		}
		return 0
	}},
	{name: "routes", run: func(_ context.Context, args []string, _ settingValues, stdout, stderr io.Writer) int {
		return writeRouteIndex(args, stdout, stderr)
	}},
	{name: "route-declarations", run: func(_ context.Context, args []string, _ settingValues, stdout, stderr io.Writer) int {
		return writeRouteDeclarations(args, stdout, stderr)
	}},
	{name: "mounted-paths", run: func(_ context.Context, args []string, _ settingValues, stdout, stderr io.Writer) int {
		return writeMountedPaths(args, stdout, stderr)
	}},
	{name: "operating-limits", run: func(_ context.Context, args []string, _ settingValues, stdout, stderr io.Writer) int {
		return writeOperatingLimits(args, stdout, stderr)
	}},
	{name: "problem-types", run: func(_ context.Context, args []string, _ settingValues, stdout, stderr io.Writer) int {
		return writeProblemTypes(args, stdout, stderr)
	}},
	{name: "openapi", run: func(_ context.Context, args []string, _ settingValues, stdout, stderr io.Writer) int {
		return writeOpenAPIDocument(args, stdout, stderr)
	}},
}

func subcommandNamed(name string) (subcommand, bool) {
	i := slices.IndexFunc(subcommands, func(sub subcommand) bool { return sub.name == name })
	if i < 0 {
		return subcommand{}, false
	}
	return subcommands[i], true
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

func runSubcommand(ctx context.Context, args []string, env settingValues, stdout, stderr io.Writer) int {
	if sub, ok := subcommandNamed(args[0]); ok {
		return sub.run(ctx, args[1:], env, stdout, stderr)
	}
	names := make([]string, len(subcommands))
	for i, sub := range subcommands {
		names[i] = sub.name
	}
	fmt.Fprintf(stderr, "envoy-dispatch: unknown subcommand %q; the subcommands are %s, and envoy-dispatch with no argument serves\n", args[0], strings.Join(names, ", "))
	return 2
}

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
	if err := app.WriteRouteIndex(stdout, *version); err != nil {
		fmt.Fprintf(stderr, "routes: %v\n", err)
		return 1
	}
	return 0
}

func writeOpenAPIDocument(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("openapi", flag.ContinueOnError)
	flags.SetOutput(stderr)
	version := flags.Int("version", 0, "the version of the API whose public document alone to write or check: 1 or 2; every document of this build where it is left out")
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
		path, fix := *out, "`envoy-dispatch openapi`"
		if file.Path == api.OpenAPITestHooksDocumentPath {
			fix = "`go run -tags testhooks ./cmd/dispatch openapi` in packages/envoy"
		}
		if path == "" {
			found, err := committedOpenAPIPath(file.Path)
			if err != nil {
				fmt.Fprintf(stderr, "openapi: %v\n", err)
				return 1
			}
			path = found
		} else {
			fix = fmt.Sprintf("`envoy-dispatch openapi --version %d --out %s`", file.Version, path)
		}
		if *out == "" {
			if *check {
				if err := openapifiles.Check(path, file.Bytes); err != nil {
					fmt.Fprintf(stderr, "%v\nRegenerate with %s and commit the entries.\n", err, fix)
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
			fmt.Fprintf(stderr, "%s is stale: run %s.\n", path, fix)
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

func openMigrated(ctx context.Context, label, databaseURL string, out io.Writer) (*store.Store, bool) {
	database, ok := openMigratedWithoutBlockSchema(ctx, label, databaseURL, out)
	if !ok {
		return nil, false
	}
	if err := events.RaiseIDs(ctx, database.Pool); err != nil {
		fmt.Fprintf(out, "%s: raise event ids: %v\n", label, err)
		database.Pool.Close()
		return nil, false
	}
	if err := schemanodes.InstallFromStore(poolguard.WithTransactionTracking(ctx), database.Pool); err != nil {
		fmt.Fprintf(out, "%s: install the block schema from the store: %v\n", label, err)
		database.Pool.Close()
		return nil, false
	}
	return database, true
}

func openMigratedWithoutBlockSchema(ctx context.Context, label, databaseURL string, out io.Writer) (*store.Store, bool) {
	if strings.TrimSpace(databaseURL) == "" {
		fmt.Fprintln(out, label+": DATABASE_URL is required")
		return nil, false
	}
	database, err := store.Open(ctx, databaseURL, migrationOptions()...)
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

const recipientsAtCommitSetting = "DISPATCH_RECIPIENTS_AT_COMMIT"

func recipientsByLookup(env settingValues) (bool, error) {
	return fillOff(env, recipientsAtCommitSetting)
}

func commandBroker(env settingValues) (*events.Broker, error) {
	byLookup, err := recipientsByLookup(env)
	if err != nil {
		return nil, err
	}
	return newBroker(byLookup), nil
}

func gatedDocumentService(database *store.Store, specRoots string, origins text.Origins, broker *events.Broker,
	// kept for one release: decisions-step
	dryRun bool,
	label string, out io.Writer) (*docs.Service, bool) {
	service := docs.New(docs.Deps{Store: database, Rooms: roombus.Unreachable(), Events: broker, Origins: origins,
		// kept for one release: decisions-step
		NoCompactionQueue: dryRun})
	if _, err := apiMoveDocuments.NewSpecForm(specRoots, origins, service); err != nil {
		fmt.Fprintf(out, "%s: %v\n", label, err)
		_ = service.Shutdown(context.Background())
		return nil, false
	}
	return service, true
}

func backfillBlockIDs(ctx context.Context, databaseURL, specRoots string, origins text.Origins, broker *events.Broker, out io.Writer) int {
	database, ok := openMigrated(ctx, "backfill-block-ids", databaseURL, out)
	if !ok {
		return 1
	}
	defer database.Pool.Close()
	service, ok := gatedDocumentService(database, specRoots, origins, broker,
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

func backfillGraphStore(ctx context.Context, databaseURL string, out io.Writer) int {
	database, ok := openMigrated(ctx, "backfill-graph-store", databaseURL, out)
	if !ok {
		return 1
	}
	defer database.Pool.Close()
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
	broker, err := commandBroker(env)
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
	documents, ok := gatedDocumentService(database, specRootsSetting(env), origins, broker,
		// kept for one release: decisions-step
		*dryRun,
		name, stdout)
	if !ok {
		return 1
	}
	defer documents.Shutdown(context.Background())
	step := docs.NewDecisionStep(database, buildCommit, slog.New(serverlog.NewHandler(stderr)))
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

func backfillAnchorBlocks(ctx context.Context, databaseURL, specRoots string, origins text.Origins, broker *events.Broker, out io.Writer) int {
	database, ok := openMigrated(ctx, "backfill-anchor-blocks", databaseURL, out)
	if !ok {
		return 1
	}
	defer database.Pool.Close()
	service, ok := gatedDocumentService(database, specRoots, origins, broker,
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

const keywordVersionsRestoreUsage = `usage: envoy-dispatch keyword-versions-restore
Undoes the narrowing of the keyword table's spec vectors (migration 20261202072449): it writes each issue version
that the keyword fill's pass stored with its spec's vector once (marked 'version' in
search_text_versions_spec) whole again, ts_filter(search, '{a}') || setweight(artifact_versions.search, 'C'),
and deletes its mark in the same statement, in batches of at most 200 rows and 2 MB of vectors, each one
transaction that first waits, for 1 s at most, for a batch of the keyword fill or of its pass under way;
then it deletes every 'row' mark. A mark of a table a reset has since emptied, whose token is not the
keyword fill's cursor row's, it deletes and writes no row.
Every narrowed version is whole again only once it exits 0 with failed=0.
It prints the line keyword-versions-restore: written=<n> failed=<n> stale=<n>, stale counting the marks of
a table a reset emptied that it deleted and wrote no row for, with failed_rows= naming the first ten
versions it could not write (whose spec version's vector is gone, or whose rebuilt whole vector's parts
reach the 1,000,000-byte size guard): each keeps its narrowed vector and its mark, and the run exits 1.
Where it refuses or stops, a second line says why, and the run exits 1.
It refuses, with exit 1, while a live server process of this build serves, since that process's pass
would narrow each version again: stop every process that serves, then run it again.
It opens and migrates the database DATABASE_URL names, and can be run again at any time.
`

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
		report += fmt.Sprintf("\nkeyword-versions-restore: refused: %v. Stop each of them, then run "+
			"keyword-versions-restore again", err)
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

func loadServerURL(env settingValues) string {
	envoyConfig, err := loadEnvoyConfig(env, config.LoadOptions{})
	if err != nil {
		logEnvoyConfigRefusal(err)
		os.Exit(1)
	}
	if envoyConfig.Dispatch == nil {
		return ""
	}
	return envoyConfig.Dispatch.ServerURL
}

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
	fmt.Fprintf(out, "backfill-anchor-blocks: comments=%d skipped=%d\n", result.Comments, result.Skipped)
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
