//go:build mounted_standing_waits

package daemon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/launcherwire"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

type mountedWaitWorker struct {
	request api.WaitRequest
	launch  store.SavedTaskLaunch
	shim    *shim
	prompt  shimwire.Prompt
}

type mountedNativeWait struct {
	api.WaitView
	DispatchSession string `json:"dispatchSession"`
}

type mountedWaitCapture struct {
	Tool          json.RawMessage `json:"tool"`
	IssueText     string          `json:"dispatchIssue"`
	JSON          json.RawMessage `json:"state"`
	Plain         string          `json:"plain"`
	OlderRecord   json.RawMessage `json:"olderRecord"`
	OlderState    json.RawMessage `json:"olderState"`
	ReceiptDigest string          `json:"receiptDigest"`
	Boot          int             `json:"boot"`
}

type wait648CarryInput struct {
	Config      config.Config
	GitHub      string
	Issue       string
	DispatchDSN string
	Native      api.WaitView
}

func TestMountedStandingWait648EarlierWriterCarry(t *testing.T) {
	if os.Getenv("WAIT648_CARRY_CHILD") != "1" {
		t.Fatal("earlier-writer carry must be started by the frozen predecessor fixture")
	}
	var input wait648CarryInput
	if err := json.NewDecoder(os.Stdin).Decode(&input); err != nil {
		t.Fatal("invalid carry input")
	}
	for _, source := range []string{input.Config.PostgresDSN, input.DispatchDSN} {
		dsn, err := url.Parse(source)
		if err != nil || (dsn.Scheme != "postgres" && dsn.Scheme != "postgresql") ||
			(dsn.Hostname() != "localhost" && dsn.Hostname() != "127.0.0.1") {
			t.Fatal("carry requires loopback scratch PostgreSQL services")
		}
	}
	for _, address := range append([]string{input.Config.DispatchURL, input.Config.EnvoyURL, input.GitHub}, input.Config.NatsURLs...) {
		u, err := url.Parse(address)
		if err != nil || (u.Hostname() != "localhost" && u.Hostname() != "127.0.0.1") {
			t.Fatal("carry requires loopback fixture services")
		}
	}
	rt := fake.NewRuntime()
	rt.InPod = true
	boot := &built{}
	opts := fakeRuntime(rt, boot)
	opts.environ = os.Environ()
	opts.githubAPI, opts.workflowTokens = input.GitHub, &workflowTokenRecorder{}
	rebindHeldPorts(t, &input.Config)
	d := startDaemon(t, input.Config, opts)
	path := "/legion/v1/issues/" + input.Issue + "/record"
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, d.base+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+testOperatorToken)
	req.Header.Set("Legion-Plugin-Contract", strconv.Itoa(api.DaemonAPIVersion()))
	resp, err := d.client.Do(req)
	if err != nil {
		t.Fatal("candidate did not answer the mounted issue-record read after the earlier writer stopped")
	}
	defer resp.Body.Close()
	var seen struct {
		Key                  string          `json:"key"`
		Waits                []*api.WaitView `json:"waits"`
		TaskWaitsUnavailable bool            `json:"taskWaitsUnavailable"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&seen) != nil || seen.Key != input.Issue {
		t.Fatalf("candidate did not read the earlier issue: HTTP %d", resp.StatusCode)
	}
	matches := 0
	for _, wait := range seen.Waits {
		old := input.Native
		if wait.ID == old.ID && wait.Generation == old.Generation && wait.Claim == old.Claim && wait.Task == old.Task &&
			wait.TaskAttempt == old.TaskAttempt && wait.TaskLaunch == old.TaskLaunch && wait.WaitingOn == old.WaitingOn &&
			wait.DeclaredAt.Equal(old.DeclaredAt) && wait.WakeAt.Equal(old.WakeAt) {
			matches++
		}
	}
	count, _, err := boot.store.Boots(t.Context(), input.Config.Project)
	if err != nil || count != 2 || seen.TaskWaitsUnavailable || matches != 1 {
		t.Fatalf("earlier task wait carry: matching exact standing row=%d, recorded boots=%d", matches, count)
	}
	launch, found, err := store.TaskWaitLaunch(t.Context(), boot.store.Pool(), input.Issue,
		input.Native.Task, input.Native.TaskAttempt, input.Native.TaskLaunch)
	if err != nil || !found || launch.EndedAt != nil || launch.Claim != input.Native.Claim {
		t.Fatal("the earlier writer did not leave the exact launch open at carry")
	}
	fmt.Println("WAIT648 earlier_writer_carry=1 recorded_boots=2 exact_prior_wait=1")
	legacyDB, err := pgx.Connect(t.Context(), input.DispatchDSN)
	if err != nil {
		t.Fatal("old Dispatch scratch store unavailable")
	}
	defer legacyDB.Close(context.Background())
	readLegacyEnd := func() (bool, string) {
		t.Helper()
		var count int
		var ended bool
		var cause string
		if err := legacyDB.QueryRow(t.Context(), `select count(*), coalesce(bool_or(ended_at is not null), false), coalesce(max(end_reason),'')
			from workflow_task_waits where issue_key=$1 and id=$2::uuid`, input.Issue, input.Native.ID).
			Scan(&count, &ended, &cause); err != nil || count != 1 {
			t.Fatal("old Dispatch did not retain the exact wait row")
		}
		return ended, cause
	}
	if ended, cause := readLegacyEnd(); ended || cause != "" {
		t.Fatal("old Dispatch did not have a standing wait before candidate retry")
	}
	claimPath := "/legion/v1/operator/claims/" + string(input.Native.Claim)
	if status, _ := d.request(http.MethodPost, claimPath+"/retry", nil, true); status != http.StatusAccepted {
		t.Fatalf("candidate retry against the supported old Dispatch: HTTP %d", status)
	}
	if ended, cause := readLegacyEnd(); !ended || cause != "" {
		t.Fatal("old Dispatch did not keep the compatible end receipt for the exact prior wait")
	}
	fmt.Println("WAIT648 earlier_writer_operator_retry=1 legacy_empty_cause=1 same_wait=1")
}

func mountedWaitRequireScratchDB(t *testing.T) {
	t.Helper()
	dsn, err := url.Parse(os.Getenv("LEGION_TEST_PG_DSN"))
	if err != nil || (dsn.Scheme != "postgres" && dsn.Scheme != "postgresql") || (dsn.Hostname() != "127.0.0.1" && dsn.Hostname() != "localhost") {
		t.Fatal("setup: a loopback scratch PostgreSQL service is required")
	}
}

const earlierMountedWaitWriter = "9f814f820cc30fe27817c9fcb79bb6be42e9d7c8"
const earlierMountedWaitTree = "7f0edbee6b2d32abc7f5c490b0abef372ef33dcb"
const mountedWaitSourcePath = "packages/daemon/internal/daemon/mounted_standing_waits_test.go"

var mountedWaitSourceParent = flag.String("mounted-waits-source-parent", "", "exact corrected source commit")
var mountedWaitCandidate = flag.String("mounted-waits-candidate", "", "exact mounted test commit")

func TestMountedStandingWait648EarlierWriter(t *testing.T) {
	mountedWaitRequireScratchDB(t)
	writer := os.Getenv("WAIT648_EARLIER_DISPATCH")
	if !filepath.IsAbs(writer) || !filepath.IsAbs(os.Getenv("WAIT648_CARRY_CANDIDATE")) {
		t.Fatal("setup: earlier Dispatch and candidate driver binaries are required")
	}
	for _, order := range []string{"retained-first", "native-first"} {
		t.Run(order, func(t *testing.T) { mountedWaitOrder648(t, order, writer) })
	}
}

func TestMountedStandingWaitReads648(t *testing.T) {
	if os.Getenv("WAIT648_EARLIER_DISPATCH") != "" {
		t.Fatal("setup: cannot substitute the earlier writer for the candidate")
	}
	if os.Getenv(testbuild.PrebuiltEnv) != "" || os.Getenv(testbuild.RootEnv) != "" || os.Getenv("LEGION_TEST_BUILD_BAZEL") != "1" {
		t.Fatal("setup: this test must use its declared Bazel binaries")
	}
	earlier, source := mountedWaitSources(t)
	mountedWaitRequireScratchDB(t)
	t.Setenv("WAIT648_LEGION", buildLegion(t))
	runfiles := os.Getenv("TEST_SRCDIR")
	t.Setenv("WAIT648_READER", filepath.Join(runfiles, os.Getenv("WAIT648_READER"), "read_waits.js"))
	t.Setenv("WAIT648_CHECKER", filepath.Join(runfiles, os.Getenv("WAIT648_CHECKER")))
	mountedWaitCheckReads(t, nil, "--self-test")
	mountedWaitEarlierWriter(t, earlier, source)

	readings := map[string]map[string]any{}
	for _, order := range []string{"retained-first", "native-first"} {
		t.Run(order, func(t *testing.T) { readings[order] = mountedWaitOrder648(t, order, "") })
	}
	if !t.Failed() {
		mountedWaitCheckReads(t, wait648JSON(t, readings))
	}
}

func mountedWaitSources(t *testing.T) (string, string) {
	t.Helper()
	runfiles, relative := os.Getenv("TEST_SRCDIR"), os.Getenv("WAIT648_SOURCE")
	source := filepath.Join(runfiles, relative)
	earlier, candidate := os.Getenv("RT_SECOND_ROOT"), *mountedWaitCandidate
	checkedOut, err := filepath.EvalSymlinks(source)
	if err != nil || !filepath.IsAbs(runfiles) || relative == "" || !filepath.IsAbs(earlier) ||
		candidate == "" || *mountedWaitSourceParent == "" {
		t.Fatal("setup: candidate source runfile, corrected source parent and earlier writer mount are required")
	}
	root := filepath.Dir(checkedOut)
	gitEnv := fixtureenv.Isolated(t.TempDir())
	git := func(dir string, args ...string) (string, error) {
		cmd := exec.CommandContext(t.Context(), "git", append([]string{"--no-replace-objects", "-C", dir}, args...)...)
		cmd.Env = gitEnv
		body, err := cmd.Output()
		return strings.TrimSpace(string(body)), err
	}
	match := func(dir, want string, args ...string) {
		t.Helper()
		if got, err := git(dir, args...); err != nil || got != want {
			t.Fatalf("setup: incorrect source identity (%s)", args[0])
		}
	}
	match(root, candidate, "rev-parse", "--verify", "HEAD")
	headers, err := git(root, "cat-file", "commit", candidate)
	if err != nil {
		t.Fatal("setup: candidate commit is unavailable")
	}
	header, _, _ := strings.Cut(headers, "\n\n")
	var parents []string
	for line := range strings.Lines(header) {
		if parent, ok := strings.CutPrefix(strings.TrimSpace(line), "parent "); ok {
			parents = append(parents, parent)
		}
	}
	if len(parents) != 1 || parents[0] != *mountedWaitSourceParent {
		t.Fatal("setup: candidate has the wrong source parent")
	}
	match(earlier, earlierMountedWaitWriter, "rev-parse", "--verify", "HEAD")
	match(earlier, earlierMountedWaitTree, "rev-parse", "--verify", "HEAD^{tree}")
	match(earlier, "", "status", "--porcelain", "--untracked-files=all")
	tracked, err := git(root, "rev-parse", "HEAD:"+mountedWaitSourcePath)
	if err != nil || tracked == "" {
		t.Fatal("setup: candidate does not track the mounted proof source")
	}
	match(root, tracked, "hash-object", "--no-filters", source)
	tree, err := git(root, "rev-parse", "--verify", "HEAD^{tree}")
	if err != nil {
		t.Fatal("setup: candidate tree unavailable")
	}
	fmt.Printf("WAIT648 commit=%s parent=%s tree=%s earlier_writer=%s\n", candidate, *mountedWaitSourceParent, tree, earlierMountedWaitWriter)
	return earlier, source
}

func mountedWaitEarlierWriter(t *testing.T, earlier, source string) {
	t.Helper()
	dir := t.TempDir()
	overlay := filepath.Join(dir, "overlay.json")
	daemonPackage := filepath.Join(earlier, "packages", "daemon", "internal", "daemon")
	if err := os.WriteFile(overlay, wait648JSON(t, map[string]map[string]string{
		"Replace": {filepath.Join(daemonPackage, "mounted_standing_waits_test.go"): source},
	}), 0600); err != nil {
		t.Fatal("setup: cannot write the earlier writer's test overlay")
	}
	writer, driver := filepath.Join(dir, "dispatch"), filepath.Join(dir, "driver")
	build := func(dir, name string, args ...string) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "go", args...)
		cmd.Dir = dir
		if err := cmd.Run(); err != nil {
			t.Fatalf("setup: could not build the pinned earlier %s: %v", name, err)
		}
	}
	build(filepath.Join(earlier, "packages", "envoy"), "Dispatch", "build", "-p=2", "-tags=testhooks", "-o", writer, "./cmd/dispatch")
	build(daemonPackage, "daemon test driver", "test", "-c", "-p=2", "-tags=mounted_standing_waits", "-overlay", overlay, "-o", driver, ".")
	candidateDriver, err := os.Executable()
	if err != nil {
		t.Fatal("setup: candidate test binary unavailable")
	}
	cmd := exec.CommandContext(t.Context(), driver, "-test.run=^TestMountedStandingWait648EarlierWriter$", "-test.parallel=1", "-test.timeout=145s", "-test.v")
	cmd.Dir = daemonPackage
	cmd.Env = append(fixtureenv.Isolated(t.TempDir()),
		"LEGION_TEST_PG_DSN="+os.Getenv("LEGION_TEST_PG_DSN"),
		"DISPATCH_TEST_DATABASE_URL="+os.Getenv("DISPATCH_TEST_DATABASE_URL"),
		"BROKER_TEST_DATABASE_URL="+os.Getenv("BROKER_TEST_DATABASE_URL"),
		"WAIT648_EARLIER_DISPATCH="+writer, "WAIT648_CARRY_CANDIDATE="+candidateDriver,
	)
	observed, err := cmd.Output()
	if err != nil {
		t.Fatalf("earlier writer did not finish its mounted cases: %v", err)
	}
	got := string(observed)
	const carry = "WAIT648 earlier_writer_carry=1 recorded_boots=2 exact_prior_wait=1"
	const retry = "WAIT648 earlier_writer_operator_retry=1 legacy_empty_cause=1 same_wait=1"
	if strings.Count(got, "WAIT648 baseline_red_each_store=1 mounted_read_waits=") != 2 ||
		strings.Count(got, carry) != 1 || strings.Count(got, retry) != 1 {
		t.Fatal("earlier writer did not reach both red controls, carry and old Dispatch retry")
	}
	fmt.Println("WAIT648 baseline_negative_cases=2")
	fmt.Println(carry)
	fmt.Println(retry)
}

func mountedWaitCheckReads(t *testing.T, input []byte, args ...string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "python3", append([]string{os.Getenv("WAIT648_CHECKER")}, args...)...)
	cmd.Stdin = bytes.NewReader(input)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("read assertions: %v (%s)", err, out)
	}
	fmt.Print(string(out))
}

func mountedWaitOrder648(t *testing.T, order, earlierDispatch string) map[string]any {
	t.Helper()
	ctx := t.Context()
	var retainedLog syncBuffer
	previousLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&retainedLog, nil)))
	t.Cleanup(func() { slog.SetDefault(previousLogger) })
	natsURL, github, clock := testnats.InProcessURL(t), blockersGitHub(t), new(hourClock)
	cfg := workflowConfigOn(t, natsURL, func(*testing.T, string) string { return "http://127.0.0.1:1" })
	cfg.AdmissionCap = 1
	cfg.Gates.Design = config.DesignGateOff.Steps()
	stateDir := t.TempDir()
	cfg.StateTokenFile = filepath.Join(stateDir, cfg.Project)
	if err := os.WriteFile(cfg.StateTokenFile, []byte("synthetic-wait-proof-reader-"+randomSuffix(t)+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var observed atomic.Pointer[httputil.ReverseProxy]
	var outage atomic.Int32
	stateDoor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if p := observed.Load(); p != nil && outage.Load() != 1 {
			p.ServeHTTP(w, r)
			return
		}
		http.Error(w, "synthetic daemon outage", http.StatusServiceUnavailable)
	}))
	t.Cleanup(stateDoor.Close)
	var nativeLog syncBuffer
	board := startScratchDispatchOn(t, scratchDispatchOptions{binary: earlierDispatch, natsURL: natsURL, github: github, log: &nativeLog, env: []string{
		"DISPATCH_LEGION_STATE_TOKEN_DIR=" + stateDir,
		"DISPATCH_LEGION_STATE_TOKEN_URLS=" + cfg.Project + "=" + stateDoor.URL,
	}})
	var failWorkflow atomic.Bool
	var laterWakeWait atomic.Pointer[string]
	var retryEndSeen atomic.Bool
	var laterWakeFailures atomic.Int32
	origin, _ := url.Parse(board.base)
	forward := httputil.NewSingleHostReverseProxy(origin)
	forward.ModifyResponse = func(response *http.Response) error {
		if id := laterWakeWait.Load(); id != nil &&
			response.Request.Method == http.MethodPut &&
			strings.HasSuffix(response.Request.URL.Path, "/waits/"+*id+"/acknowledgement") &&
			response.StatusCode == http.StatusOK {
			retryEndSeen.Store(true)
		}
		return nil
	}
	dispatchDoor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if retryEndSeen.Load() && r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/workflow") {
			laterWakeFailures.Add(1)
			http.Error(w, "synthetic later workflow wake failure", http.StatusServiceUnavailable)
			return
		}
		if failWorkflow.Load() && r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/workflow") {
			http.Error(w, "synthetic workflow outage", http.StatusServiceUnavailable)
			return
		}
		forward.ServeHTTP(w, r)
	}))
	t.Cleanup(dispatchDoor.Close)
	board.acceptProofsAt(dispatchDoor.URL)
	cfg.DispatchURL = dispatchDoor.URL
	if err := os.WriteFile(cfg.DispatchTokenFile, []byte(board.token+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	notice := newNoticeListener()
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send" {
			_, _ = io.WriteString(w, `{}`)
			return
		}
		notice.ServeHTTP(w, r)
	}))
	t.Cleanup(listener.Close)
	cfg.EnvoyURL = listener.URL
	dispatchCall(t, board.base, http.MethodPost, "/api/v2/projects", map[string]string{"key": cfg.Project, "name": "Standing waits fixture"}, nil)
	dispatchCall(t, board.base, http.MethodPatch, "/api/v2/projects/"+cfg.Project, map[string]string{"default_repository": "acme/widgets"}, nil)
	dispatchCall(t, board.base, http.MethodPut, "/api/v1/projects/"+cfg.Project+"/legion/daemon", map[string]string{"state_url": stateDoor.URL}, nil)
	var issue scratchIssue
	dispatchCall(t, board.base, http.MethodPost, "/api/v1/issues", map[string]any{"project": cfg.Project, "title": "Two standing waits", "labels": []string{"legion"}}, &issue)
	identity := sharedScratchBroker().withDaemonIdentity(nil)
	transport, err := settledDispatch(ctx, cfg, func(key string) string { value, _ := envValue(identity, key); return value }, quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	client := daemonDispatchClient(cfg, transport, "")
	tasks := []dispatch.WorkflowTask{
		{ID: "a", Role: "tester", Type: "testing", Agent: "tester-a", Needs: []string{}, Merges: new(false)},
		{ID: "b", Role: "tester", Type: "testing", Agent: "tester-b", Needs: []string{}, Merges: new(false)},
	}
	if _, err := client.PutTaskPlan(ctx, issue.Key, workflow.PlanID(issue.Key, 1), dispatch.TaskPlanWrite{
		Generation: 1, Source: "default", Group: "owner", Tasks: tasks,
	}); err != nil {
		t.Fatal(err)
	}
	rt := fake.NewRuntime()
	rt.InPod = true
	booted := &built{}
	opts := fakeRuntime(rt, booted)
	opts.githubAPI, opts.workflowTokens, opts.outboxSweep, opts.outboxNow = github, &workflowTokenRecorder{}, 100*time.Millisecond, clock.Now
	var apply func(context.Context, string, string, intake.Fact) (intake.Result, error)
	opts.supervising = func(_ *supervisor, fn func(context.Context, string, string, intake.Fact) (intake.Result, error)) {
		apply = fn
	}
	d := startDaemon(t, cfg, opts)
	bootID := 1
	observeDaemon := func() {
		endpoint, _ := url.Parse(d.base)
		p := httputil.NewSingleHostReverseProxy(endpoint)
		p.ModifyResponse = func(response *http.Response) error {
			if outage.Load() == 2 && response.Request.URL.Query().Get("view") == "retained-waits" {
				response.Header.Del("Legion-State-View")
			}
			return nil
		}
		observed.Store(p)
	}
	observeDaemon()
	setDispatchStatus(t, board.base, issue.Key, "todo")
	startWorker := func(name string) mountedWaitWorker {
		t.Helper()
		var saved store.SavedTaskLaunch
		testwait.Eventually(t, "the real daemon to bind task "+name, func() bool {
			for _, slot := range readTypedPlan(t, client, issue.Key).Tasks {
				if slot.ID != name || slot.Attempt == "" {
					continue
				}
				launch, found, err := booted.store.LatestTaskLaunch(ctx, issue.Key, slot.Key, slot.Attempt)
				if err != nil {
					t.Fatal(err)
				}
				if found && launch.ProcessGeneration != 0 {
					for _, call := range rt.CallsOf("Spawn") {
						if call.Spec.Claim == launch.Claim {
							saved = launch
							return true
						}
					}
				}
			}
			return false
		})
		launch := lastLaunch(t, rt, saved.Claim)
		sh := dialShim(t, booted.address, launch.BootToken)
		session, secret := registerLaunch(t, d, launch)
		if status, _ := d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
			ClaimToken: saved.Claim, SessionID: session, Secret: secret, Generation: launch.Generation,
		}, false); status != http.StatusNoContent {
			t.Fatalf("ready task %s: HTTP %d", name, status)
		}
		prompt := sh.prompt()
		sh.send(shimwire.Response{ID: prompt.ID, Command: shimwire.TypePrompt, Success: true})
		sh.send(shimwire.AgentStart{DeliveryID: prompt.DeliveryID})
		testwait.Eventually(t, "working claim of task "+name, func() bool {
			c, found, err := booted.store.ReadClaim(ctx, saved.Claim)
			if err != nil {
				t.Fatal(err)
			}
			return found && c.State == supervise.StateWorking
		})
		saved.Session = session
		return mountedWaitWorker{launch: saved, shim: sh, prompt: prompt, request: api.WaitRequest{
			ClaimToken: saved.Claim, SessionID: session, Secret: secret, WaitingOn: "the check result",
		}}
	}
	legacy, native := startWorker("a"), startWorker("b")
	declareRetainedWait(t, booted.store.Pool(), apply, issue.Key, 1, legacy.request)
	var retained api.WaitView
	var snapshotAt string
	if err := store.TransactScoped(ctx, booted.store.Pool(), "record the run that the import originally saw", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `select claim, declared_wait->>'waitingOn', (declared_wait->>'declaredAt')::timestamptz,
			(declared_wait->>'wakeAt')::timestamptz from step_starts where issue=$1 and declared_wait->>'id'='retained-a'`, issue.Key).
			Scan(&retained.Claim, &retained.WaitingOn, &retained.DeclaredAt, &retained.WakeAt); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy, receipt, imported_at)
			select s.issue, $2, gen_random_uuid(), s.generation, '[]'::jsonb, jsonb_build_object('runs',jsonb_build_array(to_jsonb(s))),
			jsonb_build_object('observed_wait', s.declared_wait), now()
			from step_starts s where s.issue=$1 and s.claim=$3 and s.declared_wait->>'id'='retained-a' returning receipt::text`,
			issue.Key, cfg.Project, legacy.request.ClaimToken).Scan(&snapshotAt)
	}); err != nil {
		t.Fatal(err)
	}
	retained.ID, retained.Issue, retained.Generation, retained.Task, retained.Kind, retained.Position, retained.Attempt = "retained-a", issue.Key, 1, "a", "step", 1, 1
	deadline := clock.Now().UTC().Truncate(time.Second).Add(5 * time.Minute)
	native.request.WakeAt = deadline.Format(time.RFC3339)
	bad := native.request
	bad.WaitingOn = ""
	if status, body := d.request(http.MethodPost, "/legion/v1/claims/wait", bad, false); status != http.StatusBadRequest || !bytes.Contains(body, []byte("WAIT_TEXT_REQUIRED")) {
		t.Fatalf("invalid declaration was not refused as WAIT_TEXT_REQUIRED: HTTP %d", status)
	}
	if !strings.Contains(d.logs.String(), `"msg":"api: refused a wait request"`) || !strings.Contains(d.logs.String(), `"code":"WAIT_TEXT_REQUIRED"`) {
		t.Fatal("refusal log did not give the exact cause")
	}
	status, body := d.request(http.MethodPost, "/legion/v1/claims/wait", native.request, false)
	var declared api.WaitResponse
	if err := json.Unmarshal(body, &declared); status != http.StatusOK || err != nil || declared.Wait == nil {
		t.Fatalf("native wait declaration did not land: HTTP %d", status)
	}
	nativeWait := *declared.Wait
	nativeClaim, claimed, err := booted.store.ReadClaim(ctx, native.request.ClaimToken)
	if err != nil || !claimed || nativeClaim.ServingRun() != 1 || nativeWait.Generation != 1 ||
		nativeWait.Task != native.launch.Task || nativeWait.TaskAttempt != native.launch.Attempt ||
		nativeWait.TaskLaunch != native.launch.Launch || nativeWait.Claim != native.request.ClaimToken ||
		nativeWait.WaitingOn != native.request.WaitingOn || !nativeWait.WakeAt.Equal(deadline) {
		t.Fatal("declaration did not name its exact bound launch")
	}
	if !strings.Contains(d.logs.String(), `"msg":"wait: declared"`) || !strings.Contains(d.logs.String(), `"wait":"retained-a"`) {
		t.Fatal("no retained declaration log for the seeded wait")
	}
	retainedEnd := func() string {
		t.Helper()
		var value string
		if err := booted.store.Pool().QueryRow(ctx, `select coalesce(declared_wait->>'endCause','') from step_starts where issue=$1 and declared_wait->>'id'=$2`, issue.Key, retained.ID).Scan(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	remote, err := pgx.Connect(ctx, board.database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = remote.Close(context.Background()) })
	nativeEnd := func() (bool, string) {
		t.Helper()
		var ended bool
		var reason string
		var attempt, session, waitingOn string
		var launch uint64
		var at, wake time.Time
		if err := remote.QueryRow(ctx, `select ended_at is not null, coalesce(end_reason,''), attempt::text, launch, session, waiting_on, declared_at, wake_at
			from workflow_task_waits where issue_key=$1 and id=$2::uuid`, issue.Key, nativeWait.ID).
			Scan(&ended, &reason, &attempt, &launch, &session, &waitingOn, &at, &wake); err != nil {
			t.Fatal(err)
		}
		if waitingOn != native.request.WaitingOn || launch != native.launch.Launch || attempt != native.launch.Attempt ||
			session != native.request.SessionID || !nativeWait.DeclaredAt.Equal(at) || !deadline.Equal(wake) {
			t.Fatal("stored wait changed its original attempt, launch, session or time")
		}
		return ended, reason
	}
	if ended, _ := nativeEnd(); ended || retainedEnd() != "" {
		t.Fatal("setup did not produce both standing rows")
	}
	fmt.Println("WAIT648 both_stores_nonempty=2")
	invoke := func(path string, input []byte, args ...string) []byte {
		t.Helper()
		cmd := exec.CommandContext(ctx, path, args...)
		cmd.Env = append(fixtureenv.Isolated(t.TempDir()), "LEGION_DAEMON_URL="+d.base)
		cmd.Stdin = bytes.NewReader(input)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("fixture reader %s exited: %v", filepath.Base(path), err)
		}
		return out
	}
	probe := func(onlyIssue bool) json.RawMessage {
		t.Helper()
		return invoke("bun", wait648JSON(t, map[string]any{
			"daemon": d.base, "dispatch": board.base, "dispatchToken": board.token, "contract": api.DaemonAPIVersion(), "onlyIssue": onlyIssue,
			"claim": map[string]any{"kind": "phase-worker", "role": "tester", "claimToken": legacy.request.ClaimToken,
				"secret": legacy.request.Secret, "sessionID": legacy.request.SessionID, "issue": issue.Key, "tree": issue.Key, "generation": legacy.launch.ProcessGeneration},
		}), os.Getenv("WAIT648_READER"))
	}
	old := func(path string) json.RawMessage {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, d.base+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+testOperatorToken)
		added, ok := api.ContractNumber(20270102025230)
		if !ok {
			t.Fatal("the native task-wait read contract is missing")
		}
		req.Header.Set("Legion-Plugin-Contract", strconv.Itoa(added-1))
		resp, err := d.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK || err != nil || !json.Valid(data) {
			t.Fatalf("old contract did not serve %s: HTTP %d", path, resp.StatusCode)
		}
		return data
	}
	capture := func() mountedWaitCapture {
		t.Helper()
		tool := probe(false)
		var reader struct {
			IssueText string `json:"issueText"`
		}
		if err := json.Unmarshal(tool, &reader); err != nil || reader.IssueText == "" {
			t.Fatal("missing issue read from mounted reader")
		}
		var got string
		if err := booted.store.Pool().QueryRow(ctx, `select receipt::text from task_workflow_imports where issue=$1`, issue.Key).Scan(&got); err != nil || got != snapshotAt {
			t.Fatal("the historical import receipt moved")
		}
		args := []string{"state", "--operator-token-file", cfg.OperatorTokenFile}
		return mountedWaitCapture{Tool: tool, IssueText: reader.IssueText, Boot: bootID,
			JSON: invoke(os.Getenv("WAIT648_LEGION"), nil, append(args, "--json")...), Plain: string(invoke(os.Getenv("WAIT648_LEGION"), nil, args...)),
			OlderRecord: old("/legion/v1/issues/" + issue.Key + "/record"), OlderState: old("/legion/v1/state"),
			ReceiptDigest: fmt.Sprintf("%x", sha256.Sum256([]byte(got))),
		}
	}
	out := map[string]any{"issue": issue.Key, "retained": retained,
		"native": mountedNativeWait{WaitView: nativeWait, DispatchSession: native.request.SessionID}}
	if earlierDispatch != "" {
		var got api.Issue
		if code, body := d.request(http.MethodGet, "/legion/v1/issues/"+issue.Key+"/record", nil, true); code != http.StatusOK || json.Unmarshal(body, &got) != nil || got.Key != issue.Key {
			t.Fatal("negative control did not reach read_record")
		}
		if len(got.Waits) > 1 {
			t.Fatal("the exact baseline did not falsify standing waits visibility")
		}
		fmt.Printf("WAIT648 baseline_red_each_store=1 mounted_read_waits=%d\n", len(got.Waits))
		if order == "retained-first" {
			executable := os.Getenv("WAIT648_CARRY_CANDIDATE")
			if !filepath.IsAbs(executable) {
				t.Fatal("earlier writer requires the exact candidate test binary")
			}
			native.shim.send(shimwire.AgentEnd{})
			native.shim.send(shimwire.PromptResult{ID: native.prompt.ID, AgentInvoked: true})
			path := "/legion/v1/operator/claims/" + string(native.request.ClaimToken) + "/stop"
			if status, _ := d.request(http.MethodPost, path, nil, true); status != http.StatusOK {
				t.Fatalf("stop the earlier writer's holder while keeping its wait: HTTP %d", status)
			}
			if ended, reason := nativeEnd(); ended || reason != "" {
				t.Fatal("stop ended the original wait before the carry proof")
			}
			d.stop()
			carryCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
			defer cancel()
			cmd := exec.CommandContext(carryCtx, executable, "-test.run", "^TestMountedStandingWait648EarlierWriterCarry$", "-test.v", "-test.timeout=40s")
			cmd.Env = sharedScratchBroker().withDaemonIdentity(append(fixtureenv.Isolated(t.TempDir()), "WAIT648_CARRY_CHILD=1"))
			cmd.Stdin = bytes.NewReader(wait648JSON(t, wait648CarryInput{
				Config: cfg, GitHub: github, Issue: issue.Key, DispatchDSN: board.database, Native: nativeWait,
			}))
			got, err := cmd.Output()
			if err != nil || strings.Count(string(got), "WAIT648 earlier_writer_carry=1 recorded_boots=2 exact_prior_wait=1") != 1 ||
				strings.Count(string(got), "WAIT648 earlier_writer_operator_retry=1 legacy_empty_cause=1 same_wait=1") != 1 {
				t.Fatalf("candidate carry child did not prove the original wait and old-server retry (exit=%v)", err)
			}
			fmt.Println("WAIT648 earlier_writer_carry=1 recorded_boots=2 exact_prior_wait=1")
			if ended, reason := nativeEnd(); !ended || reason != "" {
				t.Fatal("candidate retry did not leave the original wait ended in the earlier Dispatch")
			}
			fmt.Println("WAIT648 earlier_writer_operator_retry=1 legacy_empty_cause=1 same_wait=1")
		}
		return nil
	}
	out["both"] = capture()
	nativeDeclarations := 0
	for line := range strings.Lines(nativeLog.String()) {
		var row struct {
			Message  string    `json:"message"`
			Issue    string    `json:"issue"`
			Wait     string    `json:"wait"`
			Attempt  string    `json:"attempt"`
			Launch   uint64    `json:"launch"`
			Declared time.Time `json:"declared_at"`
			Wake     time.Time `json:"wake_at"`
		}
		if json.Unmarshal([]byte(line), &row) == nil && row.Message == "a native task wait was recorded" &&
			row.Issue == issue.Key && row.Wait == nativeWait.ID && row.Attempt == native.launch.Attempt &&
			row.Launch == native.launch.Launch && row.Declared.Equal(nativeWait.DeclaredAt) && row.Wake.Equal(deadline) {
			nativeDeclarations++
		}
	}
	if nativeDeclarations != 1 {
		t.Fatalf("native declaration log names the exact launch and times %d times, want once", nativeDeclarations)
	}
	checkDispatchEndAudit := func(wait api.WaitView, session string, cause report.WaitEndReason) {
		t.Helper()
		var endedAt time.Time
		if err := remote.QueryRow(ctx, `select ended_at from workflow_task_waits
			where issue_key=$1 and id=$2::uuid`, issue.Key, wait.ID).Scan(&endedAt); err != nil || endedAt.IsZero() {
			t.Fatal("Dispatch has no committed end timestamp for the audited wait")
		}
		testwait.Eventually(t, "Dispatch to log the committed native wait end", func() bool {
			count := 0
			for line := range strings.Lines(nativeLog.String()) {
				var row struct {
					Message string               `json:"message"`
					Issue   string               `json:"issue"`
					Wait    string               `json:"wait"`
					Owner   string               `json:"owner"`
					Attempt string               `json:"attempt"`
					Launch  uint64               `json:"launch"`
					Cause   report.WaitEndReason `json:"end_reason"`
					EndedAt time.Time            `json:"ended_at"`
				}
				if json.Unmarshal([]byte(line), &row) != nil || row.Message != "a native task wait ended" ||
					row.Wait != wait.ID {
					continue
				}
				if row.Issue != issue.Key || row.Owner != session || row.Attempt != wait.TaskAttempt ||
					row.Launch != wait.TaskLaunch || row.Cause != cause || !row.EndedAt.Equal(endedAt) {
					t.Fatal("Dispatch's end audit did not describe the committed wait")
				}
				count++
			}
			if count > 1 {
				t.Fatal("Dispatch logged more than one end for the same wait")
			}
			return count == 1
		})
	}
	fmt.Printf("WAIT648 %s native_declaration_logs=1\n", order)
	if order == "retained-first" {
		const foreignKey, foreignProject, foreignWait = "FWR-1", "FWR", "foreign-wait"
		if err := store.TransactScoped(ctx, booted.store.Pool(), "seed an actually populated foreign record", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
			issueTag, err := tx.Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
				select $2, $2, $3, 'Foreign issue', phase, generation, status, rank, last_dispatch_seq from issues where key=$1`,
				issue.Key, foreignKey, foreignProject)
			if err != nil || issueTag.RowsAffected() != 1 {
				return fmt.Errorf("foreign seed issue rows=%d: %v", issueTag.RowsAffected(), err)
			}
			waitTag, err := tx.Exec(ctx, `insert into step_starts (issue, generation, task, kind, place, starts, agent, started_at, run, claim, declared_wait)
				select $2, generation, task, kind, place, starts, agent, started_at, run, claim, jsonb_set(declared_wait,'{id}',to_jsonb($3::text))
				from step_starts where issue=$1 and declared_wait->>'id'='retained-a'`, issue.Key, foreignKey, foreignWait)
			if err != nil || waitTag.RowsAffected() != 1 {
				return fmt.Errorf("foreign seed wait rows=%d: %v", waitTag.RowsAffected(), err)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		view := func(key string) (int, []byte) {
			t.Helper()
			token, err := os.ReadFile(cfg.StateTokenFile)
			if err != nil {
				t.Fatal("scratch state token unavailable")
			}
			return dispatchAnswerWith(t, d.base, http.MethodGet, "/legion/v1/issues/"+key+"/record?view=retained-waits", nil,
				bearing(strings.TrimSpace(string(token))))
		}
		if status, body := view(issue.Key); status != http.StatusOK || !bytes.Contains(body, []byte(retained.ID)) {
			t.Fatalf("state token did not read a populated local retained view: HTTP %d", status)
		}
		if status, body := view(foreignKey); status != http.StatusNotFound ||
			!bytes.Contains(body, []byte("RECORD_NOT_FOUND")) || bytes.Contains(body, []byte(foreignWait)) {
			t.Fatalf("state token did not refuse the seeded foreign project: HTTP %d", status)
		}
		outside := func(r *http.Request) { r.Header.Set("X-Dispatch-User", "fixture-outside@example.test") }
		issuePath := "/api/v2/issues/" + issue.Key + "?include=legion&exclude=artifacts"
		if status, body := dispatchAnswerWith(t, board.base, http.MethodGet, issuePath, nil, outside); status != http.StatusOK || !bytes.Contains(body, []byte(retained.ID)) {
			t.Fatalf("outside view did not first see the populated public issue: HTTP %d", status)
		}
		changed, err := remote.Exec(ctx, `update projects set visibility='private', owner='smoke' where key=$1 and visibility='public'`, cfg.Project)
		if err != nil || changed.RowsAffected() != 1 {
			t.Fatal("could not make the populated test issue private")
		}
		status, forbidden := dispatchAnswerWith(t, board.base, http.MethodGet, issuePath, nil, outside)
		restored, err := remote.Exec(ctx, `update projects set visibility='public' where key=$1 and visibility='private'`, cfg.Project)
		if err != nil || restored.RowsAffected() != 1 {
			t.Fatal("could not restore the fixture's public view")
		}
		if status != http.StatusNotFound || bytes.Contains(forbidden, []byte(retained.ID)) || bytes.Contains(forbidden, []byte(nativeWait.ID)) {
			t.Fatalf("the same viewer could read the hidden issue or its waits: HTTP %d", status)
		}
		fmt.Println("WAIT648 foreign_project_refused=1 hidden_issue_refused=1")
		foreign := workflowConfigWith(t, testConfigOn(t, testpg.Clone(t, "legion_foreign_waits")), natsURL,
			func(*testing.T, string) string { return dispatchDoor.URL })
		if foreign.PostgresDSN == cfg.PostgresDSN {
			t.Fatal("the foreign daemon needs a separate launch journal")
		}
		foreign.EnvoyURL = listener.URL
		if err := os.WriteFile(foreign.DispatchTokenFile, []byte(board.token+"\n"), 0600); err != nil {
			t.Fatal("could not configure the isolated foreign daemon")
		}
		dispatchCall(t, board.base, http.MethodPost, "/api/v2/projects",
			map[string]string{"key": foreign.Project, "name": "Foreign native wait viewer"}, nil)
		foreignBoot := &built{}
		foreignOpts := fakeRuntime(fake.NewRuntime(), foreignBoot)
		foreignOpts.githubAPI, foreignOpts.workflowTokens = github, &workflowTokenRecorder{}
		other := startDaemon(t, foreign, foreignOpts)
		if launches, err := foreignBoot.store.TaskLaunches(ctx, issue.Key, native.launch.Task); err != nil || len(launches) != 0 {
			t.Fatal("the non-owning daemon has a local journal for the native wait")
		}
		if status, body := other.request(http.MethodGet, "/legion/v1/state", nil, true); status != http.StatusOK ||
			bytes.Contains(body, []byte(issue.Key)) || bytes.Contains(body, []byte(nativeWait.ID)) {
			t.Fatalf("the non-owning daemon leaked the foreign native wait into state: HTTP %d", status)
		}
		if status, body := other.request(http.MethodGet, "/legion/v1/issues/"+issue.Key+"/record", nil, true); status != http.StatusNotFound || bytes.Contains(body, []byte(nativeWait.ID)) {
			t.Fatalf("the non-owning daemon gave the foreign native wait through issue record: HTTP %d", status)
		}
		var ownerRead struct {
			IssueText string `json:"issueText"`
		}
		if err := json.Unmarshal(probe(true), &ownerRead); err != nil ||
			strings.Count(ownerRead.IssueText, nativeWait.ID) != 1 {
			t.Fatal("the Dispatch issue lost the real native wait that is foreign to the other daemon")
		}
		fmt.Println("WAIT648 foreign_native_visible_in_owner_dispatch=1 foreign_native_in_daemon=0 foreign_launch_journal=0")

		const blockerTitle = "Private blocker sentinel"
		var blocker scratchIssue
		dispatchCall(t, board.base, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": foreign.Project, "title": blockerTitle}, &blocker)
		if blocker.Key == "" {
			t.Fatal("the private blocker fixture has no issue key")
		}
		privateReason := "the blocker " + blocker.Key
		setReason := func(from, to string) {
			t.Helper()
			if err := store.TransactScoped(ctx, booted.store.Pool(), "set the controlled private blocker text", treelock.Exclusive(),
				func(ctx context.Context, tx pgx.Tx) error {
					tag, err := tx.Exec(ctx, `update step_starts set declared_wait=jsonb_set(declared_wait,'{waitingOn}',to_jsonb($4::text))
						where issue=$1 and declared_wait->>'id'=$2 and declared_wait->>'waitingOn'=$3 and declared_wait->>'endedAt' is null`,
						issue.Key, retained.ID, from, to)
					if err != nil || tag.RowsAffected() != 1 {
						return fmt.Errorf("controlled retained wait reason rows=%d: %v", tag.RowsAffected(), err)
					}
					return nil
				}); err != nil {
				t.Fatal(err)
			}
			tag, err := remote.Exec(ctx, `update workflow_task_waits set waiting_on=$4
				where issue_key=$1 and id=$2::uuid and waiting_on=$3 and ended_at is null`, issue.Key, nativeWait.ID, from, to)
			if err != nil || tag.RowsAffected() != 1 {
				t.Fatal("could not change the controlled native wait reason")
			}
		}
		setReason(retained.WaitingOn, privateReason)
		origin, _ := url.Parse(board.base)
		personProxy := httputil.NewSingleHostReverseProxy(origin)
		readBlocked := func(identity func(*http.Request)) string {
			person := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				r.Header.Del("Authorization")
				identity(r)
				personProxy.ServeHTTP(w, r)
			}))
			defer person.Close()
			t.Helper()
			var answer struct {
				IssueText string `json:"issueText"`
			}
			raw := invoke("bun", wait648JSON(t, map[string]any{
				"daemon": d.base, "dispatch": person.URL, "dispatchToken": board.token, "onlyIssue": true,
				"claim": map[string]any{"issue": issue.Key},
			}), os.Getenv("WAIT648_READER"))
			if err := json.Unmarshal(raw, &answer); err != nil || !strings.Contains(answer.IssueText, "Two standing waits") {
				t.Fatal("the visible waiting issue could not be read")
			}
			return answer.IssueText
		}
		beforePrivacy := readBlocked(outside)
		if !strings.Contains(beforePrivacy, privateReason) {
			t.Fatal("the public blocker was not visible before the privacy change")
		}
		if tag, err := remote.Exec(ctx, `update projects set visibility='private', owner='smoke' where key=$1 and visibility='public'`, foreign.Project); err != nil || tag.RowsAffected() != 1 {
			t.Fatal("could not make only the blocker project private")
		}
		afterPrivacy := readBlocked(outside)
		ownerPrivacy := readBlocked(signedInAsThePerson)
		setReason(privateReason, retained.WaitingOn)
		if strings.Contains(afterPrivacy, blocker.Key) || strings.Contains(afterPrivacy, blockerTitle) {
			t.Fatal("the visible waiting issue leaked the private blocker")
		}
		out["waitReasonVisibility"] = map[string]string{
			"blocker": blocker.Key, "public": beforePrivacy, "private": afterPrivacy, "owner": ownerPrivacy,
		}
		other.stop()
		fmt.Println("WAIT648 private_native_and_retained=2 public_read=1 owner_read=1 restricted_read=1")
	}
	if outage.Swap(1) != 0 {
		t.Fatal("daemon read relay already unavailable")
	}
	var fallback struct {
		IssueText string `json:"issueText"`
	}
	if err := json.Unmarshal(probe(true), &fallback); err != nil || !strings.Contains(fallback.IssueText, nativeWait.ID) ||
		strings.Contains(fallback.IssueText, retained.ID) || !strings.Contains(fallback.IssueText, "Retained waits: unavailable") {
		t.Fatal("Dispatch failed to distinguish daemon outage while keeping the native wait")
	}
	firstFallback := fallback.IssueText
	outage.Store(2)
	if err := json.Unmarshal(probe(true), &fallback); err != nil || !strings.Contains(fallback.IssueText, nativeWait.ID) ||
		strings.Contains(fallback.IssueText, retained.ID) || !strings.Contains(fallback.IssueText, "Retained waits: unavailable") {
		t.Fatal("Dispatch treated an old daemon's unsupported response as a completed, empty retained read")
	}
	out["dispatchFallbacks"] = []string{firstFallback, fallback.IssueText}
	outage.Store(0)
	failWorkflow.Store(true)
	out["unavailable"] = capture()
	failWorkflow.Store(false)
	news := func(worker mountedWaitWorker, id string) {
		t.Helper()
		status, body := d.request(http.MethodPost, "/legion/v1/claims/wait-news", api.WaitNewsRequest{
			ClaimToken: worker.request.ClaimToken, SessionID: worker.request.SessionID, Secret: worker.request.Secret, WaitID: id,
		}, false)
		var answer api.WaitNewsResponse
		if status != http.StatusOK || json.Unmarshal(body, &answer) != nil || !answer.Ended {
			t.Fatalf("matching input did not end its own wait: HTTP %d", status)
		}
	}
	native.shim.send(shimwire.AgentEnd{})
	native.shim.send(shimwire.PromptResult{ID: native.prompt.ID, AgentInvoked: true})
	saveTurn := func(number uint64, name string, saved []string, compacting bool) {
		t.Helper()
		now := clock.Now().UTC()
		stored, err := booted.store.SaveTurnEnd(ctx, native.request.ClaimToken, shimwire.LauncherTurnEnded{
			ID: name, Generation: native.launch.ProcessGeneration, Session: native.request.SessionID,
			End: shimwire.LauncherTurnEnd{Turn: name, Number: number, Saved: saved,
				At: now, Reason: launcherwire.EndReasonCompleted, Compaction: compacting},
		}, now)
		if err != nil || !stored {
			t.Fatalf("the real turn journal did not save %s", name)
		}
	}
	var settlementLog syncBuffer
	reconcileWaits := func() {
		t.Helper()
		view := readTypedPlan(t, client, issue.Key)
		w := &workflowRuntime{pool: booted.store.Pool(), dispatch: client, now: clock.Now,
			log: slog.New(slog.NewJSONHandler(&settlementLog, nil))}
		if _, err := w.endTaskWaits(ctx, view); err != nil {
			t.Fatal("wait reconciliation failed on the real Dispatch snapshot")
		}
	}
	sawNativeEnd := func(lines string, wait api.WaitView, reason report.WaitEndReason) bool {
		for line := range strings.Lines(lines) {
			var row struct {
				Message string               `json:"msg"`
				Issue   string               `json:"issue"`
				Wait    string               `json:"wait"`
				Attempt string               `json:"attempt"`
				Launch  uint64               `json:"launch"`
				Reason  report.WaitEndReason `json:"reason"`
			}
			if json.Unmarshal([]byte(line), &row) == nil && row.Message == "a declared wait is over" &&
				row.Issue == issue.Key && row.Wait == wait.ID && row.Attempt == wait.TaskAttempt &&
				row.Launch == wait.TaskLaunch && row.Reason == reason {
				return true
			}
		}
		return false
	}
	checkDispatchStanding := func(c mountedWaitCapture, retainedStanding, nativeStanding bool) {
		t.Helper()
		if strings.Contains(c.IssueText, "Retained waits: unavailable") ||
			strings.Count(c.IssueText, retained.ID) != asCount648(retainedStanding) ||
			strings.Count(c.IssueText, nativeWait.ID) != asCount648(nativeStanding) {
			t.Fatal("one Dispatch issue read did not identify exactly the still-standing waits")
		}
	}
	restart := func() {
		t.Helper()
		d.stop()
		rebindHeldPorts(t, &cfg)
		d = startDaemon(t, cfg, opts)
		bootID++
		observeDaemon()
	}
	if order == "retained-first" {
		news(legacy, retained.ID)
		if ended, _ := nativeEnd(); ended || retainedEnd() != "news reached the session" {
			t.Fatal("matching retained news touched the native wait or gave the wrong retained cause")
		}
	} else {
		saveTurn(1, "declare", []string{nativeWait.ID}, false)
		saveTurn(2, "compact", nil, true)
		reconcileWaits()
		if ended, _ := nativeEnd(); ended {
			t.Fatal("compaction ended the selected wait")
		}
		saveTurn(3, "later", nil, false)
		reconcileWaits()
		if ended, reason := nativeEnd(); !ended || reason != string(report.WaitEndInterrupted) || retainedEnd() != "" {
			t.Fatal("native interruption touched the retained wait or gave the wrong native cause")
		}
		if !sawNativeEnd(settlementLog.String(), nativeWait, report.WaitEndInterrupted) &&
			!sawNativeEnd(d.logs.String(), nativeWait, report.WaitEndInterrupted) {
			t.Fatal("the mounted reconciliation log omitted the exact interruption")
		}
		checkDispatchEndAudit(nativeWait, native.request.SessionID, report.WaitEndInterrupted)
		lateID := uuid.NewString()
		saveTurn(4, "late-declare", []string{lateID}, false)
		saveTurn(5, "late-later", nil, false)
		reconcileWaits()
		var rows int
		if err := remote.QueryRow(ctx, `select count(*) from workflow_task_waits where issue_key=$1 and id=$2::uuid`, issue.Key, lateID).Scan(&rows); err != nil || rows != 0 {
			t.Fatal("late-publication control observed a declaration before sending it")
		}
		late, err := client.DeclareTaskWait(ctx, issue.Key, lateID, report.TaskWaitDeclaration{
			TaskWaitProof: native.launch.TaskWaitProof(), WaitingOn: native.request.WaitingOn, WakeAt: deadline,
		})
		if err != nil || !late.Current || late.Attempt != nativeWait.TaskAttempt || late.Launch != nativeWait.TaskLaunch {
			t.Fatal("late declaration did not bind to the original native launch")
		}
		reconcileWaits()
		var lateCause string
		if err := remote.QueryRow(ctx, `select coalesce(end_reason,'') from workflow_task_waits where issue_key=$1 and id=$2::uuid`, issue.Key, lateID).Scan(&lateCause); err != nil || lateCause != string(report.WaitEndInterrupted) {
			t.Fatal("the original saved request did not end as interrupted after late publication")
		}
		lateWait := nativeWait
		lateWait.ID = lateID
		if !sawNativeEnd(settlementLog.String(), lateWait, report.WaitEndInterrupted) &&
			!sawNativeEnd(d.logs.String(), lateWait, report.WaitEndInterrupted) {
			t.Fatal("the late declaration's interruption log did not name it")
		}
		checkDispatchEndAudit(lateWait, native.request.SessionID, report.WaitEndInterrupted)
		claimPath := "/legion/v1/operator/claims/" + string(native.request.ClaimToken)
		if status, _ := d.request(http.MethodPost, claimPath+"/stop", nil, true); status != http.StatusOK {
			t.Fatalf("stop native fixture claim before retry: HTTP %d", status)
		}
		if status, _ := d.request(http.MethodPost, claimPath+"/retry", nil, true); status != http.StatusAccepted {
			t.Fatalf("retry native fixture claim: HTTP %d", status)
		}
		testwait.Eventually(t, "the approved retry to produce a new launch of the same attempt", func() bool {
			launch, found, err := booted.store.LatestTaskLaunch(ctx, issue.Key, native.launch.Task, native.launch.Attempt)
			if err != nil {
				t.Fatal(err)
			}
			return found && launch.Launch == native.launch.Launch+1
		})
		if ended, reason := nativeEnd(); !ended || reason != string(report.WaitEndInterrupted) {
			t.Fatal("retry assigned the ended wait to another launch")
		}
		fmt.Println("WAIT648 later_turn=1 compaction_kept=1 delayed_publication=1 same_attempt_retry=1")
		survivor := capture()
		checkDispatchStanding(survivor, true, false)
		out["survivor"] = survivor
		retried := startWorker("b")
		retryDeadline := deadline.Add(time.Minute)
		retried.request.WakeAt = retryDeadline.Format(time.RFC3339)
		retried.request.WaitingOn = "the replacement check result"
		status, body := d.request(http.MethodPost, "/legion/v1/claims/wait", retried.request, false)
		var next api.WaitResponse
		if status != http.StatusOK || json.Unmarshal(body, &next) != nil || next.Wait == nil ||
			next.Wait.ID == nativeWait.ID || next.Wait.Generation != nativeWait.Generation ||
			next.Wait.Task != retried.launch.Task || next.Wait.TaskAttempt != retried.launch.Attempt ||
			next.Wait.TaskLaunch != retried.launch.Launch || next.Wait.TaskLaunch != nativeWait.TaskLaunch+1 ||
			next.Wait.Claim != retried.request.ClaimToken || next.Wait.WaitingOn != retried.request.WaitingOn ||
			!next.Wait.WakeAt.Equal(retryDeadline) {
			t.Fatalf("replacement wait did not bind to the retry launch: HTTP %d", status)
		}
		if retried.launch.ProcessGeneration == next.Wait.Generation {
			t.Fatal("the fixture did not separate the relaunch process counter from the declared issue generation")
		}
		var asStored, dueStored time.Time
		var whyStored, sessionStored string
		if err := remote.QueryRow(ctx, `select declared_at, wake_at, waiting_on, session from workflow_task_waits
			where issue_key=$1 and id=$2::uuid`, issue.Key, next.Wait.ID).
			Scan(&asStored, &dueStored, &whyStored, &sessionStored); err != nil ||
			!asStored.Equal(next.Wait.DeclaredAt) || !dueStored.Equal(retryDeadline) ||
			whyStored != retried.request.WaitingOn || sessionStored != retried.request.SessionID {
			t.Fatal("the replacement wait declaration and Dispatch's stored receipt differ")
		}
		type endReceipt struct {
			At    time.Time
			Cause string
			Count int
		}
		readEnd := func(id string) endReceipt {
			t.Helper()
			var receipt endReceipt
			var at *time.Time
			if err := remote.QueryRow(ctx, `select count(*), max(ended_at), coalesce(max(end_reason),'')
				from workflow_task_waits where issue_key=$1 and id=$2::uuid`, issue.Key, id).
				Scan(&receipt.Count, &at, &receipt.Cause); err != nil || receipt.Count != 1 {
				t.Fatal("the named wait does not have exactly one durable row")
			}
			if at != nil {
				receipt.At = at.UTC()
			}
			return receipt
		}
		oldEnd, newOpen := readEnd(nativeWait.ID), readEnd(next.Wait.ID)
		if oldEnd.At.IsZero() || oldEnd.Cause != "interrupted" || !newOpen.At.IsZero() || newOpen.Cause != "" {
			t.Fatal("fixture needs a durably interrupted W1 and a still-open W2")
		}
		lateNews := api.WaitNewsRequest{
			ClaimToken: retried.request.ClaimToken, SessionID: retried.request.SessionID,
			Secret: retried.request.Secret, WaitID: nativeWait.ID,
		}
		refuseStale := func() {
			t.Helper()
			status, body := d.request(http.MethodPost, "/legion/v1/claims/wait-news", lateNews, false)
			var stale api.WaitNewsResponse
			if status != http.StatusOK || json.Unmarshal(body, &stale) != nil || stale.Ended {
				t.Fatalf("same-key news for W1 was not an inert reply: HTTP %d", status)
			}
			if readEnd(nativeWait.ID) != oldEnd || readEnd(next.Wait.ID) != newOpen {
				t.Fatal("stale W1 input changed the durable receipt of W1 or W2")
			}
		}
		refuseStale()
		restart()
		out["replacement"] = mountedNativeWait{WaitView: *next.Wait, DispatchSession: retried.request.SessionID}
		out["replacementRestart"] = capture()
		refuseStale()
		checkDispatchEndAudit(nativeWait, native.request.SessionID, report.WaitEndInterrupted)
		fmt.Println("WAIT648 w1_same_key_replayed=1 w2_open_after_restart=1 receipts_unchanged=2")
		retriedPath := "/legion/v1/operator/claims/" + string(retried.request.ClaimToken)
		if status, _ := d.request(http.MethodPost, retriedPath+"/stop", nil, true); status != http.StatusOK {
			t.Fatalf("stop before separate retry of the open wait: HTTP %d", status)
		}
		if got := readEnd(next.Wait.ID); got != newOpen {
			t.Fatal("fixture does not have an open wait after stop and before retry")
		}
		laterWakeWait.Store(&next.Wait.ID)
		status, _ = d.request(http.MethodPost, retriedPath+"/retry", nil, true)
		if status != http.StatusAccepted || !retryEndSeen.Load() {
			t.Fatalf("operator retry did not commit the wait end before queuing its wake: HTTP %d", status)
		}
		testwait.Eventually(t, "the queued wake to hit the injected workflow refusal", func() bool {
			return laterWakeFailures.Load() > 0
		})
		if got := readEnd(next.Wait.ID); got.At.IsZero() || got.Cause != "operator_retry" || readEnd(nativeWait.ID) != oldEnd {
			t.Fatal("later wake failure lost the retry's durable cause or changed W1")
		}
		checkDispatchEndAudit(*next.Wait, retried.request.SessionID, report.WaitEndReason("operator_retry"))
		fmt.Println("WAIT648 committed_end_audit=interrupted,delayed_interrupted,operator_retry")
		retryEndSeen.Store(false)
		fmt.Println("WAIT648 open_retry=1 later_wake_failure=1 durable_retry_cause=1")
	}
	if order == "retained-first" {
		survivor := capture()
		checkDispatchStanding(survivor, false, true)
		out["survivor"] = survivor
		restart()
	}
	restarted := capture()
	checkDispatchStanding(restarted, order == "native-first", order == "retained-first")
	out["restarted"] = restarted
	if order == "retained-first" {
		clock.pass(max(0, deadline.Sub(clock.Now())))
		testwait.Eventually(t, "the exact native wait deadline to settle in Dispatch", func() bool {
			ended, reason := nativeEnd()
			return ended && reason == string(report.WaitEndDeadline)
		})
		checkDispatchEndAudit(nativeWait, native.request.SessionID, report.WaitEndDeadline)
		fmt.Println("WAIT648 committed_end_audit=deadline")
	} else {
		news(legacy, retained.ID)
		if cause := retainedEnd(); cause != "news reached the session" {
			t.Fatal("the retained wait did not end for its own matching news")
		}
	}
	var retainedEndLogs int
	for line := range strings.Lines(retainedLog.String()) {
		var fields struct {
			Message string `json:"msg"`
			ID      string `json:"wait"`
			Cause   string `json:"cause"`
		}
		if json.Unmarshal([]byte(line), &fields) == nil && fields.Message == "wait: ended" &&
			fields.ID == retained.ID && fields.Cause == "news reached the session" {
			retainedEndLogs++
		}
	}
	if retainedEndLogs != 1 {
		t.Fatalf("retained wait end logged %d exact matching causes, want one", retainedEndLogs)
	}
	empty := capture()
	checkDispatchStanding(empty, false, false)
	out["empty"] = empty
	if order == "retained-first" {
		declare := func(worker mountedWaitWorker, reason string, after time.Duration) mountedNativeWait {
			t.Helper()
			id := uuid.NewString()
			due := clock.Now().UTC().Add(after).Truncate(time.Microsecond)
			written, err := client.DeclareTaskWait(ctx, issue.Key, id, report.TaskWaitDeclaration{
				TaskWaitProof: worker.launch.TaskWaitProof(), WaitingOn: reason, WakeAt: due,
			})
			if err != nil || !written.Current || written.ID != id || written.Task != worker.launch.Task ||
				written.Attempt != worker.launch.Attempt || written.Launch != worker.launch.Launch ||
				written.Session != worker.request.SessionID || !written.WakeAt.Equal(due) || written.WaitingOn != reason {
				t.Fatal("Dispatch did not establish the exact current wait for the sibling case")
			}
			return mountedNativeWait{DispatchSession: worker.request.SessionID, WaitView: api.WaitView{
				ID: id, Issue: issue.Key, Kind: "task", Generation: 1, Task: worker.launch.Task,
				Claim: worker.request.ClaimToken, TaskAttempt: worker.launch.Attempt, TaskLaunch: worker.launch.Launch,
				WaitingOn: reason, WakeAt: due, DeclaredAt: written.DeclaredAt,
			}}
		}
		foreign := declare(native, "the external worker's check", 10*time.Minute)
		if err := store.TransactScoped(ctx, booted.store.Pool(), "remove one synthetic local journal entry", treelock.Exclusive(),
			func(ctx context.Context, tx pgx.Tx) error {
				tag, err := tx.Exec(ctx, `delete from task_agent_launches
					where issue=$1 and task_key=$2 and attempt::text=$3 and launch=$4 and session=$5 and claim_token=$6`,
					issue.Key, foreign.Task, foreign.TaskAttempt, foreign.TaskLaunch, foreign.DispatchSession, foreign.Claim)
				if err != nil || tag.RowsAffected() != 1 {
					return fmt.Errorf("could not remove the exact scratch launch row (rows=%d): %v", tag.RowsAffected(), err)
				}
				return nil
			}); err != nil {
			t.Fatal(err)
		}
		stillForeign := func() {
			t.Helper()
			if _, found, err := store.TaskWaitLaunch(ctx, booted.store.Pool(), issue.Key, foreign.Task, foreign.TaskAttempt, foreign.TaskLaunch); err != nil || found {
				t.Fatal("the candidate daemon unexpectedly has a journal row for the foreign wait")
			}
		}
		stillForeign()
		out["foreignOnly"] = capture()
		local := declare(legacy, "the local worker's check", 12*time.Minute)
		if local.Claim == foreign.Claim || local.TaskAttempt == foreign.TaskAttempt || local.ID == foreign.ID {
			t.Fatal("the sibling did not have a separate launch identity")
		}
		localRow, found, err := store.TaskWaitLaunch(ctx, booted.store.Pool(), issue.Key, local.Task, local.TaskAttempt, local.TaskLaunch)
		if err != nil || !found || localRow.Claim != local.Claim || localRow.Session != local.DispatchSession {
			t.Fatal("the current local sibling has no exact journal row")
		}
		out["foreignWithLocal"] = capture()
		stillForeign()
		out["foreignWait"], out["localSibling"] = foreign, local
		fmt.Println("WAIT648 foreign_current_only_incomplete=1 local_sibling_preserved=1")
	}
	fmt.Printf("WAIT648 %s lifecycles=2 stored_identity_checks=2 log_refusals=1\n", order)
	return out
}

func asCount648(yes bool) int {
	if yes {
		return 1
	}
	return 0
}

func wait648JSON(t *testing.T, value any) []byte {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return data
}
