//go:build multiprocess

package main

import (
	"context"
	"encoding/json"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

const jobReportEnv = "DISPATCH_TEST_JOB_REPORT"

const (
	waitGroupGo = "sync.(*WaitGroup).Go"
	ancestor    = "\n[originating from goroutine "
	jobStarter  = "(*jobRunner)."
)

var closure = regexp.MustCompile(`\.func\d+(\.\d+)*$`)

// serverCode starts the name of each function of this package: a test binary gives it the import path, a server "main".
var serverCode = strings.TrimSuffix(runtime.FuncForPC(reflect.ValueOf(main).Pointer()).Name(), "main")

// socketHandlers are the functions that serve the sockets. A statement of a socket is sent below its handler or by a goroutine
// that the handler started, and the job of both is the HTTP server's.
var socketHandlers = map[string]string{
	"the live socket":     "/api.(*server).serveLiveSocket(",
	"the document socket": "/docs.(*Service).ServeHTTP(",
}

const (
	noDatabase = "it holds no connection to the database"
	// reportingJob writes the report and sends nothing, so it has to be the one job that is found silent.
	reportingJob = "dispatch.(*jobTracer).report <- init.0"
	// lateJob first acts a minute after the start: TestPruneRemovesRowsOlderThanTenMinutesAndKeepsNewerOnes judges what it sends.
	lateJob = "processes.RunPrune <- (*startupState).serve"
)

// silentJobs are the jobs that send no statement here, each with the reason. One that holds a connection names the test that
// judges what it sends.
var silentJobs = map[string]string{
	"accesslog.(*Shares).Run <- (*startupState).prepareServer":               noDatabase,
	"cistore.(*RecordRevisions).Run <- startCIRecordRevisions":               noDatabase,
	"dispatch.(*streamPresence).follow <- (*startupState).connectMessageBus": noDatabase,
	"githubrate.(*ReceiptStream).Run <- (*startupState).configureRuntime":    noDatabase,
	"githubrateevents.(*Pass).RunEvery <- (*startupState).startGitHubLoops":  noDatabase,
	"api.(*server).runGitHubSnippetEvictions <- (*startupState).startLateBackgroundLoops": "it reads only while it keeps a snippet: " +
		"the tests on newSnippetAuthorityRig",
	"duty.RunWoken <- (*startupState).runLegacyCIPolling": "it reads only for a request of the listener: " +
		"TestARefusedCreationWebhookIsFoundByTheVerifyReadAndTheHeadStaysOpen",
	"duty.RunWoken <- (*startupState).startGitHubLoops": "it writes only for a pull request with a subscriber: " +
		"TestEveryGitHubCallerCountsUnderItsOwnKind",
}

func init() {
	if path := os.Getenv(jobReportEnv); path != "" {
		jobs := &jobTracer{ran: map[string]bool{}}
		store.TraceStatementsForTest(jobs)
		go jobs.report(path)
	}
}

// jobReport is what a server says of its own jobs. A job is a goroutine that the code of this package starts, and the place that
// starts it tells it apart.
type jobReport struct {
	// Ran has the place of each job, and the name of each socket, of which a statement succeeded.
	Ran map[string]bool `json:"ran"`
	// Running has the function of each job by its place.
	Running map[string]string `json:"running"`
}

// jobTracer notes the job of each statement that succeeds, by the stack that it is sent from.
type jobTracer struct {
	mu  sync.Mutex
	ran map[string]bool
}

type jobKey struct{}

func (t *jobTracer) started(ctx context.Context) context.Context {
	stack := make([]byte, 64<<10)
	text := string(stack[:runtime.Stack(stack, false)])
	senders := []string{placeOfJob(text)}
	for socket, handler := range socketHandlers {
		if strings.Contains(text, handler) {
			senders = append(senders, socket)
		}
	}
	return context.WithValue(ctx, jobKey{}, senders)
}

func (t *jobTracer) ended(ctx context.Context, err error) {
	senders, _ := ctx.Value(jobKey{}).([]string)
	if err != nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, sender := range senders {
		t.ran[sender] = true
	}
}

func (t *jobTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return t.started(ctx)
}

func (t *jobTracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	t.ended(ctx, data.Err)
}

func (t *jobTracer) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return t.started(ctx)
}

func (t *jobTracer) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (t *jobTracer) TraceBatchEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchEndData) {
	t.ended(ctx, data.Err)
}

func (t *jobTracer) report(path string) {
	report := jobReport{Running: map[string]string{}}
	for ticker := time.NewTicker(250 * time.Millisecond); ; <-ticker.C {
		stacks := make([]byte, 16<<20)
		stacks = stacks[:runtime.Stack(stacks, true)]
		for stack := range strings.SplitSeq(string(stacks), "\n\n") {
			own, _, _ := strings.Cut(stack, ancestor)
			if place, starter := startOf(own); starter != "" {
				report.Running[place] = nameOfJob(own) + " <- " + starter
			}
		}
		t.mu.Lock()
		report.Ran = maps.Clone(t.ran)
		t.mu.Unlock()
		encoded, err := json.Marshal(report)
		if err == nil {
			err = os.WriteFile(path+".next", encoded, 0o600)
		}
		if err == nil {
			err = os.Rename(path+".next", path)
		}
		if err != nil {
			panic("report the jobs: " + err.Error())
		}
	}
}

// placeOfJob is the place of the job that a stack belongs to: with tracebackancestors a stack goes on with the goroutines above
// it, and the job is the nearest one that this package starts.
func placeOfJob(stack string) string {
	for goroutine := range strings.SplitSeq(stack, ancestor) {
		if place, starter := startOf(goroutine); starter != "" {
			return place
		}
	}
	return ""
}

// startOf reads where the code of this package starts a goroutine, and in which function. Of one that a WaitGroup starts a stack
// tells no such line, and a jobRunner starts every job at the same one, so the place is the function that either is given.
func startOf(goroutine string) (place, starter string) {
	frames, created, _ := strings.Cut(goroutine, "\ncreated by ")
	starter, line, _ := strings.Cut(created, "\n")
	starter, _, _ = strings.Cut(starter, " in goroutine ")
	place, _, _ = strings.Cut(strings.TrimSpace(line), " ")
	if starter == waitGroupGo || starter == serverCode+jobStarter+"startJob" {
		functions := slices.DeleteFunc(functionsOf(frames), func(function string) bool { return strings.Contains(function, jobStarter) })
		if len(functions) == 0 {
			return "", ""
		}
		place = functions[len(functions)-1]
		starter, _, _ = strings.Cut(place, ".func")
	}
	starter, ours := strings.CutPrefix(starter, serverCode)
	if !ours {
		return "", ""
	}
	return filepath.Base(place), starter
}

// nameOfJob is the first function with a name of its own that a goroutine runs. Only the goroutine's own stack tells it: as
// another's ancestor it is named by whatever the compiler put behind the call that it waits in.
func nameOfJob(own string) string {
	frames, _, _ := strings.Cut(own, "\ncreated by ")
	functions := functionsOf(frames)
	name := functions[len(functions)-1]
	for _, function := range slices.Backward(functions) {
		if !closure.MatchString(function) {
			name = function
			break
		}
	}
	return name[strings.LastIndexByte(name, '/')+1:]
}

// functionsOf lists the functions of a goroutine, the innermost first. It is never empty.
func functionsOf(frames string) []string {
	functions := []string{""}
	for line := range strings.SplitSeq(frames, "\n") {
		at := strings.LastIndexByte(line, '(')
		if at > 0 && !strings.HasPrefix(line, "\t") && !strings.HasPrefix(line, "goroutine ") && !strings.HasPrefix(line, waitGroupGo) {
			functions = append(functions, line[:at])
		}
	}
	return functions
}

func judgedRelay(t *testing.T, databaseURL string, sent *storetest.ServerStatements) string {
	t.Helper()
	target, err := url.Parse(databaseURL)
	if err != nil {
		t.Fatal("the database URL does not parse")
	}
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen for the judged relay: %v", err)
	}
	reading := sent.ReadLogin(target.User.Username())
	through := *target
	through.Host = listener.Addr().String()
	var conns sync.WaitGroup
	done := make(chan struct{})
	t.Cleanup(func() { close(done); _ = listener.Close(); conns.Wait() })
	conns.Go(func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			conns.Go(func() { relayJudged(client, target.Host, reading, done) })
		}
	})
	return through.String()
}

func relayJudged(client net.Conn, upstream string, reading func(net.Conn) net.Conn, done <-chan struct{}) {
	defer client.Close()
	server, err := net.Dial("tcp", upstream)
	if err != nil {
		return
	}
	judged := reading(server)
	defer judged.Close()
	copied := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(judged, client); copied <- struct{}{} }()
	go func() { _, _ = io.Copy(client, judged); copied <- struct{}{} }()
	select {
	case <-copied:
	case <-done:
	}
}

func TestEveryJobAndSocketOfAServerSendsOnlyItsOwnStatements(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	direct := databaseURLOf(t, database)
	var sent storetest.ServerStatements
	_, nats := multiprocessNATS(t)
	report := filepath.Join(t.TempDir(), "jobs.json")
	github := startGitHubFake(t)
	github.Release()
	eventStore := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	t.Cleanup(eventStore.Close)
	relay := judgedRelay(t, direct, &sent)
	env := githubAppEnv(t, github.server.URL)
	maps.Copy(env, cancelEnvironment(env["DISPATCH_APP_PEM_B64"], map[string]string{"DISPATCH_MERGE_GROUP_CANCELS": "acme/widgets/ci.yaml"}))
	maps.Copy(env, map[string]string{
		"DATABASE_URL":                               relay,
		memoryTestServeEnv:                           "1",
		jobReportEnv:                                 report,
		"GODEBUG":                                    "tracebackancestors=8",
		"DISPATCH_PUSH_VAPID_KEY":                    "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAE",
		"DISPATCH_MERGE_WINDOW_REPOS":                "acme/widgets",
		"DISPATCH_MERGE_WINDOW_QUEUE_CAPS":           "acme/widgets=3",
		"DISPATCH_MERGE_WINDOW_WORKER_URL":           "http://127.0.0.1:1",
		"DISPATCH_MERGE_BOT_MODES":                   "acme/widgets=print",
		"DISPATCH_MERGE_BOT_GROUP_SIZES":             "acme/widgets=4",
		"DISPATCH_CLICKHOUSE_URL":                    eventStore.URL,
		"DISPATCH_CLICKHOUSE_SCHEMA_USER":            "legion_schema",
		"DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START": "1",
		"DISPATCH_TEST_MERGE_BOT_FAST":               "1",
		"DISPATCH_TEST_SEARCH_INDEX_BACKGROUND":      "1",
		"DISPATCH_TEST_RECONCILE_AT_START":           "1",
		"DISPATCH_TEST_CI_RECONCILE_AT_START":        "1",
		"DISPATCH_TEST_REDELIVERY_INTERVAL":          "1s",
		"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL":  "1s",
		"DISPATCH_TEST_CI_RECONCILE_INTERVAL":        "1s",
		"DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL":   "1s",
		"DISPATCH_TEST_HNSW_FREEZE_INTERVAL":         "1s",
		"DISPATCH_TEST_DECISIONS_STEP_INTERVAL":      "1s",
		"DISPATCH_TEST_SETTLEMENT_RESUME_PERIOD":     "1s",
		"DISPATCH_TEST_PROCESS_HEARTBEAT":            "1s",
		"DISPATCH_TEST_EDIT_NOTICE_QUIET":            "1s",
	})
	server := dispatchCopy(t)
	// Without memoryTestServeEnv, which the probe of a binary's settings does not give it, this binary runs its tests.
	budgetReaders.Store(server, true)
	process := startDispatchProcessWith(t, direct, dispatchOptions{
		NATSURL: nats, SkipProvision: true, SigningKey: multiprocessSigningKey, Binary: server, Env: env,
	})
	process.waitHealthy(t)
	_, document := process.createIssue(t)
	openLiveOn(t, process, asUser("alice"))
	dialTabSocket(t, process, document, "alice")
	unused := maps.Clone(silentJobs)
	testwait.Until(t, "a statement that succeeds of each socket and of each job outside silentJobs", func() ([]string, bool) {
		var jobs jobReport
		encoded, err := os.ReadFile(report)
		if err != nil || json.Unmarshal(encoded, &jobs) != nil {
			return []string{"the first report"}, false
		}
		var owed []string
		for place, name := range jobs.Running {
			switch reason := silentJobs[name]; {
			case reason != "" && jobs.Ran[place]:
				t.Errorf("%s sends a statement: remove it from silentJobs (%s)", name, reason)
			case reason != "":
				delete(unused, name)
			case !jobs.Ran[place] && name != lateJob:
				owed = append(owed, name+" at "+place)
			}
		}
		for socket := range socketHandlers {
			if !jobs.Ran[socket] {
				owed = append(owed, socket)
			}
		}
		slices.Sort(owed)
		return owed, len(owed) == 1 && strings.HasPrefix(owed[0], reportingJob)
	})
	if len(unused) != 0 {
		t.Errorf("the server runs no job of these names, so silentJobs excuses nothing by them: %q", slices.Sorted(maps.Keys(unused)))
	}
	sent.Require(t, "the server", 1)

	const ownWay = "set role none"
	conn, err := pgx.Connect(t.Context(), relay)
	if err != nil {
		t.Fatalf("connect as the server does: %v", err)
	}
	defer conn.Close(t.Context())
	if _, err := conn.Exec(t.Context(), ownWay); err != nil {
		t.Fatalf("send a statement that the check refuses: %v", err)
	}
	if faults := sent.Faults(); !slices.ContainsFunc(faults, func(fault string) bool { return strings.Contains(fault, ownWay) }) {
		t.Errorf("the check reports %q after %q went the server's way, want that statement", faults, ownWay)
	}
}
