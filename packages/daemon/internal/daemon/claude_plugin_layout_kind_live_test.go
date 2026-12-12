//go:build e2e

package daemon

// The hosted capture stage runs the real image's Claude Code, bridge, MCP server and plugins.
// It deliberately reads no debug-log or pod-log syntax: real head/control captures must precede
// the evidence reader. Typed API, model and claim observations coordinate all three launches,
// including the older-image control whose plugin sends no activity.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// layoutLogLimit bounds every captured stream; crossing it fails rather than truncating.
const layoutLogLimit = 32 << 20

// layoutStallTimer is above the 90-minute driver deadline, so no stall timer fires during capture.
const layoutStallTimer = "7200000"

var layoutStallTimers = []string{"LEGION_STALL_RESUME_MS", "LEGION_STALL_REMINDER_MS", "LEGION_STALL_WAITING_MS"}

type layoutCaptureRun struct {
	t                       *testing.T
	ctx                     context.Context
	dir, work, project      string
	ptoken, headImage       string
	storeDSN, kubectl       string
	kubeconfig, kubeContext string
	tools                   *roleProfileRun
	board                   *liveDispatch
	front                   *roleProfileDispatch
	model                   *modelStandin
	answers                 *layoutAPIRecorder
	st                      *store.Store
	rc                      *rest.Config
	kube                    kubernetes.Interface
	apiSocket, streamSocket *os.File
	apiPort, streamPort     int
	github, leakCheck       string
	log                     *slog.Logger
	d                       *daemon
	cfg                     config.Config
	launches                []*layoutLaunchCapture
	operator                []layoutOperatorCapture
}

// These records contain observations only. In particular Activity.Found=false is a successful
// read of an absent report, not a failed read, and no field claims that a plugin loaded.
type layoutLaunchCapture struct {
	Name              string                `json:"name"`
	Claim             claim.Token           `json:"claim"`
	Generation        uint64                `json:"generation"`
	Session           string                `json:"session"`
	ConfiguredImage   string                `json:"configuredImage"`
	Pod               layoutPodCapture      `json:"pod"`
	TaskMarker        string                `json:"taskMarker"`
	DeliveredAt       time.Time             `json:"deliveredAt"`
	MarkerRequests    int                   `json:"markerRequests"`
	LastTurnStart     *time.Time            `json:"lastTurnStart"`
	LastTurnEnd       *time.Time            `json:"lastTurnEnd"`
	ClaimState        string                `json:"claimState"`
	API               []layoutAPIAnswer     `json:"api"`
	Activity          layoutActivityCapture `json:"activity"`
	PodLogBeforeBytes int64                 `json:"podLogBeforeBytes,omitempty"`
	PodLogBeforeHash  string                `json:"podLogBeforeSHA256,omitempty"`
	CapturedAt        time.Time             `json:"capturedAt"`
	Complete          bool                  `json:"complete"`
}

type layoutPodCapture struct {
	Name         string    `json:"name"`
	UID          string    `json:"uid"`
	Created      time.Time `json:"created"`
	Phase        string    `json:"phase"`
	RuntimeClass string    `json:"runtimeClass"`
	Image        string    `json:"image"`
	ImageID      string    `json:"imageID"`
	Restarts     int32     `json:"restarts"`
}

type layoutActivityCapture struct {
	ReadAt time.Time                `json:"readAt"`
	Found  bool                     `json:"found"`
	Report supervise.ActivityReport `json:"report"`
}

type layoutOperatorCapture struct {
	At         time.Time   `json:"at"`
	Action     string      `json:"action"`
	Claim      claim.Token `json:"claim"`
	Generation uint64      `json:"generation"`
	State      string      `json:"stateBefore"`
	Status     int         `json:"status"`
}

func TestClaudePluginLayoutOnAnOlderWorkerLive(t *testing.T) {
	// Not parallel: fixtureenv.Live restores the process environment, and t.Setenv fixes stall timers.
	fixtureenv.Live(t)
	if os.Getenv("LEGION_E2E_CAPTURE_DIR") == "" {
		t.Skip("scripts/e2e/claude-plugin-layout-kind.sh supplies the private cluster and capture directory")
	}
	for _, name := range layoutStallTimers {
		t.Setenv(name, layoutStallTimer)
	}
	if deadline, ok := t.Deadline(); !ok || time.Until(deadline) > 90*time.Minute {
		t.Fatal("the capture driver needs -test.timeout=90m, below the two-hour stall timers")
	}
	r := newLayoutCaptureRun(t)
	defer r.finish()

	// Claims are seeded while no daemon runs: a daemon builds its machines from the store at boot.
	a := r.seed(1)
	r.boot("older", layoutOlderImage)
	first := r.capture("A-new-older", a, layoutOlderImage, nil)

	// The first launch's ClaimActivity is saved before a later launch can clear it.
	r.d.stop()
	c := r.seed(3)
	r.boot("head", r.headImage)
	kept := testwait.Until(t, "A's running process is adopted by the restarted daemon", func() (api.OperatorClaim, bool) {
		held := r.d.claim(a)
		r.requireNotFailed(held)
		return held, held.State == string(supervise.StateIdle) && !held.ProcessGone
	})
	if kept.Generation != first.Generation || kept.Session != first.Session {
		t.Fatalf("restart changed A before the operator's relaunch: generation %d, session %s", kept.Generation, kept.Session)
	}
	r.requirePod(kept, layoutOlderImage, first.Pod.UID)
	r.suspend(a)
	before := filepath.Join(r.dir, "A-resumed-older-before-pod.log")
	if err := r.keepPodLog(r.ctx, before, first.Pod.Name); err != nil {
		t.Fatal(err)
	}
	second := r.capture("A-resumed-older", a, layoutOlderImage, first)
	beforeFile, err := os.Open(before)
	if err != nil {
		t.Fatalf("open the saved pre-resume pod log: %v", err)
	}
	digest := sha256.New()
	count, readErr := io.Copy(digest, beforeFile)
	if err := errors.Join(readErr, beforeFile.Close()); err != nil {
		t.Fatalf("read the saved pre-resume pod log: %v", err)
	}
	second.PodLogBeforeBytes = count
	second.PodLogBeforeHash = fmt.Sprintf("%x", digest.Sum(nil))
	r.writeJSON(filepath.Join(r.dir, "launches", second.Name, "capture.json"), second)
	r.suspend(a)

	third := r.capture("C-new-head", c, r.headImage, nil)
	if third.Pod.UID == first.Pod.UID {
		t.Fatal("issue C did not start in a new pod")
	}
	r.suspend(c)
	fmt.Println("CAPTURE complete: three real launches saved; plugin, hook and argv verdicts have not run")
}

func newLayoutCaptureRun(t *testing.T) *layoutCaptureRun {
	r := &layoutCaptureRun{t: t, ctx: testwait.Context(t), dir: roleProfileEnv(t, "LEGION_E2E_CAPTURE_DIR"), work: t.TempDir(),
		headImage: roleProfileEnv(t, "LEGION_E2E_IMAGE"), kubectl: roleProfileEnv(t, "LEGION_E2E_KUBECTL_BIN"),
		kubeconfig: roleProfileEnv(t, "LEGION_E2E_KUBECONFIG"), kubeContext: roleProfileEnv(t, "LEGION_E2E_KUBE_CONTEXT")}
	if roleProfileEnv(t, "LEGION_E2E_OLD_IMAGE") != layoutOlderImage || !strings.HasPrefix(r.kubeContext, "kind-") {
		t.Fatal("the capture requires the pinned older digest and its own kind context")
	}
	r.project = "CL" + strings.ToUpper(randomSuffix(t)[:6])
	var err error
	if r.ptoken, err = claim.ProjectToken(r.project); err != nil {
		t.Fatal(err)
	}
	r.storeDSN = testDSN(t)
	if r.st, err = store.Open(r.ctx, r.storeDSN); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.st.Close)
	if _, err := r.st.Migrate(r.ctx); err != nil {
		t.Fatal(err)
	}
	r.log = slog.New(slog.NewJSONHandler(evidenceFile(t, filepath.Join(r.dir, "daemon.log")), &slog.HandlerOptions{Level: slog.LevelDebug}))
	r.tools = &roleProfileRun{t: t, runtime: "kubernetes", work: r.work, evidence: r.dir, host: roleProfileEnv(t, "LEGION_E2E_HOST"), bind: "0.0.0.0",
		envoyToken: "claude-layout-" + randomSuffix(t), repo: burstableLiveRepository}
	r.tools.operatorTokenFile = r.tools.secretFile("operator-token", testOperatorToken)
	r.tools.envoyTokenFile = r.tools.secretFile("envoy-token", r.tools.envoyToken)
	r.tools.dispatchTokenFile = r.tools.secretFile("dispatch-token", "placeholder-layout-dispatch")
	r.board = newLiveDispatch(t, r.project)
	r.front = serveRoleProfileDispatch(t, r.tools)
	r.front.use(r.board, r.project)
	r.model = &modelStandin{name: "claude-layout"}
	r.model.url = serveRoleProfileHTTP(t, r.tools.bind, r.tools.host, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		// Token-count side requests are not model turns and cannot satisfy the task marker.
		if req.Method == http.MethodPost && !strings.HasSuffix(req.URL.Path, "/v1/messages") {
			if _, err := io.Copy(io.Discard, req.Body); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"input_tokens":1000}`)
			return
		}
		if _, ok := r.model.take(w, req); !ok {
			return
		}
		streamAnthropicBlocks(w, stepModelsClaudeModel, "end_turn", anthropicText("WAITING on the capture driver's next task."))
	}))
	// The listener ensures the stream the daemon's intake consumes, as in the other kind proofs.
	r.tools.natsURL = r.tools.startNATS()
	r.tools.startListener()
	r.apiSocket, r.apiPort = r.holdSocket()
	r.streamSocket, r.streamPort = r.holdSocket()
	r.answers = newLayoutAPIRecorder(t, "http://127.0.0.1:"+strconv.Itoa(r.apiPort), filepath.Join(r.dir, "api-status.jsonl"))
	r.answers.url = serveRoleProfileHTTP(t, r.tools.bind, r.tools.host, r.answers)
	// The public clone has master, unlike repositoriesGitHub's general-purpose main fixture.
	r.github = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
		prefix := "/repos/" + burstableLiveRepository.String()
		switch req.URL.Path {
		case prefix:
			_, _ = io.WriteString(w, `{"full_name":"`+burstableLiveRepository.String()+`","default_branch":"master"}`)
		case prefix + "/git/ref/heads/master":
			_, _ = io.WriteString(w, `{"ref":"refs/heads/master","object":{"sha":"`+repositoriesGitHubHead+`","type":"commit"}}`)
		case prefix + "/git/trees/" + repositoriesGitHubHead:
			_, _ = io.WriteString(w, `{"sha":"`+repositoriesGitHubHead+`","tree":[],"truncated":false}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"Not Found"}`)
		}
	}})
	r.leakCheck = serveLiveLeakCheck(t)
	r.cfg = r.configuration(layoutOlderImage)
	if r.rc, err = kubeClient(*r.cfg.Runtime.Kubernetes); err != nil {
		t.Fatal(err)
	}
	if err := sandbox.CheckInstalled(r.ctx, r.rc, agentSandbox); err != nil {
		t.Fatalf("the explicit cluster check: %v", err)
	}
	if r.kube, err = kubernetes.NewForConfig(r.rc); err != nil {
		t.Fatal(err)
	}
	secret, err := liveProvidersSecret(r.cfg, r.log)
	if err != nil {
		t.Fatal(err)
	}
	// Claude registration waits for the launcher's first transcript save in this database.
	secret.Data[r.cfg.Runtime.Kubernetes.SessionStore.DSNSecretKey()] = []byte(roleProfileEnv(t, "LEGION_E2E_SESSION_DSN"))
	if _, err := r.kube.CoreV1().Secrets(roleProfileNamespace).Create(r.ctx, secret, metav1.CreateOptions{}); err != nil {
		t.Fatalf("create this project's providers Secret: %v", err)
	}
	return r
}

// holdSocket keeps one port for both boots: the kept pod's shim redials the same stream address,
// and the API recorder forwards to the same API address whichever boot serves it.
func (r *layoutCaptureRun) holdSocket() (*os.File, int) {
	listener, port := heldPort(r.t, r.tools.bind)
	socket, err := listener.File()
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { _ = socket.Close(); _ = listener.Close() })
	return socket, port
}

// configuration writes one boot's legion.yaml. Only the worker image differs between boots.
func (r *layoutCaptureRun) configuration(image string) config.Config {
	podEnv := map[string]string{"ANTHROPIC_BASE_URL": r.model.url, "ANTHROPIC_MODEL": stepModelsClaudeModel}
	for _, pair := range stepModelsClaudeQuiet {
		key, value, _ := strings.Cut(pair, "=")
		podEnv[key] = value
	}
	path := writeLayoutCaptureConfig(r.t, layoutCaptureFile{
		Dir: r.work, Project: r.project, StateDir: filepath.Join(r.work, "state"), DSN: r.storeDSN,
		Bind: r.tools.bind, AdvertiseHost: r.tools.host, Port: r.apiPort, WorkerStreamPort: r.streamPort,
		DaemonURL: r.answers.url, EnvoyURL: r.tools.listener, DispatchURL: r.front.url, NatsURLs: []string{r.tools.natsURL},
		EnvoyTokenFile: r.tools.envoyTokenFile, OperatorTokenFile: r.tools.operatorTokenFile, DispatchFile: r.tools.dispatchTokenFile,
		Image: image, Kubeconfig: r.kubeconfig, Context: r.kubeContext, PodEnv: podEnv,
		ProviderKeys: map[string]string{claudeKeyVariable: "ANTHROPIC_API_KEY_STANDIN"},
	})
	cfg, err := config.LoadForValidation(path, nil)
	if err != nil {
		r.t.Fatalf("load the capture's configuration: %v", err)
	}
	if cfg.LeakCheck, err = liveLeakCheckSetting(); err != nil {
		r.t.Fatal(err)
	}
	return cfg
}

func (r *layoutCaptureRun) boot(name, image string) {
	r.cfg = r.configuration(image)
	cfg := r.cfg
	timers := map[string]string{}
	for _, variable := range layoutStallTimers {
		timers[variable] = os.Getenv(variable)
	}
	r.writeJSON(filepath.Join(r.dir, "boot-"+name+".json"), map[string]any{
		"at": time.Now().UTC(), "configuredImage": image, "daemonContract": api.DaemonAPIVersion(), "stallTimers": timers,
	})
	r.d = startDaemonLogging(r.t, cfg, overrides{
		listen: upgradeSocketListen(r.apiSocket, r.apiPort), streamListen: upgradeSocketListen(r.streamSocket, r.streamPort),
		workflowTokens: idleRigAppTokens{workflowTokenRecorder: &workflowTokenRecorder{}}, githubAPI: r.github,
		runtime: func(ctx context.Context, listener *stream.Listener, address string, _ appauth.Source,
			_ func(context.Context, string) (ghrepo.Repository, string, error), st *store.Store, _ func() []ghrepo.Repository) (runtime.Runtime, error) {
			// This test seam bypasses boot validation and runtime assembly, not the launch path.
			// The script inspects the images; the driver checks the cluster and actual pod facts.
			rt, _, err := burstableLiveRuntime(ctx, cfg, r.rc, listener, r.leakCheck, r.log, burstableLiveRepository, func(opts *sandbox.Options) {
				opts.Store, opts.StreamURL, opts.Agent = st, address, nil
				opts.KeptPodStart = keptPodStart(st, opts.Project)
			})
			return rt, err
		},
	}, r.log)
	fmt.Printf("CAPTURE boot %s: image %s, daemon contract %d, held API/stream ports %d/%d\n", name, image, api.DaemonAPIVersion(), r.apiPort, r.streamPort)
}

// seed records only a suspended implementer, as the idle rig does. No controller or second
// role takes turns while the capture drives the operator's tasks.
func (r *layoutCaptureRun) seed(number int) claim.Token {
	issue := fmt.Sprintf("%s-%d", r.project, number)
	token, err := claim.NewToken(r.ptoken, issue, claim.RoleImplementer)
	if err != nil {
		r.t.Fatal(err)
	}
	records := record.NewStore()
	repo := burstableLiveRepository.String()
	if err := store.Transact(r.ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutIssue(ctx, tx, record.Issue{Key: issue, Repo: repo, DefaultBranch: "master", GitHubRepo: repo, Project: r.project, Tree: issue,
			Title: "Claude plugin layout capture", Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
			HandedOver: true, Rank: "U"}); err != nil {
			return err
		}
		return (&liveProof{records: records}).admit(ctx, tx, issue)
	}); err != nil {
		r.t.Fatalf("record issue %s: %v", issue, err)
	}
	if _, err := r.st.OpenTreeLifecycle(r.ctx, r.ptoken, issue, treelifecycle.AuthorityWorkflow); err != nil {
		r.t.Fatalf("open the lifecycle of %s: %v", issue, err)
	}
	if _, err := r.st.AdmitClaim(r.ctx, supervise.Claim{Token: token, Project: r.ptoken, Tree: issue, Issue: issue, Role: claim.RoleImplementer,
		Generation: 1, State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByDaemon}); err != nil {
		r.t.Fatalf("record the suspended implementer of %s: %v", issue, err)
	}
	writePrompt(r.t, r.cfg, token)
	r.board.place(issue, "in_progress", "", true)
	return token
}

// operatorAction records the status of every operator request, without request or response bodies.
func (r *layoutCaptureRun) operatorAction(token claim.Token, action string, body any) int {
	held := r.d.claim(token)
	status, _ := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/"+action, body, true)
	r.operator = append(r.operator, layoutOperatorCapture{At: time.Now().UTC(), Claim: token, Generation: held.Generation, State: held.State, Action: action, Status: status})
	r.writeJSON(filepath.Join(r.dir, "operator-status.json"), r.operator)
	return status
}

func (r *layoutCaptureRun) requireAccepted(token claim.Token, action string, body any) {
	if status := r.operatorAction(token, action, body); status != http.StatusOK && status != http.StatusAccepted {
		r.t.Fatalf("operator %s of %s answered %d", action, token, status)
	}
}

func (r *layoutCaptureRun) suspend(token claim.Token) {
	r.requireAccepted(token, "suspend", nil)
	testwait.Until(r.t, string(token)+": the operator suspension ended its process", func() (string, bool) {
		held := r.d.claim(token)
		r.requireNotFailed(held)
		return held.State, held.State == string(supervise.StateSuspended) && !held.SuspensionHeld
	})
}

func (r *layoutCaptureRun) requireNotFailed(held api.OperatorClaim) {
	if held.State == string(supervise.StateFailed) || held.State == string(supervise.StateRetired) {
		r.t.Fatalf("claim %s is %s (start failure %q; death %q)", held.Token, held.State, held.LastStartFailure, held.LastDeathCause)
	}
}

// capture starts one generation through the operator's resume and saves it after one completed
// task turn. A boot may resume the seeded claim itself, so resume is sent only while it is
// suspended, and the typed registration/ready/claim observations decide progress.
func (r *layoutCaptureRun) capture(name string, token claim.Token, image string, previous *layoutLaunchCapture) *layoutLaunchCapture {
	capture := &layoutLaunchCapture{Name: name, Claim: token, ConfiguredImage: r.cfg.Runtime.Kubernetes.Image}
	r.launches = append(r.launches, capture)
	dir := filepath.Join(r.dir, "launches", name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		r.t.Fatal(err)
	}
	var resumed time.Time
	held := testwait.Until(r.t, name+": registration 200, ready 204 and an idle claim", func() (api.OperatorClaim, bool) {
		c := r.d.claim(token)
		r.requireNotFailed(c)
		if c.State == string(supervise.StateSuspended) && !c.SuspensionHeld && time.Since(resumed) > 10*time.Second {
			resumed = time.Now()
			r.operatorAction(token, "resume", nil)
		}
		newGeneration := previous == nil || c.Generation > previous.Generation
		return c, newGeneration && c.State == string(supervise.StateIdle) && r.answers.ready(token, c.Generation)
	})
	capture.Generation, capture.Session = held.Generation, held.Session
	uid := ""
	if previous != nil {
		uid = previous.Pod.UID
		if held.Session != previous.Session {
			r.t.Fatal("A's operator resume did not retain its Claude session")
		}
	}
	capture.Pod = r.requirePod(held, image, uid)
	if previous != nil && layoutImageDigest(capture.Pod.ImageID) != layoutImageDigest(previous.Pod.ImageID) {
		r.t.Fatal("A's operator resume changed its actual older imageID")
	}
	capture.TaskMarker = "claude-layout-" + name + "-" + randomSuffix(r.t)
	r.awaitStartupDrained(name, held)
	capture.DeliveredAt = time.Now().UTC()
	r.requireAccepted(token, "deliver", api.DeliverRequest{Task: capture.TaskMarker + ": end your turn with WAITING on the capture driver."})
	held = testwait.Until(r.t, name+": model task marker and a fresh completed turn", func() (api.OperatorClaim, bool) {
		c := r.d.claim(token)
		r.requireNotFailed(c)
		if c.Generation != capture.Generation {
			r.t.Fatalf("%s moved from generation %d to %d during capture", name, capture.Generation, c.Generation)
		}
		completed := c.State == string(supervise.StateIdle) && c.Pending == nil && c.LastTurnStart != nil && c.LastTurnEnd != nil &&
			!c.LastTurnStart.Before(capture.DeliveredAt) && !c.LastTurnEnd.Before(*c.LastTurnStart)
		return c, completed && r.model.requestsHolding(capture.TaskMarker) > 0
	})
	capture.LastTurnStart, capture.LastTurnEnd, capture.ClaimState = held.LastTurnStart, held.LastTurnEnd, held.State
	capture.MarkerRequests = r.model.requestsHolding(capture.TaskMarker)
	capture.Pod = r.requirePod(held, image, capture.Pod.UID)

	podDir := fmt.Sprintf("%s/g%d", layoutPodCaptureRoot, capture.Generation)
	if err := r.keepPodCommand(r.ctx, filepath.Join(dir, "pod-capture-dir.txt"), capture.Pod.Name, "ls", "-la", "--", podDir); err != nil {
		r.t.Fatal(err)
	}
	for _, file := range []string{"metadata.json", "argv.nul"} {
		if err := r.keepPodCommand(r.ctx, filepath.Join(dir, file), capture.Pod.Name, "cat", "--", podDir+"/"+file); err != nil {
			r.t.Fatal(err)
		}
	}
	var metadata struct {
		DebugLog string            `json:"debugLog"`
		Env      map[string]string `json:"env"`
	}
	r.readJSON(filepath.Join(dir, "metadata.json"), &metadata)
	for _, variable := range layoutStallTimers {
		if metadata.Env[variable] != layoutStallTimer {
			r.t.Fatalf("%s effective %s is %q, want %s", name, variable, metadata.Env[variable], layoutStallTimer)
		}
	}
	if metadata.Env["LEGION_GENERATION"] != strconv.FormatUint(capture.Generation, 10) || metadata.Env["LEGION_CLAUDE_SESSION_ID"] != capture.Session || metadata.DebugLog == "" {
		r.t.Fatalf("%s wrapper metadata does not identify generation %d and session %s", name, capture.Generation, capture.Session)
	}
	if err := r.keepPodCommand(r.ctx, filepath.Join(dir, "debug.log"), capture.Pod.Name, "cat", "--", metadata.DebugLog); err != nil {
		r.t.Fatal(err)
	}
	if err := r.keepPodLog(r.ctx, filepath.Join(dir, "pod.log"), capture.Pod.Name); err != nil {
		r.t.Fatal(err)
	}
	// No wait for activity: the launch-only control must reach every capture too.
	activity, found, err := r.st.ClaimActivity(r.ctx, token, capture.Generation)
	if err != nil {
		r.t.Fatalf("%s ClaimActivity read: %v", name, err)
	}
	capture.Activity = layoutActivityCapture{ReadAt: time.Now().UTC(), Found: found, Report: activity}
	capture.API = r.answers.of(token, capture.Generation)
	capture.CapturedAt, capture.Complete = time.Now().UTC(), true
	r.writeJSON(filepath.Join(dir, "capture.json"), capture)
	fmt.Printf("CAPTURE %s: claim %s generation %d session %s pod %s uid %s imageID %s; registered 200, ready 204; marker requests %d; turn %s to %s; stored activity found=%v; %s\n",
		name, token, capture.Generation, capture.Session, capture.Pod.Name, capture.Pod.UID, capture.Pod.ImageID, capture.MarkerRequests,
		capture.LastTurnStart.Format(time.RFC3339Nano), capture.LastTurnEnd.Format(time.RFC3339Nano), found, dir)
	return capture
}

// Ready's processed mark fences its phase-work decision, not just the agent handshake. RoleRuns
// must follow that commit and read rows before claims, so an empty queue cannot hide startup work
// whose claim state has not yet been observed. The live claim is read last to catch a later turn.
func (r *layoutCaptureRun) awaitStartupDrained(name string, ready api.OperatorClaim) {
	r.t.Helper()
	records := record.NewStore()
	eventID := terminalEventID(supervise.Claim{Token: ready.Token, Generation: ready.Generation}, supervise.StateReady)
	testwait.Until(r.t, name+": committed Ready and no queued or pending startup work", func() (api.OperatorClaim, bool) {
		var committed bool
		var run record.RoleRun
		err := store.TransactWith(r.ctx, r.st.Pool(), pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			committed, err = records.Processed(ctx, tx, terminalSource, eventID)
			if err != nil || !committed {
				return err
			}
			issue, err := records.Issue(ctx, tx, ready.Issue)
			if err != nil {
				return err
			}
			if issue == nil {
				return fmt.Errorf("issue %s is not recorded", ready.Issue)
			}
			runs, err := records.RoleRuns(ctx, tx, []record.RoleRunKey{record.RunKey(ready.Token, *issue, ready.Role)})
			if err != nil {
				return err
			}
			run = runs[ready.Token]
			if run.Claim == nil {
				return fmt.Errorf("claim %s is not recorded", ready.Token)
			}
			return nil
		})
		if err != nil {
			r.t.Fatalf("%s startup-drain store read: %v", name, err)
		}
		held := r.d.claim(ready.Token)
		r.requireNotFailed(held)
		if held.Generation != ready.Generation {
			r.t.Fatalf("%s moved from generation %d to %d before marker delivery", name, ready.Generation, held.Generation)
		}
		if !committed {
			return held, false
		}
		if run.Claim.Launch != ready.Generation {
			r.t.Fatalf("%s stored launch moved from generation %d to %d before marker delivery", name, ready.Generation, run.Claim.Launch)
		}
		if run.Claim.State == supervise.StateFailed || run.Claim.State == supervise.StateRetired {
			r.t.Fatalf("%s stored claim %s is %s before marker delivery", name, ready.Token, run.Claim.State)
		}
		return held, len(run.Queued) == 0 && run.Claim.State == supervise.StateIdle && run.Claim.Pending == nil &&
			held.State == string(supervise.StateIdle) && held.Pending == nil
	})
}

// requirePod reads the claim's actual pod and holds its requested image, actual imageID, runtime
// class and restart count. The imageID must be an identity the node recorded for the loaded digest.
func (r *layoutCaptureRun) requirePod(held api.OperatorClaim, image, uid string) layoutPodCapture {
	if held.Locator == nil || held.Locator.Sandbox == nil {
		r.t.Fatalf("%s has no Sandbox locator", held.Token)
	}
	locator := held.Locator.Sandbox
	pods, err := r.kube.CoreV1().Pods(locator.Namespace).List(r.ctx, metav1.ListOptions{})
	if err != nil {
		r.t.Fatalf("list the claim's pods: %v", err)
	}
	for _, pod := range pods.Items {
		if string(pod.UID) != locator.PodUID {
			continue
		}
		got := layoutPodCapture{Name: pod.Name, UID: string(pod.UID), Created: pod.CreationTimestamp.Time, Phase: string(pod.Status.Phase)}
		if pod.Spec.RuntimeClassName != nil {
			got.RuntimeClass = *pod.Spec.RuntimeClassName
		}
		for _, container := range pod.Spec.Containers {
			if container.Name == runtime.IssuePodContainer {
				got.Image = container.Image
			}
		}
		for _, status := range pod.Status.ContainerStatuses {
			if status.Name == runtime.IssuePodContainer {
				got.ImageID, got.Restarts = status.ImageID, status.RestartCount
			}
		}
		if got.Image != image || got.ImageID == "" || got.RuntimeClass != "gvisor" || got.Restarts != 0 || (uid != "" && got.UID != uid) {
			r.t.Fatalf("%s pod facts %+v; want image %s, uid %q when set, gvisor and no container restart", held.Token, got, image, uid)
		}
		arm := "head"
		if image == layoutOlderImage {
			arm = "older"
		}
		var identity struct {
			ID          string   `json:"id"`
			RepoDigests []string `json:"repoDigests"`
		}
		r.readJSON(filepath.Join(r.dir, "images", arm, "cri-identity.json"), &identity)
		matches := false
		for _, candidate := range append(identity.RepoDigests, identity.ID) {
			matches = matches || layoutImageDigest(got.ImageID) == layoutImageDigest(candidate)
		}
		if !matches {
			r.t.Fatalf("pod imageID %s is not an identity the node recorded for %s", got.ImageID, image)
		}
		return got
	}
	r.t.Fatalf("no pod has the claim's uid %s", locator.PodUID)
	return layoutPodCapture{}
}

// layoutImageDigest is the digest of an image reference, repo digest or runtime image ID.
func layoutImageDigest(image string) string {
	if _, digest, ok := strings.Cut(image, "@"); ok {
		return digest
	}
	if _, digest, ok := strings.Cut(image, "://"); ok {
		return digest
	}
	return image
}

// keepPodLog streams the full roles log, with no tail and no server-side byte limit. Crossing the
// explicit capture bound fails, preserving the partial file and its error; it is never an empty log.
func (r *layoutCaptureRun) keepPodLog(ctx context.Context, path, pod string) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	r.writeJSON(path+".command.json", []string{"kubectl", "--kubeconfig", r.kubeconfig, "--context", r.kubeContext, "-n", roleProfileNamespace,
		"logs", pod, "-c", runtime.IssuePodContainer, "--timestamps=true"})
	logs, err := r.kube.CoreV1().Pods(roleProfileNamespace).GetLogs(pod, &corev1.PodLogOptions{Container: runtime.IssuePodContainer, Timestamps: true}).Stream(ctx)
	if err == nil {
		err = layoutKeepStream(path, logs, layoutLogLimit)
	}
	return layoutReadError(path, err)
}

// keepPodCommand saves one command's stdout from the pod's roles container. The script copies
// the host's static kubectl beside the driver; the driver container has no kubectl of its own.
func (r *layoutCaptureRun) keepPodCommand(ctx context.Context, path, pod string, command ...string) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	args := append([]string{"--kubeconfig", r.kubeconfig, "--context", r.kubeContext, "-n", roleProfileNamespace,
		"exec", pod, "-c", runtime.IssuePodContainer, "--"}, command...)
	r.writeJSON(path+".command.json", append([]string{"kubectl"}, args...))
	file, err := os.Create(path)
	if err != nil {
		return layoutReadError(path, err)
	}
	stderr := &bytes.Buffer{}
	cmd := exec.CommandContext(ctx, r.kubectl, args...)
	cmd.Stdout = &layoutBoundedWriter{Writer: file, remaining: layoutLogLimit}
	cmd.Stderr = &layoutBoundedWriter{Writer: stderr, remaining: 1 << 20}
	err = errors.Join(cmd.Run(), file.Close())
	if stderr.Len() > 0 {
		// A failed command fails below; a successful one's diagnostics are kept beside its output.
		err = errors.Join(err, os.WriteFile(path+".stderr.txt", stderr.Bytes(), 0o600))
	}
	return layoutReadError(path, err)
}

func layoutKeepStream(path string, source io.ReadCloser, limit int64) error {
	file, err := os.Create(path)
	if err != nil {
		return errors.Join(err, source.Close())
	}
	n, copyErr := io.Copy(file, io.LimitReader(source, limit+1))
	if n > limit {
		copyErr = errors.Join(copyErr, fmt.Errorf("capture exceeds %d bytes; no truncated stream counts as a capture", limit))
	}
	return errors.Join(copyErr, source.Close(), file.Close())
}

type layoutBoundedWriter struct {
	io.Writer
	remaining int64
}

func (w *layoutBoundedWriter) Write(p []byte) (int, error) {
	if int64(len(p)) > w.remaining {
		return 0, errors.New("capture stream exceeded its byte bound")
	}
	n, err := w.Writer.Write(p)
	w.remaining -= int64(n)
	return n, err
}

// layoutReadError fails an explicit capture read and keeps its reason beside the partial file.
func layoutReadError(path string, err error) error {
	if err == nil {
		return nil
	}
	return errors.Join(fmt.Errorf("capture read %s: %w", path, err), os.WriteFile(path+".error.txt", []byte(err.Error()+"\n"), 0o600))
}

func (r *layoutCaptureRun) writeJSON(path string, value any) {
	r.t.Helper()
	body, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(path, append(body, '\n'), 0o600); err != nil {
		r.t.Fatalf("write capture %s: %v", path, err)
	}
}

func (r *layoutCaptureRun) readJSON(path string, into any) {
	r.t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		r.t.Fatalf("read capture %s: %v", path, err)
	}
	if err := json.Unmarshal(body, into); err != nil {
		r.t.Fatalf("decode capture %s: %v", path, err)
	}
}

// PodSpec can carry launch credentials, so failure evidence keeps metadata/status of every
// project pod but reads roles logs only from pods that actually run that container.
func (r *layoutCaptureRun) finish() {
	if r.t.Failed() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		pods, err := r.kube.CoreV1().Pods(roleProfileNamespace).List(ctx, metav1.ListOptions{LabelSelector: "legion.dev/project=" + r.ptoken})
		if err != nil {
			r.t.Errorf("read failure-time pods: %v", layoutReadError(filepath.Join(r.dir, "failure-pods.json"), err))
		} else {
			var metadata []map[string]any
			for _, pod := range pods.Items {
				metadata = append(metadata, map[string]any{"name": pod.Name, "uid": pod.UID, "status": pod.Status})
				for _, container := range pod.Spec.Containers {
					if container.Name != runtime.IssuePodContainer {
						continue
					}
					if err := r.keepPodLog(ctx, filepath.Join(r.dir, "failure-"+pod.Name+".log"), pod.Name); err != nil {
						r.t.Errorf("save failure-time pod log: %v", err)
					}
					break
				}
			}
			r.writeJSON(filepath.Join(r.dir, "failure-pods.json"), metadata)
		}
	}
	r.writeJSON(filepath.Join(r.dir, "report.json"), map[string]any{"mode": "capture", "failed": r.t.Failed(), "project": r.project,
		"daemonContract": api.DaemonAPIVersion(), "olderImage": layoutOlderImage, "headImage": r.headImage, "launches": r.launches, "operator": r.operator})
}

// layoutAPIAnswer is one sanitized daemon API call a pod made. Activity has no generation on its
// wire: its registration secret is its generation fence. The recorder keeps the secret-to-
// registration association only in memory, keyed by its SHA-256, and persists neither the
// secret, its hash nor a raw body. Ready's own request generation is recorded too, so a late
// request of one generation is never attributed to the next.
type layoutAPIAnswer struct {
	At                time.Time   `json:"at"`
	Route             string      `json:"route"`
	Method            string      `json:"method"`
	Status            int         `json:"status"`
	Claim             claim.Token `json:"claim,omitempty"`
	Session           string      `json:"session,omitempty"`
	Generation        uint64      `json:"generation,omitempty"`
	RequestGeneration uint64      `json:"requestGeneration,omitempty"`
	GenerationSource  string      `json:"generationSource,omitempty"`
	PluginContract    int         `json:"pluginContract,omitempty"`
	Unparsed          bool        `json:"unparsed,omitempty"`
}

type layoutRegistration struct {
	claim      claim.Token
	session    string
	generation uint64
}

type layoutAPIRecorder struct {
	t          *testing.T
	url        string
	proxy      *httputil.ReverseProxy
	file       *os.File
	mu         sync.Mutex
	kept       []layoutAPIAnswer
	registered map[[sha256.Size]byte]layoutRegistration
}

type layoutAPIContextKey struct{}

func newLayoutAPIRecorder(t *testing.T, target, path string) *layoutAPIRecorder {
	u, err := url.Parse(target)
	if err != nil {
		t.Fatal(err)
	}
	a := &layoutAPIRecorder{t: t, file: evidenceFile(t, path), proxy: httputil.NewSingleHostReverseProxy(u), registered: map[[sha256.Size]byte]layoutRegistration{}}
	a.proxy.ModifyResponse = func(response *http.Response) error {
		answer := response.Request.Context().Value(layoutAPIContextKey{}).(*layoutAPIAnswer)
		answer.Status = response.StatusCode
		if answer.Route != "/legion/v1/claims/register" || response.StatusCode != http.StatusOK {
			return nil
		}
		body, err := io.ReadAll(response.Body)
		if err := errors.Join(err, response.Body.Close()); err != nil {
			answer.Unparsed = true
			return err
		}
		response.Body = io.NopCloser(bytes.NewReader(body))
		var registration claim.RegisterResponse
		if err := json.Unmarshal(body, &registration); err != nil {
			answer.Unparsed = true
			return nil
		}
		answer.Claim, answer.Generation, answer.GenerationSource = registration.ClaimToken, registration.Generation, "registration-response"
		a.mu.Lock()
		a.registered[sha256.Sum256([]byte(registration.Secret))] = layoutRegistration{claim: registration.ClaimToken, session: answer.Session, generation: registration.Generation}
		a.mu.Unlock()
		return nil
	}
	// A call made while the daemon restarts is answered 502 and recorded, never dropped.
	a.proxy.ErrorHandler = func(w http.ResponseWriter, req *http.Request, _ error) {
		req.Context().Value(layoutAPIContextKey{}).(*layoutAPIAnswer).Status = http.StatusBadGateway
		w.WriteHeader(http.StatusBadGateway)
	}
	return a
}

func (a *layoutAPIRecorder) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	answer := &layoutAPIAnswer{At: time.Now().UTC(), Route: req.URL.Path, Method: req.Method}
	defer a.keep(answer)
	body, err := io.ReadAll(req.Body)
	if err != nil {
		answer.Status, answer.Unparsed = http.StatusBadRequest, true
		http.Error(w, "the capture proxy could not read the request", http.StatusBadRequest)
		return
	}
	req.Body, req.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
	var asked struct {
		ClaimToken     claim.Token `json:"claimToken"`
		SessionID      string      `json:"sessionId"`
		Secret         string      `json:"secret"`
		Generation     uint64      `json:"generation"`
		PluginContract int         `json:"pluginContract"`
	}
	if len(body) > 0 && json.Unmarshal(body, &asked) != nil {
		answer.Unparsed = true
	}
	answer.Claim, answer.Session, answer.RequestGeneration, answer.PluginContract = asked.ClaimToken, asked.SessionID, asked.Generation, asked.PluginContract
	if asked.Secret != "" {
		a.mu.Lock()
		registration, ok := a.registered[sha256.Sum256([]byte(asked.Secret))]
		a.mu.Unlock()
		if ok && registration.claim == asked.ClaimToken && registration.session == asked.SessionID {
			answer.Generation, answer.GenerationSource = registration.generation, "registration-secret"
		}
	}
	if asked.Generation != 0 {
		answer.Generation, answer.GenerationSource = asked.Generation, "request"
	}
	a.proxy.ServeHTTP(w, req.WithContext(context.WithValue(req.Context(), layoutAPIContextKey{}, answer)))
}

// keep persists one completed observation as it completes, so a failed run still has it.
func (a *layoutAPIRecorder) keep(answer *layoutAPIAnswer) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.kept = append(a.kept, *answer)
	if err := json.NewEncoder(a.file).Encode(answer); err != nil {
		a.t.Errorf("write the sanitized API capture: %v", err)
	}
}

func (a *layoutAPIRecorder) of(token claim.Token, generation uint64) []layoutAPIAnswer {
	a.mu.Lock()
	defer a.mu.Unlock()
	var found []layoutAPIAnswer
	for _, answer := range a.kept {
		if answer.Claim == token && answer.Generation == generation {
			found = append(found, answer)
		}
	}
	return found
}

// ready is whether generation registered (200) and said ready (204).
func (a *layoutAPIRecorder) ready(token claim.Token, generation uint64) bool {
	registered, ready := false, false
	for _, answer := range a.of(token, generation) {
		registered = registered || (answer.Route == "/legion/v1/claims/register" && answer.Status == http.StatusOK)
		ready = ready || (answer.Route == "/legion/v1/claims/ready" && answer.Status == http.StatusNoContent)
	}
	return registered && ready
}
