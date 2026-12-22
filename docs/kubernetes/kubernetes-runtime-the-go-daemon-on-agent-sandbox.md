# Kubernetes runtime: the Go daemon on Agent Sandbox

Under the Go coordinator, `runtime: kubernetes` runs every issue as one Agent Sandbox:
an `agents.x-k8s.io` `Sandbox` (kubernetes-sigs/agent-sandbox, LEGION-206) named for the issue, `legion-<project>-<issue>`, whose one pod runs under gVisor on the cluster's general nodes, or in a GKE Sandbox microVM where `runtime.kubernetes.sandbox` puts the issue there ([Pods in microVMs](pods-in-microvms.md#pods-in-microvms)).
The pod holds one init container, `workspace-init`, and one container, `roles`, whose PID 1 is one `legion launcher`, a supervisor with no workflow policy that runs every role of the issue
— each of `architect`, `planner`, `implementer`, `tester`, `reviewer` and `merger`, and each role of the deployment's `roles`:
it holds one connection to the daemon's worker stream per role, each authenticated with that role's own token, and starts or stops that role's `legion worker-shim` and Oh My Pi when the daemon tells it to, each role's generation in Linux namespaces of its own.
Every role of the issue shares the issue's checkout, the pod's own disk it sits on, the temporary directory every role's agent is told (`TMPDIR=/legion/scratch/tmp`, one directory of the issue's scratch in [Anatomy of a Sandbox pod](anatomy-of-a-sandbox-pod.md#anatomy-of-a-sandbox-pod)) and the pod's network.
Every Oh My Pi session is a row in the session database, while a Claude Code role's transcript and phase record are files on the disk that its launcher also keeps as rows.
Each role keeps its own home, config home, `/tmp`, `/var/tmp`, `/run/lock` and `/dev/shm` mounts, state directory, agent-secrets key, GitHub App credential and launch credentials.
A role's Secret holds its launcher token, projected under that role's own directory of the container and bound to the pod's uid, which no role's process sees, and the two gh files its `gh` and `git` read the role's App token from ([Anatomy of a Sandbox pod](anatomy-of-a-sandbox-pod.md#anatomy-of-a-sandbox-pod));
the daemon accepts a launcher connection only for that role, that pod and that token.
Each generation's boot token and launch credentials (the Envoy and Dispatch bearers, a spec's secrets) travel in the authenticated start command, and the launcher writes them owner-only and exclusively into a fresh `g<generation>` directory of its role's memory-backed private directory, removing anything already there without following it, and removes that directory when the generation ends:
a generation's launch credentials never wait on the kubelet to refresh a Secret, and no credential is in an argv, an environment value, a log or an error.
Before a start into a kept pod, the daemon writes the slot's GitHub credential to its Secret and pauses refresh writes to that slot until the start returns.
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
The one exception is a microVM pod under `keep_volume`: its Sandbox owns one `issue` claim template, and the claim made from it outlives the pod ([A kept volume on a microVM pod](a-kept-volume-on-a-microvm-pod.md#a-kept-volume-on-a-microvm-pod)).
Each Sandbox carries the tree's `legion.dev/tree` label, which is how the tree's cleanup finds them.
Each tree also has one durable lifecycle record (`tree_lifecycles`, keyed by the normalized project token and the tree):
an epoch that is open, cleanup-reserved, or cleanup-confirmed, and the authority that opened it.
Workflow admission opens an epoch when it admits a root or reopens a closed root's tree for a child's next change.
An authenticated operator spawn of a root architect opens an operator tree's epoch.
Every claim binds the open epoch in the same short transaction that first writes it, and every spawn, resume or retry binds again before it launches, all under the fact path's one global serializer.
A reserved epoch refuses those writes with a named wait that keeps the start's outbox row and charges no launch failure;
a confirmed epoch admits nothing until admission opens the next one.
A workflow root whose key names an open operator tree waits for its slot behind that tree's epoch, and when it leaves the workflow while it waits (a person parks it, or someone moves it to a running tree's status) its record goes to `done` and nothing more:
the operator's claims and pod carry the root's tokens and names, so the workflow queues no stop, `issue_suspend` or tree close for them.
`todo` with the label queues it again.

When an issue leaves the workflow, the daemon queues `issue_suspend` after its per-role stops.
A root's departure applies this to every member of its tree.
An issue keeps its Sandbox while the stop spares a claim for an open production check or a retro after a close.
A checker waiting between looks stays live and messageable.
Ordinary idle release checks its workspace, stops its processes and frees its pod after the configured idle period, even after the issue or its root leaves the workflow.
Role-topic publishes, direct Envoy messages and human comments or answers routed by Dispatch reach the live session or resume its saved session after release.
They open no look and change no schedule or verdict.
Another active role and unpushed workspace work keep the pod.
An active look and a project pause keep their existing fences.
If only the open check makes a pod eligible for idle release, a suspension that the operator or controller holds over any claim of that pod keeps it (`unowned_operator_suspended`).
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
On a later admission, the role's next launch creates a Sandbox if the old one is gone and resumes its recorded session unless the daemon has dropped that session.
The issue pod's launch waits for any suspension already in flight.

A root's departure queues its tree's close unless a production check the close waits for or a retro after a close is open.
The last such check's close queues cleanup; if a retro held cleanup, it cannot start before the hour after the last retro ends ([The retro after a close](https://cybermonklabs.github.io/legion/legion/concepts/#the-retro-after-a-close)).
A workflow close reserves cleanup only for the root generation it closed; a re-admission or a reopen for child work that committed first prevents a stale close from reserving cleanup.
An operator close reserves cleanup only after authentication.
Either reservation comes before the census, which then reads every stored claim of the tree, including one that persisted before the reservation but has not launched yet, and deletes nothing until all of them retired.
A reservation that is not confirmed resumes on the next attempt, even after a re-admission, and stays the new start's wait until API confirmation:
a close row that already reserved cleanup still retires its claim and drives that cleanup even if its generation is stale.
A launch checks its tree's epoch again just before it records `launching` and calls the runtime, so a reservation committed after the claim bound refuses it there, with the same uncharged wait.
Every lifecycle step takes the global serializer before it reads the lifecycle row.

Once every claim of the tree has retired, the runtime deletes the tree's Sandboxes, found by listing them from the API by the tree's label, in any order (`CleanupTree`, `internal/runtime/sandbox/cleanup.go`):
each delete carries the listed object's UID and resourceVersion plus `foreground` propagation and is awaited until the API no longer has it, the listing is read again until it holds none, and a delete the API refuses because the Sandbox changed since the listing lists again after a short wait.
The orphan sweep keeps a Sandbox while the store says its home is the tree named on its label (`Store.IssueSandboxHome`).
If another tree's launch relabels a Sandbox before cleanup deletes it, the delete's fence fails and the next listing omits that Sandbox.
Agent Sandbox v1.0.3 creates each Sandbox's PVC with that Sandbox as its controller owner and `blockOwnerDeletion: true`;
foreground deletion keeps the owner visible until Kubernetes garbage collection deletes every blocking dependent
— an issue Sandbox's role Secrets, one for each role its pod was built with, and the claim a controller's or a cache's Sandbox owns.
The restricted daemon has no PVC API verb, so a Sandbox's absence after its foreground delete is the API's confirmation that what it owned is gone; it does not read or delete a PVC.
An issue's ephemeral disk is not among those dependents: it is its pod's own, and it goes when the delete takes the pod.
A kept volume is among them: its claim is the issue Sandbox's, so the delete waits until the garbage collector deletes it ([A kept volume on a microVM pod](a-kept-volume-on-a-microvm-pod.md#a-kept-volume-on-a-microvm-pod)).

An operator-created tree has no workflow record:
its stored operator authority, not a zero or sentinel generation, selects the operator cleanup entry point, which then applies the same cleanup without manufacturing a workflow issue.
A tree closed before any of its Sandboxes was created lists none and confirms its reservation without deleting anything.
A root can leave admission's waiting line before the daemon opens its tree.
There is then no lifecycle to reserve and no tree cleanup to run; the orphan sweep deletes any Sandbox with no home.

A change of parent can move a parked member and its descendants to a different live tree.
The move queues suspensions for claims still in the old tree, and a launch waits if a claim of the issue still runs there.
The claims keep their sessions.

A request on a closed child of a done root waits for admission to reopen the same tree at a new epoch.
The launch recreates any Sandbox that cleanup deleted, provisions the workspace from the child's branch and resumes the recorded session.
A request on a child of a parked root waits for the root's own `todo`.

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
The census accepts one kind of issue Sandbox rather than refuse it: one whose disk shape is not the one its issue's launch renders (`diskShapeChange`, `internal/runtime/sandbox/relaunch.go`).
That is a Sandbox that still owns the `issue` template the release before the pod-owned disk gave it, or one that a change of `keep_volume`, of the issue's sandbox, or of the volume's class, size or access modes left behind.
`spec.volumeClaimTemplates` is immutable in the CRD, so the only way to the launch's shape is the delete-and-create of the issue's next launch that starts a pod, and a refusal would stop the daemon until an operator had deleted one Sandbox per open issue by hand.
So the census logs the Sandbox instead, and the launch replaces it ([Cutting over to the pod-owned disk](cutting-over-to-the-pod-owned-disk.md#cutting-over-to-the-pod-owned-disk), [A kept volume on a microVM pod](a-kept-volume-on-a-microvm-pod.md#a-kept-volume-on-a-microvm-pod)):
`sandbox runtime: the issue Sandbox does not have the disk shape its launch renders, so the issue's next launch that starts a pod replaces it`, with the Sandbox in its `sandbox` attribute and the reason in its `reason` attribute:
`a Sandbox of the release before the pod-owned disk`, `the launch now keeps a volume`, `the launch now keeps no volume` or `the volume's class, size or access modes changed`.
The census logs nothing for a Sandbox that has its launch's shape.
A repository cache's Sandbox (`legion.dev/cache`) is judged by its own shape alone (`cacheSandboxShape`), never as a pod of a kind.
Once the store opens and before it migrates, the daemon refuses a claim that still records a Sandbox locator of the layout before issue pods (no pod uid, container or generation), that earlier controller's claim included.
A deployment of an earlier layout clears all of it before it upgrades ([Upgrading a deployment with running trees](upgrading-a-deployment-with-running-trees.md#upgrading-a-deployment-with-running-trees)).
The daemon runs on a host its pods can reach and serves the worker stream they dial.
The controller is `legion controller start` on the operator's machine, or, under `controller: daemon`, a pod of its own with one launcher that the daemon launches ([The controller](the-controller.md#the-controller)).
