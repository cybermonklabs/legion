# Claude Stop preservation on D

The scratch fixture adds `claude/local/stop/main-early` and `claude/local/stop/main-late` on exactly Claude Code `2.1.311`.
It has not been run, bundled, typechecked, or qualified.
It changes no product source.

The architect's [Stop placement decision](dispatch://INFRA-8612/comment/060ab97a-eccf-4216-8cfb-7687cec7c499) assigns these two preservation rows to D.
The full `c-take-back` rows remain E's work on both pinned Claude versions.
These rows add no project-loss, comment, session-message, Retry, restart, crash, command, or R10 requirement.

## Inputs and integration

Owned files under `/legion/scratch/tmp/tester/later`:

- `host-records-claude-main-stop.ts`: both real-host schedules and the fixed assertions.
- `claude-main-stop-wire.py`: additive registration in an assembled scratch driver's library.
- `claude-main-stop.md`: this contract and its limits.

The helper sources were exported from local Git commit `8f2c16b948ca4625c742f71b19f7e234f80b3165` into the private directory `claude-main-stop-src.lynrb6qr` under the same scratch directory.
That driver has one parent, D `8f5c304362c44c4b17773c30b19cf9a40c3676d9`.
The joined-main source read for the expectations is `a8c6bf7fad6212c0382308ab2999b213a7b88ae2`.
No GitHub source API supplied a file.

The parent owns `integrate-fixtures.py`, `driver.sh`, and every matrix.
Add this fixture to the parent's copy list, then run the wire script once against the assembled library:

```sh
python3 /path/to/later/claude-main-stop-wire.py /path/to/assembled/scripts/e2e/lib
```

The regular fixture file must already be copied there.
The wire script prepares both destination texts before writing either.
It refuses missing or repeated anchors, symlink inputs, or a previous registration.
It adds an import and an `inOwnSessions` branch to `host-records-scenarios.ts`, two local schedules to `host-records-options.ts`, and an exact-version selection filter.
It does not patch the host, model, relay, terminal helper, package source, or existing schedules.

The checked anchors are:

- The `stopUnechoed` import.
- The two-line `schedule.case === "stop"` / `still-in-envoy` dispatch condition.
- The existing `stop-unechoed` schedule.
- The final `item.claude === undefined || isClaudeAtLeast(...)` selection predicate.

Both runtime and selector reject other Claude versions or placement.
The fixture always calls `scenarios.host(dir, false)`, so it uses the actual `legion claude-bridge`, not tmux and not a second host harness.

## Matrix and product selection

Use the D service/fixture tree for both the D candidate and the joined-main host reference.
The parent approved this scope: the reference changes the real Claude host's packed plugin and bridge, not NATS, the listener, Dispatch, or the fixture runtime.
No all-main-services comparison is claimed.

Candidate row, with base, extra environment, and listener override fields empty:

```text
claude-main-stop-d|claude||2.1.311||stop/main-early stop/main-late|
```

Joined-main host reference row:

```text
claude-main-stop-reference|claude|a8c6bf7fad6212c0382308ab2999b213a7b88ae2|2.1.311|HOST_RECORDS_CLAUDE_MAIN_STOP_REFERENCE=1|stop/main-early stop/main-late|
```

Unset `HOST_RECORDS_CLAUDE_MAIN_STOP_REFERENCE` for D.
`1` is its only accepted value when set.
The reference also requires the exact joined-main `--base` and a real `rig.basePlugin`.
It calls the existing `baseLegion(rig)` to build `rig.work/base-source/packages/daemon/cmd/legion`, then sets `host.legion` to that binary and starts the host on `rig.basePlugin`.
The existing stack packs that base plugin and unpacks the exact base source from local Git.
The reference builds the base bridge separately for each selected row, as the existing helper does; there is no new cache or build route.
Those builds occur only when the parent runs the established one-job GitHub fixture route, not in this preparation session.

The equivalent selectors are:

```sh
bash scripts/e2e/host-records-relay.sh \
  --host claude --claude-version 2.1.311 \
  --case stop --schedule main-early --evidence-dir /new/outside/early

bash scripts/e2e/host-records-relay.sh \
  --host claude --claude-version 2.1.311 \
  --case stop --schedule main-late --evidence-dir /new/outside/late
```

For the main host reference, prefix each command with `HOST_RECORDS_CLAUDE_MAIN_STOP_REFERENCE=1` and add `--base a8c6bf7fad6212c0382308ab2999b213a7b88ae2`.
Both runs still require the existing isolated stack inputs, including `LEGION_TEST_PG_DSN` and the frozen dependencies.
No proof-hook product or `HOST_RECORDS_UPGRADE_HALF` is required.
Do not apply an E records patch for these rows.

The qualified driver cannot simply be placed on main as its complete runtime: its eager imports refer to `packages/envoy-client/src/host/{identity,frame-identity,card-correlation,follows}`, which joined main lacks.
The real joined-main plugin/bridge on D services avoids that unrelated missing-import boundary without copying D product code into the main host.

## Reused helper contracts

| Helper | Exact use and boundary |
| --- | --- |
| `Scenarios.host(dir, false)` / `Host.start` | Existing real packed Claude plugin and local bridge launcher, registration, own session ID, transcript, and control endpoint. |
| `startBusyTurn(scenarios, host)` | Offers Steer, holds a unique model marker, submits a real prompt, and waits for a model request containing it. The fixture additionally records a request floor and requires one current-input request for that marker. |
| `Relay.watchTurns(host.id)` / `heldTurn(host)` | Watch the real host's turn frames. `heldTurn` requires the latest own-session frame since launch to be running, stoppable, and at least one second old. The exact turn ID is checked again immediately before Stop. |
| `Relay.holdMail(host.id)` | Pauses every acknowledged `ENVOY_NOTIFICATIONS` consumer whose filter includes this session's direct subject, before publication. Returns the existing resume function; the helper's hold limit is 600 seconds. |
| `Relay.person` / `storedMail` | Send a real person's direct Steer through the isolated Dispatch contract and wait for its exact token in real JetStream storage. |
| `Relay.delivery` / `deliveries` / `answers` | Observe actual relay frames and their reply subjects. Floors exclude earlier mail. Every frame containing the target token must address the named host session. |
| `Model.hold` / `requests` / `release` | Hold the target's actual model response while recording its request. This is a normal hold, after the scripted stream's first text delta, not a product hook or a fabricated receipt. |
| `Relay.interrupt(host.id, turnId)` | Send Stop through Dispatch's existing interrupts API for the exact observed active turn. |
| `Relay.done` | Wait for the real relay's `done`, rejecting `nak`. It does not inspect completion files. |
| `Scenarios.shown` / `matching` / `Host.stored("transcript")` | Read eligible own-session durable conversation rows; the fixture additionally requires one non-meta `user` row with the exact target text and a stable UUID. |
| `Host.prompt` / `Host.file("output")` | Submit fresh work through the existing bridge prompt API and require that prompt ID's real `prompt_result` to say `agentInvoked: true`, `status: "completed"`. |
| `baseLegion` | Select joined main's real bridge for the reference without replacing the existing host harness. |
| `until` / `bounded` | Existing bounded waits; no unbounded fixture polling. |

The old `claudeEnvoyOnlyStop` cannot be called unchanged: its release assertion requires one production `completion` record and it adds a restart/replay.
`stopUnechoed` also waits for a production completion outcome, and chooses a different pre-echo race.
`releasedPluginStop` uses a prompt-submit hook, three rounds, and the pre-model cut; it does not establish this late cut.
Their host, relay, model, busy-turn, and transcript helpers are reused instead.

The fixture reads no completion record and never uses `Scenarios.committed`, `hostRecords`, `Host.control`, `Host.requireProofHook`, SIGSTOP, a prompt hook, a new endpoint, or a replacement host.
Normal evidence capture may save the existing record path, including an empty or absent file; no assertion depends on it.

## Fixed cuts and expectations

All tokens include a UUID.
The log records the own session ID and run ID, the exact Dispatch message ID, delivery/request/turn floors, the exact active turn ID, full relevant model requests, relay frames and answers, own rows, Dispatch attempts/replies, and host state.

### `stop/main-early`

1. Start and register the actual host, then hold a real busy model turn.
2. Pause the mailbox before posting the target direct message.
3. Observe the target in JetStream and prove that no target frame, eligible own row, or model request containing its text exists after the floors.
4. While that exact busy turn is still running, stoppable, and model-held, issue Stop once.
5. Require the literal result `outcome: "stopped"`, `withdrawn: []`.
6. Release the busy model response but keep the mailbox held.
   Require an explicit idle turn frame, then wait three seconds and prove again that no target frame, row, or model request exists.
   Every Dispatch attempt must still have no `accepted_at` and no `withdrawn_at`.
   Neither an attempt error nor a reply may say that the message was taken back or did not run.
7. Resume the real mailbox.
   Require an own-session target relay frame, one exact own user row, one target-input model request, real relay `done` without `nak`, and idle.
8. Complete one fresh real bridge prompt, wait 45 seconds, and require the target's same single own row, no second target-input request, and no false withdrawal.

### `stop/main-late`

1. Start and hold a real busy turn.
2. Arm a normal model hold for the target token and send the target direct message through Dispatch.
3. Observe its real relay frame, then release the busy response so the target can run.
4. Before Stop, require one exact own user row and one model request whose current user input is the target.
   The target model hold remains armed.
   Require the latest own-session turn to be running and stoppable, and record its exact ID.
   The bridge can keep the busy turn's ID while it runs the queued target as its next step; the request and row identify the target, not a presumed ID change.
5. Issue Stop once for that exact active turn.
   Require the same literal result `outcome: "stopped"`, `withdrawn: []`.
   This prevents a claim that the observed message was withdrawn before receipt.
6. Release the held response, require an explicit idle frame, and require real relay `done` without `nak`.
   The target's own row must remain once, and its Dispatch attempts/replies must not say it was withdrawn or did not run.
7. Complete one fresh real bridge prompt, wait 45 seconds, and require the same target row UUID and no second target-input model request.

A request that contains the target in old history is not a new delivery.
For this fixture's three prompt families, the current-input classifier takes the last fixture token in the last user message.
That also handles Claude merging the stopped target, the interruption line, and the later fresh prompt into one user message: the fresh token is last, so this is fresh work, not a second target turn.
The full requests are retained for review, not only the classified count.

These expectations are literal and shared by D and the joined-main host reference.
No assertion changes according to a Stop result, completion outcome, main run, or observed row count.
The source basis is joined main's bridge `requestStop` / `settleStop` / `mayRun` and Claude's `createClaudeStop`: mail not at the host is not in its queue, and an issued target that the model has read is not a safe withdrawal.
These are source-derived expectations, not a claim that joined main has passed them on the pinned real harness.

## Evidence, failures, and controls

Each row writes `claude-main-stop.jsonl` beside its normal host evidence.
`host-inputs` states candidate versus joined-main-host-reference, exact base, actual plugin entry path and SHA-256, actual bridge path and SHA-256, runtime driver commit and parents, and the stack's binary hash receipt.
Thus a reference result states both sources: D runtime/services and joined-main host.
The main host is not silently inferred from a matrix label.

A missing busy-turn ID before the target is sent is `REFUSED` with the exact missing prerequisite and `invalid-cut` evidence.
No Stop is sent in that case.
After the target's frame is observed at the host and the busy response is released, a timeout waiting for its saved row, held model request or running/stoppable turn is a failure.
The early case also refuses if a target frame, row, or request already escaped the intended mailbox cut.
A wrong host, duplicate row/request, process exit, or an observed wrong Stop result is an assertion failure, not an invalid-cut waiver.
Once a valid cut has issued Stop, post-Stop timeouts remain failures.
Neither refusal nor setup failure proves a product property.

The joined-main host reference is a differential baseline, not a deliberately broken negative control.
No causal source mutation or malformed-Stop control is supplied or claimed by this fixture.
In particular, substituting a wrong turn ID would test interrupt addressing and fail the stopped-result assertion, not prove that the false-withdrawal checks can detect a lie about this message.
No such result is described as a withdrawal control.

The fixed oracle remains red if both hosts exhibit a fault.
Only an actual joined-main host run that reaches the same valid boundary and exhibits the same fault can establish that a D red is inherited.
A main reference that is refused, never reached the target request, used another turn, failed setup, or merely shares a top-level error string does not establish that.
A D-only fault after a valid boundary is a preservation regression.
An inherited fault does not hold D under the architect's decision, but it is still recorded; this fixture does not convert it into a pass or weaken E's requirements.

The 45-second window checks spontaneous duplicates only in the live process and same session after Stop and fresh work.
It proves no arbitrary future, restart, crash, Retry, expiry, or native-delivery behavior.
The row has one target session; it checks the actual relay destination and row's session ID, not multi-session isolation.

## Handoff

The parent must independently read these three files, integrate them, and serially qualify the bundle, exact selectors, and driver types before running the existing one-job GitHub route.
Then run the two candidate rows and the same two joined-main host reference rows with the reviewed driver and exact source receipts.
No runtime pass, inherited-fault classification, or negative-control result is returned here.
