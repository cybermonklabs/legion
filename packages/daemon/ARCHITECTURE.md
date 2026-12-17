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
  A handler that finds, under the fact lock, that what its `Reader` read before the transaction no longer stands (`internal/intake/reads.go`) refuses the transaction with `ErrStaleRead`, and `ApplyFact` reads the fact again and applies it in a new transaction, up to three attempts in all.

- Facts apply one at a time under one lock, not one per tree: admission's promotion writes another tree's records, so per-tree locks would need cross-tree ordering and could deadlock.

- `internal/issuelock` is taken before the fact lock and never while it is held: an acceptance holds its issue's lock while its fact waits for the fact lock.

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

- A Dispatch status write by a tree session, or by any other session on a running root, is set back, apart from an owning architect's narrow exceptions on its own children (`sessionStatusWrite`, `internal/workflow/engine_dispatch.go`); a person's write and the daemon's own take effect.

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

- Dispatch's `check.state_changed` events decide a completed tester's move from testing, by the check states at the head the tester tested (`internal/workflow/check_states.go`), where the tester's test record carries a check states serial; the tester then gives no verdict.
  A test record with no serial means Dispatch published no state of that head, and the tester's pass or fail decides instead (`verdictMove`), joined steps included.
  The workflow holds each event's state, head set and serial whether or not it has recorded the issue, so an issue's first testing move reads the states Dispatch published before its record.
  So every issue of the project costs rows, recorded or not: one `check_state_sets` row per repository and head, one `check_states` row per repository, head and check, one `check_state_serials` row per serial, and one `check_state_cursors` row once the boot's catch-up has read it with no record.
  Nothing prunes them.
  The move reads nothing of Dispatch: it waits until the daemon holds every state event through the serial of the tester's test record.
  Where that wait starts at the tester's completion, the completion queues a `testing_fence_bound` outbox row on the board lane, due `testingFenceWait` later, which is `StrandedReleaseWake` (10 minutes); a row on the role-message lane would hold the issue's pod for the whole bound.
  At the bound, while the task still stands in testing on that completion and the daemon still holds no event through the serial, the architect is told once, naming the test record and the serial; the task stays in testing, nothing moves, and an event that reaches the serial later decides as usual.
  A pull request synchronize, a reopen or a read of the pull request at the head the record holds decides the move again.
  The move decides that the pull request left the tested head only on a GitHub read of it answered after the tester's completion (`formerHead`), so a CI check that has not ended at the tested head waits for such a read.
  The tester's completion, or a head move while the move waits, queues a `testing_head_read` outbox row due 30 seconds later (`internal/daemon/testing_head_read.go`).
  The row finishes with no GitHub call once the record holds such a read; otherwise it reads the pull request, up to five attempts, and at that bound holds the task in testing and tells the architect.
  A GitHub read sent before the tester's cleanup push and answered after its completion can still show the head before the push, within the 30 seconds a read is bounded by; closing that window needs each read's request time kept beside the pull request's read time.
  The boot's catch-up lists every issue of the project and reads each one's event log after its durable cursor, `issues.check_states_seq` for a recorded issue and `check_state_cursors` for one with no record, and passes over an issue whose cursor has reached the last sequence the listing names (`internal/daemon/check_states_catchup.go`).
  Before the durable consumers start it reads only the recorded issues that are neither done nor lingering; it reads every other listed issue after they start, in the background.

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

### Credentials, the controller and prompts

- The daemon serves a repository only where both role Apps are installed.
  Legion's roles that write an issue branch act as the implement App and its other roles as the review App, so no role holds the other App's token; the split is a defence, not a boundary against code one role of the issue plants for another to run.
  A project's `github_apps.one_app_for_both_roles` gives up that split: every role acts as the one App; with a key each role's token holds its own role's permissions, and an App on `token_command` gives every role what its command's profile releases, which the daemon does not narrow to the role's set.
  A plan's role acts by its type, and a deployment's role as the App the deployment names.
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
Agents run as tmux panes on one host (`docs/deployment.md`) or in one Agent Sandbox pod per issue (`docs/kubernetes.md`).

## Where to start

- `internal/daemon/daemon.go`: how a legion is assembled.

- `internal/intake/facts.go`, at `ApplyFact`: the fact path.

- `internal/workflow/table.go`: the phase transition table.

## Component notes

`.dispatch/architecture/daemon.md` at the repository root is this module's note, with `scripts/e2e/`, the live proofs.
`daemon-api.md`, `daemon-identity.md`, `daemon-state.md`, `daemon-supervision.md`, `daemon-workflow.md`, `workspace.md` and `kubernetes-runtime.md` beside it describe its parts.
