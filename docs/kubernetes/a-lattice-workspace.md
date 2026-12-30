# A Lattice workspace

Set `runtime.kubernetes.sandbox.lattice.server` to the Lattice server's HTTPS address and `runtime.kubernetes.sandbox.lattice.repositories` to the `owner/name` entries that should use it.
The setting is off when the repository list is empty.
A project can select Lattice workspaces or [virtual workspaces](a-virtual-workspace.md), and an issue with a kept microVM volume continues to use its checkout.
See `deploy/kubernetes/daemon/legion.yaml.example` for the configuration.

## The pod

The pod template carries `legion.dev/workspace: lattice`.
`workspace-init` runs `legion workspace-init provision` with `--lattice-server`.
The roles container receives that server's address as `LEGION_LATTICE_SERVER`, which its launcher passes to each role.
The worker image must supply Lattice's `jj` on `PATH` and `/opt/lattice/bin/vwsd`.

The `lattice-token` volume projects the pod's service-account token with audience `lattice` and a lifetime of 3,600 seconds.
Kubernetes renews it at `/var/run/secrets/lattice/token`.
The `lattice-ca` volume mounts the trusted certificates at `/etc/lattice/ca.crt` from the provisioning Secret's `LEGION_LATTICE_CA` key.
Set `runtime.kubernetes.sandbox.lattice.ca: system` to copy the daemon's certificate bundle from `/etc/ssl/certs/ca-certificates.crt`.
With `ca` omitted, the daemon reads one PEM certificate authority from `ca.crt` in the runtime namespace's `lattice-client` ConfigMap.
The daemon refreshes the Secret from the configured source each minute.
An unreadable source or invalid certificate data stops the launch and reports the file or ConfigMap.
Both volumes are read-only in `workspace-init` and in the roles container.

The standalone Jujutsu repository lives at `/legion/workspaces/<owner>/<repo>/<issue lower>`, on the issue's disk.
The workspace has no `.git`, and the pod starts no repository cache, shared clone or virtual-workspace sidecar.
The task working copies live beside it and share its Jujutsu repository, with names of the form `<issue lower>.<part>`.
Watchman watches the issue workspace with `watch` rather than `watch-project`, since the workspace holds no `.git` for watchman to find a project root by.
`workspace-init` runs no `stale-locks` step and the launcher runs no git lock sweep, since the pod holds no Git repository.

## Provisioning

If the disk already holds the issue workspace, provisioning runs `jj workspace update-stale` and `jj lattice fetch`.
Otherwise it tries `vwsd restore --working-copy --replace` to restore the last recorded issue save and fence the previous save lease.
With `--replace`, `vwsd restore` exits 3 when the server reports no saved head for the workspace.
Only that exit starts `jj lattice init`, which checks out the default Lattice line, adds the GitHub repository as `origin`, and starts from the issue branch if GitHub already has it.
Any other restore failure stops provisioning and reports the error from `vwsd`.

## Saves

After a tool that can write finishes, Oh My Pi asks the launcher to save the pane's working copy through a pod-local Unix socket.
The tool waits up to two seconds for one line of durability information.
Read-only tools skip the request.

The launcher watches file changes and aims to start a save 500 ms after the last change or five seconds after the first pending change during a continuous burst.
Idle workspaces cause no scheduled saves.
The watcher adds directories created or moved into the workspace and leaves Jujutsu's internal `.jj` writes to tool-triggered saves.
The launcher runs one save command at a time, and requests received after a save starts wait for the next one.
When a linked task copy needs saving, the launcher saves it before the standalone issue workspace, which holds the shared Jujutsu operation log.
The task's durability line accounts for both saves.

- `local` means the launcher has no confirmation that the covered changes left the pod.
- `stored` means the snapshot reached a bucket held in two zones.
- `recorded` means the workspace's head row names the snapshot.

The line names `/legion/scratch` and any files the save reports it skipped.
On a failure or a two-second wait expiry, it says which workspace changes it could not confirm.
The two-second wait ends the tool's wait while the launcher continues the save.
The launcher logs saves that fail or stop at `local` or `stored`.

Each workspace has its own checkpoint directory under `/legion/lattice-saves/<owner>/<repo>`, which `vwsd save --state-dir` reuses across save rounds on the same pod.
The worker image must provide a `vwsd save` command that accepts this flag.
A replacement pod recreates linked copies from the saved working-copy commits in the issue repository, or from their published branches when the issue save has no working-copy commit for them.
A save of a linked copy alone cannot restore the shared repository.
Changes that a completed save did not capture can still disappear with the pod's disk.

## Following the default line and publishing

The launcher runs `jj lattice fetch` every minute to refresh the `@lattice` remote bookmarks.
Rebase or merge from the relevant bookmark, for example `main@lattice`, when your branch needs the updated line.

Publish to GitHub with `jj git push --remote origin --bookmark <branch>` or `jj git push --remote origin --change <revision>`.
The role's GitHub credential helper authenticates the push.
The work read that protects release counts commits under Lattice remote bookmarks or GitHub's `origin` refs as already held.
It checks the issue workspace and the linked task copies for unpublished work.

## Turning it off

Remove the repository from `runtime.kubernetes.sandbox.lattice.repositories`.
A live pod keeps its Lattice workspace.
The issue's next pod uses a Git checkout and starts from branches on GitHub.
During an update round, push the work you want the replacement to pick up before answering that the pod can be replaced.
If the only copy of an edit is in a recorded save, run `vwsd restore --working-copy` for that workspace into a fresh path with the repository's Lattice address and credentials, then publish the recovered commit to GitHub before starting from it in the Git checkout.
For a linked task copy, restore the standalone issue workspace and use the task's recorded commit from the shared operation log.
