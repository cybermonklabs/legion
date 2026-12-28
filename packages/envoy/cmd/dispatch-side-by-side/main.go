// Command dispatch-side-by-side builds Dispatch's server at a pull request's base and at its head,
// serves each on its own clone of one seed, sends both the same requests in the same order, and
// compares what each answered, stored and published.
//
// The server it builds at a commit is that commit's internal/dispatch/api test binary, as its
// caller worlds serve it (the router, the handlers, the store and the worlds' fakes): the caller
// record's kinds of caller need the cookie, the Identity-Aware Proxy and the header sign-in on one
// server, and envoy-dispatch takes one of them (DISPATCH_IDENTITY). So cmd/dispatch's own wiring,
// its settings and its outside services, is not compared; the report says so.
//
// The requests are the drives' (callerRequests: the read drives, the write drives, the v2 tour and
// the caller kinds of testdata/caller_answers_base.json), which the base's binary records with the
// seed (sidebyside.RecordTest). Each side's binary serves the worlds on a clone of the seed
// (sidebyside.ServeTest). The run adds a change log to each clone (side_by_side.changes), charges
// each row a server wrote to the request it served or to the settle after it, and writes
// <out>/report.json and <out>/report.md.
//
// Usage:
//
//	go run ./cmd/dispatch-side-by-side --base <checkout> --head <checkout> --out <dir>
//		[--database-url <url>] [--subject <file>] [--route '<METHOD> <pattern>']...
//
// The run sends every route a drive holds. --subject names a JSON file of the subject a pull request
// moves, {"name": "<name>", "routes": ["<METHOD> <pattern>", ...], "tables": ["<table>", ...]}: the
// report then names only the subject's routes sent nothing, its tables no request changed and the
// fields of its tables left out, and every difference whatever route it is on; with no subject, it
// names them for every route and table. --route filters the routes the run sends, for debugging: *
// in a pattern stands for any run of characters, and the method ANY for every method; the report of
// a filtered run says at its top that it is no record. --database-url is a Postgres server's URL
// whose login may create databases, by default DISPATCH_TEST_DATABASE_URL. The exit is 0 where the
// run found no difference, 1 where it found one, and 2 where it could not run.
//
// Where a read of the subject has a rule for who may see a row that looks at something other than
// the project, such as a session, a party or an author, the subject writes two steps in the form of
// tourSteps() for that route: one whose As may see the row and one whose As may not. The recorder
// sends them as it sends every step, and needs no step of its own for it.
package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
)

type options struct {
	base, head, out, databaseURL, subject string
	routes                                []string
	recordBound, worldBound, bootBound    time.Duration
}

func main() {
	os.Exit(run(context.Background(), os.Args[1:], os.Stdout, os.Stderr))
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("dispatch-side-by-side", flag.ContinueOnError)
	flags.SetOutput(stderr)
	var opts options
	var routes routeFlag
	flags.StringVar(&opts.base, "base", "", "the checkout of the pull request's merge base")
	flags.StringVar(&opts.head, "head", "", "the checkout of the pull request's head")
	flags.StringVar(&opts.out, "out", "", "the directory the run writes its logs, its record and its report to")
	flags.StringVar(&opts.databaseURL, "database-url", os.Getenv("DISPATCH_TEST_DATABASE_URL"), "a Postgres server's URL whose login may create databases")
	flags.StringVar(&opts.subject, "subject", "", "a JSON file of the subject's name, routes and tables, to which the report's lists of what it did not cover keep")
	flags.Var(&routes, "route", "'<METHOD> <pattern>' of the routes the run sends, a filter for debugging; repeat it")
	flags.DurationVar(&opts.recordBound, "record-bound", 4*time.Hour, "the longest the base's binary may take to record the requests")
	flags.DurationVar(&opts.worldBound, "world-bound", 30*time.Minute, "the longest the base's binary may take to record the drives of one world")
	flags.DurationVar(&opts.bootBound, "boot-bound", 30*time.Minute, "the longest each side's binary may take to serve its worlds")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	opts.routes = routes
	if opts.base == "" || opts.head == "" || opts.out == "" || opts.databaseURL == "" || flags.NArg() > 0 {
		fmt.Fprintln(stderr, "dispatch-side-by-side: --base, --head, --out and --database-url (or DISPATCH_TEST_DATABASE_URL) are required, and no argument besides")
		flags.Usage()
		return 2
	}
	found, err := sideBySide(ctx, opts, stdout)
	if err != nil {
		fmt.Fprintln(stderr, "dispatch-side-by-side:", err)
		return 2
	}
	if len(found.ServedOtherwise) > 0 {
		fmt.Fprintf(stderr, "dispatch-side-by-side: the base answered %d requests otherwise than the recorder, so the run is not as its drives meant; %s\n",
			len(found.ServedOtherwise), filepath.Join(opts.out, "report.md"))
		return 2
	}
	if len(found.Differences) > 0 {
		fmt.Fprintf(stdout, "dispatch-side-by-side: %d differences; %s\n", len(found.Differences), filepath.Join(opts.out, "report.md"))
		return 1
	}
	fmt.Fprintf(stdout, "dispatch-side-by-side: no difference; %s\n", filepath.Join(opts.out, "report.md"))
	return 0
}

// notCoveredByDesign is what no run compares.
var notCoveredByDesign = []notCovered{
	{What: "cmd/dispatch's wiring", Why: "the servers compared are each commit's internal/dispatch/api test binary as its caller worlds serve it, since the caller record needs the cookie, the Identity-Aware Proxy and the header sign-in on one server and envoy-dispatch takes one (DISPATCH_IDENTITY); envoy-dispatch's settings, its NATS and its outside services are not built or compared"},
	{What: "the wire to Envoy's listener", Why: "both servers call the recorder's one fake listener, so what it received is not compared; the rows each delivery is recorded in are"},
	{What: "a web push", Why: "the run reads no push a server sends to a device"},
	{What: "an embedding", Why: "the caller worlds' servers have no embedder"},
	{What: "what a drive's Setup left outside the database", Why: "a fake's state a Setup set, or a value its server holds in memory (a Deps field a step changed, an armed test-hook pause, a keyed body being received), does not reach the served worlds: the run replays only the rows the recorder's change log holds"},
	{What: "an edit sent over a document's socket", Why: "the run opens each socket a drive opens and compares its handshake, and sends no message over it, so an edit only the editor makes there, such as taking an open question block out of a document and putting it back, is not compared"},
}

// matchedNotHeldEqual is what the run compares by matching rather than by equality.
var matchedNotHeldEqual = []notCovered{
	{What: "a generated id", Why: "a UUID, a token <prefix>_<20 or more characters> or 32 or more hex digits that differs between the sides is matched through one map from the base's value to the head's, learned where it first appears; a value both sides name alike pairs with itself"},
	{What: "a sequence's number", Why: "a column a sequence fills, or one a foreign key names it from, is matched through the same map, for each world"},
	{What: "a time", Why: "equal, or made by each side within the same request and its settle, or after the same request and before the next, or at its boot; a time past the run lies as far past the request on both sides, give or take how far apart the sides ran a request; a time within the run that a request wrote into its own past (now() less an interval) lies as far before that request on both sides, give or take the longer of its two spans; a time before the run is the seed's and must be equal"},
	{What: "a number of Unix milliseconds", Why: "a whole number from 1500000000000 to 4200000000000 is placed as a time"},
	{What: "a transaction id", Why: "a column of type xid or xid8 is matched through the map, since both servers' transactions draw on one database server's counter"},
	{What: "a bytea value", Why: "its bytes are compared as the JSON they hold, else as text"},
}

// beat is how often the run says where it is while the recorder records or the sides are sent
// requests: on standard output, which the run's Job keeps whatever ends it.
const beat = 30 * time.Second

func say(progress io.Writer, format string, args ...any) {
	fmt.Fprintf(progress, "dispatch-side-by-side: %s "+format+"\n", append([]any{time.Now().UTC().Format(time.TimeOnly)}, args...)...)
}

func sideBySide(ctx context.Context, opts options, progress io.Writer) (report, error) {
	recordDir := filepath.Join(opts.out, "record")
	if err := os.MkdirAll(recordDir, 0o755); err != nil {
		return report{}, err
	}
	baseCommit, baseTree, err := checkout(ctx, opts.base)
	if err != nil {
		return report{}, err
	}
	headCommit, headTree, err := checkout(ctx, opts.head)
	if err != nil {
		return report{}, err
	}
	say(progress, "base %s, head %s", baseCommit, headCommit)
	buildLog, err := os.Create(filepath.Join(opts.out, "build.log"))
	if err != nil {
		return report{}, err
	}
	defer buildLog.Close()
	binaries := [2]string{filepath.Join(opts.out, "base.api.test"), filepath.Join(opts.out, "head.api.test")}
	if err := buildServer(ctx, opts.base, binaries[base], buildLog); err != nil {
		return report{}, err
	}
	if headTree == baseTree {
		binaries[head] = binaries[base]
		say(progress, "built the server once: the base and the head hold one tree")
	} else if err := buildServer(ctx, opts.head, binaries[head], buildLog); err != nil {
		return report{}, err
	}
	env := append(os.Environ(), "DISPATCH_TEST_DATABASE_URL="+opts.databaseURL)
	mounts, err := listMounts(ctx, binaries[base], opts, env)
	if err != nil {
		return report{}, err
	}
	selected, err := selectRoutes(mounts, opts.routes)
	if err != nil {
		return report{}, err
	}
	selection := sidebyside.Selection{Form: sidebyside.Form}
	for _, mount := range selected {
		selection.Mounts = append(selection.Mounts, mount.Name())
	}
	if err := writeJSON(filepath.Join(recordDir, sidebyside.SelectionFile), selection); err != nil {
		return report{}, err
	}
	say(progress, "%d routes of %d selected; recording their requests", len(selected), len(mounts))
	b, err := newBoth(ctx, opts)
	if err != nil {
		return report{}, err
	}
	defer b.close(progress)
	recorder, err := startTest("the recorder", binaries[base], apiDir(opts.base), sidebyside.RecordTest, sidebyside.RecordFlag, recordDir,
		filepath.Join(opts.out, "record.log"), env)
	if err != nil {
		return report{}, err
	}
	defer recorder.stop(time.Minute)
	if err := b.record(ctx, recorder, recordDir, recordBounds{whole: opts.recordBound, world: opts.worldBound, beat: beat}, progress); err != nil {
		return report{}, err
	}
	var record sidebyside.Record
	if err := readJSON(filepath.Join(recordDir, sidebyside.RecordFile), &record); err != nil {
		return report{}, err
	}
	if record.Form != sidebyside.Form {
		return report{}, fmt.Errorf("the recording is of form %d, and this run reads form %d", record.Form, sidebyside.Form)
	}
	requests, err := readRequests(filepath.Join(recordDir, sidebyside.RequestsFile))
	if err != nil {
		return report{}, err
	}
	say(progress, "recorded %d requests on %d worlds", len(requests), len(record.Worlds))
	log := &runLog{Requests: requests, Changed: map[string]bool{}, Owed: map[string]map[string]bool{}, Unbuilt: map[string]string{},
		NotCovered: slices.Clone(notCoveredByDesign)}
	for _, unbuilt := range record.Unbuilt {
		log.Unbuilt[unbuilt.Mount] = unbuilt.Reason + " (on " + unbuilt.World + ")"
	}
	if err := b.serve(ctx, opts, record, binaries, env, progress, log); err != nil {
		return report{}, err
	}
	var of scope
	if opts.subject != "" {
		if of, err = readSubject(opts.subject, mounts, b.tables); err != nil {
			return report{}, err
		}
	}
	of.filter = opts.routes
	private, err := b.privateSeeds(ctx, log)
	if err != nil {
		return report{}, err
	}
	keys, origins := map[string]*ecdsa.PrivateKey{}, map[string]string{}
	for name, text := range record.Keys {
		if keys[name], err = parseKey(text); err != nil {
			return report{}, fmt.Errorf("the recording's key %q: %w", name, err)
		}
	}
	for _, world := range record.Worlds {
		origins[world.Name] = world.Origin
	}
	r := &runner{cmp: b.cmp, client: newClient(), sides: b.sides, shapes: b.shapes, keys: keys, origins: origins, log: log, progress: progress,
		private: private}
	say(progress, "sending %d requests to both sides", len(requests))
	if err := r.sendAll(ctx, requests, 0); err != nil {
		return report{}, err
	}
	if err := b.compareLater(ctx, len(requests), log); err != nil {
		return report{}, err
	}
	spans := map[string]any{}
	for which := range b.cmp.windows {
		var each [][2]time.Time
		for _, span := range b.cmp.windows[which] {
			each = append(each, [2]time.Time{span.start, span.end})
		}
		spans[side(which).String()] = map[string]any{"boot": [2]time.Time{b.cmp.boot[which].start, b.cmp.boot[which].end}, "requests": each}
	}
	if err := writeJSON(filepath.Join(opts.out, "windows.json"), spans); err != nil {
		return report{}, err
	}
	found := newReport(selected, b.tables, log, of)
	found.Base, found.Head = baseCommit, headCommit
	found.Matched = matchedNotHeldEqual
	if err := writeJSON(filepath.Join(opts.out, "report.json"), found); err != nil {
		return report{}, err
	}
	if err := os.WriteFile(filepath.Join(opts.out, "report.md"), []byte(found.markdown()), 0o644); err != nil {
		return report{}, err
	}
	if err := b.stopSides(); err != nil {
		return found, fmt.Errorf("a side failed as it stopped, after the run wrote %s: %w", filepath.Join(opts.out, "report.md"), err)
	}
	return found, nil
}

func listMounts(ctx context.Context, binary string, opts options, env []string) ([]sidebyside.Mount, error) {
	path := filepath.Join(opts.out, "list.json")
	list := exec.CommandContext(ctx, binary, "-test.run", "^"+sidebyside.ListTest+"$", "-test.count=1", "-test.v", "-"+sidebyside.ListFlag+"="+path)
	list.Dir, list.Env = apiDir(opts.base), env
	output, err := list.CombinedOutput()
	if writeErr := os.WriteFile(filepath.Join(opts.out, "list.log"), output, 0o644); writeErr != nil {
		return nil, writeErr
	}
	if err != nil {
		return nil, fmt.Errorf("list the base's mounts: %w; its log is %s", err, filepath.Join(opts.out, "list.log"))
	}
	var mounts sidebyside.List
	if err := readJSON(path, &mounts); err != nil {
		return nil, err
	}
	if mounts.Form != sidebyside.Form {
		return nil, fmt.Errorf("the base's list is of form %d, and this run reads form %d", mounts.Form, sidebyside.Form)
	}
	return mounts.Mounts, nil
}

func readRequests(path string) ([]sidebyside.Request, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	var requests []sidebyside.Request
	lines := bufio.NewReader(file)
	decoder := json.NewDecoder(lines)
	for {
		var request sidebyside.Request
		if err := decoder.Decode(&request); errors.Is(err, io.EOF) {
			return requests, nil
		} else if err != nil {
			return nil, fmt.Errorf("read the requests: %w", err)
		}
		requests = append(requests, request)
	}
}

// both is the two served sides: the clones they serve, their processes, and what the run read of
// the clones once both had booted.
type both struct {
	admin     *pgx.Conn
	run       string
	clones    []string
	addresses map[string][2]string
	processes []*process
	sides     [2]*sideServers
	cmp       *comparer
	shapes    map[string]map[string]tableShape
	watched   map[string][2][]string
	tables    []string
	worlds    []string
	server    string
}

func newBoth(ctx context.Context, opts options) (*both, error) {
	admin, err := pgx.Connect(ctx, opts.databaseURL)
	if err != nil {
		return nil, fmt.Errorf("connect to the database server: %w", err)
	}
	if err := checkDumpClient(ctx, admin); err != nil {
		_ = admin.Close(ctx)
		return nil, err
	}
	suffix := make([]byte, 4)
	if _, err := rand.Read(suffix); err != nil {
		return nil, err
	}
	b := &both{admin: admin, run: hex.EncodeToString(suffix), server: opts.databaseURL, addresses: map[string][2]string{},
		cmp: newComparer(), shapes: map[string]map[string]tableShape{}, watched: map[string][2][]string{}}
	for which := range b.sides {
		b.sides[which] = &sideServers{which: side(which), pools: map[string]*pgxpool.Pool{}, logged: map[string]*sidebyside.ChangeCursor{}}
	}
	return b, nil
}

// recordBounds are how long the recorder may take: in all (whole), on one world from the copy of the
// previous world's seed (world), and how often the run says where the recorder is (beat).
type recordBounds struct{ whole, world, beat time.Duration }

// record copies each world's database, the seed, as the recorder writes that it has built the world
// and before it runs any drive there, until the recorder has written its record. Each beat it says
// where the recorder is: its last drive, from its progress file, and how many requests it has
// written. A world that runs past its bound ends the run, naming that place.
func (b *both) record(ctx context.Context, recorder *process, dir string, bounds recordBounds, progress io.Writer) error {
	started := time.Now()
	worldStarted, beaten := started, started
	for k := 0; ; {
		if _, err := os.Stat(filepath.Join(dir, sidebyside.WorldFile(k))); err == nil {
			var world sidebyside.World
			if err := readJSON(filepath.Join(dir, sidebyside.WorldFile(k)), &world); err != nil {
				return err
			}
			if err := b.cloneWorld(ctx, k, world); err != nil {
				return err
			}
			if err := os.WriteFile(filepath.Join(dir, sidebyside.ClonedFile(k)), nil, 0o644); err != nil {
				return err
			}
			say(progress, "copied the seed of %s", world.Name)
			worldStarted = time.Now()
			k++
			continue
		}
		if _, err := os.Stat(filepath.Join(dir, sidebyside.RecordFile)); err == nil {
			return nil
		}
		if !recorder.running() {
			return fmt.Errorf("the recorder ended (%v) before it wrote its record, at %s; its log is %s", recorder.err, recordingPlace(dir), recorder.log)
		}
		switch now := time.Now(); {
		case now.Sub(started) > bounds.whole:
			return fmt.Errorf("the recorder wrote no record within %s, at %s; its log is %s", bounds.whole, recordingPlace(dir), recorder.log)
		case now.Sub(worldStarted) > bounds.world:
			return fmt.Errorf("the recorder spent more than %s on one world, at %s; its log is %s", bounds.world, recordingPlace(dir), recorder.log)
		case now.Sub(beaten) >= bounds.beat:
			say(progress, "recording: %s", recordingPlace(dir))
			beaten = now
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-recorder.ended:
		case <-time.After(min(time.Second, bounds.beat)):
		}
	}
}

// recordingPlace answers where the recorder is: the last line of its progress file and the count
// of the requests it has written.
func recordingPlace(dir string) string {
	place := "no drive started"
	if logged, err := os.ReadFile(filepath.Join(dir, sidebyside.ProgressFile)); err == nil {
		if lines := strings.Split(strings.TrimSpace(string(logged)), "\n"); lines[len(lines)-1] != "" {
			place = lines[len(lines)-1]
		}
	}
	written := 0
	if requests, err := os.ReadFile(filepath.Join(dir, sidebyside.RequestsFile)); err == nil {
		written = bytes.Count(requests, []byte("\n"))
	}
	return fmt.Sprintf("%s; %d requests written", place, written)
}

func (b *both) cloneWorld(ctx context.Context, k int, world sidebyside.World) error {
	names := [2]string{fmt.Sprintf("side_by_side_%s_%d_base", b.run, k), fmt.Sprintf("side_by_side_%s_%d_head", b.run, k)}
	b.clones = append(b.clones, names[base], names[head])
	if err := cloneSeed(ctx, b.admin, b.server, world.Database, names[base], names[head]); err != nil {
		return err
	}
	var addresses [2]string
	for which, name := range names {
		address, err := databaseURL(b.server, name)
		if err != nil {
			return err
		}
		pool, err := pgxpool.New(ctx, address)
		if err != nil {
			return fmt.Errorf("connect to %s: %w", name, err)
		}
		b.sides[which].pools[world.Name] = pool
		if err := prepareClone(ctx, pool); err != nil {
			return fmt.Errorf("prepare %s: %w", name, err)
		}
		addresses[which] = address
	}
	b.addresses[world.Name] = addresses
	return nil
}

// serve starts each side's server on its clones, waits for both to boot and settle, adds the change
// log to each clone and compares the two sides' clones whole, as their boots left them.
func (b *both) serve(ctx context.Context, opts options, record sidebyside.Record, binaries [2]string, env []string, progress io.Writer, log *runLog) error {
	var serves [2]sidebyside.Serve
	for which := range serves {
		serves[which] = sidebyside.Serve{Form: sidebyside.Form, Ready: filepath.Join(opts.out, "ready-"+side(which).String()+".json")}
	}
	for _, world := range record.Worlds {
		addresses, ok := b.addresses[world.Name]
		if !ok {
			return fmt.Errorf("the recorder recorded the world %q, which it never wrote as built", world.Name)
		}
		b.worlds = append(b.worlds, world.Name)
		for which := range serves {
			serves[which].Worlds = append(serves[which].Worlds, sidebyside.ServeWorld{World: world, DatabaseURL: addresses[which]})
		}
	}
	say(progress, "starting both sides on %d worlds", len(b.worlds))
	var started [2]time.Time
	for which, roots := range [2]string{opts.base, opts.head} {
		name := side(which).String()
		path := filepath.Join(opts.out, "serve-"+name+".json")
		if err := writeJSON(path, serves[which]); err != nil {
			return err
		}
		started[which] = time.Now()
		served, err := startTest("the "+name, binaries[which], apiDir(roots), sidebyside.ServeTest, sidebyside.ServeFlag, path,
			filepath.Join(opts.out, "serve-"+name+".log"), env)
		if err != nil {
			return err
		}
		b.processes = append(b.processes, served)
	}
	for which, served := range b.processes {
		if err := served.waitFile(ctx, serves[which].Ready, opts.bootBound); err != nil {
			return err
		}
		var ready sidebyside.Ready
		if err := readJSON(serves[which].Ready, &ready); err != nil {
			return err
		}
		if ready.Form != sidebyside.Form {
			return fmt.Errorf("the %s's ready file is of form %d, and this run reads form %d", side(which), ready.Form, sidebyside.Form)
		}
		b.sides[which].worlds, b.sides[which].control = ready.Worlds, ready.Control
	}
	client := newClient()
	for which, s := range b.sides {
		for _, world := range b.worlds {
			if err := s.settle(ctx, client, world); err != nil {
				return fmt.Errorf("the %s's boot: %w", side(which), err)
			}
			if _, err := s.published(ctx, client, world); err != nil {
				return fmt.Errorf("the %s's boot: %w", side(which), err)
			}
		}
		b.cmp.bootWindow(side(which), started[which], time.Now())
	}
	tables := map[string]bool{}
	for _, world := range b.worlds {
		var watched [2][]string
		for which, s := range b.sides {
			var err error
			if watched[which], err = sidebyside.InstallChangeLog(ctx, s.pools[world]); err != nil {
				return fmt.Errorf("the %s's world %q: %w", side(which), world, err)
			}
		}
		b.watched[world] = watched
		for _, table := range append(watched[base], watched[head]...) {
			tables[table] = true
		}
		shapes, err := tableShapes(ctx, b.sides[base].pools[world])
		if err != nil {
			return err
		}
		b.shapes[world] = worldShapes(world, shapes)
		var rows [2][]change
		for which, s := range b.sides {
			if rows[which], err = snapshot(ctx, s.pools[world], watched[which]); err != nil {
				return fmt.Errorf("the %s's world %q: %w", side(which), world, err)
			}
		}
		for _, found := range b.cmp.rows(atBoot, b.shapes[world], rows[base], rows[head]) {
			found.World = world
			log.Differences = append(log.Differences, found)
		}
	}
	b.tables = slices.Sorted(func(yield func(string) bool) {
		for table := range tables {
			if !yield(table) {
				return
			}
		}
	})
	say(progress, "both sides serve %d worlds; their boots compared", len(b.worlds))
	return nil
}

// compareLater compares the tables a server made during the run, which no trigger watched, whole.
func (b *both) compareLater(ctx context.Context, end int, log *runLog) error {
	for _, world := range b.worlds {
		var rows [2][]change
		for which, s := range b.sides {
			tables, err := sidebyside.PublicTables(ctx, s.pools[world])
			if err != nil {
				return err
			}
			var later []string
			for _, table := range tables {
				if !slices.Contains(b.watched[world][which], table) {
					later = append(later, table)
				}
			}
			if rows[which], err = snapshot(ctx, s.pools[world], later); err != nil {
				return err
			}
		}
		for _, found := range b.cmp.rows(end, b.shapes[world], rows[base], rows[head]) {
			found.World = world
			log.Differences = append(log.Differences, found)
		}
	}
	return nil
}

// stopSides stops each side's binary and fails if one ended otherwise than with its test passed, so
// a crash past the last request fails the run.
func (b *both) stopSides() error {
	var failed []error
	for _, served := range b.processes {
		if err := served.stop(time.Minute); err != nil {
			failed = append(failed, err)
		}
	}
	b.processes = nil
	return errors.Join(failed...)
}

func (b *both) close(progress io.Writer) {
	if err := b.stopSides(); err != nil {
		say(progress, "%v", err)
	}
	for _, s := range b.sides {
		if s == nil {
			continue
		}
		for _, pool := range s.pools {
			pool.Close()
		}
	}
	ctx := context.Background()
	for _, clone := range b.clones {
		if err := dropDatabase(ctx, b.admin, clone); err != nil {
			say(progress, "drop %s: %v", clone, err)
		}
	}
	_ = b.admin.Close(ctx)
}

func readJSON(path string, into any) error {
	text, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(text, into); err != nil {
		return fmt.Errorf("decode %s: %w", path, err)
	}
	return nil
}

func writeJSON(path string, value any) error {
	encoded, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, encoded, 0o644)
}
