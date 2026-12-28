# Legion daemon architecture

`packages/daemon` is the Go module `github.com/sjawhar/legion/daemon`: the Legion daemon and the `legion` CLI.
The daemon admits issues, reconciles their selected task plans and supervises their agents.
Agents call its API through the `pi-legion` plugin, or `claude-envoy` under Claude Code; it writes no code itself.
`docs/site/src/content/docs/legion/concepts.md` describes the workflow as people see it.

## Shape

The task workflow uses current state from Dispatch and the daemon's runtime records.

- Envoy deliveries cue the affected issue to read again.
  Boot and reconnect subscribe before listing active issues, then read each issue's current state.
  Ordinary reread notices can be combined.
  Reports and other actionable events keep their receipt identities.

- The daemon still applies intake facts from Envoy deliveries, API writes and supervision events.
  Handlers include admission (`internal/admit`), the blocker mirror (`internal/blockers`) and the retained phase workflow (`internal/workflow`, with its core in `internal/core`).

- Supervision (`internal/supervise`) starts, watches and stops the agents the record calls for, through a runtime (tmux or Agent Sandbox) and each agent's `legion worker-shim`, which dials the daemon's worker stream.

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
  The `leader_admission` trigger refuses a leader epoch to a daemon that does not set the admission contract under the migration lock (`pg.TakeEpochTx`), so an older daemon takes no epoch.

- The daemon's Postgres tables are its alone, and its schema is embedded, so it migrates with nothing but itself.
  It brings the schema forward before it serves, and builds the indexes of `claims` in `store`'s `claimIndexes` beside the serving API rather than in a migration (`store.Store.BuildClaimIndexes`): a migration runs before the daemon serves, where an index build would stop every claim write while it reads the table.
  That holds for each migration after the base of `store`'s guard (`TestEveryMigrationAfterTheBaseLeavesTheIndexesOfClaimsAlone`); some migrations in the base build indexes of `claims`, `20261205105245_claims_reads` among them.
  The newest of them, `20261211045931_issues_lingering_roots`, builds `claims_issue_lifecycle`: claim writes wait for it within the migration step's own bound, and an operator may build it beforehand with `create index concurrently`, which the migration then skips.
  The boot migrates through `store.Store.MigrateForBoot`, not `store.Store.Migrate`, so an upgrade that would lose why work was stopped keeps it or is refused before any schema change, and a refused boot exits non-zero while the running daemon keeps serving.
  A store whose recorded versions this build all embeds, with a lossy migration of `migrations.LossyVersions` pending and no `converted` or `native` `upgrade_cutover` row, converts in one transaction under a writer fence: it captures what each destructive statement removes before its file runs, runs every pending migration, restores those facts in the repaired schema, moves the leader epochs on and commits all of it or none of it.
  The writer census and the checks that refuse such a store read it before the conversion and again under the conversion's locks.
  Such a store that records a version this build does not embed is refused before any schema change, and `store.PrecheckUpgrade` answers it as the boot does: unknown with the schema code, or refused where a check refuses, with one finding for each such version.
  Every other store with a version of `store.UpgradeGuardedVersions` pending is read once by `store.PrecheckUpgrade` in a repeatable-read read-only transaction before the first pending migration, and `store.RecheckUpgradeVersion` checks it again inside the migration transaction of each pending guarded version.
  The recheck runs the writer census first, which takes no table lock, so a live daemon of another project refuses at once.
  It then takes each relation that the refusing classes of every version still pending read, in share mode and within a bound, and reads those classes again, so a write that lands between two reads is read in a transaction before the one whose migration erases what its class reads.
  On that path each migration commits in its own transaction, so a refusal inside one version leaves applied each pending version the boot reached before it: `store.UpgradeRefusedError` lists them in the order the boot applied them (`AppliedVersions`), counts them (`Applied`) and names the last (`LastApplied`); a refused conversion applied none, so all three are empty or 0.
  It lists every version `schema_version` recorded when the boot refused (`RecordedVersions`), newest first by `applied_at` and then by version, as the refusing read saw it: the pre-check's snapshot, or the refusing version's transaction, which holds the migration lock.
  A release may start on the store only where each version `schema_version` records is one that release holds or one that stands for it.
  `store.RollbackPlan` names the rollback to the one release whose compatibility this build proves, `6ca8f1c4` (`store.RollbackTo6ca8f1c4`): one `store.RollbackStep` for each recorded version it lacks, newest first, which is `way_back` where `migrations.WayBack` reads a way back in the header, `standing` where the version is in `6ca8f1c4`'s standing list, with its reason, and `unknown` otherwise, also for a version this build does not embed.
  The refusal carries that plan (`RollbackTarget`, `Rollback`) where the store records every version of `6ca8f1c4`, and nothing otherwise, so a second boot that applies nothing names the same; its text says that a store this boot did not change needs no rollback for this boot, points any other release to the command in `docs/kubernetes/the-ways-back-a-rollback-runs.md`, and runs no rollback.
  A check the pre-check cannot run because a migration still pending builds what it reads does not stop the boot there.
  For the suspension check, the recheck of each guarded version reads again each refusing class the pre-check could not read, and the class's own version stops the boot if it still cannot read it.
  At `20261218200127` and `20261223231252` the recheck runs only the writer census and the suspension classes: each of those migrations raises in its own SQL on the rows `legacy_agent_waits` and `obsolete_holds` count, which rolls its transaction back.
  A fresh database and a database with no guarded version pending migrate with no check, and `store.Store.Migrate`, which tools and tests call, keeps its behaviour.
  A boot migrates forward only.
  The way back of a store this release converted is `legion store downgrade`, run while no daemon serves the store: `--to compat` reads whether the compatibility image serves the store as it is, and `--to 6ca8f1c4` takes a store this release converted from `6ca8f1c4` back to the schema and the stored facts `6ca8f1c4` reads, in one transaction (`store.DowngradeTo6ca8f1c4`).
  It plans from `store.RollbackPlan` for `6ca8f1c4`, as a refused boot's rollback does: it runs each `way_back` step inside its one transaction, with `inverseSupplements` after it, leaves each `standing` version recorded, and is unknown while the plan holds an `unknown` step; the repair migration alone is its own step, which keeps the capture tables as an archive where the way back in its header would drop them.

- The rules of `internal/classify` are pure functions.

- One state machine per role claim (`internal/supervise`) is the only place process facts, agent facts, timers and API requests meet.
  It holds its lock through each runtime call, so an event during a relaunch meets the claim the relaunch left.
  It reads no configuration and knows no runtime's implementation; a runtime reports process facts only.

- A pending effect of the upgrade repair (`effect_reconciliations`) that may still run an incarnation of its claim makes every launch of that claim wait until the daemon's reconciler settles the effect (`daemon/effect_reconcile.go` `effectLaunchGate`, ahead of `store.CheckLaunch`).

- A standing claim hold of the upgrade repair (`claim_holds`) gates every start of its claim, whatever asks for it, until its authorized resume consumes the hold (`legion claims resume --claim`, or the controller's resume of a controller's hold).

- A claim whose stop mark the upgrade's conversion kept from a stop made before the upgrade (`claims.stopped_start_row` above zero) runs no start at or below that row;
  a start queued after the stop, a task taken after it, an operator's or controller's retry, or a fresh session runs once (`supervise/stopfence.go`).
  A `claims stop` made on this release writes no mark: it ends the running session, and the claim's owed start stands.
  While the mark fences the claim, the claim views of the state and the operator's claim routes serve it as `convertedStopRow` (`api.ConvertedStopRowOf`), `legion claims list` prints it in its last column, and plain `legion state` names the claim on its `claims a converted claims stop holds` line.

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
  An applicable CI failure goes to the implementation fix immediately.
  Later findings go to that active fix.
  An accepted historical report remains readable while the current attempt keeps its own evidence.

- The branch belongs to the task and stays stable across plan edits.
  The producer or joiner prepares its checkout and opens or reuses the pull request when its task merges separately.

- Editing a plan preserves unaffected attempts.
  A role, model or agent edit applies to the next attempt, and the next brief uses the task's edited text.
  Cancellation of unmerged implementation requires a remote tag that Dispatch verifies reaches the retained revision.
  The tag stays available and the architect closes any pull request Dispatch identifies as obsolete.

- A review report carries its exact checked revision.
  A repeat review receives the previous report and revision for the same task.
  A GitHub review serves the repository's merge rules.
  The worker's Dispatch report supplies the task verdict.

- For a retained phase run, a CI settlement relays conclusions to the workers and moves no issue's phase.
  A settlement's check runs are ordered by each name's greatest accepted check-run id, never by timestamps; commit statuses, which carry no id, by `created_at` within each context.

- At merge, Dispatch checks standing evidence for every named test and review and an independent pass for each included implementation task, except in the architect-only experiment.
  The merger works on the assigned pull request at its recorded head under the repository's rules.
  Its retro can run alongside it and holds neither the merge nor the close.
  Dispatch verifies close from protected delivery, current check passes, closed children and the absence of open defects and requests.
  A defect found after delivery goes into the issue's next change.
  Cancellation and manual close convey neither delivery nor a pass.

- The daemon submits no pull request merge and changes no merge setting.
  A merger report can lead the daemon to read GitHub.
  The protected merge evidence comes from GitHub.

### The pure cores and their runner

- `internal/core` holds pure decisions.
  A transition reads no clock, database, network or random source and starts no goroutine.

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
  The retro has its own wait, independent of the merge and close.
  A pod-update message is no news.
  The lifecycle outbox delivers deadline wakes under tmux and Kubernetes.
  State, issue records and the CLI show each standing wait.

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
  An assigned pull request GitHub answers at another head fails the launch at once, charged; the attempt that spends the launch budget fails the claim under the cause `assigned_head_moved`.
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

- An admitted issue keeps its pod between turns.
  The daemon closes the pod of a child that left the workflow while its tree runs on only once a read of the workspace finds no unpushed work; the close deletes the pod and its volume, so durable work belongs in pushed commits or Dispatch.
  Worker launches, prompts, ends, accepted role notices and send-back prompts go through the outbox's worker lane to `notifications.legion.<token>.worker`, separate from the state lane.
  A prompt's result that the store did not take stays with the claim's machine, and a rebuild of the machine keeps it.
  The machine writes it only once the decision on that prompt's acknowledgement or refusal has run: in the same transaction as a later delivery write, which records the prompt's outcome, or alone at the end of a decision that makes no delivery write once the row holds the machine's state.
  The worker lane's five-minute tick also asks each machine to write its owed results that way, so an idle machine writes one within minutes of the store's recovery.
  A machine keeps an owed result at most a day; after that it logs the result as dropped and never writes it.
  The result carries an id that every write of it repeats, and the transaction that queues it records the id in `worker_event_ids` and queues nothing when the id is already there, so a write whose commit reply was lost and is made again queues one row.
  The worker lane's tick deletes ids a week old, longer than a machine keeps any owed result, so no id is forgotten while its result can still be written.
  Like an owed claim write, an owed result lives in the daemon's process, so a daemon that restarts before the store takes it loses it.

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

- The controller is the one persistent session, and hears a parked tree's decisions; among agents, only its grant may stop, retry or compact an agent, or give it a fresh session.
  Its `set_status` is fenced to the Dispatch sequence it read.
  A round its `replace_pod` opens replaces a pod only when a read of the pod finds no unpushed work, or when no path could read the pod's disk and a confirmation on record lets its workspace go.
  A replacement check that finds the project paused holds the round.
  The sweep checks the pause again after the workspace read; a launch checks it before that read but does not repeat the check afterward.

- A failed role-lane delivery is the daemon's liveness signal.
  The outbox can retry the notice until it is delivered or a delivery rule ends it.

- Dispatch, not the daemon, delivers comment mentions to roles: a comment on no ask is no fact.

- A repository's `.legion/roles/<role>.md` overlays or replaces a built-in role prompt but keeps its `Working with Legion` section.
  A launch's role file is one the daemon read from GitHub, and when a read fails a launch can carry the copy the daemon last kept (`readFile` in `internal/daemon/repository_role.go`).
  The daemon holds a commit for the default branch, learned from head reads and the pushes it hears, and while it trusts the commit it holds (`knownHead`) and keeps a copy of a role file at it, `readCurrent` gives a launch that copy instead of reading the file from GitHub.
  A 404 saying GitHub knows no such commit is not evidence that the role file is absent (`commitUnknown` and `roleFileMissing` in `internal/daemon/repository_role.go`).
  The daemon trusts a held commit for at most an hour from when it learned it (`knownHead`), so a push it never hears steers role-file reads to an older commit at most until an hour after the daemon learned the commit it holds; other events, such as a heard push, can end that trust sooner.
  The boot gate checks that Oh My Pi resolves every task agent and skill that Legion's role prompts and pi-legion's shipped skills and agents name (root `ARCHITECTURE.md`, "Skills, in `skills/`").

## Build and deploy

`legion` builds under the root `go.work` and Bazel; a merge to `main` releases it through `.github/workflows/release.yaml`, tagged `legion-v<version>`, when `.github/scripts/release-plan.sh` finds a new version in the commits since the last public release, from their Changie fragments or from those of them on Legion's paths, by their types and the patch paths they touch.
`release.yaml` builds the same worker image for pushes to `main` and for manual test runs on other refs.
An issue's agents run as tmux panes on one host (`docs/deployment.md`) or in one Agent Sandbox pod per issue (`docs/kubernetes/kubernetes-runtime-the-go-daemon-on-agent-sandbox.md`).

## Where to start

- `internal/daemon/daemon.go`: how a legion is assembled.

- `internal/intake/task_issue.go` and `internal/daemon/task_reconcile.go` are the task intake and reconciliation entry points.

## Component notes

`.dispatch/architecture/daemon.md` at the repository root is this module's note, with `scripts/e2e/`, the live proofs.
`daemon-api.md`, `daemon-identity.md`, `daemon-state.md`, `daemon-supervision.md`, `daemon-workflow.md` and `workspace.md` beside it describe its parts.
