# Pinning a release that drops what a running pod still uses

A pod is built whole from the image pinned when it was launched, and it keeps that image until it is replaced: no launch and no update round replaces a live issue pod for its image alone, since the image is drift that drains ([The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod)); the daemon replaces such a pod at a quiet moment instead (below).
So a release whose daemon stops serving a route, or stops setting a variable, that the previous image's agents call or read leaves every pod still on the earlier image calling this daemon as the older release, until that pod is next made ([The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod)) or until the floor rises above the contract the pod was made under ([Contract discipline](contract-discipline.md#contract-discipline)).
LEGION-631 is one: it deletes the `/legion/v1/gh-token` and `/legion/v1/git-credential` routes, which a pod's `legion gh` and `legion credential` from the earlier image still call.
The daemon's boot log, and every orphan sweep after it, names each pod still on another image, with the image it runs and the configured image (`warnPodDrift` in `internal/runtime/sandbox/sandbox.go`).
For an issue pod the line says that the pod keeps its image until it is next made, unless the floor rises above it; for the controller's pod it says that the pod's next launch that installs no plugin replaces it.
The same log names each pod running as a ServiceAccount other than the one its kind is configured with — `runtime.kubernetes.pod.service_account`, or for the daemon-launched controller's pod `runtime.kubernetes.pod.controller_service_account` where the file names one
— `sandbox runtime: <sandbox> runs as ServiceAccount <account>, the configured ServiceAccount is
<account>; its agents hold that identity until the pod is replaced — by its update round where a round covers the pod, by the next launch of one of its roles where none does` (`accountDrift`, warned by the same function)
— one warning per Sandbox per kind of drift, so a pod holding both is named twice.
A repository cache's pod is warned of for neither, whether it runs as `runtime.kubernetes.repository_cache.service_account`, while its bucket is on, or as `service_account`, since its own sweep replaces it for either drift ([The repository cache](the-repository-cache.md#the-repository-cache)).
A pod runs as the account it was created with for its whole life, so changing `service_account` reaches a running pod only by replacing it, and which replacement that is follows the pod's kind (`accountDrift` in `sandbox.go`, read by `relaunch` in `relaunch.go`, `roundCovers` in `drift.go`):
a pod an update round covers — every issue pod — is replaced by that round, which asks the issue's roles to push their work, let their subagents and background jobs finish or stop them and push what they made, and ends the pod once every role it asks has answered, no turn runs and each role's report since its last turn names no running background work, or at the round's bound, over a clean read of the issue's workspace where its drift is one the roles can keep working under (below), and a pod no round covers — the project controller's — by the next launch of any of its roles, which interrupts the roles live in it once: they end with the pod and resume in the new one, as a moved worker stream already makes them (below).
Its agents hold the old account's identity until then.
Under the secrets broker, `BROKER_SESSION_ACCOUNT_PAIRS` has to be live on the broker before the change, pairing the old account with the new, or the broker refuses each live role's session name to its pod on the new account (`403 SESSION_HELD`) and the role's grants, pending requests and withheld secrets stay behind (the item on moving the daemon's pods in [Operator configuration](operator-configuration.md#operator-configuration)).
For the account, the pod's kind decides, not the exemption a stale-plugin install has for the pod's shape (below): such a launch keeps a pod a round covers for the account as for every other drift, and replaces a pod no round covers for the account whatever it is installing, since no round will ever come for such a pod.
The daemon-launched controller's pod is in scope for both warnings, and for the account's replacement, which happens only when the controller's process is being started anyway; its account is `controller_service_account` where the file names one, so setting, changing or dropping that key replaces the controller's pod at its next launch and moves no other pod.
An unset `service_account` is read as the namespace's `default` on both sides, so a pod running as `default` under a deployment that names none has not drifted at all.
The boot action is the log line alone: refusing to adopt a drifted pod would stop observing a live pod and trigger nothing.

An issue pod on another image opens no update round for it, whatever the pod's age and however many daemon restarts pass.
The daemon replaces it at a quiet moment instead: the daemon's own start writes one quiet replacement row for each issue with a live claim, and once no turn of the issue runs, every role with a process in the pod reports nothing of its own running since its last turn, no claim of the issue is in a decision and none records an update round, the daemon reads the workspace and replaces the pod; the roles start again in their own sessions on the configured image.
The daemon waits on the events of the pod's claims for that moment — the end of a turn, a session's report — and not on a sweep, and anything that refuses the replacement for a reason time ends has the row judged again one minute on.
Such a replacement asks no role anything, records no round and takes one of the openings `pod_update_rounds_per_minute` allows, which it shares with the update rounds the walk opens.
Each runs on a goroutine of its own, so a quiet replacement that waits its pod out holds back no other issue's, and while it runs the walk decides nothing of its issue.
It saves nothing, since each role pushes its own work at the end of its turn: a read that finds work no branch or tag on origin holds keeps the pod and asks the worker of its open step to push it, and the keep holds the next read until a role of the issue starts or runs a turn, or, after a read that could not be made, until an hour has passed.
Only the image has this replacement: every other kind of drift that drains keeps the pod until it is next made, after a move to `backlog` and a `todo`, after a launch finds the pod gone or ended, by an update round that drift of a kind that breaks opens, or by the image's own quiet replacement ([The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod)).
A release that a pod made by an older daemon can no longer run a role under raises the floor instead ([Contract discipline](contract-discipline.md#contract-discipline)), and each issue pod below the floor is replaced by its own update round (INFRA-484, [The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod)):
the independent pod-update walk reads the floor kind, which breaks, and publishes one message to each role the round asks, on that role's own topic, which asks the role to push its work, let its subagents and background jobs finish or stop them, push what they made and answer `ready_for_update`.
The round asks no role that failed and no role whose session the daemon ended, and it does not wait for either ([The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod) says which roles it asks).
The daemon decides replacement once every role it asks has answered, no turn runs and each role's report since its last turn names no running background work, or at the round's effective bound, whatever the roles answered.
The unheld decision is due within two minutes of that bound; the workspace read, runtime call and completion follow separately and have no two-minute completion limit.
So a release that raises the floor reaches every running issue pod below it by itself, without stopping a tree, as fast as `pod_update_max_open_rounds` and `pod_update_rounds_per_minute` let rounds open.
A turn that still runs at the bound ends with the pod.
A role's own push is what keeps its work, and work a role did not push before the pod goes is lost with the disk, a failed claim's and a passed-over claim's included, unless the disk is a kept volume ([A kept volume on a microVM pod](a-kept-volume-on-a-microvm-pod.md#a-kept-volume-on-a-microvm-pod)); an operator who wants such work kept runs [Carrying unpushed work out of an issue's pod](carrying-unpushed-work-out-of-an-issues-pod.md#carrying-unpushed-work-out-of-an-issues-pod) before the roll.
Before every replacement the daemon reads the issue's workspace, through a role whose process runs in the pod, or through the pod's launcher where none does, as where the pod is replaced through a role whose relaunch waits on it.
Where the read finds work that no branch or tag on origin holds, or fails, a round that does not break the pod keeps it and ends with no replacement: the round the project's controller asks for (below), or one the sweep opens for a start or claim that waits on the pod or a slot the issue's plan names that the pod lacks (the `roles` kind).
A kept volume that the issue's next pod mounts is no exception: the round keeps such a pod as it keeps any other.
Over a drift that breaks the pod, the daemon replaces the pod whatever the ordinary read finds, and tells the issue's architect what the read found and whether the work is on a kept volume; the read pushes and saves nothing ([The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod)).
The exception is an unused disk that a project's pause holds: the round reads every head of it, and keeps the pod where that read finds work that origin lacks, or cannot be made ([Pausing a project](pausing-a-project.md#pausing-a-project)).
The project's controller opens the same round over one issue's pod with its `legion` tool's `replace_pod` (`POST /legion/v1/issues/pod-update`), under the same limits (`pod_update_max_open_rounds`, `pod_update_rounds_per_minute`), and the round runs as a drift round does, except that it does not break the pod: it replaces the pod only over a clean read of its workspace, and keeps it where the read finds work that origin does not hold, or fails.
The request opens its round over a pod an earlier round kept as well, and that round's own read keeps the pod again where it still finds work that origin does not hold, or fails.
A deployment may grant the controller the exec into its own project's issue pods, which gives it every role's credentials in them and, under `writer_audience`, the session writer token ([Carrying unpushed work out of an issue's pod](carrying-unpushed-work-out-of-an-issues-pod.md#carrying-unpushed-work-out-of-an-issues-pod)).
It may also grant it the delete of its own project's Sandboxes, but a Sandbox delete takes the pod's disk with it, unpushed work included.
A role whose running plugin predates the contract that added the op is asked all the same:
its message tells it to push its work, let its subagents and background jobs finish or stop them, push what they made, put scratch evidence on Dispatch and end its turn, and its round ends at the bound whatever it does, so its pod is replaced like every other and the role resumes in its own session on the new image.
A role on Claude Code, whose plugin is its pod image's own and which no install can move, keeps its pod and its plugin until the pod is next made, and where the floor rises above its pod first, that same round carries it with no operator step ([Contract discipline](contract-discipline.md#contract-discipline)).
What holds a round past its bound is a pod replacement the cluster refuses, a role's machine that is still deciding something when the replacement tries to hold its process a sweep interval or more after the bound, a pod the runtime cannot read, two pods at once, or no process in the round's pod where the runtime cannot say which pod the issue's Sandbox holds,
and the daemon reports such a round to the project's controller as `update-stalled`, once, after the bound has passed.

The daemon-launched controller's pod is in scope for the warning and in no round:
it has no issue workspace and nothing to push, so `PodDrift` answers nothing for it (`internal/runtime/sandbox/drift.go`).
Its pod is replaced by a launch: one that finds it not live — its Sandbox suspended, its pod ended, its init container failed, its launcher binding lost, or its pod never started by its node (`neverStarted`, `internal/runtime/sandbox/provisioning.go`: scheduled with `PodReadyToStartContainers=False`, created longer than the boot timeout ago, and scheduled longer than half the boot timeout or a minute ago, whichever is less)
— and, since no round covers it, one that finds it drifted in any way, its image and pod shape included (`roundCovers`, `shapeDrift`).
A launch that installs a stale-plugin pair reads one facet of the pod's shape alone, its image (`podImageDrift`):
it replaces a controller pod built on another image, and the fresh pod installs nothing, since the configured image carries the release's own launcher, Oh My Pi and plugins.
It keeps a controller pod whose other facets alone drifted — its reservation, an operator volume or mount, its disk — and installs the pair into it, and the next launch that installs nothing replaces that pod.
So a release that moves the daemon API contract reaches the controller's running pod at the relaunch that installs its plugins, with no operator step ([Contract discipline](contract-discipline.md#contract-discipline)).
A daemon of a release before the one whose `version.go` carries the entry for `dispatch://INFRA-3531` keeps the controller's pod at that relaunch, whatever its image.
Under such a daemon, and at a release that keeps the daemon API contract, whose boot relaunches no claim onto a plugin, an operator moving the controller onto a new image stops its claim (`legion claims stop`), and the controller keeper's retry builds the pod on the new image.

A launch replaces a pod other roles of its issue still run in only when the pod cannot run the launching role as a pod created now would and no worker in it can be asked to push first (`movedInPod`, `internal/runtime/sandbox/addresses.go`):
it runs the layout before one container, one launcher container per role, or its launchers dial a worker stream other than the one a pod created now is handed and never redial it.
A pod the launch finds suspended, ended, with a failed init container, never started by its node (scheduled with `PodReadyToStartContainers=False`, created longer than the boot timeout ago, and scheduled longer than half the boot timeout or a minute ago, whichever is less), with a disk of the shape before the pod-owned disk, or whose launcher Secret no longer binds it is replaced too.
A pod running as a ServiceAccount other than the configured one is replaced by a launch only where no round covers that pod, the project controller's (`accountDrift`, `roundCovers`): the account is fixed for the pod's life, and no round will ever come for such a pod.
Everything else a running pod cannot be changed to carry
— its image, its pod kind's reservation, the roles it was built with, the operator's volumes and mounts, the disk size, its sandbox, a role's overlays, the leak check digest it records, a GitHub owner it lacks, the secrets broker's enrollment, the exchange identity, the session store, a daemon contract below the floor, the repository it was built from once the issue's record names another, and the ServiceAccount it runs as wherever a round covers the pod
— is drift, which no launch replaces the pod for:
drift of a kind that breaks opens an update round, which replaces the pod whatever the ordinary read of the issue's workspace finds (`roundKeeps`), and drift of a kind that drains opens none, so the pod keeps working until it is next made ([The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod)), by its quiet replacement where its image drifted (above), unless a start or claim waits on it or the issue's plan names a slot it lacks (below).
The roles a pod was built with are drift that drains (`runtime.DriftRoles`):
every role the pod was built with keeps working in it, so a role the deployment defines later is no drift of a pod whose issue runs no start or claim of that role, and the pod keeps working until it ends.
The drift breaks nothing, but a start waits on it:
only where a claim of the issue is on a role the pod was built without, or a start of such a role waits on its row (`roleWaitsForItsPod`), does the round open at once (`waitingStartDrift`, `rolesDrift`).
A launch of such a claim with no start row, an operator's spawn, a resume, a retry or the boot's launch of an unfinished claim, is refused with a wait that names the pod (`runtime.AwaitsPodUpdate`, a `runtime.AwaitingPodRound`):
it is charged nothing and tried again every minute, the claim keeps the pod it waits on, and the round reads the pod's drift through that claim for its own role.
That pod is kept in memory only, so after a restart the first sweep can end such a round as one over drift that drains before the claim's next try records the pod again;
the sweep after that try opens the round again.
That round's reasons carry no breaking mark, so it asks each role to push and replaces the pod only where the read of the workspace finds nothing that origin does not hold;
where the read finds such work or fails, the round keeps the pod.
A decline of the pod on record — that keep, the decline of the release of a pod no claim owns, or a left pod's close, which write the issue's one row
— holds the round back only where its read came after the oldest start or claim that waits on the pod began to wait;
a decline read before every such wait began opens the round, whose own read keeps the pod again or replaces it (`podKeepStands`, `waitBegan`).
A start's wait begins, by the daemon's clock, when the first try of the start that waits ends, which its outbox row records as `awaits_pod_since` (`record.Store.RetryOutbox`), not at the row's `created_at`, so a restart keeps the date:
a later try of the same wait keeps that moment, a try that ends another way clears it, and a start written over a waiting row carries none of that row's wait, whichever role it starts (`record.Store.EnqueueStart`).
While a decline holds the round back, the sweeps open no round over the pod until a claim of the issue starts or runs a turn after the read, an hour after a read that failed (`pods.DeclineUnreadRetry`), or the pod moves (`pods.IdleDecline.Stands`), and the sweep tells the project's controller once what each waiting role, a start's or a claim's, waits on and what ends the wait (a `pod-wait-held` notice, `tellWaitHeld`).
For a decline of a pod no path can read, see [A pod no reader can read](a-pod-no-reader-can-read.md#a-pod-no-reader-can-read).
The sweep alone decides and tells the round of a pod that a claim of the issue records, by its process or by the pod its launch waits on, and of a pod a round is open over, so a start's fence tells nothing of a wait on such a pod (`walkOwnsPod`).
Where no claim records the pod and no round is open over it, no round can open, and the start's fence tells the project's controller of the wait once, by its row (a `pod-wait-held` notice), where the decline of the pod on record holds it against the release of a pod no claim owns, by that release's own rule over the facts it reads (`podlessWaitNotice`, `workflow.NoRoleDiskHold`); otherwise that release ends the wait, and nothing is told.
That rule keeps the pod after a read that found work that origin does not hold, until a claim of the issue, a stopped claim included, starts or runs a turn after that read, or the pod moves, whatever read failed after it;
after a read that failed, it keeps the pod while that decline stands, an hour at most (`pods.DeclineUnreadRetry`).
For the no-reader result and the retained-volume exception, see [A pod no reader can read](a-pod-no-reader-can-read.md#a-pod-no-reader-can-read).
A read or a write of that telling that fails is logged and leaves the wait untold: the row stays a start that waits for its pod, its wait keeps its date, and its next try asks again.
A project limit on update rounds (`pod_update_max_open_rounds`, `pod_update_rounds_per_minute`) that holds back the round a start or a claim waits on is told to the controller once for the issue too (`tellLimitHeldWait`).
The launch's replacement ends those roles' processes wherever their turns stood, and that end is the daemon's act, not theirs (LEGION-729);
a round's replacement runs this same path, but before the round's bound only once no role of the pod is in a turn at all and each role's report since its last turn names no running background work, and at the bound whatever still runs.
The patch that suspends the pod also names it on the Sandbox, as the `legion.dev/displaced-pod` annotation:
one merge patch, so a suspension the API server refuses names nothing and every other annotation of the Sandbox stays.
Once the named pod is being deleted or is gone, the runtime reports each role recorded in it as displaced.
When its cached copy of the Sandbox does not name the pod yet, it reads the Sandbox from the API server before it reports the end, and reports it uncertain, to be read again, if that read fails.
The supervisor then logs `supervise: the process was displaced through no fault of its own, its pod replaced by the daemon, its pod ended by something outside it, or it another runtime's process this daemon takes over; relaunching it uncharged` and resumes the role's session in the new pod at once.
It charges neither a launch failure nor a death.
A turn the role was in is lost: its task goes back to waiting and is sent again once the session resumes, as a moved address's relaunch does.
The annotation lives on the Sandbox, so a daemon restarted mid-replacement reads it as well.

A launch that replaces a pod of the Sandbox's own that has already ended suspends the Sandbox first where it is not suspended yet, and where the ended pod's status carries a reason of its own — `Evicted` above all — the same merge patch records that end on the Sandbox in two annotations: `legion.dev/ended-pod`, the ended pod's uid, and `legion.dev/ended-pod-end`, the pod's reason and the kubelet's message, cut at 400 characters as a claim's pod end is (`suspendRecordingEnd`, `internal/runtime/sandbox/relaunch.go`).
An eviction ends every role of the pod, and the roles are checked one after another, so a sibling's launch can replace the evicted pod before a role's check reads it.
A role recorded in that pod and checked after the replacement finds no pod of its uid, and reads the eviction from those two annotations instead, as its pod end and in its detail (`withEndedPod`, `internal/runtime/sandbox/observe.go`), so its claim keeps the eviction as the end it died of, as a role whose check read the pod itself does.
The record is keyed by the pod's uid, so it says nothing of a role recorded in a later pod, and it lives on the Sandbox, so a restarted daemon reads it too; a Sandbox a migrating launch deletes and creates again does not carry it over.

A route change the plugin calls adds a contract entry (`CONTRIBUTING.md`), so the release that carries it speaks a new contract number, and since LEGION-164 a new contract number is brought in place at the daemon's first boot on it, with no issue pod replaced and no runbook step:
the boot pass ([Contract discipline](contract-discipline.md#contract-discipline)) brings every registered claim whose recorded contract differs from the daemon's onto the current plugin, and the relaunched role loads the release's published plugins installed in its pod:
every such claim is asked nothing and is relaunched through the moved-address relaunch path, logging `supervise: the process speaks another plugin contract; relaunching it onto the current plugin` once per claim, and the relaunch keeps an issue pod and its disk.
A worker loses no turn, because the relaunch of a worker in a turn waits until that turn ends ([Contract discipline](contract-discipline.md#contract-discipline)).
Only the controller's relaunch can cut a turn, since the daemon does not wait for the controller's turn.
What the text above keeps is the release that changes what the pod's own `legion` binary speaks (the launcher, the shim, `workspace-init`):
an install refreshes no binary, so only a new image carries that change, and a running issue pod takes no new image until it is next made, so such a release raises the floor where an older pod's binary can no longer run a role under it ([Contract discipline](contract-discipline.md#contract-discipline))
— each issue pod below the floor is then replaced by its update round, once every role the round asks has answered, no turn runs and each role's report since its last turn names no running background work, or at the round's bound.
The controller's pod has no round: the relaunch that installs the pair replaces it when it was built on another image, so the new image carries that change to the controller at that relaunch (above).

**Moving from one container per role to one `roles` container (daemon API contract 39).**
A release at contract 39 builds an issue pod with one container, `roles`, whose launcher runs every role in multi-role mode, which only an image of that release's `legion` has:
pin the worker image with the daemon release, since the image probe refuses an image whose `pi-legion` declares another contract.
The release before it is contract 38, the blocked issues (INFRA-225), whose issue pods run the six role containers of contract 37, the pod-owned disk ([Cutting over to the pod-owned disk](cutting-over-to-the-pod-owned-disk.md#cutting-over-to-the-pod-owned-disk)), and this section is written against it:
a deployment still on a release before contract 37 cuts over to the pod-owned disk first.
A rollback rewrites the database in place and needs no dump (below);
a safety copy taken with the daemon stopped does no harm, as `PGPASSFILE=<pgpass file> pg_dump -Fc -T omp_session_files -T
omp_session_files_parts -f <dump file> '<postgres_url>'`, with the daemon's database as [Reaching the daemon's database by hand](reaching-the-daemons-database-by-hand.md#reaching-the-daemons-database-by-hand) gives it:
where Oh My Pi's two session tables share that database under a login of their own, the daemon's login cannot read them and a `pg_dump` that does not leave them out exits 1 with `permission denied for
table omp_session_files`.
At boot, store migration 0054 rewrites every stored claim locator naming a per-role container to `roles`, and the boot census passes a pod of either layout and refuses everything else as before.
A running issue pod whose own containers are exactly the six role names (a container another controller injected into the running pod, a mesh's sidecar say, is not counted) is reported moved for every role recorded in it, with the detail `the pod's containers architect, planner, implementer, tester,
reviewer, merger, now roles`, and the supervisor relaunches each uncharged.
The first relaunch replaces the pod — even an installing (stale-plugin) launch
— on the configured image, and its siblings resume into the new pod;
a turn a role was in is sent again once its session resumes, as a moved address's relaunch does.
The replaced pod takes its disk with it, so the new pod provisions its workspace from the issue's pushed branch ([The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod)):
before the rollout, have each running issue's work pushed, stop those issues and stop the earlier daemon, as the cutover's steps 1, 2 and 4 say ([Cutting over to the pod-owned disk](cutting-over-to-the-pod-owned-disk.md#cutting-over-to-the-pod-owned-disk)), and start them again as its step 7 does, since the boot replaces every issue pod at once and work done after a push is lost with its pod.
`legion.yaml`'s `resources` takes one `issue` entry in place of the per-role entries ([Configuration](configuration.md#configuration));
keep a copy of the block as it was, which a rollback puts back.
`runtime.kubernetes.pod` loses names it could use before, each refused at load ([Anatomy of a Sandbox pod](anatomy-of-a-sandbox-pod.md#anatomy-of-a-sandbox-pod)):
the volume names `role-homes` and `role-probe`;
a mount at, under or above `/var/run/legion/roles`, `/var/run/legion/home`, `/var/run/legion/role-probe`, `/dev/mqueue`, `/dev/ptmx`, `/dev/pts` or `/proc`;
and a mount at or above `/tmp`, `/var/tmp`, `/run/lock`, `/var/lock` or `/dev/shm`, or the image's other spellings of them.
Run this release's `legion config check` on the file before the rollout (`legion start --check-config` on a release from before that command).
The release that adds microVM issue pods takes one more volume name, `workload-identity-token` ("Upgrading" in [Pods in microVMs](pods-in-microvms.md#pods-in-microvms)).

To roll this release back to contract 38, every stored locator and every issue Sandbox both go back to what the earlier release reads.
Re-pinning alone boots neither:

- Migration 0054 has no down migration, and the earlier release cannot read what it wrote:
  it refuses an issue pod's locator naming the container `roles` (`sandbox container "roles" does not
  match claim role`, `Locator.Validate` in `internal/runtime/locator.go` at contract 38), which it reads as it loads its claims.
  Nothing refuses the newer schema first: its `Migrate` applies each migration it has not recorded and compares nothing against the version the database is at (`internal/store/store.go`).

- Before it opens the database at all, its boot census refuses every issue Sandbox whose template is not exactly the six role containers (`legacyIssueSandbox` in `internal/runtime/sandbox/install.go` at contract 38): `legacy issue Sandbox <name> runs
  containers [roles], not exactly the launchers its labels name [architect implementer merger
  planner reviewer tester]`.
  Every Sandbox this release launched a pod into has the one-container template, Suspended or not.

**Every issue pod ends in this rollback, and its disk with it; push first.**
An issue's disk is a generic ephemeral volume its pod owns, not its Sandbox ([The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod)), so step 4 below, which suspends each issue Sandbox to rewrite its template, ends each pod and deletes each disk, and whatever a workspace held that was not pushed is gone.
A kept volume ([A kept volume on a microVM pod](a-kept-volume-on-a-microvm-pod.md#a-kept-volume-on-a-microvm-pod)) is no exception: a release before `keep_volume` replaces the Sandbox of a kept volume at the issue's next launch, and deletes the volume.
Nothing else is lost: every session is a row in the session database, which the rollback does not touch and both releases read, and the earlier release's next launch of each issue provisions its workspace from the issue's pushed branch, as every new pod does.

Do not restore a dump taken before the upgrade.
The restored record would be behind Dispatch and behind the Sandboxes:
a root admitted under this release is restored waiting, the earlier release reads Dispatch's newer status at boot and releases it as unslotted, and once its linger ends the orphan sweep deletes its Sandbox;
a pending hand-over the dump holds is dropped or cancelled, and the source tree's cleanup or the sweep deletes that Sandbox too, each with the record of the work it carried.
Deleting each issue Sandbox instead of rewriting it would also pass the earlier release's census, now that no volume hangs on a Sandbox, and loses no more than the rewrite does:
the disks, which go with the pods either way.
It drops the `legion.dev/displaced-pod` record a Sandbox carries, though, so a claim this release displaced would be read as dead and charged.
Reverse 0054 in the live database and rewrite each Sandbox's template in place, which keeps the record, every Sandbox, its uid, its annotations and its tree label.
In this order:

1. **Have every running issue's work pushed, and confirm it**, while this release still runs, as the cutover's step 1 does ([Cutting over to the pod-owned disk](cutting-over-to-the-pod-owned-disk.md#cutting-over-to-the-pod-owned-disk)).
   The pushed branch is the only copy of an issue's workspace the rollback keeps;
   for an issue whose push you cannot confirm, carry its work out of the pod before step 4 ([Carrying unpushed work out of an issue's pod](carrying-unpushed-work-out-of-an-issues-pod.md#carrying-unpushed-work-out-of-an-issues-pod)).

2. **Stop this release's daemon** (scale its Deployment to zero, or `legion stop`), so nothing launches into a Sandbox or writes a locator while both are rewritten.

3. **Give every issue pod's locator back its role's container.**
   Run the way back in the header of `0054_issue_pod_roles_container.up.sql`, in its place among the ways back of the rollback.
   It leaves the controller's locators and tmux locators alone.

   It prints `UPDATE <n>` twice and `DELETE 1`; a rerun prints `UPDATE 0` twice and `DELETE 0`.
   A claim this release launched first gets its role's container the same way, so the earlier release loads it too.
   The `delete` removes the row `schema_version` records for 0054, so a later upgrade back to this release applies 0054 again and rewrites every claim the earlier release launched in the meantime;
   with the row left, that upgrade would skip 0054 (its `Migrate` applies only the migrations `schema_version` does not record, `versionRecorded` in `internal/store/store.go`) and look for each role's own container in a pod that has only `roles`.
   The earlier release's `Migrate` checks each migration it has by its own number and reads no highest row;
   only its `legion state` reports one, the `schemaVersion` it reads as `max(version)` (`schemaVersion` in `internal/store/store.go`, the state read in `internal/daemon/daemon.go`), which reads 53 once the row is gone, the earlier release's own last migration (`0053_issue_taken_back.up.sql`, which this rollback leaves applied with `0052_dispatch_issues.up.sql`).
   The SQL changes only these locators and that row, so Oh My Pi's session tables, wherever they are, keep every turn taken under this release.
   The `54` in the `delete` is the version of the migration that renames the container, `0054_issue_pod_roles_container.up.sql`;
   where that file carries another version in the release you roll back from, use that version.
   A migration written after the numbered series takes the UTC moment it was created as its version, the 14 digits its file name begins with (`20261030120000_<slug>.up.sql` records `version = 20261030120000`), so reversing one deletes that 14-digit value and not a small number.
   What the recorded versions do and do not prove, and which release goes out first, are [Daemon migration identifiers and release order](daemon-migration-identifiers-and-release-order.md#daemon-migration-identifiers-and-release-order).

4. **Return every one-container issue Sandbox to the earlier layout's template.**
   With `<namespace>` and `<project>` as in [Upgrading a deployment with running trees](upgrading-a-deployment-with-running-trees.md#upgrading-a-deployment-with-running-trees) step 4, each patch suspends the Sandbox, which ends its pod and with it the pod's disk, and replaces its containers with the six role names alone;
   its fence (`test`) makes a rerun refuse a Sandbox it already rewrote:

   ```sh
   kubectl -n <namespace> get sandboxes -l 'legion.dev/project=<project>,legion.dev/issue' \
     -o jsonpath='{range .items[?(@.spec.podTemplate.spec.containers[0].name=="roles")]}{.metadata.name}{"\n"}{end}' |
   while read -r name; do
     kubectl -n <namespace> patch sandbox "$name" --type json -p '[
       {"op": "test", "path": "/spec/podTemplate/spec/containers/0/name", "value": "roles"},
       {"op": "replace", "path": "/spec/operatingMode", "value": "Suspended"},
       {"op": "replace", "path": "/spec/podTemplate/spec/containers", "value": [
         {"name": "architect"}, {"name": "planner"}, {"name": "implementer"},
         {"name": "tester"}, {"name": "reviewer"}, {"name": "merger"}]}]'
     kubectl -n <namespace> wait --for=delete "pod/$name" --timeout=5m
   done
   ```

   Each patch prints `sandbox.agents.x-k8s.io/<name> patched`.
   Its wait prints `pod/<name>
   condition met` when the pod was still there, and nothing when it was already gone (a Sandbox that was Suspended before the patch); it exits 0 either way.
   The template is only what the census reads:
   the earlier release's next launch into the Sandbox writes its whole pod template before it sets it running (`relaunch` in `internal/runtime/sandbox/relaunch.go`), as for any Suspended Sandbox.
   The patch leaves `volumeClaimTemplates` as it is, and an issue Sandbox of either release owns none, which is the shape the earlier release's census passes (`treeVolumeLayout` in `install.go` at contract 38).
   The controller's Sandbox (one `controller` container in both releases), a repository cache's and the image probe's carry no `legion.dev/issue` label and are left as they are.
   The same `get sandboxes` query, without the loop, then prints nothing.

5. **Put `legion.yaml`'s `runtime.kubernetes.resources` block back as it was before the upgrade** (the copy kept then:
   one entry per role, or no block when the file had none).
   The earlier release refuses this release's `issue` entry as it reads the file:
   `runtime.kubernetes.resources key "issue" must be a role (architect, planner, implementer,
   tester, reviewer, merger, controller)` (`readResources` in `internal/config/kubernetes.go`).
   Leave `session_store` and its key as they are: both releases require a store that keeps sessions in a database.
   Run the earlier release's `legion start --check-config` on the file before re-pinning it.

6. **Re-pin the earlier daemon and its worker image together**, and start the daemon.

The earlier release then boots: its census passes, and it loads every claim as this release left it.
Each claim recorded as running names a pod that is gone, so the daemon logs `supervise:
process died` with `no pod of sandbox <name> (operatingMode Suspended; Suspended=True
PodTerminated)` (or `the process ended with a pod the daemon replaced; relaunching it uncharged`, for a claim whose old pod this release replaced, which the Sandbox's `legion.dev/displaced-pod` still names) and resumes the claim's recorded session, from the session database, in a new pod of six containers on a disk of that pod's own, its workspace provisioned from the issue's pushed branch.
A Gone charges one launch failure, which the agent's becoming ready clears (`ready` in `internal/supervise/table.go`), and a death only when the claim had a task outstanding.

The rollback rewinds nothing but the unpushed work of every issue's disk:
the workflow's progress since the upgrade stays in the record, and every session stays where it is, in the session tables, which neither step 3 nor step 4 touches.
The record, the Sandboxes' tree labels and Dispatch stay in step, so the earlier release's sweep and tree cleanup read the same trees this release left.

Step 4 was run against Agent Sandbox v1.0.3 on a scratch cluster, with the earlier release's census itself as the check:
before step 4 it refused the one-container Sandbox as above; after it, it passed, and the Sandbox kept its uid.
That run predates the pod-owned disk: its Sandbox still owned a volume, which it kept; from contract 37 the pod's disk goes with the pod at the patch, as above.
Step 3's SQL was run verbatim on 2026-10-26 12:48Z against PostgreSQL 16.2 holding contract 38's migrations 0001 to 0053 (main at `bc307fb56`), with sandbox locators for every workflow role of an issue pod, a controller's sandbox locator, a tmux locator, a null locator, one with no `container` and one with a null `sandbox`, in both tables:
after this release's 0054 and step 3, both tables equalled a snapshot taken before 0054, row for row, with `schema_version` back at 53, and a second run changed nothing.
Applying 0054 again afterwards, as the next upgrade's `Migrate` does, rewrote the same six claims and six capabilities to `roles`.
The safety copy's `pg_dump`, run as a login that cannot read the session tables, exited 1 without the two `-T` options and 0 with them.

**Handoff records on the Dispatch issue (daemon API contract 45).**
A release at contract 45 takes a file-backed phase's completion (planning, implementing, testing, reviewing) only when it names the handoff record its worker wrote on the Dispatch issue with `dispatch handoff-write`, and reads that record back from Dispatch (`GET /api/v1/handoffs/{id}`) before it records anything;
its workers' plugins report the record, so the daemon and the plugins move together, as they do at every new contract number.
Store migration 20261101144900_handoff_records adds two columns to `phases`, `handoff_record` and `handoff_version`:
the record a role's completion of its current phase named, and its version.

To roll this release back to contract 44, stop the daemon and run the way back in the header of `20261101144900_handoff_records.up.sql`, in its place among the ways back of the rollback.

The earlier release names every column it reads and writes on `phases` (`Phases` and `PutPhase` in `internal/record/store.go`), so it would boot with the columns left in place, but it never clears them:
a role it starts on a new phase or round keeps the record of its last one, and an upgrade back to this release would read that record as the new phase's completion (`record.PhaseRow.Completed`), ending a review round on an approval alone, or moving an implementing issue to testing on its next pull request event before the implementer has completed anything.
Dropping the columns and the row makes that upgrade apply 20261101144900_handoff_records again, to empty columns.
`last_handoff` keeps the record id each role last named;
the earlier release compares a completion's commit with it, which no record id equals, so no completion is refused `HANDOFF_NOT_NEW` for it.
The records themselves stay on their Dispatch issues.
The `20261101144900` is the identifier of `20261101144900_handoff_records.up.sql`; where that file carries another identifier in the release you roll back from, use that one.
The SQL was run on 2026-10-26 against PostgreSQL 17 on a scratch schema holding `phases` and `schema_version` after that migration (then numbered 0055, later 0060, 0061, 0062 and 0065):
the first run dropped both columns and the row, and a second printed the two notices and changed nothing.

**Each issue's memory group in the state (daemon API contract 49).**
A release at contract 49 carries, on every issue of `GET /legion/v1/state`, the memory group of that issue's tree:
`memoryGroup` (`memory` or `none`), `memoryDrawMode` (the `projects.<KEY>.memory.mode` in force at the draw) and `memoryDrawnAt`, the three absent together while nothing has drawn for the tree.
A caller in a pod whose claims record a contract below 49 is served the state without the three, so a pod of the release before this one reads it as it always did.
Store migration 20261104073148_issue_memory_group adds the three columns they are read from to `issues` — `memory_group`, `memory_draw_mode` and `memory_drawn_at` — written once, when the tree's lifecycle row is first created, and backfilled for no row.
Store migration 20261104153554_issue_memory_carried adds `memory_carried` beside them, the hand-over's own answer about a root handed over out of another tree, which no caller of the state reads.
It backfills the hand-overs the release before it recorded: a row whose `handed_over_from` names a tree that holds a `tree_lifecycles` row of the project's normalized token, and that carries no draw of its own, is marked carried.
Those old trees ran with no memory, the setting having not existed then, so the mark is written and no group with it, which is the answer the hand-over wrote from then on: `record.Store.CarryMemory` until daemon API contract 141, and `record.Store.CarryAssignments` since, which settles the child at no variant (contract 141, below).
A child handed over out of a tree nothing ever opened keeps the column's default, false, and is drawn at its own first open like any other new tree.

To roll this release back to contract 48, put `legion.yaml` back without `projects.<KEY>.memory`, which the earlier release refuses as a key it does not know, and re-pin it.
A rollback past 48 also crosses idle release, whose own steps come first ([Rolling back idle release](../rollbacks/20261120210000_issue_release_committed.md#rolling-back-idle-release)).
There is no SQL to run and no column to drop:
the earlier release names every column it reads and writes on `issues` (`issueColumns` and `PutIssue` in `internal/record/store.go`), so it boots with the three in place, reads none of them and writes none of them, and an upgrade back to this release reads the draws it left.
What the rollback costs is the draws it does not make:
a tree the earlier release opens carries no group, and this release draws for no tree whose lifecycle row already exists, so every such tree runs without memory for its whole life.
A child handed over out of such a tree is settled at the hand-over, with the answer that tree has, which is no group.
A hand-over the earlier release makes while the rollback holds is settled by nothing: that release writes `handed_over_from` and knows no `memory_carried`, and 20261104153554's backfill ran before the rollback, so such a child is drawn at its first open after the upgrade back.
To settle those hand-overs as this release would have, run the backfill once more against the daemon's database with no daemon of the project running, after the earlier release stops and before this release starts again; the column is still there from the first upgrade, and the statement touches only rows with no draw:

```sql
update issues set memory_carried = true
where handed_over_from <> '' and memory_drawn_at is null
  and exists (select 1 from tree_lifecycles l
              where l.project = regexp_replace(lower(issues.project), '[^a-z0-9]', '', 'g')
                and l.tree = issues.handed_over_from);
```

**The issue key in a pane's commits (daemon API contract 52).**
A release at contract 52 tells a pane the issue key it stamps into its commits, `LEGION_ISSUE_TRAILER`, whenever `projects.<KEY>.commit_issue_trailer_repos` names the repository that pane works:
the pane's jj then appends a `Dispatch: <KEY>` line to every commit made in any jj workspace of the clone the pane's workspace belongs to, after the `Omp-Session:` and `Legion-Role:` lines it appends to every commit, so a squash landing that branch carries the issue key in its message.
In a Kubernetes issue pod that clone is the pod's own, so its workspaces are the issue's working copy and, from the release that adopts a task's branch on, each task's working copy beside it.
Under tmux it is the one clone of the repository on the host, and every issue's working copy of that repository is a workspace of it, so a commit the pane makes in another issue's working copy of that repository carries this pane's key too.
The scope cannot be narrower there: jj matches it as a path prefix, and a task's working copy, from that release on, sits beside the issue's under a name of its own, as every other issue's working copy does.
`legion.yaml` names no other repository of the project, since the daemon takes each issue's repository from Dispatch, and this key names repositories of its own:
a pane stamps the commit when its launch's repository is one of the names, and the daemon compares the list with nothing at boot, so a misspelled name stamps no commit and no line says so.
The variable is the runtime's own under both runtimes, so `runtime.kubernetes.pod.env` and `runtime.tmux.pane_env` are refused for setting it, and a pane of a repository the key does not name is told nothing and carries the session and role lines alone.

To roll this release back to contract 51, put `legion.yaml` back without `projects.<KEY>.commit_issue_trailer_repos`, which the earlier release refuses as a key it does not know (`unknown key projects.<KEY>.commit_issue_trailer_repos`), and re-pin it.
There is no SQL to run and no column to drop: the change adds no store migration, and no record holds the key or the trailer.
What the rollback costs is the line:
a pane of the earlier release is told no key and stamps none, so no commit it makes carries the issue line, and a base branch that requires the issue line in the commit that lands refuses such a branch until a role describes a commit of it with that line by hand.
The commits already stamped keep their line: it is in their messages, which nothing rewrites.

**The phase entry (daemon API contract 94).**
A release at contract 94 holds the work a role is owed as numbers of the record rather than as one token carried on one outbox row.
`phases` carries `entry`, `entry_task` and `entry_raised_at` — the entry the role of the issue's current phase stands on, the work of that entry, and when the transition raised it — and `claims` carries `given_entry` and `served_entry`, the entry of the last task the claim was queued and the entry its worker confirmed, with `pending_task_deliveries.entry` carrying the number from the start row to the claim.
An issue of `GET /legion/v1/state` carries `phaseEntry` and `givenEntry` for the role of its current phase (`record.Issue.RunWorkerAt` in `internal/record/step_starts.go`).
At `step`, that is the selected running step's role, including a role the deployment defines.
The daemon sends the entry's own work to every role whose claim stands below its entry, on each admission pass and on a sweep of its own each minute.
Both keys are absent together for an issue in a phase no role works — `awaiting_person`, `awaiting_children`, `done` and `held` — and each is absent where it is 0 (`internal/api/state.go`), so an issue whose role the daemon holds no claim row of carries `phaseEntry` alone.
A root at `admitted` carried neither key at contract 94, when that phase had no working role.
From contract 146 that phase is the architect's, so such a root carries its architect's two numbers by the same rules, and the two times the next paragraph names by its own.
A caller from a pod whose claims record a contract below 94 is served the issues without either key (`withoutPhaseEntries` in `internal/api/shaping.go`).
Store migration 20261111225552_phase_entry adds the six columns, fills them from the assignment token the release before it minted at each phase change (a role that release had handed work stands at entry 1, with the task of the start row its issue still owes it), stamps that entry into the payload of each of those start rows, and drops the three columns that token was held in:
`phases.assignment`, `claims.serving_assignment` and `pending_task_deliveries.assignment`.
From store migration 20261207052831_step_runs on, a phase worker's entry is its run's (`step_starts.entry`, `entry_task` and `given_task`, with the run's start moment as the moment the entry was raised), and every reader of it reads the run: the `phases` entry columns of a worker's row keep what the release before wrote, and the architect, which runs no step, keeps its entry on its own `phases` row.
From that migration on, `record.Issue.RunWorkerAt` selects the first running step at the issue's phase with an open run, in task id order.
If none has an open run, it selects the first running step there.
It uses the selected step's role.
With no running step there, it uses the architect at `admitted` and no role elsewhere.

**A root's architect in the phase entry (daemon API contract 146).**
A release at contract 146 gives a root's own architect a `phases` row, and each start that hands that architect work it was not on raises the row's entry and writes the entry's task, as a phase worker's start does.
An issue of `GET /legion/v1/state` carries two more keys beside `phaseEntry` and `givenEntry`: `entryQueuedAt`, when a task of an entry was first queued to a claim, and `entryConfirmedAt`, when a turn of that claim's worker first confirmed one.
Both are read from the claim's own record of its handshake of the last entry it was queued a task of (`internal/projection/project.go`), so both stay after the turn that confirmed the task has ended and the task is retired.
A tree's own root carries its architect's handshake whatever phase it stands in, through `awaiting_person` and the phases a phase role works, where `phaseEntry` and `givenEntry` are that role's;
any other issue carries the handshake of the role of its current phase.
Both are absent where no entry was queued to that claim in the issue's current generation, so a root re-admitted carries neither until its new architect entry is queued, and `entryConfirmedAt` alone is absent while no turn has confirmed a task of the entry.
A caller from a pod whose claims record a contract below 146 is served the issues without either time and without `architectStalls` (`withoutEntryTimes` in `internal/api/shaping.go`).
The daemon wakes the project's controller with `architect-stalled on <KEY>`, once for each arm in each run of the root:

- the architect took nothing: the task of the entry its `phases` row names stands queued to its claim with no turn confirming it, more than ten minutes after the later of its first queueing and the moment the claim's agent last said it was ready (`claims.last_ready`).
  The claim keeps one such moment, for the entry it was last queued a task of: when that entry's task was first queued (`claims.handshake_queued_at`), so a task the daemon sends again for that entry is counted from that first queueing and not from the send.
  While the claim is ready, working or idle, which is when its agent can take a task, the task counts from the later of its entry's first queueing and the agent's last ready; the states below count it otherwise.
  While the claim is queued, launching, registered or `shim_connected`, the task counts nothing: a launch that the wake pacing holds back stands `launching`, so an architect far back in a long wave of launches, such as the one a resume lets out, raises no wake for the time its launch waits.
  A process of the claim that dies or that the daemon replaces in the middle of a turn of that task — a crash, an out-of-memory kill, a relaunch onto the current plugin, a stalled turn the daemon ends — leaves the task to be sent again to the relaunched agent, whose ready counts it again, so the relaunch of an architect that was working its task raises no wake.
  While the claim is failed, a task that such a death or replacement took back from its turn counts nothing, and any other task counts from its first queueing.
  A task the root's own record has superseded — one that carries an entry, of a run before its generation or of an entry its `phases` row has moved past — raises this arm not at all: the daemon writes the start of the entry the row names instead, and that start's task takes the held task's place.
  A task that carries no entry, such as a resume task (`Engine.ResumeTask`), raises it not at all either.

- the architect's claim cannot be reached: the claim is failed and no start of the root's run is the daemon's next move for it, or no architect claim stands, no start of one was queued in the last ten minutes, and the work of the entry has waited the same ten minutes.
  A start the outbox is running is that next move, and so is a start queued in the last ten minutes unless it has already run against the claim and left it failed.
  A start that has run and left the claim failed, which the outbox runs again on its backoff while every launch fails, holds no wake back, and neither does one that has stood owed past the ten minutes without running.
  A root waiting on a person raises it as any root does, and its reason says the root waits, because the daemon queues the next start of its architect only when that wait is answered.

- the root is slow before its gate: it still stands at `admitted` with no design-gate step registered 90 minutes after its admission or its architect's last raised entry, whichever is later.
  After a pause, it counts from no earlier than the architect's last ready after the pause's end (`claims.last_ready`), so it counts nothing while the architect's launch still waits in the wake pacing's queue.
  Once a turn of the architect has confirmed a task of that entry, it counts from no earlier than that first confirmation (`claims.handshake_confirmed_at`), which comes after the pacing let the architect's launch out.
  So the time an architect waits for its launch in the pacing counts only while no turn has confirmed its entry's task, and an architect that has confirmed none in 90 minutes has something other than the queue wrong with it, such as a start that never ran.

The daemon reads the three arms on every admission pass, and its sweep of each minute runs while an arm holds that no wake has told yet, so in a project where no other fact arrives the controller is woken within a minute of the arm holding.
While no controller is registered for the project, the daemon marks no arm told and queues no wake, and its sweep does not run for an arm alone, so the first pass after a controller registers tells it.
Each tree root of `GET /legion/v1/state` carries `architectStalls`, the arms that hold for its architect at that read (`took-nothing`, `claim-unreachable`, `slow-before-gate`), whether or not the controller was told of them.
The daemon reads them by the same rules as the wake, and the plain `legion state` prints them, with each arm's words, on its line of the roots a wake names, which names a root for nothing else, whatever its two numbers say.
While the project is paused the daemon reads no arm, and after a pause each arm counts its time from no earlier than the end of the latest pause ([Pausing a project](pausing-a-project.md#pausing-a-project)).
With or without a pause, the first arm counts no time in which the architect's launch waits in the wake pacing; the third counts such time only while no turn of the architect has confirmed its entry's task, and after a pause none before the architect's agent is up again.

Store migration 20261113181500_architect_stalled_notices adds `architect_stalled_notices`, which marks each wake told.
Store migration 20261113182000_architect_entry_upgrade settles every root architect of the release before it at entry 1, on its row and on its claim, so the upgrade sends no running architect a first task.
It marks the first and the third arm told for each root whose run has started, which is a root whose status is not `todo`, so the upgrade wakes the controller for none of them.
The status is what says it, because a re-admission sets a root to `todo` and the promotion that starts its run sets it to `in_progress`, while the architect claim's generation counts its launches and not the root's runs.
A root still waiting in the line at `todo` is marked for no arm, whether it was re-admitted before the upgrade or carried out of another tree with that tree's slot, so the arms of its next run wake the controller as any run's do.
Store migration 20261114020537_claim_entry_handshake adds the four `claims.handshake_*` columns that hold a claim's handshake, at defaults that name no entry.
The state of such a root carries its two numbers and neither time, since the upgrade queues no task and records no handshake.
Store migration 20261114061900_phase_entry_verbatim adds `phases.entry_verbatim`, the mark that the sweep sends a root architect's entry again as written, which the resume of a root a person answered sets and every other raise of an entry clears;
every row it finds takes the default, false, which the sweep derives again.
The same mark keeps a root that the answer's own admission pass promoted past `admitted` in the sweep's reach until its architect's claim is given that entry, so a start of the resume that reaches no claim is written again.
The release that adds the contract entry 20261125181104 replaces that mark with `phases.entry_awaiting`, the wait the resume answered, from which the sweep renders the entry's task again when it sends it, and drops `phases.entry_verbatim` (store migration 20261118073048_phase_entry_awaiting, under contract entry 20261125181104 below).

To roll a release at contract 146 back to contract 87, run the ways back that [The ways back a rollback runs](the-ways-back-a-rollback-runs.md#the-ways-back-a-rollback-runs) prints, in that order, with every daemon of the database stopped.
Before them, take the non-SQL steps of every release the rollback crosses, including removing keys an earlier loader refuses and draining work that requires a running daemon.
Contract 144, cybermonklabs/legion#4021, is the release just before this one, and its own section, [Rolling back below the release that guards an issue pod's memory](../rollbacks/sections/rolling-back-below-the-release-that-guards-an-issue-pods-memory.md#rolling-back-below-the-release-that-guards-an-issue-pods-memory), gives its way back: take `runtime.kubernetes.memory_guard` out of `legion.yaml` before the earlier image is pinned, since a release before it refuses the key by name, and run no SQL.
It adds no store migration, and the note its guard sends is a `role_message` outbox row, a kind a release before it already decodes.
No release declares 142 or 143: the contract went from 141 to 144 in that one change, so a rollback from 144 to 141 crosses no other contract.
Contract 141, cybermonklabs/legion#3575, has its own section below, which gives its way back: put `legion.yaml` back without `projects.<KEY>.experiments`, which a release before it refuses as a key it does not know, and run no SQL.
Its one migration, `20261111045636_experiment_assignments.up.sql`, adds the table `experiment_assignments`, which a release before it names in no statement, so that release boots with the table and its rows in place.
No release declares 138, 139 or 140: the contract went from 137 to 141 in that one change, so a rollback from 141 to 137 crosses no other contract.
Contract 137, cybermonklabs/legion#4046, has no section of its own here: it adds no migration, and a daemon before it refuses `impersonate_service_account` as an unknown key, so a rollback below it takes back `legion.yaml`, the daemon and the worker image together, as [Selecting the store](selecting-the-store.md#selecting-the-store) says.
Contract 199, cybermonklabs/legion#4495, has no section of its own here either: it adds no migration, and a daemon before it refuses `writer_audience` as an unknown key, so a rollback below it first turns the member off on this release: it restores the account's grant to the pod's own principal where the deployment removed it, removes `writer_audience` and restarts the daemon, which replaces every pod that carries the member, and only then takes back the daemon and the worker image together, as [Selecting the store](selecting-the-store.md#selecting-the-store) says.
A daemon before it reads no fifth flag, so a rollback that skips that first step stops the controller until its Sandbox is deleted and fails the claims of every issue pod created under the member.
Contract 133, cybermonklabs/legion#3937, has no section of its own here either: its one migration, `20261112070503_pull_request_state_read_at.up.sql`, adds the column `pull_requests.state_read_at` at a default every row takes, which a release before it neither reads nor writes, since its pull request reads and its insert name each column they touch, and its header gives no step.
Neither has cybermonklabs/legion#3983, which landed after it at the same contract: its one migration, `20261113082415_claim_ended_work.up.sql`, adds the nullable column `claims.ended_work`, which a release before it names in no statement, and its header gives no step.
Contract 132, cybermonklabs/legion#3715, has no section of its own here either: its one migration, `20261111214351_issue_released_for_wait.up.sql`, adds the nullable column `issues.released_for_wait_at`, and its header gives no step, since migrations here are forward-only.
Contract 123, cybermonklabs/legion#3793, has no section of its own here either: the header of its migration, `20261113090512_phase_entry_moved_back.up.sql`, gives its steps, which are none at the rollback and one statement before a roll-forward across it.
A rollback past the release whose owner's plan picks the steps, the release that rates each plan, the release that records each step or the release whose deployment defines roles also takes the non-SQL steps of that release's own rollback page.
The phase entry's way back is the last paragraph of the header of `20261111225552_phase_entry.up.sql`.
It restores the assignment columns the earlier release reads, strips the entry keys that release refuses, drops the entry columns and deletes its own version row so the roll forward fills the entries again.
The header of `20261114061900_phase_entry_verbatim.up.sql` carries the shared way back for that migration and `20261113181500_architect_stalled_notices`, `20261113182000_architect_entry_upgrade` and `20261114020537_claim_entry_handshake`; their headers explain what the rollback loses and what their re-armed migrations reconstruct at the roll forward.
To roll contract 146 back to contract 144, run only the ways back printed for that target: it keeps the phase entry.

**Rolling back or recovering controller publication.**

See [roll back controller publication](../rollbacks/20261201022639_project_controller_publish.md#roll-back-controller-publication).
See [recover a controller publication revision](../rollbacks/20261201022640_controller_publication_revision.md#recover-a-controller-publication-revision) after a reset or restore.

**Each issue's experiment assignments in the state (daemon API contract 141).**
A release at contract 141 carries, on every issue of `GET /legion/v1/state`, `assignments`:
one `{experiment, variant, mode, drawnAt}` per experiment answer that applies to that issue (contract 220 adds `plan`, the group an experiment's arm set at the draw, where the arm names one), in the order the project's file declares the experiments:
first the `memory` block's experiment, `settings.projects.<KEY>.memory`, which every project declares — at mode `off` where its file writes no block — unless `settings.projects.<KEY>.experiments` names `memory` itself;
then the experiments `settings.projects.<KEY>.experiments` names, in its order;
then any experiment the file no longer names, in the order of their names.
An issue carries its tree's answer for an experiment whose unit is the tree, and its own answer for one whose unit is the issue.
`variant` and `mode` ride whatever they hold, the empty string included, and `drawnAt` is absent where the row holds no instant:
that row — no arm, no mode, no instant — is a hand-over settling a child at no arm for an experiment the tree it left held no row for, which is how a reader tells a unit settled at no arm from a unit never drawn, which is no row at all.
The key is absent from an issue no experiment holds an answer for, so the wire carries no empty list, and absent from every issue of the body a caller in a pod whose claims record a contract below 141 is served.
The three memory fields of contract 49 answer exactly as they did and no reader of them changes:
they are now read off the answer of the experiment named `memory`, whichever spelling declared it, and only where that row records a draw.
`settings.projects.<KEY>.experiments` is a key new in this release, and every project carries it: `[]` for a project whose file declares no experiment under that key.
Store migration 20261111045636_experiment_assignments adds the table those answers are rows of, `experiment_assignments`, keyed by the issue key and the experiment name, written once and never updated, and back-fills it from the four `issues.memory_*` columns:
every root holding a draw (`memory_drawn_at` is not null) or a hand-over's mark (`memory_carried`) takes one row, experiment `memory`, unit `tree`, with its mode, its instant and its mark verbatim and its group as the variant, but for one normalisation: a group drawn under mode `off`, which that column holds as the word `none`, becomes the empty variant.
The four columns stay in the schema exactly as they stand, this release writes none of them, and a later release drops them.

To roll this release back to contract 137, put `legion.yaml` back without `projects.<KEY>.experiments`, which the earlier release refuses as a key it does not know, and re-pin it.
There is no SQL to run and no table to drop:
the earlier release names neither `experiment_assignments` nor its rows, so it boots with the table in place, reads nothing of it and writes nothing to it, and an upgrade back to this release reads the rows it left.
A `legion` of this release kept through the rollback reads the rolled-back daemon's `memory` line as the earlier release's own `legion state` prints it: that daemon serves no `assignments`, so the line counts every issue whose `memoryGroup` is set, by that group and its `memoryDrawMode` (`experimentLines` in `packages/daemon/cmd/legion/main.go`).
What the rollback costs is the arm of every tree drawn after the upgrade, and the record of it.
The earlier release draws into `issues.memory_*` only where it creates a tree's lifecycle row (the `if lifecycle.Created` branch of `(*Admission).promoteHolds`, `internal/admit/admit.go` at `legion-v20.20.0`), and the lifecycle row of every tree drawn after the upgrade exists already, so the rolled-back daemon creates none of them again and re-draws nothing;
it changes arms all the same.
That release decides a launch's memory from `issues.memory_group` alone (its `treeMemoryGroup`, `issue.MemoryGroup == "memory"`), and this release writes no `memory_*` column, so a tree drawn into the `memory` arm after the upgrade has an empty `memory_group`:
its next role starts without the memory overlays and without the memory instructions, and the tree runs the rest of its life in the other arm than the one it was drawn into.
The record goes with it: that tree's answer is in `experiment_assignments`, which the earlier release names nowhere, so it reads as undrawn there for the rest of its life — its lifecycle row is never created again, so nothing ever writes the columns for it — and the measurement job loses its exposure.
The trees drawn before the upgrade are untouched: their columns are the back-fill's source and still hold their draw, so they keep their arm and read exactly as they did.
The earlier release writes `issues.memory_*` in a second place, the hand-over, and that costs the children handed over out of those trees too.
Its `(*Admission).readmit`, in the same file, calls `record.Store.CarryMemory` (`internal/record/store.go` at `legion-v20.20.0`) for every child that leaves another tree, and `CarryMemory` copies the old tree's root's `issues.memory_*` onto the child and marks it carried wherever that tree holds a lifecycle row.
A tree this release drew holds one and holds empty columns, so a child handed over out of it while the rollback holds is copied no group, no mode and no instant, and marked carried:
it is settled at no group, and the earlier release never draws it, since its `DrawMemory` passes over a carried root.
Rolling forward does not undo that for a child whose own tree the earlier release opened during the window, and does for one whose own tree no release has opened yet.
The back-fill does not run again, so neither child holds an assignment row.
The child whose tree the earlier release opened has a lifecycle row that stands, so this release never draws it either:
it comes back in no arm, whatever arm the tree it left was drawn into, and the copy by hand below gives it only the settled row, which is no variant too.
The child whose tree no release has opened is drawn by this release at its first open after the roll forward (the `if lifecycle.Created` branch of `(*Admission).promoteHolds`), as any new tree is, unless the copy by hand below reaches it first:
that copy takes the child's carried mark too and writes it the settled row, at no variant, and the draw at its first open then writes nothing over that row.
Rolling forward again costs the window the earlier release ran for.
A tree it drew in that window has its answer in `issues.memory_*` alone, and the back-fill runs once, at the first deploy of the migration, and not a second time:
this release finds no row for that tree, runs it in no arm — so it too changes arm mid-life — and settles the children it hands over at no variant.
Copy those trees over by hand before reading the exposure again, with the back-fill's own `select` and `on conflict (issue_key, experiment) do nothing`, since the rows copied at the first deploy stand.
Every answer a project's other experiments drew is in that table alone, so the rolled-back release reads none of them, and a project that still declares `experiments` is refused at load until the key is taken out.

**The identities of an issue's roles in each role's process (contract entry `20261125161436`, `role-identities`).**
A release that carries contract entry `20261125161436` tells every workflow role's pane and pod `LEGION_ROLE_IDENTITIES`, the git identity of each role of the issue.
Its value is one JSON object from each role to the `name` and `email` that role's App commits as, keys sorted.
The daemon writes it from the identities it already resolves for each role.
A launch whose other App's lease cannot be minted still happens: its table holds the roles of its own App alone, the daemon logs a warning naming the claim, that App and the error, and the step leaves the author of a commit whose trailer names a role left out as it is.
The controller gets none, and `legion controller start` drops one it inherits.
The push step of `legion jj` reads it before each `jj git push`, and gives a commit the push sends the author of the role that the commit's first `Legion-Role` trailer names, with the exceptions that [Worker image](worker-image.md#worker-image) names.
The variable is the daemon's own under both runtimes, so `runtime.kubernetes.pod.env` and `runtime.tmux.pane_env` are refused for setting it, and so is a provider key of that name.

To roll this release back to a release without that entry, re-pin the earlier release, with no change to `legion.yaml`.
There is no SQL to run and no column to drop: the change adds no store migration, and no record holds the table.
What the rollback costs is the step:
the earlier daemon tells no role the table, so the step does nothing, and a commit can again reach the remote with another role's App as its author.
A tmux daemon rolled back leaves `<state_dir>/bin/jj`, which runs a `legion jj` command that the older `legion` does not have, so every pane's `jj` fails until the operator deletes that file (`docs/deployment.md`, "What a pane's `gh`, `git` and `jj` are").

**An issue's repository follows the one Dispatch resolves it to, and the reminder asks the daemon what a claim owes (daemon API contract entry 20261125181104).**
The release that adds the contract entry 20261125181104 (`packages/daemon/internal/api/contract_20261125181104_repository-correction.go`) carries three changes to what the daemon and its plugins exchange and store; `legion version --contracts` prints that entry's number in the build it runs from.

The first is on every issue of `GET /legion/v1/state`.
The release moves a recorded issue's repository onto the one Dispatch resolves the issue to, rather than keeping the repository the record was written with, and says so in four keys.
`repoBefore` and `repoCorrectedAt` are the repository the issue left and the moment the daemon applied the correction.
`repoChangePending` and `repoChangeReason` are a repository Dispatch has named that the daemon has not applied and why it has not, which is how a record that still names the old repository says why it does when GitHub answered the change's reads.
While GitHub does not answer them, nothing waits on the record, and the daemon reads the issue again until GitHub answers.
Each pair is present or absent together, and an issue no correction has reached and nothing waits on carries none of the four.
The issue's `pullRequest` is read beside them and takes no new key: a correction moves the issue's record alone, so `pullRequest.repo` is the repository the pull request was opened on, and an issue whose `repo` and `pullRequest.repo` name two repositories has open work on a repository it has left, which the daemon applies no GitHub event of to the issue any more.
From the release of migration `20261204192929_pull_requests_by_repository_and_number`, the state serves such a pull request in no view, neither as the issue's `pullRequest` nor in its `pullRequests`, and the issue's next task names it.
A caller below that entry's number is served every issue with the four stripped (`withoutRepositoryCorrection`), so a pod of the release before this one reads the state as it always did.
The daemon places a plugin that states its contract in the `Legion-Plugin-Contract` header by that contract, as every plugin from contract 193 on does, and one that states none by the claims of its pod.

The second is a claim route, `POST /legion/v1/claims/owed`.
It takes the claim token, session and secret that `claims/activity` takes, and answers `{"owes": <bool>, "work": <string>, "architect": <claim token>}`: whether the claim owes work now, read from the issue's record, what that work is called (`the testing phase of LEGION-208`, `the production check of LEGION-208`), empty when nothing is owed, and the architect claim that owns the claim now.
That architect is the issue's own architect while its claim holds its role, else the nearest architect above the issue whose claim holds its role, else the tree root's, which is the architect the daemon's own notices of the issue reach.
`architect` is present for a phase worker on an issue the daemon records, whether or not the claim owes work, and absent for an architect, the controller, a failed claim and an issue the daemon does not record.
The reminder's architect notice and the stall watch's notice of a stuck call go to the architect it names.
The claim owes work only while the record holds that work open for the claim's role, and only where the completion route would take the claim's completion of it (`owedBy`, `packages/daemon/internal/api/owed.go`).
So a role whose completion stands owes nothing.
A planner, tester, reviewer or merger that the daemon told to wait while another role merges the base forward owes nothing until that merge lands, the pull request closes, or the implementer is told the merge is no longer its work.
A merger that the daemon asked to merge the base forward in `merging` owes that phase, since the merge is its own work (cybermonklabs/legion#4979).
A claim behind the entry its phase is on, or serving no run of the issue's current generation, owes nothing until the task of that entry reaches it.
The end-of-turn reminder of both harnesses asks this route at each turn's end and keeps no phase of its own.
It reminds only a claim the answer says owes work, and a read that fails or gets no answer within 3 seconds reminds no one (`UNREAD_CHECK`, `packages/pi-shared/src/phase-reminder.ts`).
The reminder tells a worker whose `handoff_complete` the daemon refuses `HANDOFF_NOT_CURRENT_PHASE` or `HANDOFF_NOT_CURRENT_STEP` to do nothing more for that work, since the daemon sends any next task itself (`owedReminder`, `packages/pi-shared/src/phase-stall.ts`).
A check report refused `CHECK_NOT_OPEN` gets one of two answers, and the reminder gives each its own instruction.
Each answer comes in the route's words (`checkReport`, `packages/daemon/internal/api/handoff.go`) or, when the check changes between the route's read and the fact's transaction, in the engine's (`checkReported`, `packages/daemon/internal/workflow/check.go`).
When the answer says that the issue has no open production check, the reminder tells that worker to do nothing more for that report.
When the answer names an open check that opened at another time than the report's `check_opened_at` (for example, a check that a later merge opened), the reminder tells that worker to report again with `check_opened_at` and `look_id` from its newest task of that check's current look, which the answer names, and to do nothing more for that report when it holds no task of that look, since the daemon sends any next task of the check itself.
The reminder keys each instruction on what the answer means, not on its words, as `owedReminder`'s doc comment says.
A worker whose only task is of the check that a later merge replaced holds no task of the open check until the daemon sends it.
A check report refused `CHECK_LOOK_NOT_OPEN` gave a look id that is not the id of the current look (`checkReport` and `namesCurrentLook`, `packages/daemon/internal/api/handoff.go`), so the reminder tells that worker to report again with `check_opened_at` and `look_id` from its newest task of the current look that the answer names when that task gives a `look_id` other than the one it gave, and otherwise to do nothing more for that report, since the daemon sends any next task of the check itself.
A `HANDOFF_ALREADY_RECORDED` answer while the reminder still comes means the daemon keeps the refusal of an earlier completion at the same commit and took none.
A completion's key holds no handoff record, so a new report makes no new key (another report under the same key is refused `HANDOFF_RETRY_CHANGED`), and the reminder tells that worker to read its record with `read_record` and the refusal its first completion got, and to tell its architect.
A plugin below that entry's number calls no such route, and nothing else of the claim wire changes.
`packages/contracts/src/legion-api.ts` holds the two bodies as `LegionOwedRequest` and `LegionOwedResponse`.

The third is the resume task of a root a person answered, which the daemon now writes at each send rather than when it queues the task, because the design gate can move in between.
The outbox start that queues such a task carries the wait it answers as `awaiting` (`record.SuperviseRequest.Awaiting`) and no task text.
The claim's held delivery carries that wait in `pending_task_deliveries.resume`, and its task text stays empty until the daemon sends it.
The sweep's send of such a resume again, for a claim its start never reached, writes that same start from the wait the architect's `phases` row keeps, so that task is written when it is sent too, and a changes request the person's approval has answered since is not told as standing.

The release's image pins the same Oh My Pi as the release before it, `18.18.6-sami.20261127-055727` (`.omp-pin`, which cybermonklabs/legion#5813 pinned), whose refusal of a prompt sent while the agent is busy carries `code: "session_busy"`, on the refusal and on the prompt's result, as every build from `18.18.6-sami.20261118-035823` on does.
This release reads a busy agent from that code and never from the refusal's words.
Such a prompt charges the claim nothing, and its task is sent again when the turn ends.
A pod still on an image older than `18.18.6-sami.20261118-035823` moves onto this image only at its update round, and until then its Oh My Pi sends that refusal with no code.
The daemon reads it as busy all the same, charging nothing, when its own record holds the claim working or when the agent answers `get_state` that it is streaming.
While the daemon's record does not hold the claim working, an agent on such an image is still charged in two cases until its pod's update round: it does not answer `get_state` within the RPC bound, or its turn ended between its refusal and the `get_state` ask, as a notice's turn can when the refusal came during its pre-turn work.
Its refusal is then charged as unrecognised, and its prompt's result as a prompt that ran no turn.

Store migration 20261112012123_issue_repository_correction adds the four `issues` columns the repository keys are read from: `repo_before`, `repo_corrected_at`, `repo_change_pending` and `repo_change_reason`.
It adds `claims.update_repository` too, the repository the pod of a claim's update round was built from, and `claims.update_repository_round`, the round that name was written with, which the daemon reads the name for alone.
The daemon writes that name at the open of every round, whatever drift opened it, and leaves it empty where the pod names no repository.
Where the issue's record has left that repository when the daemon writes the message on an issue whose pod went before its round was over, or the message of a round's replacement that could not wait for a role, the message names that repository's issue branch, and its workspace where the pod's disk is a kept volume that is still there, beside the repository the record holds then.
Where the daemon cannot read the record then, the message names that repository's issue branch and workspace all the same, and says that it could not read the repository the record holds, rather than send each role to origin, which a correction can have moved.
It adds `claims.working_repository` as well, the repository whose workspace a claim's running process was started in, and `claims.working_repository_incarnation`, the incarnation of the process that name was recorded for, which the daemon reads the name for alone.
The launch that records a process writes the name: the repository the pod the process runs in was built from, and the repository the launch was built for under `runtime: tmux` and where the daemon cannot read the pod.
Every phase task the daemon sends that process names that repository's workspace in its `Working copy:` line.
So after a correction of the issue's repository the line names the workspace of the repository the issue left until the role's next launch, and the new repository's from then on: under `runtime: tmux` until the pane is launched again, and under Kubernetes until the relaunch into the pod the update round builds.
A role launched into a live pod of the repository the issue left is told that pod's workspace, which is the clone it works.
The name is null for a claim that records no process and for every row already there, and such a claim's tasks keep the line they were composed with until this release launches it.
Every row already there takes each column's default.
The migration alters `issues` and `claims` and nothing else, so it applies whether it runs before or after [20261123050533_idle_release_keeps_no_workspace](../rollbacks/20261123050533_idle_release_keeps_no_workspace.md#rolling-back-the-release-that-keeps-no-saved-workspace): a store that ran that migration before this release reached it applies this lower version late, as the store applies every missing lower version.
Store migration 20261112215432_delivery_resume adds `pending_task_deliveries.resume`, null for every delivery but a resume task's, and `parked_decisions.seq`, Dispatch's sequence of the review a kept spec decision records, so the daemon orders it against the gate's approval by Dispatch's order and not by two clocks.
A design decision's notice now carries where Dispatch recorded the review (`review`, `record.Notice.Review`), and a kept spec decision takes its time and sequence from it.
It carries the document reviewed too (`artifact`, `record.Notice.Artifact`), and the parked-decision `controller_notice` that relays one carries both as the notice did, so the publish of a relayed changes request asks whether the person's approval followed that review of that document, and the approval of a document the step's gate has moved to answers no review of the one it left.
`parked_decisions.artifact`, which the same migration adds, keeps that document with a kept spec decision, the empty string on every row already there, so a start, a catch-up and a clear of a generation ask the kept decision of the document reviewed as the publish asks its relay, and a row kept with no document is asked of whichever document the gate holds.
`parked_decisions.version`, which the same migration adds, keeps the version the person reviewed (the notice's `version`, `record.Notice.Version`) with a kept spec decision, null on every row already there, so a start, a catch-up and a clear of a generation ask the kept decision at that version as the publish asks its relay, and a row kept with no version is asked at the version the gate holds approved.
The `basis-changes-requested` notice that tells an ancestor's architect of a person's changes request on the ancestor's document carries `review` and `artifact` too, and is asked the same way, of the ancestor's own gate, when it is queued, when it is delivered and at a clear of its generation; the root's copy carries both as well and stands, since it names a document no gate of the root holds.
The same migration adds `issues.awaiting_answered_version`, the version a changes request reviewed or an approval approved, `issues.awaiting_answered_artifact`, the document the answering act was of, and `issues.awaiting_answered_step`, the design step whose gate held that document.
The daemon reads these as one `record.AnsweredDocument` only when `issues.awaiting_answered_document_at` matches the answer's time.
The resume reads the reviewed version as a number, not from the answer's display text.
It asks about the answering document on its recorded step even if that step holds another document now or differs from the step the resume speaks of.
The migration gives each wait a changes request answered before it its version, read once from the detail every earlier release wrote (`version <n>: "<reason>"`).
Every other row keeps the version null, and every row keeps the document and the step null.
The resume asks about an earlier approval at the version the gate holds approved, of the document the wait names on the step whose gate holds it, or of the step the resume speaks of where it names none.
Store migration 20261118073048_phase_entry_awaiting adds `phases.entry_awaiting`, the wait a resume answered, kept on the architect entry that resume raises, and drops `phases.entry_verbatim`, the mark it replaces ("A root's architect in the phase entry (daemon API contract 146)" above).
Every row that mark was set on takes the empty wait, `{}`, since the release before kept the resume's text and no wait: a send of such an entry again names a person's act on the root, then how the gate and the asks stand.
Every other row takes null.
Store migration 20261122212816_readmitted_approval_artifact adds `readmitted_approvals.artifact`, the document whose approval a root's re-admission kept for its architect's next start (`record.KeptApproval.Artifact`, the gate's document at the keep).
The start asks that approval of that document, as it asks a kept decision of the document reviewed, and names it while the step has no gate row, which the re-admission's clear leaves until the new generation registers the step, or while the gate holds that version of that document approved.
Every row already there takes the empty string, and such a row is asked of whichever document the gate holds, as before.
A root architect's start and a catch-up that name a kept approval carry the document too, as `artifact` beside the approval's `step`, `approved` and `latest` (`kept.artifact` on a `supervise` start, `catch_up.kept.artifact` on a catch-up `notice`).

This release also ends the waits on an accepted parent's approval request before the daemon writes `in_progress` over the parent's accepted Dispatch status, which it writes as the parent enters `awaiting_children` (`endsAcceptedBases` in `internal/workflow/awaiting_children.go`).
In the transaction that queues that write, the daemon reads whether the parent is accepted, and where it is, it ends each step of another root that waits on the parent's request, naming the acceptance as the pending-basis seed's read names it.
A seed that the same event queued can run after the write and read the parent at work, so without this end such a wait would outlive the acceptance.
A step already open on that approval stays open.

cybermonklabs/legion#9231 adds the store migration `20261212082621_tree_locks` (the functions `legion_tree_scope`, `legion_take_trees` and `legion_take_exclusive`) and the `legion.yaml` key `fact_scope`, `tree` (the default) or `serial`, read once at boot.
In #9231 the two values behave the same: every write the daemon makes takes the project barrier exclusive, as every earlier release took its one fact lock; `tree` lets writes of different issue trees run together only from the release that scopes facts to their trees (INFRA-9065 C3), and `serial` is then the way back to one write at a time without a rollback of the image.
A rollback to an image before #9231 takes `fact_scope` out of `legion.yaml` before that image is pinned, since such an image refuses a key it does not know by name.
It takes no step for the migration: no earlier release calls its functions, and the migration's way back, the last paragraph of its header, drops them, with the daemons stopped, where an operator wants them gone.

To roll this release back, re-pin the earlier image: the release before this change, which is whichever release of `main` precedes this change's entry.
`main` holds twelve contract entries before this change's: `20261125161436` (`role-identities`), `20261125181543` (`look-names-its-check`), `20261125211005` (`wake-due-earliest-moment`), `20261125174608` (`cyber-policy`), `20261125180842` (`launcher-workspace-read`), `20261125161152` (`gate-basis`), `20261125182642` (`agent-actions`), `20261125181047` (`p-0-bound`), `20261125170509` (`replaces`), `20261126071719` (`workspace-init-direct-clone`), `20261125170906` (`drop-unserved-state-keys`) and `20261125174131` (`state-seq`), in that merge order.
The rollback image speaks contract 287, the contract of cybermonklabs/legion#4432, the release whose daemon publishes its state changes as events and whose Dispatch takes them in place of a minute poll.
`legion version --contracts` of that image prints its entries.
It loses the end of the waits on an accepted parent's request: a release at contract 287 writes `in_progress` over the parent's accepted status and ends nothing there, so such a wait can outlive the parent's acceptance.
#4432 adds the store migration `20261126163320_state_events` and no `legion.yaml` key, so a rollback to contract 287 takes no step for it, and a rollback below it takes the steps of its own section, [Rolling out and rolling back the release that publishes the daemon's state events](../rollbacks/20261126163320_state_events.md#rolling-out-and-rolling-back-the-release-that-publishes-the-daemons-state-events).
Every image at contract 287 comes after cybermonklabs/legion#5332, the release at contract 286 whose state fixtures are the daemon's composition over a seeded database and whose plugin state schema drops two keys no daemon serves, which this release carries too.
#5332 adds no store migration and no `legion.yaml` key, so a rollback to contract 286 or below takes no step for it.
Every image at contract 286 comes after cybermonklabs/legion#5646, the release at contract 285 in which an issue pod holds one clone of the default branch and its own branches, with no feed, which this release carries too.
#5646 adds no store migration and no `legion.yaml` key; its entry changes the issue pod's `workspace-init` container, and the image probe refuses a worker image built on the other side of that entry, so the daemon and the worker image are re-pinned together.
Every image at contract 285 comes after cybermonklabs/legion#5482, the release at contract 284 in which a claim's registration names the session its new session replaces so unread Envoy messages reach it, which this release carries too.
#5482 adds no store migration and no `legion.yaml` key, so a rollback to contract 284 or below takes no step for it.
Every image at contract 284 comes after cybermonklabs/legion#5488, the release at contract 283 in which a P0 issue starts outside the admission cap, under a P0 bound set live, which this release carries too.
#5488 adds the store migration `20261125181828_p0_bound` and the `legion.yaml` key `admission_p0_bound`.
A rollback to contract 283 keeps that migration and that key; a rollback below it takes no step for the migration, which carries no way back, and takes the key out of `legion.yaml` before its earlier image is pinned, as the keys below say, and after it every P0 issue waits for a slot under the cap again.
The rollback image carries cybermonklabs/legion#5487 too, the release in which the daemon replaces its controller's session when that session keeps failing or gets old, which merged after #5488 at contract 283.
#5487 adds the store migration `20261125021636_claim_session_run` and the `legion.yaml` keys `controller_turn_bound_minutes` and `controller_session_max_age_hours`.
A rollback to an image that carries #5487 keeps that migration and those keys; a rollback to an image before it, the #5488 image and every image below contract 283 among them, takes no step for the migration, which carries no way back either, and takes both keys out of `legion.yaml` before that image is pinned, as the keys below say.
Every image at contract 283 comes after cybermonklabs/legion#4065, the release at contract 282 whose controller acts on agents and whose daemon tells a held role of a merge hold, which this release carries too.
#4065 adds the store migrations `20261115060739_claim_suspended_by_controller`, `20261115121838_drop_controller_wakes_for_nothing` and `20261126110259_merge_holds_changed` and the `legion.yaml` key `runtime.kubernetes.pod.controller_service_account`.
A rollback to contract 282 keeps those migrations and that key; a rollback below it takes the steps of [Rolling back the release whose controller acts on agents and whose daemon tells a held role of a merge hold](../rollbacks/20261115060739_claim_suspended_by_controller.md#rolling-back-the-release-whose-controller-acts-on-agents-and-whose-daemon-tells-a-held-role-of-a-merge-hold), in the order below.
Every image at contract 282 comes after cybermonklabs/legion#4592, the release at contract 281 that holds a parent's start while a child of it is open, which this release carries too.
#4592 adds the gate-basis and parent-wait migrations and no `legion.yaml` key.
A rollback to contract 281 keeps those migrations.
A rollback below it also takes the steps in [Rolling back the release that holds a parent's start while a child of it is open](../rollbacks/20261114064234_design_gate_basis.md#rolling-back-the-release-that-holds-a-parents-start-while-a-child-of-it-is-open).
Drain the waits as that section directs while the daemon still runs.
Run its statements after this release's own block restores `phases.entry_verbatim` and before the earlier image is pinned.
#5285 adds the store migrations [`20261125023041_idle_release_declines_told_pod`](../rollbacks/20261123050533_idle_release_keeps_no_workspace.md#rolling-back-the-release-that-keeps-no-saved-workspace) and `20261125023100_pod_replacements` and no `legion.yaml` key.
A rollback to contract 280 keeps those migrations; a rollback below it takes the steps for those two in [Rolling back the release that keeps no saved workspace](../rollbacks/20261123050533_idle_release_keeps_no_workspace.md#rolling-back-the-release-that-keeps-no-saved-workspace).
#5505 adds the store migration `20261125223008_claim_held_for` and no `legion.yaml` key.
A rollback to contract 279 keeps `claims.held_for` and the supervise outbox key `decided`.
A rollback below contract 279 leaves that column in place, and the way back in the header of `20261125223008_claim_held_for.up.sql` takes the outbox key off.
Every image at contract 279 comes after cybermonklabs/legion#5566, the release at contract 278 that gives message wakes priority.
#5566 adds the store migration `20261125163328_message_wake_pacing` and no `legion.yaml` key, so a rollback to it takes none of its steps; a rollback below it runs the way back in that migration's header first, with every daemon of the database stopped.
Every image at contract 278 comes after cybermonklabs/legion#5463, the release at contract 277 whose check report names its check, and after cybermonklabs/legion#5571, the release whose issue pod reserves 2 CPU and 8Gi by default, which merged after #5463 at that contract, and this release carries both.
#5571 adds no store migration and no `legion.yaml` key.
#5463 adds no store migration and no `legion.yaml` key, so a rollback to it takes none of its steps; a rollback below it runs the kept-look reset of [Rolling back the release whose check report names its check](../rollbacks/sections/rolling-back-the-release-whose-check-report-names-its-check.md#rolling-back-the-release-whose-check-report-names-its-check) first, with this release's daemon stopped.
Every image at contract 277 comes after cybermonklabs/legion#4580, the release at contract 276 that tells each role's process the git identity of every role of its issue (the paragraph above that opens **The identities of an issue's roles in each role's process**), which this release carries too.
#4580 adds no store migration and no `legion.yaml` key, so a rollback to it takes none of its steps; a rollback below it takes the one step its paragraph names, the delete of `<state_dir>/bin/jj` under `runtime: tmux`, before the earlier image's panes start.
Every image at contract 276 comes after cybermonklabs/legion#4392, the release at contract 275 in which a Legion daemon on Kubernetes writes to Dispatch as itself under `dispatch_token_broker`, which this release carries too.
#4392 adds the store migration `20261124182040_issue_pod_disks` and the `legion.yaml` keys `dispatch_token_broker` and `dispatch_token_transition_file`.
Every image at contract 275 comes after cybermonklabs/legion#5349, the release at contract 256 in which a claim's death and start failure carry their times, and after cybermonklabs/legion#5372, the release that records no release for a teardown that takes no Sandbox, which merged after #5349 at that contract, and this release carries both.
#5349 adds the store migration `20261124073512_claim_cause_times`, #5372 adds `20261124143026_issue_release_teardown`, and neither adds a `legion.yaml` key.
Every image at contract 256 comes after cybermonklabs/legion#5365, the release at contract 250 that orders the admission waiting line by priority first, which this release carries too.
#5365 adds the store migration `20261124060500_issue_priority` and no `legion.yaml` key.
Every image at contract 250 comes after cybermonklabs/legion#4960, the release at contract 246 that names each idle pod's standing hold, and after cybermonklabs/legion#4869, the release that keeps no saved workspace, which merged after #4960 at that contract, and this release carries both.
#4960 adds no store migration, #4869 adds [`20261123050533_idle_release_keeps_no_workspace`](../rollbacks/20261123050533_idle_release_keeps_no_workspace.md#rolling-back-the-release-that-keeps-no-saved-workspace), and neither adds a `legion.yaml` key.
Every image at contract 246 comes after cybermonklabs/legion#5271, the release at contract 232 in which a run of turns the provider refused fails no claim (dispatch://INFRA-4508), and after cybermonklabs/legion#5303, the release that brings a re-admitted tree's members back the first time it runs, which merged after #5271 at that contract, and this release carries both.
#5271 adds no store migration, #5303 adds `20261123224717_members_owed`, and neither adds a `legion.yaml` key.
Every image at contract 232 comes after cybermonklabs/legion#4590, the release at contract 228 that gives up on an intake message whose handling keeps failing, which this release carries too.
#4590 adds the store migration `20261120144241_intake_failures` and no `legion.yaml` key.
Every image at contract 228 comes after cybermonklabs/legion#4930, the release at contract 220 whose experiment sets how each issue is done, and after cybermonklabs/legion#5278, which merged after #4930 at that contract, and this release carries both.
#4930 adds the store migration `20261123165139_experiment_assignment_plan` and the `legion.yaml` key `projects.<KEY>.experiments.<name>.variants[].plan`.
Every image at contract 220 comes after the two releases that hold contract 219, which this release carries too, in this order: cybermonklabs/legion#4611, the release whose owner's plan picks the steps, whose store migration is `20261117034837_issue_plans`, and cybermonklabs/legion#5161, the release that runs a task's steps in any order, which merged after it and adds no store migration.
Every image at contract 219 comes after cybermonklabs/legion#4273, the release at contract 217 that guards the controller's pod's memory and runs that pod in the project's sandbox, and after four releases that merged before #4611 as well, each named below: cybermonklabs/legion#4903, cybermonklabs/legion#3995, cybermonklabs/legion#4979 and cybermonklabs/legion#4550.
So a rollback to a contract 287 image takes the steps of none of #4432, #5332, #5646, #5482, #5487, #5488, #4065, #4592, #5285, #5505, #5566, #5571, #5463, #4580, #4392, #5372, #5349, #5365, #4869, #4960, #5303, #5271, #4590, #4930, #5278, #4611, #5161, #4273 or those four.
The paragraphs below that name them are for a rollback below the contract each of them holds.
#4273 adds no store migration, and its own section, [Rolling back below the release that guards the controller's pod's memory](../rollbacks/sections/rolling-back-below-the-release-that-guards-the-controllers-pods-memory.md#rolling-back-below-the-release-that-guards-the-controllers-pods-memory), is for a rollback below it.
Take the steps in this order.
First, while this release still runs, take the steps each crossed release asks for before a rollback: let tasks in an unsupported order finish or change their plans, park trees whose criteria the earlier release would not gate, and resume a paused project.
Where the rollback crosses the release that keeps no saved workspace, drain its outbox as [its rollback page](../rollbacks/20261123050533_idle_release_keeps_no_workspace.md#rolling-back-the-release-that-keeps-no-saved-workspace) says before the four reads below, and read that drain count inside their loop too.
Then run the four reads of the first item below until none returns a row, which leaves this release's daemon stopped.
Each restart in that loop can queue rows again, so no way back runs before the loop ends.
Stop every other daemon of the database, then run the ways back [the command prints](the-ways-back-a-rollback-runs.md#the-ways-back-a-rollback-runs), in that order, including this release's own ways back.
Take the supplemental steps of each crossed release's rollback page too, such as deleting hook prompts whose move the earlier release refuses and clearing controller publication's binding.
Make `legion.yaml` one the earlier image takes, as the keys below say, and re-pin that image last for every daemon of the database.
A rollback past the controller memory guard also takes `controller_pod` out of `legion.yaml`; a microVM controller pod returns to gVisor at that image's first launch that replaces it ([Pods in microVMs](pods-in-microvms.md#pods-in-microvms)).

This release adds no `legion.yaml` key.
The contract 287 image reads the keys that contracts 213, 217, 219, 220, 232, 275, 282 and 283 added: the decided capability name `repository-cache-room`, `runtime.kubernetes.memory_guard.controller_pod`, `projects.<KEY>.default_steps`, `projects.<KEY>.experiments.<name>.variants[].plan`, `github_graphql_share`, `dispatch_token_broker`, `dispatch_token_transition_file`, `runtime.kubernetes.pod.controller_service_account`, `admission_p0_bound`, `controller_turn_bound_minutes`, `controller_session_max_age_hours`, `runtime.kubernetes.repository_cache.bucket` and `runtime.kubernetes.repository_cache.service_account`.
The contract 228, 246, 250, 256, 276, 277, 278, 279, 280, 281, 284, 285, 286 and 287 images added none, so a rollback to contract 287 puts no key back.
Contract 283's keys came in three releases, in this order: #5488 added `admission_p0_bound`, #5487 the two controller keys, and cybermonklabs/legion#5615, the release that serves repository cache packs from Cloud Storage, the two `runtime.kubernetes.repository_cache` keys.
A rollback to a contract 283 image before #5615 takes the two `runtime.kubernetes.repository_cache` keys out of `legion.yaml` before that image is pinned, a rollback to one before #5487, the #5488 image among them, takes the two controller keys out too, and a rollback below contract 283 takes `admission_p0_bound` out as well, since each such image refuses a key it does not know by name.
A rollback below contract 282 takes `runtime.kubernetes.pod.controller_service_account` out of `legion.yaml` before its earlier image is pinned, as #4065's section says, since a release before 282 refuses the key by name.
A rollback below contract 275 takes `dispatch_token_broker` and `dispatch_token_transition_file` out of `legion.yaml` and names `dispatch_token_file` again before its earlier image is pinned: a release before 275 refuses both keys by name, and refuses a `dispatch_url` that is set without `dispatch_token_file`.
cybermonklabs/legion#5294, the release that reads the merge state of a base push's pull requests in one GraphQL query a page, added `github_graphql_share` at contract 232, after #5271 and before #5303, so a rollback to an image before #5294, the #5271 image and every image below contract 232 among them, takes `github_graphql_share` out of `legion.yaml` before that image is pinned, since such an image refuses the key by name and does not start.
A rollback below contract 220 takes `plan` out of every arm of `legion.yaml` that names it before its earlier image is pinned, as #4930's section says, since a release before 220 refuses the key by name.
A rollback below contract 219 takes `projects.<KEY>.default_steps` out of `legion.yaml` before its earlier image is pinned, as #4611's section says, since a release before 219 refuses the key by name.
A rollback below contract 213 takes `capabilities.decided.repository-cache-room` out of `legion.yaml` after the steps here, before its earlier image is pinned, since a release before 213 refuses at load a decided name that is not one of its four ([The deployment's capability report](the-deployments-capability-report.md#the-deployments-capability-report)).
A rollback to contract 287 needs none of the steps of [Rolling back the release that lets the owning architect's status stand](../rollbacks/20261120012547_set_back_observed_seq.md#rolling-back-the-release-that-lets-the-owning-architects-status-stand), since that image carries that release, contract 205, which decodes the set-backs this one queues.
A rollback below contract 205 takes them after the steps here, before its earlier image is pinned.
That image runs the same Oh My Pi, so the session store's leases and the busy code are as they were, and the rollback asks nothing of the pods for them.
The release at contract 287 keeps the project pause, which contract 178 added, so a rollback to it takes none of the steps of [Rolling back the project pause](../rollbacks/20261115194357_project_pause.md#rolling-back-the-project-pause).
A rollback below contract 178 takes them after the steps here.
Every image at contract 219 comes after cybermonklabs/legion#4550, which added `runtime.kubernetes.sandbox.microvm.keep_volume` and left the contract at 178, so only a rollback below contract 219 can meet an image without it.
A rollback below contract 219 to an image before cybermonklabs/legion#4550 also takes the steps of the kept volume's **Rolling back** ([A kept volume on a microVM pod](a-kept-volume-on-a-microvm-pod.md#a-kept-volume-on-a-microvm-pod)), the first of which takes the key out of `legion.yaml`, since that image refuses it at load.
The earlier release names every column it reads and writes, so after the block it boots with every column the four migrations above add and the block leaves standing, reads none of them and writes none of them.
Every contract 219 image carries #3995, so it reads and writes the tables and columns that #3995's migration adds, as this release does; an image before #3995 names none of them, and #3995's statements are what make a rollback to such an image safe, since after them no pending task is marked `news_only` or carries `design_news` or `carried_news`.
The earlier release's write of a later answer leaves `awaiting_answered_version`, `awaiting_answered_artifact`, `awaiting_answered_step` and `awaiting_answered_document_at` as they stood.
When this release is pinned again, the time no longer matches the answer's time, so it reads none of the earlier answer's document facts.
The resume asks whether the changes request or the approval that answered still stands at the version the gate holds approved, as for a kept decision that records no version.
It asks about the document the wait names on the step whose gate holds it, or about the step the resume speaks of where the wait names no document.
Its write of a kept decision over a row this release kept leaves `parked_decisions.seq`, `parked_decisions.artifact` and `parked_decisions.version` as they stood, the sequence, the document and the version of the review this release kept, which the update of `parked_decisions` below clears before that image is pinned.
Its keep of a re-admission's approval over a row this release kept leaves `readmitted_approvals.artifact` as it stood, the document of the approval this release kept, which the update of `readmitted_approvals` below clears before that image is pinned.
Its write of a claim leaves `claims.update_repository` and `claims.update_repository_round` as they stood, through the end of an update round this release opened and the open of the claim's next round, and when this release is pinned again it reads that name for the round it was written with alone, so it reads that next round as one that recorded no repository.
It leaves `claims.working_repository` and `claims.working_repository_incarnation` as they stood too, and its relaunch of a claim records a process of another incarnation beside them, so when this release is pinned again it reads that claim as one whose process no launch of its own recorded a repository for, and sends that process each task with the working copy line the task was composed with until this release launches the claim.

This release's way back is the last paragraph of the header of `20261118073048_phase_entry_awaiting.up.sql`.
It restores `phases.entry_verbatim`, marks entries a resume raised, drops `entry_awaiting` and deletes its version row so the roll forward can run it again.
`internal/store`'s `TestThePhaseEntryAwaitingMigrationKeepsAResumesEntryAndItsWayBackPutsTheMarkBack` runs that block twice.

Going back costs five things, and the first three need a step before the earlier image is pinned: without it the first two lose work, and the third has this release, pinned again, ask a kept decision about another review than its own, or a kept approval about another document.

- A resume task, a design decision's notice, or an architect's catch-up or start that this release queued and has not sent reaches its architect without its text, or not at all.
  The earlier release decodes an outbox payload strictly (`DisallowUnknownFields` in `record/outbox.go`), so it refuses an outbox start that carries `awaiting` (whose wait can carry `AnsweredDocument` with `Version`, `Artifact` and `Step` beside `AnsweredDetail`), a notice that carries `review` or `artifact`, a catch-up that carries `relaunch` (the sentence naming what the architect's relaunch ended, which this release keeps beside the reason so its delivery can compose the reason again), a root architect's start or a catch-up whose kept decisions carry `seq`, `artifact` or `version` (the keys of `kept.decisions[]` on a `supervise` start and of `catch_up.kept.decisions[]` on a catch-up `notice`: Dispatch's sequence of each kept review, the document it is of and the version reviewed, `record.DecisionMark.Seq`, `Artifact` and `Version`), and one whose kept approval carries `artifact` (`kept.artifact` on a `supervise` start and `catch_up.kept.artifact` on a catch-up `notice`: the document a person approved, `record.KeptApproval.Artifact`), and retries that row on its backoff until this release runs again: the answered root's architect is not resumed, the design decision is not told, and the start or the catch-up reaches nobody.
  It also decodes every `supervise` row of an issue when it reads that issue's role runs, so while such a start waits, every admission pass that reads that issue's runs fails.
  It does not read `pending_task_deliveries.resume`, so it sends a held resume task as the text the row holds, which until this release has sent it is empty or only the news the start carried.
  Before you pin the earlier image, resume the project if it is paused (`legion project resume --operator-token-file <file>`), since a pause holds every `supervise` start and every `notice` row and every task a claim holds ([Pausing a project](pausing-a-project.md#pausing-a-project)), so the rows below never leave while it stands.
  Then stop this release's daemon and run the four reads below.
  When any returns a row, start this release again, let it send those rows, and stop it and read again, until all four return none.

  ```sql
  select id, payload->>'tree' as tree from outbox where kind = 'supervise' and payload ? 'awaiting';
  select id, issue from outbox where kind = 'notice' and (payload ? 'review' or payload ? 'artifact' or payload->'catch_up' ? 'relaunch');
  select id, kind, issue from outbox where kind in ('supervise', 'notice')
   and (payload @? '$.kept.decisions[*].seq' or payload @? '$.catch_up.kept.decisions[*].seq'
    or payload @? '$.kept.decisions[*].artifact' or payload @? '$.catch_up.kept.decisions[*].artifact'
    or payload @? '$.kept.decisions[*].version' or payload @? '$.catch_up.kept.decisions[*].version'
    or payload @? '$.kept.artifact' or payload @? '$.catch_up.kept.artifact');
  select claim_token, delivery_id from pending_task_deliveries
   where resume->>'delivery' = delivery_id and coalesce(design_news->>'task', task) = '';
  ```

  - The third read finds each root architect's start and catch-up whose kept decisions or kept approval carry a key the earlier release refuses.
    The read of the kept decisions' `seq` and `artifact` was run on 2026-11-21 at 13:51Z against PostgreSQL 18.6, on a scratch database that `internal/store`'s own `Migrate` took to the head of the branch the run was made on, as that head stood at that time, applying 167 migrations, the highest 20261120055717, and that held six outbox rows: for each of a `supervise` start and a catch-up `notice`, one whose kept decision carries `seq` and `artifact`, one whose kept decision carries `artifact` alone, and one whose kept decision carries neither.
    It printed four rows, `1 | supervise | LEGION-1`, `2 | supervise | LEGION-2`, `4 | notice | LEGION-4` and `5 | notice | LEGION-5`, the starts and the catch-ups that carry either key, and exited 0.
    The read as it stood before it named `artifact`, which looked for `seq` alone, printed only `1 | supervise | LEGION-1` and `4 | notice | LEGION-4` on the same database.
    The read now names `version` too, which this release added after those runs.
    It names the kept approval's `artifact` too, which store migration 20261122212816 came with after that.
    The read with it was run on 2026-11-22 at 21:36Z against PostgreSQL 18.7, by a throwaway Go test of `internal/store`, on a scratch database that its own `Migrate` took to the head of the branch the run was made on, as that head stood at that time, applying 170 migrations, the highest 20261122212816, and that held six outbox rows: for each of a `supervise` start and a catch-up `notice`, one whose kept approval carries `artifact`, one whose kept approval carries none, and one whose kept decision carries `seq` (the start) or `version` (the catch-up).
    It printed four rows, `1 | supervise | LEGION-1`, `3 | supervise | LEGION-3`, `4 | notice | LEGION-4` and `6 | notice | LEGION-6`, and the read as it stood before printed only `3 | supervise | LEGION-3` and `6 | notice | LEGION-6` on the same database.

  - The fourth read finds each held resume task that this release has not yet written.
    Such a task is queued with no text of its own: where the start carried news, `design_news->>'task'`, the text that news follows, is empty, and where it carried none, `design_news` is null and `task` is empty.
    This release's first send writes the resume text at the start of `task` and, where news follows it, into `design_news->>'task'`, and each later send writes it again, so `coalesce(design_news->>'task', task)` is empty only before that first send.
    `resume->>'delivery' = delivery_id` leaves out a `resume` value that names another delivery, which the earlier release leaves on a row it writes over.
    The read as it stood before asked for an empty `task`, and missed a resume task queued with news, whose `task` is that news.
    It was run on 2026-11-22 at 17:22Z against PostgreSQL 18.7, on a scratch database that `internal/store`'s own `Migrate` took to the head of the branch the run was made on, as that head stood at that time, applying 169 migrations, the highest 20261120055717.
    A throwaway Go test of `internal/store` wrote six held deliveries through `PutDelivery`: unsent resume tasks without and with news (`LEGION-31`, `LEGION-32`), sent ones without and with news (`LEGION-33`, `LEGION-34`), an unsent resume task with news that a write naming neither `resume` nor `design_news` then gave another delivery id, as the earlier release writes over a row (`LEGION-35`), and a phase task (`LEGION-37`).
    The read printed `legion-LEGION-31-architect | outbox:31` and `legion-LEGION-32-architect | outbox:32`, and the read as it stood before printed only the first.
    After #3995's fourth statement, which printed `UPDATE 3`, the read printed only the first too, which is why the four reads come back empty before #3995's statements run.

- A design decision's relay to the controller that this release queued and has not sent reaches the controller without this release's ask of it, or not at all.
  The earlier release refuses a `controller_notice` row that carries `review` or `artifact` by the same strict decode, and retries it on its backoff until this release runs again.
  Letting this release run does not end such a row as it ends the rows above, because the row waits for as long as no session holds the controller's claim.
  Once the four reads above return none, the way back in the header of `20261112215432_delivery_resume.up.sql` takes both keys off every such row.
  What it costs is the ask at the publish: the earlier release publishes each rewritten relay as it did before this release, without asking whether the person's approval followed it, so a changes request the person has approved since reaches the controller as standing.
  When this release is pinned again, a rewritten relay, like every relay and design decision's notice the earlier release queued, carries no mark and no document, so the publish of one that relays a changes request asks at its version alone, as the architect's delivery asks such a notice: an approval of that version or a later one, of whichever document the gate then holds, can answer it.
  Every other relay is published as it is, as it was before this release.

- A spec decision or a re-admission's approval that the earlier release keeps over one this release kept is asked, once this release is pinned again, about the review or the document this release kept.
  The earlier release keeps a decision by an upsert on the issue and the reference (`AddParkedDecision` in its `record/store.go`), which writes the decision, its actor and its time over the row already there and names none of `parked_decisions.seq`, `parked_decisions.artifact` and `parked_decisions.version`.
  So a later decision it keeps over a row this release kept stands beside the sequence, the document and the version of the earlier review.
  This release, pinned again, asks such a row of that document, at that sequence and at that version: a changes request beside the document of an earlier review is told as standing after the person approved the document the gate has moved to, one beside an earlier review's sequence can be ordered before an approval the person gave before it, and read as answered by that approval, and one beside an earlier review's lower version is read as answered by an approval of any version above that one, the version the request reviewed included.
  Once the four reads above return none, the way back in the header of `20261112215432_delivery_resume.up.sql` clears those three columns.
  The earlier release reads none of them, so that changes nothing the release does.
  What it costs comes once this release is pinned again: each kept decision is asked by its time alone, at the version the gate holds approved and with no document, as a row the earlier release keeps is, so an approval of whichever document the gate then holds, later by that time, can answer a changes request of a document the gate has left.

  - The earlier release keeps a re-admission's approval the same way, by an upsert on the root (`KeepReadmittedApproval` in its `record/store.go`), which writes the step and the two versions over the row already there and names no `readmitted_approvals.artifact`.
    So an approval it keeps over a row this release kept stands beside the document of the earlier approval, and this release, pinned again, asks the kept approval of that document.
    That changes the answer only where the step's gate holds an approval at exactly the kept version: while the step has no gate row the start names the kept approval whatever the column holds, and where the gate holds another version approved, or none, the start names it under neither.
    Where the gate holds that version approved, asked of the document of the earlier approval, an approval of that version on the document the step now holds is refused, so the architect's start does not name an approval the gate still holds.
    The way back in the header of `20261122212816_readmitted_approval_artifact.up.sql` clears that column before the earlier image is pinned.
    With the column cleared, this release, pinned again, asks each kept approval of whichever document the gate then holds, as it asks a row kept before 20261122212816_readmitted_approval_artifact, so an approval of the kept version on the document the step now holds is named.
    What it costs comes once this release is pinned again: where the gate holds an approval at the kept version, an approval of that version on a document other than the one the person approved is named too.

- The correction itself stops.
  That release carries the write-once guard this one removes, so it refuses a changed repository as it always did, and a person's change in Dispatch reaches no running tree until this release is pinned again.
  A correction this release applied stands under it, with `repo_before` and `repo_corrected_at` as this release wrote them, and the issue goes on working the repository the correction moved it to.

- A worker the earlier plugin resumes may be reminded of nothing until the daemon's next task reaches it.
  This release's reminder records the states `active` and `waiting`, and the earlier plugin knows `waiting` and not `active`.
  On Oh My Pi it restores the last `legion-phase-stall` entry it understands, an entry from before this release or none, and with none it starts with its phase `closed`.
  On Claude Code it reads a state file holding `active` as one it does not know, warns once, and starts with its phase `closed`.
  A closed phase earns no reminder, and the daemon's next task to that worker opens it again.
  Nothing in the database holds this, so there is nothing to run before you pin.

A plugin of the earlier image calls no `claims/owed` route, so the route needs no undoing.
A delivery the earlier release writes over a resume task's row keeps this release's `resume` value, since that release's write does not name the column.
The value names the delivery it was written for, so this release, pinned again, reads it under the new delivery's id and marks nothing with it.
