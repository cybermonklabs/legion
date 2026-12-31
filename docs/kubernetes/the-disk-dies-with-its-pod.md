# The disk dies with its pod

This describes every issue pod except a non-virtual microVM pod under `keep_volume` or of an issue admitted under `codex_issues`, whose Sandbox owns the volume so it outlives the pod ([A kept volume on a microVM pod](a-kept-volume-on-a-microvm-pod.md#a-kept-volume-on-a-microvm-pod)).

An issue pod's disk is the pod's own: a generic ephemeral volume declared in its pod template (`issuePod.disk`, `podkind.go`), whose claim Kubernetes creates when the pod starts and deletes when the pod goes.
Its size and class are what they were when an issue's Sandbox owned the claim
— `runtime.kubernetes.issue_volume` (50Gi by default) and `storage_class`, `ReadWriteOnce` — and what changed is who owns it and how long it lives.
The claim is named for the pod and the volume, `<pod>-issue`, the pod's name being the issue's Sandbox name (`legion-<project>-<issue key lowercased>`);
the pod is its owner; and garbage collection removes it with the pod.
It carries no label at all: the pinned Sandbox CRD declares an ephemeral volume's `volumeClaimTemplate.metadata` a bare `type: object` with no properties and no `x-kubernetes-preserve-unknown-fields` (`internal/runtime/sandbox/testdata/sandboxes.agents.x-k8s.io.yaml`), so the API server prunes whatever is set there without a word, and a test holds the manifest the runtime builds to that pinned CRD (`TestManifestMatchesTheSandboxCRD`).
An operator therefore reads an issue's disk by its name and its owner, never by a selector:

```sh
kubectl -n legion get pvc legion-<project>-<issue key lowercased>-issue \
  -o custom-columns='NAME:.metadata.name,PHASE:.status.phase,OWNER:.metadata.ownerReferences[?(@.controller==true)].kind,OWNERNAME:.metadata.ownerReferences[?(@.controller==true)].name'
```

`kubectl -n legion get pvc -l legion.dev/issue=<KEY>` answers nothing whatever the issue is doing, and so does any other selector over an issue's disk.

Outside a kept volume, an issue's Sandbox owns no `volumeClaimTemplates` entry at all (`issuePod.disk`), so nothing an issue works on is held by an object that outlives its pod.
Two other claims are still a Sandbox's and are untouched by this release:
the project controller's, `issue-legion-<project>-controller` (`IssueClaimName`, from its Sandbox's one `issue` template, [Daemon-launched controller](daemon-launched-controller.md#daemon-launched-controller)), and each repository cache's, `cache-<cache sandbox>` ([The repository cache](the-repository-cache.md#the-repository-cache)).
Neither holds an issue's clone or workspace.

A saved report of an agent (`acp_roles`) that has no final answer of Dispatch yet would be lost with the disk.
So the update round and a launch keep a live pod for as long as its launchers tell of such a report, and for five minutes when it is not known if the disk holds one.
The same holds for a kept volume that the next pod does not keep, or keeps in another class or size.

Every end of an issue pod is therefore the end of that pod's disk, and the ends are these:

- **a launch replaces the pod**, because it cannot run the launching role as a pod created now would and no worker in it can be asked to push first:
  it runs the layout before one container, or its launchers dial a worker stream a pod created now is not handed and never redial it.
  A pod the launch finds suspended, ended, with a failed init container, or with a role's launcher Secret that no longer binds it is replaced too ([Pinning a release that drops what a running pod still uses](pinning-a-release-that-drops-what-a-running-pod-still-uses.md#pinning-a-release-that-drops-what-a-running-pod-still-uses)).
  A live pod built without the launching claim's slot, such as the slot of an agent the issue's plan named since, is the exception: the launch writes nothing and replaces nothing, and only the pod's update round replaces that pod; the launch answers a wait that names the pod (`runtime.AwaitsPodUpdate`), which the supervisor charges nothing for and tries again every minute.
  A Sandbox of another disk shape than the one the launch renders replaces a working pod only at the cutover from the release before the pod-owned disk, where the pod's shape record does not drift ([Cutting over to the pod-owned disk](cutting-over-to-the-pod-owned-disk.md#cutting-over-to-the-pod-owned-disk)).
  Every other disk-shape difference is drift that drains: a launch into the working pod keeps that pod and its volume until the pod ends, and only the launch that starts the issue's next pod replaces the Sandbox, whose new pod takes the configured shape (the disk-shape end below).
  An issue admitted under `codex_issues` is the exception: its launches refuse a changed storage class or size and replace nothing ([A kept volume on a microVM pod](a-kept-volume-on-a-microvm-pod.md#a-kept-volume-on-a-microvm-pod)).
  The account the pod runs as is not one of those, though it is fixed for the pod's life: a change of `runtime.kubernetes.pod.service_account` reaches an issue at its next pod.
  Until then a pod's agents hold the identity the old account grants, so an old account is deleted only once no live pod of it is left.
  Under the secrets broker, `BROKER_SESSION_ACCOUNT_PAIRS` has to be live on the broker before the change, pairing the old account with the new, or the broker refuses each live role's session name to its pod on the new account (`403 SESSION_HELD`) and the role's grants, pending requests and withheld secrets stay behind (the item on moving the daemon's pods in [Operator configuration](operator-configuration.md#operator-configuration));

- **an update round replaces the pod**, for a role that waits for a new pod, after a correction of the issue's repository, or at the controller's `replace_pod` (`requestPodUpdate`), once every role it asks has answered, no turn runs and each role's report since its last turn names no running background work, or at the round's bound, and once the repository cache the new pod needs is ready.
  The daemon does not read the pod's workspace before it replaces the pod.
  A live pod whose configuration has drifted is never replaced where it is found, because that would end every role's turn in it and delete the disk with everything unpushed on it.
  No other difference alone opens a round: the pod keeps working until one of the other ends here, and the issue's next pod is made from the configuration then: after a move to `backlog` and a `todo`, after a launch finds the pod gone or ended, or by an update round;

- **the issue is stopped**: its close as `done`, or a move to `backlog`, `icebox` or `triage`, runs the durable suspend effect, which sets the Sandbox `Suspended`, waits its pod out and deletes the Sandbox with the role Secrets it owns, one for each role its pod was built with (`SuspendIssue`, `internal/runtime/sandbox/issue_suspend.go`), logging `sandbox runtime: deleted the closed
  issue's Sandbox and the role Secrets it owned`.
  The pod's disk went with the pod before the Sandbox did;

- **the pod is closed**: the later cleanup of the pod of a child that left the workflow while its tree runs on, or of an issue that closed in a tree that lingers, subject to the close's pod, turn and retro checks, without a read of its workspace ([Releasing a pod nothing uses](releasing-a-pod-nothing-uses.md#releasing-a-pod-nothing-uses)).
  No pod that a live claim of an issue in the workflow holds is released for idle time, and the next start of a claim of the issue brings a new pod, whose workspace provisioning makes from the issue's pushed branch;

- **the tree's root leaves the workflow**: the tree lingers, and every issue of it gets the same durable suspend effect, a child still in progress included (`beginLinger`, `internal/workflow/linger.go`).
  An issue whose retro or open production check keeps an agent is the exception, and its pod stays for that agent.
  So is a child that the daemon had recorded as closed: its own close ended its pod, and a pod that still stands goes by the cleanup above.
  Where the operator runs a tree under the root's key, the root leaves that tree alone and no pod goes (`leaveUnderOperator`);

- **the project is released**: the release asks the roles of each issue pod whose work needs it to push, stops the pod's claims and deletes its Sandbox by the same suspension (`stopAndDelete`, `internal/daemon/projectrelease_pod.go`; [Releasing a project's pods](releasing-a-projects-pods.md)).
  It leaves a pod standing, and says why, where it could not ask the roles, record the stop of a claim, settle a replacement of the pod or delete the Sandbox, and where the release finished or the daemon stopped as the delete began;

- **the tree closes**: at the linger's expiry its cleanup foreground-deletes every issue Sandbox of the tree, in any order (`CleanupTree`, `internal/runtime/sandbox/cleanup.go`), except the Sandbox of an issue that now lives in another tree
  — a child carried into a tree of its own, or one that waits for its slot there — whose Sandbox the cleanup relabels for that tree, leaving its pod and the unpushed work on its disk; while a claim of that issue still runs outside its tree, the cleanup leaves the Sandbox as it is;

- **the orphan sweep** deletes a Sandbox of a tree whose cleanup confirmed or that has no lifecycle (`ReconcileOrphans`, `internal/runtime/sandbox/sandbox.go`), taking its pod, and the pod its disk.
  It keeps a Sandbox whose issue lives in another tree, by the cleanup's rule, and gives it that tree's label;

- **the node goes**, or the kubelet evicts the pod, or anything else outside the pod ends it.
  Agent Sandbox recreates a `Running` Sandbox's pod under the same name at once, and that pod brings a claim of its own:
  the same name, a new uid, the new pod as its owner.
  Nothing waits for a detach, since the replacement mounts no volume the pod it replaces held, so the `FailedAttachVolume` and `Multi-Attach` events a reattached `ReadWriteOnce` volume used to produce do not arise for an issue's disk.
  Its role launchers' first hello binds the role Secrets to it, so the roles' next launches keep it rather than replace it again ([The daemon's Kubernetes request rate](the-daemons-kubernetes-request-rate.md#the-daemons-kubernetes-request-rate)).
  The daemon reads what ended the pod and logs that reading, continues the roles of such a pod uncharged where it read the end as one from outside the pod, and counts the end as a stop of each role's process where it did not (below).

**What ended the pod.**
The daemon reads what ended each watched pod where its informer delivers the end, and writes one line for the reading that decides the end, the daemon's own end or one from outside the pod (below), whether the first event of the end made that reading or a later event read the end again (`captureEndReading`, `internal/runtime/sandbox/end_reading.go`):
`sandbox runtime: read what ended a watched pod`, naming the pod, the reading, the words that reading was made from, the reason the cluster gave, and, as `ended`, every role of the pod whose process the end ended.
The line is at warning level for an end from outside the pod and at info level for the daemon's own end.
A reading of neither kind decides nothing and writes no line, though the daemon keeps it and reads the end again at the pod's next event.
An end read while the daemon watches no claim of the pod, as a boot reads each end that came while no daemon ran before its reconciliation adopts the pod's claims, writes that line once the reconciliation has adopted them (`tellEndReadings`), and only once.
The line says what ended, and nothing of what any claim got for it.
Two readings say something outside the pod ended it, `pod_end_not_ours`:

- the informer saw the pod carrying a deletion timestamp that no act of the daemon's own accounts for, while the pod was not yet terminal.
  The daemon deletes no pod itself — it writes the pod's Sandbox, and the Agent Sandbox controller deletes the pod — and before each such act of its own it records the pod the act ends, so an end no record of its own answers for was made by something else, but for the three ends of its own below that no record answers for.
  It finds that pod in its informer's store, or, where the store has not yet seen it, as for a pod the controller made a moment before, it reads the pod from the API server (`meanToEndPodOf`).
  A read that fails records nothing: the daemon logs `sandbox runtime: could not read the pod an act of the daemon's is about to end; its end is not recorded as the daemon's own` at warning level, naming the Sandbox and the error, makes the act all the same, and reads the pod's end as an end from outside the pod.
  The suspension of the Sandbox of a launch that failed after its `Running` patch looks in the store alone (`suspendFailedLaunch`), because a read before its patch would spend the patch's one 30 s bound and could leave the Sandbox `Running`; a pod the store has not yet seen then gets no record, and no role's process had started in the pod of that launch.
  The record is held in memory alone (`meanToEndPod`), so after a daemon restart between its act and the pod's end, an end the daemon itself made is read as an end from outside the pod;

- the pod ended carrying a `DisruptionTarget` condition, which the control plane and the kubelet set on a pod they are ending, or with one of three reasons on its own status:
  `Terminated`, `NodeShutdown` or `Preempted` (`clusterEndedReasons`, `end_reading.go`).
  A pod whose status reason is `Evicted` is such an end only with the condition, which the kubelet sets when it evicts a pod because its node is under pressure.
  An eviction for node memory or disk pressure whose kubelet message names a container of the pod using more memory, or more ephemeral storage, than it requested is not such an end, though it carries the condition (below).

An end the daemon itself started reads `pod_end_ours` whatever the pod's status says, because the daemon recorded its act before it made it (above): a pod the daemon is releasing that the kubelet then evicts is read as the daemon's own end.

A pod already terminal, in the phase the kubelet sets on a pod it has ended, is read from its status alone, and a deletion timestamp counts only on a pod not yet terminal.
So a failed pod the cluster did not end is read neither way whether the controller's delete of it reaches the daemon in the same event as the failure or in a later one, and a deletion the daemon saw first on the running pod stays an end from outside it when the pod then turns terminal.
The rule has one cost: an outside delete the daemon first sees when the pod is already terminal is read neither way rather than as an end from outside the pod.
That is rare: the informer hands the daemon each watch event in order, and a graceful delete sets the deletion timestamp on the running pod before the kubelet makes it terminal, so the daemon sees the running pod's deletion first.
It sees the terminal pod first only when its watch missed that update and a relist delivered only the later state, which is an inference from how client-go's watch and relist behave that no test proves.

The daemon keeps each reading for as long as the pod stays in its informer's store, and for ten minutes after the informer delivers the pod's delete (`endReadingRecordLife`, `end_reading.go`), so a reading made when the end began still answers for the pod's roles when the end finishes.
That is for a node that fails: its pods stay in the store under their deletion timestamps through the taint manager's evictions and the node's grace, which can run well past ten minutes, and no role of such a pod is judged for its end until the pod has left the store or its Sandbox holds a new pod.
A later event of the same pod, such as a second eviction, leaves an end read from outside the pod, or as the daemon's own, as it was read; it reads again only an end of neither reading, so that end is read as it would have been had all its facts come in one event.
An end the informer never saw is read neither way: a pod deleted while the daemon was restarting, since the readings are held in memory alone, or a pod the informer saw only while it was `Running`, because its watch missed the deletion and the relist that followed found the pod gone or replaced.
An end from outside the pod that the daemon read is continued uncharged however each later report of that role's process is read, because the daemon keeps a record of that end from its first reading.
A restarted daemon does the same where that record reached the daemon's store, whichever of the runtime's report of the ended pod and the boot's relaunch reaches each role first.
The record goes into the store with any write of the role's claim.
Where no write of the claim reached the store between the end and the restart, the new daemon continues the role uncharged only if it reads the end again as one from outside the pod, and otherwise counts the end as a stop of the role's process as an end of neither reading is (below): one death where the role held a task or a turn, and a task the role held is still sent to it again.
The same holds with no restart where the store refused, by one of its rules, the write that took back the role's task after the end, and did not only fail it as on a lost connection: the daemon builds its memory of the claim again from the stored row, which holds no record of that end.
An end the daemon first judged a death of the role's own process stays that death, whatever a later read of the pod says, and stays it after a restart, or after a write the store refused, where a write of the claim carried that judgement into the daemon's store.
A read that finds the role's process running ends that judgement without telling the role it died.
The death stays counted, as any death is.
If the relaunch of that death still waits for its turn, in the wake pacing or behind a project pause, the daemon drops the relaunch and keeps the running process.
The drop stands in for the ready of the launch it dropped: where the role's agent was already up, having said it was ready, the drop sets the launch failures to 0, as that ready would have.
An agent that has not said it is ready, in any state before that ready, keeps its count until the next ready sets it to 0: its own, or that of the launch that replaces a process that cannot register.
Otherwise, a launch failure the death's relaunch was charged stays counted until the role's next ready clears it.
The next prompt still tells an earlier untold end in its own words, including the memory guidance if the task already carried an out-of-memory mark from that end.
If the false death took the task back, the daemon sends it again with a sentence saying that it read the process wrongly as ended, after an earlier end that is still untold, in its own words, and with its memory guidance where the task carries that end's out-of-memory mark.
That take-back replaced the prompt the role was running, so a result of that prompt, a provider error among them, is stale: the task sent again carries no note of it and no retry for it.
Each later send of that task to that process carries the sentence too, after a provider error or a second false death, until a turn runs the task to its result.
An earlier end that the prompt the false death took back had told is untold again, so the task sent again tells it, unless the daemon has taken a clean result of that prompt since it last started.
Where that result was a clean one the daemon has not taken since it last started, the role is told that end twice, with the interruption of the task's turn where that end took the task back: a clean result that comes after the false death is stale, and one that came before the daemon's last restart is gone with that daemon's memory.
An earlier end that a prompt run to its result told is not told again where the daemon has taken that result since it last started, and the task sent again then says nothing of an interruption.
The daemon judges a later end of that process afresh, and the role is told what the same end would tell with no false death before it, so an earlier untold end that the read put back is still told in its own words.
An end that cut off the role's work tells its cause, and so does a death the daemon tells in plain words, for memory or for the pod's own disk, of a role that holds its task; any other end tells nothing of itself, so where no earlier end is still untold a role that holds a task is sent its task alone, and a role that holds none is not woken.
An end the daemon first judged its own replacement of the pod stays that replacement: a later report of the pod read neither way, as after a restart that lost the daemon's record of its act, relaunches the role uncharged in its own session, telling it that its pod was replaced where the end cut off its work, on the daemon that judged it and after a restart where a write of the claim carried the record of the replacement into the daemon's store.

An end read `pod_end_not_ours`, by either of the two readings above, costs its roles nothing, however often it comes.
The daemon continues each role of that pod in that role's own session, charges no death and no launch failure, and sends each role the task it owed again.
The turn each role was in is lost with the pod, and the task goes back to waiting until that session resumes.
The daemon keeps no count of these ends, so the tenth in a row costs a role what the first did, whether its agent was ready or still starting and whatever work it held.
So a pod evicted because a neighbour's memory or disk use drove its node into pressure restarts free each time, since that eviction carries `DisruptionTarget` and its message names no container of the pod over its request.
That is chosen: the role cannot fix a cause outside its pod, and charging such ends at a limit would only turn a loop of restarts into a claim that runs nothing.
Such an end ends the turn it interrupted, as a charged death does, since the agent that turn belonged to is gone and never ends it, so a later death of the relaunched agent is not charged against that turn.
Each claim writes its own line for what it got, at info:
`supervise: the claim's pod ended from outside it; continued in its own session and charged nothing`, with `starting`, which says whether the claim's agent was still starting when its pod ended, and the `detail` of the reading.
While the pod's issue waits on its open children, the daemon continues only its architect, each role that holds a task of the issue's work, and each worker of a running step of another task of the issue.
Any other role's claim is queued with its session kept instead, charged nothing, and writes no such line.
The next start of that role launches it in its kept session; for the worker of the step the wait holds, that is the start that ends the wait.

An end of neither reading is one of the pod's own, or one the daemon cannot place.
An end of neither reading is counted as before this release, as a stop of each role's process the pod ran ([Liveness rules](liveness-rules.md#liveness-rules)):
each stop is one failed launch, which the relaunched agent's ready sets back to 0, as does the drop of that relaunch where the daemon finds an agent already up running while the relaunch still waits (above), so failed launches fail the claim only when they reach the limit with no ready between them; and, after the role's ready, a stop while the role held a task or a turn is also a death, which clears only when that work ends, so at the limit the deaths fail the claim.
After a ready, a stop of a role that held neither is restarted with no limit, while a role that stops before its ready every time fails at the failed-launch limit.
`Evicted` with no `DisruptionTarget` condition is such an end:
the kubelet gives that reason, and no condition, to a pod that went over its own ephemeral-storage limit, a container's ephemeral-storage limit or an `emptyDir`'s `sizeLimit`, and the pod that replaces it runs the same task into the same limit.
An eviction for node memory pressure whose kubelet message names a container of the pod using more memory than it requested is such an end too, though it carries the condition:
the kubelet evicts the pods using more than their request before any pod within its own, so that pressure was the pod's own memory use, and the pod that replaces it runs the same task into the same pressure (`overRequest`, `end_reading.go`).
The message names each such container in the words `Container roles was using 9437188Ki, request is 8Gi, has larger consumption of memory.`, and an eviction whose message names no container of the pod's own spec is a neighbour's, read as an end from outside the pod.
An eviction for node disk pressure whose kubelet message names a container of the pod using more ephemeral storage than it requested is such an end too, for the same reason:
its message names each such container in the words `Container roles was using 7Gi, request is 6Gi, has larger consumption of ephemeral-storage.`, counting as the container's use its own disk, its writable layer and its logs, and never `$TMPDIR`, which is on the issue's volume.
Disk use in the pod's `emptyDir` volumes on the node's disk — each role's config home and stage on the role homes volume, with its home layer there too in a pod of a worker image from before the layer's move to the issue's volume, and the test database in its `emptyDir`, where `runtime.kubernetes.test_postgres_disk` is not set — names no container in that message.
So on a pod whose ephemeral-storage request is below its limit, as at the daemon's defaults of a 6Gi request under an 80Gi limit, a node disk-pressure eviction of such use is read as a neighbour's, an end from outside the pod.
Such an eviction is continued with no limit, each time on a new pod whose `emptyDir` volumes start empty.
A pod whose ephemeral-storage request equals its limit is evicted by that limit first, since the pod's limit counts its `emptyDir` volumes too, and that end, `Evicted` with no `DisruptionTarget` condition, is read neither way.
An end the daemon itself started is its own whatever the pod's status says, so a pod the daemon is releasing that the kubelet then evicts continues no role.
A reason outside the cluster's three is such an end too, `UnexpectedAdmissionError` among them:
a node refused that pod before it ran, and the pod that replaces it would meet the same refusal.
So an end the daemon waived would be relaunched for ever.

For a death of the pod's own memory or disk use the daemon also reads the cause and its numbers where the end is (`runtime.DeathCause`, `internal/runtime/runtime.go`):
the memory limit of a `roles` container that ended `OOMKilled`, as the pod's spec holds it;
for `Evicted` with no `DisruptionTarget` condition, the disk limit the kubelet's message names, or, where that message's limit does not parse, the limit the pod's spec holds it to;
and for an eviction whose message names a container of the pod over its request, the resource, that use and that request, as the message gives them.
It keeps the cause with the reading, so a role's end carries it also when the pod has left the store before the claim is checked.

The runtime hands the reading and the cause to the supervisor with each role's end (`runtime.Observation`'s `EndReading` and `Cause`).
The supervisor decides each role's end on the reading, as above, and tells a death for memory or for the pod's own disk in plain words from the cause (`plainCause`, `internal/supervise/plain_cause.go`).

The update round is how a role that a running issue pod cannot run gets a new pod without taking the disk out from under the other roles.
Every launch records the configuration its pod was built from on the pod template, as the `legion.dev/pod-shape` annotation (`podShape` in `internal/runtime/sandbox/drift.go`, written where the template is built):
the image every container runs, the pod kind's one reservation, the operator's `runtime.kubernetes.pod` volumes and mounts, and the size of the pod's disk.
A microVM pod's record, an issue pod's or the controller's, also holds the sandbox it runs in, with `keep_volume` where an issue pod's is on, and a gVisor pod's holds none ([Pods in microVMs](pods-in-microvms.md#pods-in-microvms)).
The orphan sweep compares that record with what the runtime would build now, and adds the facets of the live pod whose worker can still be reached
— the operator's volume and mount holding the role's overlays, the secrets broker's enrollment, the exchange identity, the session store and the gh projection — with the leak check digest the pod records, the ServiceAccount it runs as and the daemon contract it was made under (`PodDrift`).
The sweep adds one reason of its own that the runtime cannot state, the repository the pod was built from:
it reads that repository from the pod and compares it with the one the issue's record holds now (`repositoryDrift`, `packages/daemon/internal/daemon/podupdate.go`), which a correction of Dispatch's fact moves.
Two names that are both there and differ are drift, read as the daemon reads any pair of repository names: without regard to case, and a configured rename's two names as one repository.
Quantities are compared as amounts, so a disk written `1024Mi` and one written `1Gi` are no drift.
**A Sandbox whose template carries no such annotation was built before this release and is compared by image and by its roles alone** (the roles its launcher's command names, `builtRoles`, as every pod's roles are read), never by its reservation, volumes, mounts or disk:
nothing recorded the rest of what that pod was built from, and a guess would replace pods the operator never changed.
A pod built without a role or a slot drifts on `roles` only where it is read for a claim of that role or a start of that role waits on it (`rolesDrift`, `waitingStartDrift`), or where the issue's plan names an agent whose slot it lacks (`slotsDrift`): read for the claims of the roles it was built with alone, it drifts on no kind, and it keeps working until its release.
The template carries one more record, `legion.dev/settings-overlays`, the `PI_CONFIG_FILES` entries the pod's launches are told ([Operator configuration](operator-configuration.md#operator-configuration), "What a role started in a kept pod is told"), and no reading of drift reads it:
a pod made before that record existed opens no round for lacking it, and a change of those entries alone is no drift.
Likewise, no reading of drift reads the gateway-class mark (`legion.dev/gateway-class`) or its fencing counter (`legion.dev/gateway-class-seq`), so adding, removing or updating either on a running pod's template opens no update round and replaces no pod ([The gateway-class mark](anatomy-of-a-sandbox-pod.md#the-gateway-class-mark)).

Each reason the sweep reads is of one kind, and each kind is declared once, as one that drains or one that breaks, with its reason beside the declaration (`DriftDeclarations`, `packages/daemon/internal/runtime/drift.go`).
A kind drains where the pod's roles can keep working under it, since the old pod keeps what it was made with: the image, the reservation, the operator's volumes and mounts, the disk size, the sandbox, a role's overlays (a role started in the kept pod is told the entries the pod was made with that it holds), the leak check digest the pod records (a role started in the kept pod is told that digest), a GitHub owner the daemon newly serves and the pod lacks, every drift of the exchange identity under which no launch into the pod is refused (`exchange_identity_served`), and the roles and slots the pod was built with where a start, a claim or the issue's plan needs one it lacks (`roles`: every role the pod was built with keeps working in it).
A kind breaks where a role can lose a credential or a store it writes, or cannot work at all: the ServiceAccount, the secrets broker's enrollment, the exchange identity where a launch into the pod is refused until its round replaces it (`exchange_identity`), the session store, the two gh layouts from before contract 152 (a repository directory in the gh volume, and a Secret projection with no pairs file), and the repository the pod was built from where the issue's record has moved to another (`repository`, which the daemon decides itself).
A recorded shape that cannot be read breaks, and so does a pod below the floor ([Contract discipline](contract-discipline.md#contract-discipline)); a kind no declaration names breaks too.
One kind that drains is also declared as one a start waits on (`StartWaits`): `roles`, since a role the pod was built without cannot start in it, and its start waits on its row (`roleWaitsForItsPod`) and a launch of it with no row writes nothing and waits, charged nothing, with the pod named on its claim (`runtime.AwaitsPodUpdate`).
The daemon adds a reason of that kind for each such start itself, where the runtime still says the issue's pod lacks the role or, for a review role, its recorded review commits (`waitingStartDrift`, `waitReasons`), and for each claim of a review role whose pod lacks its recorded review commits (`reviewCommitsDrift`), as it adds `repository`.
A round opens over drift of a kind that breaks or that a start waits on, and only while a role waits for the pod or where the drift is the repository (`reconcileIssuePodUpdate`).
A role waits where its start's row or its claim waits on a slot or a role the pod lacks or on review commits the pod cannot prepare, where a delivery to a running review role is held for those commits (`waitBegan`), or where a launch of a claim with no process was refused for this pod for any reason, such as another session store, a missing exchange identity or a Codex role's ServiceAccount (`AwaitsPod`).
An agent that the issue's plan only names does not wait yet.
Any other drifted pod opens no round, whatever the kind, the pod's age and the number of daemon restarts, and no key bounds that age:
it keeps working on its old image and settings until one of the other ends above, and the issue's next pod is built from the configuration then.
The two limits below hold back an opening.
If the replacement uses a [repository cache](the-repository-cache.md#the-repository-cache) to provision its checkout, the daemon waits for that cache to be ready before opening the round.
If the new pod can reuse a complete checkout for the same repository on its kept volume, it does not wait for the cache pod to become ready.
The daemon still checks the cache resources that provisioning needs.
A repository correction needs a new checkout and can still wait for the cache pod.
A cache pod that needs to restart does not count as ready for the replacement, even if it can still serve requests.
While an unready cache or an unreadable replacement repository keeps a round over breaking drift from opening, each sweep writes one line that names the issue, the round, the pod and what holds the opening:
`supervise: the pod update round waits for the replacement repository cache before opening`, or `supervise: no update round opens while the replacement's repository is unread`.
Nobody is told: the controller's only automatic notices are of an issue's creation, its close and its priority change.
No round is open yet.
The round and its opening log name every kind of drift, including kinds that drain.
A round found open at a boot whose first reading holds a kind that breaks, or that a start waits on, goes on, its reasons written again.
A round that only a claim's wait opened can end at that first reading as one over drift that drains: the claim keeps the pod it waits on in memory only, so the restarted daemon reads no wait until the claim's next try is refused; the walk of the pod updates that the refused try asks for, or else the next sweep, opens the round again.

What the sweep then opens is one round per issue, since every role of an issue shares its one pod (`reconcilePodUpdates`, `packages/daemon/internal/daemon/podupdate.go`).
The round is recorded on every claim of the issue that has a session and is not over (queued with its issue out of the workflow for good), since its agent has run and may hold unpushed work, and on a claim whose launch waits on the round's pod, with a session or with none (`postedClaims`).
One rule says which of those claims the round asks and which it waits for (`roundAsks`), so the round waits for each claim it asks and for no other (dispatch://INFRA-4109 R2).
It asks each of them but a `failed` claim, a claim that left the round's pod, a claim the round passes over, and a claim whose launch waits on the round's pod (below).
The daemon publishes one message to each role the round asks, on the role's own Envoy topic, including the architect's (`askRound`, `record.UpdateAsk`).
The ask names the drift, the round's id and its deadline.
It asks each role to save its own work in this order.

1. Push deliverable work to the assigned branch when safe and permitted.
   If you cannot safely push your own work there and want to keep it, use a new recovery branch.
   Record the repository, full branch ref and exact commit on the Dispatch task.
   Fetch the exact ref into `$LEGION_WORKSPACE` if that copy has the same origin as the recovery branch's repository.

2. Let subagents and background jobs finish.
   Stop those that cannot finish before the round ends.
   Have each subagent save its own work the same way.

3. Attach other files to the issue in Dispatch.
   Put searchable text in a Markdown document.
   Put files larger than 25 MiB in the deployment's storage and link them from Dispatch.

4. Answer `ready_for_update` with the round's id.

5. End the turn.

The text is the one `supervise.UpdateTask` builds from the reasons and the opening the round recorded, so every role of one round reads one text.
Each role the round asks that has not answered is asked once per round by an ask that reaches its session: the daemon marks the claim asked (the `update_tasked_at` column) when the publish reached a session, an ask that finds no live session on the role's topic marks nothing, the next sweep that finds the role ready asks it again, and no sweep asks a role while an ask of the round still waits for it in the outbox.
The daemon asks a role only once its agent has said it is ready (`supervise.SaidReady`).
A claim that is queued, launching, or registered but not ready has no live session on its role's topic, so the sweep asks it nothing yet and writes no mark on it, and the round waits for it all the same.
The first sweep after its agent is ready asks it.
A ready session claims its role's topic inside its first turn or at the first-turn bound, so a message published inside that window finishes undelivered, and the next sweep asks that role again.
The message can reach a role in the middle of a turn, and it tells the role to act at once.
The round wakes and resumes no role to read the message.
A claim whose session the daemon ended, a project pause's stop and a project release's stop ([Releasing a project's pods](releasing-a-projects-pods.md#releasing-a-projects-pods)) among them, runs no process and no turn in the pod, so the round passes it over: it neither asks that claim nor waits for it, whatever the workspace holds (dispatch://INFRA-4109 R1).
An ask would reach no session, and a wake or a resume would override the reason the daemon stopped the claim.
An ask whose role has answered the round by the time the outbox publishes it finishes without a publish (`UpdateAskAnswered`): the sweep read the role before it answered, and an answered role is not asked what it has done.
A `failed` claim is left out the same way: it runs no turn on the pod, so the round neither asks it nor waits for it, and a retry brings it back into the round as any other claim.
A claim whose launch waits on the round's pod is left out of the wait too: it runs no process there, so the round waits on no answer of it and never asks it ([The daemon's own Dispatch credential](the-daemons-own-dispatch-credential-dispatch_token_broker.md#the-daemons-own-dispatch-credential-dispatch_token_broker), under the transition file).
While the project is paused no round opens over a pod and none replaces one: a round already open waits for the resume, which starts again the roles the pause stopped (`roundClock.held`, [Pausing a project](pausing-a-project.md#pausing-a-project)).
No claim is left out of a round for the contract its plugin records:
a role whose `legion` tool has no `ready_for_update` operation is told to do the first three steps and end its turn, since its round stops waiting for its roles at the bound whatever it does.
The end of a turn is no answer at any contract: only the `ready_for_update` call answers the round.
An answer stands until the round ends, through every later turn of that role, and the daemon hands an answered role no new task until the round ends (`answeredOpenRound`):
work a later turn commits and does not push goes with the disk, since the answer is not taken back for it.
A role whose subagent or background job finishes after its answer is told to push what it made and to answer again with the same id, and the second answer takes the place of the first.
The id is what makes the answer that round's:
the daemon takes an answer only for the round the claim is in now and refuses any other, naming both ids, so an answer given to a message the role read before the round changed counts for nothing.

The round stops waiting for its roles at its bound, `pod_update_grace_minutes` after it opened (a `legion.yaml` key, a decimal number of minutes, 30 by default), whatever its roles answered (`roundBound`).
An answer only brings that moment forward: once every claim the round asks has answered (`waitingClaims`), no claim of the issue is in a turn and no claim holds the round by its activity report, the walk of the pod updates that each answer asks for, or else the next sweep, can end the round before its bound (`roundEnd.holding` in `packages/daemon/internal/daemon/podupdate.go`, `podRoundPass`).
A claim holds the round by its report while it runs a process — its state is neither `failed` nor `queued`, the state of a claim whose session ended, with no launch since — it records a process in the round's pod, and its last activity report names a subagent or a background job that runs, or it has sent no report since its last turn started; a claim the round has not asked is weighed too, such as a role launched into the pod after the round opened.
That report is the one the close of a left pod reads ([Releasing a pod nothing uses](releasing-a-pod-nothing-uses.md#releasing-a-pod-nothing-uses)): what the role's plugin last sent to `POST /legion/v1/claims/activity` about its session's own subagents and background jobs.
This applies even to claims the round has not asked, such as a role launched after the round opened.
Oh My Pi's plugin reads its session's jobs every 5 seconds, and sends a report when what it read changes and at the end of each run that was not aborted; Claude Code's plugin sends one from its `Stop` hook.
No answer, no turn and no background work holds a round past its bound: a turn, a subagent or a background job that still runs then ends with the pod.
So a round whose background work outlives the bound runs to the bound, where the answers alone would have ended it earlier.
An async job that never ends, such as a file watcher, holds every round of its issue to the bound.
An Oh My Pi run that was aborted sends no report at its end, so its claim holds the round until its next report or the bound.
When an Oh My Pi run ends in a session other than the one its claim registered, the plugin logs a warning that it skipped the activity report.
A Claude Code role has no report before its first `Stop`, so it holds the early end until that `Stop` or the bound.
While the round waits, each role that has answered gets no next task (`answeredOpenRound`), and the round keeps its slot under `pod_update_max_open_rounds`.
A service that a role started with a name is in no report: it holds nothing, and it goes with the pod.
Each sweep that finds this hold logs `supervise: every worker of this update round has answered and no turn runs; the replacement waits for the background work its roles report, or for the round's bound`.
`background` names each claim and its reported kinds of work.
`unreported` names each claim whose missing report holds the round.
A replacement that uses a repository cache also waits, even past the bound, if that cache is not ready.
Answers, ended turns and ended background work can make the replacement due before the bound, but none of them makes a cache ready.
Pods with virtual workspaces use a different cache and do not wait for the repository cache.
Until the round ends, its claims carry it as `updateRound`, so a pod uid on the claims that has not changed is a round still open, not a keep; it is a keep only once no claim of the issue carries the round.
When the round ends, the daemon ends the pod (`ReplacePod`), each role in it is reported displaced and resumed uncharged on its own session, and the first of those resumes provisions a fresh pod from the current configuration.
A replacement the bound made, with a claim unanswered, a turn running or a claim's report holding the round, is logged on a line of its own, `supervise pod update replaced at the bound`, which names the claims that answered and those that did not, and apart from them the claims whose reports held the round (`background`, `unreported`).
The replacement asks once more, under the pod's own lock and immediately before it suspends anything, whether it is still due:
the daemon reads the issue's claims from the store again — which is how a claim created since the sweep read its list, such as the next phase's role launched into the kept pod, is counted — and it takes the same readings, the project's pause among them, at the clock as it stands then.
Before the bound, a claim that has not answered, a turn that started, or a claim whose report holds the round aborts it, as the store reads them after the replacement waited for the pod's launch turn:
nothing is suspended, the round stays open, and the next sweep decides again.
A claim that has not answered is a claim the round asks that has not answered it (`waitingClaims`).

A role's own push is what keeps its work: the replacement pushes and saves nothing of the disk, and work not pushed when the pod goes, a failed claim's and a passed-over claim's included, is lost with the disk, so the agent does it again in the new pod, by the decision recorded at dispatch://INFRA-2848/ask/dc797d9e-49a6-49f6-b279-d27702c9ebd9.
On a kept volume that the issue's next pod mounts, that work stays on the volume ([A kept volume on a microVM pod](a-kept-volume-on-a-microvm-pod.md#a-kept-volume-on-a-microvm-pod)).
An earlier release checked the disk first, from the shim, and pushed what the remote lacked; that check and the frame that asked for it are gone.
A daemon of an earlier release that sends that frame still sends it to a shim of this image, which passes it to its agent unchanged, and the agent refuses a command it does not know, which that daemon reads as a shim that predates the check, so it replaces the pod with no check of the disk.
A `legion-v20.14.0` daemon then replaces the pod once every role it asked has answered and no turn runs, or at the round's bound, and it asks no role a second time: it reads no activity report.
A daemon before `legion-v20.14.0` replaces the pod on its workers' answers, asking once more a worker whose standing answer was a turn's end.

The replacement's line, `supervise: the pod of this update round is replaced and the round is over`, names each claim with a session that the round did not wait for, that had not answered and whose work may be on the pod's disk (below), a failed claim or a claim the round passed over (`notWaitedFor`), and under `waitingOnThePodNotWaitedFor` each claim whose launch waits on the round's pod, that had not answered and whose work may be on the pod's disk, whether or not it records the round (`unwaitedOnThePod`, [The daemon's own Dispatch credential](the-daemons-own-dispatch-credential-dispatch_token_broker.md#the-daemons-own-dispatch-credential-dispatch_token_broker)).
A claim the round passed over with no session is not named on the line of a replacement through a process, though the other ends name it (below).
The decision to replace the pod reads a claim whose machine is deciding at that read as one that has not answered, because the decision can delete the pod's disk (`masked`).
The replacement's line reads each claim with the answer it holds.

A round is over a drift that breaks the pod where its recorded reasons open on `[breaks the pod] ` (`runtime.Breaks`): the round sets that mark on the reason of each kind that breaks (`DriftReasons.String`), whatever the reason's text, and records its marked reasons first.
The daemon decides one such kind itself: a repository correction (`repository`).
A repository correction's old pod has the old repository's workspace and credentials, so it can never run the issue's next step: a role that starts there enters the directory of the new repository, which the pod does not have.
So a round opens over that kind whether or not a role waits.
A pod still before its launchers (in `workspace-init`, or before it) needs no round for a repository correction: no launcher of it has run since its init containers began, so no role's process runs in it, and the issue's next launch replaces it itself, naming nothing displaced, and the pod in its place fills the corrected repository (`relaunch`, `packages/daemon/internal/runtime/sandbox/relaunch.go`).
The two names of a configured rename are one repository there too.
A kept volume keeps the old repository's clone beside the new one, as it does after a round's replacement for a correction: the volume is kept for the work on it.
A launch into a pod that lacks the exchange identity waits for that pod's round where `dispatch_token_broker` is set and no transition file is named ([The daemon's own Dispatch credential](the-daemons-own-dispatch-credential-dispatch_token_broker.md#the-daemons-own-dispatch-credential-dispatch_token_broker)).
Any other drift of the exchange identity is one the pod's roles can keep working under: a token of another lifetime still trades, and where the identity is missing and no launch is refused, a role keeps the credential it had or carries the transition token.
The refusal and the kind read one condition (`awaitsPodRound`, `packages/daemon/internal/runtime/sandbox/relaunch.go`); the kind reads it of the live pod that the drift read holds.
A launch also waits when its issue pod uses a different session store.
A round keeps the reasons it recorded at its open: a drift that breaks the pod and comes while a round is open is no reason of that round, and counts only in a later round over the pod.

The daemon records each replacement that may take a disk before the runtime acts (`pod_replacements`): a round's replacement before its call to the runtime, so the last word under the pod's launch turn is the last decision before the suspension, a launch's replacement as the round's own, and a launch's own replacement of a live pod or of a kept volume.
Each record has an identity of its own (`operation`), never the pod's: two acts on one pod are two records, and no record is written over another.
Each record names what its act takes and the uid of its target (`takes`, `target_uid`): a round's replacement, and a launch's replacement that keeps the issue's Sandbox, take the pod, which a Suspended Sandbox shows taken; a launch that deletes the issue's Sandbox with the kept volume it owns takes the volume, which only the absence of the Sandbox of that uid shows deleted, since the delete is foreground.
A launch that deletes the issue's Sandbox and its kept volume over a live pod of that Sandbox records that it takes that pod too (`with_pod`, `WithPod`), so its record names two targets, the volume and the pod, and that one rule (`PodReplacement.Targets`) says which records each finish takes and which targets the sweep has decided.
A record is finished only once its target's end is confirmed: the launch tells the daemon what it took once the pod is gone and, for the volume, once the Sandbox is gone.
A target is taken once, so the finish deletes every record that names a target the act took (`FinishPodReplacement`, which first locks every record of the issue in one statement, oldest first, so two finishes of one issue at once take the rows in one order and neither is aborted as a deadlock).
A launch's delete over a live pod takes the records of that pod's acts, a round's act on the pod takes the launch's record of that delete, and the next delete of the same Sandbox takes both.
A round's act on the pod can take a launch's record of a delete that has not come yet, from a launch that suspended the Sandbox over the pod and stopped before its delete; the next launch's delete then has a record of its own.
A round's call (through a process or by issue) that found the pod already replaced by a launch as the round's own replacement forgets its own record, and the round ends as the launch's.
A round's call that found the pod already taken by a launch's delete of its Sandbox, whose record stands, yields to that record: the round ends, and in the same transaction the round's record goes, so one record stands for the one act.
The launch's finish takes its record once the Sandbox is gone, and where the Sandbox runs a pod on its volume again, the launch's record is forgotten, since nothing took the disk.
A record a failed call or a stopped daemon leaves is finished at the start of a later sweep (`finishReplacements`), which has the runtime read the act under the pod's launch turn, from the API server and never from a store that may be stale (`runtime.ActReader`); a turn that a launch or a replacement holds leaves the record for a later sweep.
The sweep reads the standing records newest first, but a launch's record of a delete over a live pod before every other record, whatever their ages, and finishes each target once, so the round ends once.
A launch's own finish that takes a round's record ends that round as the launch's act, as the sweep does: a round's call that ran out of time on the pod's launch turn, which the launch held, leaves its record standing, and the launch's replacement of the pod takes it, so no later walk writes on the issue that the pod went before the round was over.
Each of these ends, a yield's included, holds within one daemon run: the end is posted to the members' machines and kept in the daemon's memory, so a daemon that stops after the finish commits and before every member's machine has taken the end boots with the round restored from the claims and no record holding the issue, and its walk can end the round again as a pod that went, as after every round's own replacement.
That end reads the issue's claims as their machines hold them, never from the store, so a store that cannot read the claims leaves no such round open.
A record of a target the sweep has decided goes where the deciding finish took it, and where it is the record of a round whose record a launch's finish took, that round ends too; it stands where the deciding record stands, and it is the walk's where the walk ends the round as a launch's replacement.
Where the act was made (for the pod: its Sandbox gone, Suspended, or running another pod; for the volume: the Sandbox of that uid gone), the round ends as that replacement; where the pod still runs, or the Sandbox of that uid runs a pod on its volume again, the record is forgotten under that turn, and the round decides afresh; a Suspended Sandbox of that uid leaves a volume's record standing.

The round reads durable records: the claim columns and the unfinished `pod_replacements` row of its replacement.
The daemon resumes the round from those records after a restart.
`GET /legion/v1/state` shows a claim's open update round as `updateRound` and `updateHead` on its claim view.
The sweep keeps three records of its own in memory and none in the store, and a restart costs each of them one thing (`reconcilePodUpdates`):

- the pace of its openings (`podUpdateOpenings`): a daemon that has just booted opens its first round at its first sweep;

- the rounds it has ended whose end a member's machine has not taken yet (`podUpdateEnded`): a daemon that has just booted makes such an end once more (below);

- what the launches into an issue's pod decided of the round over it (`podUpdateLaunchReplaced`): a daemon that has just booted finishes a pod that a launch replaced as the round's own from that replacement's record in the store (above).

A round, once opened, ends by replacing its pod or because that pod is gone, and a round found open at a daemon's boot can also end with no replacement (below).
For an issue admitted under `codex_issues`, a selection conflict ([Implementer on Codex](../deployment.md#implementer-on-codex)) or storage settings that cannot reuse its volume ([A kept volume on a microVM pod](a-kept-volume-on-a-microvm-pod.md#a-kept-volume-on-a-microvm-pod)) can also end the round with no replacement.
The drift returning to nothing — an operator rolled the release back — ends no round:
the round has already told each role it asks to push its work, let its subagents and background jobs finish or stop them, push what they made and start no new work, so the pod is replaced all the same, and the round's message and its notice keep naming the reasons the round was opened for, which the round records (`roundReasons`).
A role that has answered waits for that replacement.
It comes back on the new pod in its own session, through the displaced path, with its workspace provisioned afresh from the issue's pushed branch and the task the round held back still waiting for it
— which is why it is asked to push its work, and what its subagents and background jobs made, before it answers.

A round still open at a daemon's boot, which an older daemon opened over drift that this daemon reads as drift that drains, ends with no replacement at the first sweep after the boot that reads its pod's drift, by claim or by issue, when that drift holds only kinds that drain.
Each claim the round asked gets the task the round held back, and the pod keeps working until one of its other ends.
A round still open at the boot whose claims record no pod ends the same way; a read of its pod by the issue that fails decides nothing, and the next sweep reads it again.
A reading by the issue, or by a launch, adds the repository drift the daemon decides itself, from the repository the round recorded its pod was built from at its open, as the reading by claim does.
Where nothing else that reading holds breaks and the repository the issue's record holds cannot be read, by claim, by issue or at a launch, the reading decides nothing: the issue may have left the pod's repository, a drift that breaks the pod, so the round is not ended, a launch keeps the pod, and the next sweep reads it again.
A launch into the pod of such a round before a sweep has read it reads the pod's drift itself: it keeps the pod where the drift only drains or cannot be read, so a role started before the boot's first sweep comes up in the pod it was in, and it goes on to the usual rule of a launch into a round's pod where the drift breaks.
A round whose pod has drift of a kind that breaks stays open, and ends as any round does; its recorded reasons are written again from that first reading, so the reason of each kind that breaks carries the marker below.
No reading of drift decides a round that keeps its terms at the boot (`keepsItsTermsAtBoot`), which goes on past the boot under the reasons it recorded at its open, as before the restart: a round the project's controller asked for, which no drift opened, and a round whose recorded reasons open on the marker below, which was opened over drift that breaks the pod, every round this release opens over such drift among them.

Each round the daemon opens records its reasons as one string (`update_reasons` on each claim of the round), and the reason of each kind that breaks starts with the marker `[breaks the pod] ` (`runtime.BreakingDrift`), and comes first; no reason of a kind that drains carries it.
A round opened over an image change and an account change, for example, records `[breaks the pod] account <old>, now <new>, image <old>, now <new>`, so the recorded string opens on the marker wherever one of its reasons breaks.
The marker tells a reader of the round's reasons a round over a drift that breaks the pod from one the controller asked for and from one over drift that only drains, such as a slot the pod lacks, which carry none.

A round open when the release that brought the bound is deployed starts its bound and its ask at the deploy.
That release's migration `20261113110610_drop_claim_update_answer_marks` sets the opening of every claim in a pod round to the moment of the migration, and clears the claim's ask mark (`update_tasked_at`) and its notice mark (`update_told_at`).
The earlier release wrote the ask mark when it queued its task, and this release reads it as the mark of its own Envoy message, so without the reset a tasked role would never get the message.
A round open longer than `pod_update_grace_minutes` would also be past its bound at the first sweep, which would replace the pod before any role was asked.
So each role of such a round that has not answered is asked by this release at the first sweep that finds it ready, and again at a later sweep while no ask has reached its session, and the round ends `pod_update_grace_minutes` after the deploy at the latest.
The reset keeps each answer (`update_signalled_at`), the answers that the earlier release took from the end of a turn included, and this release asks no role whose claim holds an answer (`unaskedClaims`).
The notice mark goes too, because the earlier release set it for another notice under the old clock.
If the mark stayed, it would stop the one notice of the stalled round that the daemon gives past the new bound.
The earlier release's `update:` task can still wait on the claim.
This release drops that task and never sends it, whichever round the task names (`sendPending` in `supervise/delivery.go`).
The text of that task can tell the role that the end of its turn is its answer, and this release reads no end of a turn as an answer.
So this release never sends the earlier release's task, and a role that read it before the deploy gets the Envoy ask of this release as well.
Only a `ready_for_update` call answers the round.
The migration drops two columns that every release from `legion-v19.16.0` on reads and writes, and it resets the open pod rounds of every project in the database, so deploy this release to every daemon that shares the database in the same change.

How many update rounds run at once is the project's to cap, with two optional top-level `legion.yaml` keys, each a positive integer (`beginPodUpdateSweep`, `podUpdateSweep`):
`pod_update_max_open_rounds` is how many issues may hold an open round at once, counted over the whole project at the top of every sweep, and `pod_update_rounds_per_minute` how many rounds one sweep may open, where a sweep within 50 seconds of this daemon's last opening opens none (`podUpdateOpeningGap`);
the controller's `replace_pod` is held to both limits and to that gap as a sweep's opening is (`requestPodUpdate`).
An issue holds one of those slots while a claim of it holds the round over the pod its claims record, or while its claims record two pods with a round open, which is a replacement in flight (`holdsOpenRound`).
A round over a pod the claims no longer record holds none, since that pod is gone and the same sweep ends the round, and neither does a round whose claims record no pod at all.
A round this daemon opened at an earlier sweep that no claim of the issue records yet holds a slot too, since it is an opening all the same:
the post that carries a round to a machine is asynchronous, and a machine in a relaunch can take minutes to take it (`podUpdateOpenings`).
A key the file leaves out is no limit at all, and there is no default.
Neither limit ends a round, pauses one, or holds back the message of one that is open:
the gate stands only where a new round would open.
Only an ask that reached a worker is charged against either limit, since an issue with no claim to ask opens no round and holds no slot.
An issue a limit holds back is refreshed by the stale-plugin lane as any other is ([Contract discipline](contract-discipline.md#contract-discipline)):
that lane relaunches one process at a time under a gate of its own, holds no pod round open over the issue, and has nothing to do with the slot the issue waits for.
Nothing of that pace is in the store, because neither key decides a round, so a daemon that has just booted opens its first round at its first sweep.
The sweep opens every round of its tick before it makes any pod replacement, and makes those replacements in key order after its walk over the issues (`replacePodForRound`):
a replacement waits its pod out, its call up to a sweep interval, so one made where it is decided would hold every issue behind it in the walk until it finished.
What the last sweep decided under the two limits is one line of `legion claims list` ([Contract discipline](contract-discipline.md#contract-discipline)).

A round that outlives its bound is told to the issue's architect once, as a `message-refused` notice, when the bound has passed and something still holds the round (`tellLateRound`, `tellUpdateStalled`).
The controller gets no notice of it: its only automatic notices are of an issue's creation, its close and its priority change.
What holds it is a pod replacement the cluster refuses (`ReplacePod`, or `ReplaceIssuePod` below), a role's machine that is deciding something when the replacement tries to hold its process a sweep interval or more after the bound (`holdRoundMembers`, `busyMemberReason`; at the bound itself the replacement waits one sweep for such a machine), a pod the runtime cannot read (`tellUnreadPod`), no claim recording a process in the round's pod or in any pod (`roundWithNoProcessInItsPod`, `tellPodlessRound`), or claims recording two pods at once.
A repository cache that is not ready is named when it holds back a replacement.
The notice's text names the round, the issue, the pod, what holds the round, the round's reasons, and every claim of the issue with a session that has not failed, a claim the round passed over included, with that claim's role, state and whether it answered (`noticeClaims`, `updateStalledWords`).
It ends by telling the architect that only the controller can stop or retry a role or replace the pod, and that it asks the controller with `escalate` where the round needs that.
The daemon also logs the round as `supervise: an update round is held past its bound; the issue's architect is told`.
No process in the round's pod holds a round past its bound only where the runtime cannot say which pod the issue's Sandbox holds, or where the replacement by issue below is refused or not offered.
A pod the runtime cannot read decides nothing, so the round waits for a read that succeeds.
One round is told once, however many sweeps find it open.
A round that waits for its roles before its bound is told to nobody, since the bound ends that wait by itself.
A pod that goes before its round is over, replaced where it stood for a failure of its own, has the daemon write on the issue which roles had not answered and that the work they did not push went with the disk.
Where that disk is a kept volume that is still there, the comment says that this work is still on the volume, and the issue's next pod mounts it ([A kept volume on a microVM pod](a-kept-volume-on-a-microvm-pod.md#a-kept-volume-on-a-microvm-pod)).
Where the `codex_issues` selection disagrees with the issue's admission, or a scoped volume's storage settings cannot reuse it, the comment says instead that the roles cannot restart until that is fixed, and it does not say that a next pod mounts the volume.
Where the issue's record has left the repository the round's pod was built from, that work is in the old repository's workspace, and the next pod makes a new workspace of the new repository beside it, where every role works.
The comment names both repositories and the old workspace's path.
It asks each role to read its own work there and save it to the assigned branch when safe and permitted, or on a new recovery branch with its full ref recorded on the Dispatch task.
If Legion finds a retained volume in one of the blocked cases above, the comment asks each role to do this when it can read that volume and makes no promise of another pod.
The comment tells the role to fetch its assigned branch from the old repository and its recovery ref from the repository recorded on the Dispatch task.
Where the repository moved, origin in the new pod points to the new repository.
The old repository is the one the round recorded its pod was built from, which every round records at its open whatever drift opened it, and the new one is the one the issue's record holds when the daemon writes the comment.
So the comment names the repository that a correction moved the issue to while the round ran, whether an image drift or a correction opened the round, and after a second correction it names the record's repository and not the one the round's reasons name.
A record that a second correction moved back onto the pod's repository makes the comment the one of any other round, but for its reasons, since the next pod is built from that same repository.
Three readings say the pod went:
the runtime answering that the pod the claims record is not there; the claims recording another pod in its place; and, while no claim of the issue records a pod at all, the runtime answering that the issue's Sandbox holds another pod or none.
Whichever of them a sweep reaches first ends the round, and every sweep asks it before the round waits on a turn, because each such wait is a wait on the pod.
The claims recording another pod end the round whatever the drift of the pod in its place: a replacement that a role waits for gets a round of its own at a later sweep, as an opening under the limits above.
The end goes to the members of that round alone, so a claim already in a round over the pod in its place stays in it (`endPodUpdates`).
The sweep decides a round's end once (dispatch://INFRA-4109 R6).
The end is posted to each member's machine, and a machine in a relaunch takes it only once the relaunch is done, so that member's claim still records the round until then.
The sweep keeps the round it ended (`podUpdateEnded`), and while a claim still records that round, the sweep reads the claim as the end leaves it: it decides, logs, posts and writes on the issue nothing of that round again, and the round holds no slot under the limits above (`reconcileIssuePodUpdate`, `beginPodUpdateSweep`).
So a round whose pod took unpushed work writes its comment on the issue once (`tellPodWent`).
A restart forgets that record and every post not yet taken, so the next boot makes the end once more for each claim the store still holds in the round (dispatch://INFRA-3276 R5).
The first sweep that decides a stale round on a claim that `fresh_session` started again in a new session ends that round too, whatever session the claim runs.
The comment is decided from the round's own record and from where each member's work may be (below), and not from where any claim's process is now (`endRoundOverAGonePod`):
the round records, on each of its members, the round that member left and whether it had answered when it left, and only the round's end clears either.
So a worker relaunched into the pod that replaced this one is still a member of the round, with the part the dead pod left it; a role first started in that new pod is no member and is named nothing; and an earlier sweep's end landing on some claims before others takes those claims out of the round rather than into the comment.
What the pod took with it is the members who neither answered nor left having answered and whose work may be on that pod's disk (below), so a round every member had answered lost nothing and nothing is written on the issue at all.
That is a different question from whom a replacement waits for before the round's bound, which is every claim the round asks that has not answered (`waitingClaims`), beside each turn that runs and each claim whose report holds the round (above): a claim the round has not asked yet still holds the pod, and is asked at a later sweep, once its agent is ready.
While no claim of the issue records a pod at all — every role's session ended, or the one live role relaunching — no locator is evidence either way, so the daemon asks the runtime which pod the issue's Sandbox holds now (`IssuePod`, `podlessRound`):
another pod than the round's own, or none, ends the round as a gone pod's round ends, the round's own pod is a pod with no role process in it (below), and a runtime that cannot say leaves the round waiting for a claim to record a pod again;
and where the claims record the round's pod but no live claim records a process in it, the daemon asks the runtime about that pod (`roundWithNoProcessInItsPod`): a pod that is gone ends the round, and a pod that is there is a pod with no role process in it.

**Every end of a round names a role that had not answered only where that role's unpushed work may be on the round's pod's disk** (`roundRolePresent`).
That holds at the sweep's replacement, at a replacement by issue or at a launch, and where the pod went.
The work may be there in two cases.
First, each claim's machine keeps, in the daemon's memory, the pods in which an agent of the claim registered a session (`supervise.Claim.RegisteredPods`): each registration adds the pod of the process that registered, and nothing takes a pod out.
So a role that registered in the round's pod and lost its session since, as a launch that forgets the role's lost session does, is named, with no session or with a new one.
A role that failed before the round opened records no round, since a failed claim ignores the round's post, so no end names it as a member that lost work; the sweep's replacement, through a process in the pod or through a claim whose launch waits on it, names a failed claim with a session that the round did not wait for on its line (`notWaitedFor`); and a role that fails after it recorded the round stays a member.
The sweep's replacement through a process in the pod or through a claim whose launch waits on it names fewer: its line names a role the round passed over only where that role has a session (`notWaitedFor`).
A role with no session and no pod in its set never ran an agent anywhere, as one that the runtime refused for the pod with no session, so no end names it.
Second, after a daemon restart a claim's machine reads no pod of that set from the store.
Where the stored claim shows a session it held, now or abandoned (`supervise.Claim.Abandoned`), the set is unknown, and every end names that role where it had not answered, as an earlier release named every member that had not answered, with a session or with none and wherever its launch waits (`supervise.bootRegisteredPods`).
A stored claim whose registered agent runs in a pod always shows the session that agent registered, so its set is unknown, and the pod that agent runs in would decide nothing.
So after a restart the daemon errs towards naming a role, never towards hiding a loss.
Where the stored claim shows no session, the set is known and empty.

At each role start on a kept volume, the store records the pod and its volume in `issue_pod_disks` (`store.StartKeptPod`).
The record also marks a pod whose volume an earlier pod of the issue mounted, and the daemon decides nothing by that mark.
No role starts in a pod of a kept volume while the store cannot write that pod's record: the runtime refuses the start before it sends it, with a sentence that names the pod and its volume's creation (`runtime.KeptPodUnrecorded`), and the supervisor charges it as a launch failure, so a claim whose launches run out on it fails with that sentence as its start failure, which the worker-died notice of that failure carries.
The issue's close and its tree's close delete the issue's rows (`forgetIssuePods`); a linger and a park keep them, since the issue comes back.

A pod with no role process in it has no process to replace it through, and a role launched into it would have its first turn ended by the round's replacement and be launched a second time, as INFRA-4455's tester was on 2026-11-19 (dispatch://INFRA-4109 R7).
So the daemon replaces such a pod before any launch goes into it, wherever nothing holds the pod (`roundPodEnds`).
Two things hold it:

- the project's pause, at any time ([Pausing a project](pausing-a-project.md#pausing-a-project));

- before the round's bound, a claim the round waits for that holds an ask of the round that reached its session and that it has not answered: its process went while it held the ask, so its unpushed work may be on the disk.

Any other claim that the ask never reached holds nothing, and neither does a claim the round passes over, even one whose session the daemon ended after its ask reached it.
The sweep makes that replacement after its walk, through the runtime's `ReplaceIssuePod` (`replaceIssuePodForRound`), which ends the round's own pod of the issue's Sandbox as `ReplacePod` ends a pod, and replaces nothing where the issue has no Sandbox, where the Sandbox is suspended, or where it holds another pod.
It reads the claims again before the pod's launch turn and under it, and gives the replacement up for that sweep while a claim's machine is in a decision, which can be a launch into the pod that has not recorded its process yet, while a claim records a process in the pod, or while something above holds the pod.
The replacement's line names each member of the round that had not answered and whose work may be on the pod's disk (above), with a session now or with none (`unansweredMembers`).
A member with no session now is named where an agent of it registered in the pod and it forgot that session since, as a launch that forgets the role's lost session does: that worker's unpushed work was on the disk.
A member whose work cannot be on the pod's disk is left out, whatever it records by then, as a role that never ran an agent and is refused for the pod with no session is ([The daemon's own Dispatch credential](the-daemons-own-dispatch-credential-dispatch_token_broker.md#the-daemons-own-dispatch-credential-dispatch_token_broker)).
A replacement by issue that the cluster refuses is retried at the next sweep, and past the bound it is told as a refused `ReplacePod` is.

A launch reads the same rule when it runs (`roundPodEndsAtLaunch`, the Sandbox runtime's `RoundPodEnds`, `relaunch.go`).
Under the pod's launch turn, a launch that would keep the live pod of its issue asks the daemon whether the round over that pod ends by this rule, so the round's bound is read when the launch runs and not when its claim was resumed.
Where no role process runs in the pod and nothing holds it, the launch replaces the pod as the round's own replacement and starts its role in a new pod, so the role is launched once.
Before the bound, the launch also keeps the pod where the launching claim itself holds the round's ask and has not answered it.
The next sweep reads the replaced pod gone, or another pod in its place, and ends the round with the line of a replacement by issue (`endRoundALaunchReplaced`).
In every other case the launch goes into the kept pod: a launching claim that holds the ask is not asked again, any other launching claim is asked once its agent is ready, and before its bound the round waits for their answers and their turns, as for any claim.
Once the round replaces that pod, each role launched into it is launched a second time, through the wake pacing: that is what keeping the pod for an unanswered ask or a pause costs.
A member that got a fresh session never saw its ask and does not answer it, so the round then keeps the pod until its bound.

What a pod's disk carries is therefore the issue's work in progress and nothing more:
the clone and the jj workspace, the issue's scratch and caches, uv's Pythons and packages, the workspace's CodeGraph index and each agent's state home with Oh My Pi's logs under it.
The issue's scratch directory, role logs, and work stored only in the pod's workspace go with the disk.
A kept volume carries all of it to the issue's next pod ([A kept volume on a microVM pod](a-kept-volume-on-a-microvm-pod.md#a-kept-volume-on-a-microvm-pod)), and the round's message still tells each role to push, because a reset or a suspension of the issue deletes that volume.
What does reach it is what lives elsewhere
— each role's session, a row in the session database ([Selecting the store](selecting-the-store.md#selecting-the-store));
the issue's branch on GitHub, `legion/<KEY>`, and each task's assigned branch, which the role opens with the command in its brief;
any recovery branch, which the role fetches separately by its recorded ref from the original repository;
the issue's record in the daemon's own Postgres; and the repository's cache, which helps fill the
next pod's clone.

A pod's lifetime is not a role's, and this paragraph is the one place that says how they differ.
A pod is created by a launch — the issue's first, one that finds no live pod (after a suspension, say, or after an update round ended the pod), or one that must replace the pod (the first end above)
— and provisions its workspace from the issue's branch on origin (`legion/<KEY>`, or the repository's default branch when origin lacks it) with the same init container every new pod runs ([Anatomy of a Sandbox pod](anatomy-of-a-sandbox-pod.md#anatomy-of-a-sandbox-pod));
it then lives until one of the ends above, and its disk dies with it.
A role launched while that pod is live, built with that role, and nothing above replaces it starts in that pod and provisions nothing:
no init container runs, the daemon mints no provisioning token, and the role finds the workspace as the roles before it left it, unpushed work included (`relaunch`, `internal/runtime/sandbox/relaunch.go`, which provisions only inside the branch that replaces the pod;
`TestRoleStartsShareOneIssuePodAndDoNotReinitializeIt`).
An agent the issue's plan names whose slot the live pod was built without starts in no pod: its start waits on its row (its last error begins `the start waits for its issue's pod: `, and the row's `awaits_pod_since` records the wait) until the pod's update round or its release replaces the pod, and a launch the supervisor makes itself (a retry or a delivery) is refused `the issue's pod was built without a slot or role this launch needs, or before it could run this task's branch, and only its update round or its release replaces it`, naming the pod and what it was built without (the slot of the claim's agent, the role of its step, or both), as a wait for the pod's round that is charged nothing and tried again every minute.
In an issue's ordinary run that is every role but the first: the first launch creates the pod and the others start into it.
So only a new or replacement pod provisions afresh, and an agent resumed into a pod created after the one it last worked in finds a workspace newer than its session's last write;
it is told so before its next turn, by `LEGION_WORKSPACE_RECREATED` and the message its plugin saves from it ([Selecting the store](selecting-the-store.md#selecting-the-store)).
On a kept volume, a new pod finds the workspace as the last pod left it, unpushed work included, and its agents are told `LEGION_WORKSPACE_RECREATED=false` ([A kept volume on a microVM pod](a-kept-volume-on-a-microvm-pod.md#a-kept-volume-on-a-microvm-pod)).

A near-full disk slows jj's working-copy snapshot before a push, which is why `legion push`'s grant lives `credential.pushTTL` (5 minutes) in place of the usual 60 seconds (`internal/credential/grants.go`;
`docs/solutions/legion/worker-pane-shell-gotchas.md` has the mechanics).
