# Legion daemon architecture

`packages/daemon` is the Go module `github.com/sjawhar/legion/daemon`: the Legion daemon and the `legion` CLI.
The daemon is Legion's deterministic half: it hears Dispatch and GitHub events through Envoy, decides each issue's phase, supervises the agents, and holds the issue record and the credentials.
Agents call its API through the `pi-legion` plugin, or `claude-envoy` under Claude Code; it writes no code itself.
`docs/site/src/content/docs/legion/concepts.md` describes the workflow as people see it.

## Shape

The daemon is one pipeline, and each stage has one home:

- An Envoy delivery, an API write or a supervision event becomes a fact in `internal/intake`.

- The workflow (`internal/workflow`) decides, inside the same transaction, what the fact does to the issue record, with the pure rules of `internal/classify`.

- Supervision (`internal/supervise`) starts, watches and stops the agents the record calls for, through a runtime (tmux or Agent Sandbox) and each agent's `legion worker-shim`, which dials the daemon's worker stream.

- Clients carry the daemon's own writes out to Dispatch, the Envoy listener and GitHub.

## Invariants

- Every fact applies through `intake.ApplyFact`, which commits the event's processed mark with the workflow's changes before the message is acknowledged: delivery is at-least-once and unordered across topics.
  A first-seen fact that is unspent, or a refused production-check report, leaves no mark, so a later delivery is judged again.

- Facts still apply one at a time: admission can write records of a different tree.
  The runner takes the pool's fact gate before it borrows a connection, then takes the exclusive project barrier before any other database lock in that transaction.
  The exclusive barrier also takes the older database-wide lock, so daemons of different releases still exclude each other during an upgrade.

- `internal/issuelock` is taken before the project barrier every fact applies under (`internal/treelock`, through `store.TransactScoped`) and never while that barrier is held: an acceptance holds its issue's lock while its fact waits for the barrier.

- One daemon serves a project: one Deployment replica, `internal/registry` on a state directory, `store.ProjectLock` on a database.
  A second daemon on one state directory would take over the worker-stream socket, and `internal/issuelock` locks only within one process.
  After the hold and the migrations, each boot takes its project's next leader epoch (`pg.Pool.TakeEpoch`), and each write's opening batch reads it under the gate's shared key: a write of an older epoch commits nothing, and its daemon exits with status 1, so a daemon that outlives its hold writes nothing after a newer boot.
  Only the migrations, the epoch take and the claim index build write without that gate.

- The daemon's Postgres tables are its alone, and its schema is embedded and forward-only, so it migrates with nothing but itself.
  It brings the schema forward before it serves, and builds the indexes of `claims` in `store`'s `claimIndexes` beside the serving API rather than in a migration (`store.Store.BuildClaimIndexes`): a migration runs before the daemon serves, where an index build would stop every claim write while it reads the table.
  That holds for each migration after the base of `store`'s guard (`TestEveryMigrationAfterTheBaseLeavesTheIndexesOfClaimsAlone`); some migrations in the base build indexes of `claims`, `20261205105245_claims_reads` among them.
  The newest of them, `20261211045931_issues_lingering_roots`, builds `claims_issue_lifecycle`: claim writes wait for it within the migration step's own bound, and an operator may build it beforehand with `create index concurrently`, which the migration then skips.

- The rules that decide what an event does to the record are pure functions (`internal/classify`).

- One state machine per role claim (`internal/supervise`) is the only place process facts, agent facts, timers and API requests meet.
  It holds its lock through each runtime call, so an event during a relaunch meets the claim the relaunch left.
  It reads no configuration and knows neither the worker stream nor a runtime's implementation; a runtime reports process facts only.

- Every start of a step an agent holds (any step but a merge or a step the owner does), a re-admitted tree's promoted worker included, waits until the step's logical agent and its actual claim are free, so a phase worker's agent does one step at a time.

- `internal/claim` imports no Legion package but `fault` and Envoy's `listenerwire`, whose generated `LegionProjectToken` is the one rule that turns a project key into a claim's project token, and `internal/paneuser` only small helpers: many packages name claims and the pane user, and declaring either in one of them would make it the root of the rest.

- `internal/stateevent` holds the state event shape, since `record`'s tests import `store`, so `store` cannot import `record`.

- Under `runtime.tmux.pane_user`, each pane's own command starts its shim as the pane user, and every act the daemon may no longer make in its own process crosses to the pane user through one bounded protocol: `paneuser.Switch` runs `sudo -n -E -H -u <pane user> -- <legion> worker-shim host <op>`, and each op and each answer line has a bound.
  Both run under the one sudo rule the operator writes, which admits `<legion> worker-shim` and nothing else; the daemon never installs it.
  Without a pane user, a pane reads every key the daemon reads.

- The daemon shares repository visibility reads across its project: a role's leak guard asks the daemon's API with its launch's boot token and generation, and the daemon answers only for a repository it serves, since its App can see repositories a role's App cannot.
  A public answer the daemon shares lasts one hour, and a private or internal one, in the daemon's keep or the guard's own, at most two minutes from the GitHub read.
  The leak guard falls back to its own reads when the daemon gives no answer, and its fresh reads bypass both its own kept answers and the daemon's.

- Go is the source of truth of the API: `packages/contracts/src/legion-api.ts` mirrors `internal/api`, and its golden fixture holds the two together.
  A key or value a contract entry adds to the state is held back from a caller below that entry, so an older caller reads the shape it knows.

- The daemon imports Envoy packages only from outside Envoy's `internal/`, which Go bars to another module.

- The daemon reads the typed blocks of a stored Dispatch document only from Dispatch's own reads of them, the version read with its blocks (`dispatch.Client.VersionBlocks`), the changes read (`ArtifactChanges`) and the results read (`IssueResults`), never by parsing the document's Markdown.
  The daemon and Dispatch deploy apart, so Dispatch's build can be newer than the daemon's, and a Markdown reader older than the Dispatch that wrote a version drops each block it cannot read and reports nothing.

- The daemon declares its contract number to Dispatch on each request it sends (`dispatch.New`), at boot and every 5 minutes after, paused or idle (`declareContract`), with the boot's credential.
  Dispatch's list gate reads the contract it last recorded of each daemon, so a declaration lost to a Dispatch that recorded none, or a record a rollback of Dispatch left, is set right without a request that a paused daemon would never send.
  The period is a fixed constant of the build, because Dispatch holds that record as a lease of two such periods.

## Decisions

### The workflow

- The daemon alone starts phase workers, and an architect hands code, tests, reviews and merges to them rather than starting their processes itself; phase state lives in the daemon's record, not in GitHub or Dispatch labels.

- A worker asks for a phase move through `handoff_complete` or `request_backward_move`.
  An architect moves phases through `sign_off`, `release_children`, `rerun_child`, `close_root` and, from accepting, `request_backward_move`; so do a person's Dispatch status write and the controller's `set_status`, and the workflow acts on GitHub's review and merge events.

- The daemon sets back a session's Dispatch status write on a running root, and a tree session's write on its issue apart from an owning architect's narrow exceptions on a child (`sessionStatusWrite`, `internal/workflow/engine_dispatch.go`).
  A controller may park merged verification and resume it without dropping checks.
  Neither a session nor a controller can close it with a status write.
  A person's manual close does not record a check pass.

- Only an architect grant may `release_children`, `rerun_child`, `sign_off` or `close_root`; the first two reach only issues below that architect's own.

- Legion admits a root, or an orphan as a root of its own, only when it carries the `legion` label, so it can share a Dispatch project with people and other agents; a child runs under its tree without the label.
  `admission_cap` caps the counted slot holders, roots and children alike; under the main admission rule, P0 issues hold slots outside it, under a bound of their own.

- The design gate is the tree root's, and decisions are nodes of the spec.
  A closed gate holds a merger's start; closing it over a merger already running sends a notice and moves no phase.
  The daemon publishes each unfinished issue's tree gate state to Dispatch, an unknown state when its tree root is unavailable, and retries the publication through the outbox.

- Handoffs are Dispatch records, not commits, so the branch carries only work.
  A worker's `handoff_complete` carries its report, and the completion route writes the record itself, under the session the claim registered and keyed by the completion, before it applies the fact:
  a retry after a lost answer advances nothing twice, and a retry with another report of a completion the workflow took is refused (`HANDOFF_RETRY_CHANGED`).

- The plan is the issue's `plan.md`.
  It may hold several tasks, but one task needs every other task, directly or through the tasks it needs, and only that task's work merges.
  Legion refuses a task that names an owner or is a part of another task, so it starts no sub-owner.
  A built-in tester, reviewer or acceptance step follows the implementer that opens its pull request.
  A custom check can omit implementation when it reads one input and does not merge the issue's work.
  A plan may omit testing and review steps.
  When a plan has them, the engine uses the stored step type to decide which steps attest.
  The owner's sign-off does not attest.

- The tasks of an issue each keep their own state, and independent tasks run at the same time, each in a working copy of its own;
  the issue's phase sums up where its tasks stand rather than naming one task its only work.
  For a task with implementation, the daemon records the input revisions and names them in the implementation brief.
  The implementer prepares the branch on origin and merges those revisions.
  A custom check without implementation reads its pinned input in the issue's working copy without preparing a task branch.
  An input's own last pass lets a dependent task start but does not make the input done.
  In a task without implementation, each testing or review step records the input commits it reads.
  In a task with implementation, those steps attest only that task's own work.
  A failed attestation sends back only the work it names that has not reached its protected base.
  For delivered work, the daemon keeps the failed verdict and report and records an issue defect instead.
  If a step has already ended, its late failure of delivered work does not send the reporting task back either.
  The separate `task_attestation_read` outbox row checks which input revisions the head of the task's last pass contains.
  It makes no GitHub writes.
  A failure of an input already reworking the head the attester read does not restart the input.
  The worker of its last implementation step gets the report in an Envoy message, and the report stays with that step's task text for the same head even if the input moves back again.

- A task's branch is given under a lock on its generation's task rows:
  the first task to start takes the issue's branch, and each other task a branch named for its slug.
  GitHub keeps a branch and its commits whatever becomes of its task, so a generation never gives one name twice.
  The one exception keeps a plan of one task on the issue's branch:
  while every name the generation gave went to the sole task of a plan of one, a later version that again holds one task gives that task the issue's branch.
  Assigning a branch name does not create the branch.
  The default pull request base is the issue's default branch, but the implementation handoff does not refuse another base.

- A later version that removes a task with implementation work is refused whatever the task's state, but done or left.
  The same check applies before a run's first step, including plans waiting for a parked child to restart or for another tree to release it.
  The first step keeps an earlier owner's plan if the replacement omits unmerged work, and tells the receiving owner why.
  Implementation work is a task's own branch, pull request or run, including unmerged work that the record still attributes to that task from an earlier run.
  Removing that work needs the owner's recorded disposition of it, which this release cannot take, and a removal without one would leave nothing of what became of the work.

- A step run's task, generation, place and start count are fixed when the run is recorded, and so is its role; the run holds its own claim, entry, task text and pull request.
  A late report that names its entry keeps the run it was for, and an answer about a run reads that run: no reader infers a worker from the number of tasks or from a role's latest report.

- A review-App review decides its round only where the daemon's record of its submission names it under the reviewer's claim and session (`submit_review`, table `submitted_reviews`), at the head the record held when it posted the review, since GitHub rewrites a review's `commit_id`; the review carries no footer.
  Under a project's `review_on_github: comment` none decides, since one App then writes and reviews and GitHub lets no author approve its own pull request.

- A CI settlement relays conclusions to the workers and moves no issue.
  A settlement's check runs are ordered by each name's greatest accepted check-run id, never by timestamps; commit statuses, which carry no id, by `created_at` within each context.

- The daemon submits no pull request merge and changes no merge setting: the merger merges its issue's pull requests at the head it read, under the repository's own rules.
  The merging agent closes the issue's other open pull requests that its merge made obsolete and reports those closes.
  The daemon neither closes those pull requests nor posts an automatic close comment.
  A merger report is a request to read GitHub, not merge evidence on its own.
  The read and GitHub's delivery apply the same merge fact.
  The controller's existing wake names overdue merge tasks from the daemon's record, so the controller can ask the merger to check GitHub when neither delivery arrived.

- Dispatch's `check.state_changed` events decide a tester's move out of testing where the tester's test record carries a check states serial; a record with no serial, as a Dispatch that stores no serial writes it, is decided by the tester's pass or fail.
  A step of a role the issue's plan defines whose plan type is `testing` is a testing step too: the daemon writes a Dispatch `test` record for its completion, built from the completion's head and verdict under the step's session, so the same switch decides it, and a step of any other plan role writes no record and moves on its verdict.
  The workflow core decides the move (`core/workflow/testing.go`) on what the record holds at the head the tester tested: the engine only holds each event's state, head set and serial and raises the core's testing event, and the daemon carries out the rows the core asks for.
  The engine holds each event whether or not it has recorded the issue, so an issue's first testing move reads the states Dispatch published before its record.
  So every issue of the project costs rows, recorded or not: one `check_state_sets` row per repository and head, one `check_states` row per repository, head and check, and one `check_state_through` row, the highest serial through which the daemon holds every serial of the issue.
  A serial held above one the daemon has not applied waits as a `check_state_serials` row, and the put that fills the gap raises `check_state_through` past it and deletes its row, so an issue whose events come in order keeps no `check_state_serials` row.
  Nothing prunes the other rows.
  The move reads nothing of Dispatch: it waits until the daemon holds every state event through the serial of the tester's test record, then for the tested head's set of checks, then for a conclusive state of each check it reads.
  It decides that the pull request left the tested head only on a GitHub read sent after the tester's report, so a CI check that has not ended at the tested head waits for such a read: the report, or a head move while the move waits, queues a `testing_head_read` outbox row due 30 seconds later (`internal/daemon/testing_head_read.go`), which reads the pull request unless a read sent after the report is already recorded, up to five attempts, and at that bound the core holds the task in testing and tells the architect.
  A report that waits also queues a `testing_wait_bound` row on the board lane, due `StrandedReleaseWake` (10 minutes) later, since a wait no event ends would hold the task with nobody told; a row on the role-message lane would hold the issue's pod for the whole bound.
  At the bound, while that report still waits, the architect is told once where it waits; nothing moves, and an event that comes later decides as usual.
  A tester's report on a serial record of a step its task already left is taken or refused as the same report with no serial would be, and the states the daemon holds at its tested head when it is taken decide it then: a failure records a defect of each merged input it names, as a late failed verdict does, and a pass or a failure of work not on main records nothing.
  Where those states are not all held, or no head holds them, the architect is told once and nothing is kept, since no later event reads a step its task left, and a rejoin may clear that row; nothing moves either way.
  A failure of work on main ends the tester's step at the state event, after the report's own, so a load reads that end and its defects back into the row's mark of a failure on main (`completionFindings`, `workflow.RestoreMergedFailure`): a task that merges still ends that step failed when its gate opens after a restart.
  A read sent before the tester's cleanup push and answered after the report can still show the head before the push, so the proof is when a read was sent: the per-issue read, the `testing_head_read` row and the `conflict_confirm` row record, beside the head GitHub answered, when they sent their request (`pull_requests.sent_read`), and the core and the `testing_head_read` row compare it with the report to the millisecond, so neither takes a read the other does not; a read that records no send time proves nothing, and the row reads instead.
  The boot's catch-up reads, before the durable consumers start, the event log of each issue the workflow records that is neither done nor lingering, after the issue's durable cursor `issues.check_states_seq`, and passes over an issue whose cursor has reached the last sequence the boot's listing names (`internal/daemon/check_states_catchup.go`).
  It reads no issue the workflow does not record.
  An issue the workflow records after the boot, or brings back from done or a linger, has a log no boot read: the write that brings it in queues a `check_states_read` row on the documents lane (`internal/daemon/check_states_read.go`), which reads that log from the issue's cursor page by page as the boot does, so a state event Dispatch appended while the daemon was down reaches the testing move's fence with no restart.

### The pure cores and their runner

- `internal/core` holds the pure cores, the workflow core (`core/workflow`) and the composed step (`core/daemon`): a step reads no clock, database, network or random source and starts no goroutine, and the packages under `internal/core` import only `internal/core`, so tests can exercise each step as a function of its state and event.

- `internal/corerun` is the one runner of the cores and holds no core's rules: it applies each event once under its subject's lock and key, commits the next state with the effects in one transaction, carries each effect out and delivers the obligation points, through the one `corerun.Core` interface a core's adapter implements.

- `internal/corerun/workflowcore` is the workflow core's adapter: it loads an issue's state from the daemon's tables, writes back what a step changes, and carries each effect through the engine's own writes, which it reaches through an interface of its own (`Engine`), the port.
  Imports run one way: the adapter imports neither `internal/workflow` nor `internal/daemon`, and `internal/workflow` imports no adapter but takes its door to the core as an argument of `workflow.New` (`workflow.CoreDoor`), which the daemon builds over its runner and a test over `internal/workflow/workflowtest`.

- The composed step (`core/daemon`) gives each event to the core that owns it and holds the one table of obligations, `core_obligation_tables`, that every core opens, closes and withdraws through `core.Open`, `core.Close` and `core.Moot`: a core stores no deadline or point, and the table alone times an obligation's work point, its owner's and the controller's notices and its outage.

- An obligation's points are outbox rows of kind `core_point` on a lane of their own (`record.LaneCorePoint`), each due at its point's runner time on the core's clock: a point must apply within the runner's allowance of its time, so it waits behind no start or notice, and a project's pause holds none, since its event starts no turn.

### Agents, workspaces and pods

- A claim keeps its session across restarts.
  Supervision records that a role took its delivery before it asks admission to run another pass.
  On a normal stop, supervision waits for this work before the daemon closes the store.
  Work that is still in flight at the shutdown's drain deadline is cancelled.
  A notice goes to the nearest architect at or above its issue whose claim holds its role, else the tree root; child status and close notices start at the parent, and catch-ups and owner-step notices stay with the issue's own architect, in order across a relaunch or an idle release.

- The daemon sends no task on its own because an agent is silent.
  An agent between turns with no task gets its task through its plugin, which asks the daemon for it (`POST /legion/v1/claims/task`), and the daemon answers from its record: the task delivery the claim holds, the phase's resume task, or the owner step of an acceptance its architect owes.
  So a phase worker's task names as its floor the plugin contract that asks; a session registered below that floor is never sent the task and does not fall back to the older plugin: the daemon relaunches it onto its own plugin, whose ready gets the task, and a session no relaunch can move (a Claude Code worker under Kubernetes runs its image's plugin) keeps the task owed.
  At boot, a live claim below the floor that owes its step and runs no turn is given its recorded task with the floor the same way.
  The floor refuses no registration: the task alone waits for a process on a plugin that meets its floor, and the stale-plugin rule still refuses, as before, the registration of a session whose launch installs a plugin other than the daemon's.
  An `owner-step` notice is an Envoy notice and carries no floor.
  `worker_silence_minutes` bounds only the controller tick's `silent` list, the stalled-tree measure and the backstop of a released acceptance owner, whose pod runs no plugin to ask; `worker_background_hours` bounds only the tick's naming of a worker whose own background work runs on.

- A phase worker may declare a wait, only on its own current run, up to 24 hours from when the daemon records it; a wake time that has passed is due at once.
  The daemon checks the claim's own session and secret, and records nothing for an invalid text, time, session or run.
  While the wait stands, the daemon's owed answer names it, so the session's phase reminder sends no ordinary reminder and asks for no task (`packages/pi-shared/ARCHITECTURE.md`), the daemon answers no task to the plugin's ask before the wait's time, and the daemon sends no backstop wake.
  The wait survives a restart of the same session, an idle release and a pod update.
  News that reaches the session, by its own report or by a delivery, message, followed topic or CI result that wakes its released pod, new work, its wake time, a later declaration or a fresh session ends it, and so does whatever ends the phase step it waits in: the run's end or completion, a hold or stop of its task, a new generation, the issue leaving the workflow or its tree closing.
  The wait of an open retro of no phase of the issue's current run, beside the merge or after the close, belongs to its own retro run: that run's end, a new generation or a fresh session ends it, never the merge, the close, its tree's linger or a hold of its task at the merge, and it holds neither the merge nor the close.
  A pod-update message is no news.
  Each delayed end checks the declaration's id, so it never ends a later declaration.
  The lifecycle outbox delivers the time wake under tmux and Kubernetes alike.
  State, issue records and the CLI show each standing wait.

- The roles of a prepared task share its branch's working copy.
  The reviewer reads the head and base recorded at launch, not the working copy's moving head.
  The built-in reviewer uses an active assignment from its tree's architect (`assign_review`) in preference to its task's pull request, even if the latter is open.
  The assignment is active only while the issue's generation, its tree's run, and its own pull request still match the assignment's basis.
  When the reviewer names a pull request, a matching active assignment supplies the head.
  An unnamed submission still targets the task's own pull request.
  A confirmed submission clears the exact matching assignment in the transaction that records or reads back the review.
  Returning an identical confirmed review also fulfills an assignment of the same pull request at the same head, without another post.
  To replace an unfinished side review, assign the pull request of the task the reviewer serves.
  When `submit_review` completes that replacement, subsequent launches read the task's pull request at its current head.
  An issue can record or link an assigned pull request without changing the assignment.
  The launch reads that choice in one snapshot, so the head that fences delivery is the head it reviews.
  An assigned pull request GitHub answers at another head holds the launch, charged nothing, until the architect's next assignment or three hours and five minutes from the launch, five minutes past the longest Envoy keeps a role message for an absent holder;
  then the launch fails, charged, under the cause `assigned_head_moved`.
  Recording an assignment retries a reviewer failed under that cause and no other failed reviewer, so repeated assignments cannot restart a crash-looping one.

- The issue's working copy and every task's working copy share one clone of the repository; a task's working copy is a jj workspace of that clone.
  Every role gets the issue's working copy as `LEGION_WORKSPACE`, and a step finds its own from its task's branch:
  the issue's working copy for the issue's branch, and a sibling named for the branch for any other.
  The daemon's delivery of a task changes no working copy.
  The daemon queues no standalone issue-branch creation or reset.
  The implementer runs `legion working-copy --branch <branch> --from <revision>` in its own turn to prepare its branch and print the working copy's directory.
  The command creates a missing branch on origin at that revision, or at the head of origin's default branch if `--from` is omitted.
  A next change's implementer on the issue's branch instead gets `legion working-copy --branch <branch> --base <base> --merged-head <commit>`.
  The commit is the merged pull request's final head, not the merge or squash commit.
  The command creates a missing branch at the base or resets an existing branch there only if its tip is the merged head or one of its ancestors.
  It refuses to move the working copy if the move would leave unpushed work behind.
  The command reports branch creation and reset failures to the agent.
  The issue record and `legion state` show no branch refusal.
  The tester and reviewer reuse the working copy the implementer prepared.
  A change to the shared clone takes the clone's lock, and a task's checkout takes its own working copy's lock and lets the clone's lock go before it writes files, so one task's checkout does not hold the clone's lock while it writes files.
  Removing a task from a plan does not remove its working copy.
  On tmux, issue-wide removal still removes the task working copies before the issue's own, in the daemon's process without a pane user or in the pane user's bounded helper.

- A role's start warms the workspace's codegraph index under one lease, and roles query the index rather than index it themselves.

- Under Kubernetes, one pod per issue runs every role in one container under one memory limit, in gVisor or a GKE Sandbox microVM; near the limit, a gVisor pod's launcher kills the processes `internal/memoryguard` chooses.
  The pod's volume holds the clones, workspaces, `$TMPDIR` and caches; home and `/tmp` go with the pod.
  The pod's launcher runs watchman as jj's file monitor for the issue's workspace, for the pod's life, in namespaces that cover every directory a role's namespace covers: any client of watchman's socket can have it run a command, and every role reaches the socket.

- A fresh clone checks that every object its refs reach is there, or takes the repository cache's check of exactly the history it received in place of its own.
  The cache checks that history in a repository of exactly the files its `/tar` streams, once for each snapshot, and names the snapshot's digest on each `/tar` of it; a pod skips its own `git fsck` only where its clone holds that digest's refs, packs and indexes and no other ref.
  This trusts the cache no further than the pod already does, since the pod takes the cache's indexes to name every object it reads.

- Idle release first checks that no unpushed work remains, then ends the role processes and keeps each claim's session, phase and pending task.
  It deletes the pod and, unless a microVM keeps it, the volume, so durable work belongs in pushed commits or Dispatch; the next wake resumes the claim.
  Worker launches, prompts, releases, ends, accepted role notices and send-back prompts go through the outbox's worker lane to `notifications.legion.<token>.worker`, separate from the state lane.
  A prompt's result that the store did not take stays with the claim's machine, and a rebuild of the machine keeps it.
  The machine writes it only once the decision on that prompt's acknowledgement or refusal has run: in the same transaction as a later delivery write, which records the prompt's outcome, or alone at the end of a decision that makes no delivery write once the row holds the machine's state.
  The worker lane's five-minute tick also asks each machine to write its owed results that way, so an idle machine writes one within minutes of the store's recovery.
  A machine keeps an owed result at most a day; after that it logs the result as dropped and never writes it.
  The result carries an id that every write of it repeats, and the transaction that queues it records the id in `worker_event_ids` and queues nothing when the id is already there, so a write whose commit reply was lost and is made again queues one row.
  The worker lane's tick deletes ids a week old, longer than a machine keeps any owed result, so no id is forgotten while its result can still be written.
  Like an owed claim write, an owed result lives in the daemon's process, so a daemon that restarts before the store takes it loses it.

- Before an update round suspends a pod, each member's claim durably records the replacement, its old incarnation and the pod's UID, because shutdown can report a turn's end before the runtime sees the pod displaced, and that end must not retire the task the resumed session still needs.
  The claim's state machine restores the record when it is built, before a timer or event can settle the task, even after a refused write; claim writes within the daemon's process keep it, and letting the held process go clears it.
  The sweep reconciles it apart from the replacement notices, which a success may already have deleted.
  An act that was not made releases it durably before work is sent or retired; a made or uncertain act keeps it until the pod is displaced.
  It reaches no API, tool or state projection.

- `git_base_url` is a deployment's defence, not a boundary: a role can rewrite its clone's remotes.
  A `git_ca_file` bundle is trusted only for that base's scheme, host, port and path prefix.

- The worker image is public and ships no Claude Code, whose license grants no redistribution, and no Chrome: a pod downloads each when it needs it.

- Never give a test or a migration the database `OMP_SESSION_SQL_DSN_FILE` names: it is the live sessions database every pod shares.

### Credentials, the controller and prompts

- The daemon serves a repository only where both role Apps are installed.
  Legion's roles that write an issue branch act as the implement App and its other roles as the review App, so no role holds the other App's token; the split is a defence, not a boundary against code one role of the issue plants for another to run.
  A project's `github_apps.one_app_for_both_roles` gives up that split: every role acts as the one App; with a key each role's token holds its own role's permissions, and an App on `token_command` gives every role what its command's profile releases, which the daemon does not narrow to the role's set.
  A role an issue's plan defines acts by its type: the implement App for the type implementation, the review App for any other.
  The `gh` shim picks the credential for the owner a command names, so no agent supplies a token; the jj overlay and `legion git`, not roles, write commit attribution.

- The controller is the one persistent session, and hears a parked tree's decisions; among agents, only its grant may stop, retry, suspend, resume or compact an agent, or give it a fresh session.
  Its `set_status` is fenced to the Dispatch sequence it read, and its `replace_pod` replaces a pod only when no unpushed work remains.

- A failed role-lane delivery is the daemon's liveness signal, not a worker's recovery task: the outbox keeps and retries the notice, and the supervisor resumes a released claim on its next wake.

- Dispatch, not the daemon, delivers comment mentions to roles: a comment on no ask is no fact.

- A repository's `.legion/roles/<role>.md` overlays or replaces a built-in role prompt but keeps its `Working with Legion` section.
  A role file with an invalid mode falls back to its last good copy, and with no copy the launch fails; the controller reads its repository's skills at the same commit as its role files.
  A launch reads its role file at the commit the daemon holds for the default branch, learned from a head read that names the commit the newest push heard to the branch left it at, or comes an hour after that push, and then from each push that follows that commit.
  So launches before a push has been heard since a launch first read the branch read the head and the file, the first launch of each role after a following push reads the file once and the controller walks its skills again at the new commit, and launches between pushes read nothing.
  A head read naming another commit within that hour is GitHub's lag behind the push: the launch reads the head once more a few seconds later, and the daemon learns nothing from a read that still lags; a 404 saying GitHub knows no such commit is read once more and then fails the read, never meaning no file.
  A push that does not follow the held commit, a deletion of the branch, or an hour since the daemon last learned the commit sends the next launch back to the head and the file, which bounds how long a push the daemon never hears leaves a launch on an older file.
  The boot gate checks that Oh My Pi resolves every task agent and skill a prompt names (root `ARCHITECTURE.md`, "Skills, in `skills/`").

## Build and deploy

`legion` builds under the root `go.work` and Bazel; a merge to `main` releases it through `.github/workflows/release.yaml`, tagged `legion-v<version>`.
`docker/worker.Dockerfile` builds the worker image, `ghcr.io/cybermonklabs/legion-worker` (`.github/workflows/worker-image.yaml`).
Agents run as tmux panes on one host (`docs/deployment.md`) or in one Agent Sandbox pod per issue (`docs/kubernetes/kubernetes-runtime-the-go-daemon-on-agent-sandbox.md`).

## Where to start

- `internal/daemon/daemon.go`: how a legion is assembled.

- `internal/intake/facts.go`, at `ApplyFact`: the fact path.

- `internal/workflow/table.go`: the phase transition table.

## Component notes

`.dispatch/architecture/daemon.md` at the repository root is this module's note, with `scripts/e2e/`, the live proofs.
`daemon-api.md`, `daemon-identity.md`, `daemon-state.md`, `daemon-supervision.md`, `daemon-workflow.md`, `workspace.md` and `kubernetes-runtime.md` beside it describe its parts.
