# claude-plugin-layout-kind.sh

This proof runs three real Claude Code launches on a private kind cluster.
One shared evidence reader requires the exact plugin directories, one Legion hooks load, a successful Legion phase-hook Stop call, a fresh completed marker turn, and that generation's API and stored activity.
The driver captures all three launches before judging any of them, then prints and saves every verdict before reporting failure.
The same script and reader run on the head and on a control that reverts only the launch selector.

```sh
bash scripts/e2e/claude-plugin-layout-kind.sh
```

The head boot runs a published worker image, which the script resolves by digest through `kind_sandbox_worker_image`.
When the checkout differs from an ancestor only in the driver package's Go tests (`packages/daemon/internal/daemon/*_test.go`) and under `scripts/e2e`, set `CLAUDE_PLUGIN_LAYOUT_KIND_IMAGE_COMMIT=<commit>` to that ancestor, and the head boot uses the ancestor's image; no image is built.
Otherwise the script uses the image of the checkout's own commit, which must be published first: `gh workflow run release.yaml --repo cybermonklabs/legion --ref main -f source_commit=<full-commit-sha>` starts that build, for those allowed to run it, and its test image publisher pushes the image.
In both cases the committed trees of the image's commit and `HEAD`, compared with renames split into deletion and addition, may differ only in those paths.
The script also refuses every change Git reports in a tracked file, every tracked file whose edits Git would not report because its index entry is marked assume-unchanged or skip-worktree, every unmerged entry, and every untracked or ignored file of the checkout outside a `node_modules/` directory, so its receipt names the checked-out commit.
Git compares the tracked files with `core.fsmonitor` off, so a filesystem monitor that missed an edit does not hide it.
It allows untracked and ignored paths under `node_modules/`, where the broker step's `bun install` writes from the tracked lockfiles; it matches the path only and does not inspect what those directories hold, which the fake broker can bundle.
It also refuses an image commit that is not an ancestor of `HEAD`, and a driver package that embeds files by a pattern that could take in a test file.
Go builds leave test files out and no stage of the worker image copies `scripts/e2e`, so that image holds the checkout's code; the driver, and the daemon it boots, are built from the checkout itself.
Run it from a full, clean checkout with no assume-unchanged entries, and keep `CLAUDE_PLUGIN_LAYOUT_KIND_EVIDENCE_DIR` outside it.
The script also loads exactly `ghcr.io/cybermonklabs/legion-worker@sha256:fda4e706d26a5b15a9a5b5dd8bf4f644e3c09fd6605c28ee2607d3fc8d632632`.
No tag or registry search chooses the older image.

Before either daemon boot, image inspection saves each image's labels, version, contract, Claude Code pin and lockfile, and claude-envoy listing.
The older image must name commit `eb2d7c2cf4601f23c71a7e7f0d0b0f3471874406` and contract 330.
Its own `legion/.claude-plugin/plugin.json` and `legion/hooks/hooks.json` must be readable regular files, and `legion/roles/` must be absent, including as a symlink.
The script saves that manifest and hooks file verbatim.
The head image must name the commit it was resolved for, in its version and as its exact `org.opencontainers.image.revision` label: the checkout's, or the one `CLAUDE_PLUGIN_LAYOUT_KIND_IMAGE_COMMIT` names.
Neither image's plugins or other image files are replaced.

## Configuration

`writeLayoutCaptureConfig` in `packages/daemon/internal/daemon/claude_plugin_layout_config_test.go` writes the older boot's configuration, then replaces it at the same path with the head boot's; the live driver writes both through this writer.
The YAML encoder uses two-space indentation and writes the opaque setup script as an explicitly double-quoted string to preserve every byte, including its initial newline.
Two-space indentation alone does not preserve that newline in yaml.v3's literal form.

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
It boots the head daemon through `overrides.runtime`, using `burstableLiveRuntimeAt` with each boot's leak-check setting over the daemon's own store and worker stream, with `opts.Agent = nil` and the real `keptPodStart` recorder.
This test seam bypasses normal runtime assembly and boot checks, including the strict current-image plugin probe.

A normal clean boot does not launch a role on the older image.
The boot probe runs the image's own `legion probe-image` in a probe pod with the head's daemon API contract, the older image's plugin declares contract 330, and the daemon stops at boot.
A pod that an older daemon built keeps its layout after the head daemon restarts and starts a role in it again.
The older boot stands in for that pod.
Its runtime client rewrites each Sandbox pod template whose roles container runs the pinned older image and carries the head's shared `role-secrets` volume, on create or in a JSON patch that adds or replaces `/spec/podTemplate`, into the older image's own credential layout.
In that layout each role has its own `launcher-<role>`, `gh-<role>`, `private-<role>` and `state-<role>` volumes, and `agent-secrets-key-<role>` when the broker is set, mounted under `/var/run/legion/roles/<role>/`.
They replace the head's `role-runtime`, `role-secrets` and `role-broker-keys` volumes.
An older launcher reads its role's token from `/var/run/legion/roles/<role>/launcher/LAUNCHER_TOKEN` and cannot copy it from the head's shared `role-secrets` projection.
The head boot builds C's pod in the head's layout.
`layoutOlderSlots` in `packages/daemon/internal/daemon/claude_plugin_layout_slots_test.go` makes the rewrite, and its unit tests compare the result with a literal of the older layout.
The client records each template it rewrote, by Sandbox, once the API accepts the write.

Each image pins its shared public leak check in `LEGION_LEAK_CHECK_TAG`: the older image `leak-check-v45`, the head image `ghroute.ReadsProvenCheckTag`.
The manifest covers `gitleaks.toml` only from `leak-check-v69`, so the two pins have different digests, and a daemon refuses a new pod whose pin's digest is not its deployment's.
As the older daemon that built A's pod did, the older boot configures the digest of the older pin; the head boot configures the head pin's.
The driver passes each boot's setting to `burstableLiveRuntimeAt`, and the other kind proofs keep the head pin's through `burstableLiveRuntime`; a unit test reads the stand-in check at each pin through the options a boot's runtime is built from and requires the digest those options tell a role.
When the head boot starts a role again in A's kept pod, it tells the role the digest that pod's own pin was served.

The driver checks Agent Sandbox installation and each launch's pod UID, requested image, actual imageID, gVisor runtime and zero container restarts explicitly.
The driver also checks the older layout on A's first launch, after the first-generation hello on the restarted daemon, and after the retry.
The pod's roles container must run the written image, command and arguments, so the same `--role` list, and mount exactly what the first boot wrote for its Sandbox, with no mount added and every field of each mount equal once an unset propagation and recursive read-only mode take their documented meanings, none and disabled; the template turns off the service account token mount, so Kubernetes adds none.
Each Secret, `emptyDir`, projected and ConfigMap volume it mounts must equal the written one once the API server's defaults for file modes and token lifetimes are applied, so the GitHub owners, `role-homes` source, broker key and broker token audiences are the ones the head daemon asked for.
A disk claim volume must be a claim of the same kind, since the Sandbox controller binds its claims.
The layout itself must have no head-layout volume.
It must keep the head's roles directory and `role-homes` mount, and give each role its own volumes and mounts, a launcher Secret named `<sandbox>-<role>-boot` with only the token item, the Secret mode, GitHub owner files in `hosts.yml` and `config.yml` pairs at their keys' paths, and the broker key size.
Actual imageIDs must match the node's recorded CRI identity of the loaded digest.

The launches are:

1. `A-new-older`: issue A's implementer starts on Claude Code in a new pod of the pinned older image, in that image's own credential layout.

2. `A-resumed-older`: the daemon stops and boots on the same store and held API and stream sockets, now configured with the head image.
   The driver waits for the worker-stream hello that the shim of A's first generation sends the head daemon, matched by claim and generation.
   It then checks that A's restored claim is idle and still has the same generation, session and pod.
   The operator API stops A, then the driver saves the pre-retry pod log and checks the stored claim before requesting one retry.
   The driver requires the next generation to keep the same session, pod UID and actual imageID, and still run the older image in its own layout.

3. `C-new-head`: issue C's implementer starts in a different pod of the head image under the head daemon, from its boot or from the operator's retry.

A and C each start from a seed of a queued implementer that holds no session.
The driver seeds while no daemon runs, because a daemon builds its claim machines at boot; no controller or architect takes a turn.
A boot may start a seeded claim itself, so for A's and C's first launches the driver sends the operator's retry only while the claim is stopped, and records every response status.
A's issue is seeded at `testing`, so A's implementer has no open step and is owed no phase task.
A phase worker's task carries the plugin floor `api.TaskPluginFloor()`, and the daemon holds it from a session whose plugin is older, as the older image's contract 330 is; the operator's delivery would then be refused behind that held task.
The operator's retry of A relaunches the claim without restarting a phase, and the boot over A's kept pod owes its implementer no phase task.
C is seeded at `implementing`, so the head daemon owes its implementer a phase task with the plugin floor, which the head image's plugin meets.
The driver does not check that C's startup turn ran that task; it checks only the resting state below.
`TestLayoutOlderSeedOwesAnOlderPluginNoTask` exercises both paths with a fake runtime.
It checks the recorded outbox writes after the workflow handles the retry launch's Ready and the boot's older-plugin task check.
It also checks that the retried claim registers below the floor and that its first prompt carries the operator's task with a plugin floor of zero.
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
A's first launch rests in `ready` before the marker.
Before A's retry, the driver requires the stored claim to keep A's first generation and session, to be queued and still in the workflow, and to have no process locator or pending delivery, the daemon's own relaunch delivery included, since a held delivery could carry the relaunch record itself.
If the record still needs to be told, the driver expects the next generation to rest in `idle`, since the supervisor can queue an unfloored relaunch notice on Ready.
Otherwise it expects `ready`.
C rests in `idle`, which it reaches only after a turn ends.
Only a snapshot with no queued rows and a pending-free claim stored in that resting state can pass.
After the store snapshot, the driver requires the live operator response to show the same generation as `running`, with no turn in progress and no pending task.
Missing readiness or a missing committed mark, another stored state, pending work or queued work keeps the typed wait open.
A store/API read failure, a failed or retired claim, or an unexpected launch generation fails capture and retains its evidence.
The driver then records `DeliveredAt` and posts the marker once; a refused delivery fails capture without a retry.
There is no sleep or stability window, no written activity or cleared state, and no driver override of the production missing-report grace timer.
Capture waits for a model request containing that marker and the same generation's idle claim with no pending task and fresh `LastTurnStart` and `LastTurnEnd` timestamps.
It saves the stored `idle` state in `capture.json`.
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
The driver also saves a full pod log after A is stopped and before it is retried, with its byte length and SHA-256 in the resumed capture record.
The resumed capture's full pod log is cumulative; its recorded prefix boundary and turn timestamps distinguish the two generations without parsing log text during capture.

## Evidence files

`CLAUDE_PLUGIN_LAYOUT_KIND_EVIDENCE_DIR` names the artifact directory, or defaults to a fresh directory under `TMPDIR`.
The script prints that directory and retains it on success and failure.

| Path | Contents |
| --- | --- |
| `run.json`, `head.txt` | Proof mode, checkout SHA, the commit whose image the head boot uses, both image references, workflow run and attempt, and timeout settings |
| `images/{older,head}/` | Labels, version, contract, Claude Code pin and lockfile, plugin listing, and CRI `id`/`repoDigests`; the older directory also holds its actual Legion manifest and `hooks.json` |
| `boot-{older,head}.json` | Boot time, configured image, daemon contract, daemon stall-timer values and default steps |
| `daemon.log`, `listener.log`, `nats.log`, `proof.log`, `transcript.log` | Daemon, service, driver and script output |
| `fake-broker.log` | The fake secrets broker's log, including pod session registrations |
| `api-status.jsonl` | Sanitized API observations, persisted as requests complete |
| `operator-status.json` | Operator action, claim, generation, response status and time, without request or response bodies |
| `launches/<name>/capture.json` | Claim, role, generation, session, configured image, pod identity and imageID, marker and completed-turn facts, API observations, stored activity snapshot, log boundary, capture time and completeness |
| `launches/<name>/metadata.json` | Wrapper generation/session, real executable path/size/mode, actual added `--debug --debug-file <generation file>` argv, exact debug path/boundary, start time and allowed effective environment |
| `launches/<name>/argv.nul` | Raw incoming Claude argv words, checked without whitespace splitting |
| `launches/<name>/debug.log`, `pod.log` | Raw generation-specific debug log and full bounded roles-container log |
| `launches/<name>/pod-capture-dir.txt` | `ls -la` of the generation's wrapper directory in the pod |
| `*.command.json` beside pod files | Equivalent kubectl command, including this run's kubeconfig, context, pod, container and file path |
| `*.stderr.txt` beside pod files | Diagnostics from a pod read that otherwise succeeded |
| `A-resumed-older-before-pod.log` | Full pod log after the stop and before the retried generation starts |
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
Each read of that dump is best effort:
one that fails or passes its deadline writes its standard error to the sibling `pods-at-failure.error.txt`, `sandboxes-at-failure.error.txt` or `events-at-failure.error.txt`, is named on standard error, and keeps the run's exit status.
It calls shared kind teardown without that helper's credential-bearing failure dump.
The exit then removes the driver and PostgreSQL containers, the cluster and the work directory as [`lib/kind-sandbox.sh`](./lib/kind-sandbox.md#libkind-sandboxsh) says for every caller.

## Shared reader

`readLayoutEvidence` lives in `packages/daemon/internal/daemon/claude_plugin_layout_evidence_test.go`.
The live driver reads its artifact directory through it.
It starts no cluster or daemon and imports no Kubernetes or supervision implementation.
Every input is read through its 32 MiB bound to EOF, including any late read or close error, before a good prefix can count.

The expected plugin lists are independent literals, not calls to the argv producer:

- Older image: exactly `/opt/legion/claude-envoy`, then `/opt/legion/claude-envoy/legion`.

- Current implementer: exactly `/opt/legion/claude-envoy`, `/opt/legion/claude-envoy/legion/roles/implementer/legion`, `/opt/legion/claude-envoy/legion/roles/implementer/superpowers`, then `/opt/legion/claude-envoy/legion/roles/implementer/compound-engineering`.

The reader preserves NUL-delimited argv words and refuses missing terminators, empty words, incomplete flag/value pairs, duplicates and reordered plugin lists.
It checks the argv session and generation-local MCP and prompt paths against the typed capture.
The wrapper metadata must identify the same generation and session, an executable real Claude, the explicit generation-local debug file, its actual added diagnostic argv and the effective two-hour stall settings.
Image identities must match the captured CRI record.
A's second launch retains A's pod UID, creation time, actual older image and session, but has a newer generation; its configured image is deliberately the head image.
C must have a current-image pod and session distinct from A's.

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

The reader recognizes the debug and roles-container formats of the captures it was written against, not every past or future Claude Code format.
It validates the driver's captured associations, not a signature over an externally supplied artifact or the authenticity of fabricated capture JSON.

## Head proof and launch-only control

Make a control branch from the final proof head and change only `launch.claudeArgv`, so that it calls `claudelaunch.Argv` directly.
Keep this driver, wrapper, reader, image pin, timers, deadline and assertions identical.
The helper functions remain available so the control's e2e binary still builds.
Record the full diff between that control and the head, then run the same script from each checkout.
That change is production code, so the control needs a worker image of its own; `CLAUDE_PLUGIN_LAYOUT_KIND_IMAGE_COMMIT` refuses it.

```sh
# Run from a checkout at the candidate, then from one with the control applied.
bash scripts/e2e/claude-plugin-layout-kind.sh
```

The head must pass all three launch verdicts.
The control must complete both older-image marker turns with ready 204 and successful absent-activity reads, then fail their missing Legion load, Stop and activity evidence or legacy argv assertions.
The independent current-image launch must pass.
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
These are hang guards, not measured latency claims.
The script removes its own containers, cluster and work directory on exit and leaves the capture directory intact.
A killed cleanup can leave resources on the host.
