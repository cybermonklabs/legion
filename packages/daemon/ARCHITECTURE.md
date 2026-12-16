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
  A notice goes to the nearest architect at or above its issue whose claim holds its role, else the tree root; child status and close notices start at the parent, and catch-ups and owner-step notices stay with the issue's own architect, in order across a relaunch or an idle release.

- Every role of an issue, the reviewer included, shares one working copy of its branch; the reviewer reads the head and base recorded at its launch, not the working copy's moving head.
  It reviews its issue's own pull request while that is open; else the pull request and head an architect of its tree assigned it (`assign_review`), while the issue stands at the generation, its tree at the run and its own pull request at the one the assignment was written at; else the issue's own merged or closed pull request.
  The launch reads that choice in one snapshot, so the head that fences delivery is the head it reviews.
  An assigned pull request GitHub answers at another head holds the launch, charged nothing, until the architect's next assignment or three hours and five minutes from the launch, five minutes past the longest Envoy keeps a role message for an absent holder; then the launch fails, charged, under the cause `assigned_head_moved`.
  Recording an assignment retries a reviewer failed under that cause and no other failed reviewer, so repeated assignments cannot restart a crash-looping one.

- A role's start warms the workspace's codegraph index under one lease, and roles query the index rather than index it themselves.

- Under Kubernetes, one pod per issue runs every role in one container under one memory limit, in gVisor or a GKE Sandbox microVM; near the limit, a gVisor pod's launcher kills the processes `internal/memoryguard` chooses.
  The pod's volume holds the clones, workspaces, `$TMPDIR` and caches; home and `/tmp` go with the pod.

- Idle release first checks that no unpushed work remains, then ends the role processes and keeps each claim's session, phase and pending task.
  It deletes the pod and, unless a microVM keeps it, the volume, so durable work belongs in pushed commits or Dispatch; the next wake resumes the claim.

- `git_base_url` is a deployment's defence, not a boundary: a role can rewrite its clone's remotes.
  A `git_ca_file` bundle is trusted only for that base's scheme, host, port and path prefix.

- The worker image is public and ships no Claude Code, whose license grants no redistribution, and no Chrome: a pod downloads each when it needs it.

- Never give a test or a migration the database `OMP_SESSION_SQL_DSN_FILE` names: it is the live sessions database every pod shares.

### Claude Code's bridge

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

- A row no journal record links to a line is matched by its words alone, by the first-start rule (`internal/claudebridge/native_writes.go`, `takeByRestoredRow`), whose rows are those of a bridge that kept no journal: the restored transcript's user rows past the journal's newest `transcript_read` record, which the bridge appends before each compaction of its own once its first read of the transcript has decided what waited for it, written after the newest record the journal held at the start's open other than a capture start (`restoredAfter`), or all of them where it holds none, so the rule applies after any run of a bridge that kept no journal, a start refused before Claude Code started and a rollback's roll forward included, though the journal file exists; a journal-keeping run's own unnamed rows, text typed into its pane among them, are told from those only by that record and that time.
  The cards and Sends of one text that wait together for one decision are counted together, and a later one alone, against the rows of that text no card or Send took: where they outnumber those rows none is taken, each is answered `transcript_unread`, never written, and journaled (`outnumbered`), since a row cannot say which of them Claude Code wrote and a Send handed over beside it could run twice; equal counts take one row each, in order, and a take answered before a later Send of the same words arrives stays, though that row may be the later Send's.
  The start that first loads such rows journals those no record names (`restored_rows`, `recordRestoredRows`) before any `transcript_read` record covers them, and they stay the rule's rows at every later start while the transcript holds them, with each take that rests on one: Envoy's stream keeps a frame 72 hours, so a frame of the journal-less bridge may come after the next compaction; a compaction drops the record once it is older than those 72 hours and 2 s, when no such frame can come.
  A plugin an upgrade kept in its pane (claude-envoy 7.3.0, 9.0.x) sends a Send the journal-less bridge already handed over again only as a card, which names its message in the envelope alone; once Dispatch's record shows it not withdrawn, the rule counts it as the Send's own line, with Dispatch's whole body for its words, since 9.0.2 cuts a long body, and the envelope's `at` for its time (`decidedByRestoredBody`), and a take is journaled as that line's, so a restart answers a later card from the journal.
  A card the rule may take whose record cannot be read waits unanswered, and one whose record gives no body (a deleted message) is refused, since that client writes none of its later deliveries while one waits; neither is handed over, and its Send is reported held `undecided_input`, so the person's card reads held, not delivered, until a later take clears it; the relay's notice that gives up a card the rule decided or holds carries the Send's words and is answered `withdrawn`, never shown.
  Where the project requires proven sessions, Dispatch refuses a pane's unproven bearer that hold (`HELD_NOT_PROVEN`), so the card still reads delivered with no word.

- Claude Code's bridge is the one writer of held state to Dispatch (`internal/claudebridge/heldreport.go`): as its own Claude Code session, it reports each person's Send it holds and the session's held count to Dispatch's held-reports routes, through the HTTP client `cmd/legion` makes with the pane's Dispatch credential (`claudeBridgeHeldClient`).
  A report decides nothing about a delivery, and the bridge clears an attempt's hold only once that attempt's take is durable; Dispatch clears every other hold in the transaction that settles the attempt.

- A plugin that marks its inbox lines `take_receipts` gets answers that hold a delivery rather than refuse it (`undecided`, `take_unrecorded`, `frame_unrecorded`) and a receipts connection on the inbox, on which the bridge sends each settled or refused line once its journal holds that line durable (`internal/claudebridge/receipts.go`).
  A person's Send the bridge answered `transcript_unread` gets one such line too, once a later read or a replay decides it (`markUnread`, `decideLate`).
  Claude Code never fsyncs its transcript, so the bridge is its one syncer (`internal/claudebridge/journalwire.go`, `transcriptRows`), of each file and of each directory from the file's up to the configuration directory: such a plugin's person's Send is answered taken only where an fsync already covers its row; otherwise it is answered `take_unrecorded` at once, so no later line waits on the fsync, its attempt is reported held `awaiting_take`, and its settled line follows once an fsync covers the row (`answerSynced`, `holdUnsynced`).
  A Send answered taken gets its settled line too, once the owed mark that its answer waits for is durable (`settleSynced`): the plugin posts the write receipt beside the Send's own row or at that line, and it hears of the row only over Claude Code's mod link, which may be down.
  Where no fsync can cover the row, the Send is answered `transcript_unread`, or a plugin whose receipts opening line lists `transcript_unread` gets that line in place of the settled line, and ahead of it where no fsync covered the row within 30 s (`recordUnsynced`).

- A line marked `row_seen`, a person's Send whose plugin recorded Claude Code's own row of it while no take of its line reached the plugin, is never handed to Claude Code, and a handover record alone does not answer it taken: the bridge answers it from its journal's take or refusal of the attempt, as the restart decides an attempt an earlier bridge handed over (taken on its row, or as the frame it replays once where a read finds no row is decided), or from a read of the transcript that finds its row; otherwise it answers it `undecided` and keeps it owed until that row or the restart's decision decides it, which sends one settled or refused line (`answerSeen`, `oweSeen`).

- Claude Code skips a stdin line whose uuid it has read, answering it with its echo alone, so the bridge never writes a uuid twice to the Claude Code process that read it, on any path that brings a line back: a stop's give-back, Envoy's redelivery of a line answered not taken, a claude-envoy 7.3.0 line the bridge hands over once more, or a line refused at its bound (`seen`, `announceRehand` in `internal/claudebridge/receipts.go`).
  A new uuid is safe only once Claude Code can no longer take the line it has, which these show (`lastingDrops`): a cancel it answered `cancelled`, a `cancelled` state before any `started` one, a result naming the line with no turn and a prompt_check error, a hook's removal of it from the queue (`dropped_by_hook`), and a hook's block of it at its own turn's start (a block notice with `prompt_submit_outcome` `blocked_by_hook`, the prompt not kept, then a success result naming the line alone with `num_turns` 0, which also answers the line not taken).
  Real Claude Code never ran such a line again in the process (dispatch://LINUX-2471/artifact/real-claude-code-never-runs-a-frame-after-a-prompt-check-result-or-a-hook-drop).
  A read that finds no row and a stop that ends the step without the echo do not show it, since the line may still run.
  Where the line left the queue, it goes to Claude Code again under a row id of the bridge's own: announced first where the line is marked `rehand_uuid`, and with no announcement where it is not.
  Where it did not leave the queue, nothing more of it is written, and it is held undecided, its frame decided by a later echo, row or result or by the next start (`awaitRead`); the held line is reported as the undecided input and the queue behind it waits.
  For a marked line the bridge first announces the row on each receipts connection whose opening line lists `rehand`, and hands the frame over only once the plugin acknowledges it, which the plugin does once it has saved the row, so no row under it reaches a plugin that cannot map it; the frame and the queue behind it wait for that acknowledgement, its line is answered `undecided` once 5 s pass without one, and the row is announced again on each receipts connection that opens until one acknowledges it.

- A line not marked `rehand_uuid` goes with no announcement, since its client never acknowledges one (`announceRehand` in `internal/claudebridge/receipts.go`).
  claude-envoy 7.3.0 and 9.0.x mark no line and write the same `{id, content, blocks, message}` with no uuid; they link a person's row by its words and no card's row, answer a line by its id, and post no write receipt, so none of their readers needs the line's own uuid.
  The current claude-envoy marks every person's Send, so its unmarked line is an agent's message or a relay's notice.
  So every unmarked line goes alike, a person's line or card, an agent's Dispatch message, a phase reminder, a notice or a card whose envelope cannot be read, and the queue behind it moves on.
  A person's Send's take answer names the row as `row_uuid`, which those releases do not read; an agent's message's answer and receipts lines name its own uuid alone (`namedRow`).

- The handover record names the row (`row_uuid`), an unmarked line's too, so every reader of a uuid Claude Code reports, the echo, lifecycle rows, inits, results, the transcript's reads and syncs and the restart's read, reads it as the attempt's (`lineUUID`, `relate`), and a restart takes the message by its row and never hands it over a third time; a stop's cancel names the row, and a person's Send's take answer and settled line carry it as `row_uuid`.
  The answer that a line was not taken, and the refused line of a held one, name such a drop as `drop`, `hook` for a hook's removal or block and `prompt_check` for a prompt_check result (`InboxAnswer.Drop`, `droppedByHook`, `droppedAtPromptCheck`), and the journal's refused record keeps it, so claude-envoy can post the Send's error reply that names it where the frame is given up; a client that predates the member reads the answer as before.

### Credentials, the controller and prompts

- The daemon serves a repository only where both role Apps are installed.
  Legion's roles that write an issue branch act as the implement App and its other roles as the review App, so no role holds the other App's token; the split is a defence, not a boundary against code one role of the issue plants for another to run.
  A plan's role acts by its type, and a deployment's role as the App the deployment names.
  The `gh` shim picks the credential for the owner a command names, so no agent supplies a token; the jj overlay and `legion git`, not roles, write commit attribution.

- The controller is the one persistent session, and hears a parked tree's decisions; among agents, only its grant may stop, retry, suspend, resume or compact an agent, or give it a fresh session.
  Its `set_status` is fenced to the Dispatch sequence it read, and its `replace_pod` replaces a pod only when no unpushed work remains.

- A failed role-lane delivery is the daemon's liveness signal, not a worker's recovery task: the outbox keeps and retries the notice, and the supervisor resumes a released claim on its next wake.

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
