# Liveness rules

The daemon probes a pod by reading it and consulting the worker stream's live registrations:

- the Sandbox itself not found (deleted, or never created) → **dead (gone)**, distinct from a present Sandbox with no pod;

- pod not found (the Sandbox is present, with no pod of its own) → **dead (gone)**, naming the Sandbox's operating mode, its `Suspended` condition if any, and any same-named pod that is not this Sandbox's (a stranger holding the name);

- pod present but its uid is not the recorded one → **dead (not the recorded process)**;
  the role's stop that follows sends that pod nothing and deletes nothing, since it is not the pod the role's process was recorded in (`Suspend`, `internal/runtime/sandbox/sandbox.go`), so a stranger wearing a reused name is never destroyed;

- pod carrying a `deletionTimestamp`, or in phase `Succeeded` or `Failed` → **dead (gone)**;
  for a `Failed` pod the last 20 log lines of the failing container (the init container when it exited non-zero, else the main one) are quoted in the daemon log;

- pod whose launcher no longer answers its readiness probe → **unknown** until the daemon has suspended its Sandbox, then **dead (gone)**, also while the pod is still there ([A pod that stops answering](a-pod-that-stops-answering.md));

- `Pending` with `workspace-init` **running** → **alive**, whatever the pod's age:
  the pod is provisioning its working copy.
  `workspace-init` waits for a repository cache that is ready and `defaultBranchOnly`, fills its
  clone's history from the cache's bucket under `workspace.BucketFetchTimeout` or else from its
  tar, whose verification has one `workspace.FetchTimeout`, fetches the GitHub delta under another,
  all within `workspace.FetchBudget`, builds the colocated clone and jj workspace under
  `workspace.CloneTimeout`, and checks out the issue's workspace under `workspace.CheckoutTimeout`.
  Its log (`kubectl -n legion logs <pod> -c workspace-init`) has one line for each step as the
  step ends, `workspace-init: step <name> took <seconds>s`, so a pod long in `Pending` is in the
  step after the last one named there, in the order
  [Provision step times](anatomy-of-a-sandbox-pod.md#provision-step-times) lists them.
  It waits on no other issue pod and takes no lock, since the clone it provisions is on the
  issue's own volume.
  The launch that created the pod waits for the role's launcher, which starts only once the init
  container has finished.
  Until it first sees the init container running it waits `worker_boot_timeout_seconds`, the image
  pull's bound; from then it waits `worker_boot_timeout_seconds` after its last running sighting,
  capped at that boot timeout plus `sandbox.Runtime.ProvisionBound` (295 min) from the first
  sighting.
  A pod that provisions for twenty minutes is one launch, not a launch failure per boot timeout,
  and a launcher that has not connected after provisioning ended still fails the launch.
  A running sighting extends nothing while the repository cache cannot serve the pod's fill
  (`cacheWontServe`, `internal/runtime/sandbox/relaunch.go`).
  That reading applies only to a pod whose disk is new, not a kept volume, which may hold an
  earlier pod's clone that `workspace-init` uses without the cache.
  It also applies only while the cache's pod has not been ready at any moment since the running
  `workspace-init` attempt began (for an attempt the kubelet restarted, since the pod started, as a
  restart keeps a clone an earlier attempt filled), so that attempt can still be doing nothing but
  asking the cache.
  The cache cannot serve once the wait has seen it `failing` (its pod failed, or its container
  waits on `CrashLoopBackOff` or another failure reason of the kubelet's), and stays so through the
  moments a crash-looping container runs, until the cache is ready.
  It also cannot serve once it has stayed `starting` (its pod not scheduled, or its volume not
  bound) for `workspace.CacheStartTimeout`, 10 minutes.
  The launch then fails `worker_boot_timeout_seconds` after its last running sighting with a cache
  that could still serve, or at its start bound when it saw none, and names the cache.
  The claim's three tries then fail within about three boot timeouts (30 minutes at a 600 s boot
  timeout), and the claim fails.
  A launch that finds the issue's pod still before its launchers and filling a clone of another
  repository than the launch's replaces that pod.
  No launcher of that pod has run since its init containers began, so no role's process runs in
  it.
  The pod in its place fills the issue's repository from that repository's cache.
  The two names of a configured rename count as one repository.

- An operator's or the controller's stop of a claim whose start is in flight cancels that start
  before it waits for the claim's machine, as a suspension does, unless the stop cannot act: the
  claim is a tree's root, which only its tree's close ends, or the stop is the controller's and the
  operator's suspension holds the claim.
  A stop of the controller's own claim cancels nothing either, because the runtime can refuse to
  release the controller's pod.
  The cut launch's error names the stop (`supervise.ErrStartStopped`), so an outbox start row whose
  launch it cut finishes rather than being retried over the claim the stop retired.
  A stop, suspension, resume or retry of theirs that does wait for a decision in progress logs
  `supervise: this request waits for the decision the claim's machine is making`, naming the
  request and the decision.

- The wait runs inside whatever asked for the launch, and a start row asks from the outbox, on the issue's own lifecycle lane:
  only that issue's later lifecycle rows — its stops, suspensions and later starts
  — wait behind it, while other issues' rows and the issue's own board writes and notices run meanwhile.
  During a GitHub outage the provision fails when its transfer fails; the kubelet then retries
  `workspace-init` up to its three-restart grace, and each relaunch holds the issue's lifecycle
  lane as long again.
  A repository cache that is slow to become ready and a transfer that keeps making progress can
  hold the launch for the provision's whole bound: the fill's 205 minutes (`workspace.FetchBudget`),
  the jj steps' 30 more and the checkout's 60 after that.
  Each launch try is bounded inside the runtime (`sandbox.Runtime.LaunchBound`, `internal/runtime/sandbox/relaunch.go`) at the sum of the try's waits and bounded calls
  — three boot timeouts; the repository cache's waits, five more boot timeouts and the calls of one other ensure of the cache that may hold its turn ahead of the try;
  the launcher wait's backstop of twice the boot timeout plus `sandbox.Runtime.ProvisionBound`;
  the termination grace; and the try's client calls at their 30 s timeout
  — about 6 h 15 min at the defaults for a pod of its roles alone, with one more slot's calls at their 30 s timeout (`tryBound`) for each slot the pod has beyond its roles; a try that reaches it is charged a launch failure and the next try runs, while a try the daemon's own stop ends is still charged nothing.
  Once the launch returns, the boot watchdog re-arms on the claim, bounded by its registration deadline (`worker_boot_timeout_seconds × worker_boot_registration_deadline_intervals`, default 360 s, 6 min):
  under Kubernetes, the deadline carries an added bound of `sandbox.Runtime.ProvisionBound` until the shim's first hello, and from there the daemon re-arms the base deadline alone, the same one a tmux pane runs under throughout.
  A pod that never says hello is retired at the launch's return plus the base deadline plus the bound, armed as one (301 min at the defaults);
  one that says hello and never registers is retired at hello plus the base deadline alone (6 min from the hello);
  and one whose agent registers and never says it is ready is retired at its registration plus the base deadline alone (6 min from the registration, again from a daemon restart that finds it registered), then resumed as the same session one generation later and counted as a launch failure.
  A tmux pane carries no bound to begin with, since it starts the agent at once with no init phase.
  The state and the issue record show the deadline a machine watches a claim's process by as `registrationDeadline` on its claim view (API entry 20261225163406, `claim-registration-view`).
  Beside it, `launchFailures` counts the claim's failed launches since its agent was last ready or the claim was last retried, and `launchFailureLimit` is `launch_failure_limit`, the count at which the claim fails.
  All three are absent while no deadline watches the process the claim records: a launch that waits in the pacing or for its pod's start, and an agent that said it is ready.
  The deadline is the machine's, kept in memory alone, and the daemon shows it only where the stored claim records the process it watches; the count is the stored claim's.
  A caller below that entry is served none of the three.
  Nothing serializes the pods of one tree against each other:
  each issue pod is created as its launch comes, and only the relaunches, suspension, release and orphan deletion of one pod take turns, keyed by its Sandbox's name (`lockPod`);

- `workspace-init` terminated non-zero within its three restart grace retries → **alive** while
  the kubelet retries it with back-off.
  After the fourth failed attempt it is **dead (gone)**, its log tail quoted, and `relaunch`
  replaces the pod outright rather than waiting on its launcher.

- `Pending`, unscheduled (`PodScheduled=False`), for longer than `worker_boot_timeout_seconds` → **dead (gone)**, with the pod's events quoted;
  the boot watchdog's existing path retires it, and the role's stop sends nothing and deletes nothing, since no launcher of a pod before its init containers have run is connected (`Suspend`).
  A pod already scheduled but stuck before any init container starts
  — an image pull or a volume mount that never finishes
  — is not caught here: it stays **alive** under the `Pending` rule below, bounded only by the registration deadline above, the same as any other pod still provisioning;

- the Sandbox's `Ready` condition reports `MultiplePods` or `ReconcilerError` → **unknown**:
  the Sandbox controller itself cannot resolve the pod it owns, so nothing here can either;

- `Pending` otherwise → **alive**;

- `Running`: each role judged by its own launcher connection's state, never the whole pod
  — one role's process exiting is that role's **dead (gone)** alone, and changes nothing for its siblings.
  The `roles` container terminated (its PID 1 exited, `OOMKilled`, an eviction) ends every role of the issue:
  each is **dead (gone)**, its detail naming the container's reason and exit code and quoting that role's own last 20 `<role>: ` lines of the container's log, then the container's last 20 unprefixed lines (`roleLog`, `observe.go`).
  The launcher's memory guard ends one process near the limit so that the container does not end `OOMKilled` ([The memory guard in an issue pod](the-memory-guard-in-an-issue-pod.md#the-memory-guard-in-an-issue-pod)), and it never ends a role's `role-init` or shim, so a role whose command it ended stays **alive** by these rules and is told of the kill on its role topic, while a role whose grown agent it ended is **dead (gone)** by that generation's exit, is told why, and starts again in its own session.
  No status at all for the container → **unknown**.
  A connected launcher reporting a child of the recorded generation for the role is **alive**, even when Kubernetes still shows the container's previous instance terminated for a moment after a restart:
  that one answer is asked first, and it alone outranks the terminated status.
  Otherwise, with no launcher connection for the role → **unknown** (a booting or redialing launcher is not death;
  the boot watchdog decides), its detail adding the container's waiting reason and, once it has restarted, its restart count and its last instance's reason and exit code (`role tester's launcher is
  disconnected; container roles waiting (CrashLoopBackOff: …); container roles restarted 5 times,
  its last instance terminated (Error, exit code 2 at …)`), so one crash-looping `roles` container that holds every role `unknown` says why.
  Otherwise the connected launcher's remaining answers:
  a child of another generation is **dead (not the recorded process)**, a last-reported exit matching the recorded generation is **dead (gone)**, a last exit of another generation is again **dead (not the recorded process)**, and no child ever reported is **dead (gone)**, its detail adding the container's restart count and last instance's reason, which marks the end out of memory when that reason is `OOMKilled`;

- phase `Unknown` → **unknown**;

- the API read failed → **alive** if the pod's stream is registered (live proof), else **unknown**.

`unknown` never marks anything dead by itself.
A graceful stop of a role sends that role's launcher a stop frame for the recorded generation, with the runtime's stop grace (`Suspend`, `internal/runtime/sandbox/sandbox.go`).
The launcher sends SIGTERM to that role's process, and SIGKILL once the stop grace passes (`endGeneration`, `launcher/process.go`).
Where the launcher runs the agent's program itself (a role in `acp_roles`), it kills every process of that agent at once, without the stop grace.
It ends that role's process alone: the issue's other roles run on in the pod, which stays.
Before a new generation of a role starts, the daemon sends the same stop to a launcher still running an earlier generation of it.
Two generations of a role never run side by side (`relaunch`, `internal/runtime/sandbox/relaunch.go`).
That role's next generation runs in the same issue pod, unless that pod is gone or must be replaced first, and works in the working copy its step names: its task's, which that task's other roles share.
Its Secret is `<sandbox>-<role>-boot`, holding its launcher token and gh bundle.
The issue's release, close or pod replacement deletes the issue pod.

A call that never ends leaves the agent alive by these rules, so for a role in `acp_roles` the launcher limits each call.
The limits are `tool_call_limit_seconds` (1 hour), `wait_call_limit_seconds` (4 hours, for a call that waits for a subagent or a job) and `model_call_limit_seconds` (2 hours without an open tool call and without anything new from the model).
A tool call with a longer time limit of its own gets that limit and five minutes more.
At the limit the launcher cancels the turn as a person's stop does, and then starts one new turn in the same conversation, which names the call and the other calls that had no answer.
An agent program that does not end the turn is ended, and the next generation starts that turn.
In one save with the end of the cancelled turn, the launcher writes into its journal what the agent must hear of the call: a message of its own, with the ID `cancelled-call/<turn>`, which belongs to that conversation.
The prompt of the new turn begins with this message, and a client that follows the conversation sees that the launcher wrote it.
It is a message like any other: it is unread until the model has answered a request that had it, whatever happens to the turns, the launcher or the agent program, and also while the agent is in another conversation.
When the program did not take the prompt of the new turn, the next prompt of the launcher's own begins with the message.
When a person's message or something else starts the next turn, the message goes into that turn, behind its prompt.
A program that takes no message during a turn gets it in a turn of its own after that one.
Once the conversation shows the message, no later prompt repeats it.
Only a compaction that comes before the model has read it makes the launcher send it again.
The message starts that one new turn by itself.
After a person's stop, a refusal of the model, a full context or a new turn that failed for good, it starts no other one, and waits for the next turn.
A person's stop of the turn with the call counts more than the cancel, also when it comes after it: then there is no message and no new turn.
A background job that the cancel ended, such as a subagent of Codex, is named before the next prompt, also when the program tells of its end only after the new turn began.
The launcher does this by itself, so it also works while the daemon is down.
The end of the cancelled turn names the call, and for an agent other than the architect the daemon then queues one `message-refused` notice for the issue's architect.
When the call still gets its answer before the cancel takes effect and the turn completes, there is no new turn and no notice.
Nobody is told of a call of the architect or of the controller.
An agent that runs already gets changed limits with its next start.

A role that dies mid-task, a phase worker or an architect, is relaunched by the daemon itself.
It starts again as the same agent one generation later, on the session it recorded.
Its process dies when it exits, when the `roles` container ends, or when the pod is deleted.
The relaunch starts only that role, through its launcher in the issue's one pod.
It keeps the pod, unless the pod cannot run the role, such as one whose init container failed or that is gone.
Replacing a live pod ends every role still running in it, and the daemon resumes each of them without charging a launch failure.
A phase worker gets its dead turn's task again, behind a sentence saying what the relaunch ended, or its phase's task where it held none.
An architect, a root's or a child's, is sent its catch-up at its ready.
A daemon restart ends no role's turn: a role it restored working stays working until its turn ends on the worker stream, live or in the shim's replay after its hello, or its process ends, and a pending task whose stored confirmation records no result of its prompt, or that the restarted daemon confirms on the agent's word that it is in a turn, waits for the task's own result, and goes out again if none comes within `worker_rpc_timeout_seconds` after that turn's end as the daemon sees it, which is the hello for a claim whose turn ended while the daemon was down (the same two lines as after a refused claim write, with `event=daemon restart` or `event=restart question`).
The death is seen twice over: at once, when the role's connection to the worker stream closes and the daemon's one reconnect (`connect` awaiting a fresh registration for `worker_rpc_timeout_seconds`) finds none;
and, for a death the stream never reported, on the next resync tick, which probes every located, ready-confirmed worker claim with the rules above.
Either judgement is a probe's, never the closed stream by itself — a daemon restart closes every stream while the agents run on — and when a probe says the process is gone the daemon reads that session's registration from the Envoy listener (`GET /v1/registry/<the session the claim registered>?include=unresponsive&view=registration`) and then sends `DELETE /v1/sessions/<that session>?if_not_registered_after=<the moment that probe judged, in unix milliseconds>&client_instance_id=<the client instance that read named>`.
`view=registration` is the registration-only answer: the session bucket's own entry, with neither the role claims nor the session's interest record joined to it, so a claims view still refilling and an interest record this build cannot decode — neither of which the stop uses — cannot refuse the read and leave the dead session's claims standing.
`include=unresponsive` rides with it for a listener that predates the selector, which answers the full row instead, and that row carries no `client_instance_id`, so against such a listener the stop rests on the moment alone: deploy the listener before the daemon.
That clean stop deletes the session's record, so the listener reads the session `gone` at once, and the issue claims it held become another agent's to take at once (dispatch://INFRA-392).
Without it, the session of an Oh My Pi process that died or was stopped reads `live` until its record expires, since the session bucket's maximum age, 5 minutes by default, equals the live window.
Where `ENVOY_SESSION_MAX_AGE` keeps the record past the live window, that session reads `unresponsive` instead until the gone horizon, an hour by default, and there the stop also has the role reaper release the role claim the session held at its next pass instead of an hour later, and the issue claims become another agent's at once instead of 20 minutes after the session last registered.
The reaper frees that claim once nobody has answered for it inside the live window and its holder's session is gone, which holds for a claim naming the process that held it and one that names none alike (dispatch://INFRA-783, which left that rule as it was).
A daemon that stops a live process during a [project release](releasing-a-projects-pods.md#releasing-a-projects-pods), a left pod's Close or a tree root's own exit sends the same read and delete after the runtime confirms that process ended (`supervise.Deps.SessionGone`).
Its moment is when that stop returned, and both runtimes answer that stop only once the process has ended, so on clocks that agree the process's last heartbeat is stamped before that moment.
A stop the runtime refused sends nothing, because that process may still be running, and a delete then would take a live session's registration away until its next heartbeat.
Nothing is sent either for a claim that records a session it does not hold, or when the store does not answer whether the claim holds it (`supervise`'s `sessionGone`): another claim's live process can hold the registration under that id, and the delete would take it away.
Between the end of that process and the arrival of its stop the listener still reads the session `live`, so a direct send or a role publish in that time goes to the session's consumer.
The listener does not acknowledge such a message at once: it holds it in the stream for 9 seconds (`consumerCopyHold`, `packages/envoy/cmd/listener/consumer_hold.go`) and then reads how far the session's consumer has acknowledged, or, once the stop has deleted that consumer, the floor its delete recorded.
A message the consumer took ends with no wake; one it did not take gets the session's agent wake, keyed on the message's own dedupe key, whether the stop landed during the hold or not.
Only a listener whose NATS user may read session consumers holds and reads: the listener beside envoy-dispatch (`natsgrant.Dispatch`) acknowledges such a message and decides a message to a gone session without that read, as before.
The daemon applies the wake as any agent wake: it marks a live claim for the message.
A message starts again no agent whose session ended ([A message to a role no live session holds](a-message-to-a-role-no-live-session-holds.md#a-message-to-a-role-no-live-session-holds)), but for two cases, each a tree root's architect.
In a tree that runs, a message published to its role topic, a message to its session or on a topic it follows, and a notice the daemon holds for it start that architect again in the session it kept, whatever ended the session, its own exit among them, but for a project release (below) (`sessionWake`, `internal/workflow/wake.go`; `wakeRootForNotice`, `internal/daemon/notice_exceptions.go`).
After a close, a message to its role starts the architect the close stopped while its tree takes the wake of a retro's finding (`retroWake`, `internal/workflow/retro.go`).
No wake starts again an agent that a project release stopped, except a closed tree's root architect while its tree takes a retro's wake (`retroWake`, `internal/workflow/retro.go`): a message to its role queues that wake's start, which a release still running holds until it finishes, and the daemon's next boot writes no second start of it.
Every other agent a project release stopped is started again only by the read of the task roster that the release's finish asks for, where its task is owed, or by the daemon's next boot.
After its stop, an Envoy direct message to that session is stored for the stopped session, and a person's targeted Dispatch message to it is recorded `queued`: the listener stores it, or Dispatch publishes it on the session's agent subject itself when no store of the listener's holds the session.
The session reads either message if the claim is resumed within the stream's 72 hours.
The delete names the ended process's own registration rather than a moment alone, because the claim can be relaunched under the same session id, after a death by the very decision that asks for the stop and after a stop by a later wake, a start or, for a claim a project release stopped, the next boot's start, of the agent the claim records (a start that names another agent than the one the claim records leaves the session behind and starts one of its own):
the listener deletes only while the stored entry carries that client instance id, or none, and was last written at or before that moment, under the same compare-and-swap it deletes at a read revision with, so a stop that lands after the relaunch has registered is refused there — `200 {"deleted":false,"reason":…}`, which the daemon logs as the registration it kept, with the listener's own reason — rather than taking a working session's registration away.
Each condition is there to make the other's weakness bearable, and the listener keeps the entry whenever either refuses it (dispatch://INFRA-2064).
A registration's `UpdatedAt` is stamped by the listener's own clock at every write, not by the registering process, so on clocks that agree the dead pane's last heartbeat is stamped before the probe; a stop dated earlier than the probe's own moment reads that heartbeat as a registration written since and refuses the stop that is owed, and carrying the probe's moment undated is what deletes it.
The instance id, minted once per client process, is what makes carrying it undated safe: where the read answered the dead process's own entry, a relaunch's registration is refused by its own identity whatever the two clocks say.
Where the read was answered so late that the entry it handed back was already the successor's, the id names that successor and only the moment keeps the registration.
The read and the delete share one 5-second bound, so a stop the listener does not answer is abandoned rather than left in flight, and a read it does not answer sends no delete at all: such a read leaves unknown whether the entry names a client process, and a delete sent then would rest on the moment alone for an entry that may name one, while an entry the listener answers with no instance id is deleted on the moment alone, since no other delete is possible for it.
A listener that refuses the stop or cannot be reached costs nothing but that promptness, and the daemon logs it.
Each death counts one `launchFailures`, so a role whose process keeps dying before its `/worker/ready` reaches `worker-died` at `MAX_LAUNCH_FAILURES` exactly like a boot that never confirms; a confirmed ready resets the count.
A finished worker whose process dies while idle
— no longer its issue's active phase, nothing queued for it
— is relaunched too, on the session it recorded (`relaunchAfterFailure` in `internal/supervise/budgets.go`): with no task pending and no turn open, its death is not counted as a death with work outstanding (`chargeDeath`), only as the one launch failure every death counts.
To exercise this on a kind cluster, crash a process from the node rather than stopping a role gracefully (a graceful stop lets the shim shut OMP down cleanly).
The issue pod's one container is `roles` (`runtime.IssuePodContainer`): `node=$(kind get nodes --name <cluster>)`, `cid=$(docker exec "$node" crictl ps -q --name roles --label io.kubernetes.pod.name=<pod>)`, `pid=$(docker exec "$node" crictl inspect --output go-template --template '{{.info.pid}}' "$cid")`, `docker exec "$node" kill -9 "$pid"` — a `kill -9 1` from inside the pod's own pid namespace is dropped by the kernel.
That pid is the container's PID 1, the pod's launcher, so its death ends every role of the issue, and the daemon relaunches each of them.
Expect, for each role, the daemon's warning `supervise: process died`, with the dead process's `incarnation`, the `observed` kind, its `detail` and `chargedBefore` (`Machine.died`, `internal/supervise/machine.go`), then, within seconds, `supervise: launched` with the claim's `generation`, the new `incarnation`, `resumed=true` and `resumedBy=file`, since the relaunch resumes the session file it recorded.
