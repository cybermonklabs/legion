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
  An owning architect may end or park a child it owns; a person's move or the daemon's own status write can take a running tree out of the workflow.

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
  `record.PhaseRow.Entry` records the round's entry, and `PhaseRow.ReviewedHead` records the reviewed head; `namingTheReviewRound` in `internal/workflow/review_round.go` writes the round and head into the reviewer's task.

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
  Notices waiting for that architect across relaunch or idle release stay in order (`earlierNoticeFor`, `internal/daemon/notice_routing.go`).

- Every role of an issue, the reviewer included, shares the working copy of the branch its task names (`internal/workspace`, `internal/launcher`).
  The reviewer reads the commits recorded at its launch, `LEGION_REVIEW_HEAD` against `LEGION_REVIEW_BASE`, which the tmux daemon or the pod's role-init fetches into the shared clone's object store where it lacks them (`ensureReviewObjects`, `workspace.PreparePodReviewObjects`).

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

- Idle release checks that no unpushed work remains, then ends every role process while keeping its session, phase and pending task (`internal/daemon/idle.go`).
  It deletes the pod, disk and Sandbox unless the microVM configuration keeps the volume; durable work therefore belongs in pushed commits or Dispatch, not on an unkept pod's disk.
  The next wake for a released role resumes its claim and brings its pod back (`internal/supervise`, `Claim.Released`).

- `OMP_SESSION_SQL_DSN_FILE` names the live Oh My Pi SQL sessions database shared by the pods, not a database for tests or migrations (`internal/ompsessions`).

- Claude Code's bridge owns its delivery journal (`internal/claudebridge`), separate from Claude Code's transcript: writing a frame to stdin proves no native take, and, once Claude Code has reported a `command_lifecycle` state of an input the bridge wrote, a missing transcript row proves no non-take (`internal/claudebridge/evidence.go`).
  The journal keeps exact attempt identities and frame bytes, positive take evidence and outstanding receipt obligations so another bridge can continue the protocol without repeating an uncertain delivery.
  Replay additionally needs positive producer-side coverage; absence of an output record after a crash is not coverage.
  The coverage is the bridge's capture, a loopback proxy that Claude Code's calls to `ANTHROPIC_BASE_URL` go through and that records each answer in the journal before Claude Code reads it.
  It keeps the bytes of a model message's answer alone: under workload identity federation Claude Code also sends its OAuth token exchange and refresh there, and their answers are credentials.
  The bridge opens the journal and starts the capture before it starts Claude Code; where either fails, Claude Code calls its model directly, no hand-over names a capture, and no restart replays one.
  The capture also stays off where a provider switch, a gateway login or a settings source Claude Code applies to its environment could send a model call past `ANTHROPIC_BASE_URL`, since it witnesses nothing it cannot see.
  A take the journal holds does not bar replay where nothing of the delivery's turn survives, in the restored transcript, the session's subagent files or the journal, and the hand-over's capture witnessed no response after it (`internal/claudebridge/recovery.go`, `replayBar`).
  Each restart judges a delivery's newest hand-over, a replay's own among them, so a replay that a crash cut before any model response is judged again; the restored transcript holding the replay's row, or a response of the replay's capture, keeps it from going out twice.
  A failed read of the restored transcript decides nothing and leaves the delivery owed; a frame a Stop targeted, and one a `UserPromptSubmit` hook that a settings source names would see again, is never replayed.
  `internal/ompsessions` implements the journal's durable store beside its local file, and `cmd/legion` connects them because the launcher and the bridge run in separate processes.
  The launcher restores the stored journal before starting the child; store compaction preserves the unsettled records and the sequence high-water mark.

- Claude Code's bridge is the one writer of held state to Dispatch (`internal/claudebridge/heldreport.go`): as its own Claude Code session, it reports each person's Send it holds and the session's held count to Dispatch's held-reports routes, through the HTTP client `cmd/legion` makes with the pane's Dispatch credential (`claudeBridgeHeldClient`).
  A report decides nothing about a delivery, and the bridge clears an attempt's hold only once that attempt's take is durable; Dispatch clears every other hold in the transaction that settles the attempt.
  A plugin that marks its inbox lines `take_receipts` gets answers that hold a delivery rather than refuse it (`undecided`, `take_unrecorded`, `frame_unrecorded`) and a receipts connection on the inbox, on which the bridge sends each settled or refused line once its journal holds that line durable (`internal/claudebridge/receipts.go`).
  A person's Send the bridge answered `transcript_unread` gets one such line too, once a later read or a replay decides it (`markUnread`, `decideLate`).
  Claude Code never fsyncs its transcript, so the bridge is its one syncer (`internal/claudebridge/journalwire.go`, `transcriptRows`), of each file and of each directory from the file's up to the configuration directory: such a plugin's person's Send is answered taken only where an fsync already covers its row; otherwise it is answered `take_unrecorded` at once, so no later line waits on the fsync, its attempt is reported held `awaiting_take`, and its settled line follows once an fsync covers the row (`answerSynced`, `holdUnsynced`).
  Where no fsync can cover the row, the Send is answered `transcript_unread`, or a plugin whose receipts opening line lists `transcript_unread` gets that line in place of the settled line, and ahead of it where no fsync covered the row within 30 s (`recordUnsynced`).
  A line marked `row_seen`, a person's Send whose plugin recorded Claude Code's own row of it while no take of its line reached the plugin, is never handed to Claude Code, and a handover record alone does not answer it taken: the bridge answers it from its journal's take or refusal of the attempt, as the restart decides an attempt an earlier bridge handed over (taken on its row, or as the frame it replays once where a read finds no row is decided), or from a read of the transcript that finds its row; otherwise it answers it `undecided` and keeps it owed until that row or the restart's decision decides it, which sends one settled or refused line (`answerSeen`, `oweSeen`).
  Claude Code skips a stdin line whose uuid it has read, answering it with its echo alone, so the bridge never writes a uuid twice to the Claude Code process that read it, on any path that brings a line back: a stop's give-back, Envoy's redelivery of a line answered not taken, a claude-envoy 7.3.0 line the bridge hands over once more, or a line refused at its bound (`seen`, `announceRehand` in `internal/claudebridge/receipts.go`).
  A new uuid is safe only once Claude Code can no longer take the line it has, which these show (`lastingDrops`): a cancel it answered `cancelled`, a `cancelled` state before any `started` one, a result naming the line with no turn and a prompt_check error, a hook's removal of it from the queue (`dropped_by_hook`), and a hook's block of it at its own turn's start (a block notice with `prompt_submit_outcome` `blocked_by_hook`, the prompt not kept, then a success result naming the line alone with `num_turns` 0, which also answers the line not taken). Real Claude Code never ran such a line again in the process (dispatch://LINUX-2471/artifact/real-claude-code-never-runs-a-frame-after-a-prompt-check-result-or-a-hook-drop). A read that finds no row and a stop that ends the step without the echo do not show it, since the line may still run.
  Where the line left the queue and is marked `rehand_uuid`, it goes to Claude Code again under a row id of the bridge's own; where it did not, nothing more of it is written, and it is held undecided, its frame decided by a later echo, row or result or by the next start (`awaitRead`); where it left the queue but is unmarked, it is held undecided until the next start, whose Claude Code has read no uuid. In each case the held line is reported as the undecided input and the queue behind it waits.
  A line that is no person's Send, which no claude-envoy marks `rehand_uuid`, is the exception: an agent's message or a relay's notice of the current claude-envoy (a line that names no Dispatch message), or a claude-envoy 7.3.0 line that names none and is no person's Send by its content: one with no `envoy:` header (a phase reminder, the recreated-workspace notice, Dispatch's follower sentences), an Envoy notice (a relay's, a gap or an outage notice), or a card whose envelope carries no Dispatch event (`notPersonsSend` in `internal/claudebridge/receipts.go`, `legacyNotPersonsSend`). That 7.3.0 rule is sound because every route Dispatch delivers a person's message by gives the frame source `dispatch`, which the listener refuses from anyone else, and 7.3.0 renders each such frame as an `envoy:` card holding the `dispatch` block, handed to the bridge unchanged; the comment at `legacyNotPersonsSend` cites the lines. Where its line left the queue for good it goes to Claude Code again under a new row id of the bridge's own with no announcement, since no client maps such a line's rows, and the queue moves on; its answer and receipts lines name its own uuid alone (`namedRow`). Where nothing shows the line left the queue it is held as a person's Send is, since the line may still run. A claude-envoy 7.3.0 person's line that left the queue stays held until the next start, as above, and so do three 7.3.0 cards that may be no person's Send: an agent's Dispatch message, whose card carries the `dispatch` block and reads as a person's; a card past its bound, whose `dispatch` block is one line of JSON; and a card whose envelope cannot be read. Each stalls only a 7.3.0 client's queue, and the next start clears it.
  The bridge first announces the row on each receipts connection whose opening line lists `rehand`, and hands the frame over only once the plugin acknowledges it, which the plugin does once it has saved the row, so no row under it reaches a plugin that cannot map it; the frame and the queue behind it wait for that acknowledgement, its line is answered `undecided` once 5 s pass without one, and the row is announced again on each receipts connection that opens until one acknowledges it.
  The handover record names the row (`row_uuid`), an agent's message's too, so every reader of a uuid Claude Code reports, the echo, lifecycle rows, inits, results, the transcript's reads and syncs and the restart's read, reads it as the attempt's (`lineUUID`, `relate`), and a restart takes the message by its row and never hands it over a third time; a stop's cancel names the row, and a person's Send's take answer and settled line carry it as `row_uuid`.
  The answer that a line was not taken, and the refused line of a held one, name such a drop as `drop`, `hook` for a hook's removal or block and `prompt_check` for a prompt_check result (`InboxAnswer.Drop`, `droppedByHook`, `droppedAtPromptCheck`), and the journal's refused record keeps it, so claude-envoy can post the Send's error reply that names it where the frame is given up; a client that predates the member reads the answer as before.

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

- `read_release_records` uses the plugin's in-process claim token and secret; the role handles no credential and writes none to disk (`internal/api/claims.go`).

- The controller is the project's one persistent, wake-driven session, run by the daemon in a Kubernetes pod or in its tmux window, or started by the operator (`internal/daemon/controller.go`).
  Its `legion` tool holds the controller grant; it does not invoke the daemon from bash.
  Among agents, only the controller's grant may stop, retry, suspend, resume, compact or request a fresh session (`internal/api/agentdoor.go`).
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
  Its outbox keeps and retries a notice when the listener reports `no_holder`, `holder_lapsed` or `delivery_failed`; the supervisor resumes a released claim on its next wake (`internal/daemon/notice_exceptions.go`, `internal/supervise`).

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
