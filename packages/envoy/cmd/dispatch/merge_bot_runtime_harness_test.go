package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/githubapptest"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testcheckout"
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
}
type runtimeQueueEntry struct {
	Number      int
	Head, Group string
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
	HoldCI                    bool
	HoldStaging               bool
	Members                   int
	MissingPrivate            int
	FailedTitle               int
	Stacked                   bool
	Repo                      string
	BeforeChecks              func(*mergeBotRuntime)
	BeforePublish             func(*mergeBotRuntime)
	// Gates is the open verdict published for each member's issue, by pull-request number. A
	// scenario that publishes gates runs under DISPATCH_MERGE_BOT_GATE_ABSENT=block, the default.
	Gates map[int]bool
}
type mergeBotRuntime struct {
	t                                                                      *testing.T
	root, trace, base, work, bare, workerURL, githubURL, nats, pem, binary string
	day                                                                    time.Time
	origin                                                                 *mergewindowtest.Origin
	database                                                               *store.Store
	process                                                                *dispatchProcess
	worker                                                                 *cmdtest.Process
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
	runByRef                                                               map[string]int64
	checks                                                                 []runtimeCheck
	queue                                                                  []runtimeQueueEntry
	nextCheck                                                              int64
	dispatches                                                             int
	accepted                                                               chan struct{}
	release                                                                chan struct{}
	once                                                                   sync.Once
	ciComplete                                                             bool
	sequence                                                               int
	lastPublished                                                          uint64
	ready                                                                  chan struct{}
	commands                                                               []map[string]any
	assertions                                                             []runtimeAssertion
}
type runtimeAssertion struct {
	Name     string   `json:"name"`
	Check    string   `json:"check"`
	Controls []string `json:"controls"`
	Passed   bool     `json:"passed"`
	Observed string   `json:"observed"`
}

func (h *mergeBotRuntime) repo() string {
	if h.scenario.Repo != "" {
		return h.scenario.Repo
	}
	return runtimeRepo
}

func runtimeSource(t *testing.T) string {
	t.Helper()
	dir, err := testcheckout.Find()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Clean(filepath.Join(dir, "../../../.."))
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

func startMergeBotRuntime(t *testing.T, mode string, scenario runtimeScenario, fast bool) *mergeBotRuntime {
	t.Helper()
	h := &mergeBotRuntime{t: t, root: runtimeSource(t), mode: mode, scenario: scenario, runs: map[int64]runtimeRun{}, runByRef: map[string]int64{}, nextCheck: 5000, ciComplete: !scenario.HoldCI, ready: make(chan struct{})}
	h.visible = scenario.Members
	if h.visible == 0 {
		h.visible = 3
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
	t.Logf("runtime traces: %s (fast=%t)", h.trace, fast)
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
		runtimeWrite(t, filepath.Join(h.trace, "assertions.json"), runtimeJSON(t, map[string]any{"control": *mergeBotRuntimeControl, "scenario": scenario.Name, "fast_intervals": fast, "fast_reason": "staging holds, red verdicts, tree checks and recovery need repeated polls. Production intervals are tested separately.", "assertions": h.assertions, "controls": runtimeControls, "moved_to_ci_tree": []string{"refs: remote-cache.sh decide accepts a two-level staging ref and refuses the one-level pattern"}}))
	})
	h.origin = mergewindowtest.NewOrigin(t)
	h.work = h.origin.Clone(t)
	serverRoot := strings.TrimPrefix(h.origin.URL(), "file://")
	owner, name, ok := strings.Cut(h.repo(), "/")
	if !ok {
		t.Fatalf("invalid runtime repo %q", h.repo())
	}
	if err := os.MkdirAll(filepath.Join(serverRoot, owner), 0700); err != nil {
		t.Fatal(err)
	}
	h.bare = filepath.Join(serverRoot, owner, name+".git")
	if err := os.Symlink(filepath.Join(serverRoot, "o", "r.git"), h.bare); err != nil {
		t.Fatal(err)
	}
	h.base = h.origin.Commit(t, h.work, h.origin.SHA("main"), "runtime base", map[string]string{"pkg/one.go": "one\n", "pkg/two.go": "two\n", "pkg/three.go": "three\n", "pkg/unrelated.go": "unchanged\n", "pkg/BUILD.bazel": "# fixture package\n"})
	if scenario.Name == "held-unit" {
		h.origin.Git(t, h.bare, "update-ref", "refs/heads/main", h.base)
	}
	for i, file := range []string{"pkg/one.go", "pkg/two.go", "pkg/three.go"} {
		parent, baseRef := h.base, "main"
		if scenario.Stacked && i == 1 {
			parent, baseRef = h.pulls[0].Head, "feature-1"
		}
		head := h.origin.Commit(t, h.work, parent, fmt.Sprintf("member %d", i+1), map[string]string{file: fmt.Sprintf("changed %d\n", i+1)})
		h.pulls = append(h.pulls, runtimePull{Number: i + 1, Head: head, BaseRef: baseRef, Files: []string{file}})
	}
	if scenario.BeforeChecks != nil {
		scenario.BeforeChecks(h)
	}
	h.database = storetest.Open(t)
	if _, err := h.database.Pool.Exec(t.Context(), `create table runtime_queue_journal(action text not null)`); err != nil {
		t.Fatal(err)
	}
	if _, err := h.database.Pool.Exec(t.Context(), `insert into projects(key,name,default_assignee,default_repo) values('ACME','Runtime','alice',$1)`, h.repo()); err != nil {
		t.Fatal(err)
	}
	if _, err := h.database.Pool.Exec(t.Context(), `insert into issues(key,project_key,number,title,created_by,rank) values
		('ACME-1','ACME',1,'First member','{"kind":"user","id":"alice"}','A'),
		('ACME-2','ACME',2,'Second member','{"kind":"user","id":"alice"}','B'),
		('ACME-3','ACME',3,'Third member','{"kind":"user","id":"alice"}','C')`); err != nil {
		t.Fatal(err)
	}
	for number, open := range scenario.Gates {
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
		if p.BaseRef == "main" && p.Number != scenario.MissingPrivate {
			checks = append(checks, "private-names")
		}
		for i, check := range checks {
			conclusion := "success"
			if check == "pr-title" && p.Number == scenario.FailedTitle {
				conclusion = "failure"
			}
			if err := ci.Record(t.Context(), contracts.CIObservation{Owner: owner, Repo: name, Number: strconv.Itoa(p.Number), SHA: p.Head, CheckName: check, CheckRunID: uint64(p.Number*10 + i), Status: "completed", Conclusion: conclusion, ObservedAt: time.Now().UTC().Format(time.RFC3339Nano)}); err != nil {
				t.Fatal(err)
			}
		}
	}
	_, h.pem = githubapptest.Key(t)
	github := githubtest.Serve(t, githubtest.Spec{Handle: h.serveGitHub})
	h.githubURL = github.URL
	worker := cmdtest.BuildCommand(t, cmdtest.Command{Name: "merge-window-runtime", Dir: "../merge-window", Flags: h.overlayFlags("worker")})
	cmd := exec.Command(worker)
	cmd.Env = append(h.origin.Environment(), "PATH="+os.Getenv("PATH"), "GOMAXPROCS=4", "MERGE_WINDOW_ORIGIN="+h.origin.URL(), "MERGE_WINDOW_GIT_DIR="+t.TempDir(), "MERGE_WINDOW_LISTEN=127.0.0.1:0", "MERGE_WINDOW_PARALLEL=2")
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
		defer func() { h.workerRecorder.add(record) }()
		request, err := http.NewRequestWithContext(r.Context(), r.Method, "http://"+address+r.URL.RequestURI(), bytes.NewReader(body))
		if err != nil {
			t.Error(err)
			record.Status, record.Answer = 500, err.Error()+"\n"
			http.Error(w, err.Error(), 500)
			return
		}
		request.Header = r.Header.Clone()
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			record.Status, record.Answer = http.StatusBadGateway, err.Error()+"\n"
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer func() { _ = response.Body.Close() }()
		answer, _ := io.ReadAll(response.Body)
		record.Status, record.Answer = response.StatusCode, string(answer)
		for key, values := range response.Header {
			for _, value := range values {
				w.Header().Add(key, value)
			}
		}
		w.WriteHeader(response.StatusCode)
		_, _ = w.Write(answer)
	}})
	h.workerURL = proxy.URL
	flags := []string{"-ldflags", "-X main.buildCommit=" + h.origin.Git(t, h.root, "rev-parse", "HEAD")}
	if fast {
		flags = append(flags, "-tags", "merge_bot_runtime_fast")
	}
	flags = append(flags, h.overlayFlags("server")...)
	h.binary = cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-dispatch-merge-bot-runtime", Flags: flags})
	// Resume a real pacing claim so the startup's empty window snapshot cannot consume
	// the first staging poll. This changes no interval or transition in the executable.
	claimAge := 61 * time.Second
	if fast {
		claimAge = time.Second
	}
	if _, err := h.database.Pool.Exec(t.Context(), `insert into merge_bot_staging_claims(repo,claimed_at) values($1,now()-$2::bigint*interval '1 microsecond')`, h.repo(), claimAge.Microseconds()); err != nil {
		t.Fatal(err)
	}
	h.startServer()
	if scenario.BeforePublish != nil {
		scenario.BeforePublish(h)
	}
	publisher, err := bus.Connect([]string{h.nats})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(publisher.Close)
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
	return h
}

func (h *mergeBotRuntime) seedInactiveIntents() {
	t := h.t
	st := mergebotstore.New(h.database.Pool)
	id := uuid.Must(uuid.NewV7())
	head := h.pulls[0].Head
	tree := h.origin.Git(t, h.bare, "rev-parse", head+"^{tree}")
	started, err := st.StartStaging(t.Context(), mergebot.Staging{Repo: runtimeRepo, ID: id, Group: id, BaseSHA: h.base, Members: []mergebot.Member{{Number: 1, Head: head}}})
	if err != nil || !started {
		t.Fatalf("seed inactive staging: %t %v", started, err)
	}
	if built, err := st.RecordStagingBuild(t.Context(), runtimeRepo, id, head, tree, []string{head}); err != nil || !built {
		t.Fatalf("seed inactive build: %t %v", built, err)
	}
	if intended, err := st.IntendPush(t.Context(), runtimeRepo, id, 0, 0, mergebot.StagingPush{N: 1, Ref: "automation/merge-bot/" + id.String() + "/1", Reason: mergebot.PushFirst}); err != nil || !intended {
		t.Fatalf("seed inactive push: %t %v", intended, err)
	}
	for i, state := range []string{"post_intended", "ci_intended"} {
		_, err := h.database.Pool.Exec(t.Context(), `insert into merge_bot_tree_checks
			(repo,id,kind,head_sha,head_ref,base_sha,verdict,state,check_run)
			values ($1,$2,'merge_group',$3,$4,$5,'runs_ci',$6,$7)`,
			runtimeRepo, fmt.Sprintf("019404f0-0000-7000-8000-%012d", i+2), h.pulls[i].Head,
			fmt.Sprintf("refs/heads/gh-readonly-queue/main/pr-%d-%s", i+1, h.base), h.base, state, 9000+i)
		if err != nil {
			t.Fatal(err)
		}
	}
}
func (h *mergeBotRuntime) startServer() {
	env := map[string]string{"DISPATCH_APP_CLIENT_ID": "Iv1.merge-bot-runtime", "DISPATCH_APP_ID": "1", "DISPATCH_APP_PEM_B64": h.pem, "DISPATCH_GITHUB_API_BASE": h.githubURL, "DISPATCH_MERGE_WINDOW_REPOS": h.repo(), "DISPATCH_MERGE_BOT_MODES": h.repo() + "=" + h.mode, "DISPATCH_MERGE_BOT_GROUP_SIZES": h.repo() + "=4", "DISPATCH_MERGE_WINDOW_WORKER_URL": h.workerURL, "DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL": "1s", "DISPATCH_TEST_CI_RECONCILE_INTERVAL": "1h"}
	// A scenario without published gates has no Legion daemon to publish them.
	env["DISPATCH_MERGE_BOT_GATE_ABSENT"] = "allow"
	if h.scenario.Gates != nil {
		env["DISPATCH_MERGE_BOT_GATE_ABSENT"] = "block"
	}
	env["GOMAXPROCS"] = "4"
	if strings.HasPrefix(h.scenario.Name, "dispatch-") {
		env["DISPATCH_MERGE_BOT_CI"] = "dispatch"
	}
	if !h.scenario.NoRetrySetting {
		env["DISPATCH_MERGE_BOT_RETRY_RECORD"] = "on"
	}
	h.process = startDispatchProcessWith(h.t, h.database.Pool.Config().ConnString(), dispatchOptions{NATSURL: h.nats, SigningKey: "merge-bot-runtime-signing-key", Binary: h.binary, Env: env})
	h.processes = append(h.processes, h.process)
	h.process.waitHealthy(h.t)
}
func (h *mergeBotRuntime) publishPull(p runtimePull) {
	h.publishPullAction(p, "opened")
}

func (h *mergeBotRuntime) publishPullAction(p runtimePull, action string) {
	owner, name, _ := strings.Cut(h.repo(), "/")
	repo := map[string]any{"full_name": h.repo(), "name": name, "owner": map[string]any{"login": owner}}
	base := h.base
	for _, lower := range h.pulls {
		if p.BaseRef == fmt.Sprintf("feature-%d", lower.Number) {
			base = lower.Head
			break
		}
	}
	h.publish("pull_request", map[string]any{"action": action, "number": p.Number, "repository": repo, "pull_request": map[string]any{"number": p.Number, "state": "open", "title": fmt.Sprintf("ACME-%d: Runtime member", p.Number), "body": "", "user": map[string]any{"login": "octocat"}, "head": map[string]any{"sha": p.Head, "ref": fmt.Sprintf("feature-%d", p.Number), "repo": repo}, "base": map[string]any{"ref": p.BaseRef, "sha": base, "repo": repo}}})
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
	rows, err := mergebotstore.New(h.database.Pool).DayStagings(h.t.Context(), h.repo(), h.day)
	if err != nil {
		h.t.Fatal(err)
	}
	// A scenario can start before midnight and write its staging after it.
	today := time.Now().UTC().Truncate(24 * time.Hour)
	if !today.Equal(h.day) {
		current, err := mergebotstore.New(h.database.Pool).DayStagings(h.t.Context(), h.repo(), today)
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
	bun, err := exec.LookPath("bun")
	if err != nil {
		h.t.Fatal(err)
	}
	// Resolve mise's shim before the child is given a home with no tool configuration.
	if strings.Contains(bun, "shims") {
		c := exec.Command("mise", "which", "bun")
		out, err := c.Output()
		if err != nil {
			h.t.Fatal(err)
		}
		bun = strings.TrimSpace(string(out))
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

// refreshRuns observes only refs actually pushed to the bare origin, never the bot's journal.
func (h *mergeBotRuntime) refreshRuns() {
	command := exec.Command("git", "--git-dir="+h.bare, "for-each-ref", "--format=%(objectname) %(refname:strip=2)", "refs/heads/automation/merge-bot/")
	command.Env = h.origin.Environment()
	out, err := command.Output()
	if err != nil {
		return
	}
	for line := range strings.SplitSeq(strings.TrimSpace(string(out)), "\n") {
		f := strings.Fields(line)
		if len(f) != 2 {
			continue
		}
		parts := strings.Split(f[1], "/")
		if len(parts) != 4 {
			continue
		}
		n, _ := strconv.Atoi(parts[3])
		if _, ok := h.runByRef[f[1]]; ok {
			continue
		}
		id := int64(101 + len(h.runByRef))
		h.runByRef[f[1]] = id
		branch := f[1]
		if h.scenario.Scratch {
			branch = "scratch/x"
		}
		run := runtimeRun{ID: id, SHA: f[0], Branch: branch, Event: "push", Status: "completed", Conclusion: "success", Attempt: 1, Push: n}
		if h.scenario.HoldStaging && !h.ciComplete {
			run.Status, run.Conclusion = "in_progress", ""
		}
		if h.scenario.Failure != "" && n == 1 {
			run.Conclusion = "failure"
		}
		if h.scenario.Cancel || h.scenario.FailFast {
			run.Conclusion = "failure"
		}
		if h.scenario.ReRun {
			run.Attempt = 2
		}
		h.runs[id] = run
	}
}
func (h *mergeBotRuntime) runJSON(run runtimeRun, attemptOne bool) map[string]any {
	attempt := run.Attempt
	if attemptOne {
		attempt = 1
	}
	started := h.day.Add(2 * time.Hour)
	if attempt > 1 {
		started = started.Add(time.Hour)
	}
	conclusion := run.Conclusion
	if attempt > 1 && h.scenario.Failure != "" {
		conclusion = "success"
	}
	path := ".github/workflows/ci.yaml"
	if run.ID == 900 {
		path = ".github/workflows/ci-main-record.yaml"
	}
	return map[string]any{"id": run.ID, "run_attempt": attempt, "head_sha": run.SHA, "head_branch": run.Branch, "event": run.Event, "display_title": run.Title, "path": path, "status": run.Status, "conclusion": conclusion, "run_started_at": started, "created_at": started, "updated_at": started.Add(time.Minute), "head_repository": map[string]any{"full_name": h.repo()}, "html_url": fmt.Sprintf("https://github.com/%s/actions/runs/%d", h.repo(), run.ID)}
}
func (h *mergeBotRuntime) jobs(run runtimeRun) []any {
	jobs := []any{}
	for i, name := range h.jobNames {
		status, conclusion := "completed", "success"
		step := "Complete job"
		if strings.HasPrefix(name, "test-") {
			step = mergebot.FailedTargetsStep
		}
		if run.Event == "workflow_dispatch" {
			switch name {
			case "ci-ok (staging)":
				name = "ci-ok (dispatch)"
			case "pr-title (staging)":
				name = "pr-title (dispatch)"
			case "private-names (staging)":
				continue
			}
		}
		if run.Event == "workflow_dispatch" && strings.HasPrefix(h.scenario.Name, "dispatch-") && h.scenario.Failure != "" && name == "ci-ok (dispatch)" {
			conclusion = "failure"
		}
		if run.Event == "workflow_dispatch" && !h.ciComplete {
			status, conclusion = "in_progress", ""
		}
		if run.Event == "push" {
			if h.scenario.HoldStaging && !h.ciComplete {
				status, conclusion = "in_progress", ""
			}
			if (h.scenario.Failure != "" && run.Push == 1) || (h.scenario.Cancel || h.scenario.FailFast) {
				if name == "ci-ok (staging)" || name == "test-x86_64 (2)" {
					conclusion = "failure"
				}
			}
			if h.scenario.Cancel || h.scenario.FailFast {
				if name == "test-x86_64 (2)" {
					if h.scenario.Cancel {
						conclusion = "cancelled"
					} else {
						step = "Set up runner"
					}
				}
				if name == "test-browser (1)" {
					conclusion = "cancelled"
				}
			}
		}
		job := map[string]any{"id": run.ID*100 + int64(i), "name": name, "head_sha": run.SHA, "check_run_url": fmt.Sprintf("%s/repos/%s/check-runs/%d", h.githubURL, h.repo(), run.ID*100+int64(i)), "status": status, "conclusion": conclusion, "completed_at": h.day.Add(3 * time.Hour), "steps": []any{map[string]any{"name": step, "status": status, "conclusion": conclusion}}}
		jobs = append(jobs, job)
	}
	return jobs
}
func (h *mergeBotRuntime) artifact(run runtimeRun) (int64, string, []byte) {
	if run.ID == 900 {
		b, err := os.ReadFile(filepath.Join(h.root, "packages/envoy/internal/dispatch/mergebot/testdata/main-record.json"))
		if err != nil {
			panic(err)
		}
		var record map[string]any
		if err := json.Unmarshal(b, &record); err != nil {
			panic(err)
		}
		record["repository"] = h.repo()
		record["read_from"] = h.day.Add(-24 * time.Hour)
		record["read_through"] = h.day.Add(time.Hour)
		record["complete"] = true
		record["confirmed_flaky"] = []any{map[string]any{"target": "//pkg:x_test", "input_key": runtimeInputKey, "main_commit": h.base, "excluded_runs": []int64{1, 2}, "confirmation": map[string]any{"at": h.day.Add(time.Hour), "run": 4, "attempt": 1}, "failed": map[string]any{"run": 1, "attempt": 1}, "passed": map[string]any{"run": 2, "attempt": 1}}}
		if !h.scenario.Retry {
			record["confirmed_flaky"] = []any{}
		}
		data, _ := json.Marshal(record)
		return 900, "main-record", runtimeZip("main-record.json", data)
	}
	if run.Push == 1 && h.scenario.Failure != "" && h.scenario.Failure != "missing" {
		inputs := []string{"pkg/BUILD.bazel", "pkg/one.go"}
		if h.scenario.Failure == "two" {
			inputs = append(inputs, "pkg/two.go")
		}
		if h.scenario.Failure == "unrelated" || h.scenario.Failure == "incomplete" {
			inputs = []string{"pkg/BUILD.bazel", "pkg/unrelated.go"}
		}
		data, _ := json.Marshal(mergebot.FailedTargetsFile{Version: 1, Complete: h.scenario.Failure != "incomplete", GlobalNames: []string{"MODULE.bazel"}, GlobalDirs: []string{}, Packages: []string{"pkg"}, Targets: []mergebot.FailedTarget{{Label: "//pkg:x_test", Status: "FAILED", Inputs: inputs, FailedInputKeys: []string{runtimeInputKey}}}})
		return run.ID * 100, "bazel-failed-" + strconv.FormatInt(run.ID*100+4, 10), runtimeZip("failed-targets.json", data)
	}
	if run.Push > 1 && h.scenario.Retry {
		key := runtimeInputKey
		if h.scenario.WrongKey {
			key = strings.Repeat("b", 64)
		}
		data, _ := json.Marshal(map[string]any{"version": 1, "complete": true, "targets": []any{map[string]any{"label": "//pkg:x_test", "status": "PASSED", "spawns": []any{map[string]any{"key": key, "cache_hit": h.scenario.CacheHit}}}}})
		return run.ID * 100, "bazel-executed-" + strconv.FormatInt(run.ID*100+4, 10), runtimeZip("executed-targets.json", data)
	}
	return 0, "", nil
}

func (h *mergeBotRuntime) serveGitHub(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	if r.URL.Path == "/graphql" && bytes.Contains(body, []byte("mergeQueue")) {
		select {
		case <-h.ready:
		case <-r.Context().Done():
			return
		}
	}
	h.mu.Lock()
	h.refreshRuns()
	status, answer := h.githubAnswer(w, r, body)
	accepted, release := h.accepted, h.release
	h.mu.Unlock()
	record := runtimeHTTP{At: time.Now().UTC(), Method: r.Method, URL: r.URL.RequestURI(), Bearer: r.Header.Get("Authorization"), Body: string(body), Status: status}
	if utf8.Valid(answer) {
		record.Answer = string(answer)
	} else {
		record.AnswerBytes = answer
	}
	h.recorder.add(record)
	if status == 0 {
		githubtest.Unexpected(h.t, w, r)
		return
	}
	if strings.HasSuffix(r.URL.Path, "/zip") {
		w.Header().Set("Location", h.githubURL+"/download/"+strings.Split(r.URL.Path, "/")[len(strings.Split(r.URL.Path, "/"))-2])
	}
	if accepted != nil && r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/dispatches") {
		h.once.Do(func() { close(accepted) })
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
	}
	w.WriteHeader(status)
	_, _ = w.Write(answer)
}
func (h *mergeBotRuntime) githubAnswer(w http.ResponseWriter, r *http.Request, body []byte) (int, []byte) {
	encode := func(v any) (int, []byte) { b, _ := json.Marshal(v); return 200, b }
	path := r.URL.Path
	path = strings.Replace(path, "/repos/"+h.repo(), runtimeRepoPath, 1)
	method := r.Method
	permissions := map[string]string{"checks": "write", "contents": "write", "actions": "write", "metadata": "read", "pull_requests": "write", "merge_queues": "read"}
	switch {
	case path == "/app/installations" || path == "/app/hook/deliveries":
		return encode([]any{})
	case path == "/app":
		return encode(map[string]any{"id": 1, "slug": "runtime"})
	case path == runtimeRepoPath+"/installation" || path == "/app/installations/1":
		return encode(map[string]any{"id": 1, "permissions": permissions})
	case path == runtimeRepoPath:
		return encode(map[string]any{"id": 1, "full_name": h.repo(), "default_branch": "main", "archived": false})
	case path == "/app/installations/1/access_tokens":
		var grant struct {
			Permissions map[string]string `json:"permissions"`
		}
		_ = json.Unmarshal(body, &grant)
		token := "ghs_runtime_app"
		if grant.Permissions["contents"] == "write" {
			token = "ghs_runtime_push"
		}
		b, _ := json.Marshal(map[string]any{"token": token, "expires_at": time.Now().UTC().Add(time.Hour), "permissions": grant.Permissions, "repositories": []any{map[string]any{"id": 1, "full_name": h.repo()}}})
		return 201, b
	case path == "/graphql":
		return h.graphQL(body)
	case path == runtimeRepoPath+"/rules/branches/main":
		return encode([]any{map[string]any{"type": "required_status_checks", "parameters": map[string]any{"required_status_checks": []any{map[string]any{"context": "ci-ok"}, map[string]any{"context": "pr-title"}, map[string]any{"context": "private-names"}}}}})
	case strings.HasPrefix(path, runtimeRepoPath+"/git/commits/"):
		sha := strings.TrimPrefix(path, runtimeRepoPath+"/git/commits/")
		command := exec.Command("git", "--git-dir="+h.bare, "rev-parse", sha+"^{tree}")
		command.Env = h.origin.Environment()
		b, err := command.Output()
		if err != nil {
			return 404, []byte(`{}`)
		}
		return encode(map[string]any{"sha": sha, "tree": map[string]any{"sha": strings.TrimSpace(string(b))}})
	case method == "POST" && path == runtimeRepoPath+"/check-runs":
		var check runtimeCheck
		_ = json.Unmarshal(body, &check)
		h.nextCheck++
		check.ID = h.nextCheck
		check.App.ID = 1
		h.checks = append(h.checks, check)
		b, _ := json.Marshal(check)
		return 201, b
	case method == "GET" && strings.HasPrefix(path, runtimeRepoPath+"/check-runs/") && strings.HasSuffix(path, "/annotations"):
		return encode([]any{})
	case method == "PATCH" && strings.HasPrefix(path, runtimeRepoPath+"/check-runs/"):
		id, _ := strconv.ParseInt(path[strings.LastIndex(path, "/")+1:], 10, 64)
		var patch runtimeCheck
		_ = json.Unmarshal(body, &patch)
		for i := range h.checks {
			if h.checks[i].ID == id {
				h.checks[i].Status = patch.Status
				h.checks[i].Conclusion = patch.Conclusion
				return encode(h.checks[i])
			}
		}
		return 404, []byte(`{}`)
	case strings.HasPrefix(path, runtimeRepoPath+"/commits/") && strings.HasSuffix(path, "/check-runs"):
		sha := strings.TrimSuffix(strings.TrimPrefix(path, runtimeRepoPath+"/commits/"), "/check-runs")
		checks := []runtimeCheck{}
		for _, c := range h.checks {
			if c.Head == sha && (r.URL.Query().Get("check_name") == "" || r.URL.Query().Get("check_name") == c.Name) {
				checks = append(checks, c)
			}
		}
		return encode(map[string]any{"total_count": len(checks), "check_runs": checks})
	case method == "POST" && path == runtimeRepoPath+"/actions/workflows/ci.yaml/dispatches":
		var dispatch struct {
			Ref    string            `json:"ref"`
			Inputs map[string]string `json:"inputs"`
		}
		_ = json.Unmarshal(body, &dispatch)
		h.dispatches++
		sha := ""
		for _, q := range h.queue {
			if strings.Contains(dispatch.Ref, fmt.Sprintf("/pr-%d-", q.Number)) {
				sha = q.Group
			}
		}
		if dispatch.Inputs["merge-bot-staging"] == "true" {
			command := exec.Command("git", "--git-dir="+h.bare, "rev-parse", "refs/heads/"+strings.TrimPrefix(dispatch.Ref, "refs/heads/"))
			command.Env = h.origin.Environment()
			b, err := command.Output()
			if err != nil {
				return http.StatusBadRequest, []byte(`{"message":"unknown staging ref"}`)
			}
			sha = strings.TrimSpace(string(b))
		}
		id := int64(800 + h.dispatches)
		status, conclusion := "completed", "success"
		if dispatch.Inputs["merge-bot-staging"] == "true" && h.scenario.Failure != "" {
			conclusion = "failure"
		}
		if !h.ciComplete {
			status, conclusion = "in_progress", ""
		}
		h.runs[id] = runtimeRun{ID: id, SHA: sha, Branch: strings.TrimPrefix(dispatch.Ref, "refs/heads/"), Event: "workflow_dispatch", Title: "merge-bot check " + dispatch.Inputs["merge-bot-intent"], Status: status, Conclusion: conclusion, Attempt: 1}
		if dispatch.Inputs["merge-bot-staging"] == "true" {
			return encode(map[string]any{"workflow_run_id": id})
		}
		return 204, nil
	case strings.HasSuffix(path, "/cancel") && method == "POST":
		parts := strings.Split(path, "/")
		id, _ := strconv.ParseInt(parts[len(parts)-2], 10, 64)
		if run, ok := h.runs[id]; ok {
			run.Status, run.Conclusion = "completed", "cancelled"
			h.runs[id] = run
		}
		return 202, []byte(`{}`)
	case path == runtimeRepoPath+"/actions/workflows/ci.yaml/runs":
		runs := []any{}
		for _, id := range sortedRuntimeRunIDs(h.runs) {
			run := h.runs[id]
			if (r.URL.Query().Get("head_sha") == "" || run.SHA == r.URL.Query().Get("head_sha")) && (r.URL.Query().Get("event") == "" || run.Event == r.URL.Query().Get("event")) {
				runs = append(runs, h.runJSON(run, false))
			}
		}
		return encode(map[string]any{"total_count": len(runs), "workflow_runs": runs})
	case path == runtimeRepoPath+"/actions/artifacts":
		run := runtimeRun{ID: 900, SHA: h.base, Branch: "main", Event: "workflow_dispatch", Status: "completed", Conclusion: "success", Attempt: 1}
		h.runs[900] = run
		id, name, zipped := h.artifact(run)
		return encode(map[string]any{"total_count": 1, "artifacts": []any{h.artifactJSON(id, name, zipped, 900)}})
	case strings.HasPrefix(path, runtimeRepoPath+"/actions/artifacts/") && strings.HasSuffix(path, "/zip"):
		return 302, nil
	case strings.HasPrefix(path, "/download/"):
		id, _ := strconv.ParseInt(strings.TrimPrefix(path, "/download/"), 10, 64)
		for _, run := range h.runs {
			aid, _, b := h.artifact(run)
			if aid == id {
				return 200, b
			}
		}
		return 404, []byte(`{}`)
	case strings.HasPrefix(path, runtimeRepoPath+"/actions/runs/"):
		parts := strings.Split(strings.TrimPrefix(path, runtimeRepoPath+"/actions/runs/"), "/")
		id, _ := strconv.ParseInt(parts[0], 10, 64)
		run, ok := h.runs[id]
		if !ok {
			return 404, []byte(`{}`)
		}
		if parts[len(parts)-1] == "jobs" {
			jobs := h.jobs(run)
			if len(parts) > 2 && parts[1] == "attempts" && parts[2] != "1" && h.scenario.Failure != "" {
				for _, job := range jobs {
					item := job.(map[string]any)
					item["status"], item["conclusion"] = "completed", "success"
					for _, step := range item["steps"].([]any) {
						step.(map[string]any)["conclusion"] = "success"
					}
				}
			}
			return encode(map[string]any{"total_count": len(jobs), "jobs": jobs})
		}
		if parts[len(parts)-1] == "artifacts" {
			id, name, b := h.artifact(run)
			artifacts := []any{}
			if id != 0 {
				artifacts = append(artifacts, h.artifactJSON(id, name, b, run.ID))
			}
			return encode(map[string]any{"total_count": len(artifacts), "artifacts": artifacts})
		}
		return encode(h.runJSON(run, len(parts) > 2 && parts[1] == "attempts" && parts[2] == "1"))
	case strings.HasPrefix(path, runtimeRepoPath+"/pulls/"):
		parts := strings.Split(strings.TrimPrefix(path, runtimeRepoPath+"/pulls/"), "/")
		if len(parts) > 1 && (len(parts) != 2 || (parts[1] != "files" && parts[1] != "commits")) {
			h.t.Logf("unmodeled runtime GitHub pull subpath: %s %s", method, r.URL.RequestURI())
			return http.StatusNotFound, []byte("unmodeled runtime GitHub pull subpath: " + r.URL.RequestURI())
		}
		number, _ := strconv.Atoi(parts[0])
		for _, p := range h.pulls {
			if p.Number != number {
				continue
			}
			if len(parts) == 2 && parts[1] == "commits" && method == http.MethodGet {
				perPage, page := 30, 1
				var err error
				if raw := r.URL.Query().Get("per_page"); raw != "" {
					perPage, err = strconv.Atoi(raw)
					if err != nil || perPage < 1 || perPage > 100 {
						return http.StatusBadRequest, []byte("invalid per_page: " + r.URL.RequestURI())
					}
				}
				if raw := r.URL.Query().Get("page"); raw != "" {
					page, err = strconv.Atoi(raw)
					if err != nil || page < 1 {
						return http.StatusBadRequest, []byte("invalid page: " + r.URL.RequestURI())
					}
				}
				command := exec.CommandContext(r.Context(), "git", "--git-dir="+h.bare, "log", "--reverse", "--format=%H%x00%B%x00", h.base+".."+p.Head)
				command.Env = h.origin.Environment()
				output, err := command.Output()
				if err != nil {
					h.t.Errorf("read fixture commits for pull %d: %v", number, err)
					return http.StatusInternalServerError, []byte("cannot read fixture commits")
				}
				fields := strings.Split(string(output), "\x00")
				commits := make([]any, 0, len(fields)/2)
				for i := 0; i+1 < len(fields); i += 2 {
					commits = append(commits, map[string]any{"sha": strings.TrimSpace(fields[i]), "commit": map[string]any{"message": fields[i+1]}})
				}
				start := len(commits)
				if page-1 <= len(commits)/perPage {
					start = (page - 1) * perPage
				}
				end := min(start+perPage, len(commits))
				if end < len(commits) {
					next := *r.URL
					query := next.Query()
					query.Set("page", strconv.Itoa(page+1))
					next.RawQuery = query.Encode()
					w.Header().Set("Link", fmt.Sprintf("<http://%s%s>; rel=\"next\"", r.Host, next.RequestURI()))
				}
				return encode(commits[start:end])
			}
			if len(parts) == 2 && parts[1] == "files" && method == http.MethodGet {
				files := []any{}
				for _, f := range p.Files {
					files = append(files, map[string]any{"filename": f, "status": "modified"})
				}
				return encode(files)
			}
			if len(parts) != 1 {
				h.t.Logf("unmodeled runtime GitHub pull subpath: %s %s", method, r.URL.RequestURI())
				return http.StatusNotFound, []byte("unmodeled runtime GitHub pull subpath: " + r.URL.RequestURI())
			}
			head := p.Head
			if h.scenario.Failure == "stale" {
				head = strings.Repeat("f", 40)
			}
			return encode(map[string]any{"number": number, "title": fmt.Sprintf("ACME-%d: Runtime member", number), "body": "", "state": "open", "user": map[string]any{"login": "octocat"}, "changed_files": len(p.Files), "head": map[string]any{"sha": head, "ref": fmt.Sprintf("feature-%d", number), "repo": map[string]any{"full_name": h.repo()}}, "base": map[string]any{"ref": p.BaseRef, "repo": map[string]any{"full_name": h.repo(), "archived": false}}})
		}
	}
	return 0, nil
}
func sortedRuntimeRunIDs(runs map[int64]runtimeRun) []int64 {
	ids := make([]int64, 0, len(runs))
	for id := range runs {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}
func (h *mergeBotRuntime) artifactJSON(id int64, name string, b []byte, run int64) map[string]any {
	return map[string]any{"id": id, "name": name, "created_at": h.day.Add(90 * time.Minute), "size_in_bytes": len(b), "digest": fmt.Sprintf("sha256:%x", sha256.Sum256(b)), "workflow_run": map[string]any{"id": run}}
}
func (h *mergeBotRuntime) graphQL(body []byte) (int, []byte) {
	var request struct {
		Query     string
		Variables map[string]any
	}
	_ = json.Unmarshal(body, &request)
	data := map[string]any{"rateLimit": map[string]any{"cost": 1}}
	repository := map[string]any{"nameWithOwner": h.repo()}
	data["repository"] = repository
	page := map[string]any{"hasNextPage": false, "endCursor": nil}
	pull := func(p runtimePull) any {
		review := map[string]any{"databaseId": 700 + p.Number, "state": "APPROVED", "submittedAt": h.day.Add(-time.Hour), "author": map[string]any{"login": "alice"}, "commit": map[string]any{"oid": p.Head}, "authorCanPushToRepository": true}
		var stack any
		if h.scenario.Stacked && (p.Number == 1 || p.Number == 2) {
			stack = map[string]any{"number": 1, "baseRefName": "main"}
		}
		queued := slices.ContainsFunc(h.queue, func(e runtimeQueueEntry) bool { return e.Number == p.Number })
		return map[string]any{"id": fmt.Sprintf("PR_%d", p.Number), "number": p.Number, "state": "OPEN", "merged": false, "updatedAt": h.day, "headRefOid": p.Head, "headRefName": fmt.Sprintf("feature-%d", p.Number), "baseRefName": p.BaseRef, "isCrossRepository": false, "isDraft": false, "isInMergeQueue": queued, "mergeable": "MERGEABLE", "stack": stack, "latestOpinionatedReviews": map[string]any{"pageInfo": page, "nodes": []any{review}}, "reviews": map[string]any{"pageInfo": page, "nodes": []any{review}}, "labels": map[string]any{"nodes": []any{}}}
	}
	switch {
	case strings.Contains(request.Query, "enqueuePullRequest") || strings.Contains(request.Query, "dequeuePullRequest"):
		node, _ := request.Variables["id"].(string)
		intent, _ := request.Variables["intent"].(string)
		number, err := strconv.Atoi(strings.TrimPrefix(node, "PR_"))
		if err != nil || intent == "" {
			return http.StatusOK, []byte(`{"errors":[{"message":"invalid queue mutation"}]}`)
		}
		for _, p := range h.pulls[:h.visible] {
			if p.Number != number {
				continue
			}
			if strings.Contains(request.Query, "enqueuePullRequest") {
				if request.Variables["head"] != p.Head || p.BaseRef != "main" || slices.ContainsFunc(h.queue, func(e runtimeQueueEntry) bool { return e.Number == number }) {
					return http.StatusOK, []byte(`{"errors":[{"message":"head, base or queue mismatch"}]}`)
				}
				h.queue = append(h.queue, runtimeQueueEntry{Number: number, Head: p.Head})
				entry := map[string]any{"position": len(h.queue), "pullRequest": map[string]any{"id": node, "number": number, "headRefOid": p.Head}}
				data = map[string]any{"enqueuePullRequest": map[string]any{"clientMutationId": intent, "mergeQueueEntry": entry}}
			} else {
				index := slices.IndexFunc(h.queue, func(e runtimeQueueEntry) bool { return e.Number == number })
				if index < 0 {
					return http.StatusOK, []byte(`{"errors":[{"message":"not queued"}]}`)
				}
				entry := map[string]any{"position": index + 1, "pullRequest": map[string]any{"id": node, "number": number, "headRefOid": h.queue[index].Head}}
				h.queue = slices.Delete(h.queue, index, index+1)
				data = map[string]any{"dequeuePullRequest": map[string]any{"clientMutationId": intent, "mergeQueueEntry": entry}}
			}
			encoded, _ := json.Marshal(map[string]any{"data": data})
			return http.StatusOK, encoded
		}
		return http.StatusOK, []byte(`{"errors":[{"message":"pull request not found"}]}`)
	case strings.Contains(request.Query, "mergeQueue"):
		nodes := []any{}
		for i, q := range h.queue {
			state := "QUEUED"
			var commit any
			if q.Group != "" {
				state, commit = "AWAITING_CHECKS", map[string]any{"oid": q.Group}
			}
			nodes = append(nodes, map[string]any{"position": i + 1, "state": state, "headCommit": commit, "pullRequest": map[string]any{"number": q.Number, "headRefOid": q.Head}})
		}
		repository["defaultBranchRef"] = map[string]any{"name": "main", "target": map[string]any{"oid": h.base}}
		repository["mergeQueue"] = map[string]any{"entries": map[string]any{"pageInfo": page, "nodes": nodes}}
	case strings.Contains(request.Query, "pullRequests(states:OPEN"):
		nodes := []any{}
		for _, p := range h.pulls[:h.visible] {
			nodes = append(nodes, pull(p))
		}
		repository["pullRequests"] = map[string]any{"pageInfo": page, "nodes": nodes}
	case strings.Contains(request.Query, "pullRequest("):
		for key, value := range request.Variables {
			number, ok := value.(float64)
			if !ok {
				continue
			}
			alias := "p" + strings.TrimPrefix(key, "n")
			for _, p := range h.pulls {
				if p.Number == int(number) {
					repository[alias] = pull(p)
					repository["pullRequest"] = pull(p)
				}
			}
		}
	default:
		return 0, nil
	}
	b, _ := json.Marshal(map[string]any{"data": data})
	return 200, b
}

// overlayFlags builds deliberately broken real processes without editing a shared checkout.
// Each replacement is unique and must match the current source exactly.
func (h *mergeBotRuntime) overlayFlags(component string) []string {
	if *mergeBotRuntimeControl == "" {
		return nil
	}
	control, ok := runtimeControls[*mergeBotRuntimeControl]
	if !ok {
		h.t.Fatalf("unknown -control %q", *mergeBotRuntimeControl)
	}
	if control.Component != component {
		return nil
	}
	replacements := map[string]string{}
	for i, m := range control.Mutations {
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

func TestMergeBotRuntimeGitHubPullCommitPagesAndUnknownSubpaths(t *testing.T) {
	t.Parallel()
	origin := mergewindowtest.NewOrigin(t)
	work := origin.Clone(t)
	base := origin.SHA("main")
	first := origin.Commit(t, work, base, "ACME-1: first fixture change", map[string]string{"first.go": "first\n"})
	head := origin.Commit(t, work, first, "ACME-1: second fixture change", map[string]string{"second.go": "second\n"})
	h := &mergeBotRuntime{
		t: t, origin: origin, base: base,
		bare:  filepath.Join(strings.TrimPrefix(origin.URL(), "file://"), "o", "r.git"),
		pulls: []runtimePull{{Number: 1, Head: head, BaseRef: "main"}},
	}
	type commitRow struct {
		SHA    string `json:"sha"`
		Commit struct {
			Message string `json:"message"`
		} `json:"commit"`
	}
	for i, want := range []struct{ sha, message string }{
		{first, "ACME-1: first fixture change\n"},
		{head, "ACME-1: second fixture change\n"},
	} {
		r := httptest.NewRequest(http.MethodGet, fmt.Sprintf("http://fixture%s/pulls/1/commits?per_page=1&page=%d", runtimeRepoPath, i+1), nil)
		w := httptest.NewRecorder()
		status, body := h.githubAnswer(w, r, nil)
		var got []commitRow
		if err := json.Unmarshal(body, &got); err != nil || status != http.StatusOK || len(got) != 1 || got[0].SHA != want.sha || got[0].Commit.Message != want.message {
			t.Fatalf("commit page %d does not reflect real git: status=%d body=%s err=%v", i+1, status, body, err)
		}
		if next := w.Header().Get("Link"); (i == 0 && !strings.Contains(next, "page=2")) || (i == 1 && next != "") {
			t.Fatalf("commit page %d Link=%q", i+1, next)
		}
	}
	for _, page := range []string{"3", strconv.Itoa(int(^uint(0) >> 1))} {
		r := httptest.NewRequest(http.MethodGet, "http://fixture"+runtimeRepoPath+"/pulls/1/commits?per_page=1&page="+page, nil)
		w := httptest.NewRecorder()
		status, body := h.githubAnswer(w, r, nil)
		if status != http.StatusOK || string(body) != "[]" || w.Header().Get("Link") != "" {
			t.Fatalf("past-end commit page returned invented work: status=%d body=%s", status, body)
		}
	}
	for _, subpath := range []string{"reviews", "files/unmodeled", "commits/unmodeled"} {
		r := httptest.NewRequest(http.MethodGet, "http://fixture"+runtimeRepoPath+"/pulls/1/"+subpath, nil)
		status, body := h.githubAnswer(httptest.NewRecorder(), r, nil)
		if status != http.StatusNotFound || !strings.Contains(string(body), r.URL.RequestURI()) {
			t.Fatalf("unknown pull subpath masqueraded as a pull: status=%d body=%s", status, body)
		}
	}
}

// The stand-in models one GitHub enqueue whichever repository a scenario names: it takes a valid
// entry, answering the pull request's node id, and refuses a member already in the queue and a
// member based on another branch than main.
func TestMergeBotRuntimeStandInEnqueuesAlikeForEveryRepository(t *testing.T) {
	t.Parallel()
	for _, repo := range []string{"", personOrderRepo} {
		t.Run("repository "+repo, func(t *testing.T) {
			h := &mergeBotRuntime{t: t, scenario: runtimeScenario{Repo: repo}, visible: 2,
				pulls: []runtimePull{{Number: 1, Head: "head-1", BaseRef: "main"}, {Number: 2, Head: "head-2", BaseRef: "lower"}}}
			enqueue := func(number int, head string) string {
				body, err := json.Marshal(map[string]any{"query": "mutation{enqueuePullRequest}", "variables": map[string]any{"id": fmt.Sprintf("PR_%d", number), "head": head, "intent": "7"}})
				if err != nil {
					t.Fatal(err)
				}
				_, answer := h.graphQL(body)
				return string(answer)
			}
			if answer := enqueue(1, "head-1"); !strings.Contains(answer, `"mergeQueueEntry"`) || !strings.Contains(answer, `"id":"PR_1"`) {
				t.Fatalf("a valid enqueue answered %s, want its queue entry with the pull request's id", answer)
			}
			if answer := enqueue(1, "head-1"); !strings.Contains(answer, `"errors"`) {
				t.Fatalf("a second enqueue of a queued member answered %s, want a refusal", answer)
			}
			if answer := enqueue(2, "head-2"); !strings.Contains(answer, `"errors"`) {
				t.Fatalf("the enqueue of a member based on another branch answered %s, want a refusal", answer)
			}
		})
	}
}
