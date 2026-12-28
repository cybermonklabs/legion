//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const (
	podLifeArmEnv   = "LEGION_E2E_PODLIFE_ARM"
	podLifeAuditEnv = "LEGION_E2E_PODLIFE_AUDIT_LOG"
	podLifeFaultEnv = "LEGION_E2E_UPGRADE_FAULT"
)

const (
	podLifeReleaseBound  = 2 * time.Minute
	podLifeQuietWindow   = 30 * time.Second
	podLifeForgotLine    = "project release: forgot the record of a replacement of the issue's pod that took nothing, before it deletes the pod"
	podLifeHoldFinalizer = "legion.dev/e2e-pod-lifecycle-hold"
)

//nolint:paralleltest // it gives the process back the operator's own environment (fixtureenv.Live).
func TestThePodLifecycleKeepsReleasesAndRecoversLive(t *testing.T) {
	fixtureenv.Live(t)
	if os.Getenv(liveDaemonLogEnv) == "" {
		t.Skipf("%s is unset, so this driver runs outside its script; scripts/e2e/pod-lifecycle-kind.sh sets it", liveDaemonLogEnv)
	}
	arm, fault := os.Getenv(podLifeArmEnv), os.Getenv(podLifeFaultEnv)
	plan, err := podLifeStepPlan(arm, fault)
	if err != nil {
		t.Fatal(err)
	}
	if fault != "" {
		arm = podLifeControls[fault].arm
	}
	t.Setenv(upgradeCaseEnv, "dirty")
	p := newPodLife(t)
	p.arm = arm
	if strings.HasPrefix(arm, "start-") || strings.HasPrefix(arm, "move-") || strings.HasPrefix(arm, "pod-round") {
		p.installGate()
	}
	if podLifeRunsTheController(arm) {
		p.controllerLaunch = config.ControllerLaunchDaemon
	}
	defer p.writeReport()
	runs := p.stepRuns()
	maps.Copy(runs, p.startStepRuns())
	maps.Copy(runs, p.actStepRuns())
	maps.Copy(runs, p.moveStepRuns())
	maps.Copy(runs, p.controllerStepRuns())
	maps.Copy(runs, p.roundStepRuns())
	for _, name := range plan {
		run, ok := runs[name]
		if !ok {
			t.Fatalf("the step plan names %s, which the driver has no step for", name)
		}
		p.step(name, run)
	}
}

type podLife struct {
	*upgradeRun
	arm      string
	auditLog string
	audited  map[string]podLifeAuditTally

	held       podLifeHeld
	childDisks []podLifeDisk
	release    *podLifeRelease
	acts       podLifeActs
	settle     podLifeSettleSeen
	settleDone chan struct{}
	heartbeat  string
	gate       *podLifeGate
	lostActs   []store.PodReplacement
	unsettled  podLifeUnsettled
	move       podLifeMove
}

type podLifeDisk struct {
	Name  string `json:"name"`
	UID   string `json:"uid"`
	Owner string `json:"owner"`
}

type podLifeActs struct {
	Current, Stale, Uncertain store.PodReplacement
}

type podLifeSettleSeen struct {
	CurrentGoneAt time.Time `json:"currentGoneAt"`
	StaleThen     bool      `json:"staleStoodThen"`
	FinishedThen  bool      `json:"releaseFinishedThen"`
}

func (p *podLife) stepRuns() map[string]func(*upgradeStep) {
	r := p.upgradeRun
	return map[string]func(*upgradeStep){
		"boot-with-the-first-image":                             func(s *upgradeStep) { r.boot(s, r.images[0]) },
		"prepare-the-first-pod":                                 p.prepare,
		"restart-keeps-the-pod-and-turn":                        p.restart,
		"image-change-keeps-the-pod":                            p.imageChange,
		"create-dirty-work-in-the-child-pod":                    r.startChild,
		"close-the-dirty-child":                                 p.closeChild,
		"the-closed-childs-volume-goes-with-its-pod":            p.childVolume,
		"an-unauthorized-caller-cannot-release":                 p.authority,
		"hold-a-turn-for-the-release":                           p.holdTurn,
		"dry-run-the-project-release":                           p.dryRun,
		"release-holds-for-the-running-turn":                    func(s *upgradeStep) { p.releaseHolds(s, "running turn", podLifeReleaseBound, 0) },
		"start-a-background-writer":                             p.startWriter,
		"release-holds-for-the-background-writer":               p.releaseHoldsForTheWriter,
		"record-acts-on-the-current-and-a-stale-pod":            p.recordActs,
		"the-release-acts-at-its-bound":                         p.actsAtTheBound,
		"the-release-settles-acts-by-exact-pod-uid":             p.settledByUID,
		"the-writer-ends-and-the-release-acts-before-its-bound": p.writerEnds,
		"the-daemon-stops-mid-release":                          p.stopMidRelease,
		"boot-continues-the-release-once":                       p.continuesOnce,
		"release-leaves-a-pod-whose-act-it-cannot-settle":       p.leavesUnsettled,
		"no-controller-took-a-turn":                             r.noController,
	}
}

func (p *podLife) releaseHoldsForTheWriter(s *upgradeStep) {
	if p.arm == "writer-ends" {
		p.releaseHolds(s, "background writer", 2*podLifeReleaseBound, 45*time.Second)
		return
	}
	p.releaseHolds(s, "background writer", podLifeReleaseBound, 0)
}

func newPodLife(t *testing.T) *podLife {
	r := newUpgradeRun(t)
	p := &podLife{upgradeRun: r, auditLog: roleProfileEnv(t, podLifeAuditEnv), audited: map[string]podLifeAuditTally{}}
	if _, err := os.Stat(p.auditLog); err != nil {
		t.Fatalf("the API server's audit log %s: %v", p.auditLog, err)
	}
	rc, err := kubeClient(config.Kubernetes{Kubeconfig: r.kubeconfig, Context: r.kubeContext})
	if err != nil {
		t.Fatal(err)
	}
	p.kubectl(t, strings.NewReader(fmt.Sprintf(`apiVersion: v1
kind: ServiceAccount
metadata: {name: %[1]s, namespace: %[2]s}
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata: {name: %[1]s}
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: ClusterRole, name: cluster-admin}
subjects: [{kind: ServiceAccount, name: %[1]s, namespace: %[2]s}]
`, podLifeDaemonAccount, podLifeNamespace)), "apply", "-f", "-")
	token := strings.TrimSpace(p.kubectl(t, nil, "-n", podLifeNamespace, "create", "token", podLifeDaemonAccount, "--duration=6h"))
	if token == "" {
		t.Fatalf("the API server issued no token of %s", podLifeDaemonUsername)
	}
	own := &rest.Config{Host: rc.Host, BearerToken: token, TLSClientConfig: rest.TLSClientConfig{
		CAData: rc.CAData, CAFile: rc.CAFile, ServerName: rc.ServerName}}
	r.daemonKubeconfig = r.watchKubernetes(own)
	fmt.Printf("   the daemon reaches Kubernetes as %s through %s; the API server audits to %s\n", podLifeDaemonUsername, r.daemonKubeconfig, p.auditLog)
	return p
}

func (p *podLife) kubectl(t *testing.T, stdin io.Reader, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "kubectl", append([]string{"--kubeconfig", p.kubeconfig, "--context", p.kubeContext}, args...)...)
	cmd.Stdin = stdin
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("kubectl %v: %v: %s", args, err, stderr.Bytes())
	}
	return string(out)
}

func (p *podLife) writeReport() {
	p.upgradeRun.writeReport()
	body, err := json.MarshalIndent(map[string]any{"audit": p.audited, "childDisks": p.childDisks, "settle": p.settle}, "", "  ")
	if err == nil {
		err = os.WriteFile(filepath.Join(p.evidence, "pod-lifecycle.json"), body, 0o644)
	}
	if err != nil {
		p.t.Errorf("write the pod lifecycle report: %v", err)
	}
}

type podLifeWindow struct {
	audit  int64
	frames map[string]uint64
	exec   uint64
}

func (p *podLife) window() podLifeWindow {
	info, err := os.Stat(p.auditLog)
	if err != nil {
		p.t.Fatalf("read the audit log's size: %v", err)
	}
	w := podLifeWindow{audit: info.Size(), frames: map[string]uint64{}, exec: p.kubeCalls.count("exec")}
	for _, kind := range []string{"workspace-work", "read-unpushed", "shutdown", "launcher_stop"} {
		w.frames[kind] = p.wire.count(kind)
	}
	return w
}

func (p *podLife) stops(w podLifeWindow) uint64 {
	return p.wire.count("shutdown") + p.wire.count("launcher_stop") - w.frames["shutdown"] - w.frames["launcher_stop"]
}

func (p *podLife) auditSince(s *upgradeStep, w podLifeWindow) podLifeAuditTally {
	file, err := os.Open(p.auditLog)
	if err != nil {
		s.fail("open the API server's audit log: %v", err)
	}
	defer file.Close()
	if _, err := file.Seek(w.audit, io.SeekStart); err != nil {
		s.fail("seek the audit log to %d: %v", w.audit, err)
	}
	data, err := io.ReadAll(file)
	if err != nil {
		s.fail("read the audit log: %v", err)
	}
	events, _, err := parsePodLifeAudit(data)
	if err != nil {
		s.fail("%v", err)
	}
	tally := tallyPodLifeAudit(events)
	p.audited[s.name] = tally
	return tally
}

func (p *podLife) noRead(s *upgradeStep, w podLifeWindow) podLifeAuditTally {
	var tally podLifeAuditTally
	s.await(time.Minute, "a request of the daemon's account "+podLifeDaemonUsername+" in the API server's audit log since this step began", func() (bool, string) {
		tally = p.auditSince(s, w)
		return tally.DaemonRequests > 0, fmt.Sprintf("%d requests", tally.DaemonRequests)
	})
	if n := tally.reads(); n != 0 {
		s.fail("the API server audited %d pods/exec, attach or portforward requests of the daemon's account %s in this step: %v",
			n, podLifeDaemonUsername, tally.PodReads)
	}
	for _, kind := range []string{"workspace-work", "read-unpushed"} {
		if n := p.wire.count(kind) - w.frames[kind]; n != 0 {
			s.fail("daemon sent checkout-read frame %s (%d observed)", kind, n)
		}
	}
	if n := p.kubeCalls.count("exec") - w.exec; n != 0 {
		s.fail("daemon pod exec observed at its Kubernetes client (%d)", n)
	}
	if p.wire.count("unreadable") != 0 || p.kubeCalls.count("unreadable") != 0 {
		s.fail("the daemon traffic observer could not identify a frame or a Kubernetes request")
	}
	if p.wire.count("frame") == 0 {
		s.fail("the worker stream observer saw no frame of the running system")
	}
	p.report.Coverage[s.name+"-audit-daemon-requests"] = uint64(tally.DaemonRequests)
	p.report.Coverage[s.name+"-audit-pod-log-reads"] = uint64(tally.PodLogs)
	p.report.Coverage[s.name+"-audit-workspace-reads"] = uint64(tally.reads())
	return tally
}

func (p *podLife) watchNoRead(s *upgradeStep, w podLifeWindow, span time.Duration, what string, also func()) {
	until := time.Now().Add(span)
	s.await(span+time.Minute, what, func() (bool, string) {
		p.noRead(s, w)
		if also != nil {
			also()
		}
		return !time.Now().Before(until), "observing"
	})
}

func (p *podLife) prepare(s *upgradeStep) {
	p.startTask(s)
	p.pod2 = p.pod1
}

func (p *podLife) restart(s *upgradeStep) {
	r := p.upgradeRun
	stored := r.storedWorker(s)
	start, open := stored.OpenTurn()
	if stored.State != supervise.StateWorking || !open || r.model.holding() == 0 || stored.Locator == nil || stored.Locator.Sandbox == nil ||
		stored.Locator.Sandbox.PodUID != r.pod1.UID {
		s.fail("before the restart the store holds %s in %s with turn %s..%s in %+v; want the first turn open in pod %s",
			stored.Token, stored.State, start, stored.LastTurnEnd, stored.Locator, r.pod1.UID)
	}
	p.held = podLifeHeld{Token: stored.Token, Generation: stored.Generation, Pod: *stored.Locator.Sandbox, TurnStart: start}
	opened := len(p.openings())
	s.note("before the restart: claim %s generation %d in pod %s, its turn open since %s", stored.Token, stored.Generation,
		stored.Locator.Sandbox.PodUID, start.Format(time.RFC3339Nano))
	w := p.window()
	r.d.stop()
	r.boot(s, r.images[1])
	s.await(5*time.Minute, "the restarted daemon's hold of the implementer in the same turn and pod", func() (bool, string) {
		if err := restoredClaimError(p.held, operatorClaimOf(r.listed(r.implementer))); err != nil {
			return false, err.Error()
		}
		return true, ""
	})
	p.watchNoRead(s, w, podLifeQuietWindow, "the observation window after the restart", nil)
	if err := restoredClaimError(p.held, operatorClaimOf(r.listed(r.implementer))); err != nil {
		s.fail("after the restart: %v", err)
	}
	if r.model.holding() == 0 || len(p.openings()) != opened {
		s.fail("the restart ended the first turn or opened another: the stand-in holds request %d and saw %d turn openings, %d before",
			r.model.holding(), len(p.openings()), opened)
	}
	pods := r.livePods(s, r.issue)
	if len(pods) != 1 || pods[0].UID != r.pod1.UID {
		s.fail("after the restart the issue runs in %+v, want only pod %s", pods, r.pod1.UID)
	}
	for _, line := range p.logged(s, "boot-2", "") {
		if msg, _ := line["msg"].(string); strings.Contains(msg, "holds addresses a pod launched now is not handed") &&
			(strings.Contains(msg, r.pod1.UID) || strings.Contains(msg, r.pod1.Name)) {
			s.fail("the restarted daemon refused the current pod's addresses: %v", line)
		}
	}
	s.note("the restored claim equals the stored one; pod %s alone, its turn still open", r.pod1.UID)
}

func (p *podLife) openings() []*upgradeRequest {
	var opened []*upgradeRequest
	for _, req := range p.model.since(0, "implementer") {
		if req.opensTurn() {
			opened = append(opened, req)
		}
	}
	return opened
}

func (p *podLife) logged(s *upgradeStep, boot, msg string) []map[string]any {
	raw, err := os.ReadFile(filepath.Join(p.evidence, boot, "daemon.log"))
	if err != nil {
		s.fail("read the daemon's log of %s: %v", boot, err)
	}
	whole := string(raw[:bytes.LastIndexByte(raw, '\n')+1])
	if msg != "" {
		return loggedMessages(p.t, whole, msg)
	}
	var lines []map[string]any
	for line := range strings.Lines(whole) {
		var parsed map[string]any
		if json.Unmarshal([]byte(line), &parsed) == nil {
			lines = append(lines, parsed)
		}
	}
	return lines
}

func (p *podLife) currentBoot() string { return fmt.Sprintf("boot-%d", p.boots) }

func (p *podLife) imageChange(s *upgradeStep) {
	r := p.upgradeRun
	w := p.window()
	r.model.let()
	s.await(time.Minute, "the implementer's first turn to end", func() (bool, string) {
		role := r.listed(r.implementer)
		return role["inTurn"] == false && role["locator"] != nil, upgradeClaimLine(role)
	})
	if configured := r.cfg.Runtime.Kubernetes.Image; configured != r.images[1] {
		s.fail("the daemon is configured with %s, want the second image %s", configured, r.images[1])
	}
	pods := r.livePods(s, r.issue)
	if len(pods) != 1 || pods[0].UID != r.pod1.UID || !slices.Contains(pods[0].Images, r.images[0]) || slices.Contains(pods[0].Images, r.images[1]) {
		s.fail("want pod %s alone on the first image %s while the daemon is configured with %s, saw %+v", r.pod1.UID, r.images[0], r.images[1], pods)
	}
	s.note("pod %s runs %s while the daemon is configured with %s", r.pod1.UID, r.images[0], r.images[1])
	span := 3 * time.Duration(upgradeRoundGraceMinutes) * time.Minute
	p.watchNoRead(s, w, span, "the observation window over ordinary image drift", func() {
		if r.podGone(s, r.pod1) {
			s.fail("ordinary image drift replaced healthy pod %s without an authorized request", r.pod1.UID)
		}
	})
	tally := p.auditSince(s, w)
	if acts := slices.Concat(tally.actsOn("sandboxes", r.pod1.Sandbox, "delete"), tally.actsOn("pods", r.pod1.Name, "delete")); len(acts) != 0 {
		s.fail("ordinary image drift replaced healthy pod %s without an authorized request: the API server audited %+v", r.pod1.UID, acts)
	}
	s.note("over %s the pod kept UID %s, and the API server audited no delete of it or of its Sandbox", span, r.pod1.UID)
}

func (p *podLife) podDisks(s *upgradeStep, pod upgradePod) []podLifeDisk {
	ctx, cancel := context.WithTimeout(p.t.Context(), 10*time.Second)
	defer cancel()
	var disks []podLifeDisk
	for _, volume := range pod.spec.Volumes {
		name := ""
		switch {
		case volume.Ephemeral != nil:
			name = pod.Name + "-" + volume.Name
		case volume.PersistentVolumeClaim != nil:
			name = volume.PersistentVolumeClaim.ClaimName
		default:
			continue
		}
		claimed, err := p.kube.CoreV1().PersistentVolumeClaims(podLifeNamespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			s.fail("read the volume claim %s of pod %s: %v", name, pod.UID, err)
		}
		disk := podLifeDisk{Name: name, UID: string(claimed.UID)}
		if owner := metav1.GetControllerOf(claimed); owner != nil {
			disk.Owner = owner.Kind + "/" + string(owner.UID)
		}
		disks = append(disks, disk)
	}
	return disks
}

func (p *podLife) uidGone(s *upgradeStep, pod upgradePod) bool {
	ctx, cancel := context.WithTimeout(p.t.Context(), 10*time.Second)
	defer cancel()
	list, err := p.kube.CoreV1().Pods(podLifeNamespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		s.fail("list the pods of %s: %v", podLifeNamespace, err)
	}
	return !slices.ContainsFunc(list.Items, func(held corev1.Pod) bool { return string(held.UID) == pod.UID }) && p.podGone(s, pod)
}

func (p *podLife) rolesEnded(s *upgradeStep, issue string) {
	ctx, cancel := context.WithTimeout(p.t.Context(), 10*time.Second)
	defer cancel()
	rows, err := p.st.Pool().Query(ctx, `select token, state, locator is not null from claims where issue = $1 order by token`, issue)
	if err != nil {
		s.fail("read the claims of %s: %v", issue, err)
	}
	defer rows.Close()
	var ended []string
	for rows.Next() {
		var token, state string
		var located bool
		if err := rows.Scan(&token, &state, &located); err != nil {
			s.fail("read a claim of %s: %v", issue, err)
		}
		if (state != "queued" && state != "failed") || located {
			s.fail("role %s of %s may still run: it is %s and has a locator: %t", token, issue, state, located)
		}
		ended = append(ended, token+" "+state)
	}
	if err := rows.Err(); err != nil {
		s.fail("read the claims of %s: %v", issue, err)
	}
	if len(ended) == 0 {
		s.fail("the store holds no claim of %s, so no ended role can be read", issue)
	}
	s.note("every role of %s ended: %v", issue, ended)
}

func (p *podLife) requireAuditedDelete(s *upgradeStep, w podLifeWindow, pod upgradePod) podLifeAuditAct {
	tally := p.auditSince(s, w)
	deletes := tally.actsOn("pods", pod.Name, "delete")
	daemonActs := slices.DeleteFunc(append(tally.actsOn("sandboxes", pod.Sandbox, "patch", "delete"), tally.actsOn("pods/eviction", pod.Name, "create")...),
		func(act podLifeAuditAct) bool { return act.User != podLifeDaemonUsername })
	if len(deletes) == 0 || len(daemonActs) == 0 {
		s.fail("the API server audited no delete of pod %s (%v) or no act of the daemon's account on its Sandbox %s or eviction of the pod (%v)", pod.Name, deletes, pod.Sandbox, daemonActs)
	}
	s.note("the API server audited %d acts of %s on Sandbox %s or evictions of pod %s, and the delete of pod %s by %s at %s",
		len(daemonActs), podLifeDaemonUsername, pod.Sandbox, pod.Name, pod.Name, deletes[0].User, deletes[0].At.Format(time.RFC3339Nano))
	return deletes[0]
}

func (p *podLife) closeChild(s *upgradeStep) {
	r := p.upgradeRun
	child := r.childPod
	p.childDisks = p.podDisks(s, child)
	r.assertLocalCommit(s, child, r.report.Work["child"])
	r.assertDirtyTrackedFile(s, child)
	w := p.window()
	firstOp := r.kubePosition()
	r.board.place(r.child, record.DoneStatus, r.issue, true)
	r.publishEvent(s, r.child, "issue.closed", map[string]any{
		"key": r.child, "status": record.DoneStatus, "title": r.child, "parent": r.issue, "rank": "B",
		"labels": liveDispatchLabels(true), "last_seq": 2, "project": r.project,
		"resolved_repo": upgradeRepository.String(), "changed": []string{"status"},
	})
	s.await(time.Minute, "the child close to reach the daemon", func() (bool, string) {
		var status string
		ctx, cancel := context.WithTimeout(p.t.Context(), 10*time.Second)
		defer cancel()
		if err := r.st.Pool().QueryRow(ctx, `select dispatch_status from issues where key = $1`, r.child).Scan(&status); err != nil {
			s.fail("read the child's Dispatch status: %v", err)
		}
		return status == record.DoneStatus, status
	})
	s.await(5*time.Minute, "the closed child pod to disappear", func() (bool, string) {
		p.noRead(s, w)
		return p.uidGone(s, child), child.UID
	})
	p.rolesEnded(s, r.child)
	pods := r.livePods(s, r.issue)
	if len(pods) != 1 || pods[0].UID != r.pod1.UID {
		s.fail("the close also replaced or deleted the root pod %s: %+v", r.pod1.UID, pods)
	}
	r.requireKubeAct(s, firstOp, child)
	p.requireAuditedDelete(s, w, child)
	p.noRead(s, w)
	s.note("closed child %s: pod %s is gone from Kubernetes and its roles ended, with no workspace read", r.child, child.UID)
}

func (p *podLife) childVolume(s *upgradeStep) {
	r := p.upgradeRun
	if len(p.childDisks) == 0 {
		s.fail("the closed child pod %s had no volume claim to follow", r.childPod.UID)
	}
	for _, disk := range p.childDisks {
		if disk.Owner != "Pod/"+r.childPod.UID {
			s.fail("the child pod's volume claim %s (%s) is owned by %q, not by the pod %s", disk.Name, disk.UID, disk.Owner, r.childPod.UID)
		}
		s.await(3*time.Minute, "the closed child pod's volume claim "+disk.Name+" to go with it", func() (bool, string) {
			ctx, cancel := context.WithTimeout(p.t.Context(), 10*time.Second)
			defer cancel()
			held, err := r.kube.CoreV1().PersistentVolumeClaims(podLifeNamespace).Get(ctx, disk.Name, metav1.GetOptions{})
			if apierrors.IsNotFound(err) {
				return true, "gone"
			}
			if err != nil {
				s.fail("read volume claim %s: %v", disk.Name, err)
			}
			return string(held.UID) != disk.UID, fmt.Sprintf("claim %s (%s) deleting %t", held.Name, held.UID, held.DeletionTimestamp != nil)
		})
	}
	ctx, cancel := context.WithTimeout(p.t.Context(), 10*time.Second)
	defer cancel()
	if _, err := p.kube.CoreV1().RESTClient().Get().AbsPath("/apis/agents.x-k8s.io/v1beta1/namespaces", podLifeNamespace, "sandboxes", r.childPod.Sandbox).DoRaw(ctx); !apierrors.IsNotFound(err) {
		s.fail("the closed child's Sandbox %s still stands (%v)", r.childPod.Sandbox, err)
	}
	s.note("the child pod's volume claims %+v were owned by the pod and went with it; its Sandbox %s is deleted", p.childDisks, r.childPod.Sandbox)
}

func (p *podLife) authority(s *upgradeStep) {
	r := p.upgradeRun
	w := p.window()
	before := r.listed(r.implementer)
	for _, bearer := range []string{"", "not-the-operator-token"} {
		status, body := r.d.requestAs(http.MethodPost, api.ProjectReleaseRoute, api.ProjectReleaseRequest{Bound: "1m"}, bearer)
		if status != http.StatusForbidden {
			s.fail("an unauthorized caller started a release: POST %s with bearer %q answered %d %s", api.ProjectReleaseRoute, bearer, status, body)
		}
		s.note("POST %s with bearer %q answered %d", api.ProjectReleaseRoute, bearer, status)
	}
	p.watchNoRead(s, w, 2*upgradeTick, "the observation window after the refused releases", func() {
		if n := r.releaseRecords(s); n != 0 {
			s.fail("an unauthorized caller started a release: the store holds %d releases", n)
		}
		if p.stops(w) != 0 || r.podGone(s, r.pod1) {
			s.fail("an unauthorized caller started a release: a role was stopped or pod %s went", r.pod1.UID)
		}
	})
	after := r.listed(r.implementer)
	for _, key := range []string{"state", "session", "generation", "locator"} {
		if !reflect.DeepEqual(before[key], after[key]) {
			s.fail("an unauthorized caller started a release: the claim's %s changed from %v to %v", key, before[key], after[key])
		}
	}
}

func (p *podLife) holdTurn(s *upgradeStep) {
	r := p.upgradeRun
	r.model.let()
	s.await(time.Minute, "the implementer to be between turns", func() (bool, string) {
		role := r.listed(r.implementer)
		return role["inTurn"] == false && role["locator"] != nil, upgradeClaimLine(role)
	})
	r.report.Work["release"] = r.makeLocalCommit(s, r.pod1)
	r.dirtyTrackedFile(s, r.pod1)
	mark := r.model.last()
	r.model.enqueue(upgradeAction{kind: "verify", holdEnd: true})
	r.deliver(s, "Keep this turn open for the project release proof.")
	s.await(2*time.Minute, "the implementer to enter the turn the release meets", func() (bool, string) {
		held := r.model.holding()
		role := r.listed(r.implementer)
		return held > mark && role["inTurn"] == true && role["locator"] != nil, fmt.Sprintf("model request %d, role %s", held, upgradeClaimLine(role))
	})
}

func (p *podLife) roleProcesses(s *upgradeStep) string {
	out := p.podExec(s, p.pod1, `ps -eo pid=,comm= | awk '$2 == "legion" || $2 ~ /^omp($|-)/ {print $1, $2}'`)
	if len(strings.Split(out, "\n")) < 2 {
		s.fail("the root pod did not show a launcher and a role process: %q", out)
	}
	return out
}

func (p *podLife) dryRun(s *upgradeStep) {
	r := p.upgradeRun
	r.assertLocalCommit(s, r.pod1, r.report.Work["release"])
	r.assertDirtyTrackedFile(s, r.pod1)
	before := r.listed(r.implementer)
	processes := p.roleProcesses(s)
	if n := r.releaseRecords(s); n != 0 {
		s.fail("the fixture starts with %d release records, want none", n)
	}
	w := p.window()
	result := p.runCLI(s, true, time.Minute)
	if result.ID != 0 {
		s.fail("the dry run returned stored release %d", result.ID)
	}
	p.watchNoRead(s, w, 2*upgradeTick, "the dry run's observation window", func() {
		if p.stops(w) != 0 {
			s.fail("dry run stopped a role: the launcher or shim received a stop")
		}
		if pods := r.livePods(s, r.issue); len(pods) != 1 || pods[0].UID != r.pod1.UID {
			s.fail("dry run changed the root pod %s: %+v", r.pod1.UID, pods)
		}
		after := r.listed(r.implementer)
		for _, key := range []string{"state", "inTurn", "session", "generation", "locator", "processGone", "suspendedBy"} {
			if !reflect.DeepEqual(before[key], after[key]) {
				s.fail("dry run stopped a role or changed its claim: %s changed from %v to %v", key, before[key], after[key])
			}
		}
		if r.releaseRecords(s) != 0 {
			s.fail("dry run stored a release")
		}
	})
	if after := p.roleProcesses(s); after != processes {
		s.fail("dry run stopped a role: process IDs changed from %q to %q", processes, after)
	}
	s.note("the dry run kept pod %s, its role processes and the claim, and stored nothing", r.pod1.UID)
}

func (p *podLife) runCLI(s *upgradeStep, dryRun bool, bound time.Duration) api.ProjectReleaseResponse {
	rel := p.startCLI(s, dryRun, bound)
	return rel.wait(s, 2*time.Minute, api.ReleaseDeleted)
}

type podLifeRelease struct {
	p              *podLife
	name           string
	dryRun         bool
	stdout, stderr bytes.Buffer
	done           chan struct{}
	err            error
	window         podLifeWindow
	result         api.ProjectReleaseResponse
}

func (p *podLife) startCLI(s *upgradeStep, dryRun bool, bound time.Duration) *podLifeRelease {
	rel := &podLifeRelease{p: p, name: s.name, dryRun: dryRun, done: make(chan struct{}), window: p.window()}
	args := []string{"project", "release", "--config", p.configPath, "--operator-token-file", p.operatorTokenFile,
		"--json", "--bound", bound.String(), "--wait", (bound + 4*time.Minute).String()}
	if dryRun {
		args = append(args, "--dry-run")
	}
	cmd := exec.Command(p.cli, args...)
	cmd.Stdout = &upgradeBoundedLog{w: &rel.stdout, remaining: 1 << 20}
	cmd.Stderr = &upgradeBoundedLog{w: &rel.stderr, remaining: 1 << 20}
	if err := cmd.Start(); err != nil {
		s.fail("start legion project release: %v", err)
	}
	go func() { rel.err = cmd.Wait(); close(rel.done) }()
	p.t.Cleanup(func() { _ = cmd.Process.Kill(); <-rel.done })
	s.note("legion %s", strings.Join(args, " "))
	return rel
}

func (rel *podLifeRelease) finished() bool {
	select {
	case <-rel.done:
		return true
	default:
		return false
	}
}

func (rel *podLifeRelease) wait(s *upgradeStep, within time.Duration, outcome api.ReleaseOutcome) api.ProjectReleaseResponse {
	select {
	case <-rel.done:
	case <-time.After(within):
		s.fail("legion project release did not answer within %s: %.2048s", within, rel.stderr.Bytes())
	}
	if err := os.WriteFile(filepath.Join(rel.p.evidence, rel.name+".json"), rel.stdout.Bytes(), 0o600); err != nil {
		s.fail("save the release's answer: %v", err)
	}
	if rel.err != nil && !rel.onlyLeft(outcome) {
		s.fail("legion project release (dry run %t): %v: %.4096s", rel.dryRun, rel.err, rel.stderr.Bytes())
	}
	if err := json.Unmarshal(rel.stdout.Bytes(), &rel.result); err != nil || rel.result.DryRun != rel.dryRun {
		s.fail("decode the release's answer (dry run %t): %v: %.4096s", rel.dryRun, err, rel.stdout.Bytes())
	}
	if !slices.ContainsFunc(rel.result.Result.Sandboxes, func(line api.ReleasedSandbox) bool {
		return line.Issue == rel.p.issue && line.Outcome == outcome
	}) {
		s.fail("the release's answer does not name the pod of %s %s: %.4096s", rel.p.issue, outcome, rel.stdout.Bytes())
	}
	return rel.result
}

func (rel *podLifeRelease) onlyLeft(outcome api.ReleaseOutcome) bool {
	var exit *exec.ExitError
	stderr := rel.stderr.String()
	return outcome == api.ReleaseLeft && errors.As(rel.err, &exit) && exit.ExitCode() == 1 &&
		strings.Contains(stderr, "move nothing while one stands") && !strings.Contains(stderr, "stopped short") && !strings.Contains(stderr, "was ended by")
}

func (p *podLife) readRelease(s *upgradeStep) api.ProjectReleaseResponse {
	status, body := p.d.request(http.MethodGet, api.ProjectReleaseRoute, nil, true)
	var view api.ProjectReleaseResponse
	if status != http.StatusOK || json.Unmarshal(body, &view) != nil {
		s.fail("read the project release: %d %s", status, body)
	}
	return view
}

func (p *podLife) active(s *upgradeStep, activity string) (bool, string) {
	r := p.upgradeRun
	if activity == "running turn" {
		role := r.listed(r.implementer)
		return r.model.holding() != 0 && role["inTurn"] == true, upgradeClaimLine(role)
	}
	c := r.storedWorker(s)
	return r.listed(r.implementer)["inTurn"] == false && c.ActivityBackground && !c.ActivityAt.Before(c.LastTurnStart),
		fmt.Sprintf("background %t at %s, turn since %s", c.ActivityBackground, c.ActivityAt, c.LastTurnStart)
}

func (p *podLife) releaseHolds(s *upgradeStep, activity string, bound, hold time.Duration) {
	r := p.upgradeRun
	if ok, read := p.active(s, activity); !ok {
		s.fail("the %s is not running before the release: %s", activity, read)
	}
	p.release = p.startCLI(s, false, bound)
	w := p.release.window
	s.await(time.Minute, "the release to record itself", func() (bool, string) {
		n := r.releaseRecords(s)
		return n == 1, fmt.Sprintf("%d releases", n)
	})
	view := p.readRelease(s)
	until := view.BoundAt.Add(-10 * time.Second)
	if hold > 0 {
		until = time.Now().Add(hold)
	}
	s.note("release %d started at %s with its bound at %s; the %s runs", view.ID, view.StartedAt.Format(time.RFC3339Nano),
		view.BoundAt.Format(time.RFC3339Nano), activity)
	acted := "the release acted while the " + activity + " ran inside its bound"
	p.watchNoRead(s, w, time.Until(until), "the release's wait inside its bound", func() {
		if !time.Now().Before(until) {
			return
		}
		if n := p.stops(w); n != 0 {
			s.fail("%s: it sent %d stops", acted, n)
		}
		if r.podGone(s, r.pod1) {
			s.fail("%s: pod %s went", acted, r.pod1.UID)
		}
		if p.release.finished() {
			s.fail("%s: it finished", acted)
		}
		if ok, read := p.active(s, activity); !ok {
			s.fail("the %s ended inside the bound before the release could be seen waiting: %s", activity, read)
		}
	})
	s.note("until %s, inside the bound, the release sent no stop, pod %s stayed and the %s ran", time.Now().UTC().Format(time.RFC3339Nano), r.pod1.UID, activity)
}

func (p *podLife) actsAtTheBound(s *upgradeStep) {
	r := p.upgradeRun
	defer r.model.let()
	view := p.readRelease(s)
	w := p.release.window
	s.await(time.Until(view.BoundAt)+2*time.Minute, "the release to stop the role at its bound", func() (bool, string) {
		return p.stops(w) != 0, fmt.Sprintf("%d stops", p.stops(w))
	})
	s.await(2*time.Minute, "the released pod "+r.pod1.UID+" to disappear from Kubernetes", func() (bool, string) {
		return p.uidGone(s, r.pod1), r.pod1.UID
	})
	result := p.release.wait(s, 3*time.Minute, api.ReleaseDeleted)
	if result.ID == 0 || result.FinishedAt == nil || r.releaseRecords(s) != 1 {
		s.fail("the release did not finish and record one release: id %d, finished %v", result.ID, result.FinishedAt)
	}
	if !slices.ContainsFunc(result.Result.Claims, func(c api.ReleasedClaim) bool {
		return c.Token == r.implementer && c.Ended == api.ReleasedClaimStopped
	}) {
		s.fail("the release did not record a stop of %s: %+v", r.implementer, result.Result.Claims)
	}
	deleted := p.requireAuditedDelete(s, w, r.pod1)
	if deleted.At.Before(view.BoundAt) {
		s.fail("the release deleted pod %s at %s, before its bound %s, while the activity ran", r.pod1.UID, deleted.At, view.BoundAt)
	}
	p.releaseEndedRole(s, view.StartedAt, deleted)
	p.noRead(s, w)
	s.note("release %d stopped the role and deleted pod %s at %s, past its bound %s; Dispatch asks created %d, workspace notices %d",
		result.ID, r.pod1.UID, deleted.At.Format(time.RFC3339Nano), view.BoundAt.Format(time.RFC3339Nano),
		r.dispatchCalls.count("ask-create"), r.notifications.count("consent"))
}

func (p *podLife) startWriter(s *upgradeStep) {
	r := p.upgradeRun
	r.model.let()
	s.await(time.Minute, "the implementer to be between turns", func() (bool, string) {
		role := r.listed(r.implementer)
		return role["inTurn"] == false && role["locator"] != nil, upgradeClaimLine(role)
	})
	r.model.enqueue(upgradeAction{kind: "writer"})
	r.deliver(s, "Start the background writer for the project release proof.")
	s.await(3*time.Minute, "the writer the turn started to be reported running after the turn", func() (bool, string) {
		c := r.storedWorker(s)
		return r.listed(r.implementer)["inTurn"] == false && c.ActivityBackground && slices.Contains(c.ActivityKinds, "async-job") &&
			!c.ActivityAt.Before(c.LastTurnStart), fmt.Sprintf("background %t kinds %v at %s after turn start %s", c.ActivityBackground, c.ActivityKinds, c.ActivityAt, c.LastTurnStart)
	})
	p.heartbeat = r.podExec(s, r.pod1, `cat `+upgradeWriterHeartbeat)
	s.await(30*time.Second, "the writer's heartbeat to move", func() (bool, string) {
		now := r.podExec(s, r.pod1, `cat `+upgradeWriterHeartbeat)
		return now != p.heartbeat, fmt.Sprintf("%d bytes", len(now))
	})
}

func (p *podLife) recordAct(s *upgradeStep, act runtime.RecordedAct, podUID, why string, own ...podLifeOwnStart) store.PodReplacement {
	var record any = replacementRecord{Claim: p.implementer, Why: why}
	if len(own) != 0 {
		record = podLifeOwnRecord{Claim: p.implementer, Generation: own[0].Generation, Start: own[0].Start, Why: why}
	}
	encoded, err := json.Marshal(record)
	if err != nil {
		s.fail("encode the act's record: %v", err)
	}
	recorded := store.PodReplacement{Operation: uuid.NewString(), Issue: p.issue, PodUID: podUID, Act: act, Record: encoded}
	ctx, cancel := context.WithTimeout(p.t.Context(), 10*time.Second)
	defer cancel()
	if err := p.st.RecordPodReplacement(ctx, p.ptoken, recorded); err != nil {
		s.fail("record the act %+v: %v", act, err)
	}
	s.note("recorded act %s on %s %s (pod %s): %s", recorded.Operation, act.Takes, act.Target, podUID, encoded)
	return recorded
}

func (p *podLife) recordActs(s *upgradeStep) {
	r := p.upgradeRun
	if p.release == nil || p.release.finished() || r.podGone(s, r.pod1) {
		s.fail("the release is not waiting over pod %s", r.pod1.UID)
	}
	stale := uuid.NewString()
	p.acts.Stale = p.recordAct(s, runtime.PodAct(stale), stale, "the pod-lifecycle proof's act on a pod UID that the issue's Sandbox does not run")
	p.acts.Current = p.recordAct(s, runtime.PodAct(r.pod1.UID), r.pod1.UID, "the pod-lifecycle proof's act on the issue's current pod")
	p.settleDone = make(chan struct{})
	go p.watchSettle()
}

func (p *podLife) standing(ctx context.Context) (current, stale bool, err error) {
	rows, err := p.st.PodReplacements(ctx, p.ptoken)
	if err != nil {
		return false, false, err
	}
	for _, held := range rows {
		current = current || held.Operation == p.acts.Current.Operation
		stale = stale || held.Operation == p.acts.Stale.Operation
	}
	return current, stale, nil
}

func (p *podLife) watchSettle() {
	defer close(p.settleDone)
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	for {
		finished := p.release.finished()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		current, stale, err := p.standing(ctx)
		cancel()
		if err == nil && !current {
			p.settle = podLifeSettleSeen{CurrentGoneAt: time.Now().UTC(), StaleThen: stale, FinishedThen: finished}
			return
		}
		if finished {
			return
		}
		select {
		case <-p.t.Context().Done():
			return
		case <-tick.C:
		}
	}
}

func (p *podLife) settledByUID(s *upgradeStep) {
	select {
	case <-p.settleDone:
	case <-time.After(time.Minute):
		s.fail("the watch of the recorded acts did not end after the release")
	}
	if p.settle.CurrentGoneAt.IsZero() || p.settle.FinishedThen {
		s.fail("the release's settle did not forget the record %s of the act on the current pod %s before it finished, so it read no recorded act: %+v",
			p.acts.Current.Operation, p.acts.Current.PodUID, p.settle)
	}
	if !p.settle.StaleThen {
		s.fail("the release's settle took the stale pod UID %s for the current pod and forgot its record %s as one that took nothing",
			p.acts.Stale.PodUID, p.acts.Stale.Operation)
	}
	forgot := map[string]bool{}
	for _, line := range p.logged(s, p.currentBoot(), podLifeForgotLine) {
		if op, _ := line["operation"].(string); op != "" {
			forgot[op] = true
		}
	}
	if !forgot[p.acts.Current.Operation] || forgot[p.acts.Stale.Operation] {
		s.fail("the release's settle took the stale pod UID %s for the current pod: the records it says it forgot are %v", p.acts.Stale.PodUID, forgot)
	}
	s.note("while the release was unfinished, at %s, it forgot the record of the act on current pod %s and kept the one on stale UID %s",
		p.settle.CurrentGoneAt.Format(time.RFC3339Nano), p.acts.Current.PodUID, p.acts.Stale.PodUID)
}

func (p *podLife) writerEnds(s *upgradeStep) {
	r := p.upgradeRun
	view := p.readRelease(s)
	w := p.release.window
	stopped := time.Now().UTC()
	r.podExec(s, r.pod1, `touch `+upgradeWriterStop)
	s.await(time.Until(view.BoundAt)+time.Minute, "the release to stop the role once the writer stopped", func() (bool, string) {
		return p.stops(w) != 0, fmt.Sprintf("%d stops", p.stops(w))
	})
	s.await(2*time.Minute, "the released pod "+r.pod1.UID+" to disappear from Kubernetes", func() (bool, string) {
		return p.uidGone(s, r.pod1), r.pod1.UID
	})
	result := p.release.wait(s, 3*time.Minute, api.ReleaseDeleted)
	if result.ID == 0 || result.FinishedAt == nil {
		s.fail("the release did not finish: %+v", result)
	}
	deleted := p.requireAuditedDelete(s, w, r.pod1)
	p.releaseEndedRole(s, view.StartedAt, deleted)
	if deleted.At.Before(stopped) || !deleted.At.Before(view.BoundAt) {
		s.fail("the release deleted pod %s at %s, want after the writer stopped at %s and before the bound %s", r.pod1.UID, deleted.At, stopped, view.BoundAt)
	}
	p.noRead(s, w)
	s.note("the writer stopped at %s; the release deleted pod %s at %s, before its bound %s", stopped.Format(time.RFC3339Nano), r.pod1.UID,
		deleted.At.Format(time.RFC3339Nano), view.BoundAt.Format(time.RFC3339Nano))
}

func (p *podLife) sandboxUID(name string) string {
	return strings.TrimSpace(p.kubectl(p.t, nil, "-n", podLifeNamespace, "get", "sandboxes.agents.x-k8s.io", name, "-o", "jsonpath={.metadata.uid}"))
}

func (p *podLife) kubeOpsSince(first int) []upgradeKubeOperation {
	p.kubeMu.Lock()
	defer p.kubeMu.Unlock()
	return slices.Clone(p.kubeOperations[first:])
}

func (p *podLife) suspendedSince(first int, sandbox string) bool {
	return slices.ContainsFunc(p.kubeOpsSince(first), func(op upgradeKubeOperation) bool {
		return op.Action == "suspend" && strings.HasSuffix(op.Path, "/sandboxes/"+sandbox) && op.Status >= 200 && op.Status < 300
	})
}

func (p *podLife) releaseLine(view api.ProjectReleaseResponse) api.ReleasedSandbox {
	for _, held := range view.Result.Sandboxes {
		if held.Issue == p.issue {
			return held
		}
	}
	return api.ReleasedSandbox{}
}

func (p *podLife) leavesUnsettled(s *upgradeStep) {
	r := p.upgradeRun
	if ok, read := p.active(s, "running turn"); !ok {
		s.fail("the running turn is not open before the release: %s", read)
	}
	p.release = p.startCLI(s, false, 3*time.Minute)
	w := p.release.window
	firstOp := r.kubePosition()
	s.await(time.Minute, "the release to record itself", func() (bool, string) {
		n := r.releaseRecords(s)
		return n == 1, fmt.Sprintf("%d releases", n)
	})
	sandbox := p.sandboxUID(r.pod1.Sandbox)
	p.acts.Uncertain = p.recordAct(s, runtime.VolumeAct(sandbox), r.pod1.UID, "the pod-lifecycle proof's act on the volume of the issue's Sandbox")
	release := func() error {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		return exec.CommandContext(ctx, "kubectl", "--kubeconfig", p.kubeconfig, "--context", p.kubeContext, "-n", podLifeNamespace,
			"patch", "pod", r.pod1.Name, "--type=json", "-p", `[{"op":"remove","path":"/metadata/finalizers"}]`).Run()
	}
	p.kubectl(p.t, nil, "-n", podLifeNamespace, "patch", "pod", r.pod1.Name, "--type=merge",
		"-p", `{"metadata":{"finalizers":["`+podLifeHoldFinalizer+`"]}}`)
	p.t.Cleanup(func() { _ = release() })
	p.kubectl(p.t, nil, "-n", podLifeNamespace, "delete", "pod", r.pod1.Name, "--wait=false")
	s.note("pod %s is held deleting by the finalizer %s, so the act on the volume of its Sandbox %s (%s) cannot be read as made or not made",
		r.pod1.UID, podLifeHoldFinalizer, r.pod1.Sandbox, sandbox)
	s.await(4*time.Minute, "the release to judge the pod over the act it cannot read", func() (bool, string) {
		p.noRead(s, w)
		line := p.releaseLine(p.readRelease(s))
		suspended := p.suspendedSince(firstOp, r.pod1.Sandbox)
		return line.Outcome != api.ReleaseWaiting && line.Outcome != "" || suspended, fmt.Sprintf("%+v, suspended %t", line, suspended)
	})
	if err := release(); err != nil {
		s.fail("remove the finalizer of pod %s: %v", r.pod1.UID, err)
	}
	result := p.release.wait(s, 4*time.Minute, p.releaseLine(p.readRelease(s)).Outcome)
	line := p.releaseLine(result)
	unsettled := "the runtime cannot say whether the recorded replacement " + p.acts.Uncertain.Operation
	if line.Outcome != api.ReleaseLeft || !strings.Contains(line.Reason, unsettled) {
		s.fail("the release deleted the pod over an act it could not settle: its line is %+v, want it left saying %q", line, unsettled)
	}
	if p.suspendedSince(firstOp, r.pod1.Sandbox) {
		s.fail("the release deleted the pod over an act it could not settle: it suspended Sandbox %s", r.pod1.Sandbox)
	}
	tally := p.auditSince(s, w)
	if acts := slices.DeleteFunc(tally.actsOn("sandboxes", r.pod1.Sandbox, "delete", "patch"), func(act podLifeAuditAct) bool {
		return act.User != podLifeDaemonUsername
	}); len(acts) != 0 {
		s.fail("the release deleted the pod over an act it could not settle: the API server audited the daemon's acts on Sandbox %s: %+v", r.pod1.Sandbox, acts)
	}
	if got := p.sandboxUID(r.pod1.Sandbox); got != sandbox {
		s.fail("the release deleted the pod over an act it could not settle: Sandbox %s is %q, want %s", r.pod1.Sandbox, got, sandbox)
	}
	p.noRead(s, w)
	s.note("release %d left Sandbox %s, which the API server shows no act of the daemon on: %s", result.ID, r.pod1.Sandbox, line.Reason)
}

func (p *podLife) storedRelease(s *upgradeStep) (count, finished int) {
	ctx, cancel := context.WithTimeout(p.t.Context(), 10*time.Second)
	defer cancel()
	if err := p.st.Pool().QueryRow(ctx, `select count(*), count(finished_at) from project_releases where project = $1`, p.ptoken).Scan(&count, &finished); err != nil {
		s.fail("read the stored releases: %v", err)
	}
	return count, finished
}

func (p *podLife) stopMidRelease(s *upgradeStep) {
	r := p.upgradeRun
	if ok, read := p.active(s, "running turn"); !ok {
		s.fail("the first turn is not open before the release: %s", read)
	}
	p.release = p.startCLI(s, false, 6*time.Minute)
	s.await(time.Minute, "the release to record its acts", func() (bool, string) {
		if r.releaseRecords(s) == 0 {
			return false, "no release"
		}
		line := p.releaseLine(p.readRelease(s))
		return line.Issue == r.issue, fmt.Sprintf("%+v", line)
	})
	view := p.readRelease(s)
	if view.FinishedAt != nil || r.podGone(s, r.pod1) {
		s.fail("the release finished or took pod %s before the daemon stopped: %+v", r.pod1.UID, view)
	}
	r.d.stop()
	if count, finished := p.storedRelease(s); count != 1 || finished != 0 || r.podGone(s, r.pod1) {
		s.fail("the store holds %d releases, %d finished, or pod %s went as the daemon stopped", count, finished, r.pod1.UID)
	}
	s.note("the daemon stopped with release %d recorded and unfinished, and pod %s live", view.ID, r.pod1.UID)
}

func (p *podLife) continuesOnce(s *upgradeStep) {
	r := p.upgradeRun
	w := p.window()
	r.boot(s, r.images[0])
	boot := p.currentBoot()
	s.await(5*time.Minute, "the restarted daemon to hold the open turn", func() (bool, string) {
		role := r.listed(r.implementer)
		return role["inTurn"] == true && r.model.holding() != 0, upgradeClaimLine(role)
	})
	letAt := time.Now().UTC()
	r.model.let()
	s.await(4*time.Minute, "the release to finish after the restart", func() (bool, string) {
		p.noRead(s, w)
		_, finished := p.storedRelease(s)
		return finished != 0, fmt.Sprintf("%d finished", finished)
	})
	s.await(2*time.Minute, "the released pod "+r.pod1.UID+" to disappear from Kubernetes", func() (bool, string) {
		return p.uidGone(s, r.pod1), r.pod1.UID
	})
	p.watchNoRead(s, w, 3*upgradeTick, "the observation window for a second finish", nil)
	deleted := p.requireAuditedDelete(s, w, r.pod1)
	p.releaseEndedRole(s, letAt, deleted)
	if deleted.At.Before(letAt) {
		s.fail("the release deleted pod %s at %s, before the turn ended at %s", r.pod1.UID, deleted.At, letAt)
	}
	var counts podLifeReleaseCounts
	counts.Rows, counts.Finished = p.storedRelease(s)
	ctx, cancel := context.WithTimeout(p.t.Context(), 10*time.Second)
	defer cancel()
	if err := r.st.Pool().QueryRow(ctx, `select (select count(*) from processed_events where source = 'release-completed'
			and event_id in (select project || ':' || id::text from project_releases where project = $2)),
		(select count(*) from outbox where kind = $1 and payload->>'project' = $2)`,
		string(record.OutboxKindReleaseCompleted), p.ptoken).Scan(&counts.AppliedCompletions, &counts.PendingCompletions); err != nil {
		s.fail("count the release completions: %v", err)
	}
	counts.Completed = len(p.logged(s, boot, "project release: completed"))
	counts.RefusedFinish = len(p.logged(s, boot, "project release: record the release finished; the store holds no unfinished release of its id, so the finish is not written again"))
	for _, line := range p.logged(s, boot, "project release: deleted an issue pod") {
		if line["sandbox"] == r.pod1.Sandbox {
			counts.Deleted++
		}
	}
	for _, line := range p.logged(s, boot, "project release: left an issue pod and its disk") {
		if line["sandbox"] == r.pod1.Sandbox {
			counts.Left++
		}
	}
	tally := p.auditSince(s, w)
	counts.SandboxDeletes = len(slices.DeleteFunc(tally.actsOn("sandboxes", r.pod1.Sandbox, "delete"), func(act podLifeAuditAct) bool {
		return act.User != podLifeDaemonUsername
	}))
	if err := counts.onceError(); err != nil {
		s.fail("%v", err)
	}
	s.note("with no new release command, the boot continued the release, which deleted pod %s at %s, after the turn ended at %s, and finished once: %+v",
		r.pod1.UID, deleted.At.Format(time.RFC3339Nano), letAt.Format(time.RFC3339Nano), counts)
}

const (
	podLifeSessionEndedLine = "supervise: the claim's session ended; the claim is queued with its session kept"
	podLifeReleaseStartLine = "workflow: the project release starts a queued claim that owns its issue's phase"
)

func (p *podLife) releaseEndedRole(s *upgradeStep, after time.Time, deleted podLifeAuditAct) {
	r := p.upgradeRun
	boot := p.currentBoot()
	var ended time.Time
	for _, line := range p.logged(s, boot, podLifeSessionEndedLine) {
		at, err := time.Parse(time.RFC3339Nano, fmt.Sprint(line["time"]))
		if err == nil && line["claim"] == string(r.implementer) && !at.Before(after) {
			ended = at
			break
		}
	}
	if ended.IsZero() {
		s.fail("the release did not end role %s: %s logs no end of its session since %s", r.implementer, boot, after.Format(time.RFC3339Nano))
	}
	if deleted.At.Before(ended) {
		s.fail("the release deleted pod %s at %s, before role %s ended at %s", r.pod1.UID, deleted.At.Format(time.RFC3339Nano), r.implementer,
			ended.Format(time.RFC3339Nano))
	}
	s.note("role %s ended at %s, before the delete of pod %s at %s; the release's completion then started %d queued claims of the issue's phase again",
		r.implementer, ended.Format(time.RFC3339Nano), r.pod1.UID, deleted.At.Format(time.RFC3339Nano), len(p.logged(s, boot, podLifeReleaseStartLine)))
}
