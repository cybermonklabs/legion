//go:build e2e

package sandbox

import (
	"context"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/rolestart"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func (r *liveRig) checkRootReady() error {
	if err := r.startRuntimeOnce(); err != nil {
		return err
	}
	cache := CacheSandboxName(r.env.project, r.env.repo)
	if _, found := r.rt.RepositoryCache(r.env.repo); found {
		return fmt.Errorf("the repository cache %s exists before the run's first issue pod launched", cache)
	}
	if err := r.recordSandbox(cache); err != nil {
		return err
	}
	r.cacheRepository(r.env.repo)
	root := r.claim("root")
	since := time.Now()
	loc, err := r.spawn(root, true)
	if err != nil {
		return err
	}
	note("runtime", "Spawn(%s) returned incarnation %s", root.token, loc.Incarnation)
	reg, err := r.awaitRunning(root, since)
	if err != nil {
		return err
	}
	name := SandboxName(root.token)
	pod, err := r.getPod(name)
	if err != nil {
		return err
	}
	if string(pod.UID) != loc.Sandbox.PodUID {
		return fmt.Errorf("pod %s is uid %s, the launch returned pod uid %s in %s", name, pod.UID, loc.Sandbox.PodUID, loc.Incarnation)
	}
	note("runtime", "Sandbox %s Ready=True; pod uid %s, container %s and generation form returned incarnation %s", name, pod.UID, loc.Sandbox.Container, loc.Incarnation)
	log, err := r.initLog(name)
	if err != nil {
		return err
	}
	dir, _ := workspace.Location(TreeRoot, r.env.repo, root.issue)
	want := "workspace-init: " + dir.Dir + " on " + dir.Bookmark
	if !strings.Contains(log, want) {
		return fmt.Errorf("the init log (pods/log) lacks %q: %s", want, strings.TrimSpace(log))
	}
	note("runtime", "init log (pods/log): %q", want)
	if reg.gen != 1 || reg.hash != tokenHash(root.bootToken) {
		return fmt.Errorf("registered at generation %d with token hash %s, want generation 1 with %s", reg.gen, short(reg.hash), short(tokenHash(root.bootToken)))
	}
	note("harness", "hello registered %s at generation 1, token sha256 %s… (the generation-1 token's)", root.token, reg.hash[:12])
	if _, found := r.rt.RepositoryCache(r.env.repo); !found {
		return fmt.Errorf("the root's launch made no repository cache of %s", r.env.repo)
	}
	if err := r.assertCacheFed(root); err != nil {
		return err
	}
	note("runtime", "the root's launch made the repository cache %s, and workspace-init filled the root's clone from it", cache)
	return nil
}

func (r *liveRig) checkGVisor() error {
	root := r.claim("root")
	if err := r.ensureRunning(root); err != nil {
		return err
	}
	kernel, err := r.execPod(root, "uname", "-r")
	if err != nil {
		return err
	}
	name := SandboxName(root.token)
	class, err := r.kubectl("get", "pod", name, "-o", "jsonpath={.spec.runtimeClassName}")
	if err != nil {
		return err
	}
	nodeName, err := r.kubectl("get", "pod", name, "-o", "jsonpath={.spec.nodeName}")
	if err != nil {
		return err
	}
	host, err := r.kubectl("get", "node", nodeName, "-o", "jsonpath={.status.nodeInfo.kernelVersion}")
	if err != nil {
		return err
	}
	note("operator", "exec %s -- uname -r: %s; node %s's kernel: %s", name, kernel, nodeName, host)
	note("operator", "pod %s .spec.runtimeClassName: %s", name, class)
	switch {
	case class != gvisor:
		return fmt.Errorf("runtimeClassName is %q, want %s", class, gvisor)
	case !strings.HasSuffix(kernel, "-gvisor"):
		return fmt.Errorf("uname -r in the pod is %q, not gVisor's emulated kernel (…-gvisor)", kernel)
	case kernel == host:
		return fmt.Errorf("the pod reports the node's own kernel %s", host)
	}
	return nil
}

func (r *liveRig) checkResources() error {
	root := r.claim("root")
	if err := r.ensureRunning(root); err != nil {
		return err
	}
	name := SandboxName(root.token)
	pod, err := r.getPod(name)
	if err != nil {
		return err
	}
	want := r.liveResources().Issue
	byContainer := map[string]corev1.ResourceRequirements{runtime.IssuePodContainer: want}
	if err := guaranteedPod(pod, byContainer, &want, resource.Quantity{}, r.gkeEphemeralStorageClamped(), r.gke()); err != nil {
		return fmt.Errorf("pod %s: %w", name, err)
	}
	var cpuSum, memorySum resource.Quantity
	for _, c := range slices.Concat(pod.Spec.InitContainers, pod.Spec.Containers) {
		note("runtime", "container %s: cpu %s, memory %s, request = limit; ephemeral-storage %s under a limit of %s, the issue pod's reservation", c.Name, c.Resources.Limits.Cpu().String(), c.Resources.Limits.Memory().String(), c.Resources.Requests.StorageEphemeral().String(), c.Resources.Limits.StorageEphemeral().String())
	}
	for _, c := range pod.Spec.Containers {
		cpuSum.Add(*c.Resources.Limits.Cpu())
		memorySum.Add(*c.Resources.Limits.Memory())
	}
	note("operator", "pod %s: qosClass %s, no affinity but GKE Autopilot's own extended-duration one under LEGION_E2E_PLATFORM=gke-autopilot; one container carrying runtime.kubernetes.resources.issue", name, pod.Status.QOSClass)

	wantCPUs := max(2, int(math.Ceil(cpuSum.AsApproximateFloat64())))
	wantMemory := memorySum.AsApproximateFloat64()

	var memTotalKB int64
	checkMemory := func() error {
		meminfo, err := r.execPod(root, "sh", "-c", "grep '^MemTotal:' /proc/meminfo")
		if err != nil {
			return err
		}
		fields := strings.Fields(meminfo)
		if len(fields) != 3 || fields[2] != "kB" {
			return fmt.Errorf("/proc/meminfo's MemTotal line is %q, want `MemTotal: <n> kB`", meminfo)
		}
		memTotalKB, err = strconv.ParseInt(fields[1], 10, 64)
		if err != nil {
			return fmt.Errorf("/proc/meminfo's MemTotal %q is not a number", fields[1])
		}
		if memTotal := float64(memTotalKB) * 1024; math.Abs(memTotal-wantMemory) > 0.03*wantMemory {
			return fmt.Errorf("MemTotal in the pod is %d kB (%.2f GiB), not within 3%% of the containers' summed memory limits %s, the pod cgroup's limit as gVisor sizes the sandbox", memTotalKB, memTotal/(1<<30), memorySum.String())
		}
		return nil
	}

	if r.gke() {
		quotaOut, err := r.execPod(root, "cat", "/sys/fs/cgroup/cpu/cpu.cfs_quota_us")
		if err != nil {
			return err
		}
		periodOut, err := r.execPod(root, "cat", "/sys/fs/cgroup/cpu/cpu.cfs_period_us")
		if err != nil {
			return err
		}
		quota, err := strconv.ParseFloat(strings.TrimSpace(quotaOut), 64)
		if err != nil {
			return fmt.Errorf("cpu.cfs_quota_us printed %q, not a number", quotaOut)
		}
		period, err := strconv.ParseFloat(strings.TrimSpace(periodOut), 64)
		if err != nil || period <= 0 {
			return fmt.Errorf("cpu.cfs_period_us printed %q, not a positive number", periodOut)
		}
		gotCPUs, wantCPUFloat := quota/period, cpuSum.AsApproximateFloat64()
		if math.Abs(gotCPUs-wantCPUFloat) > 0.01 {
			return fmt.Errorf("the pod's cgroup cpu quota is %.3f cores (cfs_quota_us=%s, cfs_period_us=%s), not the containers' summed cpu limits %s", gotCPUs, strings.TrimSpace(quotaOut), strings.TrimSpace(periodOut), cpuSum.String())
		}
		if err := checkMemory(); err != nil {
			return err
		}
		nprocOut, nprocErr := r.execPod(root, "nproc")
		if nprocErr != nil {
			nprocOut = fmt.Sprintf("(exec failed: %v)", nprocErr)
		}
		note("operator", "pod cgroup cpu quota %.3f cores (cfs_quota_us=%s/cfs_period_us=%s) matches the containers' summed cpu limits %s; nproc reports %s, not asserted (a sandboxed pod on GKE Autopilot's container-optimized compute platform reads 2 whatever it reserves); MemTotal %d kB, within 3%% of the summed memory limits %s",
			gotCPUs, strings.TrimSpace(quotaOut), strings.TrimSpace(periodOut), cpuSum.String(), strings.TrimSpace(nprocOut), memTotalKB, memorySum.String())
		return nil
	}

	nprocOut, err := r.execPod(root, "nproc")
	if err != nil {
		return err
	}
	cpus, err := strconv.Atoi(strings.TrimSpace(nprocOut))
	if err != nil {
		return fmt.Errorf("nproc in the pod printed %q, not a number", nprocOut)
	}
	if cpus != wantCPUs {
		return fmt.Errorf("nproc in the pod is %d, want max(2, ceil(%s cpu)) = %d, the pod cgroup's quota as gVisor sizes the sandbox", cpus, cpuSum.String(), wantCPUs)
	}
	if err := checkMemory(); err != nil {
		return err
	}
	note("operator", "exec %s -- nproc: %d = max(2, ceil(%s)); MemTotal %d kB, within 3%% of the summed memory limits %s", name, cpus, cpuSum.String(), memTotalKB, memorySum.String())
	return nil
}

func (r *liveRig) gvisorCPUFloor() resource.Quantity {
	if r.env.runtimeIdentityKind == "kubernetes-service-account" {
		return resource.MustParse("500m")
	}
	return resource.Quantity{}
}

func (r *liveRig) gke() bool {
	return r.env.platform == "gke-autopilot"
}

func (r *liveRig) gkeEphemeralStorageClamped() bool {
	return r.gke()
}

func isGKEExtendedDurationAffinity(a *corev1.Affinity) bool {
	if a == nil || a.PodAffinity != nil || a.PodAntiAffinity != nil || a.NodeAffinity == nil {
		return false
	}
	na := a.NodeAffinity
	if len(na.PreferredDuringSchedulingIgnoredDuringExecution) != 0 || na.RequiredDuringSchedulingIgnoredDuringExecution == nil {
		return false
	}
	terms := na.RequiredDuringSchedulingIgnoredDuringExecution.NodeSelectorTerms
	if len(terms) != 1 || len(terms[0].MatchFields) != 0 || len(terms[0].MatchExpressions) != 1 {
		return false
	}
	expr := terms[0].MatchExpressions[0]
	if expr.Key != "cloud.google.com/extended-duration-pods" {
		return false
	}
	switch expr.Operator {
	case corev1.NodeSelectorOpIn:
		return len(expr.Values) > 0
	case corev1.NodeSelectorOpExists:
		return len(expr.Values) == 0
	default:
		return false
	}
}

func guaranteedPod(pod *corev1.Pod, want map[string]corev1.ResourceRequirements, init *corev1.ResourceRequirements, cpuFloor resource.Quantity, ephemeralStorageClamped, extendedDurationAffinity bool) error {
	if pod.Spec.Affinity != nil && !(extendedDurationAffinity && isGKEExtendedDurationAffinity(pod.Spec.Affinity)) {
		return fmt.Errorf("carries an affinity, which no Legion pod asks for: %+v", pod.Spec.Affinity)
	}
	if pod.Status.QOSClass != corev1.PodQOSGuaranteed {
		return fmt.Errorf("is %q, want %s", pod.Status.QOSClass, corev1.PodQOSGuaranteed)
	}
	check := func(c corev1.Container, expected corev1.ResourceRequirements, source string) error {
		for _, resourceName := range []corev1.ResourceName{corev1.ResourceCPU, corev1.ResourceMemory} {
			request, limit := c.Resources.Requests[resourceName], c.Resources.Limits[resourceName]
			reserved := expected.Requests[resourceName]
			if resourceName == corev1.ResourceCPU && reserved.Cmp(cpuFloor) < 0 {
				reserved = cpuFloor
			}
			if request.IsZero() || limit.IsZero() {
				return fmt.Errorf("container %s reserves no %s: requests %v, limits %v", c.Name, resourceName, c.Resources.Requests, c.Resources.Limits)
			}
			if request.Cmp(limit) != 0 {
				return fmt.Errorf("container %s requests %s %s but is limited to %s; this run configures request = limit", c.Name, resourceName, request.String(), limit.String())
			}
			if request.Cmp(reserved) != 0 {
				return fmt.Errorf("container %s reserves %s %s, not the %s configured for %s", c.Name, resourceName, request.String(), reserved.String(), source)
			}
		}
		request, limit := c.Resources.Requests[corev1.ResourceEphemeralStorage], c.Resources.Limits[corev1.ResourceEphemeralStorage]
		wantRequest, wantLimit := expected.Requests[corev1.ResourceEphemeralStorage], expected.Limits[corev1.ResourceEphemeralStorage]
		if ephemeralStorageClamped {
			wantLimit = wantRequest
		}
		switch {
		case request.IsZero() || limit.IsZero():
			return fmt.Errorf("container %s bounds no ephemeral-storage: requests %v, limits %v", c.Name, c.Resources.Requests, c.Resources.Limits)
		case request.Cmp(limit) > 0:
			return fmt.Errorf("container %s requests ephemeral-storage %s past its limit %s", c.Name, request.String(), limit.String())
		case request.Cmp(wantRequest) != 0 || limit.Cmp(wantLimit) != 0:
			return fmt.Errorf("container %s bounds ephemeral-storage at %s under a limit of %s, not the %s under %s configured for %s", c.Name, request.String(), limit.String(), wantRequest.String(), wantLimit.String(), source)
		}
		return nil
	}
	for _, c := range pod.Spec.InitContainers {
		if init == nil {
			return fmt.Errorf("init container %s: the pod is expected to run none", c.Name)
		}
		if err := check(c, *init, "the launching role"); err != nil {
			return fmt.Errorf("init container: %w", err)
		}
	}
	for _, c := range pod.Spec.Containers {
		expected, ok := want[c.Name]
		if !ok {
			return fmt.Errorf("container %s names no role a reservation is configured for", c.Name)
		}
		if err := check(c, expected, "the "+c.Name); err != nil {
			return err
		}
	}
	return nil
}

func (r *liveRig) checkWorkerSharesIssuePod() error {
	root, worker := r.claim("root"), r.claim("worker")
	if err := r.ensureRunning(root); err != nil {
		return err
	}
	before, err := r.getPod(SandboxName(root.token))
	if err != nil {
		return err
	}
	init := append([]corev1.ContainerStatus(nil), before.Status.InitContainerStatuses...)
	since := time.Now()
	if _, err := r.spawn(worker, true); err != nil {
		return err
	}
	if _, err := r.awaitRunning(worker, since); err != nil {
		return err
	}
	pod, err := r.getPod(SandboxName(worker.token))
	if err != nil {
		return err
	}
	if pod.Name != before.Name || string(pod.UID) != string(before.UID) || worker.loc.Sandbox.PodUID != root.loc.Sandbox.PodUID {
		return fmt.Errorf("worker locator %+v and root locator %+v do not share one issue pod %s/%s", worker.loc.Sandbox, root.loc.Sandbox, before.Name, before.UID)
	}
	if worker.loc.Sandbox.Container != runtime.IssuePodContainer || root.loc.Sandbox.Container != runtime.IssuePodContainer {
		return fmt.Errorf("worker/root containers are %q/%q, want %q for both", worker.loc.Sandbox.Container, root.loc.Sandbox.Container, runtime.IssuePodContainer)
	}
	if !slices.EqualFunc(init, pod.Status.InitContainerStatuses, func(a, b corev1.ContainerStatus) bool {
		return a.Name == b.Name && a.ContainerID == b.ContainerID && a.State.Terminated != nil && b.State.Terminated != nil &&
			a.State.Terminated.StartedAt.Equal(&b.State.Terminated.StartedAt) && a.State.Terminated.FinishedAt.Equal(&b.State.Terminated.FinishedAt)
	}) {
		return fmt.Errorf("starting %s reran issue-pod init containers: before %+v, after %+v", worker.role, init, pod.Status.InitContainerStatuses)
	}
	note("runtime", "worker role %s started in root issue pod %s (uid %s), container %s; the init container's identity stayed unchanged", worker.token, pod.Name, pod.UID, worker.loc.Sandbox.Container)
	return nil
}

func (r *liveRig) checkSuspend() error {
	root, worker := r.claim("root"), r.claim("worker")
	if err := r.ensureRunning(root); err != nil {
		return err
	}
	if err := r.ensureRunning(worker); err != nil {
		return err
	}
	loc := *worker.loc
	name := SandboxName(worker.token)
	pod, err := r.getPod(name)
	if err != nil {
		return err
	}
	if err := r.rt.Stop(r.ctx, loc); err != nil {
		return err
	}
	if recorded, ok := r.rt.recorded(worker.token); ok {
		return fmt.Errorf("Stop returned with the claim still in the watch, at %s", recorded.Incarnation)
	}
	s, err := r.getSandbox(name)
	if err != nil {
		return err
	}
	if s.mode() != modeRunning {
		return fmt.Errorf("Stop(%s) changed shared Sandbox %s to %s", worker.token, name, s.mode())
	}
	current, err := r.getPod(name)
	if err != nil || string(current.UID) != string(pod.UID) {
		return fmt.Errorf("Stop(%s) changed its issue pod from %s: %v", worker.token, pod.UID, err)
	}
	obs, err := r.rt.Probe(r.ctx, loc)
	if err != nil {
		return err
	}
	if obs.Kind != runtime.Gone || !sameLocator(obs.Locator, loc) {
		return fmt.Errorf("Probe(the stopped locator) answered %s for %s: %s", obs.Kind, obs.Locator.Incarnation, obs.Detail)
	}
	if rootObs, err := r.rt.Probe(r.ctx, *root.loc); err != nil || rootObs.Kind != runtime.Alive {
		return fmt.Errorf("the root process after Stop(%s) is %s: %v", worker.token, rootObs.Kind, err)
	}
	worker.loc, worker.state = nil, stateSuspended
	if out, err := r.kubectl("get", "pvc", IssueClaimName(worker.token), "--ignore-not-found", "-o", "name"); err != nil || strings.TrimSpace(out) != "" {
		return fmt.Errorf("the issue has a Sandbox-owned claim %s (%q, %v); its Sandbox owns no volume claim template, so nothing may answer to that name", IssueClaimName(worker.token), strings.TrimSpace(out), err)
	}
	disk, err := r.assertPodOwnedDisk(worker)
	if err != nil {
		return err
	}
	note("runtime", "Stop(%s) stopped only its role process; issue Sandbox %s and root process stayed running in pod uid %s", worker.token, name, pod.UID)
	note("operator", "no PVC %s: the issue's Sandbox owns none; its pod's own disk %s (uid %s) is %s, owned by %s; Probe(stopped %s): Gone",
		IssueClaimName(worker.token), disk.name, short(disk.uid), disk.phase, disk.owner, short(loc.Incarnation))
	return nil
}

func (r *liveRig) checkRoleIsolation() error {
	root, second := r.claim("root"), r.claim("second")
	if err := r.ensureRunning(root); err != nil {
		return err
	}
	since := time.Now()
	if _, err := r.spawn(second, true); err != nil {
		return err
	}
	if _, err := r.awaitRunning(second, since); err != nil {
		return err
	}
	if second.loc.Sandbox.PodUID != root.loc.Sandbox.PodUID || second.loc.Sandbox.Container != runtime.IssuePodContainer || root.loc.Sandbox.Container != runtime.IssuePodContainer {
		return fmt.Errorf("second role locator %+v and root locator %+v are not processes of one issue pod's %s container", second.loc.Sandbox, root.loc.Sandbox, runtime.IssuePodContainer)
	}
	rootInit, err := r.rolePid(root)
	if err != nil {
		return err
	}
	secondInit, err := r.rolePid(second)
	if err != nil {
		return err
	}
	if rootInit == secondInit {
		return fmt.Errorf("the root and the second role share role-init pid %s", rootInit)
	}
	own, err := r.exec(second, "sh", "-c", `ls -A "$1"`, "ls", GHConfigDir)
	if err != nil || own == "" {
		return fmt.Errorf("the second role's own gh bundle %s lists %q (%v), want its owners", GHConfigDir, own, err)
	}
	held, err := r.exec(second, "sh", "-c", `ls -A "$1"`, "ls", RolesDir)
	if err != nil {
		return err
	}
	if held != "" {
		return fmt.Errorf("the second role sees %s holding %q, want it empty: a sibling's directories or its own launcher token are in reach", RolesDir, oneLine(held))
	}
	inContainer, err := r.execPod(second, "sh", "-c", `ls -A "$1"`, "ls", RolesDir)
	if err != nil {
		return err
	}
	for _, role := range []claim.Role{root.role, second.role} {
		if !slices.Contains(strings.Fields(inContainer), string(role)) {
			return fmt.Errorf("the container's %s lists %q, want %s's directory: the empty view above proves nothing", RolesDir, oneLine(inContainer), role)
		}
	}
	note("operator", "inside %s: %s lists %v; %s is empty (the container's lists %v)", second.role, GHConfigDir, strings.Fields(own), RolesDir, strings.Fields(inContainer))
	const processes = `l=; for d in /proc/[0-9]*; do [ "$d" != "$l" ] || continue; l=$d; printf '%s\t%s\t%s\t%s\n' "${d#/proc/}" "$(tr '\0' '\n' <"$d/cmdline" 2>/dev/null | sed -n 2p)" "$(tr '\0' '\n' <"$d/cmdline" 2>/dev/null | sed -n 3p)" "$(tr '\0' ' ' <"$d/cmdline" 2>/dev/null)"; done`
	listing, err := r.exec(second, "sh", "-c", processes)
	if err != nil {
		return err
	}
	var sawInit, sawShim, sawAgent bool
	for _, line := range strings.Split(listing, "\n") {
		fields := strings.SplitN(line, "\t", 4)
		if len(fields) != 4 {
			continue
		}
		pid, argv1, argv2, args := fields[0], fields[1], fields[2], fields[3]
		switch {
		case argv1 == "launcher" && argv2 == "role-init":
			if pid != "1" || !strings.Contains(args, "--role "+string(second.role)+" ") {
				return fmt.Errorf("the second role's /proc shows role-init %q at pid %s, want its own alone, at pid 1", args, pid)
			}
			sawInit = true
		case argv1 == "worker-shim":
			sawShim = true
		case args == "sleep infinity ":
			if sawAgent {
				return fmt.Errorf("the second role's /proc shows two stub agents: %q", listing)
			}
			sawAgent = true
		}
		if strings.Contains(args, "--role "+string(root.role)+" ") || strings.Contains(args, "launcher --connect") {
			return fmt.Errorf("the second role's /proc shows %q (pid %s), a process outside it", args, pid)
		}
	}
	if !sawInit || !sawShim || !sawAgent {
		return fmt.Errorf("the second role's /proc lacks its own role-init, shim or agent: %q", listing)
	}
	note("operator", "inside %s, /proc lists its role-init (pid 1), shim and agent alone: %s", second.role, oneLine(listing))
	if rootObs, err := r.rt.Probe(r.ctx, *root.loc); err != nil || rootObs.Kind != runtime.Alive {
		return fmt.Errorf("root process after starting %s is %s: %v", second.token, rootObs.Kind, err)
	}
	if err := r.suspend(second); err != nil {
		return err
	}
	if rootObs, err := r.rt.Probe(r.ctx, *root.loc); err != nil || rootObs.Kind != runtime.Alive {
		return fmt.Errorf("root process after suspending %s is %s: %v", second.token, rootObs.Kind, err)
	}
	note("runtime", "role %s (role-init pid %s) ran then stopped in container %s; root %s (role-init pid %s) stayed Alive in pod uid %s", second.token, secondInit, second.last.Sandbox.Container, root.token, rootInit, root.loc.Sandbox.PodUID)
	return nil
}

func (r *liveRig) checkResume() error {
	root, worker := r.claim("root"), r.claim("worker")
	if err := r.ensureSuspended(worker); err != nil {
		return err
	}
	if err := r.ensureRunning(root); err != nil {
		return err
	}
	old := *worker.last
	since := time.Now()
	loc, err := r.resume(worker, worker.session)
	if err != nil {
		return err
	}
	reg, err := r.awaitRunning(worker, since)
	if err != nil {
		return err
	}
	if loc.Incarnation == old.Incarnation || loc.Sandbox.PodUID != old.Sandbox.PodUID || loc.Sandbox.PodUID != root.loc.Sandbox.PodUID {
		return fmt.Errorf("Resume(%s) returned %+v after %+v, want a new process generation in the unchanged issue pod %s", worker.token, loc.Sandbox, old.Sandbox, root.loc.Sandbox.PodUID)
	}
	note("runtime", "Resume(prev %s) returned %s in the same issue pod uid %s", short(old.Incarnation), short(loc.Incarnation), loc.Sandbox.PodUID)
	if reg.hash != tokenHash(worker.bootToken) {
		return fmt.Errorf("the registration's token hash %s is not generation %d's", short(reg.hash), worker.gen)
	}
	note("harness", "hello registered %s at generation %d, token sha256 %s… (that generation's)", worker.token, reg.gen, reg.hash[:12])
	lines, err := r.markerLines(worker)
	if err != nil {
		return err
	}
	note("operator", "exec cat %s: %v", worker.marker, lines)
	own := roleIncarnations(lines, worker.role)
	if len(own) != 2 || own[0] != old.Incarnation || own[1] != loc.Incarnation {
		return fmt.Errorf("the marker's %s lines are %v (of %v shared by the issue pod's resident roles), want exactly [%s %s]", worker.role, own, lines, old.Incarnation, loc.Incarnation)
	}
	return nil
}

func stalePluginBlocked(r *liveRig) string {
	if r.env.piLegionTarball != "" && r.env.piEnvoyTarball != "" && r.env.piDispatchTarball != "" && r.env.piLegionVersion != "" &&
		r.env.piEnvoyVersion != "" {
		return ""
	}
	return "LEGION_E2E_PI_LEGION_TARBALL/PI_ENVOY_TARBALL/PI_DISPATCH_TARBALL/PI_LEGION_VERSION/PI_ENVOY_VERSION are unset"
}

func (r *liveRig) pluginPackageInfo(c *liveClaim, path string) (version, contract string, err error) {
	const script = `const pkg = require(process.argv[1]); console.log(pkg.version); console.log(pkg.legion && typeof pkg.legion.daemonApiVersion === 'number' ? pkg.legion.daemonApiVersion : '');`
	out, err := r.exec(c, "node", "-e", script, path)
	if err != nil {
		return "", "", fmt.Errorf("reading %s: %w", path, err)
	}
	lines := strings.SplitN(out, "\n", 2)
	version = strings.TrimSpace(lines[0])
	if len(lines) > 1 {
		contract = strings.TrimSpace(lines[1])
	}
	return version, contract, nil
}

func containsConsecutive(haystack, needle []string) bool {
	if len(needle) == 0 || len(haystack) < len(needle) {
		return false
	}
	for i := 0; i+len(needle) <= len(haystack); i++ {
		if slices.Equal(haystack[i:i+len(needle)], needle) {
			return true
		}
	}
	return false
}

func (r *liveRig) checkStalePluginInstall() error {
	root, worker := r.claim("root"), r.claim("worker")
	if err := r.ensureSuspended(worker); err != nil {
		return err
	}
	if err := r.ensureRunning(root); err != nil {
		return err
	}

	name := SandboxName(worker.token)
	before, err := r.getPod(name)
	if err != nil {
		return err
	}

	dir := launcher.RoleStateHome(string(worker.role)) + "/stage4a-plugin-tarballs"
	if _, err := r.execPod(worker, "mkdir", "-p", dir); err != nil {
		return err
	}
	legionTar, envoyTar, dispatchTar := dir+"/pi-legion.tgz", dir+"/pi-envoy.tgz", dir+"/pi-dispatch.tgz"
	for _, cp := range []struct{ local, remote string }{
		{r.env.piLegionTarball, legionTar},
		{r.env.piEnvoyTarball, envoyTar},
		{r.env.piDispatchTarball, dispatchTar},
	} {
		if _, err := r.kubectl("cp", cp.local, r.env.namespace+"/"+name+":"+cp.remote, "-c", runtime.IssuePodContainer); err != nil {
			return fmt.Errorf("kubectl cp %s %s: %w", cp.local, cp.remote, err)
		}
	}
	note("operator", "kubectl cp the checkout's packed pi-legion@%s, pi-envoy@%s and pi-dispatch into %s:%s (-c %s)",
		r.env.piLegionVersion, r.env.piEnvoyVersion, name, dir, runtime.IssuePodContainer)

	old := *worker.last
	since := time.Now()
	loc, err := r.resumeWithPlugins(worker, worker.session, &runtime.PluginInstall{PiLegion: legionTar, PiEnvoy: envoyTar, PiDispatch: dispatchTar, Contract: api.DaemonAPIVersion()})
	if err != nil {
		return err
	}
	installedGen := worker.gen
	if _, err := r.awaitRunning(worker, since); err != nil {
		return err
	}
	if loc.Incarnation == old.Incarnation || loc.Sandbox.PodUID != old.Sandbox.PodUID || loc.Sandbox.PodUID != string(before.UID) {
		return fmt.Errorf("the stale-plugin Resume(%s) returned %+v, want a new process generation in the unchanged issue pod %s", worker.token, loc.Sandbox, before.UID)
	}
	after, err := r.getPod(name)
	if err != nil {
		return err
	}
	if after.UID != before.UID || !after.CreationTimestamp.Time.Equal(before.CreationTimestamp.Time) {
		return fmt.Errorf("the pod was replaced: uid %s→%s, created %s→%s", before.UID, after.UID, before.CreationTimestamp, after.CreationTimestamp)
	}
	s, err := r.getSandbox(name)
	if err != nil {
		return err
	}
	if s.mode() != modeRunning {
		return fmt.Errorf("the issue Sandbox is %s after an installing Resume, want Running: the pod's unchanged uid %s already proves it was never suspended for a replacement", s.mode(), after.UID)
	}
	note("runtime", "Resume(prev %s, Plugins) returned %s in the unchanged issue pod uid %s (created %s), Sandbox Running",
		short(old.Incarnation), short(loc.Incarnation), after.UID, after.CreationTimestamp)

	genDir := rolestart.PluginGenDir(launcher.RoleStateHome(string(worker.role)), installedGen)
	envoyRoot, legionRoot := pluginRoots(genDir)
	legionVersion, legionContract, err := r.pluginPackageInfo(worker, legionRoot+"/package.json")
	if err != nil {
		return err
	}
	if legionVersion != r.env.piLegionVersion || legionContract != strconv.Itoa(api.DaemonAPIVersion()) {
		return fmt.Errorf("%s/package.json: version %q contract %q, want version %q and contract %d", legionRoot, legionVersion, legionContract, r.env.piLegionVersion, api.DaemonAPIVersion())
	}
	envoyVersion, _, err := r.pluginPackageInfo(worker, envoyRoot+"/package.json")
	if err != nil {
		return err
	}
	if envoyVersion != r.env.piEnvoyVersion {
		return fmt.Errorf("%s/package.json: version %q, want %q", envoyRoot, envoyVersion, r.env.piEnvoyVersion)
	}
	note("operator", "%s/node_modules: @sjawhar/pi-legion@%s (contract %s), @sjawhar/pi-envoy@%s", genDir, legionVersion, legionContract, envoyVersion)

	agent, err := r.agentPid(worker)
	if err != nil {
		return err
	}
	shim, err := r.shimPid(worker, agent)
	if err != nil {
		return err
	}
	cmdline, err := r.procCmdline(worker, shim)
	if err != nil {
		return err
	}
	want := []string{"--extension", envoyRoot, "--extension", legionRoot}
	if !containsConsecutive(cmdline, want) {
		return fmt.Errorf("the shim's (pid %s) own cmdline is %q, want it to carry %v: the agent's own argv is lost once it execs through the install script into the stub and then into sleep infinity, but the shim never execs again after the launcher forked it with this generation's start command", shim, cmdline, want)
	}
	dispatch := []string{"--extension", genDir + "/node_modules/@sjawhar/pi-dispatch"}
	if !containsConsecutive(cmdline, dispatch) {
		return fmt.Errorf("the shim (pid %s) did not load the installed Dispatch extension %s", shim, dispatch[1])
	}
	note("operator", "/proc/%s/cmdline (the shim, never replaced by the agent's own execs): carries %v and %v", shim, want, dispatch)

	mark := r.obs.mark()
	negLoc, err := r.resumeWithPlugins(worker, worker.session, &runtime.PluginInstall{PiLegion: "9.6.1", PiEnvoy: envoyTar, Contract: api.DaemonAPIVersion()})
	if err != nil {
		return err
	}
	gone, ok := r.obs.await(mark, liveGoneLimit, func(o runtime.Observation) bool {
		return o.Locator.Claim == worker.token && o.Locator.Incarnation == negLoc.Incarnation && o.Kind == runtime.Gone
	})
	if !ok {
		return fmt.Errorf("no Gone for the negative control's %s within %s", negLoc.Incarnation, liveGoneLimit)
	}
	note("runtime", "negative control: Observe gone for %s (the published pi-legion@9.6.1 declares contract 23, not %d) — %s", short(negLoc.Incarnation), api.DaemonAPIVersion(), oneLine(firstLine(gone.Detail)))
	worker.loc, worker.state = nil, stateDead

	final, err := r.getPod(name)
	if err != nil {
		return err
	}
	if final.UID != before.UID {
		return fmt.Errorf("the negative control replaced the pod: uid %s→%s", before.UID, final.UID)
	}
	note("operator", "pod %s is still uid %s after the negative control", name, final.UID)

	oldGenDir := rolestart.PluginGenDir(launcher.RoleStateHome(string(worker.role)), installedGen)
	if _, err := r.execPod(worker, "sh", "-c", `test ! -e "$1"`, "sh", oldGenDir); err != nil {
		return fmt.Errorf("%s still exists after the negative control's own install ran rm -rf .../g* first: %w", oldGenDir, err)
	}
	note("operator", "the earlier generation's %s is gone", oldGenDir)
	return nil
}

func (r *liveRig) checkSameAgentNegative() error {
	root, second := r.claim("root"), r.claim("second")
	if err := r.ensureSuspended(second); err != nil {
		return err
	}
	if err := r.ensureRunning(root); err != nil {
		return err
	}
	before, err := r.markerLines(second)
	if err != nil {
		return err
	}
	beforeOwn := len(roleIncarnations(before, second.role))
	absent := ompSessionsDir + "/absent-" + SandboxName(second.token) + "-" + string(second.role) + ".jsonl"
	_, err = r.resume(second, absent)
	if err == nil {
		return fmt.Errorf("Resume naming %s started a fresh agent, want the role launcher's refusal before any child runs", absent)
	}
	want := "resume session " + absent + ": the session table holds no such session"
	if !strings.Contains(err.Error(), want) {
		return fmt.Errorf("Resume naming %s failed with %q, want the table's refusal of a session it does not hold, %q", absent, err, want)
	}
	note("runtime", "Resume naming %s refused before any child started: %s", absent, oneLine(err.Error()))
	if regs := r.reg.registrations(second.token); len(regs) > 0 && regs[len(regs)-1].gen == second.gen {
		return errors.New("the refused generation registered a hello")
	}

	since := time.Now()
	fixed, err := r.resume(second, second.session)
	if err != nil {
		return err
	}
	if _, err := r.awaitRunning(second, since); err != nil {
		return err
	}
	if fixed.Sandbox.PodUID != root.loc.Sandbox.PodUID {
		return fmt.Errorf("the fixed resume runs in pod %s, not the root's unchanged issue pod %s: the refusal must have disturbed the shared pod", fixed.Sandbox.PodUID, root.loc.Sandbox.PodUID)
	}
	lines, err := r.markerLines(second)
	if err != nil {
		return err
	}
	note("operator", "resumed correctly as %s; exec cat %s: %v", short(fixed.Incarnation), second.marker, lines)
	own := roleIncarnations(lines, second.role)
	if len(own) != beforeOwn+1 || own[len(own)-1] != fixed.Incarnation {
		return fmt.Errorf("the marker's %s lines went from %v to %v (of %v shared by the issue pod's resident roles): want exactly one more, the last %s", second.role, roleIncarnations(before, second.role), own, lines, fixed.Incarnation)
	}
	if err := r.suspend(second); err != nil {
		return err
	}
	note("runtime", "second worker suspended again, for the checks that need a suspended claim")
	return nil
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

const descendants = `want=" $1 "; found=1
while [ -n "$found" ]; do
  found= last=
  for d in /proc/[0-9]*; do
    [ "$d" != "$last" ] || continue; last=$d
    p=${d#/proc/}; case $want in *" $p "*) continue ;; esac
    parent=$(sed -n 's/^PPid:[[:space:]]*//p' "$d/status" 2>/dev/null) || continue
    case $want in *" $parent "*) want="$want$p "; found=1 ;; esac
  done
done
for p in $want; do [ -d "/proc/$p" ] && echo "$p"; done; true`

func (r *liveRig) checkKillRoleInit() error {
	root, worker := r.claim("root"), r.claim("worker")
	if err := r.ensureRunning(root); err != nil {
		return err
	}
	if err := r.ensureRunning(worker); err != nil {
		return err
	}
	old := *worker.loc
	name := SandboxName(worker.token)
	init, err := r.rolePid(worker)
	if err != nil {
		return err
	}
	tree, err := r.execPod(worker, "sh", "-c", descendants, "descendants", init)
	if err != nil {
		return err
	}
	if len(strings.Fields(tree)) < 3 {
		return fmt.Errorf("the worker's role-init %s leads %v, want at least itself, its shim and its agent", init, strings.Fields(tree))
	}
	disk, err := r.assertPodOwnedDisk(worker)
	if err != nil {
		return err
	}
	mark := r.obs.mark()
	if _, err := r.execPod(worker, "kill", "-KILL", init); err != nil {
		return err
	}
	note("operator", "exec %s -c %s -- kill -KILL %s (the %s's role-init, leading pids %v)", name, runtime.IssuePodContainer, init, worker.role, strings.Fields(tree))
	gone, ok := r.obs.await(mark, liveGoneLimit, func(o runtime.Observation) bool {
		return o.Locator.Claim == worker.token && o.Kind == runtime.Gone
	})
	if !ok {
		return fmt.Errorf("no gone for %s within %s", old.Incarnation, liveGoneLimit)
	}
	exited := fmt.Sprintf("role %s reports generation %d exited", worker.role, old.Sandbox.Generation)
	if !sameLocator(gone.Locator, old) || !strings.Contains(gone.Detail, string(old.Sandbox.PodUID)) || !strings.Contains(gone.Detail, exited) || !strings.Contains(gone.Detail, "signal killed") {
		return fmt.Errorf("the gone carries %s, want the old %s with %q, signal killed: %s", gone.Locator.Incarnation, old.Incarnation, exited, gone.Detail)
	}
	note("runtime", "Observe: gone for old %s — %s", short(old.Incarnation), oneLine(firstLine(gone.Detail)))
	worker.loc, worker.state = nil, stateDead
	left, err := r.execPod(worker, append([]string{"sh", "-c", `for p; do [ -d "/proc/$p" ] && echo "$p $(tr '\0' ' ' <"/proc/$p/cmdline" 2>/dev/null)"; done; true`, "left"}, strings.Fields(tree)...)...)
	if err != nil {
		return err
	}
	if left != "" {
		return fmt.Errorf("processes of the killed role-init's namespaces outlived it: %s", oneLine(left))
	}
	note("operator", "none of pids %v is left", strings.Fields(tree))
	before, err := r.getSandbox(name)
	if err != nil {
		return err
	}
	if before.mode() != modeRunning {
		return fmt.Errorf("the issue pod Sandbox is %s before the relaunch", before.mode())
	}
	since := time.Now()
	fresh, err := r.resume(worker, worker.session)
	if err != nil {
		return err
	}
	if _, err := r.awaitRunning(worker, since); err != nil {
		return err
	}
	after, err := r.getSandbox(name)
	if err != nil {
		return err
	}
	if fresh.Incarnation == old.Incarnation || fresh.Sandbox.PodUID != old.Sandbox.PodUID || after.Generation != before.Generation {
		return fmt.Errorf("Resume(prev=dead) returned %+v over Sandbox generation %d → %d, want a new process in unchanged pod %s and Sandbox generation", fresh.Sandbox, before.Generation, after.Generation, old.Sandbox.PodUID)
	}
	kept, err := r.assertPodOwnedDisk(worker)
	if err != nil {
		return err
	}
	if kept.uid != disk.uid {
		return fmt.Errorf("the pod's disk %s is uid %s after the role-init kill, not the %s it was: the pod never went, so neither may its disk", kept.name, kept.uid, disk.uid)
	}
	if rootObs, err := r.rt.Probe(r.ctx, *root.loc); err != nil || rootObs.Kind != runtime.Alive {
		return fmt.Errorf("root after the worker's role-init was killed is %s: %v", rootObs.Kind, err)
	}
	note("runtime", "Resume(prev=dead %s) returned %s in the same pod uid %s; root stayed Alive", short(old.Incarnation), short(fresh.Incarnation), fresh.Sandbox.PodUID)
	note("operator", "the pod's own disk %s is unchanged across the role-init kill: uid %s, %s, owned by %s", kept.name, short(kept.uid), kept.phase, kept.owner)
	r.killed.old, r.killed.fresh, r.killed.gone = old, fresh, gone
	return nil
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return line
}

func lineContaining(text, want string) string {
	for line := range strings.SplitSeq(text, "\n") {
		if strings.Contains(line, want) {
			return line
		}
	}
	return ""
}

func (r *liveRig) checkStaleIncarnation() error {
	if r.killed.fresh.Incarnation == "" {
		return errors.New("kill-role-init did not run; stale-incarnation rides its relaunch")
	}
	worker := r.claim("worker")
	old, fresh := r.killed.old, r.killed.fresh
	time.Sleep(liveSettle)
	seen := 0
	for _, o := range r.obs.since(0) {
		if o.Locator.Incarnation != fresh.Incarnation {
			continue
		}
		seen++
		if o.Kind != runtime.Alive && o.Kind != runtime.Uncertain {
			return fmt.Errorf("an observation carrying the new %s is %s: %s", fresh.Incarnation, o.Kind, o.Detail)
		}
	}
	if seen == 0 {
		return fmt.Errorf("no observation carries the new %s after %s, so none could be judged", fresh.Incarnation, liveSettle)
	}
	note("runtime", "%d observations carry the new %s, every one alive or uncertain", seen, short(fresh.Incarnation))
	if r.killed.gone.Locator.Incarnation != old.Incarnation {
		return fmt.Errorf("the gone carried %s, not the old %s", r.killed.gone.Locator.Incarnation, old.Incarnation)
	}
	note("runtime", "the gone carried the old incarnation %s", short(old.Incarnation))
	if err := r.rt.Stop(r.ctx, old); err != nil {
		return fmt.Errorf("Stop(the old locator): %w", err)
	}
	name := SandboxName(worker.token)
	s, err := r.getSandbox(name)
	if err != nil {
		return err
	}
	pod, err := r.getPod(name)
	if err != nil {
		return err
	}
	uid, err := r.kubectl("get", "pod", name, "-o", "jsonpath={.metadata.uid}")
	if err != nil {
		return err
	}
	if s.mode() != modeRunning || string(pod.UID) != fresh.Sandbox.PodUID || uid != fresh.Sandbox.PodUID {
		return fmt.Errorf("Stop(old) acted: Sandbox %s, pod uid %s (operator: %s), want Running and recorded pod uid %s", s.mode(), pod.UID, uid, fresh.Sandbox.PodUID)
	}
	note("runtime", "Stop(old %s): nil; Sandbox still Running, pod still %s", short(old.Incarnation), short(string(pod.UID)))
	note("operator", "pod %s uid %s", name, uid)
	return nil
}

func (r *liveRig) checkRespawnBeforeRegister() error {
	fresh := r.claim("fresh")
	if err := r.ensureRunning(r.claim("root")); err != nil {
		return err
	}
	first, err := r.spawn(fresh, false)
	if err != nil {
		return err
	}
	if err := r.suspend(fresh); err != nil {
		return err
	}
	if regs := r.reg.registrations(fresh.token); len(regs) > 0 {
		return fmt.Errorf("the claim registered before its first suspend: %+v", regs)
	}
	note("runtime", "Spawn returned %s; suspended before any hello (its token is withheld from the resolver: %d hellos refused, none registered)", short(first.Incarnation), r.reg.refusals(fresh.token))
	fresh.state = stateNone
	since := time.Now()
	second, err := r.spawn(fresh, true)
	if err != nil {
		return fmt.Errorf("the second Spawn in the existing issue pod: %w", err)
	}
	reg, err := r.awaitRunning(fresh, since)
	if err != nil {
		return err
	}
	if second.Incarnation == first.Incarnation || second.Sandbox.PodUID != first.Sandbox.PodUID || second.Sandbox.Container != first.Sandbox.Container {
		return fmt.Errorf("the second Spawn returned %+v after %+v, want a new role process in the same issue pod and container", second.Sandbox, first.Sandbox)
	}
	if reg.hash != tokenHash(fresh.bootToken) || reg.gen != 2 {
		return fmt.Errorf("registered at generation %d with %s, want 2 with the second generation token %s", reg.gen, short(reg.hash), short(tokenHash(fresh.bootToken)))
	}
	note("runtime", "second Spawn returned %s in the same issue pod %s", short(second.Incarnation), second.Sandbox.PodUID)
	note("harness", "hello registered at generation 2 with that token")
	return nil
}

func (r *liveRig) checkIndependentProvision() error {
	root := r.claim("root")
	if err := r.ensureRunning(root); err != nil {
		return err
	}
	root2, child := r.claim("root2"), r.claim("child2")
	since := time.Now()
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i, c := range []*liveClaim{root2, child} {
		wg.Go(func() { _, errs[i] = r.spawn(c, true) })
	}
	testwait.Returns(r.t, "the two Spawns", wg.Wait, testwait.Span(3*liveBootTimeout))
	if err := errors.Join(errs...); err != nil {
		return err
	}
	note("runtime", "Spawn(%s) and Spawn(%s) called at once", root2.token, child.token)
	owner, repo := r.env.repo.Owner(), r.env.repo.Name()
	clone := TreeRoot + "/repos/github.com/" + owner + "/" + repo
	pvcs := map[string]string{}
	for _, c := range []*liveClaim{root2, child} {
		if _, err := r.awaitRunning(c, since); err != nil {
			return err
		}
		name := SandboxName(c.token)
		log, err := r.initLog(name)
		if err != nil {
			return err
		}
		dir, _ := workspace.Location(TreeRoot, r.env.repo, c.issue)
		want := "workspace-init: " + dir.Dir + " on " + dir.Bookmark + " from " + r.defaultBranch + "\n"
		if !strings.Contains(log, want) {
			return fmt.Errorf("%s's init log lacks %q: %s", c.name, strings.TrimSpace(want), strings.TrimSpace(log))
		}
		s, err := r.getSandbox(name)
		if err != nil {
			return err
		}
		if len(s.Spec.VolumeClaimTemplates) != 0 {
			return fmt.Errorf("Sandbox %s carries %d volume claim templates %v, want none: an issue's disk is its pod's own ephemeral volume", name, len(s.Spec.VolumeClaimTemplates), templateNames(s))
		}
		disk, err := r.assertPodOwnedDisk(c)
		if err != nil {
			return err
		}
		pvcs[c.name] = disk.uid
		listing, err := r.exec(c, "ls", "-A", filepath.Dir(clone))
		if err != nil {
			return err
		}
		entries := strings.Fields(listing)
		if !slices.Equal(entries, []string{repo}) {
			return fmt.Errorf("%s's %s holds %v, want the clone %s alone and no lock beside it", c.name, filepath.Dir(clone), entries, repo)
		}
		workspaces, err := r.exec(c, "jj", "-R", clone, "workspace", "list")
		if err != nil {
			return err
		}
		other := root2
		if c == root2 {
			other = child
		}
		if !strings.Contains(workspaces, strings.ToLower(c.issue)+":") || strings.Contains(workspaces, strings.ToLower(other.issue)+":") {
			return fmt.Errorf("%s's clone lists workspaces %q, want %s's own and not %s's", c.name, oneLine(workspaces), strings.ToLower(c.issue), strings.ToLower(other.issue))
		}
		parent, err := r.exec(c, "jj", "-R", dir.Dir, "log", "-r", "@-", "--no-graph", "-T", "commit_id", "--ignore-working-copy")
		if err != nil {
			return err
		}
		head, err := r.exec(c, "git", "--git-dir="+clone+"/.git", "rev-parse", "--verify", "refs/remotes/origin/"+r.defaultBranch+"^{commit}")
		if err != nil {
			return err
		}
		if parent, head = strings.TrimSpace(parent), strings.TrimSpace(head); parent == "" || parent != head {
			return fmt.Errorf("%s's workspace @- is %q, want the default branch %s's head %q", c.name, parent, r.defaultBranch, head)
		}
		note("operator", "%s: workspace @- %s = default_branch %s @ %s", c.name, parent, r.defaultBranch, head)
		fsck, err := r.exec(c, "git", "--git-dir="+clone+"/.git", "fsck", "--connectivity-only", "--no-progress")
		if err != nil {
			return fmt.Errorf("git fsck of %s's clone: %w", c.name, err)
		}
		note("runtime", "%s: init log %q; Sandbox %s owns no claim template", c.name, strings.TrimSpace(want), name)
		note("operator", "%s: its pod's own disk %s (uid %s): %s, owned by %s; exec ls -A %s: %v; jj workspace list: %s; git fsck --connectivity-only: ok %s",
			c.name, disk.name, short(disk.uid), disk.phase, disk.owner, filepath.Dir(clone), entries, oneLine(workspaces), oneLine(fsck))
	}
	if pvcs["root2"] == pvcs["child2"] {
		return fmt.Errorf("root2 and child2 run on one disk, uid %s", pvcs["root2"])
	}
	for _, pair := range [][2]*liveClaim{{root2, child}, {child, root2}} {
		own, other := pair[0], pair[1]
		theirs, _ := workspace.Location(TreeRoot, r.env.repo, other.issue)
		if _, err := r.exec(other, "ls", theirs.Dir); err != nil {
			return fmt.Errorf("%s's own workspace %s is not in its pod: %w", other.name, theirs.Dir, err)
		}
		out, err := r.exec(own, "ls", theirs.Dir)
		if err == nil {
			return fmt.Errorf("%s's pod lists %s's workspace %s: %s", own.name, other.name, theirs.Dir, oneLine(out))
		}
		if !strings.Contains(err.Error(), "No such file or directory") {
			return fmt.Errorf("%s's pod failed to list %s's workspace %s for another reason than its absence: %w", own.name, other.name, theirs.Dir, err)
		}
		note("operator", "exec %s -- ls %s: No such file or directory; the same path exists in %s's pod", SandboxName(own.token), theirs.Dir, other.name)
	}
	return nil
}

func (r *liveRig) checkSecondOwner() error {
	c := r.claim("second-owner")
	cache := CacheSandboxName(r.env.project, c.repo)
	if err := r.recordSandbox(cache); err != nil {
		return err
	}
	r.cacheRepository(c.repo)
	since := time.Now()
	if _, err := r.spawn(c, true); err != nil {
		return err
	}
	if _, err := r.awaitRunning(c, since); err != nil {
		return err
	}
	log, err := r.initLog(SandboxName(c.token))
	if err != nil {
		return err
	}
	dir, _ := workspace.Location(TreeRoot, c.repo, c.issue)
	if want := "workspace-init: " + dir.Dir + " on " + dir.Bookmark + " from " + r.secondDefaultBranch + "\n"; !strings.Contains(log, want) {
		return fmt.Errorf("%s's init log lacks %q: %s", c.name, strings.TrimSpace(want), strings.TrimSpace(log))
	}
	note("runtime", "%s on %s: init log names %s from %s", c.name, c.repo, dir.Bookmark, r.secondDefaultBranch)
	if err := r.assertCacheFed(c); err != nil {
		return err
	}
	agent, err := r.agentEnviron(c)
	if err != nil {
		return err
	}
	own, other := strings.ToLower(c.repo.Owner()), strings.ToLower(r.env.repo.Owner())
	for name, want := range map[string]string{
		"LEGION_GH_OWNERS_DIR": GHConfigDir, "GH_CONFIG_DIR": GHConfigDir + "/" + own, "LEGION_GH_PATH": "/usr/local/bin/gh",
	} {
		if agent[name] != want {
			return fmt.Errorf("%s's agent is told %s=%q, want %q", c.name, name, agent[name], want)
		}
	}
	owners, err := r.asAgent(c, `ls "$LEGION_GH_OWNERS_DIR"`)
	if err != nil {
		return err
	}
	if got := strings.Fields(owners); !slices.Contains(got, own) || !slices.Contains(got, other) {
		return fmt.Errorf("%s's LEGION_GH_OWNERS_DIR lists %v, want %s and %s among them", c.name, got, own, other)
	}
	note("operator", "%s's agent: LEGION_GH_OWNERS_DIR=%s lists %v; GH_CONFIG_DIR=%s", c.name, GHConfigDir, strings.Fields(owners), agent["GH_CONFIG_DIR"])
	read, err := r.asAgent(c, "gh api repos/"+r.env.repo.String()+" --jq .full_name")
	if err != nil {
		return fmt.Errorf("%s's gh could not read %s: %w", c.name, r.env.repo, err)
	}
	if read != r.env.repo.String() {
		return fmt.Errorf("%s's gh api repos/%s answered %q, want %s", c.name, r.env.repo, read, r.env.repo)
	}
	note("operator", "%s's agent: gh api repos/%s --jq .full_name = %s (the wrapper picked %s's directory)", c.name, r.env.repo, read, other)
	out, err := r.asAgent(c, `env GH_CONFIG_DIR="$LEGION_GH_OWNERS_DIR/`+own+`" "$LEGION_GH_PATH" api repos/`+r.env.repo.String()+` 2>&1`)
	if err == nil || !strings.Contains(out+err.Error(), "404") {
		return fmt.Errorf("the real gh with %s's own directory read %s (%v): %s; want a 404, or the wrapper's pick proves nothing", c.name, r.env.repo, err, oneLine(out))
	}
	note("operator", "negative control: the real gh with GH_CONFIG_DIR=%s/%s on repos/%s: 404", GHConfigDir, own, r.env.repo)
	clone := TreeRoot + "/repos/github.com/" + c.repo.Owner() + "/" + c.repo.Name()
	url := "https://github.com/" + r.env.repo.String()
	refs, err := r.asAgent(c, "git --git-dir="+clone+"/.git ls-remote "+url+" HEAD")
	if err != nil || !strings.Contains(refs, "HEAD") {
		return fmt.Errorf("%s's git ls-remote %s through the clone's helper = %q, %v; want its HEAD", c.name, url, refs, err)
	}
	note("operator", "%s's agent: git ls-remote %s HEAD: %s", c.name, url, oneLine(refs))
	const advertisement = "application/x-git-receive-pack-advertisement"
	answer, err := r.asAgent(c, `printf 'protocol=https\nhost=github.com\npath=`+r.env.repo.String()+`\n\n'`+
		` | git --git-dir=`+clone+`/.git credential fill`+
		` | python3 -c 'import base64, sys; f = dict(l.split("=", 1) for l in sys.stdin.read().splitlines() if "=" in l);`+
		` print("Authorization: Basic " + base64.b64encode(("%s:%s" % (f.get("username", ""), f["password"])).encode()).decode())'`+
		` | curl -sS -o /dev/null -H @- -w '%{http_code} %{content_type}' '`+url+`.git/info/refs?service=git-receive-pack'`)
	if err != nil {
		return fmt.Errorf("%s's receive-pack advertisement request for %s: %w", c.name, r.env.repo, err)
	}
	if status, contentType, _ := strings.Cut(answer, " "); status != "200" || !strings.HasPrefix(contentType, advertisement) {
		return fmt.Errorf("%s's GET %s.git/info/refs?service=git-receive-pack, with the credential its clone's helper gives for %s, answered %q; want 200 and an %s: a role of one owner's repository writes another owner's", c.name, url, r.env.repo, oneLine(answer), advertisement)
	}
	note("operator", "%s's agent: GET %s.git/info/refs?service=git-receive-pack with the credential the clone's helper gives for %s: %s (a read: the advertisement writes nothing)", c.name, url, r.env.repo, answer)
	return nil
}

func (r *liveRig) checkOutsideSourceRepository() error {
	team := r.claim("root2")
	if err := r.ensureRunning(team); err != nil {
		return err
	}
	teamRepo, sourceRepo := r.env.repo.String(), r.env.repoSecondOwner.String()
	if strings.EqualFold(teamRepo, sourceRepo) {
		return fmt.Errorf("the outside repository fixture must name two distinct repositories")
	}
	if read, err := r.asAgent(team, "gh api repos/"+teamRepo+" --jq .full_name"); err != nil || !strings.EqualFold(read, teamRepo) {
		return fmt.Errorf("the live team worker reads %s as %q: %w", teamRepo, read, err)
	}
	const slot claim.Agent = claim.Agent(claim.RoleImplementer)
	token, err := claim.AgentToken(r.env.claimProject, team.issue, slot)
	if err != nil {
		return err
	}
	worker := &liveClaim{token: token, tree: team.tree, issue: team.issue, name: "outside-source-repository",
		role: claim.RoleImplementer, repo: r.env.repoSecondOwner, marker: team.marker + "-outside",
		session: ompSessionsDir + "/" + SandboxName(token) + "-" + string(slot) + ".jsonl"}
	worker.bootToken, worker.gen = r.reg.mint(token, true)
	spec := r.spec(worker, "")
	spec.TaskScope = true
	spec.TaskPodUID = team.loc.Sandbox.PodUID
	spec.TaskRepositoryCredential = &runtime.TaskGitHubRole{App: "implement", Profile: "implementer"}
	since := time.Now()
	loc, err := r.rt.Spawn(r.ctx, spec)
	if err != nil {
		return fmt.Errorf("start %s on the live team for source repository %s: %w", token, sourceRepo, err)
	}
	worker.loc, worker.last, worker.state = &loc, &loc, stateRunning
	defer func() { _ = r.rt.StopTaskScope(r.ctx, loc, worker.gen) }()
	if loc.Claim != token || loc.Sandbox == nil || loc.Sandbox.Name != team.loc.Sandbox.Name || loc.Sandbox.PodUID != team.loc.Sandbox.PodUID {
		return fmt.Errorf("outside worker placement = %+v, want its own claim in the live team pod %+v", loc, team.loc)
	}
	if _, err := r.awaitRunning(worker, since); err != nil {
		return err
	}
	pid, err := r.agentPid(worker)
	if err != nil {
		return err
	}
	cwd, err := r.exec(worker, "readlink", "/proc/"+pid+"/cwd")
	if err != nil {
		return fmt.Errorf("read the outside worker's actual working directory: %w", err)
	}
	env, err := r.agentEnviron(worker)
	if err != nil || cwd != env["LEGION_WORKSPACE"] {
		return fmt.Errorf("the outside worker runs in %q, workspace %q, error %v", cwd, env["LEGION_WORKSPACE"], err)
	}
	read, err := r.asAgent(worker, `set -eu
cd "$LEGION_WORKSPACE"
git remote get-url origin
GIT_TERMINAL_PROMPT=0 git ls-remote --exit-code origin HEAD`)
	lines := strings.Split(read, "\n")
	if err != nil || len(lines) != 2 || !strings.EqualFold(strings.TrimSuffix(lines[0], ".git"), "https://github.com/"+sourceRepo) || !strings.HasSuffix(lines[1], "\tHEAD") {
		return fmt.Errorf("the outside worker did not read HEAD from its source checkout %s: %q, %v", sourceRepo, read, err)
	}
	if read, err := r.asAgent(worker, "gh api repos/"+sourceRepo+" --jq .full_name"); err != nil || !strings.EqualFold(read, sourceRepo) {
		return fmt.Errorf("the outside worker reads its source repository %s as %q: %v", sourceRepo, read, err)
	}
	installation, err := r.asAgent(worker, `"$LEGION_GH_PATH" api --paginate installation/repositories --jq '.repositories[].full_name'`)
	if err != nil || !strings.EqualFold(installation, sourceRepo) {
		return fmt.Errorf("the outside worker's default token reaches %q, want only %s, error %v", installation, sourceRepo, err)
	}
	if read, err := r.asAgent(worker, "gh api repos/"+teamRepo+" --jq .full_name"); err == nil || !strings.Contains(read+err.Error(), "404") {
		return fmt.Errorf("the outside worker reaches the team's private repository %s: %q, %v", teamRepo, read, err)
	}
	copied, err := r.asAgent(worker, `set -eu
cd "$LEGION_WORKSPACE"
branch=$LEGION_TASK_REPOSITORY_DEFAULT_BRANCH
GIT_TERMINAL_PROMPT=0 git ls-remote --exit-code origin "refs/heads/$branch" >/dev/null
copy=$(legion working-copy --branch "$branch")
test "$copy" != "$LEGION_WORKSPACE"
git -C "$copy" remote get-url origin`)
	if err != nil || !strings.EqualFold(strings.TrimSuffix(copied, ".git"), "https://github.com/"+sourceRepo) {
		return fmt.Errorf("the native task working copy has origin %q, want %s: %v", copied, sourceRepo, err)
	}
	if observed, err := r.rt.Probe(r.ctx, *team.loc); err != nil || observed.Kind != runtime.Alive {
		return fmt.Errorf("the executing architect no longer owns its original generation: %v, %v", observed.Kind, err)
	}
	starts, err := r.markerLines(worker)
	if err != nil || !slices.Equal(starts, []string{string(worker.role) + ":" + loc.Incarnation}) {
		return fmt.Errorf("outside worker start markers = %v, want one for %s, error %v", starts, loc.Incarnation, err)
	}
	return nil
}

func (r *liveRig) asAgent(c *liveClaim, script string) (string, error) {
	pid, err := r.agentPid(c)
	if err != nil {
		return "", err
	}
	return r.exec(c, "sh", "-c", `xargs -0 sh -c 'script=$1; shift; exec env -i "$@" sh -c "$script"' agent-env "$2" <"/proc/$1/environ"`, "as-agent", pid, script)
}

func templateNames(s *sandbox) []string {
	names := make([]string, 0, len(s.Spec.VolumeClaimTemplates))
	for _, t := range s.Spec.VolumeClaimTemplates {
		names = append(names, t.Metadata.Name)
	}
	return names
}

func (r *liveRig) checkReAdopt() error {
	victim := r.claim("orphan")
	for _, name := range []string{"root", "worker", "fresh", "root2", "child2", "orphan"} {
		if err := r.ensureRunning(r.claim(name)); err != nil {
			return err
		}
	}
	if err := r.ensureSuspended(r.claim("second")); err != nil {
		return err
	}
	generations := map[string]int64{}
	for _, c := range r.live() {
		s, err := r.getSandbox(SandboxName(c.token))
		if err != nil {
			return err
		}
		generations[c.name] = s.Generation
	}
	r.stopRuntime()
	note("runtime", "listener and runtime closed")
	name := SandboxName(victim.token)
	oldUID := victim.loc.Sandbox.PodUID
	oldDisk, err := r.assertPodOwnedDisk(victim)
	if err != nil {
		return err
	}
	if _, err := r.kubectl("delete", "pod", name, "--wait=false"); err != nil {
		return err
	}
	if err := r.poll(liveGoneLimit, "orphan issue pod "+name+"'s killed uid "+short(oldUID)+" to end", func() (bool, error) {
		pod, err := r.getPod(name)
		if apierrors.IsNotFound(err) {
			return true, nil
		}
		if err != nil {
			return false, err
		}
		return string(pod.UID) != oldUID, nil
	}); err != nil {
		return err
	}
	note("operator", "deleted pod %s (uid %s) while no runtime ran; the controller may already have replaced it under the same name before anything watched", name, short(oldUID))

	restarted := time.Now()
	mark := r.obs.mark()
	if err := r.startRuntime(); err != nil {
		return err
	}
	known := r.known(nil)
	if err := r.rt.ReconcileOrphans(r.ctx, known, time.Hour); err != nil {
		return err
	}
	note("runtime", "fresh listener and sandbox.New; ReconcileOrphans with %d known claims", len(known))

	gone, ok := r.obs.await(mark, liveGoneLimit, func(o runtime.Observation) bool {
		return o.Locator.Claim == victim.token && o.Kind != runtime.Alive
	})
	if !ok || (gone.Kind != runtime.Gone && gone.Kind != runtime.NotRecordedProcess) || !sameLocator(gone.Locator, *victim.loc) {
		return fmt.Errorf("the killed claim was not reported dead with its recorded %s: %+v", victim.loc.Incarnation, gone)
	}
	note("runtime", "killed claim: %s, stamped %s — %s", gone.Kind, short(gone.Locator.Incarnation), oneLine(firstLine(gone.Detail)))
	victim.loc, victim.state = nil, stateDead

	for _, c := range r.live() {
		loc := *c.loc
		alive, ok := r.obs.await(mark, liveGoneLimit, func(o runtime.Observation) bool {
			return o.Locator.Claim == c.token && o.Kind == runtime.Alive
		})
		if !ok || !sameLocator(alive.Locator, loc) {
			return fmt.Errorf("%s never reached alive at its recorded %s within %s", c.name, loc.Incarnation, liveGoneLimit)
		}
		for _, o := range r.obs.since(mark) {
			if o.Locator.Claim != c.token || o.Kind == runtime.Alive {
				continue
			}
			if o.Kind != runtime.Uncertain || !sameLocator(o.Locator, loc) {
				return fmt.Errorf("%s's observation before reaching alive is %+v, want only launcher-disconnected Uncertain at its recorded %s", c.name, o, loc.Incarnation)
			}
		}
		reg, err := r.awaitHelloAgain(c, restarted)
		if err != nil {
			return err
		}
		uid, err := r.kubectl("get", "pod", SandboxName(c.token), "-o", "jsonpath={.metadata.uid}")
		if err != nil {
			return err
		}
		s, err := r.getSandbox(SandboxName(c.token))
		if err != nil {
			return err
		}
		if uid != loc.Sandbox.PodUID || s.Generation != generations[c.name] {
			return fmt.Errorf("%s was relaunched: pod uid %s (recorded %s), Sandbox generation %d → %d", c.name, uid, loc.Sandbox.PodUID, generations[c.name], s.Generation)
		}
		note("runtime", "%s: alive with recorded %s; Sandbox generation %d unchanged", c.name, short(loc.Incarnation), s.Generation)
		note("harness", "%s: hello again at generation %d, token sha256 %s…", c.name, reg.gen, reg.hash[:12])
		note("operator", "%s: pod uid %s", c.name, short(uid))
	}
	for _, o := range r.obs.since(mark) {
		if o.Locator.Claim != victim.token && (o.Kind == runtime.Gone || o.Kind == runtime.NotRecordedProcess) {
			return fmt.Errorf("re-adoption observed %s for %s: %s", o.Kind, o.Locator.Claim, o.Detail)
		}
	}

	since := time.Now()
	resumed, err := r.resume(victim, victim.session)
	if err != nil {
		return fmt.Errorf("resume %s into the replacement pod from the session table: %w", victim.name, err)
	}
	if _, err := r.awaitRunning(victim, since); err != nil {
		return err
	}
	if resumed.Sandbox.PodUID == oldUID {
		return fmt.Errorf("%s resumed into the killed pod %s, which cannot still be there", victim.name, oldUID)
	}
	freshDisk, err := r.assertPodOwnedDisk(victim)
	if err != nil {
		return err
	}
	if freshDisk.uid == oldDisk.uid {
		return fmt.Errorf("the replacement pod's disk %s is the killed pod's own uid %s: a pod's disk goes with the pod", freshDisk.name, oldDisk.uid)
	}
	if lines, err := r.markerLines(victim); err != nil {
		return err
	} else if own := roleIncarnations(lines, victim.role); !slices.Equal(own, []string{resumed.Incarnation}) {
		return fmt.Errorf("the marker on the replacement pod's disk holds %s incarnations %v, want the resumed %s alone: the killed pod's disk, and its marker, are gone", victim.role, own, resumed.Incarnation)
	}
	note("runtime", "Resume(%s) into the replacement pod %s from its recorded session %s", victim.name, short(resumed.Sandbox.PodUID), victim.session)
	note("operator", "the disk %s is uid %s after the replacement, not the killed pod's %s, and is owned by %s; its marker holds the resumed incarnation alone",
		freshDisk.name, short(freshDisk.uid), short(oldDisk.uid), freshDisk.owner)
	return nil
}

func (r *liveRig) checkOrphanSweep() error {
	orphan, suspended := r.claim("orphan"), r.claim("second")
	if err := r.ensureRunning(r.claim("root")); err != nil {
		return err
	}
	if err := r.ensureSuspended(suspended); err != nil {
		return err
	}
	if err := r.ensureRunning(orphan); err != nil {
		return err
	}
	name, keep := SandboxName(orphan.token), SandboxName(suspended.token)
	if err := r.rt.ReconcileOrphans(r.ctx, r.known(orphan), time.Hour); err != nil {
		return err
	}
	for _, n := range []string{name, keep} {
		s, err := r.getSandbox(n)
		if err != nil || s.DeletionTimestamp != nil {
			return fmt.Errorf("Sandbox %s did not survive a sweep inside the grace: %v", n, err)
		}
	}
	note("runtime", "sweep with grace 1h, the orphan unrecorded: %s and the suspended %s survive", name, keep)
	time.Sleep(2 * time.Second)
	if err := r.rt.ReconcileOrphans(r.ctx, r.known(orphan), time.Second); err != nil {
		return err
	}
	if s, err := r.getSandbox(name); err != nil || s.DeletionTimestamp != nil {
		return fmt.Errorf("unrecorded %s of the live tree %s did not survive a sweep past the grace: %v", name, orphan.tree, err)
	}
	note("runtime", "sweep with grace 1s while its tree %s is live: %s survives", orphan.tree, name)
	r.trees.close(orphan.tree)
	r.stopRuntime()
	restarted := time.Now()
	if err := r.startRuntime(); err != nil {
		return err
	}
	note("runtime", "tree %s's cleanup recorded confirmed; listener and runtime replaced", orphan.tree)
	if err := r.rt.ReconcileOrphans(r.ctx, r.known(orphan), time.Second); err != nil {
		return err
	}
	if err := r.poll(liveGoneLimit, "orphan Sandbox "+name+" to be deleted", func() (bool, error) {
		_, err := r.getSandbox(name)
		return apierrors.IsNotFound(err), ignoreNotFound(err)
	}); err != nil {
		return err
	}
	for _, c := range r.claims {
		if c == orphan || c.state == stateNone || c.state == stateReleased {
			continue
		}
		s, err := r.getSandbox(SandboxName(c.token))
		if err != nil || s.DeletionTimestamp != nil {
			return fmt.Errorf("the sweep past the grace took known claim %s's Sandbox: %v", c.name, err)
		}
	}
	note("runtime", "sweep with grace 1s: %s deleted; every known claim's Sandbox, the suspended %s included, survives", name, keep)
	if err := r.awaitDiskGone(orphan); err != nil {
		return err
	}
	note("operator", "get pvc %s: none; the swept Sandbox took its pod, and the pod took its own disk", issueDiskName(orphan.token))
	orphan.loc, orphan.state = nil, stateReleased
	for _, c := range r.live() {
		if _, err := r.awaitHelloAgain(c, restarted); err != nil {
			return err
		}
	}
	return nil
}

func (r *liveRig) checkCleanupReapsTheIssue() error {
	if err := r.startRuntimeOnce(); err != nil {
		return err
	}
	root, worker := r.claim("root"), r.claim("worker")
	if err := r.ensureRunning(root); err != nil {
		return err
	}
	if err := r.ensureRunning(worker); err != nil {
		return err
	}
	loc := *worker.loc
	name := SandboxName(worker.token)
	if err := r.rt.Release(r.ctx, runtime.Known{Claim: worker.token, Locator: &loc}); err != nil {
		return fmt.Errorf("Release(%s): %w", worker.name, err)
	}
	worker.loc, worker.state = nil, stateReleased
	s, err := r.getSandbox(name)
	if err != nil {
		return err
	}
	if s.mode() != modeRunning {
		return fmt.Errorf("Release(%s) changed issue Sandbox %s to %s", worker.name, name, s.mode())
	}
	var last runtime.Observation
	var verdict error
	err = r.poll(liveGoneLimit, "root "+string(root.token)+" to read Alive after Release("+worker.name+")", func() (bool, error) {
		obs, err := r.rt.Probe(r.ctx, *root.loc)
		if err != nil {
			verdict = fmt.Errorf("probe root %s after Release(%s): %w", root.token, worker.name, err)
			return false, verdict
		}
		last = obs
		switch obs.Kind {
		case runtime.Alive:
			return true, nil
		case runtime.Uncertain:
			return false, nil
		}
		verdict = fmt.Errorf("root %s after Release(%s) is %s: %s", root.token, worker.name, obs.Kind, obs.Detail)
		return false, verdict
	})
	switch {
	case err == nil:
	case verdict != nil:
		return verdict
	case last.Kind != "":
		return fmt.Errorf("%w; last observation %s: %s", err, last.Kind, last.Detail)
	default:
		return err
	}
	select {
	case <-r.ctx.Done():
		return r.ctx.Err()
	case <-time.After(liveSettle):
	}
	settled, err := r.rt.Probe(r.ctx, *root.loc)
	if err != nil {
		return fmt.Errorf("probe root %s %s after it read Alive following Release(%s): %w", root.token, liveSettle, worker.name, err)
	}
	if settled.Kind != runtime.Alive {
		return fmt.Errorf("root %s read Alive after Release(%s), and %s later is %s: %s", root.token, worker.name, liveSettle, settled.Kind, settled.Detail)
	}
	disk, err := r.assertPodOwnedDisk(worker)
	if err != nil {
		return err
	}
	note("runtime", "Release(%s) ended only that role; issue Sandbox %s and root %s stayed Alive", worker.name, name, root.token)
	note("operator", "the pod's own disk %s: uid %s, %s, owned by %s", disk.name, short(disk.uid), disk.phase, disk.owner)

	if err := r.rt.CleanupTree(r.ctx, root.tree); err != nil {
		return fmt.Errorf("CleanupTree(%s): %w", root.tree, err)
	}
	for _, c := range r.claims {
		if c.tree == root.tree {
			c.loc, c.last, c.state = nil, nil, stateReleased
		}
	}
	if _, err := r.getSandbox(name); !apierrors.IsNotFound(err) {
		return fmt.Errorf("the issue Sandbox %s outlived its tree's cleanup: %v", name, err)
	}
	if err := r.awaitDiskGone(worker); err != nil {
		return err
	}
	r.trees.close(root.tree)
	note("runtime", "CleanupTree(%s) deleted issue Sandbox %s, handing nothing over", root.tree, name)
	note("operator", "get sandbox %s: NotFound; get pvc %s: none — the Sandbox took its pod, and the pod took the disk %s (uid %s) this issue's work was on",
		name, disk.name, disk.name, short(disk.uid))
	return nil
}

func (r *liveRig) checkIssueSuspendResume() error {
	c := r.claim("closed")
	if err := r.ensureRunning(c); err != nil {
		return err
	}
	name := SandboxName(c.token)
	old := *c.loc
	disk, err := r.assertPodOwnedDisk(c)
	if err != nil {
		return err
	}
	note("operator", "%s runs in pod uid %s on its pod's own disk %s (uid %s), owned by %s", c.name, short(old.Sandbox.PodUID), disk.name, short(disk.uid), disk.owner)
	if err := r.rt.SuspendIssue(r.ctx, c.issue, c.tree, func(context.Context) (bool, error) { return true, nil }); err != nil {
		return fmt.Errorf("SuspendIssue(%s): %w", c.issue, err)
	}
	c.loc, c.state = nil, stateSuspended
	if _, err := r.getSandbox(name); !apierrors.IsNotFound(err) {
		return fmt.Errorf("the closed issue's Sandbox %s is still there: %v", name, err)
	}
	if err := r.awaitDiskGone(c); err != nil {
		return err
	}
	note("runtime", "SuspendIssue(%s) deleted Sandbox %s once its pod was gone", c.issue, name)
	note("operator", "get sandbox %s: NotFound; get pvc %s: none — the close left the issue neither", name, issueDiskName(c.token))

	since := time.Now()
	loc, err := r.resume(c, c.session)
	if err != nil {
		return fmt.Errorf("Resume(%s) after its issue was closed, from the session the table holds: %w", c.name, err)
	}
	reg, err := r.awaitRunning(c, since)
	if err != nil {
		return err
	}
	if loc.Sandbox.PodUID == old.Sandbox.PodUID || reg.hash != tokenHash(c.bootToken) {
		return fmt.Errorf("the resumed %s is in pod %s registering %s, want a pod other than the closed %s with generation %d's token",
			c.name, loc.Sandbox.PodUID, short(reg.hash), old.Sandbox.PodUID, c.gen)
	}
	fresh, err := r.assertPodOwnedDisk(c)
	if err != nil {
		return err
	}
	if fresh.name != disk.name {
		return fmt.Errorf("the new pod's disk is %s, not %s: Kubernetes names a pod's ephemeral claim for the pod, whose name the issue fixes", fresh.name, disk.name)
	}
	if fresh.uid == disk.uid {
		return fmt.Errorf("the disk %s is the closed issue's own uid %s: the close deleted it, so this one is a fresh claim of the same name", fresh.name, disk.uid)
	}
	agent, err := r.agentEnviron(c)
	if err != nil {
		return err
	}
	if agent[launcher.WorkspaceRecreatedVariable] != "true" {
		return fmt.Errorf("the resumed agent has %s=%q, want true: its workspace was provisioned on a disk made after its session was recorded",
			launcher.WorkspaceRecreatedVariable, agent[launcher.WorkspaceRecreatedVariable])
	}
	lines, err := r.markerLines(c)
	if err != nil {
		return err
	}
	if own := roleIncarnations(lines, c.role); !slices.Equal(own, []string{loc.Incarnation}) {
		return fmt.Errorf("the marker on the new disk holds %s incarnations %v, want the resumed %s alone", c.role, own, loc.Incarnation)
	}
	note("runtime", "Resume(%s) from %s made Sandbox %s afresh and started pod %s", c.name, c.session, name, short(loc.Sandbox.PodUID))
	note("operator", "the disk %s is uid %s, owned by %s, not the closed issue's %s; the agent's %s=true, and the marker holds its resumed incarnation alone",
		fresh.name, short(fresh.uid), fresh.owner, short(disk.uid), launcher.WorkspaceRecreatedVariable)
	return nil
}
