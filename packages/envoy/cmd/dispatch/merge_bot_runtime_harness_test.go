package main

import (
	"archive/zip"
	"bytes"
	"context"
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
	"github.com/sjawhar/envoy/internal/cipherclient/accountsessiontest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testcheckout"
	"gopkg.in/yaml.v3"
)

var mergeBotRuntimeControl = flag.String("control", "", "plant one merge-bot runtime fault (see assertions.json)")

const runtimeOwner = "cybermonklabs"
const runtimeName = "legion"
const runtimeRepo = runtimeOwner + "/" + runtimeName
const runtimeRepoPath = "/repos/" + runtimeRepo
const runtimeInputKey = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

// The stand-ins replace only GitHub and the network boundary in front of the real worker.
// Grouping, state transitions, git, attribution, comments, API reads and the CLI are real.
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

// runtimePull is a pull request of the stand-in: Merged once a merge the stand-in took squashed it
// onto main as MergeCommit, at MergedAt.
type runtimePull struct {
	Number        int
	Head, BaseRef string
	Files         []string
	Merged        bool
	MergeCommit   string
	MergedAt      time.Time
}

// runtimePullFile is the one file pull request number edits, which the base commit adds:
// pkg/one.go, pkg/two.go and pkg/three.go for the first three, which the staging scenarios name,
// and pkg/p<number>.go for each later one.
func runtimePullFile(number int) string {
	if number <= 3 {
		return []string{"pkg/one.go", "pkg/two.go", "pkg/three.go"}[number-1]
	}
	return fmt.Sprintf("pkg/p%d.go", number)
}

// runtimeStackMerge is an asynchronous merge of a GitHub stack the stand-in took: ID is the
// request's id, Top its top layer at Head, and Layers the stack's pull requests bottom first.
// The stand-in merges nothing at its 202: it squashes the layers at the request's first read,
// which still answers pending (Reads counts them), and answers Status from the read after.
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
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	Head       string `json:"head_sha"`
	ExternalID string `json:"external_id"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion,omitempty"`
	Output     any    `json:"output,omitempty"`
	App        struct {
		ID int64 `json:"id"`
	} `json:"app"`
}
type runtimeScenario struct {
	Name                      string
	Failure                   string // one, two, unrelated, missing, incomplete, stale
	Retry, WrongKey, CacheHit bool
	Cancel, FailFast, Scratch bool
	ReRun                     bool
	NoRetrySetting            bool
	Members                   int
	Stacked                   bool
	// Gates is the open verdict published for a member's issue, by pull-request number; every other
	// member's issue publishes an open gate, as its Legion daemon would.
	Gates map[int]bool
	// Pulls is how many pull requests the scenario opens, 3 where it is 0, each editing a file of
	// its own (runtimePullFile).
	Pulls int
	// OneIssue declares ACME-1 in every pull request body, so all of them claim that issue.
	OneIssue bool
	// Verification is ACME-1's Verification document, which the real CLI writes once the server
	// is healthy and before any pull request is published; none where it is "".
	Verification string
	// ExtraChecks are, by pull request number, more check names and their conclusions in that
	// pull request's CI record at its head.
	ExtraChecks map[int]map[string]string
	// Refuse is, by pull request number, the body GitHub's 405 to a merge of it carries, before any
	// other refusal: the merge client keeps that body as GitHub sent it, so its carriage returns
	// reach the refusal's reason.
	Refuse map[int]string
	// StackFailure is GitHub's message for each stack merge: its request's first read merges
	// nothing and answers pending, and the read after answers failed with it.
	StackFailure string
}
type mergeBotRuntime struct {
	t                                                                      *testing.T
	root, trace, base, work, bare, workerURL, githubURL, nats, pem, binary string
	day                                                                    time.Time
	startedAt                                                              time.Time
	origin                                                                 *mergewindowtest.Origin
	database                                                               *store.Store
	process                                                                *dispatchProcess
	worker                                                                 *cmdtest.Process
	broker                                                                 *accountsessiontest.Rig // the secrets broker and its airlock proxy
	publisher                                                              *bus.Client
	processes                                                              []*dispatchProcess
	pulls                                                                  []runtimePull
	jobNames                                                               []string
	visible                                                                int
	mode                                                                   string
	scenario                                                               runtimeScenario
	recorder, workerRecorder                                               runtimeRecorder
	mu                                                                     sync.Mutex
	runs                                                                   map[int64]runtimeRun
	checks                                                                 []runtimeCheck
	stackMerges                                                            []runtimeStackMerge
	nextCheck                                                              int64
	pushRuns                                                               int               // push runs started, which number them
	pushed                                                                 map[string]string // each bot branch's commit a push run started at
	pushBranches                                                           []string          // the branch patterns ci.yaml's push trigger names
	sequence                                                               int
	lastPublished                                                          uint64
	ready                                                                  chan struct{}
	commands                                                               []map[string]any
	assertions                                                             []runtimeAssertion
	heldStagingClaim                                                       time.Time
}
type runtimeAssertion struct {
	Name     string   `json:"name"`
	Check    string   `json:"check"`
	Controls []string `json:"controls"`
	Passed   bool     `json:"passed"`
	Observed string   `json:"observed"`
}

// writerApp is the App GitHub names as the actor of the bot's writes: in a mode that writes, the
// broker's App, whose token its profiles hold; else the stand-in's own App, the one the reads see.
func (h *mergeBotRuntime) writerApp() (int64, string) {
	switch h.mode {
	case mergebot.ModeStage, mergebot.ModeLand, mergebot.ModeDrain:
		return brokertokens.WriterAppID, brokertokens.WriterAppSlug
	}
	return 1, "runtime"
}

// runtimeSource is the checkout's root, under Bazel the checkout the runfiles link to
// (testcheckout): the staging proof reads its files and runs its dispatch command. Under go test
// the proof also builds its server, worker and checker from it with the host go and stamps the
// server with the checkout's commit. Under Bazel they are the declared builds
// (DISPATCH_MERGE_BOT_RUNTIME_*), and only a planted control builds its server and worker from the
// checkout.
func runtimeSource(t *testing.T) string {
	t.Helper()
	dir, err := testcheckout.Find()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Clean(filepath.Join(dir, "../../../.."))
}

// runtimeDeclaredBinary resolves a Bazel-declared command, or leaves a go test run to build it.
// A configured but missing command fails rather than falling back to a build.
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
func runtimeZip(name string, data []byte) []byte {
	var buffer bytes.Buffer
	z := zip.NewWriter(&buffer)
	f, err := z.Create(name)
	if err != nil {
		panic(err)
	}
	if _, err := f.Write(data); err != nil {
		panic(err)
	}
	if err := z.Close(); err != nil {
		panic(err)
	}
	return buffer.Bytes()
}

// startMergeBotRuntime starts a whole-process case on the bot's test intervals
// (DISPATCH_TEST_MERGE_BOT_FAST, mergebot.FastIntervals): every case's holds, verdicts, landings and
// recoveries need repeated polls, and mergebot's own tests hold the deployment's intervals
// (intervals_test.go, staging_intervals_test.go, staging_recovery_test.go).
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
	jobBytes, err := os.ReadFile(filepath.Join(h.root, "packages/envoy/cmd/dispatch/testdata/merge-bot-runtime/jobs.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(jobBytes, &h.jobNames); err != nil {
		t.Fatal(err)
	}
	h.day = time.Now().UTC().Truncate(24 * time.Hour)
	outputs := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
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
	h.pushBranches = h.ciPushBranches()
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
		runtimeWrite(t, filepath.Join(h.trace, "assertions.json"), runtimeJSON(t, map[string]any{"control": *mergeBotRuntimeControl, "scenario": scenario.Name, "assertions": h.assertions, "controls": runtimeControls, "moved_to_ci_tree": []string{"refs: remote-cache.sh decide accepts a two-level staging ref and refuses the one-level pattern"}}))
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
		file := runtimePullFile(number)
		baseFiles[file] = strings.TrimSuffix(strings.TrimPrefix(file, "pkg/"), ".go") + "\n"
	}
	h.base = h.origin.Commit(t, h.work, h.origin.SHA("main"), "runtime base", baseFiles)
	h.origin.Git(t, h.bare, "update-ref", "refs/heads/main", h.base)
	for i := range pulls {
		file := runtimePullFile(i + 1)
		parent, baseRef := h.base, "main"
		if scenario.Stacked && i == 1 {
			parent, baseRef = h.pulls[0].Head, "feature-1"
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
	if _, err := h.database.Pool.Exec(t.Context(), `insert into issues(key,project_key,number,title,created_by,rank) values
		('ACME-1','ACME',1,'First member','{"kind":"user","id":"alice"}','A'),
		('ACME-2','ACME',2,'Second member','{"kind":"user","id":"alice"}','B'),
		('ACME-3','ACME',3,'Third member','{"kind":"user","id":"alice"}','C')`); err != nil {
		t.Fatal(err)
	}
	for number := 1; number <= 3; number++ {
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
	for _, p := range h.pulls {
		checks := []string{"ci-ok", "pr-title"}
		if p.BaseRef == "main" {
			checks = append(checks, "private-names")
		}
		for _, name := range slices.Sorted(maps.Keys(scenario.ExtraChecks[p.Number])) {
			checks = append(checks, name)
		}
		for i, check := range checks {
			conclusion := "success"
			if extra, held := scenario.ExtraChecks[p.Number][check]; held {
				conclusion = extra
			}
			observation := contracts.CIObservation{Owner: runtimeOwner, Repo: runtimeName, Number: strconv.Itoa(p.Number), SHA: p.Head, CheckName: check, CheckRunID: uint64(p.Number*10 + i), Status: "completed", Conclusion: conclusion, ObservedAt: time.Now().UTC().Format(time.RFC3339Nano)}
			if check == "ci-ok" || check == "pr-title" {
				observation.AppID = contracts.GithubActionsAppID
			}
			if err := ci.Record(t.Context(), observation); err != nil {
				t.Fatal(err)
			}
		}
	}
	_, h.pem = githubtest.Key(t)
	github := githubtest.Serve(t, githubtest.Spec{Handle: h.serveGitHub})
	h.githubURL = github.URL
	// The bot's writes reach the stand-in through the broker's airlock proxy, which swaps each
	// grant's placeholder for its profile's token. The proxy finds an upstream by host and port and
	// hands it the request as sent, so it gets the fake's own handler, which strips the fake's own
	// path as a direct request's is (githubtest.Serve).
	h.broker = accountsessiontest.NewProcessRig(t, brokertokens.Account)
	h.broker.Upstream(github.Listener.Addr().String(), github.Config.Handler)
	worker, declared := runtimeDeclaredBinary(t, "DISPATCH_MERGE_BOT_RUNTIME_WORKER", "")
	if !declared || *mergeBotRuntimeControl != "" {
		worker = cmdtest.BuildCommand(t, cmdtest.Command{Name: "merge-window-runtime", Dir: "../merge-window", Flags: h.overlayFlags("worker")})
	}
	cmd := exec.Command(worker)
	cmd.Env = append(h.origin.Environment(), "PATH="+os.Getenv("PATH"), "GOMAXPROCS=4", "MERGE_WINDOW_ORIGIN="+h.origin.URL(), "MERGE_WINDOW_GIT_DIR="+t.TempDir(), "MERGE_WINDOW_LISTEN=127.0.0.1:0", "MERGE_WINDOW_PARALLEL=2")
	// The worker leads a process group of its own, so the test's end kills with it the git
	// receive-pack of a push whose cancelled request killed the push alone, which otherwise keeps
	// writing into the origin while t.TempDir removes it (cmdtest.Start, procgroup.Leads).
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
	h.binary = strings.TrimSpace(os.Getenv("MERGE_BOT_RUNTIME_SERVER_BIN"))
	if h.binary != "" {
		info, err := os.Stat(h.binary)
		if err != nil || !filepath.IsAbs(h.binary) || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
			t.Fatalf("MERGE_BOT_RUNTIME_SERVER_BIN=%q must name an absolute executable file: %v", h.binary, err)
		}
		if len(flags) != 0 {
			t.Fatal("MERGE_BOT_RUNTIME_SERVER_BIN cannot be combined with a server overlay")
		}
	} else {
		server := "envoy-dispatch-observations"
		if h.mode == "print" && strings.HasPrefix(h.scenario.Name, "inactive-") {
			server = "envoy-dispatch-runtime-inactive"
		}
		h.binary, declaredServer = runtimeDeclaredBinary(t, "DISPATCH_MERGE_BOT_RUNTIME_BUILDS", server)
		if !declaredServer || *mergeBotRuntimeControl != "" {
			command := cmdtest.StampedCommand("envoy-dispatch-merge-bot-runtime", h.origin.Git(t, h.root, "rev-parse", "HEAD"), serverTag)
			command.Flags = append(command.Flags, flags...)
			h.binary = cmdtest.BuildCommand(t, command)
		}
	}
	// The case's one Dispatch process slot (dispatchSlots), reserved before the server starts: the
	// cases run beside other tests, and the server's start waits for no slot.
	dispatchSlots.reserve(t, 1)
	// A pacing claim aged one second: the first staging poll comes due a second after this insert,
	// and whichever step takes it, the next follows within the bot's two-second test staging
	// interval. This changes no interval or transition in the executable.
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
	}
	h.startServer()
	if declaredServer && *mergeBotRuntimeControl == "" {
		dir := filepath.Join(os.Getenv("TEST_SRCDIR"), filepath.FromSlash(os.Getenv("DISPATCH_MERGE_BOT_RUNTIME_BUILDS")))
		stamp, err := os.ReadFile(filepath.Join(dir, "COMMIT"))
		if err != nil {
			t.Fatalf("read declared runtime server's commit: %v", err)
		}
		want := strings.TrimSpace(string(stamp))
		if got := defectsServerCommit(t, h.process); !fullCommit.MatchString(want) || got != want {
			t.Fatalf("runtime server reports commit %q; its declared build names %q", got, want)
		}
	}
	if scenario.Verification != "" {
		h.cli("artifact", "--issue", "ACME-1", "--name", "verification.md", "--content", scenario.Verification)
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
	// The window's first pass waits for the reconcile's first complete read of the repository: a
	// pass that came first would judge every head "GitHub not read yet" in some runs and not others.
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

// compared is whether the scenario's run is compared whole with a run of another build: a merge
// GitHub refuses (Refuse) or a stack merge it fails (StackFailure). Such a run holds every
// background pass it does not need, so what the two runs differ in is what their builds do.
func (s runtimeScenario) compared() bool {
	return len(s.Refuse) != 0 || s.StackFailure != ""
}

// holdDuties takes each duty lease of names on a connection of its own, as duty.Exclusive takes
// it, so a pass that tries the lease skips; the answer releases them all.
func (h *mergeBotRuntime) holdDuties(names []string) func() {
	h.t.Helper()
	conn, err := pgx.Connect(h.t.Context(), h.database.Pool.Config().ConnString())
	if err != nil {
		h.t.Fatal(err)
	}
	var once sync.Once
	release := func() {
		once.Do(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := conn.Close(ctx); err != nil {
				h.t.Error(err)
			}
		})
	}
	h.t.Cleanup(release)
	for _, name := range names {
		if _, err := conn.Exec(h.t.Context(), `select pg_advisory_lock($1,hashtext($2))`, int32(0x4C4F4F50), name); err != nil {
			h.t.Fatal(err)
		}
	}
	return release
}

// holdStagingClaim moves the bot's staging claim a day ahead from inside the stand-in's answer to
// the run's final merge request: the step that reads the answer still ends the landing, and no
// later step stages the same heads again. It keeps the claim's earlier value, which must not be
// later than the staging's end.
func (h *mergeBotRuntime) holdStagingClaim() error {
	if !h.heldStagingClaim.IsZero() {
		return fmt.Errorf("the final merge answer repeated after the staging claim was held at %s", h.heldStagingClaim)
	}
	return h.database.Pool.QueryRow(h.t.Context(), `with prior as materialized (
		select claimed_at from merge_bot_staging_claims where repo=$1 for update
	) update merge_bot_staging_claims c set claimed_at=clock_timestamp()+interval '1 day'
	from prior where c.repo=$1 returning prior.claimed_at`, runtimeRepo).Scan(&h.heldStagingClaim)
}

// runtimeHorizonBound bounds runtimeAwaitHorizon. The server's horizon writes its row at the first
// observation a second past its last try (horizonPersistEvery, events/horizon.go) and gives that
// write up to horizonPersistTimeout (2 s); a wake each r4EventLogResetPoll brings the observation
// within a poll of the earliest it can write. So one try ends within 1 s + 2 s + a poll of the
// wait's start, and the bound allows a second try after one that fails.
const runtimeHorizonBound = 2 * (time.Second + 2*time.Second + r4EventLogResetPoll)

// runtimeHorizonOwed names the events of the run's log that the persisted event horizon does not
// cover, and "" once it stands at the newest. The row stands at an event only while that event
// still carries the row's safe_at (persistedHorizonSQL, events/horizon.go).
func runtimeHorizonOwed(ctx context.Context, db r4FactReader) (string, error) {
	var safe int64
	if err := db.QueryRow(ctx, `select coalesce((select h.safe from event_horizon h
		join events e on e.id = h.safe and e.created_at = h.safe_at where h.id = 1), 0)`).Scan(&safe); err != nil {
		return "", fmt.Errorf("read the persisted event horizon: %w", err)
	}
	rows, err := db.Query(ctx, `select id, type from events where id > $1 order by id`, safe)
	if err != nil {
		return "", fmt.Errorf("read the events above the persisted event horizon: %w", err)
	}
	lacked, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (string, error) {
		var id int64
		var kind string
		err := row.Scan(&id, &kind)
		return fmt.Sprintf("%d (%s)", id, kind), err
	})
	if err != nil {
		return "", fmt.Errorf("read the events above the persisted event horizon: %w", err)
	}
	if len(lacked) == 0 {
		return "", nil
	}
	return fmt.Sprintf("event_horizon stands at safe %d, short of events %s", safe, strings.Join(lacked, ", ")), nil
}

// runtimeAwaitHorizon waits until the persisted event horizon covers every event of db's log, and
// fails naming the events it lacks once bound has passed. The horizon writes its row only from an
// observation, and a run's last event can come within a second of the write before it, so with no
// later event the row would stay short in some runs and not others. Each poll that finds events
// lacked sends the notification an event's insert sends (api.EventsChannel; the events_notify
// trigger, migration 0107, fires on insert alone), which wakes the event log's readers and with
// them an observation of the horizon.
func runtimeAwaitHorizon(ctx context.Context, db r4EventLogReaders, bound, poll time.Duration) error {
	start := time.Now()
	for {
		owed, err := runtimeHorizonOwed(ctx, db)
		if err != nil {
			return err
		}
		if owed == "" {
			return nil
		}
		if time.Since(start) >= bound {
			return fmt.Errorf("the event horizon did not cover the run's events within %s: %s", bound, owed)
		}
		if _, err := db.Exec(ctx, `select pg_notify($1, '')`, api.EventsChannel); err != nil {
			return fmt.Errorf("wake the event log's readers: %w", err)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("the event horizon: %w", ctx.Err())
		case <-time.After(poll):
		}
	}
}

// runtimePublishBound bounds runtimeAwaitPublished. Each event's insert wakes the outbox (the
// events_notify trigger of migration 0107 notifies dispatch_events, which the outbox listens on,
// outbox/lease.go:25 at B ccd91893 and H), whose batch waits for an undecided mention at most
// mentionPendingDelay, 2 s, and records what it published within recordTimeout, 5 s
// (outbox/publisher.go:49,55 at B ccd91893, :50,56 at H); the bound allows a second batch after one
// that fails, and a poll.
const runtimePublishBound = 2*(2*time.Second+5*time.Second) + r4EventLogResetPoll

// runtimeUnpublished names each event of db's log the outbox has not published (events.published_at
// null), with its type and the time it backs off until, or "" where it published them all.
func runtimeUnpublished(ctx context.Context, db r4FactReader) (string, error) {
	rows, err := db.Query(ctx, `select id, type, coalesce(next_attempt_at::text, '') from events where published_at is null order by id`)
	if err != nil {
		return "", fmt.Errorf("read the run's unpublished events: %w", err)
	}
	owed, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (string, error) {
		var id int64
		var kind, next string
		err := row.Scan(&id, &kind, &next)
		if next != "" {
			return fmt.Sprintf("%d (%s, backing off until %s)", id, kind, next), err
		}
		return fmt.Sprintf("%d (%s)", id, kind), err
	})
	if err != nil {
		return "", fmt.Errorf("read the run's unpublished events: %w", err)
	}
	if len(owed) == 0 {
		return "", nil
	}
	return "the outbox has not published events " + strings.Join(owed, ", "), nil
}

// runtimeAwaitPublished waits until the outbox has published every event of db's log, the end of a
// compared run's span, and fails naming each event it has not once bound has passed. It wakes
// nothing: each event's own insert woke the outbox.
func runtimeAwaitPublished(ctx context.Context, db r4FactReader, bound, poll time.Duration) error {
	start := time.Now()
	for {
		owed, err := runtimeUnpublished(ctx, db)
		if err != nil {
			return err
		}
		if owed == "" {
			return nil
		}
		if time.Since(start) >= bound {
			return fmt.Errorf("within %s, %s", bound, owed)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("the outbox's publication: %w", ctx.Err())
		case <-time.After(poll):
		}
	}
}

// captureRefusal keeps a compared run for runtimeComparison: every table of the database, and the
// run's generated values by role, which the comparison binds to the other build's. The persisted
// event horizon must still cover the run's log, and the outbox must have published each of its
// events, as the dump is read.
func (h *mergeBotRuntime) captureRefusal(name string, staging mergebot.Staging) {
	h.t.Helper()
	for _, owedOf := range []func(context.Context, r4FactReader) (string, error){runtimeHorizonOwed, runtimeUnpublished} {
		if owed, err := owedOf(h.t.Context(), h.database.Pool); err != nil {
			h.t.Fatal(err)
		} else if owed != "" {
			h.t.Fatalf("right before the dump, %s", owed)
		}
	}
	if err := storetest.WriteDatabaseDump(h.t.Context(), h.database.Pool, filepath.Join(h.trace, "tables.json"), h.startedAt); err != nil {
		h.t.Fatal(err)
	}
	commits := map[string]string{"base": h.base}
	for _, pull := range h.pulls {
		commits[fmt.Sprintf("pull-%d", pull.Number)] = pull.Head
		if pull.MergeCommit != "" {
			commits[fmt.Sprintf("squash-%d", pull.Number)] = pull.MergeCommit
		}
	}
	for i, commit := range staging.Commits {
		commits[fmt.Sprintf("staging-%d", i+1)] = commit
	}
	buildCommit := os.Getenv("MERGE_BOT_RUNTIME_SERVER_COMMIT")
	if buildCommit == "" {
		buildCommit = h.origin.Git(h.t, h.root, "rev-parse", "HEAD")
	}
	ca, err := os.ReadFile(h.broker.CAFile)
	if err != nil {
		h.t.Fatal(err)
	}
	runtimeWrite(h.t, filepath.Join(h.trace, "run.json"), runtimeJSON(h.t, map[string]any{
		"case": name, "role": os.Getenv("MERGE_BOT_RUNTIME_ROLE"), "run_id": os.Getenv("MERGE_BOT_RUNTIME_RUN_ID"),
		"commits": commits, "staging": staging.ID, "group": staging.Group,
		"github_url": h.githubURL, "worker_url": h.workerURL, "origin_url": h.origin.URL(),
		"broker_proxy_url": h.broker.ProxyURL, "broker_ca": string(ca),
		"binary": h.binary, "build_commit": buildCommit, "day": h.day, "old_claimed_at": h.heldStagingClaim,
	}))
}

// seedInactiveIntents journals the writes a live bot owes, which an inactive one must not make:
// the send of a staging's intended push through the staging worker, and merge-bot failure on the
// head of an earlier landing's merge that neither merged nor had its success reset
// (resetUnmergedChecks).
func (h *mergeBotRuntime) seedInactiveIntents() {
	t := h.t
	st := mergebotstore.New(h.database.Pool)
	earlier := uuid.Must(uuid.NewV7())
	started, err := st.StartStaging(t.Context(), mergebot.Staging{Repo: runtimeRepo, ID: earlier, Group: earlier, BaseSHA: h.base, Members: []mergebot.Member{{Number: 2, Head: h.pulls[1].Head}}})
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
	started, err = st.StartStaging(t.Context(), mergebot.Staging{Repo: runtimeRepo, ID: id, Group: id, BaseSHA: h.base, Members: []mergebot.Member{{Number: 1, Head: head}}})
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
	env := map[string]string{"DISPATCH_APP_CLIENT_ID": "Iv1.merge-bot-runtime", "DISPATCH_APP_ID": "1", "DISPATCH_APP_PEM_B64": h.pem, "DISPATCH_GITHUB_API_BASE": h.githubURL, "DISPATCH_MERGE_WINDOW_REPOS": runtimeRepo, "DISPATCH_MERGE_BOT_MODES": runtimeRepo + "=" + h.mode, "DISPATCH_MERGE_BOT_GROUP_SIZES": runtimeRepo + "=4", "DISPATCH_MERGE_BOT_STACKS": runtimeRepo, "DISPATCH_MERGE_WINDOW_WORKER_URL": h.workerURL,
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
	if !h.scenario.NoRetrySetting {
		env["DISPATCH_MERGE_BOT_RETRY_RECORD"] = "on"
	}
	h.process = startDispatchProcessWith(h.t, h.database.Pool.Config().ConnString(), dispatchOptions{NATSURL: h.nats, SigningKey: "merge-bot-runtime-signing-key", Binary: h.binary, Env: env})
	h.processes = append(h.processes, h.process)
	h.process.waitHealthy(h.t)
}

// ciPushBranches is the branch patterns ci.yaml's push trigger names, on which GitHub starts a push
// run: main's own ci.yaml at the head, with a "workflow" control's mutation applied.
func (h *mergeBotRuntime) ciPushBranches() []string {
	t := h.t
	path := ".github/workflows/ci.yaml"
	b, err := os.ReadFile(filepath.Join(h.root, path))
	if err != nil {
		t.Fatal(err)
	}
	text := string(b)
	if control, ok := runtimeControls[*mergeBotRuntimeControl]; ok && control.Component == "workflow" {
		for _, m := range control.Mutations {
			if m.File != path || strings.Count(text, m.Old) != 1 {
				t.Fatalf("control %s: %q is not one anchor of %s", *mergeBotRuntimeControl, m.Old, m.File)
			}
			text = strings.Replace(text, m.Old, m.New, 1)
		}
		runtimeWrite(t, filepath.Join(h.trace, "mutated-ci.yaml"), []byte(text))
	}
	var workflow struct {
		On struct {
			Push struct {
				Branches []string `yaml:"branches"`
			} `yaml:"push"`
		} `yaml:"on"`
	}
	if err := yaml.Unmarshal([]byte(text), &workflow); err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return workflow.On.Push.Branches
}

// pushTriggers reports whether ci.yaml's push trigger names branch: a pattern's `/**` matches every
// branch under its prefix, and any other pattern the branch itself.
func (h *mergeBotRuntime) pushTriggers(branch string) bool {
	return slices.ContainsFunc(h.pushBranches, func(pattern string) bool {
		if prefix, ok := strings.CutSuffix(pattern, "/**"); ok {
			return strings.HasPrefix(branch, prefix+"/")
		}
		return branch == pattern
	})
}
func (h *mergeBotRuntime) publishPull(p runtimePull) {
	h.publishPullAction(p, "opened")
}

func (h *mergeBotRuntime) publishPullAction(p runtimePull, action string) {
	repo := map[string]any{"full_name": runtimeRepo, "name": runtimeName, "owner": map[string]any{"login": runtimeOwner}}
	base := h.base
	for _, lower := range h.pulls {
		if p.BaseRef == fmt.Sprintf("feature-%d", lower.Number) {
			base = lower.Head
			break
		}
	}
	h.publish("pull_request", map[string]any{"action": action, "number": p.Number, "repository": repo, "pull_request": map[string]any{"number": p.Number, "state": "open", "title": h.pullTitle(p.Number), "body": h.pullBody(p.Number), "updated_at": h.day, "user": map[string]any{"login": "octocat"}, "head": map[string]any{"sha": p.Head, "ref": fmt.Sprintf("feature-%d", p.Number), "repo": repo}, "base": map[string]any{"ref": p.BaseRef, "sha": base, "repo": repo}}})
}

// publishApproval publishes alice's approval of p at its head as GitHub delivers a submitted
// review, with the id the stand-in's review list gives it (700 + its number), so the window's
// refresh reads it on that event's wake (delivery's recordWindowReview) rather than at the next
// complete pass, up to five minutes on (delivery.WindowReconcileInterval).
func (h *mergeBotRuntime) publishApproval(p runtimePull) {
	h.publish("pull_request_review", map[string]any{
		"action":       "submitted",
		"repository":   map[string]any{"full_name": runtimeRepo, "name": runtimeName, "owner": map[string]any{"login": runtimeOwner}},
		"review":       map[string]any{"id": 700 + p.Number, "state": "approved", "submitted_at": h.day.Add(-time.Hour), "commit_id": p.Head, "user": map[string]any{"login": "alice"}},
		"pull_request": map[string]any{"number": p.Number, "state": "open", "head": map[string]any{"sha": p.Head, "ref": fmt.Sprintf("feature-%d", p.Number)}, "base": map[string]any{"ref": "main"}},
	})
}

// awaitStagingClaims waits for n staging claims of the repository, each newer than the one before,
// from the one it holds now. A claim precedes each serialized staging step, so n newer claims are
// n-1 complete staging steps after the call, with no timed sleep.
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

// pullTitle includes the issue key as a mention. The body, not the title, claims the issue.
func (h *mergeBotRuntime) pullTitle(number int) string {
	if h.scenario.OneIssue {
		return fmt.Sprintf("ACME-1: Runtime member %d", number)
	}
	return fmt.Sprintf("ACME-%d: Runtime member", number)
}

func (h *mergeBotRuntime) pullBody(number int) string {
	if h.scenario.OneIssue {
		number = 1
	}
	return fmt.Sprintf("Dispatch: ACME-%d", number)
}

// listings is how many times the GitHub stand-in was asked to list a commit's check runs, whatever
// the query names (a check's name, a filter, a page): the read a results read of a check CI proves
// makes at each head it lists (githubapp.CommitCheckRuns).
func (h *mergeBotRuntime) listings() int {
	listed := 0
	for _, request := range h.recorder.all() {
		path, _, _ := strings.Cut(request.URL, "?")
		if request.Method == http.MethodGet && strings.Contains(path, "/commits/") && strings.HasSuffix(path, "/check-runs") {
			listed++
		}
	}
	return listed
}

func (h *mergeBotRuntime) publish(event string, body map[string]any) {
	h.sequence++
	id := fmt.Sprintf("runtime-%s-%d", event, h.sequence)
	// Match the JSON-decoded webhook objects the listener's normalizer receives.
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
	// A scenario can start before midnight and write its staging after it.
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
	command := exec.CommandContext(testwait.Context(h.t), bun, append([]string{filepath.Join(h.root, "packages/envoy-client/bin/dispatch.ts")}, args...)...)
	command.Dir = home
	command.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "BUN_RUNTIME_TRANSPILER_CACHE_PATH=0", "DISPATCH_STATE_DIR=" + home, "DISPATCH_HOST=omp", "DISPATCH_SESSION_ID=merge-bot-runtime", "DISPATCH_URL=" + h.process.url(""), "DISPATCH_TOKEN=" + dispatchTestAgentToken}
	code, out := h.command("dispatch", command)
	if code != 0 {
		h.t.Fatalf("dispatch %v: exit %d\n%s", args, code, out)
	}
	return out
}

// overlayFlags adds test-only instrumentation and deliberately broken controls without editing
// a shared checkout. Each replacement is unique and must match the current source exactly.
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
	replacements := map[string]string{}
	for i, m := range mutations {
		path := filepath.Join(h.root, m.File)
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
	if len(replacements) == 0 {
		return nil
	}
	overlay := filepath.Join(h.trace, "overlay.json")
	runtimeWrite(h.t, overlay, runtimeJSON(h.t, map[string]any{"Replace": replacements}))
	return []string{"-overlay", overlay}
}
