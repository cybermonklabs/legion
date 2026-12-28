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

const waitGroupGo = "sync.(*WaitGroup).Go"

// serverCode starts the name of each function of this package: a test binary gives it the import path, a server "main".
var serverCode = strings.TrimSuffix(runtime.FuncForPC(reflect.ValueOf(main).Pointer()).Name(), "main")

// socketHandlers are the functions that serve the sockets. A statement of a socket is sent below its handler or by a goroutine
// that the handler started, and the job of both is the HTTP server's.
var socketHandlers = map[string]string{
	"the live socket":     "/api.(*server).serveLiveSocket(",
	"the document socket": "/docs.(*Service).ServeHTTP(",
}

// silentJobs are the jobs that send no statement in this test, each with the reason.
var silentJobs = map[string]string{}

func init() {
	if path := os.Getenv(jobReportEnv); path != "" {
		jobs := &jobTracer{ran: map[string]string{}}
		store.TraceStatementsForTest(jobs)
		go jobs.report(path)
	}
}

// jobReport is what a server says of its own jobs. A job is the function that a goroutine starts with, and its value is the
// function that started it.
type jobReport struct {
	Ran     map[string]string `json:"ran"`
	Running map[string]string `json:"running"`
}

// jobTracer notes the job of each statement that succeeds, by the stack that it is sent from.
type jobTracer struct {
	mu  sync.Mutex
	ran map[string]string
}

type jobKey struct{}

type sendingJob struct {
	name, startedBy string
	sockets         []string
}

func (t *jobTracer) started(ctx context.Context) context.Context {
	stack := make([]byte, 64<<10)
	text := string(stack[:runtime.Stack(stack, false)])
	var job sendingJob
	job.name, job.startedBy = jobOfStack(text)
	for socket, handler := range socketHandlers {
		if strings.Contains(text, handler) {
			job.sockets = append(job.sockets, socket)
		}
	}
	return context.WithValue(ctx, jobKey{}, job)
}

func (t *jobTracer) ended(ctx context.Context, err error) {
	job, sent := ctx.Value(jobKey{}).(sendingJob)
	if err != nil || !sent {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.ran[job.name] = job.startedBy
	for _, socket := range job.sockets {
		t.ran[socket] = socketHandlers[socket]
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
	for {
		stacks := make([]byte, 16<<20)
		stacks = stacks[:runtime.Stack(stacks, true)]
		for stack := range strings.SplitSeq(string(stacks), "\n\n") {
			if name, startedBy := jobOfStack(stack); strings.HasPrefix(startedBy, serverCode) {
				report.Running[name] = startedBy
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
		time.Sleep(250 * time.Millisecond)
	}
}

// jobOfStack names the goroutine that a stack belongs to and the function that started it. With tracebackancestors the stack goes
// on with the goroutines above it, and the job is the nearest one that the server's own code started.
func jobOfStack(stack string) (name, startedBy string) {
	for index, goroutine := range strings.Split(stack, "\n[originating from goroutine ") {
		frames, created, _ := strings.Cut(goroutine, "\ncreated by ")
		by, _, _ := strings.Cut(created, "\n")
		by, _, _ = strings.Cut(by, " in goroutine ")
		first := ""
		for _, line := range slices.Backward(strings.Split(frames, "\n")) {
			at := strings.LastIndexByte(line, '(')
			if at > 0 && !strings.HasPrefix(line, "\t") && !strings.HasPrefix(line, "goroutine ") && !strings.HasPrefix(line, waitGroupGo) {
				first = line[:at]
				break
			}
		}
		if by == waitGroupGo && strings.HasPrefix(first, serverCode) {
			by, _, _ = strings.Cut(first, ".func")
		}
		if index == 0 || strings.HasPrefix(by, serverCode) {
			name, startedBy = first[strings.LastIndexByte(first, '/')+1:], by
		}
		if strings.HasPrefix(by, serverCode) {
			break
		}
	}
	return name, startedBy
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
			conns.Go(func() { relayJudged(client, target.Host, sent, done) })
		}
	})
	return through.String()
}

func relayJudged(client net.Conn, upstream string, sent *storetest.ServerStatements, done <-chan struct{}) {
	defer client.Close()
	server, err := net.Dial("tcp", upstream)
	if err != nil {
		return
	}
	judged := sent.Reading(server)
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
	env := githubAppEnv(t, github.server.URL)
	maps.Copy(env, cancelEnvironment(env["DISPATCH_APP_PEM_B64"], map[string]string{"DISPATCH_MERGE_GROUP_CANCELS": "acme/widgets/ci.yaml"}))
	maps.Copy(env, map[string]string{
		"DATABASE_URL":                               judgedRelay(t, direct, &sent),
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
	var jobs jobReport
	read := func() bool {
		encoded, err := os.ReadFile(report)
		return err == nil && json.Unmarshal(encoded, &jobs) == nil
	}
	started := time.Now()
	known := map[string]bool{}
	for time.Since(started) < 100*time.Second {
		if read() {
			for name, by := range jobs.Ran {
				if !known[name] {
					known[name] = true
					t.Logf("JOB %5.1fs %s <- %s", time.Since(started).Seconds(), name, by)
				}
			}
		}
		time.Sleep(time.Second)
	}
	testwait.Eventually(t, "the last report", read)
	for _, socket := range slices.Sorted(maps.Keys(socketHandlers)) {
		if _, sent := jobs.Ran[socket]; !sent {
			t.Errorf("%s sent no statement that succeeded, so nobody has judged what it sends", socket)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(jobs.Running)) {
		if _, sent := jobs.Ran[name]; !sent && silentJobs[name] == "" {
			t.Errorf("%s, which %s starts, sent no statement that succeeded, so nobody has judged what it sends", name, jobs.Running[name])
		}
	}
	for _, name := range slices.Sorted(maps.Keys(silentJobs)) {
		if _, sent := jobs.Ran[name]; sent {
			t.Errorf("%s sends a statement: remove it from silentJobs (%s)", name, silentJobs[name])
		}
	}
	for line := range strings.Lines(process.Output.String()) {
		if strings.Contains(line, "leased pass ran") || strings.Contains(line, "level=ERROR") || strings.Contains(line, " off") {
			t.Logf("LINE %.300s", strings.TrimSpace(line))
		}
	}
	sent.Require(t, "the server", 1)
}
