// Command ci-report is the last step of a CI job: it writes one result to Dispatch for each check
// of the spec files whose test part names the job and whose test ran in the job's go test reports,
// or whose outcome the job lists in an outcomes file. A check whose test did not run, or whose
// outcome the file does not list, gets no result (R12: nobody writes a result for work that it
// did not do). The composite action .github/actions/dispatch-results runs it.
//
// Usage:
//
//	ci-report --dir <dir> --job <job> (--report <file>... | --outcomes-file <file>) --project <key> [--commit <sha>] [--dispatch-cli <argv>]
//	ci-report --dir <dir> --check-run-name <name> --workflow <file> [--caller-workflow <file>] (--report <file>... | --outcomes-file <file>) --project <key> [--commit <sha>] [--dispatch-cli <argv>]
//	ci-report --bazel-results <dir> --unit <unit> --project <key> [--commit <sha>] [--dispatch-cli <argv>] [--deadline <time>]
//	ci-report --bazel-selection <file> --project <key> [--commit <sha>] [--dispatch-cli <argv>] [--deadline <time>]
//
// With --bazel-results it sends the captured invocation's target records; --bazel-selection
// sends the selector's complete snapshots, one per declared configuration set.
// Only the report POST's router refusal, 404 NOT_FOUND, is a compatibility skip: its notice
// names the method and project route, and its outcome is not_reported, never stored.
// A resource, authentication or proxy refusal, or an unknown write outcome, still fails.
//
// In a Bazel mode, --deadline, an RFC 3339 time, is the reporter's total deadline: the action
// sets it below the whole report step's timeout-minutes, so a slow send ends with the reporter's
// own named line rather than the runner's cut. No call starts at or after it, and each report
// not sent then has a failed line that names the deadline; a call still running at it is ended
// as one that runs past callBound is, and its line names the deadline and an unknown outcome,
// never a stored report. Either exits 1. Spec-file modes ignore --deadline.
//
// The job is --job, or the job of the job's check run, named --check-run-name, which
// checkrunjob.JobOf maps with the jobs of --workflow, the workflow file that the job ran, read from
// the file system at that path and not through git as the spec files are (R5). With
// --caller-workflow, the workflow file the run entered through, a caller of ci.yaml
// (large-pr-lanes.yaml on a pull_request_review run), read the same way, checkrunjob.JobOfCalled
// maps it: the name with the name of that file's job that calls ci.yaml removed from its start,
// then as JobOf maps it. A name that maps to no job makes no call and prints no line, with a line
// on standard error that says why, and exits 0.
//
// The commit is --commit, 40 lowercase hex characters, else the one `git rev-parse HEAD`
// names in the working directory. Spec-file modes require that commit in the checkout;
// Bazel modes format-check it only. It is never read from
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
// check of the job: a test that ran in two of the files ran twice, and gets no result, as one that
// ran twice in one file does. An empty --report names no file, so a flag given empty reads as one
// left out. A test's verdict is the Action of its own end event, pass, fail or skip, and never a
// line of its output, so a test that prints go test's pass line of its own name, PASS and ok and
// then fails gets fail, and a test that did not run gets no result whatever another test prints
// of it. A report made with -v lets a test print go test's own lines with no marker, as
// ReadGoTestJSON's doc says, which is the reader's stated limit. With --outcomes-file, it reads
// one line for each check,
// `<check id>=<step outcome>`, the outcome GitHub gives the job's step that ran the check (white
// space around either part and empty lines are passed over), and planOutcomes decides: success
// gives pass, failure gives fail and any other outcome could_not_run (R4). A check of the job that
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
// ran twice get no call. A test of a package that go test replayed from its test cache gets the
// call of the outcome go test replayed, since that reuse counts as a run at the commit (The Spec
// R48). Each run writes its results again: a second run of the step at one
// commit stores a second result of each check, and Dispatch keeps each and decides the state from
// all of them. At one commit, a pass and a failure of one check make its state unknown, and a
// later pass does not end the report of the failure (R7).
//
// It prints one JSON line on standard output for each check of the job, in the tree's order, and
// then, for an outcomes file, one for each listed id that is no check of the job, in the file's:
// {"check","test","outcome","exit","result_id","why"}. exit is the command's exit status, -1 when
// it could not start or a signal ended it, and null for a check with no call. result_id is the id
// of the stored result, the one part of a stored call's output that it reads and prints, since
// Dispatch answers the row itself (`dispatch results --project`). A write that landed with its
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
// text, in place of each copy of the value of DISPATCH_RESULTS_TOKEN, the job's own GitHub Actions
// token or the result grant's placeholder, that the command printed (withoutToken): the runner
// masks the token in the log alone, and the action keeps each line in a file too.
//
// The action gives the reporter's environment, and so each dispatch command it runs, the job's
// own GitHub Actions OIDC token in DISPATCH_RESULTS_TOKEN, which the command presents as its
// bearer, and DISPATCH_URL. Run under `agent-secrets result-grant` instead, which trades the
// job's own GitHub token for the placeholder of a result grant, the variable holds that
// placeholder, with the settings of the broker's airlock proxy, and the airlock puts the run's
// results token in its place. The reporter reads no broker setting and makes no exchange: it hands
// its environment to the command as it is, less ACTIONS_ID_TOKEN_REQUEST_URL and
// ACTIONS_ID_TOKEN_REQUEST_TOKEN (oidcRequest), which the command does not read. Under the airlock,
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
// <n> calls failed", or, for a check run that maps to no job, with the line that says why.
//
// It exits as help names: 0 when each call stored its result, 1 when a call failed or a line could
// not be written, and 2, with no call, for arguments it does not take, a commit it cannot read, a
// spec directory, a report, an outcomes file or a workflow file it cannot read, and a tree that
// Judge refuses or that
// is over notes.CheckSet's or notes.MaxFileSize's bound, which never reaches Judge. A line that
// cannot be written ends the run: each result stored before it stays stored, and no later check
// gets a call. For a refused tree it writes each problem with its file and line, the first one
// first, as Dispatch names that first one when it refuses a result of the tree.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/architecture/notes"
	"github.com/sjawhar/envoy/internal/dispatch/checkrunjob"
	"github.com/sjawhar/envoy/internal/dispatch/specgraph"
	"github.com/sjawhar/envoy/internal/dispatch/specreport"
	"github.com/sjawhar/envoy/internal/runnerlog"
)

const usage = `usage: ci-report --dir <dir> --job <job> (--report <file>... | --outcomes-file <file>) --project <key> [--commit <sha>] [--dispatch-cli <argv>]
       ci-report --dir <dir> --check-run-name <name> --workflow <file> [--caller-workflow <file>] (--report <file>... | --outcomes-file <file>) --project <key> [--commit <sha>] [--dispatch-cli <argv>]
       ci-report --bazel-results <dir> --unit <unit> --project <key> [--commit <sha>] [--dispatch-cli <argv>] [--deadline <time>]
       ci-report --bazel-selection <file> --project <key> [--commit <sha>] [--dispatch-cli <argv>] [--deadline <time>]`

// help is what -h prints after the usage, from a blank line on.
const help = `

ci-report writes one result to Dispatch, with <argv> result --project, for each check of the
spec files in <dir> whose job is <job>, or the job of the check run <name> by the jobs of the
workflow file <file> that the job ran, after the name of the caller workflow file's job that
calls ci.yaml where --caller-workflow names that file, and whose test ran in the go test -json reports <file>,
one --report for each file, read each on its own and joined in the order given (a test that
ran in two of them ran twice, and gets no result), or whose outcome the outcomes file <file>
lists, one line <check id>=<step outcome> each: success gives pass, failure gives fail, and
any other outcome could_not_run.
It reads the spec files at the commit <sha>, or at the commit of the checkout (git rev-parse
HEAD), through git, and never the files of the working tree. A second run writes each result
again, and Dispatch keeps each result and decides the state from all of them.
At one commit, a pass and a failure of one check make its state unknown,
and a later pass does not end the report of the failure (R7).
With --bazel-results, it reports one captured Bazel invocation's targets for --unit.
With --bazel-selection, the argument is a path to a JSON file containing the selector's
complete snapshot array, one snapshot per declared configuration set.
Bazel modes ignore --dir, --job, --check-run-name, --workflow and --caller-workflow.
Spec-file modes ignore --unit and --deadline; selection mode refuses --unit.
With --deadline, an RFC 3339 time, a Bazel mode starts no call at or after it and ends a call
still running then: each report it did not finish has a failed line naming the deadline, a
call it ended may have stored its report, and no unsent report is counted as stored.
An explicit --commit is format-checked only in Bazel modes; spec-file modes also require
the checkout to hold it. When omitted, every mode uses git rev-parse HEAD.
Only a report POST's router refusal (404 NOT_FOUND) continues with a notice naming its
method, project route and status: the outcome is not_reported, and no report was stored.
Resource, authentication and proxy refusals and unknown write outcomes still fail.

Exit status:
  0  each call stored its result, or no check of the job had a test that ran or a listed
     outcome, the check run maps to no job, or a Bazel report's route is not yet served
  1  a call of the dispatch command failed, or a line could not be written on standard
     output: each result stored before it stays stored, and no later check gets a call;
     or a Bazel report was not finished before --deadline
  2  no call was made: an argument it does not take, a workflow file it cannot read, or a
     commit, a spec directory, a report, an outcomes file or a tree of spec files that it
     cannot read, that is over a bound of the spec set, or that the graph logic refuses`

// prefix is the fixed text that starts every line the command prints but the usage and the JSON
// lines.
const prefix = "ci-report: "

// commitSHA is the form of the commit a result is for, as Dispatch takes it: 40 lowercase hex.
var commitSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)

// checkLine is the JSON line printed for one check.
type checkLine struct {
	Check    string `json:"check"`
	Test     string `json:"test"`
	Outcome  string `json:"outcome"`
	Exit     *int   `json:"exit"`
	ResultID string `json:"result_id"`
	Why      string `json:"why"`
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
	callerFlag := flags.String("caller-workflow", "", "the workflow file the run entered through, whose job that calls ci.yaml starts the check run's name, with --check-run-name")
	var reports reportFiles
	flags.Var(&reports, "report", "a go test -json file of the job, given once for each file")
	outcomesFlag := flags.String("outcomes-file", "", "a file of one line <check id>=<step outcome> for each check, in place of --report")
	bazelResults := flags.String("bazel-results", "", "one captured Bazel invocation directory, in place of --report or --outcomes-file")
	bazelSelection := flags.String("bazel-selection", "", "the path to a JSON file containing complete selector snapshots, one per configuration set, in place of other input modes")
	unit := flags.String("unit", "", "the CI unit of --bazel-results; ignored in spec-file modes")
	deadlineFlag := flags.String("deadline", "", "Bazel modes: the reporter's total deadline, an RFC 3339 time; no call starts at or after it, and a call still running then is ended; ignored in spec-file modes")
	commitFlag := flags.String("commit", "", "the results commit (40 lowercase hex); spec-file modes read it from the checkout, Bazel modes format-check only; defaults to HEAD")
	project := flags.String("project", "", "the key of the Dispatch project the results are for")
	cliFlag := flags.String("dispatch-cli", "dispatch", "the dispatch command, split at white space")
	if code, ok := parse(flags, args, stderr); !ok {
		return code
	}
	if *bazelResults != "" || *bazelSelection != "" {
		if !requireFlags(stderr, "project", *project) {
			return 2
		}
		if len(reports) != 0 || *outcomesFlag != "" || *bazelResults != "" && *bazelSelection != "" {
			say(stderr, "takes exactly one of --report, --outcomes-file, --bazel-results and --bazel-selection")
			return 2
		}
		var deadline time.Time
		if *deadlineFlag != "" {
			var err error
			if deadline, err = time.Parse(time.RFC3339, *deadlineFlag); err != nil {
				say(stderr, "--deadline is an RFC 3339 time, such as 2026-12-10T15:04:05Z, not %q", *deadlineFlag)
				return 2
			}
		}
		return runBazelReports(bazelReport{directory: *bazelResults, selection: *bazelSelection, unit: *unit, commit: *commitFlag, project: *project, command: *cliFlag, deadline: deadline}, stdout, stderr)
	}
	if !requireFlags(stderr, "dir", *dirFlag, "project", *project) {
		return 2
	}
	if !oneJob(stderr, *job, *checkRun, *workflowFlag, *callerFlag) || !oneSource(stderr, reports, *outcomesFlag) {
		return 2
	}
	fromOutcomes := *outcomesFlag != ""
	if *commitFlag != "" && !commitSHA.MatchString(*commitFlag) {
		say(stderr, "--commit is a commit of 40 lowercase hex characters, not %q", *commitFlag)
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
	var listed []listedOutcome
	if fromOutcomes {
		listed, err = loadOutcomes(*outcomesFlag)
	} else {
		ran, err = loadReports(reports)
	}
	if err != nil {
		say(stderr, "%s", err)
		return 2
	}

	if *checkRun != "" {
		content, workflow, ok := readWorkflow(stderr, *workflowFlag)
		if !ok {
			return 2
		}
		jobs := checkrunjob.ReadJobs(content)
		if *callerFlag != "" {
			callerContent, _, ok := readWorkflow(stderr, *callerFlag)
			if !ok {
				return 2
			}
			*job, err = checkrunjob.JobOfCalled(*checkRun, checkrunjob.ReadCaller(callerContent), jobs)
		} else {
			*job, err = checkrunjob.JobOf(*checkRun, jobs)
		}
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
	written, failed, token := 0, 0, os.Getenv(resultsToken)
	for _, p := range planned {
		l := checkLine{Check: p.Check, Test: p.Test, Outcome: p.Outcome, Why: p.Why}
		if specreport.Recorded(p.Outcome) {
			code, id, why, stored := calls.record(p)
			l.Exit, l.ResultID = &code, id
			if why != "" {
				l.Why = why
			}
			if stored {
				written++
			} else {
				failed++
			}
		}
		l.Why = withoutToken(l.Why, token)
		if err := writeLine(stdout, l); err != nil {
			say(stderr, "%s: the line cannot be written: %s; no later check gets a call; %d results written, %d calls failed", p.Check, err, written, failed)
			return 1
		}
	}
	say(stderr, "%d checks of %s at %s name job %s; %d results written, %d calls failed", named, dir, commit, *job, written, failed)
	if failed > 0 {
		return 1
	}
	return 0
}

// say writes one line through runnerlog.Say with the command's prefix.
func say(w io.Writer, format string, args ...any) {
	runnerlog.Say(w, prefix, format, args...)
}

// parse reads flags and reports 0 for -h, or 2 for an unknown flag or positional
// argument, with the reason and usage. runnerlog.Say escapes the flag parser's
// error before printing it.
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

// requireFlags refuses the first empty flag, preserving the caller's order.
func requireFlags(stderr io.Writer, namesAndValues ...string) bool {
	for index := 0; index < len(namesAndValues); index += 2 {
		if namesAndValues[index+1] == "" {
			say(stderr, "--%s is required", namesAndValues[index])
			fmt.Fprintln(stderr, usage)
			return false
		}
	}
	return true
}

// readWorkflow is the content of the workflow file named by flag, and its absolute path, or false
// after the line that says it cannot be read.
func readWorkflow(stderr io.Writer, flag string) ([]byte, string, bool) {
	path, err := filepath.Abs(flag)
	if err != nil {
		say(stderr, "%s: cannot be read: %s", flag, err)
		return nil, "", false
	}
	content, err := os.ReadFile(path)
	if err != nil {
		say(stderr, "%s: cannot be read: %s", path, err)
		return nil, "", false
	}
	return content, path, true
}

// oneJob reports whether the flags name the job one way: --job, or --check-run-name with
// --workflow, and --caller-workflow only beside them. Where they do not, it writes the line that
// says why and the usage, as requireFlags does for a required flag left out; a run that names neither
// way reads as one with no --job.
func oneJob(stderr io.Writer, job, checkRun, workflow, callerWorkflow string) bool {
	switch {
	case job != "" && (checkRun != "" || workflow != "" || callerWorkflow != ""):
		say(stderr, "takes --job, or --check-run-name with --workflow, and not both")
	case job == "" && checkRun == "" && workflow == "" && callerWorkflow == "":
		say(stderr, "--job is required")
	case checkRun == "" && workflow != "":
		say(stderr, "--check-run-name is required with --workflow")
	case checkRun == "" && callerWorkflow != "":
		say(stderr, "--check-run-name is required with --caller-workflow")
	case checkRun != "" && workflow == "":
		say(stderr, "--workflow is required with --check-run-name")
	default:
		return true
	}
	fmt.Fprintln(stderr, usage)
	return false
}

// oneSource reports whether the flags give the job's outcomes one way: --report, once or more, or
// --outcomes-file. Where they do not, it writes the line that says why and the usage, as oneJob
// does; a run that gives neither reads as one with no --report.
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
// empty variable gives no --report.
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
	if !commitSHA.MatchString(commit) {
		return "", fmt.Errorf("git rev-parse HEAD printed %q, not a commit of 40 lowercase hex characters", commit)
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

// loadReports is the outcomes of the go test -json files at paths, each read on its own by
// loadReport, joined in the order of paths. A test that ran in two of the files is two entries,
// which specreport.PlanReports reads as two runs of one test, as it reads two in one file.
func loadReports(paths []string) ([]specgraph.TestOutcome, error) {
	var ran []specgraph.TestOutcome
	for _, path := range paths {
		outcomes, err := loadReport(path)
		if err != nil {
			return nil, err
		}
		ran = append(ran, outcomes...)
	}
	return ran, nil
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
// neither of (oidcRequestVars in packages/envoy/cmd/cipher). The reporter drops them, so the
// dispatch command gets neither whatever runs the reporter. The command writes with DISPATCH_URL
// and DISPATCH_RESULTS_TOKEN, the token the action asked GitHub for, and reads neither of these
// (packages/envoy-client/src/dispatch-config.ts), and without them it cannot ask GitHub for
// another token.
var oidcRequest = []string{"ACTIONS_ID_TOKEN_REQUEST_URL", "ACTIONS_ID_TOKEN_REQUEST_TOKEN"}

// callEnv is environ, the reporter's environment, without the variables oidcRequest names.
func callEnv(environ []string) []string {
	return slices.DeleteFunc(slices.Clone(environ), func(variable string) bool {
		name, _, _ := strings.Cut(variable, "=")
		return slices.Contains(oidcRequest, name)
	})
}

// caller runs the dispatch command cli once for each check, for project at commit, with env as its
// environment, ending a call that runs past bound, or past deadline where that comes first (a
// Bazel mode's --deadline; zero is none), and waiting at most waitDelay for its output to close
// after that or after the command exits.
type caller struct {
	cli             []string
	project, commit string
	env             []string
	bound           time.Duration
	waitDelay       time.Duration
	deadline        time.Time
}

func (c caller) record(p specreport.Planned) (code int, id, why string, stored bool) {
	reply := c.invoke([]string{"--check", p.Check, "--verdict", p.Outcome, "--commit", c.commit, "--observed-file", "-"}, p.Observed)
	return reply.code, reply.id, reply.why, reply.stored
}

type callReply struct {
	code            int
	id, why         string
	stored, skipped bool
}

// invoke is the bounded credential-preserving subprocess for every result mode.
// It distinguishes an explicit missing-route skip from storage.
// It returns the process status, stored report/result id, diagnostic and outcome.
// A refused call stored nothing, and its words are what it wrote on both streams, its
// warnings on standard error first (printed): Dispatch's refusal on standard output, and the
// airlock proxy's as the said of its airlock_refused line (airlockRefusal; `airlockRefused` in
// packages/envoy-client/src/dispatch-commands/job-result.ts). A write whose outcome is unknown,
// {"write_outcome_unknown":"<code>"}, is a failed call that names the code, whatever the exit
// status: it may be stored, and a second run of the step is safe, since Dispatch keeps each
// result. A call that the airlock refused with grantNotLive, the code of its airlock_refused
// line, says so first (grantEnded), and so does a write whose outcome grantNotLive left unknown
// (grantEndedWhileOut); a write whose outcome a refused tunnel left unknown names both statuses
// of that refusal (tunnelRefusedWhileOut). A call that runs past c.bound, or past c.deadline
// where that comes first, is ended with exit -1, its why naming which of the two ended it, and
// it is a failed call whose outcome is unknown, since the write may have gone out. Of a call
// that stored its result it reads only the stored row's id, and it never prints the rest. A write
// that landed with its answer lost, {"landed_without_answer":"<code>"} with exit 0, stored the
// result, and its id is unknown.
func (c caller) invoke(given []string, input string) callReply {
	end, total := time.Now().Add(c.bound), false
	if !c.deadline.IsZero() && c.deadline.Before(end) {
		end, total = c.deadline, true
	}
	ctx, cancel := context.WithDeadline(context.Background(), end)
	defer cancel()
	args := append(slices.Clone(c.cli[1:]), "result", "--project", c.project)
	args = append(args, given...)
	cmd := exec.CommandContext(ctx, c.cli[0], args...)
	cmd.Env, cmd.WaitDelay = c.env, c.waitDelay
	cmd.Stdin = strings.NewReader(input)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if err != nil && ctx.Err() != nil {
		why := fmt.Sprintf("the dispatch command did not end within %s, so the step ended it: the write may have gone out, and no answer said whether Dispatch stored it; a second run of the step is safe, since Dispatch keeps each result", c.bound)
		if total {
			why = fmt.Sprintf("the reporter's total deadline, %s (--deadline), passed while the dispatch command ran, so the reporter ended it: the write may have gone out, and no answer said whether Dispatch stored it; a second run of the step is safe, since Dispatch keeps each result", c.deadline.UTC().Format(time.RFC3339))
		}
		if words := printed(stderr.String(), stdout.String()); words != "" {
			why += ". The dispatch command printed: " + words
		}
		return callReply{code: -1, why: why}
	}
	var exitError *exec.ExitError
	if err != nil && !errors.As(err, &exitError) && !errors.Is(err, exec.ErrWaitDelay) {
		return callReply{code: -1, why: err.Error()}
	}
	code := cmd.ProcessState.ExitCode()
	var line struct {
		ID      string          `json:"id"`
		Landed  string          `json:"landed_without_answer"`
		Unknown string          `json:"write_outcome_unknown"`
		Airlock *airlockRefusal `json:"airlock_refused"`
		Skipped string          `json:"skipped_missing_route"`
		Status  int             `json:"status"`
		Code    string          `json:"code"`
	}
	decoded := json.NewDecoder(bytes.NewReader(stdout.Bytes())).Decode(&line) == nil
	// An unknown write outcome takes precedence over both the process status
	// and any apparent acknowledgement: the caller cannot claim storage.
	switch {
	case decoded && line.Unknown != "":
		switch line.Unknown {
		case grantNotLive:
			return callReply{code: code, why: grantEndedWhileOut}
		case tunnelRefused:
			return callReply{code: code, why: tunnelRefusedWhileOut}
		}
		return callReply{code: code, why: fmt.Sprintf("the write went out and no answer said whether Dispatch stored it (%s): a second run of the step is safe, since Dispatch keeps each result", line.Unknown)}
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
		return callReply{code: code, why: words}
	// Only a successful process may acknowledge storage or a compatibility skip.
	case decoded && line.ID != "":
		return callReply{id: line.ID, stored: true}
	case decoded && line.Landed != "":
		return callReply{why: fmt.Sprintf("the result was stored, and its answer was lost on the way back (%s), so its id is unknown", line.Landed), stored: true}
	case decoded && line.Skipped != "":
		return callReply{why: fmt.Sprintf("Dispatch does not yet serve %s (%d %s); no report was written", line.Skipped, line.Status, line.Code), skipped: true}
	}
	return callReply{why: "the dispatch command exited 0 and printed no stored result with an id"}
}

// printed is what the command printed on both streams, its warnings on standard error first.
func printed(stderr, stdout string) string {
	return strings.TrimSpace(strings.TrimSpace(stderr) + "\n" + strings.TrimSpace(stdout))
}

// resultsToken names the variable that holds the job's results credential, its own GitHub Actions
// token or the result grant's placeholder, which the reporter hands to each dispatch command in
// its environment, and with which the command writes.
const resultsToken = "DISPATCH_RESULTS_TOKEN"

// redacted is what a why holds in place of the value of resultsToken: the dispatch command's own
// mark for a token it took out of a text (REDACTED in packages/envoy-client/src/excerpt.ts).
const redacted = "[redacted]"

// withoutToken is why with redacted in place of each copy of token, the value of resultsToken.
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
