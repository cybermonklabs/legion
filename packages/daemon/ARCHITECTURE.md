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

One binary, `legion` (`cmd/legion`), is the daemon, the operator's CLI, and the shim and helpers each pane and pod runs.

## Invariants

- Every fact applies through `intake.ApplyFact`, which commits the event's processed mark with the workflow's changes before the message is acknowledged: delivery is at-least-once and unordered across topics.
  A first-seen fact that is unspent, or a refused production-check report, leaves no mark, so a later delivery is judged again.

- Facts still apply one at a time: admission can write records of a different tree.
  The runner takes the pool's fact gate before it borrows a connection, then takes the exclusive project barrier before any other database lock in that transaction.
  The exclusive barrier also takes the older database-wide lock, so daemons of different releases still exclude each other during an upgrade.

- `internal/issuelock` is taken before the project barrier every fact applies under (`internal/treelock`, through `store.TransactScoped`) and never while that barrier is held: an acceptance holds its issue's lock while its fact waits for the barrier.

- One daemon serves a project: one Deployment replica, `internal/registry` on a state directory, `store.ProjectLock` on a database.
  A second daemon on one state directory would take over the worker-stream socket, and `internal/issuelock` locks only within one process.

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

## Decisions

### The workflow

- The daemon alone starts phase workers, and an architect hands code, tests, reviews and merges to them rather than starting their processes itself; phase state lives in the daemon's record, not in GitHub or Dispatch labels.

- A worker asks for a phase move through `handoff_complete` or `request_backward_move`.
  An architect moves phases too, through `sign_off`, `retry_or_escalate`, `release_children`, `rerun_child`, `close_root` and, from accepting, `request_backward_move`; so do a person's Dispatch status write and the controller's `set_status`, and the workflow acts on GitHub's review and merge events.

- A Dispatch status write by a tree session, or by any other session on a running root, is set back, apart from an owning architect's narrow exceptions on its own children (`sessionStatusWrite`, `internal/workflow/engine_dispatch.go`); a person's write and the daemon's own take effect.

- Only an architect grant may `release_children`, `take_in`, `rerun_child` or `close_root`; the first three require the architect to own the part of the tree where they act.
  Only the task's owner may `sign_off`: its sub-owner for an inline group or its parts, and the managing architect for other tasks.
  Only an architect who currently manages the issue may `acknowledge_takeover`.

- A pending `take_in` of unplanned work reserves the issue against independent admission until Dispatch settles the move, since a lost answer may hide a committed write.
  On success, a new generation fences the old start, and the child waits for the plan its new tree selects.
  A takeover instead transfers management of the existing workflow and changes its parent only when requested.
  Only the new manager can act as owner, and the generation, plan, branches and running workers stay in place.
  The environment joins the managing tree once the transferred work has no open worker run.
  A live manager must acknowledge the exact takeover terms before the transfer.

- Legion admits a root, or an orphan as a root of its own, only when it carries the `legion` label, so it can share a Dispatch project with people and other agents; a child runs under its tree without the label.
  `admission_cap` caps the counted slot holders, roots and children alike; under the main admission rule, P0 issues hold slots outside it, under a bound of their own.

- The design gate is the tree root's, and decisions are nodes of the spec.
  A closed gate holds a merger's start; closing it over a merger already running sends a notice and moves no phase.
  The daemon publishes each unfinished issue's tree gate state to Dispatch, an unknown state when its tree root is unavailable, and retries the publication through the outbox.

- Handoffs are Dispatch records, not commits, so the branch carries only work.
  A worker's `handoff_complete` carries its report, and the completion route writes the record itself, under the session the claim registered and keyed by the completion, before it applies the fact:
  a retry after a lost answer advances nothing twice, and a retry with another report is refused (`HANDOFF_RETRY_CHANGED`).
  The issue's architect uses the same call to record its design report and start its work; giving a plan does not start it.

- The plan is the issue's `plan.md`.
  Independent tasks with work may merge separately. A top-level task with work merges if it says `merges="true"`, or if no other task needs it and it leaves `merges` out.
  A part merges through its declaring task unless the plan explicitly gives the part a merge.
  `merges="false"` skips the task's own merge and retro, even when no other task needs it.
  The first implementation step opens the task's pull request, whether it runs as `implementer` or a custom implementation role. A task marked `merges="false"` hands off its branch without opening a pull request.
  A built-in reviewer of a task with work and no pull request gives a verdict when the task explicitly skips merging. A pass attests the pushed commit, which must match both the review launch and the current branch head.
  A task with no implementation, input work or sub-owner gets no branch or pull request; its review reports a verdict without attesting a commit.
  A finished plan with no work, or with an explicit merge opt-out and no task selected to merge, can enter `verifying` without opening a production check.
  An inline group's sub-owner plans and joins its parts, then reports the joined work from the group's first step; the group's child issue is a view, not another execution.
  A task with `issue` instead refers to a child's own workflow; a binding without `owner` uses the child's architect.
  A plan that adds a binding is staged. The parent selects the version and writes the binding in one transaction after Dispatch commits the management move; tasks written under the reference are still the parent's tasks.
  A registration that finds a pending reservation returns that reservation without selecting another version.
  A client whose contract predates staged receipts gets the pending status without a selected plan.
  A binding cannot move a tree root alone while other issues still use that tree; use ordinary takeover first.
  At first promotion, the parent publishes its plan with the child link even if the only work that starts is a step-less reference.
  A bound workflow report names the child's generation, selected plan version, exact passed attempts and nested report revisions. The joined heads must contain that work. A return makes the report no longer current, even at the same commit.
  A bound child that contributes to a containing merge stands in `awaiting_inclusion` after its tasks pass. It keeps its open Dispatch status, runs no worker and holds no admission slot. The recorded containing merge, not the task pass, starts verification.
  A bound child's implicit merger waits for its current report; a task explicitly marked to merge does not wait for the report.
  A current empty report records no head and starts verification without a merge.
  Older state and issue record clients read `held` for `awaiting_inclusion`, without a change to the child's Dispatch status.
  A task may repeat a role; steps with no key start their own agents, and those with the same role and key reuse one agent and session.
  Testing and review follow the last implementation step. `acceptance:owner` is optional and may stand at any place, including in a task with no pull request.
  If a task has more than one acceptance, the owner must sign off the step number where the task stands.
  An unnamed return from a test or review of its own task goes to the last prior implementation step; an unnamed return from a non-attesting step goes to the first prior implementation step.
  For a task that merges, its last implementation step's agent does the retro, or the owner if no step implements.

- The tasks of an issue each keep their own state, and independent tasks run at the same time, each in a working copy of its own; the issue's phase sums up where its tasks stand rather than naming one task its only work.
  A task that needs others joins their work before its first step starts.
  An input that does not merge separately supplies its work once its own steps pass. A need with no work supplies no commits.
  A dependent that attests an input which merges separately can start once the input's steps pass. Other dependents wait for its merge and take its work from the default branch, not the input's own branch, which GitHub may have deleted.
  Testing and review attest the task's own work after its last implementation step and work of other implementation tasks named in `attests`.
  The workflow refuses an `attests` reference that names no task of the plan, a task of another issue, or a task the listing task does not need. The refusal names the task and the invalid reference.
  A need alone adds no attestation or wait for an attester. A plan may omit attesters, and an owner's sign-off does not attest.
  A failed attestation sends back only the inputs it names, then the attester joins their corrected work again.

- A task that needs a branch takes `legion/<KEY>.<task slug>` at its first start. The task `default` takes `legion/<KEY>` unless another task keeps it, in which case it takes `legion/<KEY>.default`. An assigned branch stays with its task.
  When a plan re-adds a removed task, Legion tells the architect about earlier work or unkept commits and names each earlier pull request only once per issue generation. An agent can archive a cancellation or record a transfer to another task.
  If GitHub cannot be read at registration, Legion takes the version. That task's branch preparation waits only until GitHub answers; other tasks go on.
  Once a re-added task has its branch, `register_plan` only lists its join ref as unverified if preparing the branch still needs that ref.
  Legion moves a ref only if it can show that the earlier work is kept and, if registration verified the ref, its tip still matches that read. If the ref has unkept work, has changed since registration, or has an earlier pull request still open, the task starts on it as found.
  If a next change reuses a branch with an earlier pull request still open, Legion keeps the branch's commits and asks the architect to have an agent close that pull request.
  The first preparation of a reused join ref uses the first need as its base, rather than carrying earlier inputs forward when it can safely replace them.

- A plan version cannot remove a task with implementation work. The same check applies before a run's first step, including plans waiting for a parked child to restart or for another tree to release it.
  The first step keeps an earlier owner's plan if the replacement omits unmerged work, and tells the receiving owner why.
  Implementation work is a task's assigned branch, pull request or run, including unmerged work that the record still attributes to that task from an earlier run.
  Removing that work requires a recorded disposition from the owner, which Legion does not accept through plan registration.

- A step run's task, generation, place and start count are fixed when the run is recorded, and so is its role; the run holds its own claim, entry, task text and pull request.
  A late report that names its entry keeps the run it was for, and an answer about a run reads that run: no reader infers a worker from the number of tasks or from a role's latest report.

- A review-App review decides its round only where the daemon's record of its submission names it under the reviewer's claim and session (`submit_review`, table `submitted_reviews`), at the head the record held when it posted the review, since GitHub rewrites a review's `commit_id`; the review carries no footer.
  Under a project's `review_on_github: comment` none decides, since one App then writes and reviews and GitHub lets no author approve its own pull request.

- A CI settlement relays conclusions to the workers and moves no issue.
  A settlement's check runs are ordered by each name's greatest accepted check-run id, never by timestamps; commit statuses, which carry no id, by `created_at` within each context.

- The daemon submits no merge and changes no merge setting: the merger merges its issue's pull requests at the head it read, under the repository's own rules.

### The pure cores and their runner

- `internal/core` holds the pure cores, the workflow core (`core/workflow`) and the composed step (`core/daemon`): a step reads no clock, database, network or random source and starts no goroutine, and the packages under `internal/core` import only `internal/core`, so each rule a core holds is a function of its state and event, tested and compared as one.

- `internal/corerun` is the one runner of the cores and holds no core's rules: it applies each event once under its subject's lock and key, commits the next state with the effects in one transaction, carries each effect out and delivers the obligation points, through the one `corerun.Core` interface a core's adapter implements.

- `internal/corerun/workflowcore` is the workflow core's adapter: it loads an issue's state from the daemon's tables, writes back what a step changes, and carries each effect through the engine's own writes, which it reaches through an interface of its own (`Engine`), the port.
  Imports run one way: the adapter imports neither `internal/workflow` nor `internal/daemon`, and `internal/workflow` imports no adapter but takes its door to the core as an argument of `workflow.New` (`workflow.CoreDoor`), which the daemon builds over its runner and a test over `internal/workflow/workflowtest`.

- The composed step (`core/daemon`) gives each event to the core that owns it and holds the one table of obligations, `core_obligation_tables`, that every core opens, closes and withdraws through `core.Open`, `core.Close` and `core.Moot`: a core stores no deadline or point, and the table alone times an obligation's work point, its owner's and the controller's notices and its outage.

- An obligation's points are outbox rows of kind `core_point` on a lane of their own (`record.LaneCorePoint`), each due at its point's runner time on the core's clock: a point must apply within the runner's allowance of its time, so it waits behind no start or notice, and a project's pause holds none, since its event starts no turn.

- Each pure core has an exact Lean copy in `internal/core/lean`, where its theorems are proved: a build with the tags `leancopy` and `cgo` links the copy into the core's Go tests, whose `TestStepAgreesWithLean` compares the Go step with it after each event, and production runs the Go step alone.

### Agents, workspaces and pods

- A claim keeps its session across restarts.
  A notice goes to the nearest architect at or above its issue whose claim holds its role, else the tree root; child status and close notices start at the parent, and catch-ups and owner-step notices stay with the issue's own architect, in order across a relaunch or an idle release.

- A phase worker may declare a wait, only on its own current run, for one minute to 24 hours from when the daemon records it; the daemon checks the claim's own session and secret, and records nothing for an invalid text, time, session or run.
  While the wait stands, the daemon's owed answer names it, so the session's phase reminder sends no ordinary reminder (`packages/pi-shared/ARCHITECTURE.md`), and the daemon sends no silence repair or backstop wake.
  The wait survives a restart of the same session, an idle release and a pod update.
  News that reaches the session, by its own report or by a delivery, message, followed topic or CI result that wakes its released pod, new work, its wake time, a later declaration or a fresh session ends it, and so does whatever ends the step it waits in: the run's end or completion, a hold or stop of its task, a new generation, the issue leaving the workflow or its tree closing.
  A pod-update message is no news.
  Each delayed end checks the declaration's id, so it never ends a later declaration.
  The lifecycle outbox delivers the time wake under tmux and Kubernetes alike.
  State, issue records and the CLI show each standing wait.

- Every role of an issue, the reviewer included, shares the working copy of the branch its task names; the reviewer reads the head and base recorded at its launch, not the working copy's moving head.
  It reviews its task's pull request while that is open; else, while the issue's own pull request is not open, the pull request and head an architect of its tree assigned it (`assign_review`), while the issue stands at the generation, its tree at the run and its own pull request at the one the assignment was written at; else its task's merged or closed pull request.
  The launch reads that choice in one snapshot, so the head that fences delivery is the head it reviews.
  An assigned pull request GitHub answers at another head holds the launch, charged nothing, until the architect's next assignment or three hours and five minutes from the launch, five minutes past the longest Envoy keeps a role message for an absent holder; then the launch fails, charged, under the cause `assigned_head_moved`.
  Recording an assignment retries a reviewer failed under that cause and no other failed reviewer, so repeated assignments cannot restart a crash-looping one.

- The issue's working copy and every task's working copy share one clone of the repository; a task's working copy is a jj workspace of that clone.
  Every role gets the issue's working copy as `LEGION_WORKSPACE`, and a step finds its own from its task's branch: the issue's working copy for the issue's branch, and a sibling named for the branch for any other.
  The daemon's delivery of a task changes no working copy.
  The task's text offers `legion working-copy --branch <branch>`, which the role runs in its own turn to make or bring up to date its task's working copy, finishing a checkout an interruption cut short, and each phase task of a next change tells its role to start its working copy at the issue's branch with the same command's `--base` and `--merged-head`.
  Every role of a task works in the task's one working copy, so the tester and the reviewer reuse the implementer's.
  A change to the shared clone takes the clone's lock, and a task's checkout takes its own working copy's lock and lets the clone's lock go before it writes files, so one task's checkout does not hold the clone's lock while it writes files.
  The issue's removal removes every task's working copy before its own, in the process that owns them: the daemon's without a pane user, else the pane user's bounded helper.

- A role's start warms the workspace's codegraph index under one lease, and roles query the index rather than index it themselves.

- Under Kubernetes, one pod per issue runs every role in one container under one memory limit, in gVisor or a GKE Sandbox microVM; near the limit, a gVisor pod's launcher kills the processes `internal/memoryguard` chooses.
  The pod's volume holds the clones, workspaces, `$TMPDIR` and caches; home and `/tmp` go with the pod.
  The pod's launcher runs watchman as jj's file monitor for the issue's workspace, for the pod's life, in namespaces that cover every directory a role's namespace covers: any client of watchman's socket can have it run a command, and every role reaches the socket.

- A fresh clone checks that every object its refs reach is there, or takes the repository cache's check of exactly the history it received in place of its own.
  The cache checks that history in a repository of exactly the files its `/tar` streams, once for each snapshot, and names the snapshot's digest on each `/tar` of it; a pod skips its own `git fsck` only where its clone holds that digest's refs, packs and indexes and no other ref.
  This trusts the cache no further than the pod already does, since the pod takes the cache's indexes to name every object it reads.

- Idle release first checks that no unpushed work remains, then ends the role processes and keeps each claim's session, phase and pending task.
  It deletes the pod and, unless a microVM keeps it, the volume, so durable work belongs in pushed commits or Dispatch; the next wake resumes the claim.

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

- A deployment may replace the job text of the planner, implementer, tester and reviewer alone (`role_prompt_files`); a repository's `.legion/roles/<role>.md` overlays or replaces the role prompt but keeps its `Working with Legion` section.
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
