# A virtual workspace

Where `runtime.kubernetes.sandbox.virtual` names an issue, or its repository, and the issue's pod runs in a microVM, the issue's workspace is a virtual one.
vwsd, the pod's `vws` sidecar, mounts one commit of the default branch, the issue's fork point, as a lower layer under an overlay, and jj's `vws` working copy writes into the overlay only what the issue's commit changes from that commit.
A new issue writes no file, and no checkout walks the repository's tree.
The block's keys are in `deploy/kubernetes/daemon/legion.yaml.example`; a change of them applies to each issue's next pod.

The loader refuses the block beside `microvm.keep_volume: true`.
A virtual pod's edits that jj has not snapshotted are in vwsd's upper layer on `vws-disk`, which goes with the pod, so a kept volume would not keep them, while the daemon tells the issue's next pod it finds the work the last one left.
The refusal lifts once vwsd adopts a workspace's upper layer again on a kept disk and Legion keeps `vws-disk` with the issue's Sandbox under `keep_volume`.
The loader also refuses a `state_dir` whose workspaces it would lay out under `/vws/workspaces`, where every workspace is read as a virtual one:
`/vws` itself, or a `state_dir` under `/vws/workspaces`.
Another `state_dir` under `/vws`, such as `/vws/legion`, loads.

## The pod

A virtual-mode pod is the microVM issue pod of [Anatomy of a Sandbox pod](anatomy-of-a-sandbox-pod.md#anatomy-of-a-sandbox-pod), its template labelled `legion.dev/workspace: virtual`, with the differences below.
A launch that keeps a live pod reads that label for the workspace the pod was made with, never the configuration.

- The first init container is `vws`, a native sidecar (`restartPolicy: Always`) running `/opt/lattice/bin/vwsd pod --device /dev/vws-disk --run /vws/run --owner 1000:1000` with the repository's address on the git cache, the git cache's CA and the pod's GitHub lease ([The cache](#the-cache)), privileged as root.
  Its startup probe is `vwsd status --run /vws/run`, so the next container starts once vwsd answers, ready or not.

- `workspace-init` runs `provision --virtual`, with `--listing lazy` where the block's `listing` is `lazy`.

- The `roles` container works in `/legion`, its launcher is told `--workspace /vws/workspaces/<owner>/<repo>/<issue>`, and every role's `LEGION_WORKSPACE` is that path.

- Three volumes more: `vws`, a 16Mi memory `emptyDir` at `/vws` in all three containers, which holds vwsd's sockets and the workspaces' mount points; `vws-disk`, the raw block device vwsd works on, which the pod claims on the microVM storage class, of the block's `disk_size` (64Gi by default); and `git-cache-ca`, the git cache's CA from the provisioning Secret, at `/etc/git-cache/ca.crt` in the sidecar alone.

The image of a virtual-mode pod must hold vwsd at `/opt/lattice/bin/vwsd` and lattice's `jj`, whose `jj workspace add` takes `--working-copy`, first on `PATH`.
Legion's own worker image holds neither; a deployment's worker image copies both in.
The daemon's boot probe of a deployment that names the block runs `legion probe-image --virtual-workspace`, which refuses an image whose `jj workspace add --help` lists no `--working-copy`, so such an image fails the boot rather than every virtual pod's `workspace-init`.

## Paths

- Each workspace is at `/vws/workspaces/<owner>/<repo>/<issue key, lower-cased>`, and vwsd refuses to mount one anywhere else.

- The clone it belongs to is on the issue volume, at `/legion/repos/github.com/<owner>/<repo>`, filled from GitHub, with no git worktree entry for the workspace.
  It holds no blob, and every commit of the default branches and the issue's family of branches but the trees of only the commits the workspace reads:
  the provision fetches the defaults' heads and the issue branch's commits at depth one, then the issue's family of branches, its tasks' among them, with no tree (`issue-refs`), and then the commits behind the depth-one fetches with no tree (`commit-history`), since the release's read of the workspace's work walks every commit `origin`'s refs reach in Git and fails on a clone that lacks one.

- It takes its refs as a checkout's clone does: the default branches GitHub's HEAD and the recorded default name, working against the recorded one where GitHub still has it and else against GitHub's HEAD's, and each remote-tracking ref of the issue's family that GitHub deleted is taken away (`--prune`).

- The overlay's options are `lowerdir=…,upperdir=…,workdir=…,redirect_dir=on,metacopy=off,index=off`.

- Every file of the lower layer is owned by `1000:1000` and dated 2000-01-01 (946684800), and the kernel keeps its entries, attributes and misses for 24 hours.

- `/vws/commits/<40-hex commit>` is a read-only view of the lower layer's root, in which a lookup of a default-branch commit's id loads that commit's tree.

## The cache

A virtual-mode pod reads its repository from the git cache, stock git served over HTTPS (INFRA-4651), and from no repository cache:
none is made or waited for, and the pod is told none.
`runtime.kubernetes.sandbox.virtual.git_cache` is the git cache's base URL, `https://git-cache-serving.git-cache.svc.cluster.local` by default.
It is held to one character rule (`config.GitCacheAddress`), which `workspace-init` holds the pod's address to as well, so a base the loader takes is one the pod's init takes:
the scheme is `https://` in lowercase (another case, such as `HTTPS://`, is refused by design);
the host is letters, digits, `.` and `-`, with an optional `:port` of digits;
and the path is empty or `/`-separated segments of the unreserved characters `A-Z a-z 0-9 - . _ ~` alone.
So no `%` escape, `#`, `?`, `@`, empty segment or trailing `/` is taken.
The pod reads the repository at `<git_cache>/<owner>/<repo>`, exactly as `--repo` names it:

- The vws sidecar runs `vwsd pod` with `--git-cache <git_cache>`, `--git-cache-ca-file /etc/git-cache/ca.crt`, `--git-token-file /var/run/legion/provision/LEGION_PROVISION_TOKEN` and `--repo <owner>/<repo>`, and no other flag of the cache;
  vwsd builds the address from the first and the last, `<git_cache>/<owner>/<repo>`.
  The token file is the pod's provisioning token:
  the read-only token of the implement App's installation on the repository's owner, the one `workspace-init` already uses for a checkout.
  It reaches every repository of that installation, not `--repo` alone.
  In the pod, only `workspace-init` and the vws sidecar mount it, read-only; the `roles` container mounts no part of the provisioning Secret.
  vwsd reads the objects of the lower layer from the git cache with stock git.

- `workspace-init` reads it from `LEGION_GIT_CACHE_URL`, and the CA's file from `LEGION_GIT_CACHE_CA_FILE`.
  It fetches the default branch's commits from it with no tree and no blob, once a provision, where it must tell which commits are on the default branch, and runs `git merge-base --independent` over them;
  a checkout instead fetches the default branch from it (`git-cache-fetch`) before the delta from GitHub.
  `workspace-init --virtual` holds the address to the same rule, and its path must end with `/<owner>/<repo>`: `https://HOST[:PORT][/PATH]/<owner>/<repo>`.
  The rule leaves the host free, so a test's cache on a loopback address passes the same check.
  It refuses a pod told no git cache, and one told a repository cache (`LEGION_REPOSITORY_CACHE_URL`).

The git cache checks the pod's GitHub lease, `LEGION_PROVISION_TOKEN`, sent as HTTP Basic auth of `x-access-token`.
`workspace-init` sends the lease to the cache's address alone and follows no redirect from it (`stockgit.Remote.Env`), so a redirect cannot carry the lease to another host.

The pod's provisioning Secret holds the lease and, under `LEGION_GIT_CACHE_CA`, the CA the git cache's certificate chains to:
`ca.crt` of the `git-cache-client` ConfigMap in the runtime's namespace, which the git cache's deploy writes (lattice's `gitcache/deploy`).
Where the ConfigMap is missing or its `ca.crt` is not one PEM CA certificate, the launch fails, naming the ConfigMap, before it writes the pod's provisioning Secret or starts its pod, so no such pod starts trusting no CA or the system's.
It may already have made the issue's Sandbox, suspended.
The minute refresh copies it again, so a change of the ConfigMap reaches each live pod; a ConfigMap the refresh cannot read leaves the CA the Secret holds.
The daemon's Role needs `get` on that ConfigMap.

Without `--virtual`, `workspace-init` reads no git cache: a checkout pod streams its repository cache as before.
The checkout's own clone from a git cache is INFRA-4651's design step 6.

## The two sockets

vwsd serves two unix sockets, mode 0666, framed as `lattice.vws.v1` (`packages/daemon/internal/vwsclient/vwsv1/vws.proto`):

- `/vws/run/admin/admin.sock` answers `status`, `mount`, `unmount` and `move_base`, for `workspace-init` and the launcher.
  Every process of the pod runs as the one uid, so vwsd cannot tell a role from them by its peer.
  So every mount namespace built from a virtual-mode pod's cover has an empty read-only filesystem over `/vws/run/admin`, where nothing in it can take it away: each role's, which role-init builds, and each launcher child's that runs a tool over role-written files, the workspace read, the git lock sweep's pack and the trimmer's deleter (`RoleCover.AdminDir`, `hideAdminSocket`, `internal/launcher/roleinit_linux.go`).
  A program a role's jj or git configuration names, which the launcher's read can run, so reaches no admin socket either.
  vwsd makes `/vws/run/admin` once and makes only the socket again when it restarts, so the cover holds across a restart; a cover over the socket file would go with the file.

- `/vws/run/record.sock` answers `changes`, which jj's `vws` working copy reads a workspace's upper layer through, and `mount_task_copy` and `unmount_task_copy`, which the shim uses for task working copies.
  It stays reachable from every role.

Each call names the session that makes it.
The shim tells the agent the session id it starts Oh My Pi with as `LEGION_SESSION_ID`: the id of `--session-id` or `--resume`, or the id a resumed session file's name holds.
Where the launch names no session, the shim of a virtual-mode pod chooses one and starts Oh My Pi with `--session-id <id>`; the image probe holds a virtual deployment's Oh My Pi to that flag (`legion probe-image --virtual-workspace`).

## When vwsd cannot mount

An issue volume that holds the issue's checkout, a sidecar that is not ready, an issue branch with no one fork point, or a mount vwsd refuses gives the pod a checkout instead.
A checkout on the volume may hold edits no jj command has snapshotted, which its own working copy alone holds, so the pod keeps it rather than forget its jj workspace.
`workspace-init` logs `virtual workspace unavailable (<reason>); checking out`, checks the issue out at `/legion/workspaces/<owner>/<repo>/<issue>`, makes the virtual workspace's path a symbolic link to that checkout, and logs `virtual-miss reason=<reason>`.
A clone an earlier virtual provision left with a shallow boundary, one that stopped before `commit-history`, is made whole by the checkout's fetch, with no blob.
Before it makes the checkout, it readies the virtual path: a directory an earlier attempt of the same pod left there, one that is no mount and holds nothing or the issue's own workspace of the clone, is taken away; one that is still vwsd's mount, or cannot be read, is refused before any checkout is made, so the next attempt, once vwsd answers, goes virtual; anything else at the path is refused and left as it is.
The roles then work in the checkout through the link.
A retry on a clone an earlier attempt left takes the refs a first provision takes: the default branches' local heads and `origin/HEAD` are set again, and the issue's family of branches is fetched and pruned before jj imports a ref or the workspace is registered.

The workspace guards refuse every symbolic link in the workspace layout (`workspace.GuardJJ`).
So the launcher's read of unpushed work and its git lock sweep follow exactly that one link: a virtual workspace that is a link to the checkout of the same repository and issue on the issue volume is guarded and swept as that checkout (`fallbackCheckout`, `internal/launcher/virtual.go`).
The read still runs jj on the virtual workspace's own path, since the shim makes each task's working copy beside the workspace its role was told.
A link there to anywhere else is refused by the guards, and the daemon keeps the pod, as for any read that cannot be made.

## Task working copies

A task's virtual working copy is beside the issue's, at `/vws/workspaces/<owner>/<repo>/<issue>.<part>`.
The part includes a later give's number, such as `plan-1.2`, so two gives never share a mount or a save workspace.
The clone stays on the issue volume.
The shim fetches the task branch, resolves the clone's trunk in jj, and finds their unique fork point with Git's complete ancestry, since jj may still hold the shallow boundaries it first imported.
It asks `record.sock` to mount that commit through `mount_task_copy`, and registers a non-colocated jj `vws` working copy over it.
No full checkout or git worktree entry is made.
After a mount restores a retained upper, the shim inspects its `.jj` before choosing registration or adoption.
A task the clone still registers keeps that registration and its local edits.
If the shim is interrupted after mounting but before registration, it can repeat the request for the same part and commit on the record socket.
The sidecar returns the existing mount and the shim registers the workspace without unmounting it or calling the admin socket.
A retained upper whose stored base differs from the newly computed fork is also refused by the sidecar, not moved or discarded.

A virtual role's mount namespace is a recursive slave of the container's mounts.
A task mount made after roles start reaches those roles, while a mount made by a role reaches neither the container nor another role.
The cache trimmer's deleter keeps its mounts private in both workspace modes.
Removing a task first calls `unmount_task_copy`; a busy mount is left registered and its files are not removed.
Checkout task copies keep their ordinary checkout and removal path.

## File monitor

A virtual workspace runs no file monitor.
`workspace-init provision --virtual` skips step `jj-fsmonitor` and writes no `fsmonitor.backend`, also where it checks the issue out instead (`cmd/legion/workspace_init.go`).
The pod's launcher serves no watchman: where the workspace it was told is under `/vws/workspaces`, it writes `launcher: watchman: off reason=the workspace "<dir>" is a virtual workspace, whose working copy runs no file monitor` and tells no role `WATCHMAN_SOCK` (`serveWatchman`, `internal/launcher/watchman.go`).
A crawl would walk the tree through vwsd's mount, and the `vws` working copy reads only the paths it was told changed, so watchman ([Watchman in the pod](watchman-in-the-pod.md)) runs in checkout pods alone.

## Following main

A virtual pod's launcher polls vwsd's `Status` every 60 seconds.
When the issue workspace's upper layer holds at least 10,000 entries, the launcher queries the fork point without snapshotting.
It asks the daemon for a `workspace_move_window` only when that fork point differs from the mounted base.
Below that threshold, jj follows main by writing changed paths into the existing upper layer.
A checkout fallback and a vwsd mount in `CHECKOUT` mode ask for no move.

The daemon grants `workspace_move` only when no role of the pod is in a turn, sending a prompt, or waiting for an acknowledged prompt to start its turn.
It holds every role's next decision until the launcher reports `workspace_moved`.
New claims of that issue are refused during the boundary; an unanswered launcher holds no project-wide supervisor lock, so other issues can still be admitted.
The launcher ends every role generation, giving each its full stop grace, before it runs `jj status` and then `jj workspace vws-status --json`.
If `fork_point` equals `base_commit`, the base stays as it is.
Otherwise, the launcher lists jj's submodule and conflict paths in both the current tree and the mounted base, and checks the workspace entries the sidecar would discard.
It refuses the move if those entries contain invalid UTF-8, nested `.jj` or `.git`, a populated submodule or conflict directory, or anything it cannot inspect.
The launcher does not follow symbolic links or check inside directories the sidecar will carry whole.
The inspection adds work proportional to the unchecked part of the tree; it refuses the move if the time budget expires.
After inspection, the launcher asks vwsd to move the workspace to `fork_point` with the untracked and ignored paths jj names in `carry`, and runs `jj workspace update-base --base <fork_point>` as uid 1000.
Use a worker image whose vwsd preserves the workspace root's `.jj` and `.git` even when the launcher sends no carry paths.
Every jj command runs behind the same secret and admin-socket covers as a role.

A successful move writes `launcher: workspace moved to <commit> in <s>s (<n> carried)` and reports the commit, duration and carried count in `workspace_moved`.
The daemon resumes the roles after that report, including when the base was already the fork point or vwsd refused the move with `BUSY`.
After a retryable refusal or a move that found no base change inside the window, the launcher waits at least five minutes before requesting another window.
The launcher skips the move when a stale grant arrives during that delay, but the daemon can still relaunch the roles when it processes the completion.
A `BUSY` refusal leaves the mount unchanged.
For a held mount, the launcher logs the workspace and `holder identity unavailable (other process namespace)` with the sidecar diagnostic.
The kernel reports `EBUSY` without a PID or session, and the holder can be outside the sidecar's process namespace.
If the move's outcome is unknown, or the lower layer moved but jj could not update its base, the launcher refuses new starts rather than run roles against an inconsistent workspace.
Its log names that failure; the pod needs replacement to recover.
An older daemon that advertises no move-window support is sent no move request.

## The warm pool

`runtime.kubernetes.sandbox.virtual.warm_pool` (`owner/name: N`) has the daemon keep N pods of each repository it names started with no issue, so a new issue's first answer waits on no pod's placement and start.
The loader refuses a repository the block's `repositories` does not name, a count below 1, and a repository named twice in any case.

A warm pod is the virtual-mode pod of [The pod](#the-pod) for its repository, with these differences:

- Its Sandbox and pod are named `pool-<project>-<owner>-<name>-<8 hex>-<index>`: every project's daemon shares the namespace, and the hash of the repository's lowercased name keeps two repositories whose slugs coincide apart.

- Its Sandbox, pod template and pod carry `legion.dev/pool: guest` and the project's label, and no tree or issue label; its Sandbox carries the repository under `legion.dev/pool-repository`.

- It runs the `vws` sidecar and no `workspace-init`, and its launcher runs `legion launcher --pool` with no `--workspace`.

- It projects no issue's Secret.
  Its one Secret is its own pool token, which names the pod and no issue, mounted under the roles directory.
  Each role's launcher token and gh files are memory volumes the launcher writes; role-init binds each role's gh directory read-only in that role's namespace, so a role reads its gh files and writes none, as over a Secret volume.
  The provisioning token and the git cache's CA are in `store-token`, a 1Mi memory volume the `vws` sidecar mounts read-only at both of the directories vwsd reads them from, and the roles container mounts under the roles directory, which role-init covers in every role's namespace, so no role reads it.

The daemon keeps the pool every 15 seconds and at once after each adoption: it deletes a warm pod whose repository has no pool, that a make which did not finish left Suspended, whose template is not the one a warm pod is built from now, whose pod has ended, or that is one more than its repository's count, and makes one for each its repository lacks.

A new issue adopts a warm pod where its pod would mount a virtual workspace, it keeps no volume, its plan adds no slot, its key fits a label value whole, and it has no Sandbox of its own yet.
The daemon takes a ready warm pod's launch turn and:

1. Patches `legion.dev/issue` onto the warm pod's Sandbox and its pod template in one JSON patch fenced to the object it read, then onto the running pod, and changes nothing else in either patch.
   The namespace's admission policy of the issue label admits exactly such a write, and only from the project's own daemon.

2. Writes the issue's tree label onto the Sandbox in a patch of its own, which names no issue label.

3. Writes the pod's provisioning Secret and each role's Secret, as for any new issue pod, and records the issue, its repository, default branch, workspace and the workspace-init command on the provisioning Secret.

4. Writes the gateway-class mark the issue's record asks for onto the warm pod's template, in a patch that names no issue label, as a launch that builds its pod does; Agent Sandbox copies it onto the pod.

5. Sends the pod's launcher `launcher_adopt` on the pool connection with those secrets.
   The launcher writes them, runs `workspace-init provision --virtual` as its child, answers, and only then starts its roles, each of which says hello with the launcher token it was given.
   The provision runs within the bound the daemon gives an issue pod's workspace-init (`workspace.ProvisionBound`); one that runs past it is stopped with its process group, and the adoption is refused.

The launcher refuses an adoption of another issue, writing nothing.
The daemon sends the adoption again whenever it rewrites one of those Secrets: at a role's launch and at the minute refresh of the GitHub tokens.

From its adoption on, the warm pod is the issue's pod: every launch of the issue's roles, the update round, the idle release and the close find it through its issue label.
The release deletes it as it deletes an issue's own Sandbox, so it never returns to the pool.
A launch that cannot complete an adoption replaces the pod with an issue pod of its own shape in the same Sandbox.

## Turning it off

Take the issue, or its repository, out of `runtime.kubernetes.sandbox.virtual`.
The issue's next pod checks its workspace out; a live pod keeps the shape it was made with.
Take a repository out of `warm_pool` to stop its warm pods: the next pass of the pool deletes every one no issue has adopted, and an adopted one stays its issue's pod.
