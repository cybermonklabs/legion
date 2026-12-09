// Command dispatch-seed fills an empty, migrated Dispatch database with a deterministic data set.
// By default it writes ten times production's row counts at --scale 1, and that shape times
// --scale at any other. The expert-press profile uses a recent production census for six route
// traces. Each profile scales independently. Every key, uuid and timestamp comes from one fixed
// base time and one fixed random seed. The block ids come from a counter each version's render
// holds (renderVersion), so two runs of one profile at one scale write the same rows.
//
// It writes the rows and then indexes them with the server's own indexers (refs.PlanBlocks for a
// document's blocks, and for a comment's and a message's refs.IndexItem's plan, refs.PlanItemIndex,
// queued on the comment batch's own write phase or run as IndexItem runs it), runs in its own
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
// and /healthz answers decisions_step_owed 0. A server's first boot on the default data set still
// runs, from their start, the boot passes the seed does not settle - among them the session_titles
// fill, the embeddings project_key fill, the text tree fill, the refs forms index and the coverage
// counts fill - and none of them writes a document_search or search table row.
//
// With --counts <file> it seeds one named shape in place of that data set (shape_counts.go,
// shape.go, shape_text.go, write_shape.go, write_shape_parts.go): the resolved counts a measure of
// the web app's work runs on, written as JSON by `bun run shapes:counts` in packages/dispatch
// and read strictly. Every kind of the shape - its projects, the INFRA-3862-shaped and
// INFRA-1196-shaped issues, the three copies, the open asks, the priorities, every other issue and
// the events of its day - goes through the writers and indexers above, and the subject issues'
// documents through the document service, so they read back whole. A shape then settles what a
// server's start runs on stored data (settle_start.go): every blocking pass before its listen,
// every finite fill it starts, and the compaction of every document doc_compaction_owed names,
// so a server started on it finds none of that work owed. --subjects <file> writes the rows
// the shape names (ShapeSubjects), for the measure to open its pages. A --counts seed runs
// no migration, whatever --no-migrate says: it fills a database the migrations have reached,
// refusing any other (seedShape), as a clone of the server's migrated template is one.
//
// With --template-on <server url> --shape <name> it makes that clone itself, the shape's template
// (template.go): a database of the server cloned from the server's one migrated template, which
// storetest's Open uses too, seeded with --counts, and found again by later runs of the same counts
// file, build and migrations; --template-out <file> names it for the next step. --clone-from
// <template> makes the database --database-url names a copy of a shape's template (clone.go), with
// --replace dropping it first. Each step that seeds a shape's template, and each clone, prints one
// `shape-seed {json}` line and fails past its time and size bounds (shapeline.go).
//
// Usage:
//
//	go run ./cmd/dispatch-seed --database-url <url> [[--profile expert-press] [--scale <f>] | --counts <file> [--subjects <file>]] [--no-migrate]
//	go run ./cmd/dispatch-seed --counts <file> --template-on <server url> --shape <name> [--subjects <file>] [--template-out <file> [--hold]]
//	go run ./cmd/dispatch-seed --clone-from <template> --database-url <url> [--replace]
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/signal"
	"regexp"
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

// run parses the command's arguments, seeds the database they name and reports what it wrote on
// stdout. Every refusal is written to stderr and answers a non-zero status, so a caller script
// reads the status and a person reads the reason.
func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	// Go's flag package quotes the argument it refuses (`invalid value "--database-url=<dsn>" for
	// flag -scale`, `bad flag syntax: ---database-url=<dsn>`), so its own output is discarded and
	// the refusal names the flag alone (flagRefusal).
	flags := flag.NewFlagSet("dispatch-seed", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	databaseURL := flags.String("database-url", "", "the Postgres URL of the database to fill, or with --clone-from to make (required but with --template-on)")
	profile := flags.String("profile", "", "use expert-press instead of the default measurement corpus (cannot be used with --counts)")
	scale := flags.Float64("scale", 1, "multiplier on the selected corpus; 0.01 seeds about 200 issues in the default corpus")
	counts := flags.String("counts", "", "path to a resolved shape counts JSON file (cannot be used with --scale or --profile); its seed runs no migration")
	subjects := flags.String("subjects", "", "path to write the seeded shape's subjects JSON file (requires --counts)")
	noMigrate := flags.Bool("no-migrate", false, "do not migrate the database; use it as somebody else migrated it (a --counts seed never migrates)")
	templateOn := flags.String("template-on", "", "the Postgres URL of the server to find or make the shape's template on, in place of --database-url (requires --counts and --shape)")
	shape := flags.String("shape", "", "the shape whose template --template-on finds or makes: "+strings.Join(shapeNames(), ", "))
	templateOut := flags.String("template-out", "", "path to write the hand-off file that names the shape's template (requires --template-on)")
	cloneFrom := flags.String("clone-from", "", "a shape's template, which --template-on made, to copy into the database --database-url names")
	replace := flags.Bool("replace", false, "drop the database --database-url names before the clone (requires --clone-from)")
	hold := flags.Bool("hold", false, "hold the shape template and process slot until stdin closes (requires --template-on and --template-out)")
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
	visited := map[string]bool{}
	flags.Visit(func(f *flag.Flag) { visited[f.Name] = true })
	switch {
	case *cloneFrom != "":
		for _, other := range []string{"counts", "subjects", "profile", "scale", "no-migrate", "template-on", "shape", "template-out", "hold"} {
			if visited[other] {
				fmt.Fprintf(stderr, "dispatch-seed: --clone-from cannot be used with --%s: it takes --database-url and --replace alone\n", other)
				return 2
			}
		}
		if code := refuseServerURL(stderr, "--database-url", *databaseURL); code != 0 {
			return code
		}
		return cloneStep{template: *cloneFrom, databaseURL: *databaseURL, replace: *replace}.run(ctx, stdout, stderr)
	case *replace:
		fmt.Fprintln(stderr, "dispatch-seed: --replace requires --clone-from")
		return 2
	case *templateOn != "":
		if *counts == "" || *shape == "" {
			fmt.Fprintln(stderr, "dispatch-seed: --template-on requires --counts and --shape")
			return 2
		}
		if visited["database-url"] || visited["scale"] || visited["profile"] {
			fmt.Fprintln(stderr, "dispatch-seed: --template-on cannot be used with --database-url, --scale or --profile: it makes the shape's template, a database of its own, on the server it names")
			return 2
		}
		if code := refuseServerURL(stderr, "--template-on", *templateOn); code != 0 {
			return code
		}
		if *hold && *templateOut == "" {
			fmt.Fprintln(stderr, "dispatch-seed: --hold requires --template-out")
			return 2
		}
		executable, err := os.Executable()
		if err != nil {
			fmt.Fprintf(stderr, "dispatch-seed: find the seed's executable, whose digest names the shape's template: %v\n", err)
			return 1
		}
		return templateStep{countsPath: *counts, server: *templateOn, shape: *shape, subjectsPath: *subjects,
			outPath: *templateOut, executable: executable, hold: *hold, input: os.Stdin}.run(ctx, stdout, stderr)
	case *shape != "" || *templateOut != "" || *hold:
		fmt.Fprintln(stderr, "dispatch-seed: --shape, --template-out and --hold require --template-on")
		return 2
	}
	if code := refuseDSN(stderr, "--database-url", *databaseURL); code != 0 {
		return code
	}
	if *counts != "" && visited["scale"] {
		fmt.Fprintln(stderr, "dispatch-seed: --counts cannot be used with --scale")
		return 2
	}
	if *counts != "" && visited["profile"] {
		fmt.Fprintln(stderr, "dispatch-seed: --counts cannot be used with --profile")
		return 2
	}
	if *subjects != "" && *counts == "" {
		fmt.Fprintln(stderr, "dispatch-seed: --subjects requires --counts")
		return 2
	}
	if *counts == "" && (!(*scale > 0) || *scale > 1000) {
		fmt.Fprintf(stderr, "dispatch-seed: --scale must be above 0 and at most 1000, not %v\n", *scale)
		return 2
	}
	if !validProfile(*profile) {
		fmt.Fprintln(stderr, "dispatch-seed: --profile must be omitted or set to expert-press")
		return 2
	}
	if err := Seed(ctx, Options{
		DatabaseURL:  *databaseURL,
		Profile:      *profile,
		Scale:        *scale,
		CountsPath:   *counts,
		SubjectsPath: *subjects,
		Migrate:      !*noMigrate,
		Out:          stdout,
	}); err != nil {
		fmt.Fprintf(stderr, "dispatch-seed: %v\n", err)
		return 1
	}
	return 0
}

// refuseDSN refuses value as the Postgres DSN setting names, answering 2, where it is empty, where
// it is refused before Postgres is asked (pgdsn.Refusal: the store's refusal and its parse error
// name DATABASE_URL, the server's setting, so the value is refused here by the flag that holds it),
// or where the pool cannot parse it (pgx's own settings and the pool_* ones the store's pool reads);
// otherwise it answers 0.
func refuseDSN(stderr io.Writer, setting, value string) int {
	if strings.TrimSpace(value) == "" {
		fmt.Fprintf(stderr, "dispatch-seed: %s is required\n", setting)
		return 2
	}
	if err := pgdsn.Refusal(setting, value); err != nil {
		fmt.Fprintf(stderr, "dispatch-seed: %v\n", err)
		return 2
	}
	if _, err := pgxpool.ParseConfig(value); err != nil {
		fmt.Fprintf(stderr, "dispatch-seed: %v\n", pgdsn.ConnectError(setting, value, err))
		return 2
	}
	return 0
}

// refuseServerURL is refuseDSN for the template and clone steps, which name other databases of the
// server value names (its postgres database, a build, a template), so value is a postgres:// URL,
// whose database they replace, and never a keyword/value DSN.
func refuseServerURL(stderr io.Writer, setting, value string) int {
	if code := refuseDSN(stderr, setting, value); code != 0 {
		return code
	}
	if parsed, err := url.Parse(value); err != nil || (parsed.Scheme != "postgres" && parsed.Scheme != "postgresql") {
		fmt.Fprintf(stderr, "dispatch-seed: %s must be a postgres:// URL, since the step names other databases of its server\n", setting)
		return 2
	}
	return 0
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

// Options are one run of the seed: the database it fills, the corpus it writes (Profile, empty for
// the default one) and how much of it (Scale), or the resolved counts file of the named shape it
// writes in their place (CountsPath, which takes no Profile and no Scale) and the file it writes
// that shape's subjects to (SubjectsPath, empty for none), whether it brings the database to the
// current schema itself (Migrate, of a corpus alone: a shape's seed never migrates), and where it
// reports.
type Options struct {
	DatabaseURL  string
	Profile      string
	Scale        float64
	CountsPath   string
	SubjectsPath string
	Migrate      bool
	Out          io.Writer
}

// Seed fills the database Options names. Of the default data set it reports every row count,
// distribution and measurement subject it wrote (report); of a shape (CountsPath) it writes a line
// for each step and the subjects file instead (seedShape), and runs no migration whatever Migrate
// says. The default data set's seed migrates the database with store.Migrate where Migrate is set
// (migrateDatabase), the way cmd/dispatch's own subcommands do (openMigrated), rather than by
// booting a server, whose loops would write to the data set it is building. --no-migrate leaves
// that to the caller, which is what the two-commit measurement needs: the "before" side migrates
// from the release before this one and seeds with this tool.
//
// The refusal comes before the migration, so a --database-url that names a database in use by
// mistake is refused with that database as it was found. Migrating it first would apply this
// release's own schema change - this change's ten migrations, 20261101182419 to 20261101182522,
// which no release has run yet - to somebody else's database, and a refusal afterwards does not
// take that back.
func Seed(ctx context.Context, options Options) error {
	if !validProfile(options.Profile) {
		return errors.New("profile must be empty or expert-press")
	}
	if options.CountsPath != "" && options.Profile != "" {
		return errors.New("a shape (CountsPath) takes no profile")
	}
	var s sizes
	if options.Profile == expertPressProfile {
		s = newExpertPressSizes(options.Scale)
	} else {
		s = newSizes(options.Scale)
	}
	out := options.Out
	if out == nil {
		out = io.Discard
	}
	if options.CountsPath != "" {
		shapeCounts, err := readShapeCounts(options.CountsPath)
		if err != nil {
			return fmt.Errorf("read --counts %s: %w", options.CountsPath, err)
		}
		// A counts file alone names no shape: its shape-seed-document lines say so (unnamedShape).
		return seedShape(ctx, options.DatabaseURL, "", shapeCounts, options.SubjectsPath, out, false)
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
		if err := migrateDatabase(ctx, database, out); err != nil {
			return err
		}
	}
	_, err = seed(ctx, database, s, out)
	return err
}

// migrateDatabase brings database to the schema of the migrations the seed's build embeds
// (store.Migrate), and then prints `dispatch-seed: migrated <database> to <newest migration>`
// before any other line of the seed, so a log shows every seed that migrated a database of its own.
func migrateDatabase(ctx context.Context, database *store.Store, out io.Writer) error {
	if err := database.Migrate(ctx); err != nil {
		return fmt.Errorf("migrate database: %w", err)
	}
	var name string
	var newest int64
	if err := database.Pool.QueryRow(ctx,
		`select current_database(), (select coalesce(max(version), 0)::bigint from schema_migrations)`).Scan(&name, &newest); err != nil {
		return fmt.Errorf("read the migration the database reached: %w", err)
	}
	fmt.Fprintf(out, "dispatch-seed: migrated %s to %d\n", name, newest)
	return nil
}

// seed fills an open, migrated, empty database and answers the run, which holds the subjects the
// report printed. The tests seed the database storetest gave them through it, which is the same
// path Seed takes once it has opened and migrated one.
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
