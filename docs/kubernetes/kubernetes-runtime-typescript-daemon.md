# Kubernetes runtime (TypeScript daemon)

This section is the retired TypeScript daemon's runtime, which it no longer runs:
it refuses `runtime: kubernetes` at config load (LEGION-286);
its sources were deleted on 2026-10-03 (commit `ed00df8b2`, "Legion runs on the Go daemon alone"), so the section names no live directory of its own and is kept for reference until someone removes it
— except its "Operator configuration" subsection and that subsection's "Network shares", which describe the pods Legion runs today.
With `runtime: kubernetes`, the daemon runs the tree's root architects and phase workers as one Kubernetes pod per process, on one disk volume per issue tree.
The controller always remains an interactive tmux pane on the daemon host: `runtime: kubernetes` selects where roots and workers run, never the controller.
Attach with `tmux -L legion-<project> attach -t legion-<project>`.
LEGION-25 Part B (`legion controller start`, [Operator-launched controller](operator-launched-controller.md#operator-launched-controller)) is unaffected and optional.

The daemon keeps owning retries, generations, the same-agent `--resume`, and the running-worker cap exactly as it does on a single machine;
Kubernetes only supplies the root or worker process, volume, and resource allowance.
Nothing in this mode uses a Job, a StatefulSet, or `activeDeadlineSeconds`.

## Configuration

This section is the retired TypeScript daemon's, which now refuses `runtime: kubernetes` outright, naming the Go daemon (LEGION-286);
what follows is the block it read before
— for the pods Legion runs today see [Anatomy of a Sandbox pod](anatomy-of-a-sandbox-pod.md#anatomy-of-a-sandbox-pod), and for the live settings [Configuration](configuration.md#configuration), the Go daemon's.
The Go coordinator (`packages/daemon`, LEGION-208) reads the same `runtime.kubernetes` key with different rules, and refuses the examples below as written:
`scheduling.node_selector` may not set `legion.dev/pool`, since Legion's pods share the cluster's general nodes and that label would set them apart on nodes of their own;
`resources` takes `issue` and, under `controller: daemon`, `controller`, with no `role_profiles`;
`storage_class` is required, and a `gateway` block is refused as removed (LEGION-270:
a pod's model route is the operator's `pod` in [Operator configuration](operator-configuration.md#operator-configuration)); every pod dials the worker stream at `tcp://<advertise_host, or bind with
none set>:<worker_stream_port>`, so that address must be one pods reach, never `0.0.0.0` or loopback
— `bind` itself may be `0.0.0.0` only once `advertise_host` names the address instead, so a daemon whose own pod restarts onto a new IP can still bind every interface and be reached through its Service;
and no Legion URL a pod is handed (`daemon_url`, `envoy_url`, `dispatch_url`, each `nats_urls` entry) may name a loopback or unspecified host (`packages/daemon/internal/config/kubernetes.go`).
It also reads `runtime.kubernetes.pod` — `env`, `volumes` (each one `secret`, `config_map`, `projected`, `persistent_volume_claim` or `nfs` source), `volume_mounts` (read-only unless `read_only: false`), and `service_account` — which it adds to every pod, the image probe's included, refusing any name or path of Legion's own or the worker image's, and `controller_service_account`, which the daemon-launched controller's pod alone runs as in place of `service_account`;
and the top-level `provider_keys` maps each variable Oh My Pi reads to a key of the providers Secret, of which every pod then mounts those keys alone, for the shim to export.
Legion holds no model route: everything a pod's Oh My Pi needs to reach a model
— a `models.yml`, a settings overlay in `PI_CONFIG_FILES`, a token — is the operator's, through `pod` and `provider_keys`.
`deploy/kubernetes/operator-route/` is an example of one (the Go live harnesses': the Hawk model gateway, keyed by a projected ServiceAccount token).
[Operator configuration](operator-configuration.md#operator-configuration) is what an operator gives it.

`runtime` is either the scalar `tmux` (the default) or a mapping whose single key selects the Kubernetes runtime and carries its settings:

```yaml
runtime:
  kubernetes:
    namespace: legion
    image: ghcr.io/cybermonklabs/legion-worker@sha256:<64 hex>   # digest only
    storage_class: gp3           # optional; the cluster default when omitted
    tree_volume: 20Gi            # default 20Gi; one volume per issue tree
    kubeconfig: ./kind.kubeconfig  # optional; relative paths resolve against legion.yaml's directory.
                                   # Omitted: the in-cluster service account
    session_store: pvc           # never read by this daemon, and refused by the Go daemon (see Session store)
    session_dsn_secret: SESSION_DSN  # likewise: the Go daemon requires this key under session_store: postgres
    session_database:            # likewise: the Go daemon requires it under session_store: cloudsql-iam
      instance: example-project:us-central1:example-instance  # the Cloud SQL connection name, project:region:instance
      name: legion_sessions      # the database in that instance
      user: legion-sessions@example-project.iam  # the IAM login every pod signs in as
      impersonate_service_account: legion-sessions@example-project.iam.gserviceaccount.com  # optional: the service account every pod impersonates to sign in as user
    resources:                   # optional overrides of the profile table below, per quantity
      large:
        limits:
          memory: 24Gi
    role_profiles:               # optional overrides of the role -> profile map below
      planner: medium
    scheduling:
      node_selector: { legion.dev/pool: legion }
      tolerations: [{ key: legion.dev/pool, operator: Equal, value: legion, effect: NoSchedule }]
      priority_class: legion
daemon_url: http://<address pods reach the daemon at>:<the daemon's own port>   # required under kubernetes
bind: 0.0.0.0
envoy_token_file: /var/run/legion/providers/ENVOY_TOKEN       # required under kubernetes
```

The block's three `session_*` keys are historical twice over:
the TypeScript daemon read none of them, and the Go daemon that does read them takes only a store that keeps sessions in a database, refusing `session_store: pvc` and an omitted `session_store` with the same line ([Selecting the store](selecting-the-store.md#selecting-the-store)).
Copied into a live `legion.yaml`, that `pvc` is a boot refusal rather than a default, and the `session_store` clauses of the refusal list below are this section's history, not this release's rule.

A user block with `exec:` (the shape `aws eks update-kubeconfig` writes) is honoured:
the command runs with the daemon's environment plus `exec.env`, its `status.token` is cached until one minute before `status.expirationTimestamp`, and one 401 triggers one refresh-and-retry.
uid `legion` on the devbox receives the instance role through IMDS, so no credential file exists.

Every Legion pod is annotated `karpenter.sh/do-not-disrupt: "true"`, which stops consolidation and drift from evicting it;
a NodePool's `expireAfter` is forceful in Karpenter v1 and must be `Never` for every NodePool whose nodes run Legion's pods, provisioned by your infrastructure-as-code.

The block is file-only: there are no `LEGION_KUBERNETES_*` environment keys, and `LEGION_RUNTIME` never outranks the file (a disagreement is logged once and ignored).
Defaults (root spec §3):

This table is the retired TypeScript daemon's; for the pods Legion runs today see [Anatomy of a Sandbox pod](anatomy-of-a-sandbox-pod.md#anatomy-of-a-sandbox-pod).

| profile | requests (cpu / memory / ephemeral-storage) | limits (cpu / memory / ephemeral-storage) |
| :--- | :--- | :--- |
| `small` | 500m / 1Gi / 2Gi | 2 / 3Gi / 8Gi |
| `medium` | 1 / 2Gi / 10Gi | 4 / 6Gi / 30Gi |
| `large` | 2 / 4Gi / 20Gi | 6 / 12Gi / 60Gi |

This table is the retired TypeScript daemon's; for the pods Legion runs today see [Anatomy of a Sandbox pod](anatomy-of-a-sandbox-pod.md#anatomy-of-a-sandbox-pod).

| role | profile |
| :--- | :--- |
| architect, planner, reviewer, merger | `small` |
| implementer | `medium` |
| tester | `large` |

Startup refuses, naming the field, when:
`runtime: kubernetes` is given without the block (`runtime.kubernetes is required when runtime is kubernetes: …`);
`namespace` or `image` is missing; `image` is not pinned by digest;
`daemon_url` is missing; `envoy_token_file` is missing while `runtime.kubernetes.agent_secrets.exchange_audience` is unset (`envoy_token_file is required when runtime is kubernetes: every pod receives the Envoy bearer unless runtime.kubernetes.agent_secrets.exchange_audience is set, …`; see [The daemon's own Envoy credential](the-daemons-own-envoy-credential-no-envoy_token_file.md#the-daemons-own-envoy-credential-no-envoy_token_file));
`omp_launch_prefix` (or `LEGION_OMP_LAUNCH_PREFIX`) is set
— provider keys come from the mounted Secret, so the prefix has no process to wrap;
`session_store` is anything but `pvc`, `postgres` or `cloudsql-iam`;
`session_store: postgres` comes without `session_dsn_secret`, or with one that is empty, is not a Secret data key (`[-._a-zA-Z0-9]+`), or is named `OMP_SESSION_STORAGE` or `OMP_SESSION_SQL_DSN_FILE` (see [Selecting the store](selecting-the-store.md#selecting-the-store));
`session_store: cloudsql-iam` comes without `session_database`, or with one that is not a mapping, names a member but `instance`, `name`, `user` and `impersonate_service_account`, leaves one of the three required members empty or `impersonate_service_account` blank, or whose `instance` is not a Cloud SQL connection name the connector uses whole (`project:region:instance`, or `domain:project:region:instance` for a domain-scoped project, with no whitespace), whose `impersonate_service_account` is not a Google service account's email, or whose `user` is not that account's IAM login (its email without `.gserviceaccount.com`);
`session_dsn_secret` is set under `pvc` or `cloudsql-iam`, or `session_database` under `pvc` or `postgres` (an inert key is refused, never ignored);
or the daemon runs neither with a `kubeconfig` nor inside a pod (`runtime.kubernetes.kubeconfig is not set and /var/run/secrets/kubernetes.io/serviceaccount/token
does not exist`).
Every one of those is a boot refusal before anything is spawned.
`session_store` outside the `runtime.kubernetes` mapping
— under `runtime: tmux` — is an unknown key (`Unknown config key "session_store"`): the setting exists only for pods.

Three prerequisites and caveats the configuration cannot check for you:

- **The `instructions` file must hold no secret.**
  Its text is part of every role's system prompt, which the daemon composes and writes to a file only that role's process reads: under tmux `<state_dir>/secrets/<claim>-system-prompt.md` on the daemon host, 0600 in a 0700 directory, or 0640 in a 02750 directory of the pane user's group where `runtime.tmux.pane_user` names one;
  under Kubernetes a 0600 file of the role's own generation directory, which the launcher writes from the start command ([Kubernetes runtime: the Go daemon on Agent Sandbox](kubernetes-runtime-the-go-daemon-on-agent-sandbox.md#kubernetes-runtime-the-go-daemon-on-agent-sandbox), the role's launch credentials).
  It is in no argv and no pod spec, but every agent of the deployment reads it, and an agent can repeat what it reads.
  Provider keys and tokens belong in the providers Secret only.
  The daemon reads it at boot and again before every launch, so an edit reaches the next launch with no restart, when the daemon reads the file from a volume its pod mounts whole: the kubelet updates a ConfigMap mounted as a directory in place, and never a file mounted by `subPath`, which the daemon would go on reading as it was at the pod's start.

- **The daemon host still needs the tmux runtime's toolchain.**
  Until the daemon itself runs in the cluster (LEGION-25), `runtime: kubernetes` changes where the *agents* run, not what the daemon boots with:
  it still resolves OMP and the `pi-legion` and `pi-envoy` plugins through mise for its two boot probes, and still needs `jj`, `git`, `gh`, and `tmux` on its PATH (the environment resolver and the plugin contract check run before the runtime is chosen).
  A host missing any of them refuses to start exactly as a tmux daemon would.

- **A runtime switch needs a fresh `state_dir`.**
  A `state.json` written under tmux records tmux locators (windows, panes, sockets) for its trees and worker claims;
  a Kubernetes daemon reading them probes each as `not-recorded-process`/gone and retires or resurrects them onto pods, and the reverse switch does the same with pod locators
  — a working copy on the daemon host and one on a PVC are never the same files.
  Start the other runtime on a new `state_dir` (or after every tree has closed), and never point the two at one state directory.

## Cutting over an instance from tmux to pods

This subsection is the retired TypeScript daemon's, its configuration block included;
for the pods Legion runs today see [Anatomy of a Sandbox pod](anatomy-of-a-sandbox-pod.md#anatomy-of-a-sandbox-pod).

Drain every tree while it is still on tmux, stop the daemon, choose a new `state_dir`, and start with `runtime: kubernetes`.
The state file intentionally holds the controller's tmux locator beside root and worker pod locators; the daemon routes them by process kind.

The Go daemon's cutover is the same drain and fresh `state_dir`;
its [Configuration](configuration.md#configuration) says where its rules differ.

```yaml
runtime:
  kubernetes:
    namespace: legion
    image: ghcr.io/cybermonklabs/legion-worker@sha256:<digest>
    kubeconfig: /home/legion/.kube/config
    storage_class: gp2
    tree_volume: 20Gi
    scheduling:
      node_selector: { legion.dev/pool: legion }
      tolerations: [{ key: legion.dev/pool, operator: Equal, value: legion, effect: NoSchedule }]
      priority_class: legion
nats_urls: [nats://nats.internal.example.com:4222]
envoy_url: http://envoy-listener.internal.example.com:9020
envoy_token_file: /home/legion/.config/legion/cybermonklabs-legion/envoy-api-token
dispatch_url: https://dispatch.internal.example.com
daemon_url: http://<devbox VPC IP>:<daemon port>
bind: <devbox VPC IP>
worker_stream_port: <worker stream port>
```

The reverse, a project moved from pods onto one tmux host, keeps its store:
the Go tmux daemon takes over the Kubernetes daemon's claims once every pod of the project is gone and its `legion.yaml` sets `runtime.tmux.take_over: kubernetes` (docs/deployment.md, "Moving a project onto tmux").

**`--resume` keeps the same-agent invariant, and the table is what keeps it.**
The tmux runtime looks for the recorded session file on the daemon host, in the other folders of the same sessions directory and of the pane's own sessions directory too.
A session found nowhere is a session no store holds, whether or not `take_over` is set:
the claim starts a fresh agent, charged nothing, and the loss is posted on the issue and told to its architect and to the new agent in its own prompt, so a lost session is loud rather than silent.
Oh My Pi refuses too: measured on the pinned build (`omp --resume=<missing path> --mode rpc`), it prints `Error: Session "<path>" not found.` on stderr, writes no frame, and exits 1 (`main.ts` opens a resume by path with `throwIfMissing: true` and ends the process on that error, `exitForSessionResolutionError`).
Under Kubernetes there is no Oh My Pi session file to look for and no init container that looks for one: every Oh My Pi session is a row in the session database.
A Claude Code role's transcript and phase record are files on the pod's disk that its launcher also keeps as rows.
The role's own launcher makes the check instead, inside the pod and before it starts the child:
it looks the recorded session up in the table through the mounted URL file and names which of two things it met in one field of its start answer, `session`, rather than in prose.
A table that holds no such session (`gone`) is that session gone, and the daemon starts the fresh agent above.
A table that does not exist, or a store that does not answer (`store-unreachable`), is a deployment fault that says nothing about the session:
the claim keeps it, nothing is charged, the start is tried again every minute, and the issue and the controller are told at once and then hourly until the store answers.
Should a resume by its file reach Oh My Pi with its row gone anyway, Oh My Pi exits 1 with `Session "<path>" not found.` before it registers anything, so the pod's launch fails and is counted there.
Either way the respawn fails loudly rather than quietly starting a new agent under the old role token (see [Selecting the store](selecting-the-store.md#selecting-the-store)).
A claim can record a session and no file of it: every release from `legion-v18.0.1` up to, and not including, `legion-v20.5.0` cleared the file at each issue close and kept the session id (dispatch://INFRA-4108).
Such a claim on Oh My Pi is resumed by its id, and never started as a fresh agent while it records the session, because the daemon refuses the registration of any other session on it.
A claim on Claude Code forgets such a session instead, because no runtime looks a Claude Code transcript up by its id.
The tmux runtime resumes the newest file named `*_<id>.jsonl` one folder below the pane's sessions directory.
Under Kubernetes the daemon names the id to the role's launcher (`resumeSession` in the start frame).
The launcher reads the newest row whose session header names the id: the rows `omp_session_files_ids` names under the id, or, in a database with no id table, the rows whose path ends in `_<id>.jsonl`, each read from its first bytes, so a file that holds another session is passed over.
It starts Oh My Pi with `--resume=<that row's path>`, which also resumes a session whose recorded directory no longer exists.
A table that holds no such row is that session gone, and the claim forgets it and starts the fresh agent above in the same try.
Where the session is found, the claim records its file again at the agent's registration.
The daemon names an id only to a launcher whose hello said `resumesBySession`.
A launcher from before that member runs only in a pod made before the daemon's boot on this release, because the daemon API contract moved with it and the image probe holds every newer pod to it.
Through such a launcher the daemon names no session and no file, and the agent's own command carries `--resume=<session id>`, which Oh My Pi looks up in the table itself.
That launcher reads no row and tells the agent that its workspace was not recreated, so the daemon's own prompt for that launch says that the workspace may have been recreated since the session last ran.
Where that start does not register as the recorded session, because its process ends first or the registration deadline passes, the next try forgets the session, and neither that end nor the forget is charged.
Oh My Pi ends such a start with exit code 1 when no row holds the id, on both builds measured, `18.18.6-sami.20261117-013345` and `18.18.6-sami.20261119-162325` (dispatch://INFRA-4108/comment/c0824089-87ef-4e1b-80e2-016a08e4133f).
The second measured build and the pinned build (`18.18.6-sami.20261219-064046`) wait up to 35 s for another process to release its lease or for the lease to expire (`main.ts`'s `claimOpenedSession` and `sql-session-storage.ts`'s `SESSION_OPEN_CLAIM_WAIT_MS`).
If the session remains held, they exit with code 1, because the daemon sets `OMP_SESSION_EXCLUSIVE=1` on every Oh My Pi resume.
A row whose recorded directory is gone ends such a start with exit code 1 on the first measured build only.
In RPC mode the pinned build resumes the same row and id, uses the launch directory, and leaves the transcript at its recorded path (`SessionManager.#openWorkspace`, `main.ts`'s `keepSessionInPlace` and `switchToResumedProject`).
The issue and its architect are told, with the notice kind `session-forgotten`, that the pod's launcher could not look the session up and that Oh My Pi did not resume it by its id.
The controller is not told, as it is not told of a lost session.
No pod is replaced and nothing waits for one: a replacement deletes the pod's disk with the unpushed work of every role whose process has stopped, and a wait for the pod's update round has no end in a pod where no other role runs.
A process that an earlier release started for such a claim can still register after the boot as a new session, on that release's older plugin contract.
The daemon refuses it `409` as before, charges nothing for its end, and the next launch takes one of the ways above.

**On kind, let the node pull the image from GHCR by digest** (the package is public; a fresh node pulled the 377 MB image in about 10 s).
Do not `kind load docker-image` a digest-only reference:
kind imports it as an anonymous `docker.io/library/import-<date>` image, containerd then answers every pod's pull for that digest with `image "docker.io/library/import-…@sha256:…": not found`, and neither `crictl rmi` nor `ctr images rm` clears it — the cluster has to be recreated.

## Anatomy of a pod

This subsection is the retired TypeScript daemon's; for the pods Legion runs today see [Anatomy of a Sandbox pod](anatomy-of-a-sandbox-pod.md#anatomy-of-a-sandbox-pod).

One bare Pod per process generation, named `legion-<issue-slug>-<role>-g<generation>` (issue keys are lowercased;
an over-long key is truncated with an 8-hex hash so the name fits 63 characters), labelled `legion.dev/project`, `legion.dev/tree`, `legion.dev/issue`, `legion.dev/role`, and `legion.dev/generation`, with `restartPolicy: Never`:
a pod that exits is dead, and the daemon — not the kubelet — decides whether the next generation starts (`--resume` of the same agent).

Every pod of a tree is *required* to schedule on the node that already runs another pod of that tree (`podAffinity` on `legion.dev/tree` at `kubernetes.io/hostname`), because the tree's volume is one `ReadWriteOnce` PVC and the shared working copies on it must be reachable from every pod that mounts it.
The tree's first pod satisfies its own affinity term.

Containers, in order:

1. **Init container `workspace-init`** runs `legion workspace-init --issue <KEY> --repo <owner>/<repo>
   --root /legion --credential-helper '!/opt/legion/bin/legion credential'`:
   the same `provisionIssueWorkspace` a tmux daemon runs in-process, rooted at the volume
   — a shared clone under `/legion/repos/github.com/<owner>/<repo>` plus one jj workspace per issue under `/legion/workspaces/<owner>/<repo>/<key-lower>`, cloning or fetching with the repository token (`LEGION_PROVISION_TOKEN_FILE`, the GitHub App installation token the daemon clones with on a single machine, mounted from the per-pod Secret into this container **only**).
   It adopts nothing for any identity: the working copy is adopted for the assigned role at each assignment, through the main container's shim (below).
   The shared clone is written under an exclusive `flock(2)` on `/legion/repos/github.com/<owner>/<repo>.lock`, held for the init container's lifetime, so two pods of one tree provisioning together never write it at once;
   a contended pod logs that it is waiting and waits up to `LEGION_WORKSPACE_INIT_LOCK_WAIT_SECONDS`, which the daemon sets from its boot deadline (see *Liveness rules*).
   It then writes `credential.helper` so `git` inside the pod redeems the agent's per-command grant through `legion credential` at `daemon_url`, installs the `gh` shim at `/legion/worker-bin/gh`, and creates `/legion/sessions` and `/legion/gh`.

2. **Main container `worker`** runs `legion worker-shim --connect tcp://<host of daemon_url>:<worker_stream_port>
   --boot-token-file /var/run/legion/boot/LEGION_BOOT_TOKEN --provider-env-dir /var/run/legion/providers
   -- omp [--resume=<session file>] --mode rpc --append-system-prompt <path of the role's prompt file>`.
   This subsection is the retired TypeScript daemon's; the Go daemon composes the prompt (role prompt, addressing text, an owner's `plan_guidance` where the deployment sets one, and deployment instructions, joined by blank lines) and its launcher writes it to a file, which **one** `--append-system-prompt` names
   — OMP's flag is last-wins, so several flags would hand the model only the last text.
   No argument grows with the prompt; a prompt whose start command would pass the 1 MiB a launcher reads in one frame is refused before anything starts ([Kubernetes runtime: the Go daemon on Agent Sandbox](kubernetes-runtime-the-go-daemon-on-agent-sandbox.md#kubernetes-runtime-the-go-daemon-on-agent-sandbox), the role's launch credentials).
   The shim dials the daemon, sends its boot token in one `hello` line, and only after the daemon's `hello_ack` spawns OMP.
   Every assignment to this pod -- the first, and a live idle worker re-prompted after another role's pod has touched the shared working copy -- first adopts `@` for the assigned role:
   the daemon sends the shim an `adopt-working-copy` frame (`jjUser`, `jjEmail`, `timeoutMs`, and from contract entry `20261128211104` an optional `branch` — never a command or a path), the shim runs the same `jj metaedit --update-author` in its own workspace (`LEGION_WORKSPACE`/`LEGION_ROOT_WORKSPACE`), or, for a `branch` of a task of the issue's plan, in that task's working copy beside it, a jj workspace of the same clone it first makes when it is not there and checks out when an earlier checkout of it did not finish, and answers `adopt-working-copy-result`;
   a frame with no `branch` is the frame of the release before, and the daemon sends no `branch` while a plan has one task;
   `ok: false` fails the delivery exactly as a failed `metaedit` does on tmux.
   The metaedit fills an empty author.
   `jj git push` refuses a commit with an empty author, but the push step of `legion jj` first gives such a commit the author of the role that its `Legion-Role` trailer names, where the step's rules let it (`docs/deployment.md`).

Volumes and mounts:

This table is the retired TypeScript daemon's; for the pods Legion runs today see [Anatomy of a Sandbox pod](anatomy-of-a-sandbox-pod.md#anatomy-of-a-sandbox-pod).

| volume | source | mounted at | in |
| :--- | :--- | :--- | :--- |
| `tree` | the tree PVC `legion-<tree-slug>` | `/legion` | both containers |
| `tree` (subPath `sessions`) | same PVC | `/home/legion/.omp/profiles/legion/agent/sessions` | main — OMP's session directory, so a replacement pod finds the file it resumes |
| `providers` | Secret `legion-<project>-providers` (read-only) | `/var/run/legion/providers` | main |
| `boot` | the per-pod Secret, one key per secret the daemon delivers: `LEGION_BOOT_TOKEN` (read-only) | `/var/run/legion/boot` | main |
| `provision` | the per-pod Secret, key `LEGION_PROVISION_TOKEN` (read-only) | `/var/run/legion/provision` | init only |
| `grant` | memory-backed `emptyDir` (1Mi) | `/var/run/legion/grant` | main — where the extension writes the grant it mints before each bash command and each tool call Oh My Pi serves with `gh` |

The main container's environment is the same set of variables a tmux pane carries, with every value that was a daemon-machine path re-pointed at its pod location:

This table is the retired TypeScript daemon's; for the pods Legion runs today see [Anatomy of a Sandbox pod](anatomy-of-a-sandbox-pod.md#anatomy-of-a-sandbox-pod).

| variable | pod value | read by |
| :--- | :--- | :--- |
| `PATH` | `/legion/worker-bin:` + the image's PATH | the pane's `gh` shim first, as on tmux |
| `GH_CONFIG_DIR` | `/legion/gh` | `gh` |
| `LEGION_GRANT_FILE` | `/var/run/legion/grant/<role token>-grant` | the pi-legion extension (writes), `legion credential`/`gh`/`handoff complete` (read) |
| `LEGION_STATE_DIR` | `/legion` | the pi-legion extension's jj attribution overlay |
| `LEGION_CREDENTIAL_HELPER` | `!/opt/legion/bin/legion credential` | what `workspace-init` wrote into the clone's git config |
| `DISPATCH_TOKEN_FILE` | `/var/run/legion/providers/DISPATCH_TOKEN` | `dispatchSettings` (when the deployment sets `dispatch_url`) |
| `LEGION_ROOT_WORKSPACE` / `LEGION_WORKSPACE` | `/legion/workspaces/<owner>/<repo>/<key-lower>` | the extension; also the container's `workingDir` |
| `LEGION_BOOT_TOKEN_FILE` | `/var/run/legion/boot/LEGION_BOOT_TOKEN` | the extension's boot handshake |
| `LEGION_TERMINATION_GRACE_SECONDS` | the pod's `terminationGracePeriodSeconds` (`worker_stop_timeout_seconds`) | the shim, PID 1: on SIGTERM it gives OMP half of it to exit on its closed stdin before the fallback SIGTERM |
| `ENVOY_TOKEN_FILE` (when the daemon has an Envoy bearer) | `/var/run/legion/providers/ENVOY_TOKEN` — the providers Secret's key, one copy like `DISPATCH_TOKEN_FILE`; never a per-pod Secret key | `@legion/envoy-client`'s transport: the bearer on every listener call |

Everything else (`LEGION_TREE`/`ISSUE`/`ROLE`/`GENERATION`/`PROJECT`, `LEGION_DAEMON_URL`, `ENVOY_URL`, `ENVOY_NATS_URL`, `DISPATCH_URL`, the `GIT_*` settings, the emptied `GH_TOKEN`/`GITHUB_TOKEN`/`GH_HOST`) passes through unchanged.
Requests and limits come from the role's profile.

Two things keep secrets out of `kubectl get pod -o yaml`:
every token is a **file** (the Secret mounts above;
no `env`, `command`, or `args` ever carries a value), and provider keys enter the OMP child's environment **only**, through the shim's `--provider-env-dir` — the shim reads each regular file in the directory as `NAME=contents` into the environment of the `omp` process it spawns
— skipping any `NAME` the pod already consumes through a `NAME_FILE` pointer in the shim's own environment (`DISPATCH_TOKEN`, which `DISPATCH_TOKEN_FILE` points at), so a file-pointed token is never also an environment variable of every tool the agent runs;
refusing to start at all, naming the key and its file, when a `NAME` is already a variable of the shim's own environment (see [The providers Secret](#the-providers-secret))
— and never into its own (`/proc/1/environ` inside the pod carries no key; the OMP child's does, by design).

## The providers Secret

This subsection is the retired TypeScript daemon's;
for the pods Legion runs today see [Anatomy of a Sandbox pod](anatomy-of-a-sandbox-pod.md#anatomy-of-a-sandbox-pod), and for what an operator gives the live runtime [Operator configuration](operator-configuration.md#operator-configuration).

`legion-<project>-providers` (where `<project>` is `legion.yaml`'s `project` lowercased with non-alphanumerics removed) is created per deployment, never by the daemon, with one key per variable OMP or the extension reads:
`ANTHROPIC_API_KEY`, `GEMINI_API_KEY`, `OPENAI_API_KEY`, `DISPATCH_TOKEN`, and `ENVOY_TOKEN` when the Envoy listener requires a bearer.
It is mounted read-only into every main container, and every pod's `ENVOY_TOKEN_FILE` points at its `ENVOY_TOKEN` key
— so a daemon that runs outside the cluster over a kubeconfig and has an `envoy_token_file` must put that same token in this Secret, or its pods' listener calls are refused.
The daemon cannot `get` or `list` Secrets through the API (its Role grants neither).
The orphan sweep never touches it: the sweep deletes only the per-pod Secret named after an orphan pod.
Nothing else belongs in it — every worker pod mounts the volume and the shim exports each file that has no `<NAME>_FILE` pointer in the pod into the OMP child's environment, so a GitHub App private key here would reach every worker.
And a key must not be named like a variable the pod already carries
— `OMP_SESSION_STORAGE`, `OMP_SESSION_SQL_DSN_FILE`, any `LEGION_*`, `DISPATCH_URL`, the deliberately empty `GH_TOKEN`:
that export lands over the pod's own environment, so such a key would replace the daemon's value without anything saying so (a stale `OMP_SESSION_STORAGE=file` would quietly move a Postgres deployment back to files).
The shim refuses to start instead, before Oh My Pi is spawned, with a message naming the key and its file (`legion worker-shim: --provider-env-dir key OMP_SESSION_STORAGE
(/var/run/legion/providers/OMP_SESSION_STORAGE) is already a variable of this pod's environment; …`);
the pod is `Failed` and the daemon counts the launch failure as it does any other.
A key the pod reads through a `<NAME>_FILE` pointer (`DISPATCH_TOKEN`, `ENVOY_TOKEN`) is skipped, not refused.

## Contract discipline

This subsection is the retired TypeScript daemon's;
for the pods Legion runs today see [Anatomy of a Sandbox pod](anatomy-of-a-sandbox-pod.md#anatomy-of-a-sandbox-pod), and for the live rules [Contract discipline](contract-discipline.md#contract-discipline), the Go daemon's.

For a daemon contract change, first merge the worker image and the two plugin releases, then set `runtime.kubernetes.image` to its digest, install both plugin releases (`@sjawhar/pi-envoy`, `@sjawhar/pi-legion`) in the Legion profile, and restart the daemon.
The Go daemon's own contract discipline — which processes a boot pass relaunches, how, and what it logs
— is [Contract discipline](contract-discipline.md#contract-discipline) under [Kubernetes runtime: the Go daemon on Agent Sandbox](kubernetes-runtime-the-go-daemon-on-agent-sandbox.md#kubernetes-runtime-the-go-daemon-on-agent-sandbox); this runtime does none of it.

## RBAC the daemon needs

This subsection is the retired TypeScript daemon's;
for the pods Legion runs today see [Anatomy of a Sandbox pod](anatomy-of-a-sandbox-pod.md#anatomy-of-a-sandbox-pod), and for the live Role [RBAC the Go daemon needs](rbac-the-go-daemon-needs.md#rbac-the-go-daemon-needs).

For the daemon's Role (LEGION-25), the verbs this runtime uses on core/v1 in its namespace:

This table is the retired TypeScript daemon's; for the pods Legion runs today see [Anatomy of a Sandbox pod](anatomy-of-a-sandbox-pod.md#anatomy-of-a-sandbox-pod).

| resource | verbs |
| :--- | :--- |
| `pods` | `get`, `list`, `create`, `delete` |
| `pods/log` | `get` |
| `persistentvolumeclaims` | `get`, `list`, `create`, `delete`, `patch` |
| `secrets` | `create`, `delete` |
| `events` | `list` |

No `get` or `list` on Secrets: either returns Secret data, and a list would hand the daemon every Secret in the namespace, `legion-<project>-providers` and its provider keys included, which the design says the daemon never holds.
The orphan sweep names each per-pod Secret from the pod it belongs to (they share the name) and deletes by name.

A 403 fails the spawn (or stop) naming the verb and resource, e.g. `create secrets/legion-…`.
