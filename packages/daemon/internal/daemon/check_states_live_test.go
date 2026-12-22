//go:build e2e

// The live proof of Dispatch's check states on the real-process development stack, which
// scripts/e2e/check-states.sh builds with `-tags e2e` and runs over the nats-server and the
// PostgreSQL it owns (scripts/e2e/lib/live-daemon-proof.sh's run). This file holds the run, its
// case filter and the rig every case shares; check_states_live_github_test.go holds the stand-in
// of GitHub and its log of each request, check_states_live_listener_test.go the Envoy listener's
// process and the webhooks a case sends it, check_states_live_reads_test.go what a case reads of
// the broker, the CI record, Dispatch and the daemon, check_states_live_ci_results_test.go the
// case group ci-results-from-record, check_states_live_ci_from_events_test.go the case group
// ci-from-events, and check_states_live_ci_from_events_reads_test.go what that group's rows read
// and require.
//
// Nothing between a GitHub webhook and the daemon's hold of a check's state is stood in for. The
// listener is the real envoy-listener this checkout builds, with its GitHub webhook route on, its
// CI record in the broker's bucket envoy_ci_state and its copies of each CI delivery on GitHub's
// lane; Dispatch is the real envoy-dispatch, on a database of its own, with its events on the
// run's broker, its delivery intake, its CI-lane intake and its delivery reconcile, whose CI repair
// step reads from GitHub what Dispatch's CI record is owed, running, and a GitHub App of the run's
// own whose every call goes to the stand-in; and the daemon is the whole
// daemon (run, through startDaemonLogging), consuming Dispatch's events off the broker, over the
// fake runtime, which launches no agent. A case drives GitHub's side alone: it posts each
// pull_request, check_run, check_suite and workflow_run delivery to the listener's /webhook/github,
// signed as GitHub signs one, and tells the stand-in what GitHub holds of each head, which only a
// read of GitHub by a process of the run can learn.
//
// What the rig seeds is what every whole-daemon proof seeds: the project, its default repository
// and each case's issues are made through Dispatch's own routes, as a person makes them, and the
// daemon's record of each issue is written through its store. The CI record's bucket is made
// before the listener starts, with an age limit of statesRecordLifetime in place of the
// deployment's seven days, so a record of the run expires within the run (makeCIBucket).
//
// The cases are chosen with CHECK_STATES_E2E_CASES, a comma- or space-separated list of case names;
// every case when it is unset or empty. A case may be a group of rows that runs whole: the filter
// names the group, never one of its rows. Each case prints `== <case>`, what it drove and read, and
// `ok <case>` or `FAIL <case>: <why>`; each row of a group prints `== <row>`, what it drove and
// read, and `ok <row>` or `FAIL <row> at <assertion>: ...`, and every row runs whatever an earlier
// one did. Any FAIL fails the run.
package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// statesCasesEnv names the cases a run makes; empty, it makes every one.
const statesCasesEnv = "CHECK_STATES_E2E_CASES"

// statesDispatchBinEnv names a prebuilt envoy-dispatch of this checkout for the run to start, the
// test server (`go build -tags testhooks ./cmd/dispatch`); unset, the driver builds it itself
// (testbuild.EnvoyBinary).
const statesDispatchBinEnv = "CHECK_STATES_DISPATCH_BIN"

// statesRecordLifetime is the age limit of the run's CI record bucket (makeCIBucket): a record
// leaves the bucket this long after its last write.
const statesRecordLifetime = 3 * time.Minute

// statesReconcileInterval is how often the run's Dispatch runs its delivery reconcile pass, whose
// CI repair step reads each object Dispatch's CI record is owed
// (DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL, with its first pass at its start,
// DISPATCH_TEST_RECONCILE_AT_START), and its CI reconcile pass, which writes nothing this proof
// reads (DISPATCH_TEST_CI_RECONCILE_INTERVAL and DISPATCH_TEST_CI_RECONCILE_AT_START): a deployment
// runs each every five minutes.
const statesReconcileInterval = 5 * time.Second

// statesOverdueAfter is each wait of the run's CI repair (DISPATCH_TEST_CI_OVERDUE_AFTER): the quiet
// a head keeps before the quiet-head read, and the grace after a later event proves an object owed,
// where a deployment waits ten minutes and two.
const statesOverdueAfter = 2 * time.Second

// statesBackfillReading is the busiest steady hour of liveRepo's installation the rig's backfill
// gives (--steady-hour): none, so its allowance is 40 % of the stand-in's limit.
const statesBackfillReading = "acme=0"

// statesCase is one case of the proof: its name, which CHECK_STATES_E2E_CASES names it by, the
// issues it files, and its body.
type statesCase struct {
	name   string
	issues []statesIssueSpec
	run    func(r *statesProof)
}

// statesCaseOrder is every case, in the order a run makes them.
var statesCaseOrder = []statesCase{
	{name: statesCIResultsGroup, issues: statesCIResultsIssues, run: (*statesProof).ciResultsFromRecord},
	{name: statesCIFromEventsGroup, issues: statesCIFromEventsIssues, run: (*statesProof).ciFromEvents},
}

// statesIssueSpec is one issue a case files: the row of the case it is driven by, and its title.
type statesIssueSpec struct {
	row, title string
}

// statesIssue is one issue of the run: its key as Dispatch filed it, its title, the row it is
// driven by, and the number and branch of its pull request.
type statesIssue struct {
	key, title, row string
	number          int
	branch          string
}

// head is the commit of issue's pull request named word: 40 lower-case hexadecimal characters of
// the run's own issue key and word, so no two heads of the run are one commit.
func (i *statesIssue) head(word string) string {
	return headCommit(i.key, word)
}

// pullAt is issue's pull request at head, with GitHub's clock of its last update at updated.
func (i *statesIssue) pullAt(head string, updated time.Time) statesPull {
	return statesPull{number: i.number, head: head, branch: i.branch, title: i.key + ": " + i.title, updatedAt: updated}
}

// statesProof is one run of the proof: the booted daemon over the real Dispatch and the real
// listener, the stand-in of GitHub, what the driver reads off the broker, and the issues of the
// cases it makes.
type statesProof struct {
	liveProof
	dispatch *handoffDispatch
	// dispatchDB is Dispatch's own database, which a case reads the states Dispatch published from.
	dispatchDB *pgxpool.Pool
	listener   *statesListener
	github     *statesGitHub
	bus        *statesBus
	// records is the CI record's bucket, which a case reads the presence of a head's record in.
	ciRecords nats.KeyValue
	daemonLog *recordingLog
	cases     []statesCase
	issues    map[string][]*statesIssue
	// current is the row being made, and failed every row that failed.
	current string
	failed  []string
}

// TestCheckStatesLive makes each chosen case, in statesCaseOrder. Its name is short on purpose: the
// daemon's worker socket is made under the test's own temporary directory, which carries the name,
// and a unix socket's path holds 107 bytes.
func TestCheckStatesLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live), and makes the CI record's bucket envoy_ci_state on the one NATS server LEGION_E2E_NATS_URL names, which a proof beside it would share.
	fixtureenv.Live(t)
	cases := statesSelected(t)
	r := newStatesProof(t, cases)
	for _, c := range cases {
		c.run(r)
	}
	if len(r.failed) > 0 {
		t.Errorf("rows that failed: %s", strings.Join(r.failed, ", "))
	}
}

// statesSelected is the cases CHECK_STATES_E2E_CASES names, in statesCaseOrder, and every case when
// it names none. A name that is no case fails the run before anything starts, naming the cases.
func statesSelected(t *testing.T) []statesCase {
	t.Helper()
	named := strings.FieldsFunc(os.Getenv(statesCasesEnv), func(r rune) bool { return r == ',' || r == ' ' })
	var chosen []statesCase
	for _, name := range named {
		if !slices.ContainsFunc(statesCaseOrder, func(c statesCase) bool { return c.name == name }) {
			var names []string
			for _, c := range statesCaseOrder {
				names = append(names, c.name)
			}
			t.Fatalf("%s names %q, which is no case of this proof; the cases are %s", statesCasesEnv, name, strings.Join(names, ", "))
		}
	}
	for _, c := range statesCaseOrder {
		if len(named) == 0 || slices.Contains(named, c.name) {
			chosen = append(chosen, c)
		}
	}
	return chosen
}

// newStatesProof readies everything the cases drive before the daemon boots: the stand-in of
// GitHub, the driver's reads of the broker, the CI record's bucket, the listener, Dispatch with its
// events on the run's broker, the project, its default repository and every chosen case's issues,
// the daemon's record of each issue, and the daemon booted over the fake runtime.
func newStatesProof(t *testing.T, cases []statesCase) *statesProof {
	t.Helper()
	proof := newLiveProof(t, "scripts/e2e/check-states.sh")
	// A Dispatch project key is at most ten characters (contracts ProjectKeyPattern), and the
	// daemon's project is its Dispatch project, so the run's project is a short one of its own.
	proof.cfg.Project = "CS" + randomSuffix(t)[:6]
	proof.cfg.Projects = map[string]config.Project{proof.cfg.Project: {}}
	proof.cfg.AdmissionCap = 16
	var err error
	if proof.project, err = claim.ProjectToken(proof.cfg.Project); err != nil {
		t.Fatal(err)
	}
	r := &statesProof{liveProof: proof, cases: cases, issues: map[string][]*statesIssue{}}
	var names []string
	for _, c := range cases {
		names = append(names, c.name)
	}
	r.note("cases %s; project %s", strings.Join(names, ", "), r.cfg.Project)

	root := proofCheckoutRoot(t)
	natsURL := os.Getenv(liveNATSURLEnv)
	evidence := ""
	if daemonLog := os.Getenv(liveDaemonLogEnv); daemonLog != "" {
		evidence = filepath.Dir(daemonLog)
	}
	r.github = startStatesGitHub(t)
	r.bus = watchStatesBus(t, natsURL)
	r.ciRecords = r.bus.makeCIBucket(t, statesRecordLifetime)
	r.listener = startStatesListener(t, natsURL, evidence)
	r.dispatch = startStatesDispatch(t, root, natsURL, r.github.url, evidence)
	activateCILaneLongAgo(t, r.dispatch.database)
	if err := os.WriteFile(r.cfg.DispatchTokenFile, []byte(r.dispatch.token+"\n"), 0o600); err != nil {
		t.Fatalf("write the Dispatch token file: %v", err)
	}
	r.cfg.DispatchURL = r.dispatch.base
	if r.dispatchDB, err = pgxpool.New(context.Background(), r.dispatch.database); err != nil {
		t.Fatalf("open Dispatch's database: %v", err)
	}
	t.Cleanup(r.dispatchDB.Close)
	r.setUpDispatch()
	r.seed()

	rt := fake.NewRuntime()
	// The runtime provisions each claim's workspace itself, so a launch reaches the fake without
	// the daemon cloning acme/widgets from github.com.
	rt.InPod = true
	o := fakeRuntime(rt, &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = r.github.url
	r.daemonLog = newRecordingLog(r.log())
	r.d = startDaemonLogging(t, r.cfg, o, slog.New(r.daemonLog))
	// Every read of a head the CI reconcile pass makes must carry a token the stand-in knows as
	// the pass's, or the stand-in would take it for state settlement's (statesGitHub.makerLocked).
	r.github.awaitReconcileToken(statesWait)
	r.note("the stand-in of GitHub knows the CI reconcile pass's token from its listing of the CI-results runs")
	r.note("listener %s (GitHub webhook route, CI record in %s with an age limit of %s); Dispatch %s (database of its own, events on %s, delivery reconcile and CI reconcile pass every %s, CI repair waits of %s, GitHub App at the stand-in %s); daemon booted at dispatch_url %s",
		r.listener.base, statesCIBucket, statesRecordLifetime, r.dispatch.base, natsURL, statesReconcileInterval, statesOverdueAfter, r.github.url, r.cfg.DispatchURL)
	return r
}

// startStatesDispatch starts the run's Dispatch from root's packages/envoy on a database of its own,
// with its events published on natsURL, the run's broker, where the listener's envelopes and CI
// copies reach its intakes and the daemon consumes its events; with a GitHub App of the run's own
// whose calls go to github; and with its delivery reconcile, and so its CI repair step, and its CI
// reconcile pass at their start and every statesReconcileInterval, the repair's waits
// statesOverdueAfter. Each setting only shortens a deployment's interval or wait, or runs a first
// pass at the start; no setting touches the settler or the intakes. Its log goes to dispatch.log in
// evidence when evidence names a directory.
func startStatesDispatch(t *testing.T, root, natsURL, github, evidence string) *handoffDispatch {
	t.Helper()
	if natsURL == "" {
		t.Fatalf("%s names no broker for Dispatch to publish its events on", liveNATSURLEnv)
	}
	options := scratchDispatchOptions{root: root, natsURL: natsURL, github: github, binary: os.Getenv(statesDispatchBinEnv), env: []string{
		"DISPATCH_TEST_HOOKS=1",
		"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL=" + statesReconcileInterval.String(),
		"DISPATCH_TEST_RECONCILE_AT_START=1",
		"DISPATCH_TEST_CI_RECONCILE_AT_START=1",
		"DISPATCH_TEST_CI_RECONCILE_INTERVAL=" + statesReconcileInterval.String(),
		"DISPATCH_TEST_CI_OVERDUE_AFTER=" + statesOverdueAfter.String(),
	}}
	if evidence != "" {
		options.log = evidenceFile(t, filepath.Join(evidence, "dispatch.log"))
	}
	return &handoffDispatch{scratchDispatch: startScratchDispatchOn(t, options), client: &http.Client{Timeout: 30 * time.Second}}
}

// backfill runs `envoy-dispatch ci-backfill --steady-hour acme=0` once, as an operator runs it beside
// the run's Dispatch: the server's own binary, in its directory, with its database, its broker, its
// App and its GitHub, and nothing else of the driver's environment named DISPATCH_, ENVOY_ or NATS_,
// as the server is started. It answers the run's output, and ends the row at assertion where the
// run does not end 0 within twice statesWait.
func (r *statesProof) backfill(assertion string) string {
	r.t.Helper()
	d := r.dispatch.scratchDispatch
	ctx, cancel := context.WithTimeout(r.t.Context(), 2*statesWait)
	defer cancel()
	command := exec.CommandContext(ctx, d.binary, "ci-backfill", "--steady-hour", statesBackfillReading)
	command.Dir = d.dir
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "DISPATCH_") && !strings.HasPrefix(entry, "ENVOY_") && !strings.HasPrefix(entry, "NATS_") && !strings.HasPrefix(entry, "HOME=") && !strings.HasPrefix(entry, "XDG_CONFIG_HOME=") {
			command.Env = append(command.Env, entry)
		}
	}
	command.Env = append(command.Env, "DATABASE_URL="+d.database, "NATS_URLS="+d.natsURL, "HOME="+d.home)
	command.Env = append(command.Env, d.env...)
	output, err := command.CombinedOutput()
	if err != nil {
		r.fail(assertion, "envoy-dispatch ci-backfill --steady-hour %s ended %v:\n%s", statesBackfillReading, err, output)
	}
	return string(output)
}

// setUpDispatch creates the run's project on Dispatch, maps liveRepo to it as its default, and files
// each chosen case's issues, in progress and carrying the legion label, as a running daemon leaves
// them, each with the Verification document of the CI check k3 (statesCIVerification). The
// duplicate gate is forced: the titles of one case share words on purpose.
func (r *statesProof) setUpDispatch() {
	t := r.t
	t.Helper()
	r.dispatch.user(http.MethodPost, "/api/v1/projects", map[string]string{"key": r.cfg.Project, "name": "Check states live proof"}, http.StatusCreated, nil)
	r.dispatch.user(http.MethodPut, "/api/v1/projects/"+r.cfg.Project+"/default-repository", map[string]any{"repo": liveRepo}, http.StatusOK, nil)
	base, err := strconv.ParseInt(randomSuffix(t)[:5], 16, 64)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range r.cases {
		for _, spec := range c.issues {
			var created struct {
				Key string `json:"key"`
			}
			r.dispatch.user(http.MethodPost, "/api/v1/issues", map[string]any{"project": r.cfg.Project, "title": spec.title, "force": true}, http.StatusCreated, &created)
			if created.Key == "" {
				t.Fatalf("Dispatch created the issue %q with no key", spec.title)
			}
			r.dispatch.user(http.MethodPatch, "/api/v1/issues/"+created.Key, map[string]any{"status": "in_progress", "labels": []string{"legion"}}, http.StatusOK, nil)
			r.dispatch.user(http.MethodPost, "/api/v1/issues/"+created.Key+"/artifacts", map[string]any{"name": "verification.md", "content": statesCIVerification}, http.StatusCreated, nil)
			base++
			issue := &statesIssue{key: created.Key, title: spec.title, row: spec.row, number: int(base), branch: claim.IssueBranch(created.Key)}
			r.issues[spec.row] = append(r.issues[spec.row], issue)
			r.note("%s filed %s %q with the Verification document of k3, whose ci_check names %s; its pull request will be #%d on %s",
				spec.row, issue.key, issue.title, statesCIJob, issue.number, issue.branch)
		}
	}
}

// seed records each issue as the daemon would hold it while its tester works: a root handed to
// Legion, in testing, on an open pull request, holding its tree's admission slot with its lifecycle
// open, and a role prompt file of its tester, its implementer and its reviewer. The daemon holds
// the check states of an issue it records alone (workflow's checkState).
func (r *statesProof) seed() {
	t := r.t
	t.Helper()
	ctx := context.Background()
	var all []*statesIssue
	for _, c := range r.cases {
		for _, spec := range c.issues {
			for _, issue := range r.issues[spec.row] {
				if !slices.Contains(all, issue) {
					all = append(all, issue)
				}
			}
		}
	}
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		for _, issue := range all {
			listed := r.dispatch.issue(issue.key)
			// The seed writes the issue at testing with the plan, the task and the tester's open run
			// that put it there, as the daemon holds an issue whose tester works (seedIssueAt).
			if _, err := seedIssueAt(ctx, tx, r.records, record.Issue{
				Key: issue.key, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Tree: issue.key, Project: r.cfg.Project,
				Title: listed.Title, Phase: phase.Testing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
				Rank: listed.Rank, LastDispatchSeq: listed.LastSeq,
			}, phase.Testing); err != nil {
				return err
			}
			if err := r.records.PutPullRequest(ctx, tx, record.PullRequest{
				State: record.PullRequestOpen, Issue: issue.key, Repo: liveRepo, Number: issue.number, Branch: issue.branch,
				HeadSHA: issue.head("opened"), Base: "main", Failing: []string{},
				Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateClean,
			}); err != nil {
				return err
			}
			if err := r.admit(ctx, tx, issue.key); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the issues: %v", err)
	}
	for _, issue := range all {
		if _, err := r.st.OpenTreeLifecycle(ctx, r.project, issue.key, treelifecycle.AuthorityWorkflow); err != nil {
			t.Fatalf("open the lifecycle of %s: %v", issue.key, err)
		}
		for _, role := range []claim.Role{claim.RoleTester, claim.RoleImplementer, claim.RoleReviewer} {
			token, err := claim.NewToken(r.project, issue.key, role)
			if err != nil {
				t.Fatal(err)
			}
			writePrompt(t, r.cfg, token)
		}
	}
	r.note("seeded the daemon's record of %d issues, each in testing on its open pull request", len(all))
}

// statesRowFailed ends a row that failed (fail), which row recovers.
type statesRowFailed struct{}

// row makes one row of a group between its `== name` and its `ok name (<s>s)` or the FAIL line its
// failing assertion printed, and answers whether it passed. A row that fails ends there, and the
// rows after it run.
func (r *statesProof) row(name string, body func()) (passed bool) {
	r.t.Helper()
	r.current = name
	started := time.Now()
	fmt.Printf("== %s\n", name)
	defer func() {
		if failure := recover(); failure != nil {
			if _, ended := failure.(statesRowFailed); !ended {
				panic(failure)
			}
			passed = false
		}
	}()
	body()
	fmt.Printf("ok %s (%ds)\n", name, int(time.Since(started).Seconds()))
	return true
}

// fail ends the row being made, naming the assertion that did not hold.
func (r *statesProof) fail(assertion, format string, args ...any) {
	fmt.Printf("FAIL %s at %s: %s\n", r.current, assertion, fmt.Sprintf(format, args...))
	r.failed = append(r.failed, r.current)
	panic(statesRowFailed{})
}
