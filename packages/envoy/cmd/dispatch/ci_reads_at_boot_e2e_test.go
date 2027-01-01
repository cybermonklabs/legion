package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/dispatchlog"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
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

const bootReadsGapReadsLine = "dispatch ci repair: the reads after a gap "
const bootReadsGapCounter = "envoy_dispatch_ci_intake_gap_messages_total"
const bootReadsDeliveryInterval = 500 * time.Millisecond

var (
	bootReadsGapLine          = logLine("dispatch ci intake: messages left the stream before Dispatch read them")
	bootReadsWindowPassLine   = logLine("dispatch: merge window reconcile pass")
	bootReadsDeliverySkipLine = logLine("dispatch duty: leased pass skipped", "lease", deliveryReconcileLeaseName)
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
	{"the webhook redelivery sweep", logLine("webhook redelivery sweep"), false},
	{"the GitHub rate reading", logLine("github_rate_reading"), false},
	{"the merge-group cancel, which writes its start and no pass", logLine("dispatch: merge group cancel on"), false},
	{"the merge window reconcile", bootReadsWindowPassLine, true},
	{"the merge window evaluator", logLine("dispatch: merge window pass"), true},
}

func bootReadsTestSettings() map[string]string {
	settings := map[string]string{}
	settings["DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL"] = bootReadsDeliveryInterval.String()
	settings["DISPATCH_TEST_CI_OVERDUE_AFTER"] = "4s"
	settings["DISPATCH_TEST_CI_REPAIR_PASS_LIMIT"] = "1m"
	settings["DISPATCH_TEST_LEASE_INTERVAL"] = "2s"
	settings["DISPATCH_TEST_REDELIVERY_INTERVAL"] = "2s"
	settings["DISPATCH_TEST_RECONCILE_AT_START"] = "1"
	settings["DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START"] = "1"
	settings["DISPATCH_TEST_MERGE_BOT_FAST"] = "1"
	return settings
}

// The server repairs over its first boot and the boot after a purge: it reads each object that its
// record proves incomplete once under ci_repair, asks a marked status context again after each answer
// that cannot be used, and reads R2 twice, once for its deliveries that disagree and once for its lost
// copy. After the purge it reads the two older statuses at open heads until GitHub answers each, and
// the merge window takes no answer from them before; the one at a merge-group head stays unread. S is
// short of a run that has a job row, so that run's own read is due no later than S's listing: the
// listing is sent only where both fall due in one pass, and the test allows none or one. The server
// lists no commit's checks and reads nothing of a head whose record is whole. After an answer that it
// cannot use, the repair waits as long as the read came after the event that made the status owed, so
// the test moves the stored times of both back.
func TestTheServerAtBootRepairsOnlyWhatItsRecordProvesMissing(t *testing.T) {
	bootReadsNeedsPostgres(t)
	t.Parallel()
	bootReadsMainStep(t, false, []string{productionGitHubLoopsFile})
}

func TestTheServerAtBootWithTheApprovalCheckRepairsOnlyWhatItsRecordProvesMissing(t *testing.T) {
	bootReadsNeedsPostgres(t)
	t.Parallel()
	bootReadsMainStep(t, true, []string{productionGitHubLoopsFile, approvalCheckFile})
}

func TestTheServersLoopsReadNoCIBesideTheBackfill(t *testing.T) {
	bootReadsNeedsPostgres(t)
	t.Parallel()
	bootReadsBackfillStep(t)
}

func bootReadsNeedsPostgres(t *testing.T) {
	t.Helper()
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		t.Fatalf("%s names no Postgres server: this test runs envoy-dispatch on databases of its own there", storetest.DatabaseURLEnv)
	}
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
	s.gap(first)
	s.awaitLoops(s.process, false)
	s.repairOwedObjects()
	s.completeCIResultsRun()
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
	secondBootFrom                       int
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
		Binary: s.binary, Without: hookSettingNames()})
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

func (s *bootReadsServer) gap(first *dispatchProcess) {
	t := s.t
	t.Helper()
	run, suite, workflowRun := bootReadsMergeGroup(bootReadsMergeGroupHead, 91, s.base)
	s.lane.publishWhole([]map[string]any{run}, suite, workflowRun)
	run, suite, workflowRun = bootReadsWhole(bootReadsH3, 103, 93, s.base)
	s.lane.publishWhole([]map[string]any{run}, suite, workflowRun)
	s.lane.status(bootReadsStatusBody(bootReadsH3, bootReadsRequired, "success", 9301, s.base, bootReadsTrustedSender()))
	s.lane.status(bootReadsStatusBody(bootReadsH1, bootReadsGapped, "success", 9001, s.base, bootReadsTrustedSender()))
	s.lane.awaitApplied(s.lane.status(bootReadsStatusBody(bootReadsMergeGroupHead, bootReadsMergeGrouped, "success", 9101, s.base, bootReadsTrustedSender())))
	s.awaitWindowReady("before the gap")
	var checkpoint, epoch int64
	if err := s.database.Pool.QueryRow(t.Context(), `select last_applied_seq, stream_epoch from ci_event_positions
		where durable = $1 and worker = 0`, envoybustest.DispatchCICopiesPosition).Scan(&checkpoint, &epoch); err != nil {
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
	lost := bootReadsRunObject(bootReadsH1, bootReadsRunR2, bootReadsSuiteU, bootReadsWorkflowU, bootReadsNameR2,
		s.base.Add(time.Minute), s.base.Add(6*time.Minute), "failure")
	s.github.set(fmt.Sprintf("%s/check-runs/%d", bootReadsRepoPath, bootReadsRunR2), lost)
	s.sendRun(lost)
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
	s.requireHeldByGap("after the purge", bootReadsGappedAtH1, bootReadsRequiredAtH3, bootReadsMergeGroupedAtM)
	s.requireWindowWaits("after the purge")
	older := s.lane.status(bootReadsStatusBody(bootReadsH1, bootReadsGapped, "success", 9000, s.base.Add(-time.Minute), bootReadsTrustedSender()))
	s.secondBootFrom = len(s.github.counter.Requests())
	s.github.answerStatus(bootReadsGappedAtH1, http.StatusBadGateway, map[string]any{"message": "Server Error"})
	s.github.answerStatus(bootReadsRequiredAtH3, http.StatusBadGateway, map[string]any{"message": "Server Error"})
	second := s.start("the boot after the purge")
	s.deliverH1()
	s.readsAfterGap(older)
	recordedOutside := bootReadsGapLine.at("ERROR").with("reason", "recorded_outside_the_intake")
	testwait.Until(t, "the second boot's ERROR line of the row ci-purge wrote, as the alert's log filter matches it", func() (string, bool) {
		return rawLines(second.linesMatching(bootReadsGapLine)), second.loggedLine(recordedOutside)
	})
	t.Logf("the gap's ERROR line, %s: %s", recordedOutside, rawLines(second.linesMatching(bootReadsGapLine)))
	testwait.Until(t, bootReadsGapCounter+" up by 1 and the row counted", func() (string, bool) {
		after, _ := bootReadsSample(bootReadsMetrics(t, second), bootReadsGapCounter)
		rows := s.gapRows()
		return fmt.Sprintf("%s %v (the first boot's %v), rows %+v", bootReadsGapCounter, after, before, rows), after == before+1 && len(rows) == 1 && rows[0].counted
	})
	t.Logf("the gap's counter %s is up by 1 from %v and its row %+v is counted", bootReadsGapCounter, before, s.gapRows())
	s.awaitHead("R2 with the failure of its lost copy, by the recovery's read", func(head cievents.Head) (string, bool) {
		run, held := bootReadsRunIn(head, bootReadsRunR2)
		return fmt.Sprintf("held %t: %+v", held, run), held && !run.Unresolved && run.Status == "completed" && run.Conclusion == "failure"
	})
	copies, err := s.lane.js.StreamInfo(cievidence.CopiesStream)
	if err != nil {
		t.Fatalf("read the copy stream once R2 resolved: %v", err)
	}
	s.repairCopyTail = copies.State.LastSeq
}

func (s *bootReadsServer) purge(seq uint64) string {
	s.t.Helper()
	token := writeFile(s.t, "operator-token", "boot-reads-operator\n")
	out, err := dispatchCommand(s.t, s.binary, map[string]string{"DATABASE_URL": s.databaseURL, "NATS_URLS": s.natsURL},
		"ci-purge", "--seq", strconv.FormatUint(seq, 10), "--token-file", token).CombinedOutput()
	if err != nil {
		s.t.Fatalf("envoy-dispatch ci-purge --seq %d: %v\n%s", seq, err, out)
	}
	return string(out)
}

func (s *bootReadsServer) readsAfterGap(older uint64) {
	t := s.t
	t.Helper()
	creator := bootReadsCreator("ci-bot[bot]", 4101)
	s.lane.awaitApplied(older)
	gapped := s.awaitStatusRead("the server error for ci/gapped", bootReadsGappedAtH1, time.Time{})
	required := s.awaitStatusRead("the server error for ci/required", bootReadsRequiredAtH3, time.Time{})
	s.requireHeldByGap("after an older status and a server error for each", bootReadsGappedAtH1, bootReadsRequiredAtH3)
	s.requireWindowWaits("after a server error")
	s.github.answerStatus(bootReadsRequiredAtH3, http.StatusOK, bootReadsStatusContextAnswer(bootReadsRequired, "success", s.base, creator))
	s.github.answerStatus(bootReadsGappedAtH1, http.StatusOK, bootReadsStatusContextAnswer(bootReadsGapped, "", time.Time{}, nil))
	s.askStatusAgain(bootReadsRequiredAtH3, required)
	s.askStatusAgain(bootReadsGappedAtH1, gapped)
	gapped = s.awaitStatusRead("the answer that names no ci/gapped", bootReadsGappedAtH1, gapped)
	s.requireHeldByGap("after an answer that names no such context", bootReadsGappedAtH1)
	s.github.answerStatus(bootReadsGappedAtH1, http.StatusOK, bootReadsStatusContextAnswer(bootReadsGapped, "failure", s.base.Add(time.Minute), creator))
	s.askStatusAgain(bootReadsGappedAtH1, gapped)
	s.awaitWindowReady("after GitHub answered ci/required")
	s.awaitHead("ci/gapped with the failure that GitHub answered at last", func(head cievents.Head) (string, bool) {
		held := slices.ContainsFunc(head.Missing, func(gap cievents.Gap) bool { return gap.Name == bootReadsGapped })
		i := slices.IndexFunc(head.Statuses, func(status cievidence.Status) bool { return status.Context == bootReadsGapped })
		if i < 0 {
			return fmt.Sprintf("no status, held %t", held), false
		}
		return fmt.Sprintf("%+v, held %t", head.Statuses[i], held),
			!held && head.Statuses[i].State == "failure" && head.Statuses[i].CreatedAt.Equal(s.base.Add(time.Minute))
	})
	var lines []dispatchlog.Line
	testwait.Until(t, "the line that ends the reads after the gap", func() (string, bool) {
		lines = s.process.linesMatching(logLineStarting(bootReadsGapReadsLine))
		return rawLines(lines), len(lines) > 1
	})
	for i, want := range []lineWant{
		logLine(bootReadsGapReadsLine+"started", "heads", "2").at("INFO"),
		logLine(bootReadsGapReadsLine+"ended", "heads", "0").at("INFO"),
	} {
		t.Logf("the reads after the gap: %s", lines[i].Raw)
		if len(lines) != 2 || !want.holds(lines[i]) {
			t.Fatalf("the reads after the gap wrote %s, want 2 lines, line %d of %s", rawLines(lines), i+1, want)
		}
	}
}

func (s *bootReadsServer) requireHeldByGap(when string, contexts ...bootReadsContext) {
	s.t.Helper()
	for _, at := range contexts {
		head := s.head(at.head)
		if !slices.ContainsFunc(head.Missing, func(gap cievents.Gap) bool {
			return gap.Name == at.name && gap.Reason == cievents.GapStatusBeforeLaneGap
		}) {
			s.t.Fatalf("%s %s's gaps are %+v, want %s read as incomplete after the lane gap", when, at.head, head.Missing, at.name)
		}
		s.t.Logf("%s the record holds %s at %s as an incomplete read, by the reason %s", when, at.name, at.head, cievents.GapStatusBeforeLaneGap)
	}
}

func (s *bootReadsServer) windowOfH3() (mergewindow.Readiness, error) {
	snapshot, err := delivery.NewAttributor().WithMergeWindow([]string{bootReadsRepo}).LoadWindowSnapshot(context.Background(), s.database.Pool,
		bootReadsRepo, time.Now())
	if err != nil {
		return mergewindow.Readiness{}, err
	}
	i := slices.IndexFunc(snapshot.PullRequests, func(pull mergewindow.PullRequest) bool { return pull.Head == bootReadsH3 })
	if i < 0 || !slices.Contains(snapshot.RequiredChecks, bootReadsRequired) {
		return mergewindow.Readiness{}, fmt.Errorf("the window holds %d pull requests, H3's at %d, and requires %v", len(snapshot.PullRequests), i, snapshot.RequiredChecks)
	}
	return mergewindow.Ready(snapshot.PullRequests[i], snapshot.RequiredChecks, snapshot.ApprovalCheck), nil
}

func (s *bootReadsServer) awaitWindowReady(when string) {
	s.t.Helper()
	testwait.Until(s.t, "the merge window to read H3's pull request as ready "+when, func() (string, bool) {
		readiness, err := s.windowOfH3()
		return fmt.Sprintf("%+v (%v)", readiness, err), err == nil && readiness.Ready
	})
	s.t.Logf("the merge window reads H3's pull request as ready %s", when)
}

func (s *bootReadsServer) requireWindowWaits(when string) {
	s.t.Helper()
	readiness, err := s.windowOfH3()
	if err != nil || readiness.Ready || readiness.Fact != mergewindow.UnreadChecks && readiness.Failed != bootReadsRequired {
		s.t.Fatalf("%s the merge window reads H3's pull request as %+v (%v), want its checks unread", when, readiness, err)
	}
	s.t.Logf("%s the merge window reads H3's pull request as not ready: %+v", when, readiness)
}

type bootReadsGapRow struct {
	first, last     uint64
	closed, counted bool
}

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

func (s *bootReadsServer) deliverConflictingR2() {
	s.t.Helper()
	l, base, h := s.lane, s.base, bootReadsH1
	l.checkRun("completed", bootReadsRunObject(h, bootReadsRunR2, bootReadsSuiteU, bootReadsWorkflowU, bootReadsNameR2, base.Add(time.Minute), base.Add(3*time.Minute), "success"))
	l.checkRun("completed", bootReadsRunObject(h, bootReadsRunR2, bootReadsSuiteU, bootReadsWorkflowU, bootReadsNameR2, base.Add(time.Minute), base.Add(4*time.Minute), "failure"))
	l.workflowRun(bootReadsWorkflowRunObject(h, bootReadsWorkflowU, bootReadsSuiteU, 1, "success", base, base.Add(5*time.Minute)))
	l.awaitApplied(l.checkSuite(bootReadsSuiteObject(h, bootReadsPulls[0].number, bootReadsSuiteU, 1, "success", base, base.Add(5*time.Minute))))
	s.awaitHead("R2 resolved by its own read, after two completions that disagree", func(head cievents.Head) (string, bool) {
		run, held := bootReadsRunIn(head, bootReadsRunR2)
		return fmt.Sprintf("held %t: %+v", held, run), held && !run.Unresolved && run.Status == "completed" && run.Conclusion == "success"
	})
	s.requireRepairReads(s.t, map[string]int{bootReadsRunTarget(bootReadsRunR2): 1})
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

func (s *bootReadsServer) repairOwedObjects() {
	t := s.t
	t.Helper()
	defer s.dumpRepairFactsOnFailure(s.unplaced.suite)
	s.awaitHead("R1 completed by its read", func(head cievents.Head) (string, bool) {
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
	s.requireRepairReads(t, s.owedReads(bootReadsGapReads))
	var placed []int64
	var jobs int
	if err := s.database.Pool.QueryRow(t.Context(), `select array_agg(check_run_id order by check_run_id),
			(select count(*) from ci_workflow_jobs where run_id = $2)
		from ci_check_runs where check_suite_id = $1 and listed_attempt = 2`, s.unplaced.suite, s.unplaced.workflowRun).Scan(&placed, &jobs); err != nil {
		t.Fatalf("read N's latest attempt placements: %v", err)
	}
	if want := slices.Sorted(slices.Values(s.unplaced.ids[1])); !slices.Equal(placed, want) || jobs != 0 {
		t.Fatalf("N's listing placed %v in the latest attempt, with %d job rows, want %v and none", placed, jobs, want)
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
	at := func(minute int) time.Time { return base.Add(time.Duration(minute) * time.Minute) }
	success := func(id int64, minute int) {
		t.Helper()
		s.listener.postGitHubWebhook(t, contracts.GithubStatusKind, bootReadsStatusBody(bootReadsH1, bootReadsMarked, "success", id, at(minute), sender))
		s.awaitMarked("the success before the marker", cievidence.Status{ID: id, State: "success", CreatedAt: at(minute)})
	}
	marker := func(id int64, state string, minute int) {
		t.Helper()
		s.lane.awaitApplied(s.lane.marker(bootReadsStatusBody(bootReadsH1, bootReadsMarked, state, id, at(minute), sender)))
	}
	creator := bootReadsCreator("ci-bot[bot]", 4101)

	success(9101, 0)
	s.github.answerStatus(bootReadsMarkedAtH1, http.StatusOK, bootReadsStatusContextAnswer(bootReadsMarked, "failure", at(1), creator))
	marker(9102, "failure", 1)
	s.awaitMarked("the failure that GitHub answered after the marker", cievidence.Status{State: "failure", CreatedAt: at(1)})

	success(9103, 2)
	read := s.statusReadAt(bootReadsMarkedAtH1)
	s.github.answerStatus(bootReadsMarkedAtH1, http.StatusBadGateway, map[string]any{"message": "Server Error"})
	marker(9104, "success", 3)
	s.requireIncomplete("after the marker")
	read = s.awaitStatusRead("the server error", bootReadsMarkedAtH1, read)
	s.ageStatus(bootReadsMarkedAtH1)
	s.requireIncomplete("after a server error")
	s.github.answerStatus(bootReadsMarkedAtH1, http.StatusOK, bootReadsStatusContextAnswer(bootReadsMarked, "", time.Time{}, nil))
	s.askStatusAgain(bootReadsMarkedAtH1, read)
	read = s.awaitStatusRead("the answer that names no such context", bootReadsMarkedAtH1, read)
	s.requireIncomplete("after an answer that names no such context")
	s.github.answerStatus(bootReadsMarkedAtH1, http.StatusOK, bootReadsStatusContextAnswer(bootReadsMarked, "success", at(3), creator))
	s.askStatusAgain(bootReadsMarkedAtH1, read)
	s.awaitMarked("the success that GitHub answered at last", cievidence.Status{State: "success", CreatedAt: at(3)})
	s.awaitDeliveryPass()
	s.requireRepairReads(t, s.owedReads(bootReadsGapReads+bootReadsMarkedReads-1))
}

func (s *bootReadsServer) statusReadAt(at bootReadsContext) time.Time {
	s.t.Helper()
	var read *time.Time
	if err := s.database.Pool.QueryRow(context.Background(), `select read_at from ci_commit_statuses where head_sha = $1 and context = $2`,
		at.head, at.name).Scan(&read); err != nil {
		s.t.Fatalf("read when %s was last read: %v", at.name, err)
	}
	if read == nil {
		return time.Time{}
	}
	return *read
}

func (s *bootReadsServer) ageStatus(at bootReadsContext) {
	s.t.Helper()
	if _, err := s.database.Pool.Exec(s.t.Context(), `update ci_commit_statuses set last_delivery_at = last_delivery_at - interval '1 minute'
		where head_sha = $1 and context = $2`, at.head, at.name); err != nil {
		s.t.Fatalf("move the delivery of %s back by a minute: %v", at.name, err)
	}
}

func (s *bootReadsServer) askStatusAgain(at bootReadsContext, read time.Time) {
	s.t.Helper()
	if _, err := s.database.Pool.Exec(s.t.Context(), `update ci_commit_statuses c set read_at = n.origin from ci_repair_needs n
		where c.head_sha = $1 and c.context = $2 and c.read_at = $3
			and n.kind = 'status' and n.head_sha = c.head_sha and n.object_name = c.context`, at.head, at.name, read); err != nil {
		s.t.Fatalf("move the read of %s at %s back to what made it owed: %v", at.name, read, err)
	}
}

func (s *bootReadsServer) awaitStatusRead(what string, at bootReadsContext, before time.Time) time.Time {
	s.t.Helper()
	var read time.Time
	testwait.Until(s.t, what+" in the record", func() (string, bool) {
		read = s.statusReadAt(at)
		return fmt.Sprintf("%s last read at %s, before at %s", at.name, read, before), read.After(before)
	})
	return read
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

func (s *bootReadsServer) completeCIResultsRun() {
	t := s.t
	t.Helper()
	run := bootReadsWorkflowRunObject(bootReadsScheduledHead, bootReadsWorkflowScheduled, bootReadsSuiteScheduled, 1, "success", s.base, s.base.Add(time.Minute))
	run["path"], run["event"], run["head_branch"] = ".github/workflows/ci-results.yaml", "schedule", "main"
	s.listener.postGitHubWebhook(t, contracts.GithubWorkflowRun, map[string]any{
		"action": "completed", "workflow_run": run, "repository": bootReadsRepository(),
	})
	subject := contracts.GithubWorkflowSubject(bootReadsOwner, bootReadsName, "ci-results.yaml", "completed")
	if _, err := s.lane.js.GetLastMsg(testnatsstream.NotificationsStream, subject); err != nil {
		t.Fatalf("the listener relayed no %s for the delivery intake: %v", subject, err)
	}
	testnats.AwaitConsumed(t, s.lane.js, testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable, "Dispatch's delivery intake to take the CI-results run's envelope")
}

func (s *bootReadsServer) readResultsAndWindow() {
	t := s.t
	t.Helper()
	key := bootReadsPulls[0].issue
	s.process.call(t, http.MethodPost, "/api/v1/issues/"+key+"/artifacts",
		encodedBody(t, map[string]string{"name": "verification.md", "content": bootReadsVerification}), http.StatusCreated)
	resume := s.pauseDeliveryPasses()
	failedAt := s.base.Add(20 * time.Minute)
	s.github.answerStatus(bootReadsMarkedAtH1, http.StatusOK,
		bootReadsStatusContextAnswer(bootReadsMarked, "failure", failedAt, bootReadsCreator("ci-bot[bot]", 4101)))
	s.lane.awaitApplied(s.lane.marker(bootReadsStatusBody(bootReadsH1, bootReadsMarked, "failure", 9105, failedAt, bootReadsTrustedSender())))
	s.requireIncomplete("before the results reads")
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
	resume()
	s.awaitMarked("the failure that the next delivery pass read", cievidence.Status{State: "failure", CreatedAt: failedAt})
	s.awaitDeliveryPass()
}

func (s *bootReadsServer) pauseDeliveryPasses() (resume func()) {
	t := s.t
	t.Helper()
	period := duty.LeasePeriod(bootReadsDeliveryInterval)
	key := duty.PassKey(deliveryReconcileLeaseName, period)
	skips := func() int { return len(s.process.linesMatching(bootReadsDeliverySkipLine)) }
	before := skips()
	testwait.Until(t, "the delivery reconcile to skip a pass as served", func() (string, bool) {
		if _, err := s.database.Pool.Exec(t.Context(), `insert into duty_passes (lease, boundary, period_ns) values ($1, now() + interval '1 hour', $2)
			on conflict (lease) do update set boundary = excluded.boundary`, key, period.Nanoseconds()); err != nil {
			t.Fatalf("record the delivery reconcile's coming periods as served: %v", err)
		}
		now := skips()
		return fmt.Sprintf("%d skips, %d before", now, before), now > before
	})
	return func() {
		t.Helper()
		if _, err := s.database.Pool.Exec(t.Context(), `delete from duty_passes where lease = $1`, key); err != nil {
			t.Fatalf("free the delivery reconcile's periods: %v", err)
		}
	}
}

func (s *bootReadsServer) assert(approvalCheck bool) {
	t := s.t
	requests := s.github.counter.Requests()
	t.Logf("the fake's requests by kind and caller: %s", s.github.counter.Summary())

	t.Run("the server runs the eight test settings, and no other", func(t *testing.T) {
		bootReadsOnlyTestSettings(t, s.process, bootReadsTestSettings())
	})

	t.Run("the server that serves CI from events runs the CI verify and no CI reconcile", func(t *testing.T) {
		if !s.process.loggedLine(bootReadsVerifyPassLine) {
			t.Errorf("CI verify ended no pass: no line %s", bootReadsVerifyPassLine)
		}
		var passes int
		if err := s.database.Pool.QueryRow(t.Context(), `select count(*) from ci_reconcile_passes`).Scan(&passes); err != nil || passes != 0 {
			t.Errorf("the CI reconcile recorded %d passes (%v), want none", passes, err)
		}
	})

	t.Run("only the repair and the named background readers send CI requests", func(t *testing.T) {
		counts := map[string]int{}
		var unnamed []string
		for _, r := range requests {
			switch {
			case r.Kind == githubtest.GraphQLCheckSuites:
				counts["the merge window's reads of Dispatch's own approval check"]++
			case !bootReadsCIKind(r.Kind) && r.Kind != githubtest.WorkflowRuns:
				continue
			case s.github.ownCheckWrite(r):
				counts["Dispatch's writes of its own check runs"]++
				t.Logf("a write of Dispatch's own check run: %s", bootReadsTarget(r))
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
		for run, own := range s.github.madeRuns() {
			t.Logf("Dispatch made the check run %s", run)
			if !own {
				unnamed = append(unnamed, "the new check run "+run)
			}
		}
		if len(unnamed) > 0 {
			t.Errorf("the fake took %d requests for check runs, check suites, statuses or rollups that this test does not name:\n%s", len(unnamed), strings.Join(unnamed, "\n"))
		}
	})

	t.Run("a completed run of ci-results.yaml costs no request for the run or for a workflow file", func(t *testing.T) {
		run := fmt.Sprintf("%s/actions/runs/%d", bootReadsRepoPath, bootReadsWorkflowScheduled)
		var asked []string
		for _, r := range requests {
			if r.Path == run || strings.HasPrefix(r.Path, run+"/") || strings.Contains(r.Path, "/actions/workflows/") {
				asked = append(asked, bootReadsTarget(r))
			}
		}
		if len(asked) > 0 {
			t.Errorf("the fake took %d such requests, want none:\n%s", len(asked), strings.Join(asked, "\n"))
		}
	})

	t.Run("each owed object is read once under ci_repair, and lost R2 once more", func(t *testing.T) {
		s.requireRepairReads(t, s.owedReads(bootReadsGapReads+bootReadsMarkedReads))
		queries := map[bootReadsStatusQuery]int{}
		for _, query := range s.github.statusContextQueries() {
			queries[query]++
		}
		wanted := map[bootReadsStatusQuery]int{
			{bootReadsMarkedAtH1, ciRepairUserAgent}:   bootReadsMarkedReads,
			{bootReadsGappedAtH1, ciRepairUserAgent}:   3,
			{bootReadsRequiredAtH3, ciRepairUserAgent}: bootReadsGapReads - 3,
		}
		if !maps.Equal(queries, wanted) {
			t.Errorf("the fake took the GraphQL status-context reads %v, want %v", queries, wanted)
		}
		want := 0
		for _, r := range requests[s.secondBootFrom:] {
			if r.UserAgent == ciRepairUserAgent && !bootReadsCredentialRead(r) && r.Path != "/rate_limit" {
				want++
			}
		}
		calls := bootReadsInstallationCalls(gitHubSamples(t, bootReadsMetrics(t, s.process)), cievents.RepairCaller)
		t.Logf("the second boot's envoy_dispatch_github_requests_total{caller=%q} with an installation's token: %v", cievents.RepairCaller, calls)
		if calls != float64(want) {
			t.Errorf("the server counts %v calls under %s, want the %d that the fake took from the repair", calls, cievents.RepairCaller, want)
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
		repairs := slices.DeleteFunc(s.lane.repairs(s.repairFloor), func(answer bootReadsRepair) bool { return answer.read.ObjectID != bootReadsRunR2 })
		if len(repairs) != 1 {
			t.Fatalf("the lane holds %d repair answers of R2 after the purge, want exactly one", len(repairs))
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

	t.Run("R1, S's missing run, ci/marked, ci/gapped and ci/required carry the repair's answers", func(t *testing.T) {
		rows := bootReadsRows(t, s.database.Pool, bootReadsH1)
		required := "status " + bootReadsRequired
		rows[required] = bootReadsRows(t, s.database.Pool, bootReadsH3)[required]
		answers := map[string]bootReadsRepair{}
		for _, answer := range s.lane.repairs(s.repairFloor) {
			answers[answer.id] = answer
		}
		for _, key := range []string{fmt.Sprintf("check_run %d", bootReadsRunR1), fmt.Sprintf("check_run %d", s.short.withheld), "status " + bootReadsMarked,
			"status " + bootReadsGapped, required} {
			head := bootReadsH1
			if key == required {
				head = bootReadsH3
			}
			answer, repaired := answers[rows[key].delivery]
			if !repaired || answer.read.Status != http.StatusOK || answer.read.HeadSHA != head {
				t.Errorf("%s carries %+v, want a repair's answer of status 200 at %s", key, rows[key], head)
			}
		}
	})

	t.Run("with a status owed and no delivery pass, the results reads and the window pass cause zero CI repair sends", func(t *testing.T) {
		if !slices.Equal(s.readsBeforeResults, s.readsAfterWindow) {
			t.Errorf("repair requests before the results reads: %v; after the window pass: %v; want the same",
				s.readsBeforeResults, s.readsAfterWindow)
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

	t.Run("the record holds ci/merge-group at M as an incomplete read to the end of the run", func(*testing.T) {
		s.requireHeldByGap("at the end", bootReadsMergeGroupedAtM)
	})

	t.Run("the activation rule marks nothing: every gap of H1, H2, H3 and M is its own, each logged with its reason", func(t *testing.T) {
		t.Logf("the lane's activation is stored at %s; the run's GitHub times count from %s", s.activatedAt.UTC().Format(time.RFC3339Nano), s.base.Format(time.RFC3339))
		for _, sha := range []string{bootReadsH1, bootReadsH2, bootReadsH3, bootReadsMergeGroupHead} {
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

func bootReadsOnlyTestSettings(t *testing.T, process *dispatchProcess, want map[string]string) {
	t.Helper()
	var unwanted []string
	for _, entry := range process.Cmd.Env {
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
}

const bootReadsMarkedReads = 5

const bootReadsGapReads = 5

func bootReadsRunTarget(id int64) string {
	return fmt.Sprintf("GET %s/check-runs/%d", bootReadsRepoPath, id)
}

func (s *bootReadsServer) owedReads(statuses int) map[string]int {
	want := map[string]int{bootReadsRunTarget(bootReadsRunR1): 1, bootReadsRunTarget(bootReadsRunR2): 2, bootReadsRunTarget(s.short.withheld): 1,
		"GET " + s.unplaced.listingPath(): 1}
	if statuses > 0 {
		want["POST /graphql"] = statuses
	}
	return want
}

func (s *bootReadsServer) requireRepairReads(t *testing.T, want map[string]int) {
	t.Helper()
	got := map[string]int{}
	for _, read := range s.repairReads() {
		got[read]++
	}
	if listing := "GET " + s.short.listingPath(); got[listing] == 1 && want[bootReadsRunTarget(s.short.withheld)] == 1 {
		delete(got, listing)
	}
	if !maps.Equal(got, want) {
		t.Fatalf("the repair's reads by path are %v, want %v", got, want)
	}
}

func (s *bootReadsServer) repairReads() []string {
	var reads []string
	for _, r := range s.github.counter.Requests() {
		if r.UserAgent == ciRepairUserAgent && !bootReadsCredentialRead(r) && r.Path != "/rate_limit" {
			reads = append(reads, bootReadsTarget(r))
		}
	}
	return reads
}

func (s *bootReadsServer) forbiddenNames() map[string]string {
	names := map[string]string{bootReadsH2: "H2"}
	names[strconv.FormatInt(bootReadsSuiteA, 10)] = "suite A"
	names[strconv.FormatInt(bootReadsWorkflowA, 10)] = "suite A's workflow run"
	for _, rerun := range []bootReadsRerun{s.short, s.partial, s.unplaced} {
		names[strconv.FormatInt(rerun.workflowRun, 10)] = "suite " + rerun.name + "'s workflow run"
		for _, ids := range rerun.ids {
			for _, id := range ids {
				if id != s.short.withheld {
					names[strconv.FormatInt(id, 10)] = "a run of suite " + rerun.name
				}
			}
		}
	}
	names[strconv.FormatInt(s.partial.suite, 10)] = "suite P, whole after its partial re-run"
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

type purgeBootReadsServer struct {
	*bootReadsServer
	copyFloor     uint64
	copyEpoch     int64
	declared      *nats.ConsumerInfo
	repairCopyEnd uint64
	requestFrom   int
}

func TestTheServerAtBootReadsNoCIOfTwoHeadsNoEventReached(t *testing.T) {
	bootReadsNeedsPostgres(t)
	t.Parallel()
	bootReadsGapStep(t, false, []string{productionGitHubLoopsFile})
}

func TestTheServerWithTheApprovalCheckAtBootReadsNoCIOfTwoHeadsNoEventReached(t *testing.T) {
	bootReadsNeedsPostgres(t)
	t.Parallel()
	bootReadsGapStep(t, true, []string{productionGitHubLoopsFile, approvalCheckFile})
}

func TestTheServerReadsNoCIOfRetainedRunsAMarkedStatusOrTheResultsReads(t *testing.T) {
	bootReadsNeedsPostgres(t)
	t.Parallel()
	bootReadsRetainedStep(t, false, []string{productionGitHubLoopsFile})
}

func TestTheServerWithTheApprovalCheckReadsNoCIOfRetainedRunsAMarkedStatusOrTheResultsReads(t *testing.T) {
	bootReadsNeedsPostgres(t)
	t.Parallel()
	bootReadsRetainedStep(t, true, []string{productionGitHubLoopsFile, approvalCheckFile})
}

func TestTheCIBackfillReadsOnlyTheCIThatNoEventReached(t *testing.T) {
	bootReadsNeedsPostgres(t)
	t.Parallel()
	bootReadsBackfillStep(t)
}

func purgeBootReadsTestSettings() map[string]string {
	settings := map[string]string{}
	settings["DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL"] = bootReadsDeliveryInterval.String()
	settings["DISPATCH_TEST_LEASE_INTERVAL"] = "1s"
	settings["DISPATCH_TEST_REDELIVERY_INTERVAL"] = "1s"
	settings["DISPATCH_TEST_RECONCILE_AT_START"] = "1"
	settings["DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START"] = "1"
	settings["DISPATCH_TEST_MERGE_BOT_FAST"] = "1"
	return settings
}

func bootReadsFirstBoot(t *testing.T, files []string) (*purgeBootReadsServer, *dispatchProcess) {
	s := newPurgeBootReadsServer(t, files)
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
	s.awaitLoops(first, true)
	resume := s.pauseDeliveryPasses()
	s.deliverConflictingR2()
	s.gap(first, resume)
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
	first.Terminate(t)
	first.WaitExit(t, "SIGTERM")
	s.reportBootRequests("retained")
}

func newPurgeBootReadsServer(t *testing.T, files []string) *purgeBootReadsServer {
	t.Helper()
	database := storetest.Open(t)
	s := &purgeBootReadsServer{bootReadsServer: &bootReadsServer{t: t, database: database, databaseURL: databaseURLOf(t, database), base: time.Now().UTC().Add(bootReadsBaseAhead).Truncate(time.Second)}}
	natsConfig := fmt.Sprintf("host: 127.0.0.1\njetstream { max_file_store: %d }\n", testnats.LargeFileStoreLimit)
	_, s.natsURL = testnats.StartConfig(t, natsConfig, []string{"-js"}, true)
	envoybustest.ProvisionURL(t, s.natsURL, 1)
	conn := testnats.Connect(t, s.natsURL)
	t.Cleanup(conn.Close)
	changes, err := topologyapply.Apply(testwait.Context(t), conn, bootReadsTopology())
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
	if s.declared, err = js.ConsumerInfo(cievidence.CopiesStream, envoybustest.DispatchCIDurable); err != nil {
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
	for name := range bootReadsTestSettings() {
		delete(s.env, name)
	}
	maps.Copy(s.env, purgeBootReadsTestSettings())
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

func (s *purgeBootReadsServer) start(label string) *dispatchProcess {
	s.t.Helper()
	process := startDispatchProcessWith(s.t, s.databaseURL, dispatchOptions{NATSURL: s.natsURL, SkipProvision: true, Env: s.env,
		Binary: s.binary, Without: append(hookSettingNames(), "DISPATCH_TEST_HOOKS")})
	if process.budget > 0 {
		s.t.Fatalf("this Postgres cannot serve production's pool sizes (the harness's budget is %d); run it on a full-size server", process.budget)
	}
	logOutputOnFailureEvent(s.t, "envoy-dispatch, "+label, process)
	process.waitHealthy(s.t)
	s.process = process
	return process
}

func (s *purgeBootReadsServer) gap(first *dispatchProcess, resumeDelivery func()) {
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
		t.Fatalf("the first boot counted %v gap messages before any gap", before)
	}
	first.Terminate(t)
	first.WaitExit(t, "SIGTERM")
	s.reportBootRequests("before-purge")
	resumeDelivery()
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
	s.lostRun, s.lostRunEpoch = receipt, epoch
	s.requireHeldByGap("after the purge", bootReadsGappedAtH1, bootReadsMergeGroupedAtM)
	s.github.answerStatus(bootReadsGappedAtH1, http.StatusOK,
		bootReadsStatusContextAnswer(bootReadsGapped, "failure", s.base.Add(time.Minute), bootReadsCreator("ci-bot[bot]", 4101)))
	second := s.start("the boot after the purge")
	recordedOutside := bootReadsGapLine.at("ERROR").with("reason", "recorded_outside_the_intake")
	testwait.Until(t, "the second boot's ERROR line of the row ci-purge wrote, as the alert's log filter matches it", func() (string, bool) {
		return rawLines(second.linesMatching(bootReadsGapLine)), second.loggedLine(recordedOutside)
	})
	t.Logf("the gap's ERROR line, %s: %s", recordedOutside, rawLines(second.linesMatching(bootReadsGapLine)))
	var after float64
	testwait.Until(t, "the second boot to count the row ci-purge wrote", func() (string, bool) {
		after, _ = bootReadsSample(bootReadsMetrics(t, second), bootReadsGapCounter)
		rows := s.gapRows()
		return fmt.Sprintf("%s %v (the first boot's %v), rows %+v", bootReadsGapCounter, after, before, rows), after > before && len(rows) > 0 && rows[0].counted
	})
	if rows := s.gapRows(); after != before+1 || len(rows) != 1 {
		t.Fatalf("once the second boot counted the row ci-purge wrote, %s is %v (the first boot's %v) and ci_event_gaps holds %+v, want the counter up by 1 and that row alone",
			bootReadsGapCounter, after, before, rows)
	}
	t.Logf("the gap's counter %s is up by 1 from %v and its row %+v is counted", bootReadsGapCounter, before, s.gapRows())
	s.awaitHead("R2 resolved by the exact read", func(head cievents.Head) (string, bool) {
		run, held := bootReadsRunIn(head, bootReadsRunR2)
		return fmt.Sprintf("held %t: %+v", held, run), held && !run.Unresolved && run.Status == "completed" && run.Conclusion == "success"
	})
	s.awaitHead("ci/gapped resolved by the targeted read", func(head cievents.Head) (string, bool) {
		for _, status := range head.Statuses {
			if status.Context == bootReadsGapped {
				whole := !slices.ContainsFunc(head.Missing, func(gap cievents.Gap) bool { return gap.Name == bootReadsGapped })
				return fmt.Sprintf("whole=%t, status=%+v", whole, status), whole && status.State == "failure" && status.CreatedAt.Equal(s.base.Add(time.Minute))
			}
		}
		return fmt.Sprintf("the record has gaps %+v", head.Missing), false
	})
	copies, err := s.lane.js.StreamInfo(cievidence.CopiesStream)
	if err != nil {
		t.Fatalf("read the copy stream once R2 is resolved: %v", err)
	}
	s.repairCopyEnd = copies.State.LastSeq
}

func (s *purgeBootReadsServer) deliverConflictingR2() {
	s.t.Helper()
	l, base, h := s.lane, s.base, bootReadsH1
	l.checkRun("completed", bootReadsRunObject(h, bootReadsRunR2, bootReadsSuiteU, bootReadsWorkflowU, bootReadsNameR2, base.Add(time.Minute), base.Add(3*time.Minute), "success"))
	l.checkRun("completed", bootReadsRunObject(h, bootReadsRunR2, bootReadsSuiteU, bootReadsWorkflowU, bootReadsNameR2, base.Add(time.Minute), base.Add(4*time.Minute), "failure"))
	l.workflowRun(bootReadsWorkflowRunObject(h, bootReadsWorkflowU, bootReadsSuiteU, 1, "success", base, base.Add(5*time.Minute)))
	l.awaitApplied(l.checkSuite(bootReadsSuiteObject(h, bootReadsPulls[0].number, bootReadsSuiteU, 1, "success", base, base.Add(5*time.Minute))))
	head := s.head(bootReadsH1)
	if !slices.Contains(bootReadsSuiteGaps(head, bootReadsSuiteU), cievents.Gap{SuiteID: bootReadsSuiteU, Name: bootReadsNameR2, Reason: cievents.GapUnresolved}) {
		s.t.Fatalf("R2's retained completions did not leave it unresolved: %+v", head.Missing)
	}
	if got := s.repairReads(); len(got) != 0 {
		s.t.Fatalf("retained R2 caused %v automatic CI reads before the purge; want none", got)
	}
}

func (s *purgeBootReadsServer) completeRetainedRuns() {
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
	if reads := s.repairReads(); len(reads) != 0 {
		t.Fatalf("retained runs owed no GitHub read before completing: %v", reads)
	}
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

func (s *purgeBootReadsServer) copiesFrom() {
	s.t.Helper()
	stream, err := s.lane.js.StreamInfo(cievidence.CopiesStream)
	if err != nil {
		s.t.Fatalf("read the copy stream before the fixture: %v", err)
	}
	s.copyFloor, s.copyEpoch = stream.State.LastSeq, envoybustest.StreamEpoch(stream.Created)
}

var purgeBootMarkedStates = [...]string{"failure", "success", "success", "success"}

func (s *purgeBootReadsServer) markedFlow() {
	t := s.t
	t.Helper()
	base := s.base.Add(10 * time.Minute)
	sender := bootReadsTrustedSender()
	status := func(id int64, state string, minute int) map[string]any {
		return bootReadsStatusBody(bootReadsH1, bootReadsMarked, state, id, base.Add(time.Duration(minute)*time.Minute), sender)
	}
	for round, state := range purgeBootMarkedStates {
		id, minute := 9101+2*int64(round), 2*round
		s.listener.postGitHubWebhook(t, contracts.GithubStatusKind, status(id, "success", minute))
		s.awaitMarked("the success before the marker", cievidence.Status{ID: id, State: "success", CreatedAt: base.Add(time.Duration(minute) * time.Minute)})
		read := s.statusReadAt(bootReadsMarkedAtH1)
		s.github.answerStatus(bootReadsMarkedAtH1, http.StatusOK, bootReadsStatusContextAnswer(bootReadsMarked, "", time.Time{}, nil))
		s.lane.awaitApplied(s.lane.marker(status(id+1, state, minute+1)))
		s.requireIncomplete("immediately after the marker")
		s.awaitStatusRead("the targeted read that names no ci/marked", bootReadsMarkedAtH1, read)
		s.requireIncomplete("after GitHub did not supply the marked status")
		if round == 0 || round == 3 {
			s.listener.postGitHubWebhook(t, contracts.GithubStatusKind, status(id+1, state, minute+1))
			s.awaitMarked("the signed status after the marker", cievidence.Status{ID: id + 1, State: cievidence.StatusState(state),
				CreatedAt: base.Add(time.Duration(minute+1) * time.Minute)})
		}
	}
}

func (s *purgeBootReadsServer) readResultsAndWindow() {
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
	testwait.Until(t, "a merge window reconcile pass begun after the results reads", func() (string, bool) {
		now := len(s.process.linesMatching(bootReadsWindowPassLine))
		return fmt.Sprintf("%d passes, %d after the results reads", now, now-passes), now >= passes+2
	})
	begunAfter := s.process.linesMatching(bootReadsWindowPassLine)[passes+1]
	if failed, _ := begunAfter.Field("failed"); failed != "0" {
		t.Fatalf("the merge window reconcile pass begun after the results reads logged %s, want failed=0", begunAfter.Raw)
	}
	s.readsAfterWindow = s.repairReads()
}

func (s *purgeBootReadsServer) assert(approvalCheck bool, held string, heads ...string) {
	t := s.t
	requests := s.github.counter.Requests()
	t.Logf("the fake's requests by kind and caller: %s", s.github.counter.Summary())

	t.Run("the server starts with exactly the six named test settings", func(t *testing.T) {
		bootReadsOnlyTestSettings(t, s.process, purgeBootReadsTestSettings())
	})

	readers := "only the named background readers send CI requests"
	if s.lostRun.ObjectID != 0 {
		readers = "only the lost R2, the owed status and the named background readers send CI requests"
	}
	t.Run(readers, func(t *testing.T) {
		counts := map[string]int{}
		var unnamed []string
		for _, r := range requests {
			switch {
			case r.Kind == githubtest.GraphQLCheckSuites:
				counts["the merge window's reads of Dispatch's own approval check"]++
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

	t.Run("only the receipt and exact owed statuses cause repair reads", func(t *testing.T) {
		wantTargets := map[string]int{"POST /graphql": len(purgeBootMarkedStates)}
		wantQueries := make([]bootReadsStatusQuery, len(purgeBootMarkedStates))
		for i := range wantQueries {
			wantQueries[i] = bootReadsStatusQuery{bootReadsMarkedAtH1, ciRepairUserAgent}
		}
		if s.lostRun.ObjectID != 0 {
			wantTargets = map[string]int{bootReadsRunTarget(bootReadsRunR2): 1, "POST /graphql": 1}
			wantQueries = []bootReadsStatusQuery{{bootReadsGappedAtH1, ciRepairUserAgent}}
		}
		got := map[string]int{}
		for _, target := range s.repairReads() {
			got[target]++
		}
		if !maps.Equal(got, wantTargets) {
			t.Errorf("automatic CI reads %v, want exactly %v", got, wantTargets)
		}
		if queries := s.github.statusContextQueries(); !slices.Equal(queries, wantQueries) {
			t.Errorf("the fake took GraphQL status-context reads %+v, want exactly %+v", queries, wantQueries)
		}
		calls := bootReadsInstallationCalls(gitHubSamples(t, bootReadsMetrics(t, s.process)), cievents.RepairCaller)
		want := 0
		for _, n := range wantTargets {
			want += n
		}
		if calls != float64(want) {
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

func (s *purgeBootReadsServer) assertGap() {
	t := s.t
	t.Run("the lane answer covers R2's receipt, and only it, and the record uses that answer", func(t *testing.T) {
		repairs := slices.DeleteFunc(s.lane.repairs(s.repairFloor), func(answer bootReadsRepair) bool {
			return answer.read.Kind != contracts.GithubCheckRun
		})
		if len(repairs) != 1 {
			t.Fatalf("the lane holds %d check-run repair answers after the purge, want exactly one for R2", len(repairs))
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

	t.Run("the merge-group status remains incomplete", func(t *testing.T) {
		s.requireHeldByGap("after the open head's targeted repair", bootReadsMergeGroupedAtM)
	})
}

func (s *purgeBootReadsServer) assertSignedCopies() {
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

func (s *purgeBootReadsServer) assertResultsReads() {
	s.t.Run("the results reads and the window pass cause zero additional CI repair sends", func(t *testing.T) {
		if !slices.Equal(s.readsAfterWindow, s.readsBeforeResults) {
			t.Errorf("repair requests before the results reads: %v; after the window pass: %v; want the same",
				s.readsBeforeResults, s.readsAfterWindow)
		}
		samples := gitHubSamples(t, bootReadsMetrics(t, s.process))
		if sends := counted(samples, "envoy_dispatch_github_requests_total", map[string]string{"caller": "results"}); sends != 0 {
			t.Errorf("the results routes sent %v GitHub requests, want zero", sends)
		}
	})
}

func (s *purgeBootReadsServer) restartRepaired() {
	t := s.t
	t.Helper()
	repairsBefore, rowsBefore := len(s.repairReads()), s.gapRows()
	s.process.Terminate(t)
	s.process.WaitExit(t, "SIGTERM")
	s.reportBootRequests("after-purge")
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
	t.Logf("the boot after the repair sent no repair read in %d delivery passes", len(third.linesMatching(bootReadsDeliveryPassLine)))
	third.Terminate(t)
	third.WaitExit(t, "SIGTERM")
	s.reportBootRequests("repaired")
}

func (s *purgeBootReadsServer) reportBootRequests(phase string) {
	s.t.Helper()
	requests := s.github.counter.Requests()
	counts := make(map[string]int)
	for _, request := range requests[s.requestFrom:] {
		counts[request.Method]++
		if request.UserAgent == ciRepairUserAgent {
			counts["ci_repair"]++
		}
	}
	total := len(requests) - s.requestFrom
	if total == 0 {
		s.t.Fatalf("no HTTP capture for the %s boot", phase)
	}
	s.requestFrom = len(requests)
	report, err := json.Marshal(counts)
	if err != nil {
		s.t.Fatal(err)
	}
	s.t.Logf("PURGE_BOOT_REQUESTS %s %d %s", phase, total, report)
}

func (s *purgeBootReadsServer) repairReads() []string {
	var reads []string
	for _, r := range s.github.counter.Requests() {
		if r.UserAgent == ciRepairUserAgent && !bootReadsCredentialRead(r) {
			reads = append(reads, bootReadsTarget(r))
		}
	}
	return reads
}

func (s *purgeBootReadsServer) forbiddenNames() map[string]string {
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
