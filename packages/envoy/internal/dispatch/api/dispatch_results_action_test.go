// dispatch_results_action_test.go runs .github/actions/dispatch-results, the action a CI job
// reports its results of the checks of .dispatch/spec with (R4 of INFRA-6586's spec), against
// this package's results route and a test Postgres: the check c-r-action of its Verification.
// Each run: step of the action, read from its action.yml, runs under bash as a runner runs a
// composite step, in a checkout of a scratch repository whose .github/workflows/ci-job-envoy-go.yaml
// has the real file's shape: a matrix job named by an expression, and jobs with no matrix whose
// names end in parentheses, `envoy-go (alone)` among the fixture's. Its leg's check run is
// `envoy-go / envoy-go (leg 3)`. A stand-in of GitHub serves the
// runner's token endpoint, which answers tokens oidctest's issuer signs with the claims of the
// run, and the check runs of the API, which Dispatch's own stand-in holds too; Bun's setup and the
// tailnet join, the two `uses:` steps, are recorded and not run, and the workspace's install is
// recorded by a stand-in of bun; spec-check and ci-report are this tree's, and the dispatch
// command is this tree's, run under Bun.
package api

//ci:reads .github/actions/dispatch-results/action.yml resultsActionPath joins ../../../../../.github/actions/dispatch-results/action.yml, which TestTheResultsActionWritesTheChecksOfItsCheckRunsJob reads and whose run: steps it runs
//ci:reads .github/actions/bazel-test/action.yml resultsActionBazelTestPath joins ../../../../../.github/actions/bazel-test/action.yml, whose step Keep each Go test target's test2json events TestTheResultsActionWritesTheChecksOfItsCheckRunsJob runs
//ci:reads packages/envoy/internal/dispatch/specreport/testdata/report.jsonl resultsActionReport, the go test -json report TestTheResultsActionWritesTheChecksOfItsCheckRunsJob gives the action as its input report
//ci:reads packages/envoy-client/bin/dispatch.ts resultsActionFakeBun runs `bun ../../../../envoy-client/bin/dispatch.ts`, this tree's dispatch command, for TestTheResultsActionWritesTheChecksOfItsCheckRunsJob
//ci:reads-set envoy_client_dep packages/envoy-client/bin/dispatch.ts, which TestTheResultsActionWritesTheChecksOfItsCheckRunsJob runs under Bun, imports src/dispatch-cli.ts
//ci:reads .github/workflows/ci.yaml resultsActionWorkflows reads it under ../../../../../.github/workflows, the file whose jobs' secrets TestTheResultsActionWritesTheChecksOfItsCheckRunsJob holds
//ci:reads .github/workflows/ci-job-*.yaml resultsActionWorkflows reads each under ../../../../../.github/workflows, the called files whose steps that call the action TestTheResultsActionWritesTheChecksOfItsCheckRunsJob holds to their secret
//ci:builds packages/envoy ./cmd/spec-check ./cmd/ci-report TestTheResultsActionWritesTheChecksOfItsCheckRunsJob builds both commands, whose binaries the action's steps run

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/testcheckout"
	"github.com/sjawhar/envoy/testexec"
)

// resultsActionPath is the action, from this package's directory.
var resultsActionPath = filepath.Join("..", "..", "..", "..", "..", ".github", "actions", "dispatch-results", "action.yml")

// resultsActionBazelTestPath is the Bazel action, from this package's directory.
var resultsActionBazelTestPath = filepath.Join("..", "..", "..", "..", "..", ".github", "actions", "bazel-test", "action.yml")

// resultsActionWorkflows is the repository's .github/workflows, from this package's directory.
var resultsActionWorkflows = filepath.Join("..", "..", "..", "..", "..", ".github", "workflows")

// resultsActionReport is a real go test -json report (internal/dispatch/specreport's probe):
// example.com/acme/probe/claims' TestTheClaimStaysAfterARestart passed and its
// TestTheOwnerStaysAfterARestart failed, example.com/acme/probe/slow's TestTheQuickReadEnds
// passed, and its TestTheSlowReadEnds ran into go test's time limit, which gives no end.
var resultsActionReport = filepath.Join("..", "specreport", "testdata", "report.jsonl")

// resultsActionWorkflow is the scratch repository's .github/workflows/ci-job-envoy-go.yaml.
// It has the real file's shape: the matrix job envoy-go-legs named by an expression, and four
// jobs with no matrix whose names end in parentheses, envoy-go (alone) among the fixture's.
const resultsActionWorkflow = `name: CI job envoy-go
on:
  workflow_call:
jobs:
  envoy-go-legs:
    name: envoy-go (leg ${{ matrix.leg }})
    runs-on: ubuntu-24.04-arm
    strategy:
      fail-fast: false
      matrix:
        leg: [1, 2, 3, 4, 5]
    steps:
      - run: go test ./...
  envoy-go-alone:
    name: envoy-go (alone)
    runs-on: ubuntu-24.04-arm
    steps:
      - run: go test ./...
  envoy-go-race-impossible:
    name: envoy-go (race-impossible)
    runs-on: ubuntu-24.04-arm
    steps:
      - run: go test ./...
  envoy-go-skips:
    name: envoy-go (skip counter)
    runs-on: ubuntu-24.04-arm
    steps:
      - run: go test ./...
  envoy-go-natslive:
    name: envoy-go (natslive)
    runs-on: ubuntu-24.04-arm
    steps:
      - run: go test ./...
`

// resultsActionCheck is one program check of the scratch repository's spec files, as a spec file
// writes it.
func resultsActionCheck(id, job, selector string) string {
	return fmt.Sprintf(`---
type: check
id: %s
serves: the-probe-tests-hold
subject: code
procedure: program
test:
  runner: go
  selector: %s
  job: %s
claim: The probe test %s passes.
procedure_text:
  - The program runs the probe test one time.
failing_example:
  - A probe test that fails.
`, id, selector, job, id)
}

// The checks of the scratch repository: three of envoy-go / envoy-go, whose tests pass, fail and
// could not run in resultsActionReport, one of envoy-go / envoy-go (alone), one of go-checks, a job
// of ci.yaml's own, and, in the base branch of the pull request's run alone, one more of envoy-go /
// envoy-go.
const (
	legPassCheck     = "leg-claim-stays"
	legFailCheck     = "leg-owner-stays"
	legNoEndCheck    = "leg-slow-read-ends"
	aloneCheck       = "alone-quick-read-ends"
	goChecksCheck    = "go-checks-claim-stays"
	legBaseOnlyCheck = "leg-base-claim-stays"
	legsJob          = "envoy-go / envoy-go"
	aloneJob         = "envoy-go / envoy-go (alone)"
	claimStaysTest   = "example.com/acme/probe/claims TestTheClaimStaysAfterARestart"
)

// resultsActionSpec is .dispatch/spec/probes.yaml of the scratch repository.
var resultsActionSpec = `---
type: requirement
id: the-probe-tests-hold
kind: behavior
text:
  - The probe tests pass on each commit.
` + resultsActionCheck(legPassCheck, legsJob, claimStaysTest) +
	resultsActionCheck(legFailCheck, legsJob, "example.com/acme/probe/claims TestTheOwnerStaysAfterARestart") +
	resultsActionCheck(legNoEndCheck, legsJob, "example.com/acme/probe/slow TestTheSlowReadEnds") +
	resultsActionCheck(aloneCheck, aloneJob, "example.com/acme/probe/slow TestTheQuickReadEnds") +
	resultsActionCheck(goChecksCheck, "go-checks", claimStaysTest)

// resultsActionBaseSpec is .dispatch/spec/base.yaml, which the pull request's base adds and its
// head does not hold: a check of envoy-go / envoy-go whose test passed, which the merge commit the
// run tested holds and the pull request's head, whose spec files Dispatch judges, does not.
var resultsActionBaseSpec = resultsActionCheck(legBaseOnlyCheck, legsJob, claimStaysTest)

// The stand-in credentials of the runner: the bearer of its token endpoint, and the job's
// github.token, which the API takes.
const (
	resultsActionRequestToken = "a-stand-in-of-the-runners-request-bearer"
	resultsActionGitHubToken  = "a-stand-in-of-the-jobs-github-token"
)

// resultsActionCalledPath is the file the job of a leg ran, as its job_workflow_ref names it.
const resultsActionCalledPath = ".github/workflows/ci-job-envoy-go.yaml"

// resultsActionCallerPath is the file a pull request review's run enters through, and
// resultsActionCaller that file as its jobs are named: approval calls ci.yaml, so the check run of
// a leg of ci.yaml's envoy-go is `approval / envoy-go / envoy-go (leg 3)` in that run.
const (
	resultsActionCallerPath = ".github/workflows/large-pr-lanes.yaml"
	resultsActionCaller     = `name: Large PR lanes
on:
  pull_request_review:
    types: [submitted]
jobs:
  lead:
    runs-on: ubuntu-24.04-arm
  approval:
    needs: lead
    uses: ./.github/workflows/ci.yaml
`
)

// resultsActionDefaultBranch is the scratch repository's default branch as the event payload of
// each run names it, and the base of the pull request whose run writes results.
const resultsActionDefaultBranch = "main"

// resultsActionStep is one step of a composite action, as this test reads it.
type resultsActionStep struct {
	ID              string            `yaml:"id"`
	Name            string            `yaml:"name"`
	If              string            `yaml:"if"`
	Uses            string            `yaml:"uses"`
	ContinueOnError bool              `yaml:"continue-on-error"`
	With            map[string]string `yaml:"with"`
	Env             map[string]string `yaml:"env"`
	Run             string            `yaml:"run"`
}

// resultsAction is the part of the action file this test reads.
type resultsAction struct {
	Inputs map[string]struct {
		Default string `yaml:"default"`
	} `yaml:"inputs"`
	Runs struct {
		Using string              `yaml:"using"`
		Steps []resultsActionStep `yaml:"steps"`
	} `yaml:"runs"`
}

// resultsActionJoin is the if: of the steps that run only for a job some check names.
const resultsActionJoin = "steps.plan.outputs.join == 'true'"

// resultsActionTailnet is the tailnet action, at the commit action.yml pins it to.
const resultsActionTailnet = "tailscale/github-action@99a8333667fff04fdd6cffb46dfd409f8329a7bf"

// resultsActionSetupBun is this repository's Bun setup, which the action runs only for a job some
// check names.
const resultsActionSetupBun = "./.github/actions/setup-bun"

// resultsActionRepo is the scratch repository the runs check out, in a directory of its own, and
// its commits: the queue's commit, and the pull request's head, base and merge commit.
type resultsActionRepo struct {
	origin                    string
	queue, head, base, merged string
}

// resultsActionGit runs git with args in dir, under none of this process's git settings, and
// answers what it printed, trimmed.
func resultsActionGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=CI", "-c", "user.email=ci@example.com", "-c", "commit.gpgsign=false", "-c", "init.defaultBranch=main"}, args...)...)
	cmd.Dir = dir
	cmd.Env = append(slices.DeleteFunc(os.Environ(), func(variable string) bool { return strings.HasPrefix(variable, "GIT_") }),
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// newResultsActionRepo makes the scratch repository: the branch queue, one commit of the spec
// files, the workflow file and the caller file, which a merge queue's run tested; the branch head,
// a pull request's head on that commit; the branch base, which adds base.yaml to it; and the
// branch pull, the merge commit of head into base, which a pull request's run checks out.
func newResultsActionRepo(t *testing.T) resultsActionRepo {
	t.Helper()
	origin := t.TempDir()
	resultsActionGit(t, origin, "init", "-q")
	for path, content := range map[string]string{
		".dispatch/spec/probes.yaml": resultsActionSpec,
		resultsActionCalledPath:      resultsActionWorkflow,
		resultsActionCallerPath:      resultsActionCaller,
	} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(origin, path)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(origin, path), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	resultsActionGit(t, origin, "add", "-A")
	resultsActionGit(t, origin, "commit", "-q", "-m", "the probe checks")
	repo := resultsActionRepo{origin: origin, queue: resultsActionGit(t, origin, "rev-parse", "HEAD")}
	resultsActionGit(t, origin, "branch", "queue")
	resultsActionGit(t, origin, "checkout", "-q", "-b", "head")
	if err := os.WriteFile(filepath.Join(origin, "README.md"), []byte("The pull request's change.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	resultsActionGit(t, origin, "add", "-A")
	resultsActionGit(t, origin, "commit", "-q", "-m", "the pull request's head")
	repo.head = resultsActionGit(t, origin, "rev-parse", "HEAD")
	resultsActionGit(t, origin, "checkout", "-q", "-b", "base", "queue")
	if err := os.WriteFile(filepath.Join(origin, ".dispatch", "spec", "base.yaml"), []byte(resultsActionBaseSpec), 0o644); err != nil {
		t.Fatal(err)
	}
	resultsActionGit(t, origin, "add", "-A")
	resultsActionGit(t, origin, "commit", "-q", "-m", "the base adds a check")
	repo.base = resultsActionGit(t, origin, "rev-parse", "HEAD")
	resultsActionGit(t, origin, "checkout", "-q", "-b", "pull")
	resultsActionGit(t, origin, "merge", "-q", "--no-ff", "-m", "the merge commit", "head")
	repo.merged = resultsActionGit(t, origin, "rev-parse", "HEAD")
	return repo
}

// checkout is a new checkout of branch, one commit deep, as actions/checkout makes one.
func (r resultsActionRepo) checkout(t *testing.T, branch string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "checkout")
	resultsActionGit(t, filepath.Dir(dir), "clone", "-q", "--depth=1", "--branch", branch, "file://"+r.origin, dir)
	return dir
}

// resultsActionGitHub is the stand-in of GitHub the action's steps reach: the runner's token
// endpoint, which answers token to the runner's bearer, and the check runs of the API, read from
// Dispatch's own stand-in, to the job's github.token. It keeps the audience of each token asked
// for and the id of each check run read.
type resultsActionGitHub struct {
	mu        sync.Mutex
	audiences []string
	reads     []string
}

func (g *resultsActionGitHub) serve(t *testing.T, rig *actionsResultsRig, token string) string {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /_apis/idtoken", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+resultsActionRequestToken || r.URL.Query().Get("api-version") != "2.0" {
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprint(w, `{"message":"the runner's request is not authorized"}`)
			return
		}
		g.mu.Lock()
		g.audiences = append(g.audiences, r.URL.Query().Get("audience"))
		g.mu.Unlock()
		fmt.Fprintf(w, `{"count":1,"value":%q}`, token)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/check-runs/{id}", func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		g.reads = append(g.reads, r.PathValue("owner")+"/"+r.PathValue("repo")+" "+r.PathValue("id"))
		g.mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer "+resultsActionGitHubToken {
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprint(w, `{"message":"Bad credentials"}`)
			return
		}
		id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
		rig.github.mu.Lock()
		run, ok := rig.github.checkRuns[id]
		rig.github.mu.Unlock()
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
			return
		}
		fmt.Fprintf(w, `{"id":%d,"name":%q,"head_sha":%q,"status":"in_progress"}`, id, run.name, run.headSHA)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { githubtest.Unexpected(t, w, r) })
	return githubtest.Server(t, githubtest.Spec{Handle: mux.ServeHTTP})
}

// resultsActionFakeGo stands in for go on PATH: `go build -o <path> ./packages/envoy/cmd/<name>`
// of spec-check or ci-report copies the binary this test built to <path>, and logs <name> in
// RESULTS_ACTION_GO_LOG; any other go command exits 97.
const resultsActionFakeGo = `#!/bin/sh
if [ $# -eq 4 ] && [ "$1" = build ] && [ "$2" = -o ]; then
  case $4 in
  ./packages/envoy/cmd/spec-check | ./packages/envoy/cmd/ci-report)
    echo "${4##*/}" >> "$RESULTS_ACTION_GO_LOG"
    mkdir -p "$(dirname "$3")" && exec cp "$RESULTS_ACTION_BIN/${4##*/}" "$3" ;;
  esac
fi
echo "fake go: not a go build of spec-check or ci-report: $*" >&2
exit 97
`

// resultsActionFakeBun stands in for bun on PATH: `bun install --frozen-lockfile` logs install in
// RESULTS_ACTION_BUN_LOG and installs nothing, `bun packages/envoy-client/bin/dispatch.ts <args>`
// runs this tree's dispatch command under the real bun, and any other bun command exits 97.
const resultsActionFakeBun = `#!/bin/sh
if [ "$*" = "install --frozen-lockfile" ]; then
  echo install >> "$RESULTS_ACTION_BUN_LOG"
  exit 0
fi
if [ "$1" != packages/envoy-client/bin/dispatch.ts ]; then
  echo "fake bun: not the dispatch command: $*" >&2
  exit 97
fi
shift
exec "$RESULTS_ACTION_BUN" "$RESULTS_ACTION_DISPATCH" "$@"
`

// resultsActionRun is what one run of the action did: each step's exit status, standard output
// and standard error by its id, the outputs of the step plan, the with: of the tailnet step where
// the run reached it, whether it reached Bun's setup, the workspace's installs, the go builds and
// how many tokens it asked GitHub for.
type resultsActionRun struct {
	codes          map[string]int
	stdout, stderr map[string]string
	outputs        map[string]string
	joined         map[string]string
	setUpBun       bool
	installed      []string
	built          []string
	tokens         int
}

// resultsActionTokenNotice starts the one notice the step plan prints of the run its token names.
const resultsActionTokenNotice = "::notice title=The run the job token names::"

// annotations is each line of the steps' standard output that starts with kind, `::notice`,
// `::warning` or `::error`, in the order of the steps, but the notice of the token's run
// (tokenNotices).
func (r resultsActionRun) annotations(kind string) []string {
	var lines []string
	for _, id := range []string{"plan", "report"} {
		for line := range strings.Lines(r.stdout[id]) {
			if strings.HasPrefix(line, kind) && !strings.HasPrefix(line, resultsActionTokenNotice) {
				lines = append(lines, strings.TrimSuffix(line, "\n"))
			}
		}
	}
	return lines
}

// tokenNotices is each line of the step plan's standard output that is the notice of the run its
// token names, with the line of the token's mask before it: the index of each such line in the
// step's output, and of the mask line, -1 where there is none.
func (r resultsActionRun) tokenNotices(token string) (notices []string, at []int, maskAt int) {
	maskAt = -1
	i := 0
	for line := range strings.Lines(r.stdout["plan"]) {
		line = strings.TrimSuffix(line, "\n")
		if line == "::add-mask::"+token {
			maskAt = i
		}
		if notice, ok := strings.CutPrefix(line, resultsActionTokenNotice); ok {
			notices, at = append(notices, notice), append(at, i)
		}
		i++
	}
	return notices, at, maskAt
}

// leadingMasks is each value the step plan masked before it printed any other line: the value of
// each of its first lines that is an `::add-mask::` command, in order.
func (r resultsActionRun) leadingMasks() []string {
	var masked []string
	for line := range strings.Lines(r.stdout["plan"]) {
		value, ok := strings.CutPrefix(strings.TrimSuffix(line, "\n"), "::add-mask::")
		if !ok {
			break
		}
		masked = append(masked, value)
	}
	return masked
}

// configStrings is every string value of the JSON object config, at any depth.
func configStrings(t *testing.T, config string) []string {
	t.Helper()
	var value any
	if err := json.Unmarshal([]byte(config), &value); err != nil {
		t.Fatal(err)
	}
	var values []string
	var walk func(any)
	walk = func(v any) {
		switch v := v.(type) {
		case string:
			values = append(values, v)
		case map[string]any:
			for _, inner := range v {
				walk(inner)
			}
		}
	}
	walk(value)
	return values
}

// resultsActionExpression is one ${{ ... }} of the action file.
var resultsActionExpression = regexp.MustCompile(`\$\{\{\s*([^}]*?)\s*\}\}`)

// TestTheResultsActionWritesTheChecksOfItsCheckRunsJob is c-r-action: the action, run from a job of
// the shape of ci-job-envoy-go.yaml's legs with its settings in the one input config, masks each
// string value of config first, reads its check run's name for its token's check_run_id, maps it
// with spec-check through checkrunjob.JobOf, and writes through Dispatch's real results route one
// result for each check whose job is envoy-go / envoy-go, with the verdict R4 gives, from a go
// test -json report, from the files a pattern matches and from outcomes; a Go test target Bazel
// reused gives its verdict through the events bazel-test keeps outside the execution stream;
// from envoy-go (alone) it writes that job's check and none of envoy-go / envoy-go; on a
// pull_request_review run of large-pr-lanes.yaml, from the leg approval / envoy-go / envoy-go
// (leg 3), it writes each check of
// envoy-go / envoy-go, through checkrunjob.JobOfCalled; a check of another job gets no result;
// with no check of the job, with no file the report names, or on a run R5 does not admit, a pull
// request review's into another base among them, it never reaches Bun's install or the join and
// writes nothing; a config that lacks a field the run needs fails naming the field and no value;
// a write the route refuses is an error annotation that names the check and the answer; each run
// that read its token prints one notice of the run the token names, after the token's mask; and
// the secret DISPATCH_RESULTS reaches each job of ci.yaml that calls the action from ci.yaml's job
// that calls its file, and no other secret but the remote cache's does.
func TestTheResultsActionWritesTheChecksOfItsCheckRunsJob(t *testing.T) {
	t.Parallel()
	text, err := os.ReadFile(resultsActionPath)
	if err != nil {
		t.Fatal(err)
	}
	var action resultsAction
	if err := yaml.Unmarshal(text, &action); err != nil {
		t.Fatal(err)
	}
	steps := action.Runs.Steps
	ids := make([]string, len(steps))
	for i, step := range steps {
		ids[i] = step.ID
	}
	if action.Runs.Using != "composite" || !slices.Equal(ids, []string{"plan", "bun", "install", "tailnet", "report"}) {
		t.Fatalf("the action is not the composite steps plan, bun, install, tailnet and report: %+v", action.Runs)
	}
	// Inputs reach a script as environment variables, never as text of its run:.
	for _, step := range steps {
		if strings.Contains(step.Run, "${{") {
			t.Errorf("step %s's run: holds an expression:\n%s", step.ID, step.Run)
		}
	}
	// Only a job some check names installs Bun and the workspace, for the dispatch command.
	if setup := steps[1]; setup.Uses != resultsActionSetupBun || setup.If != resultsActionJoin {
		t.Fatalf("step bun is %+v, want %s under the if: %s", setup, resultsActionSetupBun, resultsActionJoin)
	}
	if install := steps[2]; install.Uses != "" || strings.TrimSpace(install.Run) != "bun install --frozen-lockfile" || install.If != resultsActionJoin {
		t.Fatalf("step install is %+v, want the run: bun install --frozen-lockfile under the if: %s", install, resultsActionJoin)
	}
	if tailnet := steps[3]; tailnet.Uses != resultsActionTailnet || tailnet.If != resultsActionJoin || tailnet.With["tags"] != "tag:dispatch-results" || !tailnet.ContinueOnError {
		t.Fatalf("step tailnet is %+v, want best-effort %s with tag:dispatch-results, under the if: %s", tailnet, resultsActionTailnet, resultsActionJoin)
	}
	if report := steps[4]; report.Uses != "" || report.If != resultsActionJoin {
		t.Fatalf("step report is %+v, want a run: under the if: %s", report, resultsActionJoin)
	}

	// Each job of ci.yaml that reaches a step of the action in the file it calls passes that file
	// DISPATCH_RESULTS as dispatch_results (R5), which the file declares and the step reads as its
	// config. A job of a file that two jobs of ci.yaml call runs for the one whose input job its
	// `if:` names (ci.md, "Two jobs that call one file"). No job of ci.yaml passes any other
	// secret but the remote cache's, or a secret to a file it reaches no step of the action in.
	t.Run("the secret DISPATCH_RESULTS reaches each step of the action from ci.yaml's jobs", func(t *testing.T) {
		type workflowFile struct {
			On struct {
				WorkflowCall *struct {
					Secrets map[string]struct {
						Required *bool `yaml:"required"`
					} `yaml:"secrets"`
				} `yaml:"workflow_call"`
			} `yaml:"on"`
			Jobs map[string]struct {
				If      string         `yaml:"if"`
				Uses    string         `yaml:"uses"`
				With    map[string]any `yaml:"with"`
				Secrets any            `yaml:"secrets"`
				Steps   []struct {
					Uses string            `yaml:"uses"`
					With map[string]string `yaml:"with"`
				} `yaml:"steps"`
			} `yaml:"jobs"`
		}
		inputJob := regexp.MustCompile(`^inputs\.job == '([^']+)'$`)
		read := func(t *testing.T, name string) workflowFile {
			t.Helper()
			text, err := os.ReadFile(filepath.Join(resultsActionWorkflows, name))
			if err != nil {
				t.Fatal(err)
			}
			var file workflowFile
			if err := yaml.Unmarshal(text, &file); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			return file
		}
		const passed = "${{ secrets.DISPATCH_RESULTS }}"
		// The three secrets of the Bazel remote cache, which a job of ci.yaml passes by name to a
		// called file whose jobs use the cache (.github/ci-notes/ci-caches.md#the-remote-cache), are
		// that rule's; this one holds what a job passes beside them.
		cacheSecrets := map[string]bool{"LEGION_CACHE_BUCKET": true, "LEGION_CACHE_REGION": true, "LEGION_CACHE_WRITER_ROLE": true}
		ci := read(t, "ci.yaml")
		// resultsSecrets is what a job's secrets: holds beside the cache's three: a mapping less
		// those keys, nil where none is left, and any other value (`inherit`) as it is.
		resultsSecrets := func(secrets any) any {
			named, ok := secrets.(map[string]any)
			if !ok {
				return secrets
			}
			rest := map[string]any{}
			for name, value := range named {
				if !cacheSecrets[name] {
					rest[name] = value
				}
			}
			if len(rest) == 0 {
				return nil
			}
			return rest
		}
		reporters := 0
		for id, job := range ci.Jobs {
			called, ok := strings.CutPrefix(job.Uses, "./.github/workflows/")
			if !ok {
				if job.Secrets != nil {
					t.Errorf("ci.yaml's job %s passes the secrets %v, and calls no workflow file", id, job.Secrets)
				}
				continue
			}
			file := read(t, called)
			reports := false
			for _, calledJob := range file.Jobs {
				if only := inputJob.FindStringSubmatch(strings.TrimSpace(calledJob.If)); only != nil && job.With["job"] != only[1] {
					continue
				}
				for _, step := range calledJob.Steps {
					if step.Uses != "./.github/actions/dispatch-results" {
						continue
					}
					reports = true
					if step.With["config"] != "${{ secrets.dispatch_results }}" {
						t.Errorf("%s's step of the action takes the config %q, want ${{ secrets.dispatch_results }}", called, step.With["config"])
					}
				}
			}
			if !reports {
				if rest := resultsSecrets(job.Secrets); rest != nil {
					t.Errorf("ci.yaml's job %s passes the secrets %v to %s, which holds no step of the action", id, rest, called)
				}
				continue
			}
			reporters++
			if want := map[string]any{"dispatch_results": passed}; !reflect.DeepEqual(resultsSecrets(job.Secrets), want) {
				t.Errorf("ci.yaml's job %s passes the secrets %v to %s, which holds a step of the action, want %v beside the cache's", id, job.Secrets, called, want)
			}
			if file.On.WorkflowCall == nil || file.On.WorkflowCall.Secrets["dispatch_results"].Required == nil {
				t.Errorf("%s declares no secret dispatch_results for workflow_call", called)
			}
		}
		if reporters == 0 {
			t.Errorf("no job of ci.yaml calls a file with a step of the action")
		}
	})

	bun, err := exec.LookPath("bun")
	if err != nil {
		t.Fatalf("this test runs the dispatch command under bun, which is not on PATH: %v", err)
	}
	dispatchEntry, err := filepath.Abs(filepath.Join("..", "..", "..", "..", "envoy-client", "bin", "dispatch.ts"))
	if err != nil {
		t.Fatal(err)
	}
	report, err := filepath.Abs(resultsActionReport)
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	build := exec.Command("go", "build", "-o", bin+string(filepath.Separator), "./cmd/spec-check", "./cmd/ci-report")
	build.Dir = testcheckout.In(t, filepath.Join("..", "..", ".."))
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build spec-check and ci-report: %v\n%s", err, out)
	}
	fakes := t.TempDir()
	for name, content := range map[string]string{"go": resultsActionFakeGo, "bun": resultsActionFakeBun} {
		if err := testexec.WriteFile(filepath.Join(fakes, name), []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	repo := newResultsActionRepo(t)

	// runActionInto runs the action's steps as a runner runs them, in checkout, for a run of event
	// whose token carries claims, with inputs. A run: step runs under `bash --noprofile --norc -eo
	// pipefail`, in an environment written here and none of this process's but PATH and TMPDIR,
	// with the runner's variables and the step's env:; GITHUB_BASE_REF, on pull_request alone, is
	// the token's base_ref, as the runner sets it from the same run, and GITHUB_EVENT_PATH a
	// payload that names resultsActionDefaultBranch the repository's default branch and, on a pull
	// request event, pullBase the pull request's base. A step whose if: is resultsActionJoin runs
	// only where plan's output join is true; the steps bun and tailnet are recorded and not run.
	// tailnetOutcomes can make the join fail; continue-on-error decides whether later steps run,
	// as on a runner. Any other failed step ends the run.
	runActionInto := func(t *testing.T, rig *actionsResultsRig, checkout, event, pullBase string, claims []func(map[string]any), inputs map[string]string, withToken bool, tailnetOutcomes ...string) resultsActionRun {
		t.Helper()
		token := rig.actionsToken(t, actionsProbeCalledClaims, claims...)
		minted := rig.actionsClaims(t, actionsProbeCalledClaims, claims...)
		base, _ := minted["base_ref"].(string)
		github := &resultsActionGitHub{}
		githubURL := github.serve(t, rig, token)
		runnerTemp, home := t.TempDir(), t.TempDir()
		goLog, bunLog := filepath.Join(t.TempDir(), "go.log"), filepath.Join(t.TempDir(), "bun.log")
		payload := filepath.Join(t.TempDir(), "event.json")
		eventPayload := map[string]any{"repository": map[string]any{"full_name": actionsRepository, "default_branch": resultsActionDefaultBranch}}
		pullRequestEvent := event == "pull_request" || event == "pull_request_review"
		if pullRequestEvent {
			eventPayload["pull_request"] = map[string]any{"base": map[string]any{"ref": pullBase}}
		}
		encoded, _ := json.Marshal(eventPayload) // a map of maps and strings always encodes
		if err := os.WriteFile(payload, encoded, 0o644); err != nil {
			t.Fatal(err)
		}
		env := []string{
			"PATH=" + fakes + string(os.PathListSeparator) + os.Getenv("PATH"),
			"TMPDIR=" + t.TempDir(), "HOME=" + home, "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
			"GITHUB_ACTIONS=true", "GITHUB_EVENT_NAME=" + event, "GITHUB_REPOSITORY=" + actionsRepository,
			"GITHUB_EVENT_PATH=" + payload,
			"GITHUB_API_URL=" + githubURL, "GITHUB_WORKSPACE=" + checkout, "RUNNER_TEMP=" + runnerTemp,
			"RESULTS_ACTION_BIN=" + bin, "RESULTS_ACTION_GO_LOG=" + goLog, "RESULTS_ACTION_BUN_LOG=" + bunLog,
			"RESULTS_ACTION_BUN=" + bun, "RESULTS_ACTION_DISPATCH=" + dispatchEntry,
		}
		if event == "pull_request" {
			env = append(env, "GITHUB_BASE_REF="+base)
		}
		if withToken {
			env = append(env, "ACTIONS_ID_TOKEN_REQUEST_URL="+githubURL+"/_apis/idtoken?api-version=2.0",
				"ACTIONS_ID_TOKEN_REQUEST_TOKEN="+resultsActionRequestToken)
		}
		run := resultsActionRun{codes: map[string]int{}, stdout: map[string]string{}, stderr: map[string]string{}, outputs: map[string]string{}}
		resolve := func(value string) string {
			return resultsActionExpression.ReplaceAllStringFunc(value, func(match string) string {
				name := resultsActionExpression.FindStringSubmatch(match)[1]
				if input, ok := strings.CutPrefix(name, "inputs."); ok {
					if given, ok := inputs[input]; ok {
						return given
					}
					if declared, ok := action.Inputs[input]; ok {
						return declared.Default
					}
				}
				if output, ok := strings.CutPrefix(name, "steps.plan.outputs."); ok {
					return run.outputs[output]
				}
				if name == "steps.tailnet.outcome" {
					if run.codes["tailnet"] != 0 {
						return "failure"
					}
					return "success"
				}
				if name == "github.token" {
					return resultsActionGitHubToken
				}
				t.Fatalf("the action holds %s, which this test does not resolve", match)
				return ""
			})
		}
		for _, step := range steps {
			if step.If != "" && (step.If != resultsActionJoin || run.outputs["join"] != "true") {
				continue
			}
			if step.Uses == resultsActionSetupBun {
				run.setUpBun = true
				continue
			}
			if step.Uses != "" {
				run.joined = map[string]string{}
				for name, value := range step.With {
					run.joined[name] = resolve(value)
				}
				run.codes[step.ID] = 0
				if len(tailnetOutcomes) != 0 && tailnetOutcomes[0] == "failure" {
					run.codes[step.ID] = 1
					if !step.ContinueOnError {
						break
					}
				}
				continue
			}
			script := filepath.Join(t.TempDir(), step.ID+".sh")
			if err := os.WriteFile(script, []byte(step.Run), 0o644); err != nil {
				t.Fatal(err)
			}
			output := filepath.Join(t.TempDir(), "output")
			if err := os.WriteFile(output, nil, 0o644); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("bash", "--noprofile", "--norc", "-eo", "pipefail", script)
			cmd.Dir = checkout
			cmd.Env = append(slices.Clone(env), "GITHUB_OUTPUT="+output)
			for _, name := range slices.Sorted(maps.Keys(step.Env)) {
				cmd.Env = append(cmd.Env, name+"="+resolve(step.Env[name]))
			}
			var stdout, stderr strings.Builder
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			err := cmd.Run()
			var exitError *exec.ExitError
			if err != nil && !errors.As(err, &exitError) {
				t.Fatal(err)
			}
			run.codes[step.ID], run.stdout[step.ID], run.stderr[step.ID] = cmd.ProcessState.ExitCode(), stdout.String(), stderr.String()
			written, err := os.ReadFile(output)
			if err != nil {
				t.Fatal(err)
			}
			scanner := bufio.NewScanner(strings.NewReader(string(written)))
			for scanner.Scan() {
				name, value, ok := strings.Cut(scanner.Text(), "=")
				if !ok {
					t.Fatalf("step %s wrote %q to GITHUB_OUTPUT, which this test reads as name=value lines alone", step.ID, scanner.Text())
				}
				run.outputs[name] = value
			}
			if run.codes[step.ID] != 0 {
				break
			}
		}
		if log, err := os.ReadFile(goLog); err == nil {
			run.built = strings.Fields(string(log))
		}
		if log, err := os.ReadFile(bunLog); err == nil {
			run.installed = strings.Fields(string(log))
		}
		github.mu.Lock()
		defer github.mu.Unlock()
		run.tokens = len(github.audiences)
		// The token is asked for only by a run Dispatch takes results of, with the audience the
		// config names, and masked before any other line; no line of any step but the mask quotes
		// it. A run Dispatch takes results of, a pull request's only into the default branch, masks
		// each string value of the config first, before any line that could print one.
		for _, audience := range github.audiences {
			if audience != actionsAudience {
				t.Errorf("the action asked GitHub for a token of the audience %q, want %q", audience, actionsAudience)
			}
		}
		masked := run.leadingMasks()
		if slices.Contains([]string{"pull_request", "merge_group", "schedule", "pull_request_review"}, event) && (!pullRequestEvent || pullBase == resultsActionDefaultBranch) && withToken {
			for _, value := range configStrings(t, inputs["config"]) {
				if value != "" && !slices.Contains(masked, value) {
					t.Errorf("step plan does not mask the config's value %q before it prints anything:\n%s", value, run.stdout["plan"])
				}
			}
		}
		if len(github.audiences) > 0 && !slices.Contains(masked, token) {
			t.Errorf("step plan does not mask the token before it prints anything:\n%s", run.stdout["plan"])
		}
		// Each run whose step plan read its token prints, after the token's mask, one notice that
		// names the run the token names by its claims, and never the token.
		notices, at, maskAt := run.tokenNotices(token)
		if maskAt >= 0 {
			want := fmt.Sprintf("event_name=%v ref=%v base_ref=%v sha=%v workflow_ref=%v job_workflow_ref=%v job_workflow_sha=%v check_run_id=%v",
				minted["event_name"], minted["ref"], minted["base_ref"], minted["sha"], minted["workflow_ref"], minted["job_workflow_ref"], minted["job_workflow_sha"], minted["check_run_id"])
			if !slices.Equal(notices, []string{want}) || at[0] < maskAt {
				t.Errorf("step plan printed the notices %q of its token's run at lines %v, the token's mask at line %d; want the one %q after the mask", notices, at, maskAt, want)
			}
		} else if len(notices) != 0 {
			t.Errorf("step plan printed the notices %q of a token's run, and masked no token", notices)
		}
		for id := range run.codes {
			for _, stream := range []string{run.stdout[id], run.stderr[id]} {
				for line := range strings.Lines(stream) {
					if strings.Contains(line, token) && line != "::add-mask::"+token+"\n" {
						t.Errorf("step %s printed the token outside its mask line: %q", id, line)
					}
				}
			}
		}
		for _, read := range github.reads {
			if !strings.HasPrefix(read, actionsRepository+" ") {
				t.Errorf("the action read the check run %q, which is no check run of %s", read, actionsRepository)
			}
		}
		return run
	}
	// runAction is runActionInto of a pull request into the base the token's base_ref names, or
	// into the default branch where it names none, as on pull_request_review.
	runAction := func(t *testing.T, rig *actionsResultsRig, checkout, event string, claims []func(map[string]any), inputs map[string]string, withToken bool, tailnetOutcomes ...string) resultsActionRun {
		t.Helper()
		pullBase, _ := rig.actionsClaims(t, actionsProbeCalledClaims, claims...)["base_ref"].(string)
		if pullBase == "" {
			pullBase = resultsActionDefaultBranch
		}
		return runActionInto(t, rig, checkout, event, pullBase, claims, inputs, withToken, tailnetOutcomes...)
	}

	// The legs' check runs, and a job's that no check names, each of a run of ci.yaml that
	// calls ci-job-envoy-go.yaml, and the leg's of a pull request review's run of
	// large-pr-lanes.yaml that calls ci.yaml; and the inputs every case gives.
	const (
		legCheckRun       = 146600000003
		aloneCheckRun     = 146600000010
		natsliveCheckRun  = 146600000011
		pullLegCheckRun   = 146600000023
		reviewLegCheckRun = 146600000033
	)
	queueRunOf := func(checkRun int64) []func(map[string]any) {
		return []func(map[string]any){eventRun("merge_group", actionsQueueRef, repo.queue, checkRun), workflowRefs(resultsActionCalledPath)}
	}
	// pullRunInto is the claims of the pull request's run of the leg, a pull request into base.
	pullRunInto := func(base string) []func(map[string]any) {
		return []func(map[string]any){eventRun("pull_request", "refs/pull/7706/merge", repo.merged, pullLegCheckRun), workflowRefs(resultsActionCalledPath),
			func(claims map[string]any) { claims["base_ref"] = base }}
	}
	// reviewRun is the claims of the leg of the pull request review's run of large-pr-lanes.yaml,
	// with no base_ref and no head_ref, as GitHub mints them on that event (run 47834167184).
	reviewRun := []func(map[string]any){eventRun("pull_request_review", "refs/pull/7753/merge", repo.merged, reviewLegCheckRun), workflowRefs(resultsActionCalledPath),
		func(claims map[string]any) {
			claims["workflow_ref"] = actionsRepository + "/" + resultsActionCallerPath + "@refs/pull/7753/merge"
			claims["sub"] = "repo:cybermonklabs@351170127/legion@1146927990:pull_request"
		}}
	tailnetPairs := map[string]map[string]string{
		"pull_request":        {"oauth-client-id": "pull-request-client", "audience": "tailnet.example.test/dispatch-results-pr"},
		"merge_group":         {"oauth-client-id": "merge-group-client", "audience": "tailnet.example.test/dispatch-results-queue"},
		"schedule":            {"oauth-client-id": "schedule-client", "audience": "tailnet.example.test/dispatch-results-schedule"},
		"pull_request_review": {"oauth-client-id": "review-client", "audience": "tailnet.example.test/dispatch-results-review"},
	}
	// configOf is the config a job passes from its DISPATCH_RESULTS secret, for project at the
	// Dispatch served, and configInput its text.
	configOf := func(served, project string) map[string]any {
		tailnet := map[string]any{}
		for event, pair := range tailnetPairs {
			tailnet[event] = map[string]any{"client_id": pair["oauth-client-id"], "audience": pair["audience"]}
		}
		return map[string]any{"project": project, "url": served, "audience": actionsAudience, "tailnet": tailnet}
	}
	configInput := func(config map[string]any) string {
		encoded, _ := json.Marshal(config) // a map of maps and strings always encodes
		return string(encoded)
	}
	inputsOf := func(served, project string, given map[string]string) map[string]string {
		inputs := map[string]string{"config": configInput(configOf(served, project))}
		maps.Copy(inputs, given)
		return inputs
	}
	// newRig is a Dispatch of the results route on a test Postgres, served on a port of its own,
	// whose GitHub holds the check runs of these cases, the spec files at each commit, the
	// workflow file and the caller file at each commit a job ran them at, and the merge commit's
	// two parents: the base, a commit of the default branch, as GitHub's compare reads it, and the
	// pull request's head, the head_sha of the pull request's check runs.
	newRig := func(t *testing.T) (*actionsResultsRig, string) {
		t.Helper()
		rig := newActionsResultsRig(t)
		rig.github.mu.Lock()
		defer rig.github.mu.Unlock()
		for id, run := range map[int64]specCheckRunAnswer{
			legCheckRun:       {name: "envoy-go / envoy-go (leg 3)", headSHA: repo.queue},
			aloneCheckRun:     {name: "envoy-go / envoy-go (alone)", headSHA: repo.queue},
			natsliveCheckRun:  {name: "envoy-go / envoy-go (natslive)", headSHA: repo.queue},
			pullLegCheckRun:   {name: "envoy-go / envoy-go (leg 3)", headSHA: repo.head},
			reviewLegCheckRun: {name: "approval / envoy-go / envoy-go (leg 3)", headSHA: repo.head},
		} {
			rig.github.checkRuns[id] = run
		}
		rig.github.files[repo.queue] = map[string]string{"probes.yaml": resultsActionSpec}
		rig.github.files[repo.head] = map[string]string{"probes.yaml": resultsActionSpec}
		rig.github.files[repo.merged] = map[string]string{"probes.yaml": resultsActionSpec, "base.yaml": resultsActionBaseSpec}
		for _, commit := range []string{repo.queue, repo.merged} {
			rig.github.workflows[commit] = map[string]string{resultsActionCalledPath: resultsActionWorkflow, resultsActionCallerPath: resultsActionCaller}
		}
		rig.github.parents[repo.merged] = []string{repo.base, repo.head}
		rig.github.compares[resultsActionDefaultBranch+"..."+repo.base] = "behind"
		served := httptest.NewServer(rig.handler)
		testcleanup.Add(t, served.Close)
		return rig, served.URL
	}
	// storedAt is each result stored at commit, by its check: its verdict, its job and its leg.
	storedAt := func(t *testing.T, rig *actionsResultsRig, commit string) map[string]string {
		t.Helper()
		stored := map[string]string{}
		for _, result := range rig.readAt(t, commit) {
			p := result.Attestation.Predicate
			stored[p.Check] = p.Verdict + " " + p.Job + " " + p.Leg
		}
		return stored
	}
	// wrote fails the test unless the run ended green after Bun's install and the join, with the
	// tailnet pair of event, and Dispatch holds exactly want, every result of the rig, at commit.
	wrote := func(t *testing.T, rig *actionsResultsRig, run resultsActionRun, event, commit string, want map[string]string) {
		t.Helper()
		if run.codes["plan"] != 0 || run.codes["report"] != 0 {
			t.Fatalf("plan exited %d and report %d, want 0 and 0\nplan:\n%s%s\nreport:\n%s%s", run.codes["plan"], run.codes["report"],
				run.stdout["plan"], run.stderr["plan"], run.stdout["report"], run.stderr["report"])
		}
		if !run.setUpBun || !slices.Equal(run.installed, []string{"install"}) {
			t.Errorf("the run set up Bun %v and installed the workspace %q times, want Bun set up and one install", run.setUpBun, run.installed)
		}
		wantJoin := maps.Clone(tailnetPairs[event])
		wantJoin["tags"], wantJoin["use-cache"] = "tag:dispatch-results", "false"
		if !maps.Equal(run.joined, wantJoin) {
			t.Errorf("the tailnet step got %v, want %v", run.joined, wantJoin)
		}
		if got := storedAt(t, rig, commit); !maps.Equal(got, want) {
			t.Errorf("Dispatch holds at %s\n%v\nwant\n%v", commit, got, want)
		}
		rig.holds(t, len(want))
		if errs := run.annotations("::error"); len(errs) != 0 {
			t.Errorf("the run printed the errors %q", errs)
		}
	}
	// stopped fails the test unless the run ended green in step plan with one annotation, of kind
	// `::notice` or `::warning` and with text, never reached Bun's install, the join or the step
	// report, and Dispatch holds nothing.
	stopped := func(t *testing.T, rig *actionsResultsRig, run resultsActionRun, kind, text string) {
		t.Helper()
		if run.codes["plan"] != 0 || run.outputs["join"] != "" || run.joined != nil {
			t.Fatalf("plan exited %d with the outputs %v, and the join got %v; want 0, no join and no output\n%s%s", run.codes["plan"], run.outputs, run.joined, run.stdout["plan"], run.stderr["plan"])
		}
		if run.setUpBun || len(run.installed) != 0 {
			t.Errorf("the run set up Bun %v and installed the workspace %q times, want neither", run.setUpBun, run.installed)
		}
		if _, ran := run.codes["report"]; ran {
			t.Errorf("step report ran:\n%s%s", run.stdout["report"], run.stderr["report"])
		}
		got := slices.Concat(run.annotations("::notice"), run.annotations("::warning"), run.annotations("::error"))
		if want := kind + " title=No Dispatch results::" + text; !slices.Equal(got, []string{want}) {
			t.Errorf("the annotations are %q, want the one %q", got, want)
		}
		rig.holds(t, 0)
	}
	wroteNothing := func(t *testing.T, rig *actionsResultsRig, run resultsActionRun, notice string) {
		t.Helper()
		stopped(t, rig, run, "::notice", notice)
	}
	legs := func(leg string) map[string]string {
		return map[string]string{
			legPassCheck:  "pass " + legsJob + " " + leg,
			legFailCheck:  "fail " + legsJob + " " + leg,
			legNoEndCheck: "could_not_run " + legsJob + " " + leg,
		}
	}

	t.Run("a report from the leg envoy-go / envoy-go (leg 3) writes each check of envoy-go / envoy-go with its test's verdict", func(t *testing.T) {
		rig, served := newRig(t)
		run := runAction(t, rig, repo.checkout(t, "queue"), "merge_group", queueRunOf(legCheckRun), inputsOf(served, actionsProject, map[string]string{"report": report}), true)
		wrote(t, rig, run, "merge_group", repo.queue, legs("leg 3"))
		if !slices.Equal(run.built, []string{"spec-check", "ci-report"}) {
			t.Errorf("the run built %q, want spec-check, then ci-report", run.built)
		}
	})

	t.Run("a failed Tailscale join still posts each result to the configured url and prints a notice", func(t *testing.T) {
		rig, served := newRig(t)
		run := runAction(t, rig, repo.checkout(t, "queue"), "merge_group", queueRunOf(legCheckRun), inputsOf(served, actionsProject, map[string]string{"report": report}), true, "failure")
		if run.codes["tailnet"] != 1 {
			t.Fatalf("tailnet exited %d, want the failed join", run.codes["tailnet"])
		}
		wrote(t, rig, run, "merge_group", repo.queue, legs("leg 3"))
		want := "::notice title=Dispatch tailnet join failed::The Tailscale join failed; still reporting results to the configured url"
		if notices := run.annotations("::notice"); !slices.Equal(notices, []string{want}) {
			t.Errorf("the notices are %q, want the one %q", notices, want)
		}
		if run.tokens != 2 {
			t.Errorf("the action asked for %d tokens, want the plan's and the reporter's", run.tokens)
		}
	})

	t.Run("a failed write masks both the raw url and the normalized url its error prints", func(t *testing.T) {
		rig, _ := newRig(t)
		normalized := "http://" + testport.Refused(t)
		raw := normalized + "///"
		run := runAction(t, rig, repo.checkout(t, "queue"), "merge_group", queueRunOf(legCheckRun),
			inputsOf(raw, actionsProject, map[string]string{"outcomes": legPassCheck + "=success"}), true)
		if code, ran := run.codes["report"]; !ran || code != 1 {
			t.Fatalf("report ran=%t exit=%d, want a failed write\n%s%s", ran, code, run.stdout["report"], run.stderr["report"])
		}
		errors := run.annotations("::error")
		if len(errors) != 1 || !strings.Contains(errors[0], normalized) {
			t.Fatalf("the failed write did not print its normalized URL in one error annotation: %q", errors)
		}
		masks := run.leadingMasks()
		for _, value := range []string{raw, normalized} {
			if !slices.Contains(masks, value) {
				t.Errorf("the action did not mask the URL variant %q before the failed write", value)
			}
		}
		rig.holds(t, 0)
	})

	// R4: success gives pass, failure fail, and any other outcome could_not_run; a listed check of
	// another job, envoy-go (alone)'s, gets no result.
	t.Run("outcomes from the same leg write each listed check of envoy-go / envoy-go with the verdict its outcome gives", func(t *testing.T) {
		rig, served := newRig(t)
		outcomes := legPassCheck + "=success\n" + legFailCheck + "=failure\n" + legNoEndCheck + "=cancelled\n" + aloneCheck + "=success\n"
		run := runAction(t, rig, repo.checkout(t, "queue"), "merge_group", queueRunOf(legCheckRun), inputsOf(served, actionsProject, map[string]string{"outcomes": outcomes}), true)
		wrote(t, rig, run, "merge_group", repo.queue, legs("leg 3"))
	})

	// A job's name that ends in parentheses of its own is no leg: its check run is its job, and a
	// function that read the parentheses as a leg would write the checks of envoy-go / envoy-go.
	t.Run("the job envoy-go (alone) writes its own check and none of envoy-go / envoy-go", func(t *testing.T) {
		rig, served := newRig(t)
		run := runAction(t, rig, repo.checkout(t, "queue"), "merge_group", queueRunOf(aloneCheckRun), inputsOf(served, actionsProject, map[string]string{"report": report}), true)
		wrote(t, rig, run, "merge_group", repo.queue, map[string]string{aloneCheck: "pass " + aloneJob + " "})
	})

	// A pull request's run checks out the merge commit, one commit deep, and its check run names
	// the pull request's head: the action fetches the head, plans from its spec files, which lack
	// the check its base added, and writes at it.
	t.Run("a pull request's leg writes at its check run's head_sha, from the spec files there", func(t *testing.T) {
		rig, served := newRig(t)
		checkout := repo.checkout(t, "pull")
		run := runAction(t, rig, checkout, "pull_request", pullRunInto(resultsActionDefaultBranch), inputsOf(served, actionsProject, map[string]string{"report": report}), true)
		wrote(t, rig, run, "pull_request", repo.head, legs("leg 3"))
		if read := rig.readAt(t, repo.merged); len(read) != 0 {
			t.Errorf("Dispatch holds %d results at the merge commit, want none", len(read))
		}
	})

	// R5 takes a pull request's run only where its base is the default branch: a run of a pull
	// request into another branch tests its head merged into code the default branch does not
	// hold, so the action stops before it asks GitHub for a token or reads config.
	t.Run("a pull request into another branch asks GitHub for nothing, writes nothing and never reaches the join", func(t *testing.T) {
		rig, served := newRig(t)
		run := runAction(t, rig, repo.checkout(t, "pull"), "pull_request", pullRunInto("feature"), inputsOf(served, actionsProject, map[string]string{"report": report}), true)
		wroteNothing(t, rig, run, "this pull request's base is feature, and Dispatch takes the results of a pull request into "+resultsActionDefaultBranch+", the repository's default branch, alone, so nothing is written")
		if len(run.built) != 0 || run.tokens != 0 {
			t.Errorf("the run built %q and asked for %d tokens, want neither", run.built, run.tokens)
		}
	})

	// A pull request review's run of large-pr-lanes.yaml runs ci.yaml's slow jobs under
	// approval: its leg's check run is `approval / envoy-go / envoy-go (leg 3)`, and the action
	// reads large-pr-lanes.yaml at the token's workflow_sha as spec-check's and ci-report's
	// --caller-workflow, so the leg maps to envoy-go / envoy-go, picks the tailnet entry of its
	// event, and writes at its check run's head_sha; the route takes its token, which names no
	// base_ref, by its merge commit's first parent, a commit of the default branch.
	t.Run("a pull request review's leg approval / envoy-go / envoy-go (leg 3) writes each check of envoy-go / envoy-go", func(t *testing.T) {
		rig, served := newRig(t)
		run := runAction(t, rig, repo.checkout(t, "pull"), "pull_request_review", reviewRun, inputsOf(served, actionsProject, map[string]string{"report": report}), true)
		wrote(t, rig, run, "pull_request_review", repo.head, legs("leg 3"))
		if read := rig.readAt(t, repo.merged); len(read) != 0 {
			t.Errorf("Dispatch holds %d results at the merge commit, want none", len(read))
		}
	})

	// The payload names the base of a pull request review's pull request, where GitHub sets no
	// GITHUB_BASE_REF: a review of a pull request into another branch stops as a pull request's
	// run into it does.
	t.Run("a pull request review into another branch asks GitHub for nothing, writes nothing and never reaches the join", func(t *testing.T) {
		rig, served := newRig(t)
		run := runActionInto(t, rig, repo.checkout(t, "pull"), "pull_request_review", "feature", reviewRun, inputsOf(served, actionsProject, map[string]string{"report": report}), true)
		wroteNothing(t, rig, run, "this pull request's base is feature, and Dispatch takes the results of a pull request into "+resultsActionDefaultBranch+", the repository's default branch, alone, so nothing is written")
		if len(run.built) != 0 || run.tokens != 0 {
			t.Errorf("the run built %q and asked for %d tokens, want neither", run.built, run.tokens)
		}
	})

	t.Run("a job no check names writes nothing and never reaches the join", func(t *testing.T) {
		rig, served := newRig(t)
		run := runAction(t, rig, repo.checkout(t, "queue"), "merge_group", queueRunOf(natsliveCheckRun), inputsOf(served, actionsProject, map[string]string{"report": report}), true)
		wroteNothing(t, rig, run, "no check of .dispatch/spec at "+repo.queue+" names the job of the check run envoy-go / envoy-go (natslive), so nothing is written")
		if !slices.Equal(run.built, []string{"spec-check"}) {
			t.Errorf("the run built %q, want spec-check alone", run.built)
		}
	})

	t.Run("a push run asks GitHub for nothing, writes nothing and never reaches the join", func(t *testing.T) {
		rig, served := newRig(t)
		run := runAction(t, rig, repo.checkout(t, "queue"), "push", queueRunOf(legCheckRun), inputsOf(served, actionsProject, map[string]string{"report": report}), true)
		wroteNothing(t, rig, run, "this run's event is push, and Dispatch takes the results of a pull_request, merge_group, schedule or pull_request_review run alone, so nothing is written")
		if len(run.built) != 0 {
			t.Errorf("the run built %q, want nothing", run.built)
		}
	})

	t.Run("a job the runner gives no token, as a fork's pull request, writes nothing and never reaches the join", func(t *testing.T) {
		rig, served := newRig(t)
		claims := pullRunInto(resultsActionDefaultBranch)
		run := runAction(t, rig, repo.checkout(t, "pull"), "pull_request", claims, inputsOf(served, actionsProject, map[string]string{"report": report}), false)
		wroteNothing(t, rig, run, "the runner gives this job no GitHub OIDC token (a fork's pull request, or a job without id-token: write), so nothing is written")
	})

	// A Go test job writes several go test -json files, and the step gives report a pattern of
	// them: each file it matches is a report of its own, so the probe's report cut in two files
	// writes what the whole report writes.
	t.Run("each file a report pattern matches is a report of the job", func(t *testing.T) {
		rig, served := newRig(t)
		whole, err := os.ReadFile(report)
		if err != nil {
			t.Fatal(err)
		}
		var claims, rest strings.Builder
		for event := range strings.Lines(string(whole)) {
			var e struct{ Package string }
			if err := json.Unmarshal([]byte(event), &e); err != nil {
				t.Fatalf("the probe's report holds a line that is no event: %q (%v)", event, err)
			}
			if e.Package == "example.com/acme/probe/claims" {
				claims.WriteString(event)
			} else {
				rest.WriteString(event)
			}
		}
		events := filepath.Join(t.TempDir(), "go-test-events")
		if err := os.MkdirAll(filepath.Join(events, "cpu"), 0o755); err != nil {
			t.Fatal(err)
		}
		for name, content := range map[string]string{"claims.jsonl": claims.String(), "rest.jsonl": rest.String(), "cpu/samples.jsonl": "not a go test report\n"} {
			if err := os.WriteFile(filepath.Join(events, name), []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		run := runAction(t, rig, repo.checkout(t, "queue"), "merge_group", queueRunOf(legCheckRun), inputsOf(served, actionsProject, map[string]string{"report": filepath.Join(events, "*.jsonl")}), true)
		wrote(t, rig, run, "merge_group", repo.queue, legs("leg 3"))
	})

	// GitHub runs a step of a composite action only where its if: holds, and inputs.<name> of an
	// input the action does not declare reads null there, so a term that wants it to equal a
	// string never holds: a leg that ran its Go tests then keeps no events, and its results step
	// writes nothing. A test leg of a caller gives job, workflow, unit and leg, and each other
	// input its default; the subtest below runs the step's run: alone, so this reads its if:.
	t.Run("the step that keeps each Go test target's events runs on a test leg", func(t *testing.T) {
		text, err := os.ReadFile(resultsActionBazelTestPath)
		if err != nil {
			t.Fatal(err)
		}
		var bazelAction resultsAction
		if err := yaml.Unmarshal(text, &bazelAction); err != nil {
			t.Fatal(err)
		}
		const keepName = "Keep each Go test target's test2json events"
		var keep *resultsActionStep
		for i := range bazelAction.Runs.Steps {
			if bazelAction.Runs.Steps[i].Name == keepName {
				keep = &bazelAction.Runs.Steps[i]
			}
		}
		if keep == nil {
			t.Fatalf("%s holds no step %q", resultsActionBazelTestPath, keepName)
		}
		given := map[string]string{"job": "envoy-go", "workflow": ".github/workflows/ci-job-envoy-go.yaml", "unit": "legs", "leg": "3"}
		term := regexp.MustCompile(`^inputs\.([A-Za-z0-9_-]+) (==|!=) '([^']*)'$`)
		for part := range strings.SplitSeq(keep.If, "&&") {
			part = strings.TrimSpace(part)
			if part == "always()" {
				continue
			}
			m := term.FindStringSubmatch(part)
			if m == nil {
				t.Fatalf("the step %q runs if: %s, whose term %q this test does not read", keepName, keep.If, part)
			}
			declared, ok := bazelAction.Inputs[m[1]]
			if !ok {
				// null differs from every string.
				if m[2] == "==" {
					t.Errorf("the step %q runs if: %s, and on a test leg its term %q never holds: %s declares no input %s, so inputs.%s reads null", keepName, keep.If, part, resultsActionBazelTestPath, m[1], m[1])
				}
				continue
			}
			value, isGiven := given[m[1]]
			if !isGiven {
				value = declared.Default
			}
			if (value == m[3]) != (m[2] == "==") {
				t.Errorf("the step %q runs if: %s, and on a test leg its term %q is false: inputs.%s reads %q", keepName, keep.If, part, m[1], value)
			}
		}
	})

	// A result Bazel reused from cache counts as a run of its test at the commit, and no work of
	// this invocation: the results step reads it, but the execution stream does not hold it. The
	// executed timeout is the control; a reused result whose log is not on disk only warns.
	t.Run("a Go test target Bazel reused reports its verdict outside the execution stream", func(t *testing.T) {
		text, err := os.ReadFile(resultsActionBazelTestPath)
		if err != nil {
			t.Fatal(err)
		}
		var bazelAction resultsAction
		if err := yaml.Unmarshal(text, &bazelAction); err != nil {
			t.Fatal(err)
		}
		const keepName = "Keep each Go test target's test2json events"
		var keep resultsActionStep
		for _, step := range bazelAction.Runs.Steps {
			if step.Name == keepName {
				keep = step
			}
		}
		if keep.Run == "" {
			t.Fatalf("%s holds no run: of the step %q", resultsActionBazelTestPath, keepName)
		}

		whole, err := os.ReadFile(resultsActionReport)
		if err != nil {
			t.Fatal(err)
		}
		var slow strings.Builder
		for event := range strings.Lines(string(whole)) {
			var e struct{ Package, Output string }
			if err := json.Unmarshal([]byte(event), &e); err != nil {
				t.Fatalf("the probe's report holds a line that is no event: %q (%v)", event, err)
			}
			if e.Package == "example.com/acme/probe/slow" {
				slow.WriteString(e.Output)
			}
		}
		runnerTemp, workspace := t.TempDir(), t.TempDir()
		const job, unit, leg = "envoy-go", "legs", "3"
		out := filepath.Join(runnerTemp, "bazel-test", job+"-"+unit+"-"+leg)
		events, reused := filepath.Join(runnerTemp, "go-test-events"), filepath.Join(runnerTemp, "go-test-reused")
		evidence := filepath.Join(events, "bazel", filepath.Base(out))
		slowLog, claimsLog, remoteLog := filepath.Join(t.TempDir(), "test.log"), filepath.Join(t.TempDir(), "test.log"), filepath.Join(t.TempDir(), "test.log")
		for path, content := range map[string]string{
			filepath.Join(workspace, "probe", "go.mod"): "module example.com/acme/probe\n",
			slowLog:   slow.String(),
			claimsLog: "=== RUN   TestTheClaimStaysAfterARestart\n--- PASS: TestTheClaimStaysAfterARestart (0.00s)\nPASS\n",
		} {
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		for _, dir := range []string{out, evidence} {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		var bep strings.Builder
		encode := json.NewEncoder(&bep)
		for _, result := range []struct {
			label, log, status, millis string
			reuse                      map[string]any
		}{
			{"//probe/slow:slow_test", slowLog, "TIMEOUT", "5029", nil},
			{"//probe/claims:claims_test", claimsLog, "PASSED", "35", map[string]any{"cachedLocally": true}},
			{"//probe/remote:remote_test", remoteLog, "PASSED", "12", map[string]any{"executionInfo": map[string]any{"cachedRemotely": true}}},
		} {
			if err := encode.Encode(map[string]any{
				"id":         map[string]any{"targetConfigured": map[string]any{"label": result.label}},
				"configured": map[string]any{"targetKind": "go_test rule"},
			}); err != nil {
				t.Fatal(err)
			}
			res := map[string]any{"status": result.status, "testAttemptDurationMillis": result.millis,
				"testActionOutput": []map[string]string{{"name": "test.log", "uri": "file://" + result.log}}}
			maps.Copy(res, result.reuse)
			if err := encode.Encode(map[string]any{
				"id":         map[string]any{"testResult": map[string]any{"label": result.label, "run": 1, "attempt": 1}},
				"testResult": res,
			}); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(out, "bep.json"), []byte(bep.String()), 0o644); err != nil {
			t.Fatal(err)
		}
		values := map[string]string{"runner.temp": runnerTemp, "inputs.job": job, "inputs.unit": unit, "inputs.leg": leg}
		cmd := exec.Command("bash", "--noprofile", "--norc", "-eo", "pipefail", "-c", keep.Run)
		cmd.Dir = workspace
		// Use the real go on PATH, not runAction's stand-in, and keep the job's Go cache settings.
		cmd.Env = append(os.Environ(), "RUNNER_TEMP="+runnerTemp, "GITHUB_WORKSPACE="+workspace)
		for _, name := range slices.Sorted(maps.Keys(keep.Env)) {
			value := resultsActionExpression.ReplaceAllStringFunc(keep.Env[name], func(match string) string {
				expression := resultsActionExpression.FindStringSubmatch(match)[1]
				value, ok := values[expression]
				if !ok {
					t.Fatalf("the step %q holds %s, which this test does not resolve", keepName, match)
				}
				return value
			})
			cmd.Env = append(cmd.Env, name+"="+value)
		}
		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("step %q: %v\n%s", keepName, err, output)
		}
		wantWarning := "::warning::bazel-test: reused result //probe/remote:remote_test (1/0/1) has no test.log at " + remoteLog + ", so the results step gets no run of it\n"
		if string(output) != wantWarning {
			t.Errorf("the step printed\n%s\nwant exactly the one warning\n%s", output, wantWarning)
		}
		files := func(dir string) []string {
			t.Helper()
			matches, err := filepath.Glob(filepath.Join(dir, "*.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			names := make([]string, len(matches))
			for i, path := range matches {
				names[i] = filepath.Base(path)
			}
			return names
		}
		const slowFile = "bazel-legs-3-probe-slow-slow_test-1-0-1.jsonl"
		const claimsFile = "bazel-legs-3-probe-claims-claims_test-1-0-1.jsonl"
		executedFiles, reusedFiles := files(events), files(reused)
		if !slices.Equal(executedFiles, []string{slowFile}) {
			t.Errorf("go-test-events holds the files %q, want only %q", executedFiles, slowFile)
		}
		executed, err := os.ReadFile(filepath.Join(evidence, "executed.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		if lines := strings.Count(string(executed), "\n"); lines != 1 {
			t.Errorf("executed.jsonl holds %d lines, want one:\n%s", lines, executed)
		}
		var line struct{ Events string }
		if err := json.Unmarshal(executed, &line); err != nil {
			t.Fatal(err)
		}
		if line.Events != slowFile {
			t.Errorf("executed.jsonl names the file %q, want %q", line.Events, slowFile)
		}
		if !slices.Equal(reusedFiles, []string{claimsFile}) {
			t.Errorf("go-test-reused holds the files %q, want only %q", reusedFiles, claimsFile)
		}
		for _, name := range reusedFiles {
			if slices.Contains(executedFiles, name) {
				t.Errorf("the file %q is in both the execution and reused streams", name)
			}
		}
		rig, served := newRig(t)
		patterns := filepath.Join(events, "*.jsonl") + "\n" + filepath.Join(reused, "*.jsonl")
		run := runAction(t, rig, repo.checkout(t, "queue"), "merge_group", queueRunOf(legCheckRun), inputsOf(served, actionsProject, map[string]string{"report": patterns}), true)
		// legFailCheck's test is in neither report, so it is absent and gets no result.
		wrote(t, rig, run, "merge_group", repo.queue, map[string]string{
			legPassCheck:  "pass " + legsJob + " leg 3",
			legNoEndCheck: "could_not_run " + legsJob + " leg 3",
		})
	})

	// A job that wrote no report has no result to write: the step warns, naming the pattern, and
	// stops before it asks GitHub for the token.
	t.Run("a report pattern that matches no file warns, and writes and joins nothing", func(t *testing.T) {
		rig, served := newRig(t)
		pattern := filepath.Join(t.TempDir(), "go-test-events", "*.jsonl")
		run := runAction(t, rig, repo.checkout(t, "queue"), "merge_group", queueRunOf(legCheckRun), inputsOf(served, actionsProject, map[string]string{"report": pattern}), true)
		stopped(t, rig, run, "::warning", "no file matches the input report ("+pattern+"), so this job wrote no go test report and nothing is written")
		if len(run.built) != 0 || run.tokens != 0 {
			t.Errorf("the run built %q and asked for %d tokens, want neither", run.built, run.tokens)
		}
	})

	// The config's fields the run's event needs are checked by name, after each value is masked:
	// a missing one fails the step with an error that names it and quotes no value of the config,
	// before any request, build, install or join.
	t.Run("a config with no client id of the run's event fails naming the field, and writes and joins nothing", func(t *testing.T) {
		rig, served := newRig(t)
		config := configOf(served, actionsProject)
		delete(config["tailnet"].(map[string]any)["merge_group"].(map[string]any), "client_id")
		inputs := map[string]string{"config": configInput(config), "report": report}
		run := runAction(t, rig, repo.checkout(t, "queue"), "merge_group", queueRunOf(legCheckRun), inputs, true)
		want := "::error title=Dispatch results not written::the input config has no tailnet.merge_group.client_id, or it is empty or no string"
		if run.codes["plan"] != 1 || !slices.Equal(run.annotations("::error"), []string{want}) {
			t.Fatalf("plan exited %d with the errors %q, want 1 and the one %q\n%s%s", run.codes["plan"], run.annotations("::error"), want, run.stdout["plan"], run.stderr["plan"])
		}
		if run.outputs["join"] != "" || run.joined != nil || run.setUpBun || len(run.installed) != 0 || len(run.built) != 0 || run.tokens != 0 {
			t.Errorf("the run has the outputs %v, joined %v, set up Bun %v, installed %q, built %q and asked for %d tokens; want none of them",
				run.outputs, run.joined, run.setUpBun, run.installed, run.built, run.tokens)
		}
		if _, ran := run.codes["report"]; ran {
			t.Errorf("step report ran:\n%s%s", run.stdout["report"], run.stderr["report"])
		}
		for line := range strings.Lines(run.stdout["plan"] + run.stderr["plan"]) {
			if strings.HasPrefix(line, "::add-mask::") {
				continue
			}
			for _, value := range configStrings(t, inputs["config"]) {
				if strings.Contains(line, value) {
					t.Errorf("step plan printed the config's value %q outside its mask: %q", value, line)
				}
			}
		}
		rig.holds(t, 0)
	})

	// Project ACME's default repository is not the run's, so the route refuses each write: every
	// check of the job still gets its write, each refusal is one error annotation with the check
	// and Dispatch's answer, and the step fails after them.
	t.Run("a write the route refuses is an error annotation that names the check and the answer, after every write", func(t *testing.T) {
		rig, served := newRig(t)
		run := runAction(t, rig, repo.checkout(t, "queue"), "merge_group", queueRunOf(legCheckRun), inputsOf(served, specResultsProject, map[string]string{"report": report}), true)
		if run.codes["plan"] != 0 || run.codes["report"] != 1 {
			t.Fatalf("plan exited %d and report %d, want 0 and 1\n%s%s", run.codes["plan"], run.codes["report"], run.stdout["report"], run.stderr["report"])
		}
		answer := "REPOSITORY_NOT_THE_PROJECTS: " + actionsRepository + ", the repository of this token's run, is not the default repository of project " + specResultsProject
		var want []string
		for _, check := range []string{legPassCheck, legFailCheck, legNoEndCheck} {
			want = append(want, "::error title=Dispatch refused a result::check "+check+": "+answer)
		}
		if got := run.annotations("::error"); !slices.Equal(got, want) {
			t.Errorf("the errors are\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
		rig.holds(t, 0)
	})
}
