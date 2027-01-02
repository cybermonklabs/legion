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

	"gopkg.in/yaml.v3"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/rolestart"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

//nolint:paralleltest // it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
func TestFirstMessageInIssuePod(t *testing.T) {
	if os.Getenv("FIRST_MESSAGE_POD_WORKSPACE_PROOF") != "1" {
		runFirstMessageInIssuePod(t, "", 0)
		return
	}
	evidence := os.Getenv("FIRST_MESSAGE_POD_EVIDENCE_DIR")
	if evidence == "" {
		t.Fatal("FIRST_MESSAGE_POD_EVIDENCE_DIR is required for the workspace proof")
	}
	if err := os.WriteFile(filepath.Join(evidence, "workspace-verdicts.tsv"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	earlierImage := os.Getenv("FIRST_MESSAGE_POD_EARLIER_INIT_IMAGE")
	arms := strings.Fields(os.Getenv("FIRST_MESSAGE_POD_WORKSPACE_FAULTS"))
	runArm := func(name, fault string, offset int) {
		t.Run(name, func(t *testing.T) { runFirstMessageInIssuePod(t, fault, offset) })
		if _, err := os.Stat(filepath.Join(evidence, name+"-cleanup.txt")); err != nil {
			t.Fatalf("the %s arm did not verify that its project Sandboxes and Pods were removed: %v", name, err)
		}
	}
	for index, arm := range arms {
		if arm == "fallback" && earlierImage == "" {
			continue
		}
		runArm(arm, arm, index)
	}
	if earlierImage != "" {
		runArm("earlier-init", "earlier-init", len(arms))
	}
	runArm("workspace", "", len(arms)+1)
}

func runFirstMessageInIssuePod(t *testing.T, fault string, issueOffset int) {
	t.Helper()
	host, image, kubeconfig, kubecontext := os.Getenv("LEGION_E2E_STREAM_HOST"), os.Getenv("LEGION_E2E_IMAGE"), os.Getenv("LEGION_E2E_KUBECONFIG"), os.Getenv("LEGION_E2E_KUBE_CONTEXT")
	if fault == "earlier-init" || fault == "fallback" {
		image = os.Getenv("FIRST_MESSAGE_POD_EARLIER_INIT_IMAGE")
		if image == "" || image == os.Getenv("LEGION_E2E_IMAGE") {
			t.Fatalf("%s requires a distinct pinned worker with the workspace control initializer", fault)
		}
		t.Logf("%s worker image %s", fault, image)
	}
	for name, value := range map[string]string{"LEGION_E2E_STREAM_HOST": host, "LEGION_E2E_IMAGE": image, "LEGION_E2E_KUBECONFIG": kubeconfig, "LEGION_E2E_KUBE_CONTEXT": kubecontext} {
		if value == "" {
			t.Fatalf("%s is required by scripts/e2e/first-message-pod-kind.sh", name)
		}
	}
	broker := kindBrokerFromEnv(t)
	brokerExchange := os.Getenv("LEGION_E2E_BROKER_EXCHANGE_TOKEN_FILE")
	brokerDispatch := os.Getenv("LEGION_E2E_BROKER_DISPATCH_TOKEN_FILE")
	var identity []string
	if os.Getenv("FIRST_MESSAGE_POD_OWN_TASK_POD") == "1" {
		if brokerExchange == "" || brokerDispatch == "" {
			t.Fatal("task D requires one disposable identity broker for its worker and scratch Dispatch")
		}
		identity = issueCreateDaemonIdentity(nil, broker.URL, brokerExchange)
	}
	r := startFirstMessageRig(t, "scripts/e2e/first-message-pod-kind.sh", "First-message pod proof", func(opts *rigOptions) {
		opts.dispatchGitHub = serveFirstMessageDispatchGitHub(t, firstMessagePodRepository)
		opts.dispatchEnv = []string{"DISPATCH_CREATE_HELD_PLAN_FIELDS=on"}
		if len(identity) != 0 {
			opts.project = "KIND"
			opts.dispatchEnv = append(opts.dispatchEnv,
				"DISPATCH_AGENT_SECRETS_URL="+broker.URL,
				"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE="+brokerDispatch)
		}
	})
	if len(identity) != 0 {
		if _, err := personGet(scratchDispatchClient, r.scratch.base, "kind-proof-operator@example.com", "/api/v1/whoami"); err != nil {
			t.Fatalf("register the Kind test operator in scratch Dispatch: %v", err)
		}
		for range issueOffset {
			firstMessageIssue(t, r, "Reserve issue number for earlier workspace arm", false)
		}
	}
	dispatchCall(t, r.scratch.base, http.MethodPatch, "/api/v2/projects/"+r.cfg.Project, map[string]any{"default_repository": burstableLiveRepository.String()}, nil)
	issue := firstMessageIssue(t, r, "First-message pod proof", false)
	dispatchCall(t, r.scratch.base, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"status": "in_progress", "labels": []string{"legion"}}, nil)

	configPath := writeBurstableLiveConfig(t, t.TempDir(), r.cfg.Project, host, image, kubeconfig, kubecontext, firstMessagePodBroker(t, broker))
	podConfig, err := config.LoadForValidation(configPath, nil)
	if err != nil {
		t.Fatalf("load kind configuration: %v", err)
	}
	r.cfg.Runtime = podConfig.Runtime
	r.cfg.DaemonURL = podURLForward(t, host, r.cfg.DaemonURL)
	r.cfg.EnvoyURL = podURLForward(t, host, r.front.url)
	taskClient := firstMessageTaskClient(t, r, podURLForward(t, host, r.scratch.base), identity...)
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
	ctx := testwait.Context(t, testwait.Span(90*time.Minute))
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
	proof := newPodWorkspaceProof(t, r, client, host, issue, kubeconfig, kubecontext, fault)
	if proof == nil {
		configureFirstMessagePodModel(t, r, client, host, r.standin.url)
	}
	leakAPI := serveLiveLeakCheck(t)

	seedFirstMessageTasks(t, r, taskClient, issue, firstMessagePodRepository, false, proof.tasks()...)
	implementer, tester, reviewer := r.token(issue, claim.RoleImplementer), r.token(issue, claim.RoleTester), r.token(issue, claim.RoleReviewer)
	if proof != nil {
		defer proof.captureFailedScheduling()
	}
	for _, token := range []claim.Token{tester, reviewer} {
		if _, found := firstMessageRecordedClaim(t, r, token); found {
			t.Fatalf("claim %s exists before boot", token)
		}
	}

	serveFirstMessageGitHub(t, r, issue, firstMessagePodRepository)
	o := r.overrides()
	tokens := &firstMessagePodTokens{workflowTokenRecorder: &workflowTokenRecorder{}}
	o.workflowTokens = tokens
	o.runtime = func(ctx context.Context, listener *stream.Listener, address string, _ appauth.Source, _ appauth.RoleApps,
		_ func(context.Context, string) (ghrepo.Repository, string, error), st *store.Store, _ func() []ghrepo.Repository,
		held func() bool) (runtime.Runtime, error) {
		external := "tcp://" + podTCPForward(t, host, strings.TrimPrefix(address, "tcp://"))
		rt, _, err := burstableLiveRuntime(ctx, r.cfg, rc, listener, leakAPI, slog.New(r.daemon), burstableLiveRepository,
			func(opts *sandbox.Options) {
				opts.Agent = nil
				opts.Store = st
				opts.ProjectReleaseHolds = held
				opts.StreamURL = external
			})
		if err == nil {
			r.built.mu.Lock()
			r.built.conns, r.built.address = listener, address
			r.built.mu.Unlock()
			if proof != nil {
				return &podWorkspaceRuntime{Runtime: rt, proof: proof}, nil
			}
		}
		return rt, err
	}
	r.d = startDaemonLoggingFor(t, t, r.cfg, o, slog.New(r.daemon))
	r.awaitReady(implementer)
	_, implementerLaunch := firstMessageTaskAttempt(t, r, taskClient, issue, claim.RoleImplementer)
	impl := firstMessagePodClaim(t, r, implementer)
	if impl.Session != implementerLaunch.Session {
		t.Fatalf("claim %s runs session %s, want session %s of the launch Dispatch confirmed for the implementer task",
			implementer, impl.Session, implementerLaunch.Session)
	}
	pod := impl.Locator.Sandbox
	if pod == nil || pod.Container != runtime.IssuePodContainer {
		t.Fatalf("implementer locator is not an issue pod: %+v", impl.Locator)
	}
	actualPod, err := client.CoreV1().Pods(pod.Namespace).Get(ctx, pod.Name, metav1.GetOptions{})
	if err != nil || string(actualPod.UID) != pod.PodUID {
		t.Fatalf("read issue pod %s/%s: pod=%v error=%v", pod.Namespace, pod.Name, actualPod, err)
	}
	if proof != nil {
		proof.usePod(pod, actualPod)
		if fault == "" {
			proof.run(taskClient, impl)
		} else {
			proof.runFault(taskClient, impl)
		}
		return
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
		inputs := sessionsReadTranscript(body).inputs
		return len(inputs) > 0 && strings.Contains(inputs[0], " as implementer.")
	})
	firstMessagePodSessionCount(t, r, 1)

	text, comment := "FIRST-POD-ENVOY-"+issue, "FIRST-POD-DISPATCH-"+issue
	testWake := firstMessageLastWake(r, tester, true)
	reviewWake := firstMessageLastWake(r, reviewer, true)
	for range 2 {
		if err := rigPublishKept(ctx, r.front.url, r.listenerToken, "notifications.role."+string(tester), text, nil, "first-pod-"+issue, rigLaunchSession); err != nil {
			t.Fatal(err)
		}
	}
	postFirstMessageComment(t, r.scratch.base, issue, reviewer, comment)
	firstMessageAwaitWakeAck(t, r, tester, true, testWake)
	firstMessageAwaitWakeAck(t, r, reviewer, true, reviewWake)
	roles = firstMessagePodRoles(t, kubeconfig, kubecontext, pod.Namespace, pod.Name)
	if roles["implementer"] != 1 || roles["tester"] != 0 || roles["reviewer"] != 0 {
		t.Fatalf("the kept messages started a worker before Dispatch made its task ready: %v", roles)
	}
	firstMessagePodSessionCount(t, r, 1)

	firstMessageMakeChecksReady(t, r, taskClient, issue, firstMessagePodRepository.head)
	_, testLaunch := firstMessageTaskAttempt(t, r, taskClient, issue, claim.RoleTester)
	_, reviewLaunch := firstMessageTaskAttempt(t, r, taskClient, issue, claim.RoleReviewer)
	firstMessagePodInput(t, r, sessions, tester, testLaunch.Session, text, pod)
	firstMessagePodInput(t, r, sessions, reviewer, reviewLaunch.Session, comment, pod)
	firstMessagePodOneProcess(t, r, kubeconfig, kubecontext, tester, pod)
	firstMessagePodOneProcess(t, r, kubeconfig, kubecontext, reviewer, pod)
	repository := ghrepo.MustParse(strings.ToLower(firstMessagePodRepository.name))
	worktree, err := rolestart.WorkspaceDir(repository, issue)
	if err != nil {
		t.Fatalf("find the issue's worktree: %v", err)
	}
	firstMessagePodKeptOnce(t, r, sessions, tester, testLaunch.Session, text, worktree)
	firstMessagePodKeptOnce(t, r, sessions, reviewer, reviewLaunch.Session, comment, worktree)
	if r.claim(tester).Session != testLaunch.Session || r.claim(reviewer).Session != reviewLaunch.Session {
		t.Fatal("the issue pod did not deliver the messages to the sessions Dispatch authorized")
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

func firstMessagePodInput(t *testing.T, r *rig, sessions *ompsessions.Conn, token claim.Token, session, text string, pod *runtime.SandboxLocator) {
	t.Helper()
	r.await("the kept message in the pod session for "+string(token), 10*time.Minute, func() bool {
		c, found := firstMessageRecordedClaim(t, r, token)
		if !found || c.SessionFile == "" || c.Locator == nil || c.Locator.Sandbox == nil {
			return false
		}
		if c.Session != session {
			t.Fatalf("claim %s runs session %s, want session %s of the launch Dispatch confirmed", token, c.Session, session)
		}
		if c.Locator.Sandbox.PodUID != pod.PodUID {
			t.Fatalf("%s runs in pod %s, want issue pod %s", token, c.Locator.Sandbox.PodUID, pod.PodUID)
		}
		kept, ok := firstMessagePodKept(t, sessions, c, text)
		return ok && kept > 0
	})
}

func firstMessagePodKeptOnce(t *testing.T, r *rig, sessions *ompsessions.Conn, token claim.Token, session, text, worktree string) {
	t.Helper()
	c, found := firstMessageRecordedClaim(t, r, token)
	if !found || c.Session != session || c.SessionFile == "" {
		t.Fatalf("after its start settled, claim %s runs session %q with session file %q (found %t), want session %s of the launch Dispatch confirmed",
			token, c.Session, c.SessionFile, found, session)
	}
	kept, ok := firstMessagePodKept(t, sessions, c, text)
	if !ok || kept != 1 {
		t.Fatalf("after its start settled, the pod session %s of %s holds %q %d times (stored: %t), want once", session, token, text, kept, ok)
	}
	header, found, err := ompsessions.DescribeHead(testwait.Context(t), sessions, c.SessionFile)
	if err != nil || !found || header.Cwd != worktree {
		t.Fatalf("the pod session %s of %s ran in %q (stored: %t, error: %v), want issue worktree %q",
			session, token, header.Cwd, found, err, worktree)
	}
	t.Logf("session %s of %s read its first message once in issue worktree %s", session, token, header.Cwd)
}

func firstMessagePodKept(t *testing.T, sessions *ompsessions.Conn, c supervise.Claim, text string) (int, bool) {
	t.Helper()
	content, ok, err := ompsessions.Read(testwait.Context(t), sessions, c.SessionFile)
	if err != nil {
		t.Fatalf("read pod session %s: %v", c.SessionFile, err)
	}
	kept := 0
	for _, input := range sessionsReadTranscript(content).inputs {
		kept += strings.Count(input, text)
	}
	return kept, ok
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
	if c.GivenEntry != 0 || c.ServedEntry != 0 {
		t.Fatalf("%s was given a plan entry: given=%d served=%d", token, c.GivenEntry, c.ServedEntry)
	}
}

func firstMessagePodRoles(t *testing.T, kubeconfig, kubecontext, namespace, pod string) map[string]int {
	t.Helper()
	out, err := exec.CommandContext(testwait.Context(t), "kubectl", "--kubeconfig", kubeconfig, "--context", kubecontext, "-n", namespace,
		"exec", pod, "-c", runtime.IssuePodContainer, "--", "ps", "-eo", "pid=,args=").CombinedOutput()
	if err != nil {
		t.Fatalf("list issue-pod processes: %v\n%s", err, out)
	}
	return podRoleCounts(string(out))
}

func podRoleCounts(listing string) map[string]int {
	roles := map[string]int{}
	seen := map[string]bool{}
	for _, line := range strings.Split(listing, "\n") {
		words := strings.Fields(line)
		if len(words) < 4 || words[2] != "launcher" || words[3] != "role-init" || seen[words[0]] {
			continue
		}
		seen[words[0]] = true
		for i := 4; i+1 < len(words); i++ {
			if words[i] == "--role" {
				roles[words[i+1]]++
				break
			}
		}
	}
	return roles
}

type kindPodModelFile struct {
	name, mountPath, contents string
}

func configureFirstMessagePodModel(t *testing.T, r *rig, client *kubernetes.Clientset, host, model string) {
	t.Helper()
	configureKindPodModel(t, r, client, podURLForward(t, host, model), "first-message")
}

func configureKindPodModel(t *testing.T, r *rig, client *kubernetes.Clientset, external, prefix string, files ...kindPodModelFile) {
	t.Helper()
	agent := filepath.Join(r.home, ".omp", "profiles", r.profile, "agent")
	models, err := os.ReadFile(filepath.Join(agent, "models.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(models), r.standin.url) != 1 {
		t.Fatalf("stand-in endpoint not found once in %s", models)
	}
	models = []byte(strings.Replace(string(models), r.standin.url, external, 1))
	volume := prefix + "-model"
	name, ns := volume+"-"+r.project, r.cfg.Runtime.Kubernetes.Namespace
	overlay := "/etc/legion-" + prefix + "/overlay.yml"
	cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns}, Data: map[string]string{"models.yml": string(models), "overlay.yml": "modelRoles:\n  default: " + r.model + "\n"}}
	for _, file := range files {
		cm.Data[file.name] = file.contents
	}
	if _, err := client.CoreV1().ConfigMaps(ns).Create(testwait.Context(t), cm, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.CoreV1().ConfigMaps(ns).Delete(context.Background(), name, metav1.DeleteOptions{}) })
	pod := &r.cfg.Runtime.Kubernetes.Pod
	pod.Env["PI_CONFIG_FILES"] = overlay
	pod.Volumes = append(pod.Volumes, corev1.Volume{Name: volume, VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: name}}}})
	pod.VolumeMounts = append(pod.VolumeMounts, corev1.VolumeMount{Name: volume, MountPath: "/home/legion/.omp/profiles/legion/agent/models.yml", SubPath: "models.yml", ReadOnly: true},
		corev1.VolumeMount{Name: volume, MountPath: overlay, SubPath: "overlay.yml", ReadOnly: true})
	for _, file := range files {
		pod.VolumeMounts = append(pod.VolumeMounts, corev1.VolumeMount{Name: volume, MountPath: file.mountPath, SubPath: file.name, ReadOnly: true})
	}
}

func firstMessagePodBroker(t *testing.T, b kindBroker) string {
	t.Helper()
	body, err := yaml.Marshal(map[string]any{"agent_secrets": b.agentSecrets(), "pod": b.trustedBy(map[string]any{})})
	if err != nil {
		t.Fatal(err)
	}
	var block strings.Builder
	for _, line := range strings.SplitAfter(string(body), "\n") {
		if line != "" {
			block.WriteString("    " + line)
		}
	}
	return block.String()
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
