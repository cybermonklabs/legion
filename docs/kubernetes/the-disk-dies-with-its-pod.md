# The disk dies with its pod

This describes every issue pod except a non-virtual microVM pod under `keep_volume`, whose Sandbox owns the volume so it outlives the pod ([A kept volume on a microVM pod](a-kept-volume-on-a-microvm-pod.md#a-kept-volume-on-a-microvm-pod)).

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
  A pod the launch finds suspended, ended, with a failed init container, or with a role's launcher Secret that no longer binds it is replaced too ([Pinning a release that drops what a running pod still uses](pinning-a-release-that-drops-what-a-running-pod-still-uses.md#pinning-a-release-that-drops-what-a-running-pod-still-uses)).
  A live pod built without the launching claim's slot, such as the slot of an agent the issue's plan named since, is the exception: the launch writes nothing and replaces nothing, and only the pod's update round or its release replaces that pod; the launch answers a wait that names the pod (`runtime.AwaitsPodUpdate`), which the supervisor charges nothing for and tries again every minute.
  A Sandbox of another disk shape than the one the launch renders replaces a working pod only at the cutover from the release before the pod-owned disk, where the pod's shape record does not drift ([Cutting over to the pod-owned disk](cutting-over-to-the-pod-owned-disk.md#cutting-over-to-the-pod-owned-disk)).
  Every other disk-shape difference is drift that drains: a launch into the working pod keeps that pod and its volume until the pod's release, and only the launch that starts the issue's next pod replaces the Sandbox, whose new pod takes the configured shape (the disk-shape end below).
  The account the pod runs as is not one of those, though it is fixed for the pod's life: a round covers every issue pod, so a change of `runtime.kubernetes.pod.service_account` is answered by each pod's own update round, the end below, which asks the issue's roles to push their work, let their subagents and background jobs finish or stop them and push what they made, and replaces the pod once every role it asks has answered, no turn runs and each role's report since its last turn names no running background work, or at the round's bound.
  Such a change therefore costs an issue pod only the work its roles did not push before the pod went, and a deployment moving its pods to another account need not drain its trees by hand first.
  It still costs the identity: until its round has replaced it a pod's agents hold the identity the old account grants, so an old account is deleted only once no live pod of it is left, and how fast a fleet moves is what `pod_update_max_open_rounds` and `pod_update_rounds_per_minute` bound, each round also waiting, until its bound, for every running turn in its pod to end and for the background work its roles report to end (below).
  Under the secrets broker, `BROKER_SESSION_ACCOUNT_PAIRS` has to be live on the broker before the change, pairing the old account with the new, or the broker refuses each live role's session name to its pod on the new account (`403 SESSION_HELD`) and the role's grants, pending requests and withheld secrets stay behind (the item on moving the daemon's pods in [Operator configuration](operator-configuration.md#operator-configuration));

- **an update round replaces the pod**, over drift of a kind that breaks, over a start or claim that waits on the pod or a slot its plan names that it lacks (the `roles` kind), or at the controller's `replace_pod` (`requestPodUpdate`), once every role it asks has answered, no turn runs and each role's report since its last turn names no running background work, or at the round's bound, where the read of the issue's workspace lets the replacement go on (`roundKeeps`, below) and the repository cache the new pod needs is ready.
  A live pod whose configuration has drifted is never replaced where it is found, because that would end every role's turn in it and delete the disk with everything unpushed on it.
  A pod whose drift only drains is replaced for that drift only by the round that a start or claim waiting on it, or a slot its plan names that it lacks, opens (the `roles` kind); the controller's `replace_pod` round can also replace it, and otherwise it goes at one of the other ends here, its release above all;

- **the issue is stopped**: its close as `done`, or a move to `backlog`, `icebox` or `triage`, runs the durable suspend effect, which sets the Sandbox `Suspended`, waits its pod out and deletes the Sandbox with the role Secrets it owns, one for each role its pod was built with (`SuspendIssue`, `internal/runtime/sandbox/issue_suspend.go`), logging `sandbox runtime: deleted the closed
  issue's Sandbox and the role Secrets it owned`.
  The pod's disk went with the pod before the Sandbox did;

- **the pod is released**: no role of the issue has a turn in progress or a turn due for the idle period, and the workspace read finds nothing that no branch or tag on origin holds, so the daemon suspends each live claim with the source `released` and runs the stop above's teardown ([Idle release](idle-release.md#idle-release)).
  The issue stays in the workflow, and the next wake for one of its roles brings a new pod, whose workspace provisioning makes from the issue's pushed branch;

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
Any other role is retired with its session instead, charged nothing, and writes no such line.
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

The update round is how a change that a running issue pod's roles cannot work under reaches that pod without taking the disk out from under it (INFRA-484).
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
A pod whose drift holds only kinds that drain and that no start waits on opens no round, whatever its age and however many daemon restarts pass, and no key bounds that age:
it keeps working on its old image and settings until one of the other ends above, its idle release above all, and the issue's next pod is built from the configuration then ([Idle release](idle-release.md#idle-release)).
A pod with a kind that breaks, or that a start waits on, opens a round under the two limits below.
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
The round and its opening log name every kind of drift, including kinds that drain.
A round that only a waiting start or claim opens records no reason with the breaking mark, so its read of the workspace keeps a pod that holds work that origin does not hold, as the round the controller asks for does.
While that keep, or another decline of the pod on record, stands and its read came after the oldest wait on the pod began — no claim of the issue has started or run a turn since the read, the read did not fail an hour or more ago (`pods.DeclineUnreadRetry`), and the pod has not moved (`podKeepStands`, `pods.IdleDecline.Stands`) — the sweeps open no round over the pod for that wait, and the project's controller is told once of each waiting role; once it ends the next sweep opens the round again.
A decline read before every wait on the pod began holds no round back.
For a decline of a pod no path can read, see [A pod no reader can read](a-pod-no-reader-can-read.md#a-pod-no-reader-can-read).
A round found open at a boot whose first reading holds a kind that breaks, or that a start waits on, goes on, its reasons written again.
A round that only a claim's wait opened can end at that first reading as one over drift that drains: the claim keeps the pod it waits on in memory only, so the restarted daemon reads no wait until the claim's next try is refused; the sweep after that try opens the round again.

The independent pod-update scheduler ticks every half minute and alternates two passes (`schedulePodUpdates`, `packages/daemon/internal/daemon/podupdatescheduling.go`).
Every second tick runs the full walk, once a minute, which opens one round per issue, since every role of an issue shares its one pod (`walkPodUpdates`, `packages/daemon/internal/daemon/podupdate.go`).
The first walk comes one minute after supervision starts, preserving the existing opening pace and limits.
Orphan reconciliation, stale-plugin refreshes and another issue's replacement cannot hold this scheduling loop.
The tick between two walks runs a pass that only settles asks for fresh, round-bearing live claims: it opens no round, writes an ask only for a claim whose stored state records the round, and sends a round's open (`PodUpdateOpen`) only to a claim that started or resumed in the round's pod and does not record the round yet.
A walk that holds an open round, over unread drift, two pods, a running turn, a cache hold or a replacement it starts, settles the same joins and asks before it moves on, from the claims and pause holds it read.
That open and the round's end take one lock: the end sets the round's ended mark and sends its end to every supervised claim of the issue while it holds the lock, so no open is sent for an ended round, and a machine that takes an open first takes the end after it.
This gives an asynchronous round post time to settle without making a late-ready claim wait for two full minute ticks.
The round is recorded on every claim of the issue that has a session and has not retired, since its agent has run and may hold unpushed work, and on a claim whose launch waits on the round's pod, with a session or with none (`postedClaims`).
One rule says which of those claims the round asks and which it waits for (`roundAsks`), so the round waits for each claim it asks and for no other (dispatch://INFRA-4109 R2).
It asks each of them but a `failed` claim, a claim that left the round's pod, a claim the round passes over, and a claim whose launch waits on the round's pod (below).
The daemon publishes one message to each role the round asks, on the role's own Envoy topic, the architect's included (`askRound`, `record.UpdateAsk`):
it names the drift, the round's own id and the moment the round ends, it says that only the role's own push keeps its work, and it gives the role five steps in this order: push its work to the issue branch; let each subagent and background job it started finish, or stop one that cannot finish before the round ends, and push what it made; put code and scripts on the issue branch and every other file it wants to keep on the issue in Dispatch, text to be found by search as a Markdown document, with a file larger than 25 MiB, the most Dispatch takes for any file, in the deployment's storage, linked from Dispatch; answer `ready_for_update` with that id; end its turn.
The text is the one `supervise.UpdateTask` builds from the reasons and the opening the round recorded, so every role of one round reads one text.
Each role the round asks that has not answered is asked once per round by an ask that reaches its session: the daemon marks the claim asked (the `update_tasked_at` column) when the publish reached a session, an ask that finds no live session on the role's topic marks nothing, the next sweep that finds the role ready asks it again, and no sweep asks a role while an ask of the round still waits for it in the outbox.
The daemon asks a role only once its agent has said it is ready (`supervise.SaidReady`).
A claim that is queued, launching, registered but not ready, or under a suspension that holds (the operator's or the controller's) has no live session on its role's topic, so the sweep asks it nothing yet and writes no mark on it, and the round waits for it all the same.
Before the effective bound, a ready claim in the round's pod is enqueued within two minutes of the later of the round's opening and its `LastReady`, including a role started or resumed after the earlier asks.
Such a role is sent the round's open at the first pass after it appears and is asked at the first pass after its machine records the round and its agent is ready, about one minute later at worst; a role that becomes ready within about one pass of the bound can be left unasked by the bound, as before.
A replacement active on the issue does not remove an eligible claim from these ask-only passes.
Queued rows and the delivery mark still prevent duplicate asks, and publication rechecks the claim's round and answer under its machine lock.
Each committed enqueue logs `supervise: pod update ask enqueued`, with the round, full claim token, role, session, opening, last ready and enqueue time.
A ready session claims its role's topic inside its first turn or at the first-turn bound, so a message published inside that window finishes undelivered, and the next sweep asks that role again.
The message can reach a role in the middle of a turn, and it tells the role to act at once.
The round wakes and resumes no role to read the message.
A claim the daemon itself suspended — by its own rule, at a root's exit, at an idle release, at a project release ([Releasing a project's pods](releasing-a-projects-pods.md#releasing-a-projects-pods)) or by an unknown source (`supervise.Claim.PassedOverByRound`) — runs no process and no turn in the pod, so the round neither asks it nor waits for it.
An ask would reach no session, and a wake or a resume would override the reason the daemon stopped the claim; for an idle release, that reason is the decision of dispatch://INFRA-2981 that a released pod is not woken to be asked, since it holds no turn to interrupt.
An ask that the sweep queued before such a suspension finishes without a publish (`UpdateAskSuspended`, `supervise.Machine.PublishUpdateAsk`), because the Envoy listener wakes a role for each publish to a role with no holder.
An ask whose role has answered the round by the time the outbox publishes it finishes without a publish too (`UpdateAskAnswered`): the sweep read the role before it answered, and an answered role is not asked what it has done.
That check comes first, so a role that answered and was then suspended ends there, with its own line in the outbox's log.
A `failed` claim is left out the same way: it runs no turn on the pod, so the round neither asks it nor waits for it, and a retry brings it back into the round as any other claim.
A claim whose launch waits on the round's pod is left out of the wait too: it runs no process there, so the round waits on no answer of it and never asks it ([The daemon's own Dispatch credential](the-daemons-own-dispatch-credential-dispatch_token_broker.md#the-daemons-own-dispatch-credential-dispatch_token_broker), under the transition file).
A role that a project's pause stopped is suspended `released` too, but while the pause still owes that role a launch the role is the pause's and not this rule's: the round waits for it and asks it once its agent is ready (`roundClock.passesOver`, `podHolds.owes`, [Pausing a project](pausing-a-project.md#pausing-a-project)).
A suspension that holds — the operator's or the controller's — is never passed over: the round waits for a resume that lifts it whatever its bound (below).
No claim is left out of a round for the contract its plugin records:
a role whose `legion` tool has no `ready_for_update` operation is told to do the first three steps and end its turn, since its round stops waiting for its roles at the bound whatever it does.
The end of a turn is no answer at any contract: only the `ready_for_update` call answers the round.
An answer stands until the round ends, through every later turn of that role, and the daemon hands an answered role no new task until the round ends (`answeredOpenRound`):
work a later turn commits and does not push goes with the disk, since the answer is not taken back for it.
A role whose subagent or background job finishes after its answer is told to push what it made and to answer again with the same id, and the second answer takes the place of the first.
The id is what makes the answer that round's:
the daemon takes an answer only for the round the claim is in now and refuses any other, naming both ids, so an answer given to a message the role read before the round changed counts for nothing.

The round's bound is `pod_update_grace_minutes` after it opened (a `legion.yaml` key, a decimal number of minutes, 30 by default), extended by the existing project-pause clock and paced launch let-outs (`roundBound`).
Without an applicable hold, the scheduler decides replacement within two minutes of that effective bound, whatever its roles answered.
The decision precedes the workspace read and runtime call; it is not a promise that the pod has already ended.
An answer only brings that decision forward: once every claim the round asks has answered and no claim that a project's pause still keeps is left unanswered (`unansweredClaims`), no claim of the issue is in a turn and no claim holds the round by its activity report, the next full walk schedules its replacement before the bound (`roundEnd.holding` in `packages/daemon/internal/daemon/podupdate.go`).
A claim that records a process in the round's pod holds the round if it is not `failed`, `retired` or `suspended` and its current activity report names running background work.
A missing report since the last turn started also holds the round unless the daemon recorded that the current process ended, has seen no later turn, and confirms the exit when it is about to replace the pod.
This applies even to claims the round has not asked, such as a role launched after the round opened.
That report is the one the idle release reads ([Idle release](idle-release.md#idle-release)): what the role's plugin last sent to `POST /legion/v1/claims/activity` about its session's own subagents and background jobs.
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
A suspension that holds over an agent the round asks — the operator's or the controller's — outlasts the bound: the daemon does not decide replacement until a resume lifts that suspension (`heldClaims`).
The existing pause, split-pod, unreadable-pod and no-usable-process holds still apply, with issue-level replacement used where the runtime supports it.
A confirmed gone pod ends its round without a replacement call.
After the last fixed hold clears past the bound, the decision is due within two minutes without a new grace period; a pause instead retains its moving effective bound.
A replacement that uses a repository cache also waits, even past the bound, if that cache is not ready.
The cache check is the replacement operation's first step, before it reads the claims and before any decision: the informer, then a live check bounded at a sixth of the sweep interval (10 seconds).
A wait, a refusal or a live check past its bound holds the round, logs that it waits for the cache, tells the controller once past the bound, and writes no decision; an unread repository holds the round the same way and logs that it is unread, with no notice; the next walk checks again.
A round that can keep its pod (drift that does not break it, or a round that reads every head) is not held from its read, since a cold cache does not hold a round whose read keeps the pod: the operation probes instead.
The probe reads the workspace and checks the cache every quarter of the sweep interval (15 seconds), and while the cache holds it tells the controller once, when it finds the bound passed.
A read that ends first and keeps the pod ends the round; any other read that ends first has the probe tell the controller if the bound has passed, then check the cache once more, and the probe then asks for a walk at once if the cache is ready, or else logs the cache wait and leaves the round to the next walk.
A cache that turns ready first cancels the read, drops it without waiting for it to return, and asks for a walk at once, which decides the round on a read of its own.
A keep whose record cannot be written leaves the round open, and the next walk reads the workspace again.
The probe writes no decision and no replacement record.
After the cache clears past the bound the decision comes within two minutes, while each scheduler pass ends inside its half-minute tick: at the next walk (60 seconds), plus a controller request's hold of the walk's turn (30 seconds) and the live check (10 seconds), or after a probe's next check (15 + 10 seconds) and the walk it asks for, with the same hold and live check.
Answers, ended turns and ended background work can make the replacement due before the bound, but none of them makes a cache ready.
Pods with virtual workspaces use a different cache and do not wait for the repository cache.
Until the round ends, its claims carry it as `updateRound`, so a pod uid on the claims that has not changed is a round still open, not a keep; it is a keep only once no claim of the issue carries the round.
After replacement finishes, each role in the pod is reported displaced and resumed uncharged on its own session, and the first of those resumes provisions a fresh pod from the current configuration.
`supervise: pod update replacement decided` names the decision time, opening, effective bound and each unanswered claim's identity, session, state, last ready and delivery state before workspace or runtime work.
The later replacement-operation line names its durable operation identity, actual duration and outcome separately; it starts at the decision, or at a probe's start, so it covers the read, and an operation a gate or a cache hold stops before any read writes none.
Completed orphan sweeps and independent scheduling passes log their actual step durations separately.
These records and the live-process proof's log fields are described in `scripts/e2e/docs/pod-update-scheduling-kind.md`.
A replacement the bound made, with a claim unanswered, a turn running or a claim's report holding the round, is logged on a line of its own, `supervise pod update replaced at the bound`, which names the claims that answered and those that did not, and apart from them the claims whose reports held the round (`background`, `unreported`).
The replacement asks once more, under the pod's own lock and immediately before it suspends anything, whether it is still due:
the daemon reads the issue's claims from the store again — which is how a claim created since the sweep read its list, such as the next phase's role launched into the kept pod, is counted — and the holds of a project's pause on the pod, since a wake taken under the pause after the sweep's read can make the pause owe a role a launch, and it takes the same readings at the clock as it stands then.
A suspension that holds, the operator's or the controller's, aborts it at any moment, and before the bound so does a claim that has not answered, a turn that started, or a claim whose report holds the round, as the store reads them after the replacement waited for the pod's launch turn:
nothing is suspended, the round stays open, and the next sweep decides again.
A claim that has not answered is a claim the round asks that has not answered it, or a claim of the issue whose role a project's pause still owes a launch (`podHolds.owes`, below), whether or not that claim records a session (`unansweredClaims`): a launch that forgot the role's lost session records none until its new agent registers, and the pause kept the pod for that role's work.

A role's own push is what keeps its work: the replacement pushes and saves nothing of the disk, and work not pushed when the pod goes, a failed claim's and a passed-over claim's included, is lost with the disk, so the agent does it again in the new pod, by the decision recorded at dispatch://INFRA-2848/ask/dc797d9e-49a6-49f6-b279-d27702c9ebd9.
On a kept volume that the issue's next pod mounts, that work stays on the volume ([A kept volume on a microVM pod](a-kept-volume-on-a-microvm-pod.md#a-kept-volume-on-a-microvm-pod)).
An earlier release checked the disk first, from the shim, and pushed what the remote lacked; that check and the frame that asked for it are gone.
A daemon of an earlier release that sends that frame still sends it to a shim of this image, which passes it to its agent unchanged, and the agent refuses a command it does not know, which that daemon reads as a shim that predates the check, so it replaces the pod with no check of the disk.
A `legion-v20.14.0` daemon then replaces the pod once every role it asked has answered and no turn runs, or at the round's bound, and it asks no role a second time: it reads no activity report.
A daemon before `legion-v20.14.0` replaces the pod on its workers' answers, asking once more a worker whose standing answer was a turn's end.

Before every replacement a round makes, the daemon reads the issue's workspace (R7 of #5285, `readPodWorkspace`): through the role whose process the pod is replaced through (`runtime.WorkspaceWorkReader`, the shim's `workspace-work` frame), and, where no role process runs in the pod (a replacement by issue, one a launch makes as the round's own, or one through a claim whose launch waits on the round's pod), through the pod's launcher (`runtime.PodWorkspaceReader`).
For a legacy or unrecorded-contract reviewer, a clean shim answer also requires the launcher's supplemental read described under [Contract discipline](contract-discipline.md#contract-discipline).
No read goes through a claim whose launch waits on the round's pod, since that claim runs no process there ([The daemon's own Dispatch credential](the-daemons-own-dispatch-credential-dispatch_token_broker.md#the-daemons-own-dispatch-credential-dispatch_token_broker)).
The read's moment is taken before the claims the replacement rests on are read, and the replacement's last word under the pod's launch turn refuses it where a role of the issue started a turn after that moment.
The read counts as work a commit under a workspace's working copy, a local bookmark, a local tag or a side head the clone made that no branch or tag on `origin` holds, and a change in the working copy (`workspace.ReadWork`, `internal/workspace/work.go`).
An empty commit with no description is no work, so the empty working copies that every issue pod's clone keeps count for nothing.
A side head the clone made is a visible head no working copy and no bookmark reaches that `origin`'s branches and tags did not reach at the jj operation that made it, such as a role's change it left with `jj new <base>`.
An otherwise-unreferenced commit that an origin fetch left visible is no work: the clone keeps unreachable commits (`git.abandon-unreachable-commits = false`), so after a role's `jj git fetch` the old commits of a branch `origin` rewrote or deleted stay visible with no bookmark, and `origin` held each of them when the fetch brought it in.
An older pod's reader can answer the ordinary read without counting side heads.
When such a reader answers clean, the daemon asks that pod's launcher for the all-head read instead.
A launcher that cannot affirm that scope makes the read fail.
A nonbreaking round keeps the pod for a failed read; breaking drift follows the replacement rule below.
The all-head read also counts commits a fetch left visible, so it can keep a pod for those commits.
The read is sent the same merged heads as the idle release's read and leaves each and its ancestors out ([Idle release](idle-release.md#idle-release)).
A read whose merged heads the daemon cannot read from its store is not made, and has failed.
Which commits a branch or tag reaches is Git's answer, not jj's alone: jj records a commit that `.git/shallow` listed when jj first read it with no parent, and keeps that record after Git fetches the history under it, so after a role's `git fetch --depth=1 origin main` jj reads every older commit of `main` as one no branch reaches.
Where jj lists work, the pod's read asks jj for origin's known tag targets, then leaves out each listed commit that Git, reading each commit's own parents, reaches from an origin branch, an origin tag or a merged head.
A local tag does not prove that origin holds its target.
A failed origin-tag query fails the read.
On a clone with a `.git/shallow` whose Git lacks part of the history `origin`'s refs reach, a read that still lists work fails, naming `git fetch --unshallow origin` (`lessGitReaches` and `historyWhole`, `internal/workspace/work.go`).
That weighing comes before the daemon's read of `origin` below, whose tips name no commit of `main`'s older history.
The pod ordinarily fetches only the default branch and the issue's branches; its configuration does not fetch origin tags.
A tag a role fetches into the clone with Git can count as local work even while origin holds it, since jj sees the tag but does not record origin as its source.
A tag a role pushes directly to origin (`git push origin <commit>:refs/tags/preserve/<issue>/<name>`, which writes no ref in the clone), or a branch outside the clone's refspecs, is also absent from the clone's view of origin.
So where a read lists work, the daemon reads `origin`'s branches and tags of the pod's repository as they stand (`workspace.NewOriginTips`: one git protocol v2 `ls-refs` request, limited to `refs/heads/` and `refs/tags/`, with the implement App's read lease of the repository, under `git_base_url` and `git_ca_file` where set), and reads the workspace again leaving out, with its ancestors, each listed commit one of them names (`leaveOutOriginHeld`, `internal/runtime/sandbox/origin_held.go`).
It does so again for each commit the next read lists that `origin` names, while the read has room for more heads.
The merged heads and the origin tips the daemon excludes share the request's limit of 100 heads.
If a bulk tag fetch keeps a pod past that limit, verify that origin still holds each affected commit before deleting its local tag with `git tag -d <name>`.
If jj still lists the fetched commit as a side head, use `jj abandon 'commit_id(<commit-id>)'` only after checking that no unpushed work descends from it, then let the next workspace read decide.
It weighs only the commits each read lists, the first 20, so a commit held only through a ref that names a commit no read lists, such as a descendant past the list or a commit the clone does not hold, stays work.
A read of `origin` that fails, or a read again that fails, leaves the read as the last read that succeeded made it.
The daemon reads `origin` once for each workspace read that lists work, which is once for each read a round or a launch makes before a replacement, and once for each idle release, left-pod close or pause check that finds work; a read that lists none reads nothing of `origin`.
The round's workspace read has at least 30 minutes, or `slow_command_timeout_seconds` when that is longer, and one sweep interval more for the request and answer.
A read that runs out of its bound has failed; the daemon never treats it as a clean read.
Each replacement makes its read on the goroutine of its own that the scheduler starts for it after its walk, so a slow read holds no other issue's round and no pass of the scheduler or of the orphan sweep, and a launch into the round's pod makes its read under the pod's launch turn.
A launcher built before the read says nothing of it in its hello, and the daemon sends it no read.
For a shim built before the read, see [A pod no reader can read](a-pod-no-reader-can-read.md#a-pod-no-reader-can-read).
The replacement's line, `supervise: the pod of this update round is replaced and the round is over`, names each claim with a session that the round did not wait for, that had not answered and whose work may be on the pod's disk (below), a failed claim or a claim the round passed over (`notWaitedFor`), under `waitingOnThePodNotWaitedFor` each claim whose launch waits on the round's pod, that had not answered and whose work may be on the pod's disk, whether or not it records the round (`unwaitedOnThePod`, [The daemon's own Dispatch credential](the-daemons-own-dispatch-credential-dispatch_token_broker.md#the-daemons-own-dispatch-credential-dispatch_token_broker)), and what the read found, with the merged heads it was sent (`workspaceMergedHeads`).
A replacement through a process names only the claims with a session for what the round passed over: a claim the round passed over with no session, as one whose session was forgotten after an idle release suspended it, is named on neither its line nor its notice, though the other ends name it (below).
The decision to replace the pod reads a claim whose machine is deciding at that read as one that has not answered, because the decision can delete the pod's disk (`masked`).
The keep of the pod, the replacement's line and the architect's notice read each claim with the answer it holds (`noticeGroup`): the read stops nothing in the pod, and the line and the notice report what each claim answered.
So a claim that answered while its machine was deciding is named on neither the line nor the notice.

A read that finds nothing lets the replacement go on.
A read that finds work, or that fails, keeps the pod where the round does not break it (`roundKeeps`): the round ends with no replacement, each claim that answered gets the task the round held, and the pod and its roles keep working on the old image and settings.
The sweep opens a round over a drift that breaks the pod, over a start or claim that waits on the pod, and over a slot the issue's plan names that the pod lacks, so the rounds that keep a pod are the one the controller's `replace_pod` opens (`requestPodUpdate`) and each `roles` round, and each one's own read before its replacement keeps the pod again where it still finds work or fails; over drift that breaks the pod, only an unused disk that a pause holds is kept (below).
The keep is recorded as an idle release's decline (`idle_release_declines`: the pod, the work, the moment), and the open phase's worker, where it runs in the pod and the read could be made, or else the issue's architect (`workspace-kept`) is told once.
The keep's line, `supervise: the read of this update round's pod found work that no branch or tag on origin holds, or could not be made`, names the work commits the read found, the first 20 (`workspaceCommits`) and how many there are in all (`workspaceCommitCount`), the merged heads the read was sent (`workspaceMergedHeads`), and the commits the daemon left out because `origin`'s branches or tags hold them (`workspaceOriginHeld`), so a reader can tell which commits kept the pod and against which heads.
The sweep makes no read of a kept pod of its own: the idle release reads the same row as its own decline, and reads the workspace again before it takes the pod ([Idle release](idle-release.md#idle-release)).
For a read that finds no reader, including the round's notices, see [A pod no reader can read](a-pod-no-reader-can-read.md#a-pod-no-reader-can-read).
A round is over a drift that breaks the pod where its recorded reasons open on `[breaks the pod] ` (`runtime.Breaks`): the round sets that mark on the reason of each kind that breaks (`DriftReasons.String`), whatever the reason's text, and records its marked reasons first.
The daemon decides two such kinds itself: a repository correction (`repository`), and a pod made below the contract entry `20261206024004_workspace-merged-heads`, or recording no maker, whose issue's record names a merged head (`merged_heads`).
A repository correction's old pod has the old repository's workspace and credentials, so it cannot serve the corrected repository.
A pod made below that entry runs a shim and a launcher that ignore the merged heads a read is sent, so its read counts a squash-merged pull request's final head as work, and every read of it, the idle release's and a round's, would keep the pod for ever.
A round of that kind replaces such a pod once, whatever the round's read finds, and the pod made in its place reads the heads.
Two such pods are kept.
A pod that no claim records gets no drift read that opens a round; only a round already open over it at the daemon's boot is read by the issue (`podlessBootReading`, `bootIssuePodDrift`), and that reading gives it this kind, so the round goes on and replaces the pod by the issue.
An unused disk that a project's pause holds keeps its pod where its read of every head finds work, under this kind as under any kind that breaks ([Pausing a project](pausing-a-project.md#pausing-a-project)).
A pod recorded at that entry or a later one gets no such kind, and neither does a pod whose issue's record names no merged head (`mergedHeadsDrift`, `packages/daemon/internal/daemon/podupdate.go`).
A read of the merged heads that fails reads the pod as unread, and no round opens or ends over it at that sweep.
A pod still before its launchers (in `workspace-init`, or before it) needs no round for a repository correction: no launcher of it has run since its init containers began, so no role's process runs in it, and the issue's next launch replaces it itself, naming nothing displaced, and the pod in its place fills the corrected repository (`relaunch`, `packages/daemon/internal/runtime/sandbox/relaunch.go`).
The two names of a configured rename are one repository there too.
A kept volume keeps the old repository's clone beside the new one, as it does after a round's replacement for a correction: the volume is kept for the work on it.
A launch into a pod that lacks the exchange identity waits for that pod's round where `dispatch_token_broker` is set and no transition file is named ([The daemon's own Dispatch credential](the-daemons-own-dispatch-credential-dispatch_token_broker.md#the-daemons-own-dispatch-credential-dispatch_token_broker)), so a keep of such a pod could leave an issue whose only claim waits on it with nothing that runs.
Any other drift of the exchange identity is one the pod's roles can keep working under: a token of another lifetime still trades, and where the identity is missing and no launch is refused, a role keeps the credential it had or carries the transition token.
The refusal and the kind read one condition (`awaitsPodRound`, `packages/daemon/internal/runtime/sandbox/relaunch.go`); the kind reads it of the live pod that the drift read holds.
A launch also waits when its issue pod uses a different session store.
After a project resumes, the round can open if only waiting launches need the pod.
It still follows the workspace checks in [Pausing a project](pausing-a-project.md#pausing-a-project).
A round over a drift that breaks the pod replaces the pod whatever the read finds, but for an unused disk that a project's pause holds, and a keep of the pod holds no such round back, but for the keep of a held pod that only a launch waiting for its round needs, which the controller was told of, while that keep stands (`podHolds.keptForWaitingLaunch`); a pod whose disk is a kept volume that the issue's next pod mounts is kept as any other pod is, since a replacement stops the turn that runs at the bound and its subagents although the volume keeps the files.
Where such a replacement's read found work or failed, the issue's architect is told once what it took (`workspace-taken`): each commit and the working-copy change by name, or that no read could be made, and whether the work is gone or on a kept volume.
For the no-reader case of a breaking round, see [A pod no reader can read](a-pod-no-reader-can-read.md#a-pod-no-reader-can-read).
If the next pod uses another repository, the round's `workspace-taken` notice distinguishes the old branch from the new origin.
If the next pod mounts the same volume, the notice also gives the old workspace's path.
A round that does not break the pod replaces the pod only over its own clean read, so it tells the architect only where its finish takes another act's record of the same pod whose read found work or failed, a launch's own replacement that did not finish among them (`tellingRecord`); its notice then says that the round's own read found nothing and that the read it tells of was made for another act on the same pod.
A round keeps the reasons it recorded at its open: a drift that breaks the pod and comes while a round is open is the next round's, which opens once the open round has ended.

The daemon records each replacement that may take a disk before the runtime acts (`pod_replacements`): a round's replacement before its call to the runtime, so the last word under the pod's launch turn is the last decision before the suspension, a launch's replacement as the round's own, and a launch's own replacement where the read before it found work or could not be made (`TakenPod.Tells`); a launch's own replacement over a read that found nothing owes nobody a notice and is not recorded.
Each record has an identity of its own (`operation`), never the pod's: two acts on one pod are two records, and no record is written over another.
The one write over a standing record is a yield's (below), which moves the read of the record that yields onto the record it yields to and changes nothing of that record but its read.
Each record names what its act takes and the uid of its target (`takes`, `target_uid`): a round's replacement, and a launch's replacement that keeps the issue's Sandbox, take the pod, which a Suspended Sandbox shows taken; a launch that deletes the issue's Sandbox with the kept volume it owns takes the volume, which only the absence of the Sandbox of that uid shows deleted, since the delete is foreground.
A launch that deletes the issue's Sandbox and its kept volume over a live pod of that Sandbox records that it takes that pod too (`with_pod`, `WithPod`), so its record names two targets, the volume and the pod, and that one rule (`PodReplacement.Targets`) says which records each finish takes and which targets the sweep has decided.
The architect is told that a disk is gone only once its target's end is confirmed: the launch tells the daemon what it took once the pod is gone and, for the volume, once the Sandbox is gone.
The record holds the read made before the act, and it is deleted in the transaction that queues the architect's notice, so the notice is queued once whatever fails between.
The read records which repository the pod cloned, if known.
A launch's own notice directs roles to that repository's issue branch, even when it tells a read from a round that yielded.
A target is taken once, so that delete takes every record that names a target the act took (`FinishPodReplacement`, which first locks every record of the issue in one statement, oldest first, so two finishes of one issue at once take the rows in one order and neither is aborted as a deadlock): two acts on one target, such as a replacement by issue and the launch that replaced the round's pod while it waited, or a launch that stopped before its delete and the next launch, tell the architect once.
A launch's delete over a live pod takes the records of that pod's acts, a round's act on the pod takes the launch's record of that delete, and the next delete of the same Sandbox takes both.
A round's act on the pod can take a launch's record of a delete that has not come yet, from a launch that suspended the Sandbox over the pod and stopped before its delete; the next launch's delete is then told from its own record's read, without that earlier launch's.
A round's call (through a process or by issue) that found the pod already replaced by a launch as the round's own replacement forgets its own record, and the round ends as the launch's.
A round's call that found the pod already taken by a launch's delete of its Sandbox, whose record stands, yields to that record: the round ends with no notice of its own, and in the same transaction the round's read moves onto the launch's record where it is the read that tells of the two, by the rule of every notice below, and the round's record goes, so one record stands for the one act.
Of those two records, the launch's finish tells the same read whichever commits first, the yield or that finish; where a third record of the same act stands, the yield weighs two and the finish every record it takes, so a tie between reads of one weight can name another of the tied reads, never one that weighs less.
The launch's finish then tells the architect once the Sandbox is gone, from the read that tells most of the records it takes, and where the Sandbox runs a pod on its volume again, the launch's record is forgotten and nobody is told, since nothing took the disk.
A record a failed call, a stopped daemon or a refused notice leaves is finished after a later walk (`standingReplacements`, `finishStanding`), which has the runtime read the act under the pod's launch turn, from the API server and never from a store that may be stale (`runtime.ActReader`); a turn that a launch or a replacement holds leaves the record for a later sweep.
The walk and the finish run one loop over an issue's records (`decideStanding`), with one rule of what holds the issue's round: a record that stands, or that the walk has not read yet, holds it only where it is the record of that round while the round is open and not a record the walk ends itself, such as a launch's replacement of the round's pod as the round's own.
The walk makes no read of an act: it hands each issue's records to a goroutine of their own, registered active under the walk's turn, so a slow API server delays no other issue's ask or decision, while the walk decides nothing of that issue until the finish returns.
A request of the project's controller for an issue with no round open opens no round over its pod while that finish or a replacement of the pod is in flight: it gives the walk's turn back, waits for the operation's end, reads the issue afresh under the turn, and waits again for an operation that started meanwhile, all within its 30-second bound, past which it is answered `POD_UPDATE_BUSY`; a request for an issue whose round is open is answered with that round at once.
Where the issue's round is open, no record of its pod needs a read and no record holds the round, the walk decides the issue first and hands the records of other targets on after, unless it made a replacement; an issue with no round open is decided only after its records' finish.
With a round open the finish reads each record of the round's pod whose act it has not read yet, and a record of another target only where it read nothing before it, and then one, since each read may take a minute and the round's decision may not wait past two minutes after its bound; a record of the round's pod is finished before the round is decided, so a launch's delete of the Sandbox over that pod ends the round as the launch's act.
A finish that finds a record taken by another act's finish leaves it standing for that pass, as a store that refuses the finish does, since the other finish ends the round as its act and the walk must not decide the round before that end.
A finish after which no record it left standing holds the issue has the scheduler walk again at once, and that walk decides the issue without handing its records on, so a round whose failed call took nothing is tried again, and told to the project's controller past its bound, right after the finish, not a sweep later.
A walk a finish asks for hands no issue's records on: only the next periodic walk does, so the first record that needs a read is read about once a sweep, two issues whose records keep reading uncertain never have each finish's walk start the other's, and while a round is open a later record may wait for the first until the round is over.
The finish reads an issue's standing records newest first, but a launch's record of a delete over a live pod before every other record, whatever their ages, and with a round open the records of the round's pod before the others, and finishes each target once, so the round ends once.
Every finish, a call's, a launch's or the sweep's, tells the architect once, from the read of the records it takes that tells most: a read that found work over one that failed, a read that failed over one that found nothing, and of reads of one kind, the read of the newest record.
The newest record is not always the last read before the take: a replacement by issue reads outside the pod's launch turn and records before it waits for that turn, so its record, over a read that failed, can be newer than a launch's whose read named commits; and of two reads that both found work, the newer record's can name fewer commits.
A launch's own finish that takes a round's record ends that round as the launch's act, with no notice of its own, as the sweep does: a round's call that ran out of time on the pod's launch turn, which the launch held, leaves its record standing, and the launch's replacement of the pod takes it, so no later walk writes on the issue that the pod went before the round was over.
Each of these ends, a yield's included, holds within one daemon run: the end is posted to the members' machines and kept in the daemon's memory, so a daemon that stops after the finish commits and before every member's machine has taken the end boots with the round restored from the claims and no record holding the issue, and its walk can end the round again as a pod that went, as after every round's own replacement.
That end reads the issue's claims as their machines hold them, never from the store, so a store that cannot read the claims leaves no such round open.
A record of a target the sweep has decided goes where the deciding finish took it, and where it is the record of a round whose record a launch's finish took, that round ends with no notice of its own; it stands where the deciding record stands, and it is the walk's where the walk ends the round as a launch's replacement.
Where the act was made (for the pod: its Sandbox gone, Suspended, or running another pod; for the volume: the Sandbox of that uid gone), the round ends as that replacement from the read made before it, or the launch's notice goes out, and the pod is never read again nor kept; where the pod still runs, or the Sandbox of that uid runs a pod on its volume again, the record is forgotten under that turn, and the round decides afresh; a Suspended Sandbox of that uid leaves a volume's record standing.

Everything a round decides comes from durable records, its claim columns, the decline row of an earlier keep and the unfinished `pod_replacements` row of its replacement, so a daemon restart resumes a round where it stood, and each claim shows it as `updateRound` and `updateHead` on every claim view, except to a caller in a pod whose claims record a plugin contract below 46, whose strict reader knows neither field: `GET /legion/v1/state` serves that caller, known by the pod that holds its address, the claim views without them.
The sweep keeps the following round state in memory and none in the store, and a restart costs each part one thing (`walkPodUpdates`):

- the pace of its openings (`podUpdateOpenings`): a daemon that has just booted opens its first round at its first sweep;

- the rounds it has ended whose end a member's machine has not taken yet (`podUpdateEnded`): a daemon that has just booted makes such an end once more (below);

- what the launches into an issue's pod decided of the round over it (`podUpdateLaunchReplaced`): a daemon that has just booted finishes a pod that a launch replaced as the round's own from that replacement's record in the store (above).

The scheduler also keeps the issues whose replacement operations are active (`podUpdateActive`), from dispatch through the final end posts.
An operation active at the recovery snapshot is excluded for that whole pass even if it finishes during the pass.
After a restart none of this daemon's old goroutines remains active; unfinished durable replacement records are recovered by the existing runtime act read.

A round, once opened, ends by replacing its pod, by a keep over a read that found work or failed, or because that pod is gone, and a round found open at a daemon's boot can also end with no replacement (below).
The drift returning to nothing — an operator rolled the release back — ends no round:
the round has already told each role it asks to push its work, let its subagents and background jobs finish or stop them, push what they made and start no new work, so the pod is replaced all the same, and the round's message and its notice keep naming the reasons the round was opened for, which the round records (`roundReasons`).
A role that has answered waits for that replacement.
It comes back on the new pod in its own session, through the displaced path, with its workspace provisioned afresh from the issue's pushed branch and the task the round held back still waiting for it
— which is why it is asked to push its work, and what its subagents and background jobs made, before it answers.

A round still open at a daemon's boot, which an older daemon opened over drift this daemon leaves to the idle release, ends with no replacement at the first sweep after the boot that reads its pod's drift, by claim or by issue, when that drift holds only kinds that drain.
Each claim the round asked gets the task the round held back, and the pod keeps working until one of its other ends.
A round still open at the boot whose claims record no pod ends the same way; a read of its pod by the issue that fails decides nothing, and the next sweep reads it again.
A reading by the issue, or by a launch, adds the repository drift the daemon decides itself, from the repository the round recorded its pod was built from at its open, as the reading by claim does.
Where nothing else that reading holds breaks and the repository the issue's record holds cannot be read, by claim, by issue or at a launch, the reading decides nothing: the issue may have left the pod's repository, a drift that breaks the pod, so the round is not ended, a launch keeps the pod, and the next sweep reads it again.
A launch into the pod of such a round before a sweep has read it reads the pod's drift itself: it keeps the pod where the drift only drains or cannot be read, so a role started before the boot's first sweep comes up in the pod it was in, and it goes on to the usual rule of a launch into a round's pod where the drift breaks.
A round whose pod has drift of a kind that breaks stays open, and ends as any round does; its recorded reasons are written again from that first reading, so the reason of each kind that breaks carries the marker below.
Until a sweep has read such a round's pod, a new ask of the round promises no keep: it tells each role to push as if the pod goes, since that reading can still mark the drift as one that breaks the pod (`supervise.UnreadUpdateTask`).
The ask-only pass before the boot's first walk asks it so, and so does each walk while a record left standing holds the round's issue and no walk reads the round, so a role is still asked within its two minutes.
No reading of drift decides a round that keeps its terms at the boot (`keepsItsTermsAtBoot`), which goes on past the boot under the reasons it recorded at its open, as before the restart: a round the project's controller asked for, which no drift opened, and a round whose recorded reasons open on the marker below, which was opened over drift that breaks the pod, every round this release opens over such drift among them.

Each round the daemon opens records its reasons as one string (`update_reasons` on each claim of the round), and the reason of each kind that breaks starts with the marker `[breaks the pod] ` (`runtime.BreakingDrift`), and comes first; no reason of a kind that drains carries it.
A round opened over an image change and an account change, for example, records `[breaks the pod] account <old>, now <new>, image <old>, now <new>`, so the recorded string opens on the marker wherever one of its reasons breaks.
The marker tells a reader of the round's reasons a round over a drift that breaks the pod from one the controller asked for and from one only a waiting start or claim opened, which carry none.

A round open when the release that brought the bound is deployed starts its bound and its ask at the deploy.
That release's migration `20261113110610_drop_claim_update_answer_marks` sets the opening of every claim in a pod round to the moment of the migration, and clears the claim's ask mark (`update_tasked_at`) and its notice mark (`update_told_at`).
The earlier release wrote the ask mark when it queued its task, and this release reads it as the mark of its own Envoy message, so without the reset a tasked role would never get the message.
A round open longer than `pod_update_grace_minutes` would also be past its bound at the first sweep, which would replace the pod before any role was asked.
So each role of such a round that has not answered is asked by this release at the first sweep that finds it ready, and again at a later sweep while no ask has reached its session, and the round ends `pod_update_grace_minutes` after the deploy at the latest, unless a suspension that holds, the operator's or the controller's, is over one of its claims.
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
`pod_update_max_open_rounds` is how many issues may hold an open round at once, counted over the whole project at the top of every sweep, and `pod_update_rounds_per_minute` how many rounds one sweep may open, where a sweep within 50 seconds of this daemon's last opening opens none (`podUpdateOpeningGap`); the controller's `replace_pod` is held to both limits and to that gap as a sweep's opening is (`requestPodUpdate`).
An issue holds one of those slots while a claim of it holds the round over the pod its claims record, or while its claims record two pods with a round open, which is a replacement in flight (`holdsOpenRound`).
A round over a pod the claims no longer record holds none, since that pod is gone and the same sweep ends the round, and neither does a round whose claims record no pod at all.
A round this daemon opened at an earlier sweep that no claim of the issue records yet holds a slot too, since it is an opening all the same: the post that carries a round to a machine is asynchronous, and a machine in a relaunch can take minutes to take it (`podUpdateOpenings`).
A key the file leaves out is no limit at all, and there is no default:
one change that breaks every pod of the project at once, such as a raised floor or a moved ServiceAccount, drifts them all, and the first sweep after it would otherwise ask every worker of the fleet to stop what it is doing and push.
Neither limit ends a round, pauses one, or holds back the message of one that is open:
the gate stands only where a new round would open, so a change reaches a few pods first and the rest as those finish.
Only an ask that reached a worker is charged against either limit, since an issue with no claim to ask opens no round and holds no slot.
An issue a limit holds back is refreshed by the stale-plugin lane as any other is ([Contract discipline](contract-discipline.md#contract-discipline)):
that lane relaunches one process at a time under a gate of its own, holds no pod round open over the issue, and has nothing to do with the slot the issue waits for.
Nothing of that pace is in the store, because neither key decides a round, so a daemon that has just booted opens its first round at its first sweep.
The full walk considers every issue before dispatching its replacement candidates, in key order, onto independent supervised goroutines outside the walk's turn (`replacePodForRound`).
The operation rechecks fresh claims and pause holds before deciding, and rechecks under the runtime's per-pod launch turn before suspension.
An active issue is excluded from recovery and another replacement until its workspace read, runtime call, record finish and all round-end posts have returned.
This registration begins before the runtime takes its launch turn, so recovery cannot mistake a still-active call for an abandoned act that took nothing.
A replacement's workspace read keeps the round's workspace-read budget, and its runtime call its bound and retry policy, but neither blocks scheduling another issue.
Launches into a round's pod after its bound retain their existing behavior; timely decisions do not guarantee preservation of work from those later launches.
What the last sweep decided under the two limits is one line of `legion claims list` ([Contract discipline](contract-discipline.md#contract-discipline)).

A round that outlives its bound is told to the project's controller, as an `update-stalled` notice, when the bound has passed and something still holds the round (`tellLateRound`, `tellUpdateStalled`).
What holds it is a suspension that holds over an agent the round asks — the operator's or the controller's, each named with its holder and with who can resume it (`holdSentences`) — a pod replacement the cluster refuses (`ReplacePod`, or `ReplaceIssuePod` below), a role's machine that is deciding something when the replacement tries to hold its process a sweep interval or more after the bound (`holdRoundMembers`, `busyMemberReason`; at the bound itself the replacement waits one sweep for such a machine), a pod the runtime cannot read (`tellUnreadPod`), no claim recording a process in the round's pod or in any pod (`roundWithNoProcessInItsPod`, `tellPodlessRound`), or claims recording two pods at once.
A repository cache that is not ready is named when it holds back a replacement.
Its `reason` names that hold, and the notice names the issue, the round, the pod, the drift and every claim of the issue with a session that has not failed, a claim the round passed over included, with that claim's state and whether it answered (`noticeClaims`).
No process in the round's pod holds a round past its bound only where a suspension that holds is over an agent of the round, where the runtime cannot say which pod the issue's Sandbox holds, or where the replacement by issue below is refused or not offered.
A pod the runtime cannot read decides nothing, so the round waits for a read that succeeds, and where a suspension that holds is over an agent of the same round, the notice names that suspension and its holder in place of the unread pod, since only a resume can end it.
The walk reads no Secret of a pod made under the narrowed-GitHub window: the runtime reads each slot's owners off the walk, and a pod with no answer yet decides nothing and tells nobody until that answer lands, which asks for a walk at once.
Each walk that reads the pod starts the next read of every slot that has none in flight, also where another slot's last answer was a failure, so slots that failed together recover together; and an answer belongs to the pod it was read for, so a pod the Agent Sandbox controller recreates under the same Sandbox decides nothing until its own answer lands.
Once a claim of the round carries the mark that it was told (`roundTold`), no later sweep tells it again.
The walk waits for no claim's machine to write that mark: a machine busy in a decision, such as a relaunch waiting on the runtime, or one whose claim writes are held back or owed, takes no mark, and while no claim of the round carries one, the round is told again at each walk (`markUpdateTold`).
A refused told-mark write schedules the claim's reread on its own machine, outside the walk.
A prompt result received during that recovery is retained with its original process, session and send identity; it is not treated as silence.
Its answer accounting is stored once before another silent prompt can consume the budget, and unfinished retry or completion work is retried separately.
An accepted operator stop or suspension still takes effect and preserves received answer accounting without sending another prompt first.
This retention survives recovery within the daemon process; it is not a durable queue of result payloads across daemon restarts.
A round that waits for its roles before its bound is told to nobody, since the bound ends that wait by itself.
When a suspension holds, the daemon replaces the pod only after a resume lifts that suspension.
Only the operator's needs the operator, who alone resumes it; the controller resumes its own.
A pod that goes before its round is over, replaced where it stood for a failure of its own, has the daemon write on the issue which roles had not answered and that the work they did not push went with the disk.
Where that disk is a kept volume that is still there, the comment says that this work is still on the volume, and the issue's next pod mounts it ([A kept volume on a microVM pod](a-kept-volume-on-a-microvm-pod.md#a-kept-volume-on-a-microvm-pod)).
Where the issue's record has left the repository the round's pod was built from, that work is in the old repository's workspace, and the next pod makes a new workspace of the new repository beside it, where every role works.
So that comment names both repositories and the old workspace's path, and tells each role to read the work there in the next pod, put it on the issue branch and push that branch.
Where the record has left that repository, whatever the disk, the new pod's origin is the new repository, so the comment also says that the work each role pushed before the pod went is on the old repository's issue branch, and that a role reads that branch to see it.
The old repository is the one the round recorded its pod was built from, which every round records at its open whatever drift opened it, and the new one is the one the issue's record holds when the daemon writes the comment.
So the comment names the repository that a correction moved the issue to while the round ran, whether an image drift or a correction opened the round, and after a second correction it names the record's repository and not the one the round's reasons name.
A record that a second correction moved back onto the pod's repository makes the comment the one of any other round, but for its reasons, since the next pod is built from that same repository.
Three readings say the pod went:
the runtime answering that the pod the claims record is not there; the claims recording another pod in its place; and, while no claim of the issue records a pod at all, the runtime answering that the issue's Sandbox holds another pod or none.
Whichever of them a sweep reaches first ends the round, and every sweep asks it before the round waits on a turn, because each such wait is a wait on the pod.
The claims recording another pod end the round whatever the drift of the pod in its place: a replacement with drift that breaks gets a round of its own at a later sweep, as an opening under the limits above.
The end goes to the members of that round alone, so a claim already in a round over the pod in its place stays in it (`endPodUpdates`).
The sweep decides a round's end once (dispatch://INFRA-4109 R6).
The end is posted to each member's machine, and a machine in a relaunch takes it only once the relaunch is done, so that member's claim still records the round until then.
The sweep keeps the round it ended (`podUpdateEnded`), and while a claim still records that round, the sweep reads the claim as the end leaves it: it decides, logs, posts and writes on the issue nothing of that round again, and the round holds no slot under the limits above (`reconcileIssuePodUpdate`, `beginPodUpdateSweep`).
So a round whose pod took unpushed work writes its comment on the issue once (`podWentWithoutItsRound`).
A restart forgets that record and every post not yet taken, so the next boot makes the end once more for each claim the store still holds in the round (dispatch://INFRA-3276 R5).
The first sweep that decides a stale round on a claim that `fresh_session` started again in a new session ends that round too, whatever session the claim runs.
The comment is decided from the round's own record and from where each member's work may be (below), and not from where any claim's process is now (`endRoundOverAGonePod`):
the round records, on each of its members, the round that member left and whether it had answered when it left, and only the round's end clears either.
So a worker relaunched into the pod that replaced this one is still a member of the round, with the part the dead pod left it; a role first started in that new pod is no member and is named nothing; and an earlier sweep's end landing on some claims before others takes those claims out of the round rather than into the comment.
What the pod took with it is the members who neither answered nor left having answered and whose work may be on that pod's disk (below), so a round every member had answered lost nothing and nothing is written on the issue at all.
That is a different question from whom a replacement waits for before the round's bound, which is every claim the round asks that has not answered and every claim that a project's pause still keeps (`unansweredClaims`), beside each turn that runs and each claim whose report holds the round (above): a claim the round has not asked yet still holds the pod, and is asked at a later sweep, once its agent is ready.
While no claim of the issue records a pod at all — every role suspended, or the one live role relaunching — no locator is evidence either way, so the daemon asks the runtime which pod the issue's Sandbox holds now (`IssuePod`, `podlessRound`):
another pod than the round's own, or none, ends the round as a gone pod's round ends, the round's own pod is a pod with no role process in it (below), and a runtime that cannot say leaves the round waiting for a claim to record a pod again;
and where the claims record the round's pod but no live claim records a process in it, the daemon asks the runtime about that pod (`roundWithNoProcessInItsPod`): a pod that is gone ends the round, and a pod that is there is a pod with no role process in it.

**Every end of a round names a role that had not answered only where that role's unpushed work may be on the round's pod's disk** (`workOnRoundPod`).
That holds at the sweep's replacement, at a replacement by issue or at a launch, and where the pod went.
The work may be there in three cases.
First, each claim's machine keeps, in the daemon's memory, the pods in which an agent of the claim registered a session (`supervise.Claim.RegisteredPods`): each registration adds the pod of the process that registered, and nothing takes a pod out.
So a role that registered in the round's pod and lost its session since, as a launch that forgets the role's lost session does, is named, with no session or with a new one.
Second, the round's pod mounts a kept volume that an earlier pod of the issue mounted.
An eviction, a launch's replacement or an update round's replacement can leave unpushed work on a kept volume for the next pod ([A kept volume on a microVM pod](a-kept-volume-on-a-microvm-pod.md#a-kept-volume-on-a-microvm-pod)).
An idle release keeps the volume too, but takes the pod only once the workspace check finds nothing unpushed ([Idle release](idle-release.md#idle-release)).
At each role start on a kept volume, the store records the pod and its volume in `issue_pod_disks` (`store.StartKeptPod`) and marks the pod if it already recorded another pod of the issue on that volume.
A Sandbox runs one pod at a time, so that other pod came before it.
The first pod of a volume is never marked, and no later write clears a mark.
No role starts in a pod of a kept volume while the store cannot write that pod's record: the runtime refuses the start before it sends it, with a sentence that names the pod and its volume's creation (`runtime.KeptPodUnrecorded`), and the supervisor charges it as a launch failure, so a claim whose launches run out on it fails with that sentence as its start failure, which the worker-died notice of that failure carries.
Whom an end names reads the mark of the round's pod from the store (`store.PodHoldsEarlierWork`).
The mark records that the shared workspace is on the same disk, not which roles left unpushed work on it.
An end of a round over a marked pod can therefore name any member that had not answered and has a session or a pod in its set, even if it was suspended and never registered in the round's pod.
A role that failed before the round opened records no round, since a failed claim ignores the round's post, so no end names it as a member that lost work (`lostClaims`); the sweep's replacement, through a process in the pod or through a claim whose launch waits on it, names a failed claim with a session that the round did not wait for on its line (`notWaitedFor`), and the replacement through a process names it in its message too where the read found work or failed (`notAskedToPush`); and a role that fails after it recorded the round stays a member.
The sweep's replacement names fewer, as the read of the workspace above says: its line, through a process in the pod or through a claim whose launch waits on it, names a role the round passed over only where that role has a session (`notWaitedFor`), and so does its message through a process (`notAskedToPush`), while its message through a waiting claim names such a role with no session too (`lostClaims`).
The kept-volume rule can name a role whose work the pod does not hold, which is the cost of reading the pod rather than each role (the rulings on [review 6030900902](https://github.com/cybermonklabs/legion/pull/4392#pullrequestreview-6030900902) and [review 6034981583](https://github.com/cybermonklabs/legion/pull/4392#pullrequestreview-6034981583) of cybermonklabs/legion#4392).
A role with no session and no pod in its set never ran an agent anywhere, as one that the runtime refused for the pod with no session, so no end names it.
A project pause's stop suspends a role as `released` too, but the pause keeps the same pod.
The record is in the store, so a daemon restart between the write of the mark and the round's end loses none of it.
The issue's close and its tree's close delete the issue's rows (`forgetIdleRelease`); a linger and a park keep them, since the issue comes back.
A pod that ran on a kept volume before this release has no row, so the first pod recorded on that volume after the upgrade is not marked for it.
The daemon still names a member that had not answered if its set is unknown after the restart (below).
Where the store cannot answer, the end names every role with a session or a pod that had not answered, as if the pod held the work, and logs the read's error, unless the daemon's own stop cut the read short.
At a round over a pod that the store does not mark, a role whose session came from another pod and that has not registered in the round's pod is not named for it; an earlier release named such a role.
Third, after a daemon restart a claim's machine reads no pod of that set from the store.
Where the stored claim shows a session it held, now or abandoned (`supervise.Claim.Abandoned`), the set is unknown, and every end names that role where it had not answered, as an earlier release named every member that had not answered, with a session or with none and wherever its launch waits (`supervise.bootRegisteredPods`).
A stored claim whose registered agent runs in a pod always shows the session that agent registered, so its set is unknown, and the pod that agent runs in would decide nothing.
So after a restart the daemon errs towards naming a role, never towards hiding a loss.
Where the stored claim shows no session, the set is known and empty.

A pod with no role process in it has no process to replace it through, and a role launched into it would have its first turn ended by the round's replacement and be launched a second time, as INFRA-4455's tester was on 2026-11-19 (dispatch://INFRA-4109 R7).
So the daemon replaces such a pod before any launch goes into it, wherever nothing holds the pod (`roundPodEnds`).
Four things hold it:

- a suspension that holds over an agent the round asks — the operator's or the controller's — at any time;

- a hold of a project's pause on the pod, at any time ([Pausing a project](pausing-a-project.md#pausing-a-project));

- before the round's bound, a claim of the issue whose role a project's pause still owes a launch, read for each role (the role has not run in the pod since the pause stopped it, `PausePodHold.Owed`), that has not answered the round, and that is suspended `released` or runs no process and is not suspended, failed or retired (`podHolds.owes`), as while its launch waits in the wake pacing, after a daemon restart left that launch `launch_uncertain` or the release of it made it `queued`, and after the launch forgot the role's lost session and recorded no session: the work on the disk is the pause's, whether or not an ask of the round reached that claim, and the launch of another role of the pod does not end that keep;

- before the round's bound, a claim the round waits for that holds an ask of the round that reached its session and that it has not answered: its process went while it held the ask, so its unpushed work may be on the disk.

Any other claim that the ask never reached holds nothing, and neither does a claim the round passes over, even one the daemon suspended after its ask reached it.
The sweep makes that replacement after its walk, through the runtime's `ReplaceIssuePod` (`replaceIssuePodForRound`), which ends the round's own pod of the issue's Sandbox as `ReplacePod` ends a pod, and replaces nothing where the issue has no Sandbox, where the Sandbox is suspended, or where it holds another pod.
It reads the claims again before the pod's launch turn and under it, and gives the replacement up for that sweep while a claim's machine is in a decision, which can be a launch into the pod that has not recorded its process yet, while a claim records a process in the pod, or while something above holds the pod.
The pod's launcher reads the workspace first (`readPodWorkspace`), and that read decides the replacement as it decides one through a process (`roundKeeps`, above).
The replacement's line names each member of the round that had not answered and whose work may be on the pod's disk (above), with a session now or with none (`lostClaims`), and where the replacement is made over a read that found work or failed, the issue's architect's `workspace-taken` notice names the same members.
A member with no session now is named where an agent of it registered in the pod and it forgot that session since, as a launch that forgets the role's lost session does: that worker's unpushed work was on the disk.
A member whose work cannot be on the pod's disk is left out, whatever it records by then, as a role that never ran an agent and is refused for the pod with no session is ([The daemon's own Dispatch credential](the-daemons-own-dispatch-credential-dispatch_token_broker.md#the-daemons-own-dispatch-credential-dispatch_token_broker)).
A replacement by issue that the cluster refuses is retried at the next sweep, and past the bound it is told as a refused `ReplacePod` is.

A launch reads the same rule when it runs (`roundPodEndsAtLaunch`, the Sandbox runtime's `RoundPodEnds`, `relaunch.go`).
Under the pod's launch turn, a launch that would keep the live pod of its issue asks the daemon whether the round over that pod ends by this rule, so the round's bound is read when the launch runs and not when its claim was resumed.
Where no role process runs in the pod and nothing holds it, the launch replaces the pod as the round's own replacement and starts its role in a new pod, so the role is launched once.
Before the bound, the launch also keeps the pod where the launching claim itself holds the round's ask and has not answered it.
Before the bound, the launch keeps the pod as well while the third thing above holds it (`podHolds.owes`).
The launching claim is one such claim where the pause owes its own role the launch: it runs no process yet, with a session or with none.
The pause kept the pod for that role's work, so neither the role's own launch, when the wake pacing lets it out, nor the launch of another role of the pod replaces it.
The next sweep reads the replaced pod gone, or another pod in its place, and ends the round with the line, and where the launcher's read found work or failed the notice, of a replacement by issue (`endRoundALaunchReplaced`).
In every other case the launch goes into the kept pod: a launching claim that holds the ask is not asked again, any other launching claim is asked once its agent is ready, and before its bound the round waits for their answers and their turns, as for any claim.
Once the round replaces that pod, each role launched into it is launched a second time, through the wake pacing: that is what keeping the pod for an unanswered ask, a suspension that holds or a pause's hold costs.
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
An agent the issue's plan names whose slot the live pod was built without starts in no pod: its start waits on its row (its last error begins `the start waits for its issue's pod: `, and the row's `awaits_pod_since` records the wait) until the pod's update round or its release replaces the pod, and a launch the supervisor makes itself (a resume, a retry or a delivery) is refused `the issue's pod was built without a slot or role this launch needs, or before it could run this task's branch, and only its update round or its release replaces it`, naming the pod and what it was built without (the slot of the claim's agent, the role of its step, or both), as a wait for the pod's round that is charged nothing and tried again every minute.
In an issue's ordinary run that is every role but the first: the first launch creates the pod and the others start into it.
So only a new or replacement pod provisions afresh, and an agent resumed into a pod created after the one it last worked in finds a workspace newer than its session's last write;
it is told so before its next turn, by `LEGION_WORKSPACE_RECREATED` and the message its plugin saves from it ([Selecting the store](selecting-the-store.md#selecting-the-store)).
An agent's unpushed work is lost with the pod at every end above but one, and never at a role start into a live pod, which is why a phase pushes what it has done.
The one is a release, which takes no pod whose workspace holds such work ([Idle release](idle-release.md#idle-release)).
On a kept volume, a new pod finds the workspace as the last pod left it, unpushed work included, and its agents are told `LEGION_WORKSPACE_RECREATED=false` ([A kept volume on a microVM pod](a-kept-volume-on-a-microvm-pod.md#a-kept-volume-on-a-microvm-pod)).

A near-full disk slows jj's working-copy snapshot before a push, which is why `legion push`'s grant lives `credential.pushTTL` (5 minutes) in place of the usual 60 seconds (`internal/credential/grants.go`;
`docs/solutions/legion/worker-pane-shell-gotchas.md` has the mechanics).
