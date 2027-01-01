# Daemon-launched controller

Under `controller: daemon` the daemon launches the project's controller at boot and keeps it running, as it does a root architect.
Nobody runs `legion controller start`, and `POST /legion/v1/controller/secret` and `POST /legion/v1/controller/github-credential` both answer 409 (`this daemon launches the project's controller itself (controller: daemon), so legion
controller start has none to start`): one controller runs per project.

**The claim.**
The controller is one claim, `legion-<project>-controller`, on the role `controller` with no issue and no tree.
It is supervised like any claim: a pod that dies is relaunched and resumes the same Oh My Pi session, unless the session has finished a turn and that death is its second end in a row before another finished turn, or the session is older than `controller_session_max_age_hours`, when the relaunch starts a fresh session;
a daemon that restarts re-adopts the running pod and launches no second one.
The claim never ends on a failure budget (`holdPastBudget`, `internal/supervise/budgets.go`): where its launch failures, its deaths with work outstanding or its prompt retirements run out, as they would end any other claim, the daemon lets the controller's process go and holds its next launch, until the oldest of its failed launches within the hour is an hour old where they fill `launch_failure_limit`, and otherwise for an hour.
It logs `supervise: the controller's failure budget ran out; the controller never ends on a failure budget, so its launch is held and it is launched again at until` at Error, with the `reason` and the `until`, and at `until` launches the controller again, with the counts the claim kept, so a failure after that launch while a count is still spent is held again.
A count is spent until it starts over: the launch failures at a failure that ends a run that stayed up for an hour after its ready (`forgiveLaunchFailures`, `internal/supervise/ran_out.go`), the prompt retirements when a turn starts, and the deaths with work outstanding when a turn ends.
While the launch is held, `legion claims list` shows the claim `starting` with no failure cause, and the log line's `until` is the time of the next launch; `legion state --json` leaves the controller's claim out (`listIssues` in `internal/projection/project.go`).
The keeper leaves a held controller to the hold. That hold is kept in memory alone, so a daemon restart, or a reread of the claim after the store refused a write of it (`Machine.rebuild`, `internal/supervise/rebuild.go`), ends it. Where the failed launches fill the hour, either holds the controller again until the same time (`launchGated`, `internal/supervise/machine.go`); otherwise a restart launches the controller at boot, and a reread at the probe interval.
A claim that fails for a cause that no budget counts, such as a provider error that cannot clear, fails as any claim does, and the keeper retries it with fresh budgets after a minute, doubling the wait at each retry that fails again up to thirty minutes, and resetting it once the controller is ready.
The controller is held for its failed launches as every claim is (dispatch://INFRA-8048): once its launches failed `launch_failure_limit` times within an hour, the keeper's retry starts its budgets over and launches nothing until the oldest of them is an hour old, and the operator's `legion claims retry` of the controller, which the daemon otherwise leaves to the keeper, is taken while its launch is held, for its failed launches or for a failure budget, starts that hour over and launches it at once with fresh budgets.
`legion claims list` shows the claim; the workflow never sees it.

**The credential.**
The daemon mints the controller's credential at every launch:
the launch's boot token, which reaches the pod's launcher in the daemon's authenticated start command and which the launcher writes owner-only into that generation's private directory, as for every role.
The session's pi-legion extension sees `LEGION_BOOT_TOKEN_FILE` beside `LEGION_CONTROLLER=1` and registers on `POST /legion/v1/claims/register` with that token.
The daemon records the registration on the claim and records the session as the project's controller, under a fresh capability nobody holds (never the boot token), which ends every earlier controller grant;
the answer is the operator's controller's registration (`{claimToken, role: "controller", generation, secret}`, its generation the launch's).
The session takes the controller role and calls `POST /legion/v1/claims/ready`.
The daemon confirms the launch without sending a task.
A claim step that fails exits Oh My Pi, and the daemon relaunches it.
No operator token reaches the pod.
Under `controller: daemon` the claim route registers the controller only from a launch of this claim:
a token no launch resolves is refused as an invalid boot token, the operator's capability and the token of a launch the claim has since replaced among them, so a replaced pod never registers outside its claim's generation fence.
`/legion-claim-controller` registers the boot token only in the controller's own session (`LEGION_CONTROLLER=1`);
in an architect's or phase worker's session it needs the operator's capability like any other takeover, and stops before any daemon call without one.

**The pod.**
Sandbox `legion-<project>-controller` in `runtime.kubernetes.namespace` runs the pod an issue's Sandbox runs ([Anatomy of a Sandbox pod](anatomy-of-a-sandbox-pod.md#anatomy-of-a-sandbox-pod)) with a one-role list, under gVisor or, where `runtime.kubernetes.sandbox.type` is `microvm`, in a GKE Sandbox microVM ([Pods in microVMs](pods-in-microvms.md#pods-in-microvms)), with the operator's pod (`runtime.kubernetes.pod`) and the providers Secret, so it reaches models by the route every worker does.
Its one container, `controller`, runs `legion launcher --role controller`:
it authenticates to the worker stream with its own launcher token and starts and stops the controller's `legion worker-shim` and Oh My Pi, on the pod baseline (`--pod-safety`:
the two session-placing variables, [Settings order](operator-configuration.md#operator-configuration), and Oh My Pi's profile directory made under its state home, `/legion/scratch/state/controller`), on the daemon's command, as an issue pod's launcher does each role's, so a relaunch in a healthy pod is a new generation of that child rather than a new pod.
The launcher adds `--reap-orphans` to that shim's command (`reapingShim`, `internal/launcher/launcher.go`), and to no shim under role-init.
With it the shim makes itself the child subreaper of everything it starts and reaps the orphans its process group leaves, rather than the launcher, the container's PID 1, reaping them from a group of its own, which under the cluster's gVisor could make the shim's group read as orphaned and hang it up ([Each role in namespaces of its own](anatomy-of-a-sandbox-pod.md#anatomy-of-a-sandbox-pod) says how).
Every child the shim waits for itself (Oh My Pi, the secrets keygen and renewer) starts through one guard that this reaper passes over (`internal/subreaper`), so no such child's exit is taken from its own wait.
The memory guard of this pod tells the shim's own children from the orphans the shim adopts, and may end an adopted orphan as it may end one that PID 1 adopted ([The memory guard in the controller's pod](the-memory-guard-in-the-controllers-pod.md#the-memory-guard-in-the-controllers-pod)).
In a microVM its launcher is also given `--microvm` and, where the deployment sets `runtime.kubernetes.sandbox.microvm.metadata`, the metadata endpoint's two flags, and then serves that endpoint from the projected token it mounts at `/var/run/legion/workload-identity` ([The pod-local metadata endpoint](the-pod-local-metadata-endpoint.md#the-pod-local-metadata-endpoint)).
Its role Secret, `legion-<project>-controller-controller-boot`, holds the launcher's token and a read-only gh bundle for the review App's installed owners, including configured rename aliases.
It also holds `github-renames`, `prepush-repositories`, and `github-default`; the daemon refreshes the tokens every minute:
there is no provisioning `-boot` Secret.
Its Sandbox owns a volume of its own, where an issue's owns none (`issue-legion-<project>-controller`, from its one `issue` claim template, of `runtime.kubernetes.issue_volume` and `storage_class`), mounted at `/legion`, which is the working root the controller runs in, so what one of its pods leaves there the next one finds;
its session is a row in the session database like every other, not anything on that volume.
An issue's Sandbox owns a volume only where a microVM pod keeps its volume ([A kept volume on a microVM pod](a-kept-volume-on-a-microvm-pod.md#a-kept-volume-on-a-microvm-pod)).
It provisions no workspace and carries no provisioning token.
Its `gh` bundle, projected read-only at `/var/run/legion/gh` by a `gh-controller` volume, acts as the review App, refreshed every minute as every role's is;
a review-App mint GitHub refuses holds the launch, and one that meets GitHub's own trouble waits, each charged no launch failure, as an issue pod's launch is ([Anatomy of a Sandbox pod](anatomy-of-a-sandbox-pod.md#anatomy-of-a-sandbox-pod)), until its first try at or after an hour from its first hold or wait, since no start's work raised the controller's launch; any other failed mint fails the launch naming the role and counts one launch failure, so a mint that keeps failing runs out the controller's launch failures and its next launch is held, as under **The claim** above.
A pod the Agent Sandbox controller makes again outside a launch, after an eviction or a node loss, keeps the role Secret of the pod before it, and so its `github-default`.
Where the controller's bundle no longer holds that owner's directory (the review App left it, or is installed on no owner), the next launch replaces the pod rather than start the controller on a directory nothing refreshes: the Sandbox and its volume stay, and the new pod's Secret records the bundle's first owner, or none where the review App is installed on no owner (`controllerDefaultUnserved` in `ghcredential.go`).
A project whose review App is installed on no account has no GitHub owner to mint for, and starts the controller anyway with `gh` acting as nobody, as `legion controller start` does there, its addressing telling it so (`Your role's GitHub App is installed on no owner, so you have no GitHub owner and its token reaches no repository.`):
its role Secret records an empty `github-default`, its `gh-controller` volume is an empty directory, and it holds owners from its next pod on.
It runs no init container (`controllerPod.initContainers`): nothing on its volume needs preparing before the launcher starts.
The pod carries `legion.dev/project` and `legion.dev/role=controller` and no tree or issue label, so no tree's cleanup lists it, and the boot census holds it to exactly the one launcher those labels name and to the volume it owns.
Under `runtime.kubernetes.agent_secrets` it is enrolled with the secrets broker as an issue pod's roles are:
it projects the broker's token, has a key directory of its own, and its shim takes the three agent-secrets flags and its agent `AGENT_SECRETS_URL` and `AGENT_SECRETS_KEY_DIR`.
It runs as `runtime.kubernetes.pod.controller_service_account` where the file names one, and as the operator's `runtime.kubernetes.pod.service_account`, the same account as every issue pod, where it does not, so a deployment that names no controller account runs its controller exactly as before (`controllerPod.serviceAccount` in `podkind.go`, `podTemplate` in `manifest.go`).
The account a running controller pod is held to is that same one: a pod on any other, `service_account` included while the key names another, is warned of at boot and replaced at the controller's next launch, since no update round covers the controller's pod (`accountDrift`, [Pinning a release that drops what a running pod still uses](pinning-a-release-that-drops-what-a-running-pod-still-uses.md#pinning-a-release-that-drops-what-a-running-pod-still-uses)); every other pod is held to `service_account` whatever the key says, but a repository cache's pod while `runtime.kubernetes.repository_cache.bucket` is set, which is held to `runtime.kubernetes.repository_cache.service_account`.
The image probe's pod runs as `service_account`, so the probe at boot does not check that the controller's account exists:
create that ServiceAccount in `runtime.kubernetes.namespace` before naming it.
It is the `legion-daemon` service's own pod because `BROKER_SERVICES` maps the account it runs as to `legion-daemon`.
A service may name several accounts, so a controller given an account of its own keeps that service's secrets only when `BROKER_SERVICES` also names that account for `legion-daemon`.
With `agent_secrets.exchange_audience` set, the controller's pod also projects an exchange token of its own account and trades it as an issue pod does (`exchangeTokenProjection`, `manifest.go`), and the broker refuses a pod-sessions registration of an account that none of `BROKER_EXCHANGE_ACCOUNTS`, `BROKER_EXCHANGE_JOB_ACCOUNTS` and `BROKER_EXCHANGE_READ_ACCOUNTS` lists (`403 POD_ACCOUNT_NOT_LISTED`, `packages/envoy/internal/cipher/api/handlers_pod_sessions.go`), and, for an entry that fixes its session (every read entry, and a job entry that names one), with `409 SESSION_FIXED`.
So a controller given an account of its own loses that trade unless `BROKER_EXCHANGE_ACCOUNTS`, or `BROKER_EXCHANGE_JOB_ACCOUNTS` for an entry that fixes no session, names its account too.
Its `slack_post` posts with the broker secret that `SLACK_POST_SECRET_NAME` names, which the operator sets under `runtime.kubernetes.pod.env` to `LEGION_SLACK_BOT_TOKEN`, the Slack app's bot token; without it, or with a value that is not an uppercase secret name, `slack_post` asks the broker nothing and posts nothing.
The variable travels in each role's start command (`launchEnvironment`), the controller's among them, so a change reaches a running agent when that agent next starts.
The operator stores that token as a shared agent secret (owner `shared`, tier `agent`) whose `requesters` tag names the service Legion's pods prove, such as `legion-daemon`, so the broker grants it with no person asked to that service's sessions, the controller's and every issue pod's among them, and to no other; without that tag, the broker grants a shared agent secret to any session that asks.
Once that token carries the tag `project-channels=slack`, a session whose credential names a private Dispatch project gets it only behind the broker's airlock, which spends it on `POST /api/chat.postMessage` to a channel that project's owner named and on nothing else, so a private project's controller posts only to its project's channels and cannot read a Slack thread with it.
Legion sets no affinity on it, so under Karpenter it lands wherever a node has room for it (on GKE Autopilot it usually gets a node of its own, [Anatomy of a Sandbox pod](anatomy-of-a-sandbox-pod.md#anatomy-of-a-sandbox-pod)), and it is annotated `karpenter.sh/do-not-disrupt:
"true"` and `cluster-autoscaler.kubernetes.io/safe-to-evict: "false"`, both whatever its reservation
— a `controller` request below its limit makes the pod `Burstable` and takes neither annotation away, where an issue pod carries the second only while its reservation is `Guaranteed` ([Anatomy of a Sandbox pod](anatomy-of-a-sandbox-pod.md#anatomy-of-a-sandbox-pod)):
Karpenter never consolidates or replaces for drift the node it runs on, though issue pods can still be scheduled onto that node;
GKE Autopilot holds off a scale-down or node-upgrade eviction of the pod for up to seven days ([Anatomy of a Sandbox pod](anatomy-of-a-sandbox-pod.md#anatomy-of-a-sandbox-pod) has what it does not stop), after which Autopilot may evict it like any other pod, and it is relaunched and resumes the same session like any claim's pod that dies ("The claim", above), unless the session has finished a turn and that death is its second end in a row before another finished turn, or the session is older than `controller_session_max_age_hours`, when the relaunch starts a fresh session.
Its agent is told `LEGION_CONTROLLER=1`, `LEGION_ROLE=controller`, `LEGION_PROJECT`, `LEGION_DAEMON_URL`, the Envoy, NATS and Dispatch settings, the launch secrets' `<NAME>_FILE` pointers, and the six gh variables exactly as each role of an issue pod is told them (`LEGION_GH_OWNERS_DIR=/var/run/legion/gh`, `GH_CONFIG_DIR` its first owner's directory there, `LEGION_GH_PATH=/usr/local/bin/gh`, `GH_TOKEN=""`, `GITHUB_TOKEN=""`, `GH_HOST=""`) and the git credential entries every role of an issue pod is told ([Anatomy of a Sandbox pod](anatomy-of-a-sandbox-pod.md#anatomy-of-a-sandbox-pod)), and nothing of a tree, an issue or a checkout.
Its system prompt is the controller's role prompt, a part saying it runs headless in a pod, the daemon's `Design gate steps:` line, the project's repositories sentence and the deployment instructions.
Its one container, the launcher, carries the controller's reservation
— `runtime.kubernetes.resources.controller` where the file sets a field, the daemon's default of 1 CPU and 4Gi otherwise
— as request and limit alike unless the file sets a lower `cpu_request` or `memory_request`, so at the default the pod is `Guaranteed`, never the class the kubelet evicts first under node memory pressure (a lower request makes it `Burstable`, [Issue sizing](issue-sizing-one-reservation-per-pod.md#issue-sizing-one-reservation-per-pod), "Guaranteed or Burstable");
the image probe pod carries its own, smaller reservation, not the controller's, so a controller reservation the pool cannot place leaves the probe, and the boot, unaffected ([Issue sizing](issue-sizing-one-reservation-per-pod.md#issue-sizing-one-reservation-per-pod)).
Its launcher, as PID 1 of that container, runs in a gVisor pod the memory guard, which near the limit ends, of the processes that are neither Legion's own nor the agent's own, the process that grew the most over its last few reads, else the largest one it has read at most once in its last two readings near the limit, else the one that grew the most since the guard's first kill while the reading stays near the limit, else the largest, a fork that still runs its parent's program counted by what it holds over its parent, and, from halfway between the mark and the limit, every process that grew over its last few reads and, where one it may end is not new to its stay near the limit, every one that grew since the guard's first kill in that stay, every one that started during that stay and is no fork with memory of its own, and every one new to that stay with memory of its own ([The memory guard in the controller's pod](the-memory-guard-in-the-controllers-pod.md#the-memory-guard-in-the-controllers-pod)).
In a microVM it runs the guest watch in the guard's place ([Memory in a microVM pod](memory-in-a-microvm-pod.md#memory-in-a-microvm-pod)).

**The pod under `writer_audience`.**
Where `runtime.kubernetes.session_database.writer_audience` is set ([Selecting the store](selecting-the-store.md#selecting-the-store)), the `controller` container runs the launcher's roles-dir form for its one role: `legion launcher --roles-dir /var/run/legion/roles --role controller` (`controllerPod.rolesDirContainer`, `podkind.go`).
The launcher refuses the writer audience in the single-role form, whose agent runs in the container's own namespaces, where the writer token would be in its view.
The container lays out its volumes as an issue pod lays out one of its roles (`rolesDirLayout`).
The launcher token, the gh files and the private, state and agent-secrets key directories are under `/var/run/legion/roles/controller`, and the role homes volume is at `/var/run/legion/roles/.homes`.
Every mount at or under `/home/legion` is under `/var/run/legion/home` instead (`homeMountsView`).
The container mounts the writer token at `/var/run/legion/roles/session-writer`, and the broker's tokens once for the pod where it enrolls (`podTokenMounts`).
It mounts nothing at the fixed paths of the single-role form: `/var/run/legion/launcher`, `/var/run/legion/private`, `/var/run/legion/state`, `/var/run/legion/gh` and `/var/run/legion/agent-secrets`.
role-init starts the controller's generation in namespaces of its own and binds the controller's own gh, private, state and agent-secrets key directories back at those paths, but not its launcher token.
So the controller's agent finds each directory where it always has, and it reads neither the writer token nor the launcher token.
The roles-dir form changes six things for the controller:

- The memory guard knows the controller's processes by the `role-init` above them, as an issue pod's guard knows each role's (`podClassifier`), in place of `controllerClassifier`, and it spares what an issue pod's guard spares in a role.
  Before the daemon's first answer it runs at the controller pod's act share of 85 with an issue pod's wait of 5 seconds (`memoryguard.ControllerRolesDirStart`), and that answer hands it `runtime.kubernetes.memory_guard.controller_pod`'s settings, as in the single-role form (`launcherHelloAck`).
  The launcher tells the pod by its one role, `controller`, so this guard keeps the controller pod's rules, with neither of an issue pod's own ("What it ends where it would give a rise up" in [The memory guard in an issue pod](the-memory-guard-in-an-issue-pod.md#the-memory-guard-in-an-issue-pod)).
  In a microVM the launcher is told `--microvm` and the metadata endpoint's flags, with the endpoint's token at `/var/run/legion/roles/workload-identity`, and runs the guest watch over the same classifier, with role-init's drain (`controllerPod.rolesDirContainer`, `serveMemoryGuard`).

- The git lock sweep finds no clone, because the container's working directory is `/legion`, which is no jj workspace, and no start of the controller names a workspace.
  It writes one line, `launcher: the git lock sweep's working directory "/legion" is no jj workspace it can sweep (…); it takes its workspace from the first role start`, and then sweeps nothing (`newGitLockSweep`, `internal/launcher/gitlocks.go`).

- The launcher's lines for the role, and the lines of the controller's shim and Oh My Pi, carry the prefix `controller: ` in the container's log, as each role's lines do in an issue pod.

- A process that the controller's generation leaves running after its shim exits gets role-init's drain: SIGTERM to every process of the role, two seconds (`roleNamespaceDrain`), then SIGKILL (`endRoleProcesses`, `internal/launcher/roleinit_linux.go`), in a microVM to each of role-init's descendants and then the launcher's sweep of its user namespace, as in an issue pod ([Anatomy of a Sandbox pod](anatomy-of-a-sandbox-pod.md#anatomy-of-a-sandbox-pod)).
  In the single-role form, the launcher as PID 1 gives such a process up to `--stop-grace` (`cleanExitedGeneration`).

- The orphans the controller's shim and Oh My Pi leave are reaped by role-init, inside the process group the shim shares with role-init, and the shim is not given `--reap-orphans` (`runRoleShim`).
  In the single-role form the shim reaps them itself.

- The controller's own config home is on the role homes volume, a disk `emptyDir` that counts against the controller pod's ephemeral storage ([Issue sizing](issue-sizing-one-reservation-per-pod.md#issue-sizing-one-reservation-per-pod)).
  Its home overlay's upper and work directories are under `/legion/.role-homes/<pod UID>/controller` on the controller's volume, which outlives the pod, so each pod of the controller starts on a home layer of its own, and its launcher removes the last pod's beside the controller as it starts; in a microVM they are on a 256 MiB memory filesystem of the controller's own, which counts against the pod's memory and lasts one generation.
  Its `/tmp` and `/var/tmp` are its own directories under `/legion/.role-tmp` on the controller's volume, so they keep what the controller left there across its pods.

Without the member, the controller's pod is the pod this section describes above.
A writer audience added, dropped or changed is a moved session store (`movedSessionStore`), so the next launch into the controller's pod replaces it.

The Sandbox is the claim's alone, where an issue's is its tree's.
A release of the claim (a switch back, or `legion claims stop`) deletes it, and its role Secret and volume with it.
The orphan sweep keeps it while the controller's claim row stands, since that claim is never over and a queued claim is known to the sweep with no process, and deletes it once the row is gone.
The sweep reads the claim from the store again under the pod's launch turn, so a controller launched after the sweep read the daemon's claims keeps its Sandbox.
Either delete runs under the pod's launch turn and only at the version of the Sandbox it was decided on:
a controller relaunched into the Sandbox since has written it, so the delete is refused, the daemon logs `sandbox runtime: kept a sandbox written since its
delete was decided; the orphan sweep decides it again` naming it, and the next sweep decides again.
The controller Sandbox a daemon made before the controller ran in a launcher pod (`role=controller`, one `worker` container), and the one a daemon of the tree-volume layout made (a claim template named `tree`), are refused at boot like every Sandbox of a layout before this one, each named:
remove it before enabling issue pods ([Upgrading a deployment with running trees](upgrading-a-deployment-with-running-trees.md#upgrading-a-deployment-with-running-trees), step 3).

**Reaching it.**
Nobody types into the pod.
A person reaches the controller through Dispatch (a message to its session on the Agents page, a reply to its ask, a mention) or Envoy, and reads its session with `kubectl -n <namespace> logs legion-<project>-controller -c controller` (its launcher's log, which carries the shim's and Oh My Pi's) or its session in the session database, where every session is a row rather than a file on any volume.
A Send from the Agents page is answered in the conversation that page shows.
The controller's Envoy role is `legion-<project>-controller`.
Messages sent to the role reach its current holder.

## Upgrading from a controller that starts a turn on ready

The old daemon recorded its startup prompt in the same queue as a task from an operator.
The queue does not say which produced a delivery.
The new daemon preserves pending deliveries and does not create a startup prompt.

The upgrade does not require an empty delivery queue.
Do not delete pending deliveries, which can include operator tasks.

A resumed transcript keeps ordinary conversation history, including any untagged startup text the old controller already took.
The new daemon does not send that history as a new task.

**Switching back.**
To hand the controller back to a person, set `controller: operator` (or drop the key), drop `runtime.kubernetes.resources.controller` and `runtime.kubernetes.pod.controller_service_account`, which the daemon refuses at boot unless `controller: daemon`, and restart the daemon.
At boot, before it re-adopts or relaunches anything, that daemon stops the controller's claim the earlier boot left, unless it stands queued already:
its Sandbox is released and the claim stands queued with its session kept, logged as `controller: stopping the controller an earlier boot under controller: daemon launched; this daemon
leaves the controller to its operator`.
Then, whether it stopped the claim at this boot or found it queued, it ends the controller record's registration while the record still names that claim's session, minting it a capability nobody holds, logged as `controller: ending the registration of the
controller an earlier boot under controller: daemon launched; this daemon leaves the controller to
its operator`; a record naming another session, the operator's controller's once it has registered, or none, is left as it is.
An unfiltered `legion claims list` shows the controller's claim, which is never over; the token-keyed read answers it alone.
To read it, set `DAEMON_URL` to the daemon's reachable URL, `OPERATOR_TOKEN_FILE` to the operator-token file, and `PROJECT_TOKEN` to the project token.
With shell tracing off, send the token-keyed request:

```sh
printf 'Authorization: Bearer %s' "$(cat "$OPERATOR_TOKEN_FILE")" |
  curl -fsS -H @- "$DAEMON_URL/legion/v1/operator/claims?token=legion-$PROJECT_TOKEN-controller"
```

The answer's `claims` array holds the controller claim and its state.
The file store left a residual here — a controller whose session died with its volume, switched back before its fresh launch registered, left the record naming a dead session the switch back would not end
— and the table closes it: a session outlives the pod and the volume it ran on, so the claim this daemon stops still records the session the record names.
A daemon that cannot stop the claim refuses to boot, naming it (`stop legion-<project>-controller, …`), with the record untouched;
one that stopped it but cannot end its registration refuses naming it too (`end the registration of
legion-<project>-controller, …`), and the next boot, finding the claim queued, ends it.
The claim route refuses a launch of that claim on such a daemon (409, `legion-<project>-controller is a
launch of the daemon's own controller, and this daemon leaves the controller to its operator
(controller: operator)`), and the token of an earlier launch is an invalid boot token, so no pod of the daemon's can replace the operator's registration.
Then start the controller with `legion
controller start` ([Operator-launched controller](operator-launched-controller.md#operator-launched-controller)).
Releasing the Sandbox deletes the controller's volume with it, and with the volume the working root its pods shared, but not its session, which is a row in the session database.
So switching to `controller: daemon` again relaunches the claim at the keeper's next pass, and the controller comes back on the conversation it recorded, in a pod whose `/legion` is empty.
A `legion claims stop` of the controller under `controller: daemon` releases it the same way, and leaves the claim queued, so the keeper's next pass after it brings the same session back on the same empty root.

**Rolling back the image.**
A daemon built before LEGION-592 cannot run against a database a `controller: daemon` daemon used:
it lists the controller's claim as an issue keyed `""`, which every agent's plugin refuses.
Nothing deletes a claim row, and a switch back only stops this one, while that release lists every claim of its project whatever its state or role.
With the row present, every agent's `read_record` fails, and the operator's controller cannot claim, since its boot check reads the project from `GET /healthz` before it registers and that release answers that route without a `project` (`packages/pi-legion/src/controller-session.ts`).
So the fallback from `controller: daemon` is `controller: operator` on this release, never the previous image.
A revert that cannot be avoided goes in this order:

1. Remove `controller`, `runtime.kubernetes.resources.controller` and `runtime.kubernetes.pod.controller_service_account` from `legion.yaml`:
   the earlier release refuses each as an unknown key, and without them this release runs `controller: operator`.
   Restart this release with that file and let it boot once.
   Do not skip this boot: only this release ends the stopped controller's registration.
   It also releases the controller's Sandbox and volume itself, which the earlier release's orphan sweep would otherwise do at its first boot:
   once step 3 below has deleted the claim's row, that sweep takes its Sandbox as one whose row is gone.
   The boot is done when the token-keyed operator read above shows `legion-<project>-controller` as `queued`.
   If the boot is refused, stop here and follow the refusal's entry in troubleshooting.

2. Stop that daemon before modifying the row: the earlier release must not run beside it for the same project, and a running daemon may reload and write the claim.

3. Read the row, then delete it.
   `<project>` is the project's token: `project` in `legion.yaml` lowercased, with every character outside `a-z0-9` dropped, so `project: LEGION` gives `legion-legion-controller`.
   Run `select token, state from claims where token = 'legion-<project>-controller';` and check it returns exactly one row, in state `queued`, or `retired` once the way back of migration `20261225235304_claims_over` has run.
   Then run `delete from claims where token = 'legion-<project>-controller';` and check it answers `DELETE 1`;
   its pending delivery, if any, goes with it (`on delete cascade`).
   Delete by token, never by role: several projects' daemons can share the database.
   If either check shows anything else, do not start the earlier release.

4. Start the earlier release.
