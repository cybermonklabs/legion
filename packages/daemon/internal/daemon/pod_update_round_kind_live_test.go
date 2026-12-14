//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

const podRoundKindSweep = 15 * time.Second

// Disabling reconcileOrphans' call to reconcilePodUpdates must fail with "no round opened".
// Bypassing the answer wait or the bound must fail before either pod may change its UID.
// The agent is a protocol stub; the runtime, launcher, shim, claims, sweep and resume are real.
func TestADriftedIssuePodsUpdateRoundLive(t *testing.T) {
	// Not parallel: fixtureenv.Live restores the process environment, and this driver owns one cluster.
	fixtureenv.Live(t)
	env := map[string]string{}
	for _, name := range []string{"LEGION_TEST_PG_DSN", "LEGION_E2E_NATS_URL", "LEGION_E2E_KUBECONFIG", "LEGION_E2E_KUBE_CONTEXT", "LEGION_E2E_IMAGE", "LEGION_E2E_STREAM_HOST", "LEGION_E2E_WORK"} {
		if env[name] = os.Getenv(name); env[name] == "" {
			t.Fatalf("UNKNOWN: %s is unset; run scripts/e2e/pod-update-round-kind.sh", name)
		}
	}
	if !strings.HasPrefix(env["LEGION_E2E_KUBE_CONTEXT"], "kind-") {
		t.Fatal("the pod-round proof runs only on its script's kind cluster")
	}
	for _, tc := range []struct {
		name, project string
		work          bool
	}{
		{name: "clean", project: "ROUNDCLEAN"},
		{name: "unpushed", project: "ROUNDWORK", work: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Not parallel: the cases restart supervision and use the cluster's providers Secrets.
			r := newPodRoundKind(t, env, tc.name, tc.project, tc.work)
			r.run()
		})
	}
}

type podRoundKind struct {
	t          *testing.T
	ctx        context.Context
	cfg        config.Config
	path       string
	issue      string
	work       bool
	st         *store.Store
	log        *slog.Logger
	clients    *kubernetes.Clientset
	s          *supervision
	stream     string
	api        atomic.Pointer[http.Server]
	publisher  *podRoundKindPublisher
	mu         sync.Mutex
	publishes  []podRoundKindPublish
	result     *os.File
	leakCheck  string
}

type podRoundKindPublish struct {
	Topic   string          `json:"topic"`
	Message string          `json:"message"`
	Payload json.RawMessage `json:"payload"`
	Key     string          `json:"key"`
}

func newPodRoundKind(t *testing.T, env map[string]string, name, project string, work bool) *podRoundKind {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	t.Cleanup(cancel)
	dir := filepath.Join(env["LEGION_E2E_WORK"], name)
	path := writeBurstableLiveConfig(t, dir, project, env["LEGION_E2E_STREAM_HOST"], env["LEGION_E2E_IMAGE"],
		env["LEGION_E2E_KUBECONFIG"], env["LEGION_E2E_KUBE_CONTEXT"], `    resources:
      issue: {cpu: 2, cpu_request: 250m, memory: 2Gi, memory_request: 512Mi, ephemeral_storage: 4Gi, ephemeral_storage_request: 1Gi}
    repository_cache:
      resources: {cpu: 1, cpu_request: 250m, memory: 1Gi, memory_request: 256Mi, ephemeral_storage: 4Gi, ephemeral_storage_request: 1Gi}
`)
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	body = append([]byte("pod_update_grace_minutes: 2\n"), body...)
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadForValidation(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	pool := isolatedOutboxPool(t)
	st, err := store.Open(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if _, err := st.Pool().Exec(ctx, idleRigSessionTable()); err != nil {
		t.Fatal(err)
	}
	result, err := os.Create(filepath.Join(dir, "result.json"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = result.Close() })
	logFile, err := os.Create(filepath.Join(dir, "daemon.log"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = logFile.Close() })
	r := &podRoundKind{t: t, ctx: ctx, cfg: cfg, path: path, issue: project + "-1", work: work, st: st,
		log: slog.New(slog.NewJSONHandler(logFile, nil)), result: result, leakCheck: serveLiveLeakCheck(t)}
	projectToken, err := claim.ProjectToken(project)
	if err != nil {
		t.Fatal(err)
	}
	seedWorkflowTreeIn(t, st, projectToken, record.Issue{Key: r.issue, Project: project, Tree: r.issue,
		Title: "Pod update round", Repo: burstableLiveRepository.String(), GitHubRepo: burstableLiveRepository.String(),
		DefaultBranch: "master", Phase: phase.Implementing, Generation: 1, Status: "in_progress", HandedOver: true, Rank: "U"})

	bus, err := nats.Connect(env["LEGION_E2E_NATS_URL"])
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(bus.Close)
	r.publisher = &podRoundKindPublisher{bus: bus, st: st}
	observed, err := os.Create(filepath.Join(dir, "role-topics.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = observed.Close() })
	sub, err := bus.Subscribe(notify.RoleTopicPrefix+">", func(message *nats.Msg) {
		var publish podRoundKindPublish
		if err := json.Unmarshal(message.Data, &publish); err != nil {
			t.Errorf("read a role-topic publish: %v", err)
			return
		}
		publish.Topic = message.Subject
		r.mu.Lock()
		defer r.mu.Unlock()
		r.publishes = append(r.publishes, publish)
		if err := json.NewEncoder(observed).Encode(publish); err != nil {
			t.Errorf("record a role-topic publish: %v", err)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := bus.Flush(); err != nil {
		t.Fatal(err)
	}

	// The agent calls the real claim API. Only its transcript persistence and Envoy's
	// registry are stood in for; neither chooses an update-round state or a runtime event.
	server := httptest.NewUnstartedServer(http.HandlerFunc(r.serve))
	listener, err := net.Listen("tcp", net.JoinHostPort(cfg.Bind, "0"))
	if err != nil {
		t.Fatal(err)
	}
	_ = server.Listener.Close()
	server.Listener = listener
	server.Start()
	t.Cleanup(server.Close)
	r.cfg.DaemonURL, r.cfg.EnvoyURL = server.URL, server.URL
	r.cfg.PostgresDSN = pool.Config().ConnString()
	r.cfg.WorkerStopTimeout = 5 * time.Second
	// The stable stream address survives the configuration reload, as a daemon Service does.
	r.stream = "tcp://" + net.JoinHostPort(cfg.Bind, "0")
	rc, err := kubeClient(*cfg.Runtime.Kubernetes)
	if err != nil {
		t.Fatal(err)
	}
	r.clients, err = kubernetes.NewForConfig(rc)
	if err != nil {
		t.Fatal(err)
	}
	if err := sandbox.CheckInstalled(ctx, rc, agentSandbox); err != nil {
		t.Fatal(err)
	}
	putLiveProvidersSecret(ctx, t, r.cfg, r.log)
	secretName := sandbox.ProvidersSecretName(projectToken)
	secret, err := r.clients.CoreV1().Secrets(cfg.Runtime.Kubernetes.Namespace).Get(ctx, secretName, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	// The real launcher's resume lookup reads this run's database, never a deployed session store.
	sessionDSN, err := testdb.DatabaseURL(pool.Config().ConnString(), pool.Config().ConnConfig.Database)
	if err != nil {
		t.Fatal(err)
	}
	secret.Data["SESSION_DSN"] = []byte(sessionDSN)
	if _, err := r.clients.CoreV1().Secrets(secret.Namespace).Update(ctx, secret, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if r.s != nil {
			r.s.stop()
		}
	})
	return r
}

func (r *podRoundKind) serve(w http.ResponseWriter, request *http.Request) {
	switch {
	case request.Method == http.MethodPost && request.URL.Path == "/proof/session":
		var session struct{ Path string }
		if err := json.NewDecoder(request.Body).Decode(&session); err != nil || session.Path == "" {
			http.Error(w, "a session path is required", http.StatusBadRequest)
			return
		}
		if _, err := r.st.Pool().Exec(request.Context(), `insert into omp_session_files(path, mtime_ms) values ($1, $2)
			on conflict(path) do update set mtime_ms = excluded.mtime_ms`, session.Path, time.Now().UnixMilli()); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case strings.HasPrefix(request.URL.Path, "/v1/registry/"):
		w.WriteHeader(http.StatusNotFound)
	case strings.HasPrefix(request.URL.Path, "/v1/roles/"):
		holder, state, err := r.publisher.RoleHolder(request.Context(), strings.TrimPrefix(request.URL.Path, "/v1/roles/"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"holder": holder, "holder_state": state})
	default:
		if server := r.api.Load(); server != nil {
			server.Handler.ServeHTTP(w, request)
		} else {
			http.Error(w, "supervision is restarting", http.StatusServiceUnavailable)
		}
	}
}

func (r *podRoundKind) boot() {
	r.t.Helper()
	project, err := claim.ProjectToken(r.cfg.Project)
	if err != nil {
		r.t.Fatal(err)
	}
	composer, err := prompts.New(r.cfg.StateDir)
	if err != nil {
		r.t.Fatal(err)
	}
	w := &workflowRuntime{pool: r.st.Pool(), records: record.NewStore(), dispatchProject: r.cfg.Project, log: r.log}
	rounds := &launchRounds{}
	makeWork := r.work && r.s == nil
	p := plan{project: project, stream: r.stream, clock: supervise.RealClock{}, orphanSweep: podRoundKindSweep,
		stopBudget: 20 * time.Second, prompts: composer, installed: appauth.NewInstalled(), left: appauth.NewLeftOut(),
		repositories: newRepositories(r.cfg.Project, nil), secrets: map[string]string{"ENVOY_TOKEN": "placeholder-envoy-token"},
		enqueue: w.enqueueOutbox, launchRounds: rounds,
		launchRepository: func(context.Context, string) (launchRepository, error) {
			return launchRepository{Repo: burstableLiveRepository, DefaultBranch: "master"}, nil
		},
		recordedRepository: func(context.Context, string) (string, error) { return burstableLiveRepository.String(), nil },
	}
	p.newRuntime = func(ctx context.Context, listener *stream.Listener, address string, _ appauth.Source,
		_ func(context.Context, string) (ghrepo.Repository, string, error), st *store.Store, _ func() []ghrepo.Repository) (runtime.Runtime, error) {
		rc, err := kubeClient(*r.cfg.Runtime.Kubernetes)
		if err != nil {
			return nil, err
		}
		rt, _, err := burstableLiveRuntime(ctx, r.cfg, rc, listener, r.leakCheck, r.log, burstableLiveRepository,
			func(opts *sandbox.Options) {
				opts.Store, opts.StreamURL = st, address
				opts.RoundPodEnds, opts.LaunchTakes, opts.LaunchTook = rounds.ends, rounds.takes, rounds.took
				opts.Agent = []string{"/bin/sh", "-c", `exec /usr/local/bin/bun -e "$1"`, "pod-round-agent", podRoundKindAgent(makeWork)}
			})
		return rt, err
	}
	s, err := openSupervision(r.ctx, r.cfg, r.log, p, r.st, outboxTokens{}, nil, 0, supervise.NewRefreshGate(0), nil)
	if err != nil {
		r.t.Fatal(err)
	}
	r.s = s
	r.stream = s.stream.Addr()
	rounds.bind(s.roundPodEndsAtLaunch, s.recordLaunchTakes, s.tellLaunchTook)
	r.api.Store(api.NewServer(r.cfg.Bind, 0, api.Options{Supervisor: s.supervisor, BootTokens: s.tokens,
		Project: project, DispatchProject: r.cfg.Project, Pool: r.st.Pool(), Record: record.NewStore(),
		Controller: r.st, ClaimActivity: r.st, Stopping: s.stopping, Drained: s.draining, Decisions: s.decided, Log: r.log}))
	if err := s.start(r.ctx, nil); err != nil {
		r.t.Fatal(err)
	}
}

func (r *podRoundKind) claims() []supervise.Claim {
	r.t.Helper()
	group, err := r.s.supervisor.IssueClaims(r.ctx, r.issue)
	if err != nil {
		r.t.Fatal(err)
	}
	return group
}

func (r *podRoundKind) until(limit time.Duration, what string, ready func() bool) {
	r.t.Helper()
	end := time.NewTimer(limit)
	defer end.Stop()
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	for {
		if ready() {
			return
		}
		select {
		case <-r.ctx.Done():
			r.t.Fatalf("%s: %v", what, r.ctx.Err())
		case <-end.C:
			r.t.Fatal(what)
		case <-tick.C:
		}
	}
}

func (r *podRoundKind) run() {
	r.t.Helper()
	r.boot()
	project, err := claim.ProjectToken(r.cfg.Project)
	if err != nil {
		r.t.Fatal(err)
	}
	for _, role := range []claim.Role{claim.RoleArchitect, claim.RoleImplementer} {
		token, err := claim.NewToken(project, r.issue, role)
		if err != nil {
			r.t.Fatal(err)
		}
		m, _, err := r.s.supervisor.Create(r.ctx, supervise.Claim{Token: token, Project: project, Tree: r.issue,
			Issue: r.issue, Role: role, Generation: 1, State: supervise.StateQueued}, "You are the pod-round proof's agent.\n")
		if err != nil {
			r.t.Fatal(err)
		}
		if err := m.Handle(r.ctx, supervise.RequestSpawn{Claim: token}); err != nil {
			r.t.Fatal(err)
		}
	}
	r.until(6*time.Minute, "both real role processes must register and become ready", func() bool {
		group := r.claims()
		return len(group) == 2 && group[0].State == supervise.StateReady && group[1].State == supervise.StateReady
	})
	group := r.claims()
	old := group[0].Locator.Sandbox.PodUID
	name := group[0].Locator.Sandbox.Name
	initial, err := r.clients.CoreV1().Pods(r.cfg.Runtime.Kubernetes.Namespace).Get(r.ctx, name, metav1.GetOptions{})
	if err != nil || string(initial.UID) != old {
		r.t.Fatalf("read the original pod before watching its UIDs: %+v, %v", initial, err)
	}
	watcher, err := r.clients.CoreV1().Pods(initial.Namespace).Watch(r.ctx, metav1.ListOptions{
		FieldSelector: "metadata.name=" + name, ResourceVersion: initial.ResourceVersion,
	})
	if err != nil {
		r.t.Fatal(err)
	}
	var uidMu sync.Mutex
	uids := map[string]bool{old: true}
	var watchErr error
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		for event := range watcher.ResultChan() {
			pod, ok := event.Object.(*corev1.Pod)
			uidMu.Lock()
			if !ok {
				watchErr = fmt.Errorf("pod UID watch returned %s: %v", event.Type, event.Object)
			} else {
				uids[string(pod.UID)] = true
			}
			uidMu.Unlock()
		}
	}()
	defer func() { watcher.Stop(); <-watchDone }()
	for _, c := range group {
		if c.Locator.Sandbox.PodUID != old {
			r.t.Fatal("the two roles did not launch in one issue pod")
		}
		m, _ := r.s.supervisor.Machine(c.Token)
		if err := m.Handle(r.ctx, supervise.RequestDeliver{Claim: c.Token, Task: "End this proof turn.", ID: "proof-" + string(c.Token)}); err != nil {
			r.t.Fatal(err)
		}
	}
	r.until(time.Minute, "every initial turn must actually end", func() bool {
		for _, c := range r.claims() {
			if c.State == supervise.StateWorking || c.Pending != nil || c.LastTurnEnd.IsZero() {
				return false
			}
		}
		return true
	})
	rt := r.s.runtime.(*sandbox.Runtime)
	read, err := rt.PodWorkspaceWork(r.ctx, r.issue, false, nil)
	if err != nil || read.PodUID != old || read.HoldsWork() != r.work || (r.work && read.Count != 1) {
		r.t.Fatalf("workspace fixture: %+v, %v; want pod %s, unpushed work %t (one commit in the work case)", read, err, old, r.work)
	}
	// A configuration reload re-adopts the same processes, on the same stream address.
	// Changing the configured ServiceAccount is a real breaking drift, not a patched UID.
	r.s.stop()
	r.api.Store(nil)
	account := "pod-round-" + strings.ToLower(r.cfg.Project)
	if _, err := r.clients.CoreV1().ServiceAccounts(r.cfg.Runtime.Kubernetes.Namespace).Create(r.ctx,
		&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: account}}, metav1.CreateOptions{}); err != nil {
		r.t.Fatal(err)
	}
	body, err := os.ReadFile(r.path)
	if err != nil {
		r.t.Fatal(err)
	}
	body = append(body, []byte("    pod:\n      service_account: "+account+"\n")...)
	if err := os.WriteFile(r.path, body, 0o600); err != nil {
		r.t.Fatal(err)
	}
	changed, err := config.LoadForValidation(r.path, nil)
	if err != nil {
		r.t.Fatal(err)
	}
	changed.DaemonURL, changed.EnvoyURL, changed.PostgresDSN, changed.WorkerStopTimeout = r.cfg.DaemonURL, r.cfg.EnvoyURL, r.cfg.PostgresDSN, r.cfg.WorkerStopTimeout
	r.cfg = changed
	r.boot()
	lane := newOutbox(r.st.Pool(), record.NewStore(), nil, r.publisher, r.s.supervisor, r.st, outboxTokens{}, nil, nil,
		project, r.cfg.Project, r.cfg.StateDir, "", r.s.plan.repositories, nil, false, r.log)
	var opened time.Time
	r.until(90*time.Second, "UNKNOWN: no round opened by the daemon's own sweep", func() bool {
		for _, c := range r.claims() {
			if c.UpdateRound == "pod:"+old && c.UpdateOpenedAt != nil {
				if !runtime.Breaks(c.UpdateReasons) {
					r.t.Fatalf("round %s opened over no breaking drift: %s", c.UpdateRound, c.UpdateReasons)
				}
				opened = *c.UpdateOpenedAt
				return true
			}
		}
		return false
	})
	if r.cfg.PodUpdateGrace != 2*time.Minute {
		r.t.Fatalf("pod_update_grace_minutes loaded as %s, want 2m", r.cfg.PodUpdateGrace)
	}
	bound := opened.Add(r.cfg.PodUpdateGrace)
	fmt.Printf("ROUND %s pod=%s opened=%s bound=%s\n", r.issue, old, opened.Format(time.RFC3339Nano), bound.Format(time.RFC3339Nano))
	asked := false
	r.until(8*time.Minute, "both roles must resume through supervision into one changed pod UID", func() bool {
		if err := lane.RunOnce(r.ctx); err != nil {
			r.t.Fatal(err)
		}
		group := r.claims()
		allAsked, resumed := len(group) == 2, len(group) == 2
		for _, c := range group {
			if c.UpdateSignalledAt != nil {
				r.t.Fatal("the stub agent answered an update round")
			}
			allAsked = allAsked && c.UpdateTaskedAt != nil
			resumed = resumed && c.Locator != nil && c.Locator.Sandbox.PodUID != old &&
				(c.State == supervise.StateReady || c.State == supervise.StateIdle) && c.UpdateRound == ""
		}
		asked = asked || allAsked
		pod, err := r.clients.CoreV1().Pods(r.cfg.Runtime.Kubernetes.Namespace).Get(r.ctx, name, metav1.GetOptions{})
		if time.Now().Before(bound) {
			if err != nil || string(pod.UID) != old || pod.DeletionTimestamp != nil {
				r.t.Fatalf("pod changed before the unanswered round's bound: pod=%+v, error=%v", pod, err)
			}
		}
		return resumed
	})
	group = r.claims()
	newUID := group[0].Locator.Sandbox.PodUID
	pod, err := r.clients.CoreV1().Pods(r.cfg.Runtime.Kubernetes.Namespace).Get(r.ctx, name, metav1.GetOptions{})
	if err != nil {
		r.t.Fatal(err)
	}
	if newUID == old || string(pod.UID) != newUID || group[1].Locator.Sandbox.PodUID != newUID || pod.Spec.ServiceAccountName != account {
		r.t.Fatalf("replacement pod and resumed roles disagree: old=%s new=%s pod=%+v claims=%+v", old, newUID, pod, group)
	}
	if !asked {
		r.t.Fatal("UNKNOWN: the round opened but its asks never reached both roles")
	}
	r.until(time.Minute, "UNKNOWN: no positive role-topic publish for each of the two roles", func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		for _, c := range group {
			found := false
			for _, publish := range r.publishes {
				found = found || publish.Topic == notify.RoleTopicPrefix+string(c.Token)
			}
			if !found {
				return false
			}
		}
		return true
	})
	// More than one replacement is a failure too; a new UID alone cannot hide a replacement loop.
	stableUntil := time.Now().Add(2 * podRoundKindSweep)
	r.until(3*podRoundKindSweep, "the replacement must stay observable for two sweeps", func() bool {
		pod, err := r.clients.CoreV1().Pods(r.cfg.Runtime.Kubernetes.Namespace).Get(r.ctx, name, metav1.GetOptions{})
		if err != nil || string(pod.UID) != newUID || pod.DeletionTimestamp != nil {
			r.t.Fatalf("more than one pod replacement: new UID %s, pod=%+v, error=%v", newUID, pod, err)
		}
		for _, c := range r.claims() {
			if c.UpdateRound != "" || c.Locator == nil || c.Locator.Sandbox.PodUID != newUID {
				r.t.Fatalf("the replacement opened another round or moved a role again: %+v", c)
			}
		}
		return !time.Now().Before(stableUntil)
	})
	uidMu.Lock()
	count, oldSeen, newSeen, observationErr := len(uids), uids[old], uids[newUID], watchErr
	uidMu.Unlock()
	select {
	case <-watchDone:
		r.t.Fatal("UNKNOWN: the Kubernetes UID watch ended before the proof's final read")
	default:
	}
	if observationErr != nil || count != 2 || !oldSeen || !newSeen {
		r.t.Fatalf("want exactly the original and one replacement UID; observed count=%d old=%t new=%t error=%v",
			count, oldSeen, newSeen, observationErr)
	}
	if err := json.NewEncoder(r.result).Encode(map[string]any{"issue": r.issue, "old_uid": old, "new_uid": newUID,
		"round_opened": opened, "bound": bound, "workspace": read, "roles": len(group), "observed_uids": count}); err != nil {
		r.t.Fatal(err)
	}
	fmt.Printf("REPLACED %s old=%s new=%s roles=2\n", r.issue, old, newUID)
}

// This is Envoy's boundary alone. The real outbox publishes on the run's NATS, and the
// subscription above records every role subject without asking the stub agent to act on it.
type podRoundKindPublisher struct {
	bus *nats.Conn
	st  *store.Store
}

func (p *podRoundKindPublisher) RoleHolder(ctx context.Context, role string) (string, string, error) {
	c, found, err := p.st.ReadClaim(ctx, claim.Token(role))
	if err != nil {
		return "", "", err
	}
	if !found || c.Session == "" {
		return "", "", notify.ErrNoHolder
	}
	return c.Session, notify.StateLive, nil
}

func (p *podRoundKindPublisher) Publish(ctx context.Context, topic, message string, payload any, key string) (string, error) {
	holder, _, err := p.RoleHolder(ctx, strings.TrimPrefix(topic, notify.RoleTopicPrefix))
	if err != nil {
		return "", err
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	body, err := json.Marshal(podRoundKindPublish{Topic: topic, Message: message, Payload: data, Key: key})
	if err != nil {
		return "", err
	}
	if err := p.bus.Publish(topic, body); err != nil {
		return "", err
	}
	return holder, p.bus.FlushWithContext(ctx)
}

func (p *podRoundKindPublisher) PublishKept(ctx context.Context, topic, message string, payload any, key string) (bool, error) {
	_, err := p.Publish(ctx, topic, message, payload, key)
	return false, err
}

// The stub registers and ends real shim turns, but never calls ready-for-update. Its
// only workspace write is the unpushed case's initial commit; it never pushes anything.
func podRoundKindAgent(work bool) string {
	return fmt.Sprintf(`
const env = process.env;
const send = value => console.log(JSON.stringify(value));
const post = async (path, body) => {
  const response = await fetch(env.LEGION_DAEMON_URL + path, {
    method: "POST", headers: {"Content-Type": "application/json"}, body: JSON.stringify(body)
  });
  if (!response.ok) throw new Error(path + ": " + response.status + " " + await response.text());
  const text = await response.text();
  return text ? JSON.parse(text) : null;
};
if (%t && env.LEGION_ROLE === "architect" && !await Bun.file("pod-round-work.txt").exists()) {
  await Bun.write("pod-round-work.txt", "one commit absent from origin\n");
  const jj = ["/usr/local/bin/jj", "--config", 'user.name="Pod Round"',
    "--config", 'user.email="pod-round@example.com"'];
  for (const argv of [[...jj, "describe", "-m", "Keep this work until the bound"], [...jj, "new"]]) {
    const child = Bun.spawn(argv, {stdout: "ignore", stderr: "pipe"});
    const error = await new Response(child.stderr).text();
    if (await child.exited !== 0) throw new Error(error);
  }
}
const bootToken = (await Bun.file(env.LEGION_BOOT_TOKEN_FILE).text()).trim();
const sessionId = "pod-round-" + env.LEGION_ISSUE + "-" + env.LEGION_ROLE;
const sessionFile = "/legion/sessions/" + sessionId + ".jsonl";
await post("/proof/session", {path: sessionFile});
const registration = await post("/legion/v1/claims/register", {
  bootToken, sessionId, ompSessionFile: sessionFile, agentId: "pod-round-stub", pluginContract: %d
});
const identity = {claimToken: registration.claimToken, secret: registration.secret,
  sessionId, generation: registration.generation};
send({type: "ready", protocolVersion: 1});
await post("/legion/v1/claims/ready", identity);
const report = () => post("/legion/v1/claims/activity", {claimToken: identity.claimToken,
  sessionId, secret: identity.secret, activity: {at: new Date().toISOString(),
    backgroundWork: {running: false, kinds: []}, phase: {nextReminderAt: null}}});
await report();
for await (const line of (await import("node:readline")).createInterface({input: process.stdin})) {
  const frame = JSON.parse(line);
  if (frame.type === "get_state") {
    send({type: "response", id: frame.id, command: "get_state", success: true, data: {isStreaming: false}});
  } else if (frame.type === "prompt") {
    send({type: "response", id: frame.id, command: "prompt", success: true});
    send({type: "agent_start"});
    await report();
    send({type: "agent_end"});
    send({type: "prompt_result", id: frame.id, agentInvoked: true, status: "completed", sessionSettled: true});
  }
}
`, work, api.DaemonAPIVersion())
}
