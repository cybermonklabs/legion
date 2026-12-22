# Trust model: the provisioning token

The provisioning token is the implement App's installation token narrowed to reading — contents, metadata, pull requests, issues, Actions, checks, commit statuses and attestations at read (`readPermissions`, `internal/appauth/permissions.go`, and `ReadToken`, `internal/appauth/appauth.go`) — nothing a clone, a fetch or a repository cache could write with.
It is minted naming the one repository the pod fetches (`implementTokens`, `internal/daemon/kubernetes.go`), so it reaches that repository alone, and a plant that reaches it reads that repository; what it still cannot do there is push, open or merge a pull request, or change the repository or its settings.
The narrowing makes that risk smaller and does not end it.
Every agent of an issue can write the issue's volume
— its own issue's alone, since no other issue's pod mounts it:
the clone's hooks, its git and jj configuration (a legacy `.jj/workspace-config.toml`, which jj would migrate into what it reads, included), its remote URL, its `http.proxy`.
`workspace-init` holds the token and runs git and jj in that clone: on a new ephemeral volume before any role of the issue exists, and on a kept volume, or when the kubelet runs the pod's init container again after the pod's sandbox was lost, after the issue's agents have run.
Its pins hold whatever the clone's configuration says: no hook runs, no git maintenance starts, git reaches a remote over https alone, and no jj configuration an agent writes reaches it (below).
The clone's other git configuration, an `http.proxy` among it, applies to its fetch from GitHub, so a plant there can see the token.
Keeping the provisioning token from the issue's own agents is not one of Legion's goals: the token reads what the implement App's own lease, which the issue's implement roles hold, already reads and writes.
A review role holds the review App's lease alone, so a plant a review role makes reaches a lease that role does not otherwise hold, as the cross-role plants below do.

The daemon mints it with `ReadToken` (`implementTokens`, `internal/daemon/kubernetes.go`), and the three places that mint one — an issue pod's provisioning as the daemon makes the pod (`issuePod.provision`), the gh refresher's minute and the repository cache's Secret — share that one source.
An installation that refuses the reading lease — GitHub answers 422 to a token request for a permission the installation is not granted, and mints nothing rather than leaving it out; the permissions the request names are what the installation was granted a moment before, so a refusal here is a grant that changed between the two calls — fails the mint, in key mode as in token mode, and no wider token is minted in its place.
The failure shows as the launch's `mint the provisioning token for <owner>/<repo>` and the refresher's `sandbox runtime: provisioning token mint failed`, as it does below for a command that releases no token.
An installation that has not been granted issues, Actions, checks, commit statuses or attestations needs no second call: the mint reads what the installation is granted and asks for that alone, so the permission is left out of the request rather than refused with it (`exchangeGranted`, `internal/appauth/permissions.go`).
A deployment whose Apps are configured by `token_command` (docs/deployment.md, "The `legion-implementer` and `legion-reviewer` Apps") asks GitHub for no token itself:
`ReadToken` asks the command for its read-only release (`LEGION_GITHUB_READ_ONLY=1`, which the command maps onto the role's read profile) and takes what that release holds, be it narrower or wider than the read set it asks for with a key, and no wider token is asked for in its place.
Such a command must therefore release a read-only token for every owner it serves, so the read profile names every account the write profile names: an owner it releases none for fails every launch that makes an issue pod on that owner, at the provisioning mint (`mint the provisioning token for <owner>/<repo>`), and the refresher logs `sandbox runtime: provisioning token mint failed` for that repository each minute.

The Go coordinator's pods (`packages/daemon`) provision with one init container:

- **`workspace-init`** mounts the provisioning Secret read-only, an in-memory `TMPDIR`, the issue
  volume at `/legion` and the config home.
  It runs `legion workspace-init provision --issue <KEY> --repo <owner>/<repo>
  --default-branch <name> --root /legion --credential-helper '!legion git-credential'`.
  No role mounts its Secret or reads the provisioning token.

  Where the repository cache is ready and its `/healthz` says `defaultBranchOnly: true`, the
  container presents the cache token for `/packs` and `/tar`, fills the new clone's `.git` with the
  verified refs and packs from the cache's bucket or, where that attempt fails, from `/tar`, and
  fetches its narrow delta from GitHub with `--no-tags`.
  With no cache it builds the clone from that GitHub fetch alone.
  It writes the clone in a temporary sibling, configures its default-branch and issue-branch
  refspecs, runs the colocated jj setup, then renames the completed clone into place and disables
  Git's automatic maintenance in it.
  A retry finds an existing clone and fetches its delta instead.

  The container reads the provisioning token for its GitHub transfer and the cache's bearer token for the cache, and the gh refresher updates each live pod's provisioning Secret to the current lease and to the token the cache's own Secret holds.
  A failed provision is retried only by the kubelet's three-restart grace.
  Provisioning runs no hook and starts no git maintenance, whatever the clone's configuration says, and the clone's other git configuration applies to its fetch, as above.
  Git reads the one-shot helper only for GitHub.
  Provisioning clears helpers from configuration files before applying the container's numbered Git settings, which may install their own helper for an operator-supplied route.
  A helper from the clone, user or system configuration does not receive the provisioning token.

- Every other provisioning command is bounded by `workspace.CommandTimeout` (5 minutes, fixed), the commands that hold a bound of their own excepted — `workspace.CommandTimeout` names them where it is declared (`internal/workspace/config.go`), and the `workspace-init` bullet in [Anatomy of a Sandbox pod](anatomy-of-a-sandbox-pod.md#anatomy-of-a-sandbox-pod) states each one that runs there — but a transfer's duration follows the repository's size and the network's speed, not a fixed step in provisioning:
  once the fetch may start — at once, or once the repository cache is ready, after a wait of at most 130 minutes, which covers the cache's own first clone
  — the attempt on the cache's bucket runs under `workspace.BucketFetchTimeout` (15 minutes) for all of it, the verification of what the cache's `/tar` streamed, when that attempt failed, under one `workspace.FetchTimeout` (30 minutes), and every attempt of the transfer from GitHub and its reads of GitHub's `HEAD` under another, each given what remains of its own, so the fetch's waits, transfers and checks end within `workspace.FetchBudget` (205 minutes).
  A transfer that fails transiently is run again:
  git's fatal exit (128) with a cause line
  — `RPC failed; …` for a request of the transfer, `unable to access '…': …` for the first request
  — naming 408, 429 or a 5xx, or a connection that could not be made or broke (connect, DNS, reset, timeout, empty reply, a transfer cut short, an HTTP/2 stream reset, a TLS session closed);
  or, with no cause line, a pack stream that ended early.
  Each retry logs the attempt's error on stdout as one line, a URL's query removed, a URL whose authority carries userinfo shown as its scheme and `[a URL with credentials]`, and the token anywhere else replaced by `***`, and waits 5 s, 15 s, 30 s, then a minute:
  four retries at most, so a transfer still failing after the fourth fails the fetch.
  No retry starts past the bound.
  Any other failure — a token refused, a repository not found or not granted, a certificate that does not verify, a curl error the list does not name
  — fails the fetch at once (`transientCloneFailure`, `internal/workspace/fetch.go`).
  The launch waits for the pod's launchers while any init container runs, up to `sandbox.Runtime.ProvisionBound` (295 minutes) plus its boot timeout from when it first sees one running ([Liveness rules](liveness-rules.md#liveness-rules)), so the fetch, its wait and retries included, spends no launch failure; a repository cache that cannot serve a new disk's fill (seen failing, or starting past 10 minutes, since before the fill's attempt began) gives the pod no more time, and the launch fails at its boot timeout.
  After a fetch that ran its whole budget, the clone's 30 minutes and the issue's checkout's hour are what is left of the sum, and `workspace-init`'s other commands come out of that hour and the boot timeout beyond it.

- The fetch reads the token from its file anew as every transfer attempt from GitHub starts, taking the file as it stands then, and the gh refresher's minute brings every live issue pod's provisioning Secret to the implement App's current lease (`refreshProvisioningToken`, `internal/runtime/sandbox/ghcredential.go`), Pending or Running, whatever its fetch has already done, and the cache's token beside it to the cache's own ([The repository cache](the-repository-cache.md#the-repository-cache)), logging `sandbox
  runtime: provisioning token refreshed` for a new lease; the daemon re-mints a lease once less than 20 minutes of it remain (`internal/appauth/appauth.go`) and the kubelet rewrites the projected file within its sync period, so a delta after a long wait on the repository cache, or a retry late in a long fetch, presents a token that is still good.
  A pod whose fetch has finished is refreshed for the same reason: a pod's init containers can run again at any point in its life — the kubelet runs them afresh whenever it rebuilds the pod's sandbox, after a node event or a kill of another container, while a relaunch that replaces the pod provisions it anew (`relaunch`) — and that fetch reads the token's file as it stands then, so a Secret left at the pod's boot token would hand it one GitHub expired an hour after the pod started.
  The lease is minted once for each repository a tick, however many of its pods the walk holds; a repository whose mint fails is logged once (`sandbox runtime: provisioning token mint failed`), and its pods' lease is left to the next tick, where minting is tried again, while their cache token still follows the cache on this tick ([The repository cache](the-repository-cache.md#the-repository-cache)).

`packages/daemon/internal/runtime/sandbox/boundary_test.go` runs `workspace-init` exactly as the manifest states it, on an ephemeral volume and on a kept one.

No jj configuration an agent writes ahead of a command reaches provisioning's jj either:
jj 0.38 and later keep a repository's and a workspace's configuration in the config home (the pod's own, in-memory and empty at every start), and the one way a file on the volume becomes jj configuration, jj migrating a legacy `.jj/workspace-config.toml` or `.jj/repo/config.toml` that has no id file beside it, is closed by removing that file before each jj command provisioning runs (`disarmLegacyConfig`, `internal/workspace/config.go`).
Every jj command run in a workspace names it with `-R`, so jj never walks up to an ancestor's `.jj`, and a jj command is refused when the `.jj` it would open, or the clone's `.jj` or `.jj/repo`, is a symlink or anything but a real directory;
when any directory of the layout between the root (`/legion` in a pod, the state directory under tmux, which itself may be one) and a workspace or the clone (`repos/<host>/<owner>/<name>`, `workspaces/<owner>/<name>/<issue>`) is a symlink, which the refusal names;
when it runs in a workspace that has no `.jj`;
and when the workspace's `.jj/repo` names any other directory, followed through symlinks and `..` as jj itself follows it, is neither a directory nor a regular file, is a symlink to a regular file, or is a file larger than 4,096 bytes (`guardWorkspace`, the same file).
The worker image's jj is 0.46; on the tmux runtime, which runs the host's jj through the same code, the daemon refuses to start with a jj older than 0.44 (`resolveTools`, naming `LEGION_JJ_PATH`), which also keeps out every jj before 0.38, whose `.jj/repo/config.toml` is the repository's live configuration.

The rules above concern the provisioning token alone.
Since LEGION-631 each role holds its own App's tokens in the gh bundle its `LEGION_GH_OWNERS_DIR` names, which only its own namespaces bind ([Anatomy of a Sandbox pod](anatomy-of-a-sandbox-pod.md#anatomy-of-a-sandbox-pod)):
an implement role (the implementer, the merger, each role of `roles` whose `github_app` is `implement` and that the issue's plan does not define, and each role of the issue's plan of the type implementation) holds the implement App's tokens, and a review role (every other role, among them the architect, planner, tester, reviewer, each other role of `roles` and each role of the issue's plan of another type or of none) the review App's.
Every directory of the bundle holds a lease of its owner's installation at the role's own permissions, the implement App's write set or the review App's review set.
It reaches every repository that installation holds.
No directory holds a reading lease of another owner.
The provisioning token is the implement App's token on the issue owner's installation narrowed to reading.
That is what makes it and an implement role's own token two different leases.
No review role holds the implement App's token, and no implement role the review App's (the review App cannot resolve a review thread on the implementer's pull request, so the reviewer names the bot threads it accepted to the implementer, which resolves them with its own `gh`; the daemon serves no thread route).
That split keeps each role's tokens out of a sibling's own reads.
It is not a boundary against code an agent of the same issue plants:
each role's `gh`, `git`, jj, Oh My Pi and tools run on the issue's volume, with whatever an agent of the issue planted there, and the plant runs with the credentials of the role that runs it.
The implementer can plant a git filter driver, a test or a script that the tester or the reviewer runs, a jj setting, an Oh My Pi extension in the workspace's `.omp/`, a module in a cache the roles share, or an `http.proxy` that receives the review role's token, and then act as the review App;
a review role can act as the implement App the same ways.
The full list is in [Anatomy of a Sandbox pod](anatomy-of-a-sandbox-pod.md#anatomy-of-a-sandbox-pod), under the git pins.
So an approval posted as the review App says that a process holding the review App's token posted it, which code from any role of the issue can be;
it does not prove that the reviewer's agent decided it.
The same holds for a push or a pull request as the implement App.
A repository that needs a person's approval sets that in its own branch protection, whose approval rules Legion neither reads nor writes.

On the **tmux** runtime there is no such boundary.
With no `runtime.tmux.pane_user`, panes run under the daemon's uid and can read its 0600 credential files; under a pane user, the boot refuses to start while that user can read one of the daemon's keys (`docs/deployment.md`, "Running panes as their own user").
Either way the credentialed clone and fetch run in the host's shared clone itself, the one every issue workspace of the daemon is a `jj workspace` of; under a pane user they run in a helper of that user's, the user every pane runs as.
Provisioning's pins there — no git hook (`core.hooksPath=/dev/null`), the git the daemon resolved at boot as jj's `git.executable-path`, `GIT_ALLOW_PROTOCOL=https`, no working-copy snapshot in the credentialed fetch, the one-shot credential scoped to `https://github.com` with no askpass, and `GIT_CONFIG_PARAMETERS` unset — are defence, not a boundary.
They hold the settings they name; they do not stop every program the shared clone's own git or jj configuration can name.
One example of what they leave open: a tree-written `http.proxy` with `http.sslVerify=false` still sees the token on its way to github.com.
