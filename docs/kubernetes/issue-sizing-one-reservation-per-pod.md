# Issue sizing: one reservation per pod

Every container of a Legion pod carries a cpu and memory limit with a request no greater than it (`requirements`, `internal/daemon/kubernetes.go`), and an ephemeral-storage limit with an ephemeral-storage request no greater than it, smaller at the defaults (the node-disk bound, below): an issue pod's `roles` container and init container carry the issue pod's one reservation (`runtime.kubernetes.resources.issue`, the daemon's default where the file sets none — [Configuration](configuration.md#configuration)), the controller's launcher the controller's (`runtime.kubernetes.resources.controller`), and the image probe's one container its own fixed 500m / 1Gi, request equal to limit (`probeReservation`, [Configuration](configuration.md#configuration)).
At the default an issue pod reserves 2 CPU and 8 GiB, the init container adding nothing:
a pod's effective request is the larger of its containers' sum and its largest init container, and both carry the same reservation.
Every pod reserved is what the `resource-limits` row of [The deployment's capability report](the-deployments-capability-report.md#the-deployments-capability-report) measures, so on a Kubernetes deployment it is `present` with or without a `resources` block;
its detail names the pods, if any, that are `Burstable`.

One number frees nothing at run time.
Under gVisor every process of a pod already used whatever the pod had free (below), so the pod's peak must fit its reservation:
an issue pod on the production cluster that still ran its own builds, measured at 1-minute resolution, used its whole 19Gi for minutes while its reviewer ran a review (2026-10-21).

**Guaranteed or Burstable.**
The kubelet's QoS class reads cpu and memory alone (the disk bound's request under its limit changes no pod's class).
A deployment that sets no `cpu_request` or `memory_request` below its limit runs only `Guaranteed` pods:
each reserves its peak for its whole life and bursts past nothing, and it is never the class the kubelet evicts first under node memory pressure.
An issue pod given a lower request — `issue: {memory: 32Gi, memory_request: 8Gi}`, for issues whose `lean` processes each map a few GiB at import and can pass 20 GiB on a large proof, but which use little between builds
— is `Burstable`, as is the controller's pod given a lower `controller` request; the image probe pod stays `Guaranteed`.
The init container carries the same reservation, so it never raises the pod's effective request above the `roles` container's.
The scheduler and the pool's limits count the requests, so more pods fit a node and a request-billed cluster bills less.
The cost is that the burst is not reserved:
a node whose pods together use more memory than it has is under memory pressure, and the kubelet evicts `Burstable` pods using more than their request before any `Guaranteed` pod, or the kernel OOM-kills the container.
Either stalls the tree as an OOM kill of a `Guaranteed` pod does — the pod is relaunched and its roles resume their sessions, but the turn in flight is lost.
Request at least what the issue's roles need to boot and to idle together, and set a `Burstable` pod only where losing a turn under pressure is cheaper than reserving the peak.

On GKE Autopilot, which bills a pod by its requests, a pod on the default general-purpose platform or the `Balanced` or `Scale-Out` class is honoured a request below its limit only in a cluster that supports bursting:
GKE 1.30.2-gke.1394000 or later on cgroup v2, with the GKE-managed `efficiency-daemon` DaemonSet running (`kubectl get daemonset -n kube-system efficiency-daemon`);
a cluster that does not support it sets each limit to the request, so the issue pod above would run `Guaranteed` at an 8Gi limit ([Resource requests in Autopilot](https://docs.cloud.google.com/kubernetes-engine/docs/concepts/autopilot-resource-requests#resource-limits), "Setting resource limits in Autopilot").
A pod that requests an accelerator or a specific machine series (the `Performance` class) can burst on any GKE version that supports that hardware.
Where it can burst, a general-purpose, `Balanced` or `Scale-Out` pod bursts only into the node's burstable capacity
— the sum of the requests of the pods on that node, plus a small buffer Autopilot adds for its system pods
— and GKE terminates containers in lower-QoS pods first when memory use passes it;
a `Performance`-class or accelerator pod bursts into the node's allocatable instead ([Configure Pod bursting in GKE](https://docs.cloud.google.com/kubernetes-engine/docs/how-to/pod-bursting-gke#burstable-capacity), "Bursting availability in GKE" and "Burstable capacity in GKE").
That node is itself sized from the requests:
GKE adds up the cpu, memory and ephemeral-storage requests of the pods and DaemonSets that will run on the new node and rounds them up to the nearest machine type in the series that holds them, and Autopilot bills that VM ([Optimize Autopilot Pod performance by choosing a machine series](https://docs.cloud.google.com/kubernetes-engine/docs/how-to/performance-pods#how-gke-selects-machine-type), "How GKE selects a machine type" and "Pricing"; all three pages read 2026-10-18).
So on Autopilot every class sets the burst ceiling from the requests.
An issue pod carries `cluster-autoscaler.kubernetes.io/safe-to-evict: "false"` only while its reservation is `Guaranteed`, and the controller's pod carries it whatever its reservation ([Anatomy of a Sandbox pod](anatomy-of-a-sandbox-pod.md#anatomy-of-a-sandbox-pod)).
A pod carrying it gets a node of its own on Autopilot whenever possible, so on the general-purpose platform its ceiling is about its own requests, whatever its limits say.
A `Burstable` issue pod carries it not at all:
`issue: {memory: 32Gi, memory_request: 8Gi}` requests 8Gi under a 32Gi limit, asks for no extended run time, and so shares a node and bursts into that node's burstable capacity rather than into a node of its own.
That burst is not reserved:
GKE terminates containers in lower-QoS pods first once the pods of a node pass its burstable capacity, and the cluster may also end such a pod to repack a node, which costs the turn in flight and the work its roles did not push, unless its disk is a kept volume ([The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod)).
On a `Performance` node the ceiling is those requests rounded up to a machine type, and a lower request still picks a smaller, cheaper VM.
To give an issue real headroom on Autopilot, raise its request rather than its limit alone.

The `issue` default is the size INFRA's issue pods have run at since dispatch://INFRA-3504's roll (read 2026-11-25), with heavy builds and whole test suites run outside the pod ([Configuration](configuration.md#configuration)).
An issue pod on the production cluster that still ran its own builds was measured on 2026-10-09, under `GOMAXPROCS=3`:
`go test ./...` of `packages/daemon` peaked at about 1.45 GiB of summed RSS, a cold `go build ./...` at about 0.97 GiB, `bun test` of a plugin package at about 1.2 GiB, Biome and `bun install` at about 0.8 GiB each and `tsc` at about 0.75 GiB.
A role's Oh My Pi process was about 1 GiB after half an hour of work, and a headless Chromium's largest process about 0.45 GiB.
A role's Go test lane, its agent and a browser summed to about 3.9 GiB, and a `Guaranteed` pod OOM-killed mid-turn stalls its tree.
A deployment whose roles still run heavy builds and whole test suites in the pod sizes `issue` from those readings, not from the default.

Legion sets no affinity itself (GKE Autopilot adds its own to an annotated pod, [Anatomy of a Sandbox pod](anatomy-of-a-sandbox-pod.md#anatomy-of-a-sandbox-pod)):
each pod owns its volume and shares nothing with another pod, so the scheduler bin-packs it wherever a node of the cluster has room for its reservation, and Karpenter adds a node under its NodePool's limits when none has, of the smallest type that NodePool's requirements allow.
In production (read 2026-10-08) those were the `legion` NodePool's `instance-cpu Gt 3` and `instance-memory Gt 65535`, so its floor was an 8-vCPU, 64 GiB type whose allocatable is about 7.9 CPU and 60.8 GiB:
a 2 CPU / 8 GiB issue pod fits, three per node (7.9 / 2 by cpu, where 60.8 / 8 would place seven), cpu the binding dimension.
On GKE Autopilot the controller's pod and each `Guaranteed` issue pod tends to get a node of its own instead ([Anatomy of a Sandbox pod](anatomy-of-a-sandbox-pod.md#anatomy-of-a-sandbox-pod)), so node count there tracks the count of those pods rather than this three-per-node packing;
a `Burstable` issue pod asks for no node of its own and shares one.
`karpenter.sh/do-not-disrupt` is the AWS scheduler's annotation, and every Legion pod carries it whatever its reservation.
Karpenter therefore consolidates and drifts no node a Legion pod runs on, as before this release.
So an AWS deployment gains the uncharged continue from this release, and no repacking of its pods.
The scheduler puts a pod with a kept volume only in the zones of the first pod that mounted its claim, one zone for a zonal disk and two for a regional disk, wherever else a node has room ([A kept volume on a microVM pod](a-kept-volume-on-a-microvm-pod.md#a-kept-volume-on-a-microvm-pod)).
The **controller's** pod, whose Sandbox owns its claim, and an issue pod with a kept volume are the pods that wait on a volume when they are relaunched onto another node:
each one's `ReadWriteOnce` volume must detach from the old node first, which shows as transient `FailedAttachVolume` or `Multi-Attach` events until the old pod is gone; then it runs on.
Every other **issue** pod waits on neither: its disk is the pod's own generic ephemeral volume, so a replacement takes no predecessor's claim and nothing detaches (INFRA-80).
What it may wait on instead is the predecessor's claim being *reaped*
— the kubelet and the garbage collector removing it with its pod
— which is a different mechanism with different events, and which [The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod) covers.

Under gVisor the container cgroup changes nothing inside the sandbox:
`runsc` sizes the sandbox from the pod's cgroup, so inside a pod `nproc` is max(2, ⌈Σ cpu limits⌉)
— except on GKE Autopilot's container-optimized compute platform, where a sandboxed pod reads `nproc` 2 whatever it reserves and whatever its host holds (measured 2026-11-05 at 2, 2.5, 3, 4 and 6 CPU, each on an 8-vCPU node, dispatch://INFRA-928/artifact/measurements-2026-11-05-md):
there the pod's own cgroup cpu quota (`cpu.cfs_quota_us`/`cpu.cfs_period_us`) read Σ cpu limits exactly at each of those sizes, which is why that quota, not `nproc`, is what [the live proof](../../packages/daemon/internal/runtime/sandbox/live_lifecycle_test.go) asserts there,
while a pod of the same cluster placed on a node of a named machine series (`cloud.google.com/machine-family`) read 3 at a 3-CPU limit, its whole reservation, where the rule above holds
— and `/proc/meminfo`'s `MemTotal` is about Σ memory limits of the pod's containers, and an active role may use the pod's whole reservation while its siblings idle.
The reservation is the pod's working set, and its request is what the scheduler counts.
Measured on INFRA's pool on 2026-11-05, a pod's own processes on that platform reached about 1.3 to 1.9 cores whether the pod reserved 2, 2.5 or 3 CPU (1.321, 1.367 and 1.392 cores over 300-second runs on one node, and 1.8227 cores in a running issue pod at a 3-CPU limit), so reserving more cpu there bought that workload little more work ([kubernetes/kubernetes#91665](https://github.com/kubernetes/kubernetes/issues/91665), "Actual CPU capacity is lower than assigned CPU capacity when gVisor sandbox is enabled").

**The bound.**
Concurrently running issue pods are bounded by the nodes the NodePool's `limits.cpu` and `limits.memory` let Karpenter make: Karpenter counts each node's whole capacity against those limits, not the pods' requests, and stops making nodes once a limit is reached ([NodePools](https://karpenter.sh/docs/concepts/nodepools/), `spec.limits`).
Karpenter checks the limits eventually consistently, because it provisions in parallel, so a rapid scale-out can make nodes past a limit (the same page).
At the defaults three pods fit a floor node, so `limits.cpu: 256` makes about 32 floor nodes and places about 96 two-CPU pods (less what the nodes' daemonsets hold), and a larger instance type places more, up to the 128 two-CPU pods that 256 CPU holds; `limits.memory` divided by 64 GiB, a floor node's memory, bounds the nodes too when that is the smaller, three pods to each (a `Burstable` issue pod's lower request places more on each node)
— where the tree-volume layout ran one tree per node, each pinned to a node of its own.
`admission_cap` gates the slot grants of the issues the daemon starts, not the pods: an issue on a positional plan holds no admission slot in `accepting`, `retro` or `merging` unless it has a live binding to the effective review approval of its head, while an issue on a task plan keeps its slot in every phase of its workflow, whatever the binding.
A wait on another issue can also give back the slot of an issue on a positional plan, but not in those three phases; an issue on a task plan keeps its slot through a `blocked_by` wait and through a declared wait ([Admission and the `legion` label](../site/src/content/docs/legion/concepts.md#admission-and-the-legion-label)).
A P0 issue holds a slot that `admission_cap` does not count; `admission_p0_bound`, where the configuration sets it, gates only new P0 grants, so a lower bound takes no slot back from the P0 issues that hold one (the same section).
Both are gates on a grant, and a slot that a declared wait released comes back without a free one, so the issues holding a slot other than P0 can outnumber `admission_cap` (`capHold` in `internal/admit/admit.go`).
The pod of an issue on a positional plan can stand where it holds no slot: through an acceptance, retro or merge with no binding; while it waits on another issue, from the release of its slot for that wait until it takes a slot again; while it owes its worker a start and waits in the line for a slot; and in `verifying`, from its merge to its close, which also waits for its production check where the project asks for one.
The close of an issue on either kind of plan releases its slot, but not always its pod: for example, a closed issue's pod stands while a look of its production check or its retro after the close is open, and a pod built again for a child that left the workflow while its tree runs on stands while a role of it is in a turn, owed a delivery or doing background work ([Releasing a pod nothing uses](releasing-a-pod-nothing-uses.md#releasing-a-pod-nothing-uses)).
So count the pods, not the slots.
An issue pod stands, once a role start builds it, until one of the ends in [The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod) has removed it, whether or not a claim of the issue is live: a pod whose teardown is still queued or running still stands, and no timer ends a pod for idle time ([Releasing a pod nothing uses](releasing-a-pod-nothing-uses.md#releasing-a-pod-nothing-uses)).
The issue pods a deployment runs at once are the started issues whose pod no such end has removed yet; the slots bound only the part of that number that holds one.
A started issue has no pod before its first role start, and an issue the daemon has not started has no slot and no pod: a child it has not started yet, and any issue of a tree whose root still waits in the line.
A pod for which no node has room and no NodePool may add one stays `Pending`, unscheduled;
once it has been for longer than `worker_boot_timeout_seconds` the boot watchdog reads it dead ([Liveness rules](liveness-rules.md#liveness-rules)), one launch failure, its relaunch meets the same nodes, and the claim fails once its launch failures run out
— no later than its registration deadline.
Two pods beside the issue pods count against the same limits:
the image probe pod, its own 500m / 1Gi, present during a preflight or a live boot probe;
and, under `controller: daemon`, the controller's pod, 1 CPU / 4Gi at the default, for as long as the daemon runs.
Size the NodePool's limits for the nodes those issue pods need, three default issue pods to a floor node, plus room for those two pods.
An issue on a positional plan in `accepting`, `retro` or `merging` can keep its pod with no slot if the effective review approval of its head does not bind one.
An issue on a positional plan that released its slot to wait on another issue, or a merged one in `verifying` until its close, can also keep a pod without a slot.
A closed issue on either kind of plan can also keep its pod without a slot, as the close above says.

A NodePool with no room for the probe pod itself does not refuse the boot.
The probe pod stays `Pending` with `PodScheduled=False Unschedulable`;
once it has been so for longer than `worker_boot_timeout_seconds` — the same bound the liveness rules give an issue pod, long enough for Karpenter to add a node when the NodePool's limits allow one, so a NodePool scaling up from cold is not read as full
— the attempt ends waiting on capacity (`stuck`, `internal/runtime/sandbox/probe.go`).
That stop can always fire within the attempt:
the attempt's own budget is derived from `worker_boot_timeout_seconds` whenever `slow_command_timeout_seconds` would otherwise leave it less room (`ProbeBudget`, [Image size and pull time](image-size-and-pull-time.md#image-size-and-pull-time)), so the attempt outlives the boot timeout by construction.
Ending the attempt, its Sandbox deleted, the daemon logs `boot probe is waiting on capacity; running it again` with `probe=worker image`, the pod's name and the scheduler's own reason in `detail` (`probe pod
legion-probe-<project>-<digest12> is Unschedulable: 0/83 nodes are available: 25 Insufficient cpu …`) and `retryIn`, the probe's longest interval, 5 min.
It then creates the probe Sandbox again, as many times as it takes:
such a wait is counted against none of the probe's six attempts (`bootprobe.Run`, `Outcome.Waiting`), since nodes with no room say nothing about the image and a daemon that exited would not make room.
The daemon stays up through it, but serves nothing yet:
the probe runs before the API is served (`plan.probe` precedes `serve` in `internal/daemon/daemon.go`), so `legion state` answers nothing while the probe waits, and the log is where the wait shows.
Once a probe pod is placed and passes, the `pool-capacity` row of [The deployment's capability report](the-deployments-capability-report.md#the-deployments-capability-report) records how many attempts waited and the scheduler's last reason, open until `capabilities.decided.pool-capacity` names a reason;
a boot whose probe pod scheduled at its first attempt reads it `present`.

**The node-disk bound.**
Pods of unrelated trees share a node, and what an issue pod writes outside every volume
— the `roles` container's root filesystem (the image's own content and whatever a recipe writes outside the told directories) and the `role-homes` disk `emptyDir`, which holds each role's config home (the issue's temporary directory, its cache and data homes and bun's install cache are one set its roles share on the issue's volume, each role's own `/tmp` and `/var/tmp`, its home layer outside a microVM and each agent's state home are separate directories there, and the two Go caches are one pair on that volume shared by the issue's roles)
— is the node's disk, the node's allocatable ephemeral storage (its root volume; read it with `kubectl get node <n> -o
jsonpath='{.status.allocatable.ephemeral-storage}'`).
That disk must hold the sum of the pods' actual disk use, which Σ of their `ephemeral_storage` limits bounds above:
an issue pod's limit is 80Gi at the default, its request 6Gi.
A pod past its limit is evicted — the offending issue's pod alone
— rather than the node reaching `DiskPressure`, where the kubelet evicts by its own ranking and another tree's pod can go.
The request is what the scheduler counts against the node's allocatable ephemeral storage;
at the default 6Gi it binds little, so a node's disk can be oversubscribed by the pods' limits.
In production (read 2026-10-09) the Legion node class carries one 700Gi gp3 root device, and a node's allocatable ephemeral storage is about 629 GiB of it;
with CPU and memory placing about three issue pods per node at the defaults, their limits sum to about 240Gi of those 629 GiB, so the bound has room before any request is raised.
An operator with a known root volume raises `ephemeral_storage_request` toward the issue's expected use so the scheduler reserves disk and places no pod a full node could not hold.

**GKE Autopilot's bound is per pod, not per node.**
The node-disk framing above is AWS/self-managed EKS's:
ephemeral storage there is the shared node's own root volume, and raising `ephemeral_storage_request` toward an issue's real use is an operator's own call, bounded only by what the node has.
GKE Autopilot has no such headroom: Warden, its admission webhook, caps ephemeral storage at 10Gi
for the sum of a pod's main containers and 10Gi for each init container, and it clamps a
container's limit to its request.
The init container carries the pod's reservation and adds nothing against that cap, so a GKE
deployment sets `issue: {ephemeral_storage: 10Gi, ephemeral_storage_request: 10Gi}`:
the issue pod's whole 10Gi, shared by its roles.
