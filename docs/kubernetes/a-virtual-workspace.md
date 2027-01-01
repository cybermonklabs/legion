# A virtual workspace

`runtime.kubernetes.sandbox.virtual` selects issues or repositories whose microVM pods mount virtual workspaces instead of checkouts.
vwsd, the pod's `vws` sidecar, mounts one commit of the default branch, the issue's fork point, as a lower layer under an overlay, and jj's `vws` working copy writes into the overlay only what the issue's commit changes from that commit.
A new issue writes no file, and no checkout walks the repository's tree.
See `deploy/kubernetes/daemon/legion.yaml.example` for the block's keys.

A project can set both `virtual` and `microvm.keep_volume: true`.
A virtual pod does not keep a volume:
its unsnapshotted edits are on `vws-disk`, which is deleted with the pod.
Ordinary microVM pods still keep their volumes, except a new Sandbox that `keep_volume_limit` refuses a kept claim ([A kept volume on a microVM pod](a-kept-volume-on-a-microvm-pod.md#a-kept-volume-on-a-microvm-pod)).
An issue that leaves virtual mode gets a new Sandbox at its next pod, counted against that limit like a new issue:
it keeps a volume if the count leaves room, and gets a pod-owned disk if not.
Changing the selector does not change a live pod.
The selector applies to its next pod, except when the issue already has a kept checkout volume and `keep_volume` is still true.
The next pod then uses that checkout and its claim; selecting the issue does not delete or abandon the claim.
An issue admitted under `codex_issues` keeps its native checkout volume even when its repository is in `virtual.repositories` and `keep_volume` is false, and the loader refuses an issue named in both `codex_issues` and `virtual.issues`.
The pod's launcher runs no agent program in a virtual workspace so far, so the loader refuses `acp_roles` beside a `virtual` block that names issues or repositories.
Use an issue without a kept checkout volume to try virtual mode without risking existing work.

The loader refuses a `state_dir` whose workspaces it would lay out under `/vws/workspaces`, where every workspace is read as a virtual one:
`/vws` itself, or a `state_dir` under `/vws/workspaces`.
Another `state_dir` under `/vws`, such as `/vws/legion`, loads.

## The pod

A virtual-mode pod is the microVM issue pod of [Anatomy of a Sandbox pod](anatomy-of-a-sandbox-pod.md#anatomy-of-a-sandbox-pod), its template labelled `legion.dev/workspace: virtual`, with the differences below.
A launch that keeps a live pod reads that label for the workspace the pod was made with, never the configuration.

- The first init container is `vws`, a native sidecar (`restartPolicy: Always`) running `/opt/lattice/bin/vwsd pod --device /dev/vws-disk --run /vws/run --owner 1000:1000` with the repository's address on the git cache, the git cache's CA and the pod's GitHub lease ([The cache](#the-cache)), privileged as root.
  Its startup probe is `vwsd status --run /vws/run`, so the next container starts once vwsd answers, ready or not.
  The daemon's boot probe runs as user ID 1000, so `/opt/lattice/bin/vwsd` must also be executable by that user.

- `workspace-init` runs `provision --virtual`, with `--listing lazy` where the block's `listing` is `lazy`.

- The `roles` container works in `/legion`, its launcher is told `--workspace /vws/workspaces/<owner>/<repo>/<issue>`, and every role's `LEGION_WORKSPACE` is that path.

- Three volumes more: `vws`, a 16Mi memory `emptyDir` at `/vws` in all three containers, which holds vwsd's sockets and the workspaces' mount points; `vws-disk`, the raw block device vwsd works on, which the pod claims on the microVM storage class, of the block's `disk_size` (64Gi by default); and `git-cache-ca`, the git cache's CA from the provisioning Secret, at `/etc/git-cache/ca.crt` in the sidecar alone.

The image of a virtual-mode pod must hold vwsd at `/opt/lattice/bin/vwsd` and lattice's `jj`, whose `jj workspace add` takes `--working-copy`, first on `PATH`.
Legion's own worker image holds neither; a deployment's worker image copies both in.
The daemon's boot probe passes `--virtual-workspace` to this image's `legion probe-image`.
It requires `/opt/lattice/bin/vwsd` to be a regular executable file that runs successfully, `jj workspace add --help` to list `--working-copy`, and Oh My Pi to accept `--session-id`.
The daemon requires one success record in the probe container's log stream returned by Kubernetes.
The same record must contain the ordered check results, `vwsd=runnable` and the trailing numeric daemon contract.
The daemon retries when vwsd uses up the command's budget or when it cannot finish reading the returned stream within 1 MiB.

## Paths

- Each workspace is at `/vws/workspaces/<owner>/<repo>/<issue key, lower-cased>`, and vwsd refuses to mount one anywhere else.

- The clone it belongs to is on the issue volume, at `/legion/repos/github.com/<owner>/<repo>`, filled from GitHub, with no git worktree entry for the workspace.
  It holds no blob, and every commit of the default branches and the issue's family of branches but the trees of only the commits the workspace reads:
  the provision fetches the defaults' heads and the issue branch's commits at depth one, then the issue's family of branches, its tasks' among them, with no tree (`issue-refs`), and then the commits behind the depth-one fetches with no tree (`commit-history`), since a read of the workspace's work (`workspace.ReadWork`) walks every commit `origin`'s refs reach in Git and fails on a clone that lacks one.

- The provision's fetches name the repository by its URL, and so does the fetch of a checkout on such a clone.
  For a fetch with a filter git registers the URL as a promisor remote, and it would write the URL into the clone's configuration as a remote with no URL of its own, in which `legion gh` can read no repository.
  So each of these fetches tells git on its command line that the URL is a promisor already.
  The command line's settings do not stay in the configuration, so each fetch by URL into a partial clone names its own filter: without one, git fetches the content of every file the branch gained.

- It takes its refs as a checkout's clone does: the default branches GitHub's HEAD and the recorded default name, working against the recorded one where GitHub still has it and else against GitHub's HEAD's, and each remote-tracking ref of the issue's family that GitHub deleted is taken away (`--prune`).

- The overlay's options are `lowerdir=…,upperdir=…,workdir=…,redirect_dir=on,metacopy=off,index=off`.

- Every file of the lower layer is owned by `1000:1000` and dated 2000-01-01 (946684800), and the kernel keeps its entries, attributes and misses for 24 hours.

- `/vws/commits/<40-hex commit>` is a read-only view of the lower layer's root, in which a lookup of a default-branch commit's id loads that commit's tree.

The daemon requires `LEGION_VIRTUAL_METADATA_DENIAL_LABEL` when its configuration selects virtual workspaces.
Set it to the qualified Kubernetes label key your admission and network policies use to deny virtual pods access to the node's metadata server, such as `example.org/metadata`.
Legion sets the label to `denied`.

## The cache

A virtual-mode pod reads its repository from the git cache, stock git served over HTTPS, and from no repository cache:
none is made or waited for, and the pod is told none.
Set `runtime.kubernetes.sandbox.virtual.git_cache` to your Git cache's HTTPS base URL when `issues` or `repositories` is nonempty.
It is held to one character rule (`config.GitCacheAddress`), which `workspace-init` holds the pod's address to as well, so a base the loader takes is one the pod's init takes:
the scheme is `https://` in lowercase (another case, such as `HTTPS://`, is refused by design);
the host is letters, digits, `.` and `-`, with an optional `:port` from 1 to 65535;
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

## The two sockets

vwsd serves two unix sockets, mode 0666, framed as `lattice.vws.v1` (`packages/daemon/internal/vwsclient/vwsv1/vws.proto`):

- `/vws/run/admin/admin.sock` answers `status`, `mount`, `unmount` and `move_base`, for `workspace-init` and the launcher.
  Every process of the pod runs as the one uid, so vwsd cannot tell a role from them by its peer.
  So every mount namespace built from a virtual-mode pod's cover has an empty read-only filesystem over `/vws/run/admin`, where nothing in it can take it away: each role's, which role-init builds, and each launcher child's that runs a tool over role-written files, the workspace read, the git lock sweep's pack and the trimmer's deleter (`RoleCover.AdminDir`, `hideAdminSocket`, `internal/launcher/roleinit_linux.go`).
  A program a role's jj or git configuration names, which the launcher's read can run, so reaches no admin socket either.
  vwsd makes `/vws/run/admin` once and makes only the socket again when it restarts, so the cover holds across a restart; a cover over the socket file would go with the file.

- `/vws/run/record.sock` answers `changes`, which jj's `vws` working copy reads a workspace's upper layer through, and stays reachable from every role.

Each call names the session that makes it.
The shim tells the agent the session id it starts Oh My Pi with as `LEGION_SESSION_ID`: the id of `--session-id` or `--resume`, or, where that names a file, the id the launch resumes.
A launch that names a file and no id leaves the id to the file's name.
Where the launch names no session, the shim of a virtual-mode pod chooses one and starts Oh My Pi with `--session-id <id>`; the image probe holds a virtual deployment's Oh My Pi to that flag (`legion probe-image --virtual-workspace`).

## When vwsd cannot mount

An issue volume that holds the issue's checkout, a sidecar that is not ready, a SHA-256 origin, an issue branch with no one fork point, or a mount vwsd refuses gives the pod a checkout instead.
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
Locally created side heads still count as unpublished work in both workspace reads, the shim's and the launcher's, including after their creating operations are pruned; the all-head read of a paused disk still counts deleted fetched history.

The workspace guards refuse every symbolic link in the workspace layout (`workspace.GuardJJ`).
So the launcher's read of unpushed work and its git lock sweep follow exactly that one link: a virtual workspace that is a link to the checkout of the same repository and issue on the issue volume is guarded and swept as that checkout (`fallbackCheckout`, `internal/launcher/virtual.go`).
The read still runs jj on the virtual workspace's own path, since the shim makes each task's working copy beside the workspace its role was told.
A link there to anywhere else is refused by the guards, so the read fails.

## File monitor

A virtual workspace runs no file monitor.
`workspace-init provision --virtual` skips step `jj-fsmonitor` and writes no `fsmonitor.backend`, also where it checks the issue out instead (`cmd/legion/workspace_init.go`).
The pod's launcher serves no watchman: where the workspace it was told is under `/vws/workspaces`, it writes `launcher: watchman: off reason=the workspace "<dir>" is a virtual workspace, whose working copy runs no file monitor` and tells no role `WATCHMAN_SOCK` (`serveWatchman`, `internal/launcher/watchman.go`).
A crawl would walk the tree through vwsd's mount, and the `vws` working copy reads only the paths it was told changed, so watchman ([Watchman in the pod](watchman-in-the-pod.md)) runs in checkout pods alone.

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

From its adoption on, the warm pod is the issue's pod: every launch of the issue's roles, the update round and the close find it through its issue label.
The release deletes it as it deletes an issue's own Sandbox, so it never returns to the pool.
A launch that cannot complete an adoption replaces the pod with an issue pod of its own shape in the same Sandbox.

## Turning it off

Take the issue, or its repository, out of `runtime.kubernetes.sandbox.virtual`.
The issue's next pod checks its workspace out; a live pod keeps the shape it was made with.
Take a repository out of `warm_pool` to stop its warm pods: the next pass of the pool deletes every one no issue has adopted, and an adopted one stays its issue's pod.
