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

Every end of an issue pod is therefore the end of that pod's disk, and the ends are these:

- **a launch replaces the pod**, because it cannot run the launching role as a pod created now would and no worker in it can be asked to push first:
  it runs the layout before one container, or its launchers dial a worker stream a pod created now is not handed and never redial it.
  A pod the launch finds suspended, ended or with a failed init container is replaced too ([Pinning a release that drops what a running pod still uses](pinning-a-release-that-drops-what-a-running-pod-still-uses.md#pinning-a-release-that-drops-what-a-running-pod-still-uses)).
  A live pod with a role's launcher Secret that no longer binds it is not: the launch writes nothing to it, starts no role in it and answers a wait that names the pod (`runtime.AwaitingPodRound`), and the pod's drift reads the unbound launchers as a reason that breaks, so its update round decides it (`launcherBinding`, `internal/runtime/sandbox/launcher.go`); a pod that stands in place of one the daemon ended is judged by its own drift instead (`adoptSuccessor`, below).
  A live pod built without the launching claim's slot, such as the slot of an agent the issue's plan named since, is another exception: the launch writes nothing and replaces nothing, and only the pod's update round replaces that pod; the launch answers a wait that names the pod (`runtime.AwaitsPodUpdate`), which the supervisor charges nothing for and tries again every minute.
  A Sandbox of another disk shape than the one the launch renders replaces a working pod only at the cutover from the release before the pod-owned disk, where the pod's shape record does not drift ([Cutting over to the pod-owned disk](cutting-over-to-the-pod-owned-disk.md#cutting-over-to-the-pod-owned-disk)).
  Every other disk-shape difference is drift that drains: a launch into the working pod keeps that pod and its volume until the pod ends, and only the launch that starts the issue's next pod replaces the Sandbox, whose new pod takes the configured shape (the disk-shape end below).
  An issue admitted under `codex_issues` is the exception: its launches refuse a changed storage class or size and replace nothing ([A kept volume on a microVM pod](a-kept-volume-on-a-microvm-pod.md#a-kept-volume-on-a-microvm-pod)).
  The account the pod runs as is not one of those, though it is fixed for the pod's life: a change of `runtime.kubernetes.pod.service_account` reaches an issue at its next pod.
  Until then a pod's agents hold the identity the old account grants, so an old account is deleted only once no live pod of it is left.
  Under the secrets broker, `BROKER_SESSION_ACCOUNT_PAIRS` has to be live on the broker before the change, pairing the old account with the new, or the broker refuses each live role's session name to its pod on the new account (`403 SESSION_HELD`) and the role's grants, pending requests and withheld secrets stay behind (the item on moving the daemon's pods in [Operator configuration](operator-configuration.md#operator-configuration));

- **an update round replaces the pod**, for a role that waits for a new pod, after a correction of the issue's repository, or at the controller's `replace_pod` (`requestPodUpdate`).
  Before the round's bound, replacement waits for the roles' answers, turns and background work.
  At the bound, those waits end.
  The daemon still checks the target pod and the operation's authorization.
  Replacement also waits for the repository cache the new pod needs to be ready.
  No other difference alone opens a round.
  Roles keep working until the pod is next made from the current configuration: after a move to `backlog` and a `todo`, after a launch finds the pod gone or ended, or after an authorized update round;

- **the issue is stopped**: its close as `done`, or a move to `backlog`, `icebox` or `triage`, runs the durable suspend effect, which sets the Sandbox `Suspended`, waits its pod out and deletes the Sandbox with the role Secrets it owns, one for each role its pod was built with (`SuspendIssue`, `internal/runtime/sandbox/issue_suspend.go`), logging `sandbox runtime: deleted the closed
  issue's Sandbox and the role Secrets it owned`.
  The pod's disk went with the pod before the Sandbox did;

- **the pod is closed**: the pod built again for a child that left the workflow while its tree runs on goes at that child's next close fact, which queues the stops of its roles and the issue's suspension together ([Releasing a pod nothing uses](releasing-a-pod-nothing-uses.md#releasing-a-pod-nothing-uses)).
  Idle time alone releases no pod, and no pass of the daemon reads how quiet one is.

- **the tree's root leaves the workflow**: the tree lingers, and every issue of it gets the same durable suspend effect, a child still in progress included (`beginLinger`, `internal/workflow/linger.go`).
  An issue whose retro or open production check keeps an agent is the exception, and its pod stays for that agent.
  Where the operator runs a tree under the root's key, the root leaves that tree alone and no pod goes (`leaveUnderOperator`);

- **the project is released**: the release waits until no role of each issue pod is in a turn or runs a subagent or background job, or until its bound, then stops the pod's claims and deletes its Sandbox by the same suspension (`stopAndDelete`, `internal/daemon/projectrelease_pod.go`; [Releasing a project's pods](releasing-a-projects-pods.md)).
  It leaves a pod standing, and says why, where it could not record the stop of a claim, settle a replacement of the pod or delete the Sandbox, and where the release finished or the daemon stopped as the delete began;

- **the tree closes**: at the linger's expiry its cleanup foreground-deletes every issue Sandbox of the tree, in any order (`CleanupTree`, `internal/runtime/sandbox/cleanup.go`), and hands none over
  — a child carried into a tree of its own gets a Sandbox of its own at its next launch, since there is no disk left to hand it;

- **the orphan sweep** deletes a Sandbox of a tree whose cleanup confirmed or that has no lifecycle (`ReconcileOrphans`, `internal/runtime/sandbox/sandbox.go`), taking its pod, and the pod its disk;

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
  The daemon ends a pod itself only with the `policy/v1` eviction of the one pod a decision names, by its uid (`evictPod`); for every other end it writes the pod's Sandbox, and the Agent Sandbox controller deletes the pod.
  Before each such act of its own it records the pod the act ends, so an end no record of its own answers for was made by something else, but for the three ends of its own below that no record answers for.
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
Disk use in the pod's `emptyDir` volumes on the node's disk — each role's home, `/tmp` and `/var/tmp`, all on the role homes volume, and the test database in its `emptyDir`, where `runtime.kubernetes.test_postgres_disk` is not set — names no container in that message.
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

The update round is how a role that a running issue pod cannot run gets a new pod.
It gives the pod's running roles a chance to push before the daemon replaces the pod.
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
A kind breaks where a role can lose a credential or a store it writes, or cannot work at all: the ServiceAccount, the secrets broker's enrollment, the exchange identity where a launch into the pod is refused until its round replaces it (`exchange_identity`), the session store, the two gh layouts from before contract 152 (a repository directory in the gh volume, and a Secret projection with no pairs file), the repository the pod was built from where the issue's record has moved to another (`repository`, which the daemon decides itself), and a pod whose role launcher Secrets are missing, are owned by another Sandbox or name another pod (`launcher_binding`): no launch may start a role in such a pod or stop one, so a covered launch into it writes nothing and waits for its round (`ErrAwaitingPodRound`), and the round, which holds every member and stops every role, is what replaces it.
A recorded shape that cannot be read breaks, and so does a pod below the floor ([Contract discipline](contract-discipline.md#contract-discipline)); a kind no declaration names breaks too.
One kind that drains is also declared as one a start waits on (`StartWaits`): `roles`, since a role the pod was built without cannot start in it, and its start waits on its row (`roleWaitsForItsPod`) and a launch of it with no row writes nothing and waits, charged nothing, with the pod named on its claim (`runtime.AwaitsPodUpdate`).
The daemon adds a reason of that kind for each such start itself, where the runtime still says the issue's pod lacks the role or, for a review role, its recorded review commits (`waitingStartDrift`, `waitReasons`), and for each claim of a review role whose pod lacks its recorded review commits (`reviewCommitsDrift`), as it adds `repository`.
A round opens over drift of a kind that breaks or that a start waits on, and only while a role waits for the pod or where the drift is the repository (`reconcileIssuePodUpdate`).
A role waits where its start's row or its claim waits on a slot or a role the pod lacks or on review commits the pod cannot prepare, where a delivery to a running review role is held for those commits (`waitBegan`), or where a launch of a claim with no process was refused for this pod for any reason, such as another session store, a missing exchange identity or a Codex role's ServiceAccount (`AwaitsPod`).
An agent that the issue's plan only names does not wait yet.
Any other drifted pod opens no round, whatever the kind, the pod's age and the number of daemon restarts, and no key bounds that age:
it keeps working on its old image and settings until one of the other ends above, and the issue's next pod is built from the configuration then.
The two limits below hold back an opening.
The round's reasons, and the log line that opens it, name every kind the pod has drifted on, the kinds that drain among them.
If the replacement uses a [repository cache](the-repository-cache.md#the-repository-cache) to provision its checkout, the daemon waits for that cache to be ready before opening the round.
If the new pod can reuse a complete checkout for the same repository on its kept volume, it does not wait for the cache pod to become ready.
The daemon still checks the cache resources that provisioning needs.
A repository correction needs a new checkout and can still wait for the cache pod.
A cache pod that needs to restart does not count as ready for the replacement, even if it can still serve requests.
If an unready cache or an unreadable replacement repository keeps a round over breaking drift from opening for `pod_update_grace_minutes`, the daemon sends a `pod-wait-held` notice to the controller.
The notice names the pod, the drift kinds, and what held the opening.
It is sent once for each distinct failure while the hold lasts.
A sweep that skips the check because of a project limit does not restart the wait.
No round is open yet.
A round requested by the controller or opened for a waiting start can replace a pod even without a breaking reason.
A round found open at a boot whose first reading holds a kind that breaks, or that a start waits on, goes on, its reasons written again.
A round that only a claim's wait opened can end at that first reading as one over drift that drains: the claim keeps the pod it waits on in memory only, so the restarted daemon reads no wait until the claim's next try is refused; the sweep after that try opens the round again.

What the sweep then opens is one round per issue, since every role of an issue shares its one pod (`reconcilePodUpdates`, `packages/daemon/internal/daemon/podupdate.go`).
The round is recorded on every claim of the issue that has a session and is not over (queued with its issue out of the workflow for good), since its agent has run and may hold unpushed work, and on a claim whose launch waits on the round's pod, with a session or with none (`postedClaims`).
One rule says which of those claims the round asks and which it waits for (`roundAsks`), so the round waits for each claim it asks and for no other (dispatch://INFRA-4109 R2).
It asks each of them but a `failed` claim, a claim that left the round's pod, a claim the round passes over, and a claim whose launch waits on the round's pod (below).
The daemon publishes one message to each role the round asks, on the role's own Envoy topic, the architect's included (`askRound`, `record.UpdateAsk`):
it names the drift, the round's own id and the moment the round ends, it says that only the role's own push keeps its work, and it gives the role five steps in this order: push its work to the issue branch; let each subagent and background job it started finish, or stop one that cannot finish before the round ends, and push what it made; put code and scripts on the issue branch and every other file it wants to keep on the issue in Dispatch, text to be found by search as a Markdown document, with a file larger than 25 MiB, the most Dispatch takes for any file, in the deployment's storage, linked from Dispatch; answer `ready_for_update` with that id; end its turn.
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
An answer only brings that moment forward: once every claim the round asks has answered and no claim that a project's pause still keeps is left unanswered (`unansweredClaims`), no claim of the issue is in a turn and no claim holds the round by its activity report, the next sweep can end the round before its bound (`roundEnd.holding` in `packages/daemon/internal/daemon/podupdate.go`).
A claim that records a process in the round's pod holds the round if it is not `failed`, `retired` or `suspended` and its current activity report names running background work.
This applies even to claims the round has not asked, such as a role launched after the round opened.
That report is the one the close of a left pod reads ([Releasing a pod nothing uses](releasing-a-pod-nothing-uses.md#releasing-a-pod-nothing-uses)): what the role's plugin last sent to `POST /legion/v1/claims/activity` about its session's own subagents and background jobs.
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
When the round ends, the daemon records its decision on the pod and stops each role in it (`ReplacePod`, below); each role is reported displaced and resumed uncharged on its own session, and the first of those resumes evicts the decided pod and provisions a fresh pod from the current configuration.
A replacement the bound made, with a claim unanswered, a turn running or a claim's report holding the round, is logged on a line of its own, `supervise pod update replaced at the bound`, which names the claims that answered and those that did not, and apart from them the claims whose reports held the round (`background`, `unreported`).
The replacement asks once more, under the pod's own lock and immediately before it records anything, whether it is still due:
the daemon reads the issue's claims from the store again — which is how a claim created since the sweep read its list, such as the next phase's role launched into the kept pod, is counted — and it takes the same readings, the project's pause among them, at the clock as it stands then.
Before the bound, a claim that has not answered, a turn that started, or a claim whose report holds the round aborts it, as the store reads them after the replacement waited for the pod's launch turn:
nothing is recorded, the round stays open, and the next sweep decides again.
Once due, the replacement records its decision on the Sandbox, with the uid of the pod it read, in the `legion.dev/round-displaced-pod` and `legion.dev/displaced-pod` annotations of a merge patch fenced on the Sandbox's uid that changes nothing else, and then stops every role of that pod: each role the pod runs is stopped through its launcher, and a role the pod's role Secret binds whose launcher is not connected fails the replacement, since no stop reaches it (`stopPodRoles`).
A replacement whose stop does not land answers that its mark landed, with that error, and the round stays open; the launch that such a mark would authorise stops the roles itself and writes nothing where a bound role still has no launcher, so no mark alone evicts a pod in which a role may run on.
The replacement reads the Sandbox's marks from the API server under the pod's lock, not from the daemon's store, so a mark the store has not shown yet still stands for the next replacement: a caller with another operation is refused, and one with the same operation replays.
Where that read fails, it writes nothing: a failure the next try would meet again is answered as that error, for the caller to see — a refusal the launch's own read classifies as permanent (Forbidden, Invalid), an Unauthorized answer, and a Sandbox that does not decode; any other failure, such as a timeout, a conflict or a server error, answers the wait for its pod's round (`ErrAwaitingPodRound`), and the next try reads again.
A Sandbox under the replacement's name that carries another project's label is refused, as the launch refuses it.
After it marks, it keeps the pod's lock until the daemon's store holds the mark (`awaitMarkStored`), because the sweep reads that store and would otherwise open a second round over a pod already decided; a store that does not show the mark within the worker boot timeout or the caller's deadline makes the replacement answer that its mark landed with that wait, so the round stays open.
A mark whose write answers an error is read back from the API server; where it landed all the same, as when only the answer was lost, the mark stands and the replacement answers that it landed, with that error (`markLanded`), so a retry finds it and writes it no second time.
A launch that carries out the round keeps the round's operation (`legion.dev/round-operation`) beside the mark until another pod stands, so a caller whose launch failed before the replacement landed still finds its own round, under its fence and on its checked retry.
It suspends nothing and evicts nothing: the next launch into the Sandbox writes the template and then sends a `policy/v1` eviction of that recorded uid (`evictWithin`, `evictPod`), whose uid precondition the API server refuses for any other pod, so a pod that took the recorded one's place is never stopped by the round.
`EvictIssuePod` is the same eviction by issue, for a caller that holds the identity itself.
The old pod therefore ends at that next launch, not at the round, and after a round over a pod with no process in it the idle pod keeps its node until then.
A disruption budget that refuses the eviction holds the pod; the launch asks again within its bound and then fails, and nothing falls back to a suspension.
A pod that the cluster puts in the recorded one's place, as a node drain does, is judged at the launch by the drift the sweep reads over it (`adoptSuccessor`), against the template the Sandbox records, which is the one it was built from: where no reason of a kind that breaks stands, the launch adopts it, binds its launchers to it, writes no template and asks no eviction, exactly as a pod the daemon never ended is kept under compatible drift; where a reason breaks, the launch is refused with a wait that names it (`ErrAwaitingPodRound`), writes nothing, and the sweep's own round over that pod records its uid for the launch after it.
The launch reads the recorded pod once more immediately before it writes its template, and writes nothing where that pod is gone, another pod, or began to end after the launch read it (`recordedPodStands`), so the record a pod in its place is judged against stays the template it was built from.
A pod already ending at the launch's read is the one it replaces, and that read does not fail on it: the controller names the pod after its Sandbox, so it builds no successor while the recorded pod's object exists, and failing closed would stall a pod stuck Terminating.
Where the recorded pod goes between that read and the eviction, and in the launch that finds a Running Sandbox whose store holds no pod of its own, the launch reads which template built the pod that stands, comparing the template's own values and the metadata it sets, its labels and annotations, with the pod's: where the pod was built from the template the launch wrote, that template stays the Sandbox's record of it and the rules above judge it; where it was not, the launch puts back the template it read (`restoreTemplate`), in a patch fenced on the Sandbox's uid and its gateway-class mark that names no pod, and fails closed.
That reading of which template built a pod never replaces a pod and never opens a round: it decides only which template stays the record.
A pod no update round covers, the controller's, is replaced by a suspension of its Sandbox, because the project's grant to evict covers its workers alone.
A claim that has not answered is a claim the round asks that has not answered it (`waitingClaims`).

Push the commits you need before the pod goes.
Unpushed work on an ephemeral disk goes with the pod.
For a manual copy, see [Carrying unpushed work out of an issue's pod](carrying-unpushed-work-out-of-an-issues-pod.md#carrying-unpushed-work-out-of-an-issues-pod).
A kept volume can carry files to the next pod ([A kept volume on a microVM pod](a-kept-volume-on-a-microvm-pod.md#a-kept-volume-on-a-microvm-pod)).

A round records a breaking change with the prefix `[breaks the pod] ` (`runtime.Breaks`).
A repository correction (`repository`) is breaking because the old pod has the old repository's workspace and credentials, so it can never run the issue's next step: a role that starts there enters the directory of the new repository, which the pod does not have.
So a round opens over that kind whether or not a role waits.
A pod still before its launchers (in `workspace-init`, or before it) needs no round for a repository correction: no launcher of it has run since its init containers began, so no role's process runs in it, and the issue's next launch replaces it itself, naming nothing displaced, and the pod in its place fills the corrected repository (`relaunch`, `packages/daemon/internal/runtime/sandbox/relaunch.go`).
The two names of a configured rename are one repository there too.
On a kept volume, the new clone is provisioned beside the clone of the old repository.
A launch waits for the pod's round if `dispatch_token_broker` is set, the pod lacks the exchange identity and no transition file is configured ([The daemon's own Dispatch credential](the-daemons-own-dispatch-credential-dispatch_token_broker.md#the-daemons-own-dispatch-credential-dispatch_token_broker)).
Any other drift of the exchange identity is one the pod's roles can keep working under: a token of another lifetime still trades, and where the identity is missing and no launch is refused, a role keeps the credential it had or carries the transition token.
The refusal and the kind read one condition (`awaitsPodRound`, `packages/daemon/internal/runtime/sandbox/relaunch.go`); the kind reads it of the live pod that the drift read holds.
A launch also waits when its issue pod uses a different session store.
A round keeps the reasons it recorded at its open: a drift that breaks the pod and comes while a round is open is no reason of that round, and counts only in a later round over the pod.

The daemon records the replacement's intent and target before the runtime acts (`pod_replacements`).
Each operation has its own identity, separate from the target's UID.
A replacement that keeps the Sandbox targets the pod.
A launch that deletes a Sandbox-owned volume targets the Sandbox UID and also records a live pod it will take.
If a launch replaces the same pod first, the round can finish as that launch's act.
A later finish settles overlapping records for the same target so the round does not start another replacement for it.
The finish keeps a record that names a round, marked finished (a `finished` key in its `record`), and deletes every other.
A finished record no longer stands: no finish takes it, no sweep waits on it, and no standing read returns it.
It stays until no stored claim holds its round, and the first sweep after that forgets it (`settleFinishedRounds`, at the start of every sweep).

After a failed call or daemon restart, the daemon settles standing records from Kubernetes.
It reads the target under the pod's launch turn and uses the API server rather than a potentially stale informer cache.
A pod target is taken when its Sandbox is gone, suspended, holds another pod, or records a decision over that pod (`decidedPod`).
A volume target is gone when Kubernetes no longer holds the Sandbox with that UID.
A suspended Sandbox can still hold its volume.
If the target still runs with no decision recorded over it, the daemon can retire the old attempt and decide again.
Nothing reads the working copy to decide the result.

The daemon restores rounds from durable claim and replacement records.
`GET /legion/v1/state` shows them as `updateRound` where the caller's contract supports that field.
The walk keeps three records of its own in memory and none in the store, and a restart costs each of them one thing (`walkPodUpdates`):

- the pace of its openings (`podUpdateOpenings`): a daemon that has just booted opens its first round at its first sweep;

- the rounds it has ended whose end a member's machine has not taken yet (`podUpdateEnded`): a daemon that has just booted makes such an end once more (below);

- what the launches into an issue's pod decided of the round over it (`podUpdateLaunchReplaced`): a daemon that has just booted finishes a pod that a launch replaced as the round's own from that replacement's record in the store (above).

A round ends when it replaces its pod or finds the target gone.
A round found open at boot can also end without replacement as described below.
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
If the mark stayed, it would stop the one `update-stalled` notice that this release gives past the new bound.
The earlier release's `update:` task can still wait on the claim.
This release drops that task and never sends it, whichever round the task names (`sendPending` in `supervise/delivery.go`).
The text of that task can tell the role that the end of its turn is its answer, and this release reads no end of a turn as an answer.
So this release never sends the earlier release's task, and a role that read it before the deploy gets the Envoy ask of this release as well.
Only a `ready_for_update` call answers the round.
The migration drops two columns that every release from `legion-v19.16.0` on reads and writes, and it resets the open pod rounds of every project in the database, so deploy this release to every daemon that shares the database in the same change ([Rolling back the release whose update round ends at its bound](../rollbacks/20261113082214_outbox_kinds_with_the_update_ask.md#rolling-back-the-release-whose-update-round-ends-at-its-bound)).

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
The sweep decides which rounds can replace a pod before it runs those replacements (`walkPodUpdates`, `reconcilePodUpdates`).
The replacement checks the claims and the project pause again under the pod's launch turn before it records its decision on the pod and stops the pod's roles.
What the last sweep decided under the two limits is one line of `legion claims list` ([Contract discipline](contract-discipline.md#contract-discipline)).

A round that outlives its bound is told to the project's controller once, as an `update-stalled` notice, when the bound has passed and something still holds the round (`tellLateRound`, `tellUpdateStalled`).
The round can wait for Kubernetes to accept the replacement or return the target pod's metadata.
It can also wait for a role's state machine to finish a decision, for claims in two pods to settle, or for the runtime to identify a target when no role process runs.
A repository cache that is not ready is named when it holds back a replacement.
Its `reason` names that hold, and the notice names the issue, the round, the pod, the drift and every claim of the issue with a session that has not failed, a claim the round passed over included, with that claim's state and whether it answered (`noticeClaims`).
No process in the round's pod holds a round past its bound only where the runtime cannot say which pod the issue's Sandbox holds, or where the replacement by issue below is refused or not offered.
If the runtime cannot read the target's Kubernetes metadata, the daemon retries that read before replacing anything.
One round is told once, however many sweeps find it open.
A round that waits for its roles before its bound is told to nobody, since the bound ends that wait by itself.
If its target pod disappears before the replacement, the daemon ends the round.
The roles resume through the ordinary recovery path.
Three readings say the pod went:
the runtime answering that the pod the claims record is not there; the claims recording another pod in its place; and, while no claim of the issue records a pod at all, the runtime answering that the issue's Sandbox holds another pod or none.
Whichever of them a sweep reaches first ends the round, and every sweep asks it before the round waits on a turn, because each such wait is a wait on the pod.
The claims recording another pod end the round whatever the drift of the pod in its place: a replacement that a role waits for gets a round of its own at a later sweep, as an opening under the limits above.
The end goes to the members of that round alone, so a claim already in a round over the pod in its place stays in it (`endPodUpdates`).
The sweep decides a round's end once (dispatch://INFRA-4109 R6).
The end is posted to each member's machine, and a machine in a relaunch takes it only once the relaunch is done, so that member's claim still records the round until then.
The sweep keeps the round it ended (`podUpdateEnded`), and while a claim still records that round, the sweep reads the claim as the end leaves it: it decides, logs, posts and writes on the issue nothing of that round again, and the round holds no slot under the limits above (`reconcileIssuePodUpdate`, `beginPodUpdateSweep`).
The one end it posts later is a replacement's: while the round's finished record stands, a sweep sends the end once to a claim that records the round and was never sent it, a member whose machine saved the round only after the replacement read the issue's claims (`settleFinishedRounds`, from the claims each end was posted to, which the daemon keeps in memory with the round it ended).
A restart forgets that record and every post not yet taken, so the next boot makes the end once more for each claim the store still holds in the round (dispatch://INFRA-3276 R5).
Where a replacement ended the round, the boot makes that end from the round's finished record, with the reasons the record holds, and tells nobody (`settleFinishedRounds`).
A member whose open of the round is saved only after the sweep that forgot that record holds a round no record names, and the walk ends that round later as a gone pod's round ends, which writes nothing on the issue.
The first sweep that decides a stale round on a claim that `fresh_session` started again in a new session ends that round too, whatever session the claim runs.
Round membership records whether a claim answered before leaving.
A role that first starts in the next pod is not a member of the old round.
Before the bound, the round waits for the answers it owes, running turns and relevant background activity, subject to the project pause.
While no claim of the issue records a pod at all — every role's session ended, or the one live role relaunching — no locator is evidence either way, so the daemon asks the runtime which pod the issue's Sandbox holds now (`IssuePod`, `podlessRound`):
another pod than the round's own, or none, ends the round as a gone pod's round ends, the round's own pod is a pod with no role process in it (below), and a runtime that cannot say leaves the round waiting for a claim to record a pod again;
and where the claims record the round's pod but no live claim records a process in it, the daemon asks the runtime about that pod (`roundWithNoProcessInItsPod`): a pod that is gone ends the round, and a pod that is there is a pod with no role process in it.

A pod with no role process has no process to replace it through.
Launching into it before a due replacement could start the same role twice.
So the daemon replaces such a pod before any launch goes into it, wherever nothing holds the pod (`roundPodEnds`).
Two things hold it:

- the project's pause, at any time ([Pausing a project](pausing-a-project.md#pausing-a-project));

- before the round's bound, a claim the round waits for received its request and has not answered it.

Any other claim that the ask never reached holds nothing, and neither does a claim the round passes over, even one whose session the daemon ended after its ask reached it.
The sweep makes that replacement after its walk, through the runtime's `ReplaceIssuePod` (`replaceIssuePodForRound`), which ends the round's own pod of the issue's Sandbox as `ReplacePod` ends a pod, and replaces nothing where the issue has no Sandbox, where the Sandbox is suspended, or where it holds another pod.
It reads the claims again before the pod's launch turn and under it, and gives the replacement up for that sweep while a claim's machine is in a decision, which can be a launch into the pod that has not recorded its process yet, while a claim records a process in the pod, or while something above holds the pod.
A replacement by issue that the cluster refuses is retried at the next sweep, and past the bound it is told as a refused `ReplacePod` is.

A launch reads the same rule when it runs (`roundPodEndsAtLaunch`, the Sandbox runtime's `RoundPodEnds`, `relaunch.go`).
Under the pod's launch turn, a launch that would keep the live pod of its issue asks the daemon whether the round over that pod ends by this rule, so the round's bound is read when the launch runs and not when its claim was resumed.
Where no role process runs in the pod and nothing holds it, the launch replaces the pod as the round's own replacement and starts its role in a new pod, so the role is launched once.
Before the bound, the launch also keeps the pod where the launching claim itself holds the round's ask and has not answered it.
The next sweep finds the target pod gone or another pod in its place and ends the round as the launch's replacement (`endRoundALaunchReplaced`).
In every other case the launch goes into the kept pod: a launching claim that holds the ask is not asked again, any other launching claim is asked once its agent is ready, and before its bound the round waits for their answers and their turns, as for any claim.
Once the round replaces that pod, each role launched into it is launched a second time, through the wake pacing: that is what keeping the pod for an unanswered ask or a pause costs.
A member that got a fresh session never saw its ask and does not answer it, so the round then keeps the pod until its bound.

What a pod's disk carries is therefore the issue's work in progress and nothing more:
the clone and the jj workspace, the issue's scratch and caches, uv's Pythons and packages, the workspace's CodeGraph index and each agent's state home with Oh My Pi's logs under it.
None of it reaches the next pod: the issue's scratch, a role's temporary directory, its logs, every file outside the workspace and every commit or file of the workspace that no role pushed go with the pod, which is why the round's message tells each role to push the commits it wants kept, to let its subagents and background jobs finish or stop them and push what they made, and to put anything else it still needs as evidence on Dispatch before it answers.
A kept volume carries all of it to the issue's next pod ([A kept volume on a microVM pod](a-kept-volume-on-a-microvm-pod.md#a-kept-volume-on-a-microvm-pod)), and the round's message still tells each role to push, because a reset or a suspension of the issue deletes that volume.
What does reach it is what lives elsewhere
— each role's session, a row in the session database ([Selecting the store](selecting-the-store.md#selecting-the-store));
the issue's branch on GitHub, `legion/<KEY>`, which every pushed turn is in;
the issue's record in the daemon's own Postgres; and the repository's cache, which helps fill the
next pod's clone.

A pod's lifetime is not a role's, and this paragraph is the one place that says how they differ.
A pod is created by a launch — the issue's first, one that finds no live pod (after a suspension, say, or after an update round ended the pod), or one that must replace the pod (the first end above)
— and provisions its workspace from the issue's pushed branch (`legion/<KEY>`, or the repository's default branch when none was pushed) with the same init container every new pod runs ([Anatomy of a Sandbox pod](anatomy-of-a-sandbox-pod.md#anatomy-of-a-sandbox-pod));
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
