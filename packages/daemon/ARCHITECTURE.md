# Legion daemon architecture

`packages/daemon` is the Go module `github.com/sjawhar/legion/daemon`: the Legion daemon and the `legion` CLI.
The daemon admits issues, reconciles their selected task plans and supervises their agents.
Agents call its API through the `pi-legion` plugin, or `claude-envoy` under Claude Code; it writes no code itself.
`docs/site/src/content/docs/legion/concepts.md` describes the workflow as people see it.

## Shape

The task workflow uses current state from Dispatch and the daemon's runtime records.

- Envoy deliveries cue the affected issue to read again.
  Boot and reconnect subscribe before listing active issues, then read each issue's current state.
  Ordinary reread notices can be combined. Reports and other actionable events keep their receipt identities.

- Supervision (`internal/supervise`) starts, watches and stops the agents the record calls for, through a runtime (tmux or Agent Sandbox) and each agent's `legion worker-shim`, which dials the daemon's worker stream.

- Clients carry the daemon's own writes out to Dispatch, the Envoy listener and GitHub.

## Invariants

- Different issues can reconcile at the same time, with work for one issue ordered by that issue's revision and key.
  Admission, pause and release keep their own records.
  Task reconciliation uses no shared project lock and holds no database lock across a network call or process start.
  Repository deliveries and existing wakes retain their source receipts and cue the issue that needs to read again.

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

- Tasks that reuse an agent wait for that agent to be free.
  An independent task with an available agent may start while another task is running.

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

- Dispatch owns the selected plan, task custody, attempts, reports, checks and delivery evidence.
  The workflow engine uses typed facts and local runtime state.
  Task state is derived from those facts.
  Repository history and document contents are outside the engine's decision input.

- The task receiver requests verified close when the selected task work settles.
  An architect's `close_root` request and the phase workflow's completion path use the same Dispatch close route.
  Dispatch decides verified close from its own evidence and commits the issue status.
  The daemon takes the closed state from Dispatch.

- Legion admits a root, or an orphan as a root of its own, only when it carries the `legion` label, so it can share a Dispatch project with people and other agents; a child runs under its tree without the label.
  `admission_cap` caps the counted slot holders, roots and children alike; under the main admission rule, P0 issues hold slots outside it, under a bound of their own.

- The design gate is the tree root's, and decisions are nodes of the spec.
  A closed gate holds a merger's start; closing it over a merger already running sends a notice and moves no phase.
  The daemon publishes each unfinished issue's tree gate state to Dispatch, an unknown state when its tree root is unavailable, and retries the publication through the outbox.

- An authored `plan.md` is registered at a specific version and supplies the task graph.
  Each runnable task has one role.
  Tests, reviews, joins and architect acceptance are tasks.
  Use `needs` for prerequisite tasks and `attests` for independent test or review targets.
  A check-only task can run without an implementation task or pull request.

- A finished report makes work available to a check or join.
  An ordinary dependent of a separately merging task waits for delivery.
  A join takes the named input revisions into one checkout and its agent resolves conflicts and prepares the assigned pull request.
  Checks of the join read the same revision.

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

- At merge, Dispatch checks standing evidence for every named test and review and an independent pass for each included implementation task, except in the architect-only experiment.
  The merger works on the assigned pull request at its recorded head under the repository's rules.
  Its retro can run alongside it and holds neither the merge nor the close.
  Dispatch verifies close from protected delivery, current check passes, closed children and the absence of open defects and requests.
  A defect found after delivery goes into the issue's next change. Cancellation and manual close convey neither delivery nor a pass.

### The pure cores and their runner

- `internal/core` holds pure decisions. A transition reads no clock, database, network or random source and starts no goroutine.

- `internal/corerun` is the one runner of the cores and holds no core's rules: it applies each event once under its subject's lock and key, commits the next state with the effects in one transaction, carries each effect out and delivers the obligation points, through the one `corerun.Core` interface a core's adapter implements.

- Task reconciliation reads a coherent Dispatch workflow snapshot for its issue.
  The worker scheduler orders reads for that issue while letting other issues proceed.
  The daemon resumes live launches by their saved identity and evaluates current state at boot.

### Agents, workspaces and pods

- A claim keeps its session across restarts.
  Supervision records that a role took its delivery before it asks admission to run another pass.
  On a normal stop, supervision waits for this work before the daemon closes the store.
  Work that is still in flight at the shutdown's drain deadline is cancelled.
  A notice goes to the nearest architect at or above its issue whose claim holds its role, else the tree root; child status and close notices start at the parent, and catch-ups and owner-step notices stay with the issue's own architect, in order across a relaunch or an idle release.

- The worker host checks the current launch authority before exposing a task message.
  A paused or released launch cannot deliver work.
  The daemon learns that a launch ended from the runtime before it starts a replacement.

- A declared wait belongs to the current task attempt and names the event or deadline that wakes it.
  A later declaration has its own identity, so a delayed end applies only to its original wait.
  The retro has its own wait, independent of the merge and close.
  A pod-update message is no news.
  The lifecycle outbox delivers deadline wakes under tmux and Kubernetes.
  State, issue records and the CLI show each standing wait.

- The review launch pins the branch and base revisions from the assignment.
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
  The task brief names the working copy and the exact checkout it should use.
  A launch that names a task's place starts its process in that task's own working copy, which the runtime finds, or makes at the launch's revision, and `LEGION_WORKSPACE` still names the issue's.
  A tmux deployment refuses a launch whose binding requires a pod, even if it accepted the task before an edit changed a later attempt's placement. A relaunch still uses the binding of its own attempt.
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
  Checkers use their assigned checkout and the inputs named in the task brief.
  A change to the shared clone takes the clone's lock, and a task's checkout takes its own working copy's lock and lets the clone's lock go before it writes files, so one task's checkout does not hold the clone's lock while it writes files.
  Removing a task from a plan does not remove its working copy.
  On tmux, issue-wide removal still removes the task working copies before the issue's own, in the daemon's process without a pane user or in the pane user's bounded helper.

- Roles query the CodeGraph index rather than building it themselves. A shared launch in an issue pod skips warm-up if another process there is live or if the daemon cannot read the pod or its claims. A task worktree in the same pod still shares the clone.

- Under Kubernetes, one pod per issue runs every role in one container under one memory limit, in gVisor or a GKE Sandbox microVM; near the limit, a gVisor pod's launcher kills the processes `internal/memoryguard` chooses.
  A launch that places its task in a pod of its own runs it in a Sandbox named from a hash of the executing issue and the placement's branch. The Sandbox has the executing issue and tree labels so the tree sweep removes it with the issue's pod.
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
`docker/worker.Dockerfile` builds `ghcr.io/cybermonklabs/legion-worker` in `release.yaml` for production and `worker-image-build.yaml` for tests.
Agents run as tmux panes on one host (`docs/deployment.md`) or in Agent Sandbox pods, one per issue and one for each task a launch places in a pod of its own (`docs/kubernetes/kubernetes-runtime-the-go-daemon-on-agent-sandbox.md`).

## Where to start

- `internal/daemon/daemon.go`: how a legion is assembled.

- `internal/intake/task_issue.go` and `internal/daemon/task_reconcile.go` are the task intake and reconciliation entry points.

## Component notes

`.dispatch/architecture/daemon.md` at the repository root is this module's note, with `scripts/e2e/`, the live proofs.
`daemon-api.md`, `daemon-identity.md`, `daemon-state.md`, `daemon-supervision.md`, `daemon-workflow.md`, `workspace.md` and `kubernetes-runtime.md` beside it describe its parts.
