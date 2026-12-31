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

	"github.com/jackc/pgx/v5"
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

const bootReadsWait = 90 * time.Second

const bootReadsBaseAhead = 20 * time.Minute

var bootReadsActivationReasons = []string{cievents.GapBeforeActivation, cievents.GapHeadBeforeActivation, cievents.GapLaneNotActive, cievents.GapLaneSuspended}

const bootReadsGapReadsLine = "dispatch ci repair: the reads after a gap "
const bootReadsGapCounter = "envoy_dispatch_ci_intake_gap_messages_total"
const bootReadsDeliveryInterval = 5 * time.Second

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
// the merge window takes no answer from them before; the one at a merge-group head stays unread. S is short of a run that has a job row, so that run's own read is due no later than S's
// listing: the listing is sent only where both fall due in one pass, and the test allows none or one.
// The server lists no commit's checks and reads nothing of a head whose record is whole.
func TestTheServerAtBootRepairsOnlyWhatItsRecordProvesMissing(t *testing.T) {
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
	s.gap(first)
	s.awaitLoops(s.process, false)
	s.deliverH1()
	s.repairOwedObjects()
	s.markedFlow()
	s.completeCIResultsRun()
	s.readResultsAndWindow()
	s.assert(approvalCheck)
	s.asksAboutAnOlderHead()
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
	s.github.suitesOf = s.suitesOf
	s.buildReruns()
	s.owe()
	s.seed()
	s.env = bootReadsSettings(t, s.github.counter.URL(), bootReadsWorker(t), files)
	s.binary = cmdtest.Build(t, "envoy-dispatch", serverTag)
	return s
}

func (s *bootReadsServer) suitesOf(sha string) []any {
	rows, err := s.database.Pool.Query(context.Background(), `select check_suite_id, coalesce(app_id, 0), upper(status), upper(coalesce(conclusion, '')), updated_at from ci_check_suites
		where head_sha = $1 and not stub`, sha)
	if err != nil {
		s.t.Errorf("read the suites of %s: %v", sha, err)
		return nil
	}
	suites, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (any, error) {
		var id, app int64
		var status, conclusion string
		var updated time.Time
		err := row.Scan(&id, &app, &status, &conclusion, &updated)
		return map[string]any{"databaseId": id, "status": status, "conclusion": conclusion, "updatedAt": bootReadsGitHubTime(updated), "app": map[string]any{"databaseId": app}}, err
	})
	if err != nil {
		s.t.Errorf("read the suites of %s: %v", sha, err)
	}
	return suites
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
		bootReadsAwait(s.t, loop.name+"'s line "+loop.line.String(), func() (string, bool) {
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
	s.lane.status(bootReadsStatusBody(bootReadsH3, bootReadsRequired, "success", bootReadsRequiredID, s.base, bootReadsTrustedSender()))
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
	s.readsAfterGap(older)
	recordedOutside := bootReadsGapLine.at("ERROR").with("reason", "recorded_outside_the_intake")
	bootReadsAwait(t, "the second boot's ERROR line of the row ci-purge wrote, as the alert's log filter matches it", func() (string, bool) {
		return rawLines(second.linesMatching(bootReadsGapLine)), second.loggedLine(recordedOutside)
	})
	t.Logf("the gap's ERROR line, %s: %s", recordedOutside, rawLines(second.linesMatching(bootReadsGapLine)))
	bootReadsAwait(t, bootReadsGapCounter+" up by 1 and the row counted", func() (string, bool) {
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

func (s *bootReadsServer) readsAfterGap(older uint64) {
	t := s.t
	t.Helper()
	creator := bootReadsCreator("ci-bot[bot]", 4101)
	s.lane.awaitApplied(older)
	gapped := s.awaitStatusRead("the server error for ci/gapped", bootReadsGappedAtH1, time.Time{})
	s.awaitStatusRead("the server error for ci/required", bootReadsRequiredAtH3, time.Time{})
	s.requireHeldByGap("after an older status and a server error for each", bootReadsGappedAtH1, bootReadsRequiredAtH3)
	s.requireWindowWaits("after a server error")
	row, confirmed := s.requiredConfirmed()
	t.Logf("control: before GitHub answered ci/required, %s", row)
	if confirmed {
		t.Fatal("control: the delivered status of ci/required alone counts as confirmed")
	}
	s.github.answerStatus(bootReadsRequiredAtH3, http.StatusOK, bootReadsStatusContextAnswer(bootReadsRequired, "success", s.base, creator))
	s.github.answerStatus(bootReadsGappedAtH1, http.StatusOK, bootReadsStatusContextAnswer(bootReadsGapped, "", time.Time{}, nil))
	s.awaitStatusRead("the answer that names no ci/gapped", bootReadsGappedAtH1, gapped)
	s.requireHeldByGap("after an answer that names no such context", bootReadsGappedAtH1)
	s.github.answerStatus(bootReadsGappedAtH1, http.StatusOK, bootReadsStatusContextAnswer(bootReadsGapped, "failure", s.base.Add(time.Minute), creator))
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
	bootReadsAwait(t, "the line that ends the reads after the gap", func() (string, bool) {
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
	bootReadsAwait(s.t, "the merge window to read H3's pull request as ready "+when, func() (string, bool) {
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
	s.awaitDeliveryPass()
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
	s.awaitDeliveryPass()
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
	bootReadsAwait(s.t, "a delivery reconcile pass after intake applied the fixture", func() (string, bool) {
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
	s.requireIncomplete("after a server error")
	s.github.answerStatus(bootReadsMarkedAtH1, http.StatusOK, bootReadsStatusContextAnswer(bootReadsMarked, "", time.Time{}, nil))
	s.awaitStatusRead("the answer that names no such context", bootReadsMarkedAtH1, read)
	s.requireIncomplete("after an answer that names no such context")
	s.github.answerStatus(bootReadsMarkedAtH1, http.StatusOK, bootReadsStatusContextAnswer(bootReadsMarked, "success", at(3), creator))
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

func (s *bootReadsServer) awaitStatusRead(what string, at bootReadsContext, before time.Time) time.Time {
	s.t.Helper()
	var read time.Time
	bootReadsAwait(s.t, what+" in the record", func() (string, bool) {
		read = s.statusReadAt(at)
		return fmt.Sprintf("%s last read at %s, before at %s", at.name, read, before), read.After(before)
	})
	return read
}

func (s *bootReadsServer) requiredConfirmed() (row string, confirmed bool) {
	s.t.Helper()
	var id int64
	var readStatus int
	var readAt time.Time
	var proved bool
	if err := s.database.Pool.QueryRow(context.Background(), `select status_id, read_status, read_at, ci_status_gap_proved_at(s, true) is not distinct from read_at
		from ci_commit_statuses s where head_sha = $1 and context = $2`, bootReadsH3, bootReadsRequired).Scan(&id, &readStatus, &readAt, &proved); err != nil {
		s.t.Fatalf("read the record's row of ci/required: %v", err)
	}
	answered := slices.ContainsFunc(s.lane.repairs(s.repairFloor), func(answer bootReadsRepair) bool {
		return answer.read.ObjectName == bootReadsRequired && answer.read.HeadSHA == bootReadsH3 &&
			answer.read.Status == http.StatusOK && answer.read.ReadAt.Truncate(time.Microsecond).Equal(readAt)
	})
	return fmt.Sprintf("ci/required holds status %d, last read at %s with status %d (by a repair's answer of status 200: %t; that read proves the row: %t)",
		id, readAt, readStatus, answered, proved), id == bootReadsRequiredID && readStatus == http.StatusOK && answered && proved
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
	s.awaitDeliveryPass()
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
	bootReadsAwaitFor(t, delivery.WindowReconcileInterval+bootReadsWait, "one more merge window reconcile pass", func() (string, bool) {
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
	bootReadsAwait(t, "the delivery reconcile to skip a pass as served", func() (string, bool) {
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

	t.Run("the server runs the six test settings, and no other", func(t *testing.T) {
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

	t.Run("only the repair and the named background readers send CI requests", func(t *testing.T) {
		counts := map[string]int{}
		var unnamed []string
		for _, r := range requests {
			switch {
			case bootReadsQuestion(r):
				counts["the repair's questions about silent commits under ci_repair_question"]++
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
			if r.UserAgent == ciRepairUserAgent && !bootReadsCredentialRead(r) && !bootReadsQuestion(r) && r.Path != "/rate_limit" {
				want++
			}
		}
		calls := bootReadsInstallationCalls(gitHubSamples(t, bootReadsMetrics(t, s.process)), cievents.RepairCaller)
		t.Logf("the second boot's envoy_dispatch_github_requests_total{caller=%q} with an installation's token: %v", cievents.RepairCaller, calls)
		if calls != float64(want) {
			t.Errorf("the server counts %v calls under %s, want the %d that the fake took from the repair", calls, cievents.RepairCaller, want)
		}
		for _, sha := range []string{bootReadsH1, bootReadsH2, bootReadsH3, bootReadsMergeGroupHead} {
			for _, gap := range s.head(sha).Missing {
				if gap.Reason != cievents.GapStatusBeforeLaneGap {
					t.Errorf("%s still lacks %+v, which an answer about its suites can end, so the server owes a question about it", sha, gap)
				}
			}
		}
		sent := 0
		for _, r := range s.github.counter.Requests()[s.secondBootFrom:] {
			if bootReadsQuestion(r) {
				sent++
			}
		}
		if calls := bootReadsInstallationCalls(gitHubSamples(t, bootReadsMetrics(t, s.process)), cievents.QuestionCaller); sent != 0 || calls != 0 {
			t.Errorf("the fake took %d questions about suites and the server counts %v, want none where no commit lacks a fact of a suite", sent, calls)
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

	t.Run("R1, S's missing run, ci/marked and ci/gapped carry the repair's answers", func(t *testing.T) {
		rows := bootReadsRows(t, s.database.Pool, bootReadsH1)
		answers := map[string]bootReadsRepair{}
		for _, answer := range s.lane.repairs(s.repairFloor) {
			answers[answer.id] = answer
		}
		for _, key := range []string{fmt.Sprintf("check_run %d", bootReadsRunR1), fmt.Sprintf("check_run %d", s.short.withheld), "status " + bootReadsMarked,
			"status " + bootReadsGapped} {
			answer, repaired := answers[rows[key].delivery]
			if !repaired || answer.read.Status != http.StatusOK || answer.read.HeadSHA != bootReadsH1 {
				t.Errorf("%s carries %+v, want a repair's answer of status 200 at %s", key, rows[key], bootReadsH1)
			}
		}
	})

	t.Run("ci/required keeps the delivered status, which the repair's answer confirms", func(t *testing.T) {
		if row, confirmed := s.requiredConfirmed(); !confirmed {
			t.Errorf("%s; want the delivered status %d, confirmed by a repair's answer of status 200", row, bootReadsRequiredID)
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
			if n := bootReadsSuiteReads(requests); n < 1 || n != lists || suites != lists {
				t.Errorf("the fake took %d GraphQL reads of check suites, %d queries asking checkSuites, want at least one and exactly the %d open-list queries holding approvalCheck:",
					n, suites, lists)
			}
		})
		return
	}
	t.Run("production's merge window reads no approval check", func(t *testing.T) {
		if n := bootReadsSuiteReads(requests); n != 0 {
			t.Errorf("the fake took %d GraphQL reads of check suites with no approval check set", n)
		}
	})
}

func (s *bootReadsServer) asksAboutAnOlderHead() {
	s.t.Run("the server asks about an open head whose suite is older than the gap", func(t *testing.T) {
		if _, err := s.database.Pool.Exec(t.Context(), `insert into ci_check_suites (check_suite_id, repository_id, repo, head_sha, app_id, app_slug,
				status, conclusion, latest_check_runs_count, lists_pull_request, updated_at, completed_attempt, created_at, first_stored_at, last_message_at,
				stream_seq, stream_epoch, delivery)
			values (99102, $1, $2, $3, 9999, 'other-ci', 'completed', 'success', 0, true, now() - interval '50 minutes', 1, now() - interval '1 hour', now(), now(),
				1, $4, 'older-suite')`, bootReadsRepoID, bootReadsRepo, bootReadsH2, s.lostRunEpoch); err != nil {
			t.Fatal(err)
		}
		testwait.Until(t, "the server's count of its questions to equal the fake's, with one question or more", func() (string, bool) {
			sent := 0
			for _, r := range s.github.counter.Requests()[s.secondBootFrom:] {
				if bootReadsQuestion(r) {
					sent++
				}
			}
			calls := bootReadsInstallationCalls(gitHubSamples(t, bootReadsMetrics(t, s.process)), cievents.QuestionCaller)
			return fmt.Sprintf("the server counts %v and the fake took %d", calls, sent), sent > 0 && calls == float64(sent)
		})
	})
}

func bootReadsSuiteReads(requests []githubtest.Request) (reads int) {
	for _, r := range requests {
		if r.Kind == githubtest.GraphQLCheckSuites && !bootReadsQuestion(r) {
			reads++
		}
	}
	return reads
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
		if r.UserAgent == ciRepairUserAgent && !bootReadsCredentialRead(r) && !bootReadsQuestion(r) && r.Path != "/rate_limit" {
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
	bootReadsAwait(s.t, what, func() (string, bool) { return read(s.head(bootReadsH1)) })
	s.t.Logf("the record holds %s", what)
}
