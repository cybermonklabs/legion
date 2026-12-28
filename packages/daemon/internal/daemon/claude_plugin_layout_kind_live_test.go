//go:build e2e

package daemon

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

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/appauth"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/fixtureenv"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/githubtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/sandbox"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/stream"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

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
	olderTemplates          *layoutOlderTemplates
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

type layoutOperatorCapture struct {
	At         time.Time   `json:"at"`
	Action     string      `json:"action"`
	Claim      claim.Token `json:"claim"`
	Generation uint64      `json:"generation"`
	State      string      `json:"stateBefore"`
	Status     int         `json:"status"`
}

type layoutBundleTokens struct{ idleRigBundleTokens }

func (layoutBundleTokens) InstalledOwners(context.Context, appauth.AppRole) ([]string, error) {
	return []string{burstableLiveRepository.Owner()}, nil
}

//nolint:paralleltest // fixtureenv.Live restores the process environment, and t.Setenv fixes stall timers.
func TestClaudePluginLayoutOnAnOlderWorkerLive(t *testing.T) {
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

	a := r.seeds().seed(r.ctx, t, 1, layoutOlderSeedPhase)
	r.olderTemplates = &layoutOlderTemplates{}
	r.boot("older", layoutOlderImage, layoutOlderSlotsConfig(r.rc, layoutOlderImage, r.olderTemplates), nil)
	first := r.capture("A-new-older", a, layoutOlderImage, supervise.StateReady, nil)

	r.d.stop()
	c := r.seeds().seed(r.ctx, t, 3, phase.Implementing)
	heard := make(chan struct{})
	var hello sync.Once
	r.boot("head", r.headImage, r.rc, func(token claim.Token, ev supervise.Event) {
		if h, ok := ev.(supervise.StreamHello); ok && token == a && h.Claim == a && h.Generation == first.Generation {
			hello.Do(func() { close(heard) })
		}
	})
	testwait.Receive(t, "the hello of A's first-generation worker to the restarted daemon", heard)
	kept := testwait.Until(t, "A's restored claim is idle on its first generation after that hello", func() (api.OperatorClaim, bool) {
		held := r.d.claim(a)
		r.requireNotFailed(held)
		if held.Generation != first.Generation || held.Session != first.Session {
			t.Fatalf("restart changed A before the operator's stop: generation %d and session %q, want %d and %q",
				held.Generation, held.Session, first.Generation, first.Session)
		}
		return held, claimHeldIn(held, supervise.StateIdle, r.storedState(a)) && !held.ProcessGone
	})
	r.requirePod(kept, layoutOlderImage, first.Pod.UID)
	r.stop(a)
	before := filepath.Join(r.dir, "A-resumed-older-before-pod.log")
	if err := r.keepPodLog(r.ctx, before, first.Pod.Name); err != nil {
		t.Fatal(err)
	}
	stopped := testwait.Until(t, "A's stop stored with no process", func() (supervise.Claim, bool) {
		held, found, err := r.st.ClaimOfProject(r.ctx, r.ptoken, a)
		if err != nil || !found {
			t.Fatalf("read A's stored claim after the operator's stop: found %t, %v", found, err)
		}
		return held, held.State == supervise.StateQueued && held.Locator == nil
	})
	if stopped.Generation != first.Generation || stopped.Session != first.Session || stopped.Over {
		t.Fatalf("A's stop stored generation %d, session %q, over %t; want generation %d, session %q, still in the workflow",
			stopped.Generation, stopped.Session, stopped.Over, first.Generation, first.Session)
	}
	if p := stopped.Pending; p != nil {
		t.Fatalf("A's stop stored the pending delivery %q (relaunch %t, phase %q, generation %d); want none, since a held delivery could carry the relaunch record itself",
			p.ID, p.Relaunch(), p.Phase, p.Generation)
	}
	resumed := supervise.StateReady
	if stopped.EndedWork.Tells() {
		resumed = supervise.StateIdle
	}
	fmt.Printf("CAPTURE stop A: stored ended work cause %q, generation %d, reported %t, background %t, told %t; expect A-resumed-older to rest %s before the marker\n",
		stopped.EndedWork.Cause, stopped.EndedWork.Generation, stopped.EndedWork.Reported, stopped.EndedWork.Background, stopped.EndedWork.Told, resumed)
	r.requireAccepted(a, "retry", nil)
	second := r.capture("A-resumed-older", a, layoutOlderImage, resumed, first)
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
	r.stop(a)

	r.capture("C-new-head", c, r.headImage, supervise.StateIdle, nil)
	r.stop(c)
}

const layoutCaptureSpan = testwait.Span(90 * time.Minute)

func newLayoutCaptureRun(t *testing.T) *layoutCaptureRun {
	r := &layoutCaptureRun{t: t, ctx: testwait.Context(t, layoutCaptureSpan), dir: roleProfileEnv(t, "LEGION_E2E_CAPTURE_DIR"), work: t.TempDir(),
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
	if r.st, err = testpg.OpenStore(r.ctx, r.storeDSN); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.st.Close)
	migrateTestStore(t, r.ctx, r.storeDSN, r.st)
	r.log = slog.New(slog.NewJSONHandler(evidenceFile(t, filepath.Join(r.dir, "daemon.log")), &slog.HandlerOptions{Level: slog.LevelDebug}))
	r.tools = &roleProfileRun{t: t, runtime: "kubernetes", work: r.work, evidence: r.dir, host: roleProfileEnv(t, "LEGION_E2E_HOST"), bind: "0.0.0.0",
		envoyToken: "claude-layout-" + randomSuffix(t), repo: burstableLiveRepository}
	r.tools.operatorTokenFile = r.tools.secretFile("operator-token", testOperatorToken)
	r.tools.envoyTokenFile = r.tools.secretFile("envoy-token", r.tools.envoyToken)
	r.board = newLiveDispatch(t, r.project)
	r.front = serveRoleProfileDispatch(t, r.tools)
	r.front.use(r.board, r.project)
	r.model = &modelStandin{name: "claude-layout"}
	r.model.url = serveRoleProfileHTTP(t, r.tools.bind, r.tools.host, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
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
		streamAnthropicBlocks(w, stepModelsClaudeModel, "end_turn", anthropicText("Standing by for the capture driver's next task."))
	}))
	r.tools.natsURL = r.tools.startNATS()
	r.tools.startListener()
	r.apiSocket, r.apiPort = r.holdSocket()
	r.streamSocket, r.streamPort = r.holdSocket()
	r.answers = newLayoutAPIRecorder(t, "http://127.0.0.1:"+strconv.Itoa(r.apiPort), filepath.Join(r.dir, "api-status.jsonl"))
	r.answers.url = serveRoleProfileHTTP(t, r.tools.bind, r.tools.host, r.answers)
	r.github = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
		prefix := "/repos/" + burstableLiveRepository.String()
		switch req.URL.Path {
		case prefix:
			_, _ = io.WriteString(w, `{"full_name":"`+burstableLiveRepository.String()+`","default_branch":"master"}`)
		case prefix + "/git/ref/heads/master":
			_, _ = io.WriteString(w, `{"ref":"refs/heads/master","object":{"sha":"`+repositoriesGitHubHead+`","type":"commit"}}`)
		case prefix + "/git/trees/" + repositoriesGitHubHead:
			_, _ = io.WriteString(w, `{"sha":"`+repositoriesGitHubHead+`","tree":[],"truncated":false}`)
		case prefix + "/pulls", prefix + "/pulls/2", prefix + "/pulls/4":
			var pulls []string
			for _, number := range []int{2, 4} {
				pull := stepRecordsPull{number: number, branch: claim.IssueBranch(fmt.Sprintf("%s-%d", r.project, number)),
					repo: burstableLiveRepository.String(), base: "master", head: repositoriesGitHubHead, updated: stepRecordsPullUpdated}
				if req.URL.Path == prefix+"/pulls/"+strconv.Itoa(number) {
					_, _ = io.WriteString(w, pull.answer())
					return
				}
				pulls = append(pulls, pull.answer())
			}
			_, _ = fmt.Fprintf(w, "[%s]", strings.Join(pulls, ","))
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
	secret.Data[r.cfg.Runtime.Kubernetes.SessionStore.DSNSecretKey()] = []byte(roleProfileEnv(t, "LEGION_E2E_SESSION_DSN"))
	if _, err := r.kube.CoreV1().Secrets(roleProfileNamespace).Create(r.ctx, secret, metav1.CreateOptions{}); err != nil {
		t.Fatalf("create this project's providers Secret: %v", err)
	}
	return r
}

func (r *layoutCaptureRun) holdSocket() (*os.File, int) {
	listener, port := heldPort(r.t, r.tools.bind)
	socket, err := listener.File()
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { _ = socket.Close(); _ = listener.Close() })
	return socket, port
}

func (r *layoutCaptureRun) configuration(image string) config.Config {
	podEnv := map[string]string{"ANTHROPIC_BASE_URL": r.model.url, "ANTHROPIC_MODEL": stepModelsClaudeModel}
	for _, pair := range stepModelsClaudeQuiet {
		key, value, _ := strings.Cut(pair, "=")
		podEnv[key] = value
	}
	path := writeLayoutCaptureConfig(r.t, layoutCaptureFile{
		Dir: r.work, Project: r.project, StateDir: r.stateDir(), DSN: r.storeDSN,
		Bind: r.tools.bind, AdvertiseHost: r.tools.host, Port: r.apiPort, WorkerStreamPort: r.streamPort,
		DaemonURL: r.answers.url, EnvoyURL: r.tools.listener, DispatchURL: r.front.url, NatsURLs: []string{r.tools.natsURL},
		EnvoyTokenFile: r.tools.envoyTokenFile, OperatorTokenFile: r.tools.operatorTokenFile, Broker: kindBrokerFromEnv(r.t),
		Image: image, Kubeconfig: r.kubeconfig, Context: r.kubeContext, PodEnv: podEnv,
		ProviderKeys: map[string]string{claudeKeyVariable: "ANTHROPIC_API_KEY_STANDIN"},
	})
	cfg, err := config.LoadForValidation(path, nil)
	if err != nil {
		r.t.Fatalf("load the capture's configuration: %v", err)
	}
	return cfg
}

func (r *layoutCaptureRun) boot(name, image string, rc *rest.Config, beforeDecision func(claim.Token, supervise.Event)) {
	leakCheck, err := liveLeakCheckSettingAt(layoutLeakCheckTag(image, layoutOlderImage))
	if err != nil {
		r.t.Fatal(err)
	}
	r.cfg = r.configuration(image)
	r.cfg.LeakCheck = leakCheck
	cfg := r.cfg
	timers := map[string]string{}
	for _, variable := range layoutStallTimers {
		timers[variable] = os.Getenv(variable)
	}
	r.writeJSON(filepath.Join(r.dir, "boot-"+name+".json"), map[string]any{
		"at": time.Now().UTC(), "configuredImage": image, "daemonContract": api.DaemonAPIVersion(), "stallTimers": timers,
		"defaultSteps": cfg.Projects[r.project].RunsByDefault(),
	})
	r.d = startDaemonLogging(r.t, cfg, overrides{
		listen: upgradeSocketListen(r.apiSocket, r.apiPort), streamListen: upgradeSocketListen(r.streamSocket, r.streamPort),
		workflowTokens: idleRigAppTokens{workflowTokenRecorder: &workflowTokenRecorder{}}, githubAPI: r.github, beforeDecision: beforeDecision,
		runtime: func(ctx context.Context, listener *stream.Listener, address string, _ appauth.Source, roleApps appauth.RoleApps,
			_ func(context.Context, string) (ghrepo.Repository, string, error), st *store.Store, _ func() []ghrepo.Repository,
			held func() bool) (runtime.Runtime, error) {
			rt, _, err := burstableLiveRuntimeAt(ctx, cfg, leakCheck, rc, listener, r.leakCheck, r.log, burstableLiveRepository, func(opts *sandbox.Options) {
				opts.Store, opts.StreamURL, opts.Agent = st, address, nil
				opts.KeptPodStart = keptPodStart(st, opts.Project)
				opts.ProjectReleaseHolds = held
				opts.RoleApps = roleApps
				opts.GitHubBundles = appauth.GitHubBundles(layoutBundleTokens{}, func(repo ghrepo.Repository) bool {
					return strings.EqualFold(repo.String(), burstableLiveRepository.String())
				}, ghrepo.Renames{}, nil, nil, opts.RoleApps, opts.Log)

			})
			return rt, err
		},
	}, r.log)
	fmt.Printf("CAPTURE boot %s: image %s, daemon contract %d, held API/stream ports %d/%d\n", name, image, api.DaemonAPIVersion(), r.apiPort, r.streamPort)
}

func (r *layoutCaptureRun) stateDir() string {
	return filepath.Join(r.work, "state")
}

func (r *layoutCaptureRun) seeds() layoutSeedPlace {
	return layoutSeedPlace{st: r.st, board: r.board, stateDir: r.stateDir(), ptoken: r.ptoken, project: r.project,
		repo: burstableLiveRepository.String(), branch: "master"}
}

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

func (r *layoutCaptureRun) stop(token claim.Token) {
	r.requireAccepted(token, "stop", nil)
	testwait.Until(r.t, string(token)+": the operator's stop ended its process", func() (string, bool) {
		held := r.d.claim(token)
		r.requireNotFailed(held)
		return held.State, claimHeldIn(held, supervise.StateQueued, nil) && held.Locator == nil
	})
}

func (r *layoutCaptureRun) requireNotFailed(held api.OperatorClaim) {
	if claimHeldIn(held, supervise.StateFailed, nil) {
		r.t.Fatalf("claim %s is %s (start failure %q; death %q)", held.Token, held.State, held.LastStartFailure, held.LastDeathCause)
	}
}

func (r *layoutCaptureRun) storedState(token claim.Token) func() supervise.ClaimState {
	return func() supervise.ClaimState { return storedClaimState(r.t, r.st.Pool(), token) }
}

func (r *layoutCaptureRun) capture(name string, token claim.Token, image string, settled supervise.ClaimState, previous *layoutLaunchCapture) *layoutLaunchCapture {
	capture := &layoutLaunchCapture{Name: name, Claim: token, ConfiguredImage: r.cfg.Runtime.Kubernetes.Image}
	r.launches = append(r.launches, capture)
	dir := filepath.Join(r.dir, "launches", name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		r.t.Fatal(err)
	}
	var retried time.Time
	held := testwait.Until(r.t, name+": registration 200 and ready 204", func() (api.OperatorClaim, bool) {
		c := r.d.claim(token)
		r.requireNotFailed(c)
		if previous != nil {
			want := previous.Generation + 1
			if c.Generation == previous.Generation {
				return c, false
			}
			if c.Generation != want {
				r.t.Fatalf("%s reached generation %d after the retry of generation %d, want %d", name, c.Generation, previous.Generation, want)
			}
		} else if claimHeldIn(c, supervise.StateQueued, nil) && time.Since(retried) > 10*time.Second {
			retried = time.Now()
			r.operatorAction(token, "retry", nil)
		}
		return c, c.Locator != nil && c.Session != "" && r.answers.ready(token, c.Generation)
	}, layoutCaptureSpan)
	capture.Role = held.Role
	capture.Generation, capture.Session = held.Generation, held.Session
	uid := ""
	if previous != nil {
		uid = previous.Pod.UID
		if held.Session != previous.Session {
			r.t.Fatal("A's operator retry did not retain its Claude session")
		}
	}
	capture.Pod = r.requirePod(held, image, uid)
	if previous != nil && layoutImageDigest(capture.Pod.ImageID) != layoutImageDigest(previous.Pod.ImageID) {
		r.t.Fatal("A's operator retry changed its actual older imageID")
	}
	capture.TaskMarker = "claude-layout-" + name + "-" + randomSuffix(r.t)
	r.awaitStartupDrained(name, held, settled)
	capture.DeliveredAt = time.Now().UTC()
	r.requireAccepted(token, "deliver", api.DeliverRequest{Task: capture.TaskMarker + ": end your turn with one line saying you wait on the capture driver."})
	var stored supervise.ClaimState
	held = testwait.Until(r.t, name+": model task marker and a fresh completed turn", func() (api.OperatorClaim, bool) {
		c := r.d.claim(token)
		r.requireNotFailed(c)
		if c.Generation != capture.Generation {
			r.t.Fatalf("%s moved from generation %d to %d during capture", name, capture.Generation, c.Generation)
		}
		completed := claimHeldIn(c, supervise.StateIdle, func() supervise.ClaimState {
			stored = r.storedState(token)()
			return stored
		}) && c.Pending == nil && c.LastTurnStart != nil && c.LastTurnEnd != nil &&
			!c.LastTurnStart.Before(capture.DeliveredAt) && !c.LastTurnEnd.Before(*c.LastTurnStart)
		return c, completed && r.model.requestsHolding(capture.TaskMarker) > 0
	}, testwait.Span(10*time.Minute))
	capture.LastTurnStart, capture.LastTurnEnd, capture.ClaimState = held.LastTurnStart, held.LastTurnEnd, string(stored)
	capture.MarkerRequests = r.model.requestsHolding(capture.TaskMarker)
	capture.Pod = r.requirePod(held, image, capture.Pod.UID)

	podDir := fmt.Sprintf("%s/%s/g%d", layoutCaptureRoot, capture.Role, capture.Generation)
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
	if metadata.Env["LEGION_ROLE"] != string(capture.Role) || metadata.Env["LEGION_GENERATION"] != strconv.FormatUint(capture.Generation, 10) ||
		metadata.Env["LEGION_CLAUDE_SESSION_ID"] != capture.Session || metadata.DebugLog != podDir+"/debug.log" {
		r.t.Fatalf("%s wrapper metadata does not identify role %s, generation %d and session %s", name, capture.Role, capture.Generation, capture.Session)
	}
	if err := r.keepPodCommand(r.ctx, filepath.Join(dir, "debug.log"), capture.Pod.Name, "cat", "--", metadata.DebugLog); err != nil {
		r.t.Fatal(err)
	}
	if err := r.keepPodLog(r.ctx, filepath.Join(dir, "pod.log"), capture.Pod.Name); err != nil {
		r.t.Fatal(err)
	}
	activity, found, err := r.st.ClaimActivity(r.ctx, token, capture.Generation)
	if err != nil {
		r.t.Fatalf("%s ClaimActivity read: %v", name, err)
	}
	capture.Activity = layoutActivityCapture{ReadAt: time.Now().UTC(), Found: found,
		Report: layoutActivityReport{At: activity.At, Background: activity.Background, Kinds: activity.Kinds}}
	capture.API = r.answers.of(token, capture.Generation)
	capture.CapturedAt, capture.Complete = time.Now().UTC(), true
	r.writeJSON(filepath.Join(dir, "capture.json"), capture)
	fmt.Printf("CAPTURE %s: claim %s generation %d session %s pod %s uid %s imageID %s; registered 200, ready 204; marker requests %d; turn %s to %s; stored activity found=%v; %s\n",
		name, token, capture.Generation, capture.Session, capture.Pod.Name, capture.Pod.UID, capture.Pod.ImageID, capture.MarkerRequests,
		capture.LastTurnStart.Format(time.RFC3339Nano), capture.LastTurnEnd.Format(time.RFC3339Nano), found, dir)
	return capture
}

func (r *layoutCaptureRun) awaitStartupDrained(name string, ready api.OperatorClaim, settled supervise.ClaimState) {
	r.t.Helper()
	records := record.NewStore()
	eventID := terminalEventID(supervise.Claim{Token: ready.Token, Generation: ready.Generation}, supervise.StateReady)
	testwait.Until(r.t, name+": committed Ready, stored "+string(settled)+" and no queued or pending startup work", func() (api.OperatorClaim, bool) {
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
		if run.Claim.State == supervise.StateFailed || run.Claim.State == supervise.StateQueued {
			r.t.Fatalf("%s stored claim %s is %s before marker delivery", name, ready.Token, run.Claim.State)
		}
		return held, len(run.Queued) == 0 && run.Claim.State == settled && run.Claim.Pending == nil &&
			claimHeldIn(held, settled, nil) && held.Pending == nil
	}, testwait.Span(10*time.Minute))
}

func (r *layoutCaptureRun) requirePod(held api.OperatorClaim, image, uid string) layoutPodCapture {
	r.t.Helper()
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
		if image == layoutOlderImage {
			written, ok := r.olderTemplates.pod(locator.Namespace, locator.Name)
			if !ok {
				r.t.Fatalf("%s pod %s: the first boot wrote no older-layout template for Sandbox %s/%s", held.Token, pod.Name, locator.Namespace, locator.Name)
			}
			if err := errors.Join(layoutRequireOlderSlots(pod.Spec, r.cfg.Runtime.Kubernetes.AgentSecrets != nil, locator.Name), layoutRequireWritten(pod.Spec, written)); err != nil {
				r.t.Fatalf("%s pod %s does not carry the older image's slot layout: %v", held.Token, pod.Name, err)
			}
		}
		arm := "head"
		if image == layoutOlderImage {
			arm = "older"
		}
		var identity layoutImageIdentity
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

func layoutReadError(path string, err error) error {
	if err == nil {
		return nil
	}
	return errors.Join(fmt.Errorf("capture read %s: %w", path, err), os.WriteFile(path+".error.txt", []byte(err.Error()+"\n"), 0o600))
}

func (r *layoutCaptureRun) writeJSON(path string, value any) {
	r.t.Helper()
	if err := layoutWriteJSON(path, value); err != nil {
		r.t.Fatal(err)
	}
}

func layoutWriteJSON(path string, value any) error {
	body, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return fmt.Errorf("encode evidence %s: %w", path, err)
	}
	if err := os.WriteFile(path, append(body, '\n'), 0o600); err != nil {
		return fmt.Errorf("write evidence %s: %w", path, err)
	}
	return nil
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

func (r *layoutCaptureRun) finish() {
	verdicts := make([]layoutEvidenceVerdict, 0, len(r.launches))
	var first *layoutLaunchCapture
	failed := r.t.Failed()
	var writeErrors []error
	for _, capture := range r.launches {
		var previous *layoutLaunchCapture
		if capture.Name == "A-new-older" {
			first = capture
		} else {
			previous = first
		}
		verdict := readLayoutEvidence(os.DirFS(r.dir), capture.Name, r.headImage, previous)
		verdicts = append(verdicts, verdict)
		failed = failed || !verdict.Pass
		fmt.Printf("VERDICT %s: pass=%v; problems=%v\n", verdict.Name, verdict.Pass, verdict.Problems)
		if err := layoutWriteJSON(filepath.Join(r.dir, "launches", capture.Name, "verdict.json"), verdict); err != nil {
			writeErrors = append(writeErrors, err)
		}
	}
	if err := layoutWriteJSON(filepath.Join(r.dir, "verdicts.json"), verdicts); err != nil {
		writeErrors = append(writeErrors, err)
	}
	if err := layoutWriteJSON(filepath.Join(r.dir, "report.json"), map[string]any{"mode": "proof", "failed": failed || len(writeErrors) != 0, "project": r.project,
		"daemonContract": api.DaemonAPIVersion(), "olderImage": layoutOlderImage, "headImage": r.headImage,
		"launches": r.launches, "verdicts": verdicts, "operator": r.operator}); err != nil {
		writeErrors = append(writeErrors, err)
	}
	if len(writeErrors) != 0 {
		r.t.Errorf("save proof verdicts: %v", errors.Join(writeErrors...))
	}
	for _, verdict := range verdicts {
		if !verdict.Pass {
			r.t.Errorf("%s: %s", verdict.Name, strings.Join(verdict.Problems, "; "))
		}
	}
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
}

type layoutRegistration struct {
	claim      claim.Token
	session    string
	secret     string
	generation uint64
}

type layoutAPIRecorder struct {
	t           *testing.T
	url         string
	proxy       *httputil.ReverseProxy
	file        *os.File
	mu          sync.Mutex
	kept        []layoutAPIAnswer
	registered  map[[sha256.Size]byte]layoutRegistration
	credentials map[claim.Token]layoutRegistration
}

type layoutAPIContextKey struct{}

func newLayoutAPIRecorder(t *testing.T, target, path string) *layoutAPIRecorder {
	u, err := url.Parse(target)
	if err != nil {
		t.Fatal(err)
	}
	a := &layoutAPIRecorder{t: t, file: evidenceFile(t, path), proxy: httputil.NewSingleHostReverseProxy(u),
		registered: map[[sha256.Size]byte]layoutRegistration{}, credentials: map[claim.Token]layoutRegistration{}}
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
		a.registered[sha256.Sum256([]byte(registration.Secret))] = layoutRegistration{
			claim: registration.ClaimToken, session: answer.Session, generation: registration.Generation,
		}
		a.credentials[registration.ClaimToken] = layoutRegistration{
			claim: registration.ClaimToken, session: answer.Session, generation: registration.Generation, secret: registration.Secret,
		}
		a.mu.Unlock()
		return nil
	}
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

func (a *layoutAPIRecorder) secret(held api.OperatorClaim) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	registration, ok := a.credentials[held.Token]
	if ok && registration.session == held.Session && registration.generation == held.Generation {
		return registration.secret
	}
	a.t.Fatalf("no recorded registration for %s at generation %d", held.Token, held.Generation)
	return ""
}

func (a *layoutAPIRecorder) ready(token claim.Token, generation uint64) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	registered, ready := false, false
	for _, answer := range a.kept {
		if answer.Claim != token || answer.Generation != generation {
			continue
		}
		registered = registered || (answer.Route == "/legion/v1/claims/register" && answer.Status == http.StatusOK)
		ready = ready || (answer.Route == "/legion/v1/claims/ready" && answer.Status == http.StatusNoContent)
		if registered && ready {
			return true
		}
	}
	return false
}
