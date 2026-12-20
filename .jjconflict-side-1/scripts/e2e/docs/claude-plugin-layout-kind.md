# claude-plugin-layout-kind.sh

This proof runs five real Claude Code launches on a private kind cluster.
One shared evidence reader requires the exact plugin directories, one Legion hooks load, a successful Legion phase-hook Stop call, a fresh completed marker turn, and that generation's API and stored activity.
The driver captures all five launches before judging any of them, then prints and saves every verdict before reporting failure.
The same script and reader run on the head and on a control that reverts only the launch selector.

```sh
gh workflow run e2e.yaml -R cybermonklabs/legion --ref <head-branch> -f script=claude-plugin-layout-kind
bash scripts/e2e/claude-plugin-layout-kind.sh
```

The hosted row is `dispatch_only: true` and `head_worker_image: true`.
The existing workflow builds or reuses the checkout commit's worker image before starting this script.
The script resolves that image by digest through `kind_sandbox_worker_image`; it accepts no head-image override.
It also loads exactly `ghcr.io/cybermonklabs/legion-worker@sha256:fda4e706d26a5b15a9a5b5dd8bf4f644e3c09fd6605c28ee2607d3fc8d632632`.
No tag or registry search chooses the older image.

Before either daemon boot, image inspection saves each image's labels, version, contract, Claude Code pin and lockfile, and claude-envoy listing.
The older image must name commit `eb2d7c2cf4601f23c71a7e7f0d0b0f3471874406` and contract 330.
Its own `legion/.claude-plugin/plugin.json` and `legion/hooks/hooks.json` must be readable regular files, and `legion/roles/` must be absent, including as a symlink.
The script saves that manifest and hooks file verbatim.
The head image must name the checkout's commit.
Neither image's plugins or other image files are replaced.

## Configuration without a cluster

`TestTheClaudePluginLayoutProofsFilesLoad` in `packages/daemon/internal/daemon/claude_plugin_layout_config_test.go` writes the older boot's configuration, then replaces it at the same path with the head boot's, through the same untagged writer the live driver uses.
It loads each file through the real configuration loader with an isolated environment lookup.
It checks both Claude backends, the configured testing role and readable prompt, the implementer/checker default steps, the worker image, the complete setup argv and wrapper bytes, the model environment, and the release clocks.
The YAML encoder uses two-space indentation and writes the opaque setup script as an explicitly double-quoted string to preserve every byte, including its initial newline.
Two-space indentation alone does not preserve that newline in yaml.v3's literal form.

```sh
go -C packages/daemon test -count=1 -timeout=150s -run '^TestTheClaudePluginLayoutProofsFilesLoad$' ./internal/daemon
```

This check starts no daemon or cluster and gives no plugin, hook or argv verdict for a live launch.

## Runtime and launches

The script uses the pinned kind, node image, Agent Sandbox v1.0.3 and gVisor of [`lib/kind-sandbox.sh`](lib/kind-sandbox.md).
A static Go test driver and the real Envoy listener run on the kind network beside a private Postgres.
The driver starts its own NATS and uses the existing model, GitHub, Dispatch, token and leak-check stand-ins.
The script builds a static `fixturebuckets` beside the listener and passes their directory through `LEGION_E2E_PREBUILT_ENVOY`, so the driver compiles no Envoy command in its container.
Before starting the listener, the shared fixture provisions its own NATS through the same server's loopback address and port.
Clones reach the public `octocat/Hello-World` repository without a real credential.
No model service, deployment secret or operator kubeconfig is used.
Every cluster operation names the run's own kubeconfig and context.

`TestClaudePluginLayoutOnAnOlderWorkerLive` in `packages/daemon/internal/daemon/claude_plugin_layout_kind_live_test.go` builds behind `e2e`.
It boots the head daemon through `overrides.runtime`, using `burstableLiveRuntime` over the daemon's own store and worker stream, with `opts.Agent = nil` and the real `keptPodStart` recorder.
This test seam bypasses normal runtime assembly and boot checks, including the strict current-image plugin probe.
Production boot validation is unchanged.
The driver checks Agent Sandbox installation and each launch's pod UID, requested image, actual imageID, gVisor runtime and zero container restarts explicitly.
Actual imageIDs must match the node's recorded CRI identity of the loaded digest.

The launches are:

1. `A-new-older`: issue A's implementer starts on Claude Code in a new pod of the pinned older image.

2. `B-deployment-older`: issue B advances from implementer to its configured checker step on the older image.

3. `A-resumed-older`: the daemon stops and boots on the same store and held API and stream sockets, now configured with the head image.
   After the restarted daemon adopts A's running process, the operator API suspends and resumes A.
   The resumed launch must have a newer generation, the same session, pod UID and actual imageID, and still run the older image.

4. `C-new-head`: issue C's implementer starts in a different pod of the head-built image during the second daemon boot.

5. `D-deployment-head`: issue D advances to its configured checker step on the head-built image during the second boot.

The configuration defines `checker` with testing type, a real prompt file and the Claude backend, and gives its default task the steps `implementer checker`.
A and C retain their suspended-implementer seed.
B and D start at step 1 of a stored configured default task; their real implementers register, answer ready and complete through the same-session handoff API.
The production workflow advances the task to step 2 and starts checker, rather than the driver inserting or operator-spawning a checker claim.
Checker uses its configured prompt without a per-claim prompt override.
The driver seeds while no daemon runs, because a daemon builds its claim machines at boot; no controller or architect takes a turn.
A boot may start a seeded claim itself, so the driver sends the operator's resume only while that claim is suspended, and records every response status.
The idle-release period is 120 minutes, above the driver's 90-minute deadline.
Both boots and all launches use `LEGION_STALL_RESUME_MS=7200000` and `LEGION_STALL_REMINDER_MS=7200000`.
The daemon records those settings before each boot, forwards them through its normal launch path, and the wrapper records their effective values at execution.
A different effective value fails capture.

## Typed synchronization and generation boundaries

Each launch first waits for that generation's registration answered 200 and ready request answered 204.
Before delivering its unique task marker, the driver also waits for the generation's Ready fact to have a committed `Store.Processed` mark, followed by a drained startup-work snapshot.
The mark uses `terminalSource` and `terminalEventID` for the claim's launch generation, not the issue's generation.
A 204 alone is not the commit barrier: terminal handling reports workflow-application errors separately from the ready response.
The driver reads the current issue and constructs `record.RunKey`, then uses `record.RoleRuns` to read applicable queued supervise rows before the stored claim.
The positive Ready mark prevents an empty queue read from preceding Ready's phase-work decision and outbox commit.
The rows-first order prevents a deleted queued start from being paired with the older claim state from before that start ran.
Only a snapshot with no queued rows and an idle, pending-free claim can pass.
After the store snapshot, the driver reads the live operator claim and requires the same generation to be idle and pending-free too.
Missing readiness or a missing committed mark, a non-idle claim, pending work or queued work keeps the typed wait open.
A store/API read failure, a failed or retired claim, or an unexpected launch generation fails capture and retains its evidence.
The driver then records `DeliveredAt` and posts the marker once; a refused delivery fails capture without a retry.
There is no sleep or stability window, no written activity or cleared state, and no driver override of the production missing-report grace timer.
Capture waits for a model request containing that marker and the same generation's idle claim with no pending task and fresh `LastTurnStart` and `LastTurnEnd` timestamps.
It never waits for activity or a hook line, so an older-image launch without the plugin can complete capture too.
The driver reads `Store.ClaimActivity` once the turn ends and saves that generation's report before another generation can clear the activity columns.
An absent report is recorded as `found: false`; a failed store read fails capture.

The setup command runs after the generation's pinned Claude Code install.
It keeps the installed executable as `claude.real` and puts a wrapper at that generation's installed `claude` path.
The wrapper records its incoming argv as NUL-delimited words, records only an explicit allowlist of effective environment values, and ends with `exec <real claude> --debug --debug-file <generation file> "$@"`.
No Claude Code, bridge or MCP stand-in replaces the real image's programs.

The generation file is `/legion/scratch/claude-plugin-layout/<role>/g<generation>/debug.log`.
The wrapper leaves `CLAUDE_CONFIG_DIR`, session files and plugin directories unchanged; it neither predicts nor rotates a session-named debug log.
Its metadata records the actual `addedArgv` words, the exact `debugLog` path and `debugBoundary: "generation-local-explicit-file"`.
Only the first exec of a generation writes its captured argv, metadata and debug log.
Any later exec writes `extra-<pid>.argv.nul` and passes its own `extra-<pid>.debug.log` to `--debug-file`, so it cannot overwrite or append to the first exec's captured log.
The saved capture-directory listing records those extra files.
Both actual image captures must demonstrate that their pinned Claude Code accepts `--debug-file`, including the older image's 2.1.310 CLI.
Current upstream documentation does not prove support in either image.
A launch that refuses the flag and runs no marker turn fails capture; it is not a negative control.
The driver also saves a full pod log after A is suspended and before it resumes, with its byte length and SHA-256 in the resumed capture record.
The resumed capture's full pod log is cumulative; its recorded prefix boundary and turn timestamps distinguish the two generations without parsing log text during capture.

## Evidence files

`CLAUDE_PLUGIN_LAYOUT_KIND_EVIDENCE_DIR` names the artifact directory, or defaults to a fresh directory under `TMPDIR`.
The script prints that directory and retains it on success and failure.
The existing workflow uploads it as `e2e-claude-plugin-layout-kind-<run id>-<attempt>` even when capture or validation fails.

| Path | Contents |
| --- | --- |
| `run.json`, `head.txt` | Proof mode, checkout SHA, both image references, workflow run and attempt, and timeout settings |
| `images/{older,head}/` | Labels, version, contract, Claude Code pin and lockfile, plugin listing, and CRI `id`/`repoDigests`; the older directory also holds its actual Legion manifest and `hooks.json` |
| `boot-{older,head}.json` | Boot time, configured image, daemon contract, daemon stall-timer values, sanitized checker configuration and default steps |
| `daemon.log`, `listener.log`, `nats.log`, `proof.log`, `transcript.log` | Daemon, service, driver and script output |
| `api-status.jsonl` | Sanitized API observations, persisted as requests complete |
| `operator-status.json` | Operator action, claim, generation, response status and time, without request or response bodies |
| `launches/<name>/capture.json` | Claim, role, generation, session, configured image, pod identity and imageID, marker and completed-turn facts, API observations, stored activity snapshot, log boundary, capture time and completeness |
| `launches/<name>/configured-step.json` | For checker, its declared role/type/backend and prompt basename/hash, stored task/steps/place, and claim/session/generation association |
| `progression-<issue>.json` | Accepted implementer handoff/completion association and resulting checker step, without a grant or secret |
| `launches/<name>/metadata.json` | Wrapper generation/session, real executable path/size/mode, actual added `--debug --debug-file <generation file>` argv, exact debug path/boundary, start time and allowed effective environment |
| `launches/<name>/argv.nul` | Raw incoming Claude argv words, checked without whitespace splitting |
| `launches/<name>/debug.log`, `pod.log` | Raw generation-specific debug log and full bounded roles-container log |
| `launches/<name>/pod-capture-dir.txt` | `ls -la` of the generation's wrapper directory in the pod |
| `*.command.json` beside pod files | Equivalent kubectl command, including this run's kubeconfig, context, pod, container and file path |
| `*.stderr.txt` beside pod files | Diagnostics from a pod read that otherwise succeeded |
| `A-resumed-older-before-pod.log` | Full pod log after suspension and before the resumed generation starts |
| `launches/<name>/verdict.json`, `verdicts.json` | Per-launch pass/fail and named violated observations, all saved before a failed verdict fails the driver |
| `report.json` | Proof mode, failure flag, project, image references, all reached launch records, operator actions and verdicts |

An API observation has `at`, `route`, `method`, `status`, `claim`, `session`, `generation`, `requestGeneration`, `generationSource`, for registration `pluginContract`, and `unparsed` where the recorder could not decode a body it still forwarded.
A call that reaches the recorder while no daemon serves is answered and recorded as 502.
Ready carries its request generation explicitly.
Activity carries no generation on the wire: its per-registration secret is the fence.
The recorder associates that secret's hash with its registration only in memory and writes `generationSource: "registration-secret"`.
Registration records use `generationSource: "registration-response"`; a request with an explicit generation uses `"request"`.
No secret, secret hash, authorization header or raw API body is persisted.

The driver container has no kubectl, so the script copies the host's kubectl beside it, checks that it runs there, and the driver reads pod files with `kubectl exec`.
Each log/file stream has a 32 MiB bound and a one-minute read deadline.
Pod logs use neither `--tail` nor a server-side byte limit.
An over-bound stream, failed pod read, failed store or cluster read, undecodable capture file, copy failure or close failure fails capture and writes a sibling `.error.txt` when possible.
A partial file is retained, never treated as an empty successful observation.
On failure the driver saves metadata/status for all project pods, including cache-only pods, and full bounded roles logs only for pods whose container list includes `runtime.IssuePodContainer`.
A failed read of a roles container remains a capture failure.
The script's failure dump saves metadata/status and events only, not PodSpec, Sandbox spec or `describe` output.
It calls shared kind teardown without that helper's credential-bearing failure dump.

## Shared reader and real fixtures

`readLayoutEvidence` and `TestClaudePluginLayoutEvidence` live in the untagged `packages/daemon/internal/daemon/claude_plugin_layout_evidence_test.go`.
The live driver reads its artifact directory through the same function that the unit test calls on embedded real excerpts.
It starts no cluster or daemon and imports no Kubernetes or supervision implementation.
Every input is read through its 32 MiB bound to EOF, including any late read or close error, before a good prefix can count.

The expected plugin lists are independent literals, not calls to the argv producer:

- Older image: exactly `/opt/legion/claude-envoy`, then `/opt/legion/claude-envoy/legion`.

- Current implementer: exactly `/opt/legion/claude-envoy`, `/opt/legion/claude-envoy/legion/roles/implementer/legion`, `/opt/legion/claude-envoy/legion/roles/implementer/superpowers`, then `/opt/legion/claude-envoy/legion/roles/implementer/compound-engineering`.

- Current configured checker: exactly `/opt/legion/claude-envoy`, then `/opt/legion/claude-envoy/legion/roles/implementer/legion`, with no community plugin.

The reader preserves NUL-delimited argv words and refuses missing terminators, empty words, incomplete flag/value pairs, duplicates and reordered plugin lists.
It checks the argv session and generation-local MCP and prompt paths against the typed capture.
The wrapper metadata must identify the same generation and session, an executable real Claude, the explicit generation-local debug file, its actual added diagnostic argv and the effective two-hour stall settings.
Image identities must match the captured CRI record.
A's second launch retains A's pod UID, creation time, actual older image and session, but has a newer generation; its configured image is deliberately the head image.
C and D must have distinct current-image pods and sessions from A.

The debug reader counts exactly one enabled Legion `Read hooks.json` line from the expected layout's path.
Relevant debug timestamps must lie in that wrapper's generation epoch.
A Stop requires `mcp_tool calling legion/legion_phase_hook with 4 arg(s)` followed by that call's successful Stop result inside the marker turn.
The captured image's `hooks.json` defines Stop's four input fields; UserPromptSubmit has two.
A UserPromptSubmit call and an unrelated Envoy shell Stop success cannot satisfy this rule.
The pod reader requires the generation's actual bridge executable and session plus a fresh `<role>: agent_start` / `agent_end` pair after marker delivery.
The raw and typed turn intervals must overlap, and the Stop call and result must fall in both intervals.
There is no timing tolerance or sleep.
For resumed cumulative pod logs, the reader verifies and excludes the exact pre-resume byte prefix and its SHA-256 before looking for that generation's bridge and turn.

The typed launch must be complete, contain a positive marker request count and a fresh completed idle turn, and retain successful same-claim/session/generation registration 200 and ready 204 before delivery.
The reader requires a marker-turn activity 204 associated through the registration secret, a known nonzero activity read time after the turn, and a stored report timestamp inside that turn.
An unread snapshot is not an absent report.
An absent report is recorded but fails the proof.

Fixtures under `packages/daemon/internal/daemon/testdata/claude-plugin-layout/` come from five-launch head capture `49130516497` at `8640a45fc1c85410c72eade6d2a5d51f678b0bd1` and control capture `49130516772` at `a95cc8f6d657f567a72a6c8cae9b34f525bd7d09`.
Each arm's `provenance.json` records its job, artifact, head, image digests, source paths and lines, extraction rule, byte counts and SHA-256 values.
The actual `.command.json` records stay beside their pod files.
`extract.py` reproduces the projections from those downloaded captures.
No retained source byte, timestamp, identity or argv word is rewritten.
Resumed pod fixtures keep the original prefix verbatim and project only the suffix.
The fixtures contain only the driver's own tasks and answers, with no credentials.
These capture-only runs supply parser inputs, not final live-proof results.

The test accepts all five head observations and both current-image control observations.
It refuses all three actual older control launches and isolates the missing-hook guard with a deliberate argv-only correction to the control input.
Other explicit mutations cover a community plugin added to the configured checker, duplicate or wrong-path hook loads, extra or reordered plugins, malformed argv, a log cut before the hook, another generation's log, a UserPromptSubmit-only log with Envoy Stop success, invalid metadata/readiness/activity associations, stale turns, corrupt prefix boundaries, and immediate or late failed reads.
Mutations are test inputs, never presented as captured runs.

```sh
go -C packages/daemon test -count=1 -timeout=60s -run '^TestClaudePluginLayoutEvidence$' internal/daemon/claude_plugin_layout_evidence_test.go
go -C packages/daemon test -count=1 -timeout=150s -run '^TestClaudePluginLayoutEvidence$' ./internal/daemon
```

The file-targeted command is the small reader gate; package CI and the hosted proof remain required.
The reader recognizes the debug and roles-container formats in these actual captures, not every past or future Claude Code format.
It validates the driver's captured associations, not a signature over an externally supplied artifact or the authenticity of fabricated capture JSON.

## Head proof and launch-only control

Make a control branch from the final proof head and revert only `launch.claudeArgv` to call `claudelaunch.Argv` as main did.
Keep this driver, wrapper, reader, fixtures, image pin, timers, deadline and assertions identical.
The helper functions remain available so the control's e2e binary still builds.
Record the full diff between that control and the head, then dispatch the same script on each branch.

```sh
gh workflow run e2e.yaml -R cybermonklabs/legion --ref <head-branch> -f script=claude-plugin-layout-kind
gh workflow run e2e.yaml -R cybermonklabs/legion --ref <control-branch> -f script=claude-plugin-layout-kind
```

The head must pass all five launch verdicts.
The control must complete all three older-image marker turns with ready 204 and successful absent-activity reads, then fail their missing Legion load, Stop and activity evidence or legacy argv assertions.
Both independent current-image launches must pass.
A control that never launches or runs no marker turn is not evidence of the defect.
No control mode or expected-failure-success flag changes the verdict.
Both runs keep every reached observation and every launch verdict on failure.

## Host and time bounds

The host needs amd64 Linux, `docker`, `go`, `git`, `bun`, `openssl`, `jq`, `kubectl`, `curl`, `zstd`, GNU `tar` with `--zstd`, `sha256sum`, `sha512sum` and `timeout`.
`bun` bundles [`lib/kind-broker.sh`](./lib/kind-broker.md#libkind-brokersh)'s fake broker, the daemon's `runtime.kubernetes.agent_secrets` under `dispatch_token_broker`, which the cluster serves over https under a CA `openssl` makes; the `broker-registrations` check fails a run in which the daemon registered no role's session there.
No host Oh My Pi, host jj or extra apt package is required.
The driver deadline is 90 minutes.
The outer guard sends TERM at 135 minutes and allows five more minutes for termination, so the whole script, including teardown, has a 140-minute bound.
If the driver spends its full 90-minute budget, 45 minutes remain for other work and five for termination.
A driver that starts late can be cut short by the outer guard.
The hosted row allows 150 minutes: 140 for that guarded script and 10 for workflow setup and artifact upload.
These are hang guards, not measured latency claims.
The script removes its own containers, cluster and work directory on exit and leaves the capture directory intact.
A killed cleanup may leave resources until the hosted runner is discarded.
The proof is dispatch-only, so this row adds zero scheduled runs per day and zero scheduled runner cost.
