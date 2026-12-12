//go:build e2e

package daemon

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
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

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// TestFirstMessageInIssuePod runs the daemon and its listener against a real Sandbox issue pod.
func TestFirstMessageInIssuePod(t *testing.T) {
	host, image, kubeconfig, kubecontext := os.Getenv("LEGION_E2E_STREAM_HOST"), os.Getenv("LEGION_E2E_SANDBOX_IMAGE"), os.Getenv("LEGION_E2E_KUBECONFIG"), os.Getenv("LEGION_E2E_KUBECONTEXT")
	for name, value := range map[string]string{"LEGION_E2E_STREAM_HOST": host, "LEGION_E2E_SANDBOX_IMAGE": image, "LEGION_E2E_KUBECONFIG": kubeconfig, "LEGION_E2E_KUBECONTEXT": kubecontext} {
		if value == "" {
			t.Fatalf("%s is required by scripts/e2e/first-message-pod-kind.sh", name)
		}
	}
	issuer, identity := firstMessageIdentity(t)
	r := startRig(t, rigOptions{script: "scripts/e2e/first-message-pod-kind.sh", model: rigModelStandin, dispatch: true,
		listenerBinary: testbuild.EnvoyBinary(t, "./cmd/listener"), dispatchTokenFile: identity,
		listenerEnv: []string{"ENVOY_OIDC_ISSUER=" + issuer, "ENVOY_OIDC_AUDIENCE=" + firstMessageAudience,
			"ENVOY_OIDC_ACCOUNTS=" + firstMessageDispatchPrincipal, "ENVOY_DISPATCH_PRINCIPAL=" + firstMessageDispatchPrincipal}})
	dispatchCall(t, r.scratch.base, http.MethodPost, "/api/v1/projects", map[string]string{"key": r.cfg.Project, "name": "First-message pod proof"}, nil)
	dispatchCall(t, r.scratch.base, http.MethodPut, "/api/v1/projects/"+r.cfg.Project+"/default-repository", map[string]any{"repo": burstableLiveRepository.String()}, nil)
	var created struct {
		Key string `json:"key"`
	}
	dispatchCall(t, r.scratch.base, http.MethodPost, "/api/v1/issues", map[string]any{"project": r.cfg.Project, "title": "First-message pod proof"}, &created)
	if created.Key == "" || !claim.KeyOfProject(r.cfg.Project, created.Key) {
		t.Fatalf("scratch issue %q is not in project %s", created.Key, r.cfg.Project)
	}
	issue := created.Key
	dispatchCall(t, r.scratch.base, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"status": "in_progress", "labels": []string{"legion"}}, nil)

	configPath := writeBurstableLiveConfig(t, t.TempDir(), r.cfg.Project, host, image, kubeconfig, kubecontext, "")
	podConfig, err := config.LoadForValidation(configPath, nil)
	if err != nil {
		t.Fatalf("load kind configuration: %v", err)
	}
	r.cfg.Runtime = podConfig.Runtime
	r.cfg.DaemonURL = podHTTPForward(t, host, r.cfg.DaemonURL)
	r.cfg.EnvoyURL = podHTTPForward(t, host, r.front.url)
	r.cfg.DispatchURL, r.cfg.DispatchTokenFile = podHTTPForward(t, host, r.scratch.base), r.rt.dispatchTokenFile
	r.cfg.NatsURLs = []string{podURLForward(t, host, r.nats.url)}
	storeURL, err := url.Parse(r.cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("parse the test store URL: %v", err)
	}
	sessionDSN, err := testdb.DatabaseURL(r.cfg.PostgresDSN, strings.TrimPrefix(storeURL.Path, "/"))
	if err != nil {
		t.Fatalf("derive the plain session database URL: %v", err)
	}
	remoteDSN := podURLForward(t, host, sessionDSN)
	rc, err := kubeClient(*r.cfg.Runtime.Kubernetes)
	if err != nil {
		t.Fatal(err)
	}
	client, err := kubernetes.NewForConfig(rc)
	if err != nil {
		t.Fatal(err)
	}
	ctx := testwait.Context(t)
	secret, err := liveProvidersSecret(r.cfg, quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	secret.Data[r.cfg.Runtime.Kubernetes.SessionStore.DSNSecretKey()] = []byte(remoteDSN)
	if _, err := client.CoreV1().Secrets(secret.Namespace).Create(ctx, secret, metav1.CreateOptions{}); err != nil {
		t.Fatalf("create session secret: %v", err)
	}
	t.Cleanup(func() {
		_ = client.CoreV1().Secrets(secret.Namespace).Delete(context.Background(), secret.Name, metav1.DeleteOptions{})
	})
	configureFirstMessagePodModel(t, r, client, host)
	leakAPI := serveLiveLeakCheck(t)

	seedFirstMessagePod(t, r, issue)
	implementer, tester, reviewer := r.token(issue, claim.RoleImplementer), r.token(issue, claim.RoleTester), r.token(issue, claim.RoleReviewer)
	seedFirstMessagePlan(t, r, issue, implementer)
	assertFirstMessageClaimVisible(t, r, implementer)
	for _, token := range []claim.Token{tester, reviewer} {
		if _, found := firstMessageRecordedClaim(t, r, token); found {
			t.Fatalf("claim %s exists before boot", token)
		}
	}

	serveFirstMessageGitHub(t, r, issue, burstableLiveRepository.String(), "master")
	o := r.overrides()
	tokens := &firstMessagePodTokens{workflowTokenRecorder: &workflowTokenRecorder{}}
	o.workflowTokens = tokens
	o.runtime = func(ctx context.Context, listener *stream.Listener, address string, _ appauth.Source,
		_ func(context.Context, string) (ghrepo.Repository, string, error), st *store.Store, _ func() []ghrepo.Repository) (runtime.Runtime, error) {
		external := "tcp://" + podTCPForward(t, host, strings.TrimPrefix(address, "tcp://"))
		rt, _, err := burstableLiveRuntime(ctx, r.cfg, rc, listener, leakAPI, slog.New(r.daemon), burstableLiveRepository,
			func(opts *sandbox.Options) {
				opts.Agent = nil
				opts.Store = st
				opts.StreamURL = external
				opts.Dispatch = sandbox.DispatchCredential{Bearer: r.scratch.token}
			})
		if err == nil {
			r.built.mu.Lock()
			r.built.conns, r.built.address = listener, address
			r.built.mu.Unlock()
		}
		return rt, err
	}
	r.d = startDaemonLoggingFor(t, t, r.cfg, o, slog.New(r.daemon))
	r.awaitReady(implementer)
	impl := firstMessagePodClaim(t, r, implementer)
	pod := impl.Locator.Sandbox
	if pod == nil || pod.Container != runtime.IssuePodContainer {
		t.Fatalf("implementer locator is not an issue pod: %+v", impl.Locator)
	}
	actualPod, err := client.CoreV1().Pods(pod.Namespace).Get(ctx, pod.Name, metav1.GetOptions{})
	if err != nil || string(actualPod.UID) != pod.PodUID {
		t.Fatalf("read issue pod %s/%s: pod=%v error=%v", pod.Namespace, pod.Name, actualPod, err)
	}
	roles := firstMessagePodRoles(t, kubeconfig, kubecontext, pod.Namespace, pod.Name)
	if roles["implementer"] != 1 || roles["tester"] != 0 || roles["reviewer"] != 0 {
		t.Fatalf("role processes before messages = %v, want one implementer and no future roles", roles)
	}
	for _, token := range []claim.Token{tester, reviewer} {
		if _, found := firstMessageRecordedClaim(t, r, token); found {
			t.Fatalf("claim %s exists before a message", token)
		}
	}
	sessions, err := ompsessions.ConnectURL(ctx, sessionDSN)
	if err != nil {
		t.Fatalf("open session store: %v", err)
	}
	t.Cleanup(func() { _ = sessions.Close(context.Background()) })
	if _, ok, err := ompsessions.Read(ctx, sessions, impl.SessionFile); err != nil || !ok {
		t.Fatalf("control: read implementer session %q: found=%t error=%v", impl.SessionFile, ok, err)
	}
	r.await("the implementer's phase task in its PostgreSQL transcript", 3*time.Minute, func() bool {
		body, ok, err := ompsessions.Read(testwait.Context(t), sessions, impl.SessionFile)
		if err != nil {
			t.Fatalf("read implementer session %q: %v", impl.SessionFile, err)
		}
		if !ok {
			return false
		}
		first, found := firstMessageWorkInput(body)
		return found && strings.Contains(first, "Implement the issue.")
	})
	firstMessagePodSessionCount(t, r, 1)

	text := "FIRST-POD-ENVOY-" + issue
	for range 2 {
		if err := rigPublishKept(ctx, r.front.url, r.listenerToken, "notifications.role."+string(tester), text, nil, "first-pod-"+issue, rigLaunchSession); err != nil {
			t.Fatal(err)
		}
	}
	firstMessagePodInput(t, r, sessions, tester, text, pod)
	firstMessagePodOneProcess(t, r, kubeconfig, kubecontext, tester, pod)
	firstMessagePodSessionCount(t, r, 2)

	// The reviewer reviews only a recorded pull request (INFRA-8837 R1).
	recordFirstMessagePullRequest(t, r, issue, burstableLiveRepository.String())
	comment := "FIRST-POD-DISPATCH-" + issue
	postFirstMessageComment(t, r.scratch.base, issue, reviewer, comment)
	firstMessagePodInput(t, r, sessions, reviewer, comment, pod)
	firstMessagePodOneProcess(t, r, kubeconfig, kubecontext, reviewer, pod)
	if got := r.issue(issue).Phase; got != phase.Implementing {
		t.Fatalf("issue %s advanced to %s before its implementer completed, want implementing", issue, got)
	}
	firstMessagePodSessionCount(t, r, 3)
}

func firstMessagePodSessionCount(t *testing.T, r *rig, want int) {
	t.Helper()
	var count int
	if err := r.st.Pool().QueryRow(testwait.Context(t), "select count(*) from public.omp_session_files").Scan(&count); err != nil {
		t.Fatalf("count pod sessions: %v", err)
	}
	if count != want {
		t.Fatalf("pod session count = %d, want %d", count, want)
	}
}

func seedFirstMessagePod(t *testing.T, r *rig, issue string) {
	t.Helper()
	ctx := context.Background()
	r.board.show(issue, "in_progress")
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := r.records.PutIssue(ctx, tx, record.Issue{Key: issue, Repo: burstableLiveRepository.String(), DefaultBranch: "master", GitHubRepo: burstableLiveRepository.String(),
			Tree: issue, Project: r.cfg.Project, Title: "First-message pod proof", Phase: phase.Implementing, Generation: 1,
			Status: "in_progress", DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: 1, HandedOver: true}); err != nil {
			return err
		}
		return r.admit(ctx, tx, issue)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.st.OpenTreeLifecycle(ctx, r.project, issue, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	token := r.token(issue, claim.RoleImplementer)
	if _, err := r.st.AdmitClaim(ctx, supervise.Claim{Token: token, Project: r.project, Tree: issue, Issue: issue, Role: claim.RoleImplementer,
		Generation: 1, State: supervise.StateLaunching, BootTokenHash: supervise.HashBootToken("pod-proof-" + randomSuffix(t)), ServingGeneration: 1}); err != nil {
		t.Fatal(err)
	}
	if err := r.st.PutDelivery(ctx, token, supervise.Delivery{ID: "pod-proof-" + randomSuffix(t), Task: "Implement the issue.", Generation: 1,
		Phase: phase.Implementing, QueuedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	writePrompt(t, r.cfg, token)
}

func firstMessagePodClaim(t *testing.T, r *rig, token claim.Token) supervise.Claim {
	t.Helper()
	var got supervise.Claim
	r.await("a registered process for "+string(token), 10*time.Minute, func() bool {
		var found bool
		got, found = firstMessageRecordedClaim(t, r, token)
		return found && got.SessionFile != "" && got.Locator != nil && got.Locator.Sandbox != nil
	})
	return got
}

func firstMessagePodInput(t *testing.T, r *rig, sessions *ompsessions.Conn, token claim.Token, text string, pod *runtime.SandboxLocator) {
	t.Helper()
	r.await("the original first message in the pod session for "+string(token), 10*time.Minute, func() bool {
		c, found := firstMessageRecordedClaim(t, r, token)
		if !found || c.SessionFile == "" || c.Locator == nil || c.Locator.Sandbox == nil {
			return false
		}
		if c.Locator.Sandbox.PodUID != pod.PodUID {
			t.Fatalf("%s runs in pod %s, want issue pod %s", token, c.Locator.Sandbox.PodUID, pod.PodUID)
		}
		content, ok, err := ompsessions.Read(testwait.Context(t), sessions, c.SessionFile)
		if err != nil {
			t.Fatalf("read pod session %s: %v", c.SessionFile, err)
		}
		if !ok {
			return false
		}
		first, found := firstMessageWorkInput(content)
		if !found {
			return false
		}
		if !strings.Contains(first, text) {
			t.Fatalf("first work input of %s = %q, want %q", token, first, text)
		}
		return true
	})
}

func firstMessagePodOneProcess(t *testing.T, r *rig, kubeconfig, kubecontext string, token claim.Token, pod *runtime.SandboxLocator) {
	t.Helper()
	c := firstMessagePodClaim(t, r, token)
	waitFirstMessageStartSettled(t, r, c.Issue, token)
	c = firstMessagePodClaim(t, r, token)
	roles := firstMessagePodRoles(t, kubeconfig, kubecontext, pod.Namespace, pod.Name)
	if roles[string(c.Role)] != 1 {
		t.Fatalf("pod role process counts %v; want one %s", roles, c.Role)
	}
	if c.Locator.Sandbox.PodUID != pod.PodUID || c.Locator.Sandbox.Generation != 1 {
		t.Fatalf("%s locator after message = %+v; want first generation in issue pod %s", token, c.Locator, pod.PodUID)
	}
	wantAgent := "step:2:p"
	if c.Role == claim.RoleReviewer {
		wantAgent = "step:3:p"
	}
	if string(c.SessionAgent) != wantAgent {
		t.Fatalf("%s agent = %q, want %q", token, c.SessionAgent, wantAgent)
	}
	if c.Pending != nil || c.GivenEntry != 0 || c.ServedEntry != 0 {
		t.Fatalf("%s was given a premature phase task: pending=%+v given=%d served=%d", token, c.Pending, c.GivenEntry, c.ServedEntry)
	}
}

func firstMessagePodRoles(t *testing.T, kubeconfig, kubecontext, namespace, pod string) map[string]int {
	t.Helper()
	out, err := exec.Command("kubectl", "--kubeconfig", kubeconfig, "--context", kubecontext, "-n", namespace,
		"exec", pod, "-c", runtime.IssuePodContainer, "--", "ps", "-eo", "args").CombinedOutput()
	if err != nil {
		t.Fatalf("list issue-pod processes: %v\n%s", err, out)
	}
	roles := map[string]int{}
	for _, line := range strings.Split(string(out), "\n") {
		words := strings.Fields(line)
		if len(words) < 3 || words[1] != "launcher" || words[2] != "role-init" {
			continue
		}
		for i := 3; i+1 < len(words); i++ {
			if words[i] == "--role" {
				roles[words[i+1]]++
				break
			}
		}
	}
	return roles
}

func configureFirstMessagePodModel(t *testing.T, r *rig, client *kubernetes.Clientset, host string) {
	t.Helper()
	agent := filepath.Join(r.home, ".omp", "profiles", r.profile, "agent")
	models, err := os.ReadFile(filepath.Join(agent, "models.yml"))
	if err != nil {
		t.Fatal(err)
	}
	external := podHTTPForward(t, host, r.standin.url)
	if strings.Count(string(models), r.standin.url) != 1 {
		t.Fatalf("stand-in endpoint not found once in %s", models)
	}
	models = []byte(strings.Replace(string(models), r.standin.url, external, 1))
	name := "first-message-model-" + r.project
	ns := r.cfg.Runtime.Kubernetes.Namespace
	cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns}, Data: map[string]string{"models.yml": string(models), "overlay.yml": "modelRoles:\n  default: " + r.model + "\n"}}
	if _, err := client.CoreV1().ConfigMaps(ns).Create(testwait.Context(t), cm, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.CoreV1().ConfigMaps(ns).Delete(context.Background(), name, metav1.DeleteOptions{}) })
	pod := &r.cfg.Runtime.Kubernetes.Pod
	pod.Env = map[string]string{"PI_CONFIG_FILES": "/etc/legion-first-message/overlay.yml"}
	pod.Volumes = []corev1.Volume{{Name: "first-message-model", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: name}}}}}
	pod.VolumeMounts = []corev1.VolumeMount{{Name: "first-message-model", MountPath: "/home/legion/.omp/profiles/legion/agent/models.yml", SubPath: "models.yml", ReadOnly: true},
		{Name: "first-message-model", MountPath: "/etc/legion-first-message/overlay.yml", SubPath: "overlay.yml", ReadOnly: true}}
}

func podHTTPForward(t *testing.T, host, raw string) string {
	t.Helper()
	return podURLForward(t, host, raw)
}

func podURLForward(t *testing.T, host, raw string) string {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		t.Fatalf("parse forwarded URL: %v", err)
	}
	u.Host = podTCPForward(t, host, u.Host)
	return u.String()
}

func podTCPForward(t *testing.T, host, target string) string {
	t.Helper()
	listener, err := net.Listen("tcp", net.JoinHostPort(host, "0"))
	if err != nil {
		t.Fatalf("listen for pod relay: %v", err)
	}
	var active sync.WaitGroup
	var mu sync.Mutex
	connections := make(map[net.Conn]struct{})
	closed := false
	acceptDone := make(chan struct{})
	track := func(c net.Conn) bool {
		mu.Lock()
		defer mu.Unlock()
		if closed {
			return false
		}
		connections[c] = struct{}{}
		return true
	}
	untrack := func(c net.Conn) {
		mu.Lock()
		delete(connections, c)
		mu.Unlock()
		_ = c.Close()
	}
	t.Cleanup(func() {
		_ = listener.Close()
		<-acceptDone
		mu.Lock()
		closed = true
		for c := range connections {
			_ = c.Close()
		}
		mu.Unlock()
		active.Wait()
	})
	go func() {
		defer close(acceptDone)
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			if !track(client) {
				_ = client.Close()
				return
			}
			active.Add(1)
			go func() {
				defer active.Done()
				defer untrack(client)
				server, err := net.DialTimeout("tcp", target, 10*time.Second)
				if err != nil {
					return
				}
				if !track(server) {
					_ = server.Close()
					return
				}
				defer untrack(server)
				done := make(chan struct{})
				go func() { _, _ = io.Copy(server, client); _ = server.Close(); close(done) }()
				_, _ = io.Copy(client, server)
				_ = client.Close()
				<-done
			}()
		}
	}()
	return net.JoinHostPort(host, strconv.Itoa(listener.Addr().(*net.TCPAddr).Port))
}

// firstMessagePodTokens gives the real worker a usable jj identity while retaining the rig's fake leases.
type firstMessagePodTokens struct {
	*workflowTokenRecorder
}

func (s *firstMessagePodTokens) Token(ctx context.Context, role appauth.AppRole, owner string) (appauth.Lease, error) {
	lease, err := s.workflowTokenRecorder.Token(ctx, role, owner)
	lease.Identity.Email = "legion-" + string(role) + "@example.test"
	return lease, err
}

func (s *firstMessagePodTokens) ReadToken(ctx context.Context, role appauth.AppRole, owner string) (appauth.Lease, error) {
	lease, err := s.workflowTokenRecorder.ReadToken(ctx, role, owner)
	lease.Identity.Email = "legion-" + string(role) + "@example.test"
	return lease, err
}
