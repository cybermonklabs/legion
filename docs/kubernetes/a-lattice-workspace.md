# A Lattice workspace

Set `runtime.kubernetes.sandbox.lattice.server` to the Lattice server's HTTPS address and `runtime.kubernetes.sandbox.lattice.repositories` to the `owner/name` entries that should use it.
The setting is off when the repository list is empty.
A project can select Lattice workspaces or [virtual workspaces](a-virtual-workspace.md), and an issue with a kept microVM volume continues to use its checkout.
See `deploy/kubernetes/daemon/legion.yaml.example` for the configuration.

## Selecting issues

Set `runtime.kubernetes.sandbox.lattice.issues` to a nonempty list of distinct issue keys to limit Lattice to those issues.
Each selected issue must also belong to a repository in `lattice.repositories`.
An issue outside the selection uses a Git checkout, and the daemon keeps the repository cache for those checkouts.
Omit `issues` to select every issue in the listed repositories.
A change to the list applies when the issue next starts a pod.

## The pod

The pod template carries `legion.dev/workspace: lattice`.
`workspace-init` runs `legion workspace-init provision` with `--lattice-server`.
The roles container receives that server's address as `LEGION_LATTICE_SERVER`, which its launcher passes to each role.
The launcher sets `LEGION_LATTICE_WORKSPACE` to the issue workspace, in its own environment and in each role start, only when that workspace on disk is a Lattice issue workspace, and removes any other value (`LatticeMode`, `RoleStartEnvironment`, `packages/daemon/internal/launcher/launcher.go`).
Every Lattice behavior starts only where it is set: the save receipts of Oh My Pi and Claude Code, the `jj` wrapper's Lattice path, the lock sweep and Watchman's watch mode, and Lattice maintenance.
An operator's `LEGION_LATTICE_SERVER` in a pod without Lattice (`runtime.kubernetes.pod.env`) reaches its roles as before Lattice and turns on nothing.
The worker image must supply Lattice's `jj` on `PATH` and `/opt/lattice/bin/vwsd`.

The `lattice-token` volume projects the pod's service-account token with audience `lattice` and a lifetime of 3,600 seconds.
Kubernetes renews it at `/var/run/secrets/lattice/token`.
The `lattice-ca` volume mounts the trusted certificates at `/etc/lattice/ca.crt` from the provisioning Secret's `LEGION_LATTICE_CA` key.
Set `runtime.kubernetes.sandbox.lattice.ca: system` to copy the daemon's certificate bundle from `/etc/ssl/certs/ca-certificates.crt`.
With `ca` omitted, the daemon reads one PEM certificate authority from `ca.crt` in the runtime namespace's `lattice-client` ConfigMap.
The daemon refreshes the Secret from the configured source each minute when the pod's `LEGION_LATTICE_SERVER` is the configured server.
A live pod that started with another server, or with the setting since removed, keeps the CA its Secret holds, and the refresh writes only its provisioning token.
An unreadable source or invalid certificate data stops the launch and reports the file or ConfigMap.
Both volumes are read-only in `workspace-init` and in the roles container.
In a pod that uses Lattice, `runtime.kubernetes.pod` cannot name a volume `lattice-token` or `lattice-ca`, and cannot mount at, under or above `/var/run/secrets/lattice` or `/etc/lattice`.
The launch of an issue that the setting selects refuses such a pod overlay before it writes a Sandbox or pod for the issue, and names the volume or the mount.
A live pod that started with a Git checkout keeps it after its issue joins the setting, so a role resumes in that pod with the overlay; the refusal comes when a launch would make the pod's replacement.
Pods that do not use Lattice accept that overlay, also in a project that has a `lattice` block.

The standalone Jujutsu repository lives at `/legion/workspaces/<owner>/<repo>/<issue lower>`, on the issue's disk.
The workspace has no `.git`, and the pod starts no repository cache, shared clone or virtual-workspace sidecar.
The task working copies live beside it and share its Jujutsu repository, with names of the form `<issue lower>.<part>`.
Watchman watches the issue workspace with `watch` rather than `watch-project`, since the workspace holds no `.git` for watchman to find a project root by.
`workspace-init` runs no `stale-locks` step and the launcher runs no git lock sweep, since the pod holds no Git repository.

## Provisioning

If the disk already holds the issue workspace, provisioning runs `jj workspace update-stale` and `jj lattice fetch`.
Otherwise it tries `vwsd restore --working-copy --replace` to restore the last recorded issue save and fence the previous save lease.
With `--replace`, `vwsd restore` exits 3 when the server reports no saved head for the workspace.
Only that exit starts `jj lattice init` and `jj lattice fetch`.
A new workspace starts from the issue branch's `@lattice` bookmark when the server has imported that branch.
It starts from the default `@lattice` bookmark when GitHub has no issue branch.
If GitHub has the issue branch and the server has yet to import it, provisioning stops and names the branch.
Any other restore failure stops provisioning and reports the error from `vwsd`.

## Saves

After a tool that can write finishes, the agent's harness asks the launcher to save the pane's working copy through a pod-local Unix socket.
In Oh My Pi, pi-legion's `tool_result` handler asks.
In Claude Code, the claude-envoy plugin's Lattice save hook asks on `PostToolUse` and on `PostToolUseFailure`, since a command that fails can also write.
The hook is in a plugin of its own, `legion/lattice` in the built plugin, and the daemon adds it only for a Claude Code role of a pod whose workspace uses Lattice: to a native Claude Code launch and to the agent program's Claude Code adapter.
A pod with no Lattice workspace starts no save hook.
The harness waits up to two seconds for one line of durability information and gives it to the model with the tool's result.
The request names the tool's working directory and, when the tool's input names one, the path the tool wrote.
The launcher answers for the working copy that holds that path, or else for the one that holds the working directory, and names it: the line reads `Lattice save of <working copy>: <state> ...`.
So a tool that edits another checkout by path gets that checkout's line, and a `recorded` line for one working copy covers nothing in another.
A line the harness makes without the launcher's answer is `local` and names the working directory.
Read-only tools skip the request: Oh My Pi's `read`, `find`, `glob`, `grep` and `ls`, and Claude Code's `Read`, `Glob`, `Grep` and `LS`.
Codex and every other backend have no hook that sends this request, so the launch of such a role on an issue that uses Lattice is refused.

The launcher watches file changes in the working copies and `/legion/scratch`.
It aims to start a save 500 ms after the last change or five seconds after the first pending change during a continuous burst.
Idle workspaces cause no scheduled saves.
The watcher adds directories created or moved into these trees and leaves Jujutsu's internal `.jj` writes to tool-triggered saves.
The launcher runs one save command at a time, and requests received after a save starts wait for the next one.
Before a tool's request joins a save, the launcher waits for its watcher to read the changes made before the request, so one write and its request start one save.
That wait and the wait for the save share the two-second limit: if the watcher is late, the request still queues a save and the tool can get `local`, and the late change can start one more save.
When a linked task copy needs saving, the launcher saves it before the standalone issue workspace, which holds the shared Jujutsu operation log.
The task's durability line accounts for both saves and names the task copy.

Only the issue save includes `/legion/scratch`, up to 256 MiB and 2,000 files.
When provisioning restores the last recorded issue save, it restores the saved scratch if `/legion/scratch` is absent.
Scratch already on the issue volume stays in place.

- `local` means the launcher has no confirmation that the covered changes left the pod.
- `stored` means the snapshot reached a bucket held in two zones.
- `recorded` means the workspace's head row names the snapshot.

The line names any files the save reports it skipped.
It names `/legion/scratch` if the issue save skipped scratch or the launcher could not confirm the issue save.
A save carries the provisioned Jujutsu repository config, not a role's own copy of it.
When a role's copy differs from the provisioned config, or the launcher cannot read it, the line names that role's `jj` repository config.
The launcher does not copy a role's config into the save, so one role's config cannot reach another role.
On a failure or a two-second wait expiry, it says which workspace changes it could not confirm.
The two-second wait ends the tool's wait while the launcher continues the save.
The launcher logs saves that fail or stop at `local` or `stored`.

Each workspace has its own checkpoint directory under `/legion/lattice-saves/<owner>/<repo>`, outside the scratch tree.
`vwsd save --state-dir` reuses it across save rounds on the same pod.
The worker image must provide a `vwsd save` command that accepts this flag.
A replacement pod recreates linked copies from the saved working-copy commits in the issue repository, or from their published branches when the issue save has no working-copy commit for them.
A save of a linked copy alone cannot restore the shared repository.
Changes that a completed save did not capture can still disappear with the pod's disk.

## Following the default line and publishing

The launcher runs `jj lattice fetch` every minute to refresh the `@lattice` remote bookmarks.
Rebase or merge from the relevant bookmark, for example `main@lattice`, when your branch needs the updated line.

Publish to GitHub with `jj lattice publish --branch <branch> --expect-git-head <head> -r <revision>`.
Read the branch's current head with `git ls-remote https://github.com/<owner>/<name> refs/heads/<branch>`.
Use `absent` for a new branch or the head from your last publish when that commit is still the expected tip.
The role's GitHub credential helper authenticates the publish.
Legion applies the author step and, when the destination repository is public, runs the shared public leak check over the commits' messages and added content before the server sends them to GitHub.
The launcher's and the shim's workspace read counts commits under `@lattice` or the `@origin` bookmarks that publishing records as already held.
It checks the issue workspace and the linked task copies for unpublished work.
The shared repository saves the GitHub head and its native commit ID after publishing.
The workspace read uses that pair to recognise a merged pull request after a pod replacement, including when the issue branch has moved.
No pod update, project release or close runs that read, so work that you did not publish goes with the pod.

## Turning it off

Remove the repository from `runtime.kubernetes.sandbox.lattice.repositories`.
A live pod keeps its Lattice workspace.
The issue's next pod uses a Git checkout and starts from branches on GitHub.
No pod update or project release asks a role to push, so publish the work you want the replacement to pick up before the pod ends.
If the only copy of an edit is in a recorded save, run `vwsd restore --working-copy` into a fresh path with the repository's Lattice address and credentials.
Publish the recovered commit with the command and lease above before starting from it in the Git checkout.
For a linked task copy, restore the standalone issue workspace and use the task's recorded commit from the shared operation log.
