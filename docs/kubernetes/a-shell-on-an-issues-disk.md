# A shell on an issue's disk

Some of provisioning's refusals name `jj` commands against the issue's clone, the repository its workspace is a `jj workspace` of, `-R /legion/repos/github.com/<owner>/<repo>` (`packages/daemon/internal/workspace/bookmark.go`):

- a local bookmark deleted and never pushed: restore it, cancel the deletion, or start from the repository's default branch;

- a conflicted local bookmark: keep an added commit, or start from the repository's default branch.

The refusals for an origin row that racing fetches conflicted or moved name no command, because provisioning again settles them.

Each refusal is in the failing pod's `workspace-init` log (`kubectl -n legion logs <pod> -c workspace-init`), and the daemon's log quotes its tail.
Nothing is registered before a refusal, so the pod's next attempt refuses again.
The clone is only on the issue's disk, and a pod whose `workspace-init` refuses runs no `roles` container to exec into, so those commands are run nowhere:
the remedy is the replacement pod (below).
Open a shell from the controller pod with its Kubernetes identity.
The daemon's identity has no exec permission ([RBAC](rbac-the-go-daemon-needs.md#rbac-the-go-daemon-needs)).

**The issue's pod is running.**
Read the namespace, name and container from the claim's `locator.sandbox`.
The `roles` container mounts the disk at `/legion`.

```sh
legion controller exec --namespace "<namespace>" --pod "<name>" --container roles -- sh
ls /legion/workspaces/<owner>/<repo>/<issue key lowercased>   # read files; start nothing
```

An operator outside the cluster can run the same command through the controller pod.

```sh
kubectl -n "<controller-namespace>" exec -i "<controller-pod>" -c controller -- \
  legion controller exec --namespace "<namespace>" --pod "<name>" --container roles -- sh
```

The shell runs as the issue's agents do, user 1000 under gVisor, but it carries the container's environment, not any agent's:
the `roles` container's spec holds only what the kubelet resolves, which is `POD_UID` from the downward API, and every other variable the agent is told
— the operator's `runtime.kubernetes.pod.env` included, and among them `XDG_STATE_HOME=/legion/scratch/state/<agent>`, the state home of the claim's agent
— arrives in its launcher's start command (`launchEnvironment`, `manifest.go`);
`/proc/<agent pid>/environ`, the process whose `argv[0]` is `omp` under the role's `legion worker-shim`, holds the agent's whole environment.
The shell starts in the issue's workspace, the container's working directory.
The clone is at `/legion/repos/github.com/<owner>/<repo>` and the issue workspace is at `/legion/workspaces/<owner>/<repo>/<issue key lowercased>` (`workspace.Location`).
No other issue's workspace is on this volume.
Every issue role, including the reviewer and each role of type `review` that the issue's plan defines, starts in this workspace.
Every role can write the issue's shared clone and workspace, so a role can plant configuration there that starts a program
— for jj a legacy `config.toml` without its `config-id` or a workspace's `.jj/repo` file pointing at a repository of the role's own, for git a filter, fsmonitor or promisor remote, for `omp` an extension under the workspace's `.omp/` — and a `jj`, `git` or `omp` run in this shell obeys it, as user 1000 outside every role's namespaces, with every role's credentials in reach.
No flag makes a jj read safe: `--ignore-working-copy --no-pager` still verifies a signature through a planted `signing.backends.gpg.program`, and the migration of a planted legacy file writes the pod's shared config home.
So run no `jj`, `git` or `omp` here; read files, and take work out of the pod as [Carrying unpushed work out of an issue's pod](carrying-unpushed-work-out-of-an-issues-pod.md#carrying-unpushed-work-out-of-an-issues-pod) says.
A refusal's `jj` commands are not run in this shell either:
a pod whose `workspace-init` refuses has no running `roles` container, and its remedy is the replacement pod below.

**No pod of the issue is running.**
Then there is nothing to reach.
The issue's disk was its pod's own and went with the pod ([The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod)), so no claim is left to mount, and the clone, the workspace and everything the issue's roles wrote are gone with it.
A kept volume is the exception: its claim stays with the issue's Sandbox, and the issue's next pod mounts it with everything on it ([A kept volume on a microVM pod](a-kept-volume-on-a-microvm-pod.md#a-kept-volume-on-a-microvm-pod)).
A refusal above is worked in the pod that raised it or not at all:
a pod whose `workspace-init` is failing has no running `roles` container to exec into, and the remedy there is to let the pod be replaced.
The runtime reads a failed init container as the end of every role of that pod (`InitFailed`, `internal/runtime/sandbox/observe.go`) and the next launch, when a replacement can start, replaces the pod outright instead of waiting on its launchers (`relaunch.go`);
on an ephemeral volume the replacement provisions a fresh clone and workspace from the issue's pushed branch, on a disk of its own.
On a kept volume, the launch that can reset the volume first resets it for a failure local to it, so the replacement provisions on a new, empty volume too (the reset in [A kept volume on a microVM pod](a-kept-volume-on-a-microvm-pod.md#a-kept-volume-on-a-microvm-pod)).
An issue admitted under `codex_issues` keeps its volume, and its replacement mounts that volume again.
Nothing is saved first, because a shell on the old disk could carry nothing over.

**The one stopped disk still worth mounting: a tree volume of the release before issue pods.**
That release's tree volume is its root Sandbox's, not a pod's, so it outlives every pod of the tree, and copying the sessions off it is the one procedure that still needs a stopped disk reachable:
step 3 of [Copying file sessions before turning it on](copying-file-sessions-before-turning-it-on.md#copying-file-sessions-before-turning-it-on).
The pod below is the one that step starts for each tree, and the step gives the commands that bring the database URL and the claims list into it and run the import there.
The tree's claim is the one its labels name (`kubectl -n legion get pvc -l
legion.dev/project=<project>,legion.dev/tree=<ROOT ISSUE>`).
By that step of the runbook the tree's root Sandbox is `Suspended` with no pod of its own and the earlier release's daemon is stopped, so nothing launches a pod that would want the volume while yours holds it;
the claim is `ReadWriteOnce` and this pod mounts it read-only, which the import is:

```yaml
apiVersion: v1
kind: Pod
metadata: { name: legion-tree-shell, namespace: legion }   # no legion.dev/* labels
spec:
  runtimeClassName: gvisor
  automountServiceAccountToken: false
  securityContext:
    runAsNonRoot: true
    runAsUser: 1000
    runAsGroup: 1000
    fsGroup: 1000             # the tree's own pods ran as it: its files are group 1000
    seccompProfile: { type: RuntimeDefault }
  containers:
    - name: shell
      image: <runtime.kubernetes.image>      # the daemon's worker image, by digest
      command: [sleep, "3600"]
      securityContext: { allowPrivilegeEscalation: false, capabilities: { drop: [ALL] } }
      volumeMounts: [{ name: tree, mountPath: /legion, readOnly: true }]
  volumes: [{ name: tree, persistentVolumeClaim: { claimName: <the tree's claim above> } }]
```

```sh
kubectl -n legion apply -f legion-tree-shell.yaml
kubectl -n legion wait --for=condition=Ready pod/legion-tree-shell --timeout=300s
kubectl -n legion exec -it legion-tree-shell -- sh
kubectl -n legion delete pod legion-tree-shell
```

The pod carries no credential of its own.
An agent of that tree could plant git and jj configuration in a clone on the volume ([Trust model](trust-model-the-provisioning-token.md#trust-model-the-provisioning-token)), which a `jj` run in this shell would obey, and the pod gives that configuration nothing to take.
The session copy brings one credential in, the database URL, for the one command it runs there: `legion sessions import`, which reads the volume's session files as data, starts no `git`, `jj` or `omp`, and runs in the `exec` that removes the URL when it ends.
Run no other command in the pod while the URL is in it, and no command that holds a token at any other time.
