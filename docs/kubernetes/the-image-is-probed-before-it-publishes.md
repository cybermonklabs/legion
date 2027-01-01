# The image is probed before it publishes

The daemon refuses to serve unless two probes pass (`pluginGate.verify`, `packages/daemon/internal/daemon/bootgate.go`).
The contract probe holds `pi-legion` to the daemon's contract.
The plugin load probe requires that its OMP loads `pi-legion` with `pi-envoy` beside it, the two at one plugin interface version and without the pre-split package.
The image build's next-to-last `RUN` step, before the last one scans the image for browser payloads, runs `legion version`, requiring the commit the workflow built, and the `dispatch` shim of each of the two plugins that carry one (`/opt/legion/pi-envoy/bin/dispatch --help` and `/opt/legion/pi-dispatch/bin/dispatch --help`, each of which needs its plugin's bundled `dist/dispatch.js` and the image's Bun; the second must print `Usage: dispatch ` at the start of its first line), then `legion probe-image`:
the same two probes, run by the daemon's own code, plus three that only the image build makes, which the daemon's probe Sandbox below does not make
— the `pi.agents` probe, which requires that the image's OMP exposes `pi.agents`, the session-storage probe, which prints `session-storage=probed` on the OK line ([The image guard](the-image-guard.md#the-image-guard)), and the Claude lane, on `--claude-root /opt/legion/claude-envoy` and `--claude-code-pin /opt/legion/claude-code` (the image's own paths, which the flags default to):
that root's built channel server (`dist/envoy-channel.js`) and each role's generated plugins (`legion/roles/<role>/<plugin>/.claude-plugin/plugin.json` for `legion`, `superpowers` and `compound-engineering`), each a regular file, and the daemon API contract the root's own manifest declares, which the image's build of it wrote;
and Claude Code's pin, which must name one exact version and lock that release and the per-platform package whose binary a pod's install runs on the machine the probe runs on (`linux-x64` on amd64, `linux-arm64` on arm64), at that version with the `sha512` integrity `npm ci` holds each tarball to.
The lane reads the pin and fetches nothing:
installing from it would make the publish depend on the npm registry and could not promise a pod's later fetch anyway, so the image proves it is self-consistent and the fetch is proved where it happens, by each Claude launch's start script (`verifyClaude`, `packages/daemon/internal/daemon/bootgate.go`).
Each of the lane's refusals names a build of the image from this daemon's commit.
The two probes the daemon shares hold the Legion plugin to the daemon's own contract number ([Contract discipline](contract-discipline.md#contract-discipline)) and the Envoy plugin's interface to the one the Legion plugin speaks.
They resolve every task agent and skill Legion's prompts name (`task(agent="…")`, `skill://…`) through the same launch, so an image with a broken Oh My Pi or plugin fails instead of publishing.

The Legion plugin ships the task agents from `packages/pi-legion/agents/` in its `agents/` directory.
It stages the Legion skills named in `packages/pi-shared/src/role-skills.json` at `dist/skills`.
It bundles the community skill packages `superpowers` and `compound-engineering`, each at the release its manifest pins.
Each role gets the skills of its row of the role skill table, so only the architect sees `brainstorming`.
The launch probes resolve every skill some row names.

The Envoy plugin ships these skills in its `dist/skills`:

- `agent-secrets`

- `asd-ste100`

- `asking-well`

- `dispatch-decision-support`

- `dispatch-first`

- `dispatch-writing-specs`

- `envoy`

- `plain-words`

- `spec-statement-review`

- the reviewer's pair, `thermonuclear-code-quality` and `thermonuclear-deep-review`, which both
  harnesses install

- `using-dispatch`

The build has none of the operator's model configuration, so it leaves those agents' models unresolved (`--skip-agent-models`).
It then checks every image-site row of the capability table (`packages/daemon/internal/capabilities`) against the image, as a worker's Oh My Pi would find each
— `omp setup python --check`, the `chromium` on `PATH` (or the browser a `PUPPETEER_EXECUTABLE_PATH` in the pod's env names) run with `--version`, the three language servers on `PATH`, the CodeGraph CLI with its plugin enabled in the profile's lock, the tools listed below on `PATH` with `go version` running, and the `claude-code` row's claude-envoy root and Claude Code pin (the root's channel server and the manifest of each role's three generated plugins, `legion`, `superpowers` and `compound-engineering`, and the pin, as the build's Claude lane reads them, but not the root's contract), with the `npm` that installs from the pin and the `node` that checks the installed version on `PATH`.
The tools on `PATH` are these:

- `go`

- `gcc`

- `curl`

- `wget`

- `python3`

- `node`

- `bun`

- `uv`

- `kubectl`

- `jq`

- `ssh-keygen`

- `flock`

- `psql`

- `redis-cli`

- `sqlite3`

- `nc`

- `dig`

It then prints the table, one `probe-image: capability <name>: <status> (<detail>)` line per row, before the OK line:
`probe-image: OK (/opt/omp/bin/omp) session-storage=probed extensions=discovered agent-models=skipped capabilities=checked model-fallback=on omp-version=omp/<version> omp-session-id=<state> omp-resume-in-cwd=<state> daemon-api-version=<N>` (`model-fallback=on` is Oh My Pi's own default for `retry.modelFallback`:
the build runs under no operator overlay, where a probe pod reads the operator's value;
the mark reads `unread` when the probe could not read `retry.modelFallback` under the pod's Oh My Pi settings
— the probe pod's log says why — and the daemon's report shows the row open).
`omp-version` is the first non-blank line that the image's `omp --version` prints, without its ANSI control sequences (such as colours), with each run of whitespace in it written as `_`.
`omp-session-id` and `omp-resume-in-cwd` are the two states read from one `omp --help`.
Each is `taken`, `absent`, or `unread` when that help read failed before the probe's deadline.
The probe pod's log says why a read failed.
`omp-version` reads `unread` the same way.
A help read cut by the deadline has no verdict, so the probe prints no OK line and exits 75.
An image row the image carries prints `present` with its evidence (`codegraph`'s:
the CLI on PATH and the plugin enabled in the profile's lock, which a pod's launch loads with extension discovery on).
A live row prints `reported` (``a claimed session reports it while it runs, so the probe cannot check it; `legion state` renders it: <summary>``:
the probe proves nothing of it; [The deployment's capability report](the-deployments-capability-report.md#the-deployments-capability-report) says what each session measures), a deployment row `reported` too, naming what the daemon measures that row from (`the daemon reports it from <source>: <summary>`, where `<source>` is the row's own, such as `the deployment's configuration` for `resource-limits` and `each repository cache's last health read` for `repository-cache-room`), a withheld row `withheld` with its decision, and an image row the image lacks `missing` with why.
A build whose image lacks a capability fails, the probe naming every missing one.
The daemon's Agent Sandbox runtime runs the same command in a probe Sandbox, `legion-probe-<project>-<digest12>`, with its own contract and the operator's pod configuration, at boot or in a [deployment preflight](probing-a-configuration-before-the-daemon-boots-on-it.md#reuse-the-probe-verdict-during-a-rollout).
It requires `agent-models=resolved`:
each agent's model resolves, with a working key, as the task tool resolves a subagent's (`packages/daemon/internal/runtime/sandbox/probe.go`).
The probe Sandbox's container carries `LEGION_IMAGE_PROBE_RUN=boot`, last in its env, which tells the image's `legion probe-image` that it is the daemon's boot run (`bootprobe.ImageProbeRunVariable`).
Of the launch probes, the boot run makes only the contract probe and the plugin load probe, with the task agents and skills Legion's prompts name and the agents' models.
It does not make the `pi.agents` probe, the session-storage probe or the Claude lane: their results depend only on what the image carries, and the build of the image that the daemon runs made all three.
For a derived image ([Per-deployment toolchains layer on top](per-deployment-toolchains-layer-on-top.md#per-deployment-toolchains-layer-on-top)), that build is the derived image's own build, not the published image's.
Every check after the launch probes runs as in the image build: the capability table with its `claude-code` row, the read of `retry.modelFallback`, the reads of `omp --version` and `omp --help`, and the roles' overlays.
An ordinary boot probe's OK line says `session-storage=skipped`:
`probe-image: OK (/opt/omp/bin/omp) session-storage=skipped extensions=discovered agent-models=resolved capabilities=checked model-fallback=<state> omp-version=<version> omp-session-id=<state> omp-resume-in-cwd=<state> daemon-api-version=<N>`.
After the probe container succeeds, the daemon requires exactly one `probe-image: OK` record in the log stream Kubernetes returns for that container.
The record contains the ordered check results and ends with the numeric daemon contract.
The worker escapes control characters in the Oh My Pi path so the path stays on that one line.
The daemon removes ANSI control sequences from the record before it checks it, so a record with a coloured `omp-version` passes.
It refuses a record that holds any other control character.
If the worker reports a NATS user, its single `probe-image: nats-nkey-user` line must precede the result and match the daemon's user when configured.
The daemon retries if it cannot finish reading the returned stream within 1 MiB.
It keeps a separate, redacted tail for diagnostics.
A [virtual workspace image](a-virtual-workspace.md#the-pod) must report `vwsd=runnable` between `omp-resume-in-cwd=<state>` and the final `daemon-api-version=<N>` in that record.
The boot probe runs as user ID 1000.
For virtual workspaces it must be able to execute `/opt/lattice/bin/vwsd`, the same path the root sidecar runs.
If the probe cannot execute the file because of a permissions error, it reports the path, file mode, owner and user ID.
Any other value of `LEGION_IMAGE_PROBE_RUN` makes the command exit 2 before any check runs, with `legion probe-image: LEGION_IMAGE_PROBE_RUN is "<value>": it takes only boot, which the daemon's probe Sandbox sets, or no value`.
The variable is the daemon's alone: `CheckPod` refuses the name in `runtime.kubernetes.pod.env` and as a `provider_keys` variable (`packages/daemon/internal/runtime/sandbox/operatorpod.go`).
A daemon whose build predates the variable sets none, and an image whose `legion` predates it ignores it.
In either case the image makes all three launch probes and prints `session-storage=probed`, and the daemon passes that line too.
Before the launch probes the probe Sandbox's command adds `--role-namespaces /var/run/legion/role-probe`, a disk `emptyDir` (`role-probe`) the probe pod mounts there as an issue pod mounts `role-homes`:
the probe first runs one role generation through `legion launcher role-init` as an issue pod's launcher runs every role, over a layout of its own in that directory and with its own `legion version` as the shim, and exits 1 with `legion probe-image: role namespaces: <why>` when the runtime or node refuses what that generation makes (`launcher.CheckRoleNamespaces`):
user, mount, PID and IPC namespaces of its own;
its gh, private and state directories bound at the fixed paths, and a test database's log file bound read-only at its own fixed path, as every role of a pod that serves the pod's test database gets it;
an overlay whose lower layer is an empty home directory on the probe's own `emptyDir`;
its own `/tmp` and `/var/tmp`, memory filesystems at `/run/lock` and `/dev/shm`, a devpts at `/dev/pts` and an mqueue at `/dev/mqueue`;
the covers and its own `/proc`; and `legion version` started as uid 1000 in a nested user namespace, which must exit 0.
So such a cluster fails the daemon's boot rather than every role's start.
The probe pod always runs under gVisor ("What stays in gVisor" in [Pods in microVMs](pods-in-microvms.md#pods-in-microvms)), so it proves a gVisor role's namespaces alone.
A microVM role runs with no PID namespace and no `/proc` of its own and with its home layer on a memory filesystem ([Anatomy of a Sandbox pod](anatomy-of-a-sandbox-pod.md#anatomy-of-a-sandbox-pod)), which no probe tries: the first microVM pod that runs a role is the first proof of that path.
The probe does not test the overlay over the image's own `/home/legion`, whose lower layer is on the container's root filesystem, the home's volumes bound back on top of it, or the copy of the role's own config home:
those run first when a role starts in an issue pod.
The image build's own run passes no `--role-namespaces`, since a build's container may not make the namespaces.
The runtime requires `capabilities=checked` too:
an image whose `legion` predates the capability check prints no such mark and is refused naming that (`Succeeded without checking the capability list (its legion CLI predates the
check): build the image from this daemon's commit`), a line that carries `capabilities=browser-skipped` (a probe run with `--skip-browser`, which the daemon's probe never passes) is refused naming that mark, and a probe pod that exits 1 on a missing capability is refused with its log tail, which names it (`capability <name> is missing: <detail>` under the table's `missing` row;
the stage 4a harness's `image-probe-capability-negative` check drives that with an operator pod env `PUPPETEER_EXECUTABLE_PATH=/nonexistent/chromium`).
With `runtime.kubernetes.agent_secrets.exchange_audience` set, the runtime requires `omp-session-id=taken`, because it starts each new Oh My Pi role of a pod that carries the exchange identity with `--session-id <id>`.
It refuses `absent`, `unread`, or no `omp-session-id` mark, and names the Oh My Pi version where the line carries one.
The first cybermonklabs/oh-my-pi release that takes that flag is `v18.18.6-sami.20261117-074351`; the version does not tell the releases of the fork's 18.18.6 line apart, because each of them prints `omp/18.18.6`, while a release on 19.9 prints its whole tag.
An older worker `legion` is refused first for its daemon API contract.
Without an exchange audience, the runtime does not judge `omp-session-id`.
The runtime also requires `omp-resume-in-cwd=taken` whenever a role the deployment runs is on Oh My Pi.
Every deployment has one, since the architect runs on Oh My Pi alone.
It refuses `absent`, `unread`, or no `omp-resume-in-cwd` mark, and names the Oh My Pi version where the line carries one.
Every Oh My Pi resume carries `--resume-in-cwd`, and an Oh My Pi without the flag stops at it, so no resumed role would start.
The first cybermonklabs/oh-my-pi release that takes the flag is `v18.18.6-sami.20261203-024609`, and the Oh My Pi that this release's `.omp-pin` names takes it.
An older daemon can read a record with the extra virtual workspace mark because the existing fields keep their order and the numeric contract stays last.
The pass log names the accepted contract, check results and Oh My Pi version and flag states.
A probe pod whose container exits 75 (`bootprobe.NoVerdictExit`) is a transient attempt, not a refusal: the daemon logs `boot probe failed transiently; waiting to run it again` with the detail `pod <name> exited 75 with no verdict: …`, and runs a new probe pod after the retry's wait, 10 s doubling, within the six attempts.
After the sixth such attempt the boot exits with `the worker image probe never completed within its retry budget (6 attempts): pod <name> exited 75 with no verdict: …`, which names each step with no verdict.
With a complete log, a failed probe container with any other exit code, including 1, is the image's refusal.
A daemon built before exit 75 handling treats it as an image refusal.
An older worker that reports a timeout with exit 1 is also refused.
An image the kubelet cannot use refuses the boot at once, from the probe pod's status: a container waiting `InvalidImageName` or `ErrImageNeverPull`.
A pull the registry refused because it does not have the image refuses it once the kubelet has met that answer on two pulls:
a container waiting `ErrImagePull` or `ImagePullBackOff` whose whole message, after the back-off's `Back-off pulling image "<ref>":
ErrImagePull: ` when it carries one, is containerd's answer that the registry had no manifest for the reference, naming that one reference throughout (`rpc error: code = NotFound desc = failed to
pull and unpack image "<ref>": failed to resolve reference "<ref>": <ref>: not found` on a local pull, or `… failed to resolve image: <ref>: not found` through containerd's transfer service, the default pull from containerd 2.1), with the pod's `Failed` events (`Failed to pull image "<ref>":
<that answer>`) counting two pulls or more.
One answer is no proof: containerd 2 resolves a digest as a manifest and then as a blob, and reports the blob request's 404
— which a registry such as GHCR answers for a manifest it holds — over a manifest request the network cut.
The kubelet pulls again about ten seconds after the first failure, and the daemon reads the events at most every 15 s, so the refusal comes within about half a minute of the first pull (on kubelet 1.32 and later, whose `ImagePullBackOff` message carries the failed pull's error;
an older kubelet's carries none, so the refusal waits for a read that finds the container waiting `ErrImagePull`, later but within the attempt): `worker image sha256:<digest>
failed its probe: the registry does not have image <image>: …`, quoting the kubelet.
Every other failed pull — credentials the registry refused (`pull access denied`, `401`, `403`;
Docker Hub answers a repository it does not have this way), a registry the node cannot reach (`i/o timeout`, `connection refused`, `connection reset by
peer`), a rate limit (`429`, `toomanyrequests`), a server error, containerd's other not-found answers (`no resolve hosts`, a manifest past its size limit, a manifest or layer the registry named and then did not serve), and a manifest-404 met on one pull
— may pass on a later attempt, and stays under the six-attempt budget.
One exception follows from containerd 2 reporting a 404 over a failed request:
on a node whose containerd tries a mirror before the registry (`hosts.toml`), a mirror without the image is refused as a missing image while the registry behind it stays unreachable or keeps refusing the node's credentials.
A volume of the operator's pod block (`runtime.kubernetes.pod.volumes`) that a `volume_mounts` entry mounts, naming a ConfigMap or Secret that does not exist in the daemon's namespace, or asking a key it lacks, leaves the probe pod `Pending` with the kubelet's `FailedMount` (`configmap "<name>" not found` or `configmaps "<name>" not
found`, `secret "<name>" not found` or `secrets "<name>" not found`, `configmap references
non-existent config key: <key>`, `references non-existent secret key: <key>`;
the kubelet attempts no volume that no container mounts, so an unmounted one produces no event and no refusal);
the daemon reads the pod's events once the pod is scheduled, at most every 15 s (`mountRecheck`), and refuses on the first such event, with no retry, naming the probe pod, the volume, the object the pod block gives it from and the kubelet's message — `the probe pod <name>
cannot mount volume "<volume>", which runtime.kubernetes.pod.volumes gives it from ConfigMap "<name>":
<kubelet message>` (or `Secret "<name>"`, `PersistentVolumeClaim "<name>"`, `NFS export
<server>:<path>`; a `projected` volume lists each ConfigMap and Secret source joined with `and`;
a volume the block does not name reads `the probe pod <name> cannot mount volume
"<volume>", which runtime.kubernetes.pod.volumes does not name: <kubelet message>`;
a share's own refusals, a claim the scheduler cannot find, a mount the node ran and that failed, and gVisor's failed start over a share it cannot read, are under [Network shares](network-shares.md#network-shares))
— within one event read (15 s plus the wait loop's 500 ms tick) of the kubelet's first `FailedMount`, minutes into the boot rather than after the six attempts of the retry budget (about 71 minutes at the production budget), so a daemon under its Deployment's startup probe refuses, exits and is restarted with its usual back-off, each restart's probe refusing the same way in the log, until the object exists.
A container waiting `CreateContainerConfigError` whose message names such an object (one its environment reads:
`couldn't find key <key> in ConfigMap <ns>/<name>` or `… in Secret <ns>/<name>`, or the not-found forms above) is refused the same way from the pod's status: `the probe pod <name>
cannot configure its container probe (waiting: CreateContainerConfigError), a ConfigMap or Secret it
reads being missing: <kubelet message>`.
The `FailedMount` forms the kubelet retries itself and heals (`failed to sync configmap cache: timed out waiting for the condition` and the secret form, `object
"<ns>"/"<name>" not registered`, `Unable to attach or mount volumes … timed out waiting for the
condition`) stay under the six-attempt budget, and the providers Secret, which every pod mounts, keeps its own earlier rule and wording (`cannot mount the providers Secret …`);
the stage 4a harness's `image-probe-missing-volume-negative` check drives the refusal with a volume `operator-missing` from a ConfigMap `<operator ConfigMap>-missing` that does not exist, mounted at `/etc/legion-operator-missing`.
The runtime keeps the line's `model-fallback` mark for the deployment's capability report ([The deployment's capability report](the-deployments-capability-report.md#the-deployments-capability-report)).
To run it yourself: `docker run --rm ghcr.io/cybermonklabs/legion-worker@sha256:… probe-image --plugin-root /opt/legion/pi-legion --envoy-plugin-root /opt/legion/pi-envoy --skip-agent-models` (both roots are required:
the Legion and Envoy plugin roots a Sandbox pod loads the plugins from, so the probe loads them the same way;
`--claude-root` and `--claude-code-pin` default to the image's own `/opt/legion/claude-envoy` and `/opt/legion/claude-code`;
without `--skip-agent-models` it also resolves each agent's model, which needs the operator's model roles).
`--skip-browser` leaves the browser row unchecked, for the build of an image meant for a deployment that turns Oh My Pi's browser off (`browser.enabled: false`) and so carries no Chromium:
that row reads `unchecked`, and the OK line carries `capabilities=browser-skipped` in place of `capabilities=checked`.
The daemon's probe never passes the flag and refuses that line, so such an image runs only where no probe runs, under `runtime: tmux`.
Oh My Pi downloads Chrome for Testing on first use when it finds no browser, so the deployment's own overlay must turn the browser off.
A step of its own, before that final one, runs every toolchain command listed above as `legion`, from the image `PATH` — the language servers (`gopls version`, `typescript-language-server --version`, `tsc --version`, and `pyright --version` for `pyright-langserver`, which takes no `--version`), `go
version` with `go env GOROOT` required to be `/opt/go`, `gcc --version` (Go's cgo, and so its race detector, needs it), `go env CGO_ENABLED` with `CGO_ENABLED` removed from the environment required to be `0` (so the build fails if `/opt/go/go.env`'s `CGO_ENABLED=0` line, the default a scrubbed environment depends on, is ever lost), `go env GOPROXY` read the same way and required to be the `file:///home/legion/go/pkg/mod/cache/download|https://proxy.golang.org|direct` that same `go.env` carries, with the cache it names held to the runtime user, to a writable download directory and to carrying no `@v/list` and no `@latest` file, `gofmt`, `kubectl version --client`, `yq --version`, `gcloud --version`, `bq version`, `gke-gcloud-auth-plugin --version`, `az version`, `agent-browser --version`, `agent-browser skills path core` required to print `/opt/agent-browser/skill-data/core` (so an image whose binary no longer finds the skill files `ce-dogfood` loads fails the build; neither command starts a browser), and trixie's commands included
— the corepack shims fetching their shipped default pnpm and yarn into a scratch directory the step removes.
`gcloud`, `bq` and `az` keep their configuration in that scratch directory too (`CLOUDSDK_CONFIG`, `AZURE_CONFIG_DIR`), so nothing of theirs lands in the runtime user's home.
The step then reads the SDK's two installation properties back through `gcloud config get-value`, from a configuration directory that sets neither, and requires Debian's root bundle for `core/custom_ca_certs_file` and `true` for `component_manager/disable_update_check`.
The toolchain step also runs the `chromium` launcher's `--version`, which reads only `/opt/chromium-launcher/pin`.
No image build step launches or downloads Chrome; the version probe does not test Chrome's dynamic loader or its runtime libraries.
Trixie's commands are these:

- `python3` with `python3 -c "import yaml"` for its PyYAML

- `curl`

- `wget`

- `jq --version`

- `flock --version`

- `psql --version`

- `redis-cli --version`

- `sqlite3 --version`

- `nc -h`

- `dig -v`

- `unzip -v`

- `xz --version`

- `pigz --version`

- `zstd --version`

- `bzip2 --version`, its first line alone

- `socat -V`

- `tmux -V`

- `busybox --help`, its first line alone

`ssh-keygen` takes no `--version`, so the step generates a throwaway ed25519 key in that scratch directory and fingerprints it with `ssh-keygen -l`.
Two of the five clients are odd the same way:
`nc` takes no `--version` either, so the step runs `nc -h`, which prints its usage and exits 0, under the `nc` name the alternatives system installs and never `nc.openbsd`;
and `dig -v` prints its version on stdout, measured in a pod of the image (`dig -v
2>/dev/null` prints `DiG 9.20.30-1~deb13u1-Debian`, `dig -v 2>&1 >/dev/null` prints nothing).
`busybox` takes no `--version`: its `--help` exits 0 and names the version on its first line, so the step prints that line alone.
`bzip2 --version` writes its version and its license to standard error and exits 0, so the step prints the first line alone.
The step checks `yq` with `--version` rather than `-v`, which is mikefarah's verbose flag:
`-v` emits `level=DEBUG` lines and reads stdin rather than printing a version.
It reruns only when the toolchain or an earlier layer changes, so a commit that only rebuilds `legion` needs no package registry.
A WebKit check runs in a build stage of its own, `webkit-check`, as `legion`, on the same base as the image.
It downloads the WebKit build of the Playwright `packages/dispatch` locks, about 90 MB from Playwright's CDN, into a scratch directory it removes, and launches it once, headless, through Playwright's own host validation (`packages/daemon/docker/webkit-launch.mjs`).
If Playwright's WebKit needs a library the image lacks, the probe fails the `Worker Image` workflow's build.
Playwright checks that download against no hash, so nothing it writes may reach the image:
only the launch's one line, `webkit: Playwright <version> launched WebKit <version>`, crosses, as a marker file the runtime stage binds, prints and checks right after the toolchain step and the Claude Code pin.
That bind is what makes BuildKit build the stage at all.
The stage reads Node from the toolchain stage's `/opt/node` and `playwright-core` from the plugin-deps stage by bind mount, and BuildKit reads a bind mount's source by content, so it reruns only when the base or its packages, the Node pin, the locked Playwright or `webkit-launch.mjs` changes, never for a change to the plugins, the skills, the toolchain step or `legion`.
The runtime stage's last step checks the fonts as `legion`: `packages/daemon/docker/fonts/check.sh` asks `fc-match` for `sans-serif`, `system-ui`, `serif` and `monospace`, each by its literal name (`:family=<name>`, since fontconfig parses a bare `system-ui` as the family `system`), and fails the build if a call exits non-zero or names another font than the one `/etc/fonts/local.conf` names for that family ([Worker image](worker-image.md#worker-image)).
It runs as the runtime user, so it reads the fontconfig setup the image ships, a fontconfig file in `/home/legion` included, but not a configuration directory a pod gives a role in place of the image's, and it keeps fontconfig's cache in a scratch mount, so it leaves nothing in the image.
To check a published image's toolchain end to end, a project Python install included:

```sh
docker run --rm --entrypoint sh ghcr.io/cybermonklabs/legion-worker@sha256:… -c '
  uv --version &&
  node --version &&
  npm --version &&
  aws --version &&
  kubectl version --client &&
  gke-gcloud-auth-plugin --version &&
  yq --version &&
  gcloud --version &&
  bq version &&
  az version &&
  mise --version &&
  go version &&
  go env GOPROXY &&
  gcc --version &&
  gopls version &&
  python3 --version &&
  python3 -c "import yaml" &&
  jq --version &&
  flock --version &&
  psql --version &&
  redis-cli --version &&
  sqlite3 --version &&
  nc -h &&
  dig -v &&
  unzip -v &&
  xz --version &&
  bzip2 --version &&
  pigz --version &&
  zstd --version &&
  tmux -V &&
  busybox --help >/dev/null &&
  ssh-keygen -t ed25519 -N "" -f /tmp/k &&
  chromium --version &&
  agent-browser --version &&
  agent-browser skills path core &&
  uv python install 3.13 &&
  uv run --python 3.13 python -c "print(1)"'
```
