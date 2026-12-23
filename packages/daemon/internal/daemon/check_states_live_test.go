//go:build e2e

// The check-state proof uses real Dispatch and listener processes and the whole daemon.
// Cases register separately so later groups can share the runner without editing it.
// scripts/e2e/docs/check-states/ describes each case and its controls.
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
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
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
// CI-results repair lists the CI-results runs and whose CI repair step reads each object Dispatch's
// CI record is owed (DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL, with its first pass at its start,
// DISPATCH_TEST_RECONCILE_AT_START): a deployment runs it every five minutes.
const statesReconcileInterval = 5 * time.Second

// statesOverdueAfter is each wait of the run's CI repair (DISPATCH_TEST_CI_OVERDUE_AFTER): the quiet
// a head keeps before the quiet-head read, and the grace after a later event proves an object owed,
// where a deployment waits ten minutes and two.
const statesOverdueAfter = 2 * time.Second

// statesBackfillReading is the busiest steady hour of liveRepo's installation the rig's backfill
// gives (--steady-hour): none, so its allowance is 40 % of the stand-in's limit.
const statesBackfillReading = "acme=0"

// statesIssueSpec is one issue a case files: the row of the case it is driven by, and its title.
type statesIssueSpec struct {
	row, title   string
	verification func(*statesIssue) string
}

// statesIssue is one issue of the run: its key as Dispatch filed it, its title, the row it is
// driven by, and the number and branch of its pull request. opened is the pull request the daemon's
// record holds for it, and tester says whether its tester's run is started in the record (seed).
type statesIssue struct {
	key, title, row string
	number          int
	branch          string
	links           []string
	opened          statesPull
	tester          bool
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
	ciRecords   nats.KeyValue
	daemonLog   *recordingLog
	cases       []statesCase
	issues      map[string][]*statesIssue
	dispatchEnv []string
	windows     map[string]*rankWindow
	land        *statesLandGitHub
	pane        *statesTesterPane
	// current is the row being made, and failed every row that failed.
	current string
	failed  []string
}

// TestCheckStatesLive makes each chosen case, in statesCaseOrder. Its name is short on purpose: the
// daemon's worker socket is made under the test's own temporary directory, which carries the name,
// and a unix socket's path holds 107 bytes.
//
//nolint:paralleltest // it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live), and makes the CI record's bucket envoy_ci_state on the one NATS server LEGION_E2E_NATS_URL names, which a proof beside it would share.
func TestCheckStatesLive(t *testing.T) {
	fixtureenv.Live(t)
	if !t.Run("case-registry", checkStatesRegistry) {
		return
	}
	if !t.Run("github-scoped-token", checkStatesGitHubScopesTokensByRepository) {
		return
	}
	cases := statesSelected(t)
	r := newStatesProof(t, cases)
	for _, c := range cases {
		c.Run(r)
	}
	if len(r.failed) > 0 {
		t.Errorf("rows that failed: %s", strings.Join(r.failed, ", "))
	}
}

// statesSelected is the cases CHECK_STATES_E2E_CASES names, in statesCaseOrder, and every case when
// it names none. A name that is no case fails the run before anything starts, naming the cases.
func statesSelected(t *testing.T) []statesCase {
	t.Helper()
	cases, err := selectStatesCases(statesCaseOrder, os.Getenv(statesCasesEnv))
	if err != nil {
		t.Fatal(err)
	}
	return cases
}

// The registered stack parts start before Dispatch so they can supply its settings.
func newStatesProof(t *testing.T, cases []statesCase) *statesProof {
	t.Helper()
	proof := newLiveProof(t, "scripts/e2e/check-states.sh")
	// A Dispatch project key is at most ten characters (contracts ProjectKeyPattern), and the
	// daemon's project is its Dispatch project, so the run's project is a short one of its own
	// unless a case's fixtures name one (statesCase.Project).
	proof.cfg.Project = "CS" + randomSuffix(t)[:6]
	named := ""
	for _, c := range cases {
		if c.Project != "" && named != "" && c.Project != named {
			t.Fatalf("the selected cases need the projects %s and %s; a run has one", named, c.Project)
		}
		if c.Project != "" {
			named = c.Project
		}
	}
	if named != "" {
		proof.cfg.Project = named
	}
	proof.cfg.Projects = map[string]config.Project{proof.cfg.Project: {}}
	proof.cfg.AdmissionCap = 16
	var err error
	if proof.project, err = claim.ProjectToken(proof.cfg.Project); err != nil {
		t.Fatal(err)
	}
	r := &statesProof{liveProof: proof, cases: cases, issues: map[string][]*statesIssue{}}
	var names []string
	for _, c := range cases {
		names = append(names, c.Name)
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
	r.startStack(cases)
	r.dispatch = startStatesDispatch(t, root, natsURL, r.github.url, evidence, r.dispatchEnv)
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
	if r.pane != nil {
		r.prepareStatesTesterPane(r.paneTarget())
	}
	r.seed()

	var o overrides
	if r.pane == nil {
		rt := fake.NewRuntime()
		rt.InPod = true
		o = fakeRuntime(rt, &built{})
	} else {
		o = r.pane.runtime.daemonOverrides(r.pane.runtime)
	}
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = r.github.url
	r.daemonLog = newRecordingLog(r.log())
	r.d = startDaemonLogging(t, r.cfg, o, slog.New(r.daemonLog))
	if r.pane != nil {
		r.awaitStatesTesterPane()
	}
	// No case drives a head before the delivery reconcile has run a pass: the stand-in sees its
	// CI-results repair list the CI-results runs (statesGitHub.makerLocked).
	r.github.awaitReconcileToken(time.Time{}, statesWait)
	r.note("the stand-in of GitHub was sent the CI-results repair's listing of the CI-results runs")
	r.note("listener %s (GitHub webhook route, CI record in %s with an age limit of %s); Dispatch %s (database of its own, events on %s, delivery reconcile pass every %s, CI repair waits of %s, GitHub App at the stand-in %s); daemon booted at dispatch_url %s",
		r.listener.base, statesCIBucket, statesRecordLifetime, r.dispatch.base, natsURL, statesReconcileInterval, statesOverdueAfter, r.github.url, r.cfg.DispatchURL)
	return r
}

// startStatesDispatch starts the run's Dispatch from root's packages/envoy on a database of its own,
// with its events published on natsURL, the run's broker, where the listener's envelopes and CI
// copies reach its intakes and the daemon consumes its events; with a GitHub App of the run's own
// whose calls go to github; with its delivery reconcile, and so its CI-results repair and its CI
// repair step, at its start and every statesReconcileInterval, the repair's waits
// statesOverdueAfter; and with env, the settings of the selected cases' stack parts. Each setting
// of this function only shortens a deployment's interval or wait, or runs a first pass at the
// start; none touches the settler or the intakes. Its log goes to dispatch.log in evidence when
// evidence names a directory.
func startStatesDispatch(t *testing.T, root, natsURL, github, evidence string, env []string) *handoffDispatch {
	t.Helper()
	if natsURL == "" {
		t.Fatalf("%s names no broker for Dispatch to publish its events on", liveNATSURLEnv)
	}
	options := scratchDispatchOptions{root: root, natsURL: natsURL, github: github, binary: os.Getenv(statesDispatchBinEnv), env: []string{
		"DISPATCH_TEST_HOOKS=1",
		"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL=" + statesReconcileInterval.String(),
		"DISPATCH_TEST_RECONCILE_AT_START=1",
		"DISPATCH_TEST_CI_OVERDUE_AFTER=" + statesOverdueAfter.String(),
	}}
	options.env = append(options.env, env...)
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

// The duplicate gate is forced because a group's fixture titles share words. Each issue is filed in
// its case's repository (statesCase.Repo), and the project's default repository is the first
// selected case's, whose CI-results runs the CI-results repair lists first.
func (r *statesProof) setUpDispatch() {
	t := r.t
	t.Helper()
	r.dispatch.user(http.MethodPost, "/api/v1/projects", map[string]string{"key": r.cfg.Project, "name": "Check states live proof"}, http.StatusCreated, nil)
	r.dispatch.user(http.MethodPut, "/api/v1/projects/"+r.cfg.Project+"/default-repository", map[string]any{"repo": r.cases[0].Repo}, http.StatusOK, nil)
	base, err := strconv.ParseInt(randomSuffix(t)[:5], 16, 64)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range r.cases {
		for _, spec := range c.Issues {
			var created struct {
				Key string `json:"key"`
			}
			input := map[string]any{"project": r.cfg.Project, "title": spec.title, "force": true, "repo": c.Repo}
			r.dispatch.user(http.MethodPost, "/api/v1/issues", input, http.StatusCreated, &created)
			if created.Key == "" {
				t.Fatalf("Dispatch created the issue %q with no key", spec.title)
			}
			base++
			issue := &statesIssue{key: created.Key, title: spec.title, row: spec.row, number: int(base), branch: claim.IssueBranch(created.Key)}
			// The daemon's record holds each issue's pull request on liveRepo, where the CI-record
			// group drives its heads, except the one the tester pane tests (paneTarget).
			issue.opened = statesPull{repo: liveRepo, number: issue.number, branch: issue.branch, head: issue.head("opened")}
			verification := statesCIVerification
			if spec.verification != nil {
				verification = spec.verification(issue)
			}
			r.dispatch.user(http.MethodPatch, "/api/v1/issues/"+created.Key, map[string]any{"status": "in_progress", "labels": []string{"legion"}}, http.StatusOK, nil)
			r.dispatch.user(http.MethodPost, "/api/v1/issues/"+created.Key+"/artifacts", map[string]any{"name": "verification.md", "content": verification}, http.StatusCreated, nil)
			r.issues[spec.row] = append(r.issues[spec.row], issue)
			r.note("%s filed %s %q; its seeded pull request is #%d on %s",
				spec.row, issue.key, issue.title, issue.number, issue.branch)
		}
	}
}

// seed records each issue as the daemon would hold it while its tester works: a root handed to
// Legion, in testing, on its open pull request (statesIssue.opened), with its spec's design gate
// opened, which the merge bot reads before it stages or lands a pull request (mergebot's
// readIssue), holding its tree's admission slot with its lifecycle open, and a role prompt file of
// its tester, its implementer and its reviewer. The issue the tester pane tests also holds its
// tester's open run (statesIssue.tester). The daemon holds the check states of an issue it records
// alone (workflow's checkState).
func (r *statesProof) seed() {
	t := r.t
	t.Helper()
	ctx := context.Background()
	var all []*statesIssue
	for _, c := range r.cases {
		for _, spec := range c.Issues {
			for _, issue := range r.issues[spec.row] {
				if !slices.Contains(all, issue) {
					all = append(all, issue)
				}
			}
		}
	}
	var engine *workflow.Engine
	if slices.ContainsFunc(all, func(issue *statesIssue) bool { return issue.tester }) {
		engine = workflow.New(r.records, engineConfig(r.cfg, "", nil), quietLogger(), workflowtest.Core)
	}
	if err := store.Transact(pg.InClass(ctx, pg.ClassFacts), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		for _, issue := range all {
			listed := r.dispatch.issue(issue.key)
			pull := issue.opened
			// The seed writes the issue at testing with the plan, the task and the tester's open run
			// that put it there, as the daemon holds an issue whose tester works (seedIssueAt).
			seeded, err := seedIssueAt(ctx, tx, r.records, record.Issue{
				Key: issue.key, Repo: pull.repo, DefaultBranch: "main", GitHubRepo: pull.repo, Tree: issue.key, Project: r.cfg.Project,
				Title: listed.Title, Phase: phase.Testing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
				Rank: listed.Rank, LastDispatchSeq: listed.LastSeq,
			}, phase.Testing)
			if err != nil {
				return err
			}
			if err := r.records.PutPullRequest(ctx, tx, record.PullRequest{
				State: record.PullRequestOpen, Issue: issue.key, Repo: pull.repo, Number: pull.number, Branch: pull.branch,
				HeadSHA: pull.head, Base: "main", Failing: []string{},
				Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateClean,
			}); err != nil {
				return err
			}
			approved := 1
			if err := r.records.PutGate(ctx, tx, record.DesignGate{Issue: issue.key, Step: record.DesignStepSpec,
				ArtifactID: listed.PrimaryArtifactID, LatestVersion: approved, ApprovedVersion: &approved, EverOpened: true}); err != nil {
				return err
			}
			if err := r.admit(ctx, tx, issue.key); err != nil {
				return err
			}
			if issue.tester {
				if err := startRoles(ctx, tx, r.records, engine, seeded, []claim.Role{claim.RoleTester}); err != nil {
					return err
				}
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
