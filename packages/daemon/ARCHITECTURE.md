# Legion daemon architecture

`packages/daemon` is the Go module `github.com/sjawhar/legion/daemon`: the Legion daemon and the `legion` CLI.
The daemon admits issues, reconciles their selected task plans and supervises their agents.
Agents call its API through the Legion integration of their host: Oh My Pi, Claude Code, or Codex.
Only a Codex implementer's bound parent thread can act on the daemon claim through its Legion tool.
`docs/site/src/content/docs/legion/concepts.md` describes the workflow as people see it.

## Shape

The task workflow uses current state from Dispatch and the daemon's runtime records.

- Envoy deliveries cue the affected issue to read again.
  Boot and reconnect subscribe before listing active issues, then read each issue's current state.
  Ordinary reread notices can be combined. Reports and other actionable events keep their receipt identities.

- The daemon still applies intake facts from Envoy deliveries, API writes and supervision events.
  Handlers include admission (`internal/admit`), the blocker mirror (`internal/blockers`) and the retained phase workflow (`internal/workflow`, with its core in `internal/core`).

- Supervision (`internal/supervise`) starts, watches and stops the agents the record calls for, through a runtime (tmux or Agent Sandbox) and each agent's `legion worker-shim`, which dials the daemon's worker stream.
  The Codex bridge starts or resumes the claim's exact native thread over a private Unix socket, shared with Codex Envoy's queued delivery path.
  A claim-wide lock stays held by the bridge and native app server until both stop.
  After interrupted registration, the bridge can resume the recorded thread or retry an empty home.
  It saves an interrupted first rollout write outside the sessions directory before retrying.
  Codex shell tools use a Linux sandbox that masks the bridge's authority socket, the role's private capability, the gateway token, and the retained phase receipts.
  The parent role service and model provider read their credentials outside that shell sandbox.
  Managed working-copy preparation, handoff snapshots, and update head reads start through the runtime's Legion executable.
  The same native filesystem restrictions apply to each process and its descendants.
  A Codex implementation turn ends without completing its assignment. Only the applicable handoff completes it.
  The bridge waits for the lifecycle's acknowledgment of each event.
  A failed write, a missing acknowledgment or a lifecycle exit ends the bridge after bounded settlement of any current prompt, so the worker can resume the same native thread.
  Queued turns report numbered provider outcomes through the claim API.
  The supervisor orders them with direct prompt results from the shim and defers wait-expiry or design news while the exact retired assignment can still be restored.
  Wait news names an exact wait.
  An update-ask delivery leaves that wait standing only when the daemon recognizes the claim's issued key, including its once-forwarded form.
  When the native app server reports managed input in the parent turn, the bridge reads the role's published `wait-declaration-sequence` file and records the sequence in the consumption receipt before forwarding the input to the lifecycle.
  A hook context reaches wait news only after the installed synchronous hook succeeds in the parent turn and the lifecycle matches the reserved inbox receipt by digest.

- Clients carry the daemon's own writes out to other services, among them Dispatch, the Envoy listener and GitHub.

## Invariants

- Different issues can reconcile at the same time, with work for one issue ordered by that issue's revision and key.
  Admission, pause and release keep their own records.
  Task reconciliation uses no shared project lock and holds no database lock across a network call or process start.
  Repository deliveries and existing wakes retain their source receipts and cue the issue that needs to read again.

- `intake.ApplyFact` commits a processed event mark in the same transaction as its handlers' changes before the delivery is acknowledged.
  Delivery is at least once and unordered across topics.
  An unspent fact or a refused production-check report leaves no processed mark, so a later delivery is judged again.
  This path takes the pool's fact gate before it borrows a connection.
  It takes the exclusive project barrier after the transaction's opening batch establishes its identity and reads the leader epoch under the leader gate's shared key.
  The exclusive barrier also takes the older database-wide lock to exclude older daemons during an upgrade.

- One daemon is meant to serve a project: one Deployment replica, `internal/registry` on a state directory, `store.ProjectLock` on a database.
  `store.ProjectLock` is a session's advisory lock, so once the first daemon's session ends a second daemon can take it while the first still runs.
  A second daemon on one state directory stops at `statelock.Acquire`, which takes that directory's lock file, and the worker-stream listener refuses a socket another listener still answers on.
  `internal/issuelock` locks only within one process, so it does not hold two daemons apart.
  After the hold and the migrations, each boot takes its project's next leader epoch (`pg.Pool.TakeEpoch`), and each write's opening batch reads it under the gate's shared key: a write of an older epoch commits nothing, and its daemon exits with status 1.
  Only the migrations, the epoch take and the claim index build write without that gate.

- The daemon's Postgres tables are its alone, and its schema is embedded and forward-only, so it migrates with nothing but itself.
  It brings the schema forward before it serves, and builds the indexes of `claims` in `store`'s `claimIndexes` beside the serving API rather than in a migration (`store.Store.BuildClaimIndexes`): a migration runs before the daemon serves, where an index build would stop every claim write while it reads the table.
  That holds for each migration after the base of `store`'s guard (`TestEveryMigrationAfterTheBaseLeavesTheIndexesOfClaimsAlone`); some migrations in the base build indexes of `claims`, `20261205105245_claims_reads` among them.
  The newest of them, `20261211045931_issues_lingering_roots`, builds `claims_issue_lifecycle`: claim writes wait for it within the migration step's own bound, and an operator may build it beforehand with `create index concurrently`, which the migration then skips.

- The rules of `internal/classify` are pure functions.

- One state machine per role claim (`internal/supervise`) is the only place process facts, agent facts, timers and API requests meet.
  It holds its lock through each runtime call, so an event during a relaunch meets the claim the relaunch left.
  It reads no configuration and knows no runtime's implementation; a runtime reports process facts only.
  An architect's claim does not exhaust its retry budgets while its issue runs; the hour of failed launches spaces its tries, and each failed start and death goes to Dispatch as a failure record on the issue.

- Tasks that reuse an agent wait for that agent to be free.
  An independent task with an available agent may start while another task is running.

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

- Dispatch owns the selected plan, task custody, attempts, reports, checks and delivery evidence.
  The workflow engine uses typed facts and local runtime state.
  Task state is derived from those facts.
  Repository history and document contents are outside the engine's decision input.

- The task receiver requests verified close when the selected task work settles.
  An architect's `close_root` request and the phase workflow's completion path use the same Dispatch close route.
  Dispatch decides verified close from its own evidence and commits the issue status.
  The daemon takes the closed state from Dispatch.

- Legion admits a root, or an orphan as a root of its own, only when it carries the `legion` label, so it can share a Dispatch project with people and other agents; a child runs under its tree without the label.
  Under the main admission rule, P0 issues hold slots outside `admission_cap`, under a bound of their own where `admission_p0_bound` sets one.

- The design gate is the tree root's, and decisions are nodes of the spec.
  A closed gate holds a merger's start; closing it over a merger already running sends a notice and moves no phase.
  The daemon publishes each unfinished issue's tree gate state to Dispatch, an unknown state when its tree root is unavailable, and retries the publication through the outbox, except where Dispatch answers that it has no such issue (`permanentRefusal` in `internal/daemon/outbox.go`).

- An authored `plan.md` is registered at a specific version and supplies the task graph.
  Each runnable task has one role.
  Tests, reviews, joins and architect acceptance are tasks.
  Use `needs` for prerequisite tasks and `attests` for independent test or review targets.
  A check-only task can run without an implementation task or pull request.

- A retained phase completion writes its handoff in Dispatch under the session registered by the claim.
  A retry after a lost answer advances nothing twice.

- A finished report makes work available to a check or join.
  An ordinary dependent of a separately merging task waits for delivery.
  A join takes the named input revisions into one checkout and its agent resolves conflicts and prepares the assigned pull request.
  Checks of the join read the same revision.

- When no authored plan is selected, the daemon submits the project's default workflow to Dispatch as a task graph.

- The daemon persists the take request and readiness revision before asking Dispatch for custody.
  Dispatch confirms the task's current readiness and attempt before launch.
  The task, attempt and launch identify delivery to the worker and the report it sends.
  A lost answer can be retried with the same identity.
  The worker can report to Dispatch during a daemon outage.

- Conversion stages durable identities before the daemon takes its leader epoch and imports each issue's records into Dispatch as one write.
  The same import can be retried after an interruption.
  Existing sessions keep their work, reports, waits and evidence.
  An issue starts no new work until its import and retained reports have settled.

- Dispatch groups a failure with reports from checks whose launches it had already confirmed and that attest one of the same task attempts.
  It sends the findings together and returns each named unmerged task once.
  An applicable CI failure goes to the implementation fix immediately. Later findings go to that active fix.
  An accepted historical report remains readable while the current attempt keeps its own evidence.

- The branch belongs to the task and stays stable across plan edits.
  The producer or joiner prepares its checkout and opens or reuses the pull request when its task merges separately.

- Editing a plan preserves unaffected attempts.
  A role, model or agent edit applies to the next attempt, and the next brief uses the task's edited text.
  Cancellation of unmerged implementation requires a remote tag that Dispatch verifies reaches the retained revision.
  The tag stays available and the architect closes any pull request Dispatch identifies as obsolete.

- A review report carries its exact checked revision. A repeat review receives the previous report and revision for the same task.
  A GitHub review serves the repository's merge rules. The worker's Dispatch report supplies the task verdict.
  In a retained approval-mode phase round, the review App's decision must match the submission that `submit_review` recorded in `submitted_reviews` for the claim, session and reviewed head. GitHub can rewrite `commit_id`, so use the recorded head. The review has no footer.
  The daemon includes `reviewround.Contract` in the task or held message for that round, including when the repository replaces the role prompt.

- In a retained phase round, a review whose submission reached the daemon (`recorded_at`) before the reviewer's entry was first raised decides nothing, whatever entry its record names and whatever time GitHub gives it: a submission can still be queued, in flight or half read when its task enters reviewing again.
  One that reached it after that raise decides, whichever entry it names, since a carried reviewer can submit before its claim serves the new entry.
  A step started again within its entry, as a relaunch on another role profile starts it, raises nothing.
  `recorded_at` moves to a retry's time only where no earlier post can have landed (`attempted_at` is null).

- For a retained phase run, a CI settlement relays conclusions to the workers and moves no issue's phase.
  A settlement's check runs are ordered by each name's greatest accepted check-run id, never by timestamps; commit statuses, which carry no id, by `created_at` within each context.

- At merge, Dispatch checks standing evidence for every named test and review and an independent pass for each included implementation task, except in the architect-only experiment.
  The merger works on the assigned pull request at its recorded head under the repository's rules.
  Its retro can run alongside it and holds neither the merge nor the close.
  Dispatch verifies close from protected delivery, current check passes, closed children and the absence of open defects and requests.
  A defect found after delivery goes into the issue's next change. Cancellation and manual close convey neither delivery nor a pass.

- The daemon submits no pull request merge and changes no merge setting.
  A merger report can lead the daemon to read GitHub.
  The protected merge evidence comes from GitHub.

### The pure cores and their runner

- `internal/core` holds pure decisions. A transition reads no clock, database, network or random source and starts no goroutine.
  The packages under `internal/core` import no other package of this repository, so tests can exercise each step as a function of its state and event.
  Test files are outside that rule, and so is the test helper `core/agentsession/leancopy/leanlink`, whose `leancopy` build imports `internal/testwait`.

- `internal/corerun` is the one runner of the cores and holds no core's rules: it applies each event under its subject's lock, commits the next state with the effects in one transaction and delivers the obligation points, through the one `corerun.Core` interface a core's adapter implements.

- Task reconciliation reads a coherent Dispatch workflow snapshot for its issue.
  The worker scheduler orders reads for that issue while letting other issues proceed.
  The daemon resumes live launches by their saved identity and evaluates current state at boot.

- `internal/corerun/workflowcore` is the workflow core's adapter: it loads an issue's state from the daemon's tables, writes back what a step changes, and reaches the engine through an interface of its own (`Engine`), the port.
  Imports run one way: the adapter imports neither `internal/workflow` nor `internal/daemon`, and `internal/workflow` imports no adapter but takes its door to the core as an argument of `workflow.New` (`workflow.CoreDoor`), which the daemon builds over its runner and a test over `internal/workflow/workflowtest`.

- The composed step (`core/daemon`) gives each event to the core that owns it and holds the one table of obligations, `core_obligation_tables`, that every core opens, closes and withdraws through `core.Open`, `core.Close` and `core.Moot`: a core stores no deadline or point, and the table alone times an obligation's work point, its owner's and the controller's notices and its outage.

- An obligation's points are outbox rows of kind `core_point` on a lane of their own (`record.LaneCorePoint`), each due at its point's runner time on the core's clock: a point must apply within the runner's allowance of its time, so it waits behind no start or notice, and a project's pause holds none, since its event starts no turn.

- A root's goal check is a timed outbox row of its own (`goal_check_due`), not an obligation of the composed step, because a wake owes no work and has no deadline, alert or outage.

### Agents, workspaces and pods

- A claim keeps its session across restarts.
  Supervision records that a role took its delivery before it asks admission to run another pass.
  On a normal stop, supervision waits for this work before the daemon closes the store.
  Work that is still in flight at the shutdown's drain deadline is cancelled.
  `noticeArchitect` in `internal/daemon/notice_routing.go` chooses the claim a notice goes to.
  Catch-ups and owner-step notices stay with the issue's own architect in order across a relaunch.

- The worker host checks the current launch authority before exposing a task message.
  A project pause, a project release and a stop each block delivery from the affected launch.
  The daemon learns that a launch ended from the runtime before it starts a replacement.

- A phase worker between turns can ask for its task through its plugin (`POST /legion/v1/claims/task`).
  The daemon answers with the task delivery the claim holds, the phase's resume task or an acceptance owner's owed task.
  So a phase worker's task names as its floor the plugin contract that asks; a session registered below that floor is never sent the task and does not fall back to the older plugin: the daemon relaunches it onto its own plugin, whose ready gets the task, and a session no relaunch can move (a Claude Code worker under Kubernetes runs its image's plugin) keeps the task owed.
  At boot, a live claim below the floor that owes its step and runs no turn is given its recorded task with the floor the same way.
  The floor refuses no registration: the task alone waits for a process on a plugin that meets its floor, and the stale-plugin rule still refuses, as before, the registration of a session whose launch installs a plugin other than the daemon's.
  Silence alone sends no task.
  An `owner-step` notice is an Envoy notice and carries no floor.
  `worker_silence_minutes` bounds only the controller tick's `silent` list and the stalled-tree measure; `worker_background_hours` bounds only the tick's naming of a worker whose own background work runs on.

- A declared wait belongs to the current task attempt and names what the worker waits for and when it wants to wake.
  The daemon checks the claim's session and secret and accepts a wake time up to 24 hours after it records the wait.
  A wake time that has passed is due immediately.
  A later declaration has its own identity, so a delayed end applies only to its original wait.
  The daemon's owed answer names the wait, so the plugin sends no ordinary reminder or task request.
  The daemon gives no task to a plugin that asks before the wake time.
  The wait survives restarting the same session or replacing its pod.
  News that reaches the session, new work, the wake time, a later declaration or a fresh session can end the wait.
  Ending the attempt, including through completion, a stop or a new generation, also ends its wait.
  The daemon records the unfinished `blocked_by` dependencies at declaration.
  When none of those dependencies still blocks this generation, the daemon ends the wait and wakes the worker through the same path as the deadline.
  The decision uses the Dispatch mirror, not the worker's free-text reason for waiting.
  The controller tick refreshes blocker status for each waiting worker, even when another task keeps working, the issue has no slot or the worker runs a retro after close.
  With `blocker_merge_ends_wait`, the daemon retains each confirmed delivery for the waiting issue's generation.
  Every planned merge must reach its default branch.
  A plan with no merges needs the blocker to close.
  A project pause defers this wake until settlement after the pause.
  The retro has its own wait, independent of the merge and close.
  A pod-update message is no news.
  The lifecycle outbox delivers deadline wakes under tmux and Kubernetes.
  State, issue records and the CLI show each standing wait.
  A declared wait belongs to one run.
  The issue releases its admission slot only when every step that takes work has a standing wait.
  Otherwise, releasing the slot would hold starts for tasks that are not waiting.
  A release for declared waits writes its time on each of them, and that time on any run of the issue's current generation lets the slot come back without a free one.

- The review launch pins the branch and base revisions from the assignment.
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
  The task brief names the working copy and the exact checkout it should use.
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
  Checkers use their assigned checkout and the inputs named in the task brief.
  A change to the shared clone takes the clone's lock, and a task's checkout takes its own working copy's lock and lets the clone's lock go before it writes files, so one task's checkout does not hold the clone's lock while it writes files.
  Removing a task from a plan does not remove its working copy.
  On tmux, issue-wide removal still removes the task working copies before the issue's own, in the daemon's process without a pane user or in the pane user's bounded helper.

- A launch can warm the workspace's codegraph index (`internal/workspace/codegraph.go`), and the pod's role prompt tells a session never to build it (`internal/prompts/roles/pod.md`).

- Under Kubernetes, one pod per issue runs every role in one container under one memory limit, in gVisor or a GKE Sandbox microVM; near the limit, a gVisor pod's launcher kills the processes `internal/memoryguard` chooses.
  A pod's home and `/tmp` go with the pod.
  Where the pod's launcher runs watchman as jj's file monitor for the issue's workspace, it runs it for the pod's life, in namespaces that cover every directory a role's namespace covers: any client of watchman's socket can have it run a command, and every role reaches the socket.

- A fresh clone checks that every object its refs reach is there, or takes the repository cache's check of exactly the history it received in place of its own.
  The cache checks that history in a repository of exactly the files its `/tar` streams, once for each snapshot, and names the snapshot's digest on each `/tar` of it; a pod skips its own `git fsck` only where its clone holds that digest's refs, packs and indexes and no other ref.
  This trusts the cache no further than the pod already does, since the pod takes the cache's indexes to name every object it reads.

- A tmux pane's worker shim adopts its detached descendants and stops them before it reports the session ended.
  Under Kubernetes the role's process namespace or the launcher's role-specific user namespace provides the same boundary, without deleting the shared pod.
  Stopping a run does not save the working copy or change its pull request's place in the merge queue.

- An admitted issue keeps its pod between turns: no pod is released for idle time.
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

- Before an update round replaces a pod, each member's claim durably records the replacement, its old incarnation and the pod's UID.
  Shutdown can report a turn's end before the runtime sees the pod displaced.
  That report leaves the current task for the session that resumes.
  The claim's state machine restores the record when it is built, before a timer or event can settle the task, even after a refused write; claim writes within the daemon's process keep it, and letting the held process go clears it.
  The sweep reconciles it apart from the replacement notices, which a success may already have deleted.
  If the replacement is cancelled, the daemon clears the record durably before it sends or ends work.
  It reaches no API, tool or state projection.

- `git_base_url` is a deployment's defence, not a boundary: a role can rewrite its clone's remotes.
  A `git_ca_file` bundle is trusted only for that base's scheme, host, port and path prefix.

- The worker image is public and ships no Claude Code, whose license grants no redistribution, and no Chrome: a pod downloads each when it needs it.

- Never give a test or a migration the database `OMP_SESSION_SQL_DSN_FILE` names: it is the live sessions database every pod shares.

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

- A failed role-lane delivery is the daemon's liveness signal and starts no worker recovery task.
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
  The task brief or the daemon's refusal supplies the submission or report requirements that the runtime enforces. Repository role files cannot remove that text.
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

- `internal/intake/task_issue.go` and `internal/daemon/task_reconcile.go` are the task intake and reconciliation entry points.

## Component notes

`.dispatch/architecture/daemon.md` at the repository root is this module's note, with `scripts/e2e/`, the live proofs.
`daemon-api.md`, `daemon-identity.md`, `daemon-state.md`, `daemon-supervision.md`, `daemon-workflow.md` and `workspace.md` beside it describe its parts.
