// Command dispatch-seed fills an empty Dispatch database, which it first migrates unless
// --no-migrate is given, with a deterministic data set.
// By default it writes the row counts of sizes.go at --scale 1, and most of them times --scale at any
// other. The expert-press profile uses a recent production census. Each profile scales
// independently. Every key, uuid and timestamp comes from one fixed
// base time and one fixed random seed. The block ids come from a counter each version's render
// holds (renderVersion), so two runs of one profile at one scale write the same rows.
//
// It writes the rows and then indexes them with the server's own indexers (refs.PlanBlocks for a
// document's blocks, refs.IndexItem for a comment's or a message's), runs in its own
// transaction the plans that PlanBlocks and PlanAskParts return, and settles the state those
// writes leave owed: the block index, the item blocks, the task counts, the reference excerpts,
// the search table's queue (drained with the server's own batch, store.DrainSearchItemsQueueIn) and
// the keyword fill's cursor (settleKeywordFill, which runs the batches of the server's own fill with
// no rest between them, filltest.ToHorizonUnpaced, to the newest seeded event). A Dispatch
// server started on the seeded database rewrites none of those; a server that rewrote them would
// make the two sides of a before-and-after measurement two different data sets. Each asks and
// ask_followers row names its ask's node, and no issue holds an ask the server's ask repair
// (usecases.RunIssueAskRepair) would withdraw or restore. Where the schema has meaning vectors, the seed
// creates the partition of each project that may have one (expert-press has two private projects,
// which have none) after creating its projects and before writing vectors, so the
// server's first partition pass has no seeded vectors to move or owners to repair. The release
// step (envoy-dispatch migrate, or a step-off boot) still runs, from their start, the release
// passes the seed does not settle. A serving process runs the text tree fill, the refs forms index,
// the recount of the coverage counts and the activation of the search upkeep, whose state the seed
// returns to inactive before its first write. None of them writes a document_search or search table
// row.
//
// Beside that data set it writes the Legion history of the largest project (write_legion.go): the
// daemon's setting and its observations, the runs and the plans the daemon recorded, a stored
// facts row of each issue Legion worked with the project's whole-read record, and the filings
// Legion's sessions made, whose sessions write their events, titled, in the event log. Those
// figures are production's own, per issue Legion worked: they are sized so that the admission page
// of the project at --scale 1 is at least production INFRA's (sizes.admissionPage).
//
// The seed opens every connection with statement_timeout=0: openSeedStore puts that setting in the
// configuration of its store, so each connection sends it at its start in place of the role's
// default, and every pool the store opens copies it. The role that migrates
// the database gets a 30 s default (migration 20261224031500_role_statement_timeout), which bounds
// a server's statements, while the seed is a one-off bulk load of a database it alone writes, whose
// statements grow with --scale.
//
// Usage:
//
//	go run ./cmd/dispatch-seed --database-url <url> [--application-name <name>] [--profile expert-press] [--scale <f>] [--no-migrate]
//	go run ./cmd/dispatch-seed --database-url-file <file> --stored-questions < asks.jsonl
//
// --stored-questions reads asks from stdin and writes each one's question, with its event, the
// event's keyword version and its parts, and nothing else (StoreQuestions), for loadgen seed-asks,
// which seeds through Dispatch's routes questions the create's cap would refuse.
// --database-url-file names a file that holds the database's URL, in place of --database-url.
//
// --answered-questions and --answered-in-largest add answered questions to the default corpus until
// it holds as many as they say, in all and in the largest project. --embedder-identity writes the
// vectors under the identity of the embedder that a server will run with, on every row of
// embeddings, and pauses the build of the per-project vector graphs. That server then keeps the
// vectors and has nothing to embed or build while it is measured.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/pgdsn"
	"github.com/sjawhar/envoy/pgdsn/pgdsnflag"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

const (
	minScale float64 = 0.0001
	maxScale float64 = 1000
)

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("dispatch-seed", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	databaseURL := flags.String("database-url", "", "the Postgres URL of the database to fill (required)")
	applicationName := flags.String("application-name", "", "root Postgres application name; omitted keeps the connection settings, explicitly empty clears it")
	databaseURLFile := flags.String("database-url-file", "", "a file holding the --database-url value, so no password reaches the command line")
	storedQuestions := flags.Bool("stored-questions", false, "read asks from stdin, one {\"id\", \"question\"} JSON object a line, and store each question over the one a create cut to the question cap, with its event, the event's keyword version and its parts, as an ask written before the cap holds it; nothing else is written, and the Dispatch that serves the database writes the search windows of the parts")
	profile := flags.String("profile", "", "use expert-press instead of the default measurement corpus")
	scale := flags.Float64("scale", 1, fmt.Sprintf("multiplier on the selected corpus, from %g to %g; 0.01 seeds about 200 issues in the default corpus", minScale, maxScale))
	noMigrate := flags.Bool("no-migrate", false, "do not migrate the database or build its search indexes; use it as somebody else migrated it")
	inboxReader := flags.String("inbox-reader", "", "with expert-press, give this login a heavy reader's Inbox: 150 open asks waiting on it, 600 Inbox threads (80 unread), 40 agent conversations (10 unread), 1,000 dismissed threads and 300 answered asks")
	answered := flags.Int("answered-questions", 0, "with --answered-in-largest, how many answered questions the default corpus holds in all; more than it answers by itself")
	answeredInLargest := flags.Int("answered-in-largest", 0, "with --answered-questions, how many of them are in the largest project")
	embedder := flags.String("embedder-identity", "", "write every row of embeddings a vector under this embedder's identity, such as azure:<endpoint host>/<deployment>, and pause the build of the per-project vector graphs, so that a server with that embedder has no vector to make (default: "+embeddingModel+" on part of the rows)")
	if err := flags.Parse(args); err != nil {
		if !errors.Is(err, flag.ErrHelp) {
			fmt.Fprintf(stderr, "dispatch-seed: %s; the argument is not printed, since it can be a database URL and its password\n", pgdsnflag.FlagRefusal(flags.Name(), err))
		}
		flags.SetOutput(stderr)
		flags.PrintDefaults()
		return 2
	}
	if flags.NArg() > 0 {
		fmt.Fprintf(stderr, "dispatch-seed: %d unexpected argument(s), not printed, since one can be a database URL and its password; the command takes flags alone: give the database as --database-url\n", flags.NArg())
		return 2
	}
	var application *string
	flags.Visit(func(f *flag.Flag) {
		if f.Name == "application-name" {
			application = applicationName
		}
	})
	urlFlag := "--database-url"
	if *databaseURLFile != "" {
		if *databaseURL != "" {
			_, _ = fmt.Fprintln(stderr, "dispatch-seed: give the database as --database-url or --database-url-file, not both")
			return 2
		}
		read, err := os.ReadFile(*databaseURLFile)
		if err != nil {
			_, _ = fmt.Fprintln(stderr, "dispatch-seed: --database-url-file names no file this command can read; the value is not printed, since it can be a database URL and its password")
			return 2
		}
		*databaseURL, urlFlag = strings.TrimSpace(string(read)), "--database-url-file"
	}
	if *storedQuestions {
		return runStoredQuestions(ctx, flags, urlFlag, *databaseURL, stdout, stderr)
	}
	if err := pgdsnflag.CheckFlag(urlFlag, *databaseURL); err != nil {
		fmt.Fprintf(stderr, "dispatch-seed: %v\n", err)
		return 2
	}
	sizes, err := flagSizes(*profile, *scale, *inboxReader)
	if err == nil {
		sizes.answered = answeredQuestions{Total: *answered, InLargest: *answeredInLargest}
		sizes.embedder = strings.TrimSpace(*embedder)
		err = sizes.answered.check(*profile)
	}
	if err != nil {
		fmt.Fprintf(stderr, "dispatch-seed: %v\n", err)
		return 2
	}
	if err := Seed(ctx, Options{DatabaseURL: *databaseURL, ApplicationName: application, Sizes: sizes, Migrate: !*noMigrate, Out: stdout}); err != nil {
		fmt.Fprintf(stderr, "dispatch-seed: %v\n", err)
		return 1
	}
	return 0
}

func runStoredQuestions(ctx context.Context, flags *flag.FlagSet, urlFlag, databaseURL string, stdout, stderr io.Writer) int {
	refused := false
	flags.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "database-url", "database-url-file", "stored-questions":
		default:
			_, _ = fmt.Fprintf(stderr, "dispatch-seed: --%s cannot be used with --stored-questions\n", f.Name)
			refused = true
		}
	})
	if refused {
		return 2
	}
	if err := pgdsnflag.CheckFlag(urlFlag, databaseURL); err != nil {
		_, _ = fmt.Fprintf(stderr, "dispatch-seed: %v\n", err)
		return 2
	}
	stored, err := StoreQuestions(ctx, databaseURL, os.Stdin)
	_, _ = fmt.Fprintf(stdout, "stored %d questions over the create's cap\n", stored)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "dispatch-seed: %v\n", err)
		return 1
	}
	return 0
}

// Options are one run of the seed: the database it fills, how much it writes (Sizes), whether it
// brings the database to the current schema itself, and where it reports. A nil ApplicationName
// preserves the expanded connection settings; a nonnil value selects the root name, including an
// explicitly empty name.
type Options struct {
	DatabaseURL     string
	ApplicationName *string
	Sizes           sizes
	Migrate         bool
	Out             io.Writer
}

// Seed fills the database Options names and reports every row count, distribution and measurement
// subject it wrote. It migrates the database with store.Migrate, the way cmd/dispatch's own
// subcommands do (openMigrated), rather than by booting a server, whose loops would write to the
// data set it is building, and then builds the search indexes and drops the retired indexes as a
// server's boot does. --no-migrate leaves all three to the caller, which is what the two-commit
// measurement needs: the "before" side migrates from the release before this one and seeds with
// this tool, and that release's schema may hold no search_items or none of the indexes this
// release builds on it (TestSeedWithoutMigratingBuildsNoSearchIndex). What this release's writers
// need and such a schema lacks (laterObjects), the seed makes and drops again. Of the migration of a
// function or a column it runs the object's own statements alone, since the rest can refuse an older schema.
//
// The refusal comes before the migration, so a --database-url that names a database in use by
// mistake is refused with that database as it was found. Migrating it first would apply this
// release's schema changes to somebody else's database, and a refusal afterwards does not take
// that back.
func Seed(ctx context.Context, options Options) error {
	out := options.Out
	if out == nil {
		out = io.Discard
	}
	database, err := openSeedStore(ctx, options.DatabaseURL, options.ApplicationName)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer database.Pool.Close()
	if err := refuseFilledDatabase(ctx, database); err != nil {
		return err
	}
	if options.Migrate {
		if err := database.Migrate(ctx); err != nil {
			return fmt.Errorf("migrate database: %w", err)
		}
		if _, err := database.BuildSearchIndexes(ctx); err != nil {
			return fmt.Errorf("build the search indexes: %w", err)
		}
		if _, err := database.RetireIndexes(ctx); err != nil {
			return fmt.Errorf("retire the retired indexes: %w", err)
		}
	}
	if held, err := schemaCarriesTable(ctx, database, "embedding_queue"); err != nil {
		return err
	} else if !held {
		return errors.New("the database has no table embedding_queue, in which the seed writes each text that waits for its vector; " +
			"migrate it to legion-envoy-v65.6.0 or later, or seed it without --no-migrate")
	}
	return withLaterObjects(ctx, database, func() error {
		_, err := seed(ctx, database, options.Sizes, out)
		return err
	})
}

type laterObject struct {
	kind, name, arguments string
	migration             int
}

var laterObjects = []laterObject{
	{"view", "public.document_block_history", "", 20261228084004},
	{"view", "public.document_block_text_store", "", 20261229010500},
	{"function", "public.embedding_windows_dequeue", "(text, text, text[])", 20261230112931},
	{"function", "public.embedding_queue_windows", "(text, text)", 20261230225300},
	{"column", "refs_forms_owed", "rule", 20270101050000},
}

func (o laterObject) held(ctx context.Context, database *store.Store) (bool, error) {
	var held bool
	switch o.kind {
	case "view":
		return schemaCarriesTable(ctx, database, o.name)
	case "column":
		if err := database.Pool.QueryRow(ctx, `select exists (select from pg_attribute
			where attrelid = to_regclass($1) and attname = $2 and not attisdropped)`, o.name, o.arguments).Scan(&held); err != nil {
			return false, fmt.Errorf("look for the column %s of %s: %w", o.arguments, o.name, err)
		}
		return held, nil
	}
	if err := database.Pool.QueryRow(ctx, `select to_regprocedure($1) is not null`, o.name+o.arguments).Scan(&held); err != nil {
		return false, fmt.Errorf("look for the function %s: %w", o.name, err)
	}
	return held, nil
}

func (o laterObject) statements() (string, error) {
	text, err := store.MigrationText(o.migration)
	if err != nil || o.kind == "view" {
		return text, err
	}
	prefixes := []string{"create function " + o.name + "(", "revoke execute on function " + o.name + "("}
	if o.kind == "column" {
		prefixes = []string{"alter table " + o.name + " add column " + o.arguments + " "}
	}
	var own []string
	for _, statement := range pgmigrate.Statements(text) {
		if slices.ContainsFunc(prefixes, func(prefix string) bool { return strings.HasPrefix(statement, prefix) }) {
			own = append(own, statement)
		}
	}
	if len(own) != len(prefixes) {
		return "", fmt.Errorf("migration %d holds %d statements that make the %s %s, want %d", o.migration, len(own), o.kind, o.name, len(prefixes))
	}
	return strings.Join(own, ";\n"), nil
}

func (o laterObject) drop() string {
	if o.kind == "column" {
		return "alter table " + o.name + " drop column " + o.arguments
	}
	return "drop " + o.kind + " " + o.name + o.arguments
}

func withLaterObjects(ctx context.Context, database *store.Store, fill func() error) (err error) {
	var made []laterObject
	defer func() {
		dropping, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		for _, object := range made {
			if _, dropErr := database.Pool.Exec(dropping, object.drop()); dropErr != nil {
				err = errors.Join(err, fmt.Errorf("drop the seed's %s %s: %w", object.kind, object.name, dropErr))
			}
		}
	}()
	for _, object := range laterObjects {
		held, err := object.held(ctx, database)
		if err != nil {
			return err
		}
		if held {
			continue
		}
		statements, err := object.statements()
		if err != nil {
			return err
		}
		if err := database.Pool.AcquireFunc(ctx, func(conn *pgxpool.Conn) error {
			_, err := conn.Exec(ctx, statements)
			return err
		}); err != nil {
			return fmt.Errorf("make the %s %s for the seed: %w", object.kind, object.name, err)
		}
		made = append(made, object)
	}
	return fill()
}

func flagSizes(profile string, scale float64, inboxReader string) (sizes, error) {
	if !(scale >= minScale) || scale > maxScale {
		return sizes{}, fmt.Errorf("--scale must be at least %g and at most %g, not %v", minScale, maxScale, scale)
	}
	if !validProfile(profile) {
		return sizes{}, errors.New("--profile must be omitted or set to expert-press")
	}
	login := strings.TrimSpace(inboxReader)
	if login != "" && (profile != expertPressProfile || strings.ContainsAny(login, " \t\n") || !strings.Contains(login, "@")) {
		return sizes{}, errors.New("--inbox-reader takes a login such as reader@example.com, with --profile expert-press")
	}
	return seedSizes(profile, scale, login), nil
}

func seedSizes(profile string, scale float64, inboxReader string) sizes {
	if profile == expertPressProfile {
		s := newExpertPressSizes(scale)
		s.reader = heavyInboxReader(model.CanonicalLogin(inboxReader))
		return s
	}
	return newSizes(scale)
}

func seed(ctx context.Context, database *store.Store, sizes sizes, out io.Writer) (*seedRun, error) {
	if sizes.expertPress {
		fmt.Fprintln(out, "dispatch-seed: profile", expertPressProfile)
	}
	fmt.Fprintf(out, "dispatch-seed: scale %g, random seed %d, base time %s, server URL %s\n",
		sizes.Scale, randomSeed, baseTime.Format(time.RFC3339), serverURL)
	run := &seedRun{database: database, sizes: sizes, out: out, started: time.Now()}
	if err := run.do(ctx); err != nil {
		return nil, err
	}
	return run, nil
}

var seedTables = []string{"projects", "issues"}

func openSeedStore(ctx context.Context, databaseURL string, applicationName *string) (*store.Store, error) {
	config, err := seedConfig(databaseURL, applicationName)
	if err != nil {
		return nil, err
	}
	return store.OpenConfig(ctx, config)
}

// seedConfig is what the store reads in databaseURL, with no statement timeout and with applicationName where one is
// given. It sets them on the configuration and leaves the URL alone: pgx reads some URLs in another way than net/url.
func seedConfig(databaseURL string, applicationName *string) (*pgxpool.Config, error) {
	config, err := store.ReadConfig(databaseURL)
	if err != nil {
		return nil, err
	}
	params := config.ConnConfig.RuntimeParams
	if applicationName != nil {
		pgdsn.SetRuntimeParam(params, "application_name", *applicationName)
	}
	pgdsn.SetRuntimeParam(params, "statement_timeout", "0")
	return config, nil
}

func refuseFilledDatabase(ctx context.Context, database *store.Store) error {
	found := make([]string, 0, len(seedTables))
	for _, table := range seedTables {
		present, err := schemaCarriesTable(ctx, database, table)
		if err != nil {
			return err
		}
		if !present {
			continue
		}
		var rows int
		if err := database.Pool.QueryRow(ctx,
			`select count(*) from `+pgx.Identifier{table}.Sanitize()).Scan(&rows); err != nil {
			return fmt.Errorf("count the rows already in %s: %w", table, err)
		}
		if rows > 0 {
			found = append(found, fmt.Sprintf("%d %s rows", rows, table))
		}
	}
	if len(found) == 0 {
		return nil
	}
	return errors.New("the database already holds data (" + strings.Join(found, " and ") +
		"); dispatch-seed fills an empty database, so drop it and create it again")
}

func schemaCarriesTable(ctx context.Context, database *store.Store, table string) (bool, error) {
	var present bool
	if err := database.Pool.QueryRow(ctx, `select to_regclass($1) is not null`, table).Scan(&present); err != nil {
		return false, fmt.Errorf("look for the %s table: %w", table, err)
	}
	return present, nil
}
