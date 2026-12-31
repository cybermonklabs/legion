package main

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/specgraph"
	"github.com/cybermonklabs/legion/packages/envoy/testcheckout"
)

const job = "go-checks"

var probeData = filepath.Join("..", "..", "internal", "dispatch", "specreport", "testdata")

var probeSpec = filepath.Join(probeData, "spec")

const otherSHA = "0123456789abcdef0123456789abcdef01234567"

var oidcEnv = []string{
	envVar("ACTIONS_ID_TOKEN_REQUEST_URL", "https://oidc.example.test/request"),
	envVar("ACTIONS_ID_TOKEN_REQUEST_TOKEN", "a-stand-in-of-the-request-credential"),
}

func envVar(name, value string) string { return name + "=" + value }

const (
	whyNotRun   = "the test did not run at this commit"
	whyNotEnded = "the report gives the test no one end: go test stopped it at its time limit, its process or the job ended inside it, or the report gives it two ends"
	whyBun      = `the reporter reads reports for go and models only; this check's runner is bun`
)

var recordedChecks = []string{"a-read-of-many-claims-ends-in-time", "the-claim-stays-after-a-restart", "the-owner-stays-after-a-restart"}

type probe struct {
	ran    []specgraph.TestOutcome
	report string
}

func newProbe(t *testing.T) probe {
	t.Helper()
	report, err := filepath.Abs(filepath.Join(probeData, "report.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	return probe{ran: readReport(t, "report.jsonl"), report: report}
}

func (p probe) args(cli string) []string {
	return []string{"--dir", ".dispatch/spec", "--job", job, "--report", p.report, "--project", "ACME", "--dispatch-cli", cli}
}

func (p probe) output(t *testing.T, pkg, test string) string {
	t.Helper()
	i := slices.IndexFunc(p.ran, func(o specgraph.TestOutcome) bool {
		return o.Package == "example.com/acme/probe/"+pkg && o.Test == test
	})
	if i < 0 {
		t.Fatalf("the report holds no run of %s %s", pkg, test)
	}
	return p.ran[i].Output
}

func (p probe) lines(exits map[string]*int, ids, whys map[string]string) []line {
	all := []line{
		{Check: "a-read-of-many-claims-ends-in-time", Test: "example.com/acme/probe/slow TestTheSlowReadEnds", Outcome: "could_not_run", Why: whyNotEnded},
		{Check: "the-build-reads-the-claim", Test: "example.com/acme/probe/broken TestTheBuildReadsTheClaim", Outcome: "absent", Why: whyNotRun},
		{Check: "the-claim-has-one-name", Test: "example.com/acme/probe/twice TestTheNameRunsTwice", Outcome: "two_tests", Why: "the report holds 2 runs of the test, and a result is the result of one test"},
		{Check: "the-claim-stays-after-a-restart", Test: "example.com/acme/probe/claims TestTheClaimStaysAfterARestart", Outcome: "pass"},
		{Check: "the-daemon-waits-for-the-database", Test: "example.com/acme/probe/claims TestTheWaitIsSkipped", Outcome: "skip", Why: "the test skipped at this commit"},
		{Check: "the-lock-stays-after-a-restart", Test: "example.com/acme/probe/claims TestTheLockStaysAfterARestart", Outcome: "absent", Why: whyNotRun},
		{Check: "the-owner-stays-after-a-restart", Test: "example.com/acme/probe/claims TestTheOwnerStaysAfterARestart", Outcome: "fail"},
		{Check: "the-page-shows-the-claim", Test: "packages/web/src/claims.test.ts", Outcome: "absent", Why: whyBun},
	}
	for i := range all {
		if code, ok := exits[all[i].Check]; ok {
			all[i].Exit, all[i].ResultID = code, ids[all[i].Check]
			if why, ok := whys[all[i].Check]; ok {
				all[i].Why = why
			}
		}
	}
	return all
}

func (p probe) answered(code int, why string) []line {
	exits, whys := map[string]*int{}, map[string]string{}
	for _, check := range recordedChecks {
		exits[check], whys[check] = new(code), why
	}
	return p.lines(exits, nil, whys)
}

func (p probe) stored() []line {
	ids, exits := map[string]string{}, map[string]*int{}
	for _, check := range recordedChecks {
		ids[check], exits[check] = "row-"+check, new(0)
	}
	return p.lines(exits, ids, nil)
}

func (p probe) endsAfterFirst() []line {
	ended := grantEnded + " The dispatch command printed: " + tunnelRefused407Line
	first, later := recordedChecks[0], recordedChecks[1:]
	exits, whys := map[string]*int{first: new(0)}, map[string]string{}
	for _, check := range later {
		exits[check], whys[check] = new(1), ended
	}
	return p.lines(exits, map[string]string{first: "row-" + first}, whys)
}

func (p probe) wantCalls(t *testing.T, commit string) []call {
	t.Helper()
	args := func(check, verdict string) []string {
		return []string{"result", "--project", "ACME", "--check", check, "--verdict", verdict, "--commit", commit, "--observed-file", "-"}
	}
	return []call{
		{args: args("a-read-of-many-claims-ends-in-time", "could_not_run"), stdin: p.output(t, "slow", "TestTheSlowReadEnds")},
		{args: args("the-claim-stays-after-a-restart", "pass"), stdin: p.output(t, "claims", "TestTheClaimStaysAfterARestart")},
		{args: args("the-owner-stays-after-a-restart", "fail"), stdin: p.output(t, "claims", "TestTheOwnerStaysAfterARestart")},
	}
}

func expectCalls(t *testing.T, s stub, want []call) {
	t.Helper()
	if calls := s.calls(t); !slices.EqualFunc(calls, want, equalCall) {
		t.Errorf("the stub got %d calls %+v\nwant %d calls %+v", len(calls), calls, len(want), want)
	}
}

type result struct {
	code           int
	stdout, stderr string
}

func reporter(binary, dir string, env []string, args ...string) *exec.Cmd {
	cmd := exec.Command(binary, args...)
	cmd.Dir = dir
	cmd.Env = slices.DeleteFunc(os.Environ(), func(variable string) bool {
		return strings.HasPrefix(variable, "AGENT_SECRETS_MACHINE_IDENTITY=")
	})
	cmd.Env = slices.Concat(cmd.Env, []string{"GITHUB_SHA=" + otherSHA}, oidcEnv, env)
	return cmd
}

func runReporter(t *testing.T, binary, dir string, env []string, args ...string) result {
	t.Helper()
	cmd := reporter(binary, dir, env, args...)
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	var exitError *exec.ExitError
	if err != nil && !errors.As(err, &exitError) {
		t.Fatal(err)
	}
	return result{code: cmd.ProcessState.ExitCode(), stdout: stdout.String(), stderr: stderr.String()}
}

type line struct {
	Check    string `json:"check"`
	Test     string `json:"test"`
	Outcome  string `json:"outcome"`
	Exit     *int   `json:"exit"`
	ResultID string `json:"result_id"`
	Why      string `json:"why"`
}

func parseLines(t *testing.T, stdout string) []line {
	t.Helper()
	var lines []line
	for _, text := range strings.SplitAfter(stdout, "\n") {
		if text == "" {
			continue
		}
		var l line
		decoder := json.NewDecoder(strings.NewReader(text))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&l); err != nil || !strings.HasSuffix(text, "\n") {
			t.Fatalf("stdout holds a line that is not one JSON line of a check: %q (%v)", text, err)
		}
		lines = append(lines, l)
	}
	return lines
}

func expectLines(t *testing.T, stdout string, want []line) {
	t.Helper()
	if got := parseLines(t, stdout); !slices.EqualFunc(got, want, equalLine) {
		t.Errorf("stdout:\n%s\nwant the lines of %s", stdout, describe(want))
	}
}

func equalLine(a, b line) bool {
	return a.Check == b.Check && a.Test == b.Test && a.Outcome == b.Outcome && a.ResultID == b.ResultID && a.Why == b.Why &&
		(a.Exit == nil) == (b.Exit == nil) && (a.Exit == nil || *a.Exit == *b.Exit)
}

func describe(lines []line) string {
	var b strings.Builder
	for _, l := range lines {
		encoded, _ := json.Marshal(l)
		b.Write(encoded)
		b.WriteByte('\n')
	}
	return b.String()
}

func checkout(t *testing.T, spec string) (dir, commit string) {
	t.Helper()
	return checkoutOf(t, spec)
}

func checkoutOf(t *testing.T, spec string, initOptions ...string) (dir, commit string) {
	t.Helper()
	dir = t.TempDir()
	if spec != "" {
		copyFS(t, filepath.Join(dir, ".dispatch", "spec"), spec)
	}
	git(t, dir, append([]string{"init", "-q"}, initOptions...)...)
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-q", "--allow-empty", "-m", "the probe checks")
	return dir, strings.TrimSpace(git(t, dir, "rev-parse", "HEAD"))
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=ACME CI", "-c", "user.email=ci@example.com", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %s: %v", strings.Join(args, " "), err)
	}
	return string(out)
}

func copyOf(t *testing.T, dir string) string {
	t.Helper()
	copied := filepath.Join(t.TempDir(), filepath.Base(dir))
	copyFS(t, copied, dir)
	return copied
}

func copyFS(t *testing.T, to, dir string) {
	t.Helper()
	from, err := testcheckout.Path(dir)
	if err == nil {
		err = os.CopyFS(to, os.DirFS(from))
	}
	if err != nil {
		t.Fatal(err)
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func filesOf(t *testing.T, dir string) map[string][]byte {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{}
	for _, entry := range entries {
		content, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		files[entry.Name()] = content
	}
	return files
}

func readReport(t *testing.T, name string) []specgraph.TestOutcome {
	t.Helper()
	report, err := os.Open(filepath.Join(probeData, name))
	if err != nil {
		t.Fatal(err)
	}
	defer report.Close()
	ran, err := specgraph.ReadGoTestJSON(report)
	if err != nil {
		t.Fatal(err)
	}
	return ran
}
