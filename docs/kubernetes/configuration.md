# Configuration

```yaml
runtime:
  kubernetes:
    namespace: legion
    image: ghcr.io/cybermonklabs/legion-worker@sha256:<64 hex>   # digest only
    storage_class: gp2          # required: the issue volumes' class (the cluster has no default)
    issue_volume: 50Gi          # default 50Gi; one volume per issue, and one for the controller's pod
    kubeconfig: /home/ubuntu/.kube/legion-daemon-production   # relative to legion.yaml's directory; its user may be an exec command (below)
    context: legion-daemon@example   # required when the kubeconfig sets no current context
    scheduling:                 # optional: every pod's whole placement on the cluster's general nodes
      node_selector: {}         # as written; it may not name legion.dev/pool, the retired Legion pool's label
      tolerations: []
      priority_class: legion
    sandbox:                    # optional: the sandbox of the project's issue pods and of its controller's pod (docs/kubernetes/pods-in-microvms.md)
      type: gvisor              # default gvisor; microvm needs a microvm block that names its ComputeClass
    resources:                  # optional; two keys, each a pod's reservation: cpu and memory limits, each requested
                                # in full unless cpu_request or memory_request sets less (Issue sizing: Guaranteed
                                # or Burstable), so every pod is covered for the resource-limits capability with or
                                # without this block, and an ephemeral-storage limit over a smaller request (the
                                # pod's bound on the node's disk)
      issue: { memory: 32Gi, memory_request: 8Gi }   # every issue pod: Burstable, reserves 8Gi, may use 32Gi
      controller: { cpu: 2, memory: 8Gi }  # controller: daemon only
    pod:                        # the operator's: env, volumes, mounts, ServiceAccount (docs/kubernetes/operator-configuration.md)
      service_account: <the ServiceAccount this deployment's pods run as>
      controller_service_account: <optional, controller: daemon only: the ServiceAccount the controller's pod runs as instead>
      env: { PI_CONFIG_FILES: /etc/legion-operator/overlay.yml }
      volumes: [...]
      volume_mounts: [...]
    repository_cache:           # optional: the cache of each repository a live record names (docs/kubernetes/the-repository-cache.md)
      volume: 20Gi              # default 20Gi; the cache's own volume, which holds the bare clone
      refresh_minutes: 10       # default 10; the least time between the cache's fetches from GitHub, which push notices, issue pods' tips and an hourly backstop start
      retain_hours: 168         # default 168; how long a cache outlives the last live record that names its repository
      resources: { cpu: 1, memory: 4Gi, ephemeral_storage: 2Gi, ephemeral_storage_request: 1Gi }   # the defaults
      bucket: example-legion-packs                # optional with service_account: a Cloud Storage bucket name or s3://<bucket>
      service_account: legion-repository-cache   # optional, with bucket: the ServiceAccount the cache pods alone run as, never pod.service_account
    setup: [/bin/sh, -c, '<command>']   # optional: run in every role's namespace before each start of its Oh My Pi (below)
    test_postgres: true         # optional, default false: every issue pod's roles container serves its own PostgreSQL for tests (docs/kubernetes/a-test-database-in-the-pod.md)
    test_postgres_disk: 20Gi    # optional, default none: the test database's own disk, a generic ephemeral volume of this size, at least 4Gi, that the pod's ephemeral-storage limit does not count; needs test_postgres: true (docs/kubernetes/a-test-database-in-the-pod.md)
    memory_guard:               # optional: the memory guard in each gVisor issue pod's launcher and in the gVisor controller pod's; a microVM pod's launcher, an issue pod's or the controller's, runs the guest watch instead (docs/kubernetes/the-memory-guard-in-an-issue-pod.md, docs/kubernetes/the-memory-guard-in-the-controllers-pod.md, and docs/kubernetes/memory-in-a-microvm-pod.md)
      issue_pods: { enabled: true, act_percent: 75, floor_percent: 10, wait_seconds: 5, interval_milliseconds: 100 }   # the defaults; far below act_percent the guard waits up to 1 second between two readings, also where interval_milliseconds is less
      controller_pod: { enabled: true, act_percent: 85, floor_percent: 10, wait_seconds: 1, interval_milliseconds: 100 }   # the defaults; read by the gVisor controller's pod under controller: daemon
    volume_trim: { enabled: true, high_percent: 85, low_percent: 70, min_age_minutes: 15, interval_seconds: 60 }   # optional, the defaults: the cache trimmer in each issue pod's launcher (below)
bind: <the daemon host's own address, or 0.0.0.0 once advertise_host names one>
advertise_host: <optional: a stable Service name, e.g. legion-daemon-<project>.<namespace>.svc, every pod dials instead of bind, at worker_stream_port>
worker_stream_port: <the port advertise_host or bind serves it on>
daemon_url: http://<the address pods reach the daemon at>:<the daemon's own port>
capabilities:                   # optional: the deployment capabilities decided by name, with the reason (docs/kubernetes/the-deployments-capability-report.md); a gap is reported, never refused
  decided: { secrets: "<reason>", model-fallback: "<reason>", resource-limits: "<reason>", pool-capacity: "<reason>", repository-cache-room: "<reason>" }
caller_records:                 # optional: the project's caller record, which the model gateway reads for a call's class (Caller records, below)
  issuer: https://container.googleapis.com/v1/projects/<project>/locations/<region>/clusters/<cluster>   # required: the exact iss of the pods' projected ServiceAccount tokens
```

`kubeconfig` names the kubeconfig the runtime reaches its cluster through, and `context` the context in it.
With no `kubeconfig`, the runtime reads the in-cluster credentials of the daemon's own pod (`kubeClient`, `packages/daemon/internal/daemon/kubernetes.go`).
The kubeconfig's user may hold no token and be an `exec` command of `client.authentication.k8s.io/v1` instead, the shape a cloud's own plugin writes.
The runtime runs that command when it needs a token and sends the token the command prints, in an `ExecCredential`, as the bearer of its requests (`TestKubeClientCallsTheExecCommandOfItsUser`), so no token is stored in the file.
[Moving a project's pods to another cluster](moving-a-projects-pods-to-another-cluster.md#moving-a-projects-pods-to-another-cluster) reaches the other cluster this way.

Every container of every Legion pod carries a cpu and memory limit and a request no greater than it, and an ephemeral-storage limit, its bound on the node's disk, over a smaller ephemeral-storage request.
`runtime.kubernetes.resources` takes exactly two keys:
`issue`, the one reservation every issue pod's `roles` container and its init container carry, and `controller`, the daemon-launched controller's pod's, only under `controller: daemon`.
Each takes the six fields `cpu` and `memory` (the limits), `cpu_request` and `memory_request`, `ephemeral_storage` (the limit) and `ephemeral_storage_request`, any of them.
A limit the file leaves out takes the daemon's default (`config.DefaultResources()`, `packages/daemon/internal/config/kubernetes.go`);
a `cpu_request` or `memory_request` it leaves out takes the file's limit where it set one, else the default's request (`settledRequest`), so a file that raises `memory` alone is requested in full.
With no request set below a limit, as at the defaults, every Legion pod is `Guaranteed`;
a lower request makes that pod `Burstable` ([Issue sizing](issue-sizing-one-reservation-per-pod.md#issue-sizing-one-reservation-per-pod), "Guaranteed or Burstable").

| key | cpu (limit / request) | memory (limit / request) | ephemeral-storage (limit / request) |
| :--- | :--- | :--- | :--- |
| `issue` | 2 / 2 | 8Gi / 8Gi | 80Gi / 6Gi |
| `controller` (`controller: daemon`) | 1 / 1 | 4Gi / 4Gi | 10Gi / 1Gi |
| the image probe (fixed, not a `resources` key) | 500m / 500m | 1Gi / 1Gi | 5Gi / 1Gi |

The `issue` default is the size INFRA's issue pods have run at since dispatch://INFRA-3504's roll (read 2026-11-25), with heavy builds and whole test suites run in CI or where the deployment's instructions send them, not in the pod (`packages/daemon/internal/prompts/roles/pod.md`).
One number frees nothing at run time: under gVisor every process of a pod already used whatever the pod had free, so the pod's peak must fit its reservation
— an issue pod that still ran its own builds, measured at 1-minute resolution, used its whole 19Gi for minutes while its reviewer ran a review (2026-10-21).
On GKE Autopilot the cap is 10Gi of ephemeral storage for the main containers' sum and 10Gi for each init container (server dry runs, 2026-10-24), and GKE clamps a container's limit to its request, so a GKE deployment sets `issue: {ephemeral_storage: 10Gi, ephemeral_storage_request: 10Gi}`.

The image probe pod's reservation is the daemon's own and no issue pod's share (`probeReservation`, `packages/daemon/internal/daemon/kubernetes.go`):
`legion probe-image` starts one Oh My Pi at a time, runs no lane, and checks the image's capability rows and the roles' overlays.
The live probe must pass before the daemon serves unless the daemon accepts a [matching preflight verdict](probing-a-configuration-before-the-daemon-boots-on-it.md#reuse-the-probe-verdict-during-a-rollout).
Leave enough capacity for the probe pod; a pool with no room for it can block preflight or boot ([Issue sizing](issue-sizing-one-reservation-per-pod.md#issue-sizing-one-reservation-per-pod), "The bound").

At the defaults an issue pod reserves 2 CPU and 8 GiB, an ephemeral-storage limit of 80Gi and a request of 6Gi.
`issue_volume` sizes each issue pod's own disk:
the clone, the workspace, uv's Pythons and packages, and everything a role writes without being told where to put it.
Four of those directories are the issue's, one set its roles share
— `/legion/scratch/tmp`, `/legion/scratch/cache`, `/legion/scratch/data` and `/legion/scratch/bun/install/cache`, the cache home holding the issue's one Playwright browser registry, a Chromium about 400 MB, and the bun install cache's cold fill for this repository 1.4 GB
— beside the Go pair this change adds, the build and module caches at `/legion/go/build` and `/legion/go/mod`, 1.3 GiB and 931 MiB for this repository after `go test -count=1 ./...` over `packages/daemon` alone
— the figure an operator sizes from, because roles run tests
— where a cold `go build ./...` of that same module with nothing tested leaves 751 MiB and 375 MiB, the reproducible cold-build measurement that [Anatomy of a Sandbox pod](anatomy-of-a-sandbox-pod.md#anatomy-of-a-sandbox-pod) records beside it.
One directory is per agent, its state home at `/legion/scratch/state/<agent>`, holding Oh My Pi's logs, Chromium's `browser-profiles` and the plugin generation an installing launch puts there;
it is per agent for a mechanism, not isolation, since every role of the issue can write it:
Oh My Pi names its browser broker's lock from the state root, the name is an abstract unix socket, an abstract socket name is one name across a network namespace, and every role of a pod shares the pod's, so one state home would block every agent's broker but the first.
An operator's arithmetic is therefore the issue's: one set of four, one Go pair, and one state home per agent the issue runs.
The project controller's pod has a volume of the same size — its Sandbox's own, not its pod's — holding the scratch of its one role, and nothing prunes that volume: the controller's launcher serves its one role, and its cache trimmer is given no settings and deletes nothing (`serveVolumeTrim`, `packages/daemon/internal/launcher/launcher.go`).
On an issue pod, the caches its cache trimmer holds are the only part of `/legion/scratch` that anything prunes ("A cache trimmer in each issue pod's launcher process" below): the rest grows for the life of the disk it sits on, which is the life of the pod, or the issue's time in the workflow on a kept volume, and this change raises `issue_volume`'s default from `20Gi` to `50Gi` (`defaultIssueVolume`, `packages/daemon/internal/config/kubernetes.go`)
— a default that each project without its own `issue_volume` takes, so for such a project the apply this change needs is the image digest alone, with no deployment edit.
The size rides in the pod's own ephemeral claim template, evaluated when the kubelet creates the claim, so a pod the daemon renders after that apply gets the configured size, 50 GiB by default, while a pod already running keeps the size it started with and a pod recreated from an existing Sandbox's template gets that template's size ([The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod)).
A kept volume's size is in its Sandbox's claim template, which cannot change, so a change of `issue_volume` gives each kept pod's issue a new, empty volume at its first launch after that pod ends that can replace the Sandbox ([A kept volume on a microVM pod](a-kept-volume-on-a-microvm-pod.md#a-kept-volume-on-a-microvm-pod)).
For an issue admitted under `codex_issues`, a change of `issue_volume` replaces nothing: the issue's launches refuse until the old size is back, and its volume stays ([A kept volume on a microVM pod](a-kept-volume-on-a-microvm-pod.md#a-kept-volume-on-a-microvm-pod)).
The disk size is one of the keys of the `legion.dev/pod-shape` record a Sandbox carries ([The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod)), and it is drift that drains: a running issue pod keeps the size it started with until it is next made, while the controller's pod, which no round covers, takes it at its next launch that installs no plugin.
That fits by the arithmetic alone: the shared layout's worst case for an issue that works every one of its roles is about 8.5 GiB
— one temporary directory, one cache home, one data home, one bun install cache and one Go pair
— against live volumes measured at 2.1 to 2.7 GiB of their 20 (01:45Z on 2026-10-21).
A larger figure is on record and is not a production one:
the volume this change was written on reached **17 GiB of its 20, 3.0 GiB free** (01:32Z on 2026-10-21) with 14 GiB of that in six per-role copies of the Go build and module caches
— an intermediate layout no shipped image ever produced, since a role at the merge base is told no `GOCACHE`, no `GOMODCACHE` and no `BUN_INSTALL_CACHE_DIR`, and the Go pair is new on the volume here.
A disk that dies with its pod fills no slower than one that outlived it:
the same clone, the same caches, the same size, and a single pod's life is long enough to fill 50 GiB, since a pod lives as long as the issue runs without being stopped or replaced.
A kept volume outlives the issue's pods, so what each pod writes outside the trimmer's caches stays on it for the issue's whole time in the workflow ([A kept volume on a microVM pod](a-kept-volume-on-a-microvm-pod.md#a-kept-volume-on-a-microvm-pod)).

A cache trimmer in each issue pod's launcher process deletes the oldest entries of four of those directories when the volume reaches a mark, and leaves everything else on the volume alone; the controller's pod trims nothing.
The controller's launcher builds a trimmer too, but the controller's answer from the daemon carries no trimmer settings, so that trimmer reads, deletes and reports nothing (`serveVolumeTrim`).
Every `interval_seconds`, 60 by default, it reads the volume with one `statfs` and compares the used bytes over the used plus the available bytes, which is the fraction `df` prints, against two marks.
It compares that fraction unrounded, and `df` rounds its percentage up, so `df -h /legion` in the pod can print a number less than one point above the fraction the trimmer acted on: `df` printed 10% on a volume whose fraction was 9.26 per cent (`packages/daemon/internal/launcher/volumeusage.go`), and a volume `df` shows at 85% can still be below the default high mark.
At or above `high_percent`, 85 by default, it sweeps, unless the sweep before it freed under one point of the volume and was not stopped by the settings, which holds sweeping off for the next ten intervals: it lists every eligible entry of the four roots with its time and deletes them oldest first, and it stops at the first fresh reading at or below `low_percent`, 70 by default, when three readings in a row show no decrease, when no entry is left eligible, when its own five-minute budget runs out, which it asks between entries and between the batches of an entry's directories but not inside a root's or a Go cache shard's own listing, read whole first, on a `/proc` read the kernel refused, when the volume cannot be read or the child it deletes through ends, or on a stop from the daemon or the container.
Once it has begun deleting, it takes the end of its budget and a stop from the daemon or the container between entries, or while it reads an entry's tree again just before removing it, and never once that removal has begun: a removal already under way runs to its end, so the removal of one large entry can run past the container's stop, and the container's kill at the end of its grace can come while it runs, which leaves that entry part-removed on the volume, an ordinary entry to the next sweep (`sweep`, `packages/daemon/internal/launcher/volumetrim.go`).
It deletes no entry a process of the pod held — open, mapped, or as its working or root directory — at its latest read of `/proc`, which it takes at the sweep's start and again before an entry and again just before its removal, each time the last read is a second old, the launcher and the child it deletes through aside; none whose newest modification time is inside `min_age_minutes`, 15 by default — an hour more than that for an entry of the Go build cache, below — none holding a directory more than 64 levels below it, which its walk of the entry's tree does not open, so the entry's newest time is never read and the entry is passed over (`walkEntries`, `packages/daemon/internal/launcher/volumeguard.go`); none whose kind is not the kind its row names below, and it never unlinks a root itself.
A `/proc` read the kernel refuses is no refusal of the sweep when the process exited under the read: the kernel answers ENOENT or ESRCH, or `/proc/<pid>/stat` shows the process dead (state Z or X with one thread), which is how gVisor's EACCES on a dead process's files reads; a process whose `stat` shows it exiting (the PF_EXITING flag) is read again for up to 100 ms, and every other refused read stops the sweep, its line naming the process's name, its state and its thread count (`fault.ProcReadError`, `packages/daemon/internal/fault/proc.go`).
Every directory of the volume it reads is opened one element at a time, each open naming a single name in a directory it already holds and refusing a symbolic link at that name, so the kernel resolves no path of the volume to open one; the open blocks on nothing, so a named pipe where a cache root belongs is skipped rather than waited on.
The deletions themselves are made by a child of the launcher, and it removes an entry bottom up through descriptors, as Rust's `std::fs::remove_dir_all` does since CVE-2022-21658: each directory is opened as one name in the directory it is in and refused if that name is a symbolic link, each name is unlinked from its parent's descriptor, and a name that is a link is unlinked as a link and never opened, so the removal follows no link a role leaves in an entry, nor one a role swaps in for a subdirectory while the removal is inside it (`removeEntryAt`, `packages/daemon/internal/launcher/volumedir_linux.go`).
That child runs in a mount namespace of its own, built from the one list a role's own namespace is built from: every directory a role is given something of its own at is an empty filesystem of that child's instead — the roles directory `/var/run/legion/roles`, the roles' temporary directory `/legion/.role-tmp` where each role's own `/tmp` and `/var/tmp` are, the pods' home layers directory `/legion/.role-homes` where each role's home layer is outside a microVM, the home mounts directory `/var/run/legion/home` where the pod's shared configuration home is mounted, the image home `/home/legion` that every role's own home is built over, the fixed root's own mount points, and the container's `/tmp`, `/var/tmp`, lock directories, shared memory, pseudo-terminals and message queues — with, at `/proc`, a procfs of the child's own PID namespace in a gVisor pod, where a role is given one, and an empty filesystem in a microVM pod, its working directory at the root of its namespace, and `/legion`, which is what it deletes in, as the container mounted it.
In a gVisor pod the child runs in a user, mount, PID and IPC namespace of its own, as a role there does; in a microVM pod, told so by the launcher's `--microvm`, it runs in a user, mount and IPC namespace, in the container's PID namespace, since the guest kernel refuses it a procfs as it refuses a role one (`containDeletions`, `packages/daemon/internal/launcher/roleinit_linux.go`).
In either sandbox it opens each directory the trimmer passed it again with `openat(<descriptor>, ".")`, through no `/proc` (`openPassedDir`, `packages/daemon/internal/launcher/volumedelete.go`).
The child leaves two paths as the container holds them, the two a role's namespace replaces that are not directories: `/dev/ptmx`, which in a role's namespace opens into that role's own pseudo-terminals, and `/var/run/legion/testpg.log`, the empty root-owned file the image makes, which in a role's namespace of a pod that serves a test database is that database's log, bound read-only from under the roles directory before the cover goes over it (`prepareRoleNamespace`, `packages/daemon/internal/launcher/roleinit_linux.go`).
A removal unlinks a name that is not a directory as the name it is and never recurses through it (`replaced`, `packages/daemon/internal/launcher/roleinit.go`).
Since both namespaces are built from that one list, which holds directories alone, a directory added to it for a role's is covered for the deleter in the same edit.
So a link a removal did follow would reach only what the role that left it could already delete itself, by its own path, as the same uid.
That is the bound and the whole of it: the roles of a pod share one uid and `/legion` is wholly visible to that child, so containment takes nothing away from what a role can delete of its own volume, and what it removes is the reach across the role-isolation boundary into what the container holds for the roles and no role holds itself — another role's private, state and agent-secrets directories under the roles directory (not its state home under `/legion/scratch/state`, which is on the volume), its launcher token, the shared configuration home, the home each role starts from, and whatever the container keeps at the paths where a role has its own.
A sweep whose child will not start deletes nothing and says why in the pod's log.
`runtime.kubernetes.volume_trim` sets all five values, and `enabled: false` hands the pod's launcher no settings, on which its trimmer reads and deletes nothing.
A change to them reaches a running pod at its next connection to the daemon, which every daemon restart gives it, and no pod is replaced for it: a pod told `enabled: false` stops sweeping and keeps its trimmer, which takes up an answer that carries settings again within ten seconds, its poll of the settings in force, and reads the volume one `interval_seconds` after that — the same for a daemon rolled back to a release that does not know this work and the roll-forward after it.
Only a launcher that is PID 1 of its PID namespace, which in an issue pod is the container's first process, runs a trimmer at all, as only that launcher runs the memory guard, or in a microVM pod the guest watch in its place, and sweeps the clone's stale git locks ([Anatomy of a Sandbox pod](anatomy-of-a-sandbox-pod.md#anatomy-of-a-sandbox-pod)): a sweep deletes no entry a process of the pod is using, it reads what each process uses from `/proc`, and the container's first process sees every role's processes.
A launcher started any other way, by hand inside a role among them, can see that role's processes alone, or in a microVM pod lists every process but is refused each other role's open files and directories by its user namespace, and would then delete a cache entry a process of another role is using, so it writes one `launcher: volume trim: off reason=the launcher is pid <n>, …` line, behind no role's prefix, and builds no trimmer: it reads and deletes nothing, it sends the daemon no report whatever settings the daemon's answers carry, and its stop waits for no trimmer (`serveVolumeTrim`, `packages/daemon/internal/launcher/launcher.go`).

The loader takes a null value, of the block or of any member, as unset, so the default stands: an `enabled:` left blank is `true`, not `false` (`describedMembers`, `packages/daemon/internal/config/config.go`).
It refuses the file, naming the key, on any of these (`readVolumeTrim`, `packages/daemon/internal/config/kubernetes.go`):

- a mark that is not an integer from 1 to 99, or a `low_percent` that is not below `high_percent`;

- a `min_age_minutes` that is not an integer from 1 to 10080, which is seven days, or an `interval_seconds` that is not an integer from 1 to 3600;

- an `enabled` that is not a YAML boolean: `off` and `yes` are strings to this loader, so it refuses them rather than reading them as `false` and `true`;

- a block that is not a mapping, or one that names a member the loader does not know or names one member twice.

What it may delete, and what one entry is in each:

- `/legion/scratch/tmp` — one directory whose name is `go-build` followed by decimal digits and nothing else, which is how Go names the build directories it makes in `$TMPDIR` (`os.MkdirTemp` with the pattern `go-build`, `cmd/go/internal/work/action.go`), removed whole, and nothing else of the temporary directory, so a role's own directory named `go-build-repro` or `go-builder` stays:
  a role's clones, toolchains and databases live there too, under names the role chose, and no program can tell a role's cache from a role's work.

- `/legion/go/build` — one regular file or directory whose name ends `-a` or `-d`, inside a shard directory, which is a directory named as Go names its 256, by two lowercase hex digits (any other directory of the cache root is passed over and counted in one line per sweep), judged by its newest modification time taken an hour further back than `min_age_minutes`, the directory form removed whole.
  That is what Go's own trim deletes (`trimSubdir`, `cmd/go/internal/cache/cache.go`), and the hour is the allowance that trim makes too: Go moves an entry's time on use at most once an hour, so one a build used a minute ago can read fifty-nine minutes old.
  The cache root's own `trim.txt` and `README` are in no shard, so they are never entries.

- `/legion/scratch/cache` — one immediate child that is a directory, each a whole tool's cache the next run rebuilds, except `ms-playwright` and `legion-claude-code`.
  The loss of those two is a browser install that blocks every other role behind a ten-minute lock and a Claude launch that fails, rather than a rebuild.
  The conditional REST cache at `/legion/scratch/cache/legion-gh` is one such child and is not an exception.
  Losing it costs charged reads until it fills again.

- `/legion/scratch/bun/install/cache` — one immediate child that is a directory.
  The root itself is a live `flock` target, which is why no root of this list is ever unlinked.

What it never writes to or deletes: `/legion/workspaces`, `/legion/repos`, `/legion/reviews`, `/legion/scratch/state`, `/legion/scratch/data`, `/legion/go/mod`, `/legion/uv/cache`, `/legion/uv/python`, `/legion/scratch/leak-check`, and the two children of the cache home above.
`packages/daemon/internal/launcher/volumepaths.go` carries both lists written out, because the launcher's own process knows none of those paths except the leak check's, which it takes from the installer's own constant, and a test holds every path the pod renderer puts on the volume, the start environment of the implementer on each backend that runs it included, to being named by one of the two (`TestEveryPathTheRendererPutsOnTheIssueVolumeIsNamedByTheTrimmersLists`).

The trimmer writes its lines behind the prefix `architect: volume trim: ` in the `roles` container's log, every one but the lines of the stack that follow the line of a panic it recovered from, which carry `architect: ` alone: among them one at its start naming the settings in force, one per interval reading naming what it decided, and one per sweep naming the bytes it freed, or, where its last reading of the volume is above its first, the bytes the volume grew by while it ran, and why it stopped, or, for a sweep the settings stopped, that they did.
A sweep that ends with the volume still above the low mark sends the daemon one report, unless the settings stopped it, and the daemon turns that, within the bounds below, into one `volume-near-full` notice to the nearest architect at or above the issue whose claim runs, else the tree's architect, naming sizes, each with the bytes of its files not modified for more than an hour and for more than a day.
A sweep that reaches the low mark sends none.
The size walk measures each directory two levels under `/legion`, each regular file beside those directories in a child of `/legion`, and, whole, each child of `/legion` that holds no directory of its own.
It measures the directories that hold what a sweep can free first (`/legion/scratch/tmp`, `/legion/go/build`, `/legion/scratch/cache` and `/legion/scratch/bun`, from `ReclaimableRoots`), and only then lists `/legion` and measures the rest in the order of their names.
The walk has one minute.
One of those four that first appears during the walk is measured before the rest.
Each path gets an equal share of the time that is left: that time divided by the number of paths that are not measured whole yet, where all that `/legion` still has to be listed for count as one.
The listing of `/legion` rests too when its share is over, and the paths that rest go on before it does.
So time that one path does not use goes to the others.
A path that is not measured whole when its share is over rests, and the walk goes on with the next.
When the walk has been at every path, it goes on with the ones that rest, each where it stopped and again with equal shares, until each is whole or the minute is over: first the ones that hold what a sweep can free, and then the others.
No more than fifty paths rest at once, and each further one is cut short at the end of its share.
So a volume that the walk can measure in one minute is measured whole, unless more than fifty of its paths need more than their share.
Beside a path that is too large, a path that a sweep can free can be cut short too when it needs more than about half of the minute, because the other paths get their shares first.
A path that is cut short is told as at least the bytes counted until then, with `what was left when its time was over` as the read that the walk could not make.
Where it measured more than fifty, it keeps the ones that a sweep can free, then the ones that were cut short, then the largest of the others as it goes, fifty in all, still in the order it measured them, and counts the rest, and the report carries those fifty and that count (`walkResult.keep`, `packages/daemon/internal/launcher/volumewalk.go`).
Each size is the apparent size of the files under the directory it names, or of the one file it names (a file's length, whatever blocks it holds), and a file linked under more than one name is counted under each name, as bun links its install cache into a workspace's `node_modules`, so the sizes can sum past the used bytes that same notice gives (`measureTree`, `packages/daemon/internal/launcher/volumewalk.go`).
A size the walk could read only in part, because the kernel refused a read under it or because it holds a directory more than 64 levels below it, which the walk does not open (`volumeWalkDepth`, `packages/daemon/internal/launcher/volumewalk.go`), is told as at least the bytes the walk could read, with how many reads the walk did not make there and the first of them, named by the size's path and the name not read — `<dir>/<name>` for a name in the directory, `<dir>/.../<name> (depth N)` for one N levels below it, never the path between; neither ends anything, and the walk goes on to its end.
Only a walk that its one-minute budget or the container's stop ended before it reached every path is told as cut, and each target a walk measured none of, and `/legion` or a child of it where the walk did not list one in full — a directory it could not open or list or a file whose lstat was refused, named with the read the kernel refused and its answer (`openat: permission denied`) and never as a size, or, of a cut walk, one that it never began or a directory whose other contents it did not list — is named as such; the trimmer's own line for that walk says the same facts.
The launcher bounds what one report carries — how many sizes, how many names it could not measure, how many refused `/proc` reads and how many recovered faults, with each path, reason and stack cut in runes — and the report and the notice say how many entries that bound left out: a directory name under `/legion/scratch` is a name a role chose, and a report over the one-mebibyte line limit is one no connection carries at all.
The daemon holds every report to the same caps on those four lists — 50 sizes, 50 unmeasured names, 25 refused `/proc` reads and 3 faults (`VolumeReportSizes` and the three beside it, `packages/daemon/internal/shimwire/frames.go`) — and refuses a report that holds more entries in any of them, whatever sent it (`LauncherVolumeReport.Validate`).
For each report of an issue it records whose tree is live, the daemon writes one line of its own behind the prefix `volume near full: `: one when it writes the notice and one when a bound holds it back, each naming the issue, the pod, the trimmer, the episode and the count so far; a report it drops before that, one the frame's own rule refuses or one it could not record, is a warning behind `launcher volume: ` instead.
Those bounds are at most three notices for one trimmer and episode and at most one an hour for one pod: a report skips the hour but not the three where a rise raised its episode, and the report that the trimmer has switched itself off is told whatever the counts say.
A panic in a line the trimmer's logger writes can skip what follows that line in the same interval, and the launcher, PID 1 of the `roles` container, keeps running.
Such a panic is counted as a fault toward the three in a row of that kind of work that switch the trimmer off, but for four kinds of line, which are counted in no row: the lines the trimmer's loop writes about a panic it caught itself and the line that says the trimmer is off, whose panics the loop drops; the four kinds of line a sweep writes once it has settled why it ends — that the child it deletes through could not be started or ended, that the volume could not be read at its end, and, one line for each root past the bound, how many more of its entries it passed over than it named — whose panics the sweep drops, so the interval still acts on that sweep's outcome, with the pause, the recovery or the report it calls for; and the lines of the trimmer's last report, where a panic ends the trimmer unless that report is held by then, which the trimmer then still tries until a connection takes it, the container stops or an answer from the daemon that carries no settings discards it (`run` and `sweep`, `packages/daemon/internal/launcher/volumetrim.go`, and `switchOff` and `deliverLast`, `packages/daemon/internal/launcher/volumereport.go`).
Where a line written once the last report was sent or discarded panics, the line that names what the report's bound left out (`saidLeftOut`), the line that says the report was sent or the line that says an answer with no settings discarded it (`deliverLast`), the trimmer ends with a line that says its last report panicked and was not tried again, although the daemon has that report or, after the last of those lines, the trimmer had discarded it as that answer has it do.
A reported sweep, here and below, is one that ends above the low mark and that the settings did not stop: its start is read before the interval writes its lines about it and makes its report, so one whose line or report then panics, which is counted as a fault and sends no report, counts too.
A rise is read only at the start of a reported sweep, and never from a reading inside a pause or below the high mark: it is the lower of that start and the start of the reported sweep before it standing five points or more above the episode's anchor.
The anchor of the first episode, and of one the volume's fall to the low mark or below raised, is the lowest start of its reported sweeps, which each later one that starts lower lowers; the anchor of an episode a rise raised is the lower of the two starts that raised it, and never moves; either is a reading taken before a sweep, never the figure a report carried (`riseAt`, `packages/daemon/internal/launcher/volumetrim.go`).
So a volume that keeps filling raises a new episode at each five points its sweep starts climb, read one reported sweep after the first that starts five points or more above the anchor — one interval later where that sweep frees a point or more and leaves the volume at or above the high mark, and an interval and its ten-interval pause, eleven intervals, where it frees less — while a peak that one start reads, or a smaller climb, raises no episode, its reports staying under the three and the hour.
The exception is a transient high, such as 97%, that two reported sweep starts in a row read: the rise it raises is anchored there, and a fill from lower down then raises no episode until two starts stand five points above it, and none at all where it is above 95%, until a recovery starts a new chain.
Each rise lifts the anchor five points or more and a reading is at most 100%, so before a recovery a chain whose anchor is A at its first rise holds at most (100 − A) / 5 rises, rounded down.
Every anchor is the start of a sweep at or above the high mark it ran by, so a chain anchored at the high mark holds at most (100 − `high_percent`) / 5, three at the default of 85; one anchored under a high mark raised later can hold more than the new mark's figure, up to its own anchor's (anchored at 50 and then run at 85, up to ten; starts of 50, 52 and 80 and then two each of 85, 90, 95 and 100 raise five, since the first sweep under the new mark pairs its start with the last under the old), and none holds more than nineteen, from an anchor of 2, the lowest high mark the settings allow.
An anchor above 95% can never be passed, since a reading is at most 100%, and from one of 95% a rise needs two reported sweeps in a row that start at exactly 100.0%, not one reading.
Each reading of the trimmer's own at or below the low mark, an interval's or a sweep's last, after one at or above the high mark, starts a new chain of rises, its anchor taken afresh; a fall while the trimmer waits for settings it can run is not read, so when it runs again the episode and its chain go on as it left them, unless its first reading then is at or below the low mark, which is a recovery.
A sweep stops at its first reading at or below the low mark, so one that ends exactly there is a recovery and sends no report, and every sweep the settings did not stop either reports or recovers, but one that panics, which is counted as a fault and does neither: a panic in the sweep itself, one of the lines it writes before it has settled why it ends included, leaves its start unread, while a sweep that ended above the low mark and then panics in a line the interval writes about it (the line of the rise its start raised, its `the sweep ended` line or the pause's) or in the making or the delivery of its report is a reported sweep whose start has been read, and the ten-interval pause after it, where it freed under one point, stands.
So a volume that cycles can be told about each cycle: its recovery episode's reports wait for the pod's hour, but a rise, raised in each cycle where two reported sweeps in a row start five points or more above the lowest start of that cycle's reported sweeps before them, is told without waiting.
Each rise episode of a cycle costs up to three notices that skip the hour, and a cycle whose anchor is A at its first rise holds up to (100 − A) / 5 rise episodes, rounded down, so a cycle costs at most three times that many notices that skip the hour, nine at the default high mark of 85, besides its recovery episode's reports, which come at most one an hour.
Measured for one pod over a day of 60-second intervals, through the trimmer's loop and the daemon's bounds, with each sweep taken as instant, and with the least fill rate each cycle needs on a 49 GiB volume (`df`'s used plus available): the bytes the cycle's sweeps free, which the roles wrote in that cycle, over the cycle's length, a reported sweep that pauses taken to free nothing, one that does not to free one point, and the sweep that leaves 69.9% to free from where the last reported sweep left the volume down to 69.9%:

- sweeps that pause between reported starts of 86%, 91% and 92%, and then one that leaves 69.9%: 42 notices a day at a 35-minute cycle (18.6 GiB an hour), 33 at 45 minutes (14.4 GiB an hour), 41 at 71 (9.2 GiB an hour) and 8 at six hours (1.8 GiB an hour);

- that fill going on to reported starts of 93% and 94%, so that its rise episode has three reports: 76 at 57 minutes (12.4 GiB an hour) and 49 at 90 (7.9 GiB an hour);

- the starts of 86%, 91% and 92% with no pause: 289 at 5 minutes (142 GiB an hour) and 48 at 62 (11.4 GiB an hour); with 93% and 94% after them, 619 at 7 (118 GiB an hour) and 73 at 62 (13.3 GiB an hour);

- pauses, and starts of 86%, 91% to 94% and 96% to 99%, which make two rise episodes a cycle: 86 at 101 minutes (8.5 GiB an hour);

- no pause, and starts of 85%, three of 90%, three of 95% and four of 100%, which make three rise episodes a cycle: 999 at 13 minutes (90.7 GiB an hour); or two of 86%, four of 91% and three of 96%, which make two: 656 at 11 (91.1 GiB an hour).

With one interval between the marks after the sweep that leaves 69.9%, the volume climbs back from there to its first start, 15.1 points or more, 7.4 GiB or more, in the two minutes after that sweep.
The shortest cycle of each fill has none: the volume is back at that start the next interval, within one minute of the sweep, and each such cycle is a minute shorter and costs more, as 43 at 34 minutes (19.1 GiB an hour), 78 at 56 (12.7 GiB an hour), 87 at 100 (8.6 GiB an hour), 721 at 10 for the fill of two rise episodes with no pause (100 GiB an hour) and 1,081 at 12 for that of three (98.2 GiB an hour); a longer cycle of the same fill is a longer wait between the marks.

The measurement injects the volume's readings and does not hold its sweeps to the minimum age, `min_age_minutes`, 15 by default (`defaultVolumeTrim`, `packages/daemon/internal/config/kubernetes.go`), so some of its rows cannot happen at the default.
An entry younger than the minimum age is never deleted, so what the sweeps delete in the 15 minutes after the sweep that leaves 69.9% was already on the volume when that sweep ran, 34.3 GiB in all.
The 5-minute cycle of starts of 86%, 91% and 92% with no pause (289 a day) cannot happen at the default: the sweeps of those 15 minutes delete 35.4 GiB, more than the volume holds when they begin.
The 7-minute cycle of the same starts with 93% and 94% after them (619 a day) needs a pod that holds under about 6.7 GiB the trimmer cannot delete: the sweeps of those 15 minutes delete 27.5 GiB of the 34.3.
A Go build cache entry is deleted only once it is 75 minutes old, the minimum age and Go's own hour (`goCacheMtimeSlack`, `packages/daemon/internal/launcher/volumetrim.go`).
In every row of 90 GiB an hour or more, the sweeps of the 75 minutes after the sweep that leaves 69.9% delete more than 100 GiB, and of that the Go build cache can be at most the 34.3 GiB that was on the volume when that sweep ran, about a third of it or less.

When the trimmer cannot bring the volume down, there are two remedies a person makes, and the quick one destroys work:
restart the issue, and its next pod brings an empty disk of its own, taking the turn's unpushed changes and every cache the pod had built with the old one ([The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod)).
On a kept volume, a new pod mounts the same full volume ([A kept volume on a microVM pod](a-kept-volume-on-a-microvm-pod.md#a-kept-volume-on-a-microvm-pod)).
The issue's move out of the workflow and back gives the issue a new, empty volume.
A change of `issue_volume` gives the issue a new, empty volume at its first launch after the issue's pod ends that can replace the Sandbox.
A reset gives the issue a new, empty volume too.
An init container can fail on the full volume.
For example, a write of the fetch fails with curl 23, and the fetch exits 1.
The issue's next launch that can reset the volume then resets it ([A kept volume on a microVM pod](a-kept-volume-on-a-microvm-pod.md#a-kept-volume-on-a-microvm-pod)).
For an issue admitted under `codex_issues`, neither a change of `issue_volume` nor a failed init container gives a new volume: its launches refuse the changed size until the old one is back, and the failed init container keeps the volume.
The other remedy leaves the turn where it is, and is the one that follows.
The remedy for a volume the trimmer cannot bring down is manual, and it accounts for every directory this layout creates:
each is on the delete list or among the exemptions under it.

Delete list — `chmod -R u+w` first, then remove, these being the paths the issue's roles share and the next build or install rebuilds:

- `/legion/scratch/cache`

- `/legion/scratch/tmp`

- `/legion/scratch/bun/install/cache`

- `/legion/go`

- `/legion/uv/cache`

Exempt, each for a reason the list above does not hold:

- `/legion/scratch/state/<agent>` — per agent, the claim's slot regardless of current role, and Oh My Pi's logs, Chromium's profiles and the installed plugin generation rather than a cache; small.
  Oh My Pi's state-class directories (`run/daemons`, `logs`, `browser-profiles`, `reports`, `terminal-sessions`) hang under `$XDG_STATE_HOME/omp`, so they are this path's and not the shared data home's.
  A Claude Code agent's `CLAUDE_CONFIG_DIR` is this path's `claude` directory, its transcripts, its plugin data and the rest of Claude Code's own state, so it is held back with the rest of the path.

- `/legion/scratch/leak-check` — the shared public leak check the pod's launcher installs once before any role starts, and which every role's `legion gh` and the shim read; installed software rather than a cache.
  Nothing installs it again while the pod's launcher runs, so once it is gone every `legion gh` write and every agent start of the issue's roles refuses.

- `/legion/scratch/data` — the shared `XDG_DATA_HOME`, the data-class home of the tools that honour it.
  Nothing re-derives it: the caches above are rebuilt by the next build or install, where what a tool stores in its data home is gone when it is deleted.

- `/legion/uv/python/<issue>` — the other half of uv's directory, exempt for that same reason sharpened by a dependency:
  it holds the interpreters uv installed, and a project's `.venv` in the issue's workspace, which this remedy does not delete, links to one of them, so removing it leaves a virtual environment pointing at an interpreter that is gone.
  The cache half costs only a download.

Measure either of the last two before you touch it, and delete it only when it is the reason the volume is full.

`/legion/scratch/tmp` is on the list but takes a different window, and it is the one path here whose only creator is a role's **next shim start**:
`podsafety.EnsureScratch` makes the told directories once, as the shim starts Oh My Pi (`worker_shim.go`), and a role's shim lives across turns, so a `tmp` deleted under a live role stays gone until that role is relaunched.
What a live role then does with it splits two ways, and the quiet half is the dangerous one:
`mktemp -d` fails with exit 1, where Python's `tempfile` silently falls back to `/tmp` — which in a role's namespace is the role's own directory under `/legion/.role-tmp`, a directory the trimmer never empties, so what lands there outlives every sweep.
So delete `tmp` with the role stopped, not merely between its turns;
the rest of the list is reclaimable between turns, when no role is mid-build or mid-install.
Do not leave it out of the list either, because a temporary directory sounds transient:
a role at the merge base is told no `TMPDIR` at all and its temporaries died with the container, where here a killed build's residue lives as long as the issue does
— one interrupted `go build` left **851 MB in a single Go build tree** on this branch's volume, more than everything else the reclaim found.
As for the rest: a role mid-build rebuilds what it loses, but deleting `$BUN_INSTALL_CACHE_DIR` under a role installing its plugin pair takes the `flock` inode with it, so a second role enters the critical section while the first is inside it and both fill one cold cache entry (measured:
with no delete the second waits the full bound; with the directory deleted and remade mid-install it does not).
The install block cannot prevent that and does not claim to
— a lock whose inode is unlinked protects nothing
— what it does is keep the damage to that one install:
each attempt remakes the cache directory before taking its lock and clears a non-directory left at that path, so the launch retries and succeeds instead of the issue being left with a regular file there that fails every later installing launch until a person removes it.
(The 5.5 GiB a reclaim returned on this branch's own volume came out of six per-role copies under the intermediate layout above, not out of these paths.)
The `chmod` is not caution — the go command writes every extracted module directory read-only (mode 555), so a plain `rm -rf` of a module cache exits 1 with a `Permission denied` line per file and leaves bytes behind, and what it leaves is the extracted source while what it removes is the re-downloadable `cache/download`:
run without the `chmod` the reclaim frees the cheap half and keeps the expensive one.
The non-zero exit is the one mercy in that shape, since a scripted remedy fails loudly rather than silently.
Size it knowing that moving these writes onto the volume removes the alarm they used to ring:
an ephemeral-storage overrun was a kubelet eviction with a pod event naming the container, where ENOSPC on the PVC is no event at all and surfaces as unexplained failures in jj, in the session transcripts, in `workspace-init` and in the CodeGraph build
— and the one reader of that usage is the pod's own cache trimmer, one `statfs` of `/legion` every interval and more while it sweeps, which tells the daemon when a sweep leaves the volume above its low mark or when the trimmer switches itself off, and tells nobody anything else while the volume is healthy.
Nothing reads the claim's own usage from Kubernetes.

Ephemeral storage is what the `roles` container writes outside every volume:
its root filesystem, the node's disk — the image's own content and whatever a recipe writes outside the told directories
— and the `role-homes` disk `emptyDir`, which holds each role's config home and stage, and each role's home overlay only in a pod of a worker image from before the overlay's move to the issue volume; a microVM pod keeps that overlay on a memory filesystem mounted there, whose pages count against memory ([Anatomy of a Sandbox pod](anatomy-of-a-sandbox-pod.md#anatomy-of-a-sandbox-pod)).
The bound excludes memory volumes: `role-runtime` holds private and state directories, the shared config home has its own volume, and `role-broker-keys` holds enrolled slots' broker keys.
The bound also excludes the issue's temporary directory, each role's own `/tmp` and `/var/tmp`, each role's home layer outside a microVM, cache and data homes, Bun install cache, agent state homes and shared Go caches, which are on the issue's disk volume.
Pods of unrelated trees share a node, so one issue filling the node's disk would put every pod on it under `DiskPressure`;
the limit has the kubelet evict the pod of the container that passed it, the offending issue's alone, and the request is what the scheduler fits to the node's allocatable ephemeral storage, its root volume.
The request is small by default so that scheduling binds to almost nothing;
an operator who knows the root volume raises `ephemeral_storage_request` so the scheduler reserves disk ([Issue sizing](issue-sizing-one-reservation-per-pod.md#issue-sizing-one-reservation-per-pod)).

`packages/daemon/internal/config/kubernetes.go` reads the block and refuses, naming the key:

- `tree_volume`, the tree-volume layout's key: `runtime.kubernetes.tree_volume is now issue_volume:
  one volume per issue`;

- `role_profiles`: `unknown key runtime.kubernetes.role_profiles: an issue pod's reservation is
  runtime.kubernetes.resources.issue, its cpu and memory limits with optional lower cpu_request and
  memory_request, and a field absent there takes the daemon's default`;

- a key of one of Legion's six roles under `resources`: `runtime.kubernetes.resources.<role> is gone: an issue
  pod has one reservation, runtime.kubernetes.resources.issue`;
  any other key but `issue` and `controller`:
  `runtime.kubernetes.resources key "<k>" must be issue or controller`;
  and `resources.controller` unless `controller: daemon`, the one setting under which the daemon launches the controller's pod (`runtime.kubernetes.resources.controller sizes the pod of the
  controller the daemon launches, and controller: operator launches none: set controller: daemon or
  drop the key`);

- `pod.controller_service_account` unless `controller: daemon`, as `resources.controller` (`runtime.kubernetes.pod.controller_service_account names the ServiceAccount of the pod of the controller the daemon launches, and controller: operator launches none: set controller: daemon or drop the key`);

- the earlier shape inside an entry: `runtime.kubernetes.resources.issue.requests is gone: a
  reservation is its cpu and memory limits, with cpu_request and memory_request below them
  where set` (`limits` likewise); any other member of an entry but `cpu`, `cpu_request`, `memory`, `memory_request`, `ephemeral_storage` and `ephemeral_storage_request` is an unknown key, and any of those six or `issue_volume` that is not a positive Kubernetes quantity is refused as such (`… must be a positive Kubernetes quantity (e.g. 20Gi or 500m)`);

- a request past its limit, once both are settled
  — the file set one side or both, since the defaults never exceed: `runtime.kubernetes.resources.issue.memory_request 9Gi exceeds memory
  8Gi`, and likewise `cpu_request … exceeds cpu …` and `ephemeral_storage_request …
  exceeds ephemeral_storage …`, for `controller` too, and `runtime.kubernetes.repository_cache.resources.…` likewise.
  The message omits a quantity that contains a run of 8 or more hex digits, or a run of 10 or more letters or digits that contains a digit or spans at least 16 bytes, ignoring case (`… memory_request exceeds memory`).
  This is a breaking configuration change for a file that sets an issue pod's `memory_request` above 8Gi or its `cpu_request` above 2 with no limit beside it.
  To load such a file, set the limit beside the request, as in `issue: {memory: 32Gi, memory_request: 9Gi}`;

- a `repository_cache` that is not a mapping, or names a member but `volume`, `refresh_minutes`, `retain_hours`, `resources`, `bucket` and `service_account`;
  a `volume` that is not a positive Kubernetes quantity;
  a `refresh_minutes` or `retain_hours` that is not a positive integer; its `resources` take a reservation's six members and nothing else;
  a `bucket` without a `service_account` or a `service_account` without a `bucket` (`runtime.kubernetes.repository_cache.bucket needs runtime.kubernetes.repository_cache.service_account: …`, and the other way round);
  either one blank (`… must not be empty`) or still holding a `${…}` placeholder (`… is an unfilled placeholder: …`);
  a `bucket` that is neither a Cloud Storage bucket name nor an `s3://<bucket>` address for a general-purpose Amazon S3 bucket.
  Give Cloud Storage a bare bucket name.
  The loader refuses `gs://` addresses.
  The S3 address takes the bucket name only, without a path, query or fragment;
  a `service_account` that is no ServiceAccount's name, which Kubernetes takes only as a DNS-1123 subdomain: lowercase letters, digits, `-` and `.`, beginning and ending with a letter or a digit, in at most 253 characters, so `Legion_Cache` or `a/b` is refused (`runtime.kubernetes.repository_cache.service_account is no ServiceAccount's name: …`), and a value of a key's shape, such as `legion_cache`, is named as written (`runtime.kubernetes.repository_cache.service_account "legion_cache" is no ServiceAccount's name: …`);
  a `service_account` that is the account the issue pods run as: `pod.service_account`, or `default` while `pod.service_account` is unset (`… must differ from runtime.kubernetes.pod.service_account, the account the issue pods run as: the bucket's grant to it would reach every issue pod`);
  a `service_account` that is `pod.controller_service_account`, the account the daemon-launched controller's pod runs as (`… must differ from runtime.kubernetes.pod.controller_service_account, the account the controller's pod runs as: the bucket's grant to it would reach the controller's pod`);

- a `memory_guard` that is not a mapping, or names a member but `issue_pods` and `controller_pod`;
  an `issue_pods` or a `controller_pod` that is not a mapping, or names a member but `enabled`, `act_percent`, `floor_percent`, `wait_seconds` and `interval_milliseconds`;
  an `enabled` that is not `true` or `false` (`runtime.kubernetes.memory_guard.issue_pods.enabled must be true or false`, and `controller_pod`'s alike);
  a number that is not an integer, or one outside its range, 50 to 90 for `act_percent`, 1 to 50 for `floor_percent`, 1 to 60 for `wait_seconds` and 50 to 5000 for `interval_milliseconds` (`runtime.kubernetes.memory_guard.issue_pods.act_percent must be between 50 and 90`, and `controller_pod`'s alike);

- `gateway`, removed with LEGION-270: a pod's model route is the operator's `pod`;

- `agent_secrets.operator`, removed with LEGION-664:
  the daemon logs in with its own ServiceAccount token (`token_file`), which no person approves, so it names no approver;

- `skills_repository`, removed: a role installs its skills with Oh My Pi's own commands in `setup` (below);
  it is refused whatever its value, a key with no value included: `runtime.kubernetes.skills_repository was removed: a role installs its skills with Oh My Pi's own commands in runtime.kubernetes.setup (docs/kubernetes/configuration.md, Configuration); delete the key`;

- an image that is not pinned by digest;

- a `setup` that is not a list of non-empty strings (`runtime.kubernetes.setup must be an array
  of non-empty strings`), or an empty list (`runtime.kubernetes.setup must name a command: leave it
  out to run none`);

- a `session_store` that keeps sessions as files (`pvc`), and an omitted `session_store`, which settles to it and is the same refusal rather than a default;
  an unknown `session_store`;
  `postgres` without `session_dsn_secret`, or with one that is empty or not a Secret data key (`[-._a-zA-Z0-9]+`);
  `cloudsql-iam` without `session_database`, or with one that is not a mapping, names a member but `instance`, `name`, `user`, `impersonate_service_account` and `writer_audience`, leaves one of the three required members empty or `impersonate_service_account` or `writer_audience` blank, or whose `instance` is not a connection name the Cloud SQL connector uses whole (`project:region:instance`, or `domain:project:region:instance` for a domain-scoped project, with no whitespace), whose `impersonate_service_account` is not a Google service account's email, whose `user` is not that account's IAM login (its email without `.gserviceaccount.com`), whose `writer_audience` is not a workload identity provider's full resource name (`//iam.googleapis.com/projects/<number>/locations/global/workloadIdentityPools/<pool>/providers/<provider>`), or that names `writer_audience` without `impersonate_service_account`, or with a value that, as it is or with an `https:` prefix, is `agent_secrets.audience`, `agent_secrets.exchange_audience` or the audience of a projected `service_account_token` of `pod.volumes`: the broker's two tokens are mounted where every role of a pod reads them, and every pod carries the operator's pod volumes, which a `volume_mounts` entry shows to every role;
  `rds-iam` under Agent Sandbox, even with a valid `session_database` block.
  Both `legion config check` and `legion start` refuse it because it requires the Agent Substrate runtime with a peer-admitted session proxy.
  The loader also refuses `session_dsn_secret` under either IAM mode and `session_database` under `postgres`.
  At boot the daemon also refuses, under `postgres`, a `session_dsn_secret` that is the providers Secret's `NATS_NKEY_SEED` and a `provider_keys` entry that reads the same key (the shim would export the URL into Oh My Pi's environment)
  — neither can arise under `cloudsql-iam`, where no pod mounts a session key
  — and, under every store, an operator's `pod.env` or `provider_keys` naming `OMP_SESSION_STORAGE` or `OMP_SESSION_SQL_DSN_FILE`, or a `provider_keys` entry named `OMP_SESSION_SQL_DSN` ([Selecting the store](selecting-the-store.md#selecting-the-store)).

`legion config check` shows each of these before anything starts:
a file carrying `tree_volume: 20Gi` is refused naming `issue_volume`; one carrying `resources: {issue: {limits:
{memory: 8Gi}}}` naming `limits`; one carrying `resources: {tester: {cpu: 2}}` naming `resources.issue`;
one carrying `resources: {small: {cpu: 500m}}` naming `issue or controller`;
one carrying `resources: {issue: {memory_request: 20Gi}}` naming `memory_request`;
and a file with no `resources` block passes, as does one with `resources: {issue: {cpu: 4, memory: 24Gi}}` or `resources: {issue: {ephemeral_storage: 10Gi, ephemeral_storage_request: 10Gi}}`, the daemon filling every field the file leaves unset.
A file that gives a pod a request below its limit passes and prints, after the capability gaps, which pods that makes `Burstable` — `the issue pod`, `the controller's pod`, or `the issue pod and the controller's pod`:

```text
resources: Burstable (a request below the limit): the issue pod; every other pod is Guaranteed
```

Legion holds no model route.
`pod` is the operator's: `env`, `volumes` (each a `secret`, `config_map`, `projected`, `persistent_volume_claim` or `nfs` source), `volume_mounts` and `service_account`, added to every pod, the image probe's included, and refused where they name a path or variable of Legion's own or the worker image's;
and `controller_service_account`, the account the daemon-launched controller's pod runs as in place of `service_account` ([Daemon-launched controller](daemon-launched-controller.md#daemon-launched-controller), "The pod").
A ConfigMap or Secret a volume names must exist in the daemon's namespace, with every key the volume asks of it:
the image probe refuses the boot at once, naming it, when it does not, for every volume a `volume_mounts` entry mounts (the kubelet attempts no other) ([The image is probed before it publishes](the-image-is-probed-before-it-publishes.md#the-image-is-probed-before-it-publishes)).

An operator volume cannot take a reserved launcher volume name: `launcher-<role>`, `private-<role>`, `state-<role>`, `gh-<role>` or `agent-secrets-key-<role>`, where `<role>` is one of Legion's six roles or `controller`.
The daemon refuses these names at boot, and `legion config check` refuses them too.
New issue pods use shared `role-runtime` and `role-secrets` volumes, and enrolled pods use one shared `role-broker-keys` volume.
The slot names remain reserved for the controller's volumes and the earlier issue-pod layout.
The daemon and `legion config check` still warn about numbered names, such as `state-implementer-2`, which an earlier issue pod could use when a plan names that agent.
`legion config check` prints the warning after its OK line and still exits 0.

```text
runtime.kubernetes.pod.volumes[0].name state-implementer-2 uses the state-<slot> form reserved for the controller and earlier issue pods; in the earlier issue-pod layout it collides with the slot of implementer-2: rename the volume
```

The warning does not cover names like `state-implementer-1`: an agent's number starts at 2.
`register_plan` still refuses a custom role whose slot would have used an operator volume's name in the earlier layout: for example, the role `cache` beside a volume `gh-cache` returns `409 PLAN_REFUSED`.
Rename each volume that the warning names: give it a name of another form in `volumes`, and in each `volume_mounts` entry whose `volume` names it.

A slot's name must also end in a letter or a digit, since it ends the slot's volume names and annotation keys, and Kubernetes refuses a volume name or an annotation key that ends in a hyphen.
`register_plan` refuses, with `409 PLAN_REFUSED`, each plan that gives a role an agent of such a name (`the role <role> has the agent <agent>, whose name Kubernetes cannot use for a physical slot: its volume names and annotation keys must end in a letter or digit.`).
The tmux runtime takes both names.

A `secret` or `config_map` volume may set `default_mode`, the mode of every file it projects, in octal digits after a leading `0` or `0o`, from 0 to 0777:
`secret: {name: <Secret>, items: [{key: <key>, path: key}], default_mode: 0440}`.
`0o440` reads the same, and so does the string `"0440"`, the one spelling a pod block written as JSON can carry.
Left out, Kubernetes' default stands, 0644, which every user in the pod can read; Legion mounts its own Secrets, the providers Secret among them, at 0440.
Every pod runs as user 1000 with group 1000 as its `fsGroup`, so every role still reads a 0440 file.
Under that `fsGroup` the kubelet adds group read to every file such a volume writes, so a mode below 0440 (`0400`, `0`) reaches the files as 0440, root-owned with group 1000:
no mode makes them readable by user 1000 alone, and the narrowest a pod gets is 0440.
Load refuses a mode written in decimal, quoted or not (`440` would be 0670), one above 0777, and a `default_mode` on a projected volume's source.
A change of a mode replaces no running pod, which keeps the mode its files were written with: the mode reaches each pod made after the change.
A daemon of an earlier release refuses the key at boot (`unknown key
runtime.kubernetes.pod.volumes[<n>].secret.default_mode`), so set it only once the daemon runs a release that reads it;
`legion config check` of that release says so first (`legion start --check-config` on a release from before that command).

A volume may also be an existing network share: [Network shares](network-shares.md#network-shares) lists the sources and what each runtime supports.

`provider_keys` names keys of the providers Secret, which every pod mounts, those keys alone, for the shim to export.
`deploy/kubernetes/operator-route/` is an example of one:
the Hawk model gateway, keyed by a projected ServiceAccount token, with a `models.yml`, a settings overlay, and the pod that mounts them;
the operator keeps their own copies of the two files in a directory of their own ([Operator configuration](operator-configuration.md#operator-configuration)), and the Stage 4a proof runs on the example with its own copy of its ConfigMap.

**A Claude Code role's model route is the operator's too.**
A phase worker that `worker_backends` puts on `claude` runs Claude Code in its pod.
A role defined by the issue's plan uses Oh My Pi.
Set `ANTHROPIC_BASE_URL` and `ANTHROPIC_MODEL` in `runtime.kubernetes.pod.env`.
To use a rotating gateway credential, set `model_key_command` to a command such as `cat /path/to/projected/token`.
Only Claude Code roles run that helper.
Use a daemon and worker image from the same release for `model_key_command`.
Existing issue pods keep their original worker binary and bundled Claude plugin until the pod is replaced.
[Contract discipline](contract-discipline.md#contract-discipline)
`legion config check` names the project's Claude Code roles, and `legion state --json` shows claims and their locators.
Check the retained pods of issues that can start or resume one of those roles, including issues that have no active Claude claim yet:

```sh
kubectl -n "$namespace" get pods -l "legion.dev/project=$project,legion.dev/issue" \
  -o 'custom-columns=POD:.metadata.name,ISSUE:.metadata.labels.legion\.dev/issue,IMAGE:.spec.containers[?(@.name=="roles")].image,IMAGE_ID:.status.containerStatuses[?(@.name=="roles")].imageID'
kubectl -n "$namespace" exec "$pod" -c roles -- /opt/legion/bin/legion version --contracts
kubectl -n "$namespace" exec "$pod" -c roles -- jq -er '.legion.daemonApiVersion' /opt/legion/claude-envoy/package.json
kubectl -n "$namespace" exec "$pod" -c roles -- cat /opt/legion/claude-envoy/dist/build-commit
```

Compare each `roles` container's actual image digest to the matching worker release for its platform.
In `legion version --contracts`, look for entry `20261229185957` with slug `claude-model-key-command`.
The Claude plugin's contract and build commit must match that release.
Enable the helper after the affected pods pass these checks.
A Claude role that resumes on an older pod still uses that pod's bridge and plugin.
A bridge without the entry ignores the helper pointer and uses native Claude Code settings when there is no environment API key.
The same holds for a role in `acp_roles` whose pod has a launcher older than this release: its agent starts without the credential, and its model calls fail until the pod is replaced.

For an environment key, put `ANTHROPIC_API_KEY: <the providers Secret's key>` in `provider_keys`.
Legion holds the configured route against repository settings for either form ([Phase workers on Claude Code](../deployment.md#phase-workers-on-claude-code)).
The split is `pod.env`'s own rule: it refuses a credential-shaped name outright (`entry <n> sets a credential-shaped variable: a credential comes from a
Secret, …`), which is why the key takes the `provider_keys` route.
A provider key reaches every role's child under this runtime, Oh My Pi's included
— that is this runtime's standing rule for every provider key, not something a Claude Code role changes:
`--provider-env-dir` already exports every configured key into the child of every role.
Oh My Pi's own model configuration (a profile overlay such as `deploy/kubernetes/operator-route/models.yml`) reaches Claude Code not at all, so a deployment that routes Oh My Pi through a gateway gives Claude Code those two variables of its own.

`setup` is the deployment's setup command, an argv run for every role
— each workflow role in its own namespaces of an issue pod, and the controller in its container under `controller: daemon` — before each start of that role's Oh My Pi:
a fresh role's, a resumed one's and a replaced pod's alike, since a relaunch may come up in a new pod, whose filesystem outside its volumes is new.
It is one command for every role; a shell command is `[/bin/sh, -c, '<command>']`.
It runs as the role's user (uid 1000), in the container's working directory (the issue's workspace, or the controller's `/legion`), with the environment Oh My Pi gets:
the role's gh files and git credential entries ([Anatomy of a Sandbox pod](anatomy-of-a-sandbox-pod.md#anatomy-of-a-sandbox-pod)).
A clone uses the token for the repository's owner when the role's bundle holds that owner.
It runs after the install a stale-plugin relaunch makes ([Contract discipline](contract-discipline.md#contract-discipline)), with stdin from `/dev/null` and its stdout on stderr, so neither touches the RPC stream the shim and Oh My Pi share.
Its output is in the `roles` container's log on lines prefixed `<role>: ` (`kubectl logs <pod> -c roles | grep '^<role>: '`), and in the controller's pod in the `controller` container's log.
Oh My Pi starts only once it exits 0.
A non-zero exit ends the start with `legion setup: runtime.kubernetes.setup exited <status>; not starting Oh My Pi` on stderr and the command's own exit status, which the launcher reports as the generation's exit:
the daemon reads the role as gone, charges a launch failure, and retries until the budget ends the claim in a `worker-died`, as it does an install that fails.
Its run counts against the launch's registration deadline (`worker_boot_timeout_seconds × worker_boot_registration_deadline_intervals`, 360 s by default) and adds to every start's time.
The container's filesystem keeps what an earlier start in the same pod wrote, so a command that installs something should succeed when it is already there.

**A role's `setup` may install an Oh My Pi plugin marketplace from GitHub.**
A private marketplace repository is reachable when the role's App installation holds it and the role's bundle projects its owner.
`omp plugin marketplace add` clones into a temporary directory and renames it into place.
On the role's home overlay, gVisor marks a renamed directory opaque by writing the extended attribute `trusted.overlay.opaque`.
A task in the role's nested user namespace may not write that attribute, and gVisor panicked when that write was refused, which ended the pod's whole sandbox:
the pod's `roles` container exited 128 (the deployment repository's issue INFRA-1262).
`kubectl exec` runs outside the role's namespaces, which is why the same command exited 0 there.
Since legion-v19.18.1 the overlay carries `userxattr`, so the mark goes to the `user.overlay.` attribute namespace, which the role may write ([Anatomy of a Sandbox pod](anatomy-of-a-sandbox-pod.md#anatomy-of-a-sandbox-pod)).
This `setup` installs one plugin of a marketplace, and stops no role when a step fails:

```yaml
runtime:
  kubernetes:
    setup:
      - /bin/sh
      - -c
      - |
        [ -z "${LEGION_CONTROLLER:-}" ] || exit 0
        cd "$HOME" || { echo "setup: cd $HOME failed" >&2; exit 0; }
        repo=acme/agent-skills marketplace=acme-skills plugin=agent-skills
        omp plugin marketplace remove "$marketplace" >/dev/null 2>&1
        if ! timeout 120 omp plugin marketplace add "$repo"; then
          echo "setup: omp plugin marketplace add $repo failed" >&2
        elif ! timeout 60 omp plugin install "$plugin@$marketplace" --force; then
          echo "setup: omp plugin install $plugin@$marketplace failed" >&2
        elif ! omp plugin enable "$plugin@$marketplace"; then
          echo "setup: omp plugin enable $plugin@$marketplace failed" >&2
        fi
        omp plugin marketplace remove "$marketplace" >/dev/null 2>&1
        exit 0
```

- It skips the daemon-launched controller (`LEGION_CONTROLLER` is set in the controller's agent and nowhere else).
  The controller's shim runs under role-init with a home overlay of its own, on the controller's volume outside a microVM (`command`, `packages/daemon/internal/launcher/launcher.go`), and no measurement covers a clone there.

- It runs from `$HOME`.
  A role's `setup` runs in the issue's workspace, and from `$HOME` a project-scope plugin registry of the issue's repository (`omp plugin --scope project`) takes no part.

- `acme-skills` is the `name` the repository's marketplace file gives, and `agent-skills` is a plugin that file names.

- It removes the marketplace first, because `omp plugin marketplace add` refuses a name already added, and a start that ended before its last step leaves the name added.
  It removes it again at the end, which deletes the clone from the role's home and keeps the installed plugin: a clone is the marketplace repository's whole tree (49 MB for one measured marketplace), and each role of a pod has a home of its own.

- It installs only after the `add` succeeded, because an install of `<plugin>@<name>` whose `<name>` is no registered marketplace goes to npm.

- It enables the plugin after the forced install, because `omp plugin install --force` keeps a disabled plugin disabled.

- It bounds each step that can wait on the network with `timeout`, 120 s for the clone and 60 s for the install, so the whole command stays well inside the launch's registration deadline (360 s by default).

- A failed step prints one line that names it, and the command exits 0 in every case.
  So the role starts with the plugins its home already has, and its next start tries again.

Under `runtime: kubernetes` it also requires `daemon_url`, `envoy_url`, `nats_urls`, `envoy_token_file` (unless `runtime.kubernetes.agent_secrets.exchange_audience` is set: [The daemon's own Envoy credential](the-daemons-own-envoy-credential-no-envoy_token_file.md#the-daemons-own-envoy-credential-no-envoy_token_file)), `operator_token_file`, `dispatch_url`, `github_apps` and `projects`.
It refuses `omp_invocation` and `omp_launch_prefix`: every pod runs the worker image's Oh My Pi.
A `worker_backends` entry that puts a phase worker on `claude` is accepted here as it is under tmux:
the worker image carries the claude-envoy plugin and Claude Code's pin, and such a role's pod installs the pinned Claude Code at launch, verifies it, and runs `legion claude-bridge -- <that
claude> -p …` in place of Oh My Pi, its launch failing loudly when the fetch fails or does not verify (the image's contents in [Worker image](worker-image.md#worker-image);
the refusal that named `runtime: tmux` is gone; the loader still refuses the architect, whom no harness but Oh My Pi runs).
What an operator supplies for such a role is its model route (`model_key_command` or `provider_keys`, and `pod.env`, above).
Every address a pod is handed must be one a pod can reach, so `daemon_url`, `envoy_url`, `dispatch_url` and each `nats_urls` and `native_nats_urls` entry may be neither loopback nor the unspecified address, and neither may the worker-stream host a pod dials:
`advertise_host` when the file sets one, `bind` otherwise.
`bind` and the host of each of those URLs and of `agent_secrets.url` must be ASCII.
This is a breaking configuration change for a file that names a host in Unicode; write it in its `xn--` form.
`envoy_url` and each `nats_urls` entry are endpoints, not request URLs: they refuse a query string or fragment.
This is a breaking configuration change for a file that has either; put credentials in URL userinfo or in a Secret, never in a query.
`envoy_url`, `dispatch_url`, `daemon_url` and each `nats_urls` entry also refuse an `@` after the host, which is how a token or password holding an unescaped `/`, `?` or `#` written in the userinfo parses; write such a credential percent-encoded (`%2F`, `%3F`, `%23`).
The check reads the decoded path, so a `%40` in the path is refused as an `@` is; an endpoint's path that holds one has to drop it.
The refusal names the key, or a `nats_urls` entry by its position, and quotes none of the URL.
`native_nats_urls` is optional, and each of its entries has the form and the checks of a `nats_urls` entry.
It lists the NATS servers that a pod's Envoy client connects to when the Envoy listener puts the session on the native path, and every pod receives it as `ENVOY_NATIVE_NATS_URL`.
The daemon itself connects to the servers of `nats_urls` alone, so where one set of servers carries both paths, name it in both keys.
Without the key the variable is not set, and an agent has servers for the native path only where its own `envoy.json` names them (`envoy.nativeNatsUrls`).
On a machine whose `envoy.json` asks for the broker's token (`natsAuth: broker`) and whose environment sets no `NATS_AUTH`, name the same servers in that file's `envoy.nativeNatsUrls` first: a session there leaves out a list that the file does not name, says so at its start and stays on the relay.
A `runtime.kubernetes.plugins` http(s) source refuses an `@` in its query, in its fragment, or in any path segment other than the plugins' scope `@sjawhar`, which a registry tarball URL holds as a segment of its own (`/@sjawhar/pi-legion/-/pi-legion-<v>.tgz`, Artifactory's `/api/npm/<repo>/@sjawhar/…`, GitHub Packages' `/download/@sjawhar/…`), naming the key alone.
The fragment and the path are read decoded, so a `%40` in either counts as an `@`; the query is read as written, so a `%40` there loads, and it is no userinfo for a credential to land in.
A credential pasted as the URL's user lands there when it holds a `/`, `?` or `#`: write it percent-encoded (`%2F`, `%3F`, `%23`); an `@` the path itself holds outside the scope, remove.
No plugin refusal quotes the source, the version refusal included.
A `nats_urls` entry with an `@` after its host, or holding a comma, is refused too, and so is one that does not parse, and a websocket entry whose path or host stops parsing once the NATS client's handshake decodes it.
The NATS client reads a comma as the end of a server URL, so list each server as its own entry.
A user name or password holding an unescaped `/`, `?`, `#`, space or comma ends the URL's host part early or splits it into two servers, so write such a credential percent-encoded (`%2F`, `%3F`, `%23`, `%20`, `%2C`).
An unquoted item of a `[...]` list that carries a user name or password, tagged `!!str` or not, is refused: YAML splits such an item at every comma, so quote it or write the list as a block list.
So is a list that mixes websocket (`ws`, `wss`) and other schemes, an entry that is empty or no string, and an entry whose host and port are not written as an address the NATS client dials (a port past 65535 or of 0, three colons, an IPv6 address with a port and no brackets, a zone among them, though the client would bracket that one itself): write an IPv6 host in brackets (`nats://[::1]:4222`), and a port from 1 to 65535 or none.
Each refusal names the entry by its position alone (`nats_urls entry 2 …`), never by any of its text.
`advertise_host` is an IP address or an ASCII DNS name, the host alone, and only `runtime: kubernetes` accepts it.
A pod's own IP changes on every restart, so a daemon running inside the cluster binds `0.0.0.0` and lets `advertise_host` name the Service DNS name that reaches whichever pod is live.
Pods dial it at the port the worker stream listens on, so the Service exposes `worker_stream_port` as that same port number.
A daemon on a fixed host (a devbox or a VM) leaves `advertise_host` unset and binds that host's own address, which pods then dial.
A loopback `bind` is refused either way: a listener bound only to loopback answers no Service and no pod.

The daemon says when it is serving on `GET /readyz`, at the API port `port` names (13370 by default, `defaultPort` in `packages/daemon/internal/config/config.go`).
It carries no token and reads no database, and what a caller sees follows the daemon's life:

- While the boot runs, no answer at all.
  The daemon binds its port early in the boot but serves HTTP only once the boot is done (`serve`), so a request waits in the kernel's queue until the caller's own timeout runs out, and a probe reads that as a failure, which it is.

- `200 {"status":"ok"}` once the daemon serves: its runtime built, its launcher acceptor installed and its API serving.
  The latch is set one goroutine start after the server begins, so `503 {"status":"starting","waitingFor":"the daemon to serve"}` answers only a request that reaches that instant.

- `503 {"status":"stopping"}` from the moment the daemon's stop begins, on a connection the server still holds through its drain.
  A new connection gets no answer, because the drain closes the listener at once.

It is a one-way latch of that boot and reports nothing else: not the pool, not the database and not the load, so the answer is the same under any load and while every connection of the pool is busy.
`/healthz` answers 200 on every request the API takes, the drain's included, and says nothing about the boot, so a probe reads `/readyz` instead.
The daemon's own manifests are not in this repository; declare the probe on its container where they are:

```yaml
readinessProbe:
  httpGet:
    path: /readyz
    port: 13370 # the daemon's `port`
  periodSeconds: 5
  timeoutSeconds: 3
  failureThreshold: 3
  successThreshold: 1
```

Declare it as a readiness probe and never as a liveness probe.
The daemon's Service carries the API port and the worker-stream port under one selector, so a probe that failed while the daemon was busy would take the worker stream out of the Service while every pod's launcher was trying to reach it, and the daemon's Deployment runs one replica with the `Recreate` strategy, so no second pod answers in its place.
A liveness probe on it would restart that one daemon for the same reason, in the middle of its drain.

`legion config check` runs all of it without starting the daemon, writing a file or running a key command, and then every refusal boot makes from the files and the environment before its first write, in boot's words:
the operator, Envoy and Dispatch bearers' files, the NATS nkey seed, the instructions file, the plan guidance file (`plan_guidance`, refused when it is unreadable or blank, when the path is not a regular file, and when the file holds more than 64 KiB), and the runtime's own reads (the kubeconfig and every value's translation;
under tmux, the OMP invocation, through `mise where` when it names a `mise` tool, and the host's `gh`, `git` and `jj`).
After its `Config OK: project=…` line it prints one line per deployment capability the file alone leaves open with no decision
— `resource-limits` under tmux, where a pane reserves no CPU and memory, and `secrets` when no broker is configured
— in boot's words (`capability <name> is open: <detail>; to record a decision,
add to legion.yaml: capabilities.decided.<name>: "<reason>"`), and still exits 0:
a report, not a refusal ([The deployment's capability report](the-deployments-capability-report.md#the-deployments-capability-report)).
It prints each loader warning after that line too, and exits 0:
For example, the loader accepts `projects.<KEY>.deploys` and warns that the key is unused.
`legion start` logs the same warning as it boots.
What it does not do is what boot writes or runs: the state directory, secretsd's provider keys, the plugin gate and the image probe.

The NATS nkey seed is optional, as on tmux:
`nats_nkey_seed_file` (relative to `legion.yaml`'s directory), else `NATS_NKEY_SEED_FILE`, else `NATS_NKEY_SEED` in the daemon's environment, is the `legion-pane` user every pod connects as, and the user the daemon's own NATS connection authenticates as when it has neither a service token nor a seed of its own (below).
A set source that is empty, missing, unreadable, blank, readable by more than its owner, or not an nkey user seed refuses boot, naming the key; a file that could not be read is named by the key and the system's reason, never by its path, and only a file that was opened is named by its path too.
One exception: when root owns the file and the daemon is not root, its group may read it, since a daemon running as a non-root uid in a pod reads a mounted Secret
— always root's — only through the pod's `fsGroup`.
Mount it with `defaultMode: 0440`, never the kubelet's default `0644`, which others can read;
any other seed file, the daemon's own or another user's, stays 0600.
A daemon running as root in a pod has no such exception:
under `fsGroup` its mount is `root:<fsGroup>` 0440, which the reader refuses for a root reader, so give that pod no `fsGroup` and mount the Secret with `defaultMode: 0400`, or pass the seed as `NATS_NKEY_SEED` (and the daemon's own as `NATS_DAEMON_NKEY_SEED`) from a `secretKeyRef`.
`legion config check` reads the seed as boot does, and its OK line then names the seed's user by public key (`Config OK: project=<project> design-gate-steps=<steps> nats-nkey-user=U…`), never the seed.
With one, every pod's `NATS_NKEY_SEED_FILE` names `/var/run/legion/providers/NATS_NKEY_SEED`, the providers Secret's own `NATS_NKEY_SEED` key, which every pod and the image probe mount beside the `provider_keys`, whatever a launch carries:
the daemon never copies the seed into a claim's Secret.
Put the same seed in the providers Secret under that key.
The image probe refuses boot when the kubelet cannot mount the key, when it holds no user seed, and when its user is not the pane seed's (the probe reports the user's public key, never the seed);
it reads the key by the daemon's rule above.
A probe that reports no user at all is an image whose `legion probe-image` predates the report, and the refusal says to build the image from the daemon's commit:
a current one exits 1 on a blank or invalid key.
The shim skips the file, since the pointer names it, so the seed is never a variable of Oh My Pi or the tools it runs.
With none, a pod carries no pointer and mounts no such key.
While the daemon has a seed, `provider_keys` may neither name `NATS_NKEY_SEED` (on either runtime) nor read the Secret's `NATS_NKEY_SEED` key under another name, and `pod.env` may not set `NATS_NKEY_SEED_FILE`.

The daemon's own NATS seed is optional too, and no pod ever gets it:
`nats_daemon_nkey_seed_file` (relative to `legion.yaml`'s directory), else `NATS_DAEMON_NKEY_SEED_FILE`, else `NATS_DAEMON_NKEY_SEED` in the daemon's environment, is the `legion-daemon` user the daemon's connection authenticates as.
That user's grants, which `legion-pane` does not hold, cover what the connection uses:
publish `$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS`, `$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.>`, `$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.>`, `$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.>` and `$JS.ACK.ENVOY_NOTIFICATIONS.>` (which its five durables for unscoped intake, `legion-go-<project>-dispatch`, `-wake`, `-wake-project`, `-private-wake` and `-kept`, use; the trailing `>` reaches every other consumer of the stream too, except that the auth service or a GCP hub denies the create, pull and acknowledgement of each protected consumer that a daemon does not own, and it lets the seed create a push consumer that delivers stream messages to any subject), `$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS` (the stored-message get with which `legion state` reads a consumer's oldest waiting message where the daemon does not hold it;
without it the state's `consumers` show `unavailable: read the oldest waiting message: context deadline exceeded` on a consumer whose oldest waiting message the daemon does not hold, its waiting count still shown), and subscribe `notifications.github.repository_cache` (without it the daemon reads a renamed or changed repository again only on demand, and says so in a warning, and each repository cache fetches only on an issue pod's tip and its hourly backstop) and `_INBOX.>` (which receives every reply any client on the server gets, key-value reads and watch updates included, such as the listener's `envoy_roles` and `envoy_sessions` watchers).
The `legion-go-<project>-kept` durable takes the notices Envoy stores for the project's daemon, filtered on `notifications.envoy.kept.daemon.<project>.>` ([Envoy](https://cybermonklabs.github.io/legion/dispatch/envoy/#notices-of-a-role-message-envoy-did-not-deliver) says what they carry), and needs no grant beyond those subjects.
Since they reach every project's daemon consumers, its filter alone keeps one project's notices from another project's daemon.
The daemon publishes on no core subject: role and controller notices go to the Envoy listener over HTTP, and control directives over the worker stream, so the Go daemon needs no `legion.ctl` grant.
Once its consumers are open, each start also publishes `$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.legion-go-<project>-dispatch-server`, the delete of the consumer releases v13.19.0 to v19.29.3 opened, and the user's grant names it for each project whose daemon connects as the user:
without it NATS refuses the delete without an answer, the daemon logs the refusal at error and `intake: an earlier release's durable consumer's delete was not answered in time` at warn, with the consumer, the subject, the bound and the error, and the boot goes on two seconds later with the consumer left on the stream.
Neither the `daemon: true` set of `gcp:NatsHub` and `gcp:ClusteredNatsHub` nor the auth service's `daemon/-/*` grant holds that delete, so a daemon on any of them logs those lines at every start (a `daemon/-/-` grant holds it for the account's own projects); a user of either hub that should delete sets `permissions` instead, with that set's entries, the delete, and a copy of the publish denies that the hub renders for `daemon: true`.
A hub adds no protected-consumer deny to a `permissions` user, so without that copy the seed can create, drain and acknowledge every consumer of the stream ([Envoy](../site/src/content/docs/dispatch/envoy.md#the-nats-grant-a-legion-daemon-needs)).
A release that renames one of the daemon's consumers adds the old name to those deletes (`DaemonEarlierConsumers` in `packages/envoy/natsgrant/daemon.go`), so the grant names its delete before that release reaches the daemon.
To check the grant, create the five durables, restart onto them, and check that the daemon reads their lag and acknowledges a Dispatch event, a wake report on each of the three wake subjects that it reads and a stored notice.
See the daemon's permission test (`packages/daemon/internal/daemon/nats_permissions_test.go`) for the grant checks.
For unscoped Dispatch intake, repository recovery uses a short-lived JetStream consumer to read the last matching sequence from the stream leader.
While that read gets no answer, recovery changes nothing and tries again.
The daemon checks the Dispatch consumer's position against that target before releasing held roots.
If the consumer reports no work but its delivered sequence is short of the target, a leader probe can confirm that no matching message is left before the target.
A failed probe leaves the hold in place until the consumer reaches the target or a later read confirms coverage.
A user whose grant leaves out the create of these probes (`$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.legion-go-<project>-dispatch-probe-leader` and `-probe-empty`) gets no answer to them, so recovery tries again without end, and a hold that already stands lasts longer, until the consumer itself reaches its target.
With `scoped_nats_intake`, the daemon uses probes scoped to each consumer's filter, and `legion state` can report the age of an event only while the daemon holds it.
The daemon never asks for the stream's info, although the user's grant holds `$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS`; the grant of a `daemon/-/-` entry does not.
The daemon's seed is read by the same rule and refusals as the pane seed, the group-readable mount included, and neither seed falls back to the other:
an unusable daemon seed refuses boot even beside a good pane seed.
Unset, the daemon connects with its service token when one is set (the paragraph below), else as the pane seed, and with none of them, with no credential.
Keep it out of the providers Secret, which every pod mounts:
in-cluster, put it in a Secret of its own, mounted into the daemon's pod alone with `defaultMode: 0440` (0400 with no `fsGroup` for a daemon running as root, as above;
on a host, a 0600 file the daemon's uid owns), and name that file in `nats_daemon_nkey_seed_file`.
No launch carries it, and a tmux pane's environment drops its variables with every other credential-shaped name.
That keeps the seed out of what the daemon hands a pane, and whether it is out of a pane's reach depends on who the panes run as:
on the tmux runtime a pane runs as the daemon's own uid unless `runtime.tmux.pane_user` names a user of the panes' own, and a pane that runs as the daemon's uid can read the daemon's seed file, or `/proc/<daemon pid>/environ` when the raw `NATS_DAEMON_NKEY_SEED` is used.
The daemon/pane split limits what a leaked pane seed can do, not what such a pane process can do;
the process boundary holds when the daemon runs apart from its agents: in a pod of its own (the Kubernetes runtime), or under a pane user, whose boot refuses to start while that user can read the daemon's seed file, its database password file, its operator token or its `/proc/<pid>/environ` (`docs/deployment.md`, "Running panes as their own user").
Every command the daemon itself starts (git and jj in a managed repository's checkout, `mise where`, a key command) runs without `NATS_NKEY_SEED` and `NATS_DAEMON_NKEY_SEED`, so a seed passed by value never reaches a repository's tooling;
still, prefer the file forms (`nats_nkey_seed_file`, `nats_daemon_nkey_seed_file`, or the `_FILE` variables), since a value stays in the daemon's own process environment.
At boot the daemon logs, once, `legion daemon connects to NATS` with `user=U…` (the public key, never the seed), `paneUser=true|false`, `seed=daemon|pane|none`, and `scopedIntake=true|false` (`scoped_nats_intake`).
`legion config check` reads it as boot does and adds `nats-daemon-nkey-user=U…` to its OK line.
Every permission the server refuses the daemon's connection, a subscription or a publish (its JetStream consumers' API requests included), is logged at error as `NATS refused the daemon a permission: its NATS user lacks that grant` with its `operation` and `subject`;
the server reports a refusal asynchronously, and nats.go's default handler would only write it to stderr, outside the daemon's log.
Every other asynchronous error is logged at warn with the `subject` of the subscription it names, a dropped connection at warn as `NATS connection lost` with its `error`, the reconnect at info as `NATS connection restored` with its `server`, and a terminal close (a fatal server `-ERR`) at error, once, as `NATS
connection closed` with its `error`.
Reconnects never run out: the connection never drops a server from its pool for having failed too many times, so an outage mid-run shows as `NATS
connection lost` and then, once NATS answers again, `NATS connection restored` — never a close.
With a seed or no credential the daemon waits nats.go's own default 2 s before each try.
With its service token, whose login the auth service ends after at most 15 minutes, it tries again within 50 ms, and then after waits that grow from 125 ms to at most 2 s (`natsconn.PromptReconnect`).
A server that keeps refusing to reconnect for any reason short of the two shapes that do close it
— an unrecognized server `-ERR`, or, for a seed or no credential, the same authorization error twice in a row (nats.go's own terminal-close rules)
— never closes the connection and so never logs either of those two lines again:
a repeating handshake failure, say a server that accepts the TCP connection but never completes the protocol handshake, retries silently behind the one `NATS connection lost` line.
A separate warn, `NATS has not
reconnected`, covers that gap: first after 3 minutes down, then every 3 minutes after that while the connection stays down, naming the downtime so far and the connection's own last-seen error
— usually empty during a plain refused dial, since nats.go clears it on every failed attempt, and naming the failure's own cause while a handshake keeps failing, since nats.go leaves that one in place until the connection succeeds.
At boot an unreachable NATS or Dispatch delays the boot instead of exiting, retried one second doubling to one minute, forever, logged at warn as `boot probe failed
transiently; waiting to run it again` with its `probe` (naming which:
`connect Envoy NATS`, `list Dispatch issues for admission`, `catch up the roots that run or wait on a person`, or `catch up the check states the daemon missed`), `attempt`, `retryIn` and `detail`.
Each catch-up probe also waits and runs again when its attempt reaches its own one-hour bound while the daemon runs, resuming after the roots it finished, or reading on after the last log event it applied.
A stop ends it; a TLS refusal joined with that bound refuses the boot.
A TLS alert from NATS or Dispatch, such as a server that demands a client certificate or speaks no TLS version the daemon does, is an answer and not an outage, so it refuses the boot at once (`tlsalert.In` in `packages/envoy/tlsalert`).
So does a certificate the daemon cannot verify, from NATS or Dispatch; a NATS URL whose port answers first with a line that is not INFO, such as an SSH server's; and an `https` Dispatch URL on a plain-HTTP port or on a port that answers in neither TLS nor HTTP (`dispatch.TransportRefusal`), at every boot probe of Dispatch, the catch-up of the roots that run or wait on a person included, which stops rather than skip the root.
The two NATS refusals hold for one `nats_urls` entry: with several, nats.go answers with the last server's error, so a refusal from an earlier server followed by a refused dial on the last one reads as no servers available, and the boot waits (the LEGION-580 limit below).

The daemon's own NATS connection can present the daemon's projected ServiceAccount token in place of a seed, to a hub whose connections the secrets broker's NATS auth service admits:
`nats_daemon_service_token_file` (relative to `legion.yaml`'s directory), else `NATS_DAEMON_SERVICE_TOKEN_FILE` in the daemon's environment (its path taken as given), names the token's file, and every connect then presents user `service` with that token as its password.
Mount it into the daemon's pod as a projected ServiceAccount token whose `audience` is the broker's `BROKER_NATS_K8S_AUDIENCE`, with an `expirationSeconds` of 3600:
the auth service refuses a token that lives longer than an hour from its issue (`longestServiceToken`, `packages/envoy/internal/cipher/natscallout/decide.go`: a token login's hour, beside a minute of clock skew).
The kubelet replaces a token when 80 percent of its life is over, so a token that lives less than 50 minutes is replaced with less than 10 minutes left, and the daemon may have to wait for the later one.
The shorter a token lives, the longer that wait can be, and a hub that draws the length of each login can then end one before the later token comes.
With `daemon/-/*=system:serviceaccount:<namespace>:<name>` in `BROKER_NATS_SERVICES`, the broker gives the daemon its full grant.
For a project-scoped grant, use `daemon/-/-=system:serviceaccount:<namespace>:<name>` and set `scoped_nats_intake: true` in the daemon's `legion.yaml`.
The broker takes the projects from the account's token-exchange entry, the same entry that scopes its Dispatch token.
Only a `daemon/-/-` entry gives the daemon its rights at the role service: for each of those projects, the send to a role, the question who holds one, and the replies.
Keep the broker entry at `*` while enabling `scoped_nats_intake` on the daemon release.
Once it runs with the new calls, and the broker runs an Envoy release that lists each consumer of that daemon release, switch the broker entry to `-` and restart the daemon to replace its existing grants.
Then read the consumers of `ENVOY_NOTIFICATIONS` (`nats consumer report ENVOY_NOTIFICATIONS`, then `nats consumer info`), and look at each that has a delivery subject:
the wide grant may create such a consumer under any name, and it goes on delivering after the entry is narrowed.
Keep `listener-<machine id>`, which each listener has, and `delivery-events`, `legion-state-events` and `delivery-jobs`, which are Dispatch's: an older Dispatch needs `delivery-jobs` during a roll and after a rollback.
Where you do not know who owns another one, ask first, and delete it only once you know that no service uses it.
The broker lets no login delete a consumer that has one of the daemon's own names (`packages/envoy/natsgrant/protected.go`), so such a one stays until a login from outside the broker that may delete it does so.
The one exception is `legion-go-<KEY>-dispatch-server`, which the project's own daemon may delete once its entry is `-`.
Then list the stream's consumers named `legion-go-<KEY>-*` and `legion-go-<token>-answers`, `<token>` the key's letters and digits in lower case, with their filters, as a NATS user that may read them (`nats consumer report ENVOY_NOTIFICATIONS`, then `nats consumer info`).
Each filter must be one of those that `DaemonConsumers` in `packages/envoy/natsgrant/daemon.go` gives that name.
At each start the daemon sets the filter of every consumer that its release opens, and the consumer keeps its place in the stream.
A consumer that its release does not open keeps the filter that it has, another project's included, and the scoped grant lets the daemon pull every consumer that the broker's release lists.
Where such a filter differs, run a daemon release that opens the consumer.
No daemon release opens `legion-go-<token>-answers` yet.
Where that consumer exists with another filter, set the one that `DaemonConsumers` gives it by one consumer update, and do not delete the consumer.
Send the update under the daemon's own account, with replies below that account's own inbox prefix (`natsgrant.InboxPrefix`): its login may set that filter and no other.
Leave the consumer's other fields as they are, and read its filter and its place back.
Try this on a staging hub first, with messages that wait and messages in hand.
The start under `-` is finished once each of these filters fits and `legion-go-<KEY>-dispatch-server` is gone.
Each start asks the hub to delete that consumer, so restart the daemon where the list still shows it.
A `legion-go-<KEY>-github` that an earlier release left does not keep the start open: `DaemonConsumers` gives it no filter, and the scoped grant lets the daemon read none of it.
The broker builds the scoped grant from the consumers that its own release lists (`natsgrant.DaemonConsumers`).
So while the entry is `-`, upgrade the broker before a daemon release that opens a new consumer, as the release that opens `legion-go-<project>-kept` does: a daemon that is refused the create of one of its consumers does not start.
Where the daemon must go first, restore the entry to `*` until the broker runs an Envoy release that lists the new consumer.
Before the entry becomes `-`, the broker must run `legion-envoy-v74.0.0` or later, and the daemon `legion-v42.0.12` or later.
An earlier broker still lets a daemon at `-` read `legion-go-<KEY>-github`.
An earlier daemon can open that consumer at its start, or read the info of `ENVOY_NOTIFICATIONS`.
At `-`, a broker of `legion-envoy-v74.0.0` or later refuses it the consumer, and one whose scoped grant does not hold `$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS` refuses it the info too.
A daemon that is refused either does not start, so upgrade the daemon before the broker.
Before a daemon goes back to an earlier release, restore its entry to `*`.

A project whose daemon does not run on the hub needs none of the steps under an entry that is still `*`.
Give the broker the entry `daemon/-/-` first, with the broker and the daemon at the releases above, and the broker on an Envoy release that lists each consumer of the daemon's release.
Then start the daemon with its own service token and `scoped_nats_intake: true`, and check as above that the start is finished.
Where an older daemon of the project ran on that hub before, this start takes over its consumers, and opens the new Dispatch consumers as below.
The start also deletes `legion-go-<KEY>-dispatch-server`, so do not start the daemon where messages wait in that consumer which `legion-go-<KEY>-dispatch` will not deliver.
That is so where they are older than the place of `legion-go-<KEY>-dispatch`, and where neither the hub nor the daemon's database has a place for it, since it then begins at the next message.

With `role_service: true`, the daemon starts only with `scoped_nats_intake: true` and its own service token, and its error names the setting that is missing: only a `daemon/-/-` entry lets it send to the role service.
So take `role_service` out before anything else that this section puts back.
For rollback, restore the broker entry to `*` and reconnect the daemon before disabling `scoped_nats_intake`.
Before disabling scoped intake, stop new events on the lanes the old client does not read and let the scoped daemon finish those lanes.
Check that both pending and unacknowledged counts are zero.
This includes the separate rank and access-change consumers and the two private Dispatch consumers, `-private-dispatch` and `-private-project`.
If the publishers cannot stop or a consumer has work left, keep scoped intake on.

Before each opt-in, run `packages/envoy/scripts/daemon-release-gate.sh --deployment <owner/repo> --project <KEY> --context <kube-context> --daemon <namespace>/<deployment> <first-scoped-release-commit>`.
It checks the image pin and the image that each pod of the daemon's Deployment runs.
Opt in only on `GATE OPEN` (exit 0): `GATE SHUT` (exit 1) means the pin or a running daemon is older than the commit, and `UNKNOWN` (exit 3) means one of them could not be read.
A project whose daemon runs no pod gives `GATE SHUT` where its pin is too old, and `UNKNOWN` where its pin passes.
For a project with `replicas: 0` or `daemon: false` in the project manifest, the gate does not read the pin and gives `UNKNOWN` whatever the pin is.
On either `UNKNOWN`, before the first start, read from the commit of the pinned image that it holds the first scoped release's commit.
Run with no arguments, [the script](../../packages/envoy/scripts/daemon-release-gate.sh) names the project manifest and the renderer that it needs.
Run `packages/envoy/scripts/scoped-daemon-proof.py --help` for the release proof inputs.
The proof exits 0 when every check passed, 1 when a check failed or neither try of a refusal check completed, 2 for an invalid input, and 3 (`UNKNOWN`) when it could not read the candidate or its scratch data, when another client of the daemon's account is connected, or when the hub refused a check at the second try alone.
Start the exact candidate daemon on a disposable loopback hub named `legion-scoped-proof-<id>` with scratch-only credentials and a scoped broker entry.
Keep it the only client of its account there: a second one could acknowledge the proof's wake in its place, so the proof then answers `UNKNOWN`.
The proof checks one of the daemon's two readers of its project's own wakes.
Without `--private` that is `legion-go-<KEY>-wake-project`, and the candidate must be a release whose daemon opens that reader at each start.
With `--private` it is `legion-go-<KEY>-private-wake`.
Use a scratch NATS auth callout configuration that places the daemon in the global account.
Give the proof's NATS administrator permission to publish fixture wakes and make the stream and consumer reads below, but do not grant it an acknowledgement subject.
Start `packages/envoy/internal/testnats/cmd/calloutd` with `-keys <scratch-keys>`, `-nats <loopback-url>`, `-services daemon/-/-=<account>`, `-service-tokens <scratch-tokens>` and `-daemon-projects '<account>=<KEY>'`.
The daemon presents the scratch token from the file named `<account>` in `<scratch-tokens>`.
Give the scratch notification stream the wake subjects of both projects, public and private, and enable direct reads.
The proof verifies the running build and reply inbox, stores one wake for each project, and requires that the daemon acknowledges its own project's wake on that reader.
The wake names a session that no daemon knows, so the acknowledgement shows that the daemon read it and not that an agent woke.
It also checks the broker refuses foreign consumer creation, stored message reads, and reply subscriptions.
As the control, run a release without the scoped calls on the same grant in a fresh scratch instance.
It must fail with exit 1 before the proof reports a pass.
Run it while the old daemon is connected: a daemon that has left the hub gives `UNKNOWN`, which is not the control's failure.

The narrower grant keeps the shared wake and the notices of repository changes, and hears no report of a role message that was not delivered.
Of GitHub's events it reads only those notices.
It reads public Dispatch issue and rank events across projects, and private Dispatch and wake subjects, and the notices that Envoy stores for a daemon, only for the account's exchange projects.
Each intake consumer has one filter.
The scoped grant names two readers of a project's own wakes, one for each subject: `legion-go-<KEY>-wake-project` for the public `notifications.legion.<token>.wake`, and `legion-go-<KEY>-private-wake` for the private `private.<KEY>.notifications.legion.wake`.
It lets the daemon make each with its own subject alone, and delete, pause or reset neither.
Each daemon opens both at each start, whatever its project's privacy and its grant, beside `legion-go-<KEY>-wake` for the shared subject.
A new or lost reader of a project's own wakes starts at the beginning of its subject, and a wake that the daemon applied or somebody discarded does nothing when it is read again.
Boot creates each new Dispatch consumer at the place that the daemon's database holds for it.
Where the database holds none, the consumer begins at the old Dispatch consumer's acknowledgement floor plus one, or at the first message of its own subject where the old consumer already has its scoped filter.
A daemon that has no old consumer starts them at the next message.
To find how far a consumer has read, the daemon opens a short-lived, bounded probe on that consumer's own filter.
The grant also allows the daemon to publish GitHub rate telemetry.
Before the first private project of a stack turns private intake on, all of these must hold:

- The start of its daemon under `-` is finished, as above.

- No daemon of the stack still has an entry with `*`, or the person who answers for the private projects has accepted that.
  Such a daemon can read every message of `ENVOY_NOTIFICATIONS`, and other clients' replies through `_INBOX.>`.
  It can also take messages from the consumers of another project's daemon and acknowledge them, so that the other daemon never gets them.
  The listeners keep that right to `_INBOX.>` until their account is separate.

- You have looked at each consumer of `ENVOY_NOTIFICATIONS` that has a delivery subject, as above, and at each `legion-go-<KEY>-github` that an earlier release left.

Keep private intake off while a consumer with a delivery subject has no known owner.
Keep it off too while a `legion-go-<KEY>-github` has a delivery subject, no filter, or a filter outside `notifications.github.>`.
A login from outside the broker must first correct or remove such a consumer: the daemon's own login may not.

The broker also requires `BROKER_NATS_LEGION_PROJECTS` and `BROKER_NATS_LISTENER_MACHINE_IDS` while its auth service runs.
Set the former to every project key on the hub and the latter to every configured listener machine id, including each listener, webhook-listener, dispatch, dispatch-listener and edge-listener service entry's id.
Both are nonempty lists separated by spaces or commas; use `json=` followed by a JSON string array for machine ids with interior spaces or characters a service entry cannot carry.
The project list includes each proof-frontier entry's projects.
Missing, malformed, repeated or inconsistent entries refuse broker startup.
A `wake-advisories` service entry also requires `BROKER_NATS_WAKE_READERS`, the space-separated wake readers of the hub's projects (and `theorem-session-watch-wake`) that its grant enrolls; an empty value, a name that is no such reader, or a repeated name refuses broker startup.
No mode is held against the file, since the kubelet mounts a projected token 0644 unless its volume says otherwise.
The daemon reads the file at boot, for the account its token names, and again at every connect and reconnect, so a reconnect presents the token the kubelet wrote last.
The token is refused beside any setting of the daemon's own seed (`nats_daemon_nkey_seed_file`, `NATS_DAEMON_NKEY_SEED_FILE` or `NATS_DAEMON_NKEY_SEED`, a variable set but empty included) before any seed is read, the pane seed's file included, naming the setting that wins on each side:
`nats_daemon_service_token_file and nats_daemon_nkey_seed_file are both set; the daemon's own NATS connection presents one credential, so set one`.
The pane seed's settings stay allowed beside the token: the daemon still hands the pane seed to every pod, and its own connection presents no seed, neither its own nor the pane's.
Boot is also refused, naming the setting and never the token, when `NATS_DAEMON_SERVICE_TOKEN_FILE` is set but empty (`NATS_DAEMON_SERVICE_TOKEN_FILE is set but empty`; the loader refuses the key empty as `nats_daemon_service_token_file must not be empty`);
when a `nats_urls` entry carries a user name, with or without a password, which nats.go would present in place of user `service` and the token (named by its position alone: `the NATS server URL <n> of <m> carries a user name, …`);
when the file cannot be read (named by its setting and the system's reason, never by its path);
when it is empty (named by its path too);
and when its token names no account (named by its setting and its path).
The auth service refuses a token while it cannot read the key set of the token's issuer, and the server answers that refusal as it answers every other, with `Authorization Violation`, so the daemon cannot tell it from an account the broker does not list, or from a token that lives too long, and waits out each of them.
At boot the `connect Envoy NATS` probe waits out a refusal of the token as it waits out an unreachable NATS (above: one second doubling to one minute, forever), each try logged at warn as `boot probe failed transiently; waiting to run it again` with the refusal in its `detail`, and the daemon is not ready until the auth service admits the token;
a refusal of a seed, or of no credential, still refuses the boot at once.
After the connect, a refused reconnect is tried again at those growing waits and never closes the connection (nats.go's `IgnoreAuthErrorAbort`, which `natscred.Service` sets);
each refusal reaches the log at warn as `NATS reported an asynchronous error` naming the authorization violation, the first of an outage and then at most one a minute until a reconnect ends that outage, and `NATS has not reconnected` covers the outage as it covers any other.
The hub ends each login at most 15 minutes after it began (`natscred.LoginLife`), however long the token lives, and NATS renews no login on a live connection.
A hub that draws the length of each login can end one at seven tenths of that, or of the rest of the token when less is left (`natscred.ShortestCalloutLife`; all of it in the token's last two minutes).
So the daemon starts to check the token file for its next login at a moment that it draws for each login, 2 minutes before that shortest end at the latest (`natscred.ServiceLoginRenewBefore`): 5 minutes 6 seconds to 8 minutes 30 seconds after a login on a token with 15 minutes or more left.
From that start it reads the file again a second after each attempt that finds no token it may take: a read that begins more than 10 minutes before the token it presented expires (`natscred.ServiceRenewBefore`) takes a token that expires no sooner than it, and a later read takes only a later token, one the kubelet has written.
The token it presented is, of the tokens its own connection presented since the login before and still alive at the login, refused tries included, the one that expires first, or the last token its connection read when there is none.
When the file holds a token it may take, the daemon dials a throwaway connection with it to learn whether the auth service admits it, and a refused dial is an attempt that finds no token it may take.
Only once the auth service admits that dial does the daemon reconnect its own connection, which reads the file again; a reconnect that succeeds logs one `NATS connection restored` line and no `NATS connection lost` line, since nats.go reports a reconnect the client forced with no cause.
A reconnect that nats.go makes by itself while the daemon dials counts as the new login, so the daemon does not reconnect again after it.
While its own connection is down, the daemon dials no throwaway connection and waits for the reconnect nats.go makes by itself, so it adds no login to nats.go's tries during an outage.
At boot the daemon logs `legion daemon connects to NATS user=<account> paneUser=false seed=service-token scopedIntake=true|false`, where `<account>` is the account the token names (`system:serviceaccount:<namespace>:<name>`, read without verifying the token, which the auth service verifies for itself), never the token;
`legion config check` reads the token as boot does and adds ` nats-daemon-service-account=<account>` to its OK line, where a daemon seed would add `nats-daemon-nkey-user=`.
No launch carries the token or its variable, and a tmux pane's environment drops `NATS_DAEMON_SERVICE_TOKEN_FILE` with every other credential-shaped name.

The store opens outside the 30-second budget the boot's first steps share, and the steps after the open get a budget of their own.
A transient error under the PostgreSQL `fault.StoreOpen` policy is tried again: for example, a refused connection, a reset, a connection closed before an answer, a timeout, or a host name that does not resolve.
The boot also retries when PostgreSQL returns a SQLSTATE code from class 08 or one of these codes: 53300, 57P01, 57P02 and 57P03.
The boot makes at most ten attempts of at most 10 s each, waiting on `fault.Backoff` between attempts (1 s doubling to 64 s, 5 min 55 s in all at worst).
It logs each wait as `boot probe failed transiently; waiting to run it again` with `probe` `Postgres store`, `attempt` (`<n>/10`), `retryIn` and `detail`.
When it gives up, the refusal and log name the last error, its boundary, class and code.
They name the host and never the password.
Every other error refuses the boot at once, as before: a refused password (28P01), a connection `pg_hba.conf` does not admit (28000), a database that does not exist (3D000), a TLS failure, and a DSN the driver cannot parse.
A stop during the attempts ends the boot at once.

The boot prepares none of the repositories its records name: the refresher prepares them once the API serves, beside the boot, so GitHub's rate limit on a repository never holds the boot there.
The boot's only reads of a repository are the fill of a record that lacks its repository columns and the one-time rename pass's reads of a configured pair's names, each read bounded at 15 s (both below).
A GitHub rate limit on the boot's App logins read, or on its proof of each App's key (the App's `GET /app/installations` under its JWT), is waited out.
The boot waits until the time GitHub names, its `Retry-After`, else the limit's reset, at most one hour each, and one minute where GitHub names no time, doubling for each further such refusal of the same call, and then makes the call again.
It logs each wait at warn as `boot probe waits out GitHub's rate limit; it runs again at the time GitHub names` with `probe` (the call: `GitHub App logins read` or `GitHub App key proof`), `until`, `wait`, `waited` (the time the boot has waited for rate limits so far), `limit` and `detail`, and such a wait counts against no attempt.
All of one boot's rate-limit waits end 70 minutes after the first of them; then a logins read or a key proof that GitHub still refuses ends the boot, naming the call, GitHub's last answer and the time waited, and, for the key proof, the App.
A key proof GitHub refuses for anything but its rate limit or its own trouble, such as a 401 or a 403 that names no rate limit, still stops the boot at once, naming the App.
The fill of a record that lacks its repository columns does not wait out GitHub's rate limit: a read the limit refuses leaves the record for the refresher, as any failed read does.
A stop during a wait ends the boot at once.

A malformed seed refuses the boot immediately at startup, before any network connection is attempted.
A NATS authorization violation at connect time with a seed, or with no credential, is the same: the server said no synchronously, and the boot refuses it at once (a refusal of the daemon's service token is waited out, above).
An EOF during the NATS handshake also refuses at once
— the connection simply closed, and nats.go returns that synchronously too
— though no crash in the audited journal took this shape, so refusing rather than waiting here is a judgment call.

A NATS permission violation on a JetStream call (a refused consumer or stream grant) is reported asynchronously:
the server tells the connection of it well before the blocked call's own attempt bound runs out, but the blocked call itself does not return early on that report
— it waits out its own bound exactly as a call that will never get an answer does.
Only once that bound runs out, at 30 seconds, does the boot learn of the violation at all, by folding the connection's own last-reported error into the one the blocked call returns, so it recognizes the refusal by name and refuses outright.
A clustered JetStream that is itself unavailable
— every server reachable, none of them answering the API request
— surfaces the exact same way at the exact same 30-second bound: a bare request timeout, nothing in its own text to say why, nothing to fold in.
The boot cannot tell that shape from a permission violation whose report never arrived
— the two take the same 30 seconds either way, so timing offers no way to distinguish them — and refuses both rather than waiting on either.

A Postgres failure while reconciling admission is not covered by either wait:
an error Postgres itself returns exits as soon as it comes back, and a transaction Postgres never answers reaches the reconcile's five-minute bound (`admissionReconcileBound`) before the boot gives up.

Several shapes an operator should know wait forever rather than exit, none of them obviously "network trouble" on their face:
a Dispatch 401 or 403 (a bad or revoked bearer token);
a NATS or Dispatch host that does not resolve (a typo in `nats_urls` or `dispatch_url`'s hostname);
a non-Dispatch 4xx, such as an HTML 404 from a `dispatch_url` whose path is wrong but whose host answers;
and a TLS handshake that stalls, or a `nats_urls` entry on a port that never speaks first, such as an HTTP or TLS port (no answer within the attempt), while every TLS refusal named above stops the boot at once.
Each of these waits silently: no line is logged beyond the generic `boot probe failed
transiently` warn above, though its own `detail` carries the error's own text (`UNAUTHORIZED:
...`, `no such host`), not a separate line calling out the credential or configuration problem by name.

A Dispatch 401 or 403 is the one with an operational consequence worth naming plainly:
the daemon does not exit on one, so nothing re-reads `dispatch_token_file` until an operator restarts it by hand to pick up a corrected or renewed token.

With several `nats_urls`, or a clustered NATS whose advertised addresses this daemon cannot reach, an authorization violation on one server can surface as a dial failure, or the generic "nats:
no servers available for connection" answer, from a different server nats.go tries next, so the boot waits and the logged `detail` may never name the authorization error at all (LEGION-580).

While the readiness gate waits, callers outside the daemon see it as still booting, not as down:
the API port is already bound by this point (the same as during the image probe, both before this gate), so it accepts a connection but serves nothing until the gate passes, and `legion status` reports the daemon's PID alive but not yet answering.
The key proof under the App's JWT mints no token for an owner;
every other step of the boot that reads GitHub or writes a cache's credential mints the token that step needs.
One such step fills a record that lacks its repository columns, one read per such record, each bounded at 15 s, and a read that fails leaves the record for the refresher.
The one-time rename pass, before the consumers open, reads GitHub for a `repository_renames` pair only while a stored row still names the pair's `from`: then it reads both role Apps' installations on each of the pair's names that the daemon holds no answer for (at boot, both) and, where the daemon holds no spelling of the `to`, GitHub's spelling of it, each read bounded at 15 s;
once no row names a pair's `from`, the pass reads nothing of GitHub for that pair.
Under `keep_volume`, and for an issue admitted under `codex_issues`, an issue whose Sandbox keeps its volume keeps its old name until the end of its last pod, or until a later boot finds no kept volume ([A kept volume on a microVM pod](a-kept-volume-on-a-microvm-pod.md#a-kept-volume-on-a-microvm-pod)).
Until then, the pass's `left` count can stay above 0.
The refresher's reads of each repository's installations, name and default branch run beside the boot, once the API serves, and hold neither the boot nor the port.
A pane's `legion` tool calls (`read_record` and `handoff_complete`, the latter minting its grant in-process first) and `controller start` all wait on that same API, so none of them succeeds until the daemon actually serves;
a pane's plain `gh` and `git` do not, since they read the role's credential from its gh files and call the daemon for nothing.

Rollout order for the server's `legion-daemon` user:
the server admits `legion-daemon` (its public key applied) with the daemon's grants first;
then its seed is stored, every daemon gets it and restarts, and its `legion daemon connects to NATS` line must read `paneUser=false` (#1494).
Only then is the `legion-pane` seed written.
A clean boot line proves the user, not every grant:
the check before the pane seed is written also has each daemon consume a Dispatch and a GitHub event with no error line, and searches each daemon's log for `NATS refused the daemon`, since a daemon can boot healthy and consume both events with a grant missing, and that error line is then its only sign.
A line naming `$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.legion-go-<project>-dispatch-server` is the earlier release's delete above: that user's grant lacks it, so add the delete for the project, with the denies, as above.
`legion-pane` is never granted the daemon's subjects above.
Reversed, a daemon holding only the `legion-pane` seed connects as `legion-pane`, and each refused subject logs the error line above (a refused consumer or subscription never delivers).

## Caller records

```yaml
caller_records:                 # optional: the project's caller record, which the model gateway reads for a call's class (below)
  issuer: https://container.googleapis.com/v1/projects/<project>/locations/<region>/clusters/<cluster>   # required: the exact iss of the pods' projected ServiceAccount tokens
  kubeconfig: <optional: the kubeconfig that reaches the record's cluster, relative to legion.yaml's directory; the daemon's in-cluster credentials otherwise>
  context: <optional, with kubeconfig: its context; required when the kubeconfig sets no current context>
```

`caller_records` is a top-level block: it names no runtime.
With it, the daemon writes the caller record of its project.
The model gateway reads the class of a model call from this record.

The record is one ConfigMap for each project:

- Name: `<project>-callers`.
  `<project>` is the project key in lower case, as the `legion.dev/project` label of the project's Sandboxes holds it (for example, `legion-callers`).

- Namespace: `model-gateway-callers`.

- Labels: `model-gateway.theorem.dev/caller-record: v1` and `legion.dev/project: <project>`.

- Data: exactly two keys, `callers` and `writtenAt`.

The name and the namespace are fixed, because the gateway reads that object alone.
The block has no key to change them.
The deployment makes the object (agent-infra cluster-grants), with `callers: []` and no `writtenAt`.
The daemon does not make the object, and it does not delete it.

`callers` is a JSON array, sorted by issuer and then by UID.
It has one entry for each caller that the daemon runs: each issue pod, each warm pod that an issue adopted, and the controller's pod.
Each entry has these fields:

- `issuer`: the `iss` of the caller's token, which is the value of `caller_records.issuer`;

- `uid`: the `metadata.uid` of the pod;

- `class`: `high` for the controller and for an issue that is P0 (its own priority or a parent's), and `normal` for all other issues;

- `issue`: the issue key.
  The entry of the controller has no `issue`.

`writtenAt` is the time of the last write of the daemon, in RFC 3339 format and in UTC.

The daemon takes the issue of a pod from the issue that the pod was started for, never from a later label of its Sandbox.
A warm pod gets an entry only after the adoption of an issue binds that issue to the Sandbox of the pod.
A probe pod, a repository cache pod and a warm pod that no issue adopted get no entry.
A pod that ended or was replaced has no entry in the next write.
The Sandbox template's gateway-class mark is still written beside the record ([The gateway-class mark](anatomy-of-a-sandbox-pod.md#the-gateway-class-mark)).

The daemon writes the full record at each pass, also when no entry changed.
A pass starts at boot, when a pod starts, is replaced or ends, when the class of an issue changes, and once each minute.
The pass reads the object, lists the callers, reads their classes, and updates the object at the `resourceVersion` that it read.
If the update gets a conflict, the pass starts again from a new read and a new list of the callers.
It does not send the same object again.
After a failed pass, the next pass starts after 5 seconds.
Each failed pass in a sequence doubles this time, up to one minute.
A pass that has not ended one minute after it started fails, and counts as a failed pass.
Thus a request that hangs cannot hold back the writes for as long as the 3 minutes for which the gateway counts the record ([Removing the block, and rolling back](#removing-the-block-and-rolling-back)).
The pass reads the callers from the runtime's watch cache.
After a watch breaks, the cache keeps its last state until a new list returns.
While that list runs, a pass writes that state: a caller that ended stays in the record, and a new caller has no entry until then.
If the list or the watch call fails, the pass fails and writes nothing.
A pass writes `high` for the controller, with no read of the store, and for each other caller the class that the pass read from the store.
The UID of a pod that ended is not used again.
When the class of an issue drops, for example when the issue is no longer P0, a write based on a read after the drop replaces the previous class.
A pass that read the classes before the drop can still write the previous class again.
A failed pass can leave the previous class in the record, and it can also have changed the record: an update whose answer was lost can have reached the API server.
The gateway stops counting the record at the latest 3 minutes after its `writtenAt` ([Removing the block, and rolling back](#removing-the-block-and-rolling-back)).

The grant that the daemon needs is get and update on `configmaps`, with `resourceNames: [<project>-callers]`, in the namespace `model-gateway-callers`, in the cluster where the gateway reads the record ([RBAC the Go daemon needs](rbac-the-go-daemon-needs.md#rbac-the-go-daemon-needs)).
The grant has no create, no delete, no list and no watch.
The daemon makes these requests as its own in-cluster ServiceAccount, unless `caller_records.kubeconfig` and `caller_records.context` name another identity.
The daemon refuses an `exec` user of that kubeconfig, because client-go does not end its credential command when a request ends, so a pass could last longer than one minute.
The daemon also refuses an `auth-provider` user, because client-go does not make an `auth-provider` plugin end its work when a request ends, so a pass could last longer than one minute.
The daemon reads the user from the kubeconfig file, so it refuses these users for an `http` server too, where client-go leaves `exec` and `auth-provider` out of the client configuration.
Without the object or the grant, the daemon still boots and runs its pods.
It writes nothing, logs one warning, and tries again each minute.
When a pass writes the record again, the daemon logs one line.
Where `legion.yaml` sets no `caller_records` block, the daemon needs no grant, and it does not read or write the record.

The loader refuses the file, and names the key, on any of these (`readCallerRecords`, `packages/daemon/internal/config/caller_records.go`):

- a block with no `issuer`;

- an `issuer` that is not an `https` URL with a host, or that has leading or trailing whitespace;

- an `issuer` with a user, a query or a fragment;

- a `context` without a `kubeconfig`;

- a key that the block does not know, `namespace` included;

- the block under `runtime.kubernetes` (`runtime.kubernetes.caller_records`);

- a block that is not a mapping, or one that names a member two times.

The daemon refuses to boot with the block when its runtime tells it no callers (`runtime: tmux`).
At boot, the daemon makes the client of the block from `kubeconfig` and `context`, or from its in-cluster credentials.
It refuses to boot when it cannot, for example when the `kubeconfig` file is missing.
`legion config check` and `legion probe-boot` make the same client, and refuse the same files.
Thus, these refusals show before you stop the daemon that runs now.

### Removing the block, and rolling back

The gateway counts the entries of a record only for 3 minutes after its `writtenAt`.
Thus, when the daemon stops writing the record, its entries stop counting within 3 minutes.

To remove the block, remove it from `legion.yaml` and restart the daemon.
No other step is necessary.
Without the block, the daemon does not read or write the record, and the gateway stops counting the record within 3 minutes.

A release before this block refuses the key `caller_records`.
Before you roll back to such a release, remove the block from `legion.yaml`.
The record needs no step.
