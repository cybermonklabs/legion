package api

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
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
// It has the real file's shape: the matrix job envoy-go-legs named by an expression, and six
// jobs with no matrix whose names end in parentheses, envoy-go (alone) among the fixture's. Two
// of them are both named envoy-go (twin), so that name maps to no job (checkrunjob.TwoJobsError).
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
  envoy-go-twin:
    name: envoy-go (twin)
    runs-on: ubuntu-24.04-arm
    steps:
      - run: go test ./...
  envoy-go-twin-again:
    name: envoy-go (twin)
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
// could not run in resultsActionReport, one of envoy-go / envoy-go (alone), one of envoy-go /
// envoy-go (twin), whose check run maps to no job, one of go-checks, a job of ci.yaml's own, and,
// in the base branch of the pull request's run alone, one more of envoy-go / envoy-go.
const (
	legPassCheck     = "leg-claim-stays"
	legFailCheck     = "leg-owner-stays"
	legNoEndCheck    = "leg-slow-read-ends"
	aloneCheck       = "alone-quick-read-ends"
	twinCheck        = "twin-claim-stays"
	goChecksCheck    = "go-checks-claim-stays"
	legBaseOnlyCheck = "leg-base-claim-stays"
	legsJob          = "envoy-go / envoy-go"
	aloneJob         = "envoy-go / envoy-go (alone)"
	twinJob          = "envoy-go / envoy-go (twin)"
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
	resultsActionCheck(twinCheck, twinJob, claimStaysTest) +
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

// resultsActionGitHubAudience is the audience GitHub gives a job's token where the request names
// none: the URL of the repository's owner.
const resultsActionGitHubAudience = "https://github.com/cybermonklabs"

// resultsActionNoAudience stands, among the audiences resultsActionGitHub keeps, for a token request
// that names no audience.
const resultsActionNoAudience = "(no audience)"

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
// endpoint, which answers the runner's bearer with the token of the audience the request names,
// or of GitHub's default audience where it names none (resultsActionNoAudience), and the check
// runs of the API, read from Dispatch's own stand-in, to the job's github.token. It keeps the
// audience of each token asked for and the id of each check run read.
type resultsActionGitHub struct {
	mu        sync.Mutex
	audiences []string
	reads     []string
}

// serve serves g with tokens, the token it answers for each audience, by the audience a request
// names or resultsActionNoAudience.
func (g *resultsActionGitHub) serve(t *testing.T, rig *actionsResultsRig, tokens map[string]string) string {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /_apis/idtoken", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+resultsActionRequestToken || r.URL.Query().Get("api-version") != "2.0" {
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprint(w, `{"message":"the runner's request is not authorized"}`)
			return
		}
		audience := resultsActionNoAudience
		if named, ok := r.URL.Query()["audience"]; ok {
			audience = strings.Join(named, ",")
		}
		g.mu.Lock()
		g.audiences = append(g.audiences, audience)
		g.mu.Unlock()
		token, ok := tokens[audience]
		if !ok {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprintf(w, `{"message":%q}`, "this stand-in mints no token of the audience "+audience)
			return
		}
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

// The legs' check runs, a job's that no check names, and a job's whose name two jobs of the
// file can make, each of a run of ci.yaml that calls ci-job-envoy-go.yaml, and the leg's of a
// pull request review's run of large-pr-lanes.yaml that calls ci.yaml; and the inputs every
// case gives.
const (
	resultsActionLegCheckRun       = 146600000003
	resultsActionAloneCheckRun     = 146600000010
	resultsActionNatsliveCheckRun  = 146600000011
	resultsActionTwinCheckRun      = 146600000012
	resultsActionPullLegCheckRun   = 146600000023
	resultsActionReviewLegCheckRun = 146600000033
)

func (s *resultsActionSuite) queueRunOf(checkRun int64) []func(map[string]any) {
	return []func(map[string]any){eventRun("merge_group", actionsQueueRef, s.repo.queue, checkRun), workflowRefs(resultsActionCalledPath)}
}

// pullRunInto is the claims of the pull request's run of the leg, a pull request into base.
func (s *resultsActionSuite) pullRunInto(base string) []func(map[string]any) {
	return []func(map[string]any){eventRun("pull_request", "refs/pull/7706/merge", s.repo.merged, resultsActionPullLegCheckRun), workflowRefs(resultsActionCalledPath),
		func(claims map[string]any) { claims["base_ref"] = base }}
}

// reviewRun is the claims of the leg of the pull request review's run of large-pr-lanes.yaml,
// with no base_ref and no head_ref, as GitHub mints them on that event (run 47834167184).
func (s *resultsActionSuite) reviewRun() []func(map[string]any) {
	return []func(map[string]any){eventRun("pull_request_review", "refs/pull/7753/merge", s.repo.merged, resultsActionReviewLegCheckRun), workflowRefs(resultsActionCalledPath),
		func(claims map[string]any) {
			claims["workflow_ref"] = actionsRepository + "/" + resultsActionCallerPath + "@refs/pull/7753/merge"
			claims["sub"] = "repo:cybermonklabs@351170127/legion@1146927990:pull_request"
		}}
}

var resultsActionTailnetPairs = map[string]map[string]string{
	"pull_request":        {"oauth-client-id": "pull-request-client", "audience": "tailnet.example.test/dispatch-results-pr"},
	"merge_group":         {"oauth-client-id": "merge-group-client", "audience": "tailnet.example.test/dispatch-results-queue"},
	"schedule":            {"oauth-client-id": "schedule-client", "audience": "tailnet.example.test/dispatch-results-schedule"},
	"pull_request_review": {"oauth-client-id": "review-client", "audience": "tailnet.example.test/dispatch-results-review"},
}

// configOf is the config a job passes from its DISPATCH_RESULTS secret, for project at the
// Dispatch served, and configInput its text.
func (s *resultsActionSuite) configOf(served, project string) map[string]any {
	tailnet := map[string]any{}
	for event, pair := range resultsActionTailnetPairs {
		tailnet[event] = map[string]any{"client_id": pair["oauth-client-id"], "audience": pair["audience"]}
	}
	return map[string]any{"project": project, "url": served, "audience": actionsAudience, "tailnet": tailnet}
}

func (s *resultsActionSuite) configInput(config map[string]any) string {
	encoded, _ := json.Marshal(config) // a map of maps and strings always encodes
	return string(encoded)
}

func (s *resultsActionSuite) inputsOf(served, project string, given map[string]string) map[string]string {
	inputs := map[string]string{"config": s.configInput(s.configOf(served, project))}
	maps.Copy(inputs, given)
	return inputs
}

// newRig is a Dispatch of the results route on a test Postgres, served on a port of its own,
// whose GitHub holds the check runs of these cases, the spec files at each commit, the
// workflow file and the caller file at each commit a job ran them at, and the merge commit's
// two parents: the base, a commit of the default branch, as GitHub's compare reads it, and the
// pull request's head, the head_sha of the pull request's check runs.
func (s *resultsActionSuite) newRig(t *testing.T) (*actionsResultsRig, string) {
	t.Helper()
	rig := newActionsResultsRig(t)
	rig.github.mu.Lock()
	defer rig.github.mu.Unlock()
	for id, run := range map[int64]specCheckRunAnswer{
		resultsActionLegCheckRun:       {name: "envoy-go / envoy-go (leg 3)", headSHA: s.repo.queue},
		resultsActionAloneCheckRun:     {name: "envoy-go / envoy-go (alone)", headSHA: s.repo.queue},
		resultsActionNatsliveCheckRun:  {name: "envoy-go / envoy-go (natslive)", headSHA: s.repo.queue},
		resultsActionTwinCheckRun:      {name: twinJob, headSHA: s.repo.queue},
		resultsActionPullLegCheckRun:   {name: "envoy-go / envoy-go (leg 3)", headSHA: s.repo.head},
		resultsActionReviewLegCheckRun: {name: "approval / envoy-go / envoy-go (leg 3)", headSHA: s.repo.head},
	} {
		rig.github.checkRuns[id] = run
	}
	rig.github.files[s.repo.queue] = map[string]string{"probes.yaml": resultsActionSpec}
	rig.github.files[s.repo.head] = map[string]string{"probes.yaml": resultsActionSpec}
	rig.github.files[s.repo.merged] = map[string]string{"probes.yaml": resultsActionSpec, "base.yaml": resultsActionBaseSpec}
	for _, commit := range []string{s.repo.queue, s.repo.merged} {
		rig.github.workflows[commit] = map[string]string{resultsActionCalledPath: resultsActionWorkflow, resultsActionCallerPath: resultsActionCaller}
	}
	rig.github.parents[s.repo.merged] = []string{s.repo.base, s.repo.head}
	rig.github.compares[resultsActionDefaultBranch+"..."+s.repo.base] = "behind"
	served := httptest.NewServer(rig.handler)
	testcleanup.Add(t, served.Close)
	return rig, served.URL
}
