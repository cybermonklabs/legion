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
//     a trusted success of ci/gapped at H1, and a trusted success of ci/merge-group at M, a
//     merge-group head no pull request names, whose merge_group workflow run and whole suite are
//     stored, applied; the server stopped; a newer failure of each with no marker; `envoy-dispatch
//     ci-purge --seq <the last one's sequence plus 1>`, which writes the closed gap row before it
//     purges; the server started again, whose intake counts and logs that row at its bind. Both
//     contexts then read as incomplete reads to the end of the run, and no repair names either.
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
//   - (vii) a success of ci/marked, then the lane's marker in place of a newer failure: the record
//     reads the context as incomplete, by its marker's gap alone, until the repair's one GraphQL read
//     of it, Commit.status.context(name:) at H1's full SHA, lands, never the commit's status list or
//     its combined status; the record then keeps the failure with its createdAt. Then three times a
//     newer success and a marker after it: the fake answers the second read 502 and the third with
//     context null, after each of which the record holds the context as an incomplete read, and the
//     fourth with a success, which the record keeps. The fake holds each answer (markedFlow says how
//     long), and a held answer comes back inside the repair pass's bound, the delivery reconcile's
//     5-second interval. The record keeps no creator of a status (INFRA-7179 spec v28,
//     dispatch://INFRA-7179/comment/c2325802-f354-4d9f-964b-63b6a02d2a9d), so no step reads one.
//
// Once the first boot's intake holds a stored position, the step records the lane's activation as
// the cutover does (`envoy-dispatch ci-lane activate`), and every GitHub time of the run falls more
// than 5 minutes after the activation's stored time, so the activation rule marks no fact and each
// incomplete read is its own context's gap, which the run logs by its reason.
//
// It waits for each loop's first-pass line in each boot (bootReadsLoops), and for the record to hold
// R1 completed, R2 resolved, S whole, N whole and ci/marked's last answer, each wait bounded by
// bootReadsWait. Then it reads both results routes of H1's issue and waits for one more merge window
// reconcile pass, which comes every delivery.WindowReconcileInterval and has no test setting.
//
// The backfill's step runs on a database, a hub and a fake of its own, against the production build
// with its CI intake on and no GitHub-loop setting but its App, over B1 to B13
// (bootReadsBackfillHeads), against a limit of 15,000, an allowance of 600, in the order
// bootReadsBackfillStep gives: heads pushed before the intake's first position, between it and the
// lane's activation, and after the activation. It records a lane gap and runs `envoy-dispatch
// ci-backfill --statuses-only --steady-hour cybermonklabs=5400` as the gap's alert tells an operator
// to, then records a second gap at B7, an open head whose record was whole, and runs the backfill in
// full; then a second activation, as a roll forward after a listener rollback, and a third, full
// run. Each run starts more than 10 minutes after the latest activation's stored time. An answer's
// row takes the read's boundary pair and the answer's id (cievents' laneFacts.observe), so each row
// a run writes is checked to carry the id of one of that run's own lane messages and that message's
// boundary and epoch.
//
// The negative controls are copies of the head run through this test, each failing by name: the CI
// reconcile restored (its reads of H1 and H2); a repair that lists H1's check runs or reads every
// open head; one that reads a run with no Unresolved mark, or lists a whole head or a suite that is
// not short, P among them; one that repairs a status from the commit's status list or its combined
// status; an intake that makes dispatch-ci at the stream's first sequence, so R0 reaches the record;
// a record that keeps the older status until the answer lands, or restores it on a failed or empty
// answer; a count over every attempt, by distinct names or by the newest run of each name (S reads
// whole); a count of every held run of a re-run suite with no jobs (N reads whole); a record that
// drops a status's created_at; one that decides ci/gapped or M's context from the older success
// after the gap or writes no gap row; and a backfill that writes the record without the lane, reads
// only heads with no row, skips B3 in its --statuses-only run, ends an incomplete read only on a
// newer status, reads B4, B5 or B6 in its first two runs, skips B7 in its full run, ends an
// incomplete read at a head it does not read, takes a status from the combined status, counts B8
// whole for a delivery the intake applied after the activation, decides by the open heads at the
// intake's first position or at the activation (B10, B11), counts a fact 5 minutes or less after
// the activation as made after it (B12), marks nothing at the second activation (the third run
// skips B4), ends B8's status-list read once it has seen the contexts its record holds, counts B9
// whole after a read cut at 10 pages or reads an eleventh page, or measures the activation rule
// from the first activation after the second (B6's third context).
//
// From packages/envoy, with DISPATCH_TEST_DATABASE_URL naming a Postgres server:
//
//	go test -tags e2e -count=1 -run '^TestTheServerAtBootReadsNoCIOfTwoHeadsNoEventReached$' ./cmd/dispatch/

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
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
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	topologyapply "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/testnatsstream"
	hubtopology "github.com/sjawhar/envoy/topology"
)

// bootReadsWait bounds each wait of the run for a line of the server or a fact of its record: each
// comes within seconds of its cause on a loaded machine, so one that has not come is a failure.
const bootReadsWait = 90 * time.Second

// bootReadsBaseAhead is how far after the run's start its GitHub times begin: past the lane's
// activation, which the step records once the first boot binds, by more than the activation rule's
// 5 minutes (cievents.GapBeforeActivation), so the rule marks no fact of the run.
const bootReadsBaseAhead = 20 * time.Minute

// bootReadsActivationReasons are the gap reasons the activation rule gives; the main step's record
// holds none of them.
var bootReadsActivationReasons = []string{cievents.GapBeforeActivation, cievents.GapHeadBeforeActivation, cievents.GapLaneNotActive, cievents.GapLaneSuspended}

// The lines the CI intake and the window write, and the counter of gaps.
const bootReadsGapLine = "dispatch ci intake: messages left the stream before Dispatch read them"
const bootReadsGapCounter = "envoy_dispatch_ci_intake_gap_messages_total"
const bootReadsWindowPassLine = `msg="dispatch: merge window reconcile pass"`

// bootReadsVerification is H1's issue's Verification document: one check CI proves by R2's name, so
// the results routes read H1's record.
const bootReadsVerification = ":::check{#k1 negative_control=\"A head whose unit run failed.\" ci_check=\"unit\"}\n" +
	"The unit tests pass at the head.\n:::\n"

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
// the merge window's approval check. Once the first boot's intake holds a stored position, the
// step records the lane's activation, as the cutover does, and requires every GitHub time of the
// run, counted from base, to fall more than 5 minutes after the activation's stored time, so the
// activation rule marks nothing and each incomplete read is its context's own gap.
func bootReadsMainStep(t *testing.T, approvalCheck bool, files []string) {
	s := newBootReadsServer(t, files)
	first := s.start("the first boot")
	s.bound = bootReadsAwaitBound(t, s.lane.js, s.database.Pool)
	s.activatedAt = bootReadsLaneControl(t, s.binary, s.database.Pool, s.databaseURL, s.natsURL, contracts.LaneActivate, 1, "boot-reads-main")
	if !s.base.After(s.activatedAt.Add(5 * time.Minute)) {
		t.Fatalf("the run's GitHub times count from %s, not more than 5 minutes after the activation stored at %s", s.base, s.activatedAt)
	}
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
	// base is the GitHub time the run's objects count from: bootReadsBaseAhead after the run began,
	// so after the activation the step records once the first boot binds.
	base time.Time
	// activatedAt is the stored time of the lane's activation the step records.
	activatedAt time.Time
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
	s := &bootReadsServer{t: t, database: database, databaseURL: databaseURLOf(t, database), base: time.Now().UTC().Add(bootReadsBaseAhead).Truncate(time.Second)}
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

// gap stores a trusted success of ci/gapped at H1 and of ci/merge-group at M, M's suite whole,
// stops the server, publishes a newer failure of each with no marker, purges the lane through them
// with envoy-dispatch ci-purge, and starts the server again; it returns once the second boot's
// intake has counted and logged the purge's row.
func (s *bootReadsServer) gap(first *dispatchProcess) {
	t := s.t
	t.Helper()
	run, suite, workflowRun := bootReadsMergeGroup(bootReadsMergeGroupHead, 91, s.base)
	s.lane.publishWhole([]map[string]any{run}, suite, workflowRun)
	s.lane.status(bootReadsStatusBody(bootReadsH1, bootReadsGapped, "success", 9001, s.base, bootReadsTrustedSender()))
	s.lane.awaitApplied(s.lane.status(bootReadsStatusBody(bootReadsMergeGroupHead, bootReadsMergeGrouped, "success", 9101, s.base, bootReadsTrustedSender())))
	s.firstMetrics = bootReadsMetrics(t, first)
	before, counted := bootReadsSample(s.firstMetrics, bootReadsGapCounter)
	if counted && before != 0 {
		t.Fatalf("the first boot counted %v gap messages before any gap", before)
	}
	s.gapsBefore = before
	first.Terminate(t)
	first.WaitExit(t, "SIGTERM")
	failure := s.lane.status(bootReadsStatusBody(bootReadsH1, bootReadsGapped, "failure", 9002, s.base.Add(time.Minute), bootReadsTrustedSender()))
	grouped := s.lane.status(bootReadsStatusBody(bootReadsMergeGroupHead, bootReadsMergeGrouped, "failure", 9102, s.base.Add(time.Minute), bootReadsTrustedSender()))
	out := s.purge(grouped + 1)
	t.Logf("envoy-dispatch ci-purge --seq %d:\n%s", grouped+1, out)
	if want := fmt.Sprintf("ci-purge: purged stream messages before sequence %d", grouped+1); !strings.Contains(out, want) || !strings.Contains(out, "ci-purge: committed the gap") {
		t.Fatalf("ci-purge wrote %q, want the gap committed and %q", out, want)
	}
	if rows := s.gapRows(); len(rows) != 1 || rows[0].first > failure || rows[0].last < grouped || !rows[0].closed || rows[0].counted {
		t.Fatalf("ci_event_gaps holds %+v after the purge, want one closed row not yet counted holding sequences %d to %d", rows, failure, grouped)
	}
	s.restartSeq = grouped
	second := s.start("the boot after the purge")
	// The alert policy dispatch-ci-intake-gap opens on a container log line its filter matches:
	// textPayload=~"level=ERROR msg=\"<bootReadsGapLine>\"". The post quotes the filter, the captured
	// line and the command the policy names, envoy-dispatch ci-backfill --statuses-only.
	filterMatch := `level=ERROR msg="` + bootReadsGapLine + `"`
	bootReadsAwait(t, "the second boot's ERROR line of the row ci-purge wrote, as the alert's log filter matches it", func() (string, bool) {
		lines := second.Output.Lines(`msg="` + bootReadsGapLine + `"`)
		return lines, strings.Contains(lines, "reason=recorded_outside_the_intake") && strings.Contains(lines, filterMatch)
	})
	t.Logf("the gap's ERROR line, which the alert's filter %q matches: %s", filterMatch, strings.TrimSpace(second.Output.Lines(`msg="`+bootReadsGapLine+`"`)))
	// The counter counts one for each gap row, whoever wrote it, not one for each message it holds.
	bootReadsAwait(t, bootReadsGapCounter+" up by 1 and the row counted", func() (string, bool) {
		after, _ := bootReadsSample(bootReadsMetrics(t, second), bootReadsGapCounter)
		rows := s.gapRows()
		return fmt.Sprintf("%s %v (the first boot's %v), rows %+v", bootReadsGapCounter, after, before, rows), after == before+1 && len(rows) == 1 && rows[0].counted
	})
	t.Logf("the gap's counter %s is up by 1 from %v and its row %+v is counted", bootReadsGapCounter, before, s.gapRows())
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
	defer s.dumpRepairFactsOnFailure(s.unplaced.suite)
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
// times a newer success, a marker and its read. A need still standing after a failed or empty
// answer comes due again within DISPATCH_TEST_CI_OVERDUE_AFTER, so the 502 and the null context are
// each held until the next success and its marker are published, which replaces the need before the
// answer lands; the first answer and the last are each held until the record was read, so the
// first's failure is the context's newest when it lands.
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
	bot := map[string]any{"__typename": "Bot", "login": "legion-verify", "databaseId": 41898282}

	s.lane.awaitApplied(s.lane.status(status(9101, "success", 0)))
	s.awaitMarked("the success", cievidence.Status{ID: 9101, State: "success", CreatedAt: base})
	s.lane.awaitApplied(s.lane.marker(status(9102, "failure", 1)))
	s.github.awaitStatusRead(1)
	s.requireIncomplete("from the first marker until the fake answers its read")
	s.github.answerStatus(http.StatusOK, bootReadsStatusContextAnswer("failure", base.Add(time.Minute), bot))
	s.awaitMarked("the first answer, a failure", cievidence.Status{State: "failure", CreatedAt: base.Add(time.Minute)})

	s.lane.awaitApplied(newer(1))
	s.github.awaitStatusRead(2)
	s.requireIncomplete("from the second marker until the fake answers its read")
	marker := newer(2)
	s.github.answerStatus(http.StatusBadGateway, map[string]any{"message": "Server Error"})
	s.lane.awaitApplied(marker)
	s.awaitStatusAnswers(2)
	s.requireIncomplete("after the 502 answer")

	s.github.awaitStatusRead(3)
	s.requireIncomplete("from the third marker until the fake answers its read")
	marker = newer(3)
	s.github.answerStatus(http.StatusOK, bootReadsStatusContextAnswer("", time.Time{}, nil))
	s.lane.awaitApplied(marker)
	s.awaitStatusAnswers(3)
	s.requireIncomplete("after the answer whose context is null")

	s.github.awaitStatusRead(4)
	s.requireIncomplete("from the fourth marker until the fake answers its read")
	s.github.answerStatus(http.StatusOK, bootReadsStatusContextAnswer("success", base.Add(7*time.Minute), nil))
	s.awaitMarked("ci/marked's last answer, a success", cievidence.Status{State: "success", CreatedAt: base.Add(7 * time.Minute)})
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
// Each gap that touches ci/marked must be its marker's (cievents.GapBodyOmitted), never the
// activation rule's.
func (s *bootReadsServer) requireIncomplete(when string) {
	s.t.Helper()
	if status, held, incomplete := s.marked(); !incomplete || held && status.State != "" {
		s.t.Fatalf("%s the record holds ci/marked as %+v (held %t, incomplete %t), want an incomplete read with no decided status",
			when, status, held, incomplete)
	}
	var reasons []string
	for _, gap := range s.head(bootReadsH1).Missing {
		if gap.Name == bootReadsMarked || gap.Name == "" {
			reasons = append(reasons, gap.Reason)
		}
	}
	if slices.ContainsFunc(reasons, func(reason string) bool { return reason != cievents.GapBodyOmitted }) {
		s.t.Fatalf("%s the gaps that touch ci/marked have the reasons %v, want its marker's alone (%s)", when, reasons, cievents.GapBodyOmitted)
	}
	s.t.Logf("%s the record holds ci/marked as an incomplete read, by the reasons %v", when, reasons)
}

// awaitMarked waits for the record to hold want as ci/marked's status, by its id, state and
// createdAt, not an incomplete read. A want of ID 0 leaves the id unchecked: GraphQL's answer names
// no status id.
func (s *bootReadsServer) awaitMarked(what string, want cievidence.Status) {
	s.t.Helper()
	bootReadsAwait(s.t, what, func() (string, bool) {
		status, held, incomplete := s.marked()
		holds := held && !incomplete && (want.ID == 0 || status.ID == want.ID) && status.State == want.State && status.CreatedAt.Equal(want.CreatedAt)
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
	s.readsBeforeResults = s.repairReads()
	passes := strings.Count(s.process.Output.String(), bootReadsWindowPassLine)
	for _, path := range []string{"/api/v1/issues/" + key + "/results", "/api/v2/issues/" + key + "/checks"} {
		t.Logf("GET %s: %.1500s", path, s.process.call(t, http.MethodGet, path, "", http.StatusOK))
	}
	bootReadsAwaitFor(t, delivery.WindowReconcileInterval+bootReadsWait, "one more merge window reconcile pass", func() (string, bool) {
		now := strings.Count(s.process.Output.String(), bootReadsWindowPassLine)
		return fmt.Sprintf("%d passes, %d before the results reads", now, passes), now > passes
	})
	s.readsAfterWindow = s.repairReads()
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

	t.Run("the repair's reads under ci_repair are exactly these nine, each once", func(t *testing.T) {
		got, want := s.repairReads(), s.wantRepairReads()
		slices.Sort(got)
		slices.Sort(want)
		for _, read := range got {
			t.Logf("ci_repair: %s", read)
		}
		if !slices.Equal(got, want) {
			t.Errorf("the repair read\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
		queries := s.github.statusContextQueries()
		if len(queries) != 4 || slices.ContainsFunc(queries, func(q bootReadsStatusQuery) bool {
			return q.oid != bootReadsH1 || q.context != bootReadsMarked || q.userAgent != ciRepairUserAgent
		}) {
			t.Errorf("the fake took the GraphQL status-context reads %+v, want four of %s at %s from the repair", queries, bootReadsMarked, bootReadsH1)
		}
		calls := bootReadsInstallationCalls(gitHubSamples(t, bootReadsMetrics(t, s.process)), cievents.RepairCaller)
		t.Logf("the second boot's envoy_dispatch_github_requests_total{caller=%q} with an installation's token: %v", cievents.RepairCaller, calls)
		if calls != float64(len(want)) {
			t.Errorf("the server counts %v calls under %s, want %d", calls, cievents.RepairCaller, len(want))
		}
	})

	t.Run("no read names H2, P, W, R3, R0, M, ci/gapped, ci/merge-group, the commit's status list or its combined status", func(t *testing.T) {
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
			case ok && strings.HasPrefix(rest, "/commits/") && strings.HasSuffix(rest, "/statuses"):
				offending = append(offending, target+" reads a commit's status list")
			case r.Path == "/graphql" && r.Kind == githubtest.Rollups:
				offending = append(offending, target+" reads a status rollup through GraphQL")
			}
		}
		for _, q := range s.github.statusContextQueries() {
			if q.oid != bootReadsH1 || q.context != bootReadsMarked {
				offending = append(offending, fmt.Sprintf("a GraphQL read of the status context %q at %s", q.context, q.oid))
			}
		}
		for _, repair := range s.lane.repairs(s.restartSeq) {
			if repair.read.ObjectName == bootReadsGapped || repair.read.ObjectName == bootReadsMergeGrouped || repair.read.HeadSHA == bootReadsMergeGroupHead {
				offending = append(offending, fmt.Sprintf("the repair message %d names %s at %s", repair.seq, repair.read.ObjectName, repair.read.HeadSHA))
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

	t.Run("the results reads and the window pass leave the ci_repair count at nine", func(t *testing.T) {
		if len(s.readsBeforeResults) != 9 || len(s.readsAfterWindow) != 9 {
			t.Errorf("the repair made %d reads before the results reads and %d after the window's pass, want nine each:\n%s",
				len(s.readsBeforeResults), len(s.readsAfterWindow), strings.Join(s.readsAfterWindow, "\n"))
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

	t.Run("the record holds ci/gapped at H1 and ci/merge-group at M as incomplete reads to the end of the run", func(t *testing.T) {
		for _, held := range []struct{ head, context string }{{bootReadsH1, bootReadsGapped}, {bootReadsMergeGroupHead, bootReadsMergeGrouped}} {
			head := s.head(held.head)
			if !slices.ContainsFunc(head.Missing, func(gap cievents.Gap) bool {
				return gap.Name == held.context && gap.Reason == cievents.GapStatusBeforeLaneGap
			}) {
				t.Errorf("%s's gaps are %+v, want %s read as incomplete after the lane gap", held.head, head.Missing, held.context)
			}
		}
	})

	t.Run("the activation rule marks nothing: every gap of H1, H2 and M is its own, each logged with its reason", func(t *testing.T) {
		t.Logf("the lane's activation is stored at %s; the run's GitHub times count from %s", s.activatedAt.UTC().Format(time.RFC3339Nano), s.base.Format(time.RFC3339))
		for _, sha := range []string{bootReadsH1, bootReadsH2, bootReadsMergeGroupHead} {
			head := s.head(sha)
			for _, gap := range head.Missing {
				t.Logf("%s: gap %q of suite %d, reason %s", sha, gap.Name, gap.SuiteID, gap.Reason)
				if slices.Contains(bootReadsActivationReasons, gap.Reason) {
					t.Errorf("%s holds the activation rule's gap %+v", sha, gap)
				}
			}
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

// wantRepairReads are the nine reads the repair owes under ci_repair: R1, R2, S's missing run, page
// 1 of S's and of N's newest attempt, and the four GraphQL reads of ci/marked.
func (s *bootReadsServer) wantRepairReads() []string {
	statusContext := http.MethodPost + " /graphql"
	return []string{
		fmt.Sprintf("GET %s/check-runs/%d", bootReadsRepoPath, bootReadsRunR1),
		fmt.Sprintf("GET %s/check-runs/%d", bootReadsRepoPath, bootReadsRunR2),
		fmt.Sprintf("GET %s/check-runs/%d", bootReadsRepoPath, s.short.withheld),
		"GET " + s.short.listingPath(),
		"GET " + s.unplaced.listingPath(),
		statusContext, statusContext, statusContext, statusContext,
	}
}

// repairReads are the CI reads of the repair's client the fake took, in order: every request with
// its User-Agent but its credential reads.
func (s *bootReadsServer) repairReads() []string {
	var reads []string
	for _, r := range s.github.counter.Requests() {
		if r.UserAgent == ciRepairUserAgent && !bootReadsCredentialRead(r) {
			reads = append(reads, bootReadsTarget(r))
		}
	}
	return reads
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
	names[bootReadsMergeGroupHead] = "M, the merge-group head"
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
