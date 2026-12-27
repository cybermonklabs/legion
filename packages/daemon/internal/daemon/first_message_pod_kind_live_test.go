//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	"github.com/nats-io/nats.go/jetstream"
	"gopkg.in/yaml.v3"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

//nolint:paralleltest // it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
func TestFirstMessageInIssuePod(t *testing.T) {
	host, image, kubeconfig, kubecontext := os.Getenv("LEGION_E2E_STREAM_HOST"), os.Getenv("LEGION_E2E_IMAGE"), os.Getenv("LEGION_E2E_KUBECONFIG"), os.Getenv("LEGION_E2E_KUBE_CONTEXT")
	for name, value := range map[string]string{"LEGION_E2E_STREAM_HOST": host, "LEGION_E2E_IMAGE": image, "LEGION_E2E_KUBECONFIG": kubeconfig, "LEGION_E2E_KUBE_CONTEXT": kubecontext} {
		if value == "" {
			t.Fatalf("%s is required by scripts/e2e/first-message-pod-kind.sh", name)
		}
	}
	r := startFirstMessageRig(t, "scripts/e2e/first-message-pod-kind.sh", "First-message pod proof", nil)
	dispatchCall(t, r.scratch.base, http.MethodPut, "/api/v1/projects/"+r.cfg.Project+"/default-repository", map[string]any{"repo": burstableLiveRepository.String()}, nil)
	issue := firstMessageIssue(t, r, "First-message pod proof", false)
	dispatchCall(t, r.scratch.base, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"status": "in_progress", "labels": []string{"legion"}}, nil)

	configPath := writeBurstableLiveConfig(t, t.TempDir(), r.cfg.Project, host, image, kubeconfig, kubecontext, firstMessagePodBroker(t, kindBrokerFromEnv(t)))
	podConfig, err := config.LoadForValidation(configPath, nil)
	if err != nil {
		t.Fatalf("load kind configuration: %v", err)
	}
	r.cfg.Runtime = podConfig.Runtime
	r.cfg.DaemonURL = podURLForward(t, host, r.cfg.DaemonURL)
	r.cfg.EnvoyURL = podURLForward(t, host, r.front.url)
	r.cfg.DispatchURL, r.cfg.DispatchTokenBroker, r.cfg.DispatchTokenFile = podURLForward(t, host, r.scratch.base), true, ""
	r.scratch.acceptProofsAt(r.cfg.DispatchURL)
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
	configureFirstMessagePodModel(t, r, client, host, r.standin.url)
	leakAPI := serveLiveLeakCheck(t)

	seedFirstMessagePod(t, r, issue)
	implementer, tester, reviewer := r.token(issue, claim.RoleImplementer), r.token(issue, claim.RoleTester), r.token(issue, claim.RoleReviewer)
	assertFirstMessageClaimVisible(t, r, implementer)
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
	var phaseInputs []string
	phaseTaskSeen := false
	t.Cleanup(func() {
		if !phaseTaskSeen {
			t.Logf("implementer transcript: %s", firstMessagePodInputSummary(phaseInputs, "Implement the issue."))
		}
	})
	r.await("the implementer's phase task in its PostgreSQL transcript", 3*time.Minute, func() bool {
		body, ok, err := ompsessions.Read(testwait.Context(t), sessions, impl.SessionFile)
		if err != nil {
			t.Fatalf("read implementer session %q: %v", impl.SessionFile, err)
		}
		if !ok {
			return false
		}
		inputs := sessionsReadTranscript(body).inputs
		phaseInputs = inputs
		phaseTaskSeen = len(inputs) > 0 && strings.Contains(inputs[0], "Implement the issue.")
		return len(inputs) > 0 && strings.Contains(inputs[0], "Implement the issue.")
	})
	firstMessagePodSessionCount(t, r, 1)

	text := "FIRST-POD-ENVOY-" + issue
	r.front.blockRole(tester)
	var wake uint64
	for range 2 {
		if err := rigPublishKept(ctx, r.front.url, r.listenerToken, "notifications.role."+string(tester), text, nil, "first-pod-"+issue, rigLaunchSession); err != nil {
			t.Fatal(err)
		}
		wake = firstMessageAwaitWakeAck(t, r, tester, true, wake)
	}
	r.front.unblockRole(tester)
	firstMessagePodInput(t, r, sessions, tester, text, pod)
	firstMessagePodOneProcess(t, r, kubeconfig, kubecontext, tester, pod)
	firstMessagePodDeliverySettled(t, r, sessions, tester, text)
	firstMessagePodSessionCount(t, r, 2)

	recordFirstMessagePullRequest(t, r, issue, firstMessagePodRepository)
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
		if _, err := seedIssueAt(ctx, tx, r.records, record.Issue{Key: issue, Repo: burstableLiveRepository.String(), DefaultBranch: "master", GitHubRepo: burstableLiveRepository.String(),
			Tree: issue, Project: r.cfg.Project, Title: "First-message pod proof", Phase: phase.Implementing, Generation: 1,
			Status: "in_progress", DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: 1, HandedOver: true}, phase.Implementing); err != nil {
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
	seedFirstMessagePlan(t, r, issue, token)
	var delivery supervise.Delivery
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		run, found, err := r.records.RunOfClaim(ctx, tx, issue, 1, token)
		if err != nil {
			return err
		}
		at, phased := run.Phase()
		if !found || run.Mark != record.RunOpen || run.Ref.Generation() != 1 || run.Role != claim.RoleImplementer || !phased || at != phase.Implementing {
			return fmt.Errorf("no current implementing run of %s for %s", issue, token)
		}
		launches, err := r.records.AgentLaunchNow(ctx, tx, token)
		if err != nil {
			return err
		}
		if err := r.records.KeepStartTotals(ctx, tx, run.Ref, launches.StartTotals(nil)); err != nil {
			return err
		}
		delivery = supervise.Delivery{ID: "pod-proof-" + randomSuffix(t), Task: "Implement the issue.", Generation: run.Ref.Generation(),
			PlanTask: run.Ref.Task().String(), Entry: run.Entry.Entry, Role: run.Role, Phase: at, QueuedAt: time.Now()}
		return nil
	}); err != nil {
		t.Fatalf("bind the initial pod task to its run: %v", err)
	}
	if err := r.st.PutDelivery(ctx, token, delivery); err != nil {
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
	var observed []string
	matched := false
	t.Cleanup(func() {
		if !matched {
			t.Logf("%s transcript: %s", token, firstMessagePodInputSummary(observed, text))
		}
	})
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
		inputs := sessionsReadTranscript(content).inputs
		observed = inputs
		if len(inputs) == 0 {
			return false
		}
		first := inputs[0]
		if !strings.Contains(first, text) {
			t.Fatalf("first work input of %s does not contain %q: %s", token, text, firstMessagePodInputSummary(inputs, text))
		}
		matched = true
		return true
	})
}

func firstMessagePodInputSummary(inputs []string, marker string) string {
	if len(inputs) == 0 {
		return "no parsed work inputs"
	}
	var controlled []string
	for _, text := range []string{marker, "Prove the first message."} {
		if strings.Contains(inputs[0], text) {
			controlled = append(controlled, text)
		}
	}
	return fmt.Sprintf("%d parsed work inputs; input0 bytes=%d; input0 fixture text=%q", len(inputs), len(inputs[0]), controlled)
}

func firstMessagePodDeliverySettled(t *testing.T, r *rig, sessions *ompsessions.Conn, token claim.Token, text string) {
	t.Helper()
	ctx := testwait.Context(t)
	c := firstMessagePodClaim(t, r, token)
	stream, err := r.nats.js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatal(err)
	}
	const kept = "notifications.envoy.kept."
	last, err := stream.GetLastMsgForSubject(ctx, kept+"role."+string(token))
	if err != nil {
		t.Fatalf("read %s's retained message lane: %v", token, err)
	}
	r.await("the listener to finish the pod role's retained message lane", 3*time.Minute, func() bool {
		cursor, err := stream.GetLastMsgForSubject(ctx, kept+"cursor."+string(token))
		if errors.Is(err, jetstream.ErrMsgNotFound) {
			return false
		}
		if err != nil {
			t.Fatal(err)
		}
		var position struct {
			Kept               uint64 `json:"kept"`
			Claiming           uint64 `json:"claiming"`
			ForwardUnconfirmed uint64 `json:"forward_unconfirmed"`
		}
		if err := json.Unmarshal(cursor.Data, &position); err != nil {
			t.Fatalf("decode %s's retained message cursor: %v", token, err)
		}
		return position.Kept >= last.Sequence && position.Claiming == 0 && position.ForwardUnconfirmed == 0
	})
	fence := "FIRST-POD-SETTLED-" + c.Issue
	if err := notify.New(r.front.url, r.listenerToken).Send(ctx, notify.Message{
		Target: c.Session, SourceSession: rigLaunchSession, Text: fence, IdempotencyKey: "first-pod-settled-" + c.Issue, LiveOnly: true,
	}); err != nil {
		t.Fatalf("send the pod session's delivery fence: %v", err)
	}
	last, err = stream.GetLastMsgForSubject(ctx, "notifications.agent."+c.Session)
	if err != nil {
		t.Fatalf("read the pod session's delivery fence: %v", err)
	}
	consumer, err := stream.Consumer(ctx, consumernames.SessionFixedPrefix+c.Session)
	if err != nil {
		t.Fatalf("read the pod session's consumer: %v", err)
	}
	r.await("the pod session to write and acknowledge all inputs through the delivery fence", 3*time.Minute, func() bool {
		info, err := consumer.Info(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if info.AckFloor.Stream < last.Sequence || info.NumPending != 0 || info.NumAckPending != 0 {
			return false
		}
		body, ok, err := ompsessions.Read(ctx, sessions, c.SessionFile)
		if err != nil {
			t.Fatalf("read the settled pod session: %v", err)
		}
		if !ok {
			return false
		}
		inputs := sessionsReadTranscript(body).inputs
		count, fenced := 0, false
		for _, input := range inputs {
			if strings.Contains(input, text) {
				count++
			}
			fenced = fenced || strings.Contains(input, fence)
		}
		if !fenced {
			return false
		}
		if count != 1 {
			t.Fatalf("settled pod session of %s has %d marker-bearing work inputs, want exactly one", token, count)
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
