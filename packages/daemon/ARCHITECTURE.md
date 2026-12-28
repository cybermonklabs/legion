# Legion daemon architecture

`packages/daemon` is the Go module `github.com/sjawhar/legion/daemon`: the Legion daemon and the `legion` CLI.
The daemon is Legion's deterministic half: it hears Dispatch and GitHub events through Envoy, decides each issue's phase, supervises the agents, and holds the issue record and the credentials.
Agents call its API through the Legion integration of their host: Oh My Pi, Claude Code, or Codex.
Only a Codex implementer's bound parent thread can act on the daemon claim through its Legion tool.
`docs/site/src/content/docs/legion/concepts.md` describes the workflow as people see it.

## Shape

A fact passes through one pipeline:

- An Envoy delivery, an API write or a supervision event becomes a fact in `internal/intake`.

- The fact's handlers decide what it does to the records; among them are the workflow (`internal/workflow`, with its core in `internal/core`), admission (`internal/admit`) and the blocker mirror (`internal/blockers`).

- Supervision (`internal/supervise`) starts, watches and stops the agents the record calls for, through a runtime (tmux or Agent Sandbox) and each agent's `legion worker-shim`, which dials the daemon's worker stream.
  The Codex bridge starts or resumes the claim's exact native thread over a private Unix socket, shared with Codex Envoy's queued delivery path.
  A claim-wide lock stays held by the bridge and native app server until both stop.
  After interrupted registration, the bridge can resume the recorded thread or retry an empty home.
  It saves an interrupted first rollout write outside the sessions directory before retrying.
  Codex shell tools use a Linux sandbox that masks the bridge's authority socket, the role's private capability, the gateway token, and the retained phase receipts.
  The parent role service and model provider read their credentials outside that shell sandbox.
  Managed working-copy preparation, handoff snapshots, and update head reads start through the runtime's Legion executable.
  The same native filesystem restrictions apply to each process and its descendants.
  A Codex implementation turn ends independently of the phase, which advances only through the daemon's existing handoff route.
  The bridge waits for the phase lifecycle's acknowledgment of each event.
  A failed write, a missing acknowledgment or a lifecycle exit ends the bridge after bounded settlement of any current prompt, so the worker can resume the same native thread.
  The bridge's error output carries the lifecycle's, whose last line names the cause of an exit.
  Queued turns report numbered provider outcomes through the claim API.
  The supervisor orders them with direct prompt results from the shim and defers wait-expiry or design news while the exact retired assignment can still be restored.
  Wait news names an exact wait.
  An update-ask delivery leaves that wait standing only when the daemon recognizes the claim's issued key, including its once-forwarded form.
  When the native app server reports managed input in the parent turn, the bridge reads the role's published `wait-declaration-sequence` file and records the sequence in the consumption receipt before forwarding the input to the lifecycle.
  A hook context reaches wait news only after the installed synchronous hook succeeds in the parent turn and the lifecycle matches the reserved inbox receipt by digest.

- Clients carry the daemon's own writes out to other services, among them Dispatch, the Envoy listener and GitHub.

## Invariants

- A delivered event's fact that intake applies goes through `intake.ApplyFact`, which commits the event's processed mark, and what the fact changes or keeps, in one transaction before the message is acknowledged: delivery is at-least-once and unordered across topics.
  A first-seen fact that is unspent, or a refused production-check report, leaves no mark, so a later delivery is judged again.

- Facts still apply one at a time: admission can write records of a different tree.
  The runner takes the pool's fact gate before it borrows a connection.
  It takes the exclusive project barrier after the transaction's opening batch, which establishes the transaction's identity and reads the leader epoch under the leader gate's shared key.
  The exclusive barrier also takes the older database-wide lock, so daemons of different releases still exclude each other during an upgrade.

- `internal/issuelock` is taken before the project barrier every fact applies under (`internal/treelock`, through `store.TransactScoped`) and never while that barrier is held: an acceptance holds its issue's lock while its fact waits for the barrier.

- One daemon is meant to serve a project: one Deployment replica, `internal/registry` on a state directory, `store.ProjectLock` on a database.
  `store.ProjectLock` is a session's advisory lock, so once the first daemon's session ends a second daemon can take it while the first still runs.
  A second daemon on one state directory stops at `statelock.Acquire`, which takes that directory's lock file, and the worker-stream listener refuses a socket another listener still answers on.
  `internal/issuelock` locks only within one process, so it does not hold two daemons apart.
  After the hold and the migrations, each boot takes its project's next leader epoch (`pg.Pool.TakeEpoch`), and each write's opening batch reads it under the gate's shared key: a write of an older epoch commits nothing, and its daemon exits with status 1.
  Only the migrations, the epoch take and the claim index build write without that gate.
  A write on any other connection that skips the gate still commits, with no error, after a newer boot has taken the epoch, so a change that opens such a connection gives its reason in its pull request (`internal/platform/pg/gatewalk` holds the list).

- The daemon's Postgres tables are its alone, and its schema is embedded and forward-only, so it migrates with nothing but itself.
  It brings the schema forward before it serves, and builds the indexes of `claims` in `store`'s `claimIndexes` beside the serving API rather than in a migration (`store.Store.BuildClaimIndexes`): a migration runs before the daemon serves, where an index build would stop every claim write while it reads the table.
  That holds for each migration after the base of `store`'s guard (`TestEveryMigrationAfterTheBaseLeavesTheIndexesOfClaimsAlone`); some migrations in the base build indexes of `claims`, `20261205105245_claims_reads` among them.
  The newest of them, `20261211045931_issues_lingering_roots`, builds `claims_issue_lifecycle`: claim writes wait for it within the migration step's own bound, and an operator may build it beforehand with `create index concurrently`, which the migration then skips.

- The rules of `internal/classify` are pure functions.

- One state machine per role claim (`internal/supervise`) is the only place process facts, agent facts, timers and API requests meet.
  It holds its lock through each runtime call, so an event during a relaunch meets the claim the relaunch left.
  It reads no configuration and knows no runtime's implementation; a runtime reports process facts only.

- Every start of a step an agent holds (any step but a merge or a step the owner does), a re-admitted tree's promoted worker included, waits until the step's logical agent and its actual claim are free, so a phase worker's agent does one step at a time.

- `internal/claim` imports no Legion package but `fault` and Envoy's `listenerwire`, whose generated `LegionProjectToken` turns a project key into a claim's project token, and `internal/paneuser` only small helpers: many packages name claims and the pane user, and declaring either in one of them would make it the root of the rest.

- `internal/stateevent` holds the state event shape, since `record`'s tests import `store`, so `store` cannot import `record`.

- Under `runtime.tmux.pane_user`, each pane's own command starts its shim as the pane user, and every act the daemon may no longer make in its own process crosses to the pane user through one bounded protocol: `paneuser.Switch` runs `sudo -n -E -H -u <pane user> -- <legion> worker-shim host <op>`, and each op and each answer line has a bound.
  Both run under the one sudo rule the operator writes, which admits `<legion> worker-shim` and nothing else; the daemon never installs it.
  Without a pane user, a pane reads every key the daemon reads.

- The daemon shares repository visibility reads across its project: a role's leak guard asks the daemon's API with its launch's boot token and generation, and the daemon answers only for a repository it serves, since its App can see repositories a role's App cannot.
  A public answer the daemon shares lasts one hour, and a private or internal one, in the daemon's keep or the guard's own, at most two minutes from the GitHub read.
  The leak guard falls back to its own reads when the daemon gives no answer, and its fresh reads bypass both its own kept answers and the daemon's.

- Go is the source of truth of the API: `packages/contracts/src/legion-api.ts` mirrors `internal/api`, and its golden fixture holds the two together.
  A contract entry can hold a key or value it adds to the state back from a caller below that entry, so an older caller reads the shape it knows.
  The state word of an operator claim answer, and whether it holds `inTurn`, follow only the contract its request states: a request that states none, or an invalid one, is answered the stored state and no `inTurn`, as before the claim words, because a `legion claims` of that time states none and refuses a key it does not know.
  The current `legion` states its own contract on every request to an operator route, so it is answered the claim word and `inTurn`, the form the mirror declares.

- The daemon imports Envoy packages only from outside Envoy's `internal/`, which Go bars to another module.

- The daemon reads the typed blocks of a stored Dispatch document only from Dispatch's own reads of them, the version read with its blocks (`dispatch.Client.VersionBlocks`), the changes read (`ArtifactChanges`) and the results read (`IssueResults`), never by parsing the document's Markdown.
  The daemon and Dispatch deploy apart, so Dispatch's build can be newer than the daemon's, and a Markdown reader older than the Dispatch that wrote a version drops each block it cannot read and reports nothing.

- The daemon declares its contract number to Dispatch on each request it sends (`dispatch.New`), at boot and every 5 minutes after, paused or idle (`declareContract`), with the boot's credential.
  Dispatch's server reads no `Legion-Daemon-Contract` header and records no daemon's contract, so no Dispatch read is gated on the declaration.
  The period is a fixed constant of the build.

## Decisions

### The workflow

- The daemon alone starts phase workers, and an architect hands code, tests, reviews and merges to them rather than starting their processes itself; phase state lives in the daemon's record, not in GitHub or Dispatch labels.

- A worker asks for a phase move through `handoff_complete` or `request_backward_move`.
  An architect moves phases through its operations, among them `sign_off`, `release_children`, `rerun_child`, `close_root` and, from accepting, `request_backward_move`; so do a person's Dispatch status write and the controller's `set_status`, and the workflow acts on GitHub's review and merge events.

- The daemon sets back a session's Dispatch status write on a running root, and a tree session's write on its issue apart from an owning architect's narrow exceptions on a child (`sessionStatusWrite`, `internal/workflow/engine_dispatch.go`).
  A controller may park merged verification and resume it without dropping checks.
  Neither a session nor a controller can close it with a status write.
  A person's manual close does not record a check pass.

- Only an architect grant may `release_children`, `rerun_child`, `sign_off` or `close_root`; the first two reach only issues below that architect's own.

- Legion admits a root, or an orphan as a root of its own, only when it carries the `legion` label, so it can share a Dispatch project with people and other agents; a child runs under its tree without the label.
  Under the main admission rule, P0 issues hold slots outside `admission_cap`, under a bound of their own where `admission_p0_bound` sets one.

- The design gate is the tree root's, and decisions are nodes of the spec.
  A closed gate holds a merger's start; closing it over a merger already running sends a notice and moves no phase.
  The daemon publishes each unfinished issue's tree gate state to Dispatch, an unknown state when its tree root is unavailable, and retries the publication through the outbox, except where Dispatch answers that it has no such issue (`permanentRefusal` in `internal/daemon/outbox.go`).

- Handoffs are Dispatch records, not commits, so the branch carries only work.
  A worker's `handoff_complete` carries its report, and the completion route writes the record itself, under the session the claim registered and keyed by the completion, before it applies the fact:
  a retry after a lost answer advances nothing twice, and a retry with another report of a completion the workflow took is refused.

- The plan is the document of the issue that `register_plan` names, or else the project's default steps, as `selectFirstPlan` in `internal/workflow/plan_task_work.go` chooses.
  It may hold several tasks, but one task needs every other task, directly or through the tasks it needs, and only that task's work merges.
  Legion refuses a task that names an owner or is a part of another task, so it starts no sub-owner.
  A built-in tester, reviewer or acceptance step follows the implementer that opens its pull request.
  A custom check can omit implementation when it reads one input and does not merge the issue's work.
  A plan may omit testing and review steps.
  When a plan has them, in a run that records attestations, the engine uses the stored step type to decide which steps attest.
  The owner's sign-off does not attest.

- The tasks of an issue each keep their own state, and independent tasks run at the same time.
  The issue's phase sums up where its tasks stand rather than naming one task its only work.
  For a task with implementation, the implementation brief can name the input revisions, the heads the daemon records for the task's inputs.
  The implementer prepares the branch on origin where the brief asks it to, and merges what the brief asks it to merge.
  A custom check without implementation reads its pinned input in the issue's working copy without preparing a task branch.
  In a run that records attestations, an input's own last pass lets a dependent task start but does not make the input done.
  In a task without implementation, in a run that records attestations, each testing or review step records the input commits it reads.
  In a task with implementation, those steps attest only that task's own work.
  A failed attestation sends back only the work it names that has not reached its protected base.
  For delivered work, the daemon keeps the failed verdict and report and records an issue defect instead.
  If a step has already ended, its late failure of delivered work does not send the reporting task back either.
  The separate `task_attestation_read` outbox row checks which input revisions the head of the task's last pass contains.
  It makes no GitHub writes.
  A failure of an input already reworking the head the attester read does not restart the input.
  The worker of its last implementation step gets the report in an Envoy message, and the report stays with that step's task text for the same head even if the input moves back again.

- A task's branch is given under a lock on its generation's task rows:
  one task takes the issue's branch, and each other task a branch named for its slug.
  A generation never gives one name twice.
  The one exception keeps a plan of one task on the issue's branch:
  while every name the generation gave went to the sole task of a plan of one, a later version that again holds one task gives that task the issue's branch.
  Assigning a branch name does not create the branch.
  The default pull request base is the issue's default branch, but the implementation handoff does not refuse another base.

- A later version that removes a task with implementation work is refused whatever the task's state, but done or left.
  Implementation work is a task's own branch, pull request or run, including unmerged work that the record still attributes to that task from an earlier run.
  Removing that work needs the owner's recorded disposition of it, which this release cannot take, and a removal without one would leave nothing of what became of the work.

- A step run's task, place and start count are fixed when the run is recorded, and so is its role; the run holds its own claim, entry, task text and pull request.
  A late report that names its entry keeps the run it was for, and an answer about a run reads that run.

- A review-App review decides its round only where the daemon's record of its submission names it under the reviewer's claim and session (`submit_review`, table `submitted_reviews`), at the head the record held when it posted the review, since GitHub rewrites a review's `commit_id`.
  The daemon writes the rules of that submission into each task and held message of the reviewer, under the project's `review_on_github` (`reviewround.Contract`), so a repository role file in `mode: replace` cannot drop them.
  The daemon ends the review's body with a Legion footer, `<!-- legion: {"session":…,"phase":"review","head":…,"entry":"…"} -->`, for readers outside Legion, and decides no round from a footer; the footer names the entry only where the reviewer's claim serves one when it submits.

- A review whose submission reached the daemon (`recorded_at`) before the reviewer's entry was first raised decides nothing, whatever entry its record names and whatever time GitHub gives it: a submission can still be queued, in flight or half read when its task enters reviewing again.
  One that reached it after that raise decides, whichever entry it names, since a carried reviewer can submit before its claim serves the new entry.
  A step started again within its entry, as a relaunch on another role profile starts it, raises nothing.
  `recorded_at` moves to a retry's time only where no earlier post can have landed (`attempted_at` is null).

- A CI settlement relays conclusions to the workers and moves no issue's phase.
  A settlement's check runs are ordered by each name's greatest accepted check-run id, never by timestamps; commit statuses, which carry no id, by `created_at` within each context.

- The daemon submits no pull request merge and changes no merge setting: the merger merges its issue's pull requests at the head it read, under the repository's own rules.
  The merging agent can close the issue's other open pull requests that its merge made obsolete, and reports the closes it makes.
  The daemon neither closes those pull requests nor posts an automatic close comment.
  A merger report can lead the daemon to read GitHub, and is not merge evidence on its own.
  The read and GitHub's delivery apply the same merge fact.
  The controller's existing wake names overdue merge tasks from the daemon's record, so the controller can ask the merger to check GitHub when neither delivery arrived.

### The pure cores and their runner

- `internal/core` holds the pure cores, the workflow core (`core/workflow`) and the composed step (`core/daemon`): a step reads no clock, database, network or random source and starts no goroutine, and the packages under `internal/core` import no other package of this repository, so tests can exercise each step as a function of its state and event.
  Test files are outside that rule, and so is the test helper `core/agentsession/leancopy/leanlink`, which imports `internal/testwait`.

- `internal/corerun` is the one runner of the cores and holds no core's rules: it applies each event under its subject's lock, commits the next state with the effects in one transaction and delivers the obligation points, through the one `corerun.Core` interface a core's adapter implements.

- `internal/corerun/workflowcore` is the workflow core's adapter: it loads an issue's state from the daemon's tables, writes back what a step changes, and reaches the engine through an interface of its own (`Engine`), the port.
  Imports run one way: the adapter imports neither `internal/workflow` nor `internal/daemon`, and `internal/workflow` imports no adapter but takes its door to the core as an argument of `workflow.New` (`workflow.CoreDoor`), which the daemon builds over its runner and a test over `internal/workflow/workflowtest`.

- The composed step (`core/daemon`) gives each event to the core that owns it and holds the one table of obligations, `core_obligation_tables`, that every core opens, closes and withdraws through `core.Open`, `core.Close` and `core.Moot`: the table keeps each obligation's identity, owner and creation time, and a declared wait's deadline.
  An obligation has no work point, alert or outage, and time alone tells no one of it (INFRA-6532 spec R7).

- The one point the table asks is the deadline an agent gives its own declared wait (`core.Open`'s `Until`): an outbox row of kind `core_point` on a lane of its own (`record.LaneCorePoint`), due at that runner time on the core's clock, whose event the composed step gives as a wake to the core that holds the wait and to no one else.

- A root's goal check is a timed outbox row of its own (`goal_check_due`), not an obligation of the composed step, because a wake owes no work and has no deadline, alert or outage.

### Agents, workspaces and pods

- A claim keeps its session across restarts.
  Supervision records that a role took its delivery before it asks admission to run another pass.
  On a normal stop, supervision waits for this work before the daemon closes the store.
  Work that is still in flight at the shutdown's drain deadline is cancelled.
  `noticeArchitect` in `internal/daemon/notice_routing.go` chooses the claim a notice goes to; catch-ups and owner-step notices stay with the issue's own architect, in order across a relaunch.

- `worker_silence_minutes` makes the daemon send the silent agent no task.
  An agent between turns with no task gets its task through its plugin, which asks the daemon for it (`POST /legion/v1/claims/task`), and the daemon answers from its record: the task delivery the claim holds, the phase's resume task, or the owner step of an acceptance its architect owes.
  So a phase worker's task names as its floor the plugin contract that asks; a session registered below that floor is never sent the task and does not fall back to the older plugin: the daemon relaunches it onto its own plugin, whose ready gets the task, and a session no relaunch can move (a Claude Code worker under Kubernetes runs its image's plugin) keeps the task owed.
  At boot, a live claim below the floor that owes its step and runs no turn is given its recorded task with the floor the same way.
  The floor refuses no registration: the task alone waits for a process on a plugin that meets its floor, and the stale-plugin rule still refuses, as before, the registration of a session whose launch installs a plugin other than the daemon's.
  An `owner-step` notice is an Envoy notice and carries no floor.
  `worker_silence_minutes` bounds only the controller tick's `silent` list and the stalled-tree measure; `worker_background_hours` bounds only the tick's naming of a worker whose own background work runs on.

- A phase worker may declare a wait, only on its own current run, up to 24 hours from when the daemon records it; a wake time that has passed is due at once.
  The daemon checks the claim's own session and secret, and records nothing for an invalid text, time, session or run.
  While the wait stands, the daemon's owed answer names it, so the session's phase reminder sends no ordinary reminder and asks for no task (`packages/pi-shared/ARCHITECTURE.md`), and the daemon answers no task to the plugin's ask before the wait's time.
  The wait survives a restart of the same session and a pod update.
  News that reaches the session, by its own report or by a delivery, message, followed topic or CI result, new work, its wake time, a later declaration or a fresh session ends it, and so does whatever ends the phase step it waits in: the run's end or completion, a hold or stop of its task, a new generation, the issue leaving the workflow or its tree closing.
  The daemon records the unfinished `blocked_by` dependencies at declaration.
  When none of those dependencies still blocks this generation, the daemon ends the wait and wakes the worker through the same path as the deadline.
  The decision uses the Dispatch mirror, not the worker's free-text reason for waiting.
  The controller tick refreshes blocker status for each waiting worker, even when another task keeps working, the issue has no slot or the worker runs a retro after close.
  With `blocker_merge_ends_wait`, the daemon retains each confirmed delivery for the waiting issue's generation.
  Every planned merge must reach its default branch.
  A plan with no merges needs the blocker to close.
  A project pause defers this wake until settlement after the pause.
  The wait of an open retro of no phase of the issue's current run, beside the merge or after the close, belongs to its own retro run: that run's end, a new generation or a fresh session ends it, never the merge, the close, its tree's linger or a hold of its task at the merge, and it holds neither the merge nor the close.
  A pod-update message is no news.
  Each delayed end checks the declaration's id, so it never ends a later declaration.
  The lifecycle outbox delivers the time wake under tmux and Kubernetes alike.
  State, issue records and the CLI show each standing wait.
  A declared wait belongs to one run.
  The issue releases its admission slot only when every step that takes work has a standing wait.
  Otherwise, releasing the slot would hold starts for tasks that are not waiting.
  A release for declared waits writes its time on each of them, and that time on any run of the issue's current generation lets the slot come back without a free one.

- The roles of a prepared task share its branch's working copy.
  The reviewer reads the head and base recorded at launch, not the working copy's moving head.
  The built-in reviewer uses an active assignment from its tree's architect (`assign_review`) in preference to its task's pull request, even if the latter is open.
  The assignment is active only while the issue's generation, its tree's run, and its own pull request still match the assignment's basis.
  When the reviewer names a pull request, a matching active assignment can supply the head.
  An unnamed submission still targets the task's own pull request.
  A confirmed submission clears the exact matching assignment in the transaction that records or reads back the review.
  Returning an identical confirmed review also fulfills an assignment of the same pull request at the same head, without another post.
  To replace an unfinished side review, assign the pull request of the task the reviewer serves.
  When `submit_review` completes that replacement, subsequent launches read the task's pull request at its current head.
  An issue can record or link an assigned pull request without changing the assignment.
  The launch reads that choice in one snapshot, so the head that fences delivery is the head it reviews.
  An assigned pull request GitHub answers at another head holds the launch, charged nothing, until the architect's next assignment or three hours and five minutes from the launch, five minutes past the longest Envoy keeps a role message for an absent holder;
  then the attempt is charged, and the attempt that spends the launch budget fails the claim under the cause `assigned_head_moved`.
  Recording an assignment retries a reviewer failed under that cause and no other failed reviewer, so repeated assignments cannot restart a crash-looping one.

- The issue's working copy and every task's working copy share one clone of the repository; a task's working copy is a jj workspace of that clone.
  Every role gets the issue's working copy as `LEGION_WORKSPACE`, and a step finds its own from its task's branch:
  the issue's working copy for the issue's branch, and a sibling named for the branch for any other.
  In a virtual pod, secondary tasks' working copies live on the issue volume and the issue's working copy uses the virtual path.
  The daemon's delivery of a task changes no working copy.
  Before delivery, a launch can provision the issue's working copy: on tmux the daemon does (`provisionIn` in `internal/daemon/outbox.go`), and under Kubernetes the pod's `workspace-init` does.
  A replacement issue pod restores the working copy of each running task with a branch on origin before its role starts.
  The daemon queues no standalone issue-branch creation or reset.
  The implementer can run `legion working-copy --branch <branch> --from <revision>` in its own turn to prepare its branch and print the working copy's directory.
  The command creates a missing branch on origin at that revision, or at the head of origin's default branch if `--from` is omitted.
  A next change's implementer on the issue's branch can get `legion working-copy --branch <branch> --base <base> --merged-head <commit>`.
  The commit is the merged pull request's final head, not the merge or squash commit.
  The command resets an existing branch only if its tip is the merged head or one of its ancestors.
  It refuses to move a working copy that reaches work at risk, as `leftBehindRevset` in `internal/workspace/work.go` counts it (`leftBehind` in `internal/workspace/start_at_branch.go`).
  The command reports branch creation and reset failures to the agent.
  The issue record and `legion state` show no branch refusal.
  One task's checkout does not hold the clone's lock while it writes files.
  Removing a task from a plan does not remove its working copy.
  On tmux, issue-wide removal still removes the task working copies before the issue's own, in the daemon's process without a pane user or in the pane user's bounded helper.

- A launch can warm the workspace's codegraph index (`internal/workspace/codegraph.go`), and the pod's role prompt tells a session never to build it (`internal/prompts/roles/pod.md`).

- Under Kubernetes, one pod per issue runs every role in one container under one memory limit, in gVisor or a GKE Sandbox microVM; near the limit, a gVisor pod's launcher kills the processes `internal/memoryguard` chooses.
  A pod's home goes with the pod; each role's `/tmp` and `/var/tmp` are on the pod's volume.
  Where the pod's launcher runs watchman as jj's file monitor for the issue's workspace, it runs it for the pod's life, in namespaces that cover every directory a role's namespace covers: any client of watchman's socket can have it run a command, and every role reaches the socket.

- A fresh clone checks that every object its refs reach is there, or takes the repository cache's check of exactly the history it received in place of its own.
  The cache checks that history in a repository of exactly the files its `/tar` streams, once for each snapshot, and names the snapshot's digest on each `/tar` of it; a pod skips its own `git fsck` only where its clone holds that digest's refs, packs and indexes and no other ref.
  This trusts the cache no further than the pod already does, since the pod takes the cache's indexes to name every object it reads.

- A tmux pane's worker shim adopts its detached descendants and stops them before it reports the session ended.
  Under Kubernetes the role's process namespace or the launcher's role-specific user namespace provides the same boundary, without deleting the shared pod.
  Stopping a run does not save the working copy or change its pull request's place in the merge queue.

- First admission fixes whether an issue uses the exact-issue Codex opt-in.
  Later selection changes cannot switch an admitted issue's implementer backend.
  A selection conflict holds restart and ends the round over a confirmed live pod while keeping that pod.
  If the original pod is gone, terminal or terminating, the owning daemon queues the report of its work before ending the round.
  A terminal or terminating pod can still have a bound scratch disk.
  An unread pod status or a failed report write keeps the round open.
  The first scoped role launch fixes ownership of the retained volume.
  An incompatible storage class or size blocks recovery while that disk remains retained.
  If a replacement detects this mismatch before taking the pod, the update round ends and frees its slot for other issues.
  Automatic updates wait for compatible storage before opening another round.
  Cleanup of an old tree preserves the scoped disk when the issue has another live home.
  Task text follows the receiving pod's recorded checkout.
  For a scoped issue, the daemon waits for the ready owner's verified checkout before saving the first acceptance notice.
  Before displacing a live pod that needs a new clone, the daemon checks the destination repository cache.
  This includes replacement for a changed worker stream and relabelling a carried issue for its new tree.
  A role that needs a different checkout waits for that pod's update round before it starts.

- No pod is released for idle time.
  How a pod and its disk end: [The disk dies with its pod](../../docs/kubernetes/the-disk-dies-with-its-pod.md).
  Ordinary workflow teardown deletes the pod of a child that left the workflow after its roles stop and no retro or production check keeps it, without reading its workspace.
  While its tree runs on, a separate cleanup pass for such a pod found still standing closes it only after a workspace read finds no unpushed work, or when no path can read its disk and a recorded confirmation permits its workspace to go.
  Both paths delete the pod and its volume, so durable work belongs in pushed commits or Dispatch.
  Worker launches, prompts, ends, accepted role notices and send-back prompts go through the outbox's worker lane to `notifications.legion.<token>.worker`, separate from the state lane.
  A prompt's result that the store did not take can stay with the claim's machine, and a rebuild of the machine keeps it.
  The machine writes it only once the decision on that prompt's acknowledgement or refusal has run: in the same transaction as a later delivery write, which records the prompt's outcome, or alone at the end of a decision that makes no delivery write once the row holds the machine's state.
  The worker lane's five-minute tick also asks each machine to write its owed results that way, so an idle machine writes one within minutes of the store's recovery.
  A machine keeps an owed result at most a day; after that it logs the result as dropped and never writes it.
  The result carries an id that every write of it repeats, and the transaction that queues it records the id in `worker_event_ids` and queues nothing when the id is already there, so a write whose commit reply was lost and is made again queues one row.
  The worker lane's tick deletes ids a week old, longer than a machine keeps any owed result, so no id is forgotten while its result can still be written.
  Like an owed claim write, an owed result lives in the daemon's process, so a daemon that restarts before the store takes it loses it.

- An update round opens over an issue pod only while a role waits for a new pod, when the issue's repository was corrected, or when the controller asks with `replace_pod`.
  Any other difference between a pod and what the daemon would make now opens none: a round interrupts running work and can take commits that no role had pushed, and a pod keeps working with what it was made with.
  A role that its pod cannot run has no other way to a new pod, and a pod of the repository that the issue left can never run its next step.

- Before an update round suspends a pod, each member's claim durably records the replacement, its old incarnation and the pod's UID, because shutdown can report a turn's end before the runtime sees the pod displaced, and that end must not retire the task the resumed session still needs.
  The claim's state machine restores the record when it is built, before a timer or event can settle the task, even after a refused write; claim writes within the daemon's process keep it, and letting the held process go clears it.
  The sweep reconciles it apart from the replacement notices, which a success may already have deleted.
  An act that was not made releases it durably before work is sent or retired.
  It reaches no API, tool or state projection.

- `git_base_url` is a deployment's defence, not a boundary: a role can rewrite its clone's remotes.
  A `git_ca_file` bundle is trusted only for that base's scheme, host, port and path prefix.

- The worker image is public and ships no Claude Code, whose license grants no redistribution, and no Chrome: a pod downloads each when it needs it.

- Never give a test or a migration the database `OMP_SESSION_SQL_DSN_FILE` names: it is the live sessions database every pod shares.

### Claude Code's bridge

- Claude Code's bridge (`internal/claudebridge`) keeps its own delivery journal, apart from Claude Code's transcript, since the transcript alone cannot decide a delivery: a frame written to Claude Code's stdin proves no take, and once Claude Code has reported a state of an input, a missing transcript row proves no non-take.
  The journal holds each attempt's identity and frame bytes, the evidence of each take and each receipt still owed, so the session's next bridge goes on without handing an uncertain delivery over again.
  Where the session lives in Oh My Pi's session table, a record is durable only once that table holds it too (`internal/ompsessions`), and the launcher restores the journal from it when it resumes the session, so a pod whose disk is lost loses no record.
  In a pod that keeps no volume the transcript too comes back only from the launcher's committed save, so there the bridge counts a transcript row as durable, and sends the settled line that the plugin posts "Delivered" at, only once the saved length the launcher writes beside the transcript after each commit reaches the row (`LEGION_CLAUDE_SAVE_GATE`, `internal/claudelaunch`).
  A compaction keeps every unsettled record, and no sequence number is used twice.
  It keeps each record it keeps byte for byte under its sequence number, since the session table refuses a line whose sequence number it holds with other bytes: a record it must change goes in a new record at the next sequence number, which replaces it.
  Every failed compaction is logged, the session table's refusal among the causes, since no caller waits on it, and one that fails before it renames the local file drops nothing from that file.
  A rewrite keeps no hand-over or take record of a Send settled taken, and no record of its settled ack where it keeps a record of a read: what it still keeps of a settled Send is a Stop's withdrawal and release of it, a words match, and a refusal that keeps a give-up count, and only two lists on its newest record of a read grow, with the Sends of Envoy's 75 h redelivery window: the event ids of dropped hand-overs of lines that name no Dispatch message, and the settled acks.
  A failed read of the restored transcript decides nothing: the delivery stays owed.
  Later deliveries wait for that read only until the owed delivery's 30 s bound from the restart's decision, and only where the journal holds an earlier start's record of a read of the transcript.
  Past that bound a line the journal proves new goes to Claude Code past the owed delivery: one a server dated later than the journal's newest record of a read of the transcript by more than the clocks may differ, a person's Send by Dispatch's time of its message and any other line by the time Envoy's stream stored its frame, since each rewrite that drops records first records such a read and drops only hand-overs before it.
  Envoy may store a frame again, a kept lane's copy, under its event id and with a stored time of its own, so a rewrite keeps, in its newest record of a read, the event id of each hand-over it drops of a line that names no Dispatch message, for 75 h from the hand-over (the stream's 72 h and the 3 h its kept lane may hold a role message), and a line of such an id is not proven new by its stored time.
  A time a sending host set proves nothing, so every other line, one with no server's time among them, waits with the owed delivery, answered undecided and never handed over while reads fail, and the first read that succeeds decides it with the owed delivery, its plugin hearing that decision on the receipts connection.
  Where that first read is one of the native transcript, it starts at once the read of the restored transcript that decides the owed delivery, rather than leave it to that read's clock, and such a line waits for that decision, so it never reaches Claude Code ahead of the owed delivery's replay.
  The first-start rule below needs that read only for such a waiting line: each of its rows was written before the journal's first record of a read of the transcript, so it matches no line proven new.

- The bridge hands a frame to a restarted Claude Code again, a replay, only where nothing of its turn survives, in the restored transcript, the session's subagent files or the journal, no earlier restart decided it taken, and the capture proves that the turn reached no model; a take the journal holds does not bar the replay then, and a missing output record after a crash proves nothing.
  Of the subagent files, only rows written from the hand-over until the first capture start after it count, since a Claude Code started after that hand-over resumed from a transcript without the frame; this holds also for a frame a failed read left owed, and a compaction keeps that capture start while the hand-over is unsettled.
  Each restart judges a delivery's newest hand-over, a replay's own among them, so a replay that a crash cut before any model answer is judged again, and the restored transcript's row of the replay or an answer its capture recorded keeps it from going out twice.
  No frame a Stop targeted is replayed, so no instruction a Stop interrupted runs twice.
  A frame the bridge answers not taken on its own evidence, whose hand-over the journal may hold, gets that answer only once the journal holds the decision durable, and no restart judges that hand-over afterwards, so the frame's next offer goes to Claude Code as a new frame; a later hand-over of the same attempt is judged as any is.
  A compaction drops such an attempt's records once no receipt waits, all but its refused records, which keep its give-up count.
  A `UserPromptSubmit` hook that Legion does not own bars no replay: it runs on the replayed frame a second time, as on the person's own resend, and the replay's hand-over record in the journal names the settings source that installs it.
  A hook that another enabled plugin installs runs on the replayed frame too, and that record does not name it.

- The capture is a loopback proxy that Claude Code's calls to `ANTHROPIC_BASE_URL` go through, which journals each answer before Claude Code reads a byte of it while the journal takes its records.
  While the journal cannot record, it holds only the first model answer after each hand-over, whose record keeps that hand-over from a replay; a later model answer, and every answer that carries no model output, goes on unrecorded, so a turn with no hand-over since a model answer was recorded runs on.
  From the journal's first refusal until its next durable record, such an answer waits for no append at all, and its records follow in order behind it, so a store that hangs holds it back no more than one that refuses.
  It tells an answer that carries no model output, a token count, the model list, the account or an OAuth token exchange, from a model answer by its call's path, and such an answer keeps no hand-over from a replay; the call that names the session is a model message, and does.
  It keeps the bytes of a model message's answer alone: under workload identity federation Claude Code also sends its OAuth token exchange and refresh there, and their answers are credentials.
  Where the global config, user, project or local settings, or the launch's own `--settings`, set `ANTHROPIC_BASE_URL`, the capture forwards to the URL Claude Code would call without it, and the bridge starts Claude Code with one `--settings` that points `ANTHROPIC_BASE_URL` at the capture and turns every provider switch off.
  Those settings, the launch's own merged in, are a file beside the journal that only the bridge's user can read, removed when the bridge ends, so they never show in the process list.
  Claude Code keeps that file's content as it read it at its start, so a tool that rewrites the file while Claude Code runs changes nothing.
  Flag settings win over the global config and user, project and local settings, also when a settings file changes while Claude Code runs, so none of them can send a model call past the capture; managed settings win over flag settings, and stay a way past it.
  The journal opens and the capture starts before Claude Code starts; where either fails, or where a provider switch, `ANTHROPIC_UNIX_SOCKET`, a gateway login, a `--setting-sources` argument, or an `ANTHROPIC_BASE_URL` in managed settings could send a model call past the capture, no hand-over names a capture and no restart replays, since the capture cannot witness a call it does not see.
  Claude Code's own `--managed-settings` argument loads managed settings the bridge does not read, so a launch that passes it, whatever it holds, starts the capture with recovery closed, as a listed setting does, and logs it; no Legion launch passes it.

- A frame that Claude Code took and a Stop targeted, whose rows a crash lost before any model answer, output or failed write of its turn was recorded, is repaired at the next start, before Claude Code starts.
  The bridge writes the frame's row and the interrupt row a Stop leaves into the restored transcript, each labelled as Legion's, so the resumed session holds the turn as stopped.
  The frame's row follows the parent Claude Code gave it, which the bridge reads from the transcript once Claude Code has taken the frame while a Stop of its turn is pending and its next result has come, and records in the journal.
  The repair writes only where that parent is still the last row of its transcript file, so it names no parent that no evidence shows and never hides a row written after it.
  No repair writes while a Claude Code process that a hand-over names may still run; Legion recovers only at a start that happens anyway, and never restarts a live agent to repair it.
  A repair is done only once a read of the synced file holds both rows, and a crash before that leaves the next start to finish it, writing each row once.
  The journal keeps the records a repair needs until a read finds, and a sync covers, the frame's row.

- A row of the conversation that Claude Code showed on its stdout in a turn that holds a hand-over, and that the restored transcript lacks, is written back at the next start, before Claude Code starts, whatever cut it: a local transcript write that failed while Claude Code lived, or a kill after the step reached the live view and before its row.
  The bridge records each such row, its exact line and the row Claude Code showed before it, in the journal before it acts on the line, so a reload and history show the step once and nothing is replayed.
  Each row keeps the uuid its line carries and the time it shows, and is labelled as Legion's; its parent is the answer that holds the call a tool result answers, and otherwise the newest row that chains, in the restored transcript, from the row shown before it through rows Claude Code never shows, such as an attachment at a turn's end, so the row continues the branch Claude Code resumes; the label says that parent is no claim of the native parent.
  Where the row shown before a turn is in no source, because a failed write lost a turn that holds no hand-over before it, the turn's rows rest on the transcript's own chain end, the newest row nothing rests on, found by the same single-chain rule, and the turn before it is logged as the accepted loss of a turn with no hand-over.
  Where a chain forks, or a line on it cannot be read or tied to one row, the start writes nothing and the repair stays owed for the next start; only a start's own write and a good read of the result complete it.
  A lost row is written back on the branch Claude Code resumes and never under a made-up identity, and a loss that no source covers is reported, never invented, so the resumed session holds nothing in its place.
  A tool call that a kill cut, whose answer the journal holds with no result of the call and no result of its turn, gets the result row Claude Code writes for it when it resumes that turn, in Claude Code's own interrupted form, labelled as Legion's under a uuid of Legion's own, since Claude Code never shows that row on its stdout and leaves a call with no result out of the next model request.
  A turn that a kill ended before its result gets the interrupt row a Stop leaves after its last row, after those result rows, so the resumed session holds it as stopped.
  A turn that holds no hand-over, such as the agent's own turn or a plugin's prompt, is not recorded, so a step that a kill or a failed write cut from it stays missing from a reload and history.
  The same rules hold as for the stopped turn: no write while a Claude Code process that a hand-over names may still run, a repair owed before it writes and done only once a read of the synced file holds every row after its parent, and a crash between leaves the next start to finish it, writing each row once.
  The journal keeps each such record until a read finds, and a sync covers, its row, and while a repair that names it is owed.

- With the rows it writes back, a start writes the rows that decide what Claude Code's resume holds of them, by the loader rules of Claude Code 2.1.310 and 2.1.311, each labelled as Legion's.
  A failed write can lose a row Claude Code never shows on its stdout, such as a hook's note, while the rows after it reach the file, and a resume then holds none of the rows before that gap: a gap row under a uuid of Legion's own bridges each such loss, so the resume reaches the repaired rows.
  Where the file with each lost row in its place resumes a conversation, the resume of the repaired file holds what it would have held had no row been lost: where Claude Code's own rule resumes the repaired file from another row, a leaf row names the row that file resumes from, which may be a newer conversation than the repaired turn.
  The leaf row is explicit where Claude Code would otherwise move its leaf on to the file's last row, which rests on the row named, as after Claude Code's own last-prompt row naming a row before the repaired turn.
  Where the file with each lost row in its place has no resume, as where it exits, and the repaired file's resume would exit, as on a row below the repaired ones with no time that parses, the leaf row names the row the file resumed from before the repair, so the repair moves nobody into an exit.
  Where the file with each lost row in its place has no resume and the repaired file's resume does not exit, the leaf row names the newest row whose resume holds the repaired rows, unless Claude Code resumes from a newer row already, as after a person went back in the conversation.
  Of the repaired files whose resume would exit, only one that exits without the repaired rows too gets no leaf row.
  Each start, and the read that checks its write, judges the file before the repair without the repair's rows, and the repaired file's exit without the repair's leaf row, so a write cut short is finished as a whole write would have ended, and a leaf row once written still stands.
  Where Claude Code's rule resumes the file before the repair from no earlier row, as after a person's own clear, the repair writes no gap row, and after its rows a leaf row that names no row, so the resume holds none of them and Claude Code takes the next Send in a fresh conversation.
  Each is written once, with the repair; a leaf row, whichever repair wrote it, counts as written only while Claude Code resumes from the row it names, so one Claude Code has moved past since, as by rows of its own after it, is written again.

- The first-start rule (`internal/claudebridge/native_writes.go`) is the one exception to telling a line by its uuid: after a run of a bridge that kept no journal and gave Claude Code no uuid of its own, a card or a person's Send is matched to a restored row by its words.
  Its rows are only those such a run could have written: every restored row where the journal holds no record of a read of the transcript, as after an upgrade from a release whose bridge keeps no journal or a first start refused before Claude Code started, and none where it holds one.
  Each start records how far its first read of the transcript went, so a start after any journal-keeping run matches no new row by its words: neither text typed into that run's pane nor a row a journal-less run wrote after it.
  No frame of a start is handed over before that read, except past a restart's owed bound above, which needs a journal that already holds an earlier start's record of a read; and the journal appends its record before the frame's hand-over record, so a journal that holds a hand-over holds the read that came before it, and a crash after the hand-over never turns this run's rows into the rule's; where the journal opens only after an open tried again, the read made while it was shut loaded no restored rows, so a read that loads them comes first.
  So at a roll forward after a rollback to such a release, a frame the journal still owes goes out as at any restart, and a Send that release's bridge ran during the rollback runs a second time: the accepted re-run, since no record tells that bridge's rows from any other.
  A row matches a message only where it was written no earlier than the message's event time, less the difference the listener's clock and Claude Code's may have.
  A match proves neither a write nor a take: the row may be the Send's, or another input of the same words, text typed into the pane among them.
  So a card or a Send a row of the rule matches is answered `transcript_unread`, the cannot-tell answer, whatever the count of the cards and Sends of those words and of their rows: it is never written, since a Send whose row it is would run twice, and never answered taken, since the person would read delivered a Send that may never have run.
  The refusal is journaled, so each later line of that Send gets the same answer, at this start and every later one.
  The rule's rows stay the rule's at each later start while the transcript holds them, until Envoy's stream can hold no frame of that run, since such a frame can come again until then.
  A plugin an upgrade kept in its pane (claude-envoy 7.3.0 to 10.0.6) sends such a Send again only as a card; once Dispatch shows the Send not withdrawn, the rule counts the card as the Send's own line, with Dispatch's whole body for its words, since such a card carries only the first part of a long body.
  That plugin posts nothing for a refused card, so for a card the rule refuses the bridge posts the Send's cannot-tell reply to Dispatch itself, once, as the session, and the plugin's notice that gives the card up, which carries the Send's words, never reaches Claude Code.
  A card the rule may match whose record cannot be read waits unanswered, and one whose record gives no body is refused, since that client writes none of its later deliveries while one waits; neither is handed over, and its Send is reported held, so the person's card reads held, not delivered.
  While no read of the transcript has loaded the snapshot either, whether the rule may match such a card is not known, so its Send is held so too, and that hold ends once the snapshot shows no row the rule may match it to.
  Where the project requires proven sessions, Dispatch refuses that report from a pane's unproven bearer, so the card still reads delivered with no word.

- The bridge is Dispatch's one writer of held state for its Claude Code session (`internal/claudebridge/heldreport.go`): as that session, with the pane's Dispatch credential, it reports each person's Send it holds and the session's held count.
  A report decides nothing about a delivery.
  The bridge clears an attempt's hold only once that attempt's take is durable, and Dispatch clears every other hold in the transaction that settles the attempt.
  A hold that a journal outage left reading that the record cannot be saved becomes, once the journal records again, the hold its frame has then: behind undecided input while a frame Claude Code may still hold keeps the queue, else awaiting its own durable take.
  It is not dropped there, since a line whose client takes no receipts would then read delivered before its take.
  A queued Send is held `behind_undecided` 20 s after the later of its own wait's start and the hand-over of a frame ahead of it that has no take answer and that Claude Code is not known to run, while that frame stays so, and the session's count reads it.
  The evidence rule leaves such a frame undecided only at its 30 s bound, and a Claude Code stopped while it holds the frame ends no step, so without this the Send would show no held line before that bound.
  The hold lasts while the Send waits, also past each frame ahead that goes on at its bound, and it becomes `awaiting_take` once the Send goes to Claude Code or a take leaves nothing ahead of it undecided.
  The held line says that the Send waits behind a message whose arrival is not yet known, and that wait starts at that frame's hand-over, since everything ahead was confirmed before it: so the line lands within 30 s of the wait it explains, and the seconds Claude Code takes to start each frame it runs in turn show no held line.
  A frame's wait starts at the `wait_start` its line names, or at its arrival where the line names none or a later time, since the plugin may keep the frame in its own queue before it writes the line.
  A plugin announces on a connection of its own each frame that waits in its own queue, where the bridge sets `LEGION_CLAUDE_INBOX_WAITING` to its inbox: a frame it hands Claude Code through the mod, or a line queued behind one.
  The bridge holds an announced frame by the same 20 s rule and decides nothing of it, since only the plugin delivers it.
  The hold ends when the announcement ends, unless a line of the frame has come, which then governs the hold: the plugin ends a line's announcement only once the bridge has answered that line.
  A waiting line with reason `undecided_input` announces a person's Send its plugin cannot yet tell Claude Code has, which it keeps unresolved and hands over in no way: the bridge holds it `undecided_input` at once, counted in the session's holds, and ends that hold when the announcement ends, whether or not a line of it came first, since the plugin ends it once it has decided the Send.

- A plugin that takes no receipts (every claude-envoy from 7.3.0 to 10.0.6) accepts a person's Send at Dispatch before it writes the line and posts no written receipt, so Dispatch would show the Send delivered from that acceptance on.
  The bridge therefore holds each such line `awaiting_take` from the moment its queue holds it, behind a running turn or at its handover, until its take is durable and an fsync covers its row; that hold shows the waiting line alone and counts in no session's holds.
  A restart keeps the hold of such a take an earlier bridge recorded until an fsync covers its row, as the live path does, and keeps it for Dispatch's settlement where the restored transcript holds no row of it.
  A line that another attempt of its message supersedes is never written, so its hold ends there, and the Send is held, where at all, as the line that writes it.
  The bridge learns whether a plugin takes receipts only from each line's mark, so the hold follows the line, whatever release the host runs.
  Such a plugin writes its next line only once the bridge answers the one before, so a Send behind an unanswered line reads delivered until it reaches the bridge.
  A line that names its message alone, as every line of claude-envoy 7.3.0 to 10.0.6 does, holds no attempt where the session holds several open attempts of that message, since an earlier one may have been taken: a counted hold of it shows only in the session's count.

- A plugin that asks for take receipts gets a hold where it would get a refusal, and the bridge sends it a settled or refused line of each held line only once the journal holds that decision durable; a Send answered `transcript_unread` gets one too, once later evidence decides it.
  Claude Code never fsyncs its transcript, so where the bridge takes receipts it is the transcript's one syncer and the plugin makes no fsync: Linux reports a writeback error once to each file open when it happened, so a second syncer could see a success where the error went to the other.
  Such a plugin's Send is answered taken only once an fsync covers its row, and is held until then, so no later line waits on the fsync; where no fsync can cover the row, it is answered `transcript_unread`.
  Its attempt is reported held `awaiting_take` from that take until the settled line, as is that of any take that owes a settled line while its row is unsynced: one answered `undecided` before its take, or `take_unrecorded` while the journal could not record the take.
  A Send held before such a take goes from that hold straight to `awaiting_take`, with no clear between: a clear there would show a reader the Send held by nothing while its row is unsynced, and for good where the next report failed.
  The rule holds per attempt: where one take decides several lines of an attempt at once, as a restart's replay and the Send's new line, or a restart's decision and a line that waited for it, the line with no answer of its own goes straight to `awaiting_take` too when another line's answer owes the settled line.
  Where evidence other than the row proves the take, the Send's echo or a result naming it alone, or a restart found the take with its row missing, that answer and the `transcript_unread` line carry the bridge's report of the take (`taken`), which the plugin posts as the attempt's taken receipt in place of the cannot-tell reply; a take by a restored row's words carries none.
  A Send its row took while its step was open is echoed only once the model answer's first content block ends, often a second or more after the row, so where no fsync can cover that row before the echo, the Send is held like one whose row is unsynced until the take record of its echo, or of a result naming it alone, is durable, then told with the report, or until its step ends with neither, then told with none: a `transcript_unread` answer, or line, goes out once on its connection, with the report the journal holds then, so one sent at the fsync's failure, or once the take record of the row is durable, would leave the report untold.
  A Send answered taken gets a settled line too, once its owed mark is durable, since its plugin hears of the Send's row only over Claude Code's mod link, which may be down.
  A redelivery whose settled ack is durable after its attempt's newest hand-over is answered taken with no owed mark or settled line, and records no new take while the bridge holds the attempt's take.
  The journal keeps that ack across its rewrites, in its newest record of a read, for as long as Envoy can bring the frame again, so a redelivery after a rewrite gets no second settled line either.
  Where a rewrite dropped the attempt's take and the bridge restarted, the redelivery records one new take on the row the restart's read finds, and still owes no settled line.
  An unconfirmed ack retires nothing, and a new hand-over owes a settled line of its own.
  A line marked `row_seen`, a Send whose row its plugin already holds while no take of it reached the plugin, is never handed to Claude Code: the journal or a read of the transcript decides it, and it stays owed until one does.

- A line marked `handoff_record`, a Send its plugin accepted with Dispatch keeping its handoff record, goes to Claude Code only once that plugin acknowledges the bridge's `handoff` line of it, which it does once Dispatch holds the record, so Dispatch's gone deadline never fails a Send that Claude Code may hold; against a Dispatch that has no handoffs route the plugin acknowledges with no record (`packages/claude-envoy/ARCHITECTURE.md`).
  The bridge waits for that acknowledgement with no bound, since the plugin decides when a Send may reach Claude Code with no record, and it asks only when it would write the line, never while the line waits behind a turn or a read.
  Where Dispatch refuses that record for good, as only its own 404 `MESSAGE_NOT_FOUND` or 403 `ACCEPT_FORBIDDEN` does, the plugin gives the Send up and acknowledges the `handoff` line with `{"kind":"ack","id":"<delivery id>","uuid":"<attempt uuid>","of":"handoff_refused"}` in its place.
  The bridge then never hands the line to Claude Code, and the queue behind it goes on.
  It answers a line whose answer is owed with a plain refusal; a line it answered undecided already gets a refused line, once the journal holds that refusal durable, so a restart does not hand the line over either.
  Only that exact form, of the attempt the bridge asked about, retires the line.
  No new mark of what a bridge reads guards the form: no released bridge sends `handoff` lines, and a bridge that predates the form drops an acknowledgement of a kind it does not know, so it holds the line without running it.

- A Send's take that its echo, or a result naming it alone, proves only after its `transcript_unread` answer or line went out, as where the row's fsync stalls past the take's bound and the echo follows, gets a `taken` line with the bridge's report of the take, which the journal owes until the plugin acknowledges it: that answer or line told only what the journal held when it went out.
  The line goes only to a receipts connection whose opening line lists it, and not once the Send's settled line goes out, whose written receipt replaces the taken one.
  The Send's `transcript_unread` line, where it goes out after the take, as on a reconnect before the acks, carries the report too, since a line with none reads as the cannot-tell, which a take its echo or a result proves never shows.

- Claude Code skips a stdin line whose uuid it has read, answering with its echo alone, so the bridge never writes one uuid twice to the Claude Code process that read it, on any path that brings a line back.
  It hands a line over again under a row id of its own only once Claude Code can no longer take the line it has, which only Claude Code's report of a lasting drop shows: a cancel Claude Code confirmed, a prompt check's error, or a hook's removal or block of the line.
  This rests on Claude Code never running such a line again in that process.
  A read that finds no row, or a Stop that ends without the echo, shows no drop, since the line may still run: the line is held undecided, and the queue behind it waits, for 30 s at most.
  Past those 30 s the queue goes on past it, since a line Claude Code may never decide would otherwise hold every later frame of the session until its next start, whatever a Stop withdraws.
  The line stays owned and is never written to that Claude Code again, and a model answer its capture recorded after its hand-over keeps the next start from replaying it.
  A person's Send passed so is told that whether it arrived cannot be told: a marked one gets a `transcript_unread` line, with which its plugin posts the cannot-tell reply, and one of claude-envoy 7.3.0 to 10.0.6 keeps its held line, which says the same.
  Neither is handed over again, a later line of it or a lasting drop of it included, since its person may have sent it again.
  A line marked `rehand_uuid` goes again only once its plugin acknowledges that it saved the new row id, so no row reaches a plugin that cannot map it, and the queue waits for that acknowledgement too.
  A line without the mark goes again with no announcement, since its client never acknowledges one: claude-envoy 7.3.0 to 10.0.6 mark no line and need no line's uuid, and the current claude-envoy marks every person's Send.
  Answered not taken, those releases send a person's Send again only as a card, which runs as an Envoy card rather than as the person's own turn, so where Claude Code drops such a Send's own line for good while the line waits for its answer, the bridge hands the line over again itself and answers it only once that offer is decided.
  A line handed over again keeps the hold the bridge reported of it before the drop, so the take of the new offer clears that hold.
  A card of that Send which waits on its line waits for the same offer, and leaves that hold to the offer's take.
  A Claude Code that reports no lifecycle states shows a hook's drop of a line only in its transcript, and the read that finds the drop decides the line the same way, counting the drop toward the give-up.
  The hand-over record of a line handed over under a row id names that id, so every reader of a uuid Claude Code reports maps the row to its attempt, and a restart takes the message by that row rather than hand it over a third time; a person's Send's take answer and settled line name it too, and an agent's message's answers name the message's own uuid alone.
  The answer that a line was not taken names Claude Code's lasting drop of it (`drop`), so the plugin can post the Send's error reply; a client that predates that member ignores it.
  claude-envoy 7.3.0 to 10.0.6 post no error reply for a Send Claude Code drops, so the bridge counts the lasting drops of a person's Send, its line and that client's cards of it together as one frame: at the third it hands nothing of the Send over again, also after a restart, and posts that drop's error reply as the session on the one attempt it accepted that nothing settled, which settles that attempt failed and ends its hold.
  A Stop's cancel counts toward no give-up, and a Send never accepted keeps its sent line.

- A relay's notice that a person's Send was not shown, which it writes when it gives the Send's frame up, never reaches Claude Code while the bridge holds that Send: withdrawn, owed or taken, or refused because whether Claude Code took it cannot be told.
  The notice says the message is not coming back, so Claude Code would read again a Send it has or the bridge will still hand over.
  The bridge ties an older plugin's notice to the Send only by the frame's Envoy event id, the wire id of a card of claude-envoy 7.3.0 to 10.0.6; the current plugin writes a person's Send's line under the Send's Dispatch message id, so its notice names the Send's message and attempt in fields of their own right after the event id, before any field a sender sets, and the bridge reads them there, never the summary's words.

- A person's Stop leaves none of their Sends queued in Claude Code to run after it: Claude Code keeps a queued input through a plain interrupt, so before its interrupt the Stop sends a `cancel_async_message` for each person's Send it handed over that Claude Code has not started, however many there are.
  The journal holds the Stop's intent to withdraw each of them before the cancels go, unless those records miss the Stop's 1 s wait for them, when it presses with them pending.
  A Stop that presses with them pending, its store stalled past that wait or its journal unable to record, reads Claude Code's answers to its cancels, the `cancelled` state of a Send it drops unrun and the result of the turn its interrupt ended from the output held behind those records.
  It reads that output by the same step-end rules the bridge applies once it acts on it, so that the line that ends its step settles it whatever other lines Claude Code wrote before it, a command's rows and init among them, up to a line whose spool it cannot read: past that line it decides nothing, as the bridge acts on nothing past it.
  It acts on none of that output before its records are durable, and on no answer twice.
  It then waits for the bridge to act on that output and for what that output withdraws to be durable, but only until 500 ms before its bound, when it is answered `stopped` with those records still pending: the outage may outlast the bound, and the answer still needs Dispatch's route to reach the person within it.
  It names a Send only once that Send's withdrawal is durable, and a Send withdrawn later hears of it through its line's own answer.
  Another turn's result does not settle it while Claude Code may still hold a Send of its step queued, since that Send could run after the Stop.
  Each cancel's answer decides its own frame: `cancelled: true` withdraws the Send, which the Stop names once the withdrawal is durable, and any other answer leaves the frame to its own evidence, its `cancelled` state among it, since Claude Code answers false for a batch's representative whose cancel drops the whole batch.
  A Send whose cancel Claude Code answers false stays the Stop's until a decision of it, and the Stop waits for that decision as long as it waits for its cancels' answers, 1 s from the press.
  Claude Code answers false for a Send it has taken off its queue for a turn, and a result that names that Send with no turn and a prompt check's error shows that the Stop's interrupt cut that turn: the Send is withdrawn, and the Stop names it if the result comes within its wait, rather than answered not taken, which would have its person send again a Send they stopped.
  Such a result after that wait still withdraws the Send, unnamed.
  The Send's lifecycle states decide nothing here: Claude Code 2.1.310 and 2.1.311 write its started state before the prompt check and its `cancelled` state after that result, and a `cancelled` state that came before the result would leave the Send the Stop's too.
  A dropped Send is withdrawn once, however many of its lines the bridge holds then, its undecided line and the copy its owed mark keeps among them: one withdrawal in the journal, and one refused line for a client that holds the line on an earlier answer, which that client acknowledges once; a restart that finds the withdrawal durable records neither again.
  A withdrawal made before the Stop's outcome is known is provisional, and its refusal is recorded only with its confirmation, so a restart that finds such a withdrawal standing and the Send's refusal missing records that refusal once.
  An agent's message gets no cancel, since a Stop withdraws no agent's message.

- A Stop pending at a result that names its step's frame alone, with no turn and a prompt check's error, settles on that result alone: Claude Code never runs such a line again, so no read of the transcript, which may keep failing, holds the Stop back.
  A person's Send is withdrawn, and the Stop names it once the withdrawal is durable, rather than answered not taken, which would have Envoy deliver it again after the person's Stop.
  Any other result of that step leaves its frame to a read of the transcript, since a Stop that ends without the echo shows no drop.

- While a frame stays undecided, the bridge reads the transcript again on its clock until evidence decides it.
  The reads that its undecided mark and its step's end start may fail, and a session that reads the transcript for nothing else would then never read it again.
  A read that finds no row of the frame decides nothing, so the frame stays undecided and owned.

### Credentials, the controller and prompts

- The daemon serves a repository once the reads of its installations find both role Apps installed there.
  Until those reads answer, it serves no repository but the name a configured rename moved one to.
  Each of Legion's roles acts as one App, the implement App or the review App (`AppRoleFor` in `internal/appauth/identity.go`), so no role holds the other App's token; the split is a defence, not a boundary against code one role of the issue plants for another to run.
  A project's `github_apps.one_app_for_both_roles` gives up that split: every role acts as the one App; with a key each role's token holds its own role's permissions, and an App on `token_command` gives every role what its command's profile releases, which the daemon does not narrow to the role's set.
  A role an issue's plan defines acts by its type: the implement App for the type implementation, the review App for any other.
  The `gh` shim picks the credential for the owner a command names, so no agent supplies a token; the jj overlay and `legion git`, not roles, write commit attribution.

- The controller is the one persistent session, and hears a parked tree's decisions; among agents, only its grant may name an agent to stop, retry or compact, or to give a fresh session.
  Its `set_status` is fenced to the Dispatch sequence it read.
  A round its `replace_pod` opens replaces a pod only when a read of the pod finds no unpushed work, or when no path could read the pod's disk and a confirmation on record lets its workspace go.
  A replacement check that finds the project paused holds the round.
  The sweep checks the pause again after the workspace read; a launch checks it before that read but does not repeat the check afterward.
  An architect's operations name a task or an issue, and some reach its agents that way: `stop_task` stops the worker of the task's running step, `assign_review` retries a reviewer that failed because its assigned head moved, and an operation that ends an issue's work, such as `close_root`, stops the issue's agents, except those that a retro or a production check keeps.

- A failed role-lane delivery starts no worker recovery task.
  `noticeAnswered` and `reholdNotice` in `internal/daemon/notice_exceptions.go` decide whether to retry a notice, leave it waiting or end it.
  A failed forward or receipt timeout queues the notice again at most three times.

- Each attempt of a role send has one key: a send takes a new key after a refusal of the Envoy listener, and once after a take by another session; every other retry keeps the key.
  The role service the listener hands the daemon's sends to answers one publication id with the outcome it recorded for 72 hours, a refusal and a take included, so a refused or taken send sent again under its key would meet that outcome again.
  A refusal is a 400, 403, 404, 409 or 413 of the listener's publish route whose body the daemon read, whatever that body says: a proxy in front of the listener can answer the same.
  Diagnostic text is bounded, but the publisher reads the complete response under its existing request timeout before it marks a refusal; a read error beyond the diagnostic prefix keeps the outcome unknown.
  A 5xx or a 504 can follow a message the listener stored, and a 401 or a 421 is no answer of the role service, so each keeps the key.
  A held role message applies terminal and registration decisions to its final claim snapshot before publication.
  A failed launch follows the existing undelivered disposition; a launch that still can register waits until it records a target session.
  A queued claim that retains a known session can still receive the message.
  Once the target is known, the message goes out only while the listener's holder read names no other session, so a take needs a holder change between that read and the publish.
  The outbox's one publish path makes each outbox attempt's key (`record.SendKey`) and counts each refusal on the row under its lease before the executor decides on it, and the executor of a held role message counts a take the same way, so no outbox executor makes a key of its own.
  The answer loop derives its forward key from its question's durable refusal count and raises that count on a recorded refusal, without an outbox lease.
  Every retry of one row under one key sends the bytes the first attempt of that row under it kept, and a counted refusal or take drops them, so the first attempt under the next key keeps what its executor composes then; a re-held copy is a row of its own, which normally goes out first under the copied attempt's key with the bytes it composes.
  The state lane's message, a direct message to a session and an alert are no role sends, and keep their keys.

- A saved publication (`outbox.first_publish`) wins as a whole, including its key, message and payload, before notice-key retention, controller read-back retention and publication.
  A decoded saved publication with no key, no message or no valid JSON payload remains pending before any executor exit or publish, with its saved record unchanged and a durable row-and-field diagnostic that includes no payload bytes.
  It sends nothing and borrows no fields from a new composition; later notices for that architect wait behind it until its saved field is repaired.
  When the daemon enqueues a copy of an older id-only notice key, it records that origin in `processed_events`, under its own source and keyed by the physical copy row, in the same transaction that enqueues it.
  Without a saved publication, that copy keeps the exact id-only key before its first recorded refusal; afterward its key names the original row, the copy's stable database `created_at` and the refusal count.
  That first refusal changes a legacy copy's base once; a timestamped copy retains the base of the attempt it copies.
  The origin mark survives a rollback and has no expiry: outbox ids are not reused, so a mark left after its physical row ends is inert and cannot affect another copy.
  An architect-notice copy queued by an older release before upgrade or during a permitted rollback, with neither a legacy-origin mark nor any saved first publication, instead starts under `legion-outbox:<original row>:<physical copy created_at>`.
  Both older enqueue paths qualify: a listener exception report and a saved id-only publication answered `504 receipt_timeout`.
  The daemon does not recover its copied key from a surviving source record; an id-only original and its inherited timed copy can deliver the same notice twice.
  This population is unmeasured, and source recovery is not proved impossible.
  This first-copy limitation changes neither the literal identity of a newly marked copy nor full saved-publication replay, incomplete-record preservation, later retry rules or the rollback floor before the role service first serves.
  A catch-up's decision to withhold the approval it keeps is written in the transaction that keeps those bytes, under the same lease, so the settlement after a delivery reads the decision of the text delivered, not of an earlier composition.

- Dispatch, not the daemon, delivers comment mentions to roles: a comment on no ask is no fact.

- The daemon joins whole files without reading headings.
  Issue roles get their own parts plus `pod.md` and `common.md`.
  The controller gets its own part plus `common.md` and its headless or terminal launch part.
  A repository's `.legion/roles/<role>.md` overlays the role prompt, or under `mode: replace` takes the place of the role's own parts and keeps the issue guidance or the controller's `common.md` and launch part.
  Both architects keep the root goal-check instructions in `architect-operations.md`, even under `mode: replace`.
  A role's text can be replaced, so what the daemon reads from a role's work travels in its task or a refusal, never only in its role text: the reviewer's round rules, and a merger's completion before a merge.
  A role file with an invalid mode falls back to its last good copy, and with no copy the launch fails; the controller reads its repository's skills at the same commit as its role files.
  A launch's role file is one the daemon read from GitHub, and when a read fails a launch can carry the copy the daemon last kept (`readFile` in `internal/daemon/repository_role.go`).
  The daemon holds a commit for the default branch, learned from head reads and the pushes it hears, and while it trusts the commit it holds (`knownHead`) and keeps a copy of a role file at it, `readCurrent` gives a launch that copy instead of reading the file from GitHub.
  A 404 saying GitHub knows no such commit is not evidence that the role file is absent (`commitUnknown` and `roleFileMissing` in `internal/daemon/repository_role.go`).
  The daemon trusts a held commit for at most an hour from when it learned it (`knownHead`), so a push it never hears steers role-file reads to an older commit at most until an hour after the daemon learned the commit it holds; other events, such as a heard push, can end that trust sooner.
  The boot gate checks that Oh My Pi resolves every task agent and skill that Legion's role prompts and pi-legion's shipped skills and agents name (root `ARCHITECTURE.md`, "Skills, in `skills/`").

- Where a Claude Code role's environment holds `ANTHROPIC_API_KEY`, that environment alone decides where its model calls go, and no settings file does, the repository's included (`HoldModelRoute` in `internal/claudelaunch`).
  This is no guard of the key: the repository's code runs as the role and can read what the role can.
  A role that has only an `apiKeyHelper` or only `ANTHROPIC_AUTH_TOKEN` is outside it: `HoldModelRoute` acts only on `ANTHROPIC_API_KEY`, and with only a helper Claude Code would ignore that command and have no key.

## Build and deploy

`legion` builds under the root `go.work` and Bazel; a merge to `main` releases it through `.github/workflows/release.yaml`, tagged `legion-v<version>`, when `.github/scripts/release-plan.sh` finds a new version in the commits since the last public release, from their Changie fragments or from those of them on Legion's paths, by their types and the patch paths they touch.
`release.yaml` builds the worker image on a push to `main` or from a selected `source_commit` on manual dispatch from `main`.
An issue's agents run as tmux panes on one host (`docs/deployment.md`) or in one Agent Sandbox pod per issue (`docs/kubernetes/kubernetes-runtime-the-go-daemon-on-agent-sandbox.md`).

## Where to start

- `internal/daemon/daemon.go`: how a legion is assembled.

- `internal/intake/facts.go`, at `ApplyFact`: the fact path.

- `internal/workflow/table.go`: the phase transition table.

## Component notes

`.dispatch/architecture/daemon.md` at the repository root is this module's note, with `scripts/e2e/`, the live proofs.
`daemon-api.md`, `daemon-identity.md`, `daemon-state.md`, `daemon-supervision.md`, `daemon-workflow.md` and `workspace.md` beside it describe its parts.
