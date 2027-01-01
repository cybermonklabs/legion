//go:build e2e

package main

import (
	"context"
	"encoding/json"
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
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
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

const bootReadsBaseAhead = 20 * time.Minute

var bootReadsActivationReasons = []string{cievents.GapBeforeActivation, cievents.GapHeadBeforeActivation, cievents.GapLaneNotActive, cievents.GapLaneSuspended}

const bootReadsGapCounter = "envoy_dispatch_ci_intake_gap_copies_total"

var (
	bootReadsGapLine          = logLine("dispatch ci intake: messages left the stream before Dispatch read them")
	bootReadsWindowPassLine   = logLine("dispatch: merge window reconcile pass")
	bootReadsDeliveryPassLine = logLineStarting("dispatch delivery: delivery is not configured")
)

const bootReadsVerification = ":::check{#k1 negative_control=\"A head whose unit run failed.\" ci_check=\"unit\"}\n" +
	"The unit tests pass at the head.\n:::\n"

type bootReadsLoop struct {
	name          string
	line          lineWant
	firstBootOnly bool
}

var bootReadsLoops = []bootReadsLoop{
	{"the delivery reconcile", bootReadsDeliveryPassLine, false},
	{"the CI-results repair", logLine("dispatch: CI-results repair pass"), false},
	{"the webhook redelivery sweep", logLine("webhook redelivery sweep"), false},
	{"the GitHub rate reading", logLine("github_rate_reading"), false},
	{"the merge-group cancel, which writes its start and no pass", logLine("dispatch: merge group cancel on"), false},
	{"the merge window reconcile", bootReadsWindowPassLine, true},
	{"the merge window evaluator", logLine("dispatch: merge window pass"), true},
}

func bootReadsTestSettings() map[string]string {
	settings := map[string]string{}
	settings["DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL"] = "5s"
	settings["DISPATCH_TEST_REDELIVERY_INTERVAL"] = "2s"
	settings["DISPATCH_TEST_RECONCILE_AT_START"] = "1"
	settings["DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START"] = "1"
	settings["DISPATCH_TEST_MERGE_BOT_FAST"] = "1"
	return settings
}

// The server reads no CI of two heads at boot that no event reached, and (in gap, design 14165 r8,
// 4.13) once ci-purge removes stored copies it records exactly one operator row of the copy
// stream's epoch, operator_purge, measured, from the plan's first copy to the purged receipt's raw
// copy, closed, and counted after the second boot; any other row of the table is a measured
// metadata_prefix row of that epoch inside the copies the stored position had not applied before
// the cutoff. The second boot's gap_copies counter rises by ci_copy_count(ci_lane_lost(epoch)), the
// copies the stored rows name together, and its ERROR line of the operator row still carries
// reason=recorded_outside_the_intake, which the alert's log filter matches.
// Mutants: the counter raised by one per row (the extent holds at least three copies; fails); the
// operator row logged with the reason operator_purge (the ERROR line's reason; fails); ci-purge's
// row stored without operator_purge (the row after the purge; fails).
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

func bootReadsMainStep(t *testing.T, approvalCheck bool, files []string) {
	s := newBootReadsServer(t, files)
	first := s.start("the first boot")
	s.bound = bootReadsAwaitBound(t, s.lane.js, s.database.Pool)
	s.activatedAt = bootReadsLaneControl(t, s.binary, s.database.Pool, s.databaseURL, s.natsURL, contracts.LaneActivate, 1, "boot-reads-main")
	cieventstest.ServeForTest(t, s.database.Pool)
	if !s.base.After(s.activatedAt.Add(5 * time.Minute)) {
		t.Fatalf("the run's GitHub times count from %s, not more than 5 minutes after the activation stored at %s", s.base, s.activatedAt)
	}
	s.listener = startRulesListenerFromEvent(t, s.natsURL, "", "boot-reads")
	s.deliverConflictingR2()
	s.awaitLoops(first, true)
	endGap := s.gap(first)
	s.awaitLoops(s.process, false)
	s.deliverH1()
	endGap()
	s.completeRetainedRuns()
	s.markedFlow()
	s.readResultsAndWindow()
	s.assert(approvalCheck)
}

type bootReadsServer struct {
	t                                    *testing.T
	database                             *store.Store
	databaseURL                          string
	natsURL                              string
	lane                                 *bootReadsLane
	listener                             *rulesListenerEvent
	lostRun                              contracts.GitHubCIReceipt
	lostRunEpoch                         int64
	github                               *bootReadsGitHub
	binary                               string
	env                                  map[string]string
	process                              *dispatchProcess
	base                                 time.Time
	activatedAt                          time.Time
	short, partial, unplaced             bootReadsRerun
	restartSeq                           uint64
	repairFloor                          uint64
	repairCopyTail                       uint64
	firstMetrics                         string
	readsBeforeResults, readsAfterWindow []string
	preBindSeq                           uint64
	bound                                *nats.ConsumerInfo
}

func newBootReadsServer(t *testing.T, files []string) *bootReadsServer {
	t.Helper()
	database := storetest.Open(t)
	s := &bootReadsServer{t: t, database: database, databaseURL: databaseURLOf(t, database), base: time.Now().UTC().Add(bootReadsBaseAhead).Truncate(time.Second)}
	cluster := testnats.LargeFileStoreLimit.StartCluster(t, 3)
	s.natsURL = cluster.Servers[0].URL()
	envoybustest.ProvisionURL(t, s.natsURL, 3)
	conn := testnats.Connect(t, s.natsURL)
	t.Cleanup(conn.Close)
	changes, err := topologyapply.Apply(testwait.Context(t), conn, hubtopology.Declared())
	if err != nil {
		t.Fatalf("apply the hub's topology before the server starts: %v", err)
	}
	for _, change := range changes {
		t.Logf("the hub's topology: %s", change)
	}
	envoybustest.ProvisionStream(t, []string{s.natsURL}, testnatsstream.Settings{})
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	if _, err := js.ConsumerInfo(cievidence.CopiesStream, envoybustest.DispatchCIDurable); err != nil {
		t.Fatalf("dispatch-ci must already exist on the copy stream before startup: %v", err)
	}
	s.lane = &bootReadsLane{t: t, js: js, stream: cievidence.CopiesStream}
	// R0, its suite and its workflow run are published before the server binds. The topology's
	// dispatch-ci delivers every message on the copy stream, so the server consumes them once it
	// binds. Each carries the times GitHub's payloads carry: a run with no source time holds its head
	// as made before the lane's activation, and a suite the record does not hold reads as still running.
	s.lane.workflowRun(bootReadsWorkflowRunObject(bootReadsH1, bootReadsWorkflowZ, bootReadsSuiteZ, 1, "success",
		s.base, s.base.Add(time.Minute)))
	preBind := bootReadsRunObject(bootReadsH1, bootReadsRunR0, bootReadsSuiteZ, bootReadsWorkflowZ, "pre-bind",
		s.base, s.base.Add(time.Minute), "success")
	preBind["check_suite"] = map[string]any{"id": bootReadsSuiteZ, "created_at": bootReadsGitHubTime(s.base)}
	s.preBindSeq = s.lane.checkRun("completed", preBind)
	s.lane.checkSuite(bootReadsSuiteObject(bootReadsH1, bootReadsPulls[0].number, bootReadsSuiteZ, 1, "success",
		s.base, s.base.Add(time.Minute)))
	s.github = newBootReadsGitHub(t)
	s.buildReruns()
	s.owe()
	s.seed()
	s.env = bootReadsSettings(t, s.github.counter.URL(), bootReadsWorker(t), files)
	s.binary = cmdtest.Build(t, "envoy-dispatch", serverTag)
	return s
}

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

func (s *bootReadsServer) start(label string) *dispatchProcess {
	s.t.Helper()
	process := startDispatchProcessWith(s.t, s.databaseURL, dispatchOptions{NATSURL: s.natsURL, SkipProvision: true, Env: s.env,
		Binary: s.binary, Without: []string{"DISPATCH_TEST_HOOKS", "DISPATCH_TEST_HORIZON_STALL_AFTER", "DISPATCH_TEST_HORIZON_WARN_EVERY", "DISPATCH_TEST_POOL_BUDGET"}})
	if process.budget > 0 {
		s.t.Fatalf("this Postgres cannot serve production's pool sizes (the harness's budget is %d); run it on a full-size server", process.budget)
	}
	logOutputOnFailureEvent(s.t, "envoy-dispatch, "+label, process)
	process.waitHealthy(s.t)
	s.process = process
	return process
}

func (s *bootReadsServer) awaitLoops(process *dispatchProcess, firstBoot bool) {
	s.t.Helper()
	for _, loop := range bootReadsLoops {
		if loop.firstBootOnly && !firstBoot {
			continue
		}
		testwait.Until(s.t, loop.name+"'s line "+loop.line.String(), func() (string, bool) {
			return "no such line yet", process.loggedLine(loop.line)
		})
		s.t.Logf("%s: %s", loop.name, process.linesMatching(loop.line)[0].Raw)
	}
}

func (s *bootReadsServer) gap(first *dispatchProcess) func() {
	t := s.t
	t.Helper()
	run, suite, workflowRun := bootReadsMergeGroup(bootReadsMergeGroupHead, 91, s.base)
	s.lane.publishWhole([]map[string]any{run}, suite, workflowRun)
	s.lane.status(bootReadsStatusBody(bootReadsH1, bootReadsGapped, "success", 9001, s.base, bootReadsTrustedSender()))
	s.lane.awaitApplied(s.lane.status(bootReadsStatusBody(bootReadsMergeGroupHead, bootReadsMergeGrouped, "success", 9101, s.base, bootReadsTrustedSender())))
	var checkpoint, epoch int64
	if err := s.database.Pool.QueryRow(t.Context(), `select last_applied_seq, stream_epoch from ci_event_positions
		where durable = $1 and worker = 0`, envoybustest.DispatchCICopiesPosition).Scan(&checkpoint, &epoch); err != nil {
		t.Fatalf("read the durable checkpoint before the purge: %v", err)
	}
	s.firstMetrics = bootReadsMetrics(t, first)
	before, counted := bootReadsSample(s.firstMetrics, bootReadsGapCounter)
	if counted && before != 0 {
		t.Fatalf("the first boot counted %v gap copies before any gap", before)
	}
	first.Terminate(t)
	first.WaitExit(t, "SIGTERM")
	failure := s.lane.status(bootReadsStatusBody(bootReadsH1, bootReadsGapped, "failure", 9002, s.base.Add(time.Minute), bootReadsTrustedSender()))
	grouped := s.lane.status(bootReadsStatusBody(bootReadsMergeGroupHead, bootReadsMergeGrouped, "failure", 9102, s.base.Add(time.Minute), bootReadsTrustedSender()))
	s.sendRun(bootReadsRunObject(bootReadsH1, bootReadsRunR2, bootReadsSuiteU, bootReadsWorkflowU, bootReadsNameR2,
		s.base.Add(time.Minute), s.base.Add(3*time.Minute), "success"))
	notice, err := s.lane.js.StreamInfo(testnatsstream.NotificationsStream)
	if err != nil {
		t.Fatal(err)
	}
	s.repairFloor = notice.State.LastSeq
	msg, err := s.lane.js.GetLastMsg(cievidence.ReceiptsStream, cievidence.ReceiptsSubjectPrefix+bootReadsOwner+"."+bootReadsName+".check_run.completed")
	if err != nil {
		t.Fatalf("get the listener's R2 receipt: %v", err)
	}
	var envelope contracts.Envelope
	if err := json.Unmarshal(msg.Data, &envelope); err != nil {
		t.Fatalf("decode the R2 receipt envelope: %v", err)
	}
	receipt, err := contracts.DecodeGitHubCIReceipt(msg.Subject, envelope)
	if err != nil || receipt.Kind != contracts.GithubCheckRun || receipt.ObjectID != uint64(bootReadsRunR2) ||
		receipt.Repository.FullName != bootReadsRepo || receipt.HeadSHA != bootReadsH1 || receipt.RawSequence <= grouped {
		t.Fatalf("the listener's receipt is %+v (%v), want R2's raw copy after sequence %d", receipt, err, grouped)
	}
	raw := receipt.RawSequence
	cutoff := raw + 1
	purgeStarted := time.Now()
	out := s.purge(cutoff)
	purgeEnded := time.Now()
	t.Logf("envoy-dispatch ci-purge --seq %d:\n%s", cutoff, out)
	if want := fmt.Sprintf("ci-purge: purged stream messages before sequence %d", cutoff); !strings.Contains(out, want) || !strings.Contains(out, "ci-purge: committed the gap") {
		t.Fatalf("ci-purge wrote %q, want the gap committed and %q", out, want)
	}
	planFirst, planLast := bootReadsCommittedGap(t, out)
	if planFirst > failure || planLast != raw {
		t.Fatalf("ci-purge committed the gap %d..%d, want one from at most the failure's copy %d to R2's raw copy %d", planFirst, planLast, failure, raw)
	}
	lastApplied := uint64(max(checkpoint, 0))
	if rows, why := s.purgeRows(epoch, planFirst, raw, lastApplied, cutoff, false); why != "" {
		t.Fatalf("ci_event_gaps holds %+v after the purge: %s", rows, why)
	}
	stream, err := s.lane.js.StreamInfo(cievidence.CopiesStream)
	if err != nil {
		t.Fatalf("read stream after the purge: %v", err)
	}
	if epoch == 0 || envoybustest.StreamEpoch(stream.Created) != epoch || checkpoint < 0 || uint64(checkpoint)+1 >= stream.State.FirstSeq ||
		stream.State.FirstSeq != cutoff || receipt.RawEpoch != epoch {
		t.Fatalf("want same-epoch lost prefix ending at %d with receipt %d retained: checkpoint %d/%d, stream epoch %d %+v",
			raw, msg.Sequence, epoch, checkpoint, envoybustest.StreamEpoch(stream.Created), stream.State)
	}
	if _, err := s.lane.js.GetMsg(cievidence.CopiesStream, raw); !errors.Is(err, nats.ErrMsgNotFound) {
		t.Fatalf("read purged raw sequence %d: %v, want message not found", raw, err)
	}
	if _, err := s.lane.js.GetMsg(cievidence.ReceiptsStream, msg.Sequence); err != nil {
		t.Fatalf("read retained receipt %d: %v", msg.Sequence, err)
	}
	s.restartSeq, s.lostRun, s.lostRunEpoch = raw, receipt, epoch
	second := s.start("the boot after the purge")
	recordedOutside := bootReadsGapLine.at("ERROR").with("reason", "recorded_outside_the_intake")
	testwait.Until(t, "the second boot's ERROR line of the row ci-purge wrote, as the alert's log filter matches it", func() (string, bool) {
		return rawLines(second.linesMatching(bootReadsGapLine)), second.loggedLine(recordedOutside)
	})
	t.Logf("the gap's ERROR line, %s: %s", recordedOutside, rawLines(second.linesMatching(bootReadsGapLine)))
	testwait.Until(t, bootReadsGapCounter+" up by ci_copy_count(ci_lane_lost(epoch)) and every row counted", func() (string, bool) {
		after, _ := bootReadsSample(bootReadsMetrics(t, second), bootReadsGapCounter)
		rows, why := s.purgeRows(epoch, planFirst, raw, lastApplied, cutoff, true)
		lost := s.lostCopies(epoch)
		return fmt.Sprintf("%s %v (the first boot's %v), %d copies lost, rows %+v: %s", bootReadsGapCounter, after, before, lost, rows, why),
			after == before+float64(lost) && why == ""
	})
	rows, _ := s.purgeRows(epoch, planFirst, raw, lastApplied, cutoff, true)
	lost := s.lostCopies(epoch)
	if int64(len(rows)) >= lost {
		t.Errorf("control: the %d rows of epoch %d name %d copies, so a counter that rises by one per row would read the same", len(rows), epoch, lost)
	}
	t.Logf("the gap's counter %s is up by %d from %v and its rows %+v are counted", bootReadsGapCounter, lost, before, rows)
	s.awaitHead("R2 resolved by the exact read", func(head cievents.Head) (string, bool) {
		run, held := bootReadsRunIn(head, bootReadsRunR2)
		return fmt.Sprintf("held %t: %+v", held, run), held && !run.Unresolved && run.Status == "completed" && run.Conclusion == "success"
	})
	copies, err := s.lane.js.StreamInfo(cievidence.CopiesStream)
	if err != nil {
		t.Fatalf("read the copy stream once R2 resolved: %v", err)
	}
	s.repairCopyTail = copies.State.LastSeq
	// The record marks a status known before the lane gap's end (status_before_lane_gap), by its
	// GitHub time or a later time that a read proved. ci-purge ended the gap on Dispatch's clock,
	// and this run's GitHub times start bootReadsBaseAhead later (s.base), so ci/gapped and
	// ci/merge-group, made at s.base before the gap and at s.base+1m in it, would read as made after
	// it. Check that ci-purge ended the gap at its own time, before s.base, and then end the gap
	// after them, as a gap that held those copies ends, once the repair of R2 has used the row as
	// ci-purge wrote it.
	var gapTo, closedAt time.Time
	if err := s.database.Pool.QueryRow(t.Context(), `select gap_to, closed_at from ci_event_gaps
		where stream_epoch = $1 and first_seq = $2 and last_seq = $3 and operator_purge`,
		epoch, int64(planFirst), int64(raw)).Scan(&gapTo, &closedAt); err != nil {
		t.Fatalf("read the end of the lane gap that ci-purge wrote: %v", err)
	}
	if !gapTo.Equal(closedAt) || gapTo.Before(purgeStarted.Add(-time.Second)) || gapTo.After(purgeEnded.Add(time.Second)) || !gapTo.Before(s.base) {
		t.Fatalf("ci-purge ended the lane gap at %s and closed it at %s, want both at the purge's own time, between %s and %s, before the run's GitHub times at %s",
			gapTo, closedAt, purgeStarted, purgeEnded, s.base)
	}
	// An earlier observation would take precedence over the simulated cutoff. Wait for the copy
	// intake to advance beyond the purge, when it can no longer observe that loss again.
	return func() {
		t.Helper()
		rows := s.gapRows()
		if len(rows) == 0 {
			t.Fatal("no gap observations remain after the post-purge copies applied")
		}
		if tag, err := s.database.Pool.Exec(t.Context(), `update ci_event_gaps set gap_to = $1
			where stream_epoch = $2 and last_seq <= $3 and not unmeasured
				and (first_seq > $4 or (operator_purge and first_seq = $5))
				and exists (select from ci_event_positions where durable = $6 and worker = 0
					and stream_epoch = $2 and last_applied_seq > $3)`,
			s.base.Add(2*time.Minute), epoch, int64(raw), int64(lastApplied), int64(planFirst),
			envoybustest.DispatchCICopiesPosition); err != nil || tag.RowsAffected() != int64(len(rows)) {
			t.Fatalf("end the lane gap after the statuses it held (%v of %d rows): %v", tag.RowsAffected(), len(rows), err)
		}
	}
}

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

type bootReadsGapRow struct {
	epoch                int64
	first, last          uint64
	reason               string
	closed, counted      bool
	operator, unmeasured bool
}

func (s *bootReadsServer) gapRows() []bootReadsGapRow {
	s.t.Helper()
	rows, err := s.database.Pool.Query(context.Background(), `select stream_epoch, first_seq, last_seq, coalesce(reason, ''),
		closed_at is not null, counted_at is not null, operator_purge, unmeasured
		from ci_event_gaps order by id`)
	if err != nil {
		s.t.Fatalf("read ci_event_gaps: %v", err)
	}
	defer rows.Close()
	var gaps []bootReadsGapRow
	for rows.Next() {
		var first, last int64
		var row bootReadsGapRow
		if err := rows.Scan(&row.epoch, &first, &last, &row.reason, &row.closed, &row.counted, &row.operator, &row.unmeasured); err != nil {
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

// purgeRows reads ci_event_gaps and says what in it breaks the shape design 14165 r8 4.13 gives it
// after ci-purge, or "" when nothing does: exactly one row of epoch with operator_purge, reason
// operator_purge, measured, holding first to raw and closed; every other row a measured row of epoch
// inside lastApplied+1 to cutoff-1, which the copy lane writes from what its durable delivers (a
// quiet tail or an unattributed jump) or an earlier release wrote (metadata_prefix); and each row
// counted as counted says.
func (s *bootReadsServer) purgeRows(epoch int64, first, raw, lastApplied, cutoff uint64, counted bool) ([]bootReadsGapRow, string) {
	s.t.Helper()
	rows := s.gapRows()
	operators := 0
	for _, row := range rows {
		if row.epoch != epoch || row.unmeasured || row.counted != counted {
			return rows, fmt.Sprintf("row %+v: want stream epoch %d, measured, counted %t", row, epoch, counted)
		}
		switch {
		case row.operator:
			operators++
			if row.reason != cievents.CIGapOperatorPurge || row.first != first || row.last != raw || !row.closed {
				return rows, fmt.Sprintf("operator row %+v: want reason %s, sequences %d to %d, closed", row, cievents.CIGapOperatorPurge, first, raw)
			}
		case row.reason == cievents.CIGapMetadataPrefix || row.reason == cievents.CIGapRetentionTail ||
			row.reason == cievents.CIGapUnattributedJump:
			if row.first <= lastApplied || row.last >= cutoff || row.first > row.last {
				return rows, fmt.Sprintf("%s row %+v: want it inside %d to %d", row.reason, row, lastApplied+1, cutoff-1)
			}
		default:
			return rows, fmt.Sprintf("row %+v: want the operator row, or a %s, %s or %s row", row,
				cievents.CIGapRetentionTail, cievents.CIGapUnattributedJump, cievents.CIGapMetadataPrefix)
		}
	}
	if operators != 1 {
		return rows, fmt.Sprintf("%d operator rows, want exactly one", operators)
	}
	return rows, ""
}

// lostCopies reads ci_copy_count(ci_lane_lost(epoch)): the copies the measured rows of epoch name
// together.
func (s *bootReadsServer) lostCopies(epoch int64) int64 {
	s.t.Helper()
	var lost int64
	if err := s.database.Pool.QueryRow(testwait.Context(s.t), `select ci_copy_count(ci_lane_lost($1))`, epoch).Scan(&lost); err != nil {
		s.t.Fatalf("read ci_copy_count(ci_lane_lost(%d)): %v", epoch, err)
	}
	return lost
}

// bootReadsCommittedGap reads the first and last copy of the gap ci-purge wrote it committed.
func bootReadsCommittedGap(t *testing.T, out string) (first, last uint64) {
	t.Helper()
	_, rest, found := strings.Cut(out, "ci-purge: committed the gap ")
	if !found {
		t.Fatalf("ci-purge wrote %q, want the gap it committed", out)
	}
	if _, err := fmt.Sscanf(rest, "%d..%d", &first, &last); err != nil {
		t.Fatalf("read the committed gap's sequences from %q: %v", rest, err)
	}
	return first, last
}

func (s *bootReadsServer) deliverConflictingR2() {
	s.t.Helper()
	l, base, h := s.lane, s.base, bootReadsH1
	l.checkRun("completed", bootReadsRunObject(h, bootReadsRunR2, bootReadsSuiteU, bootReadsWorkflowU, bootReadsNameR2, base.Add(time.Minute), base.Add(3*time.Minute), "success"))
	l.checkRun("completed", bootReadsRunObject(h, bootReadsRunR2, bootReadsSuiteU, bootReadsWorkflowU, bootReadsNameR2, base.Add(time.Minute), base.Add(4*time.Minute), "failure"))
	l.workflowRun(bootReadsWorkflowRunObject(h, bootReadsWorkflowU, bootReadsSuiteU, 1, "success", base, base.Add(5*time.Minute)))
	l.awaitApplied(l.checkSuite(bootReadsSuiteObject(h, bootReadsPulls[0].number, bootReadsSuiteU, 1, "success", base, base.Add(5*time.Minute))))
	s.awaitDeliveryPass()
	head := s.head(bootReadsH1)
	if !slices.Contains(bootReadsSuiteGaps(head, bootReadsSuiteU), cievents.Gap{SuiteID: bootReadsSuiteU, Name: bootReadsNameR2, Reason: cievents.GapUnresolved}) {
		s.t.Fatalf("R2's retained completions did not leave it unresolved: %+v", head.Missing)
	}
	if got := s.repairReads(); len(got) != 0 {
		s.t.Fatalf("retained R2 caused %v automatic CI reads before the purge; want none", got)
	}
}

func (s *bootReadsServer) deliverH1() {
	s.t.Helper()
	l, base, h := s.lane, s.base, bootReadsH1
	l.checkRun("created", bootReadsRunObject(h, bootReadsRunR1, bootReadsSuiteA, bootReadsWorkflowA, bootReadsNameR1, base.Add(time.Minute), time.Time{}, ""))
	l.workflowRun(bootReadsWorkflowRunObject(h, bootReadsWorkflowA, bootReadsSuiteA, 1, "failure", base, base.Add(6*time.Minute)))
	l.checkSuite(bootReadsSuiteObject(h, bootReadsPulls[0].number, bootReadsSuiteA, 1, "failure", base, base.Add(6*time.Minute)))
	for _, rerun := range []bootReadsRerun{s.short, s.partial, s.unplaced} {
		l.rerun(rerun)
	}
	l.checkRun("completed", bootReadsRunObject(h, bootReadsRunR3, bootReadsSuiteW, bootReadsWorkflowW, bootReadsNameR3, base.Add(time.Minute), base.Add(2*time.Minute), "success"))
	l.checkRun("completed", bootReadsRunObject(h, bootReadsRunW2, bootReadsSuiteW, bootReadsWorkflowW, bootReadsNameW2, base.Add(time.Minute), base.Add(2*time.Minute), "success"))
	l.workflowRun(bootReadsWorkflowRunObject(h, bootReadsWorkflowW, bootReadsSuiteW, 1, "success", base, base.Add(3*time.Minute)))
	l.checkSuite(bootReadsSuiteObject(h, bootReadsPulls[0].number, bootReadsSuiteW, 2, "success", base, base.Add(3*time.Minute)))
	l.awaitApplied(l.last)
}

func (s *bootReadsServer) completeRetainedRuns() {
	t := s.t
	t.Helper()
	defer s.dumpRepairFactsOnFailure(s.unplaced.suite)
	s.awaitDeliveryPass()
	head := s.head(bootReadsH1)
	if run, held := bootReadsRunIn(head, bootReadsRunR1); !held || run.Status != "in_progress" {
		t.Fatalf("retained R1 is held=%t %+v, want in progress before its completion", held, run)
	}
	if run, held := bootReadsRunIn(head, s.short.withheld); held {
		t.Fatalf("S's missing run is held before its completion: %+v", run)
	}
	for _, rerun := range []bootReadsRerun{s.short, s.unplaced} {
		gaps := bootReadsSuiteGaps(head, rerun.suite)
		if !slices.Contains(gaps, cievents.Gap{SuiteID: rerun.suite, Reason: cievents.GapSuiteShort}) {
			t.Fatalf("retained suite %s has gaps %+v, want it short before its missing evidence", rerun.name, gaps)
		}
	}
	s.requireOnlyLostRunRead(t)
	base := s.base
	s.sendRun(bootReadsRunObject(bootReadsH1, bootReadsRunR1, bootReadsSuiteA, bootReadsWorkflowA, bootReadsNameR1,
		base.Add(time.Minute), base.Add(6*time.Minute), "failure"))
	s.sendRun(s.short.run(s.short.withheld))
	for i, run := range s.unplaced.runs[1] {
		s.listener.sendGitHubWebhook(t, contracts.GithubWorkflowJob, map[string]any{
			"action": "completed", "workflow_job": s.unplaced.job(run, s.unplaced.ids[1][i]), "repository": bootReadsRepository(),
		})
	}
	s.listener.awaitCIApplied(t)
	s.awaitHead("R1 completed by its webhook", func(head cievents.Head) (string, bool) {
		run, held := bootReadsRunIn(head, bootReadsRunR1)
		return fmt.Sprintf("held %t: %+v", held, run), held && run.Status == "completed" && run.Conclusion == "failure"
	})
	for _, rerun := range []bootReadsRerun{s.short, s.unplaced} {
		s.awaitHead(rerun.name+" whole", func(head cievents.Head) (string, bool) {
			held := slices.ContainsFunc(head.Suites, func(suite cievents.Suite) bool { return suite.ID == rerun.suite && suite.Status == "completed" })
			gaps := bootReadsSuiteGaps(head, rerun.suite)
			return fmt.Sprintf("held %t, gaps %+v", held, gaps), held && len(gaps) == 0
		})
	}
	var placed []int64
	if err := s.database.Pool.QueryRow(t.Context(), `select array_agg(job_id order by job_id) from ci_workflow_jobs
		where run_id = $1 and run_attempt = 2 and status = 'completed'`, s.unplaced.workflowRun).Scan(&placed); err != nil {
		t.Fatalf("read N's latest attempt placements: %v", err)
	}
	if want := slices.Sorted(slices.Values(s.unplaced.ids[1])); !slices.Equal(placed, want) {
		t.Fatalf("N's latest attempt has placements %v, want its signed jobs %v", placed, want)
	}
}

func (s *bootReadsServer) sendRun(run map[string]any) {
	s.t.Helper()
	s.listener.sendGitHubWebhook(s.t, contracts.GithubCheckRun, map[string]any{
		"action": "completed", "check_run": run, "repository": bootReadsRepository(),
	})
}

func (s *bootReadsServer) awaitDeliveryPass() {
	s.t.Helper()
	passes := len(s.process.linesMatching(bootReadsDeliveryPassLine))
	testwait.Until(s.t, "a delivery reconcile pass after intake applied the fixture", func() (string, bool) {
		now := len(s.process.linesMatching(bootReadsDeliveryPassLine))
		return fmt.Sprintf("%d passes, %d at the barrier", now, passes), now >= passes+2
	})
}

func (s *bootReadsServer) markedFlow() {
	t := s.t
	t.Helper()
	base := s.base.Add(10 * time.Minute)
	sender := bootReadsTrustedSender()
	status := func(id int64, state string, minute int) map[string]any {
		return bootReadsStatusBody(bootReadsH1, bootReadsMarked, state, id, base.Add(time.Duration(minute)*time.Minute), sender)
	}
	for round, state := range []string{"failure", "success", "success", "success"} {
		id, minute := 9101+2*int64(round), 2*round
		s.listener.postGitHubWebhook(t, contracts.GithubStatusKind, status(id, "success", minute))
		s.awaitMarked("the success before the marker", cievidence.Status{ID: id, State: "success", CreatedAt: base.Add(time.Duration(minute) * time.Minute)})
		s.lane.awaitApplied(s.lane.marker(status(id+1, state, minute+1)))
		s.requireIncomplete("immediately after the marker")
		s.awaitDeliveryPass()
		s.requireIncomplete("after reconcile without authoritative input")
		s.requireOnlyLostRunRead(t)
		if round == 0 || round == 3 {
			s.listener.postGitHubWebhook(t, contracts.GithubStatusKind, status(id+1, state, minute+1))
			s.awaitMarked("the signed status after the marker", cievidence.Status{ID: id + 1, State: cievidence.StatusState(state),
				CreatedAt: base.Add(time.Duration(minute+1) * time.Minute)})
		}
	}
}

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

func (s *bootReadsServer) awaitMarked(what string, want cievidence.Status) {
	s.t.Helper()
	testwait.Until(s.t, what, func() (string, bool) {
		status, held, incomplete := s.marked()
		holds := held && !incomplete && status.ID == want.ID && status.State == want.State && status.CreatedAt.Equal(want.CreatedAt)
		return fmt.Sprintf("ci/marked %+v, held %t, incomplete %t; want %+v", status, held, incomplete, want), holds
	})
	s.t.Logf("%s: the record holds ci/marked as %+v", what, want)
}

func (s *bootReadsServer) readResultsAndWindow() {
	t := s.t
	t.Helper()
	key := bootReadsPulls[0].issue
	s.process.call(t, http.MethodPost, "/api/v1/issues/"+key+"/artifacts",
		encodedBody(t, map[string]string{"name": "verification.md", "content": bootReadsVerification}), http.StatusCreated)
	s.readsBeforeResults = s.repairReads()
	for _, path := range []string{"/api/v1/issues/" + key + "/results", "/api/v2/issues/" + key + "/checks"} {
		t.Logf("GET %s: %.1500s", path, s.process.call(t, http.MethodGet, path, "", http.StatusOK))
	}
	passes := len(s.process.linesMatching(bootReadsWindowPassLine))
	testwait.Until(t, "one more merge window reconcile pass", func() (string, bool) {
		now := len(s.process.linesMatching(bootReadsWindowPassLine))
		return fmt.Sprintf("%d passes, %d after the results reads", now, passes), now > passes
	})
	s.readsAfterWindow = s.repairReads()
}

func (s *bootReadsServer) assert(approvalCheck bool) {
	t := s.t
	requests := s.github.counter.Requests()
	t.Logf("the fake's requests by kind and caller: %s", s.github.counter.Summary())

	t.Run("the server runs the five test settings, and no other", func(t *testing.T) {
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

	t.Run("only the lost R2 and the named background readers send CI requests", func(t *testing.T) {
		counts := map[string]int{}
		var unnamed []string
		for _, r := range requests {
			switch {
			case r.Kind == githubtest.GraphQLCheckSuites:
				counts["the merge window's reads of Dispatch's own approval check"]++
			case r.Kind == githubtest.WorkflowRuns && strings.Contains(r.Path, "/actions/workflows/"):
				counts["the CI-results repair's listings of workflow runs"]++
				t.Logf("the CI-results repair's listing: %s", bootReadsTarget(r))
			case !bootReadsCIKind(r.Kind) && r.Kind != githubtest.WorkflowRuns:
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

	t.Run("retained rows cause zero repair reads, and lost R2 causes exactly one", func(t *testing.T) {
		s.requireOnlyLostRunRead(t)
		if queries := s.github.statusContextQueries(); len(queries) != 0 {
			t.Errorf("the fake took GraphQL status-context reads %+v, want none", queries)
		}
		calls := bootReadsInstallationCalls(gitHubSamples(t, bootReadsMetrics(t, s.process)), cievents.RepairCaller)
		t.Logf("the second boot's envoy_dispatch_github_requests_total{caller=%q} with an installation's token: %v", cievents.RepairCaller, calls)
		if calls != 1 {
			t.Errorf("the server counts %v calls under %s, want 1", calls, cievents.RepairCaller)
		}
	})

	t.Run("no read names a retained control, a head with no evidence, or an unreceipted gap", func(t *testing.T) {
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
		if len(offending) > 0 {
			t.Errorf("%d reads name retained, unobserved or unreceipted CI:\n%s", len(offending), strings.Join(offending, "\n"))
		}
	})

	t.Run("the lane answer covers R2's receipt, and only it, and the record uses that answer", func(t *testing.T) {
		repairs := s.lane.repairs(s.repairFloor)
		if len(repairs) != 1 {
			t.Fatalf("the lane holds %d repair answers after the purge, want exactly one for R2", len(repairs))
		}
		answer := repairs[0]
		read := answer.read
		// The boundary is a sequence of the copy stream, in its epoch; the answer is a message of the
		// notification stream, so the copy stream's last sequence when R2 resolved, not the answer's
		// sequence, bounds it.
		if read.Kind != contracts.GithubCheckRun || read.ObjectID != bootReadsRunR2 || read.Repo != bootReadsRepo ||
			read.HeadSHA != bootReadsH1 || read.Status != http.StatusOK ||
			read.BoundaryEpoch != s.lostRunEpoch || read.Boundary < s.lostRun.RawSequence || read.Boundary > s.repairCopyTail {
			t.Fatalf("unexpected repair answer at sequence %d: %+v (the copy stream ended at %d when R2 resolved)", answer.seq, read, s.repairCopyTail)
		}
		rows := bootReadsRows(t, s.database.Pool, bootReadsH1)
		if stored := rows[fmt.Sprintf("check_run %d", bootReadsRunR2)]; stored.delivery != answer.id {
			t.Errorf("R2 carries %q, want the exact repair answer's ID %q", stored.delivery, answer.id)
		}
		// The listener stores a receipt before its copy, naming a lower bound of the copy's sequence,
		// and a second one naming the sequence the stream acknowledged. The row keeps the lower bound
		// in raw_seq and the acknowledged sequence, the one s.lostRun names, in copy_seq.
		var answered int64
		if err := s.database.Pool.QueryRow(t.Context(), `select answered_through from ci_receipt_debts
			where stream_epoch = $1 and copy_seq = $2 and delivery_guid = $3`,
			s.lostRunEpoch, int64(s.lostRun.RawSequence), s.lostRun.DeliveryGUID).Scan(&answered); err != nil {
			t.Fatalf("read the retained R2 receipt after applying the answer: %v", err)
		}
		if answered != int64(read.Boundary) {
			t.Errorf("R2's receipt answered through %d, want boundary %d", answered, read.Boundary)
		}
	})

	t.Run("R1, S's missing run and ci/marked carry their signed webhook copies", func(t *testing.T) {
		rows := bootReadsRows(t, s.database.Pool, bootReadsH1)
		for key, suffix := range map[string]string{
			fmt.Sprintf("check_run %d", bootReadsRunR1):   "ci.check_run.completed",
			fmt.Sprintf("check_run %d", s.short.withheld): "ci.check_run.completed",
			"status " + bootReadsMarked:                   "ci.status.success",
		} {
			row := rows[key]
			if row.seq <= int64(s.restartSeq) || row.epoch != s.lostRunEpoch {
				t.Fatalf("%s carries %+v, want a retained copy published after the purge", key, row)
			}
			msg, err := s.lane.js.GetMsg(cievidence.CopiesStream, uint64(row.seq))
			if err != nil {
				t.Fatalf("get the copy that wrote %s: %v", key, err)
			}
			var envelope contracts.Envelope
			if err := json.Unmarshal(msg.Data, &envelope); err != nil {
				t.Fatalf("decode the copy that wrote %s: %v", key, err)
			}
			if msg.Subject != contracts.GitHubCICopyReferenceStreamSubject(contracts.GithubSubject(bootReadsOwner, bootReadsName, suffix)) ||
				envelope.SourceEventID != row.delivery || !strings.HasPrefix(row.delivery, "results-rules-") {
				t.Errorf("%s carries %+v, but message %d is %s (delivery %q), want its signed webhook copy", key, row, row.seq, msg.Subject, envelope.SourceEventID)
			}
		}
	})

	t.Run("the results reads and the window pass cause zero additional CI repair sends", func(t *testing.T) {
		want := []string{bootReadsLostRunTarget()}
		if !slices.Equal(s.readsBeforeResults, want) || !slices.Equal(s.readsAfterWindow, want) {
			t.Errorf("repair requests before the results reads: %v; after the window pass: %v; want only %v at both points",
				s.readsBeforeResults, s.readsAfterWindow, want)
		}
		samples := gitHubSamples(t, bootReadsMetrics(t, s.process))
		if sends := counted(samples, "envoy_dispatch_github_requests_total", map[string]string{"caller": "results"}); sends != 0 {
			t.Errorf("the results routes sent %v GitHub requests, want zero", sends)
		}
	})

	t.Run("dispatch-ci is the topology's consumer of the copy stream, and R0, its suite and its workflow run, published before the bind, reached the record", func(t *testing.T) {
		if s.bound.Config.FilterSubject != cievidence.CopiesSubjects || len(s.bound.Config.FilterSubjects) != 0 {
			t.Errorf("dispatch-ci filters %q and %v, want only %q", s.bound.Config.FilterSubject, s.bound.Config.FilterSubjects, cievidence.CopiesSubjects)
		}
		if s.bound.Config.DeliverPolicy != nats.DeliverAllPolicy {
			t.Errorf("dispatch-ci has deliver policy %v, want every message", s.bound.Config.DeliverPolicy)
		}
		var seq int64
		var suiteCreated *time.Time
		var suites, workflowRuns int
		if err := s.database.Pool.QueryRow(context.Background(), `select stream_seq, check_suite_created_at,
				(select count(*) from ci_check_suites where check_suite_id = $2), (select count(*) from ci_workflow_runs where run_id = $3)
			from ci_check_runs where check_run_id = $1`,
			bootReadsRunR0, bootReadsSuiteZ, bootReadsWorkflowZ).Scan(&seq, &suiteCreated, &suites, &workflowRuns); err != nil {
			t.Fatalf("read R0's row: %v", err)
		}
		if seq != int64(s.preBindSeq) || suiteCreated == nil || !suiteCreated.Equal(s.base) || suites != 1 || workflowRuns != 1 {
			t.Errorf("R0's row has stream sequence %d and suite time %v, with %d suite and %d workflow run rows; want %d, %v, 1 and 1",
				seq, suiteCreated, suites, workflowRuns, s.preBindSeq, s.base)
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

func bootReadsLostRunTarget() string {
	return fmt.Sprintf("GET %s/check-runs/%d", bootReadsRepoPath, bootReadsRunR2)
}

func (s *bootReadsServer) requireOnlyLostRunRead(t *testing.T) {
	t.Helper()
	if got, want := s.repairReads(), []string{bootReadsLostRunTarget()}; !slices.Equal(got, want) {
		t.Fatalf("automatic CI reads %v, want only %v (zero for retained rows)", got, want)
	}
}

func (s *bootReadsServer) repairReads() []string {
	var reads []string
	for _, r := range s.github.counter.Requests() {
		if r.UserAgent == ciRepairUserAgent && !bootReadsCredentialRead(r) {
			reads = append(reads, bootReadsTarget(r))
		}
	}
	return reads
}

func (s *bootReadsServer) forbiddenNames() map[string]string {
	names := map[string]string{bootReadsH2: "H2"}
	names[strconv.FormatInt(bootReadsRunR1, 10)] = "retained R1"
	names[strconv.FormatInt(bootReadsSuiteA, 10)] = "suite A"
	names[strconv.FormatInt(bootReadsWorkflowA, 10)] = "suite A's workflow run"
	for _, rerun := range []bootReadsRerun{s.short, s.partial, s.unplaced} {
		names[strconv.FormatInt(rerun.suite, 10)] = "suite " + rerun.name
		names[strconv.FormatInt(rerun.workflowRun, 10)] = "suite " + rerun.name + "'s workflow run"
		for _, ids := range rerun.ids {
			for _, id := range ids {
				names[strconv.FormatInt(id, 10)] = "a run of suite " + rerun.name
			}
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

func (s *bootReadsServer) head(sha string) cievents.Head {
	s.t.Helper()
	head, err := cievents.Read(context.Background(), s.database.Pool, bootReadsRepo, sha)
	if err != nil {
		s.t.Fatalf("read the record of %s: %v", sha, err)
	}
	return head
}

func (s *bootReadsServer) awaitHead(what string, read func(cievents.Head) (string, bool)) {
	s.t.Helper()
	testwait.Until(s.t, what, func() (string, bool) { return read(s.head(bootReadsH1)) })
	s.t.Logf("the record holds %s", what)
}
