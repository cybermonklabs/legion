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

- Durable notice and status-reason rows keep raw intent, their original row marker and their existing HTTP key.
  One function normalizes the complete marker-bearing text for both canonical measurement and transport; the durable payload keeps its raw line endings.
  Dispatch's notice receiver owns escaping party addresses and appending bounded artifact-refusal data before the ordinary comment transaction.
  The public `dispatchbody` package exposes that same interpretation for new-reason acceptance; queued rows are not re-admitted by a newer daemon.
  A receiver that does not serve the notice route leaves the row pending, and a pending status reason holds only that issue's later status rows.
  The fixed intake fence and generic comment callers keep the ordinary comment route.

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

- A Claude Code launch that names its claim takes ownership of its session before the launcher reads the session's saved files: claim, session, launch generation and an id of that one opening, in a row of the session table.
  Each of its saves reads that row in the transaction of the write, and is refused where another opening owns the session.
  A new opening adds an empty line to the row of each of its files, or makes the row, so a launcher that compares only a row's byte length with the one it last saved finds that the row moved.
  For the same reason each of its saves leaves the row longer than it was.
  After a shorter rewrite of the file that takes one empty line for each byte that is missing, about 60,000 after a rewrite that cut out 60 kB: fewer and longer lines would do only if every reader of the row, Claude Code's own included, skipped them too.
  A launcher of a release without this ownership that starts late, and reads the rows only after a later opening took them, can still save over them.
  In the same transaction the opening adds the whole lines of the transcript and of the host-record file that the row lacks, up to the first one that is not valid UTF-8 or holds a zero byte, and before the agent starts it writes the row to the file.
  So the file begins with the exact bytes of its row, except where the two really differ and the local file is taken: the first save then replaces the row.
  Where a transcript and its row really differ, each with a line that the other lacks in that place, the one whose file was written later is taken: after a rewrite, the disk of a lost node can come back as it was before it.
  The launcher logs both lengths, both times and which one it took; the local file stays where the times are equal or the row has none.
  At a start the time of a row never goes back: a row that takes lines from a file, or takes the place of one that is only its beginning or is cut inside a line, gets that file's time where that is later.
  A file that holds exactly the bytes of its row, empty lines included, was put there by a start, and the row keeps its time: a start that fails after that does not make the conversation look newer than its workspace.
  The keeper maps the byte offsets of a file to those of its row, which the empty lines shift.
  The names of its three files are part of that ownership: an opening that names other files is refused, so the names are fixed from the first release on.
  The host-record file ends in `.ndjson`, since readers of the session table take each row that ends in `.jsonl` for a conversation.
  The row of the host-record file is replaced only while it holds no record, because each record says that something was handled.
  A start writes the saved records back where the local file is missing or does not begin with them.
  A running keeper neither saves nor confirms a file that is shorter than the saved records or differs from their last 4096 bytes.

- Before a requested save answers that transcript rows or host records are saved, it reads them back from the database and compares them with the file.
  On one connection it reads back only the records behind the prefix that it confirmed last, where the new prefix extends that one; a new connection starts again from the first byte, since it can reach a restored database.
  The receipt of a row names its session, journal, transcript incarnation, launch generation and opening.
  The save socket takes rows of the keeper's own transcript and a prefix of its own host-record file, and refuses a row of any other path.
  An opening that another one replaced gets no receipt and saves nothing more.
  A new opening notes a transcript write by a launcher that takes no ownership, as during a rollback, and each later opening reports it until the host acknowledges it with a checkpoint that is saved.

- The Claude bridge reports a sent person's input as withdrawn only when exact lifecycle evidence says it was cancelled before starting.
  Otherwise a Stop returns outcome-not-known without listing it as withdrawn.
  A line that repeats an input (`repeats`) is a later copy of the same message.
  It takes the place of a copy that still waits, or that went to Claude Code and has no answer yet: that copy's own line then ends as `repeat_pending`, so Claude Code gets the message once.
  Two connections are read in no fixed order, so a message's first line can also come after its later copy.
  The later copy then keeps its place, and the first line ends as `repeat_pending`, or with the answer that a Stop already gave.
  A later copy of a message that Claude Code confirmed is refused as `repeat_pending` and never queued, so the plugin gives it back and finds the message's line in the transcript when it comes again.
  Claude Code can echo an input and then drop it, so an echo confirms nothing by itself, whenever it comes: it is only noted, and it counts once Claude Code has started the input, has said that the input completed, or has named it in a result that ran a turn, also after its step.
  An input that Claude Code dropped stays dropped, also when an echo of it comes after that, so a later copy goes to Claude Code.
  An echo of a message's first line with no other word can also mean that Claude Code had the input before, so the bridge refuses that line as `repeat_pending` and ends its step.
  It still counts the message as with Claude Code: a later copy waits for what Claude Code says of it, and a Stop that caught the line says that the outcome is not known.
  An input whose step ended without either stays open.
  Its answer can come at any later time or never, so it gives its place at its connection back; a connection has 64 places, and reads no further line while messages that wait hold all of them.
  Claude Code's later word that it dropped such an input makes the message not taken, and a Stop answers outcome-not-known.
  A Stop withdraws a message only where Claude Code never got a copy of it or confirmed that it dropped each one, and its answer names the first input of each withdrawn message (`withdrawnInputs`).
  A later copy of a message that a Stop answered gets the Stop's answer, `withdrawn` or `not_known`, and does not run; once Claude Code says that it dropped each input of the message, `not_known` becomes `withdrawn`.
  Where a copy names an input that this bridge never had, as after a move to a new pod, a Stop answers outcome-not-known, since the first copy may have run at the earlier bridge.
  A connection that asked for no capabilities gets `withdrawn` for each person's message that a Stop found with Claude Code, and never `not_known`: a plugin that does not ask takes that for a failed delivery, and the message would come again after the Stop.
  It gets `repeat_pending` only for a line that names an input (`inputUuid` or `repeats`), and such a plugin names none.
  Stable input UUIDs prevent a repeated tuple from creating another synthetic turn, and capability-negotiated inbox replies are correlated by request id so an unsettled repeat cannot block later mail.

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

- Each Go write of a session's row also writes the row of its id and the references of its blobs, by the rules of Oh My Pi's store and in the same transaction, where the database holds those tables (`keys` in `internal/ompsessions/ompsessions.go`).
  Oh My Pi and Legion find a session by the first, and Oh My Pi keeps a blob by the second.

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

- Each role message, and each question who holds a role that a sender or the clear of a session rests on, goes through `notify.Roles` to the one side that serves the roles.
  The daemon builds it on the Envoy listener, for the outbox and for the clear of a session alike, in one place (`roles` in `internal/daemon/daemon_credentials.go`), and only that place chooses the side.
  A sender asks it one thing about that side, `WaitsForAnswer`: whether a send without an answer can still reach its role.
  The controller's check (`internal/controller/liveness.go`) asks the listener with a request of its own.
  `internal/notify/role_answer.go` reads the answers of Envoy's role service, the other side that can serve roles, and nothing builds the daemon on that side.
  The state topic, the worker topic and a direct message to a session are no role messages, and go to the listener.

- A role message that its side keeps for a suspended agent (`stored`), or that it kept and nobody read (`ended`), is over: the daemon sends it no second time, and no record says that a session has it (`unreadEnd` in `internal/daemon/outbox.go`).
  A decision that such a message named stays owed, so a later catch-up names it again: told twice is better than lost.

- An answer that does not come, cannot be read or says `unavailable` never means that nobody holds a role.
  On it the daemon waits and asks again: it clears no session, parks no decision, starts no agent and ends no message.
  Only the hour of a message for an agent's phase is apart from this: with the listener it ends the message whatever was answered, and with the role service only together with a refusal of the message or with a hold of the daemon's own.
  Where the role service gave it, one alert opens once a message has waited 15 minutes for an answer that decides something.
  A refusal of the role service for a fault of the daemon's setup says nothing about the message either, so the message waits, and one alert for that fault opens once a message has waited an hour.
  An answer that decides nothing never takes the place of a setup fault that the message already waits for (`SettleSendFault` in `internal/record/send_fault.go`).

- An answer about an earlier holder of a role changes nothing.
  The daemon keeps the highest epoch that it has seen for each role in `role_epochs`.
  It raises that number at each answer that names one, before the caller sees the answer (`epochKeeper` in `internal/daemon/role_epoch.go`), so no path from an answer to an effect has to carry it.
  Each effect that says who holds a role still compares and raises in its own transaction, since a newer holder can be seen between the answer and the effect: the clear of a claim's session, and the record of whom a message reached (`store.RaiseRoleEpoch`).
  Where the raise at the answer fails, the caller still gets the answer, since a send that was taken must not go out again for it.
  The role service repeats a recorded answer for 72 hours, so a repeated answer can name a former holder after a newer one has been seen, also after a restart.
  The daemon takes no epoch from the listener's own answers, so while the listener serves the roles the table stays empty and this check refuses nothing.
  The epoch of a clear travels with the claim to the one write that carries the clear and leaves the claim there, so a newer holder never stops a later write of the claim.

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
  A role defined in a plan or repository file also gets the built-in instructions for its type of work, where those instructions exist.
  The role's claim and recorded step set the scope of its workflow operations.
  The controller gets its own part plus `common.md` and its headless or terminal launch part.
  A repository's `.legion/roles/<role>.md` for a built-in role overlays the role prompt, or under `mode: replace` takes the place of the role's own parts and keeps the issue guidance or the controller's `common.md` and launch part.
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
