# A kept volume on a microVM pod

`runtime.kubernetes.sandbox.microvm.keep_volume` lets a native checkout volume outlive its microVM issue pod.
Its default is `false`.
An issue admitted under `codex_issues` keeps its volume from its first role launch, independently of `keep_volume` ([Implementer on Codex](../deployment.md#implementer-on-codex)).
Other issues with `keep_volume: false` or no key have the disk that [The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod) describes.
The loader refuses a value that is not a boolean: `runtime.kubernetes.sandbox.microvm.keep_volume must be true or false`.
`legion config reference --json` prints the key, and `legion state --json` shows it as `keep_volume` in the `microvm` block of `settings.runtime.kubernetes.sandbox`.

```yaml
runtime:
  kubernetes:
    sandbox:
      type: microvm
      microvm:
        compute_class: example-microvm
        storage_class: example-regional-disk   # a regional class: see "Zones" below
        keep_volume: true                      # the default is false
```

Only a microVM issue pod with a checkout can keep its volume.
This includes a microVM canary on a gVisor project ([Pods in microVMs](pods-in-microvms.md#pods-in-microvms)).
Virtual and gVisor issue pods use ephemeral volumes.
A `codex_issues` selection requires a microVM and a native checkout, even when its repository defaults to virtual.
The same issue cannot be named in both `codex_issues` and `virtual.issues`.
Neither setting changes retention for the controller, repository cache or image probe pods.
When the virtual selector names an issue with a kept checkout volume, its next pod keeps using the checkout while `keep_volume` is true ([A virtual workspace](a-virtual-workspace.md#a-virtual-workspace)).

**The claim.**
The volume is the claim `issue-<sandbox name>`, which is `issue-legion-<project>-<issue key lowercased>` (`IssueClaimName`, `names.go`).
The issue's Sandbox declares it as its one claim template, named `issue`, as the controller's Sandbox does (`issuePod.disk`, `podkind.go`).
The template carries three labels, `legion.dev/project`, `legion.dev/issue` and `legion.dev/volume: kept`, and Agent Sandbox copies them onto the claim.
The claim template of an issue admitted under `codex_issues` also carries `legion.dev/scoped-issue-volume: "true"`.
It carries no tree label, because a launch can relabel the Sandbox for a new tree and the daemon cannot relabel a claim.
The claim's class is `microvm.storage_class`, its size is `issue_volume` and its access mode is `ReadWriteOnce`, as for the ephemeral volume of a microVM pod.
The pod mounts the claim at `/legion`.

The Agent Sandbox controller makes the claim and sets the Sandbox as its owner.
The daemon makes, reads and deletes no claim, and `keep_volume` gives it no new permission ([RBAC the Go daemon needs](rbac-the-go-daemon-needs.md#rbac-the-go-daemon-needs)).
This command lists the kept claims and the Sandbox that owns each one:

```sh
kubectl -n legion get pvc -l legion.dev/volume=kept -o custom-columns='NAME:.metadata.name,OWNER:.metadata.ownerReferences[0].name'
```

**The limit.**
`runtime.kubernetes.sandbox.microvm.keep_volume_limit` caps how many of the project's issue Sandboxes own a kept claim.
It is a non-negative integer, and with no key there is no limit.
The loader refuses a negative value (`runtime.kubernetes.sandbox.microvm.keep_volume_limit must be a non-negative integer`) and the key while `keep_volume` is not true, where it would limit nothing.
It also refuses the key beside `worker_backends.implementer: codex`, because that Codex needs a kept volume for every issue.
`legion state --json` shows it as `keep_volume_limit` in the `microvm` block of `settings.runtime.kubernetes.sandbox`.

```yaml
runtime:
  kubernetes:
    sandbox:
      microvm:
        keep_volume: true
        keep_volume_limit: 0                   # no new Sandbox gets a kept claim
```

The limit acts only where a launch creates an issue Sandbox with a kept claim template, a new one or one that replaces a Sandbox without a kept claim (`keptCreateTurn`, `keptlimit.go`).
There the daemon counts the project's Sandboxes that own a kept claim, scoped ones included, in a list read from the API server.
The list names the project's label, so another project's Sandboxes in the same namespace do not count.
The count reads Sandboxes, not claims: a Sandbox owns its claim before Agent Sandbox makes it, and the claim goes when the Sandbox goes, so a count of claims would miss one the controller has not made yet.
The daemon's own record is not used, because it can disagree with the cluster.
A replacement of a Sandbox that owns a kept claim with another that owns one does not count: it adds no claim.

The count and the create are one step: the daemon holds one turn per project from the count until the API server answers the create, or until the daemon reads the Sandbox back after an answer that did not come.
So two launches at one below the limit cannot both pass, and a create whose answer is lost is retried under the same decision.
A launch that waits for the turn logs `sandbox runtime: waiting for the project's turn to count its kept volumes and create the issue's Sandbox`.
A replacement holds the same turn from the delete to the create, so no other launch counts the gap.
When a launch gives up while its create can still land, the daemon counts that Sandbox's name as a kept claim for one minute, the API server's default request timeout, or until a list shows the name.
A create can still land when no answer came, or when the answer was a timeout or another 5xx: the API server can answer 504 while it still writes the object.
The minute ends for a count only if the count's list started after the minute, so a list read before the create landed and answered after the minute still counts it.
A name counts once, also while its Sandbox is being deleted.

A daemon that starts does not know the creates that an earlier daemon sent, and one of them can still land.
So for one minute after the daemon starts, a launch that would get a kept claim below the limit waits for that minute to end, and then counts again.
It logs `sandbox runtime: the daemon started less than a minute ago, and a kept Sandbox create that an earlier daemon sent can still land, so the launch waits for that minute to end before it counts the project's kept volumes again`.
A launch at the limit is refused at once, and a launch that finds its Sandbox does not count, so neither waits.

At the limit, the daemon creates the Sandbox as `keep_volume: false` would, with the pod-owned disk of [The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod).
The create itself records the refusal on the Sandbox, as the annotation `legion.dev/kept-volume-refused` with the count and the limit (`1/1`).
The first launch that reads that Sandbox back, the same one or a later one after a lost answer or a restart, tells the refusal three ways:

- One log line, `sandbox runtime: the project's kept volumes are at their limit, so the issue's new Sandbox gets a pod-owned disk`, with `reason`, `project`, `issue`, `sandbox`, `uid`, `kept` and `limit`.

- The counter `legion_kept_volume_limit_refusals_total`, beside the gauges `legion_kept_volume_claims` and `legion_kept_volume_limit`, each labelled with the project, on the listener that `LEGION_GITHUB_QUOTA_METRICS_LISTEN_ADDR` names at `/metrics`.

- A Warning Event on the Sandbox with the reason `KeptVolumeLimitReached`, whose message names the project, the issue, the count and the limit.
  The daemon writes it in the background with its own deadline, so a slow write does not delay the launch or hold the project's turn.
  The Event's name is the Sandbox's name and UID, so a later daemon that tells the same refusal again finds that Event and writes no second one.
  The daemon needs `create` on `events` for it; without that grant it logs that the Event could not be written and goes on.

Once the Event is written, or refused for good with a 4xx answer other than 408 or 429, the daemon writes the annotation `legion.dev/kept-volume-refusal-told` in the background, so no later launch tells the refusal again.
So the told mark never comes before the Event.
If the Event write fails in another way, or the mark cannot be written, a later daemon tells the refusal again.

The issue's roles are told the truth: the Sandbox owns no kept claim, so `IssueKeepsVolume` and `IssueVolumeRecovery` read it as not kept, and `IssueDiskEndsWithPod` reads its disk as one that ends with its pod.
So the update round's message and the message of a pod that went say its disk is not kept, and the rename pass of `repository_renames` does not wait for it.
Where the daemon cannot read the issue's Sandbox, the update round's message keeps its conditional words about a new volume.
The pod's shape record says `keep_volume: false` for a Sandbox with the refusal record, as for a virtual pod, so the project's `keep_volume: true` makes no drift, no drain and no replacement of it.

A launch whose Codex workspace needs a kept volume, an issue admitted under `codex_issues`, cannot run on a pod-owned disk.
At the limit it creates no Sandbox: its launch waits, without a charge to its claim, and starts once the count leaves room.
The daemon logs `sandbox runtime: the project's kept volumes are at their limit, so the issue's launch waits for a kept volume its Codex workspace needs` and adds one to the counter once for each wait, not at each try.

A Sandbox that owns a kept claim keeps it when the limit is lowered below the count: the limit refuses only new claims, and deletes or strands nothing.
A Sandbox with the refusal record keeps its pod-owned disk for its life, even once the count falls below the limit; the daemon does not replace a pod to give it a disk.
The issue's next new Sandbox, after one of the ends below deletes this one, is counted again and gets a kept claim if there is room.
So a raised limit reaches new issues at once and the limited issues when their Sandboxes are next made.
A Sandbox that owns no kept claim and has no refusal record, one made while `keep_volume` was `false` or while its issue was virtual, is not limited: its issue's next pod gets a new Sandbox, as a change of `keep_volume` gives one without the limit.
That new Sandbox is counted first, so at the limit it is made with the refusal record and the refusal is told once.
Removing the key returns to `keep_volume: true` for every issue: each Sandbox without a kept claim then drifts and is replaced at its issue's next launch that can replace it, as a change of `keep_volume` is.

`legion state` prints `kept claims <N> of limit <L>; <R> kept volumes refused at the limit since the daemon started`, and `GET /legion/v1/state` serves `keptVolumes` (`claims`, `limit` and `refusals`), read from the daemon's Sandbox store, from contract entry 20261229230759 on.
`refusals` counts each refusal this daemon process told: a new Sandbox on a pod-owned disk, or a wait of a `codex_issues` launch.
A project with `keep_volume: false` serves `keptVolumes` too while one of its issue Sandboxes owns a kept claim, such as an issue under `codex_issues`.

**The ends that keep the volume.**
The claim stays while its Sandbox stays.
These ends of a pod keep the Sandbox, so the issue's next pod mounts the same claim:

- An eviction, a preemption, a node loss or a scale-down.
  Agent Sandbox then makes the pod again.

- The kubelet ends the pod itself and does not delete it: an eviction for node pressure or for a storage limit, a graceful node shutdown, or the kubelet's preemption for a critical pod.

- A launch that replaces the pod, a launch that fails after it set the Sandbox `Running`, and the end of an update round (`ReplacePod`).

- A release that an earlier daemon made of a pod no claim owns; this daemon makes none ([Releasing a pod nothing uses](releasing-a-pod-nothing-uses.md#releasing-a-pod-nothing-uses)).
  Such a release left the Sandbox `Suspended`, deleted the Secrets that the Sandbox owns, and wrote on the Sandbox the annotation `legion.dev/secrets-released`, whose value is the Sandbox's uid.
  The Sandbox stays with the same uid; the next launch removes the record before it writes the first Secret again.
  The one-time rename pass of `repository_renames` leaves such an issue on its old name until no kept volume is left, because the next pod finds its workspace on the volume under that name, and the pass at the issue's close or a later boot writes the new name.

- A launch's relabel of the Sandbox for the tree its issue is in, where it suspends the Sandbox too (`ensureSandbox`).

When a pod goes before its update round is over and Legion finds its kept volume, the report says that unpushed work is still on that volume.
For an issue admitted under `codex_issues`, an incompatible storage class or size blocks recovery without replacing its Sandbox or deleting its claim.
Its report names the kept volume and explains why recovery is blocked.
Recovery stays blocked until the operator restores compatible storage settings.
For other kept volumes, Legion does not reuse a volume whose Sandbox carries the reset mark `legion.dev/volume-reset` (below) or has a different disk shape.
Their report says that unpushed work is lost, though the volume stays until one of the ends below deletes it.
On these volumes, a Codex launch that needs its saved session home can neither replace the Sandbox nor reset the volume: it fails, and a later launch can do either.
The round's message still tells each role to push its work, because the ends below can delete the volume.

**The ends that delete the volume.**
Each of these ends deletes the Sandbox with foreground propagation.
Kubernetes' garbage collector then deletes the claim before the Sandbox is gone.
Where the class's reclaim policy is `Delete`, the disk goes with the claim.

- Each suspension of the issue that the workflow queues (`SuspendIssue`, `internal/runtime/sandbox/issue_suspend.go`).
  That is a move to `backlog`, `icebox` or `triage`, a close as `done`, and the tree's linger.
  A close as `done` queues none for an issue where it spares the agent of a retro after the close, and it closes the issue's open production checks as not run, so it spares no checking role.
  A move out of the workflow queues none for a merged issue whose open production check spares its checking role.
  A linger queues none for a member whose retro after a close keeps a claim.
  The close of that issue's last open check then queues it (`checkClosed`, `internal/workflow/check.go`), and the end of the retro queues it where no check is open (`finishRetroAfterClose`, `internal/workflow/retro.go`).
  A linger queues none for a child that had already closed either: that child's own close did, and the pod pass ends a pod that still stands ([Releasing a pod nothing uses](releasing-a-pod-nothing-uses.md#releasing-a-pod-nothing-uses)).
  The end of a look queues none.
  The suspension waits while a claim of the issue can still run, such as the agent of a retro that is still open.
  A root's leave suspends the root and each issue of its tree that none of these cases leaves out.

- The tree's cleanup when its linger ends (`CleanupTree`), and the orphan sweep (`ReconcileOrphans`).
  Both preserve a scoped volume when its issue has another live home.

- The project release ([Releasing a project's pods](releasing-a-projects-pods.md#releasing-a-projects-pods)), which ends each issue pod through `SuspendIssue`.

- The reset (below).

- A launch into a Sandbox of the other disk shape.
  This replacement does not apply to a scoped retained volume: its launch refuses incompatible storage settings.
  A claim template cannot change, so a change of `keep_volume`, of the issue's sandbox, of `microvm.storage_class` or of `issue_volume` needs a new Sandbox.
  Each of these changes is in the pod's shape record as drift that drains, so it opens no update round, and the pod keeps its volume until it ends.
  After that end, the next launch that can replace the Sandbox replaces it, and the new pod gets a new, empty volume.
  A launch that replaces the pod for another reason and can replace such a Sandbox does both at once.

So a kept volume does not outlive its issue's time in the workflow, or, after a close that spares a claim, the suspension above.
A tree that the operator holds is the exception.
When its issues leave the workflow, the workflow queues no suspension for them (`leaveUnderOperator`, `internal/workflow/linger.go`), so their kept volumes stay until the operator's own cleanup, as their Sandboxes do.
Between looks, the checking role's live claim keeps the pod and its volume.

Each launch that replaces the Sandbox logs `sandbox runtime: replacing the issue's Sandbox, with any volume claim it owns`, with the issue, the Sandbox, its old uid, the claim and the reason.

**The reset.**
A fault on a kept volume can fail an init container in each pod that mounts the volume.
An issue admitted under `codex_issues` keeps its volume after such an init failure instead of resetting it automatically.
For other kept volumes, the issue's next launch that can reset the volume replaces the Sandbox and its claim before provisioning a new, empty volume.
The automatic reset requires all of these:

- An init container failed, as `failedInit` reads it (`provisioning.go`): `workspace-init` after
  the three kubelet-restart grace retries it receives have all failed.

- The pod has no `deletionTimestamp`.

- The kubelet did not end the pod itself.
  A pod that the kubelet ended has `status.reason` `Evicted`, or the condition `DisruptionTarget` with the reason `TerminationByKubelet`.

- The exit code is not 2 and not 3.

- The container did not end as `OOMKilled`.

- The container did not end as `ContainerStatusUnknown`, whatever its exit code.
  The kubelet writes that end itself when the node or its container runtime restarts while the container runs.
  That end is a node loss, so it keeps the volume, as an `OOMKilled` end does.
  The rule reads the reason: an exit 137 with another reason, such as `Error`, still counts toward a reset.

For an automatic reset, the launch logs one line that names the issue, the claim and the init container: the replacement's line above, with the reason `an init container failed on the kept volume: <container> exited <code> in pod <uid>`.
`ReplacePod` and a release end the pod, so the launch after them reads no pod.
For a kept volume without scoped retention, these operations write `legion.dev/volume-reset` on the Sandbox when the pod they end shows such a failure.
The next launch that can reset the volume resets it.
A launch that resets the volume of a `Running` Sandbox writes the same mark in the patch that sets the Sandbox `Suspended`.
A launch that resets the volume of a Sandbox that is already `Suspended` writes the mark in a patch of its own.
Each launch writes the mark before it deletes the Sandbox, and it deletes the Sandbox only after the pod is gone.
So when the launch stops before that delete, for example because its wait for the pod runs out or the daemon stops, the next launch that can reset the volume resets it on the mark.
The Sandbox that the reset makes carries no mark.
A reset loses all the work on the volume that no role pushed.

`legion workspace-init provision` uses exit 3 for failures that keep the volume.

- A refusal before the command touches the volume: a refused argument, or a tool that is not on
  `PATH`, which is git or jj for `provision`.

- A failed read of the provisioning token, its check of the repository cache's token, the wait for
  the repository cache, a cache request that refuses or does not answer, or a transfer or ref
  listing from GitHub that fails.

- A refusal while restoring a running task's working copy, such as a conflicting local bookmark or an incomplete checkout that Jujutsu cannot finish.

Exit 2 is the usage error of every `legion` command.
Every other failure exits 1.
A failed init container in a pod that is being deleted keeps the volume: an eviction through the API, a drain or a preemption ends the container with SIGTERM or SIGKILL, and that move is the reason the volume is kept.
A pod that the kubelet ended itself keeps the volume too.
Exit 2, exit 3, an `OOMKilled` end and a `ContainerStatusUnknown` end do not trigger the automatic reset, so by themselves they keep the Sandbox and its volume.

**What stays open.**
While provisioning the issue's own workspace, exit 1 can also report failures outside the volume.

- curl 60, a certificate that does not verify.

- `could not read Username`, a credential helper that git could not run.

- A cause line that provisioning does not recognise.

- A cache stream that breaks or fails to verify.

- A failed write of the provisioning token file, or of a renewed token into that file.
  The file is in `workspace-init`'s `TMPDIR`, an in-memory volume, and not on the issue volume.

- A transfer whose time runs out before it starts from GitHub.

A fault on a kept volume that does not fail the init container stays until the issue leaves the workflow, or until a person's reset.
So does a local fault that provisioning reports in words that read as GitHub's.
An out-of-memory kill that something on the volume causes keeps the volume, so only a person's reset clears it.

**A person's reset.**
For a root issue, the reset gives every issue in its tree a new volume.
Have each affected role push its work first, because the reset deletes all unpushed work on those volumes.
Move the issue to `backlog` to request suspension.
Wait until Kubernetes has removed the affected Sandboxes and their volume claims before moving the issue to `todo`.
Returning it to `todo` too soon can cancel the suspension and leave the old Sandbox in place.
The next launch makes a new Sandbox and provisions an empty volume.

Never delete the claim by hand.
Agent Sandbox then makes a new, empty claim under the live Sandbox.

**The move of a volume.**
A `ReadWriteOnce` volume attaches to one node.
After a drain, an eviction or a scale-down, the kubelet unmounts the volume, and the next pod attaches it in seconds.
When a node stops answering, the pod can stay `Terminating`, and the launch fails if Kubernetes does not remove the Pod object within the boot timeout.
Before it sets the same Sandbox `Running` again, the daemon waits for Agent Sandbox to report `Suspended=True` for that Sandbox generation.
The daemon then confirms with a Pod read from the API server that the old pod is absent.
Both checks use the same boot timeout: an earlier `Running` reconciliation can still create a pod after a Pod read found none.
Once the old pod is gone from the API, Kubernetes force-detaches the volume from that node after 6 minutes.
Until the volume detaches, the next pod stands `Pending`, and a launch reads a pod in that state as one that never started once it is older than the boot timeout (`worker_boot_timeout_seconds`, 120 s by default).

So for a pod with a kept volume, a launch uses 7 minutes, or the boot timeout where that is longer, in place of the boot timeout in two places.
The first is before it reads the pod as never started (`neverStarted`), and the second is before it ends its wait for the pod's launcher (`awaitRoleLauncher`).
Every other pod keeps the boot timeout.
With `keep_volume`, the whole bound of a launch try (`LaunchBound`) is 5 minutes longer at the default boot timeout.
Without `keep_volume`, scoped issue retention adds the same 5 minutes to each launch try of its issue (`tryBound`).
The attach-detach controller's setting `disableForceDetachOnTimeout` disables the force-detach, and no read-only command shows whether GKE sets it.
Where it is set, the volume stays on the node that stopped answering until that node is gone or carries the taint `node.kubernetes.io/out-of-service`, and the launch budget of each role's claim bounds the waits, as for every pod.

**Zones.**
A kept claim binds its volume to the zones of the first pod that mounts it: one zone for a zonal disk, and two for a regional disk.
Each later pod of the issue schedules only in those zones, and it can wait there for room ([Issue sizing](issue-sizing-one-reservation-per-pod.md#issue-sizing-one-reservation-per-pod)).
A pod that stays unscheduled for longer than the boot timeout is read as gone, as every pod is (`observe.go`).
So a deployment that keeps volumes names a regional class in `microvm.storage_class`.

**What the next pod finds.**
The issue's next pod finds the volume as the last pod left it: the clone, the workspace with each commit and edit that no role pushed, every ignored file, the scratch, the caches and each agent's state home.
Each role's `$HOME`, its `/tmp` and a test Postgres are not on the volume, so they go with the pod.
`workspace-init` keeps the clone and workspace it finds, fetching their GitHub delta and rewriting the clone's narrow refspecs and settings.
On a volume kept across the 2026-11-26 layout change, an older clone can still name `/legion/feed` through its alternates; that path remains reachable through the whole-volume mount, and the clone keeps the older remote-tracking refs until the volume is made again.
An agent that resumes on a kept volume is told `LEGION_WORKSPACE_RECREATED=false`, because the workspace keeps the creation record of its first pod.

A workspace's directory names its repository, `/legion/workspaces/<owner>/<name>/<issue key lowercased>` (`workspace.Location`), and so does its clone.
So after a correction of the issue's repository, the next pod clones the new repository and provisions a new workspace beside the old one, and no role works in the old workspace again.
The old clone and workspace stay on the volume, with the work that no role pushed, until a reset or the issue's close deletes the volume.
Where the pod of the old repository was still running, the update round that replaces it asks each role to push its work first ([The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod)).

**What an agent plants.**
On a kept volume, what an agent plants reaches the issue's next pod and its agents.
A file that an agent writes on the volume is there for each later pod of the issue, and so is configuration that starts a program ([A shell on an issue's disk](a-shell-on-an-issues-disk.md#a-shell-on-an-issues-disk)).
A plant can reach the provisioning token on a kept volume: the next pod's `workspace-init` holds the token and runs git in the clone that the earlier pods' agents wrote, so a plant in the clone's git configuration (an `http.proxy`, say) sees the token on its way to GitHub.
No hook and no git maintenance runs there, whatever the clone's configuration says, and git reaches a remote over https alone ([Trust model: the provisioning token](trust-model-the-provisioning-token.md#trust-model-the-provisioning-token)).
On an ephemeral volume, nothing that an agent plants reaches the next pod.

**Rolling back.**
A daemon of a release before this key does not know the key, and refuses it at load: `unknown key runtime.kubernetes.sandbox.microvm.keep_volume`.
So remove the key from `legion.yaml` before you pin such a release.
That daemon reads a Sandbox that owns a claim template as one of the release before the pod-owned disk, so it replaces each kept Sandbox at the issue's next launch.
The replacement deletes the volume, with all the work on it that no role pushed, so have each role push its work before the rollback.
That daemon does not read the annotations `legion.dev/volume-reset` and `legion.dev/secrets-released`.
A daemon of a release before `keep_volume_limit` refuses that key at load: `unknown key runtime.kubernetes.sandbox.microvm.keep_volume_limit`.
Without the key, that daemon reads each Sandbox the limit made without a kept claim as one that `keep_volume: true` replaces, so each such issue's next launch that can replace its Sandbox does, and its new pod gets a kept claim and an empty volume.
It does not read the annotations `legion.dev/kept-volume-refused` and `legion.dev/kept-volume-refusal-told`.
A daemon of a release before `codex_issues` does not know that key either, and refuses it at load: `unknown key codex_issues`.
So remove it from `legion.yaml` as well before you pin such a release.
That daemon keeps a selected issue's volume only on a microVM issue pod with `keep_volume: true` and the same storage class and size.
The next pod uses the kept checkout, including where the virtual selector names the issue ([A virtual workspace](a-virtual-workspace.md#a-virtual-workspace)).
The claim template it renders there differs only in the scoped label, which is not one of the fields it compares, so it treats the volume as any other kept volume.
Anywhere else, the disk it renders does not match the Sandbox's kept template, so a launch that starts the issue's next pod can replace the Sandbox, which deletes the volume with every file on it.
So before such a rollback, have each role push the work it wants kept.
A push saves only what it pushes: a Codex role's session home is on the issue's volume and goes with it.

Before returning to a release with `codex_issues`, have each affected role push any work done under the older release while it can still launch.
Remove the issue from `virtual.issues` if listed there, then restore its key in `codex_issues` when you pin the newer release.
If the older release kept the original scoped volume, leave it in place.
Only if the daemon refuses to launch because the replacement Sandbox lacks its scoped volume, follow **A person's reset** above, including the wait for deletion.
The reset cannot restore a deleted Codex session home.

If that home is gone or the older release ran the implementer's session on Oh My Pi, start a fresh session for that implementer.
From the directory containing `legion.yaml`, set `OPERATOR_TOKEN_FILE` to the path of a private copy of the daemon's operator token file.
Use mode `0600` so only the operator can read or write the copy.
Run `legion claims list --operator-token-file "$OPERATOR_TOKEN_FILE"` and set `CLAIM` to the token of the issue's current implementer claim.
Run `legion claims retry --fresh-session --claim "$CLAIM" --operator-token-file "$OPERATOR_TOKEN_FILE"`.
