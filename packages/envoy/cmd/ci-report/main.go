package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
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
	"github.com/sjawhar/envoy/internal/dispatch/specgraph"
	"github.com/sjawhar/envoy/internal/dispatch/specreport"
	"github.com/sjawhar/envoy/internal/runnerlog"
)

const usage = `usage: ci-report --dir <dir> --job <job> --report <file> --project <key> [--dispatch-cli <argv>]`

const help = `

ci-report writes one result to Dispatch, with <argv> result --project, for each check of the
spec files in <dir> whose job is <job> and whose test ran in the go test -json report <file>.
It reads the spec files through git at the commit that git rev-parse HEAD reports.
After an unconfirmed write, read the result before another run.
At one commit, a pass and a failure of one check make its state unknown,
and a later pass does not end the report of the failure (R7).

Exit status:
  0  each call confirmed its result, or no check of the job had a test that ran
  1  a call failed or gave no confirmed result, or a line could not be written on
     standard output. An unconfirmed result includes read-back.
  2  no call was made: an argument it does not take, or a commit, a spec directory, a report
     or a tree of spec files that it cannot read, that is over a bound of the spec set, or
     that the graph logic refuses`

const prefix = "ci-report: "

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

func run(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("ci-report", flag.ContinueOnError)
	dirFlag := flags.String("dir", "", "the directory of spec files")
	job := flags.String("job", "", "the job whose checks to report")
	reportFlag := flags.String("report", "", "the job's go test -json report")
	project := flags.String("project", "", "the key of the Dispatch project the results are for")
	cliFlag := flags.String("dispatch-cli", "dispatch", "the dispatch command, split at white space")
	if code, ok := parse(flags, args, stderr, "dir", "job", "report", "project"); !ok {
		return code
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
	commit, err := headCommit()
	if err != nil {
		say(stderr, "%s", err)
		return 2
	}
	githubSHA, set := os.LookupEnv("GITHUB_SHA")
	if !set {
		githubSHA = "not set"
	}
	say(stderr, "the commit is %s, which git rev-parse HEAD names; GITHUB_SHA is %s", commit, githubSHA)
	tree, ok := readTree(stderr, dir, commit)
	if !ok {
		return 2
	}
	ran, err := loadReport(*reportFlag)
	if err != nil {
		say(stderr, "%s", err)
		return 2
	}

	planned := specreport.PlanReports(tree, *job, ran)
	calls := caller{cli: cli, project: *project, commit: commit, env: callEnv(os.Environ()), bound: callBound, waitDelay: callWaitDelay}
	written, failed, token := 0, 0, os.Getenv(resultsToken)
	for _, p := range planned {
		l := checkLine{Check: p.Check, Test: p.Test, Outcome: p.Outcome, Why: p.Why}
		if specreport.Recorded(p.Outcome) {
			code, id, why, stored := calls.record(context.Background(), p)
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
	say(stderr, "%d checks of %s at %s name job %s; %d results written, %d calls failed", len(planned), dir, commit, *job, written, failed)
	if failed > 0 {
		return 1
	}
	return 0
}

func say(w io.Writer, format string, args ...any) {
	runnerlog.Say(w, prefix, format, args...)
}

func parse(flags *flag.FlagSet, args []string, stderr io.Writer, required ...string) (int, bool) {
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
		missing := slices.IndexFunc(required, func(name string) bool { return flags.Lookup(name).Value.String() == "" })
		if missing < 0 {
			return 0, true
		}
		say(stderr, "--%s is required", required[missing])
	}
	fmt.Fprintln(stderr, usage)
	return 2, false
}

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

func readTree(stderr io.Writer, dir, commit string) (specgraph.Tree, bool) {
	set, err := filesAt(dir, commit)
	for _, entry := range set.Rejected {
		say(stderr, "warning: %s: not a spec file (%s); the importer passes over it", entry.Path, entry.Kind)
	}
	var refused *notes.SizeRefusal
	switch {
	case errors.Is(err, notes.ErrNoDirectory):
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

const callBound = contracts.SpecCheckResultBound + 15*time.Second

const callWaitDelay = 5 * time.Second

var oidcRequest = []string{"ACTIONS_ID_TOKEN_REQUEST_URL", "ACTIONS_ID_TOKEN_REQUEST_TOKEN"}

func callEnv(environ []string) []string {
	return slices.DeleteFunc(slices.Clone(environ), func(variable string) bool {
		name, _, _ := strings.Cut(variable, "=")
		return slices.Contains(oidcRequest, name)
	})
}

type caller struct {
	cli             []string
	project, commit string
	env             []string
	bound           time.Duration
	waitDelay       time.Duration
}

func (c caller) record(ctx context.Context, p specreport.Planned) (code int, id, why string, stored bool) {
	ctx, cancel := context.WithTimeout(ctx, c.bound)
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
		why = fmt.Sprintf("the dispatch command did not end within %s. %s", c.bound, c.unconfirmed(p.Check, 0, "", ""))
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
	var line struct {
		ID       string          `json:"id"`
		Landed   string          `json:"landed_without_answer"`
		Unknown  string          `json:"write_outcome_unknown"`
		Detail   json.RawMessage `json:"detail"`
		Status   int             `json:"status"`
		ReadBack string          `json:"read_back"`
		Airlock  *airlockRefusal `json:"airlock_refused"`
	}
	decoded := json.Unmarshal(stdout.Bytes(), &line) == nil
	switch {
	case decoded && (line.Unknown != "" || line.Landed != ""):
		reason := line.Unknown
		if reason == "" {
			reason = line.Landed
		}
		if code == 0 {
			code = 1
		}
		why = c.unconfirmed(p.Check, line.Status, reason, line.ReadBack)
		var detail string
		if json.Unmarshal(line.Detail, &detail) == nil {
			why = printed(detail, why)
		}
		return code, "", why, false
	case code < 0:
		return code, "", c.unconfirmed(p.Check, 0, "", ""), false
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
	}
	return 1, "", c.unconfirmed(p.Check, 0, "", ""), false
}

func (c caller) unconfirmed(check string, status int, code, supplied string) string {
	path := "/api/v1/projects/" + url.PathEscape(c.project) + "/results?commit=" + url.QueryEscape(c.commit) + "&check=" + url.QueryEscape(check)
	const start = `dispatch api --path "`
	command := start + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "$", `\$`, "`", "\\`").Replace(path) + `"`
	if target, ok := strings.CutPrefix(supplied, start); ok {
		target, closed := strings.CutSuffix(target, `"`)
		if closed && matchesResultRead(path, target) {
			command = supplied
		}
	}
	diagnostic := ""
	if status >= 100 && status <= 599 {
		diagnostic = fmt.Sprintf(" HTTP %d.", status)
	}
	if len(code) > 0 && len(code) <= 64 && code[0] >= 'A' && code[0] <= 'Z' && !strings.ContainsFunc(code, func(c rune) bool {
		return c != '_' && (c < 'A' || c > 'Z') && (c < '0' || c > '9')
	}) {
		diagnostic += " " + code + "."
	}
	return "Dispatch may have stored the result." + diagnostic + " Read it before submitting another write using a signed-in credential: " + command
}

func matchesResultRead(path, target string) bool {
	if strings.ContainsAny(target, "\"\\`$#\r\n") {
		return false
	}
	wantPath, wantQuery, _ := strings.Cut(path, "?")
	gotPath, gotQuery, ok := strings.Cut(target, "?")
	if !ok || gotPath != wantPath {
		return false
	}
	want, _ := url.ParseQuery(wantQuery)
	got, err := url.ParseQuery(gotQuery)
	return err == nil && got.Encode() == want.Encode()
}

func printed(stderr, stdout string) string {
	return strings.TrimSpace(strings.TrimSpace(stderr) + "\n" + strings.TrimSpace(stdout))
}

const resultsToken = "DISPATCH_RESULTS_TOKEN"

const redacted = "[redacted]"

func withoutToken(why, token string) string {
	if token == "" {
		return why
	}
	return strings.ReplaceAll(why, token, redacted)
}

type airlockRefusal struct {
	Code string `json:"code"`
	Said string `json:"said"`
}

const grantNotLive = "GRANT_NOT_LIVE"

const grantEnded = grantNotLive + ": the airlock refused the write because the step's result grant is not live: it ended, at most 15 minutes after the step started, or a broker of another results entry than the one that made it took the call; nothing reached Dispatch, and a new attempt of the job trades a new grant."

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

func unseen(r rune) bool {
	return r != '\n' && unicode.In(r, unicode.Cc, unicode.Cf)
}
