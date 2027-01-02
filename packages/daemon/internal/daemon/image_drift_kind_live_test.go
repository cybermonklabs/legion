//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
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

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/rolestart"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

//nolint:paralleltest // fixtureenv.Live and each arm set process environment for the installed test binaries.
func TestImageDriftKind(t *testing.T) {
	fixtureenv.Live(t)
	driverLog := os.Getenv(liveDaemonLogEnv)
	if driverLog == "" {
		t.Fatal("the kind runner must supply an evidence directory")
	}
	for _, state := range []struct {
		name      string
		published bool
		dirty     bool
		budget    bool
	}{
		{name: "published", published: true, budget: true},
		{name: "dirty", published: true, dirty: true},
		{name: "unpushed"},
	} {
		t.Run(state.name, func(t *testing.T) {
			r, wire, kube := startImageDriftCase(t, driverLog, state.published)
			defer r.writeReport()
			traceStart := time.Now()
			r.step("ordinary-drift-keeps-original-pod-and-active-turn", func(s *upgradeStep) {
				r.heldRequest = r.model.holding()
				if r.heldRequest == 0 {
					s.fail("the original turn ended before the worker image changed")
				}
				r.d.stop()
				bootImageDrift(s, r.images[1], wire, kube)
				r.sameProcess(s)
				r.noRound(s)
				if state.budget {
					r.resume(s)
					r.stands(s)
				}
			})
			r.step("observe-real-workspace-before-replacement", func(s *upgradeStep) { imageDriftWorktree(s, state.dirty) })
			r.step("the-absent-role-slot-makes-the-image-update-due", r.makeDue)
			if !state.budget {
				r.step("due-update-keeps-original-pod-while-the-turn-runs", func(s *upgradeStep) {
					observeImageDriftHold(s, kube, "working", "", traceStart)
				})
				if state.dirty {
					r.step("original-plugin-starts-a-real-background-writer", startImageDriftWriter)
					r.step("due-update-records-the-writer-hold-after-the-turn-ends", func(s *upgradeStep) {
						observeImageDriftHold(s, kube, "background", "working", traceStart)
					})
					r.step("writer-ends-without-replacing-the-unfinished-worker", func(s *upgradeStep) {
						clearing := time.Now()
						marker := imageDriftWriterMarker(s)
						imageDriftExec(s, "signal the plugin writer to finish", `touch `+marker+`-stop`, false)
						imageDriftExec(s, "the writer's completion marker", `test "$(cat `+marker+`)" = done`, true)
						observeImageDriftHold(s, kube, "unfinishedTask", "background", clearing)
					})
				} else {
					r.step("the-original-turn-ends", r.resume)
				}
			}
			betweenTurns := time.Now()
			r.step("due-update-keeps-original-pod-between-turns-with-an-unfinished-task", func(s *upgradeStep) {
				observeImageDriftHold(s, kube, "unfinishedTask", "working", betweenTurns)
			})
			if state.dirty {
				r.step("start-a-process-without-declaring-a-worker-job", startImageDriftUndeclaredJob)
			}
			if state.budget || state.dirty {
				r.step("arm-pod-disruption-budget", holdImageDriftBudget)
			}
			r.step("original-process-exits", r.exitOriginal)
			if state.budget || state.dirty {
				r.step("budget-refuses-and-daemon-retries-the-original-uid", func(s *upgradeStep) {
					liftImageDriftBudget(s, kube, state.dirty)
				})
			}
			r.step("kubernetes-evicts-original-before-replacement", r.awaitEviction)
			r.step("eviction-request-names-only-the-original-uid", kube.assertEviction)
			r.step("successor-takes-its-first-turn", r.successor)
			r.step("no-direct-or-helper-workspace-reads", func(s *upgradeStep) { imageDriftNoReads(s, wire, kube, traceStart) })
		})
	}
	t.Run("issue-completion", func(t *testing.T) {
		r, wire, kube := startImageDriftCase(t, driverLog, true)
		defer r.writeReport()
		r.step("dirty-worktree", func(s *upgradeStep) { imageDriftWorktree(s, true) })
		traceStart := time.Now()
		r.step("completed-issue-deletes-dirty-pod", completeImageDriftIssue)
		r.step("completion-no-direct-or-helper-workspace-reads", func(s *upgradeStep) { imageDriftNoReads(s, wire, kube, traceStart) })
	})
	t.Run("project-release", func(t *testing.T) {
		r, wire, kube := startImageDriftCase(t, driverLog, true)
		defer r.writeReport()
		r.step("dirty-worktree", func(s *upgradeStep) { imageDriftWorktree(s, true) })
		traceStart := time.Now()
		r.step("project-release-holds-unfinished-task-then-deletes-dirty-pod", releaseImageDriftProject)
		r.step("release-no-direct-or-helper-workspace-reads", func(s *upgradeStep) { imageDriftNoReads(s, wire, kube, traceStart) })
	})
}

func startImageDriftCase(t *testing.T, driverLog string, published bool) (*upgradeRun, *releaseWire, *imageDriftKubernetes) {
	t.Helper()
	dir := filepath.Join(filepath.Dir(driverLog), filepath.Base(t.Name()))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv(liveDaemonLogEnv, filepath.Join(dir, "daemon.log"))
	mode := "0"
	if published {
		mode = "1"
	}
	t.Setenv(upgradePublishedEnv, mode)
	r := newUpgradeRun(t)
	wire := &releaseWire{t: t}
	kube := observeImageDriftKubernetes(t, r)
	t.Cleanup(func() { cleanImageDriftSandbox(t, r) })
	r.step("start-original-worker", func(s *upgradeStep) { bootImageDrift(s, r.images[0], wire, kube) })
	r.step("original-worker-produces-work", r.startTask)
	return r, wire, kube
}

func imageDriftNoReads(s *upgradeStep, wire *releaseWire, kube *imageDriftKubernetes, since time.Time) {
	if wire.seen() == 0 {
		s.fail("the worker stream observer saw no daemon frames")
	}
	if reads := wire.readsSince(since); len(reads) != 0 {
		s.fail("the lifecycle action read its workspace: %+v", reads)
	}
	var calls int
	for _, call := range kube.operations() {
		if !call.At.Before(since) {
			calls++
			if strings.HasSuffix(call.Path, "/exec") {
				s.fail("the daemon opened a Kubernetes exec during the lifecycle action: %+v", call)
			}
		}
	}
	if calls == 0 {
		s.fail("the Kubernetes observer saw no daemon request during the lifecycle action")
	}
	s.note("the observers saw %d worker frames across the case and %d Kubernetes calls during the lifecycle action, with no read-unpushed frame, workspace-work frame or daemon pod exec", wire.seen(), calls)
}

func observeImageDriftHold(s *upgradeStep, kube *imageDriftKubernetes, present, absent string, since time.Time) {
	r := s.r
	line := s.await(2*time.Minute, "a held round that records "+present, func() (bool, string) {
		for _, line := range loggedMessages(r.t, r.d.logs.String(), backgroundWaitLine) {
			stamp, _ := line["time"].(string)
			at, err := time.Parse(time.RFC3339Nano, stamp)
			if err == nil && !at.Before(since) && line["pod"] == r.pod1.UID &&
				line[present] != nil && (absent == "" || line[absent] == nil) &&
				(present != "background" || strings.Contains(fmt.Sprint(line[present]), "async-job")) {
				return true, fmt.Sprint(line)
			}
		}
		return false, r.claimLine()
	})
	if calls := kube.evictions(); len(calls) != 0 {
		s.fail("the held round requested eviction before the hold ended: %+v", calls)
	}
	r.sameProcess(s)
	s.note("original pod %s is held with no eviction request: %s", r.pod1.UID, line)
}

func startImageDriftWriter(s *upgradeStep) {
	r := s.r
	marker := imageDriftWriterMarker(s)
	act := upgradeAction{kind: "writer", background: true, command: `set -eu
marker=` + marker + `
until test -f "$marker-stop"; do
	printf '%s\n' writing >"$marker"
	sleep 1
done
printf '%s\n' done >"$marker"`}
	if !r.model.let(r.heldRequest, &act) {
		s.fail("the original turn ended before the plugin could start its background writer")
	}
	r.awaitTurnEnd(s)
	imageDriftExec(s, "the writer's running marker", `test "$(cat `+marker+`)" = writing`, true)
	s.note("the worker plugin started a writer in the original pod %s and ended its turn", r.pod1.UID)
}

func imageDriftWriterMarker(s *upgradeStep) string {
	dir, err := rolestart.WorkspaceDir(upgradeRepository, s.r.issue)
	if err != nil {
		s.fail("derive the plugin writer's shared workspace: %v", err)
	}
	return strconv.Quote(filepath.Join(dir, ".image-drift-writer"))
}

func startImageDriftUndeclaredJob(s *upgradeStep) {
	imageDriftExec(s, "start an undeclared process in the original pod", `
nohup sleep 900 </dev/null >/dev/null 2>&1 &
printf '%s\n' "$!" >/tmp/image-drift-undeclared-pid`, false)
}

func imageDriftExec(s *upgradeStep, what, command string, retry bool) {
	r := s.r
	check := func() (bool, string) {
		ctx, cancel := context.WithTimeout(r.t.Context(), 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "kubectl", "--kubeconfig", r.kubeconfig, "--context", r.kubeContext, "-n", roleProfileNamespace,
			"exec", r.pod1.Name, "-c", runtime.IssuePodContainer, "--", "sh", "-ec", command)
		out, err := cmd.CombinedOutput()
		return err == nil, fmt.Sprintf("%v: %s", err, out)
	}
	if retry {
		s.await(time.Minute, what+" in the original pod", check)
	} else if ok, detail := check(); !ok {
		s.fail("%s in pod %s: %s", what, r.pod1.UID, detail)
	}
}

func completeImageDriftIssue(s *upgradeStep) {
	r := s.r
	r.board.show(r.issue, "done")
	actor := map[string]any{"kind": "session", "id": "session-proof-completion", "proven": true}
	now := time.Now().UTC()
	requestID := "00000000-0000-4000-8000-" + upgradeHex(r.t, 6)
	seq, event, id := r.board.storeNextOf(r.issue, func(seq int64) map[string]any {
		return map[string]any{
			"issue_key": r.issue, "project": r.project, "seq": seq, "type": "issue.closed", "actor": actor,
			"notify": true, "created_at": now.Format(time.RFC3339Nano),
			"payload": map[string]any{
				"key": r.issue, "status": "done", "changed": []string{"status"}, "last_seq": seq, "closed_at": now.Format(time.RFC3339Nano),
				"close": map[string]any{"disposition": "verified", "request_id": requestID, "actor": actor},
			},
		}
	})
	subject := "notifications.dispatch.issue." + r.issue + ".issue.closed"
	envelope, err := json.Marshal(map[string]any{
		"event_id": id, "source": "dispatch", "source_event_id": id, "topic": subject, "dedupe_key": id,
		"issued_at": now.UnixMilli(), "payload_summary": subject, "payload": string(event), "trace_id": id,
	})
	if err != nil {
		s.fail("encode issue close: %v", err)
	}
	ctx, cancel := context.WithTimeout(r.t.Context(), 10*time.Second)
	defer cancel()
	if _, err := workflowJetStream(r.t, r.natsURL).Publish(ctx, subject, envelope); err != nil {
		s.fail("publish issue close: %v", err)
	}
	s.await(3*time.Minute, "the daemon to record the issue completion", func() (bool, string) {
		issue, err := r.issueRecord()
		return err == nil && issue != nil && issue.Status == "done" && issue.LastDispatchSeq >= seq && issue.ClosedOnChecksAt != nil,
			fmt.Sprintf("issue %+v, error %v", issue, err)
	})
	awaitImageDriftDeletion(s)
}

func releaseImageDriftProject(s *upgradeStep) {
	r := s.r
	r.heldRequest = r.model.holding()
	if r.heldRequest == 0 {
		s.fail("the fixture has no active turn to finish before testing the release hold")
	}
	r.resume(s)
	cli, err := exec.LookPath("legion")
	if err != nil {
		s.fail("locate the installed Legion CLI: %v", err)
	}
	ran := legionRun(cli, "project", "release", "--operator-token-file", r.operatorTokenFile,
		"--port", strconv.Itoa(r.apiPort), "--bound", proofReleaseBound, "--wait", proofReleaseWait, "--json")
	var released api.ProjectReleaseResponse
	if ran.err != nil || json.Unmarshal([]byte(ran.stdout), &released) != nil || released.ID == 0 || released.DryRun ||
		ran.code != 0 && !strings.Contains(ran.stderr, "the release goes on") {
		s.fail("project release did not start: exit %d, %v, stdout %q, stderr %q", ran.code, ran.err, ran.stdout, ran.stderr)
	}
	s.await(2*time.Minute, "the release to record that the unfinished task holds its pod", func() (bool, string) {
		view := readImageDriftRelease(s, released.ID)
		line, found := outcomeOf(view, r.issue)
		return found && line.Outcome == api.ReleaseWaiting && view.FinishedAt == nil, fmt.Sprintf("%+v", line)
	})
	r.sameProcess(s)
	r.taskKept(s)
	s.note("release %d leaves original pod %s and its unfinished task between turns", released.ID, r.pod1.UID)
	ctx, cancel := context.WithTimeout(r.t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "kubectl", "--kubeconfig", r.kubeconfig, "--context", r.kubeContext, "-n", roleProfileNamespace,
		"exec", r.pod1.Name, "-c", runtime.IssuePodContainer, "--", "sh", "-ec",
		`test "$(ps -p "$1" -o lstart= | xargs)" = "$2"
kill -TERM "$1"`, "release-worker", strconv.Itoa(r.process1.PID), r.process1.Started)
	if output, err := cmd.CombinedOutput(); err != nil {
		s.fail("end the recorded process in pod %s: %v: %s", r.pod1.UID, err, output)
	}
	awaitImageDriftDeletion(s)
	recorded := s.await(2*time.Minute, "the release to record deletion of its original sandbox", func() (bool, string) {
		view := readImageDriftRelease(s, released.ID)
		line, found := outcomeOf(view, r.issue)
		if found && (len(line.Asked) != 0 || line.Commits != nil || line.WorkingCopyChanged != nil || line.Refusal != "") {
			s.fail("release inspected the dirty workspace or asked to discard it: %+v", line)
		}
		return found && line.Name == r.pod1.Name && line.Outcome == api.ReleaseDeleted, fmt.Sprintf("%+v", line)
	})
	s.note("release %d recorded the original dirty sandbox as deleted: %s", released.ID, recorded)
}

func readImageDriftRelease(s *upgradeStep, id int64) api.ProjectReleaseResponse {
	status, body := s.r.d.request(http.MethodGet, api.ProjectReleaseRoute, nil, true)
	var view api.ProjectReleaseResponse
	if status != http.StatusOK || json.Unmarshal(body, &view) != nil || view.ID != id {
		s.fail("read project release %d: HTTP %d, body %s", id, status, body)
	}
	return view
}

func awaitImageDriftDeletion(s *upgradeStep) {
	r := s.r
	s.await(3*time.Minute, "deletion of the original dirty pod", func() (bool, string) {
		pod, err := r.kube.CoreV1().Pods(roleProfileNamespace).Get(r.t.Context(), r.pod1.Name, metav1.GetOptions{})
		if err == nil && string(pod.UID) != r.pod1.UID {
			s.fail("pod %s was replaced with UID %s during cleanup of %s", pod.Name, pod.UID, r.pod1.UID)
		}
		return apierrors.IsNotFound(err), fmt.Sprintf("pod %s, UID %s: %v", r.pod1.Name, r.pod1.UID, err)
	})
	s.note("Kubernetes reports original pod %s with UID %s absent", r.pod1.Name, r.pod1.UID)
}

func cleanImageDriftSandbox(t *testing.T, r *upgradeRun) {
	t.Helper()
	if r.d != nil {
		r.d.stop()
	}
	for _, target := range []struct{ resources, selector string }{
		{"sandbox", "legion.dev/issue=" + r.issue},
		{"statefulsets,pods,pvc", "legion.dev/project=" + strings.ToLower(r.project) + ",legion.dev/cache=true"},
	} {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		cmd := exec.CommandContext(ctx, "kubectl", "--kubeconfig", r.kubeconfig, "--context", r.kubeContext, "-n", roleProfileNamespace,
			"delete", target.resources, "--selector="+target.selector, "--ignore-not-found", "--cascade=foreground", "--timeout=55s")
		output, err := cmd.CombinedOutput()
		cancel()
		if err != nil {
			t.Errorf("clean up %s of %s: %v: %s", target.resources, r.issue, err, output)
		}
	}
}

func bootImageDrift(s *upgradeStep, image string, wire *releaseWire, kube *imageDriftKubernetes) {
	r, t := s.r, s.r.t
	r.boots++
	dir := filepath.Join(r.evidence, "boot-"+strconv.Itoa(r.boots))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := writeUpgradeConfig(t, upgradeFile{
		Dir: dir, Project: r.project, StateDir: r.stateDir, DSN: r.dsn, Bind: r.bind, AdvertiseHost: r.host,
		Port: r.apiPort, WorkerStreamPort: r.streamPort, DaemonURL: "http://" + net.JoinHostPort(r.host, strconv.Itoa(r.apiPort)),
		EnvoyURL: r.listener, DispatchURL: r.front.url, NatsURLs: []string{r.natsURL},
		EnvoyTokenFile: r.envoyTokenFile, OperatorTokenFile: r.operatorTokenFile, Broker: r.broker,
		Instructions: r.instructions, Image: image, Kubeconfig: r.kubeconfig, Context: r.kubeContext,
		RouteConfigMap: upgradeRouteConfigMap, GitBaseURL: r.origin.base, GitCAFile: r.origin.caFile,
	})
	r.cfg = loadRoleProfileConfig(t, path)
	r.cfg.Linger = 0
	r.cfg.Runtime.Kubernetes.Kubeconfig = kube.config
	r.cfg.Runtime.Kubernetes.Context = "kind-proof"
	if r.boots == 1 {
		r.seed(s)
	}
	streamListen := upgradeSocketListen(r.streamSocket, r.streamPort)
	log := slog.New(slog.NewJSONHandler(evidenceFile(t, filepath.Join(dir, "daemon.log")), &slog.HandlerOptions{Level: slog.LevelDebug}))
	r.d = startDaemonLoggingFor(t, t, r.cfg, overrides{
		listen: upgradeSocketListen(r.apiSocket, r.apiPort),
		streamListen: func(network, address string) (net.Listener, error) {
			listener, err := streamListen(network, address)
			if err != nil {
				return nil, err
			}
			return &imageDriftListener{Listener: listener, wire: wire}, nil
		},
		workflowTokens: roleProfileTokens{&workflowTokenRecorder{}}, githubAPI: r.github, idleTick: upgradeTick, orphanSweep: upgradeTick,
	}, log)
	s.note("boot %d uses worker image %s", r.boots, image)
}

type imageDriftListener struct {
	net.Listener
	wire *releaseWire
}

func (l *imageDriftListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &imageDriftConn{Conn: conn, wire: l.wire}, nil
}

type imageDriftConn struct {
	net.Conn
	wire    *releaseWire
	mu      sync.Mutex
	pending []byte
}

func (c *imageDriftConn) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pending = append(c.pending, p...)
	for {
		header, remaining, complete := bytes.Cut(c.pending, []byte{'\n'})
		if !complete {
			break
		}
		c.wire.frame(header)
		c.pending = remaining
	}
	return c.Conn.Write(p)
}

func imageDriftWorktree(s *upgradeStep, dirty bool) {
	r := s.r
	dir, err := rolestart.WorkspaceDir(upgradeRepository, r.issue)
	if err != nil {
		s.fail("derive the installed worker's workspace: %v", err)
	}
	ctx, cancel := context.WithTimeout(r.t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "kubectl", "--kubeconfig", r.kubeconfig, "--context", r.kubeContext, "-n", roleProfileNamespace,
		"exec", r.pod1.Name, "-c", runtime.IssuePodContainer, "--", "sh", "-ec",
		`cd "$1"
test -f automatic-upgrade-work-0.txt
test -f automatic-upgrade-work-1.txt
if test "$2" = true; then
  printf '%s\n' 'work that has not been committed' > image-drift-dirty.txt
fi
jj diff --summary`, "inspect-fixture", dir, strconv.FormatBool(dirty))
	var diagnostics bytes.Buffer
	cmd.Stderr = &diagnostics
	out, err := cmd.Output()
	if err != nil {
		s.fail("read fixture state in original pod %s: %v: %s %s", r.pod1.UID, err, out, diagnostics.Bytes())
	}
	if dirty && !strings.Contains(string(out), "A image-drift-dirty.txt") || !dirty && len(bytes.TrimSpace(out)) != 0 {
		s.fail("original pod %s, dirty %t, has working copy status %q", r.pod1.UID, dirty, out)
	}
	r.workCustody(s)
	s.note("original pod %s, workspace dirty=%t, status %q", r.pod1.UID, dirty, bytes.TrimSpace(out))
}

func holdImageDriftBudget(s *upgradeStep) {
	r := s.r
	one := intstr.FromInt(1)
	budgets := r.kube.PolicyV1().PodDisruptionBudgets(roleProfileNamespace)
	budget, err := budgets.Create(r.t.Context(), &policyv1.PodDisruptionBudget{
		ObjectMeta: metav1.ObjectMeta{Name: strings.ToLower(r.issue)},
		Spec: policyv1.PodDisruptionBudgetSpec{MinAvailable: &one,
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"legion.dev/issue": r.issue}}},
	}, metav1.CreateOptions{})
	if err != nil {
		s.fail("create the disruption budget for pod %s: %v", r.pod1.UID, err)
	}
	r.t.Cleanup(func() { _ = budgets.Delete(context.Background(), budget.Name, metav1.DeleteOptions{}) })
	s.await(time.Minute, "the API server's DisruptionAllowed=0 for exactly the original worker", func() (bool, string) {
		b, err := budgets.Get(r.t.Context(), budget.Name, metav1.GetOptions{})
		return err == nil && b.Status.ExpectedPods == 1 && b.Status.DisruptionsAllowed == 0 && b.Generation == b.Status.ObservedGeneration,
			fmt.Sprintf("budget %+v, error %v", b, err)
	})
}

func liftImageDriftBudget(s *upgradeStep, kube *imageDriftKubernetes, undeclaredJob bool) {
	r := s.r
	s.await(3*time.Minute, "two refusals of the original UID under the disruption budget", func() (bool, string) {
		calls := kube.evictions()
		refused := 0
		for _, call := range calls {
			if call.Pod == r.pod1.Name && call.UID == r.pod1.UID && call.Status == http.StatusTooManyRequests {
				refused++
			}
		}
		return refused >= 2, fmt.Sprintf("API server eviction calls %+v", calls)
	})
	pods := r.livePods(s)
	if len(pods) != 1 || pods[0].UID != r.pod1.UID {
		s.fail("disruption budget did not keep the original pod %s: %+v", r.pod1.UID, pods)
	}
	if undeclaredJob {
		imageDriftExec(s, "observe the undeclared process after the worker exited and eviction was attempted", `
pid=$(cat /tmp/image-drift-undeclared-pid)
test "$(ps -p "$pid" -o args= | xargs)" = "sleep 900"`, false)
		s.note("the undeclared process in %s was still running when the disruption budget refused eviction of the original UID", r.pod1.UID)
	}
	if err := r.kube.PolicyV1().PodDisruptionBudgets(roleProfileNamespace).Delete(r.t.Context(), strings.ToLower(r.issue), metav1.DeleteOptions{}); err != nil {
		s.fail("remove the disruption budget from %s: %v", r.pod1.UID, err)
	}
	s.note("the API server refused the original pod %s repeatedly; the same UID stayed until the disruption budget was removed", r.pod1.UID)
}

type imageDriftKubernetesCall struct {
	At     time.Time
	Method string
	Path   string
	Pod    string
	UID    string
	Status int
}

type imageDriftKubernetes struct {
	config string
	mu     sync.Mutex
	calls  []imageDriftKubernetesCall
}

func observeImageDriftKubernetes(t *testing.T, r *upgradeRun) *imageDriftKubernetes {
	t.Helper()
	rc, err := kubeClient(config.Kubernetes{Kubeconfig: r.kubeconfig, Context: r.kubeContext})
	if err != nil {
		t.Fatal(err)
	}
	upstream, err := url.Parse(rc.Host)
	if err != nil {
		t.Fatal(err)
	}
	transport, err := rest.TransportFor(rc)
	if err != nil {
		t.Fatal(err)
	}
	kube := &imageDriftKubernetes{config: filepath.Join(r.work, "observed-kubeconfig")}
	proxy := httputil.NewSingleHostReverseProxy(upstream)
	proxy.Transport = imageDriftHTTPTransport{kube: kube, upstream: transport}
	server := httptest.NewServer(proxy)
	t.Cleanup(server.Close)
	const name = "kind-proof"
	config := clientcmdapi.Config{CurrentContext: name,
		Clusters: map[string]*clientcmdapi.Cluster{name: {Server: server.URL}},
		Contexts: map[string]*clientcmdapi.Context{name: {Cluster: name}},
	}
	if err := clientcmd.WriteToFile(config, kube.config); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		calls, err := json.MarshalIndent(kube.operations(), "", "  ")
		if err == nil {
			err = os.WriteFile(filepath.Join(r.evidence, "kubernetes.json"), calls, 0o600)
		}
		if err != nil {
			t.Error(err)
		}
	})
	return kube
}

func (k *imageDriftKubernetes) operations() []imageDriftKubernetesCall {
	k.mu.Lock()
	defer k.mu.Unlock()
	return append([]imageDriftKubernetesCall(nil), k.calls...)
}

func (k *imageDriftKubernetes) evictions() []imageDriftKubernetesCall {
	var evictions []imageDriftKubernetesCall
	for _, call := range k.operations() {
		if call.Pod != "" {
			evictions = append(evictions, call)
		}
	}
	return evictions
}

func (k *imageDriftKubernetes) assertEviction(s *upgradeStep) {
	s.await(30*time.Second, "the successful eviction response", func() (bool, string) {
		calls := k.evictions()
		for _, call := range calls {
			if call.Status == http.StatusOK || call.Status == http.StatusCreated {
				return true, fmt.Sprintf("%+v", calls)
			}
		}
		return false, fmt.Sprintf("%+v", calls)
	})
	calls := k.evictions()
	accepted := 0
	for _, call := range calls {
		if call.Pod != s.r.pod1.Name || call.UID != s.r.pod1.UID {
			s.fail("the daemon asked for a different or unspecified pod UID: %+v, original pod %+v", call, s.r.pod1)
		}
		switch call.Status {
		case http.StatusOK, http.StatusCreated:
			accepted++
		case http.StatusTooManyRequests:
		default:
			s.fail("the API server answered a recorded eviction with HTTP %d: %+v", call.Status, call)
		}
		s.note("eviction request: pod=%s uid=%s HTTP=%d", call.Pod, call.UID, call.Status)
	}
	if accepted != 1 {
		s.fail("the API server accepted %d eviction requests for %s, want one: %+v", accepted, s.r.pod1.UID, calls)
	}
}

type imageDriftHTTPTransport struct {
	kube     *imageDriftKubernetes
	upstream http.RoundTripper
}

func (p imageDriftHTTPTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	path, found := strings.CutPrefix(request.URL.Path, "/api/v1/namespaces/"+roleProfileNamespace+"/pods/")
	pod, eviction := strings.CutSuffix(path, "/eviction")
	call := imageDriftKubernetesCall{At: time.Now().UTC(), Method: request.Method, Path: request.URL.Path}
	if found && eviction && request.Method == http.MethodPost {
		uid, err := imageDriftEvictionUID(request)
		if err != nil {
			return nil, err
		}
		call.Pod, call.UID = pod, uid
	}
	response, err := p.upstream.RoundTrip(request)
	if response != nil {
		call.Status = response.StatusCode
	}
	if strings.Contains(call.Path, "/namespaces/"+roleProfileNamespace+"/") {
		p.kube.mu.Lock()
		p.kube.calls = append(p.kube.calls, call)
		p.kube.mu.Unlock()
	}
	return response, err
}

func imageDriftEvictionUID(request *http.Request) (string, error) {
	var payload policyv1.Eviction
	body, err := io.ReadAll(request.Body)
	if err != nil {
		return "", err
	}
	if err := request.Body.Close(); err != nil {
		return "", err
	}
	request.Body = io.NopCloser(bytes.NewReader(body))
	if _, _, err := scheme.Codecs.UniversalDeserializer().Decode(body, nil, &payload); err == nil &&
		payload.DeleteOptions != nil && payload.DeleteOptions.Preconditions != nil && payload.DeleteOptions.Preconditions.UID != nil {
		return string(*payload.DeleteOptions.Preconditions.UID), nil
	}
	return "", nil
}
