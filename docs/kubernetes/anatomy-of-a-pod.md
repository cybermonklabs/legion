# Anatomy of a pod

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
| `boot` | the per-pod Secret, one key per secret the daemon delivers: `LEGION_BOOT_TOKEN`, and `ENVOY_TOKEN` when the daemon has an Envoy bearer (read-only) | `/var/run/legion/boot` | main |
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
refusing to start at all, naming the key and its file, when a `NAME` is already a variable of the shim's own environment (see [The providers Secret](the-providers-secret.md#the-providers-secret))
— and never into its own (`/proc/1/environ` inside the pod carries no key; the OMP child's does, by design).
