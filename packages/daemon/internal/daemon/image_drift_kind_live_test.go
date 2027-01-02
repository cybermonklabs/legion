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
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/rolestart"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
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
			if state.budget {
				r.step("arm-pod-disruption-budget", holdImageDriftBudget)
			}
			var notBefore time.Time
			r.step("controller-makes-the-image-update-due", func(s *upgradeStep) {
				notBefore = *r.requestImageDriftRound(s).OpenedAt
				r.taskKept(s)
				r.snapshot(s, "round-open-between-turns")
			})
			if !state.budget {
				r.step("due-update-keeps-original-pod-while-the-turn-runs", func(s *upgradeStep) {
					observeImageDriftHold(s, kube, "working", "", traceStart)
				})
				if state.dirty {
					r.step("original-plugin-starts-a-real-background-writer", startImageDriftWriter)
					r.step("due-update-records-the-writer-hold-after-the-turn-ends", func(s *upgradeStep) {
						observeImageDriftHold(s, kube, "background", "working", traceStart)
					})
					r.step("arm-pod-disruption-budget", holdImageDriftBudget)
					r.step("the-original-plugin-writer-ends", func(s *upgradeStep) {
						if calls := kube.evictions(); len(calls) != 0 {
							s.fail("eviction was requested while the original writer was still running: %+v", calls)
						}
						marker := imageDriftWriterMarker(s)
						imageDriftExec(s, "signal the plugin writer to finish", `touch `+marker+`-stop`, false)
						markerTime := imageDriftExec(s, "the writer's completion marker", `grep '^done ' `+marker, true)
						var err error
						notBefore, err = time.Parse(time.RFC3339Nano, strings.TrimSpace(strings.TrimPrefix(markerTime, "done ")))
						if err != nil {
							s.fail("the original writer returned an invalid completion marker %q: %v", markerTime, err)
						}
						s.note("original plugin writer recorded completion at %s", notBefore)
					})
				}
			}
			if state.dirty {
				r.step("start-a-process-without-declaring-a-worker-job", startImageDriftUndeclaredJob)
			}
			r.step("original-process-exits", r.exitOriginal)
			if state.budget || state.dirty {
				r.step("budget-refuses-and-daemon-retries-the-original-uid", func(s *upgradeStep) {
					liftImageDriftBudget(s, kube, state.dirty, notBefore)
				})
			}
			r.step("kubernetes-evicts-original-before-replacement", r.awaitEviction)
			r.step("eviction-request-names-only-the-original-uid", kube.assertEviction)
			r.step("successor-takes-its-first-turn", r.successor)
			r.step("no-other-eviction-through-the-successor-turn", kube.assertEviction)
			r.step("no-direct-or-helper-workspace-reads", func(s *upgradeStep) { imageDriftNoReads(s, wire, kube, traceStart) })
		})
	}
	t.Run("issue-completion", func(t *testing.T) {
		proof := startNativeImageDrift(t, driverLog, false, false)
		r := proof.run
		defer r.writeReport()
		observeImageDriftWorkspaceEffects(t, r)
		r.step("original-worker-begins-a-native-task", proof.original)
		r.step("dirty-worktree", proof.dirtyWorkspace)
		r.step("workspace-notice-recorder-control", proof.controlWorkspaceNotice)
		traceStart := time.Now()
		r.step("completed-issue-deletes-dirty-pod", proof.completeIssue)
		r.step("completion-no-direct-or-helper-workspace-reads", func(s *upgradeStep) {
			imageDriftNoReads(s, proof.wire, proof.kube, traceStart)
			proof.noDispatchWorkspaceNotice(s, traceStart)
		})
	})
	t.Run("project-release", func(t *testing.T) {
		proof := startNativeImageDrift(t, driverLog, false, false)
		r := proof.run
		defer r.writeReport()
		observeImageDriftWorkspaceEffects(t, r)
		r.step("original-worker-begins-a-native-task", proof.original)
		r.step("dirty-worktree", proof.dirtyWorkspace)
		r.step("workspace-notice-recorder-control", proof.controlWorkspaceNotice)
		traceStart := time.Now()
		r.step("project-release-holds-unfinished-task-then-deletes-dirty-pod", proof.releaseProject)
		r.step("release-no-direct-or-helper-workspace-reads", func(s *upgradeStep) {
			imageDriftNoReads(s, proof.wire, proof.kube, traceStart)
			proof.noDispatchWorkspaceNotice(s, traceStart)
		})
	})
}

//nolint:paralleltest // startImageDriftCase sets the installed driver's process environment.
func TestInstalledEvictionAdmissionKind(t *testing.T) {
	fixtureenv.Live(t)
	driverLog := os.Getenv(liveDaemonLogEnv)
	if driverLog == "" {
		t.Fatal("the kind runner must supply an evidence directory")
	}
	r, _, kube := startImageDriftCase(t, driverLog, true)
	defer r.writeReport()
	r.step("installed-eviction-admission", kube.proveAdmission)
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
	if strings.HasPrefix(t.Name(), "TestImageDriftKind/") {
		observeImageDriftWorkspaceEffects(t, r)
	}
	wire := &releaseWire{t: t}
	kube := observeImageDriftKubernetes(t, r)
	t.Cleanup(func() { cleanImageDriftSandbox(t, r) })
	r.step("start-original-worker", func(s *upgradeStep) { bootImageDrift(s, r.images[0], wire, kube) })
	r.step("original-worker-produces-work", r.startTask)
	return r, wire, kube
}

func (r *upgradeRun) requestImageDriftRound(s *upgradeStep) upgradeRound {
	want := supervise.PodRound(r.pod1.UID)
	var answer api.PodUpdateResponse
	s.await(3*time.Minute, "the controller to open the update round of the original pod", func() (bool, string) {
		grant := (&handoffRow{t: r.t, d: r.d}).controllerGrant()
		status, raw := r.d.request(http.MethodPost, "/legion/v1/issues/pod-update", api.PodUpdateRequest{GrantID: grant, Issue: r.issue}, false)
		if status != http.StatusOK {
			return false, fmt.Sprintf("HTTP %d %s", status, raw)
		}
		if err := json.Unmarshal(raw, &answer); err != nil {
			s.fail("read the controller's update round: %v (%s)", err, raw)
		}
		if answer.Round != want || answer.Reasons != requestedPodUpdateReasons {
			s.fail("the controller answered %+v, want the requested round %s", answer, want)
		}
		return true, string(raw)
	})
	round := r.round(s)
	if round.Round != want || round.OpenedAt == nil || round.Reasons != answer.Reasons {
		s.fail("the controller's round was not recorded for the original pod: %+v", round)
	}
	r.sameProcess(s)
	s.note("controller opened round %s for original image %s and new image %s: %s", want, r.images[0], r.images[1], round.Reasons)
	return round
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
	imageDriftNoWorkspaceEffects(s, since)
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
printf 'done %s\n' "$(date -u '+%Y-%m-%dT%H:%M:%S.%NZ')" >"$marker"`}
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

func imageDriftExec(s *upgradeStep, what, command string, retry bool) string {
	r := s.r
	check := func() (bool, string) {
		ctx, cancel := context.WithTimeout(r.t.Context(), 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "kubectl", "--kubeconfig", r.kubeconfig, "--context", r.kubeContext, "-n", roleProfileNamespace,
			"exec", r.pod1.Name, "-c", runtime.IssuePodContainer, "--", "sh", "-ec", command)
		out, err := cmd.CombinedOutput()
		if err != nil {
			return false, fmt.Sprintf("%v: %s", err, out)
		}
		return true, string(out)
	}
	if retry {
		return s.await(time.Minute, what+" in the original pod", check)
	}
	ok, detail := check()
	if !ok {
		s.fail("%s in pod %s: %s", what, r.pod1.UID, detail)
	}
	return detail
}

func (p *nativeImageDrift) completeIssue(s *upgradeStep) {
	r := p.run
	base := p.world.r.scratch.base
	setDispatchStatus(r.t, base, r.issue, "done")
	closed, err := p.world.tasks.ReadCloseState(r.t.Context(), r.issue)
	if err != nil || closed.Issue != r.issue || closed.State != "closed" || closed.Revision <= 0 {
		s.fail("Dispatch did not record the close of %s: %+v (%v)", r.issue, closed, err)
	}
	s.await(3*time.Minute, "the daemon to consume the committed Dispatch close", func() (bool, string) {
		issue, err := r.issueRecord()
		return err == nil && issue != nil && issue.Status == "done" && issue.LastDispatchSeq >= closed.Revision,
			fmt.Sprintf("issue %+v, error %v", issue, err)
	})
	awaitImageDriftDeletion(s)
	deleted := time.Now().UTC()
	p.receipt.Closed, p.receipt.DeletedAt = &closed, &deleted
	s.note("Dispatch closed %s at revision %d and the original dirty pod UID %s became absent", r.issue, closed.Revision, r.pod1.UID)
}

func (p *nativeImageDrift) dirtyWorkspace(s *upgradeStep) {
	r := p.run
	dir, err := rolestart.WorkspaceDir(upgradeRepository, r.issue)
	if err != nil {
		s.fail("derive the native worker's workspace: %v", err)
	}
	out, err := p.exec(r.pod1.Name, nil, "sh", "-ec", `
cd "$1"
printf '%s\n' 'work that has not been committed' > image-drift-dirty.txt
jj diff --summary`, "observe-dirty-native-workspace", dir)
	if err != nil || !strings.Contains(string(out), "A image-drift-dirty.txt") {
		s.fail("native worker pod %s did not have the dirty fixture: %v: %s", r.pod1.UID, err, out)
	}
	s.note("native worker pod %s has an uncommitted file in its issue workspace", r.pod1.UID)
}

func (p *nativeImageDrift) releaseProject(s *upgradeStep) {
	r := p.run
	p.unfinished(s)
	worker := operatorClaimOf(r.listed(r.implementer))
	if worker.Locator == nil || worker.Locator.Sandbox == nil || worker.Locator.Sandbox.PodUID != r.pod1.UID {
		s.fail("no sandbox locator for the original unfinished task: %+v", worker)
	}
	sandboxName := worker.Locator.Sandbox.Name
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
	witness := nativeImageDriftRelease{ID: released.ID, Sandbox: sandboxName, Claim: string(r.implementer), BoundAt: released.BoundAt.UTC()}
	s.await(2*time.Minute, "the evaluated unfinished task hold survives the release bound on its exact sandbox", func() (bool, string) {
		view := readImageDriftRelease(s, released.ID)
		line, found := outcomeOf(view, r.issue)
		held := p.log.matching(func(rec loggedRecord) bool {
			return rec.Attrs["release"] == float64(released.ID) && rec.Attrs["sandbox"] == sandboxName &&
				rec.Attrs["unfinishedTask"] == "["+roundClaimName(worker.Role, r.implementer)+"]"
		})
		for _, record := range held {
			if record.Message == releaseTaskLine && witness.HeldAt.IsZero() {
				witness.HeldAt = record.at.UTC()
			}
			if strings.HasPrefix(record.Message, "project release: the bound came while a started agent of the pod has an unfinished task") && witness.PassedAt.IsZero() {
				witness.PassedAt = record.at.UTC()
			}
		}
		return found && line.Outcome == api.ReleaseWaiting && view.FinishedAt == nil && !witness.HeldAt.IsZero() &&
				witness.PassedAt.After(witness.HeldAt) && !witness.PassedAt.Before(witness.BoundAt),
			fmt.Sprintf("%+v, matching hold at %s, matching expired bound at %s", line, witness.HeldAt, witness.PassedAt)
	})
	r.sameProcess(s)
	p.unfinished(s)
	s.note("release %d recorded an unfinished-task hold beyond its bound for sandbox %s and original pod UID %s, with the same process between turns",
		released.ID, sandboxName, r.pod1.UID)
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
	deleted := time.Now().UTC()
	p.receipt.Released, p.receipt.DeletedAt = &witness, &deleted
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
		{"sandbox", "legion.dev/project=" + strings.ToLower(r.project) + ",legion.dev/cache=true"},
		{"pods,pvc", "legion.dev/project=" + strings.ToLower(r.project) + ",legion.dev/cache=true"},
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

func liftImageDriftBudget(s *upgradeStep, kube *imageDriftKubernetes, undeclaredJob bool, released time.Time) {
	r := s.r
	if released.IsZero() {
		s.fail("no recorded release boundary for the original pod %s", r.pod1.UID)
	}
	s.await(3*time.Minute, "two refusals of the original UID under the disruption budget", func() (bool, string) {
		calls := kube.evictions()
		refused := 0
		for _, call := range calls {
			if call.At.Before(released) {
				s.fail("the disruption budget saw an eviction request before the observed release at %s: %+v", released, call)
			}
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
	Project string
	Account string
	At      time.Time
	Method  string
	Path    string
	Pod     string
	UID     string
	Status  int
}

type imageDriftKubernetes struct {
	config           string
	project, account string
	endpoint         string
	client           *http.Client
	policy           string
	mu               sync.Mutex
	calls            []imageDriftKubernetesCall
	refusal          atomic.Pointer[imageDriftRefusal]
}

func observeImageDriftKubernetes(t *testing.T, r *upgradeRun) *imageDriftKubernetes {
	t.Helper()
	rc, err := kubeClient(config.Kubernetes{Kubeconfig: r.kubeconfig, Context: r.kubeContext})
	if err != nil {
		t.Fatal(err)
	}
	token, err := os.ReadFile(os.Getenv("LEGION_E2E_EVICTION_TOKEN"))
	if err != nil || len(bytes.TrimSpace(token)) == 0 {
		t.Fatalf("read the kind daemon's service account token: %v", err)
	}
	rc = rest.AnonymousClientConfig(rc)
	rc.BearerToken = strings.TrimSpace(string(token))
	upstream, err := url.Parse(rc.Host)
	if err != nil {
		t.Fatal(err)
	}
	transport, err := rest.TransportFor(rc)
	if err != nil {
		t.Fatal(err)
	}
	template, err := os.ReadFile(os.Getenv("LEGION_E2E_EVICTION_POLICY"))
	if err != nil {
		t.Fatalf("read the eviction admission policy extracted from the installation guide: %v", err)
	}
	kube := &imageDriftKubernetes{
		config:  filepath.Join(r.work, "observed-kubeconfig"),
		project: strings.ToLower(r.project), account: "system:serviceaccount:" + roleProfileNamespace + ":image-drift-daemon",
		endpoint: rc.Host, client: &http.Client{Transport: transport, Timeout: 10 * time.Second},
		policy: string(template),
	}
	if err := kube.installPolicy(r, roleProfileNamespace); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := imageDriftKubectl(r, "", "delete", "validatingadmissionpolicybinding,validatingadmissionpolicy", kube.policyName(), "--ignore-not-found"); err != nil {
			t.Error(err)
		}
	})
	code, identity := kube.post(t.Context(), "/apis/authentication.k8s.io/v1/selfsubjectreviews",
		[]byte(`{"apiVersion":"authentication.k8s.io/v1","kind":"SelfSubjectReview"}`))
	var review struct {
		Status struct {
			UserInfo struct{ Username string }
		}
	}
	if err := json.Unmarshal(identity, &review); err != nil || code != http.StatusCreated || review.Status.UserInfo.Username != kube.account {
		t.Fatalf("the Kubernetes server identified the daemon as %q at HTTP %d, want %q (%v)", review.Status.UserInfo.Username, code, kube.account, err)
	}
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

func imageDriftKubectl(r *upgradeRun, stdin string, args ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	base := []string{"--kubeconfig", r.kubeconfig, "--context", r.kubeContext}
	cmd := exec.CommandContext(ctx, "kubectl", append(base, args...)...)
	cmd.Stdin = strings.NewReader(stdin)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("kubectl %v: %w: %s", args, err, out)
	}
	return nil
}

func (k *imageDriftKubernetes) policyName() string {
	return "legion-daemon-" + k.project + "-eviction"
}

func (k *imageDriftKubernetes) installPolicy(r *upgradeRun, namespace string) error {
	return k.applyPolicy(r, namespace, k.policy)
}

func (k *imageDriftKubernetes) applyPolicy(r *upgradeRun, namespace, policy string) error {
	body := strings.NewReplacer("<PROJECT>", k.project, "<NAMESPACE>", namespace, "<DAEMON USER>", k.account).Replace(policy)
	return imageDriftKubectl(r, body, "apply", "-f", "-")
}

func (k *imageDriftKubernetes) post(ctx context.Context, path string, data []byte) (int, []byte) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, k.endpoint+path, bytes.NewReader(data))
	if err != nil {
		return 0, []byte(err.Error())
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := k.client.Do(req)
	if err != nil {
		return 0, []byte(err.Error())
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0, []byte(err.Error())
	}
	return resp.StatusCode, body
}

func (k *imageDriftKubernetes) requestEviction(ctx context.Context, namespace, pod string, uid types.UID, dryRun bool) (int, string) {
	obj := policyv1.Eviction{
		TypeMeta:      metav1.TypeMeta{APIVersion: "policy/v1", Kind: "Eviction"},
		ObjectMeta:    metav1.ObjectMeta{Namespace: namespace, Name: pod},
		DeleteOptions: &metav1.DeleteOptions{},
	}
	if uid != "" {
		obj.DeleteOptions.Preconditions = &metav1.Preconditions{UID: &uid}
	}
	path := "/api/v1/namespaces/" + namespace + "/pods/" + pod + "/eviction"
	if dryRun {
		obj.DeleteOptions.DryRun = []string{metav1.DryRunAll}
		path += "?dryRun=All"
	}
	data, err := json.Marshal(obj)
	if err != nil {
		return 0, err.Error()
	}
	status, body := k.post(ctx, path, data)
	return status, string(body)
}

func (k *imageDriftKubernetes) proveAdmission(s *upgradeStep) {
	r, ctx := s.r, s.r.t.Context()
	ns := roleProfileNamespace
	other := "image-drift-other"
	empty := "image-drift-empty"
	for _, namespace := range []string{other, empty} {
		_, err := r.kube.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: namespace}}, metav1.CreateOptions{})
		if err != nil {
			s.fail("make disposable namespace %s: %v", namespace, err)
		}
		defer func() { _ = r.kube.CoreV1().Namespaces().Delete(ctx, namespace, metav1.DeleteOptions{}) }()
	}
	newPod := func(namespace, name string, labels map[string]string) *corev1.Pod {
		pods := r.kube.CoreV1().Pods(namespace)
		pod, err := pods.Create(ctx, &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: name, Labels: labels},
			Spec: corev1.PodSpec{
				Containers: []corev1.Container{{Name: "worker", Image: r.images[0], Command: []string{"/bin/sleep", "600"}}},
			},
		}, metav1.CreateOptions{})
		if err != nil {
			s.fail("make disposable pod %s/%s: %v", namespace, name, err)
		}
		r.t.Cleanup(func() {
			_ = pods.Delete(context.Background(), pod.Name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &pod.UID}})
		})
		s.await(time.Minute, "the fixture's running pod "+namespace+"/"+name, func() (bool, string) {
			live, err := pods.Get(ctx, name, metav1.GetOptions{})
			return err == nil && live.UID == pod.UID && live.Status.Phase == corev1.PodRunning, fmt.Sprintf("%+v %v", live, err)
		})
		return pod
	}
	own := map[string]string{"legion.dev/project": k.project}
	allowed := newPod(ns, "fixture-own", own)
	evictable := newPod(ns, "fixture-evictable", own)
	foreign := newPod(ns, r.pod1.Name+"-foreign", map[string]string{"legion.dev/project": "foreign"})
	unknown := newPod(ns, r.pod1.Name+"-unknown", nil)
	elsewhere := newPod(other, "fixture-own", own)

	const ownerMessage = "may evict only pods labelled legion.dev/project="
	const uidMessage = "deleteOptions.preconditions.uid does not match the pod's UID"
	matches := func(code int, body string, want int, message string) bool {
		return code == want && strings.Contains(body, message) && (want != http.StatusForbidden || strings.Contains(body, k.policyName()))
	}
	observe := func(name string, pod *corev1.Pod, uid types.UID) (int, string) {
		code, body := k.requestEviction(ctx, pod.Namespace, pod.Name, uid, false)
		s.note("%s: project=%s account=%s pod=%s/%s owner=%q image=%s liveUID=%q requestedUID=%q HTTP=%d response=%s",
			name, k.project, k.account, pod.Namespace, pod.Name, pod.Labels["legion.dev/project"], r.images[0], pod.UID, uid, code, strings.TrimSpace(body))
		return code, body
	}
	requireLive := func(name string, pod *corev1.Pod) {
		live, err := r.kube.CoreV1().Pods(pod.Namespace).Get(ctx, pod.Name, metav1.GetOptions{})
		if err != nil || live.UID != pod.UID || live.DeletionTimestamp != nil {
			s.fail("%s changed target %s, UID %s: %v", name, pod.Name, pod.UID, err)
		}
		s.note("%s: UID %q remains and is not terminating", name, pod.UID)
	}
	check := func(name string, pod *corev1.Pod, uid types.UID, want int, message string) {
		code, body := observe(name, pod, uid)
		if !matches(code, body, want, message) {
			s.fail("%s: wanted HTTP %d containing %q, got HTTP %d: %s", name, want, message, code, body)
		}
		if pod.UID == "" {
			return
		}
		pods := r.kube.CoreV1().Pods(pod.Namespace)
		if want == http.StatusCreated {
			s.await(time.Minute, name+" to evict the original UID", func() (bool, string) {
				_, err := pods.Get(ctx, pod.Name, metav1.GetOptions{})
				return apierrors.IsNotFound(err), fmt.Sprint(err)
			})
			s.note("%s: the original UID %q is absent after the request", name, pod.UID)
			return
		}
		requireLive(name, pod)
	}
	replay := func(id string, pod *corev1.Pod, uid types.UID, before int, refusal string, after int) {
		s.await(30*time.Second, "the original policy's refusal before fault "+id, func() (bool, string) {
			code, body := k.requestEviction(ctx, pod.Namespace, pod.Name, uid, true)
			return matches(code, body, before, refusal), fmt.Sprintf("HTTP %d: %s", code, body)
		})
		name := filepath.Join(filepath.Dir(os.Getenv("LEGION_E2E_EVICTION_POLICY")), "eviction-policy-"+id+".yaml")
		fault, err := os.ReadFile(name)
		if err != nil {
			s.fail("read installed policy fault %s: %v", id, err)
		}
		if err := k.applyPolicy(r, pod.Namespace, string(fault)); err != nil {
			s.fail("install policy fault %s: %v", id, err)
		}
		s.await(30*time.Second, "the live policy after fault "+id, func() (bool, string) {
			code, body := k.requestEviction(ctx, pod.Namespace, pod.Name, uid, true)
			return code == after, fmt.Sprintf("HTTP %d: %s", code, body)
		})
		code, body := observe("policy-fault-"+id, pod, uid)
		if matches(code, body, before, refusal) || code != after {
			s.fail("fault %s did not fail the refusal assertion with the expected HTTP %d: HTTP %d %s", id, after, code, body)
		}
		if after == http.StatusCreated {
			s.await(time.Minute, "the mutated admission policy to let the target be evicted", func() (bool, string) {
				_, err := r.kube.CoreV1().Pods(pod.Namespace).Get(ctx, pod.Name, metav1.GetOptions{})
				return apierrors.IsNotFound(err), fmt.Sprint(err)
			})
			s.note("fault %s: the original UID %q disappeared after the accepted eviction", id, pod.UID)
		}
		s.note("fault %s: the refusal assertion expected HTTP %d containing %q and observed HTTP %d", id, before, refusal, code)
		if err := k.installPolicy(r, pod.Namespace); err != nil {
			s.fail("restore the original policy after fault %s: %v", id, err)
		}
	}
	replayUID := func(id string, target *corev1.Pod, uid types.UID, other *corev1.Pod) {
		const compare = "object.deleteOptions.preconditions.uid == params.metadata.uid"
		if strings.Count(k.policy, compare) != 1 {
			s.fail("fault %s needs exactly one UID comparison in the installed guide policy", id)
		}
		fault := strings.Replace(k.policy, compare, "true", 1)
		if err := k.applyPolicy(r, ns, fault); err != nil {
			s.fail("install the comparison-only policy fault %s: %v", id, err)
		}
		const precondition = "UID in the precondition"
		s.await(30*time.Second, "Kubernetes' own UID precondition after fault "+id, func() (bool, string) {
			code, body := k.requestEviction(ctx, ns, target.Name, uid, true)
			return matches(code, body, http.StatusConflict, precondition), fmt.Sprintf("HTTP %d: %s", code, body)
		})
		check("policy-fault-"+id, target, uid, http.StatusConflict, precondition)
		requireLive("policy-fault-"+id+" other live pod", other)
		if err := k.installPolicy(r, ns); err != nil {
			s.fail("restore the installed policy after fault %s: %v", id, err)
		}
		s.await(30*time.Second, "the installed guide UID comparison after fault "+id, func() (bool, string) {
			code, body := k.requestEviction(ctx, ns, target.Name, uid, true)
			return matches(code, body, http.StatusForbidden, uidMessage), fmt.Sprintf("HTTP %d: %s", code, body)
		})
	}
	waitForOwnerRefusal := func() {
		s.await(30*time.Second, "the API server's ownership refusal", func() (bool, string) {
			code, body := k.requestEviction(ctx, ns, foreign.Name, foreign.UID, true)
			return matches(code, body, http.StatusForbidden, ownerMessage), fmt.Sprintf("HTTP %d: %s", code, body)
		})
	}
	waitForOwnerRefusal()
	check("matching-owner-and-uid", evictable, evictable.UID, http.StatusCreated, "")
	check("foreign-owner-with-correct-uid", foreign, foreign.UID, http.StatusForbidden, ownerMessage)
	check("unknown-owner-with-correct-uid", unknown, unknown.UID, http.StatusForbidden, ownerMessage)
	check("missing-uid", allowed, "", http.StatusForbidden, "eviction must set deleteOptions.preconditions.uid")
	check("wrong-uid", allowed, foreign.UID, http.StatusForbidden, uidMessage)
	replayUID("6.5", allowed, foreign.UID, foreign)
	check("other-namespace", elsewhere, elsewhere.UID, http.StatusForbidden, "may evict pods only in namespace")

	zero := int64(0)
	pods := r.kube.CoreV1().Pods(ns)
	if err := pods.Delete(ctx, allowed.Name, metav1.DeleteOptions{
		GracePeriodSeconds: &zero, Preconditions: &metav1.Preconditions{UID: &allowed.UID},
	}); err != nil {
		s.fail("remove the first fixture pod %s: %v", allowed.UID, err)
	}
	s.await(30*time.Second, "the original fixture pod to be absent", func() (bool, string) {
		_, err := pods.Get(ctx, allowed.Name, metav1.GetOptions{})
		return apierrors.IsNotFound(err), fmt.Sprint(err)
	})
	absent := allowed.DeepCopy()
	absent.UID = ""
	check("absent-target", absent, allowed.UID, http.StatusNotFound, "")
	successor := newPod(ns, allowed.Name, own)
	if successor.UID == allowed.UID {
		s.fail("the fixture must have a different UID after replacing %s", allowed.Name)
	}
	s.await(30*time.Second, "the policy to read the replacement UID", func() (bool, string) {
		code, body := k.requestEviction(ctx, ns, successor.Name, allowed.UID, true)
		return matches(code, body, http.StatusForbidden, uidMessage), fmt.Sprintf("HTTP %d: %s", code, body)
	})
	check("same-name-successor-with-original-uid", successor, allowed.UID, http.StatusForbidden, uidMessage)
	replayUID("6.6", successor, allowed.UID, foreign)

	replay("6.1", foreign, foreign.UID, http.StatusForbidden, ownerMessage, http.StatusCreated)
	replay("6.2", unknown, unknown.UID, http.StatusForbidden, ownerMessage, http.StatusCreated)
	replay("6.4", successor, "", http.StatusForbidden, "eviction must set deleteOptions.preconditions.uid", http.StatusCreated)
	foreign = newPod(ns, r.pod1.Name+"-foreign", map[string]string{"legion.dev/project": "foreign"})
	replay("7", foreign, foreign.UID, http.StatusForbidden, ownerMessage, http.StatusCreated)
	foreign = newPod(ns, r.pod1.Name+"-foreign", map[string]string{"legion.dev/project": "foreign"})
	waitForOwnerRefusal()

	if err := imageDriftKubectl(r, "", "delete", "validatingadmissionpolicybinding", k.policyName()); err != nil {
		s.fail("remove the isolated admission binding for the control: %v", err)
	}
	s.await(30*time.Second, "the same foreign request to expose the removed enforcement", func() (bool, string) {
		code, body := k.requestEviction(ctx, ns, foreign.Name, foreign.UID, true)
		return matches(code, body, http.StatusCreated, ""), fmt.Sprintf("HTTP %d: %s", code, body)
	})
	check("no-binding-control-allows-foreign-uid", foreign, foreign.UID, http.StatusCreated, "")
	foreign = newPod(ns, r.pod1.Name+"-foreign", map[string]string{"legion.dev/project": "foreign"})
	if err := k.installPolicy(r, empty); err != nil {
		s.fail("install the policy for the empty namespace: %v", err)
	}
	emptyPod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: empty, Name: "fixture-absent"}}
	s.await(30*time.Second, "the empty namespace's admission policy to refuse the request", func() (bool, string) {
		code, body := k.requestEviction(ctx, empty, emptyPod.Name, allowed.UID, true)
		return matches(code, body, http.StatusUnprocessableEntity, "no params found"), fmt.Sprintf("HTTP %d: %s", code, body)
	})
	check("empty-namespace", emptyPod, allowed.UID, http.StatusUnprocessableEntity, "no params found")
	replay("6.3", emptyPod, allowed.UID, http.StatusUnprocessableEntity, "no params found", http.StatusNotFound)
	if err := k.installPolicy(r, ns); err != nil {
		s.fail("restore the installed policy for the actual replacement: %v", err)
	}
	waitForOwnerRefusal()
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
		if call.Path != "/api/v1/namespaces/"+roleProfileNamespace+"/pods/"+s.r.pod1.Name+"/eviction" ||
			call.Pod != s.r.pod1.Name || call.UID != s.r.pod1.UID {
			s.fail("the daemon asked for a different or unspecified pod UID: %+v, original pod %+v", call, s.r.pod1)
		}
		switch call.Status {
		case http.StatusOK, http.StatusCreated:
			accepted++
		case http.StatusTooManyRequests:
		default:
			s.fail("the API server answered a recorded eviction with HTTP %d: %+v", call.Status, call)
		}
		s.note("eviction request: project=%s account=%s pod=%s uid=%s HTTP=%d", call.Project, call.Account, call.Pod, call.UID, call.Status)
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
	if refusal := p.kube.refusal.Load(); refusal != nil {
		return refusal.roundTrip(request, p.observe)
	}
	return p.observe(request)
}

func (p imageDriftHTTPTransport) observe(request *http.Request) (*http.Response, error) {
	parts := strings.Split(strings.TrimPrefix(request.URL.Path, "/"), "/")
	eviction := len(parts) == 7 && parts[0] == "api" && parts[1] == "v1" && parts[2] == "namespaces" &&
		parts[3] != "" && parts[4] == "pods" && parts[5] != "" && parts[6] == "eviction"
	call := imageDriftKubernetesCall{At: time.Now().UTC(), Method: request.Method, Path: request.URL.Path}
	if eviction && request.Method == http.MethodPost {
		uid, err := imageDriftEvictionUID(request)
		if err != nil {
			return nil, err
		}
		call.Pod, call.UID = parts[5], uid
		call.Project, call.Account = p.kube.project, p.kube.account
	}
	p.kube.mu.Lock()
	index := len(p.kube.calls)
	p.kube.calls = append(p.kube.calls, call)
	p.kube.mu.Unlock()
	response, err := p.upstream.RoundTrip(request)
	if response != nil {
		call.Status = response.StatusCode
	}
	p.kube.mu.Lock()
	p.kube.calls[index] = call
	p.kube.mu.Unlock()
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
