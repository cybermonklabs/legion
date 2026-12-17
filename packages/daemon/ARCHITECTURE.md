# Legion daemon architecture

`packages/daemon` is the Go module `github.com/sjawhar/legion/daemon`: the Legion daemon and the `legion` CLI (`cmd/legion`), the role prompts the binary embeds (`internal/prompts`), and the worker image (`docker/worker.Dockerfile`).
`docs/deployment.md` and `docs/kubernetes.md` at the repository root say how it runs.
`docs/site/src/content/docs/legion/concepts.md` describes admission, the design gate, task steps, merge and production checks.
This package has no `AGENTS.md`.

## Principles

- The daemon is Legion's deterministic half: admission, the workflow, the issue record, process supervision and credentials.

- Every fact enters through one transactional path: `internal/intake` turns durable Envoy notifications and the API's observations into facts, and `internal/workflow` applies the phase transition table inside intake's transaction.
  JetStream delivery is at-least-once, and events can arrive out of order across topics.
  `ApplyFact` commits its `processed_events` mark with the workflow changes (`internal/intake/facts.go`).
  It removes a first-seen fact's mark when the fact is unspent or a production-check report is refused.
  That permits a later delivery to be judged again.
  Intake acknowledges the message after that commit (`internal/intake/consume.go`).

- The rules that decide what an event does to the durable record are pure functions (`internal/classify`).

- One state machine per role claim (`internal/supervise`) is the only place where the runtime's process facts, the worker stream's agent facts, the machine's own timers and the API's requests meet.

- The daemon's Postgres tables are its alone: it reads no other component's tables, and no other component reads these (`internal/store`).

- One daemon process serves a project: its Deployment runs one replica, `legion start` refuses a second daemon of the project within one state home (`internal/registry`), and a second live daemon of the project on the same database waits for the first and then stops (`store.ProjectLock`).

## Packages

The packages, by what they do, with paths under `internal/` unless a path says otherwise:

- Entry and assembly: `cmd/legion`, the `legion` command; `daemon`, which opens the store, brings the schema forward, records the boot, supervises every role claim, serves the API and stops in the order the durable record needs; `config`, which loads `legion.yaml` and the `LEGION_*` environment.

- Inputs: `api`, the daemon's HTTP surface and the wire shape of its state; `intake`, the one transactional path of facts.

- Decisions: `workflow`, the phase transition table; `classify`, the pure event rules; `admit`, the root admission slots and the waiting line; `phase`, the phase vocabulary; `plan`, the plan the owner of an issue gives; `signals`, the admission signals.

- Records: `record`, the durable facts of the issue workflow; `store`, the connection pool, the forward-only schema and the daemon's other durable facts; `registry`, the legions running on this machine; `projection`, which joins the facts into the state response; `stateevent`, the wire shape of the state events.

- Supervision: `supervise`, one state machine per role claim; `runtime`, the boundary to what runs an agent, with `runtime/tmux` and `runtime/sandbox`; `stream`, the daemon's end of the worker stream; `shim`, `legion worker-shim`; `shimwire`, the wire between a shim and the daemon; `workspace`, the issue's Jujutsu working copy; `credential`, the short-lived grants a worker's commands redeem; `claim`, the vocabulary of a role claim.

- Execution identity: `paneuser`, the Unix user a tmux deployment's panes run as (`runtime.tmux.pane_user`): that user's account, the deployment whole (`paneuser.Deployment`), the modes and group of the state directory, and the switch through which the daemon acts as that user (`paneuser.Switch`).

- Clients of other components: `dispatch`, the Dispatch client; `notify`, the Envoy listener client; `githubrest`, GitHub's REST API under an installation token; `appauth`, which mints installation tokens for Legion's two GitHub Apps.

- Prompts: `prompts`, which composes the role instructions; `promptrefs`, which reads what the prompts name that Oh My Pi resolves only when a worker runs.

## Dependency rules

- `internal/claim` is a leaf: it imports no other Legion package, so the runtime, the worker stream, the supervisor and the API can all speak about claims without one of them becoming the root of the rest.

- `internal/paneuser` is a leaf of execution identity: it imports only small helpers (`backoff`, `fault`, `procgroup`, `programbound`, `redact`, `rolefile`, `shimwire`), never `config`, a runtime, `daemon` or `cmd/legion`.
  `config`, `runtime` and `runtime/tmux`, `runtime/workerbin`, `capabilities`, `ghconfig`, `stream`, `daemon` and `cmd/legion` all import it, so each speaks of the pane user without one of them becoming the root of the rest.

- Under `runtime.tmux.pane_user`, every act the daemon may no longer make in its own process crosses to the pane user through one bounded protocol: `paneuser.Switch` runs `sudo -n -E -H -u <pane user> -- <legion> worker-shim host <op>`, the one command the operator's sudo rule admits, and writes one JSON request on the helper's standard input (`paneuser.Request`: the op, the `PATH` a pane gets, since sudo replaces the one it is given, the deadline, and the op's own body).
  The helper answers in lines no longer than `paneuser.LineBound`, each op runs under its own bound (`paneuser.Bounds`), and the daemon keeps only a bounded head of the helper's standard error.
  The request and answer types live in `internal/paneuser/wire.go`; the helper side, `cmd/legion/worker_shim_host.go`, imports them, and the daemon reaches the helper only by executing its own binary, never by importing `cmd/legion`.
  A deployment with no pane user runs no helper: each act stays in the daemon's process.

- `internal/stateevent` is below every package that writes a state event: the tests of `internal/record` import `internal/store`, so `internal/store` cannot import `internal/record`, and the shape both use is written once in `internal/stateevent`.

- `internal/supervise` reads no configuration and knows neither the worker stream nor any runtime's implementation: its limits and timeouts are constructor parameters, its connections are `runtime.Conns` and its runtime is `runtime.Runtime`.

- `internal/runtime` carries process facts only: a runtime spawns, stops and observes processes.
  What the agent in a process does is the worker stream's to report.

- `internal/issuelock` is taken before the fact lock every fact applies under (`intake.SerializeFacts`), and never while that lock is held.

- Go is the source of truth of the daemon's API: `packages/contracts/src/legion-api.ts` mirrors `internal/api`, and the golden fixture in `packages/contracts/fixtures/daemon-api/` holds the two together.

- The daemon imports packages of the Envoy module (`packages/envoy`) only from outside its `internal/`, which Go's internal rule bars to another module.
  `internal/dispatch/keyed_generated.go` is generated by `packages/contracts/scripts/gen-go.ts`.

## Task state and API

- Concurrent task state (`.dispatch/architecture/daemon-state.md`): `plan_tasks` stores each task's state, place, needs, branch and pending join or agent wait within an issue generation.
  Independent tasks can run concurrently; the issue's phase summarizes their standing rather than selecting one task as the issue's only active work.
  `AssignTaskBranch` locks the generation's task rows before assigning a branch.
  The first task to start takes the issue branch, and other tasks take distinct branches derived from their task slugs.
  `plan_branches` retains assigned names when a task is removed, so a replacement in a plan of several tasks cannot reuse its branch.
  A replacement of the sole task in a plan that has only given branches to sole tasks continues on the issue branch.

- Step runs (`.dispatch/architecture/daemon-state.md`): `step_starts` records each step run's task, generation, place and start count as its `StepRef`.

- Task records (`.dispatch/architecture/daemon-api.md`): Plan registration accepts independent tasks and their declared dependencies.
  State and issue records expose each task's position, attempt, working copy, worker and pull request.
  Run-specific answers use the stored run rather than another task's latest role report.
  Contract entries narrow additive fields for older callers.

- Wait declarations (`.dispatch/architecture/daemon-api.md`): `POST /legion/v1/claims/wait` authenticates the claim's own session and secret.
  It accepts `waitingOn` and an RFC 3339 `wakeAt` and declares a wait on that claim's current stored run.
  The response identifies the declaration, issue, generation, task, step kind, position, attempt and claim.
  It includes declaration and wake times plus the entry and delivery of the taken work.
  Invalid text, time, session or run produces no declaration or time wake.

- Wait news (`.dispatch/architecture/daemon-api.md`): `POST /legion/v1/claims/wait-news` reports actual session news for one declaration id.
  A pod-update message does not end the declaration.
  The owed answer exposes the declaring session's current wait.
  State, issue records and the CLI expose the recorded wait facts.
  The Oh My Pi and Claude Code tools map `declare_wait`, `waiting_on` and `wake_at` to this API.

## Role prompts

- The daemon embeds one role catalog under `internal/prompts/roles` (`prompts.New`).
  A deployment can supply its own job text through `ComposeStep` or `ComposeStepWithPrompt`, which keep the shared Legion mechanics.
  The loader refuses `projects.<KEY>.role_profile` as an unknown key.

- A repository's role file, `.legion/roles/<role>.md`, comes between the role prompt and the addressing.
  `prompts.ParseRepositoryRole` reads its front matter as `internal/daemon`'s `repositoryRoles` loads it: under `mode: replace` the role prompt is its `Working with Legion` section alone (`Composer.WorkingWithLegion`).
  A file with an invalid mode uses the last good copy; with no copy, the read fails.
  The controller's read also takes the `.omp/skills/` and `.claude/skills/` of its default repository at the same commit, which its registration and the controller secret answer carry.

- A prompt names its task agents and skills in the forms `skills/AGENTS.md`, "Links and names", gives, and the boot gate (`internal/daemon/bootgate.go`) checks that Oh My Pi resolves each of them.
  Each ships where the root `ARCHITECTURE.md` says, in the item "Skills, in `skills/`".

## Workflow and role boundaries

- The daemon alone starts phase workers: `internal/workflow` chooses the next step after an observed handoff or gate event and queues its start for supervision.
  Architects delegate code, tests, reviews and merges to those workers rather than starting their processes themselves.

- Phase state lives in `internal/record` and the daemon's Postgres tables, not in GitHub or Dispatch labels.
  A role requests a phase move through `handoff_complete`, `request_backward_move` or its architect's `sign_off`; the workflow also acts on the named GitHub review and merge events (`internal/workflow/engine.go`).

- `sessionStatusWrite` in `internal/workflow/engine.go` sets back a tree session's lifecycle-status write and an outside session's write on a running root.
  An owning architect may end a child it owns with `done`, `icebox` or `triage`, but its `backlog` is set back like any session's, since only a person or the project controller pauses work.
  A person's move or the daemon's own status write (the controller's `set_status`, an operator's `legion issue status`) can pause an issue with `backlog` or take a running tree out of the workflow.

- The API requires an architect grant for `release_children`, `rerun_child`, `sign_off` and `close_root`, so a sub-owner cannot take them.
  `release_children` and `rerun_child` reach only issues below that architect's own issue (`internal/api/architect.go`).

- The design gate belongs to the tree root, never a child: `register_gate` refuses a child issue.
  Each gated step names its own document: `spec` the primary document and `criteria` the Verification document (`internal/config/keytable.go`).
  Decisions are nodes of the spec and are covered by its approval.

- A closed design gate holds the start of a merger; closing it over a merger already running sends a notice without moving the phase (`internal/workflow/gate.go`).
  The daemon submits no merge and changes no merge setting: the merger follows the repository's required reviews, checks and rulesets without bypassing or re-implementing them.
  The merger acts only on the pull request its issue records.
  A merger's completion records its phase row without advancing an issue in `merging`; a completion taken in `verifying` rejudges the close (`internal/workflow/engine.go`, `internal/workflow/next_change.go`).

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

- Each agent session of an issue works in a working copy of its own, a jj workspace of the issue's shared clone, and work passes between sessions as pushed commits (`internal/workspace/session_copy.go`).
  The reviewer reads the commits recorded at its launch, `LEGION_REVIEW_HEAD` against `LEGION_REVIEW_BASE`, which the tmux daemon or the pod's role-init fetches into the shared clone's object store where it lacks them (`ensureReviewObjects`, `workspace.PreparePodReviewObjects`).

- Working copies (`.dispatch/architecture/workspace.md`): Each issue pod provisions one clone that the issue's workspace and every session's working copy share.
  `Location` places the clone at `<state>/repos/github.com/<owner>/<repo>` and the issue's workspace at `<state>/workspaces/<owner>/<repo>/<issue>`.
  Every role receives that workspace as `LEGION_WORKSPACE` and starts in it, and receives the name its claim token ends in as `LEGION_AGENT`; the workspace holds no file of the tree (`noFilePattern`, `internal/workspace/checkout.go`).
  `legion working-copy --branch <branch>` (`cmd/legion/working_copy.go`), which a role runs where the first line of its task names it, makes the session's own copy of a branch of the issue beside the workspace through `CopyDir`: `<issue>.agent.<agent>` for the issue's own branch and `<issue>.<part>.agent.<agent>` for a task's.
  A daemon of the release before, after a rollback, tells no role `LEGION_AGENT`, and a live pod keeps this release's image: the image reads such a launch as that release's (`workspace.ProvisionShared`), so the shim checks the issue's workspace out whole before the agent starts and fails the launch if it cannot, and `legion working-copy` works the copies every session shared, the issue's workspace for its own branch and `<issue>.<part>` for a task's.

- Copy provisioning (`.dispatch/architecture/workspace.md`): `ProvisionTask` fetches the branch and registers the session's copy as a jj workspace of the existing clone.
  The role's `legion working-copy` runs it for each task, so an interrupted checkout can finish before the step runs.
  A task's delivery provisions nothing and changes no working copy.
  Changes to the shared clone take its clone lock.
  Each checkout holds its own working-copy lock and releases the clone lock before writing files, so another copy's checkout need not wait for it.
  A session's copies that hold nothing unpushed are removed when its role ends: by role-init in a pod, once every process of the role has ended, after the shim's own exit or the daemon's stop but not the container's, and by the shim of a tmux pane (`workspace.RemoveSessionCopies`). The removal runs at most `workspace.SessionCopiesRemovalBound`, two minutes, sized from one copy's measured removal; the daemon's stop waits that long past its grace for it once role-init has reported the shim's end (`workspace.SessionCopiesRemovalAllowance`, in the launcher's `endGeneration` and the daemon's wait for the stop's answer); a role whose shim is still there at the grace's end is killed then, and the container's own stop waits for nothing.
  The issue's removal discovers and removes every copy before its workspace, in the owner's process: the daemon's with no pane user, or the pane user's bounded workspace helper.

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
  A save row (`record.IssueWorkspaceCheck.Save`) first pushes the unpushed work of each session's working copy to origin as `legion-saved/<KEY>/<copy>` through a running role's shim, since only a role holds the git credential (`workspace.SaveWork`, `internal/workspace/saved.go`); a runtime whose workspace outlives every stop, tmux, saves nothing.
  Where no role process runs in the pod, the pod's launcher reads the workspace instead, and a workspace that holds nothing unsaved counts as saved; a save never pushes over a saved branch whose work no restore put back.
  Once the save succeeds, every claim of the issue is suspended for the daemon with its session kept; while it fails, the issue keeps its pod and its slot, and `Backlog.SaveFailure` says why.
  The `issue_suspend` row releases the pod only once every stop has landed and the pod's launcher has read the workspace a last time (`pausedPodHoldsWork`, `internal/daemon/outbox.go`): work an agent made after the save keeps the pod, and `Backlog.SaveFailure` names it.
  The slot comes back only with that close, which records it (`intake.BacklogReleased`, `Backlog.ReleasedAt`): until then the issue keeps its slot (`record.Issue.PauseHoldsSlot`), and a `todo` that comes meanwhile resumes it at once on that slot, with no second admission.
  A person's decision on an ask of a root whose agents the pause stopped is kept for its architect and relayed to the controller, as for a parked tree (`relayParkedDecision`, `record.Issue.StoppedForBacklog`).
  A root's pause stops the root's own claims alone.
  While the pause stands, nothing starts the issue's agents and no status of its phase is written (`putStanding`, `Engine.status`, the status repair and the outbox's starts): a start waits while the save runs, and a production check's look waits out the whole pause.
  A `todo` after the save puts the issue in admission's line (`record.LineReturnedFromBacklog`), whose promotion ends the pause (`Engine.ResumeFromBacklog`) and starts each claim on its session at the same generation.
  Each role's launch puts its own session's working copies back on the saved branches before its shim says hello, once for the launch, and deletes them (`restoreAtLaunch`, `internal/shim/saved_work.go`; `workspace.RestoreSaved`): nothing is restored into the issue's workspace, a copy the launch cannot put back is logged and does not fail the launch, and a copy past the launch's restore budget or whose restore failed is put back by the role's `legion working-copy` of that branch (`cmd/legion/working_copy.go`).
  A launch told no `LEGION_AGENT`, which a daemon of the release before makes in a live pod of this release, restores as that release did: the issue's workspace first, a failure of which fails the launch, then each shared `<issue>.<part>` copy within the restore budget.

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

## Component notes

The notes in `.dispatch/architecture/` at the repository root that describe this module:

- `.dispatch/architecture/daemon.md`: the Go coordinator, with `scripts/e2e/`, the live proofs.

- `.dispatch/architecture/daemon-api.md`: the coordinator API and the `legion` CLI.

- `.dispatch/architecture/daemon-identity.md`: identity and credentials, with `internal/paneuser`, the Unix user panes run as.

- `.dispatch/architecture/daemon-state.md`: the coordinator's state and the issue record.

- `.dispatch/architecture/daemon-supervision.md`: process supervision and the runtimes.

- `.dispatch/architecture/daemon-workflow.md`: admission and the workflow.

- `.dispatch/architecture/workspace.md`: workspace provisioning.

- `.dispatch/architecture/kubernetes-runtime.md`: the Kubernetes runtime and the worker image, whose Dockerfile is this module's `docker/worker.Dockerfile`.
