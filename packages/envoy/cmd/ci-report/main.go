// Command ci-report is the last step of a CI job: it writes one result to Dispatch for each check
// of the spec files whose test part names the job and whose test ran in the job's go test reports,
// or whose outcome the job lists in an outcomes file. A check whose test did not run, or whose
// outcome the file does not list, gets no result (R12: nobody writes a result for work that it
// did not do). The composite action .github/actions/dispatch-results runs it.
//
// Usage:
//
//	ci-report --dir <dir> --job <job> (--report <file>... | --outcomes-file <file>) --project <key> [--commit <sha>] [--dispatch-cli <argv>]
//	ci-report --dir <dir> --check-run-name <name> --workflow <file> (--report <file>... | --outcomes-file <file>) --project <key> [--commit <sha>] [--dispatch-cli <argv>]
//	ci-report --bazel-results <dir> [--bazel-results <dir>...] --unit <unit> [--bazel-results-unit <dir>=<unit>]... --commit <sha> --project <key> [--deadline <time>]
//	ci-report --bazel-selection <file> --commit <sha> --project <key> [--deadline <time>]
//
// The last two are its Bazel modes, which the last paragraph describes; the rest of this comment
// describes the first two, its spec-file modes.
//
// The job is --job, or the job of the job's check run, named --check-run-name, which
// checkrunjob.JobOf maps with the jobs of --workflow, the workflow file that the job ran, read from
// the file system at that path and not through git as the spec files are (R5). A name that maps
// to no job makes no call and prints no line, with a line on standard error that says why, and
// exits 0.
//
// The commit is --commit, a full Git commit ID the checkout must hold, else the one
// `git rev-parse HEAD` names in its working directory, the checkout; it is never read from
// GITHUB_SHA, which it prints beside it. The action gives --commit the head_sha of the job's check
// run, the commit Dispatch's results route takes a result of a job's own GitHub Actions token
// for: on a pull request's run that is the pull request's head, and the checkout holds the merge
// commit. It reads the check nodes of the spec files in the
// directory at that commit, through git from the commit's tree (filesAt), and never the files of
// the working tree, so a step before it that changes a spec file and commits nothing changes no
// check (R12), and the route judges each result by the same files. It reads them as Dispatch's
// results route reads the files at the run's commit: an
// entry is a spec file as specgraph.IsFile decides of the tree's entry (a regular file directly in
// the directory whose name ends in specgraph.FileSuffix, ".yaml"), a directory that the commit
// does not hold is the empty tree, and then specgraph.Judge with no retired list, so a tree has
// one answer in both places.
//
// It takes the outcomes of the job's tests one of two ways. With --report, given once for each
// go test -json file of the job, it reads each file on its own with specgraph.ReadGoTestJSON and
// joins their outcomes in the order given, and specreport.PlanReports decides the outcome of each
// check of the job: a test that ran twice gets no result. A test that two of the files hold gets
// no result, and its line has exit -1, stored false and a why that names the test and each file
// that holds it, since Dispatch keys a result by job and leg and not by the target, run, shard or
// attempt a file holds, so the run exits 1; two runs in one file get no result and do not fail
// the run. An empty --report names no file, so a flag given empty reads as one
// left out. A test's verdict is the Action of its own end event, pass, fail or skip, and never a
// line of its output, so a test that prints go test's pass line of its own name, PASS and ok and
// then fails gets fail, and a test that did not run gets no result whatever another test prints
// of it. A report made with -v lets a test print go test's own lines with no marker, as
// ReadGoTestJSON's doc says, which is the reader's stated limit. With --outcomes-file, it reads
// one line for each check,
// `<check id>=<step outcome>`, the outcome GitHub gives the job's step that ran the check (white
// space around either part and empty lines are passed over), and planOutcomes decides by the one
// table of conclusions: success gives pass, failure and an outcome GitHub does not document give
// fail, and cancelled and skipped give could_not_run (R4). A check of the job that
// the file does not list gets no result, and a listed id that is no check of the job gets a line
// that says why and no call. For each pass, fail and could_not_run it runs
//
//	<dispatch-cli> result --project <key> --check <id> --verdict <outcome> --commit <sha> --observed-file -
//
// with what the test wrote, as specgraph.TestOutcome.Output holds it, or, for an outcomes file,
// the check's line of it, whole on the command's
// standard input, so no text of a test reaches the argument list, where one that starts with "-"
// would read as a flag. The reporter cuts nothing: the dispatch command is the one cut, which
// keeps the start and the end of a text longer than a result keeps, with a note between them, and
// sends a NUL as U+FFFD. <dispatch-cli> is split at white space, with no quoting, and is
// "dispatch" when the flag is left out. A skip, a test the report does not hold and a test that
// ran twice, in one file or in two, get no call. A test of a package that go test replayed from
// its test cache gets the call of the outcome go test replayed, since that reuse counts as a run
// at the commit (The Spec R48). Each run writes its results again: a second run of the step at one
// commit stores a second result of each check, and Dispatch keeps each and decides the state from
// all of them. At one commit, a pass and a failure of one check make its state unknown, and a
// later pass does not end the report of the failure (R7).
//
// It prints one JSON line on standard output for each check of the job, in the tree's order, and
// then, for an outcomes file, one for each listed id that is no check of the job, in the file's:
// {"check","test","outcome","exit","result_id","why"}, and "stored" on the line of each check due
// a call and of each test that two of the files hold. exit is the command's exit status, -1 when
// it could not start, a signal ended it or the call was not made for want of a new token (below),
// or when two of the files hold the test, and null for a check due no call. stored says
// whether the call stored the result. result_id is
// the id of the stored result, the one part of a stored call's output that it reads and prints,
// since Dispatch answers the row itself (`dispatch results --project`). A write that landed with its
// answer lost, which the command prints as {"landed_without_answer":"<code>"} with exit 0, is a
// stored result whose id is unknown: its result_id is empty and why says so. why says why a check
// got no call, and holds what the command printed on both streams when a call failed: the command
// prints Dispatch's refusal on standard output, and the airlock proxy's refusal before the write
// left it as {"airlock_refused":{"status","code","said"}} with exit 1, whose said is the line
// that why holds. A refused call stored nothing. A write whose outcome is unknown, which the
// command prints as {"write_outcome_unknown":"<code>"} with exit 1 when the write went out and no
// answer said whether Dispatch stored the result (a 2xx that names no key back among them,
// whatever it holds), is a failed call whose why names the code, and it is never read as a stored
// result: it may be stored, and a second run of the step is safe, since Dispatch keeps each
// result. Each why holds "[redacted]", the dispatch command's own mark for a token it took out of a
// text, in place of each copy that the command printed of each value DISPATCH_RESULTS_TOKEN held in
// the run, the job's own GitHub Actions token, each new one (below), or the result grant's
// placeholder (jobToken.redact): the runner masks a token in the log alone, and the action keeps
// each line in a file too.
//
// The action gives the reporter's environment, and so each dispatch command it runs, the job's
// own GitHub Actions OIDC token in DISPATCH_RESULTS_TOKEN, which the command presents as its
// bearer, and DISPATCH_URL. That token lives five minutes, and a run of many calls, or of calls that
// wait out the retries of their bound, outlasts it: so before each call that the token held, read
// as a JWT, would not outlast by callBound and renewMargin, the reporter asks GitHub's token
// endpoint of the job, ACTIONS_ID_TOKEN_REQUEST_URL with ACTIONS_ID_TOKEN_REQUEST_TOKEN as its
// bearer, for a new
// token of the audience the action gives it in DISPATCH_RESULTS_AUDIENCE, the config's, writes
// `::add-mask::<token>` on standard error, and hands the new token to that call and every later one
// (jobToken.forCall). Where that request fails, the check gets no call, its line has exit -1,
// stored false and a why that names the token endpoint and the cause, and a later check's call asks
// again. Run under `agent-secrets result-grant` instead, which trades the
// job's own GitHub token for the placeholder of a result grant, the variable holds that
// placeholder, which reads as no JWT and is never renewed, with the settings of the broker's
// airlock proxy, and the airlock puts the run's results token in its place. The reporter reads no
// broker setting and makes no exchange: it hands its environment to the command as it is but for
// a new token, less ACTIONS_ID_TOKEN_REQUEST_URL and ACTIONS_ID_TOKEN_REQUEST_TOKEN (oidcRequest),
// which the command does not read. Under the airlock,
// the grant lasts at most 15 minutes from
// the step's start, and the airlock refuses each write after its end with its code GRANT_NOT_LIVE,
// at the CONNECT and inside an open tunnel, which the command prints as the airlock_refused
// line's code; so does a broker of another results entry than the one that made the grant. The
// why of such a call, and of a write whose outcome GRANT_NOT_LIVE left unknown, starts with
// "GRANT_NOT_LIVE: " and names the grant's end (grantEnded, grantEndedWhileOut). A write whose
// outcome a refused tunnel left unknown, {"write_outcome_unknown":"AIRLOCK_TUNNEL_REFUSED"},
// carries no status and no code, so its why names the tunnel's refusal and both statuses it can
// be (tunnelRefusedWhileOut), and does not start with GRANT_NOT_LIVE. The command itself
// asks again within its one bound of 60 s for an airlock that answers 5xx and for Dispatch's
// check of the run's token, so the step adds no retry of its own. A call still running after
// callBound, a little over that bound, is ended, and its why says so: a command that hangs cannot
// hold the step until the job's time limit, with no line for its check or any later one.
//
// The line holds no raw line break, as encoding/json escapes each control character of C0, and
// writeLine escapes each other control character and each format character as runnerlog.Printable
// does; the "[" of each "##[" in it is written as \u005b, which a JSON reader reads back as "[", so
// the line starts no workflow command of a runner's log. Every other line goes to standard error
// through runnerlog.Say with the prefix
// "ci-report: ", ending with "<n> checks of <dir> at <sha> name job <job>; <n> results written,
// <n> calls failed", then "; <n> tests ran in two reports" where two of the files hold a test of a
// check, or, for a check run that maps to no job, with the line that says why.
//
// It exits as help names: 0 when each call stored its result, 1 when a call failed or was not made
// for want of a new token, two of the files hold a test of a check, or a line could
// not be written, and 2, with no call, for arguments it does not take, a commit it cannot read, a
// spec directory, a report, an outcomes file or a workflow file it cannot read, and a tree that
// Judge refuses or that
// is over notes.CheckSet's or notes.MaxFileSize's bound, which never reaches Judge. A line that
// cannot be written ends the run: each result stored before it stays stored, and no later check
// gets a call. For a refused tree it writes each problem with its file and line, the first one
// first, as Dispatch names that first one when it refuses a result of the tree.
//
// A Bazel mode reports what Bazel itself recorded, per test target, and never a job's conclusion.
// With --bazel-results, given once for each invocation directory the job's capture wrote
// (bep.json, test-results.jsonl, configs.json, testlogs/, and go-cases.jsonl with cases/; the
// directory's base name is the invocation, and no two directories share one), it reads each
// invocation's results and summaries (readBazelResults) into batches of
// citarget.TargetReportInput for --unit or the directory's --bazel-results-unit override, each
// under Dispatch's body bound, and sends each to /api/v2/projects/<key>/ci-targets.
// With --bazel-selection it sends each snapshot as a citarget.SelectionReportInput to
// /api/v2/projects/<key>/ci-selections, with its commit set to --commit. Both modes send JSON
// directly with DISPATCH_RESULTS_TOKEN, renewed before a request as needed.
// An invalid invocation capture sends nothing. Unreadable cases give
// the target an unknown line: the reporter withholds that target if all its outcomes passed, or
// sends its records and summaries without cases if any did not pass. A target over the batch
// bound loses its cases first. If it still does not fit, only a failing summary or final failed
// record can be sent, if available; an unknown line names the loss. The reporter retries only
// failed dials and explicit 429 or 503 refusals that prove nothing was stored, at most two times
// per report and within --deadline, if given. Retrying a request with an unknown outcome could
// store a duplicate. Each report has an outcome of reported (with its stored ID), not_reported
// (the Dispatch router does not serve that exact route), or failed. A Bazel mode exits 1 if a
// report failed or was not sent, a target or invocation was unknown, or a line could not be written.
// It exits 2 before posting if it refuses the arguments, URL, token input, or selection file.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/architecture/notes"
	"github.com/sjawhar/envoy/internal/dispatch/checkrunjob"
	"github.com/sjawhar/envoy/internal/dispatch/specgraph"
	"github.com/sjawhar/envoy/internal/dispatch/specreport"
	"github.com/sjawhar/envoy/internal/runnerlog"
)

const usage = `usage: ci-report --dir <dir> --job <job> (--report <file>... | --outcomes-file <file>) --project <key> [--commit <sha>] [--dispatch-cli <argv>]
       ci-report --dir <dir> --check-run-name <name> --workflow <file> (--report <file>... | --outcomes-file <file>) --project <key> [--commit <sha>] [--dispatch-cli <argv>]
       ci-report --bazel-results <dir> [--bazel-results <dir>...] --unit <unit> [--bazel-results-unit <dir>=<unit>]... --commit <sha> --project <key> [--deadline <time>]
       ci-report --bazel-selection <file> --commit <sha> --project <key> [--deadline <time>]`

// help is what -h prints after the usage, from a blank line on.
const help = `

ci-report writes one result to Dispatch, with <argv> result --project, for each check of the
spec files in <dir> whose job is <job>, or the job of the check run <name> by the jobs of the
workflow file <file> that the job ran, and whose test ran in the go test -json reports <file>,
one --report for each file, read each on its own and joined in the order given (a test that
two of them hold gets no result, and its line has stored false and names both files, so the
run exits 1; two runs in one file get no result), or whose outcome the outcomes file <file>
lists, one line <check id>=<step outcome> each: success gives pass, failure and an outcome
GitHub does not document give fail, and cancelled and skipped give could_not_run.
It reads the spec files at the commit <sha>, or at the commit of the checkout (git rev-parse
HEAD), through git, and never the files of the working tree. A second run writes each result
again, and Dispatch keeps each result and decides the state from all of them.
At one commit, a pass and a failure of one check make its state unknown,
and a later pass does not end the report of the failure (R7).

With --bazel-results, once for each invocation directory the job's capture wrote, it sends
Bazel's own record of each test target to POST <DISPATCH_URL>/api/v2/projects/<key>/ci-targets.
--unit sets the default. --bazel-results-unit <dir>=<unit> overrides it for one directory
exactly as spelled in --bazel-results. Give at most one override per directory.
With --bazel-selection, it sends each snapshot from the file with POST .../ci-selections,
setting its commit to <sha>. Both modes send requests with DISPATCH_RESULTS_TOKEN without running
the dispatch command.

An invocation with no build events, no test result, or a partial, malformed or
self-contradictory capture gives one unknown line and sends nothing for that invocation.
A target with unreadable cases gives an unknown line without withholding other targets.
It is withheld if all its outcomes passed, or sent without cases if any did not pass.
For a target over the batch bound, the reporter prints an unknown line and removes its cases.
If it still does not fit, it sends only a failing summary or final failed record, if available.
Retries are limited to two per report, only after a failed dial or an explicit 429 or 503
refusal that proves nothing was stored.
Dispatch's own 404 NO_ROUTE "no route for ..." gives not_reported, with a notice: that
Dispatch does not serve the route yet. With --deadline, an RFC 3339 time, no request starts
at or after it, a request still out then is ended, and each report not finished fails.

Exit status:
  0  each call stored its result, or no check of the job had a test that ran or a listed
     outcome, or the check run maps to no job; in a Bazel mode, each report was stored or
     its route is not served yet
  1  a call of the dispatch command failed, or a line could not be written on standard
     output: each result stored before it stays stored, and no later check gets a call;
     a call not made for want of a new token of the job is a failed call, and a test that
     two of the reports hold fails the run; in a Bazel mode, a report failed or was not
     sent, or a target's cases or an invocation were unknown
  2  no call was made: an argument it does not take, a workflow file it cannot read, or a
     commit, a spec directory, a report, an outcomes file or a tree of spec files that it
     cannot read, that is over a bound of the spec set, or that the graph logic refuses;
     in a Bazel mode, a DISPATCH_URL or DISPATCH_RESULTS_TOKEN it cannot use, or a
     selection file it refuses`

// prefix is the fixed text that starts every line the command prints but the usage and the JSON
// lines.
const prefix = "ci-report: "

// checkLine is the JSON line printed for one check. Stored is set on the line of each check due a
// call, so a reader tells a failed call that exited 0 from a write that landed with its id
// unknown without reading Why, and on the line of a test that two of the files hold.
type checkLine struct {
	Check    string `json:"check"`
	Test     string `json:"test"`
	Outcome  string `json:"outcome"`
	Exit     *int   `json:"exit"`
	ResultID string `json:"result_id"`
	Why      string `json:"why"`
	Stored   *bool  `json:"stored,omitempty"`
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run is the command with args, answering its exit status.
func run(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("ci-report", flag.ContinueOnError)
	dirFlag := flags.String("dir", "", "the directory of spec files")
	job := flags.String("job", "", "the job whose checks to report")
	checkRun := flags.String("check-run-name", "", "the name of the job's check run, whose job's checks to report, in place of --job")
	workflowFlag := flags.String("workflow", "", "the workflow file that the job ran, with --check-run-name")
	var reports reportFiles
	flags.Var(&reports, "report", "a go test -json file of the job, given once for each file")
	outcomesFlag := flags.String("outcomes-file", "", "a file of one line <check id>=<step outcome> for each check, in place of --report")
	commitFlag := flags.String("commit", "", "the commit the results are for; spec-file modes read its spec files and default to the checkout's HEAD, Bazel modes require it and only check its form")
	project := flags.String("project", "", "the key of the Dispatch project the results are for")
	cliFlag := flags.String("dispatch-cli", "dispatch", "the dispatch command, split at white space")
	var bazelResults, bazelUnits bazelFlagValues
	flags.Var(&bazelResults, "bazel-results", "one invocation directory of the job's Bazel capture, given once for each, in place of --dir")
	flags.Var(&bazelUnits, "bazel-results-unit", "override --unit for one --bazel-results directory: <dir>=<unit>")
	flags.String("bazel-selection", "", "a JSON file of the selector's snapshots, one per declared configuration set, in place of --dir")
	flags.String("unit", "", "the default CI unit of --bazel-results")
	flags.String("deadline", "", "the reporter's total deadline in a Bazel mode, an RFC 3339 time")
	if code, ok := parse(flags, args, stderr); !ok {
		return code
	}
	given := map[string]bool{}
	flags.Visit(func(f *flag.Flag) { given[f.Name] = true })
	if given["bazel-results"] || given["bazel-selection"] {
		report, ok := bazelArgs(flags, given, stderr)
		if !ok {
			return 2
		}
		report.getenv, report.client = os.Getenv, http.DefaultClient
		return runBazelReports(report, stdout, stderr)
	}
	if given["bazel-results-unit"] {
		say(stderr, "--bazel-results-unit goes only with --bazel-results")
		fmt.Fprintln(stderr, usage)
		return 2
	}
	for _, name := range []string{"unit", "deadline"} {
		if given[name] {
			say(stderr, "--%s goes only with --bazel-results or --bazel-selection", name)
			fmt.Fprintln(stderr, usage)
			return 2
		}
	}
	if !requireFlags(flags, stderr, "dir", "project") {
		return 2
	}
	if problem := checkrunjob.JobFlagsProblem(*job, *checkRun, *workflowFlag); problem != "" {
		say(stderr, "%s", problem)
		fmt.Fprintln(stderr, usage)
		return 2
	}
	if !oneSource(stderr, reports, *outcomesFlag) {
		return 2
	}
	fromOutcomes := *outcomesFlag != ""
	if *commitFlag != "" && !commitid.Valid(*commitFlag) {
		say(stderr, "--commit is a full commit id (%s), not %q", commitid.Words, *commitFlag)
		fmt.Fprintln(stderr, usage)
		return 2
	}
	cli := strings.Fields(*cliFlag)
	if len(cli) == 0 {
		say(stderr, "--dispatch-cli names no command")
		fmt.Fprintln(stderr, usage)
		return 2
	}
	dir, err := filepath.Abs(*dirFlag)
	if err != nil {
		say(stderr, "%s: cannot be read: %s", *dirFlag, err)
		return 2
	}
	commit, from, err := resultCommit(*commitFlag)
	if err != nil {
		say(stderr, "%s", err)
		return 2
	}
	githubSHA, set := os.LookupEnv("GITHUB_SHA")
	if !set {
		githubSHA = "not set"
	}
	say(stderr, "the commit is %s, which %s names; GITHUB_SHA is %s", commit, from, githubSHA)
	tree, ok := readTree(stderr, dir, commit)
	if !ok {
		return 2
	}
	var ran []specgraph.TestOutcome
	var files []reportFile
	var listed []listedOutcome
	if fromOutcomes {
		listed, err = loadOutcomes(*outcomesFlag)
	} else {
		ran, files, err = loadReports(reports)
	}
	if err != nil {
		say(stderr, "%s", err)
		return 2
	}

	if *checkRun != "" {
		content, workflow, err := checkrunjob.ReadWorkflowFile(*workflowFlag)
		if err != nil {
			say(stderr, "%s", err)
			return 2
		}
		*job, err = checkrunjob.JobOf(*checkRun, checkrunjob.ReadJobs(content))
		if err != nil {
			say(stderr, "%s: the check run %q is a run of no job of this file: %s; so no check of %s at %s is its job's, and no result is written", workflow, *checkRun, err, dir, commit)
			return 0
		}
		say(stderr, "the check run %q is a run of the job %q, as %s says", *checkRun, *job, workflow)
	}
	var planned []specreport.Planned
	var named int
	if fromOutcomes {
		planned, named = planOutcomes(tree, *job, listed)
	} else {
		planned = specreport.PlanReports(tree, *job, ran)
		named = len(planned)
	}
	calls := caller{cli: cli, project: *project, commit: commit, env: callEnv(os.Environ()), bound: callBound, waitDelay: callWaitDelay}
	token := newJobToken(os.Getenv, http.DefaultClient)
	written, failed, twice := 0, 0, 0
	for _, p := range planned {
		l := checkLine{Check: p.Check, Test: p.Test, Outcome: p.Outcome, Why: p.Why}
		if specreport.Recorded(p.Outcome) {
			code, id, why, stored := -1, "", "", false
			if env, err := token.forCall(calls.env, time.Now(), stderr); err != nil {
				why = err.Error()
			} else {
				calls.env = env
				code, id, why, stored = calls.record(p)
			}
			l.Exit, l.ResultID, l.Stored = &code, id, &stored
			if why != "" {
				l.Why = why
			}
			if stored {
				written++
			} else {
				failed++
			}
		} else if p.Outcome == "two_tests" {
			if held := holders(tree, p.Check, files); len(held) > 1 {
				code, stored := -1, false
				l.Exit, l.Stored = &code, &stored
				l.Why = fmt.Sprintf("the test %s ran in %d reports of this job's leg, %s; Dispatch keys a result by job and leg and not by the target, run, shard or attempt a file holds, so no result is written", p.Test, len(held), strings.Join(held, ", "))
				twice++
			}
		}
		l.Why = token.redact(l.Why)
		if err := writeLine(stdout, l); err != nil {
			say(stderr, "%s: the line cannot be written: %s; no later check gets a call; %d results written, %d calls failed", p.Check, err, written, failed)
			return 1
		}
	}
	inTwo := ""
	if twice > 0 {
		inTwo = fmt.Sprintf("; %d tests ran in two reports", twice)
	}
	say(stderr, "%d checks of %s at %s name job %s; %d results written, %d calls failed%s", named, dir, commit, *job, written, failed, inTwo)
	if failed > 0 || twice > 0 {
		return 1
	}
	return 0
}

// say writes one line through runnerlog.Say with the command's prefix.
func say(w io.Writer, format string, args ...any) {
	runnerlog.Say(w, prefix, format, args...)
}

// parse reads args into flags and answers whether the command goes on and, when it does not, its
// exit status: 0 for -h, and 2 for a flag it does not take or an argument besides the flags, each
// with one line naming the case, then the usage. The flag package would print a parse error with
// the argument in it as it is, so parse prints nothing through it and writes the error through
// runnerlog.Say.
func parse(flags *flag.FlagSet, args []string, stderr io.Writer) (int, bool) {
	flags.SetOutput(io.Discard)
	err := flags.Parse(args)
	switch {
	case errors.Is(err, flag.ErrHelp):
		fmt.Fprintln(stderr, usage+help)
		return 0, false
	case err != nil:
		say(stderr, "%s", err)
	case flags.NArg() > 0:
		say(stderr, "takes no argument but its flags, got %q", flags.Arg(0))
	default:
		return 0, true
	}
	fmt.Fprintln(stderr, usage)
	return 2, false
}

// requireFlags reports whether each flag of required has a value, and where one is left out or
// given empty writes the line that names the first such, in required's order, then the usage.
func requireFlags(flags *flag.FlagSet, stderr io.Writer, required ...string) bool {
	missing := slices.IndexFunc(required, func(name string) bool { return flags.Lookup(name).Value.String() == "" })
	if missing < 0 {
		return true
	}
	say(stderr, "--%s is required", required[missing])
	fmt.Fprintln(stderr, usage)
	return false
}

// oneSource reports whether the flags give the job's outcomes one way: --report, once or more, or
// --outcomes-file. Where they do not, it writes the line that says why and the usage, as run does
// for a problem of the job's flags (checkrunjob.JobFlagsProblem); a run that gives neither reads
// as one with no --report.
func oneSource(stderr io.Writer, reports []string, outcomes string) bool {
	switch {
	case len(reports) > 0 && outcomes != "":
		say(stderr, "takes --report or --outcomes-file, and not both")
	case len(reports) == 0 && outcomes == "":
		say(stderr, "--report is required")
	default:
		return true
	}
	fmt.Fprintln(stderr, usage)
	return false
}

// reportFiles is the value of --report: the job's go test -json files, in the order the flags give
// them. A value that is empty names no file and adds none, so a step that passes the flag from an
// empty variable gives no --report, as requireFlags reads a required flag given empty.
type reportFiles []string

func (r *reportFiles) String() string { return strings.Join(*r, " ") }

func (r *reportFiles) Set(path string) error {
	if path != "" {
		*r = append(*r, path)
	}
	return nil
}

// resultCommit is the commit the results are for and what names it: given, --commit's value,
// which the checkout must hold, since the spec files are read from it through git; else the
// checkout's own (headCommit).
func resultCommit(given string) (commit, from string, err error) {
	if given == "" {
		commit, err = headCommit()
		return commit, "git rev-parse HEAD", err
	}
	if _, err := runGit(nil, "cat-file", "-e", given+"^{commit}"); err != nil {
		return "", "", fmt.Errorf("--commit %s is no commit the checkout holds, so its spec files cannot be read: %w", given, err)
	}
	return given, "--commit", nil
}

// headCommit is the commit `git rev-parse HEAD` names in the working directory.
func headCommit() (string, error) {
	out, err := runGit(nil, "rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	commit := strings.TrimSpace(string(out))
	if !commitid.Valid(commit) {
		return "", fmt.Errorf("git rev-parse HEAD printed %q, not a commit of "+commitid.Words, commit)
	}
	return commit, nil
}

// readTree reads the spec files of dir at commit (filesAt), and answers their tree and whether it
// is one to report on: a tree that specgraph.Judge takes, or the empty tree of a directory that
// the commit does not hold. It warns of each entry that is not a spec file, and writes each
// problem of a refused tree, in Judge's order, and why it could not read one, on stderr. A set
// over a bound of notes.CheckSet, or a file over the size bound, refuses the tree before Judge
// reads any file.
func readTree(stderr io.Writer, dir, commit string) (specgraph.Tree, bool) {
	set, err := filesAt(dir, commit)
	for _, entry := range set.Rejected {
		say(stderr, "warning: %s: not a spec file (%s); the importer passes over it", entry.Path, entry.Kind)
	}
	var refused *notes.SizeRefusal
	switch {
	case errors.Is(err, notes.ErrNoDirectory):
		// Git keeps no empty directory, so a commit with no spec file has no directory, and the
		// importer reads a missing directory as the empty set: it has no check.
		say(stderr, "%s: does not exist at %s, so it is read as the empty tree", dir, commit)
		return specgraph.Tree{}, true
	case errors.As(err, &refused):
		for _, problem := range refused.Problems {
			say(stderr, "%s", problem)
		}
		say(stderr, "%s: the tree is refused, so no result is written", dir)
		return specgraph.Tree{}, false
	case err != nil:
		say(stderr, "%s: %s", dir, err)
		return specgraph.Tree{}, false
	}
	tree, problems := specgraph.Judge(set.Files, specgraph.Options{})
	if len(problems) == 0 {
		return tree, true
	}
	for _, p := range problems {
		say(stderr, "%s:%d: %s: %s", filepath.Join(dir, p.Pos.File), p.Pos.Line, p.Node, p.Detail)
	}
	say(stderr, "%s: the tree is refused, so no result is written", dir)
	return specgraph.Tree{}, false
}

// reportFile is one --report file: its base name and its outcomes, as loadReport reads them.
type reportFile struct {
	name     string
	outcomes []specgraph.TestOutcome
}

// loadReports is the outcomes of the go test -json files at paths, each read on its own by
// loadReport, joined in the order of paths, and each file with its own outcomes, in the order of
// paths and each path once. A test that ran in two of the files is two entries, which
// specreport.PlanReports reads as two runs of one test, as it reads two in one file.
func loadReports(paths []string) ([]specgraph.TestOutcome, []reportFile, error) {
	var ran []specgraph.TestOutcome
	var files []reportFile
	for i, path := range paths {
		outcomes, err := loadReport(path)
		if err != nil {
			return nil, nil, err
		}
		ran = append(ran, outcomes...)
		if !slices.Contains(paths[:i], path) {
			files = append(files, reportFile{name: filepath.Base(path), outcomes: outcomes})
		}
	}
	return ran, files, nil
}

// holders is the base name of each of files that holds a run of the test of the check id of
// tree, in the order of files, as specgraph.MatchTests matches a check's test, the rule
// specreport.PlanReports reads the joined outcomes by: a go check's test by its package and name,
// a models check's property by its package models:<model id> and its name.
func holders(tree specgraph.Tree, id string, files []reportFile) []string {
	for i := range tree.Checks {
		check := &tree.Checks[i]
		if check.ID != id || check.Test == nil {
			continue
		}
		var names []string
		for _, f := range files {
			if matched, err := specgraph.MatchTests(*check.Test, f.outcomes); err == nil && len(matched) > 0 {
				names = append(names, f.name)
			}
		}
		return names
	}
	return nil
}

// loadReport is the go test -json report at path, as specgraph.ReadGoTestJSON reads it. A report
// that holds anything but events is an error, so an unreadable report never reads as a run of no
// tests.
func loadReport(path string) ([]specgraph.TestOutcome, error) {
	report, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer report.Close()
	ran, err := specgraph.ReadGoTestJSON(report)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return ran, nil
}

// callBound is how long one call of the dispatch command may run: 15 s over the command's own one
// bound, within which it ends every call it makes, answered or not (contracts.SpecCheckResultBound,
// 60 s, generated from SPEC_CHECK_RESULT_BOUND_MS in packages/contracts, which is RESULT_BOUND's
// totalMs in packages/envoy-client/src/dispatch-commands/job-result.ts). A call still running then
// is ended, so a command that hangs holds the step no longer than this, and every later check
// still gets its call and its line. callBound is written from the command's bound, so it stays
// over it when that bound changes. The 15 s is the time the command takes to start and to end
// after its bound, and nothing holds it: a larger value ends a hung call later.
const callBound = contracts.SpecCheckResultBound + 15*time.Second

// callWaitDelay is how long the reporter waits for the command's output to close once the command
// has exited or was ended at callBound: a process it started can hold the output open
// (exec.Cmd.WaitDelay).
const callWaitDelay = 5 * time.Second

// oidcRequest names the variables of GitHub's OIDC token request, which the action's step holds
// in a job with `id-token: write`, and which `agent-secrets result-grant` gives its command
// neither of (oidcRequestVars in packages/envoy/cmd/cipher). The reporter reads them alone, to ask
// for a new token of the job (jobToken), and drops them, so the dispatch command gets neither
// whatever runs the reporter: the command writes with DISPATCH_URL and DISPATCH_RESULTS_TOKEN and
// reads neither of these (packages/envoy-client/src/dispatch-config.ts).
var oidcRequest = []string{"ACTIONS_ID_TOKEN_REQUEST_URL", "ACTIONS_ID_TOKEN_REQUEST_TOKEN"}

// callEnv is environ, the reporter's environment, without the variables oidcRequest names.
func callEnv(environ []string) []string {
	return slices.DeleteFunc(slices.Clone(environ), func(variable string) bool {
		name, _, _ := strings.Cut(variable, "=")
		return slices.Contains(oidcRequest, name)
	})
}

// caller runs the dispatch command cli once for each check, for project at commit, with env as its
// environment, ending a call that runs past bound and waiting at most waitDelay for its output to
// close after that or after the command exits.
type caller struct {
	cli             []string
	project, commit string
	env             []string
	bound           time.Duration
	waitDelay       time.Duration
}

// record runs the dispatch command once for the check of p, and answers its exit status, the
// id of the stored result, what its line says of the call, and whether the call stored the
// result. A refused call stored nothing, and its words are what it wrote on both streams, its
// warnings on standard error first (printed): Dispatch's refusal on standard output, and the
// airlock proxy's as the said of its airlock_refused line (airlockRefusal; `airlockRefused` in
// packages/envoy-client/src/dispatch-commands/job-result.ts). A write whose outcome is unknown,
// {"write_outcome_unknown":"<code>"}, is a failed call that names the code, whatever the exit
// status: it may be stored, and a second run of the step is safe, since Dispatch keeps each
// result. A call that the airlock refused with grantNotLive, the code of its airlock_refused
// line, says so first (grantEnded), and so does a write whose outcome grantNotLive left unknown
// (grantEndedWhileOut); a write whose outcome a refused tunnel left unknown names both statuses
// of that refusal (tunnelRefusedWhileOut). A call that runs past c.bound is ended with exit -1,
// and it is a failed call whose outcome is unknown, since the write may have gone out. Of a call
// that stored its result it reads only the stored row's id, and it never prints the rest. A write
// that landed with its answer lost, {"landed_without_answer":"<code>"} with exit 0, stored the
// result, and its id is unknown.
func (c caller) record(p specreport.Planned) (code int, id, why string, stored bool) {
	ctx, cancel := context.WithTimeout(context.Background(), c.bound)
	defer cancel()
	args := append(slices.Clone(c.cli[1:]), "result", "--project", c.project, "--check", p.Check, "--verdict", p.Outcome,
		"--commit", c.commit, "--observed-file", "-")
	cmd := exec.CommandContext(ctx, c.cli[0], args...)
	cmd.Env, cmd.WaitDelay = c.env, c.waitDelay
	cmd.Stdin = strings.NewReader(p.Observed)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if err != nil && ctx.Err() != nil {
		why = fmt.Sprintf("the dispatch command did not end within %s, so the step ended it: the write may have gone out, and no answer said whether Dispatch stored it; a second run of the step is safe, since Dispatch keeps each result", c.bound)
		if words := printed(stderr.String(), stdout.String()); words != "" {
			why += ". The dispatch command printed: " + words
		}
		return -1, "", why, false
	}
	var exitError *exec.ExitError
	if err != nil && !errors.As(err, &exitError) && !errors.Is(err, exec.ErrWaitDelay) {
		return -1, "", err.Error(), false
	}
	code = cmd.ProcessState.ExitCode()
	// The command's first line on standard output: a stored row, a landed write, a write whose
	// outcome is unknown, or the airlock's refusal; Dispatch's refusal is "<CODE>: <message>",
	// which is no JSON.
	var line struct {
		ID      string          `json:"id"`
		Landed  string          `json:"landed_without_answer"`
		Unknown string          `json:"write_outcome_unknown"`
		Airlock *airlockRefusal `json:"airlock_refused"`
	}
	decoded := json.NewDecoder(bytes.NewReader(stdout.Bytes())).Decode(&line) == nil
	switch {
	case decoded && line.Unknown != "":
		// The write went out and no answer of Dispatch's said whether it stored the result (a 2xx
		// that names no key back among them): it may be stored, and it is never read as stored.
		switch line.Unknown {
		case grantNotLive:
			return code, "", grantEndedWhileOut, false
		case tunnelRefused:
			return code, "", tunnelRefusedWhileOut, false
		}
		return code, "", fmt.Sprintf("the write went out and no answer said whether Dispatch stored it (%s): a second run of the step is safe, since Dispatch keeps each result", line.Unknown), false
	case code != 0:
		said, airlock := stdout.String(), decoded && line.Airlock != nil
		if airlock {
			said = line.Airlock.Said
		}
		words := printed(stderr.String(), said)
		if words == "" {
			words = fmt.Sprintf("the dispatch command ended with %s and printed nothing", cmd.ProcessState)
		}
		if airlock && line.Airlock.Code == grantNotLive {
			words = grantEnded + " The dispatch command printed: " + words
		}
		return code, "", words, false
	case decoded && line.ID != "":
		return 0, line.ID, "", true
	case decoded && line.Landed != "":
		return 0, "", fmt.Sprintf("the result was stored, and its answer was lost on the way back (%s), so its id is unknown", line.Landed), true
	}
	return 0, "", "the dispatch command exited 0 and printed no stored result with an id", false
}

// printed is what the command printed on both streams, its warnings on standard error first.
func printed(stderr, stdout string) string {
	return strings.TrimSpace(strings.TrimSpace(stderr) + "\n" + strings.TrimSpace(stdout))
}

// resultsToken names the variable that holds the job's results credential, its own GitHub Actions
// token or the result grant's placeholder, which the reporter hands to each dispatch command in
// its environment, with a new token of the job in place of one that would not outlast a call
// (jobToken), and with which the command writes.
const resultsToken = "DISPATCH_RESULTS_TOKEN"

// redacted is what a why holds in place of a value of resultsToken: the dispatch command's own
// mark for a token it took out of a text (REDACTED in packages/envoy-client/src/excerpt.ts).
const redacted = "[redacted]"

// withoutToken is why with redacted in place of each copy of token, a value of resultsToken.
// An empty token is why as it is: an empty text is no credential, and strings.ReplaceAll would
// put redacted between every two characters.
func withoutToken(why, token string) string {
	if token == "" {
		return why
	}
	return strings.ReplaceAll(why, token, redacted)
}

// airlockRefusal is what the reporter reads of the line {"airlock_refused":{"status","code",
// "said"}}, which the command prints for a refusal of the airlock proxy before the write left it
// (`airlockRefused` in packages/envoy-client/src/dispatch-commands/job-result.ts): Code, the
// airlock's own code of the refusal (its Cipher-Proxy-Code), which where the answer named none is
// empty (the line's null) at the CONNECT and HTTP_<status> inside the tunnel, and Said, the line a
// person reads, which the reporter prints. It reads no status: the code says what the airlock
// refused, and a status says that of no airlock in particular. Said decides nothing: the grant's
// end is the code grantNotLive, and never a 407 read out of the words.
type airlockRefusal struct {
	Code string `json:"code"`
	Said string `json:"said"`
}

// grantNotLive is the airlock proxy's code for a placeholder whose result grant is not live: the
// grant ended, or the broker that took the call is of another results entry than the one that
// made the grant.
const grantNotLive = "GRANT_NOT_LIVE"

// grantEnded starts the why of a call the airlock refused with grantNotLive, before the command's
// words.
const grantEnded = grantNotLive + ": the airlock refused the write because the step's result grant is not live: it ended, at most 15 minutes after the step started, or a broker of another results entry than the one that made it took the call; nothing reached Dispatch, and a new attempt of the job trades a new grant."

// grantEndedWhileOut is the why of a write whose outcome grantNotLive left unknown,
// {"write_outcome_unknown":"GRANT_NOT_LIVE"}: the airlock's answer after the write may have left
// it for Dispatch.
const grantEndedWhileOut = grantNotLive + ": the step's result grant ended while the write was out, at most 15 minutes after the step started, so no answer said whether Dispatch stored it: a second run of the step is safe, since Dispatch keeps each result"

// tunnelRefused is the dispatch command's code for a tunnel the airlock proxy refused at the
// CONNECT (AirlockTunnelRefusedError in packages/envoy-client/src/dispatch-http.ts), whatever the
// tunnel's status.
const tunnelRefused = "AIRLOCK_TUNNEL_REFUSED"

// tunnelRefusedWhileOut is the why of a write whose outcome a refused tunnel left unknown,
// {"write_outcome_unknown":"AIRLOCK_TUNNEL_REFUSED"}: an attempt went out and its tunnel broke,
// and the airlock refused the CONNECT of a later one. The command names the last failure by its
// code alone (outcomeCode in packages/envoy-client/src/dispatch-commands/job-result.ts), so the
// line holds no status: a 407 there is grantNotLive, which ends the write at once, and a 503 an
// airlock that could not read the grant, which the command asks again until its bound ends. So
// the why names both, and does not say that the grant ended.
const tunnelRefusedWhileOut = tunnelRefused + ": the airlock refused the tunnel of a later attempt of the write after an earlier attempt went out, so no answer said whether Dispatch stored it: a second run of the step is safe, since Dispatch keeps each result. The dispatch command prints no status for the refusal: a 407 there is the step's result grant not live (GRANT_NOT_LIVE), ended at most 15 minutes after the step started, and a 503 an airlock that could not read the grant"

// writeLine writes l to w as one JSON line. encoding/json writes each control character of C0 in a
// value as an escape, so no line break reaches the log, and the line starts with "{", so it starts
// no workflow command; the "[" of each "##[", which can only be in a value, is written as \u005b.
// encoding/json writes DEL, the C1 controls and the format characters (Cf: the bidi controls, the
// zero-width joiner, the byte order mark) as they are, so writeLine writes each of those as a \u
// escape too, as runnerlog.Printable writes them in every other line of the command: a reader of
// the log sees them, and a JSON reader reads the line back the same.
func writeLine(w io.Writer, l checkLine) error {
	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(l); err != nil {
		return err
	}
	text := encoded.String()
	if strings.ContainsFunc(text, unseen) {
		var b strings.Builder
		for _, r := range text {
			if !unseen(r) {
				b.WriteRune(r)
				continue
			}
			for _, unit := range utf16.Encode([]rune{r}) {
				fmt.Fprintf(&b, `\u%04x`, unit)
			}
		}
		text = b.String()
	}
	_, err := io.WriteString(w, strings.ReplaceAll(text, "##[", `##\u005b`))
	return err
}

// unseen reports whether writeLine writes r as a \u escape: a control character (Cc) or a format
// character (Cf), but the line feed that ends the line. encoding/json already writes the rest of
// C0 as escapes, and writes no invalid UTF-8, so in its line these runes are DEL, C1 and Cf.
func unseen(r rune) bool {
	return r != '\n' && unicode.In(r, unicode.Cc, unicode.Cf)
}
