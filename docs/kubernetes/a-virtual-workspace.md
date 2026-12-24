# A virtual workspace

`runtime.kubernetes.sandbox.virtual` selects issues or repositories whose microVM pods mount virtual workspaces instead of checkouts.
vwsd, the pod's `vws` sidecar, mounts one commit of the default branch, the issue's fork point, as a lower layer under an overlay, and jj's `vws` working copy writes into the overlay only what the issue's commit changes from that commit.
A new issue writes no file, and no checkout walks the repository's tree.
See `deploy/kubernetes/daemon/legion.yaml.example` for the block's keys.

A project can set both `virtual` and `microvm.keep_volume: true`.
A virtual pod does not keep a volume:
its unsnapshotted edits are on `vws-disk`, which is deleted with the pod.
Ordinary microVM pods still keep their volumes.
Changing the selector does not change a live pod.
The selector applies to its next pod, except when the issue already has a kept checkout volume and `keep_volume` is still true.
The next pod then uses that checkout and its claim; selecting the issue does not delete or abandon the claim.
Use an issue without a kept checkout volume to try virtual mode without risking existing work.

The loader refuses a `state_dir` whose workspaces it would lay out under `/vws/workspaces`, where every workspace is read as a virtual one:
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

- `/vws/run/record.sock` answers `changes`, which jj's `vws` working copy reads a workspace's upper layer through, and stays reachable from every role.

Each call names the session that makes it.
The shim tells the agent the session id it starts Oh My Pi with as `LEGION_SESSION_ID`: the id of `--session-id` or `--resume`, or the id a resumed session file's name holds.
Where the launch names no session, the shim of a virtual-mode pod chooses one and starts Oh My Pi with `--session-id <id>`; the image probe holds a virtual deployment's Oh My Pi to that flag (`legion probe-image --virtual-workspace`).

## When vwsd cannot mount

An issue volume that holds the issue's checkout, a sidecar that is not ready, a repository whose objects are not SHA-1, an issue branch with no one fork point, or a mount vwsd refuses gives the pod a checkout instead.
A mount names its commit to vwsd in a SHA-1 commit's 20 bytes, so a SHA-256 repository takes the checkout, in its own format.
A checkout on the volume may hold edits no jj command has snapshotted, which its own working copy alone holds, so the pod keeps it rather than forget its jj workspace.
`workspace-init` logs `virtual workspace unavailable (<reason>); checking out`, checks the issue out at `/legion/workspaces/<owner>/<repo>/<issue>`, makes the virtual workspace's path a symbolic link to that checkout, and logs `virtual-miss reason=<reason>`.
A clone an earlier virtual provision left with a shallow boundary, one that stopped before `commit-history`, is made whole by the checkout's fetch, with no blob.
Before it makes the checkout, it readies the virtual path: a directory an earlier attempt of the same pod left there, one that is no mount and holds nothing or the issue's own workspace of the clone, is taken away; one that is still vwsd's mount, or cannot be read, is refused before any checkout is made, so the next attempt, once vwsd answers, goes virtual; anything else at the path is refused and left as it is.
The roles then work in the checkout through the link.
A retry on a clone an earlier attempt left takes the refs a first provision takes: the default branches' local heads and `origin/HEAD` are set again, and the issue's family of branches is fetched and pruned before jj imports a ref or the workspace is registered.
If no local issue bookmark or origin branch exists, a fresh workspace starts at the default branch without creating an issue bookmark; retrying an already registered workspace creates none either.
A registered workspace whose creation record was interrupted keeps its working copy and receives the missing record.
A partial `.jj` directory with no registration in the shared clone is removed before registering the workspace again.
A branch deleted before the first registration does not become the retry's start or unpublished work: commits proven to have come from origin in the clone's initial Git import remain recoverable in the clone, but the ordinary workspace read leaves them out.
Initial-import attribution also requires the recorded `jj git init --colocate` command, since pruning operation history can give a later import the same parent shape.
Without that provenance, the ordinary read conservatively counts the retained commits as work.
Locally created side heads still count as unpublished work in both release reads, including after their creating operations are pruned; the all-head read of a paused disk still counts deleted fetched history.

The workspace guards refuse every symbolic link in the workspace layout (`workspace.GuardJJ`).
So the launcher's read of unpushed work and its git lock sweep follow exactly that one link: a virtual workspace that is a link to the checkout of the same repository and issue on the issue volume is guarded and swept as that checkout (`fallbackCheckout`, `internal/launcher/virtual.go`).
The read still runs jj on the virtual workspace's own path, since the shim makes each task's working copy beside the workspace its role was told.
A link there to anywhere else is refused by the guards, and the daemon keeps the pod, as for any read that cannot be made.

## File monitor

A virtual workspace runs no file monitor.
`workspace-init provision --virtual` skips step `jj-fsmonitor` and writes no `fsmonitor.backend`, also where it checks the issue out instead (`cmd/legion/workspace_init.go`).
The pod's launcher serves no watchman: where the workspace it was told is under `/vws/workspaces`, it writes `launcher: watchman: off reason=the workspace "<dir>" is a virtual workspace, whose working copy runs no file monitor` and tells no role `WATCHMAN_SOCK` (`serveWatchman`, `internal/launcher/watchman.go`).
A crawl would walk the tree through vwsd's mount, and the `vws` working copy reads only the paths it was told changed, so watchman ([Watchman in the pod](watchman-in-the-pod.md)) runs in checkout pods alone.

## Turning it off

Take the issue, or its repository, out of `runtime.kubernetes.sandbox.virtual`.
The issue's next pod checks its workspace out; a live pod keeps the shape it was made with.
