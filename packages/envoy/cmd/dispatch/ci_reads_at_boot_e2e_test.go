//go:build e2e

package main

// TestTheServerAtBootReadsNoCIOfTwoHeadsNoEventReached is the live proof that a Dispatch server,
// started with production's GitHub-loop settings, reads no CI of the pull request heads that no
// event reached, and reads GitHub's CI only for an object its own record owes: the CI repair
// step's reads, counted under its caller kind ci_repair and sent with its User-Agent
// envoy-dispatch-ci-repair. Its subtests production and with-approval-check are the main step, and
// backfill-step is the backfill's step.
//
// The main step's server is this checkout's testhooks build (serverTag), dispatchd-test, on a
// database of its own and a three-member testnats hub that holds every store of the hub's topology,
// applied by topology.Apply before the server starts (three members, since the table declares three
// copies of each store), and ENVOY_NOTIFICATIONS as the listener's bus provisions it. The table
// declares neither that stream nor dispatch-ci, and the test checks dispatch-ci is absent before the
// first boot: the server's CI intake makes it at its first bind, at the stream's next sequence. So
// R0, a check run published before that boot, must never reach the record, and every other lane
// message is published after the test has read dispatch-ci's consumer info on the hub.
// Its settings are productionGitHubLoopsFile, with approvalCheckFile over it in with-approval-check;
// NATS on; a throwaway App key; DISPATCH_GITHUB_API_BASE at a githubtest.Counter that keeps each
// request with its kind and User-Agent; and, beside DISPATCH_TEST_HOOKS=1 and
// DISPATCH_TEST_CI_OVERDUE_AFTER=2s, only the five test settings of bootReadsTestSettings, each of
// which shortens a production interval or runs a loop's first pass at start and none of which adds a
// reader. The harness's pool budget is left out too, so the run needs a Postgres that serves
// production's pool sizes.
//
// The database holds two open pull requests of cybermonklabs/legion, each with an issue: #101 at H1,
// whose pull request event came 11 minutes ago, and #102 at H2, with no event time. No CI row and no
// delivery settings row is stored, so each delivery reconcile pass runs its two repairs and stops at
// the settings gate. Both rows carry the current attribution rule and a check time, so the head
// pass reads neither pull request again. The step publishes GitHub's deliveries about H1 on the
// GitHub lane as the listener publishes them (contracts.GithubCICopy and GithubCICopyMarker), and
// the CI intake applies them; nothing is published about H2:
//
//   - (viii) first, since the purge it runs removes every message below its sequence from the lane:
//     a trusted success of ci/gapped, applied; the server stopped; a newer failure of ci/gapped with
//     no marker; `envoy-dispatch ci-purge --seq <its sequence plus 1>`, which writes the closed gap
//     row before it purges; the server started again, whose intake counts and logs that row at its
//     bind. ci/gapped then reads as an incomplete read to the end of the run, and no repair names it.
//   - (i) suite A, attempt 1, count 1: R1 created, its completed delivery withheld, so need 1 reads R1.
//   - (ii) suite U, attempt 1, count 1: R2 completed success, then completed failure with another
//     completed_at, so need 4 reads R2.
//   - (iii) S, attempt 2 of a re-run shaped like suite 136214116973 (the recorded suite's first two
//     attempts): attempt 1's runs, one of a name attempt 2 has no run of; attempt 2's runs but one,
//     whose name attempt 1 used too; the workflow_job deliveries of attempt 2's runs, the missing
//     run's included; the suite completed with count 9. Need 6 reads the missing run and need 3 lists
//     S's newest attempt, page 1.
//   - (iv) P, the recorded partial re-run 136193127280: attempt 2's runs with their jobs, attempt 1's
//     runs held; whole, so nothing reads it.
//   - (v) N, the recorded re-run 136210303757: every run of both attempts and no job, short by the
//     count of runs placed in attempt 2, so need 3 lists it once.
//   - (vi) suite W, attempt 1, count 2: R3 and w2 completed once; whole.
//   - (vii) a trusted success of ci/marked, then the lane's marker in place of a newer failure: the
//     record reads the context as incomplete until the repair's read of H1's status list lands,
//     page by page under its own caller kind (bootReadsStatusListCaller), never GraphQL's context
//     or the combined status. The first read's one page holds a Bot's failure and the trusted
//     success: the record then holds the failure with its creator, and each creator's newest
//     status. Then three times a newer trusted success and a marker after it: the fake answers the
//     second read 502; the third with a full page 1 of other contexts and a next link, then 502 for
//     page 2, a cut list that proves no creator absent, so no row is written; and the fourth with a
//     whole list whose newest ci/marked status is a success of no creator. Five pages in four reads.
//     The fake holds each page 1 (markedFlow says how long), and a held answer comes back inside the
//     repair pass's bound, the delivery reconcile's 5-second interval.
//
// It waits for each loop's first-pass line in each boot (bootReadsLoops), and for the record to hold
// R1 completed, R2 resolved, S whole, N whole and ci/marked's last answer, each wait bounded by
// bootReadsWait. Then it reads both results routes of H1's issue and waits for one more merge window
// reconcile pass, which comes every delivery.WindowReconcileInterval and has no test setting.
//
// The backfill's step runs on a database, a hub and a fake of its own, against the production build
// (no testhooks tag, so the repair's G is 2 minutes and W 10 minutes) with its CI intake on and no
// GitHub-loop setting but its App. It publishes B2's, B3's and B4's facts and records a lane gap in
// the seconds before it runs `envoy-dispatch ci-backfill --steady-hour cybermonklabs=5400` once, as an
// operator runs it, against a limit of 15,000, an allowance of 600: B1 open with no row, B2 with
// one run of its completed suite missing, B3 whole but for a status context older than the gap, B4
// whole, and B5 merged 31 days before with no row. An answer's row takes the read's boundary pair
// and the answer's id (cievents' laneFacts.observe), so each row the backfill adds is checked to
// carry the id of one of its own lane messages and that message's boundary and epoch.
//
// The negative controls are copies of the head run through this test, each failing by name: the CI
// reconcile restored, with DISPATCH_TEST_CI_RECONCILE_AT_START=1 in that copy's settings (its reads
// of H1 and H2); a repair that lists H1's check runs or reads every open head; one that reads a run
// with no Unresolved mark, or lists a whole head or a suite that is not short, P among them; one that
// repairs a status through GraphQL's context or the combined status, or counts its status-list pages
// under ci_repair; an intake that makes dispatch-ci at the stream's first sequence, so R0 reaches the
// record; a record that keeps the older status until the answer lands, or restores it on a failed or
// cut answer; one that writes a row for a creator a cut list did not reach; a count over every
// attempt, by distinct names or by the newest run of each name (S reads whole); a count of every held
// run of a re-run suite with no jobs (N reads whole); a record that keeps the earlier creator when the
// answer's creator is null, changes the creator's login or drops its created_at; one that decides
// ci/gapped from the older success after the gap, writes no gap row, or checks gaps by the consumer's
// acknowledgement floor alone; and a backfill that writes the record without the lane, reads only
// heads with no row, skips B3, ends an incomplete read only on a newer status, reads B4 or B5, takes
// a status from the combined status, ignores its allowance, or sends a request without its
// User-Agent.
//
// From packages/envoy, with DISPATCH_TEST_DATABASE_URL naming a Postgres server:
//
//	go test -tags e2e -count=1 -run '^TestTheServerAtBootReadsNoCIOfTwoHeadsNoEventReached$' ./cmd/dispatch/

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	topologyapply "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/testnatsstream"
	hubtopology "github.com/sjawhar/envoy/topology"
)

// bootReadsWait bounds each wait of the run for a line of the server or a fact of its record: each
// comes within seconds of its cause on a loaded machine, so one that has not come is a failure.
const bootReadsWait = 90 * time.Second

// The repository both heads are of, as production's settings name it, its installation of the App,
// and the merge window's second repository, which holds no pull request of the run.
const bootReadsOwner = "cybermonklabs"
const bootReadsName = "legion"
const bootReadsRepo = bootReadsOwner + "/" + bootReadsName
const bootReadsRepoPath = "/repos/" + bootReadsRepo
const bootReadsRepoID = 650001
const bootReadsInstallation = 79
const bootReadsOtherRepo = "example/deployment"
const bootReadsOtherRepoID = 650002
const bootReadsOtherInstallation = 80

// bootReadsAppID is the App production's settings run as (DISPATCH_APP_ID), the author of the
// merge window's own check runs.
const bootReadsAppID = 5341305

// bootReadsActionsApp is GitHub Actions' App, of every run the run delivers.
const bootReadsActionsApp = 15368

// bootReadsProject is the project of both issues, whose default repository is bootReadsRepo.
const bootReadsProject = "LGN"

// bootReadsBaseSHA is the commit the base branch main points at.
const bootReadsBaseSHA = "0123456789abcdef0123456789abcdef01234567"

// The two heads no event reached.
var bootReadsH1 = strings.Repeat("a1", 20)
var bootReadsH2 = strings.Repeat("b2", 20)

// The two status contexts of H1: the one the lane carries markers of, and the one a lane gap leaves
// incomplete.
const bootReadsMarked = "ci/marked"
const bootReadsGapped = "ci/gapped"

// bootReadsStatusListCaller is the caller kind the repair's reads of a commit's status list count
// under, apart from ci_repair, so their share of the installation's budget shows: the name W2-E4's
// status-list reader must count under.
const bootReadsStatusListCaller = "ci_repair_status_list"

// The ids of suites A, U and W and their runs and workflow runs, and the bases the recorded suites
// S, P and N are renumbered into (bootReadsRenumber), so no two objects of the run share an id.
const bootReadsSuiteA int64 = 61001
const bootReadsWorkflowA int64 = 62001
const bootReadsRunR1 int64 = 63001
const bootReadsSuiteU int64 = 61002
const bootReadsWorkflowU int64 = 62002
const bootReadsRunR2 int64 = 63002
const bootReadsSuiteW int64 = 61006
const bootReadsWorkflowW int64 = 62006
const bootReadsRunR3 int64 = 63006
const bootReadsRunW2 int64 = 63007
const bootReadsBaseS int64 = 71_000_000
const bootReadsBaseP int64 = 73_000_000
const bootReadsBaseN int64 = 75_000_000

// R0, of suite Z and its workflow run, is the one check run published before the server's first
// bind: dispatch-ci starts at the stream's next sequence, so none of the three may reach the record.
const bootReadsSuiteZ int64 = 61000
const bootReadsWorkflowZ int64 = 62000
const bootReadsRunR0 int64 = 63000

// The names of R1, R2, R3 and w2. H1's issue checks the name of R2 (bootReadsVerification).
const bootReadsNameR1 = "build"
const bootReadsNameR2 = "unit"
const bootReadsNameR3 = "docs"
const bootReadsNameW2 = "docs-links"

// bootReadsSecondAttempt divides the recorded full re-run's earlier runs: its first attempt ran
// from 22:35 to 22:37 and its second from 22:44, and its third, the listing's latest, is left out.
var bootReadsSecondAttempt = time.Date(2026, 12, 18, 22, 40, 0, 0, time.UTC)

// The lines the CI intake and the window write, and the counter of gaps.
const bootReadsGapLine = "dispatch ci intake: messages left the stream before Dispatch read them"
const bootReadsGapCounter = "envoy_dispatch_ci_intake_gap_messages_total"
const bootReadsWindowPassLine = `msg="dispatch: merge window reconcile pass"`

// bootReadsVerification is H1's issue's Verification document: one check CI proves by R2's name, so
// the results routes read H1's record.
const bootReadsVerification = ":::check{#k1 negative_control=\"A head whose unit run failed.\" ci_check=\"unit\"}\n" +
	"The unit tests pass at the head.\n:::\n"

// bootReadsPull is one open pull request of the main step.
type bootReadsPull struct {
	// number, head and branch are the pull request's.
	number int
	// head is its head commit.
	head string
	// branch is its head branch.
	branch string
	// issue and title are its issue's.
	issue string
	// title is the issue's title.
	title string
	// eventAgo is how long ago its pull request event came, zero for none.
	eventAgo time.Duration
}

// bootReadsPulls are the main step's two pull requests: H1's, whose event came 11 minutes ago, and
// H2's, with no event time.
var bootReadsPulls = []bootReadsPull{
	{number: 101, head: bootReadsH1, branch: "feature-h1", issue: "LGN-1", title: "The head the lane reaches", eventAgo: 11 * time.Minute},
	{number: 102, head: bootReadsH2, branch: "feature-h2", issue: "LGN-2", title: "The head nothing reaches"},
}

// bootReadsLoop is one GitHub loop of the server and the line it writes once it ran a pass.
type bootReadsLoop struct {
	// name is the loop's.
	name string
	// line is what the server writes once the loop ran a pass.
	line string
	// firstBootOnly says only the first boot of a database writes it: one process serves each
	// period of the merge window's complete pass, and the second boot starts inside the first's.
	firstBootOnly bool
}

// bootReadsLoops are the loops whose first pass each boot waits for. The architecture import writes
// no line of a pass, and the merge bot, off for both repositories, runs no loop.
var bootReadsLoops = []bootReadsLoop{
	{"the delivery reconcile", `msg="dispatch delivery: delivery is not configured`, false},
	{"the CI-results repair", `msg="dispatch: CI-results repair pass"`, false},
	{"the CI repair step", `msg="dispatch ci repair: pass"`, false},
	{"the webhook redelivery sweep", `msg="webhook redelivery sweep"`, false},
	{"the GitHub rate reading", `"msg":"github_rate_reading"`, false},
	{"the merge-group cancel, which writes its start and no pass", `msg="dispatch: merge group cancel on"`, false},
	{"the merge window reconcile", bootReadsWindowPassLine, true},
	{"the merge window evaluator", `msg="dispatch: merge window pass"`, true},
}

// bootReadsTestSettings are the main step's test settings: the hooks, the short repair waits and
// the five that each shorten a production interval or run a loop's first pass at start.
func bootReadsTestSettings() map[string]string {
	settings := map[string]string{}
	settings["DISPATCH_TEST_HOOKS"] = "1"
	settings["DISPATCH_TEST_CI_OVERDUE_AFTER"] = "2s"
	settings["DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL"] = "5s"
	settings["DISPATCH_TEST_REDELIVERY_INTERVAL"] = "2s"
	settings["DISPATCH_TEST_RECONCILE_AT_START"] = "1"
	settings["DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START"] = "1"
	settings["DISPATCH_TEST_MERGE_BOT_FAST"] = "1"
	return settings
}

func TestTheServerAtBootReadsNoCIOfTwoHeadsNoEventReached(t *testing.T) {
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		t.Fatalf("%s names no Postgres server: this test runs envoy-dispatch on databases of its own there", storetest.DatabaseURLEnv)
	}
	t.Parallel()
	for _, row := range []struct {
		name  string
		files []string
	}{
		{"production", []string{productionGitHubLoopsFile}},
		{"with-approval-check", []string{productionGitHubLoopsFile, approvalCheckFile}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			bootReadsMainStep(t, len(row.files) > 1, row.files)
		})
	}
	t.Run("backfill-step", func(t *testing.T) {
		t.Parallel()
		bootReadsBackfillStep(t)
	})
}

// bootReadsMainStep runs the main step with the settings files files; approvalCheck says they set
// the merge window's approval check.
func bootReadsMainStep(t *testing.T, approvalCheck bool, files []string) {
	s := newBootReadsServer(t, files)
	first := s.start("the first boot")
	s.bound = bootReadsAwaitBound(t, s.lane.js, s.database.Pool)
	s.awaitLoops(first, true)
	s.gap(first)
	s.awaitLoops(s.process, false)
	s.deliverH1()
	s.awaitRepairs()
	s.markedFlow()
	s.readResultsAndWindow()
	s.assert(approvalCheck)
}

// bootReadsServer is one run of the main step.
type bootReadsServer struct {
	// t is the run's test.
	t *testing.T
	// database is the run's database.
	database *store.Store
	// databaseURL is how each process and command of the run reaches it.
	databaseURL string
	// natsURL is the hub member each process and command of the run connects to.
	natsURL string
	// lane publishes GitHub's deliveries on the lane and reads the lane back.
	lane *bootReadsLane
	// github is the run's GitHub.
	github *bootReadsGitHub
	// binary is the server build, dispatchd-test.
	binary string
	// env is the server's settings beside the ones the harness gives every process.
	env map[string]string
	// process is the server that serves now.
	process *dispatchProcess
	// base is the GitHub time the run's objects count from.
	base time.Time
	// short, partial and unplaced are S, P and N.
	short, partial, unplaced bootReadsRerun
	// restartSeq is the sequence of the message the purge removed last: every repair message of
	// the second boot comes after it.
	restartSeq uint64
	// firstMetrics is what the first boot's /metrics served before it stopped.
	firstMetrics string
	// gapsBefore is the first boot's count of gap messages.
	gapsBefore float64
	// readsBeforeResults and readsAfterWindow are the repair's reads before the results reads and
	// after the window's pass.
	readsBeforeResults, readsAfterWindow []string
	// pagesBeforeResults and pagesAfterWindow are the pages of H1's status list read before the
	// results reads and after the window's pass.
	pagesBeforeResults, pagesAfterWindow []string
	// preBindSeq is the stream sequence of R0's delivery, published before the server first bound.
	preBindSeq uint64
	// bound is dispatch-ci as the hub answered it once the first boot's intake had bound.
	bound *nats.ConsumerInfo
}

// newBootReadsServer makes the main step's database, hub, GitHub and settings, with settings files
// files.
func newBootReadsServer(t *testing.T, files []string) *bootReadsServer {
	t.Helper()
	database := storetest.Open(t)
	s := &bootReadsServer{t: t, database: database, databaseURL: databaseURLOf(t, database), base: time.Now().UTC().Add(-time.Hour).Truncate(time.Second)}
	cluster := testnats.LargeFileStoreLimit.StartCluster(t, 3)
	s.natsURL = cluster.Servers[0].URL()
	conn := testnats.Connect(t, s.natsURL)
	t.Cleanup(conn.Close)
	changes, err := topologyapply.Apply(testwait.Context(t), conn, hubtopology.Declared())
	if err != nil {
		t.Fatalf("apply the hub's topology before the server starts: %v", err)
	}
	for _, change := range changes {
		t.Logf("the hub's topology: %s", change)
	}
	bustest.ProvisionStream(t, []string{s.natsURL}, testnatsstream.Settings{})
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	if _, err := js.ConsumerInfo(bus.Stream, bus.DispatchCIDurable); !errors.Is(err, nats.ErrConsumerNotFound) {
		t.Fatalf("dispatch-ci before the server starts: %v, want %v: the server's intake must make it", err, nats.ErrConsumerNotFound)
	}
	s.lane = &bootReadsLane{t: t, js: js}
	s.preBindSeq = s.lane.checkRun("completed", bootReadsRunObject(bootReadsH1, bootReadsRunR0, bootReadsSuiteZ, bootReadsWorkflowZ, "pre-bind",
		s.base, s.base.Add(time.Minute), "success"))
	s.github = newBootReadsGitHub(t)
	s.buildReruns()
	s.owe()
	s.seed()
	s.env = bootReadsSettings(t, s.github.counter.URL(), bootReadsWorker(t), files)
	s.binary = cmdtest.Build(t, "envoy-dispatch", serverTag)
	return s
}

// bootReadsSettings is the server's settings: files' values, a later file's over an earlier one's,
// the settings a test supplies (suppliedValues) with the API base apiBase and the conflict worker
// workerURL, and the run's test settings.
func bootReadsSettings(t *testing.T, apiBase, workerURL string, files []string) map[string]string {
	t.Helper()
	read := make([]settingsFile, 0, len(files))
	for _, file := range files {
		read = append(read, readSettingsFile(t, file))
	}
	env := settingsFileValues(read...)
	maps.Copy(env, suppliedValues(t))
	env["DISPATCH_GITHUB_API_BASE"] = apiBase
	env["DISPATCH_MERGE_WINDOW_WORKER_URL"] = workerURL
	maps.Copy(env, bootReadsTestSettings())
	return env
}

// seed stores the project, both issues and both pull requests' rows before the server starts.
func (s *bootReadsServer) seed() {
	s.t.Helper()
	ctx := testwait.Context(s.t)
	if _, err := s.database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee, default_repo) values ($1, 'Legion', 'alice', $2)`,
		bootReadsProject, bootReadsRepo); err != nil {
		s.t.Fatalf("seed the project: %v", err)
	}
	for i, pull := range bootReadsPulls {
		if _, err := s.database.Pool.Exec(ctx, `insert into issues (key, project_key, number, title, created_by, rank)
			values ($1, $2, $3, $4, '{"kind":"user","id":"alice"}', $5)`, pull.issue, bootReadsProject, i+1, pull.title, string(rune('U'+i))); err != nil {
			s.t.Fatalf("seed the issue %s: %v", pull.issue, err)
		}
		var eventAt any
		if pull.eventAgo > 0 {
			eventAt = time.Now().Add(-pull.eventAgo)
		}
		if _, err := s.database.Pool.Exec(ctx, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, title,
			url, event_at, checked_at, attribution_rule) values ($1, $2, $3, $4, 'main', 'open', $5, $6, $7, $8, now(), $9)`,
			bootReadsRepo, pull.number, pull.head, pull.branch, pull.issue, pull.issue+": "+pull.title,
			fmt.Sprintf("https://github.com/%s/pull/%d", bootReadsRepo, pull.number), eventAt, delivery.AttributionRuleVersion); err != nil {
			s.t.Fatalf("seed the pull request #%d: %v", pull.number, err)
		}
	}
}

// start starts the server, label naming the boot in a failure, and waits until it serves.
func (s *bootReadsServer) start(label string) *dispatchProcess {
	s.t.Helper()
	process := startDispatchProcessWith(s.t, s.databaseURL, dispatchOptions{NATSURL: s.natsURL, SkipProvision: true, Env: s.env,
		Binary: s.binary, Without: []string{"DISPATCH_TEST_HORIZON_STALL_AFTER", "DISPATCH_TEST_HORIZON_WARN_EVERY", "DISPATCH_TEST_POOL_BUDGET"}})
	if process.budget > 0 {
		s.t.Fatalf("this Postgres cannot serve production's pool sizes (the harness's budget is %d), and the run sets no test setting but its own seven: run it on a full-size server", process.budget)
	}
	logOutputOnFailure(s.t, "envoy-dispatch, "+label, process)
	process.waitHealthy(s.t)
	s.process = process
	return process
}

// awaitLoops waits for the line of each loop's first pass in process, the merge window's only in
// the first boot.
func (s *bootReadsServer) awaitLoops(process *dispatchProcess, firstBoot bool) {
	s.t.Helper()
	for _, loop := range bootReadsLoops {
		if loop.firstBootOnly && !firstBoot {
			continue
		}
		bootReadsAwait(s.t, loop.name+"'s line "+loop.line, func() (string, bool) {
			return "no such line yet", process.Output.Lines(loop.line) != ""
		})
		first, _, _ := strings.Cut(process.Output.Lines(loop.line), "\n")
		s.t.Logf("%s: %s", loop.name, first)
	}
}

// gap stores a trusted success of ci/gapped, stops the server, publishes a newer failure with no
// marker, purges the lane through it with envoy-dispatch ci-purge, and starts the server again; it
// returns once the second boot's intake has counted and logged the purge's row.
func (s *bootReadsServer) gap(first *dispatchProcess) {
	t := s.t
	t.Helper()
	s.lane.awaitApplied(s.lane.status(bootReadsStatusBody(bootReadsH1, bootReadsGapped, "success", 9001, s.base, bootReadsTrustedSender())))
	s.firstMetrics = bootReadsMetrics(t, first)
	before, counted := bootReadsSample(s.firstMetrics, bootReadsGapCounter)
	if counted && before != 0 {
		t.Fatalf("the first boot counted %v gap messages before any gap", before)
	}
	s.gapsBefore = before
	first.Terminate(t)
	first.WaitExit(t, "SIGTERM")
	failure := s.lane.status(bootReadsStatusBody(bootReadsH1, bootReadsGapped, "failure", 9002, s.base.Add(time.Minute), bootReadsTrustedSender()))
	out := s.purge(failure + 1)
	t.Logf("envoy-dispatch ci-purge --seq %d:\n%s", failure+1, out)
	if want := fmt.Sprintf("ci-purge: purged stream messages before sequence %d", failure+1); !strings.Contains(out, want) || !strings.Contains(out, "ci-purge: committed the gap") {
		t.Fatalf("ci-purge wrote %q, want the gap committed and %q", out, want)
	}
	if rows := s.gapRows(); len(rows) != 1 || rows[0].first > failure || rows[0].last < failure || !rows[0].closed || rows[0].counted {
		t.Fatalf("ci_event_gaps holds %+v after the purge, want one closed row not yet counted holding sequence %d", rows, failure)
	}
	s.restartSeq = failure
	second := s.start("the boot after the purge")
	bootReadsAwait(t, "the second boot's ERROR line of the row ci-purge wrote", func() (string, bool) {
		lines := second.Output.Lines(`msg="` + bootReadsGapLine + `"`)
		return lines, strings.Contains(lines, "reason=recorded_outside_the_intake")
	})
	t.Logf("the gap's line: %s", strings.TrimSpace(second.Output.Lines(`msg="`+bootReadsGapLine+`"`)))
	bootReadsAwait(t, bootReadsGapCounter+" up by 1 and the row counted", func() (string, bool) {
		after, _ := bootReadsSample(bootReadsMetrics(t, second), bootReadsGapCounter)
		rows := s.gapRows()
		return fmt.Sprintf("%s %v (the first boot's %v), rows %+v", bootReadsGapCounter, after, before, rows), after == before+1 && len(rows) == 1 && rows[0].counted
	})
	t.Logf("the gap's counter %s is up by 1 and its row %+v is counted; the alert policy dispatch-ci-intake-gap matches the line and names envoy-dispatch ci-backfill",
		bootReadsGapCounter, s.gapRows())
}

// purge runs `envoy-dispatch ci-purge --seq seq` as an operator runs it and answers its output.
func (s *bootReadsServer) purge(seq uint64) string {
	s.t.Helper()
	home := s.t.TempDir()
	token := writeFile(s.t, "operator-token", "boot-reads-operator\n")
	cmd := exec.CommandContext(testwait.Context(s.t), s.binary, "ci-purge", "--seq", strconv.FormatUint(seq, 10), "--token-file", token)
	cmd.Dir = home
	cmd.Env = []string{"HOME=" + home, "XDG_CONFIG_HOME=" + home, "DATABASE_URL=" + s.databaseURL, "NATS_URLS=" + s.natsURL}
	out, err := cmd.CombinedOutput()
	if err != nil {
		s.t.Fatalf("envoy-dispatch ci-purge --seq %d: %v\n%s", seq, err, out)
	}
	return string(out)
}

// bootReadsGapRow is one row of ci_event_gaps.
type bootReadsGapRow struct {
	// first and last are its sequences.
	first, last uint64
	// closed and counted say whether its closed_at and counted_at are set.
	closed, counted bool
}

// gapRows reads ci_event_gaps in the order its rows were written.
func (s *bootReadsServer) gapRows() []bootReadsGapRow {
	s.t.Helper()
	rows, err := s.database.Pool.Query(context.Background(), `select first_seq, last_seq, closed_at is not null, counted_at is not null
		from ci_event_gaps order by id`)
	if err != nil {
		s.t.Fatalf("read ci_event_gaps: %v", err)
	}
	defer rows.Close()
	var gaps []bootReadsGapRow
	for rows.Next() {
		var first, last int64
		var row bootReadsGapRow
		if err := rows.Scan(&first, &last, &row.closed, &row.counted); err != nil {
			s.t.Fatalf("read ci_event_gaps: %v", err)
		}
		row.first, row.last = uint64(first), uint64(last)
		gaps = append(gaps, row)
	}
	if err := rows.Err(); err != nil {
		s.t.Fatalf("read ci_event_gaps: %v", err)
	}
	return gaps
}

// deliverH1 publishes the lane messages (i) to (vi) about H1 and waits until the intake applied
// them.
func (s *bootReadsServer) deliverH1() {
	s.t.Helper()
	l, base, h := s.lane, s.base, bootReadsH1
	l.checkRun("created", bootReadsRunObject(h, bootReadsRunR1, bootReadsSuiteA, bootReadsWorkflowA, bootReadsNameR1, base.Add(time.Minute), time.Time{}, ""))
	l.workflowRun(bootReadsWorkflowRunObject(h, bootReadsWorkflowA, bootReadsSuiteA, 1, "failure", base, base.Add(6*time.Minute)))
	l.checkSuite(bootReadsSuiteObject(h, bootReadsPulls[0].number, bootReadsSuiteA, 1, "failure", base, base.Add(6*time.Minute)))
	l.checkRun("completed", bootReadsRunObject(h, bootReadsRunR2, bootReadsSuiteU, bootReadsWorkflowU, bootReadsNameR2, base.Add(time.Minute), base.Add(3*time.Minute), "success"))
	l.checkRun("completed", bootReadsRunObject(h, bootReadsRunR2, bootReadsSuiteU, bootReadsWorkflowU, bootReadsNameR2, base.Add(time.Minute), base.Add(4*time.Minute), "failure"))
	l.workflowRun(bootReadsWorkflowRunObject(h, bootReadsWorkflowU, bootReadsSuiteU, 1, "success", base, base.Add(5*time.Minute)))
	l.checkSuite(bootReadsSuiteObject(h, bootReadsPulls[0].number, bootReadsSuiteU, 1, "success", base, base.Add(5*time.Minute)))
	for _, rerun := range []bootReadsRerun{s.short, s.partial, s.unplaced} {
		l.rerun(rerun)
	}
	l.checkRun("completed", bootReadsRunObject(h, bootReadsRunR3, bootReadsSuiteW, bootReadsWorkflowW, bootReadsNameR3, base.Add(time.Minute), base.Add(2*time.Minute), "success"))
	l.checkRun("completed", bootReadsRunObject(h, bootReadsRunW2, bootReadsSuiteW, bootReadsWorkflowW, bootReadsNameW2, base.Add(time.Minute), base.Add(2*time.Minute), "success"))
	l.workflowRun(bootReadsWorkflowRunObject(h, bootReadsWorkflowW, bootReadsSuiteW, 1, "success", base, base.Add(3*time.Minute)))
	l.checkSuite(bootReadsSuiteObject(h, bootReadsPulls[0].number, bootReadsSuiteW, 2, "success", base, base.Add(3*time.Minute)))
	l.awaitApplied(l.last)
}

// awaitRepairs waits for the record to hold R1 completed, R2 resolved, S whole and N whole.
func (s *bootReadsServer) awaitRepairs() {
	s.t.Helper()
	s.awaitHead("R1 completed", func(head cievents.Head) (string, bool) {
		run, held := bootReadsRunIn(head, bootReadsRunR1)
		return fmt.Sprintf("held %t: %+v", held, run), held && run.Status == "completed" && run.Conclusion == "failure"
	})
	s.awaitHead("R2 resolved", func(head cievents.Head) (string, bool) {
		run, held := bootReadsRunIn(head, bootReadsRunR2)
		return fmt.Sprintf("held %t: %+v", held, run), held && !run.Unresolved && run.Status == "completed" && run.Conclusion == "success"
	})
	for _, rerun := range []bootReadsRerun{s.short, s.unplaced} {
		s.awaitHead(rerun.name+" whole", func(head cievents.Head) (string, bool) {
			held := slices.ContainsFunc(head.Suites, func(suite cievents.Suite) bool { return suite.ID == rerun.suite && suite.Status == "completed" })
			gaps := bootReadsSuiteGaps(head, rerun.suite)
			return fmt.Sprintf("held %t, gaps %+v", held, gaps), held && len(gaps) == 0
		})
	}
}

// markedFlow runs (vii): the success of ci/marked, the marker after it and its read, and three
// times a newer success, a marker and its read. A need still standing after a failed or cut read
// comes due again within DISPATCH_TEST_CI_OVERDUE_AFTER, so the 502 and the cut list are each held
// until the next success and its marker are published, which replaces the need before the answer
// lands; the first answer and the last are each held until the record was read, so the first's
// failure is the context's newest when it lands.
func (s *bootReadsServer) markedFlow() {
	t := s.t
	t.Helper()
	base := s.base.Add(10 * time.Minute)
	sender := bootReadsTrustedSender()
	status := func(id int64, state string, minute int) map[string]any {
		return bootReadsStatusBody(bootReadsH1, bootReadsMarked, state, id, base.Add(time.Duration(minute)*time.Minute), sender)
	}
	newer := func(round int) uint64 {
		s.lane.status(status(9101+2*int64(round), "success", 2*round))
		return s.lane.marker(status(9102+2*int64(round), "success", 2*round+1))
	}
	ciCreator := bootReadsCreator("legion-ci[bot]", 4242)
	verifier := bootReadsCreator("legion-verify[bot]", 41898282)
	trusted := cievidence.Status{ID: 9101, Context: bootReadsMarked, State: "success", CreatedAt: base, CreatorLogin: "legion-ci[bot]", CreatorID: 4242}
	failure := cievidence.Status{ID: 9102, Context: bootReadsMarked, State: "failure", CreatedAt: base.Add(time.Minute),
		CreatorLogin: "legion-verify[bot]", CreatorID: 41898282}

	s.lane.awaitApplied(s.lane.status(status(9101, "success", 0)))
	s.awaitMarked("the trusted success", trusted)
	s.lane.awaitApplied(s.lane.marker(status(9102, "failure", 1)))
	s.github.awaitStatusRead(1)
	s.requireIncomplete("from the first marker until the fake answers its read")
	s.github.answerStatus(http.StatusOK, "", []any{bootReadsListedStatus(9102, bootReadsMarked, "failure", failure.CreatedAt, verifier),
		bootReadsListedStatus(9101, bootReadsMarked, "success", base, ciCreator)})
	s.awaitMarked("the first answer, a failure by a Bot", failure)
	s.requireByCreator("after the first answer", failure, trusted)

	s.lane.awaitApplied(newer(1))
	s.github.awaitStatusRead(2)
	s.requireIncomplete("from the second marker until the fake answers its read")
	marker := newer(2)
	s.github.answerStatus(http.StatusBadGateway, "", map[string]any{"message": "Server Error"})
	s.lane.awaitApplied(marker)
	s.awaitStatusAnswers(2)
	s.requireIncomplete("after the 502 answer")

	s.github.awaitStatusRead(3)
	s.requireIncomplete("from the third marker until the fake answers its read")
	marker = newer(3)
	s.github.setLaterPage(2, http.StatusBadGateway, map[string]any{"message": "Server Error"})
	s.github.answerStatus(http.StatusOK, s.github.nextLink(2), bootReadsOtherContexts(base, ciCreator))
	s.lane.awaitApplied(marker)
	s.awaitStatusAnswers(3)
	s.requireIncomplete("after the list cut at its failed page 2")
	s.requireByCreator("after the list cut at its failed page 2, which proves no creator absent", failure)
	s.requireNoOtherContext()

	s.github.awaitStatusRead(4)
	s.requireIncomplete("from the fourth marker until the fake answers its read")
	s.github.answerStatus(http.StatusOK, "", []any{bootReadsListedStatus(9108, bootReadsMarked, "success", base.Add(7*time.Minute), nil),
		bootReadsListedStatus(9107, bootReadsMarked, "success", base.Add(6*time.Minute), ciCreator),
		bootReadsListedStatus(9102, bootReadsMarked, "failure", failure.CreatedAt, verifier)})
	s.awaitMarked("ci/marked's last answer, a success of no creator", cievidence.Status{ID: 9108, Context: bootReadsMarked, State: "success",
		CreatedAt: base.Add(7 * time.Minute)})
}

// marked is what the record holds of ci/marked: its served status, whether it serves one, and
// whether a gap names the context, which makes it an incomplete read.
func (s *bootReadsServer) marked() (status cievidence.Status, held, incomplete bool) {
	head := s.head(bootReadsH1)
	for _, served := range head.Statuses {
		if served.Context == bootReadsMarked {
			status, held = served, true
		}
	}
	incomplete = slices.ContainsFunc(head.Missing, func(gap cievents.Gap) bool { return gap.Name == bootReadsMarked })
	return status, held, incomplete
}

// requireIncomplete fails the run unless the record holds ci/marked as an incomplete read now, with
// no decided status in its place: an older one kept or restored would be read once the gap went.
func (s *bootReadsServer) requireIncomplete(when string) {
	s.t.Helper()
	if status, held, incomplete := s.marked(); !incomplete || held && status.State != "" {
		s.t.Fatalf("%s the record holds ci/marked as %+v (held %t, incomplete %t), want an incomplete read with no decided status",
			when, status, held, incomplete)
	}
	s.t.Logf("%s the record holds ci/marked as an incomplete read", when)
}

// requireByCreator fails the run unless the record holds each of want as its creator's newest
// status of ci/marked (Head.StatusesByCreator).
func (s *bootReadsServer) requireByCreator(when string, want ...cievidence.Status) {
	s.t.Helper()
	held := s.head(bootReadsH1).StatusesByCreator
	for _, w := range want {
		if !slices.ContainsFunc(held, func(got cievidence.Status) bool {
			return got.Context == w.Context && got.ID == w.ID && got.State == w.State && got.CreatedAt.Equal(w.CreatedAt) &&
				got.CreatorLogin == w.CreatorLogin && got.CreatorID == w.CreatorID
		}) {
			s.t.Fatalf("%s the record's newest status of each creator is %+v, want %+v among them", when, held, w)
		}
	}
	s.t.Logf("%s the record holds each creator's newest status %+v", when, want)
}

// requireNoOtherContext fails the run if the record holds a status of a context only the cut list
// named: the repair's answer for ci/marked writes no row of another context.
func (s *bootReadsServer) requireNoOtherContext() {
	s.t.Helper()
	head := s.head(bootReadsH1)
	for _, held := range slices.Concat(head.Statuses, head.StatusesByCreator) {
		if strings.HasPrefix(held.Context, "ci/other-") {
			s.t.Fatalf("the record holds %+v, which only the cut list of ci/marked's read named", held)
		}
	}
}

// awaitMarked waits for the record to hold want as ci/marked's status, not an incomplete read.
func (s *bootReadsServer) awaitMarked(what string, want cievidence.Status) {
	s.t.Helper()
	bootReadsAwait(s.t, what, func() (string, bool) {
		status, held, incomplete := s.marked()
		holds := held && !incomplete && status.ID == want.ID && status.State == want.State && status.CreatedAt.Equal(want.CreatedAt) &&
			status.CreatorLogin == want.CreatorLogin && status.CreatorID == want.CreatorID
		return fmt.Sprintf("ci/marked %+v, held %t, incomplete %t; want %+v", status, held, incomplete, want), holds
	})
	s.t.Logf("%s: the record holds ci/marked as %+v", what, want)
}

// awaitStatusAnswers waits until the lane holds n status answers of the repair and the intake has
// applied the last.
func (s *bootReadsServer) awaitStatusAnswers(n int) {
	s.t.Helper()
	var last uint64
	bootReadsAwait(s.t, fmt.Sprintf("the lane to hold %d status answers", n), func() (string, bool) {
		var answers []bootReadsRepair
		for _, repair := range s.lane.repairs(s.restartSeq) {
			if repair.read.Kind == contracts.GithubStatusKind {
				answers = append(answers, repair)
			}
		}
		if len(answers) > 0 {
			last = answers[len(answers)-1].seq
		}
		return fmt.Sprintf("%d status answers", len(answers)), len(answers) >= n
	})
	s.lane.awaitApplied(last)
}

// readResultsAndWindow writes H1's issue's Verification document, reads both results routes of the
// issue and waits for one more merge window reconcile pass, keeping the repair's reads before the
// reads and after the pass.
func (s *bootReadsServer) readResultsAndWindow() {
	t := s.t
	t.Helper()
	key := bootReadsPulls[0].issue
	s.process.call(t, http.MethodPost, "/api/v1/issues/"+key+"/artifacts",
		encodedBody(t, map[string]string{"name": "verification.md", "content": bootReadsVerification}), http.StatusCreated)
	s.readsBeforeResults, s.pagesBeforeResults = s.repairReads(), s.statusListPages()
	passes := strings.Count(s.process.Output.String(), bootReadsWindowPassLine)
	for _, path := range []string{"/api/v1/issues/" + key + "/results", "/api/v2/issues/" + key + "/checks"} {
		t.Logf("GET %s: %.1500s", path, s.process.call(t, http.MethodGet, path, "", http.StatusOK))
	}
	bootReadsAwaitFor(t, delivery.WindowReconcileInterval+bootReadsWait, "one more merge window reconcile pass", func() (string, bool) {
		now := strings.Count(s.process.Output.String(), bootReadsWindowPassLine)
		return fmt.Sprintf("%d passes, %d before the results reads", now, passes), now > passes
	})
	s.readsAfterWindow, s.pagesAfterWindow = s.repairReads(), s.statusListPages()
}

// assert runs the main step's assertions, each a subtest named after it; approvalCheck says the
// settings set the merge window's approval check.
func (s *bootReadsServer) assert(approvalCheck bool) {
	t := s.t
	requests := s.github.counter.Requests()
	t.Logf("the fake's requests by kind and caller: %s", s.github.counter.Summary())

	t.Run("the server runs the hooks, the short repair waits and the five test settings, and no other", func(t *testing.T) {
		want := bootReadsTestSettings()
		var unwanted []string
		for _, entry := range s.process.Cmd.Env {
			name, value, _ := strings.Cut(entry, "=")
			if !strings.HasPrefix(name, "DISPATCH_TEST_") {
				continue
			}
			t.Logf("test setting %s=%s", name, value)
			if expected, wanted := want[name]; wanted {
				if value != expected {
					t.Errorf("%s=%q, want %q", name, value, expected)
				}
				delete(want, name)
				continue
			}
			unwanted = append(unwanted, name)
		}
		if len(unwanted) > 0 || len(want) > 0 {
			t.Errorf("the server runs the test settings %v beside the run's and lacks %v", unwanted, slices.Sorted(maps.Keys(want)))
		}
	})

	t.Run("check-run, check-suite, status and rollup reads are 0 apart from the named reads, each counted and printed", func(t *testing.T) {
		counts := map[string]int{}
		var unnamed []string
		for _, r := range requests {
			switch {
			case r.Kind == githubtest.GraphQLCheckSuites:
				counts["the merge window's reads of Dispatch's own approval check"]++
			case r.Kind == githubtest.WorkflowRuns && strings.Contains(r.Path, "/actions/workflows/"):
				counts["the CI-results repair's listings of workflow runs"]++
				t.Logf("the CI-results repair's listing: %s", bootReadsTarget(r))
			case !bootReadsCIKind(r.Kind):
				continue
			case s.github.ownCheckRead(r):
				counts["the merge-window evaluator's reads of Dispatch's own check runs"]++
				t.Logf("the evaluator's read of Dispatch's own check runs: %s", bootReadsTarget(r))
			case bootReadsStatusListRead(r):
				counts["the repair's pages of H1's status list, under "+bootReadsStatusListCaller]++
				t.Logf("the repair's status-list page: %s (%s)", bootReadsTarget(r), r.UserAgent)
			case r.UserAgent == ciRepairUserAgent:
				counts["the repair's reads under ci_repair"]++
				t.Logf("the repair's read: %s", bootReadsTarget(r))
			default:
				unnamed = append(unnamed, fmt.Sprintf("%s (%s, %s)", bootReadsTarget(r), r.Kind, r.UserAgent))
			}
		}
		for _, name := range slices.Sorted(maps.Keys(counts)) {
			t.Logf("%s: %d", name, counts[name])
		}
		if len(unnamed) > 0 {
			t.Errorf("the fake took %d check-run, check-suite, status or rollup reads that are none of the named reads:\n%s", len(unnamed), strings.Join(unnamed, "\n"))
		}
	})

	t.Run("the repair's reads under ci_repair are exactly these five, each once, and its status-list reads five pages in four reads under their own caller", func(t *testing.T) {
		got, want := s.repairReads(), s.wantRepairReads()
		slices.Sort(got)
		slices.Sort(want)
		for _, read := range got {
			t.Logf("ci_repair: %s", read)
		}
		if !slices.Equal(got, want) {
			t.Errorf("the repair read\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
		pages, wantPages := s.statusListPages(), bootReadsWantStatusListPages()
		for _, page := range pages {
			t.Logf("%s: %s", bootReadsStatusListCaller, page)
		}
		if !slices.Equal(pages, wantPages) {
			t.Errorf("the fake took the status-list pages\n%s\nwant, in this order\n%s", strings.Join(pages, "\n"), strings.Join(wantPages, "\n"))
		}
		samples := gitHubSamples(t, bootReadsMetrics(t, s.process))
		for _, row := range []struct {
			caller string
			want   int
		}{{cievents.RepairCaller, len(want)}, {bootReadsStatusListCaller, len(wantPages)}} {
			calls := bootReadsInstallationCalls(samples, row.caller)
			t.Logf("the second boot's envoy_dispatch_github_requests_total{caller=%q} with an installation's token: %v", row.caller, calls)
			if calls != float64(row.want) {
				t.Errorf("the server counts %v calls under %s, want %d", calls, row.caller, row.want)
			}
		}
	})

	t.Run("no read names H2, P, W, R3, R0, ci/gapped, GraphQL's status context or the combined status", func(t *testing.T) {
		names := s.forbiddenNames()
		var offending []string
		for _, r := range requests {
			if s.github.ownCheckRead(r) {
				continue
			}
			target := bootReadsTarget(r)
			for _, value := range bootReadsValues(r) {
				if what, named := names[value]; named {
					offending = append(offending, target+" names "+what)
				}
			}
			_, rest, ok := bootReadsSplitRepoPath(r.Path)
			switch {
			case ok && strings.HasPrefix(rest, "/commits/") && strings.HasSuffix(rest, "/status"):
				offending = append(offending, target+" reads a commit's combined status")
			case ok && strings.HasPrefix(rest, "/statuses/"):
				offending = append(offending, target+" reads a commit's statuses")
			case ok && strings.HasPrefix(rest, "/commits/") && strings.HasSuffix(rest, "/statuses") && !bootReadsStatusListRead(r):
				offending = append(offending, target+" reads a status list no marker of ci/marked owes")
			case r.Path == "/graphql" && (r.Kind == githubtest.Statuses || r.Kind == githubtest.Rollups):
				offending = append(offending, target+" reads a status context or a rollup through GraphQL")
			}
		}
		for _, repair := range s.lane.repairs(s.restartSeq) {
			if repair.read.ObjectName == bootReadsGapped {
				offending = append(offending, fmt.Sprintf("the repair message %d names %s", repair.seq, bootReadsGapped))
			}
		}
		if len(offending) > 0 {
			t.Errorf("%d reads name what no event reached or no marker owes:\n%s", len(offending), strings.Join(offending, "\n"))
		}
	})

	t.Run("the lane holds those repair messages, and the rows they wrote carry their ids", func(t *testing.T) {
		repairs := s.lane.repairs(s.restartSeq)
		byRun := map[int64][]string{}
		var statuses []bootReadsRepair
		for _, repair := range repairs {
			t.Logf("repair message %d %s: %s %d %q, need %s, status %d, reason %s", repair.seq, repair.id, repair.read.Kind,
				repair.read.ObjectID, repair.read.ObjectName, repair.read.Need, repair.read.Status, repair.read.Reason)
			switch repair.read.Kind {
			case contracts.GithubCheckRun:
				byRun[repair.read.ObjectID] = append(byRun[repair.read.ObjectID], repair.id)
			case contracts.GithubStatusKind:
				statuses = append(statuses, repair)
			}
		}
		for _, id := range []int64{bootReadsRunR1, bootReadsRunR2, s.short.withheld} {
			if stored := s.runDelivery(id); !slices.Contains(byRun[id], stored) {
				t.Errorf("check run %d carries the id %q, none of the repair messages %v the lane holds of it", id, stored, byRun[id])
			}
		}
		for _, rerun := range []bootReadsRerun{s.short, s.unplaced} {
			for _, id := range rerun.ids[1] {
				if len(byRun[id]) == 0 {
					t.Errorf("the lane holds no repair message of run %d, which %s's listing names", id, rerun.name)
				}
			}
		}
		if len(statuses) != 4 {
			t.Fatalf("the lane holds %d status answers of the repair, want four", len(statuses))
		}
		if stored := s.statusDelivery(bootReadsMarked); stored != statuses[3].id {
			t.Errorf("ci/marked carries the id %q, want the last status answer's %q", stored, statuses[3].id)
		}
	})

	t.Run("the results reads and the window pass leave the ci_repair count at five and the status-list count at five pages", func(t *testing.T) {
		if len(s.readsBeforeResults) != 5 || len(s.readsAfterWindow) != 5 || len(s.pagesBeforeResults) != 5 || len(s.pagesAfterWindow) != 5 {
			t.Errorf("the repair made %d reads and %d status-list pages before the results reads, and %d and %d after the window's pass, want five each:\n%s",
				len(s.readsBeforeResults), len(s.pagesBeforeResults), len(s.readsAfterWindow), len(s.pagesAfterWindow),
				strings.Join(slices.Concat(s.readsAfterWindow, s.pagesAfterWindow), "\n"))
		}
	})

	t.Run("dispatch-ci is the intake's own, made at its first bind with Dispatch's filters, and no message published before the bind reached the record", func(t *testing.T) {
		filters, want := slices.Sorted(slices.Values(s.bound.Config.FilterSubjects)), slices.Sorted(slices.Values(contracts.DispatchCIFilterSubjects()))
		if !slices.Equal(filters, want) {
			t.Errorf("dispatch-ci filters %v, want %v", filters, want)
		}
		if s.bound.Config.DeliverPolicy != nats.DeliverNewPolicy || s.bound.Delivered.Stream < s.preBindSeq {
			t.Errorf("dispatch-ci was made with deliver policy %v, delivered to stream sequence %d, want new messages only, past R0's %d",
				s.bound.Config.DeliverPolicy, s.bound.Delivered.Stream, s.preBindSeq)
		}
		var rows int
		if err := s.database.Pool.QueryRow(context.Background(), `select (select count(*) from ci_check_runs where check_run_id = $1)
			+ (select count(*) from ci_check_suites where check_suite_id = $2) + (select count(*) from ci_workflow_runs where run_id = $3)`,
			bootReadsRunR0, bootReadsSuiteZ, bootReadsWorkflowZ).Scan(&rows); err != nil {
			t.Fatalf("read R0's rows: %v", err)
		}
		if rows != 0 {
			t.Errorf("the record holds %d rows of R0, its suite or its workflow run, published at stream sequence %d before the bind", rows, s.preBindSeq)
		}
	})

	t.Run("the server's counter shows no ci_backfill call", func(t *testing.T) {
		second := gitHubSamples(t, bootReadsMetrics(t, s.process))
		for _, boot := range []struct {
			label   string
			samples []gitHubSample
		}{{"the first boot", gitHubSamples(t, s.firstMetrics)}, {"the second boot", second}} {
			calls := counted(boot.samples, "envoy_dispatch_github_requests_total", map[string]string{"caller": "ci_backfill"})
			t.Logf("%s's envoy_dispatch_github_requests_total{caller=\"ci_backfill\"}: %v", boot.label, calls)
			if calls != 0 {
				t.Errorf("%s's counter shows %v ci_backfill calls", boot.label, calls)
			}
		}
		if repair := counted(second, "envoy_dispatch_github_requests_total", map[string]string{"caller": cievents.RepairCaller}); repair == 0 {
			t.Errorf("the second boot's counter shows no ci_repair call either, so its count of ci_backfill calls says nothing")
		}
		for _, r := range requests {
			if r.UserAgent == ciBackfillUserAgent {
				t.Errorf("the fake took %s from the backfill's User-Agent", bootReadsTarget(r))
			}
		}
	})

	t.Run("the record holds ci/gapped as an incomplete read to the end of the run", func(t *testing.T) {
		head := s.head(bootReadsH1)
		if !slices.ContainsFunc(head.Missing, func(gap cievents.Gap) bool {
			return gap.Name == bootReadsGapped && gap.Reason == cievents.GapStatusBeforeLaneGap
		}) {
			t.Errorf("H1's gaps are %+v, want ci/gapped read as incomplete after the lane gap", head.Missing)
		}
	})

	if approvalCheck {
		t.Run("the merge window reads Dispatch's own approval check in its open-list queries alone", func(t *testing.T) {
			lists, suites := s.github.approvalQueries()
			if n := s.github.counter.Count(githubtest.GraphQLCheckSuites); n < 1 || n != lists || suites != lists {
				t.Errorf("the fake took %d GraphQL reads of check suites, %d queries asking checkSuites, want at least one and exactly the %d open-list queries holding approvalCheck:",
					n, suites, lists)
			}
		})
		return
	}
	t.Run("production's merge window reads no approval check", func(t *testing.T) {
		if n := s.github.counter.Count(githubtest.GraphQLCheckSuites); n != 0 {
			t.Errorf("the fake took %d GraphQL reads of check suites with no approval check set", n)
		}
	})
}

// wantRepairReads are the five reads the repair owes under ci_repair: R1, R2, S's missing run and
// page 1 of S's and of N's newest attempt.
func (s *bootReadsServer) wantRepairReads() []string {
	return []string{
		fmt.Sprintf("GET %s/check-runs/%d", bootReadsRepoPath, bootReadsRunR1),
		fmt.Sprintf("GET %s/check-runs/%d", bootReadsRepoPath, bootReadsRunR2),
		fmt.Sprintf("GET %s/check-runs/%d", bootReadsRepoPath, s.short.withheld),
		"GET " + s.short.listingPath(),
		"GET " + s.unplaced.listingPath(),
	}
}

// bootReadsWantStatusListPages are the pages of H1's status list the four markers' reads take, in
// order: page 1 each, and the third read's page 2, whose 502 cuts it.
func bootReadsWantStatusListPages() []string {
	page := func(n int) string { return fmt.Sprintf("GET %s?per_page=100&page=%d", bootReadsStatusListPath(), n) }
	return []string{page(1), page(1), page(1), page(2), page(1)}
}

// repairReads are the CI reads of the repair's client the fake took, in order: every request with
// its User-Agent but its credential reads and the status-list pages.
func (s *bootReadsServer) repairReads() []string {
	var reads []string
	for _, r := range s.github.counter.Requests() {
		if r.UserAgent == ciRepairUserAgent && !bootReadsCredentialRead(r) && !bootReadsStatusListRead(r) {
			reads = append(reads, bootReadsTarget(r))
		}
	}
	return reads
}

// statusListPages are the pages of H1's status list the fake took, in order, whichever client sent
// them: the repair's status-list reader has a User-Agent of its own, and the counter's caller kind
// tells its pages apart.
func (s *bootReadsServer) statusListPages() []string {
	var pages []string
	for _, r := range s.github.counter.Requests() {
		if bootReadsStatusListRead(r) {
			pages = append(pages, bootReadsTarget(r))
		}
	}
	return pages
}

// bootReadsStatusListPath is the path of H1's status list.
func bootReadsStatusListPath() string {
	return bootReadsRepoPath + "/commits/" + bootReadsH1 + "/statuses"
}

// bootReadsStatusListRead reports whether r reads a page of H1's status list.
func bootReadsStatusListRead(r githubtest.Request) bool {
	return r.Method == http.MethodGet && r.Path == bootReadsStatusListPath()
}

// bootReadsInstallationCalls is the server's count of calls under caller made with an installation's
// token: the App's own calls, its token mints among them, count under an installation of app-<id>.
func bootReadsInstallationCalls(samples []gitHubSample, caller string) float64 {
	var total float64
	for _, sample := range samples {
		if sample.name == "envoy_dispatch_github_requests_total" && sample.labels["caller"] == caller &&
			!strings.HasPrefix(sample.labels["installation"], "app-") {
			total += sample.value
		}
	}
	return total
}

// forbiddenNames are the values no read may hold, each with what it names: H2, suite P's and suite
// W's objects, R3, and R0 with its suite and workflow run.
func (s *bootReadsServer) forbiddenNames() map[string]string {
	names := map[string]string{bootReadsH2: "H2"}
	names[strconv.FormatInt(s.partial.suite, 10)] = "suite P"
	names[strconv.FormatInt(s.partial.workflowRun, 10)] = "suite P's workflow run"
	for _, ids := range s.partial.ids {
		for _, id := range ids {
			names[strconv.FormatInt(id, 10)] = "a run of suite P"
		}
	}
	names[strconv.FormatInt(bootReadsSuiteW, 10)] = "suite W"
	names[strconv.FormatInt(bootReadsWorkflowW, 10)] = "suite W's workflow run"
	names[strconv.FormatInt(bootReadsRunW2, 10)] = "w2"
	names[strconv.FormatInt(bootReadsRunR3, 10)] = "R3"
	names[strconv.FormatInt(bootReadsRunR0, 10)] = "R0, published before the bind"
	names[strconv.FormatInt(bootReadsSuiteZ, 10)] = "R0's suite"
	names[strconv.FormatInt(bootReadsWorkflowZ, 10)] = "R0's workflow run"
	return names
}

// runDelivery is the id check run id's row carries.
func (s *bootReadsServer) runDelivery(id int64) string {
	s.t.Helper()
	var stored string
	if err := s.database.Pool.QueryRow(context.Background(), `select delivery from ci_check_runs where check_run_id = $1`, id).Scan(&stored); err != nil {
		s.t.Fatalf("read check run %d's row: %v", id, err)
	}
	return stored
}

// statusDelivery is the id H1's row of context carries.
func (s *bootReadsServer) statusDelivery(context string) string {
	s.t.Helper()
	var stored string
	if err := s.database.Pool.QueryRow(testwait.Context(s.t), `select delivery from ci_commit_statuses where head_sha = $1 and context = $2`,
		bootReadsH1, context).Scan(&stored); err != nil {
		s.t.Fatalf("read H1's row of %s: %v", context, err)
	}
	return stored
}

// head is the record of sha.
func (s *bootReadsServer) head(sha string) cievents.Head {
	s.t.Helper()
	head, err := cievents.Read(context.Background(), s.database.Pool, bootReadsRepo, sha)
	if err != nil {
		s.t.Fatalf("read the record of %s: %v", sha, err)
	}
	return head
}

// awaitHead waits until read holds of H1's record.
func (s *bootReadsServer) awaitHead(what string, read func(cievents.Head) (string, bool)) {
	s.t.Helper()
	bootReadsAwait(s.t, what, func() (string, bool) { return read(s.head(bootReadsH1)) })
	s.t.Logf("the record holds %s", what)
}

// bootReadsRunIn is check run id of head, and whether head holds it.
func bootReadsRunIn(head cievents.Head, id int64) (cievidence.CheckRun, bool) {
	for _, run := range head.Runs {
		if run.ID == id {
			return run, true
		}
	}
	return cievidence.CheckRun{}, false
}

// bootReadsSuiteGaps are head's gaps of suite.
func bootReadsSuiteGaps(head cievents.Head, suite int64) []cievents.Gap {
	var gaps []cievents.Gap
	for _, gap := range head.Missing {
		if gap.SuiteID == suite {
			gaps = append(gaps, gap)
		}
	}
	return gaps
}

// bootReadsRecorded is one recorded suite of GitHub's REST answers
// (scripts/fixtures/github/recorded/suite-*.json).
type bootReadsRecorded struct {
	// suite is GitHub's answer of the suite.
	suite map[string]any
	// latest and all are its filter=latest and filter=all listings' runs.
	latest, all []map[string]any
}

// bootReadsLoad reads the recorded suite name, its numbers kept.
func bootReadsLoad(t *testing.T, name string) bootReadsRecorded {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "scripts", "fixtures", "github", "recorded", name))
	if err != nil {
		t.Fatalf("read the recorded %s: %v", name, err)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	body := map[string]any{}
	if err := decoder.Decode(&body); err != nil {
		t.Fatalf("decode the recorded %s: %v", name, err)
	}
	runs := func(member string) []map[string]any {
		listing, _ := body[member].(map[string]any)
		listed, _ := listing["check_runs"].([]any)
		out := make([]map[string]any, 0, len(listed))
		for _, run := range listed {
			if object, ok := run.(map[string]any); ok {
				out = append(out, object)
			}
		}
		return out
	}
	suite, _ := body["suite"].(map[string]any)
	recorded := bootReadsRecorded{suite: suite, latest: runs("latest"), all: runs("all")}
	if suite == nil || len(recorded.latest) == 0 || len(recorded.all) <= len(recorded.latest) {
		t.Fatalf("the recorded %s holds no suite, or no attempt before its newest", name)
	}
	return recorded
}

// bootReadsNumber is value, a number the recorded JSON holds.
func bootReadsNumber(t *testing.T, value any) int64 {
	t.Helper()
	number, ok := value.(json.Number)
	if !ok {
		t.Fatalf("%v is no number", value)
	}
	n, err := number.Int64()
	if err != nil {
		t.Fatalf("%v is no whole number: %v", value, err)
	}
	return n
}

// bootReadsParse is value, a GitHub time the recorded JSON holds, or the zero time for null.
func bootReadsParse(t *testing.T, value any) time.Time {
	t.Helper()
	if value == nil {
		return time.Time{}
	}
	text, _ := value.(string)
	parsed, err := time.Parse(time.RFC3339, text)
	if err != nil {
		t.Fatalf("%v is no GitHub time: %v", value, err)
	}
	return parsed
}

// bootReadsRenumber is the recorded id renumbered into base: the scrub numbers a recorded suite's
// ids from 1000001, the same in each suite.
func bootReadsRenumber(t *testing.T, base, id int64) int64 {
	t.Helper()
	if id <= 1_000_000 || id >= 2_000_000 {
		t.Fatalf("the recorded id %d is outside the scrub's numbering", id)
	}
	return base + id - 1_000_000
}

// bootReadsRerun is one re-run suite of the main step, attempt 2 of its workflow run.
type bootReadsRerun struct {
	// name is what the run calls it: S, P or N.
	name string
	// suite and workflowRun are its ids.
	suite, workflowRun int64
	// runs are each attempt's runs, rewritten to H1, GitHub Actions and the run's repository.
	runs [2][]map[string]any
	// ids are each attempt's run ids, in runs' order.
	ids [2][]int64
	// started and updated are each attempt's run_started_at and updated_at.
	started, updated [2]time.Time
	// completed is the updated_at of its attempt-2 completion.
	completed time.Time
	// count is its latest_check_runs_count.
	count int
	// conclusion is its newest attempt's.
	conclusion string
	// withheld is the attempt-2 run whose check_run delivery is withheld, 0 for none.
	withheld int64
	// jobs says whether the workflow_job deliveries of its attempt-2 runs are fed.
	jobs bool
}

// buildReruns builds S, P and N from the recorded suites.
func (s *bootReadsServer) buildReruns() {
	t := s.t
	t.Helper()
	full := bootReadsLoad(t, "suite-full-rerun-136214116973.json")
	newest := bootReadsRecordedIDs(t, full.latest)
	var first, second []map[string]any
	for _, run := range full.all {
		switch {
		case slices.Contains(newest, bootReadsNumber(t, run["id"])):
		case bootReadsParse(t, run["started_at"]).Before(bootReadsSecondAttempt):
			first = append(first, run)
		default:
			second = append(second, run)
		}
	}
	if len(first) != 9 || len(second) != 9 {
		t.Fatalf("the recorded full re-run's first two attempts hold %d and %d runs, want 9 each", len(first), len(second))
	}
	s.short = bootReadsRerunOf(t, "S", full, bootReadsBaseS, first, second, len(second), "success", time.Time{})
	s.short.jobs = true
	s.short.withheld = bootReadsWithheld(t, first, second, bootReadsBaseS)

	partial := bootReadsLoad(t, "suite-partial-rerun-136193127280.json")
	earlier, latest := bootReadsAttempts(t, partial)
	s.partial = bootReadsRerunOf(t, "P", partial, bootReadsBaseP, earlier, latest, int(bootReadsNumber(t, partial.suite["latest_check_runs_count"])),
		"success", bootReadsParse(t, partial.suite["updated_at"]))
	s.partial.jobs = true

	failed := bootReadsLoad(t, "suite-failed-rerun-136210303757.json")
	earlier, latest = bootReadsAttempts(t, failed)
	s.unplaced = bootReadsRerunOf(t, "N", failed, bootReadsBaseN, earlier, latest, int(bootReadsNumber(t, failed.suite["latest_check_runs_count"])),
		"failure", bootReadsParse(t, failed.suite["updated_at"]))
	for _, rerun := range []bootReadsRerun{s.short, s.partial, s.unplaced} {
		t.Logf("suite %s %d: attempt 1 started %s with %d runs, attempt 2 started %s with %d runs, count %d, completed %s, withheld run %d, jobs fed %t",
			rerun.name, rerun.suite, rerun.started[0].Format(time.RFC3339), len(rerun.runs[0]), rerun.started[1].Format(time.RFC3339), len(rerun.runs[1]),
			rerun.count, rerun.completed.Format(time.RFC3339), rerun.withheld, rerun.jobs)
	}
}

// bootReadsRecordedIDs are runs' ids.
func bootReadsRecordedIDs(t *testing.T, runs []map[string]any) []int64 {
	t.Helper()
	ids := make([]int64, len(runs))
	for i, run := range runs {
		ids[i] = bootReadsNumber(t, run["id"])
	}
	return ids
}

// bootReadsAttempts are recorded's attempt-1 runs, every run its latest listing leaves out, and its
// attempt-2 runs, the latest listing's: a suite of two attempts.
func bootReadsAttempts(t *testing.T, recorded bootReadsRecorded) (earlier, latest []map[string]any) {
	t.Helper()
	newest := bootReadsRecordedIDs(t, recorded.latest)
	for _, run := range recorded.all {
		if !slices.Contains(newest, bootReadsNumber(t, run["id"])) {
			earlier = append(earlier, run)
		}
	}
	if len(earlier)+len(recorded.latest) != len(recorded.all) {
		t.Fatalf("the recorded latest listing names a run the all listing does not")
	}
	return earlier, recorded.latest
}

// bootReadsWithheld is the attempt-2 run of S whose check_run delivery is withheld: the first
// whose name attempt 1 used too. It fails the run where no attempt-1 run has a name attempt 2 has
// no run of.
func bootReadsWithheld(t *testing.T, first, second []map[string]any, base int64) int64 {
	t.Helper()
	earlier, later := map[string]bool{}, map[string]bool{}
	for _, run := range first {
		earlier[fmt.Sprint(run["name"])] = true
	}
	for _, run := range second {
		later[fmt.Sprint(run["name"])] = true
	}
	if !slices.ContainsFunc(slices.Collect(maps.Keys(earlier)), func(name string) bool { return !later[name] }) {
		t.Fatal("attempt 1 of the recorded full re-run holds no run of a name attempt 2 has no run of")
	}
	for _, run := range second {
		if earlier[fmt.Sprint(run["name"])] {
			return bootReadsRenumber(t, base, bootReadsNumber(t, run["id"]))
		}
	}
	t.Fatal("no attempt-2 run of the recorded full re-run has a name attempt 1 used")
	return 0
}

// bootReadsRerunOf is the re-run name of recorded, renumbered into base: first its attempt-1 runs
// and second its attempt-2 runs, count its latest_check_runs_count, conclusion its newest attempt's,
// and completed its completion's updated_at, where the zero time is a minute after its last run
// completed. Each attempt starts at its earliest run, attempt 2 a minute after attempt 1 where
// GitHub copied runs of attempt 1 into it.
func bootReadsRerunOf(t *testing.T, name string, recorded bootReadsRecorded, base int64, first, second []map[string]any, count int,
	conclusion string, completed time.Time) bootReadsRerun {
	t.Helper()
	r := bootReadsRerun{name: name, suite: bootReadsRenumber(t, base, bootReadsNumber(t, recorded.suite["id"])), workflowRun: base + 900_000,
		count: count, conclusion: conclusion}
	for attempt, runs := range [2][]map[string]any{first, second} {
		for _, run := range runs {
			id := bootReadsRenumber(t, base, bootReadsNumber(t, run["id"]))
			r.runs[attempt] = append(r.runs[attempt], r.rewrite(run, id))
			r.ids[attempt] = append(r.ids[attempt], id)
			started, done := bootReadsParse(t, run["started_at"]), bootReadsParse(t, run["completed_at"])
			if r.started[attempt].IsZero() || started.Before(r.started[attempt]) {
				r.started[attempt] = started
			}
			if done.After(r.updated[attempt]) {
				r.updated[attempt] = done
			}
		}
	}
	if !r.started[1].After(r.started[0]) {
		r.started[1] = r.started[0].Add(time.Minute)
	}
	for attempt := range r.updated {
		if !r.updated[attempt].After(r.started[attempt]) {
			r.updated[attempt] = r.started[attempt].Add(time.Minute)
		}
	}
	r.completed = completed
	if r.completed.IsZero() {
		r.completed = r.updated[1].Add(time.Minute)
	}
	if !r.completed.After(r.started[1]) || count != len(second) {
		t.Fatalf("suite %s completes at %s, attempt 2 started %s, count %d of %d attempt-2 runs: want a completion after attempt 2's start and a count of its runs",
			name, r.completed, r.started[1], count, len(second))
	}
	return r
}

// rewrite is run, renumbered id, at H1, of GitHub Actions and the run's repository, in r.
func (r bootReadsRerun) rewrite(run map[string]any, id int64) map[string]any {
	out := maps.Clone(run)
	out["id"], out["head_sha"], out["app"] = id, bootReadsH1, bootReadsActions()
	out["check_suite"] = map[string]any{"id": r.suite}
	out["html_url"] = fmt.Sprintf("https://github.com/%s/actions/runs/%d/job/%d", bootReadsRepo, r.workflowRun, id)
	out["details_url"] = out["html_url"]
	out["url"] = fmt.Sprintf("https://api.github.com%s/check-runs/%d", bootReadsRepoPath, id)
	return out
}

// workflowRunObject is attempt of r's workflow run, completed.
func (r bootReadsRerun) workflowRunObject(attempt int) map[string]any {
	conclusion := "failure"
	if attempt == 2 {
		conclusion = r.conclusion
	}
	return bootReadsWorkflowRunObject(bootReadsH1, r.workflowRun, r.suite, attempt, conclusion, r.started[attempt-1], r.updated[attempt-1])
}

// suiteObject is r completed by its attempt 2.
func (r bootReadsRerun) suiteObject() map[string]any {
	return bootReadsSuiteObject(bootReadsH1, bootReadsPulls[0].number, r.suite, r.count, r.conclusion, r.started[0], r.completed)
}

// job is the workflow job of run, id id, of r's attempt 2.
func (r bootReadsRerun) job(run map[string]any, id int64) map[string]any {
	job := map[string]any{"id": id, "run_id": r.workflowRun, "run_attempt": 2, "head_sha": bootReadsH1, "name": run["name"], "status": "completed"}
	job["conclusion"], job["started_at"], job["completed_at"] = run["conclusion"], run["started_at"], run["completed_at"]
	return job
}

// run is r's run id.
func (r bootReadsRerun) run(id int64) map[string]any {
	for attempt, ids := range r.ids {
		if i := slices.Index(ids, id); i >= 0 {
			return r.runs[attempt][i]
		}
	}
	return nil
}

// listingPath is the path and query of page 1 of r's newest attempt's runs.
func (r bootReadsRerun) listingPath() string {
	return fmt.Sprintf("%s/check-suites/%d/check-runs?filter=latest&per_page=100&page=1", bootReadsRepoPath, r.suite)
}

// owe sets what the fake answers of each object the repair owes: R1 completed failure, R2 completed
// success, S's missing run, and page 1 of S's and N's newest attempt.
func (s *bootReadsServer) owe() {
	base, h, g := s.base, bootReadsH1, s.github
	g.set(fmt.Sprintf("%s/check-runs/%d", bootReadsRepoPath, bootReadsRunR1),
		bootReadsRunObject(h, bootReadsRunR1, bootReadsSuiteA, bootReadsWorkflowA, bootReadsNameR1, base.Add(time.Minute), base.Add(6*time.Minute), "failure"))
	g.set(fmt.Sprintf("%s/check-runs/%d", bootReadsRepoPath, bootReadsRunR2),
		bootReadsRunObject(h, bootReadsRunR2, bootReadsSuiteU, bootReadsWorkflowU, bootReadsNameR2, base.Add(time.Minute), base.Add(3*time.Minute), "success"))
	g.set(fmt.Sprintf("%s/check-runs/%d", bootReadsRepoPath, s.short.withheld), s.short.run(s.short.withheld))
	for _, rerun := range []bootReadsRerun{s.short, s.unplaced} {
		g.set(rerun.listingPath(), map[string]any{"total_count": len(rerun.runs[1]), "check_runs": rerun.runs[1]})
	}
}

// bootReadsGitHubTime is at as GitHub writes a time.
func bootReadsGitHubTime(at time.Time) string { return at.UTC().Format(time.RFC3339) }

// bootReadsActions is GitHub Actions as a run, a suite and a workflow run name their App.
func bootReadsActions() map[string]any {
	return map[string]any{"id": bootReadsActionsApp, "slug": "github-actions", "name": "GitHub Actions"}
}

// bootReadsRepository is the repository as a delivery names it.
func bootReadsRepository() map[string]any {
	return map[string]any{"id": bootReadsRepoID, "name": bootReadsName, "full_name": bootReadsRepo, "owner": map[string]any{"login": bootReadsOwner}, "default_branch": "main"}
}

// bootReadsRunObject is check run id of suite at head, named name, of GitHub Actions' workflow run
// workflowRun, started at startedAt: completed with conclusion at completedAt, or in progress where
// completedAt is zero.
func bootReadsRunObject(head string, id, suite, workflowRun int64, name string, startedAt, completedAt time.Time, conclusion string) map[string]any {
	run := map[string]any{"id": id, "name": name, "head_sha": head, "status": "in_progress", "conclusion": nil, "completed_at": nil}
	run["started_at"], run["external_id"] = bootReadsGitHubTime(startedAt), ""
	run["html_url"] = fmt.Sprintf("https://github.com/%s/actions/runs/%d/job/%d", bootReadsRepo, workflowRun, id)
	run["app"], run["check_suite"] = bootReadsActions(), map[string]any{"id": suite}
	run["output"] = map[string]any{"title": name, "summary": "", "text": nil, "annotations_count": 0}
	if !completedAt.IsZero() {
		run["status"], run["conclusion"], run["completed_at"] = "completed", conclusion, bootReadsGitHubTime(completedAt)
	}
	return run
}

// bootReadsSuiteObject is GitHub Actions' check suite id at head of pull request number, completed
// with count runs and conclusion, created at createdAt and completed at updatedAt.
func bootReadsSuiteObject(head string, number int, id int64, count int, conclusion string, createdAt, updatedAt time.Time) map[string]any {
	suite := map[string]any{"id": id, "head_sha": head, "head_branch": "feature", "status": "completed", "conclusion": conclusion}
	suite["app"], suite["latest_check_runs_count"] = bootReadsActions(), count
	suite["created_at"], suite["updated_at"] = bootReadsGitHubTime(createdAt), bootReadsGitHubTime(updatedAt)
	suite["pull_requests"] = []any{map[string]any{"number": number}}
	return suite
}

// bootReadsWorkflowRunObject is attempt of workflow run id of suite at head, a pull_request run
// completed with conclusion, started at startedAt and updated at updatedAt.
func bootReadsWorkflowRunObject(head string, id, suite int64, attempt int, conclusion string, startedAt, updatedAt time.Time) map[string]any {
	run := map[string]any{"id": id, "name": "CI", "run_attempt": attempt, "check_suite_id": suite, "head_sha": head, "head_branch": "feature"}
	run["event"], run["path"], run["status"], run["conclusion"] = "pull_request", ".github/workflows/ci.yaml", "completed", conclusion
	run["run_started_at"], run["updated_at"] = bootReadsGitHubTime(startedAt), bootReadsGitHubTime(updatedAt)
	return run
}

// bootReadsTrustedSender is the sender of every status the run delivers: the App whose webhook alone
// the listener copies statuses from.
func bootReadsTrustedSender() map[string]any {
	return map[string]any{"login": "legion-ci[bot]", "id": 4242, "type": "Bot"}
}

// bootReadsCreator is a Bot creator of a listed status.
func bootReadsCreator(login string, id int64) map[string]any {
	return map[string]any{"login": login, "id": id, "type": "Bot"}
}

// bootReadsStatusBody is GitHub's status delivery of context at head in state, status id created at
// createdAt, sent by sender.
func bootReadsStatusBody(head, context, state string, id int64, createdAt time.Time, sender map[string]any) map[string]any {
	body := map[string]any{"id": id, "sha": head, "name": bootReadsRepo, "context": context, "state": state, "sender": sender}
	body["description"], body["target_url"] = state+" "+context, "https://ci.example/"+context
	body["created_at"], body["updated_at"] = bootReadsGitHubTime(createdAt), bootReadsGitHubTime(createdAt)
	body["branches"], body["commit"], body["repository"] = []any{}, map[string]any{"sha": head}, bootReadsRepository()
	return body
}

// bootReadsListedStatus is a status as GitHub's status list gives it, of creator or none (nil).
func bootReadsListedStatus(id int64, context, state string, createdAt time.Time, creator map[string]any) map[string]any {
	status := map[string]any{"id": id, "context": context, "state": state, "creator": nil}
	status["created_at"], status["updated_at"] = bootReadsGitHubTime(createdAt), bootReadsGitHubTime(createdAt)
	status["description"], status["target_url"] = state+" "+context, "https://ci.example/"+context
	if creator != nil {
		status["creator"] = creator
	}
	return status
}

// bootReadsLane publishes GitHub's deliveries on the GitHub lane as the listener does, and reads the
// lane back.
type bootReadsLane struct {
	// t is the run's test.
	t *testing.T
	// js is the hub's JetStream.
	js nats.JetStreamContext
	// sent counts the deliveries, so each takes a delivery id of its own.
	sent int
	// last is the stream sequence of the newest message published.
	last uint64
}

// deliver publishes the copy of GitHub's delivery of event, body, and answers its stream sequence.
func (l *bootReadsLane) deliver(event string, body map[string]any) uint64 {
	l.t.Helper()
	raw, decoded := l.encode(body)
	input := l.input(event, decoded)
	envelope, carried := contracts.GithubCICopy(input, raw)
	if !carried {
		l.t.Fatalf("GitHub's lane carries no copy of the %s delivery %s", event, raw)
	}
	return l.publish(envelope)
}

// marker publishes the lane's marker in place of the copy of a status delivery, body, whose body the
// hub cannot take whole, and answers its stream sequence.
func (l *bootReadsLane) marker(body map[string]any) uint64 {
	l.t.Helper()
	_, decoded := l.encode(body)
	return l.publish(contracts.GithubCICopyMarker(l.input(contracts.GithubStatusKind, decoded), 2_000_000, "past the hub's max payload of 1048576 bytes"))
}

// input is a delivery of event, body as GitHub sent it decoded, under a delivery id of its own.
func (l *bootReadsLane) input(event string, decoded map[string]any) contracts.GithubEnvelopeInput {
	l.sent++
	delivery := fmt.Sprintf("boot-reads-%s-%d", event, l.sent)
	return contracts.GithubEnvelopeInput{Event: event, Delivery: delivery, Body: decoded, EventID: "event-" + delivery, TraceID: "trace-" + delivery}
}

// encode is body as GitHub sends it, and decoded as a listener decodes it.
func (l *bootReadsLane) encode(body map[string]any) ([]byte, map[string]any) {
	l.t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		l.t.Fatalf("encode a delivery: %v", err)
	}
	decoded := map[string]any{}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		l.t.Fatalf("decode a delivery: %v", err)
	}
	return raw, decoded
}

// publish stores envelope on the stream under the listener's message id and answers its sequence.
func (l *bootReadsLane) publish(envelope contracts.Envelope) uint64 {
	l.t.Helper()
	data, err := json.Marshal(envelope)
	if err != nil {
		l.t.Fatalf("encode the envelope of %s: %v", envelope.Topic, err)
	}
	header := nats.Header{nats.MsgIdHdr: []string{bus.ForwardMsgID(envelope.DedupeKey, envelope.Topic)}}
	ack, err := l.js.PublishMsg(&nats.Msg{Subject: envelope.Topic, Data: data, Header: header})
	if err != nil {
		l.t.Fatalf("publish %s: %v", envelope.Topic, err)
	}
	l.last = ack.Sequence
	return ack.Sequence
}

// checkRun publishes GitHub's check_run delivery of action of run.
func (l *bootReadsLane) checkRun(action string, run map[string]any) uint64 {
	l.t.Helper()
	return l.deliver(contracts.GithubCheckRun, map[string]any{"action": action, "check_run": run, "repository": bootReadsRepository()})
}

// checkSuite publishes GitHub's completed check_suite delivery of suite.
func (l *bootReadsLane) checkSuite(suite map[string]any) uint64 {
	l.t.Helper()
	return l.deliver(contracts.GithubCheckSuite, map[string]any{"action": "completed", "check_suite": suite, "repository": bootReadsRepository()})
}

// workflowRun publishes GitHub's completed workflow_run delivery of run.
func (l *bootReadsLane) workflowRun(run map[string]any) uint64 {
	l.t.Helper()
	return l.deliver(contracts.GithubWorkflowRun, map[string]any{"action": "completed", "workflow_run": run, "repository": bootReadsRepository()})
}

// workflowJob publishes GitHub's completed workflow_job delivery of job.
func (l *bootReadsLane) workflowJob(job map[string]any) uint64 {
	l.t.Helper()
	return l.deliver(contracts.GithubWorkflowJob, map[string]any{"action": "completed", "workflow_job": job, "repository": bootReadsRepository()})
}

// status publishes GitHub's status delivery body.
func (l *bootReadsLane) status(body map[string]any) uint64 {
	l.t.Helper()
	return l.deliver(contracts.GithubStatusKind, body)
}

// rerun publishes r: its two attempts' workflow runs, attempt 1's first; its runs, the withheld one
// left out; the jobs of its attempt-2 runs where they are fed; and its attempt-2 completion.
func (l *bootReadsLane) rerun(r bootReadsRerun) {
	l.t.Helper()
	for attempt := range 2 {
		l.workflowRun(r.workflowRunObject(attempt + 1))
	}
	for attempt, runs := range r.runs {
		for i, run := range runs {
			if attempt == 1 && r.ids[attempt][i] == r.withheld {
				continue
			}
			l.checkRun("completed", run)
		}
	}
	if r.jobs {
		for i, run := range r.runs[1] {
			l.workflowJob(r.job(run, r.ids[1][i]))
		}
	}
	l.checkSuite(r.suiteObject())
}

// awaitApplied waits until the CI intake has applied the stream's messages through seq.
func (l *bootReadsLane) awaitApplied(seq uint64) {
	l.t.Helper()
	bootReadsAwait(l.t, fmt.Sprintf("the CI intake to apply stream sequence %d", seq), func() (string, bool) {
		info, err := l.js.ConsumerInfo(bus.Stream, bus.DispatchCIDurable)
		if err != nil {
			return "dispatch-ci: " + err.Error(), false
		}
		return fmt.Sprintf("floor %d, ack pending %d, pending %d", info.AckFloor.Stream, info.NumAckPending, info.NumPending),
			info.AckFloor.Stream >= seq && info.NumAckPending == 0
	})
}

// bootReadsRepair is one repair message the lane holds: its stream sequence, its id and its payload.
type bootReadsRepair struct {
	// seq is its stream sequence.
	seq uint64
	// id is its message id, the claim of the rows it writes.
	id string
	// read is its payload.
	read contracts.CIRepair
}

// repairs are the repair and backfill messages of the run's repository the lane holds after
// sequence after, oldest first.
func (l *bootReadsLane) repairs(after uint64) []bootReadsRepair {
	l.t.Helper()
	info, err := l.js.StreamInfo(bus.Stream)
	if err != nil {
		l.t.Fatalf("read %s: %v", bus.Stream, err)
	}
	subject := contracts.GithubCIRepairSubject(bootReadsOwner, bootReadsName)
	var repairs []bootReadsRepair
	for seq := max(after+1, info.State.FirstSeq); seq <= info.State.LastSeq; seq++ {
		msg, err := l.js.GetMsg(bus.Stream, seq)
		if err != nil {
			continue
		}
		if msg.Subject != subject {
			continue
		}
		var envelope contracts.Envelope
		if err := json.Unmarshal(msg.Data, &envelope); err != nil {
			l.t.Fatalf("decode the repair message %d: %v", seq, err)
		}
		read, err := contracts.DecodeCIRepair([]byte(envelope.Payload))
		if err != nil {
			l.t.Fatalf("decode the repair payload %d: %v", seq, err)
		}
		repairs = append(repairs, bootReadsRepair{seq: seq, id: envelope.SourceEventID, read: read})
	}
	return repairs
}

// bootReadsAnswer is the fake's answer to one request: its status, body and Link header.
type bootReadsAnswer struct {
	status int
	body   string
	link   string
}

// write answers a request with a.
func (a bootReadsAnswer) write(w http.ResponseWriter) {
	if a.link != "" {
		w.Header().Set("Link", a.link)
	}
	w.WriteHeader(a.status)
	_, _ = w.Write([]byte(a.body))
}

// bootReadsGitHub is the main step's GitHub: the App's installations and tokens, the window's open
// lists, rules and its own check runs, the CI-results repair's listings, the rate reading's reads,
// the objects the repair owes, and the reads of H1's status list, each held until the run hands it
// its answer. Every other request is answered 404.
type bootReadsGitHub struct {
	// t is the run's test.
	t *testing.T
	// counter is the fake's server, which keeps each request it takes with its kind and User-Agent.
	counter *githubtest.Counter
	// held hands each read of H1's status list its answer, in order.
	held chan bootReadsAnswer
	// mu guards the fields below.
	mu sync.Mutex
	// answers are GitHub's answers of the objects the repair owes, by path and query.
	answers map[string]bootReadsAnswer
	// statusReads counts the reads of H1's status list.
	statusReads int
	// laterPages are the answers of H1's status list past page 1, by page, which the fake does not
	// hold: a read takes them at once after its held page 1.
	laterPages map[string]bootReadsAnswer
	// queries are the GraphQL queries the fake took, in order.
	queries []string
	// created are the check runs Dispatch created, by id.
	created map[int64]map[string]any
	// nextRun is the id of the next check run Dispatch creates.
	nextRun int64
}

func newBootReadsGitHub(t *testing.T) *bootReadsGitHub {
	g := &bootReadsGitHub{t: t, held: make(chan bootReadsAnswer, 1), answers: map[string]bootReadsAnswer{}, laterPages: map[string]bootReadsAnswer{},
		created: map[int64]map[string]any{}, nextRun: 990_000_001}
	g.counter = githubtest.NewCounter(t, githubtest.Spec{Handle: g.serve})
	return g
}

// set answers path, with its query where it has one, with value.
func (g *bootReadsGitHub) set(path string, value any) {
	body, err := json.Marshal(value)
	if err != nil {
		g.t.Fatalf("encode the answer of %s: %v", path, err)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.answers[path] = bootReadsAnswer{status: http.StatusOK, body: string(body)}
}

// awaitStatusRead waits until the fake has taken n reads of H1's status list.
func (g *bootReadsGitHub) awaitStatusRead(n int) {
	g.t.Helper()
	bootReadsAwait(g.t, fmt.Sprintf("read %d of H1's status list", n), func() (string, bool) {
		g.mu.Lock()
		defer g.mu.Unlock()
		return fmt.Sprintf("%d reads", g.statusReads), g.statusReads >= n
	})
}

// answerStatus hands the read of H1's status list the fake holds its page 1: status, with value and
// the Link header link.
func (g *bootReadsGitHub) answerStatus(status int, link string, value any) {
	g.t.Helper()
	g.held <- bootReadsAnswer{status: status, body: bootReadsJSON(g.t, value), link: link}
}

// setLaterPage answers page of H1's status list with status and value.
func (g *bootReadsGitHub) setLaterPage(page, status int, value any) {
	g.t.Helper()
	answer := bootReadsAnswer{status: status, body: bootReadsJSON(g.t, value)}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.laterPages[strconv.Itoa(page)] = answer
}

// nextLink is the Link header of a page of H1's status list whose next and last page is page.
func (g *bootReadsGitHub) nextLink(page int) string {
	next := fmt.Sprintf("%s%s?per_page=100&page=%d", g.counter.URL(), bootReadsStatusListPath(), page)
	return fmt.Sprintf(`<%s>; rel="next", <%s>; rel="last"`, next, next)
}

// bootReadsJSON is value encoded.
func bootReadsJSON(t *testing.T, value any) string {
	t.Helper()
	body, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode an answer: %v", err)
	}
	return string(body)
}

// bootReadsOtherContexts is a full page of a status list: statuses of 100 contexts other than
// ci/marked, newest first, by creator, so a reader asks for the next page.
func bootReadsOtherContexts(base time.Time, creator map[string]any) []any {
	statuses := make([]any, 0, 100)
	for i := range 100 {
		statuses = append(statuses, bootReadsListedStatus(int64(9300+i), fmt.Sprintf("ci/other-%02d", i), "success",
			base.Add(8*time.Minute-time.Duration(i)*time.Second), creator))
	}
	return statuses
}

// approvalQueries are how many GraphQL queries the fake took that list open pull requests asking
// each one's approval check, and how many ask for check suites at all.
func (g *bootReadsGitHub) approvalQueries() (lists, suites int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, query := range g.queries {
		if strings.Contains(query, "pullRequests(states:OPEN") && strings.Contains(query, "approvalCheck:") {
			lists++
		}
		if strings.Contains(query, "checkSuites") {
			suites++
		}
	}
	return lists, suites
}

// ownCheckRead reports whether r is the merge window's read of Dispatch's own check runs: of one of
// its own check names at a head, or of a run Dispatch created.
func (g *bootReadsGitHub) ownCheckRead(r githubtest.Request) bool {
	if r.Method != http.MethodGet || r.Kind != githubtest.CheckRuns || r.UserAgent == ciRepairUserAgent {
		return false
	}
	_, rest, ok := bootReadsSplitRepoPath(r.Path)
	if !ok {
		return false
	}
	if strings.HasPrefix(rest, "/commits/") && strings.HasSuffix(rest, "/check-runs") {
		query, _ := url.ParseQuery(r.Query)
		name := query.Get("check_name")
		return name == mergewindow.CheckRunName || name == mergewindow.OrderCheckRunName || name == mergewindow.BotCheckRunName
	}
	if id, found := strings.CutPrefix(rest, "/check-runs/"); found {
		n, err := strconv.ParseInt(id, 10, 64)
		g.mu.Lock()
		defer g.mu.Unlock()
		_, made := g.created[n]
		return err == nil && made
	}
	return false
}

func (g *bootReadsGitHub) serve(w http.ResponseWriter, r *http.Request) {
	bootReadsRateHeaders(w.Header(), 5000)
	path := r.URL.Path
	switch {
	case r.Method == http.MethodGet && path == "/app":
		bootReadsWrite(w, http.StatusOK, map[string]any{"id": bootReadsAppID, "slug": "dispatch", "name": "Dispatch"})
	case r.Method == http.MethodGet && path == "/app/installations":
		bootReadsWrite(w, http.StatusOK, []any{bootReadsInstallationObject(bootReadsInstallation, bootReadsOwner)})
	case r.Method == http.MethodGet && path == "/app/hook/deliveries":
		bootReadsWrite(w, http.StatusOK, []any{})
	case r.Method == http.MethodGet && path == fmt.Sprintf("/app/installations/%d", bootReadsInstallation):
		bootReadsWrite(w, http.StatusOK, bootReadsInstallationObject(bootReadsInstallation, bootReadsOwner))
	case r.Method == http.MethodGet && path == fmt.Sprintf("/app/installations/%d", bootReadsOtherInstallation):
		bootReadsWrite(w, http.StatusOK, bootReadsInstallationObject(bootReadsOtherInstallation, "example"))
	case r.Method == http.MethodPost && strings.HasPrefix(path, "/app/installations/") && strings.HasSuffix(path, "/access_tokens"):
		bootReadsMint(g.t, w, r)
	case r.Method == http.MethodGet && path == "/installation/repositories":
		bootReadsWrite(w, http.StatusOK, map[string]any{"total_count": 1, "repositories": []any{bootReadsRepositoryObject(bootReadsRepo)}})
	case r.Method == http.MethodGet && path == "/rate_limit":
		bootReadsWrite(w, http.StatusOK, bootReadsRateLimit(5000))
	case r.Method == http.MethodPost && path == "/graphql":
		g.graphQL(w, r)
	default:
		g.repository(w, r)
	}
}

// repository answers a request under /repos/{owner}/{name} of one of the window's repositories.
func (g *bootReadsGitHub) repository(w http.ResponseWriter, r *http.Request) {
	repo, rest, ok := bootReadsSplitRepoPath(r.URL.Path)
	installation, owner := bootReadsInstallation, bootReadsOwner
	if repo == bootReadsOtherRepo {
		installation, owner = bootReadsOtherInstallation, "example"
	}
	switch {
	case !ok || (repo != bootReadsRepo && repo != bootReadsOtherRepo):
		bootReadsNotFound(w)
	case r.Method == http.MethodGet && rest == "/installation":
		bootReadsWrite(w, http.StatusOK, bootReadsInstallationObject(installation, owner))
	case r.Method == http.MethodGet && rest == "":
		bootReadsWrite(w, http.StatusOK, bootReadsRepositoryObject(repo))
	case r.Method == http.MethodGet && strings.HasPrefix(rest, "/rules/branches/"):
		bootReadsWrite(w, http.StatusOK, []any{})
	case r.Method == http.MethodGet && strings.HasPrefix(rest, "/actions/workflows") && strings.HasSuffix(rest, "/runs"):
		bootReadsWrite(w, http.StatusOK, map[string]any{"total_count": 0, "workflow_runs": []any{}})
	case r.Method == http.MethodGet && strings.HasPrefix(rest, "/actions/workflows"):
		bootReadsWrite(w, http.StatusOK, map[string]any{"total_count": 0, "workflows": []any{}})
	case r.Method == http.MethodGet && strings.HasPrefix(rest, "/pulls/"):
		g.pull(w, repo, strings.TrimPrefix(rest, "/pulls/"))
	case r.Method == http.MethodPost && rest == "/check-runs":
		g.createRun(w, r)
	case r.Method == http.MethodPatch && strings.HasPrefix(rest, "/check-runs/"):
		g.patchRun(w, r, strings.TrimPrefix(rest, "/check-runs/"))
	case r.Method == http.MethodGet && strings.HasPrefix(rest, "/commits/") && strings.HasSuffix(rest, "/check-runs") && r.URL.Query().Get("check_name") != "":
		g.ownRuns(w, strings.TrimSuffix(strings.TrimPrefix(rest, "/commits/"), "/check-runs"), r.URL.Query().Get("check_name"))
	case r.Method == http.MethodGet && repo == bootReadsRepo && rest == "/commits/"+bootReadsH1+"/statuses":
		g.heldStatusRead(w, r)
	default:
		g.answer(w, r)
	}
}

// heldStatusRead answers a read of H1's status list: page 1 with the answer the run hands it, held
// until then, and a later page at once with the answer set for it.
func (g *bootReadsGitHub) heldStatusRead(w http.ResponseWriter, r *http.Request) {
	if page := r.URL.Query().Get("page"); page != "" && page != "1" {
		g.mu.Lock()
		answer, set := g.laterPages[page]
		g.mu.Unlock()
		if !set {
			bootReadsNotFound(w)
			return
		}
		answer.write(w)
		return
	}
	g.mu.Lock()
	g.statusReads++
	g.mu.Unlock()
	select {
	case answer := <-g.held:
		answer.write(w)
	case <-r.Context().Done():
	}
}

// answer answers a read of an object the repair owes, or of a check run Dispatch created, and 404
// for any other.
func (g *bootReadsGitHub) answer(w http.ResponseWriter, r *http.Request) {
	key := r.URL.Path
	if r.URL.RawQuery != "" {
		key += "?" + r.URL.RawQuery
	}
	g.mu.Lock()
	answer, owed := g.answers[key]
	var run map[string]any
	if id, found := strings.CutPrefix(r.URL.Path, bootReadsRepoPath+"/check-runs/"); found && r.Method == http.MethodGet {
		if n, err := strconv.ParseInt(id, 10, 64); err == nil {
			run = g.created[n]
		}
	}
	g.mu.Unlock()
	switch {
	case owed && r.Method == http.MethodGet:
		answer.write(w)
	case run != nil:
		bootReadsWrite(w, http.StatusOK, run)
	default:
		bootReadsNotFound(w)
	}
}

// createRun answers the merge window's create of a check run, keeping it.
func (g *bootReadsGitHub) createRun(w http.ResponseWriter, r *http.Request) {
	run := map[string]any{}
	if err := json.NewDecoder(r.Body).Decode(&run); err != nil {
		g.t.Errorf("decode a check run create: %v", err)
	}
	g.mu.Lock()
	id := g.nextRun
	g.nextRun++
	run["id"], run["app"] = id, map[string]any{"id": bootReadsAppID, "slug": "dispatch"}
	g.created[id] = run
	g.mu.Unlock()
	bootReadsWrite(w, http.StatusCreated, run)
}

// patchRun answers the merge window's change of check run id, keeping it.
func (g *bootReadsGitHub) patchRun(w http.ResponseWriter, r *http.Request, id string) {
	change := map[string]any{}
	if err := json.NewDecoder(r.Body).Decode(&change); err != nil {
		g.t.Errorf("decode a check run change: %v", err)
	}
	n, _ := strconv.ParseInt(id, 10, 64)
	g.mu.Lock()
	run, made := g.created[n]
	if made {
		maps.Copy(run, change)
		run["id"] = n
	}
	g.mu.Unlock()
	if !made {
		bootReadsNotFound(w)
		return
	}
	bootReadsWrite(w, http.StatusOK, run)
}

// ownRuns answers the merge window's read of its own check runs named name at head.
func (g *bootReadsGitHub) ownRuns(w http.ResponseWriter, head, name string) {
	g.mu.Lock()
	runs := []any{}
	for _, id := range slices.Sorted(maps.Keys(g.created)) {
		if run := g.created[id]; run["head_sha"] == head && run["name"] == name {
			runs = append(runs, run)
		}
	}
	g.mu.Unlock()
	bootReadsWrite(w, http.StatusOK, map[string]any{"total_count": len(runs), "check_runs": runs})
}

// pull answers a read of pull request number of repo: open at its head, 404 for one the run does
// not hold.
func (g *bootReadsGitHub) pull(w http.ResponseWriter, repo, number string) {
	for _, pull := range bootReadsPulls {
		if repo == bootReadsRepo && number == strconv.Itoa(pull.number) {
			bootReadsWrite(w, http.StatusOK, map[string]any{"number": pull.number, "state": "open", "title": pull.issue + ": " + pull.title,
				"draft": false, "merged": false, "mergeable": true, "mergeable_state": "clean", "user": map[string]any{"login": "alice"}, "labels": []any{},
				"head": map[string]any{"sha": pull.head, "ref": pull.branch, "repo": map[string]any{"full_name": repo}},
				"base": map[string]any{"sha": bootReadsBaseSHA, "ref": "main", "repo": map[string]any{"full_name": repo}}})
			return
		}
	}
	bootReadsNotFound(w)
}

// graphQL answers the merge window's queue, open-list and numbered pull request queries: each
// repository's base, no queue entry, and the run's two pull requests of bootReadsRepo, open with no
// review, and, where asked, no run of the approval check.
func (g *bootReadsGitHub) graphQL(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		g.t.Errorf("decode a GraphQL request: %v", err)
	}
	g.mu.Lock()
	g.queries = append(g.queries, body.Query)
	g.mu.Unlock()
	owner, _ := body.Variables["owner"].(string)
	name, _ := body.Variables["name"].(string)
	repo := owner + "/" + name
	var pulls []bootReadsPull
	if repo == bootReadsRepo {
		pulls = bootReadsPulls
	}
	data := map[string]any{"rateLimit": map[string]any{"cost": 1, "remaining": 4999}}
	page := map[string]any{"hasNextPage": false, "endCursor": ""}
	switch {
	case strings.Contains(body.Query, "mergeQueue"):
		data["repository"] = map[string]any{"nameWithOwner": repo, "defaultBranchRef": map[string]any{"name": "main", "target": map[string]any{"oid": bootReadsBaseSHA}},
			"mergeQueue": map[string]any{"entries": map[string]any{"pageInfo": page, "nodes": []any{}}}}
	case strings.Contains(body.Query, "pullRequests(states:OPEN"):
		nodes := []any{}
		for _, pull := range pulls {
			nodes = append(nodes, bootReadsPullNode(pull, repo, body.Query))
		}
		data["repository"] = map[string]any{"nameWithOwner": repo, "pullRequests": map[string]any{"pageInfo": page, "nodes": nodes}}
	default:
		repository := map[string]any{"nameWithOwner": repo}
		for i := 0; ; i++ {
			n, asked := body.Variables[fmt.Sprintf("n%d", i)].(float64)
			if !asked {
				break
			}
			alias := fmt.Sprintf("p%d", i)
			repository[alias] = nil
			for _, pull := range pulls {
				if float64(pull.number) == n {
					repository[alias] = bootReadsPullNode(pull, repo, body.Query)
				}
			}
		}
		data["repository"] = repository
	}
	bootReadsWrite(w, http.StatusOK, map[string]any{"data": data})
}

// bootReadsPullNode is pull as the window's queries read a pull request of repo: open, with no label
// and no review, and, where query asks for the approval check, no suite of it at the head.
func bootReadsPullNode(pull bootReadsPull, repo, query string) map[string]any {
	node := map[string]any{"number": pull.number, "state": "OPEN", "headRefOid": pull.head, "headRefName": pull.branch, "baseRefName": "main"}
	node["isCrossRepository"], node["isDraft"], node["isInMergeQueue"], node["stack"] = false, false, false, nil
	node["title"], node["labels"] = pull.issue+": "+pull.title, map[string]any{"nodes": []any{}}
	if strings.Contains(query, "latestOpinionatedReviews(") {
		node["latestOpinionatedReviews"] = map[string]any{"pageInfo": map[string]any{"hasNextPage": false, "endCursor": ""}, "nodes": []any{}}
	}
	if strings.Contains(query, "approvalCheck:") {
		suites := map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{}}
		node["approvalCheck"] = map[string]any{"nodes": []any{map[string]any{"commit": map[string]any{"oid": pull.head, "checkSuites": suites}}}}
	}
	_ = repo
	return node
}

// bootReadsInstallationObject is installation id of the App on owner's repositories, with the
// permissions each of the server's readers and the window's check writes need.
func bootReadsInstallationObject(id int64, owner string) map[string]any {
	permissions := map[string]any{"actions": "read", "checks": "write", "contents": "read", "issues": "read", "metadata": "read", "pull_requests": "read", "statuses": "read"}
	return map[string]any{"id": id, "app_id": bootReadsAppID, "app_slug": "dispatch", "account": map[string]any{"login": owner}, "permissions": permissions, "repository_selection": "selected"}
}

// bootReadsRepositoryObject is repo as GitHub answers a read of it.
func bootReadsRepositoryObject(repo string) map[string]any {
	owner, name, _ := strings.Cut(repo, "/")
	id := bootReadsRepoID
	if repo == bootReadsOtherRepo {
		id = bootReadsOtherRepoID
	}
	return map[string]any{"id": id, "name": name, "full_name": repo, "owner": map[string]any{"login": owner}, "default_branch": "main", "private": false}
}

// bootReadsMint answers a token mint with the permissions it asked for and, for a mint scoped to
// repositories, those repositories.
func bootReadsMint(t *testing.T, w http.ResponseWriter, r *http.Request) {
	var grant struct {
		Permissions   map[string]string `json:"permissions"`
		RepositoryIDs []int64           `json:"repository_ids"`
	}
	if err := json.NewDecoder(r.Body).Decode(&grant); err != nil {
		t.Errorf("decode a token mint: %v", err)
	}
	token := map[string]any{"token": "ghs_bootreads", "expires_at": bootReadsGitHubTime(time.Now().Add(time.Hour)), "permissions": grant.Permissions}
	if len(grant.RepositoryIDs) > 0 {
		repositories := []any{}
		for _, id := range grant.RepositoryIDs {
			repo := bootReadsRepo
			if id == bootReadsOtherRepoID {
				repo = bootReadsOtherRepo
			}
			repositories = append(repositories, map[string]any{"id": id, "full_name": repo})
		}
		token["repositories"], token["repository_selection"] = repositories, "selected"
	}
	bootReadsWrite(w, http.StatusCreated, token)
}

// bootReadsRateHeaders writes the rate headers every answer of GitHub carries, of limit.
func bootReadsRateHeaders(header http.Header, limit int) {
	header.Set("X-RateLimit-Limit", strconv.Itoa(limit))
	header.Set("X-RateLimit-Remaining", strconv.Itoa(limit-1))
	header.Set("X-RateLimit-Used", "1")
	header.Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10))
	header.Set("X-RateLimit-Resource", "core")
}

// bootReadsRateLimit is GitHub's answer to GET /rate_limit, of limit.
func bootReadsRateLimit(limit int) map[string]any {
	bucket := map[string]any{"limit": limit, "used": 1, "remaining": limit - 1, "reset": time.Now().Add(time.Hour).Unix()}
	return map[string]any{"resources": map[string]any{"core": bucket, "graphql": bucket}, "rate": bucket}
}

// bootReadsWrite answers status with value.
func bootReadsWrite(w http.ResponseWriter, status int, value any) {
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

// bootReadsNotFound answers 404 as GitHub does.
func bootReadsNotFound(w http.ResponseWriter) {
	bootReadsWrite(w, http.StatusNotFound, map[string]any{"message": "Not Found"})
}

// bootReadsSplitRepoPath is the repository and the rest of a path under /repos/{owner}/{name}.
func bootReadsSplitRepoPath(path string) (repo, rest string, ok bool) {
	tail, found := strings.CutPrefix(path, "/repos/")
	if !found {
		return "", "", false
	}
	parts := strings.SplitN(tail, "/", 3)
	if len(parts) < 2 {
		return "", "", false
	}
	if len(parts) == 3 {
		rest = "/" + parts[2]
	}
	return parts[0] + "/" + parts[1], rest, true
}

// bootReadsTarget is r's method, path and query.
func bootReadsTarget(r githubtest.Request) string {
	if r.Query == "" {
		return r.Method + " " + r.Path
	}
	return r.Method + " " + r.Path + "?" + r.Query
}

// bootReadsValues are the segments of r's path and the values of its query.
func bootReadsValues(r githubtest.Request) []string {
	values := strings.Split(strings.Trim(r.Path, "/"), "/")
	query, _ := url.ParseQuery(r.Query)
	for _, named := range query {
		values = append(values, named...)
	}
	return values
}

// bootReadsCIKind reports whether kind is a read of check runs, check suites, statuses or rollups.
func bootReadsCIKind(kind githubtest.Kind) bool {
	return kind == githubtest.CheckRuns || kind == githubtest.CheckSuites || kind == githubtest.Statuses || kind == githubtest.Rollups
}

// bootReadsCredentialRead reports whether r reads no CI: an installation lookup, a token mint or
// another of the App's own reads.
func bootReadsCredentialRead(r githubtest.Request) bool {
	return strings.HasSuffix(r.Path, "/installation") || r.Path == "/app" || strings.HasPrefix(r.Path, "/app/")
}

// bootReadsMetrics is what process's /metrics serves.
func bootReadsMetrics(t *testing.T, process *dispatchProcess) string {
	t.Helper()
	return string(process.call(t, http.MethodGet, "/metrics", "", http.StatusOK))
}

// bootReadsSample is the value of name, a series with no labels, in text, and whether text holds a
// sample of it: a counter serves none until it counts.
func bootReadsSample(text, name string) (float64, bool) {
	for line := range strings.Lines(text) {
		value, found := strings.CutPrefix(strings.TrimSpace(line), name+" ")
		if !found {
			continue
		}
		parsed, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
		return parsed, err == nil
	}
	return 0, false
}

// bootReadsAwait waits up to bootReadsWait until read holds, and fails the run naming what it
// waited for and its last reading.
func bootReadsAwait(t *testing.T, what string, read func() (string, bool)) {
	t.Helper()
	bootReadsAwaitFor(t, bootReadsWait, what, read)
}

// bootReadsAwaitFor is bootReadsAwait bounded by bound.
func bootReadsAwaitFor(t *testing.T, bound time.Duration, what string, read func() (string, bool)) {
	t.Helper()
	var last string
	if !testwait.Holds(bound, testwait.Poll, func() bool {
		var holds bool
		last, holds = read()
		return holds
	}) {
		t.Fatalf("waited %v for %s; the last reading: %s", bound, what, last)
	}
}

// bootReadsAwaitBound waits until the server's CI intake has made dispatch-ci and stored its
// position, after which a message published on the lane reaches the record, and answers dispatch-ci
// as the hub then holds it.
func bootReadsAwaitBound(t *testing.T, js nats.JetStreamContext, pool *store.Pool) *nats.ConsumerInfo {
	t.Helper()
	var bound *nats.ConsumerInfo
	bootReadsAwait(t, "the CI intake to make dispatch-ci and store its position", func() (string, bool) {
		info, err := js.ConsumerInfo(bus.Stream, bus.DispatchCIDurable)
		if err != nil {
			return "dispatch-ci: " + err.Error(), false
		}
		bound = info
		var positions int
		if err := pool.QueryRow(context.Background(), `select count(*) from ci_event_positions where durable = $1`, bus.DispatchCIDurable).Scan(&positions); err != nil {
			return "ci_event_positions: " + err.Error(), false
		}
		return fmt.Sprintf("%d positions stored", positions), positions > 0
	})
	return bound
}

// bootReadsWorker is a conflict worker that answers every question clean.
func bootReadsWorker(t *testing.T) string {
	t.Helper()
	worker := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request conflicts.Request
		if r.Method != http.MethodPost || r.URL.Path != "/v1/conflicts" || json.NewDecoder(r.Body).Decode(&request) != nil {
			http.NotFound(w, r)
			return
		}
		answers := make([]conflicts.Answer, len(request.Questions))
		for i, question := range request.Questions {
			answers[i] = conflicts.Answer{Question: question, Verdict: conflicts.VerdictClean, Method: conflicts.MethodVersion}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(conflicts.Response{Answers: answers})
	}))
	_ = worker.Listener.Close()
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen for the conflict worker: %v", err)
	}
	worker.Listener = listener
	worker.Start()
	t.Cleanup(worker.Close)
	return worker.URL
}

// bootReadsBackfillLimit is the core limit the backfill step's fake answers, so --steady-hour
// cybermonklabs=5400 leaves the backfill an allowance of 600.
const bootReadsBackfillLimit = 15000

// bootReadsBackfillHead is one head of the backfill step and what GitHub holds of it.
type bootReadsBackfillHead struct {
	// name is what the step calls it, B1 to B5.
	name string
	// sha is its commit.
	sha string
	// number is its pull request's.
	number int
	// merged says its pull request merged 31 days before; every other one is open.
	merged bool
	// runs, suites and workflowRuns are its CI as GitHub holds it.
	runs, suites, workflowRuns []map[string]any
	// statuses are its status list as GitHub holds it, newest first.
	statuses []map[string]any
	// record publishes what the record holds of it before the backfill runs.
	record func(lane *bootReadsLane)
}

// bootReadsBackfillHeads are B1 to B5, each with one GitHub Actions suite counted from base: B2's of
// two runs.
func bootReadsBackfillHeads(base time.Time) []bootReadsBackfillHead {
	ci := func(head string, number int, n int64, names ...string) ([]map[string]any, []map[string]any, []map[string]any) {
		suite, workflowRun := n*1000+101, n*1000+201
		var runs []map[string]any
		for i, name := range names {
			runs = append(runs, bootReadsRunObject(head, n*1000+1+int64(i), suite, workflowRun, name, base, base.Add(5*time.Minute), "success"))
		}
		suites := []map[string]any{bootReadsSuiteObject(head, number, suite, len(names), "success", base, base.Add(6*time.Minute))}
		workflowRuns := []map[string]any{bootReadsWorkflowRunObject(head, workflowRun, suite, 1, "success", base, base.Add(6*time.Minute))}
		return runs, suites, workflowRuns
	}
	whole := func(runs, suites, workflowRuns []map[string]any) func(lane *bootReadsLane) {
		return func(lane *bootReadsLane) {
			lane.workflowRun(workflowRuns[0])
			for _, run := range runs {
				lane.checkRun("completed", run)
			}
			lane.checkSuite(suites[0])
		}
	}
	heads := make([]bootReadsBackfillHead, 5)
	for i := range heads {
		n := int64(81 + i)
		head := bootReadsBackfillHead{name: fmt.Sprintf("B%d", i+1), sha: strings.Repeat(fmt.Sprintf("c%d", i+1), 20), number: 201 + i, merged: i == 4}
		names := []string{"build"}
		if i == 1 {
			names = append(names, "lint")
		}
		head.runs, head.suites, head.workflowRuns = ci(head.sha, head.number, n, names...)
		heads[i] = head
	}
	heads[0].record = func(*bootReadsLane) {}
	heads[1].record = whole(heads[1].runs[:1], heads[1].suites, heads[1].workflowRuns)
	status := bootReadsStatusBody(heads[2].sha, "ci/b3", "success", 83501, base, bootReadsTrustedSender())
	heads[2].statuses = []map[string]any{bootReadsListedStatus(83501, "ci/b3", "success", base, bootReadsCreator("legion-ci[bot]", 4242))}
	b3 := whole(heads[2].runs, heads[2].suites, heads[2].workflowRuns)
	heads[2].record = func(lane *bootReadsLane) {
		b3(lane)
		lane.status(status)
	}
	heads[3].record = whole(heads[3].runs, heads[3].suites, heads[3].workflowRuns)
	heads[4].record = func(*bootReadsLane) {}
	return heads
}

// bootReadsBackfillGitHub is the backfill step's GitHub: the App's installation and token, the rate
// reading's and the redelivery sweep's reads, GET /rate_limit, and each head's CI and status list,
// with the rate headers on every answer. It keeps each request with its User-Agent.
type bootReadsBackfillGitHub struct {
	// t is the step's test.
	t *testing.T
	// counter is the fake's server.
	counter *githubtest.Counter
	// heads are what GitHub holds of each head, by commit.
	heads map[string]bootReadsBackfillHead
}

func newBootReadsBackfillGitHub(t *testing.T, heads []bootReadsBackfillHead) *bootReadsBackfillGitHub {
	g := &bootReadsBackfillGitHub{t: t, heads: map[string]bootReadsBackfillHead{}}
	for _, head := range heads {
		g.heads[head.sha] = head
	}
	g.counter = githubtest.NewCounter(t, githubtest.Spec{Handle: g.serve})
	return g
}

func (g *bootReadsBackfillGitHub) serve(w http.ResponseWriter, r *http.Request) {
	bootReadsRateHeaders(w.Header(), bootReadsBackfillLimit)
	path := r.URL.Path
	switch {
	case r.Method == http.MethodGet && path == "/rate_limit":
		bootReadsWrite(w, http.StatusOK, bootReadsRateLimit(bootReadsBackfillLimit))
	case r.Method == http.MethodGet && path == "/app":
		bootReadsWrite(w, http.StatusOK, map[string]any{"id": bootReadsAppID, "slug": "dispatch", "name": "Dispatch"})
	case r.Method == http.MethodGet && (path == "/app/installations" || path == "/app/hook/deliveries"):
		bootReadsWrite(w, http.StatusOK, []any{})
	case r.Method == http.MethodGet && (path == bootReadsRepoPath+"/installation" || path == fmt.Sprintf("/app/installations/%d", bootReadsInstallation)):
		bootReadsWrite(w, http.StatusOK, bootReadsInstallationObject(bootReadsInstallation, bootReadsOwner))
	case r.Method == http.MethodPost && path == fmt.Sprintf("/app/installations/%d/access_tokens", bootReadsInstallation):
		bootReadsMint(g.t, w, r)
	default:
		g.head(w, r)
	}
}

// head answers a read of a head's check runs, suites, workflow runs or status list: page 1 holds
// them all, and each later page none.
func (g *bootReadsBackfillGitHub) head(w http.ResponseWriter, r *http.Request) {
	repo, rest, ok := bootReadsSplitRepoPath(r.URL.Path)
	query := r.URL.Query()
	first := query.Get("page") == "" || query.Get("page") == "1"
	list := func(member string, objects []map[string]any) {
		if objects == nil || !first {
			objects = []map[string]any{}
		}
		bootReadsWrite(w, http.StatusOK, map[string]any{"total_count": len(objects), member: objects})
	}
	if !ok || repo != bootReadsRepo || r.Method != http.MethodGet {
		bootReadsNotFound(w)
		return
	}
	if rest == "/actions/runs" {
		list("workflow_runs", g.heads[query.Get("head_sha")].workflowRuns)
		return
	}
	sha, kind, found := strings.Cut(strings.TrimPrefix(rest, "/commits/"), "/")
	head, held := g.heads[sha]
	switch {
	case !strings.HasPrefix(rest, "/commits/") || !found || !held:
		bootReadsNotFound(w)
	case kind == "check-runs":
		list("check_runs", head.runs)
	case kind == "check-suites":
		list("check_suites", head.suites)
	case kind == "statuses" && first && head.statuses != nil:
		bootReadsWrite(w, http.StatusOK, head.statuses)
	case kind == "statuses":
		bootReadsWrite(w, http.StatusOK, []any{})
	default:
		bootReadsNotFound(w)
	}
}

// bootReadsRow is one row of a head's record: the id it carries and its stream pair.
type bootReadsRow struct {
	// delivery is the id of the message whose state it holds.
	delivery string
	// seq and epoch are its stream pair.
	seq, epoch int64
}

// bootReadsRows are sha's rows of the record by their object.
func bootReadsRows(t *testing.T, pool *store.Pool, sha string) map[string]bootReadsRow {
	t.Helper()
	rows, err := pool.Query(context.Background(), `
		select 'check_run ' || check_run_id, delivery, stream_seq, stream_epoch from ci_check_runs where head_sha = $1
		union all select 'check_suite ' || check_suite_id, delivery, stream_seq, stream_epoch from ci_check_suites where head_sha = $1
		union all select 'workflow_run ' || run_id || '/' || run_attempt, delivery, stream_seq, stream_epoch from ci_workflow_runs where head_sha = $1
		union all select 'status ' || context, delivery, stream_seq, stream_epoch from ci_commit_statuses where head_sha = $1`, sha)
	if err != nil {
		t.Fatalf("read the record's rows of %s: %v", sha, err)
	}
	defer rows.Close()
	out := map[string]bootReadsRow{}
	for rows.Next() {
		var object string
		var row bootReadsRow
		if err := rows.Scan(&object, &row.delivery, &row.seq, &row.epoch); err != nil {
			t.Fatalf("read the record's rows of %s: %v", sha, err)
		}
		out[object] = row
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the record's rows of %s: %v", sha, err)
	}
	return out
}

// bootReadsBackfillStep runs the backfill's step: B1 to B5 on a database, a hub and a fake of their
// own, the production build serving with its CI intake on, and `envoy-dispatch ci-backfill` run once
// as an operator runs it.
func bootReadsBackfillStep(t *testing.T) {
	database := storetest.Open(t)
	databaseURL := databaseURLOf(t, database)
	_, natsURL := testnats.Start(t)
	conn := testnats.Connect(t, natsURL)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	lane := &bootReadsLane{t: t, js: js}
	base := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	heads := bootReadsBackfillHeads(base)
	github := newBootReadsBackfillGitHub(t, heads)
	for _, head := range heads {
		state, mergedAt := "open", any(nil)
		if head.merged {
			state, mergedAt = "merged", time.Now().Add(-31*24*time.Hour)
		}
		if _, err := database.Pool.Exec(testwait.Context(t), `insert into pull_request_heads (repo, number, head_sha, state, event_at, merged_at,
			checked_at, attribution_rule) values ($1, $2, $3, $4, coalesce($5, now()), $5, now(), $6)`,
			bootReadsRepo, head.number, head.sha, state, mergedAt, delivery.AttributionRuleVersion); err != nil {
			t.Fatalf("seed %s's pull request: %v", head.name, err)
		}
	}
	_, pemText := githubtest.Key(t)
	app := map[string]string{"DISPATCH_APP_CLIENT_ID": "Iv1.boot-reads-backfill", "DISPATCH_APP_PEM_B64": pemText, "DISPATCH_GITHUB_API_BASE": github.counter.URL()}
	binary := cmdtest.Build(t, "envoy-dispatch")
	process := startDispatchProcessWith(t, databaseURL, dispatchOptions{NATSURL: natsURL, Env: app, Binary: binary})
	logOutputOnFailure(t, "envoy-dispatch, the production build of the backfill step", process)
	process.waitHealthy(t)
	bootReadsAwaitBound(t, js, database.Pool)

	for _, head := range heads {
		head.record(lane)
	}
	lane.awaitApplied(lane.last)
	info, err := js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read %s: %v", bus.Stream, err)
	}
	gapTo := time.Now()
	if _, err := database.Pool.Exec(testwait.Context(t), `insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, closed_at)
		values ($1, $2, $2, $3, $4, $4)`, info.Created.UnixMicro(), int64(info.State.LastSeq), gapTo.Add(-time.Minute), gapTo); err != nil {
		t.Fatalf("record the lane gap: %v", err)
	}
	record := func(head bootReadsBackfillHead) cievents.Head {
		read, err := cievents.Read(context.Background(), database.Pool, bootReadsRepo, head.sha)
		if err != nil {
			t.Fatalf("read the record of %s: %v", head.name, err)
		}
		return read
	}
	b1, b2, b3, b4, b5 := heads[0], heads[1], heads[2], heads[3], heads[4]
	b2Suite := int64(82101)
	switch {
	case record(b1).Known || record(b5).Known:
		t.Fatalf("B1 or B5 holds a row before the backfill: %+v, %+v", record(b1), record(b5))
	case !slices.ContainsFunc(record(b2).Missing, func(gap cievents.Gap) bool { return gap.SuiteID == b2Suite && gap.Reason == cievents.GapSuiteShort }):
		t.Fatalf("B2's gaps before the backfill are %+v, want its suite short", record(b2).Missing)
	case len(record(b3).Missing) != 1 || record(b3).Missing[0].Name != "ci/b3" || record(b3).Missing[0].Reason != cievents.GapStatusBeforeLaneGap:
		t.Fatalf("B3's gaps before the backfill are %+v, want ci/b3 read as incomplete after the lane gap alone", record(b3).Missing)
	case !record(b4).Known || !record(b4).Whole():
		t.Fatalf("B4 before the backfill is known %t with gaps %+v, want whole", record(b4).Known, record(b4).Missing)
	}
	before := map[string]map[string]bootReadsRow{}
	for _, head := range heads[:4] {
		before[head.name] = bootReadsRows(t, database.Pool, head.sha)
	}

	home := t.TempDir()
	cmd := exec.CommandContext(testwait.Context(t), binary, "ci-backfill", "--steady-hour", bootReadsOwner+"=5400")
	cmd.Dir = home
	cmd.Env = []string{"HOME=" + home, "XDG_CONFIG_HOME=" + home, "DATABASE_URL=" + databaseURL, "NATS_URLS=" + natsURL}
	for name, value := range app {
		cmd.Env = append(cmd.Env, name+"="+value)
	}
	output, err := cmd.CombinedOutput()
	if cmd.ProcessState == nil {
		t.Fatalf("run envoy-dispatch ci-backfill: %v", err)
	}
	t.Logf("envoy-dispatch ci-backfill --steady-hour %s=5400 exited %d:\n%s", bootReadsOwner, cmd.ProcessState.ExitCode(), output)
	if cmd.ProcessState.ExitCode() != 0 {
		t.Fatalf("envoy-dispatch ci-backfill exited %d: %v", cmd.ProcessState.ExitCode(), err)
	}
	requests := github.counter.Requests()

	t.Run("it reads B1, B2 and B3 under ci_backfill, their statuses from the commit's status list", func(t *testing.T) {
		for _, head := range []bootReadsBackfillHead{b1, b2, b3} {
			var reads []string
			for _, r := range requests {
				if r.UserAgent == ciBackfillUserAgent && slices.Contains(bootReadsValues(r), head.sha) {
					reads = append(reads, bootReadsTarget(r))
				}
			}
			t.Logf("%s (%s): %s", head.name, head.sha, strings.Join(reads, "; "))
			if !slices.ContainsFunc(reads, func(read string) bool {
				return strings.HasPrefix(read, "GET "+bootReadsRepoPath+"/commits/"+head.sha+"/statuses")
			}) {
				t.Errorf("the backfill read no status list of %s", head.name)
			}
		}
	})

	t.Run("B3's context reads as the status the record held, with the list's creator, not as an incomplete read", func(t *testing.T) {
		head := record(b3)
		var status cievidence.Status
		for _, served := range head.Statuses {
			if served.Context == "ci/b3" {
				status = served
			}
		}
		if len(head.Missing) != 0 || status.ID != 83501 || status.State != "success" || !status.CreatedAt.Equal(base) ||
			status.CreatorLogin != "legion-ci[bot]" || status.CreatorID != 4242 {
			t.Errorf("B3 holds ci/b3 as %+v with gaps %+v, want the success 83501 of legion-ci[bot] (4242) and no gap", status, head.Missing)
		}
	})

	t.Run("each row it adds carries the id, the stream sequence and the epoch of one of its own lane messages", func(t *testing.T) {
		own := map[string]contracts.CIRepair{}
		for _, repair := range lane.repairs(0) {
			if repair.read.Reason == contracts.RepairColdStart {
				own[repair.id] = repair.read
			}
		}
		added := 0
		for _, head := range heads[:4] {
			for object, row := range bootReadsRows(t, database.Pool, head.sha) {
				if _, held := before[head.name][object]; held {
					continue
				}
				added++
				read, ours := own[row.delivery]
				t.Logf("%s: added %s, carrying %s at (%d, %d)", head.name, object, row.delivery, row.epoch, row.seq)
				if !ours || int64(read.Boundary) != row.seq || read.BoundaryEpoch != row.epoch {
					t.Errorf("%s's row %s carries %s at (%d, %d), want the id of one of the backfill's %d lane messages and that message's boundary",
						head.name, object, row.delivery, row.epoch, row.seq, len(own))
				}
			}
		}
		if added != 4 {
			t.Errorf("the backfill added %d rows, want B1's run, suite and workflow run and B2's missing run", added)
		}
	})

	t.Run("nothing reads B4 or B5", func(t *testing.T) {
		for _, r := range requests {
			if values := bootReadsValues(r); slices.Contains(values, b4.sha) || slices.Contains(values, b5.sha) {
				t.Errorf("the fake took %s from %s", bootReadsTarget(r), r.UserAgent)
			}
		}
	})

	t.Run("its last line counts the calls the fake took from its User-Agent, 3 heads read, none whole before read, and its allowance", func(t *testing.T) {
		last := lastLine(t, string(output))
		calls := 0
		for _, r := range requests {
			if r.UserAgent == ciBackfillUserAgent && r.Path != "/rate_limit" {
				calls++
			}
		}
		allowance := fmt.Sprintf("%s: reading 5400, limit %d, allowance 600", bootReadsOwner, bootReadsBackfillLimit)
		t.Logf("the backfill read B1 (%s), B2 (%s) and B3 (%s); %s; %d GitHub calls on its line, %d at the fake", b1.sha, b2.sha, b3.sha, allowance, last.calls, calls)
		if last.calls != calls || last.read != 3 || last.wholeBefore != 0 || !strings.Contains(last.installations, allowance) {
			t.Errorf("the last line reads %+v, want %d calls, 3 heads read, 0 whole before read and %q", last, calls, allowance)
		}
	})

	t.Run("the fake takes no check-run, suite, workflow-run or status request without the backfill's User-Agent", func(t *testing.T) {
		for _, r := range requests {
			if (bootReadsCIKind(r.Kind) || r.Kind == githubtest.WorkflowRuns) && r.UserAgent != ciBackfillUserAgent {
				t.Errorf("the fake took %s (%s) from %q", bootReadsTarget(r), r.Kind, r.UserAgent)
			}
		}
	})
}
