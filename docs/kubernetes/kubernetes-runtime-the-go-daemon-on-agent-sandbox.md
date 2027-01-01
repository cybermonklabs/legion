# Kubernetes runtime: the Go daemon on Agent Sandbox

Under the Go coordinator, `runtime: kubernetes` runs every issue as one Agent Sandbox:
an `agents.x-k8s.io` `Sandbox` (kubernetes-sigs/agent-sandbox, LEGION-206) named for the issue, `legion-<project>-<issue>`, whose one pod runs under gVisor on the cluster's general nodes, or in a GKE Sandbox microVM where `runtime.kubernetes.sandbox` puts the issue there ([Pods in microVMs](pods-in-microvms.md#pods-in-microvms)).
The pod holds one init container, `workspace-init`, and one container, `roles`, whose PID 1 is one `legion launcher`, a supervisor with no workflow policy that runs every role of the issue
— each of `architect`, `planner`, `implementer`, `tester`, `reviewer` and `merger`, and each agent of the issue's plan whose name none of those six has, the agent of a role the plan defines among them:
it holds one connection to the daemon's worker stream per role, each authenticated with that role's own token, and starts or stops that role's `legion worker-shim` and Oh My Pi when the daemon tells it to, each role's generation in Linux namespaces of its own.
Every role of the issue shares the issue's checkout, the pod's own disk it sits on, the temporary directory every role's agent is told (`TMPDIR=/legion/scratch/tmp`, one directory of the issue's scratch in [Anatomy of a Sandbox pod](anatomy-of-a-sandbox-pod.md#anatomy-of-a-sandbox-pod)) and the pod's network.
Every Oh My Pi session is a row in the session database, while a Claude Code role's transcript and phase record are files on the disk that its launcher also keeps as rows.
Each role keeps its own home, config home, `/tmp`, `/var/tmp`, `/run/lock` and `/dev/shm` mounts, state directory, agent-secrets key, GitHub App credential and launch credentials.
A role's Secret holds its launcher token, which is bound to the pod's UID and not visible to the role's processes, and the GitHub files its `gh` and `git` read ([Anatomy of a Sandbox pod](anatomy-of-a-sandbox-pod.md#anatomy-of-a-sandbox-pod)).
The daemon accepts a launcher connection only for that role, that pod and that token.
Each generation's boot token and launch credentials (the Envoy and Dispatch bearers, a spec's secrets) travel in the authenticated start command, and the launcher writes them owner-only and exclusively into a fresh `g<generation>` directory of its role's memory-backed private directory, removing anything already there without following it, and removes that directory when the generation ends:
a generation's launch credentials never wait on the kubelet to refresh a Secret, and no credential is in an argv, an environment value, a log or an error.
Before a start into a kept pod, the daemon writes the slot's GitHub credential to its Secret and pauses refresh writes to that slot until the start returns.
On pods with one shared credential projection, the daemon also sends the slot's current GitHub files to its launcher before it starts the role.
Only a launcher whose hello advertises `credentialWait` gets the default owner's `hosts.yml` path and the SHA-256 digest of its token in the start command.
That launcher starts the role's process only once those files hold the named token.
A start that names no credential, including a start into a new pod, does not wait for the gh files.
That wait lasts no longer than the bound the start command names, counted from the moment the launcher reads the command, and a stop of the start's generation, or the end of the daemon connection that sent the start, ends it at once, whatever the daemon sent between them.
The launcher asks the stop, the connection and the bound once more immediately before it starts the role's process, so a start stopped, left by its connection or past its bound before that moment starts no process, even where its files hold the token, and answers its refusal; a stop read after that moment finds the process and ends it, even where the launcher cannot write the start's answer and leaves the connection before the stop's turn.
The role's own agent sees only its own private directory, inside its namespaces, so it can read its own generation's credentials, as a pane can; it cannot read another role's.
The generation's system prompt travels the same way: the daemon composes it (the role's prompt parts, its addressing, an owner's `plan_guidance` where the deployment sets one, the deployment's `instructions` and each arm's) and sends it in that start command, the launcher writes it as `system-prompt.md` into the same `g<generation>` directory, and the agent's one `--append-system-prompt` (Claude Code's `--append-system-prompt-file`) names that file.
No argument grows with the prompt, so a prompt longer than the 131,072 bytes Linux allows one argument (`MAX_ARG_STRLEN`) launches, and no other role's process can read or change the file, since it is in this role's private directory alone.
A prompt whose start command would pass the 1 MiB a launcher reads in one frame is refused before anything starts: the claim fails at once with cause `launch_refused`, charged no launch failure, and its `lastStartFailure` and `failure.detail` name the role, the prompt's size and the limit.
The daemon sets no bound of its own on a model's context, which it cannot read; Oh My Pi answers a request too large for its model.
What the container mounts for the pod rather than for a role is every role's alike:
the operator's providers Secret (`provider_keys`) and, under `runtime.kubernetes.agent_secrets`, the projected broker token.
A role process is addressed by the pod's uid, its role and its generation (the incarnation `<pod uid>/<generation>`):
in a healthy running pod, starting, suspending or recovering one role never restarts the pod or touches another role.
A new generation of a role in a running pod is a new child of its launcher.
A pod is replaced after it dies, when it was not made by this runtime, or when a closed issue is re-admitted after suspension (`packages/daemon/internal/runtime/sandbox`).

Releasing a role ends only its process.
The issue owns its Sandbox, its role Secrets and its provisioning Secret, `<sandbox>-boot`, and nothing else:
its disk belongs to its pod, as a generic ephemeral volume the pod's own template declares, so the Sandbox owns no `volumeClaimTemplates` entry and the disk is created and deleted with the pod ([The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod)).
The exception is a non-virtual microVM issue pod under `keep_volume` or of an issue admitted under `codex_issues`: its Sandbox owns one `issue` claim template, and the claim made from it outlives the pod ([A kept volume on a microVM pod](a-kept-volume-on-a-microvm-pod.md#a-kept-volume-on-a-microvm-pod)).
A Sandbox that `keep_volume_limit` refused a kept claim owns no claim template, and its disk dies with its pod.
Each Sandbox carries the tree's `legion.dev/tree` label, which is how the tree's cleanup finds them.
Each tree also has one durable lifecycle record (`tree_lifecycles`, keyed by the normalized project token and the tree):
an epoch that is open, cleanup-reserved, or cleanup-confirmed, and the authority that opened it.
Workflow admission opens a root's epoch in the fact that gives it its slot; the authenticated operator spawn of a root architect opens an operator tree's.
Every claim binds the open epoch in the same short transaction that first writes it, and every spawn, resume or retry binds again before it launches, all under the fact path's one global serializer.
A reserved epoch refuses those writes with a named wait that keeps the start's outbox row and charges no launch failure;
a confirmed epoch admits nothing until a fresh root admission opens the next one.
A workflow root whose key names an open operator tree waits for its slot behind that tree's epoch, and when it leaves the workflow while it waits (a person parks it, or someone moves it to a running tree's status) its record goes to `done` and nothing more:
the operator's claims and pod carry the root's tokens and names, so the workflow queues no stop, no `issue_suspend` and no linger close for them (`leaveUnderOperator`, `internal/workflow/linger.go`).
`todo` with the label queues it again.

A workflow close or withdrawal queues a separate `issue_suspend` effect for each affected issue after its per-role stops, unless the close spares a claim: the checking role of a merged child that leaves the workflow other than as `done` while its production check is open, or the agent of a retro after the close (`leave`, `beginLinger`, `internal/workflow/linger.go`); a close as `done` closes the issue's open checks as not run and spares no checking role.
A root that leaves the workflow queues neither a stop nor that effect for a child that had already closed.
A checker waiting between looks stays live and messageable.
Its pod stays while it waits, since the daemon releases no pod for idle time while a claim of the issue is live.
The pod stays while the issue verifies even once no claim of it is live: no idle time ends it ([Releasing a pod nothing uses](releasing-a-pod-nothing-uses.md#releasing-a-pod-nothing-uses)).
Role-topic publishes, direct Envoy messages and human comments or answers routed by Dispatch reach its live session.
They open no look and change no schedule or verdict.
An active look and a project pause keep their existing fences.
The check's close queues `issue_suspend` once no open check remains (`checkClosed`, `internal/workflow/check.go`), and a retro's end queues it (`finishRetroAfterClose`, `internal/workflow/retro.go`).
The effect checks both workflow generations, later starts, unfinished stop effects and every stored role, including a launch not yet present in the runtime's watch.
A held turn, unfinished or uncertain launch, or Kubernetes error keeps the effect pending; a superseded close finishes without acting.
Once the roles have stopped, the daemon sets that issue's Sandbox to `Suspended` and waits for its pod to disappear, which takes the disk that pod owns.
Then it deletes the Sandbox, whatever the close was:
a child set `done`, one set `backlog`, `icebox` or `triage`, and a root leaving the workflow with its tree are one case now, since a Sandbox kept behind would hold nothing (`SuspendIssue`, `internal/runtime/sandbox/issue_suspend.go`), logging `sandbox runtime: deleted the closed issue's
Sandbox and the role Secrets it owned` — its role Secrets, one for each role its pod was built with, go with it by owner reference.
Where the Sandbox owns a kept volume, the foreground delete deletes that volume too ([A kept volume on a microVM pod](a-kept-volume-on-a-microvm-pod.md#a-kept-volume-on-a-microvm-pod)).
An `issue_close` retires the claim and keeps its whole session, the id (the volume reaping's evidence) and the resume path, so a later admission resumes each role in the session it recorded, or in a new one once supervise's `forgetSession` has dropped it (a session no store holds any more is dropped and reported, R8).
The parent's Sandbox is another issue's and is never touched.
A daemon restart retries the stored effect.
Re-admission during linger makes the Sandbox, the pod and its disk afresh and resumes the recorded sessions, and a claim whose session supervise's `forgetSession` has dropped starts a new one;
the issue pod's launch turn orders a concurrent resume after any suspension already in flight.

Linger expiry reserves its tree only while the root still lingers at the close's generation, so a re-admission that committed first fences it, and not while a retro Legion runs after the close of an issue of the tree is open:
that retro keeps its agent and its pod, so the expiry's close rows retire every other claim of the tree without a reservation, and the close of what they left, written once the tree's last such retro has ended and the hour after it has passed, reserves the cleanup ([The retro after a close](https://cybermonklabs.github.io/legion/legion/concepts/#the-retro-after-a-close));
an operator close reserves after it authenticated the root close.
Either reservation comes before the census, which then reads every stored claim of the tree, including one that persisted before the reservation but has not launched yet, and deletes nothing while any of them runs or is launching (`pendingTreeClaims`, `internal/store/tree_lifecycle.go`).
A reservation that is not confirmed resumes on the next attempt, even after a re-admission, and stays the new start's wait until API confirmation:
every close row of the tree, however stale its generation or the linger it closed, still retires its claim and drives that cleanup before the checks that finish a stale close apply.
A launch checks its tree's epoch again just before it records `launching` and calls the runtime, so a reservation committed after the claim bound refuses it there, with the same uncharged wait.
Every lifecycle step takes the global serializer before it reads the lifecycle row.

Once no claim of the tree runs or is launching, the runtime deletes the tree's Sandboxes, found by listing them from the API by the tree's label, in any order (`CleanupTree`, `internal/runtime/sandbox/cleanup.go`):
each delete carries the listed object's UID and resourceVersion plus `foreground` propagation and is awaited until the API no longer has it, the listing is read again until it holds none or holds only Sandboxes the cleanup keeps (below), and a delete the API refuses because the Sandbox changed since the listing lists again after a short wait.
The cleanup keeps the Sandbox of an issue that now lives in another tree (`cleanupTreeSandbox`, `sandboxHome`):
when `Store.IssueSandboxHome` names a live tree other than the one cleaned up, or names the issue's own key while that issue waits for its slot, and no claim of the issue may still run outside that tree, the cleanup relabels the Sandbox for that tree and leaves its pod, so a carried child keeps its pod and the unpushed work on its disk.
While such a claim still runs, the cleanup leaves the Sandbox as it is, and the orphan sweep decides it again once that claim has stopped.
A Sandbox whose issue has no such tree is deleted, and a kept volume with it.
A Sandbox the new tree's launch relabelled before the cleanup reached it fails the cleanup's fence and is no longer in the next listing, so it is left to that tree.
The orphan sweep applies the same rule to a Sandbox whose tree has ended: it keeps one labelled with its issue's home, relabels one whose issue lives in another tree, and deletes the rest.
Both read the issue's home, whether that tree and the tree of the issue's key are live, and the claim of the issue that may run outside it from one snapshot (`Store.ReadIssueHome`), so a move of the issue and the end of a tree that commit between two reads cannot together delete a Sandbox whose issue had a tree at every moment.
A move that commits after that read and before the delete gives the same end as a move just after the cleanup: each holds the pod's launch turn from the read to the delete, so no launch reaches the pod in between, and the moved issue's next launch makes a new pod, as after any cleanup that took its Sandbox.
The wait of a child for its slot ends by itself: once the child leaves the line or closes, or its hand-over is cancelled into a tree that is gone, `Store.IssueSandboxHome` names nothing and the sweep deletes the Sandbox.
A root that waits for its slot to open its tree again (`todo`, handed over, its own root) keeps its tree's Sandboxes, also after the last cleanup of that tree is confirmed: `Store.IssueSandboxHome` names that root's tree for the root and for a child whose hand-over was cancelled into it, and the sweep relabels the child's Sandbox for that tree and keeps its pod.
Once the root leaves that wait (`backlog`, `icebox` or a close), the home is no tree again and the sweep deletes the Sandbox.
Agent Sandbox v1.0.3 creates each Sandbox's PVC with that Sandbox as its controller owner and `blockOwnerDeletion: true`;
foreground deletion keeps the owner visible until Kubernetes garbage collection deletes every blocking dependent
— an issue Sandbox's role Secrets, one for each role its pod was built with, and the claim a controller's or a cache's Sandbox owns.
The restricted daemon has no PVC API verb, so a Sandbox's absence after its foreground delete is the API's confirmation that what it owned is gone; it does not read or delete a PVC.
An issue's ephemeral disk is not among those dependents: it is its pod's own, and it goes when the delete takes the pod.
A kept volume is among them: its claim is the issue Sandbox's, so the delete waits until the garbage collector deletes it ([A kept volume on a microVM pod](a-kept-volume-on-a-microvm-pod.md#a-kept-volume-on-a-microvm-pod)).

An operator-created tree has no workflow record:
its stored operator authority, not a zero or sentinel generation, selects the operator cleanup entry point, which then applies the same cleanup without manufacturing a workflow issue.
A tree closed before any of its Sandboxes was created lists none and confirms its reservation without deleting anything.
A root that left admission's waiting line before a slot opened its tree (labelled `todo`, then set to `backlog`, `icebox` or `done`) lingers as any root does, but its tree never had a lifecycle and holds nothing a cleanup releases, so its linger's close rows reserve nothing and finish.

A child of a closed tree re-admitted as a root of its own keeps its key, so its claims and its Sandbox's name.
Its old tree's cleanup does not wait on a claim of it that runs nothing;
each of its claims is re-pointed to its new tree before its first start there, and binds that tree's epoch;
and its root launch takes over the Sandbox its old tree left, or the one the cleanup or the sweep already relabelled for it:
when no claim of the issue still runs outside the new tree, the launch relabels the Sandbox and keeps its pod and the work on its disk (`ensureSandbox`, `internal/runtime/sandbox/relaunch.go`), and the roles resume from the session table; a launch that finds no Sandbox makes one, with a new pod and a disk of its own.
While such a claim still runs, a launch over a Sandbox that is not suspended and still has another tree's label is refused with `ErrPreviousTreeInUse` at its read of the issue's home (`sandboxHome`), before it touches the Sandbox, so a claim that stops while the launch runs cannot make the launch suspend the pod.
A launch that still names the old tree does not take the Sandbox, whatever tree the Sandbox's label names, and takes no warm pod: before it adopts a warm pod or reuses, makes or relabels the Sandbox, it reads the issue's home, and a home other than the tree it names refuses it (`refuseLeftTree` and `launchOfLeftTree`, `relaunch.go`, and `adoptGuest`, `warmpool.go`).
The relabel reads the home again in its one snapshot and refuses the same way, so a move that commits while the launch reads the Sandbox does not let it relabel the Sandbox for the tree the issue left; a move that commits after that read gives the same end as a move just after the launch.
A move that commits after the launch adopted a warm pod refuses it at the launch's next read of the home, and the launch, which still holds the warm pod's turn, labels the pod with the tree the issue is in, where the issue's next launch takes it and that tree's cleanup or the orphan sweep ends it, or deletes the pod where the issue is in no tree or the API server refuses the label (`settleRefusedAdoption`, `warmpool.go`).
Where the launch cannot read which tree the issue is in, it deletes the warm pod too, since no role ran in it.
A warm pod whose label did not land, or that the launch could not read again, keeps the issue's label without a tree's: the issue's next launch labels it with its own tree and runs there (`ensureSandbox`, `relaunch.go`), and the orphan sweep deletes it once no launch holds its turn (`settleStrandedGuest`), as it holds no data of the issue.
So a retry of the old tree that runs before the cleanup relabels the Sandbox does not start in it, and one that finds the Sandbox in a third tree does not suspend its pod.
It is refused with `ErrLaunchOfLeftTree`: a worker of a Dispatch task waits, charging nothing, and its next start reads the issue's tree again (`deferBehindPreviousTree`), while a launch that the supervisor makes itself, a retry or a delivery, is charged as a launch failure, so a claim that the move did not end fails and does not wait for ever.
While the issue waits for its slot as a root of its own, the tree of its key is not live yet and the hand-over can still be cancelled, so the launch is refused with `ErrPreviousTreeInUse` and waits.
A role still in a turn when the old tree closed holds that close's stop until the turn ends, and the carry's new generation can reach the issue before the close's stop row of a role has run at all, after a stop of the old tree finished without acting (a production check's look start supersedes the linger's stop), or before that look's start, already past its fences, brings its claim up in the old tree.
So the move itself, a hand-over, an orphan carry or an adoption, queues a stop of the old tree for every role of the issue (`Engine.StopLeftTree`, `internal/workflow/adopt.go`).
Every row of the old tree serves an earlier generation, but such a stop or tree close still stops a claim that stands in the old tree, waiting while its claim's machine is still to come: a claim stored with no machine of this daemon's, which a stopped daemon, or a daemon of an earlier release during an upgrade, left in the store.
The cleanup waits on every claim still running in its tree, so a claim that no stop reached would hold it, and the old root's next run with it, until the new tree started the issue, which a carried child held on a blocker or behind the admission cap does not do.
When the stop completes as the row runs, it makes the old tree's close rows due at once (`stopInLeftTree`, `internal/daemon/outbox.go`); a stop that waits for a turn's end is instead picked up at the close row's next retry, at most 64 seconds on.
Such a row releases nothing of the old tree itself: the deletes of the old tree's Sandboxes run on the close rows of the issues still in that tree, so the carried issue's lane, and its new tree's start on it, do not wait behind them.
Nor does a start of the new tree launch anything while a claim of the issue still runs a process in another tree:
the start stops that claim itself and waits on its backoff, charging nothing, until the claim has stopped (`stopElsewhere`).
When that call stops a claim and no other claim of the issue still runs, it makes the close rows of the tree it stood in due at once.
If another claim still runs, `stopElsewhere` returns its wait before that wake; when it later finds the first claim already stopped, that tree's close rows retry at most 64 seconds on.
Either stop ends a task worker that runs a process also while a launch confirms the worker's session with Dispatch: the launch binds the process it saw before the confirmation (`BindTaskProcessSeen`), so the next pass ends that launch and starts the next one; where the launch replaces the worker's session (the task needs another model), Dispatch confirmed it without that session, and it stays the task's first launch, which a later pass starts.
Neither stop ends a task worker with no process whose launch is not settled (`settleBeforeMove`, `internal/daemon/task_launch.go`): while a launch of the worker is under way, the stop waits, charging nothing, and its next retry tries again; and a worker whose launch recorded no process is searched for first, so the stop ends the process the search adopts, or finds the launch released, and waits only while the search cannot tell.
Each stop also names the run of its issue it was decided on (`RequestEnd.Seen`, `internal/supervise`).
Every start the daemon decides begins a new run of the issue it is made for: a start row, before the claim gets the row's task (`Machine.StartedFor`), a spawn of a claim that runs nothing, and a task process start; a relaunch, a retry and a launch that a restart or a pause owes begin none.
A stop reads the runs of the issue's claims (`Machine.RunSeen`) before it reads the issue, and the claim's machine refuses an end that names an earlier run of that issue than the latest one (`ErrEndOutdated`), under its lock and, for a start in flight, before it cuts that start.
The refusal is final: the row finishes without acting, and the later run goes on until a stop decided on it ends it.
So a late stop ends no run begun after it read the issue, in the issue's new tree or back in the tree the issue left; and a stop of a worker whose launch recorded no process reads the run before it searches for the process, so it drives no recovery of a later run.
A pause's stop and a project release end whatever the claim runs (`AnyRun`); a tree close of a claim that no close row names ends the claim's run in that tree only (`In`).
Either stop is bounded where the old tree's close would have ended the turn, at the old root's linger expiry (`linger_hours`):
a turn that ends within the linger ends on its own, and one still running at the expiry is stopped there.
Once the old root no longer lingers (it was reopened, say), no close of the old tree comes: its tree close rows finish without acting (`workflow.StopActs`), and nothing else bounds the stop.
The stop does not cut a turn: it waits until the turn ends on its own, trying again at each retry of its row, and a start of the new tree waits with it, charging nothing (`stopCarried`, `internal/daemon/outbox.go`).
Either way the claim keeps the issue's branch and its session, which the new tree's start resumes: a phase worker's with its phase's resume task, and the issue's own architect's, now its root's, with the task the start of a carried root gives it;
the relabel itself leaves the pod and the work on its disk as they are (above), and the launch's usual checks can still replace a pod that is not live; the workspace is provisioned again from that branch only in a new pod, where the launch found no Sandbox or replaced its pod.
A turn that hangs is the operator's to stop, sooner than the linger's expiry, or at all once the old root no longer lingers:
`legion claims stop` ends it at once, losing that turn, with the claim already re-pointed to the new tree, and `legion claims retry` relaunches its session there.
A Sandbox the old tree left `Running` whose home is the launch's tree, none of whose claims runs any more, is relabelled and keeps its pod (above); one whose issue has no home is relabelled and suspended in one patch fenced to the uid and resourceVersion it read, so the launch waits its pod out, except that a start that waits for its pod's round waits for that round first while the pod lives;
while a claim of the old tree still runs, the launch is refused, naming it.
A worker of a Dispatch task then waits, charging nothing, and the daemon tries it again at its next paced read of the issue (`deferBehindPreviousTree`, `internal/daemon/task_launch.go`).
That holds whether the new tree's start or the old tree's cleanup comes first:
a cleanup that reaches the issue first relabels its Sandbox for the issue's tree and keeps its pod, or leaves it as it is while a claim of the issue still runs outside that tree (above), and the orphan sweep keeps a Sandbox whose home is the tree it is labelled with.
A Sandbox labelled with its issue's own key while no tree of that key is live has no old tree to wait for.
An earlier release labelled the Sandbox of a child that way when it started the child's worker for a Dispatch task.
A launch of the tree that is the Sandbox's home then changes the label alone, and so does the orphan sweep where that tree is live, so the pod, the turns in it and its unpushed work stay.
While a hand-over of the child is pending, the home is the child's own key: over a Sandbox with a pod, a launch of the closing root's tree waits, charging nothing, and changes neither the label nor the pod.
A Sandbox's home ends when its issue can no longer be admitted into that tree.
For a tree admission has not opened, a child set to `backlog`, `icebox` or `done`, or to a status only a running tree has (`in_progress`, `testing`, `needs_review`, `retro`), leaves the waiting line and lingers like any root, so its Sandbox stays until its linger expires;
one whose label is taken off leaves the line with no linger, so its Sandbox goes at the next sweep.
Taken out by its label, once it is `todo` with the label again it waits in the line and is admitted into the phase it stood in, continuing its run in a pod of its own from the issue's branch:
its roles' sessions continue from the session table, and whatever the pod it had was working on went with that pod's disk ([The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod)), or with the kept volume of the Sandbox that the sweep deleted.
Taken out by a status, it comes back as any root does after its linger:
a new generation at `admitted`, its design gate and handoffs cleared (`ClearTreeGeneration`), its architect starting over from the issue's branch.
A hand-over fence counts only while the child's record still names the tree the fence was written for, and a hand-over Dispatch refuses permanently drops its fence with its row (`finishRefused`, `internal/daemon/outbox.go`).
Past that the Sandbox is an orphan, which the sweep deletes, fenced and logged, taking its pod, the disk that pod owns and a kept volume that the Sandbox owns.
A child re-admitted after its old tree's cleanup took its Sandbox, one that had left the workflow before the close (a parked child the close does not hand over), finds no Sandbox and makes one at its next launch;
its re-pointed claim still names its session (`Retree`, `internal/supervise/lifecycle.go`, keeps it:
the supervisor knows nothing of Sandboxes, and a check there would race the cleanup), which the session table holds and the role resumes.
That launch creates the issue's pod on a new disk, so it provisions its workspace from the issue's branch, as every new pod on a new disk does ([The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod)), and nothing is reported lost
— the same path a root re-admitted after its own tree's close takes.

Before the daemon opens its store, so before any schema write, image probe or reconcile, it checks that Agent Sandbox is installed and refuses a namespace that holds a Sandbox of its project whose pod template is neither of the containers its labels allow
— for an issue's (`legion.dev/issue`), the one `roles` container or, from the layout before contract 39, exactly the six role containers;
for the project controller's (`legion.dev/role=controller` with no tree), the one `controller` container
— or that does not own exactly the volumes a Sandbox of that kind owns.
That rule is the kind's, not one rule for both:
an issue's Sandbox owns at most the one claim template named `issue`: none where its pod's disk is the pod's own, and that one where a microVM pod keeps its volume ([A kept volume on a microVM pod](a-kept-volume-on-a-microvm-pod.md#a-kept-volume-on-a-microvm-pod)).
The project controller's owns exactly the one named `issue`, so a controller Sandbox owning none and any Sandbox owning a template named something else, `tree` above all, are refused (`treeVolumeLayout` in `internal/runtime/sandbox/install.go`).
The refusal names every such Sandbox, each with its reason, and how many there are.
That catches every per-claim Sandbox of the layout before issue pods, running or suspended, the controller Sandbox a `controller: daemon` daemon made before the controller ran in a launcher pod (`role=controller`, one `worker` container), and the tree-volume layout's own Sandboxes that own a `tree` template
— the tree root's and that layout's controller.
The census accepts an issue Sandbox whose disk shape differs from the configured shape for its stored workspace mode (`diskShapeChange`, `internal/runtime/sandbox/relaunch.go`).
That is a Sandbox that still owns the `issue` template the release before the pod-owned disk gave it, or one that a change of `keep_volume`, of the issue's sandbox, or of the volume's class, size or access modes left behind.
`spec.volumeClaimTemplates` is immutable in the CRD, so the only way to the launch's shape is the delete-and-create of the issue's next launch that starts a pod, and a refusal would stop the daemon until an operator had deleted one Sandbox per open issue by hand.
So the census logs the Sandbox instead, and the launch replaces it ([Cutting over to the pod-owned disk](cutting-over-to-the-pod-owned-disk.md#cutting-over-to-the-pod-owned-disk), [A kept volume on a microVM pod](a-kept-volume-on-a-microvm-pod.md#a-kept-volume-on-a-microvm-pod)):
`sandbox runtime: the issue Sandbox does not have the disk shape its launch renders, so the issue's next launch that starts a pod replaces it`, with the Sandbox in its `sandbox` attribute and the reason in its `reason` attribute:
`a Sandbox of the release before the pod-owned disk`, `the launch now keeps a volume`, `the launch now keeps no volume` or `the volume's class, size or access modes changed`.
A Sandbox that owns the scoped volume of an issue admitted under `codex_issues` is the exception: the census logs the warning `sandbox runtime: the issue Sandbox keeps a scoped disk that its next launch cannot replace`, and the launch refuses instead of replacing it.
The census logs nothing for a Sandbox that has its launch's shape.
A repository cache's Sandbox (`legion.dev/cache`) is judged by its own shape alone (`cacheSandboxShape`), never as a pod of a kind.
Once the store opens and before it migrates, the daemon refuses a claim that still records a Sandbox locator of the layout before issue pods (no pod uid, container or generation), that earlier controller's claim included.
A deployment of an earlier layout clears all of it before it upgrades ([Upgrading a deployment with running trees](upgrading-a-deployment-with-running-trees.md#upgrading-a-deployment-with-running-trees)).
The daemon runs on a host its pods can reach and serves the worker stream they dial.
The controller is `legion controller start` on the operator's machine, or, under `controller: daemon`, a pod of its own with one launcher that the daemon launches ([The controller](the-controller.md#the-controller)).
