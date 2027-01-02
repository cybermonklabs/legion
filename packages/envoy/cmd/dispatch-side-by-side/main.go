// Command dispatch-side-by-side builds Dispatch's server at a pull request's base and at its head,
// serves each on its own clone of one seed, sends both the same requests in the same order, and
// compares what each answered, stored and published.
//
// The server it builds at a commit is that commit's test binary of the package that holds
// side_by_side_record_test.go, as its
// caller worlds serve it (the router, the handlers, the store and the worlds' fakes): the caller
// record's kinds of caller need the cookie, the Identity-Aware Proxy and the header sign-in on one
// server, and envoy-dispatch takes one of them (DISPATCH_IDENTITY). So cmd/dispatch's own wiring,
// its settings and its outside services, is not compared; the report says so.
//
// The requests are the drives' (callerRequests: the read drives, the write drives, the v2 tour and
// the caller record's kinds of caller) and those made of each route's declaration
// (generate.Variants), which the base's binary records with the seed (sidebyside.RecordTest). Each
// side's binary serves a world on a clone of the seed (sidebyside.ServeTest). The run adds a change
// log to each clone (side_by_side.changes), sends each request to both sides at once, charges each row
// a server wrote to the request it served or to the settle after it, and writes <out>/report.json and
// <out>/report.md, and to <out>/differing.jsonl the whole of what both sides were sent, answered,
// stored and published at each request that differs. The worlds run side by side, each in processes
// and on databases of its own.
//
// Usage:
//
//	go build -o <file> ./cmd/dispatch-side-by-side && <file> --base <checkout> --head <checkout> --out <dir>
//		[--database-url <url>] [--subject <file>] [--plan <file>] [--steps <file>]...
//		[--route '<METHOD> <pattern>']...
//	<file> plan --mix <file> --out <plan> [--checkout <checkout>]
//
// The plan step makes a plan out of a request mix (a mix-*.json file of schema 1), which holds
// production's path values: it runs where the mix may lie, and the plan holds the shares alone, so
// that a run elsewhere may read it. With --plan the recorder also sends each route of the plan 20
// requests in those shares.
//
// The run sends every route a drive holds. The exit is 0 where it found no difference, 1 where it found
// one, and 2 where it could not run, or where two sides that agree show nothing: the base answered
// another status than the recorder, a side holds no row a request names, neither side has an item in a
// list the recorder filled, a drive or a tour step failed on the recorder, as a step does that is
// answered another status than it expects, a kind of request was neither sent to a route nor named, no
// request of the plan reached a route that production answers 2xx (1xx for a socket), or no request was
// sent at all. It could not run either where --out holds a file or a checkout has a change that is in no
// commit. go run answers 1 for both 1 and 2. A side whose work does not
// end within five minutes of a request is a difference, and its world ends there. So is a side whose store
// refuses a write of a Setup, as it does where a build answered the id of no row. A world that ends
// before each kind of request of a route was sent makes the exit 2. Where the base and the head build
// one server, as where a head changes tests alone, the report and the last line say that both sides are
// the same code: such a run judges no change.
//
// A question-map ETag is compared by its authenticated JSON state. Each side records its fixture key
// and captures the associated data at its producer. A missing key, missing capture or failed
// authentication ends the run with exit 2, naming the request, caller and side.
//
// How often, and in which order, one transaction writes a row is no difference where at its end every
// row, the events with their order and the answer are the same. The report lists each such row. Two rules
// reach past one transaction, and the report names each request where one was used. The batches of the
// search index, which are the transactions that take rows off search_items_queue, count as one for the rows
// they write in search_items, search_word_counts and search_word_projects. And a settlement clears the mark
// of a save in the save's own transaction or in a later one.
//
// --database-url is a Postgres server's URL whose login may create databases, by default
// DISPATCH_TEST_DATABASE_URL.
//
// --subject names a JSON file of the subject a pull request moves:
//
//	{"name": "<name>", "routes": ["<METHOD> <pattern>", ...], "tables": ["<table>", ...],
//	 "accepted": [{"route": "<METHOD> <pattern>", "step": "<step>", "table": "<table>",
//	               "row": {"<column>": <value>, ...}, "by": "<link>"}, ...]}
//
// The report then names only the subject's routes sent nothing, its tables no request changed and the
// fields of its tables left out, and, whatever the route or the table, every difference and each use of the
// two rules that reach past one transaction; with no subject, it names them for every route and table. An
// entry of accepted, which can be left out as its step can, lets the head write that one row more than the
// base at that route, and nothing else (acceptance).
//
// --steps names a _test.go file of the recorder's package whose tour steps (testserver.AddTourSteps) the run sends too, each by
// a name of its own: a pull request writes there the cases that it needs. The base's binary, which
// records the requests, is built with the file. The report names the file with its SHA-256, and a step of
// it that no world was sent fails the run.
//
// --route filters the routes the run sends, for debugging: * in a pattern stands for any run of
// characters, and the method ANY for every method. The report of a filtered run says at its top that it
// is no record.
//
// Where a read of the subject has a rule for who may see a row that looks at something other than
// the project, such as a session, a party or an author, the subject writes two steps for that route in
// a --steps file or in the tour itself: one whose As may see the row and one whose As may not.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
	"github.com/sjawhar/envoy/internal/dispatch/sidebyside/comparison"
)

type options struct {
	base, head, out, databaseURL, subject, plan string
	routes, steps                               []string
	recorders                                   [2]string
	recordBound, bootBound                      time.Duration
}

func main() {
	os.Exit(run(context.Background(), os.Args[1:], os.Stdout, os.Stderr))
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "plan" {
		return planMain(args[1:], stdout, stderr)
	}
	flags := flag.NewFlagSet("dispatch-side-by-side", flag.ContinueOnError)
	flags.SetOutput(stderr)
	var opts options
	var routes routeFlag
	var steps stepsFlag
	flags.StringVar(&opts.base, "base", "", "the checkout of the pull request's merge base")
	flags.StringVar(&opts.head, "head", "", "the checkout of the pull request's head")
	flags.StringVar(&opts.out, "out", "", "the directory the run writes its logs, its record and its report to")
	flags.StringVar(&opts.databaseURL, "database-url", "", "a Postgres server's URL whose login may create databases, by default DISPATCH_TEST_DATABASE_URL")
	flags.StringVar(&opts.subject, "subject", "", "a JSON file of the subject's name, routes and tables, to which the report's lists of what it did not cover keep")
	flags.StringVar(&opts.plan, "plan", "", "the plan of a request mix (the plan step's), whose requests the recorder also sends")
	flags.Var(&steps, "steps", "a _test.go file of the recorder's package whose tour steps the run sends too; repeat it")
	flags.Var(&routes, "route", "'<METHOD> <pattern>' of the routes the run sends, a filter for debugging; repeat it")
	flags.DurationVar(&opts.recordBound, "record-bound", 15*time.Minute, "the longest the base's binary may go on without recording one more request")
	flags.DurationVar(&opts.bootBound, "boot-bound", 30*time.Minute, "the longest each side's binary may take to serve a world")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	opts.routes, opts.steps = routes, steps
	if opts.databaseURL == "" {
		opts.databaseURL = os.Getenv("DISPATCH_TEST_DATABASE_URL")
	}
	if opts.base == "" || opts.head == "" || opts.out == "" || opts.databaseURL == "" || flags.NArg() > 0 {
		fmt.Fprintln(stderr, "dispatch-side-by-side: --base, --head, --out and --database-url (or DISPATCH_TEST_DATABASE_URL) are required, and no argument besides")
		flags.Usage()
		return 2
	}
	for _, path := range []*string{&opts.base, &opts.head, &opts.out} {
		whole, err := filepath.Abs(*path)
		if err != nil {
			fmt.Fprintln(stderr, "dispatch-side-by-side:", err)
			return 2
		}
		*path = whole
	}
	found, err := sideBySide(ctx, opts, stdout)
	return conclude(opts.out, found, err, stdout, stderr)
}

func conclude(out string, found report, err error, stdout, stderr io.Writer) int {
	if err != nil {
		fmt.Fprintln(stderr, "dispatch-side-by-side:", err)
		return 2
	}
	exit, why := found.verdict()
	told := stdout
	if exit == 2 {
		told = stderr
	}
	fmt.Fprintf(told, "dispatch-side-by-side: %s; %s\n", why, filepath.Join(out, "report.md"))
	return exit
}

var notCoveredByDesign = []notCovered{
	{What: "cmd/dispatch's wiring", Why: "the servers compared are each commit's API test binary as its caller worlds serve it, since the caller record needs the cookie, the Identity-Aware Proxy and the header sign-in on one server and envoy-dispatch takes one (DISPATCH_IDENTITY); envoy-dispatch's settings, its NATS and its outside services are not built or compared"},
	{What: "what a build without the test hooks holds in their place", Why: "both servers are built with the tag testhooks, as the worlds and the tour need, so a file that only a deployed server compiles (//go:build !testhooks) is on no side"},
	{What: "the wire to Envoy's listener", Why: "each side's server calls a fake listener of its own, and what it received is not compared; the rows each delivery is recorded in are"},
	{What: "a call to GitHub", Why: "both sides call the recorder's one GitHub fake, and what each asked it is not compared; the answers and the rows that follow from its answers are"},
	{What: "a web push", Why: "the run reads no push a server sends to a device"},
	{What: "an embedding", Why: "the caller worlds' servers have no embedder"},
	{What: "what a drive's Setup left outside the database", Why: "the run sets on each side only the states sidebyside.State names (the listener's topics, the secrets broker's answers, a session's history, a session's answer to a stop, whether the listener is still reading a session's successors, a keyed body being received, a closed document room, the merge window's repositories); both sides call the recorder's one GitHub, OAuth, token broker, sign-in and model fakes, which answer as the last drive of the world left them"},
	{What: "the compaction of a document's updates", Why: "its queue folds them on a timer, minutes after they were written, and a document's room folds them as it closes, a minute after its last use, whatever is being served then: so the worlds' servers run no queue, and close a room only where a drive has them close it"},
	{What: "what requests that overlap do to each other", Why: "the run sends a request once the one before it has settled, so two writers of one row, or an answer that arrives while a background call still waits for it, are not sent: only a test of the API that sends both at once shows those"},
	{What: "what a request leaves behind that fails partway", Why: "the run adds no failed statement and no failed outside call to what the drives hold, so a write that now commits a part of itself before a later step fails would not show: only a test of the API that makes the step fail shows it"},
	{What: "a change in the order in which a transaction takes its locks", Why: "the run sees the rows that a transaction leaves and not what it waits for, and it sends no two requests to a side at once, so two transactions that now wait for each other would not show"},
	{What: "a write that leaves its row as it was, and which transaction makes a write", Why: "the change log holds a row only where a statement changed it, and each row is compared as a transaction left it, whatever else that transaction wrote; the run holds one pair together, a save and the mark of its settlement"},
	{What: "an edit sent over a document's socket", Why: "the run opens each socket a drive opens and compares its handshake, and sends no message over it, so an edit only the editor makes there, such as taking an open question block out of a document and putting it back, is not compared"},
	{What: "what Go's HTTP client changes in an answer, or keeps apart from its headers", Why: "the run compares the headers as the client gives them: a trailer and the Transfer-Encoding are in none of them, and a Cache-Control that the client adds beside a lone Pragma: no-cache reads as the server's own"},
	{What: "what the servers publish at their boot", Why: "the run reads it so that it is charged to no request, and compares none of it; the rows that a boot writes are compared"},
}

var doneToBothSides = []notCovered{
	{What: "the generated ids of one line sort alike", Why: "both sides make the ids of one line of the stream so that they sort alike (sidebyside.LineIDs), and not in the order they were made: so what a server puts in the order of its ids is compared as it lies"},
	{What: "a search chooses among items that score alike from one order", Why: "the search index takes those of equal score by where a row lies in search_items: before each search the run rewrites each side's search_items in the order its items were written"},
	{What: "a time that a drive read from the recorder's clock, and a deadline that a replayed row stores, are moved to the run's", Why: "both sides get the same moment, as far from the request or the write as the drive meant it"},
	{What: "the databases run no JIT", Why: "the run turns it off on both sides' databases, since its compilation adds time and changes no answer"},
}

const beat = 30 * time.Second

func say(progress io.Writer, format string, args ...any) {
	fmt.Fprintf(progress, "dispatch-side-by-side: %s "+format+"\n", append([]any{time.Now().UTC().Format(time.TimeOnly)}, args...)...)
}

func sideBySide(ctx context.Context, opts options, progress io.Writer) (report, error) {
	progress = &sharedWriter{to: progress}
	if err := os.MkdirAll(opts.out, 0o755); err != nil {
		return report{}, err
	}
	if held, err := os.ReadDir(opts.out); err != nil {
		return report{}, err
	} else if len(held) > 0 {
		return report{}, fmt.Errorf("--out %s holds %d files, and the run would take an earlier run's for its own: name an empty folder", opts.out, len(held))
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
	for side, root := range [2]string{opts.base, opts.head} {
		if opts.recorders[side], err = recorderDir(root); err != nil {
			return report{}, err
		}
	}
	buildLog, err := os.Create(filepath.Join(opts.out, "build.log"))
	if err != nil {
		return report{}, err
	}
	defer buildLog.Close()
	binaries := [2]string{filepath.Join(opts.out, "base.api.test"), filepath.Join(opts.out, "head.api.test")}
	steps, overlay, err := layStepsFiles(opts.steps, opts.base, opts.recorders[comparison.Base], opts.out)
	if err != nil {
		return report{}, err
	}
	if err := buildServer(ctx, opts.base, opts.recorders[comparison.Base], binaries[comparison.Base], overlay, buildLog); err != nil {
		return report{}, err
	}
	if headTree == baseTree {
		binaries[comparison.Head] = binaries[comparison.Base]
		say(progress, "built the server once: the base and the head hold one tree")
	} else if err := buildServer(ctx, opts.head, opts.recorders[comparison.Head], binaries[comparison.Head], "", buildLog); err != nil {
		return report{}, err
	}
	sameCode, err := oneServer(ctx, opts, baseTree == headTree)
	if err != nil {
		return report{}, err
	}
	if sameCode {
		say(progress, "both sides are the same code: the run judges no change")
	}
	env := append(os.Environ(), "DISPATCH_TEST_DATABASE_URL="+opts.databaseURL, testSlots, noWriteOracle)
	list, err := listMounts(ctx, binaries[comparison.Base], opts, env)
	if err != nil {
		return report{}, err
	}
	if err := takeSteps(steps, list.Steps); err != nil {
		return report{}, err
	}
	selected, err := selectRoutes(list.Mounts, opts.routes)
	if err != nil {
		return report{}, err
	}
	of := scope{}
	if opts.subject != "" {
		if of, err = readSubject(opts.subject, list.Mounts); err != nil {
			return report{}, err
		}
	}
	of.filter, of.steps = opts.routes, steps
	given, err := readPlan(opts.plan)
	if err != nil {
		return report{}, err
	}
	if err := checkExempt(mixExempt); err != nil {
		return report{}, err
	}
	selection := sidebyside.Selection{Form: sidebyside.Form}
	if given != nil {
		selection.Plan = &given.plan
	}
	for _, mount := range selected {
		selection.Mounts = append(selection.Mounts, mount.Name())
	}
	say(progress, "%d routes of %d selected; running %d worlds side by side", len(selected), len(list.Mounts), len(list.Worlds))
	worldDir := func(k int) string { return filepath.Join(opts.out, fmt.Sprintf("world-%d", k)) }
	runs, err := runWorlds(ctx, list.Worlds, func(ctx context.Context, k int, name string) (worldRun, error) {
		selection := selection
		selection.World = name
		return runWorld(ctx, worldOptions{options: opts, name: name, dir: worldDir(k), selection: selection,
			binaries: binaries, env: env, holdsTables: of.holds, accepted: of.accepted}, progress)
	})
	if err != nil {
		return report{}, err
	}
	whole := joinRuns(runs)
	if err := joinEvidence(opts.out, runs, whole.timeForms, worldDir); err != nil {
		return report{}, err
	}
	if err := writeJSON(filepath.Join(opts.out, "windows.json"), whole.windows); err != nil {
		return report{}, err
	}
	found := newReport(selected, whole.tables, whole.log, of)
	found.Base, found.Head, found.SameCode = baseCommit, headCommit, sameCode
	found.mixReport = newMixReport(selected, whole.log, given, mixExempt)
	if err := writeJSON(filepath.Join(opts.out, "report.json"), found); err != nil {
		return report{}, err
	}
	return found, os.WriteFile(filepath.Join(opts.out, "report.md"), []byte(found.markdown()), 0o644)
}

const testSlots = "DISPATCH_TEST_SLOTS=1000"

// noWriteOracle is for the change log: each row that it writes would stand as a write that the record of
// its transaction lacks.
const noWriteOracle = "DISPATCH_TEST_WRITE_ORACLE=off"

type sharedWriter struct {
	mu sync.Mutex
	to io.Writer
}

func (w *sharedWriter) Write(text []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.to.Write(text)
}

func listMounts(ctx context.Context, binary string, opts options, env []string) (sidebyside.List, error) {
	path := filepath.Join(opts.out, "list.json")
	listing := exec.CommandContext(ctx, binary, "-test.run", "^"+sidebyside.ListTest+"$", "-test.count=1", "-test.v", "-"+sidebyside.ListFlag+"="+path)
	listing.Dir, listing.Env = filepath.Join(envoyDir(opts.base), opts.recorders[comparison.Base]), env
	output, err := listing.CombinedOutput()
	if writeErr := os.WriteFile(filepath.Join(opts.out, "list.log"), output, 0o644); writeErr != nil {
		return sidebyside.List{}, writeErr
	}
	if err != nil {
		return sidebyside.List{}, fmt.Errorf("list the base's mounts: %w; its log is %s", err, filepath.Join(opts.out, "list.log"))
	}
	var list sidebyside.List
	if err := readJSON(path, &list); err != nil {
		return sidebyside.List{}, err
	}
	if list.Form != sidebyside.Form {
		return sidebyside.List{}, fmt.Errorf("the base's list is of form %d, and this run reads form %d", list.Form, sidebyside.Form)
	}
	return list, nil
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

func writePrivate(path string, value any) error {
	encoded, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return os.WriteFile(path, encoded, 0o600)
}
