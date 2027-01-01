//go:build testhooks

package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/json"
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
	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/envoy/cirecord/cirecordtest"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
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
	"github.com/sjawhar/envoy/testnatsstream"
)

const runtimeBuildsEnv = "DISPATCH_MERGE_BOT_RUNTIME_BUILDS"

var mergeBotRuntimeControl = flag.String("control", os.Getenv("LEGION_MERGE_BOT_RUNTIME_CONTROL"), "plant one merge-bot runtime fault (see assertions.json)")

// mergeBotRuntimeFreshTestMerges makes the stand-in GitHub make a new test merge commit at each read,
// as GitHub did before 2026-02-19 (testMerge). It is the control that shows which waits of a run the
// stale test merge commits cause.
var mergeBotRuntimeFreshTestMerges = flag.Bool("fresh-test-merges", false, "make the stand-in GitHub's test merge commit new at each read, as before 2026-02-19")

// The repository the runtime's Dispatch serves. They are variables so that the live mode
// (merge_bot_rehearsal_live_test.go) can name the scratch repository it runs against; the
// stand-in keeps these values.
var (
	runtimeOwner    = "cybermonklabs"
	runtimeName     = "legion"
	runtimeRepo     = runtimeOwner + "/" + runtimeName
	runtimeRepoPath = "/repos/" + runtimeRepo
	runtimeRepoID   = 1
)

const runtimeInputKey = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
const runtimeResultSession = "merge-bot-runtime"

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
	Merged        bool
	MergeCommit   string
	MergedAt      time.Time

	// What the stand-in GitHub keeps of an open pull request's base (testMerge): the base it recorded
	// at the first read or the last head change, and the base, head and time of its test merge commit.
	RecordedBase                 string
	TestMergeBase, TestMergeHead string
	TestMergeAt                  time.Time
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
	CommitMessage   string
}

type runtimeRun struct {
	ID                                            int64
	SHA, Branch, Event, Title, Status, Conclusion string
	Attempt                                       int
	Push                                          int
	PullNumber                                    int
	BaseRef, BaseSHA                              string
	Base                                          string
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
	Number int `json:"-"`
}

type runtimeScenario struct {
	Name                      string
	Failure                   string
	OneCIJob                  bool
	BuildService              bool
	BazelOOM                  string
	Cancel, FailFast, Scratch bool
	ReRun                     bool
	Members                   int
	Stacked                   bool
	Gates                     map[int]bool
	LegionBranches            map[int]bool
	Pulls                     int
	SameFile                  map[int]int
	SharedHead                map[int]int
	Issues                    map[int]int
	Verifications             map[int]string
	BeforePublish             func(*mergeBotRuntime)
	CreateStaged              bool
	EventCI                   bool
	CIRuns                    map[int][]runtimeCIRun
	Overflowed                []int
	NoRecordRow               []int
	CompletedReadAgo          time.Duration
	// WholeGroup holds the bot's staging step until the bot's latest group holds every visible pull
	// request, so its first staging holds them all. The window stores each pull request's readiness
	// in a write of its own, and a pass between two of those writes judges part of the queue: without
	// the hold the bot can stage that part first. awaitStaging, which waits for a staging of every
	// visible pull request, needs it.
	WholeGroup bool
	// GitHub, when set, answers each GitHub request in place of the stand-in. It gets the
	// request, its body and next, which gives the stand-in's own answer, and it returns the
	// status and body that Dispatch receives. The rehearsals plant GitHub's faults here (an
	// UNKNOWN mergeable, a 405, a lost reply). It runs outside the harness's lock; next takes it.
	GitHub func(h *mergeBotRuntime, r *http.Request, body []byte, next func() (int, []byte)) (int, []byte)
	// SquashTree, when set, gives the tree of the stand-in's squash of p in place of the clean
	// merge's tree, so GitHub's own squash commit, its reply and its events hold that tree. It runs
	// under the harness's lock. Rehearsal 1a's tree-drift fault plants here.
	SquashTree func(h *mergeBotRuntime, p runtimePull, tree string) (string, error)
	// StackRoute names the repository in DISPATCH_MERGE_BOT_STACKS, as a repository whose stack
	// route is proven, so that land mode groups a stack's unit (Stacked) in place of leaving each
	// layer out. The spec rehearsal 1b's stack case sets it.
	StackRoute bool
}
type mergeBotRuntime struct {
	t                                                                *testing.T
	trace, base, work, bare, workerURL, githubURL, nats, pem, binary string
	day                                                              time.Time
	origin                                                           *mergewindowtest.Origin
	database                                                         *store.Store
	process                                                          *dispatchProcess
	worker                                                           *cmdtest.Process
	broker                                                           *ciphertest.AccountSessionRig
	publisher                                                        *envoybustest.Client
	ci                                                               *cirecordtest.Store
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
	publishMu                                                        sync.Mutex
	lastPublished                                                    uint64
	ready                                                            chan struct{}
	commands                                                         []map[string]any
	assertions                                                       []runtimeAssertion
	// stagingArtifactRead is set once fake GitHub serves the artifact of a staging's push run: the
	// stale scenario's pull request heads move only after that (merge_bot_runtime_github_test.go).
	stagingArtifactRead bool
	// live, when set, runs the scenario against a real repository (merge_bot_rehearsal_live_test.go).
	live *runtimeLive
	// served is the repository the stand-in's answers read when it differs from bare: in the
	// live mode's dry run the stand-in is the upstream and bare is the harness's mirror.
	served string
	// accepted holds the stagings acceptBuildPassForLanding accepted, so a later call takes the next.
	accepted []uuid.UUID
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
	h := &mergeBotRuntime{t: t, mode: mode, scenario: scenario, runs: map[int64]runtimeRun{}, pushed: map[string]string{}, nextCheck: 5000, ready: make(chan struct{})}
	h.live = runtimeLiveFor(t)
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
	if h.live != nil {
		h.live.start(h, h.bare, pulls)
	} else {
		h.standInPulls(pulls)
	}
	h.database = storetest.Open(t)
	requireProductionPools(t, serverPoolBudget(t, h.database.Pool.Config().ConnString()),
		"this test's GitHub holds each merge queue read until the delivery intake binds, and at a scaled budget the merge "+
			"window's passes that wait for that read and the two intake take-overs fill the lease pool")
	if _, err := h.database.Pool.Exec(t.Context(), `create table runtime_merge_journal(action text not null)`); err != nil {
		t.Fatal(err)
	}
	if _, err := h.database.Pool.Exec(t.Context(), `insert into projects(key,name,default_assignee,default_repo) values('ACME','Runtime','alice',$1)`, runtimeRepo); err != nil {
		t.Fatal(err)
	}
	if _, err := h.database.Pool.Exec(t.Context(), `insert into project_repository_ids(project,repo,repository_id) values('ACME',lower($1),$2)`, runtimeRepo, runtimeRepoID); err != nil {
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
	if scenario.CompletedReadAgo > 0 {
		if _, err := h.database.Pool.Exec(t.Context(), `insert into merge_window_repositories
			(repo, default_branch, base_sha, required_checks, read_at, github_readiness_complete_at)
			values ($1, 'main', $2, '{}', now() - $3::bigint * interval '1 microsecond', now() - $3::bigint * interval '1 microsecond')`,
			runtimeRepo, h.base, scenario.CompletedReadAgo.Microseconds()); err != nil {
			t.Fatal(err)
		}
	}
	_, h.nats = testnats.Start(t)
	ci := makeCIStateBucket(t, h.nats)
	h.ci = ci
	t.Cleanup(ci.StopWatch)
	h.recordCI(ci)
	_, h.pem = githubtest.Key(t)
	github := githubtest.Serve(t, githubtest.Spec{Handle: h.serveGitHub})
	h.githubURL = github.URL
	h.broker = ciphertest.NewProcessAccountSessionRig(t, "merge-bot-runtime@example-project.iam.gserviceaccount.com")
	h.broker.Upstream(github.Listener.Addr().String(), github.Config.Handler)
	worker, declared := runtimeDeclaredBinary(t, "DISPATCH_MERGE_BOT_RUNTIME_WORKER", "")
	if !declared || *mergeBotRuntimeControl != "" {
		worker = cmdtest.BuildCommand(t, cmdtest.Command{Name: "merge-window-runtime", Dir: "../merge-window", Flags: h.overlayFlags("worker")})
	}
	cmd := exec.Command(worker)
	cmd.Env = append(h.origin.Environment(), "PATH="+os.Getenv("PATH"), "GOMAXPROCS=4", "MERGE_WINDOW_ORIGIN="+h.workerOrigin(), "MERGE_WINDOW_GIT_DIR="+t.TempDir(), "MERGE_WINDOW_LISTEN=127.0.0.1:0", "MERGE_WINDOW_PARALLEL=2")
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
	server := "envoy-dispatch-observations"
	if h.mode == "print" && strings.HasPrefix(h.scenario.Name, "inactive-") {
		server = "envoy-dispatch-runtime-inactive"
	}
	var declaredServer bool
	h.binary, declaredServer = runtimeDeclaredBinary(t, runtimeBuildsEnv, server)
	var commit string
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
	dispatchSlots.reserve(t, 1)
	claimedAgo := time.Second
	if scenario.WholeGroup {
		// A claim an hour ahead: no staging step runs until releaseWholeGroup moves it back.
		claimedAgo = -time.Hour
	}
	if _, err := h.database.Pool.Exec(t.Context(), `insert into merge_bot_staging_claims(repo,claimed_at) values($1,now()-$2::bigint*interval '1 microsecond')`, runtimeRepo, claimedAgo.Microseconds()); err != nil {
		t.Fatal(err)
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
		info, err := publisher.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprint(info.PushBound), info.PushBound
	})
	for _, p := range h.pulls[:h.visible] {
		h.publishPull(p)
	}
	testwait.Until(t, "all initial pull-request events to be acknowledged", func() (string, bool) {
		info, err := publisher.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
		if err != nil {
			return err.Error(), false
		}
		h.publishMu.Lock()
		last := h.lastPublished
		h.publishMu.Unlock()
		return fmt.Sprintf("ack=%d want=%d", info.AckFloor.Stream, last), info.AckFloor.Stream >= last
	})
	close(h.ready)
	if scenario.WholeGroup {
		h.releaseWholeGroup()
	}
	return h
}

// releaseWholeGroup waits until the bot's latest group holds every visible pull request, then
// lets the staging step that startMergeBotRuntime held run (WholeGroup).
func (h *mergeBotRuntime) releaseWholeGroup() {
	h.t.Helper()
	st := mergebotstore.New(h.database.Pool)
	testwait.Until(h.t, "the bot's group to hold every visible pull request", func() (withOutput[string], bool) {
		group, found, err := st.LastGroup(h.t.Context(), runtimeRepo)
		return readWith(fmt.Sprintf("want %d members: found=%t err=%v group %+v", h.visible, found, err, group), h.process.Output),
			err == nil && found && len(group.Members) == h.visible
	})
	if _, err := h.database.Pool.Exec(h.t.Context(), `update merge_bot_staging_claims set claimed_at=now()-$2::bigint*interval '1 microsecond' where repo=$1`, runtimeRepo, time.Second.Microseconds()); err != nil {
		h.t.Fatal(err)
	}
}

// standInPulls writes the stand-in's base commit on main and the scenario's members.
func (h *mergeBotRuntime) standInPulls(pulls int) {
	t, scenario := h.t, h.scenario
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
		var head string
		if other := scenario.SharedHead[i+1]; other > 0 {
			head = h.pulls[other-1].Head
			file = h.pullFile(other)
		} else {
			head = h.origin.Commit(t, h.work, parent, fmt.Sprintf("member %d", i+1), map[string]string{file: fmt.Sprintf("changed %d\n", i+1)})
		}
		h.pulls = append(h.pulls, runtimePull{Number: i + 1, Head: head, BaseRef: baseRef, Files: []string{file}})
		run := runtimeRun{ID: int64(100 + i), SHA: head, Branch: h.headRef(i + 1), Event: "pull_request", Title: "pull request CI", Status: "completed", Conclusion: "success", Attempt: 1,
			PullNumber: i + 1, BaseRef: baseRef, BaseSHA: parent}
		h.runs[run.ID] = run
	}
}

func (h *mergeBotRuntime) pullFile(number int) string {
	number = h.member(number)
	if other, held := h.scenario.SameFile[number]; held {
		number = other
	}
	if h.live != nil {
		return h.live.file(number)
	}
	if h.scenario.OneCIJob && number == 1 {
		return "tools/tagged-tests/probe.go"
	}
	return runtimePullFile(number)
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

func (h *mergeBotRuntime) acceptBuildPassForLanding() mergebot.Staging {
	h.t.Helper()
	var s mergebot.Staging
	const what = "the build-service staging to send its push"
	sent := func() bool {
		for _, row := range h.stagings() {
			if row.Tester == mergebot.TesterBuild && !slices.Contains(h.accepted, row.ID) && row.SHA != "" && len(row.Pushes) == 1 && !row.Pushes[0].SentAt.IsZero() {
				s = row
				return true
			}
		}
		return false
	}
	if h.onGitHub() {
		// On GitHub the staging waits for the pull requests' own ci and the window's reads of GitHub.
		limit := h.bound(time.Minute)
		until := time.Now().Add(limit)
		testwait.Until(h.t, what, func() (withOutput[string], bool) {
			found := sent()
			if !found && time.Now().After(until) {
				h.t.Fatalf("%s: not within %s on GitHub: stagings %+v", what, limit, h.stagings())
			}
			return readWith(fmt.Sprintf("stagings %+v", h.stagings()), h.process.Output), found
		})
	} else {
		testwait.Eventually(h.t, what, sent)
	}
	if s.Repo != runtimeRepo || s.StartedMode != mergebot.ModeLand || !s.EndedAt.IsZero() || s.Pushes[0].Run != 0 {
		h.t.Fatalf("want an in-flight build-service staging in land mode: %+v", s)
	}
	h.accepted = append(h.accepted, s.ID)
	const target = "//pkg:x_test"
	push := s.Pushes[0].N
	members := make([]mergebot.BuildReportMember, 0, len(s.Members))
	for _, member := range s.Members {
		members = append(members, mergebot.BuildReportMember{Number: member.Number, Head: member.Head})
	}
	batch := mergebot.BuildTargetReportBatch{
		Run: mergebot.BuildTargetRun(s, push), Commit: s.SHA,
		Reports: []mergebot.BuildTargetReport{{
			Target: target, Result: "PASSED", Members: members,
			Cases: []mergebot.BuildTestCase{{Name: "TestLanding", Status: "PASSED"}},
		}},
		Selection: &mergebot.BuildTargetSelection{
			Commit: s.SHA, Base: s.BaseSHA, Reached: []string{target}, Universe: []string{target},
			NotSelected: []string{}, Members: members,
		},
	}
	body := runtimeJSON(h.t, batch)
	ctx := h.t.Context()
	publisher := lanerepair.Publisher{Bus: h.publisher}
	if err := publisher.PublishBuildTargetReports(ctx, s.Repo, batch.Run, s.SHA, body); err != nil {
		h.t.Fatalf("publish build target reports for %s: %v", batch.Run, err)
	}
	records := mergebotstore.New(h.database.Pool)
	if err := records.AppendBuildEvent(ctx, mergebot.BuildEvent{
		Repo: s.Repo, Staging: s.ID, Push: push, Kind: mergebot.BuildResult, Result: "passed", Bound: true,
		TargetReportsDigest: fmt.Sprintf("%x", sha256.Sum256(body)), At: time.Now().UTC(),
	}); err != nil {
		h.t.Fatalf("record the accepted build pass for %s: %v", batch.Run, err)
	}
	testwait.Eventually(h.t, "target report intake to prove the accepted build pass", func() bool {
		evidence, err := records.GroupTargetReports(ctx, s, push)
		if err != nil {
			h.t.Fatalf("read target report proof for %s: %v", batch.Run, err)
		}
		return evidence != nil
	})
	if h.live != nil {
		if err := h.live.sync(h); err != nil {
			h.t.Fatalf("fetch the staging push into the mirror: %v", err)
		}
	}
	return s
}

func (h *mergeBotRuntime) startServer() {
	env := map[string]string{"DISPATCH_APP_CLIENT_ID": "Iv1.merge-bot-runtime", "DISPATCH_APP_ID": "1", "DISPATCH_APP_PEM_B64": h.pem, "DISPATCH_GITHUB_API_BASE": h.githubURL, "DISPATCH_MERGE_WINDOW_REPOS": runtimeRepo, "DISPATCH_MERGE_BOT_MODES": runtimeRepo + "=" + h.mode, "DISPATCH_MERGE_BOT_GROUP_SIZES": runtimeRepo + "=4", "DISPATCH_MERGE_WINDOW_WORKER_URL": h.workerURL, "DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL": "10s",
		"DISPATCH_TEST_CI_RECONCILE_INTERVAL": "1h",
		"DISPATCH_BROKER_URL":                 h.broker.BrokerURL, "DISPATCH_BROKER_PROXY_URL": h.broker.ProxyURL, "DISPATCH_BROKER_CA_FILE": h.broker.CAFile,
		"DISPATCH_BROKER_SERVICE_ACCOUNT": h.broker.Account,
		"DISPATCH_TEST_BROKER_IAM_URL":    h.broker.IAMURL, "GCE_METADATA_HOST": h.broker.MetadataHost, "DISPATCH_TEST_MERGE_BOT_FAST": "1",
		"DISPATCH_TEST_OPENAPI_ON_FIRST_REQUEST": "1"}
	env["GOMAXPROCS"] = "4"
	env["PATH"] = os.Getenv("PATH")
	if h.scenario.BuildService {
		credentials := filepath.Join(h.t.TempDir(), "adc.json")
		if err := os.WriteFile(credentials, runtimeJSON(h.t, map[string]string{
			"type": "authorized_user", "client_id": "id", "client_secret": "secret", "refresh_token": "token",
			"token_uri": h.githubURL + "/test-token",
		}), 0o600); err != nil {
			h.t.Fatal(err)
		}
		env["GOOGLE_APPLICATION_CREDENTIALS"] = credentials
		env["STORAGE_EMULATOR_HOST"] = h.githubURL
		env["DISPATCH_MERGE_BOT_NEW_STAGING_TESTER"] = mergebot.TesterBuild
		env["DISPATCH_MERGE_BOT_BUILD_TESTER_FILE"] = buildTesterFile(h.t)
		env["DISPATCH_MERGE_BOT_MAIN_FAILURE_DOCUMENT"] = uuid.NewString()
	}
	if h.scenario.StackRoute {
		env["DISPATCH_MERGE_BOT_STACKS"] = runtimeRepo
	}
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
	repo := map[string]any{"id": runtimeRepoID, "full_name": runtimeRepo, "name": runtimeName, "owner": map[string]any{"login": runtimeOwner}}
	h.publish("pull_request", map[string]any{"action": action, "number": p.Number, "repository": repo, "pull_request": map[string]any{"id": p.Number, "number": p.Number, "state": "open", "title": h.pullTitle(p.Number), "body": h.pullBody(p.Number), "updated_at": h.day, "user": map[string]any{"login": "octocat"}, "head": map[string]any{"sha": p.Head, "ref": h.headRef(p.Number), "repo": repo}, "base": map[string]any{"ref": p.BaseRef, "sha": h.pullBaseSHA(p), "repo": repo}}})
}

func (h *mergeBotRuntime) headRef(number int) string {
	number = h.member(number)
	if h.scenario.LegionBranches[number] {
		issue, _ := h.issueOf(number)
		return fmt.Sprintf("legion/ACME-%d", issue)
	}
	if h.live != nil {
		return h.live.branch(number)
	}
	return fmt.Sprintf("feature-%d", number)
}

func (h *mergeBotRuntime) publishApproval(p runtimePull) {
	h.publish("pull_request_review", map[string]any{
		"action":       "submitted",
		"repository":   map[string]any{"id": runtimeRepoID, "full_name": runtimeRepo, "name": runtimeName, "owner": map[string]any{"login": runtimeOwner}},
		"review":       map[string]any{"id": 700 + p.Number, "state": "approved", "submitted_at": h.day.Add(-time.Hour), "commit_id": p.Head, "user": map[string]any{"login": "alice"}},
		"pull_request": map[string]any{"id": p.Number, "number": p.Number, "state": "open", "head": map[string]any{"sha": p.Head, "ref": h.headRef(p.Number)}, "base": map[string]any{"ref": p.BaseRef}},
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

func (h *mergeBotRuntime) issueOf(number int) (issue int, named bool) {
	number = h.member(number)
	if issue, named := h.scenario.Issues[number]; named {
		return issue, true
	}
	return number, false
}

func (h *mergeBotRuntime) pullTitle(number int) string {
	if issue, named := h.issueOf(number); named {
		return fmt.Sprintf("ACME-%d: Runtime member %d", issue, number)
	}
	return fmt.Sprintf("ACME-%d: Runtime member", number)
}

func (h *mergeBotRuntime) pullBody(number int) string {
	issue, _ := h.issueOf(number)
	return fmt.Sprintf("Dispatch: ACME-%d", issue)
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

func (h *mergeBotRuntime) publish(event string, body map[string]any) {
	h.publishMu.Lock()
	defer h.publishMu.Unlock()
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

// awaitStaging waits until the day's first staging, which must hold every visible pull request,
// satisfies ready. Its runtime must hold the bot's staging step until the group holds them all
// (WholeGroup), or the bot can stage part of them first. A first staging of fewer ends the test at
// once, rather than waiting for a later staging of all of them.
func (h *mergeBotRuntime) awaitStaging(name string, ready func(mergebot.Staging) bool) mergebot.Staging {
	h.t.Helper()
	if !h.scenario.WholeGroup {
		h.t.Fatalf("awaitStaging(%q) waits for a staging of all %d visible pull requests: start the runtime with runtimeScenario.WholeGroup", name, h.visible)
	}
	var got mergebot.Staging
	partial := false
	testwait.Until(h.t, name, func() (withOutput[string], bool) {
		rows := h.stagings()
		if len(rows) == 0 {
			return readWith("stagings []", h.process.Output), false
		}
		got = rows[0]
		partial = len(got.Members) != h.visible
		return readWith(fmt.Sprintf("%+v", got), h.process.Output), partial || ready(got)
	})
	if partial {
		h.t.Fatalf("%s: the first staging holds %d of the %d visible pull requests: %+v", name, len(got.Members), h.visible, got)
	}
	return got
}
func (h *mergeBotRuntime) assert(name, check string, controls []string, ok bool, observed any) {
	h.t.Helper()
	h.expect(name, check, controls, ok, observed)
	if !ok {
		h.t.FailNow()
	}
}

func (h *mergeBotRuntime) expect(name, check string, controls []string, ok bool, observed any) {
	h.t.Helper()
	h.assertions = append(h.assertions, runtimeAssertion{name, check, controls, ok, fmt.Sprintf("%+v", observed)})
	if !ok {
		h.t.Errorf("assertion %s (%s): %v", name, check, observed)
	}
}
func (h *mergeBotRuntime) command(name string, command *exec.Cmd) (int, string) {
	h.t.Helper()
	out, err := command.CombinedOutput()
	code := exitCode(h.t, command, err, string(out))
	h.commands = append(h.commands, map[string]any{"name": name, "argv": command.Args, "exit": code, "output": string(out)})
	return code, string(out)
}
func (h *mergeBotRuntime) cli(args ...string) string {
	h.t.Helper()
	home := h.t.TempDir()
	bun, entry := e2eDispatchCLI(h.t)
	command := exec.CommandContext(testwait.Context(h.t), bun, append([]string{entry}, args...)...)
	command.Dir = home
	command.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "BUN_RUNTIME_TRANSPILER_CACHE_PATH=0", "DISPATCH_STATE_DIR=" + home, "DISPATCH_HOST=omp", "DISPATCH_SESSION_ID=" + runtimeResultSession, "DISPATCH_URL=" + h.process.url(""), "DISPATCH_TOKEN=" + dispatchTestAgentToken}
	code, out := h.command("dispatch", command)
	if code != 0 {
		h.t.Fatalf("dispatch %v: exit %d\n%s", args, code, out)
	}
	return out
}

func runtimeOverlayMutations(component string, printInactive bool, control runtimeControl) []runtimeMutation {
	var mutations []runtimeMutation
	if component == "server" && printInactive {
		mutations = append(mutations, runtimeMutation{runtimeBot + "bot.go", "b.Step(ctx)", "b.Step(ctx)\n\t\tslog.Info(\"runtime inactive bot step completed\")"})
	}
	if control.Component == component {
		mutations = append(mutations, control.Mutations...)
	}
	return mutations
}

func runtimePatched(root string, mutations []runtimeMutation) (map[string]string, error) {
	texts := map[string]string{}
	for _, m := range mutations {
		path := filepath.Join(root, m.File)
		text, read := texts[path]
		if !read {
			b, err := os.ReadFile(path)
			if err != nil {
				return nil, err
			}
			text = string(b)
		}
		if count := strings.Count(text, m.Old); count != 1 {
			return nil, fmt.Errorf("%q occurs %d times in %s", m.Old, count, path)
		}
		texts[path] = strings.Replace(text, m.Old, m.New, 1)
	}
	return texts, nil
}

func (h *mergeBotRuntime) overlayFlags(component string) []string {
	var control runtimeControl
	if *mergeBotRuntimeControl != "" {
		var ok bool
		if control, ok = runtimeControls[*mergeBotRuntimeControl]; !ok {
			h.t.Fatalf("unknown -control %q", *mergeBotRuntimeControl)
		}
	}
	mutations := runtimeOverlayMutations(component, h.mode == "print" && strings.HasPrefix(h.scenario.Name, "inactive-"), control)
	if len(mutations) == 0 {
		return nil
	}
	fill := strings.NewReplacer("${BASE}", h.base, "${HEAD}", h.pulls[0].Head)
	for i := range mutations {
		mutations[i].New = fill.Replace(mutations[i].New)
	}
	texts, err := runtimePatched(runtimeSource(h.t), mutations)
	if err != nil {
		h.t.Fatalf("control %s: %v", *mergeBotRuntimeControl, err)
	}
	replacements := map[string]string{}
	for i, path := range slices.Sorted(maps.Keys(texts)) {
		replacement := filepath.Join(h.trace, fmt.Sprintf("mutation-%d.go", i))
		runtimeWrite(h.t, replacement, []byte(texts[path]))
		replacements[path] = replacement
	}
	overlay := filepath.Join(h.trace, "overlay.json")
	runtimeWrite(h.t, overlay, runtimeJSON(h.t, map[string]any{"Replace": replacements}))
	return []string{"-overlay", overlay}
}

func (h *mergeBotRuntime) alive() {
	h.t.Helper()
	select {
	case <-h.process.Exited:
		h.t.Fatalf("Dispatch exited:\n%s", h.process.Output.String())
	case <-h.worker.Exited:
		h.t.Fatalf("the conflict worker exited:\n%s", h.worker.Output.String())
	default:
	}
}

func (h *mergeBotRuntime) wakeWindow() {
	h.t.Helper()
	if _, err := h.database.Pool.Exec(testwait.Context(h.t), `select pg_notify('dispatch_merge_window', '')`); err != nil {
		h.t.Fatal(err)
	}
}

func (h *mergeBotRuntime) nextRecord() {
	t := h.t
	t.Helper()
	ctx, reading, pool := testwait.Context(t), testwait.ReadingContext(t), h.database.Pool
	recordFailed := logLine("dispatch: merge bot: record the group")
	row, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the hold of the bot's judgement row: %v", err)
	}
	defer func() { _ = row.Rollback(ctx) }()
	var held bool
	if err := row.QueryRow(ctx, `select true from merge_bot_marks where repo = $1 and kind = 'judgement' for update`, runtimeRepo).Scan(&held); err != nil {
		t.Fatalf("hold the bot's judgement row: %v", err)
	}
	h.wakeWindow()
	record := storetest.WaitForStatementBehind(t, h.database, row, `select judgement from merge_bot_marks where repo = $1 and kind = 'judgement' for update`)
	groups, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the hold of the table of groups: %v", err)
	}
	defer func() { _ = groups.Rollback(ctx) }()
	if _, err := groups.Exec(ctx, `lock table merge_bot_groups in access exclusive mode`); err != nil {
		t.Fatalf("hold the table of groups: %v", err)
	}
	if err := row.Commit(ctx); err != nil {
		t.Fatalf("let the bot's next record take its judgement row: %v", err)
	}
	var queued, open bool
	testwait.Until(t, "the bot's next record to queue behind the hold of the table of groups", func() (withOutput[string], bool) {
		h.alive()
		var err error
		if queued, err = storetest.QueuedBehind(reading, groups, record); err == nil && !queued {
			err = pool.QueryRow(reading, `select exists (select from pg_locks where pid = $1 and relation = to_regclass('merge_bot_marks'))`, record).Scan(&open)
		}
		return readWith(fmt.Sprintf("record %d: queued %t, in its transaction %t, error %v", record, queued, open, err), h.process.Output), err == nil && (queued || !open)
	})
	if !queued {
		t.Fatalf("the bot's next record ended before it read the last group:\n%s", rawLines(h.process.linesMatching(recordFailed)))
	}
	var xid, later string
	if err := pool.QueryRow(ctx, `select coalesce(backend_xid::text, ''), pg_current_xact_id()::text from pg_stat_activity where pid = $1`, record).Scan(&xid, &later); err != nil {
		t.Fatalf("read the transaction id of the bot's next record: %v", err)
	}
	transaction := runtimeTransaction(t, xid, later)
	if err := groups.Commit(ctx); err != nil {
		t.Fatalf("let the bot's next record read the table of groups: %v", err)
	}
	var status string
	testwait.Until(t, "the bot's next record to end", func() (withOutput[string], bool) {
		h.alive()
		err := pool.QueryRow(reading, `select coalesce(pg_xact_status($1::text::xid8), '')`, transaction).Scan(&status)
		return readWith(fmt.Sprintf("transaction %s: %q, error %v", transaction, status, err), h.process.Output), err == nil && status != "in progress"
	})
	if status != "committed" {
		t.Fatalf("the bot's next record ended %q:\n%s", status, rawLines(h.process.linesMatching(recordFailed)))
	}
}

func runtimeTransaction(t *testing.T, xid, later string) string {
	t.Helper()
	low, err := strconv.ParseUint(xid, 10, 32)
	if err != nil {
		t.Fatalf("the 32-bit id of the bot's next record, %q: %v", xid, err)
	}
	high, err := strconv.ParseUint(later, 10, 64)
	if err != nil {
		t.Fatalf("the later full transaction id, %q: %v", later, err)
	}
	full := high&^0xffffffff | low
	if low > high&0xffffffff {
		full -= 1 << 32
	}
	return strconv.FormatUint(full, 10)
}
