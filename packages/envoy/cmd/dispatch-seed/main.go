// Command dispatch-seed fills an empty, migrated Dispatch database with a deterministic data set.
// By default it writes ten times production's row counts at --scale 1, and that shape times
// --scale at any other. The expert-press profile uses a recent production census for six route
// traces. Each profile scales independently. Every key, uuid and timestamp comes from one fixed
// base time and one fixed random seed. The block ids come from a counter each version's render
// holds (renderVersion), so two runs of one profile at one scale write the same rows. Each
// document's history is that render's tree of its latest version, encoded as the server encodes a
// new document (documentHistory), so a room loads the document with the seed's block ids.
//
// It writes the rows and then indexes them with the server's own indexers (refs.PlanBlocks for a
// document's blocks, refs.IndexItem for a comment's or a message's), runs in its own
// transaction the plans that PlanBlocks and PlanAskParts return, and settles the state those
// writes leave owed: the block index, the item blocks, the task counts, the reference excerpts,
// the search table's queue (drained with the server's own batch, store.DrainSearchItemsQueue),
// the document_search fill's record (store.FillDocumentSearch, the server's own pass) and the
// keyword fill's cursor (settleKeywordFill, which runs the batches of the server's own fill with
// no rest between them, textversions.FillToHorizonUnpaced, to the newest seeded event). A Dispatch
// server started on the seeded database rewrites none of those; a server that rewrote them would
// make the two sides of a before-and-after measurement two different data sets. Each asks and
// ask_followers row names its ask's node, and no issue holds an ask api.RepairIssueAsks would
// withdraw or restore, so a server's boot runs neither the decisions step's first phase
// (graphcensus.BackfillAsks) nor that repair over a seeded row. No block ask names its issue's
// spec (planAsks), so the step's ticks find no work for its restore (graphcensus.ReadRestoreWork)
// and /healthz answers decisions_step_owed 0. Where the schema has meaning vectors, the seed
// creates each project's partition after creating its projects and before writing vectors, so the
// server's first partition pass has no seeded vectors to move or owners to repair. A server's
// first boot still runs the passes the seed does not settle - among them the session_titles fill,
// the embeddings project_key fill, the text tree fill, the refs forms index and the coverage counts
// fill - and none of them writes a document_search or search table row.
//
// Beside that data set it writes the Legion history of the largest project (write_legion.go): the
// daemon's setting and its observations, the runs and the plans the daemon recorded, a stored
// facts row of each issue Legion worked with the project's whole-read record, and the filings
// Legion's sessions made, whose sessions write their events, titled, in the event log. Those
// figures are production's own, per issue Legion worked, rather than ten times them: they are
// sized so that the Legion facts consumer's admission page of the project at --scale 1 is at
// least production INFRA's (sizes.admissionPage).
//
// Usage:
//
//	go run ./cmd/dispatch-seed --database-url <url> [--profile expert-press] [--scale <f>] [--embedded-fraction <f>] [--embedding-model <identity>] [--no-migrate]
//	go run ./cmd/dispatch-seed --database-url <url> [--profile expert-press] [--scale <f>] --repair-document-history
//	go run ./cmd/dispatch-seed --database-url <url> --check-document-history
//
// --repair-document-history writes the history the seed writes of each document (writeDocument)
// to every document of a database a seed of that profile and scale filled before the seed wrote
// histories, and nothing else (repairDocumentHistories). --check-document-history writes nothing:
// it loads every document of the database from its history and refuses the database where one
// does not load as its latest version (checkHistoriesLoad).
//
// Run --repair-document-history on a fixture no server serves, with its template flag cleared and
// connections allowed. A document that holds a history already, such as one of the 64 editable
// documents the transaction recipe writes through the API, is left as it is. A repaired fixture is
// a new fixture: seal it again with its counts and fingerprint, and have both arms of a comparison
// restore that one.
package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/pgdsn"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

// minScale and maxScale are the smallest and the largest --scale run takes. minScale is the
// scale the command's tests seed under each profile (TestRunSeedsATinyScaleUnderEachProfile),
// where each profile seeds two issues, neither of them with a parent. At 0.000075 and below the
// default profile seeds a single issue: newSizes rounds its 20,000 issues times the scale to the
// nearest row and holds the count at one (scaled), and the hub's first blocked_by link that
// blockedByLinks plans names the issue after the hub, which is not there. At 0.00003
// writeIssueLinks indexes past the end of the issues and the run panics after it has committed
// the projects, their architecture and that one issue. run refuses a scale outside the two
// before Seed connects, so such a run writes no row.
const (
	minScale float64 = 0.0001
	maxScale float64 = 1000
)

// run parses the command's arguments, seeds the database they name, repairs its documents'
// histories with --repair-document-history or checks them with --check-document-history, and
// reports what it wrote or read on stdout. Every refusal is written to stderr and answers a
// non-zero status, so a caller script reads the status and a person reads the reason.
func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	// Go's flag package quotes the argument it refuses (`invalid value "--database-url=<dsn>" for
	// flag -scale`, `bad flag syntax: ---database-url=<dsn>`), so its own output is discarded and
	// the refusal names the flag alone (flagRefusal).
	flags := flag.NewFlagSet("dispatch-seed", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	databaseURL := flags.String("database-url", "", "the Postgres URL of the database to fill (required)")
	profile := flags.String("profile", "", "use expert-press instead of the default measurement corpus")
	scale := flags.Float64("scale", 1, fmt.Sprintf("multiplier on the selected corpus, from %g to %g; 0.01 seeds about 200 issues in the default corpus", minScale, maxScale))
	noMigrate := flags.Bool("no-migrate", false, "do not migrate the database or build its search indexes; use it as somebody else migrated it")
	embeddedFraction := flags.String("embedded-fraction", "", "give a vector to this fraction of the issues and of every window row (above 0 and at most 1); omitted, the seed's own rule: every other issue and the first window of every other document, ask, comment and message")
	embeddingModel := flags.String("embedding-model", "", "write every vector under this model identity, such as the embedder identity of the server that will serve the database; omitted, "+defaultEmbeddingModel)
	repairHistory := flags.Bool("repair-document-history", false, "write the document history the seed writes to each document of a database a seed of this profile and scale filled without one, and change nothing else; the database is not migrated")
	checkHistory := flags.Bool("check-document-history", false, "write nothing: load every document of the database from its history, and fail where one does not load as its latest version")
	if err := flags.Parse(args); err != nil {
		if !errors.Is(err, flag.ErrHelp) {
			fmt.Fprintf(stderr, "dispatch-seed: %s; the argument is not printed, since it can be a database URL and its password\n", flagRefusal(err))
		}
		flags.SetOutput(stderr)
		flags.PrintDefaults()
		return 2
	}
	if flags.NArg() > 0 {
		// Never quoted: a DSN given without its flag is the likeliest argument, password and all.
		fmt.Fprintf(stderr, "dispatch-seed: %d unexpected argument(s), not printed, since one can be a database URL and its password; the command takes flags alone: give the database as --database-url\n", flags.NArg())
		return 2
	}
	if strings.TrimSpace(*databaseURL) == "" {
		fmt.Fprintln(stderr, "dispatch-seed: --database-url is required")
		return 2
	}
	// Before the store reads it: the store's refusal and its parse error name DATABASE_URL, the
	// server's setting, so a value given here is refused, or named as one the pool cannot parse
	// (pgx's own settings and the pool_* ones the store's pool reads), by the flag that holds it.
	if err := pgdsn.Refusal("--database-url", *databaseURL); err != nil {
		fmt.Fprintf(stderr, "dispatch-seed: %v\n", err)
		return 2
	}
	if _, err := pgxpool.ParseConfig(*databaseURL); err != nil {
		fmt.Fprintf(stderr, "dispatch-seed: %v\n", pgdsn.ConnectError("--database-url", *databaseURL, err))
		return 2
	}
	// The negated comparison also refuses NaN, for which every comparison is false.
	if !(*scale >= minScale) || *scale > maxScale {
		fmt.Fprintf(stderr, "dispatch-seed: --scale must be at least %g and at most %g; the argument is not printed\n", minScale, maxScale)
		return 2
	}
	if !validProfile(*profile) {
		fmt.Fprintln(stderr, "dispatch-seed: --profile must be omitted or set to expert-press")
		return 2
	}
	if *checkHistory {
		// The check reads the database alone, whatever filled it, so a flag that names what to
		// write is refused rather than taken to mean anything.
		for _, name := range []string{"profile", "scale", "no-migrate", "embedded-fraction", "embedding-model", "repair-document-history"} {
			if flagGiven(flags, name) {
				fmt.Fprintf(stderr, "dispatch-seed: --check-document-history takes --database-url alone, and writes nothing; omit --%s\n", name)
				return 2
			}
		}
		if err := checkDocumentHistory(ctx, *databaseURL, stdout); err != nil {
			fmt.Fprintf(stderr, "dispatch-seed: %v\n", err)
			return 1
		}
		return 0
	}
	if *repairHistory {
		// The repair writes what the profile and the scale plan of each document and reads no
		// other flag, so a flag of the seed's own is refused rather than taken to mean anything.
		for _, name := range []string{"no-migrate", "embedded-fraction", "embedding-model"} {
			if flagGiven(flags, name) {
				fmt.Fprintf(stderr, "dispatch-seed: --repair-document-history takes --database-url, --profile and --scale alone, and never migrates; omit --%s\n", name)
				return 2
			}
		}
		if err := repairDocumentHistory(ctx, *databaseURL, profileSizes(*profile, *scale), stdout); err != nil {
			fmt.Fprintf(stderr, "dispatch-seed: %v\n", err)
			return 1
		}
		return 0
	}
	var fraction float64
	if flagGiven(flags, "embedded-fraction") {
		// The value is never printed: a value this flag took can be a database URL or another
		// credential given after it.
		value, err := strconv.ParseFloat(strings.TrimSpace(*embeddedFraction), 64)
		if err != nil {
			fmt.Fprintln(stderr, "dispatch-seed: --embedded-fraction takes a number above 0 and at most 1; the argument is not printed, since it can be a database URL and its password")
			return 2
		}
		if _, err := newEmbeddingShare(value); err != nil {
			fmt.Fprintf(stderr, "dispatch-seed: --embedded-fraction %v; the argument is not printed, since it can be a credential meant for another flag\n", err)
			return 2
		}
		fraction = value
	}
	if flagGiven(flags, "embedding-model") && strings.TrimSpace(*embeddingModel) == "" {
		fmt.Fprintf(stderr, "dispatch-seed: --embedding-model takes a model identity and was given an empty one; omit it for %s\n", defaultEmbeddingModel)
		return 2
	}
	if err := Seed(ctx, Options{DatabaseURL: *databaseURL, Profile: *profile, Scale: *scale, EmbeddedFraction: fraction,
		EmbeddingModel: *embeddingModel, Migrate: !*noMigrate, Out: stdout}); err != nil {
		fmt.Fprintf(stderr, "dispatch-seed: %v\n", err)
		return 1
	}
	return 0
}

// flagGiven answers whether the command line set the flag name, so a flag whose empty value
// means nothing is told apart from one given empty.
func flagGiven(flags *flag.FlagSet, name string) bool {
	given := false
	flags.Visit(func(f *flag.Flag) { given = given || f.Name == name })
	return given
}

// flagRefusal is err, a parse error of Go's flag package, in words that name the flag and never
// the argument it refused, which can be a database URL given to the wrong flag
// (`--scale --database-url=<dsn>` gives -scale that URL as its value) or misspelt
// (`---database-url=<dsn>`). A name is printed only in a flag name's shape (flagNameShape): a
// misspelt flag can be the URL itself (`-postgres://<user>:<password>@…`).
func flagRefusal(err error) string {
	text := err.Error()
	if strings.HasPrefix(text, "invalid value ") || strings.HasPrefix(text, "invalid boolean value ") {
		// `invalid value "<value>" for flag -<name>: <why>`, `invalid boolean value "<value>" for -<name>: <why>`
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
		"flag provided but not defined: ": "is no flag dispatch-seed takes",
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

// flagNameShape is the shape of a flag's name: a letter, then letters, digits and "-".
var flagNameShape = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9-]*$`)

// Options are one run of the seed: the database it fills, how much of the full data set it writes
// (Scale), which rows get a vector (EmbeddedFraction: 0 is the seed's own rule, embeddingShare),
// the model every vector carries (EmbeddingModel: empty is defaultEmbeddingModel), whether it
// brings the database to the current schema itself, and where it reports.
type Options struct {
	DatabaseURL      string
	Profile          string
	Scale            float64
	EmbeddedFraction float64
	EmbeddingModel   string
	Migrate          bool
	Out              io.Writer
}

// Seed fills the database Options names and reports every row count, distribution and measurement
// subject it wrote. It migrates the database with store.Migrate, the way cmd/dispatch's own
// subcommands do (openMigrated), rather than by booting a server, whose loops would write to the
// data set it is building, and then builds the search indexes and drops the retired indexes as a
// server's boot does. --no-migrate leaves all three to the caller, which is what the two-commit
// measurement needs: the "before" side migrates from the release before this one and seeds with
// this tool, and that release's schema may hold no search_items or none of the indexes this
// release builds on it (TestSeedWithoutMigratingBuildsNoSearchIndex).
//
// The profile and embedded fraction are checked before the database is opened.
//
// The refusal comes before the migration, so a --database-url that names a database in use by
// mistake is refused with that database as it was found. Migrating it first would apply this
// release's schema changes to somebody else's database, and a refusal afterwards does not take
// that back.
func Seed(ctx context.Context, options Options) error {
	if !validProfile(options.Profile) {
		return errors.New("profile must be empty or expert-press")
	}
	var share embeddingShare
	if options.EmbeddedFraction != 0 {
		var err error
		if share, err = newEmbeddingShare(options.EmbeddedFraction); err != nil {
			return fmt.Errorf("the embedded fraction %w", err)
		}
	}
	s := profileSizes(options.Profile, options.Scale)
	out := options.Out
	if out == nil {
		out = io.Discard
	}
	database, err := store.Open(ctx, options.DatabaseURL)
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
		// The search indexes, as a server's boot builds them after its migrations on a table
		// this small (store.BuildSearchIndexes): the database is empty (refuseFilledDatabase), so
		// the builds take about a second, and the seed's rows of search_items go into them as a
		// server's own writes do. A server started on the seeded database then finds them built
		// and serves a search of the present from its first request, where on the seeded table it
		// would build them in the background first, for minutes.
		if _, err := database.BuildSearchIndexes(ctx); err != nil {
			return fmt.Errorf("build the search indexes: %w", err)
		}
		// The indexes this release retires (store.RetireIndexes), as a server drops them once it
		// serves: migration 0072 builds the all-kind graph on an empty database too, and the seed's
		// vectors would otherwise go into a graph no statement of this release reads.
		if _, err := database.RetireIndexes(ctx); err != nil {
			return fmt.Errorf("retire the retired indexes: %w", err)
		}
	}
	_, err = seed(ctx, database, s, share, cmp.Or(options.EmbeddingModel, defaultEmbeddingModel), out)
	return err
}

// profileSizes is the data set of profile at scale: the expert-press corpus, or the default one.
func profileSizes(profile string, scale float64) sizes {
	if profile == expertPressProfile {
		return newExpertPressSizes(scale)
	}
	return newSizes(scale)
}

// seed fills an open, migrated, empty database and answers the run, which holds the subjects the
// report printed. The tests seed the database storetest gave them through it, which is the same
// path Seed takes once it has opened and migrated one.
func seed(ctx context.Context, database *store.Store, sizes sizes, embedded embeddingShare, model string, out io.Writer) (*seedRun, error) {
	if sizes.expertPress {
		fmt.Fprintln(out, "dispatch-seed: profile", expertPressProfile)
	}
	fmt.Fprintf(out, "dispatch-seed: scale %g, random seed %d, base time %s, server URL %s\n",
		sizes.Scale, randomSeed, baseTime.Format(time.RFC3339), serverURL)
	fmt.Fprintf(out, "dispatch-seed: embedded rows: %s\n", embedded)
	run := &seedRun{database: database, sizes: sizes, embedded: embedded, model: model, out: out, started: time.Now()}
	if err := run.do(ctx); err != nil {
		return nil, err
	}
	return run, nil
}

// seedTables are the tables the refusal reads: the two every other row of the data set hangs off,
// and the two the seed writes first, so both a database somebody else is using and a half-written
// run of this command hold rows in one of them.
var seedTables = []string{"projects", "issues"}

// refuseFilledDatabase refuses a database that already holds Dispatch data. The seed writes fixed
// keys, so a second run would fail halfway through on a duplicate key and leave a half-written
// data set; and a database somebody else filled is not the data set a measurement compares
// against. It names what it found, so the caller knows which database it pointed at.
//
// It runs before this command writes anything, the migration included, so the database it reads
// may carry no Dispatch schema at all: a table that is not there holds no row, and an empty
// database and one carrying an empty schema both pass it. Each table's presence is asked of the
// catalogue first (schemaCarriesTable).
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

// schemaCarriesTable answers whether the database's schema carries table, read from the catalogue
// (to_regclass). Every statement of the seed that names a table a schema may not carry asks here
// first, since a statement naming a table that does not exist fails whole when Postgres parses it,
// before any case or coalesce around it decides anything.
func schemaCarriesTable(ctx context.Context, database *store.Store, table string) (bool, error) {
	var present bool
	if err := database.Pool.QueryRow(ctx, `select to_regclass($1) is not null`, table).Scan(&present); err != nil {
		return false, fmt.Errorf("look for the %s table: %w", table, err)
	}
	return present, nil
}
