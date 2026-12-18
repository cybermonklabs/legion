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

- Facts apply one at a time under one lock, not one per tree: admission's promotion writes another tree's records, so per-tree locks would need cross-tree ordering and could deadlock.

- `internal/issuelock` is taken before the fact lock and never while it is held: an acceptance holds its issue's lock while its fact waits for the fact lock.

- One daemon serves a project: one Deployment replica, `internal/registry` on a state directory, `store.ProjectLock` on a database.
  A second daemon on one state directory would take over the worker-stream socket, and `internal/issuelock` locks only within one process.

- The daemon's Postgres tables are its alone, and its schema is embedded and forward-only, so it migrates with nothing but itself.

- The rules that decide what an event does to the record are pure functions (`internal/classify`).

- One state machine per role claim (`internal/supervise`) is the only place process facts, agent facts, timers and API requests meet.
  It holds its lock through each runtime call, so an event during a relaunch meets the claim the relaunch left.
  It reads no configuration and knows neither the worker stream nor a runtime's implementation; a runtime reports process facts only.

- `internal/claim` imports no Legion package but `fault`, and `internal/paneuser` only small helpers: many packages name claims and the pane user, and declaring either in one of them would make it the root of the rest.

- `internal/stateevent` holds the state event shape, since `record`'s tests import `store`, so `store` cannot import `record`.

- Under `runtime.tmux.pane_user`, each pane's own command starts its shim as the pane user, and every act the daemon may no longer make in its own process crosses to the pane user through one bounded protocol: `paneuser.Switch` runs `sudo -n -E -H -u <pane user> -- <legion> worker-shim host <op>`, and each op and each answer line has a bound.
  Both run under the one sudo rule the operator writes, which admits `<legion> worker-shim` and nothing else; the daemon never installs it.
  Without a pane user, a pane reads every key the daemon reads.

- The daemon shares repository visibility reads across its project: a role's leak guard asks the daemon's API with its launch's boot token and generation, and the daemon answers only for a repository it serves, since its App can see repositories a role's App cannot.
  A public answer the daemon shares lasts one hour, and a private or internal one, in the daemon's keep or the guard's own, at most two minutes from the GitHub read.
  The leak guard falls back to its own reads when the daemon gives no answer, and its fresh reads bypass both its own kept answers and the daemon's.

- Go is the source of truth of the API: `packages/contracts/src/legion-api.ts` mirrors `internal/api`, and its golden fixture holds the two together.

- The daemon imports Envoy packages only from outside Envoy's `internal/`, which Go bars to another module.

## Decisions

### The workflow

- The daemon alone starts phase workers, and an architect hands code, tests, reviews and merges to them rather than starting their processes itself; phase state lives in the daemon's record, not in GitHub or Dispatch labels.

- A worker asks for a phase move through `handoff_complete` or `request_backward_move`.
  An architect moves phases too, through `sign_off`, `retry_or_escalate`, `release_children`, `rerun_child`, `close_root` and, from accepting, `request_backward_move`; so do a person's Dispatch status write and the controller's `set_status`, and the workflow acts on GitHub's review and merge events.

- A Dispatch status write by a tree session, or by any other session on a running root, is set back, apart from an owning architect's narrow exceptions on its own children (`sessionStatusWrite`, `internal/workflow/engine.go`); a person's write and the daemon's own take effect.

- Only an architect grant may `release_children`, `rerun_child`, `sign_off` or `close_root`; the first two reach only issues below that architect's own.

- Legion admits a root, or an orphan as a root of its own, only when it carries the `legion` label, so it can share a Dispatch project with people and other agents; a child runs under its tree without the label.
  `admission_cap` caps the counted slot holders, roots and children alike; under the main admission rule, P0 issues hold slots outside it, under a bound of their own.

- The design gate is the tree root's, and decisions are nodes of the spec.
  A closed gate holds a merger's start; closing it over a merger already running sends a notice and moves no phase.

- Handoffs are Dispatch records, not commits, so the branch carries only work; the daemon checks a record's issue, phase, version and writer before it applies the record.

- The plan is the issue's `plan.md`.
  A tester, reviewer or acceptance step needs an implementer step before it, since it reads the pull request the implementer opens; this release runs one task per issue and starts no sub-owner.

- A reviewer's review decides its round only when its Legion footer names the current head, since GitHub rewrites a review's `commit_id`.

- A CI settlement relays conclusions to the workers and moves no issue.
  A settlement's check runs are ordered by each name's greatest accepted check-run id, never by timestamps; commit statuses, which carry no id, by `created_at` within each context.

- The daemon submits no merge and changes no merge setting: the merger merges its issue's pull requests at the head it read, under the repository's own rules.

### Agents, workspaces and pods

- A claim keeps its session across restarts.
  A notice goes to the nearest architect at or above its issue whose claim holds its role, else the tree root; child status and close notices start at the parent, and catch-ups and owner-step notices stay with the issue's own architect, in order across a relaunch.

- Each agent session of an issue works in a working copy of its own, a jj workspace of the issue's shared clone, and work passes between sessions as pushed commits (`internal/workspace/session_copy.go`); the reviewer reads the head and base recorded at its launch, not its copy's moving head.
  It reviews its issue's own pull request while that is open; else the pull request and head an architect of its tree assigned it (`assign_review`), while the issue stands at the generation, its tree at the run and its own pull request at the one the assignment was written at; else the issue's own merged or closed pull request.
  The launch reads that choice in one snapshot, so the head that fences delivery is the head it reviews.
  An assigned pull request GitHub answers at another head holds the launch, charged nothing, until the architect's next assignment or three hours and five minutes from the launch, five minutes past the longest Envoy keeps a role message for an absent holder; then the launch fails, charged, under the cause `assigned_head_moved`.
  Recording an assignment retries a reviewer failed under that cause and no other failed reviewer, so repeated assignments cannot restart a crash-looping one.

- A role's start warms the workspace's codegraph index under one lease, and roles query the index rather than index it themselves.

- Under Kubernetes, one pod per issue runs every role in one container under one memory limit, in gVisor or a GKE Sandbox microVM; near the limit, a gVisor pod's launcher kills the processes `internal/memoryguard` chooses.
  The pod's volume holds the clones, workspaces, `$TMPDIR` and caches; home and `/tmp` go with the pod.

- An admitted issue keeps its pod until a person or the controller changes its status: no pod is released for idle time.
  The daemon releases a pod no claim owns, and closes the pod of a child that left the workflow while its tree runs on, after a quiet period and only once a read of the workspace finds no unpushed work; each deletes the pod and, unless a microVM keeps it, the volume, so durable work belongs in pushed commits or Dispatch.

- A `backlog` of an issue whose run started pauses it and keeps its generation, phase, plan and claims: the move is a person saying stop now, so every running turn of the issue is cut off at once, every claim's session ends with its session kept, and the pod and slot go at once.
  Nothing is saved first: every turn's end pushes, so what the cut turn had not pushed is the most a pause loses. A `todo` puts the issue back in admission's line, and each claim starts again on its session at the same generation.

- `git_base_url` is a deployment's defence, not a boundary: a role can rewrite its clone's remotes.
  A `git_ca_file` bundle is trusted only for that base's scheme, host, port and path prefix.

- The worker image is public and ships no Claude Code, whose license grants no redistribution, and no Chrome: a pod downloads each when it needs it.

- Never give a test or a migration the database `OMP_SESSION_SQL_DSN_FILE` names: it is the live sessions database every pod shares.

<<<<<<< A
### Credentials, the controller and prompts
=======
- Handoffs are records on the Dispatch issue, not files or commits on its branch.
  An `implement` handoff's body holds only the pushed `head` and an optional `note`; the issue, phase, version and writer belong to the record, not repeated keys in that body.
  The handoff reader checks the issue, phase, version and writer before applying its fact (`internal/api/handoff.go`).
  The workflow then decides refusals of the issue's state, including `HANDOFF_NOT_NEW` (`internal/workflow/engine.go`).
  The root architect is not a file-backed phase and writes no such handoff: its close of the root and its Envoy messages record its work.

- The plan is the issue's `plan.md` document, not its primary document or its plan handoff receipt.
  `register_plan` reads one version of a document's `plan_task` blocks (`internal/api/plan.go`, `internal/plan/blocks.go`).
  The planner's elements guide later steps but are not tasks Legion carries out (`internal/plan/plan.go`, `Element`).
  The plan validator refuses a tester, reviewer or owner-acceptance step with no implementer before it, because those steps read the pull request the implementer opens (`internal/plan/validate.go`).

- Task execution (`.dispatch/architecture/daemon-workflow.md`): The workflow accepts a plan with several tasks through the normal registration route.
  Independent tasks run concurrently in separate working copies within one issue pod.
  A dependent task joins its inputs before its first step starts.
  An input's own final-step pass permits that start but does not attest the input's merge.
  Tester and reviewer attestations record the input commits they actually read.
  A failed attestation returns only its named inputs and rejoins their corrected work.

- Stored runs (`.dispatch/architecture/daemon-workflow.md`): Task effects use the store's `record.TaskID`.
  Run effects use `record.StepRef` from an insert or a store read.
  The run retains its claim, immutable role, entry, task text, attempt and pull request.
  Late reports retain their original reference.
  No reader infers a worker from the number of tasks or the role's latest report.
  A promoted task uses the same logical-agent and actual-claim busy checks as any other start.

- `plan.Places` distinguishes top-level tasks, parts and planner elements (`internal/plan/place.go`).
  A part is a `plan_task` whose `parent` names a task with `owner`.
  That `owner` names the sub-owner's role, which writes the task's parts.
  A part can define its own `steps`, unlike an `Element`, which Legion does not execute.
  `register_plan` currently refuses `owner` and parts through `plan.Supported`, so the daemon starts no sub-owner (`internal/api/plan.go`, `internal/plan/validate.go`).

- The daemon learns check conclusions from CI settlements delivered through Envoy.
  Its own GitHub head read counts checks still running (`internal/daemon/merge_state_query.go`, `graphQLPull.headChecks`).
  A settlement relays GitHub's conclusions to the workers and moves no issue; the worker holding the phase decides whether to wait, rerun or fix (`internal/workflow/review.go`).
  `CompareAttemptSets`, `ClassifySettlement`, `EffectiveOutcome` and `ApplySettlement` in `internal/classify` order and apply those settlements.
  Their fence keeps the greatest accepted check-run id per name, including names absent from a later set; timestamps do not order check runs (`internal/classify/attempts.go`).

- `intake.PullRequestReview.LegionHead` reads the head in the review's last Legion footer; `workflow.refusesRound` checks that it is the pull request's current head.
  `record.Run.Entry` records the round's entry, and `PhaseRow.ReviewedHead` records the reviewed head; `namingTheReviewRound` in `internal/workflow/review_round.go` writes the round and head into the reviewer's task.

- Declared waits (`.dispatch/architecture/daemon-workflow.md`): A phase worker can declare a wait on its own current stored run.
  The declaration contains a daemon-generated id, text, wake time, session and taken-work stamps.
  The bounds are one minute through 24 hours after the daemon records the declaration.
  The wait suppresses ordinary phase reminders and silence repair.
  It survives a same-session restart and a pod update.
  New work, session news, the wake time, a fresh session or the run's end ends the declaration.
  Each delayed end compares the declaration id, so it cannot end a replacement.
  The lifecycle outbox delivers the time wake under both Kubernetes and tmux.
  Session plugins persist unsent news reports and send them after a relaunch.
  A failed report does not keep ordinary reminders quiet.
  WAITING-line recognition and quiet handling of the worker's own background work remain.
  Text-shaped tool calls still receive their special correction during a declared wait.
  Their architect notice identifies that cause rather than an unanswered completion.

- A plain Dispatch comment is no intake fact and wakes no role; comments on asks are handled as ask facts (`internal/intake/decode.go`).
  Dispatch, not this daemon, delivers comment mentions to roles.

## Sessions, workspaces and pods

- A role's claim keeps its session across process restarts and after the issue leaves the workflow; `supervise.forgetSession` is the operation that drops it for a new session.
  Plans can name more than one agent of a role: `internal/claim/agentname.go` names later agents `<role>-2` and onward.
  `holdsRole` in `internal/daemon/notice_routing.go` decides whether the claim holds its role, and `workflow.leave` in `internal/workflow/linger.go` decides how claims stop when their issue leaves.

- Notice routing follows `record.OwningArchitect` (`internal/record/owning_architect.go`).
  Ordinary notices go to the nearest architect at or above the issue whose claim holds its role, else the tree root.
  A child architect that fails `holdsRole` leaves those notices to the architect above it.
  Child status and close notices start at the parent (`record.NoticeStartsAtParent`).
  Catch-ups and owner-step notices stay with the issue's own architect (`noticeArchitect`).
  Notices waiting for that architect across a relaunch stay in order (`earlierNoticeFor`, `internal/daemon/notice_routing.go`).

- Every role of an issue, the reviewer included, shares the working copy of the branch its task names (`internal/workspace`, `internal/launcher`).
  The reviewer reads the commits recorded at its launch, `LEGION_REVIEW_HEAD` against `LEGION_REVIEW_BASE`, which the tmux daemon or the pod's role-init fetches into the shared clone's object store where it lacks them (`ensureReviewObjects`, `workspace.PreparePodReviewObjects`).

- Task working copies (`.dispatch/architecture/workspace.md`): Each issue pod provisions one clone that the issue's working copy and every task working copy share.
  `Location` places the clone at `<state>/repos/github.com/<owner>/<repo>` and the issue's working copy at `<state>/workspaces/<owner>/<repo>/<issue>`.
  Every role receives that issue working copy as `LEGION_WORKSPACE`.
  `legion working-copy` (`cmd/legion/working_copy.go`), which a role runs where the first line of its task names it, derives the task's working copy from its branch through `TaskDir`.
  The issue's own branch uses the issue working copy; another task branch uses a sibling directory named for the lower-case branch without `legion/`.

- Task provisioning (`.dispatch/architecture/workspace.md`): `ProvisionTask` fetches the task's branch and registers its working copy as a jj workspace of the existing clone.
  The role's `legion working-copy` runs it for each task on that branch, so an interrupted checkout can finish before the step runs.
  A task's delivery provisions nothing and changes no working copy.
  Changes to the shared clone take its clone lock.
  Each task checkout holds its own working-copy lock and releases the clone lock before writing files, so another task's checkout need not wait for it.
  The issue's removal discovers and removes every task working copy before its own, in the owner's process: the daemon's with no pane user, or the pane user's bounded workspace helper.

- The shared clone's fetches, the fetch of a review's recorded commits and each repository-cache fill reach GitHub, or `git_base_url` where `legion.yaml` sets it, and the shared clone's `origin` remote names the same place (`workspace.GitOrigin`, `internal/workspace/origin.go`).
  Under a base the shared clone also keeps a `github` remote of the repository on GitHub, since `gh` takes a command's repository from remotes on github.com alone; a removed setting takes away only that remote, its key and its copy.
  A `git_ca_file` bundle reaches git only as `http.<base>/.sslCAInfo`, which git applies to that base's scheme, host, port and path prefix alone: in the clone's own configuration beside a copy in its git directory, in provisioning's git environment, and on the command line of the leak guard's destination read (`internal/leakguard/held.go`).
  The daemon reads the bundle once at boot and hands it to every launch as a launch secret, and under Kubernetes to `workspace-init` and the repository cache through their provisioning Secret (`internal/runtime/sandbox/gitorigin.go`).
  A repository cache's pod is made again, on its Sandbox and volume, when its template names another base or bundle than the configuration (`templateReoriginated`).
  GitHub's REST and GraphQL APIs stay on GitHub, and the setting is the deployment's defence, not a boundary against a role: the shared clone and its configuration are writable by the user the role runs as (its pod's under Kubernetes, the daemon's own under tmux, the pane user under `runtime.tmux.pane_user`), so a role can rewrite the clone's remotes and reach GitHub itself.

- `internal/workspace` warms the codegraph index when a role starts, under the `.codegraph/legion-warm.lock` lease; roles query the index rather than run an index action.

- Under Kubernetes, one issue pod runs all its roles in the single `roles` container and shares one memory limit (`internal/runtime/sandbox/podkind.go`).
  Pods run under gVisor unless `runtime.kubernetes.sandbox` puts the issue in a GKE Sandbox microVM.
  Near the limit, a gVisor pod's launcher memory guard sends SIGKILL to eligible processes.
  `internal/memoryguard` owns selection and its runtime-specific exceptions.

- One issue volume mounted at `/legion` holds the shared clones, workspaces, `$TMPDIR` and caches; home and `/tmp` are not on that volume (`internal/launcher/volumepaths.go`).
  The operator sizes it with `runtime.kubernetes.issue_volume`.
  `roleEnvironment` in `internal/runtime/sandbox/manifest.go` points each role's caches to that volume; `docker/worker.Dockerfile` supplies `uv`, Bun and Go.
  Playwright's browser cache also uses `XDG_CACHE_HOME` there.
  The image ships a `chromium` launcher and an exact download pin, not Chrome.
  Its first real launch verifies and installs Chrome for Testing without Widevine into `/legion/scratch/cache/ms-playwright/legion-chrome-for-testing`, shared across roles even under per-command XDG overrides.
  The volume trimmer's `ms-playwright` exception keeps that install; `chromium --version` and the browser capability probe download nothing and do not prove the browser's libraries load.
  A final runtime-stage filesystem assertion rejects Chrome ELF payloads, archives, resources and downloaded caches after all setup and probes, before publication.

- An admitted issue keeps its pod until a person or the controller changes the issue's status: no pod is released for idle time.
  The daemon releases a pod no claim owns, and closes the pod of a child that left the workflow while its tree runs on, each after a fixed 10-minute quiet period and only once a read of the workspace finds no unpushed work (`internal/workflow/idle.go`, `internal/daemon/idle.go`).
  The close ends each live role process while keeping its session.
  Both delete the pod, disk and Sandbox unless the microVM configuration keeps the volume; durable work therefore belongs in pushed commits or Dispatch, not on an unkept pod's disk.

- A move to `backlog` of an issue whose run started, one that holds its slot or has stood in a phase of its run, pauses it and keeps its generation, phase, plan, tasks, steps and claims (`pausesOnBacklog` and `pauseForBacklog`, `internal/workflow/backlog.go`; `record.Issue.Backlog`).
  A `backlog` of an issue that never started, or of a root whose tree the operator holds, leaves as `icebox` does.
  A save row (`record.IssueWorkspaceCheck.Save`) first pushes each working copy's unpushed work to origin as `legion-saved/<KEY>/<copy>` through a running role's shim, since only a role holds the git credential (`workspace.SaveWork`, `internal/workspace/saved.go`); a runtime whose workspace outlives every stop, tmux, saves nothing.
  Where no role process runs in the pod, the pod's launcher reads the workspace instead, and a workspace that holds nothing unsaved counts as saved; a save never pushes over a saved branch whose work no restore put back.
  Once the save succeeds, every claim of the issue is suspended for the daemon with its session kept; while it fails, the issue keeps its pod and its slot, and `Backlog.SaveFailure` says why.
  The `issue_suspend` row releases the pod only once every stop has landed and the pod's launcher has read the workspace a last time (`pausedPodHoldsWork`, `internal/daemon/outbox.go`): work an agent made after the save keeps the pod, and `Backlog.SaveFailure` names it.
  The slot comes back only with that close, which records it (`intake.BacklogReleased`, `Backlog.ReleasedAt`): until then the issue keeps its slot (`record.Issue.PauseHoldsSlot`), and a `todo` that comes meanwhile resumes it at once on that slot, with no second admission.
  A person's decision on an ask of a root whose agents the pause stopped is kept for its architect and relayed to the controller, as for a parked tree (`relayParkedDecision`, `record.Issue.StoppedForBacklog`).
  A root's pause stops the root's own claims alone.
  While the pause stands, nothing starts the issue's agents and no status of its phase is written (`putStanding`, `Engine.status`, the status repair and the outbox's starts): a start waits while the save runs, and a production check's look waits out the whole pause.
  A `todo` after the save puts the issue in admission's line (`record.LineReturnedFromBacklog`), whose promotion ends the pause (`Engine.ResumeFromBacklog`) and starts each claim on its session at the same generation.
  Each role's launch puts the working copies back on the saved branches before its shim says hello, once for the launch, and deletes them (`restoreAtLaunch`, `internal/shim/saved_work.go`; `workspace.RestoreSaved`): a launch that cannot put the issue's own copy back fails, and a task's copy past the launch's restore budget is put back by the role's `legion working-copy` of that task (`cmd/legion/working_copy.go`).

- Before an update round suspends a pod, each member durably records the replacement operation, old incarnation and pod UID on its claim (`Claim.PodReplacement`, `internal/store/claim_pod_replacement_hold.go`).
  Shutdown can report a turn's end before the runtime observes displacement; the preparation prevents that end from retiring the task the resumed session still needs.
  `Machine.build` restores it before timers or events can settle the task, including after a refused write.
  Same-process claim writes preserve these narrowly owned fields; departure clears them with the claim write.
  The sweep reconciles them independently of replacement notice records, which success may already have deleted.
  A not-made act releases them durably before sending or retiring work; a made or uncertain act keeps them until actual displacement.
  They reach no API, tool or state projection.

- `OMP_SESSION_SQL_DSN_FILE` names the live Oh My Pi SQL sessions database shared by the pods, not a database for tests or migrations (`internal/ompsessions`).

## Credentials and controller

- The daemon serves a repository only after GitHub confirms both role Apps are installed on it (`internal/daemon/repositories.go`).
  Dispatch resolves an issue's repository from its own repository, else its nearest same-project ancestor's, else the project's default.

- The `gh` shim (`cmd/legion/gh.go`) runs the real `gh` with the credential of the owner a command names, rather than letting the agent supply a token.
  `LEGION_GH_OWNERS_DIR` holds one directory per served GitHub owner, including the issue repository's owner and configured rename sources; `GH_CONFIG_DIR` selects the owner answering for the issue's repository, or its rename destination.
  Each directory holds one installation token of the role's own App: implement for the built-in implementer and merger, review for the other built-in roles and the controller (`internal/appauth/identity.go`).
  A deployment-defined role uses its configured `github_app` (`internal/config/roles.go`).
  Every session using that App on the owner shares its GitHub hourly budget.
  A task subagent claims no Legion role and inherits its parent's GitHub configuration and App identity.

- Commit attribution is written by the pane's jj overlay and the `legion git` wrapper, not by roles: `Omp-Session:` and `Legion-Role:` (`packages/pi-shared/src/jj-attribution.ts`, `cmd/legion/git_commit.go`).
  The jj overlay also writes `Dispatch:` in the repositories the deployment names.

- The controller is the project's one persistent, wake-driven session, run by the daemon in a Kubernetes pod or in its tmux window, or started by the operator (`internal/daemon/controller.go`).
  Its `legion` tool holds the controller grant; it does not invoke the daemon from bash.
  Among agents, only the controller's grant may stop, retry, compact or request a fresh session (`internal/api/agentdoor.go`).
  The operator has separate claim-recovery routes (`internal/api/operator.go`).
  `set_status` is fenced to the Dispatch sequence of the reading it was decided on, so a later change refuses the write (`internal/api/issues.go`).
  `replace_pod` opens an update round and replaces the pod only after its workspace read finds no unpushed work (`internal/api/pod_update_request.go`).

- Admission takes `legion`-labelled issues, and a labelled root in `todo` can start (`internal/admit`).
  A root's record has its own key as `tree`.
  An issue joins its recorded same-project parent's live tree; with no such tree, it can start its own.
  `admission_cap` in `legion.yaml` is the operator's shared cap on counted slot holders, roots and children alike.
  Under the main admission rule, P0 issues hold slots outside that cap and are limited separately by the P0 bound (`internal/record/p0_start.go`).

- A parked tree has no architect to hear a person's decision, so the daemon sends each one to the controller as `parked-decision` (`internal/daemon/parked_decision.go`).

- Role-lane delivery failures are liveness information for the daemon, not a worker's recovery task.
  Its outbox keeps and retries a notice when the listener reports `no_holder`, `holder_lapsed` or `delivery_failed` (`internal/daemon/notice_exceptions.go`).
>>>>>>> A-target

- The daemon serves a repository only where both role Apps are installed.
  Legion's roles that write an issue branch act as the implement App and its other roles as the review App, so no role holds the other App's token; the split is a defence, not a boundary against code one role of the issue plants for another to run.
  A plan's role acts by its type, and a deployment's role as the App the deployment names.
  The `gh` shim picks the credential for the owner a command names, so no agent supplies a token; the jj overlay and `legion git`, not roles, write commit attribution.

- The controller is the one persistent session, and hears a parked tree's decisions; among agents, only its grant may stop, retry or compact an agent, or give it a fresh session.
  Its `set_status` is fenced to the Dispatch sequence it read, and its `replace_pod` replaces a pod only when no unpushed work remains.

- A failed role-lane delivery is the daemon's liveness signal, not a worker's recovery task: the outbox keeps and retries the notice.

- Dispatch, not the daemon, delivers comment mentions to roles: a comment on no ask is no fact.

- A deployment may replace the job text of the planner, implementer, tester and reviewer alone (`role_prompt_files`); a repository's `.legion/roles/<role>.md` overlays or replaces the role prompt but keeps its `Working with Legion` section.
  A role file with an invalid mode falls back to its last good copy, and with no copy the launch fails; the controller reads its repository's skills at the same commit as its role files.
  The boot gate checks that Oh My Pi resolves every task agent and skill a prompt names (root `ARCHITECTURE.md`, "Skills, in `skills/`").

## Build and deploy

`legion` builds under the root `go.work` and Bazel; a merge to `main` releases it through `.github/workflows/release.yaml`, tagged `legion-v<version>`.
`docker/worker.Dockerfile` builds the worker image, `ghcr.io/cybermonklabs/legion-worker` (`.github/workflows/worker-image.yaml`).
Agents run as tmux panes on one host (`docs/deployment.md`) or in one Agent Sandbox pod per issue (`docs/kubernetes.md`).

## Where to start

- `internal/daemon/daemon.go`: how a legion is assembled.

- `internal/intake/facts.go`, at `ApplyFact`: the fact path.

- `internal/workflow/engine.go`: the phase transition table.

## Component notes

`.dispatch/architecture/daemon.md` at the repository root is this module's note, with `scripts/e2e/`, the live proofs.
`daemon-api.md`, `daemon-identity.md`, `daemon-state.md`, `daemon-supervision.md`, `daemon-workflow.md`, `workspace.md` and `kubernetes-runtime.md` beside it describe its parts.
