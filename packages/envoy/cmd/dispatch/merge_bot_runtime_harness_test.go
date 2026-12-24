package main

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/hosttool"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cipherclient/accountsessiontest"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testcheckout"
	"github.com/sjawhar/envoy/testnatsstream"
)

const runtimeBuildsEnv = "DISPATCH_MERGE_BOT_RUNTIME_BUILDS"

var mergeBotRuntimeControl = flag.String("control", os.Getenv("LEGION_MERGE_BOT_RUNTIME_CONTROL"), "plant one merge-bot runtime fault (see assertions.json)")

const runtimeOwner = "cybermonklabs"
const runtimeName = "legion"
const runtimeRepo = runtimeOwner + "/" + runtimeName
const runtimeRepoPath = "/repos/" + runtimeRepo
const runtimeInputKey = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
const runtimeResultSession = "merge-bot-runtime"

const runtimeActionsApp = 15368

type runtimeHTTP struct {
	At                        time.Time `json:"at"`
	Method, URL, Bearer, Body string
	Profile                   string `json:"profile,omitempty"`
	Status                    int
	Answer                    string
	AnswerBytes               []byte `json:"answer_bytes,omitempty"`
}
type runtimeRecorder struct {
	mu       sync.Mutex
	requests []runtimeHTTP
}

func (r *runtimeRecorder) add(item runtimeHTTP) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.requests = append(r.requests, item)
}
func (r *runtimeRecorder) all() []runtimeHTTP {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.requests)
}

type runtimePull struct {
	Number        int
	Head, BaseRef string
	Files         []string
	Merged        bool
	MergeCommit   string
	MergedAt      time.Time
}

func runtimePullFile(number int) string {
	if number <= 3 {
		return []string{"pkg/one.go", "pkg/two.go", "pkg/three.go"}[number-1]
	}
	return fmt.Sprintf("pkg/p%d.go", number)
}

type runtimeStackMerge struct {
	ID              string
	Top             int
	Head            string
	Layers          []int
	Reads           int
	Status, Message string
}

type runtimeRun struct {
	ID                                            int64
	SHA, Branch, Event, Title, Status, Conclusion string
	Attempt                                       int
	Push                                          int
}
type runtimeCheck struct {
	ID         int64         `json:"id"`
	Name       string        `json:"name"`
	Head       string        `json:"head_sha"`
	ExternalID string        `json:"external_id"`
	Status     string        `json:"status"`
	Conclusion string        `json:"conclusion,omitempty"`
	Output     any           `json:"output,omitempty"`
	Suite      *runtimeSuite `json:"check_suite,omitempty"`
	App        struct {
		ID int64 `json:"id"`
	} `json:"app"`
}

type runtimeSuite struct {
	ID int64 `json:"id"`
}

type runtimeCIRun struct {
	Name, Conclusion     string
	App                  int64
	NoWorkflowRun, Rerun bool
}

type runtimeScenario struct {
	Name                      string
	Failure                   string
	OneCIJob                  bool
	BazelOOM                  string
	Cancel, FailFast, Scratch bool
	ReRun                     bool
	Members                   int
	Stacked                   bool
	Gates                     map[int]bool
	LegionBranches            map[int]bool
	Pulls                     int
	SameFile                  map[int]int
	Issues                    map[int]int
	Verifications             map[int]string
	BeforePublish             func(*mergeBotRuntime)
	CreateStaged              bool
	EventCI                   bool
	CIRuns                    map[int][]runtimeCIRun
	NoRecordRow               []int
	Refuse                    map[int]string
	StackFailure              string
}
type mergeBotRuntime struct {
	t                                                                *testing.T
	trace, base, work, bare, workerURL, githubURL, nats, pem, binary string
	day                                                              time.Time
	origin                                                           *mergewindowtest.Origin
	database                                                         *store.Store
	process                                                          *dispatchProcess
	worker                                                           *cmdtest.Process
	broker                                                           *accountsessiontest.Rig
	publisher                                                        *bus.Client
	processes                                                        []*dispatchProcess
	pulls                                                            []runtimePull
	jobNames                                                         []string
	visible                                                          int
	mode                                                             string
	scenario                                                         runtimeScenario
	recorder, workerRecorder                                         runtimeRecorder
	mu                                                               sync.Mutex
	runs                                                             map[int64]runtimeRun
	checks                                                           []runtimeCheck
	stackMerges                                                      []runtimeStackMerge
	nextCheck                                                        int64
	pushRuns                                                         int
	pushed                                                           map[string]string
	sequence                                                         int
	lastPublished                                                    uint64
	ready                                                            chan struct{}
	commands                                                         []map[string]any
	assertions                                                       []runtimeAssertion
	startedAt                                                        time.Time
	heldStagingClaim                                                 time.Time
	root                                                             string
}
type runtimeAssertion struct {
	Name     string   `json:"name"`
	Check    string   `json:"check"`
	Controls []string `json:"controls"`
	Passed   bool     `json:"passed"`
	Observed string   `json:"observed"`
}

func (h *mergeBotRuntime) writerApp() (int64, string) {
	switch h.mode {
	case mergebot.ModeStage, mergebot.ModeLand, mergebot.ModeDrain:
		return brokertokens.WriterAppID, brokertokens.WriterAppSlug
	}
	return 1, "runtime"
}

func runtimeSource(t *testing.T) string {
	t.Helper()
	dir, err := testcheckout.Find()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Clean(filepath.Join(dir, "../../../.."))
}

func runtimeFixture(t *testing.T, path string) string {
	t.Helper()
	if os.Getenv("TEST_SRCDIR") != "" {
		return testcheckout.Runfile(path)
	}
	return filepath.Join(runtimeSource(t), path)
}

func runtimeDeclaredBinary(t *testing.T, variable, name string) (string, bool) {
	t.Helper()
	value, configured := os.LookupEnv(variable)
	if !configured {
		return "", false
	}
	root := os.Getenv("TEST_SRCDIR")
	if root == "" || !filepath.IsLocal(filepath.FromSlash(value)) {
		t.Fatalf("%s=%q must name a runfile under TEST_SRCDIR (%q)", variable, value, root)
	}
	path := filepath.Join(root, filepath.FromSlash(value), name)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("read declared runtime binary %s: %v", path, err)
	}
	if !info.Mode().IsRegular() || info.Mode()&0111 == 0 {
		t.Fatalf("declared runtime binary %s is not executable", path)
	}
	return path, true
}

func runtimeJSON(t *testing.T, value any) []byte {
	t.Helper()
	b, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return append(b, '\n')
}
func runtimeWrite(t *testing.T, name string, b []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, b, 0600); err != nil {
		t.Fatal(err)
	}
}

type runtimeZipEntry struct {
	name string
	data []byte
}

func runtimeZip(name string, data []byte) []byte {
	return runtimeZipEntries(runtimeZipEntry{name, data})
}

func runtimeZipEntries(entries ...runtimeZipEntry) []byte {
	var buffer bytes.Buffer
	z := zip.NewWriter(&buffer)
	for _, entry := range entries {
		f, err := z.Create(entry.name)
		if err != nil {
			panic(err)
		}
		if _, err := f.Write(entry.data); err != nil {
			panic(err)
		}
	}
	if err := z.Close(); err != nil {
		panic(err)
	}
	return buffer.Bytes()
}

func startMergeBotRuntime(t *testing.T, mode string, scenario runtimeScenario) *mergeBotRuntime {
	t.Helper()
	h := &mergeBotRuntime{t: t, root: runtimeSource(t), mode: mode, scenario: scenario, runs: map[int64]runtimeRun{}, pushed: map[string]string{}, nextCheck: 5000, ready: make(chan struct{})}
	h.startedAt = time.Now().UTC()
	pulls := scenario.Pulls
	if pulls == 0 {
		pulls = 3
	}
	h.visible = scenario.Members
	if h.visible == 0 {
		h.visible = pulls
	}
	if scenario.OneCIJob {
		h.jobNames = []string{mergebot.CICheck}
	} else {
		jobBytes, err := os.ReadFile(runtimeFixture(t, "packages/envoy/cmd/dispatch/testdata/merge-bot-runtime/jobs.json"))
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(jobBytes, &h.jobNames); err != nil {
			t.Fatal(err)
		}
	}
	h.day = time.Now().UTC().Truncate(24 * time.Hour)
	outputs := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
	if outputs == "" {
		outputs = os.Getenv("LEGION_GO_JOB_ARTIFACTS")
	}
	if outputs == "" {
		outputs = t.TempDir()
	}
	h.trace = filepath.Join(outputs, "merge-bot-runtime", strings.ReplaceAll(t.Name(), "/", "-"))
	if *mergeBotRuntimeControl != "" {
		h.trace += "-" + *mergeBotRuntimeControl
	}
	if err := os.MkdirAll(h.trace, 0700); err != nil {
		t.Fatal(err)
	}
	t.Logf("runtime traces: %s", h.trace)
	t.Cleanup(func() {
		for i, p := range h.processes {
			runtimeWrite(t, filepath.Join(h.trace, fmt.Sprintf("dispatch-%d.log", i)), []byte(p.Output.String()))
		}
		if h.worker != nil {
			runtimeWrite(t, filepath.Join(h.trace, "worker.log"), []byte(h.worker.Output.String()))
		}
		runtimeWrite(t, filepath.Join(h.trace, "github.json"), runtimeJSON(t, h.recorder.all()))
		runtimeWrite(t, filepath.Join(h.trace, "worker-http.json"), runtimeJSON(t, h.workerRecorder.all()))
		runtimeWrite(t, filepath.Join(h.trace, "commands.json"), runtimeJSON(t, h.commands))
		runtimeWrite(t, filepath.Join(h.trace, "assertions.json"), runtimeJSON(t, map[string]any{"control": *mergeBotRuntimeControl, "scenario": scenario.Name, "assertions": h.assertions, "controls": runtimeControls}))
	})
	h.origin = mergewindowtest.NewOrigin(t)
	h.work = h.origin.Clone(t)
	serverRoot := strings.TrimPrefix(h.origin.URL(), "file://")
	if err := os.MkdirAll(filepath.Join(serverRoot, runtimeOwner), 0700); err != nil {
		t.Fatal(err)
	}
	h.bare = filepath.Join(serverRoot, runtimeOwner, runtimeName+".git")
	if err := os.Symlink(h.origin.Repository(), h.bare); err != nil {
		t.Fatal(err)
	}
	baseFiles := map[string]string{"pkg/unrelated.go": "unchanged\n", "pkg/BUILD.bazel": "# fixture package\n"}
	for number := 1; number <= pulls; number++ {
		file := h.pullFile(number)
		baseFiles[file] = strings.TrimSuffix(strings.TrimPrefix(file, "pkg/"), ".go") + "\n"
	}
	h.base = h.origin.Commit(t, h.work, h.origin.SHA("main"), "runtime base", baseFiles)
	h.origin.Git(t, h.bare, "update-ref", "refs/heads/main", h.base)
	for i := range pulls {
		file := h.pullFile(i + 1)
		parent, baseRef := h.base, "main"
		if scenario.Stacked && i == 1 {
			parent, baseRef = h.pulls[0].Head, h.headRef(1)
		}
		head := h.origin.Commit(t, h.work, parent, fmt.Sprintf("member %d", i+1), map[string]string{file: fmt.Sprintf("changed %d\n", i+1)})
		h.pulls = append(h.pulls, runtimePull{Number: i + 1, Head: head, BaseRef: baseRef, Files: []string{file}})
	}
	h.database = storetest.Open(t)
	if err := h.database.Pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&h.startedAt); err != nil {
		t.Fatal(err)
	}
	if _, err := h.database.Pool.Exec(t.Context(), `create table runtime_merge_journal(action text not null)`); err != nil {
		t.Fatal(err)
	}
	if _, err := h.database.Pool.Exec(t.Context(), `insert into projects(key,name,default_assignee,default_repo) values('ACME','Runtime','alice',$1)`, runtimeRepo); err != nil {
		t.Fatal(err)
	}
	if _, err := h.database.Pool.Exec(t.Context(), `insert into issues(key,project_key,number,title,created_by,rank,assignee) values
		('ACME-1','ACME',1,'First member','{"kind":"user","id":"alice"}','A','alice'),
		('ACME-2','ACME',2,'Second member','{"kind":"user","id":"alice"}','B','alice'),
		('ACME-3','ACME',3,'Third member','{"kind":"user","id":"alice"}','C','alice')`); err != nil {
		t.Fatal(err)
	}
	issues := h.issues()
	for number := 4; number <= issues; number++ {
		if _, err := h.database.Pool.Exec(t.Context(), `insert into issues(key,project_key,number,title,created_by,rank,assignee) values($1,'ACME',$2,$3,'{"kind":"user","id":"alice"}',$4,'alice')`,
			fmt.Sprintf("ACME-%d", number), number, fmt.Sprintf("Member %d", number), string(rune('A'+number-1))); err != nil {
			t.Fatal(err)
		}
	}
	for number := 1; number <= issues; number++ {
		open, given := scenario.Gates[number]
		if !given {
			open = true
		}
		if _, err := h.database.Pool.Exec(t.Context(), `insert into design_gate_publications(issue,published_at,open,open_present) values($1,now(),$2,true)`, fmt.Sprintf("ACME-%d", number), open); err != nil {
			t.Fatal(err)
		}
	}
	if mode == "off" || mode == "print" {
		h.seedInactiveIntents()
	}
	_, h.nats = testnats.Start(t)
	ci := makeCIStateBucket(t, h.nats)
	t.Cleanup(ci.StopWatch)
	h.recordCI(ci)
	_, h.pem = githubtest.Key(t)
	github := githubtest.Serve(t, githubtest.Spec{Handle: h.serveGitHub})
	h.githubURL = github.URL
	h.broker = accountsessiontest.NewProcessRig(t, brokertokens.Account)
	h.broker.Upstream(github.Listener.Addr().String(), github.Config.Handler)
	worker, declared := runtimeDeclaredBinary(t, "DISPATCH_MERGE_BOT_RUNTIME_WORKER", "")
	if !declared || *mergeBotRuntimeControl != "" {
		worker = cmdtest.BuildCommand(t, cmdtest.Command{Name: "merge-window-runtime", Dir: "../merge-window", Flags: h.overlayFlags("worker")})
	}
	cmd := exec.Command(worker)
	cmd.Env = append(h.origin.Environment(), "PATH="+os.Getenv("PATH"), "GOMAXPROCS=4", "MERGE_WINDOW_ORIGIN="+h.origin.URL(), "MERGE_WINDOW_GIT_DIR="+t.TempDir(), "MERGE_WINDOW_LISTEN=127.0.0.1:0", "MERGE_WINDOW_PARALLEL=2")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	h.worker = cmdtest.Start(t, "real conflict worker", cmd)
	var address string
	testwait.Until(t, "worker to report its bound port", func() (string, bool) {
		for line := range strings.SplitSeq(h.worker.Output.String(), "\n") {
			var entry struct{ Message, Address string }
			if json.Unmarshal([]byte(line), &entry) == nil && entry.Message == "merge window: the worker serves" {
				address = entry.Address
				return line, true
			}
		}
		return h.worker.Output.String(), false
	})
	if strings.HasSuffix(address, ":0") {
		t.Fatalf("worker did not report its bound port: %s", address)
	}
	proxy := githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		record := runtimeHTTP{At: time.Now().UTC(), Method: r.Method, URL: r.URL.RequestURI(), Bearer: r.Header.Get("Authorization"), Body: string(body)}
		var credential struct {
			Token      string `json:"token"`
			FetchToken string `json:"fetch_token"`
		}
		if json.Unmarshal(body, &credential) == nil {
			record.Profile = h.broker.PlaceholderProfile(credential.Token + credential.FetchToken)
		}
		request, err := http.NewRequestWithContext(r.Context(), r.Method, "http://"+address+r.URL.RequestURI(), bytes.NewReader(body))
		if err != nil {
			t.Error(err)
			record.Status, record.Answer = 500, err.Error()+"\n"
			h.workerRecorder.add(record)
			http.Error(w, err.Error(), 500)
			return
		}
		request.Header = r.Header.Clone()
		response, err := dispatchTestClient.Do(request)
		if err != nil {
			record.Status, record.Answer = http.StatusBadGateway, err.Error()+"\n"
			h.workerRecorder.add(record)
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer func() { _ = response.Body.Close() }()
		answer, _ := io.ReadAll(response.Body)
		record.Status, record.Answer = response.StatusCode, string(answer)
		h.workerRecorder.add(record)
		for key, values := range response.Header {
			for _, value := range values {
				w.Header().Add(key, value)
			}
		}
		w.WriteHeader(response.StatusCode)
		_, _ = w.Write(answer)
	}})
	h.workerURL = proxy.URL
	flags := h.overlayFlags("server")
	var declaredServer bool
	var commit string
	h.binary = strings.TrimSpace(os.Getenv("MERGE_BOT_RUNTIME_SERVER_BIN"))
	if h.binary != "" {
		info, err := os.Stat(h.binary)
		if err != nil || !filepath.IsAbs(h.binary) || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
			t.Fatalf("MERGE_BOT_RUNTIME_SERVER_BIN=%q must name an absolute executable file: %v", h.binary, err)
		}
		if len(flags) != 0 {
			t.Fatal("MERGE_BOT_RUNTIME_SERVER_BIN cannot be combined with a server overlay")
		}
		commit = os.Getenv("MERGE_BOT_RUNTIME_SERVER_COMMIT")
		if !fullCommit.MatchString(commit) {
			t.Fatalf("MERGE_BOT_RUNTIME_SERVER_COMMIT must name the binary’s full commit: %q", commit)
		}
	} else {
		server := "envoy-dispatch-observations"
		if h.mode == "print" && strings.HasPrefix(h.scenario.Name, "inactive-") {
			server = "envoy-dispatch-runtime-inactive"
		}
		h.binary, declaredServer = runtimeDeclaredBinary(t, runtimeBuildsEnv, server)
		if declaredServer {
			dir := filepath.Join(os.Getenv("TEST_SRCDIR"), filepath.FromSlash(os.Getenv(runtimeBuildsEnv)))
			stamp, err := os.ReadFile(filepath.Join(dir, "COMMIT"))
			if err != nil {
				t.Fatalf("read declared runtime server's commit: %v", err)
			}
			commit = strings.TrimSpace(string(stamp))
			if !fullCommit.MatchString(commit) {
				t.Fatalf("declared runtime server's COMMIT is not a full commit: %q", commit)
			}
		} else {
			commit = h.origin.Git(t, runtimeSource(t), "rev-parse", "HEAD")
		}
		if !declaredServer || *mergeBotRuntimeControl != "" {
			command := cmdtest.StampedCommand("envoy-dispatch-merge-bot-runtime", commit, serverTag)
			command.Flags = append(command.Flags, h.overlayFlags("server")...)
			h.binary = cmdtest.BuildCommand(t, command)
		}
	}
	dispatchSlots.reserve(t, 1)
	if _, err := h.database.Pool.Exec(t.Context(), `insert into merge_bot_staging_claims(repo,claimed_at) values($1,now()-$2::bigint*interval '1 microsecond')`, runtimeRepo, time.Second.Microseconds()); err != nil {
		t.Fatal(err)
	}
	var releaseReconcile, releaseEvaluator func()
	if scenario.compared() {
		h.holdDuties([]string{"architecture-import", "delivery-reconcile", "ci-reconcile", "webhook-redelivery", "settlement-resumption", "block-index", "refs-forms-result", "search-term-stats", "document-compaction", "hnsw-freeze", "suggestion-outcomes", "server-processes", "issue-ask-repair", "text-tree-fill"})
		releaseReconcile = h.holdDuties([]string{"merge-window-reconcile"})
		releaseEvaluator = h.holdDuties([]string{"merge-window"})
		if _, err := h.database.Pool.Exec(t.Context(), `insert into merge_bot_outcome_claims(repo,claimed_at) values($1,now()+interval '1 day')`, runtimeRepo); err != nil {
			t.Fatal(err)
		}
		if err := placeIdleHolds(t.Context(), h.database.Pool); err != nil {
			t.Fatal(err)
		}
	}
	h.startServer()
	if got := defectsServerCommit(t, h.process); got != commit {
		t.Fatalf("runtime server reports commit %q; its build names %q", got, commit)
	}
	h.acceptPulls()
	for _, issue := range slices.Sorted(maps.Keys(scenario.Verifications)) {
		h.cli("artifact", "--issue", fmt.Sprintf("ACME-%d", issue), "--name", "verification.md", "--content", scenario.Verifications[issue])
	}
	if scenario.BeforePublish != nil {
		scenario.BeforePublish(h)
	}
	publisher := connectEventPublisher(t, h.nats)
	h.publisher = publisher
	testwait.Until(t, "delivery intake to bind", func() (string, bool) {
		info, err := publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprint(info.PushBound), info.PushBound
	})
	for _, p := range h.pulls[:h.visible] {
		h.publishPull(p)
	}
	testwait.Until(t, "all initial pull-request events to be acknowledged", func() (string, bool) {
		info, err := publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("ack=%d want=%d", info.AckFloor.Stream, h.lastPublished), info.AckFloor.Stream >= h.lastPublished
	})
	close(h.ready)
	if releaseReconcile != nil {
		releaseReconcile()
		testwait.Until(t, "the window reconcile's first complete pass", func() (string, bool) {
			var read bool
			err := h.database.Pool.QueryRow(t.Context(), `select exists(select 1 from duty_passes where lease='merge-window-reconcile')
				and exists(select 1 from merge_window_repositories where repo=$1 and read_at is not null)`, runtimeRepo).Scan(&read)
			return fmt.Sprintf("read=%t err=%v", read, err), err == nil && read
		})
		releaseEvaluator()
	}
	return h
}

func (h *mergeBotRuntime) pullFile(number int) string {
	if other, held := h.scenario.SameFile[number]; held {
		number = other
	}
	if h.scenario.OneCIJob && number == 1 {
		return "tools/tagged-tests/probe.go"
	}
	return runtimePullFile(number)
}

func (h *mergeBotRuntime) recordCI(ci *cistore.Store) {
	t := h.t
	var record *cieventstest.Writer
	if h.scenario.EventCI {
		bustest.ProvisionURL(t, h.nats, 1)
		bustest.ProvisionStream(t, []string{h.nats}, testnatsstream.Settings{})
		conn := testnats.Connect(t, h.nats)
		defer conn.Close()
		js, err := conn.JetStream(testnats.MaxWait(t))
		if err != nil {
			t.Fatal(err)
		}
		stream, err := js.StreamInfo(bus.Stream)
		if err != nil {
			t.Fatal(err)
		}
		record = cieventstest.New(t, h.database.Pool).OnStream(bus.StreamEpoch(stream.Created))
		cieventstest.ServeForTest(t, h.database.Pool)
	}
	for _, p := range h.pulls {
		number := strconv.Itoa(p.Number)
		checks := []string{"ci-ok", "pr-title"}
		if p.BaseRef == "main" {
			checks = append(checks, "private-names")
		}
		for i, check := range checks {
			observation := contracts.CIObservation{Owner: runtimeOwner, Repo: runtimeName, Number: number, SHA: p.Head, CheckName: check, CheckRunID: uint64(p.Number*10 + i), Status: "completed", Conclusion: "success", ObservedAt: time.Now().UTC().Format(time.RFC3339Nano)}
			if check == "ci-ok" || check == "pr-title" {
				observation.AppID = contracts.GithubActionsAppID
			}
			if err := ci.Record(t.Context(), observation); err != nil {
				t.Fatal(err)
			}
		}
		if record == nil {
			continue
		}
		var runs []cieventstest.Run
		checksStarted := time.Now().UTC().Add(-10 * time.Minute).Truncate(time.Second)
		checksSuite := cieventstest.Suite{Repo: runtimeRepo, SHA: p.Head, ID: int64(p.Number * 1000), AppID: runtimeActionsApp, RunID: int64(p.Number * 1000),
			Count: len(checks), StartedAt: checksStarted.Add(-time.Second)}
		for i, check := range checks {
			runs = append(runs, cieventstest.Run{Repo: runtimeRepo, SHA: p.Head, Name: check, ID: int64(p.Number*10 + i), SuiteID: checksSuite.ID,
				AppID: runtimeActionsApp, Conclusion: "success", StartedAt: checksStarted, CompletedAt: checksStarted.Add(30 * time.Second)})
		}
		suites := []cieventstest.Suite{checksSuite}
		var started time.Time
		for i, run := range h.scenario.CIRuns[p.Number] {
			id := int64(p.Number*10 + len(checks) + i)
			app := run.App
			if app == 0 {
				app = runtimeActionsApp
			}
			switch {
			case run.Rerun && len(suites) == 1:
				t.Fatalf("#%d's first CI run is a Rerun, which needs a run before it", p.Number)
			case run.Rerun:
				started = started.Add(2 * time.Minute)
			default:
				started = time.Now().UTC().Add(-10 * time.Minute).Truncate(time.Second)
				suites = append(suites, cieventstest.Suite{Repo: runtimeRepo, SHA: p.Head, ID: id, AppID: app, RunID: id, NoWorkflowRun: run.NoWorkflowRun})
			}
			suite := &suites[len(suites)-1]
			suite.Count++
			suite.StartedAt = started.Add(-time.Second)
			completed := started.Add(30 * time.Second)
			if err := ci.Record(t.Context(), contracts.CIObservation{Owner: runtimeOwner, Repo: runtimeName, Number: number, SHA: p.Head, AppID: strconv.FormatInt(app, 10),
				CheckName: contracts.CheckNameKey(run.Name), CheckRunID: uint64(id), SuiteID: strconv.FormatInt(suite.ID, 10), Status: "completed", Conclusion: run.Conclusion,
				ObservedAt: completed.Format(time.RFC3339Nano), StartedAt: started.Format(time.RFC3339Nano), CompletedAt: completed.Format(time.RFC3339Nano)}); err != nil {
				t.Fatal(err)
			}
			check := runtimeCheck{ID: id, Name: run.Name, Head: p.Head, Status: "completed", Conclusion: run.Conclusion, Suite: &runtimeSuite{ID: suite.ID}}
			check.App.ID = app
			h.checks = append(h.checks, check)
			runs = append(runs, cieventstest.Run{Repo: runtimeRepo, SHA: p.Head, Name: run.Name, ID: id, SuiteID: suite.ID, AppID: app,
				Conclusion: run.Conclusion, StartedAt: started, CompletedAt: completed})
		}
		if slices.Contains(h.scenario.NoRecordRow, p.Number) {
			continue
		}
		record.Runs(runs...)
		for _, suite := range suites {
			record.Suite(suite)
		}
	}
}

func (h *mergeBotRuntime) seedInactiveIntents() {
	t := h.t
	st := mergebotstore.New(h.database.Pool)
	earlier := uuid.Must(uuid.NewV7())
	started, err := st.StartStaging(t.Context(), mergebot.Staging{Repo: runtimeRepo, ID: earlier, Group: earlier, BaseSHA: h.base, Members: []mergebot.Member{{Number: 2, Head: h.pulls[1].Head}}}, nil)
	if err != nil || !started {
		t.Fatalf("seed the earlier landing's staging: %t %v", started, err)
	}
	if discarded, err := st.DiscardStaging(t.Context(), runtimeRepo, earlier, "the runtime's earlier landing stopped"); err != nil || !discarded {
		t.Fatalf("end the earlier landing: %t %v", discarded, err)
	}
	if _, err := h.database.Pool.Exec(t.Context(), `insert into merge_bot_merges(repo,staging,action,main_before,layers)
		values($1,$2,'success_posted',$4,jsonb_build_array(jsonb_build_object('number',2,'head',$3::text,'commit','')))`,
		runtimeRepo, earlier, h.pulls[1].Head, h.base); err != nil {
		t.Fatalf("seed the earlier landing's unsettled merge: %v", err)
	}
	id := uuid.Must(uuid.NewV7())
	head := h.pulls[0].Head
	tree := h.origin.Git(t, h.bare, "rev-parse", head+"^{tree}")
	started, err = st.StartStaging(t.Context(), mergebot.Staging{Repo: runtimeRepo, ID: id, Group: id, BaseSHA: h.base, Members: []mergebot.Member{{Number: 1, Head: head}}}, nil)
	if err != nil || !started {
		t.Fatalf("seed inactive staging: %t %v", started, err)
	}
	if built, err := st.RecordStagingBuild(t.Context(), runtimeRepo, id, head, tree, []string{head}); err != nil || !built {
		t.Fatalf("seed inactive build: %t %v", built, err)
	}
	if intended, err := st.IntendPush(t.Context(), runtimeRepo, id, 0, 0, mergebot.StagingPush{N: 1, Ref: "automation/merge-bot/" + id.String() + "/1", Reason: mergebot.PushFirst}); err != nil || !intended {
		t.Fatalf("seed inactive push: %t %v", intended, err)
	}
}
func (h *mergeBotRuntime) startServer() {
	env := map[string]string{"DISPATCH_APP_CLIENT_ID": "Iv1.merge-bot-runtime", "DISPATCH_APP_ID": "1", "DISPATCH_APP_PEM_B64": h.pem, "DISPATCH_GITHUB_API_BASE": h.githubURL, "DISPATCH_MERGE_WINDOW_REPOS": runtimeRepo, "DISPATCH_MERGE_BOT_MODES": runtimeRepo + "=" + h.mode, "DISPATCH_MERGE_BOT_GROUP_SIZES": runtimeRepo + "=4", "DISPATCH_MERGE_WINDOW_WORKER_URL": h.workerURL,
		"DISPATCH_BROKER_URL": h.broker.BrokerURL, "DISPATCH_BROKER_PROXY_URL": h.broker.ProxyURL, "DISPATCH_BROKER_CA_FILE": h.broker.CAFile,
		"DISPATCH_TEST_BROKER_IAM_URL": h.broker.IAMURL, "GCE_METADATA_HOST": h.broker.MetadataHost, "DISPATCH_TEST_MERGE_BOT_FAST": "1"}
	if h.scenario.compared() {
		maps.Copy(env, map[string]string{
			"DISPATCH_TEST_CI_RECONCILE_INTERVAL": "24h", "DISPATCH_TEST_CI_RECONCILE_AT_START": "0",
			"DISPATCH_TEST_REDELIVERY_INTERVAL": "24h", "DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL": "24h",
			"DISPATCH_TEST_RECONCILE_AT_START": "0", "DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START": "0",
			"DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL": "24h", "DISPATCH_TEST_EDIT_NOTICE_QUIET": "24h",
			"DISPATCH_TEST_PROCESS_HEARTBEAT": "5m",
		})
	} else {
		env["DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL"] = "1s"
		env["DISPATCH_TEST_CI_RECONCILE_INTERVAL"] = "1h"
	}
	env["GOMAXPROCS"] = "4"
	if h.scenario.CreateStaged {
		env["DISPATCH_TEST_CREATE_STAGED"] = "1"
	}
	h.process = startDispatchProcessWith(h.t, h.database.Pool.Config().ConnString(), dispatchOptions{NATSURL: h.nats, SigningKey: "merge-bot-runtime-signing-key", Binary: h.binary, Env: env})
	h.processes = append(h.processes, h.process)
	h.process.waitHealthy(h.t)
}

func runtimeStagingBranch(branch string) bool {
	return strings.HasPrefix(branch, "automation/merge-bot/")
}

func (h *mergeBotRuntime) recordLegionAcceptance(issue string, p runtimePull) {
	h.t.Helper()
	ctx, at := h.t.Context(), time.Now().UTC()
	actor := model.Actor{Kind: "session", ID: "legion-daemon:ACME", Proven: true}
	if err := pgx.BeginFunc(ctx, h.database.Pool, func(tx pgx.Tx) error {
		if _, _, err := workflowstore.PutPlan(ctx, tx, workflowstore.PlanWrite{
			ID: uuid.NewString(), Issue: issue, Generation: new(int64(1)), Source: new(workflowstore.PlanSourceDefault),
			Tasks: []workflowstore.PlanTask{{ID: "build", Steps: []string{"acceptance:owner"}}},
		}, actor, at); err != nil {
			return err
		}
		_, _, err := workflowstore.PutStep(ctx, tx, workflowstore.StepWrite{
			ID: uuid.NewString(), Issue: issue, Task: new("build"), Place: new(contracts.AssigneeAcceptancePlace),
			Kind: new(workflowstore.StepKindStep), Role: new(workflowstore.RoleAcceptance), Generation: new(int64(1)),
			StartedAt: new(at), EndedAt: new(at), Result: new(workflowstore.ResultPassed), EndCommit: new(p.Head),
			PullRequest: &workflowstore.StepPullRequest{Repo: runtimeRepo, Number: p.Number},
		}, actor, at)
		return err
	}); err != nil {
		h.t.Fatalf("record daemon acceptance of %s#%d at %s: %v", runtimeRepo, p.Number, p.Head, err)
	}
}

func (h *mergeBotRuntime) publishPull(p runtimePull) {
	h.publishPullAction(p, "opened")
}

func (h *mergeBotRuntime) publishPullAction(p runtimePull, action string) {
	repo := map[string]any{"full_name": runtimeRepo, "name": runtimeName, "owner": map[string]any{"login": runtimeOwner}}
	base := h.base
	for _, lower := range h.pulls {
		if p.BaseRef == h.headRef(lower.Number) {
			base = lower.Head
			break
		}
	}
	h.publish("pull_request", map[string]any{"action": action, "number": p.Number, "repository": repo, "pull_request": map[string]any{"number": p.Number, "state": "open", "title": h.pullTitle(p.Number), "body": h.pullBody(p.Number), "updated_at": h.day, "user": map[string]any{"login": "octocat"}, "head": map[string]any{"sha": p.Head, "ref": h.headRef(p.Number), "repo": repo}, "base": map[string]any{"ref": p.BaseRef, "sha": base, "repo": repo}}})
}

func (h *mergeBotRuntime) headRef(number int) string {
	if h.scenario.LegionBranches[number] {
		return "legion/" + strings.TrimPrefix(h.pullBody(number), "Dispatch: ")
	}
	return fmt.Sprintf("feature-%d", number)
}

func (h *mergeBotRuntime) publishApproval(p runtimePull) {
	h.publish("pull_request_review", map[string]any{
		"action":       "submitted",
		"repository":   map[string]any{"full_name": runtimeRepo, "name": runtimeName, "owner": map[string]any{"login": runtimeOwner}},
		"review":       map[string]any{"id": 700 + p.Number, "state": "approved", "submitted_at": h.day.Add(-time.Hour), "commit_id": p.Head, "user": map[string]any{"login": "alice"}},
		"pull_request": map[string]any{"number": p.Number, "state": "open", "head": map[string]any{"sha": p.Head, "ref": h.headRef(p.Number)}, "base": map[string]any{"ref": "main"}},
	})
}

func (h *mergeBotRuntime) awaitStagingClaims(n int) {
	h.t.Helper()
	var claim time.Time
	if err := h.database.Pool.QueryRow(h.t.Context(), `select claimed_at from merge_bot_staging_claims where repo=$1`, runtimeRepo).Scan(&claim); err != nil {
		h.t.Fatal(err)
	}
	for range n {
		after := claim
		testwait.Until(h.t, "the next staging decision opportunity", func() (withOutput[string], bool) {
			err := h.database.Pool.QueryRow(h.t.Context(), `select claimed_at from merge_bot_staging_claims where repo=$1`, runtimeRepo).Scan(&claim)
			return readWith(fmt.Sprintf("claim=%v after=%v err=%v", claim, after, err), h.process.Output), err == nil && claim.After(after)
		})
	}
}

func (h *mergeBotRuntime) pullTitle(number int) string {
	if issue, held := h.scenario.Issues[number]; held {
		return fmt.Sprintf("ACME-%d: Runtime member %d", issue, number)
	}
	return fmt.Sprintf("ACME-%d: Runtime member", number)
}

func (h *mergeBotRuntime) pullBody(number int) string {
	if issue, held := h.scenario.Issues[number]; held {
		number = issue
	}
	return fmt.Sprintf("Dispatch: ACME-%d", number)
}

func (h *mergeBotRuntime) issues() int {
	issues := 3
	for _, issue := range h.scenario.Issues {
		issues = max(issues, issue)
	}
	return issues
}

func (h *mergeBotRuntime) acceptPulls() {
	h.t.Helper()
	for _, p := range h.pulls {
		issue := strings.TrimPrefix(h.pullBody(p.Number), "Dispatch: ")
		if number, err := strconv.Atoi(strings.TrimPrefix(issue, "ACME-")); err != nil || number > h.issues() {
			continue
		}
		if h.scenario.LegionBranches[p.Number] {
			h.recordLegionAcceptance(issue, p)
			continue
		}
		id := workflowstore.AcceptanceStepID(issue, runtimeRepo, p.Number, p.Head)
		body := runtimeJSON(h.t, map[string]any{
			"task": contracts.AssigneeAcceptanceTask, "step": contracts.AssigneeAcceptancePlace,
			"kind": contracts.AssigneeAcceptanceKind, "role": contracts.AssigneeAcceptanceRole,
			"generation": contracts.AssigneeAcceptanceGeneration, "result": "passed", "ended_at": h.day,
			"repo": runtimeRepo, "pull_request": p.Number, "end_commit": p.Head,
		})
		answer := h.process.send(h.t, http.MethodPut, "/api/v2/issues/"+issue+"/steps/"+id, string(body), asUser("alice"))
		if answer.status != http.StatusOK {
			h.t.Fatalf("record alice's acceptance of #%d at %s: HTTP %d: %s", p.Number, p.Head, answer.status, answer.body)
		}
	}
}

func (h *mergeBotRuntime) listingsAt(heads []string) int {
	listed := 0
	for _, request := range h.recorder.all() {
		path, _, _ := strings.Cut(request.URL, "?")
		_, commit, found := strings.Cut(path, "/commits/")
		sha, listing := strings.CutSuffix(commit, "/check-runs")
		if request.Method == http.MethodGet && found && listing && slices.Contains(heads, sha) {
			listed++
		}
	}
	return listed
}

func (h *mergeBotRuntime) publish(event string, body map[string]any) {
	h.sequence++
	id := fmt.Sprintf("runtime-%s-%d", event, h.sequence)
	var decoded map[string]any
	if err := json.Unmarshal(runtimeJSON(h.t, body), &decoded); err != nil {
		h.t.Fatal(err)
	}
	envelopes := contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{Event: event, Delivery: id, EventID: id, TraceID: id, Body: decoded}, "@legion")
	if len(envelopes) == 0 {
		h.t.Fatalf("no envelopes for %s", event)
	}
	for _, envelope := range envelopes {
		ack, err := h.publisher.PublishAckWithin(h.t.Context(), envelope)
		if err != nil {
			h.t.Fatal(err)
		}
		h.lastPublished = ack.Sequence
	}
}
func (h *mergeBotRuntime) stagings() []mergebot.Staging {
	rows, err := mergebotstore.New(h.database.Pool).DayStagings(h.t.Context(), runtimeRepo, h.day)
	if err != nil {
		h.t.Fatal(err)
	}
	today := time.Now().UTC().Truncate(24 * time.Hour)
	if !today.Equal(h.day) {
		current, err := mergebotstore.New(h.database.Pool).DayStagings(h.t.Context(), runtimeRepo, today)
		if err != nil {
			h.t.Fatal(err)
		}
		rows = append(rows, current...)
	}
	return rows
}
func (h *mergeBotRuntime) awaitStaging(name string, ready func(mergebot.Staging) bool) mergebot.Staging {
	var got mergebot.Staging
	testwait.Until(h.t, name, func() (withOutput[string], bool) {
		rows := h.stagings()
		for _, s := range rows {
			if len(s.Members) == h.visible {
				got = s
				return readWith(fmt.Sprintf("%+v", s), h.process.Output), ready(s)
			}
		}
		return readWith(fmt.Sprintf("stagings %+v", rows), h.process.Output), false
	})
	return got
}
func (h *mergeBotRuntime) assert(name, check string, controls []string, ok bool, observed any) {
	h.t.Helper()
	h.assertions = append(h.assertions, runtimeAssertion{name, check, controls, ok, fmt.Sprintf("%+v", observed)})
	if !ok {
		h.t.Fatalf("assertion %s (%s): %v", name, check, observed)
	}
}
func (h *mergeBotRuntime) command(name string, command *exec.Cmd) (int, string) {
	h.t.Helper()
	out, err := command.CombinedOutput()
	code := 0
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		code = exit.ExitCode()
	} else if err != nil {
		h.t.Fatal(err)
	}
	h.commands = append(h.commands, map[string]any{"name": name, "argv": command.Args, "exit": code, "output": string(out)})
	return code, string(out)
}
func (h *mergeBotRuntime) cli(args ...string) string {
	h.t.Helper()
	home := h.t.TempDir()
	bun, err := hosttool.Path("bun")
	if err != nil {
		h.t.Fatal(err)
	}
	entry := os.Getenv("DISPATCH_MERGE_BOT_RUNTIME_CLI")
	if entry != "" {
		if !filepath.IsLocal(filepath.FromSlash(entry)) || os.Getenv("TEST_SRCDIR") == "" {
			h.t.Fatal("DISPATCH_MERGE_BOT_RUNTIME_CLI must name a declared runfile")
		}
		entry = filepath.Join(os.Getenv("TEST_SRCDIR"), filepath.FromSlash(entry), "dispatch.js")
	} else if os.Getenv("TEST_SRCDIR") != "" {
		h.t.Fatal("missing declared Dispatch command bundle")
	} else {
		entry = runtimeFixture(h.t, "packages/envoy-client/bin/dispatch.ts")
	}
	command := exec.CommandContext(testwait.Context(h.t), bun, append([]string{entry}, args...)...)
	command.Dir = home
	command.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "BUN_RUNTIME_TRANSPILER_CACHE_PATH=0", "DISPATCH_STATE_DIR=" + home, "DISPATCH_HOST=omp", "DISPATCH_SESSION_ID=" + runtimeResultSession, "DISPATCH_URL=" + h.process.url(""), "DISPATCH_TOKEN=" + dispatchTestAgentToken}
	code, out := h.command("dispatch", command)
	if code != 0 {
		h.t.Fatalf("dispatch %v: exit %d\n%s", args, code, out)
	}
	return out
}

func (h *mergeBotRuntime) overlayFlags(component string) []string {
	var mutations []runtimeMutation
	if component == "server" && h.mode == "print" && strings.HasPrefix(h.scenario.Name, "inactive-") {
		mutations = append(mutations, runtimeMutation{runtimeBot + "bot.go", "b.Step(ctx)", "b.Step(ctx)\n\t\tslog.Info(\"runtime inactive bot step completed\")"})
	}
	if *mergeBotRuntimeControl != "" {
		control, ok := runtimeControls[*mergeBotRuntimeControl]
		if !ok {
			h.t.Fatalf("unknown -control %q", *mergeBotRuntimeControl)
		}
		if control.Component == component {
			mutations = append(mutations, control.Mutations...)
		}
	}
	if len(mutations) == 0 {
		return nil
	}
	root := runtimeSource(h.t)
	replacements := map[string]string{}
	for i, m := range mutations {
		path := filepath.Join(root, m.File)
		var b []byte
		var err error
		if previous, ok := replacements[path]; ok {
			b, err = os.ReadFile(previous)
		} else {
			b, err = os.ReadFile(path)
		}
		if err != nil {
			h.t.Fatal(err)
		}
		text := string(b)
		if strings.Count(text, m.Old) != 1 {
			h.t.Fatalf("control %s: %q occurs %d times in %s", *mergeBotRuntimeControl, m.Old, strings.Count(text, m.Old), path)
		}
		newText := strings.NewReplacer("${BASE}", h.base, "${HEAD}", h.pulls[0].Head).Replace(m.New)
		text = strings.Replace(text, m.Old, newText, 1)
		replacement := filepath.Join(h.trace, fmt.Sprintf("mutation-%d.go", i))
		runtimeWrite(h.t, replacement, []byte(text))
		replacements[path] = replacement
	}
	overlay := filepath.Join(h.trace, "overlay.json")
	runtimeWrite(h.t, overlay, runtimeJSON(h.t, map[string]any{"Replace": replacements}))
	return []string{"-overlay", overlay}
}
