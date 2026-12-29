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
	"reflect"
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

const bootReadsWait = 90 * time.Second

const bootReadsWindowInterval = time.Second

const bootReadsBaseAhead = 20 * time.Minute

var bootReadsActivationReasons = []string{cievents.GapBeforeActivation, cievents.GapHeadBeforeActivation, cievents.GapLaneNotActive, cievents.GapLaneSuspended}

const bootReadsGapLine = "dispatch ci intake: messages left the stream before Dispatch read them"
const bootReadsGapCounter = "envoy_dispatch_ci_intake_gap_messages_total"
const bootReadsWindowPassLine = `msg="dispatch: merge window reconcile pass"`
const bootReadsDeliveryPassLine = `msg="dispatch delivery: delivery is not configured`

const bootReadsVerification = ":::check{#k1 negative_control=\"A head whose unit run failed.\" ci_check=\"unit\"}\n" +
	"The unit tests pass at the head.\n:::\n"

type bootReadsLoop struct {
	name          string
	line          string
	firstBootOnly bool
}

var bootReadsLoops = []bootReadsLoop{
	{"the delivery reconcile", bootReadsDeliveryPassLine, false},
	{"the CI-results repair", `msg="dispatch: CI-results repair pass"`, false},
	{"the webhook redelivery sweep", `msg="webhook redelivery sweep"`, false},
	{"the GitHub rate reading", `"msg":"github_rate_reading"`, false},
	{"the merge-group cancel, which writes its start and no pass", `msg="dispatch: merge group cancel on"`, false},
	{"the merge window reconcile", bootReadsWindowPassLine, true},
	{"the merge window evaluator", `msg="dispatch: merge window pass"`, true},
}

func bootReadsTestSettings() map[string]string {
	settings := map[string]string{}
	settings["DISPATCH_TEST_HOOKS"] = "1"
	settings["DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL"] = "250ms"
	settings["DISPATCH_TEST_WINDOW_RECONCILE_INTERVAL"] = bootReadsWindowInterval.String()
	settings["DISPATCH_TEST_REDELIVERY_INTERVAL"] = "1s"
	settings["DISPATCH_TEST_RECONCILE_AT_START"] = "1"
	settings["DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START"] = "1"
	settings["DISPATCH_TEST_MERGE_BOT_FAST"] = "1"
	return settings
}

func bootReadsNeedPostgres(t *testing.T) {
	t.Helper()
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		t.Fatalf("%s names no Postgres server: this test runs envoy-dispatch on databases of its own there", storetest.DatabaseURLEnv)
	}
}

func TestTheServerAtBootReadsNoCIOfTwoHeadsNoEventReached(t *testing.T) {
	bootReadsNeedPostgres(t)
	t.Parallel()
	bootReadsGapStep(t, false, []string{productionGitHubLoopsFile})
}

func TestTheServerWithTheApprovalCheckAtBootReadsNoCIOfTwoHeadsNoEventReached(t *testing.T) {
	bootReadsNeedPostgres(t)
	t.Parallel()
	bootReadsGapStep(t, true, []string{productionGitHubLoopsFile, approvalCheckFile})
}

func TestTheServerReadsNoCIOfRetainedRunsAMarkedStatusOrTheResultsReads(t *testing.T) {
	bootReadsNeedPostgres(t)
	t.Parallel()
	bootReadsRetainedStep(t, false, []string{productionGitHubLoopsFile})
}

func TestTheServerWithTheApprovalCheckReadsNoCIOfRetainedRunsAMarkedStatusOrTheResultsReads(t *testing.T) {
	bootReadsNeedPostgres(t)
	t.Parallel()
	bootReadsRetainedStep(t, true, []string{productionGitHubLoopsFile, approvalCheckFile})
}

func TestTheCIBackfillReadsOnlyTheCIThatNoEventReached(t *testing.T) {
	bootReadsNeedPostgres(t)
	t.Parallel()
	bootReadsBackfillStep(t)
}

func bootReadsFirstBoot(t *testing.T, files []string) (*bootReadsServer, *dispatchProcess) {
	s := newBootReadsServer(t, files)
	first := s.start("the first boot")
	s.bound = bootReadsAwaitBound(t, s.lane.js, s.database.Pool)
	s.activatedAt = bootReadsLaneControl(t, s.binary, s.database.Pool, s.databaseURL, s.natsURL, contracts.LaneActivate, 1, "boot-reads-main")
	cieventstest.ServeForTest(t, s.database.Pool)
	if !s.base.After(s.activatedAt.Add(5 * time.Minute)) {
		t.Fatalf("the run's GitHub times count from %s, not more than 5 minutes after the activation stored at %s", s.base, s.activatedAt)
	}
	s.listener = startRulesListenerFromEvent(t, s.natsURL, "", "boot-reads")
	return s, first
}

func bootReadsGapStep(t *testing.T, approvalCheck bool, files []string) {
	s, first := bootReadsFirstBoot(t, files)
	s.deliverConflictingR2()
	s.awaitLoops(first, true)
	s.gap(first)
	s.awaitLoops(s.process, false)
	s.assert(approvalCheck, "H1, H2 and M", bootReadsH1, bootReadsH2, bootReadsMergeGroupHead)
	s.assertGap()
	s.restartRepaired()
}

func bootReadsRetainedStep(t *testing.T, approvalCheck bool, files []string) {
	s, first := bootReadsFirstBoot(t, files)
	s.awaitLoops(first, true)
	s.copiesFrom()
	s.deliverH1()
	s.completeRetainedRuns()
	s.markedFlow()
	s.readResultsAndWindow()
	s.assert(approvalCheck, "H1 and H2", bootReadsH1, bootReadsH2)
	s.assertSignedCopies()
	s.assertResultsReads()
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
	copyFloor                            uint64
	copyEpoch                            int64
	repairFloor                          uint64
	firstMetrics                         string
	readsBeforeResults, readsAfterWindow []string
	preBindSeq                           uint64
	declared, bound                      *nats.ConsumerInfo
	repairCopyEnd                        uint64
}

func newBootReadsServer(t *testing.T, files []string) *bootReadsServer {
	t.Helper()
	database := storetest.Open(t)
	s := &bootReadsServer{t: t, database: database, databaseURL: databaseURLOf(t, database), base: time.Now().UTC().Add(bootReadsBaseAhead).Truncate(time.Second)}
	_, s.natsURL = testnats.LargeFileStoreLimit.Start(t)
	bustest.ProvisionURL(t, s.natsURL, 1)
	conn := testnats.Connect(t, s.natsURL)
	t.Cleanup(conn.Close)
	changes, err := topologyapply.Apply(testwait.Context(t), conn, bootReadsTopology())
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
	if s.declared, err = js.ConsumerInfo(cievidence.CopiesStream, bus.DispatchCIDurable); err != nil {
		t.Fatalf("dispatch-ci must already exist on the copy stream before startup: %v", err)
	}
	s.lane = &bootReadsLane{t: t, js: js, stream: cievidence.CopiesStream}
	s.preBindSeq = s.lane.checkRun("completed", bootReadsRunObject(bootReadsPreBindHead, bootReadsRunR0, bootReadsSuiteZ, bootReadsWorkflowZ, "pre-bind",
		s.base, s.base.Add(time.Minute), "success"))
	s.github = newBootReadsGitHub(t)
	s.buildReruns()
	s.owe()
	s.seed()
	s.env = bootReadsSettings(t, s.github.counter.URL(), bootReadsWorker(t), files)
	s.binary = cmdtest.Build(t, "envoy-dispatch", serverTag)
	return s
}

func bootReadsTopology() []hubtopology.Store {
	stores := hubtopology.Declared()
	for _, store := range stores {
		switch {
		case store.Stream != nil:
			store.Stream.Replicas = 1
		case store.Bucket != nil:
			store.Bucket.Replicas = 1
		case store.Object != nil:
			store.Object.Replicas = 1
		}
		for i := range store.Consumers {
			store.Consumers[i].Config.Replicas = 0
		}
	}
	return stores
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
		Binary: s.binary, Without: []string{"DISPATCH_TEST_HORIZON_STALL_AFTER", "DISPATCH_TEST_HORIZON_WARN_EVERY", "DISPATCH_TEST_POOL_BUDGET"}})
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
		bootReadsAwait(s.t, loop.name+"'s line "+loop.line, func() (string, bool) {
			return "no such line yet", process.Output.Lines(loop.line) != ""
		})
		first, _, _ := strings.Cut(process.Output.Lines(loop.line), "\n")
		s.t.Logf("%s: %s", loop.name, first)
	}
}

func (s *bootReadsServer) gap(first *dispatchProcess) {
	t := s.t
	t.Helper()
	run, suite, workflowRun := bootReadsMergeGroup(bootReadsMergeGroupHead, 91, s.base)
	s.lane.publishWhole([]map[string]any{run}, suite, workflowRun)
	s.lane.status(bootReadsStatusBody(bootReadsH1, bootReadsGapped, "success", 9001, s.base, bootReadsTrustedSender()))
	s.lane.awaitApplied(s.lane.status(bootReadsStatusBody(bootReadsMergeGroupHead, bootReadsMergeGrouped, "success", 9101, s.base, bootReadsTrustedSender())))
	var checkpoint, epoch int64
	if err := s.database.Pool.QueryRow(t.Context(), `select last_applied_seq, stream_epoch from ci_event_positions
		where durable = $1 and worker = 0`, bus.DispatchCICopiesPosition).Scan(&checkpoint, &epoch); err != nil {
		t.Fatalf("read the durable checkpoint before the purge: %v", err)
	}
	s.firstMetrics = bootReadsMetrics(t, first)
	before, counted := bootReadsSample(s.firstMetrics, bootReadsGapCounter)
	if counted && before != 0 {
		t.Fatalf("the first boot counted %v gap messages before any gap", before)
	}
	first.Terminate(t)
	first.WaitExit(t, "SIGTERM")
	failure := s.lane.status(bootReadsStatusBody(bootReadsH1, bootReadsGapped, "failure", 9002, s.base.Add(time.Minute), bootReadsTrustedSender()))
	grouped := s.lane.status(bootReadsStatusBody(bootReadsMergeGroupHead, bootReadsMergeGrouped, "failure", 9102, s.base.Add(time.Minute), bootReadsTrustedSender()))
	s.sendRun(bootReadsRunObject(bootReadsH1, bootReadsRunR2, bootReadsSuiteU, bootReadsWorkflowU, bootReadsNameR2,
		s.base.Add(time.Minute), s.base.Add(3*time.Minute), "success"))
	notice, err := s.lane.js.StreamInfo(bus.Stream)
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
	out := s.purge(cutoff)
	t.Logf("envoy-dispatch ci-purge --seq %d:\n%s", cutoff, out)
	if want := fmt.Sprintf("ci-purge: purged stream messages before sequence %d", cutoff); !strings.Contains(out, want) || !strings.Contains(out, "ci-purge: committed the gap") {
		t.Fatalf("ci-purge wrote %q, want the gap committed and %q", out, want)
	}
	if rows := s.gapRows(); len(rows) != 1 || rows[0].first > failure || rows[0].last != raw || !rows[0].closed || rows[0].counted {
		t.Fatalf("ci_event_gaps holds %+v after the purge, want one closed row not yet counted holding sequences %d to %d", rows, failure, raw)
	}
	stream, err := s.lane.js.StreamInfo(cievidence.CopiesStream)
	if err != nil {
		t.Fatalf("read stream after the purge: %v", err)
	}
	if epoch == 0 || bus.StreamEpoch(stream.Created) != epoch || checkpoint < 0 || uint64(checkpoint)+1 >= stream.State.FirstSeq ||
		stream.State.FirstSeq != cutoff || receipt.RawEpoch != epoch {
		t.Fatalf("want same-epoch lost prefix ending at %d with receipt %d retained: checkpoint %d/%d, stream epoch %d %+v",
			raw, msg.Sequence, epoch, checkpoint, bus.StreamEpoch(stream.Created), stream.State)
	}
	if _, err := s.lane.js.GetMsg(cievidence.CopiesStream, raw); !errors.Is(err, nats.ErrMsgNotFound) {
		t.Fatalf("read purged raw sequence %d: %v, want message not found", raw, err)
	}
	if _, err := s.lane.js.GetMsg(cievidence.ReceiptsStream, msg.Sequence); err != nil {
		t.Fatalf("read retained receipt %d: %v", msg.Sequence, err)
	}
	s.lostRun, s.lostRunEpoch = receipt, epoch
	second := s.start("the boot after the purge")
	filterMatch := `level=ERROR msg="` + bootReadsGapLine + `"`
	bootReadsAwait(t, "the second boot's ERROR line of the row ci-purge wrote, as the alert's log filter matches it", func() (string, bool) {
		lines := second.Output.Lines(`msg="` + bootReadsGapLine + `"`)
		return lines, strings.Contains(lines, "reason=recorded_outside_the_intake") && strings.Contains(lines, filterMatch)
	})
	t.Logf("the gap's ERROR line, which the alert's filter %q matches: %s", filterMatch, strings.TrimSpace(second.Output.Lines(`msg="`+bootReadsGapLine+`"`)))
	var after float64
	bootReadsAwait(t, "the second boot to count the row ci-purge wrote", func() (string, bool) {
		after, _ = bootReadsSample(bootReadsMetrics(t, second), bootReadsGapCounter)
		rows := s.gapRows()
		return fmt.Sprintf("%s %v (the first boot's %v), rows %+v", bootReadsGapCounter, after, before, rows), after > before && len(rows) > 0 && rows[0].counted
	})
	if rows := s.gapRows(); after != before+1 || len(rows) != 1 {
		t.Fatalf("once the second boot counted the row ci-purge wrote, %s is %v (the first boot's %v) and ci_event_gaps holds %+v, want the counter up by 1 and that row alone",
			bootReadsGapCounter, after, before, rows)
	}
	t.Logf("the gap's counter %s is up by 1 from %v and its row %+v is counted", bootReadsGapCounter, before, s.gapRows())
	bootReadsAwait(t, "a repair pass the closed CI repair fence stopped", func() (string, bool) {
		lines := second.Output.Lines(`msg="dispatch ci loss recovery: pass"`)
		return lines, strings.Contains(lines, "pass_stop=closed")
	})
	if got := s.repairReads(); len(got) != 0 {
		t.Fatalf("with the CI repair fence closed the repair read %v, want nothing", got)
	}
	if _, err := s.database.Pool.Exec(t.Context(), `update ci_repair_open set opened_at = clock_timestamp() - interval '63 minutes', opened_by = 'e2e'`); err != nil {
		t.Fatalf("open the CI repair fence 63 minutes ago: %v", err)
	}
	s.awaitHead("R2 resolved by the exact read", func(head cievents.Head) (string, bool) {
		run, held := bootReadsRunIn(head, bootReadsRunR2)
		return fmt.Sprintf("held %t: %+v", held, run), held && !run.Unresolved && run.Status == "completed" && run.Conclusion == "success"
	})
	copies, err := s.lane.js.StreamInfo(cievidence.CopiesStream)
	if err != nil {
		t.Fatalf("read the copy stream once R2 is resolved: %v", err)
	}
	s.repairCopyEnd = copies.State.LastSeq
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
	first, last     uint64
	closed, counted bool
}

func (s *bootReadsServer) gapRows() []bootReadsGapRow {
	s.t.Helper()
	rows, err := s.database.Pool.Query(testwait.Context(s.t), `select first_seq, last_seq, closed_at is not null, counted_at is not null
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

func (s *bootReadsServer) copiesFrom() {
	s.t.Helper()
	stream, err := s.lane.js.StreamInfo(cievidence.CopiesStream)
	if err != nil {
		s.t.Fatalf("read the copy stream before the fixture: %v", err)
	}
	s.copyFloor, s.copyEpoch = stream.State.LastSeq, bus.StreamEpoch(stream.Created)
}

func (s *bootReadsServer) awaitDeliveryPass() {
	s.t.Helper()
	passes := strings.Count(s.process.Output.String(), bootReadsDeliveryPassLine)
	bootReadsAwait(s.t, "a delivery reconcile pass after intake applied the fixture", func() (string, bool) {
		now := strings.Count(s.process.Output.String(), bootReadsDeliveryPassLine)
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
	bootReadsAwait(s.t, what, func() (string, bool) {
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
	passes := strings.Count(s.process.Output.String(), bootReadsWindowPassLine)
	bootReadsAwaitFor(t, 2*bootReadsWindowInterval+bootReadsWait, "a merge window reconcile pass begun after the results reads", func() (string, bool) {
		now := strings.Count(s.process.Output.String(), bootReadsWindowPassLine)
		return fmt.Sprintf("%d passes, %d after the results reads", now, now-passes), now >= passes+2
	})
	lines := strings.Split(strings.TrimSpace(s.process.Output.Lines(bootReadsWindowPassLine)), "\n")
	if begunAfter := lines[passes+1]; !strings.Contains(begunAfter, " failed=0 ") {
		t.Fatalf("the merge window reconcile pass begun after the results reads logged %s, want failed=0", begunAfter)
	}
	s.readsAfterWindow = s.repairReads()
}

func (s *bootReadsServer) assert(approvalCheck bool, held string, heads ...string) {
	t := s.t
	requests := s.github.counter.Requests()
	t.Logf("the fake's requests by kind and caller: %s", s.github.counter.Summary())

	t.Run("the server starts with exactly the seven named test settings", func(t *testing.T) {
		want := map[string]string{
			"DISPATCH_TEST_HOOKS":                        "1",
			"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL":  "250ms",
			"DISPATCH_TEST_WINDOW_RECONCILE_INTERVAL":    "1s",
			"DISPATCH_TEST_REDELIVERY_INTERVAL":          "1s",
			"DISPATCH_TEST_RECONCILE_AT_START":           "1",
			"DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START": "1",
			"DISPATCH_TEST_MERGE_BOT_FAST":               "1",
		}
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

	readers := "only the named background readers send CI requests"
	if s.lostRunReads() != nil {
		readers = "only the lost R2 and the named background readers send CI requests"
	}
	t.Run(readers, func(t *testing.T) {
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

	repairs := "retained rows cause zero repair reads"
	if s.lostRunReads() != nil {
		repairs += ", and lost R2 causes exactly one"
	}
	t.Run(repairs, func(t *testing.T) {
		s.requireOnlyLostRunRead(t)
		if queries := s.github.statusContextQueries(); len(queries) != 0 {
			t.Errorf("the fake took GraphQL status-context reads %+v, want none", queries)
		}
		calls := bootReadsInstallationCalls(gitHubSamples(t, bootReadsMetrics(t, s.process)), cievents.RepairCaller)
		t.Logf("the serving boot's envoy_dispatch_github_requests_total{caller=%q} with an installation's token: %v", cievents.RepairCaller, calls)
		if want := len(s.lostRunReads()); calls != float64(want) {
			t.Errorf("the server counts %v calls under %s, want %d", calls, cievents.RepairCaller, want)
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

	t.Run("the activation rule marks nothing: every gap of "+held+" is its own, each logged with its reason", func(t *testing.T) {
		t.Logf("the lane's activation is stored at %s; the run's GitHub times count from %s", s.activatedAt.UTC().Format(time.RFC3339Nano), s.base.Format(time.RFC3339))
		for _, sha := range heads {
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

func (s *bootReadsServer) assertGap() {
	t := s.t
	t.Run("the lane answer covers R2's receipt, and only it, and the record uses that answer", func(t *testing.T) {
		repairs := s.lane.repairs(s.repairFloor)
		if len(repairs) != 1 {
			t.Fatalf("the lane holds %d repair answers after the purge, want exactly one for R2", len(repairs))
		}
		answer := repairs[0]
		read := answer.read
		if read.Kind != contracts.GithubCheckRun || read.ObjectID != bootReadsRunR2 || read.Repo != bootReadsRepo ||
			read.HeadSHA != bootReadsH1 || read.Status != http.StatusOK ||
			read.BoundaryEpoch != s.lostRunEpoch || read.Boundary < s.lostRun.RawSequence || read.Boundary > s.repairCopyEnd {
			t.Fatalf("unexpected repair answer at sequence %d: %+v, want R2's read of epoch %d bounded from its lost copy %d to the copy stream's last sequence %d once R2 was resolved",
				answer.seq, read, s.lostRunEpoch, s.lostRun.RawSequence, s.repairCopyEnd)
		}
		rows := bootReadsRows(t, s.database.Pool, bootReadsH1)
		if stored := rows[fmt.Sprintf("check_run %d", bootReadsRunR2)]; stored.delivery != answer.id {
			t.Errorf("R2 carries %q, want the exact repair answer's ID %q", stored.delivery, answer.id)
		}
		var answered int64
		if err := s.database.Pool.QueryRow(t.Context(), `select answered_through from ci_receipt_debts
			where stream_epoch = $1 and raw_seq = $2 and delivery_guid = $3`,
			s.lostRunEpoch, int64(s.lostRun.RawSequence), s.lostRun.DeliveryGUID).Scan(&answered); err != nil {
			t.Fatalf("read the retained R2 receipt after applying the answer: %v", err)
		}
		if answered != int64(read.Boundary) {
			t.Errorf("R2's receipt answered through %d, want boundary %d", answered, read.Boundary)
		}
	})

	t.Run("dispatch-ci is the topology's, bound unchanged, and a copy published before the first bind reaches the record", func(t *testing.T) {
		if !s.bound.Created.Equal(s.declared.Created) || !reflect.DeepEqual(s.bound.Config, s.declared.Config) {
			t.Errorf("dispatch-ci is bound as %+v, created %s, want the consumer the topology declared before startup, %+v, created %s",
				s.bound.Config, s.bound.Created, s.declared.Config, s.declared.Created)
		}
		var runs, suites, workflowRuns int
		if err := s.database.Pool.QueryRow(context.Background(), `select (select count(*) from ci_check_runs where check_run_id = $1),
			(select count(*) from ci_check_suites where check_suite_id = $2), (select count(*) from ci_workflow_runs where run_id = $3)`,
			bootReadsRunR0, bootReadsSuiteZ, bootReadsWorkflowZ).Scan(&runs, &suites, &workflowRuns); err != nil {
			t.Fatalf("read R0's rows: %v", err)
		}
		r0 := bootReadsRows(t, s.database.Pool, bootReadsPreBindHead)[fmt.Sprintf("check_run %d", bootReadsRunR0)]
		if runs != 1 || suites != 0 || workflowRuns != 0 || r0.seq != int64(s.preBindSeq) || r0.epoch != s.lostRunEpoch {
			t.Errorf("the record holds %d rows of R0, %d of its suite and %d of its workflow run, and R0 at the pre-bind head as %+v, want R0's own row alone, at that head, from stream sequence %d of epoch %d before the bind",
				runs, suites, workflowRuns, r0, s.preBindSeq, s.lostRunEpoch)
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
		for _, r := range s.github.counter.Requests() {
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
}

func (s *bootReadsServer) assertSignedCopies() {
	s.t.Run("R1, S's missing run and ci/marked carry their signed webhook copies", func(t *testing.T) {
		rows := bootReadsRows(t, s.database.Pool, bootReadsH1)
		for key, suffix := range map[string]string{
			fmt.Sprintf("check_run %d", bootReadsRunR1):   "check_run.completed",
			fmt.Sprintf("check_run %d", s.short.withheld): "check_run.completed",
			"status " + bootReadsMarked:                   "status.success",
		} {
			row := rows[key]
			if row.seq <= int64(s.copyFloor) || row.epoch != s.copyEpoch {
				t.Fatalf("%s carries %+v, want a copy of epoch %d published after sequence %d", key, row, s.copyEpoch, s.copyFloor)
			}
			msg, err := s.lane.js.GetMsg(cievidence.CopiesStream, uint64(row.seq))
			if err != nil {
				t.Fatalf("get the copy that wrote %s: %v", key, err)
			}
			var envelope contracts.Envelope
			if err := json.Unmarshal(msg.Data, &envelope); err != nil {
				t.Fatalf("decode the copy that wrote %s: %v", key, err)
			}
			if msg.Subject != cievidence.CopiesSubjectPrefix+bootReadsOwner+"."+bootReadsName+"."+suffix ||
				envelope.SourceEventID != row.delivery || !strings.HasPrefix(row.delivery, "results-rules-") {
				t.Errorf("%s carries %+v, but message %d is %s (delivery %q), want its signed webhook copy", key, row, row.seq, msg.Subject, envelope.SourceEventID)
			}
		}
	})
}

func (s *bootReadsServer) assertResultsReads() {
	s.t.Run("the results reads and the window pass cause zero additional CI repair sends", func(t *testing.T) {
		want := s.lostRunReads()
		if !slices.Equal(s.readsBeforeResults, want) || !slices.Equal(s.readsAfterWindow, want) {
			t.Errorf("repair requests before the results reads: %v; after the window pass: %v; want only %v at both points",
				s.readsBeforeResults, s.readsAfterWindow, want)
		}
		samples := gitHubSamples(t, bootReadsMetrics(t, s.process))
		if sends := counted(samples, "envoy_dispatch_github_requests_total", map[string]string{"caller": "results"}); sends != 0 {
			t.Errorf("the results routes sent %v GitHub requests, want zero", sends)
		}
	})
}

func bootReadsLostRunTarget() string {
	return fmt.Sprintf("GET %s/check-runs/%d", bootReadsRepoPath, bootReadsRunR2)
}

func (s *bootReadsServer) lostRunReads() []string {
	if s.lostRun.ObjectID == 0 {
		return nil
	}
	return []string{bootReadsLostRunTarget()}
}

func (s *bootReadsServer) requireOnlyLostRunRead(t *testing.T) {
	t.Helper()
	if got, want := s.repairReads(), s.lostRunReads(); !slices.Equal(got, want) {
		t.Fatalf("automatic CI reads %v, want only %v (zero for retained rows)", got, want)
	}
}

func (s *bootReadsServer) restartRepaired() {
	t := s.t
	t.Helper()
	repairsBefore, rowsBefore := len(s.repairReads()), s.gapRows()
	s.process.Terminate(t)
	s.process.WaitExit(t, "SIGTERM")
	third := s.start("the boot after the repair")
	s.awaitLoops(third, false)
	s.awaitDeliveryPass()
	s.awaitDeliveryPass()
	reads := s.repairReads()
	metrics := bootReadsMetrics(t, third)
	gapMessages, _ := bootReadsSample(metrics, bootReadsGapCounter)
	calls := bootReadsInstallationCalls(gitHubSamples(t, metrics), cievents.RepairCaller)
	if rows := s.gapRows(); len(reads) != repairsBefore || calls != 0 || gapMessages != 0 || !slices.Equal(rows, rowsBefore) {
		t.Fatalf("the boot after the repair sent the repair reads %v beyond the %d before it, counts %v calls under %s and %v gap messages, and leaves ci_event_gaps %+v (before it: %+v); want no read, no gap and the same rows",
			reads[repairsBefore:], repairsBefore, calls, cievents.RepairCaller, gapMessages, rows, rowsBefore)
	}
	t.Logf("the boot after the repair sent no repair read in %d delivery passes", strings.Count(third.Output.String(), bootReadsDeliveryPassLine))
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
	names[bootReadsPreBindHead] = "R0's head, published before the bind"
	names[bootReadsMergeGroupHead] = "M, the merge-group head"
	names[strconv.FormatInt(bootReadsSuiteZ, 10)] = "R0's suite"
	names[strconv.FormatInt(bootReadsWorkflowZ, 10)] = "R0's workflow run"
	return names
}

func (s *bootReadsServer) head(sha string) cievents.Head {
	s.t.Helper()
	head, err := cievents.Read(testwait.Context(s.t), s.database.Pool, bootReadsRepo, sha)
	if err != nil {
		s.t.Fatalf("read the record of %s: %v", sha, err)
	}
	return head
}

func (s *bootReadsServer) awaitHead(what string, read func(cievents.Head) (string, bool)) {
	s.t.Helper()
	bootReadsAwait(s.t, what, func() (string, bool) { return read(s.head(bootReadsH1)) })
	s.t.Logf("the record holds %s", what)
}
