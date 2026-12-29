# Image size and pull time

A node that has never run the image pulls it whole before the pod's init containers start, so the image's compressed size is a cold launch's first cost.
Before the capability tools in [Worker image](worker-image.md#worker-image), `ghcr.io/cybermonklabs/legion-worker:1.18.1` was 12 layers and 369 MiB compressed (386,510,448 bytes).
With them it is 22 layers and 1007 MiB compressed (1,056,280,622 bytes, the `sha-ff33c8c9fb1b` build of the pull request that added them):
the Debian layer grows from about 30 MiB to 307 MiB, almost all of it Chromium and the library closure it depends on;
the Go toolchain is 64 MiB and `gopls` 20 MiB; Node's tree with the two npm language servers is 66 MiB.
The warm Go module cache is a layer of its own, 380 MiB over 419 module zips with their `.mod`, `.info` and hash files
— the download cache alone, not the whole 2.2 GiB module cache, whose other half is the extracted trees
— measured on disk from `go mod download` over the requirements of the daemon and Envoy alone in a worker pod on 2026-10-29 rather than from a built image:
the zips are compressed already, so the layer should land near that figure, and the image's first build is what measures it.
The five client tools ([The tools a role's own work needs](the-tools-a-roles-own-work-needs.md#the-tools-a-roles-own-work-needs)) cost 7.9 MiB
— not a slice of that 22-layer figure, but a difference measured like for like between a later pair of builds, this branch's head and the base it forks from:
the head `ghcr.io/cybermonklabs/legion-worker:sha-afa29128061f` (revision `afa29128061fc10dd6c6aa3755ba051b98b84e02`) is 24 layers and 1026.9 MiB (1,076,764,060 bytes) where the base it forks from, `:sha-92dbeea3d391` (revision `92dbeea3d3911b5fb08e279fb201634a84ffe72e`), is 24 layers and 1019.0 MiB (1,068,477,764 bytes)
— 8,286,296 bytes, of which the runtime stage's Debian layer is 8,285,191 bytes (327,156,512 → 335,441,703);
the other 23 layers carry the remaining 1,105 bytes between them, no single one of them differing by more than 3,164 bytes in either direction.
Each size is read from that image's own manifest in the registry and each revision from its config blob;
a layer rebuilt from the same content still compresses to a slightly different size, so read the figure as 7.9 MiB rather than as its last digits.
dispatch://INFRA-3257 makes the image larger again, each size read from the image's manifest in the registry on 2026-11-18:
`ghcr.io/cybermonklabs/legion-worker@sha256:25d2edfc2a8c1bb7c3cb83689456f8e2892d91a7fcd544f9cf6719528395c5fe`, the `sha-c665b75abc16` build of that issue's pull request, is 39 layers and 2,332,350,242 bytes compressed, where legion-v20.25.1's `sha256:fd41039d01eda098e66f0475b359ac298732c1f256e2e029f1be469a382cacbd` is 35 layers and 1,865,031,383 bytes
— 467,318,859 bytes more, +25%.
Among what the pull request adds are the Google Cloud SDK, azure-cli and WebKit's host libraries (the image's contents in [Worker image](worker-image.md#worker-image)); no figure for any one of them is recorded here.
On EKS, how long a node takes to pull that is not recorded here: the stage 4a launch below is where it is measured.
The pull must fit the launch's wait for the role's launcher before any init container runs:
`worker_boot_timeout_seconds` (`packages/daemon/internal/config/config.go`;
120 s by default), which the wait extends only once an init container is running (`awaitRoleLauncher`, `packages/daemon/internal/runtime/sandbox/relaunch.go`;
[Liveness rules](liveness-rules.md#liveness-rules)); a launch whose launcher has not connected by then fails and is counted.
On GKE Autopilot (measured 2026-10-16), the controller's pod and each `Guaranteed` issue pod usually waits for a node of its own ([Anatomy of a Sandbox pod](anatomy-of-a-sandbox-pod.md#anatomy-of-a-sandbox-pod)) and pulls the image cold there:
2m23s and 3m33s from creation to the first init container in the two launches measured (1m19s and 2m25s of that waiting for the node, 56s and 58s pulling), and one cold pull of a new digest on an existing node took 2m14s by itself
— so a GKE deployment needs a larger `worker_boot_timeout_seconds` (for example 300) to keep that provisioning-plus-pull time from being counted as a launch failure.
The image probe's own wait is derived from the same key:
each attempt's budget is `slow_command_timeout_seconds` (300 s by default), or, when `worker_boot_timeout_seconds` plus a 60 s margin is larger, that instead (`ProbeBudget`, `packages/daemon/internal/daemon/kubernetes.go`)
— so the capacity stop in [The image is probed before it publishes](the-image-is-probed-before-it-publishes.md#the-image-is-probed-before-it-publishes) always has room, within one attempt, to see a probe pod's Unschedulable age pass the boot timeout.
From Sandbox creation through the probe container starting, the daemon allows a separate 300 s startup phase: the documented 213 s cold start fits that bound.
Once it observes the probe container running, it starts the command phase for the attempt budget and gives `probe-image` a relative command budget 60 s shorter, leaving the command's deadline to report before the daemon collects its exit and log.
Pod scheduling and image pull consume the startup phase, so the worst-case boot wait is the 300 s startup bound plus the attempt budget.
The image probe pod reserves 500m CPU, a value set while `legion probe-image` also ran a TLS check of the image's clients, the longest part of its run, which it no longer makes.
Every timing measured for that value came from a probe that ran that check: the slowest of eleven runs at 500m took 147 s, 93 s inside the 240 s command budget of the defaults, and the slowest of sixteen at 1 CPU 104 s (2026-11-20, each in a CPU-quota scope on a development host).
No run without that check has been measured.
No boot run without the `pi.agents` probe, the session-storage probe and the Claude lane has been measured yet: the daemon's probe Sandbox no longer makes these three ([The image is probed before it publishes](the-image-is-probed-before-it-publishes.md#the-image-is-probed-before-it-publishes)).
So the value is kept (`probeReservation`, `packages/daemon/internal/daemon/kubernetes.go`).
A check stopped by the probe's aggregate deadline (`--probe-budget`) has no verdict.
This includes the launch probes (`daemon.ProbeImage`, recorded as `launch probes: …`), a later capability row (`unanswered`), and a role's overlay read.
It also includes reads of `omp --version` or `omp --help` that fail after the deadline.
The latter reads are recorded as `omp-version: …`, `omp-session-id: …` and `omp-resume-in-cwd: …`.
A failure seen before the deadline still fails, and a failure decides over a check with no verdict.
Where nothing failed and something has no verdict, `legion probe-image` prints `legion probe-image: worker probe has no verdict: <check>: <detail>; …` and exits 75, `EX_TEMPFAIL` (`bootprobe.NoVerdictExit`); every failure still exits 1.
The boot log names a derived bound when it applies, and so does `legion config check`.
Oh My Pi's boot after it fits the registration deadline, `worker_boot_timeout_seconds × worker_boot_registration_deadline_intervals` (360 s by default).
The stage 4a harness's `image-probe` and `root-ready` checks ([`live_install_test.go`](../../packages/daemon/internal/runtime/sandbox/live_install_test.go) and [`live_lifecycle_test.go`](../../packages/daemon/internal/runtime/sandbox/live_lifecycle_test.go), respectively) are where a launch of the published image on the production cluster is measured.
